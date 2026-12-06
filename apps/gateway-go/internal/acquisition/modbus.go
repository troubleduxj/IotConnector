package acquisition

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var modbusAddressPattern = regexp.MustCompile(`^([0134])(\d{4,5})$`)

type modbusAddress struct {
	function byte
	offset   uint16
}

type modbusExceptionError struct {
	function byte
	code     byte
}

func (e *modbusExceptionError) Error() string {
	return fmt.Sprintf("Modbus exception function=%d code=%d", e.function, e.code)
}

// parseModbusAddress maps the project's 1-based notation to zero-based
// protocol offsets: 00001/10001/30001/40001 all map to offset zero.
func parseModbusAddress(address string) (modbusAddress, error) {
	matches := modbusAddressPattern.FindStringSubmatch(address)
	if len(matches) != 3 {
		return modbusAddress{}, fmt.Errorf("invalid Modbus address %q", address)
	}
	prefix, _ := strconv.Atoi(matches[1])
	number, _ := strconv.Atoi(matches[2])
	if number < 1 {
		return modbusAddress{}, fmt.Errorf("invalid Modbus address %q", address)
	}
	function := map[int]byte{0: 1, 1: 2, 3: 4, 4: 3}[prefix]
	return modbusAddress{function: function, offset: uint16(number - 1)}, nil
}

type modbusDriver struct {
	channel   Channel
	tags      []Tag
	publish   func(Sample)
	setStatus func(ChannelStatus)
	mu        sync.Mutex
	conn      net.Conn
	cancel    context.CancelFunc
	done      chan struct{}
	tid       uint16
	unitID    byte
	byteOrder string
	rtuOverTCP bool
}

func newModbusDriver(channel Channel, tags []Tag, publish func(Sample), setStatus func(ChannelStatus)) Driver {
	unitID := byteParam(channel.Params, "slaveId", 1)
	if unitID == 0 {
		unitID = 1
	}
	framing := strings.ToLower(strings.TrimSpace(stringParam(channel.Params, "framing", "tcp")))
	rtu := framing == "rtu-over-tcp" || framing == "rtu" || framing == "rtu_over_tcp"
	return &modbusDriver{
		channel: channel, tags: tags, publish: publish, setStatus: setStatus,
		unitID: unitID, byteOrder: stringParam(channel.Params, "byteOrder32", "CDAB"),
		rtuOverTCP: rtu,
	}
}

func (d *modbusDriver) Start(parent context.Context) error {
	d.mu.Lock()
	if d.cancel != nil {
		d.mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithCancel(parent)
	d.cancel = cancel
	d.done = make(chan struct{})
	d.mu.Unlock()
	go func() {
		defer close(d.done)
		runPollLoop(ctx, d.channel, 200*time.Millisecond, d.tags, d.Read, d.publish, d.setStatus)
		d.setStatus(ChannelStatus{ID: d.channel.ID, State: "disabled", Detail: "stopped"})
	}()
	return nil
}

func (d *modbusDriver) Stop(ctx context.Context) error {
	d.mu.Lock()
	cancel, done := d.cancel, d.done
	d.cancel = nil
	d.closeLocked()
	d.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type modbusPlannedTag struct {
	idx      int
	tag      Tag
	addr     modbusAddress
	regCount uint16
}

func modbusRegisterCount(dataType string) uint16 {
	switch dataType {
	case "Float", "Int32":
		return 2
	case "Double":
		return 4
	default:
		return 1
	}
}

func (d *modbusDriver) Read(ctx context.Context, tags []Tag) ([]Sample, error) {
	// Connection-level errors abort the read so the caller's reconnect logic runs.
	// Anything else (bad address, Modbus exception response, decode error) is a
	// per-tag failure: the tag gets a Bad-quality sample and the other tags still read.
	isConnectionErr := func(err error) bool {
		var netErr net.Error
		return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
			errors.Is(err, net.ErrClosed) || errors.As(err, &netErr)
	}
	results := make([]Sample, len(tags))
	resolved := make([]bool, len(tags))
	now := time.Now().UnixMilli()

	// Coalesce contiguous FC03/FC04 register tags into batch reads (max gap 8, max span 120 regs).
	byFn := map[byte][]modbusPlannedTag{}
	for i, tag := range tags {
		addr, err := parseModbusAddress(tag.Address)
		if err != nil {
			results[i] = Sample{TagID: tag.ID, Quality: QualityBad, SampledAt: now, ReceivedAt: now}
			resolved[i] = true
			continue
		}
		if addr.function == 3 || addr.function == 4 {
			byFn[addr.function] = append(byFn[addr.function], modbusPlannedTag{
				idx: i, tag: tag, addr: addr, regCount: modbusRegisterCount(tag.DataType),
			})
		}
	}

	const maxGap uint16 = 8
	const maxSpan uint16 = 120
	for fn, items := range byFn {
		if len(items) < 2 {
			continue
		}
		sort.Slice(items, func(i, j int) bool { return items[i].addr.offset < items[j].addr.offset })
		for start := 0; start < len(items); {
			groupStart := items[start].addr.offset
			groupEnd := groupStart + items[start].regCount
			end := start + 1
			for end < len(items) {
				nextStart := items[end].addr.offset
				nextEnd := nextStart + items[end].regCount
				if nextStart > groupEnd+maxGap || nextEnd-groupStart > maxSpan {
					break
				}
				if nextEnd > groupEnd {
					groupEnd = nextEnd
				}
				end++
			}
			group := items[start:end]
			start = end
			if len(group) < 2 {
				continue
			}
			d.mu.Lock()
			var data []byte
			err := d.ensureConnectedLocked(ctx)
			if err == nil {
				data, err = d.readLocked(ctx, fn, groupStart, groupEnd-groupStart)
				if err != nil {
					var excErr *modbusExceptionError
					if !errors.As(err, &excErr) {
						d.closeLocked()
					}
				}
			}
			d.mu.Unlock()
			if err != nil {
				if isConnectionErr(err) {
					return nil, err
				}
				// Exception on batch span -> fall back to per-tag reads to isolate bad tag(s).
				continue
			}
			batchNow := time.Now().UnixMilli()
			for _, item := range group {
				byteOff := int(item.addr.offset-groupStart) * 2
				byteLen := int(item.regCount) * 2
				if byteOff < 0 || byteOff+byteLen > len(data) {
					continue
				}
				val, derr := decodeModbusValue(data[byteOff:byteOff+byteLen], item.tag.DataType, d.byteOrder)
				if derr != nil {
					results[item.idx] = Sample{TagID: item.tag.ID, Quality: QualityBad, SampledAt: batchNow, ReceivedAt: batchNow}
				} else {
					results[item.idx] = Sample{TagID: item.tag.ID, Value: val, Quality: QualityGood, SampledAt: batchNow, ReceivedAt: batchNow}
				}
				resolved[item.idx] = true
			}
		}
	}

	// Read remaining tags individually (coils, discrete inputs, unbatched registers, or batch fallbacks).
	for i, tag := range tags {
		if resolved[i] {
			continue
		}
		value, err := d.readTag(ctx, tag)
		ts := time.Now().UnixMilli()
		if err != nil {
			if isConnectionErr(err) {
				return nil, err
			}
			results[i] = Sample{TagID: tag.ID, Quality: QualityBad, SampledAt: ts, ReceivedAt: ts}
			continue
		}
		results[i] = Sample{TagID: tag.ID, Value: value, Quality: QualityGood, SampledAt: ts, ReceivedAt: ts}
	}
	return results, nil
}

func (d *modbusDriver) Write(ctx context.Context, tag Tag, value Value) error {
	address, err := parseModbusAddress(tag.Address)
	if err != nil {
		return err
	}
	if address.function != 3 && address.function != 1 {
		return fmt.Errorf("Modbus write requires coil or holding register address: %s", tag.Address)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.ensureConnectedLocked(ctx); err != nil {
		return err
	}
	if address.function == 1 {
		if value.Bool == nil {
			return fmt.Errorf("coil write requires bool value")
		}
		return d.writeSingleLocked(ctx, 5, address.offset, boolRegister(*value.Bool))
	}
	if value.Number == nil && value.Bool == nil {
		return fmt.Errorf("register write requires numeric or bool value")
	}
	if tag.DataType == "Float" || tag.DataType == "Int32" {
		if value.Number == nil {
			return fmt.Errorf("%s write requires numeric value", tag.DataType)
		}
		bits := math.Float32bits(float32(*value.Number))
		if tag.DataType == "Int32" {
			bits = uint32(int32(*value.Number))
		}
		logical := make([]byte, 4)
		binary.BigEndian.PutUint32(logical, bits)
		return d.writeMultipleLocked(ctx, address.offset, wireBytes(logical, d.byteOrder))
	}
	if tag.DataType == "Double" {
		if value.Number == nil {
			return fmt.Errorf("Double write requires numeric value")
		}
		logical := make([]byte, 8)
		binary.BigEndian.PutUint64(logical, math.Float64bits(*value.Number))
		return d.writeMultipleLocked(ctx, address.offset, logical)
	}
	register := uint16(0)
	if value.Number != nil {
		register = uint16(*value.Number)
	} else if *value.Bool {
		register = 1
	}
	return d.writeSingleLocked(ctx, 6, address.offset, register)
}

func (d *modbusDriver) Test(ctx context.Context, tags []Tag) error {
	if len(tags) == 0 {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.ensureConnectedLocked(ctx)
	}
	_, err := d.readTag(ctx, tags[0])
	return err
}

func (d *modbusDriver) readTag(ctx context.Context, tag Tag) (Value, error) {
	address, err := parseModbusAddress(tag.Address)
	if err != nil {
		return Value{}, err
	}
	count := modbusRegisterCount(tag.DataType)
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.ensureConnectedLocked(ctx); err != nil {
		return Value{}, err
	}
	data, err := d.readLocked(ctx, address.function, address.offset, count)
	if err != nil {
		var excErr *modbusExceptionError
		if !errors.As(err, &excErr) {
			d.closeLocked()
		}
		return Value{}, err
	}
	if address.function == 1 || address.function == 2 {
		if len(data) < 1 {
			return Value{}, io.ErrUnexpectedEOF
		}
		bit := (data[0] & 0x01) != 0
		if tag.DataType == "Bool" || tag.DataType == "" {
			return BoolValue(bit), nil
		}
		if bit {
			return NumberValue(1), nil
		}
		return NumberValue(0), nil
	}
	return decodeModbusValue(data, tag.DataType, d.byteOrder)
}

func (d *modbusDriver) ensureConnectedLocked(ctx context.Context) error {
	if d.conn != nil {
		return nil
	}
	timeout := 4 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining < timeout {
			timeout = remaining
		}
	}
	conn, err := dialCaptured(d.channel.ID, "tcp", net.JoinHostPort(d.channel.Host, strconv.Itoa(d.channel.Port)), timeout)
	if err != nil {
		return fmt.Errorf("Modbus TCP connect %s:%d: %w", d.channel.Host, d.channel.Port, err)
	}
	d.conn = conn
	return nil
}

func (d *modbusDriver) readLocked(ctx context.Context, function byte, offset, count uint16) ([]byte, error) {
	pdu := make([]byte, 5)
	pdu[0] = function
	binary.BigEndian.PutUint16(pdu[1:3], offset)
	binary.BigEndian.PutUint16(pdu[3:5], count)
	respPDU, err := d.exchangePDULocked(ctx, pdu)
	if err != nil {
		return nil, err
	}
	if len(respPDU) < 2 {
		return nil, io.ErrUnexpectedEOF
	}
	if respPDU[0] == function|0x80 {
		return nil, &modbusExceptionError{function: function, code: respPDU[1]}
	}
	if respPDU[0] != function {
		return nil, fmt.Errorf("invalid Modbus response function %d (want %d)", respPDU[0], function)
	}
	byteCount := int(respPDU[1])
	if len(respPDU) < 2+byteCount {
		return nil, io.ErrUnexpectedEOF
	}
	return respPDU[2 : 2+byteCount], nil
}

func (d *modbusDriver) writeSingleLocked(ctx context.Context, function byte, offset, value uint16) error {
	pdu := make([]byte, 5)
	pdu[0] = function
	binary.BigEndian.PutUint16(pdu[1:3], offset)
	binary.BigEndian.PutUint16(pdu[3:5], value)
	respPDU, err := d.exchangePDULocked(ctx, pdu)
	if err != nil {
		return err
	}
	if len(respPDU) >= 2 && respPDU[0] == function|0x80 {
		return &modbusExceptionError{function: function, code: respPDU[1]}
	}
	if len(respPDU) < 5 || respPDU[0] != function || binary.BigEndian.Uint16(respPDU[1:3]) != offset {
		return fmt.Errorf("invalid Modbus write response")
	}
	return nil
}

func (d *modbusDriver) writeMultipleLocked(ctx context.Context, offset uint16, data []byte) error {
	if len(data) == 0 || len(data)%2 != 0 || len(data) > 246 {
		return fmt.Errorf("invalid Modbus register write length %d", len(data))
	}
	registers := uint16(len(data) / 2)
	pdu := make([]byte, 6+len(data))
	pdu[0] = 16
	binary.BigEndian.PutUint16(pdu[1:3], offset)
	binary.BigEndian.PutUint16(pdu[3:5], registers)
	pdu[5] = byte(len(data))
	copy(pdu[6:], data)
	respPDU, err := d.exchangePDULocked(ctx, pdu)
	if err != nil {
		return err
	}
	if len(respPDU) >= 2 && respPDU[0] == 16|0x80 {
		return &modbusExceptionError{function: 16, code: respPDU[1]}
	}
	if len(respPDU) < 5 || respPDU[0] != 16 || binary.BigEndian.Uint16(respPDU[1:3]) != offset || binary.BigEndian.Uint16(respPDU[3:5]) != registers {
		return fmt.Errorf("invalid Modbus multiple write response")
	}
	return nil
}

// exchangePDULocked sends a Modbus PDU using either MBAP (TCP) or RTU-over-TCP (CRC-16) framing.
func (d *modbusDriver) exchangePDULocked(ctx context.Context, pdu []byte) ([]byte, error) {
	if d.rtuOverTCP {
		return d.exchangeRTUOverTCPLocked(ctx, pdu)
	}
	d.tid++
	request := make([]byte, 7+len(pdu))
	binary.BigEndian.PutUint16(request[0:2], d.tid)
	binary.BigEndian.PutUint16(request[4:6], uint16(1+len(pdu)))
	request[6] = d.unitID
	copy(request[7:], pdu)
	if err := d.roundTripLocked(ctx, request); err != nil {
		return nil, err
	}
	response, err := d.readResponseLocked(ctx)
	if err != nil {
		return nil, err
	}
	if len(response) < 8 {
		return nil, io.ErrUnexpectedEOF
	}
	if respTID := binary.BigEndian.Uint16(response[0:2]); respTID != d.tid {
		return nil, fmt.Errorf("Modbus transaction ID mismatch: got %d want %d", respTID, d.tid)
	}
	return response[7:], nil
}

func (d *modbusDriver) exchangeRTUOverTCPLocked(ctx context.Context, pdu []byte) ([]byte, error) {
	frame := make([]byte, 1+len(pdu)+2)
	frame[0] = d.unitID
	copy(frame[1:1+len(pdu)], pdu)
	crc := modbusCRC16(frame[:1+len(pdu)])
	binary.LittleEndian.PutUint16(frame[1+len(pdu):], crc)
	if err := d.roundTripLocked(ctx, frame); err != nil {
		return nil, err
	}
	// Read RTU response header: [unitID, function]
	prefix := make([]byte, 2)
	if _, err := io.ReadFull(d.conn, prefix); err != nil {
		return nil, err
	}
	if prefix[0] != d.unitID {
		return nil, fmt.Errorf("Modbus RTU unit ID mismatch: got %d want %d", prefix[0], d.unitID)
	}
	fn := prefix[1]
	var body []byte
	switch {
	case fn&0x80 != 0:
		// Exception response: [excCode, crcLo, crcHi]
		body = make([]byte, 3)
	case fn == 1 || fn == 2 || fn == 3 || fn == 4:
		// Read response: [byteCount] followed by [data(byteCount), crcLo, crcHi]
		bcBuf := make([]byte, 1)
		if _, err := io.ReadFull(d.conn, bcBuf); err != nil {
			return nil, err
		}
		rest := make([]byte, int(bcBuf[0])+2)
		if _, err := io.ReadFull(d.conn, rest); err != nil {
			return nil, err
		}
		full := make([]byte, 0, 3+len(rest))
		full = append(full, prefix...)
		full = append(full, bcBuf[0])
		full = append(full, rest...)
		if err := verifyModbusRTUCRC(full); err != nil {
			return nil, err
		}
		return full[1 : len(full)-2], nil
	case fn == 5 || fn == 6 || fn == 15 || fn == 16:
		// Write echo response: [addr(2), valOrQty(2), crcLo, crcHi]
		body = make([]byte, 6)
	default:
		return nil, fmt.Errorf("unsupported Modbus RTU response function %d", fn)
	}
	if _, err := io.ReadFull(d.conn, body); err != nil {
		return nil, err
	}
	full := append(prefix, body...)
	if err := verifyModbusRTUCRC(full); err != nil {
		return nil, err
	}
	return full[1 : len(full)-2], nil
}

// modbusCRC16 computes the standard Modbus RTU CRC-16/IBM (poly 0xA001, init 0xFFFF).
func modbusCRC16(data []byte) uint16 {
	var crc uint16 = 0xFFFF
	for _, b := range data {
		crc ^= uint16(b)
		for i := 0; i < 8; i++ {
			if crc&0x0001 != 0 {
				crc = (crc >> 1) ^ 0xA001
			} else {
				crc >>= 1
			}
		}
	}
	return crc
}

func verifyModbusRTUCRC(frame []byte) error {
	if len(frame) < 4 {
		return io.ErrUnexpectedEOF
	}
	want := modbusCRC16(frame[:len(frame)-2])
	got := binary.LittleEndian.Uint16(frame[len(frame)-2:])
	if got != want {
		return fmt.Errorf("Modbus RTU CRC mismatch: got 0x%04X want 0x%04X", got, want)
	}
	return nil
}

func (d *modbusDriver) roundTripLocked(ctx context.Context, request []byte) error {
	deadline := time.Now().Add(4 * time.Second)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := d.conn.SetDeadline(deadline); err != nil {
		return err
	}
	_, err := d.conn.Write(request)
	return err
}

func (d *modbusDriver) readResponseLocked(ctx context.Context) ([]byte, error) {
	_ = ctx
	header := make([]byte, 7)
	if _, err := io.ReadFull(d.conn, header); err != nil {
		return nil, err
	}
	length := int(binary.BigEndian.Uint16(header[4:6]))
	if length < 2 || length > 253 {
		return nil, fmt.Errorf("invalid Modbus PDU length %d", length)
	}
	// The Unit ID is already included in the seven-byte prefix.
	rest := make([]byte, length-1)
	if _, err := io.ReadFull(d.conn, rest); err != nil {
		return nil, err
	}
	return append(header, rest...), nil
}

func (d *modbusDriver) closeLocked() {
	if d.conn != nil {
		_ = d.conn.Close()
		d.conn = nil
	}
}

func decodeModbusValue(data []byte, dataType, order string) (Value, error) {
	if dataType == "Bool" && len(data) == 1 {
		return BoolValue((data[0] & 0x01) != 0), nil
	}
	if len(data) < 2 {
		return Value{}, io.ErrUnexpectedEOF
	}
	switch dataType {
	case "Bool":
		return BoolValue(binary.BigEndian.Uint16(data) != 0), nil
	case "Int16":
		return NumberValue(float64(int16(binary.BigEndian.Uint16(data)))), nil
	case "UInt16":
		return NumberValue(float64(binary.BigEndian.Uint16(data))), nil
	case "Int32", "Float":
		if len(data) < 4 {
			return Value{}, io.ErrUnexpectedEOF
		}
		logical := logicalBytes(data[:4], order)
		bits := binary.BigEndian.Uint32(logical)
		if dataType == "Int32" {
			return NumberValue(float64(int32(bits))), nil
		}
		return NumberValue(float64(math.Float32frombits(bits))), nil
	case "Double":
		if len(data) < 8 {
			return Value{}, io.ErrUnexpectedEOF
		}
		return NumberValue(math.Float64frombits(binary.BigEndian.Uint64(data[:8]))), nil
	default:
		return NumberValue(float64(binary.BigEndian.Uint16(data))), nil
	}
}

func logicalBytes(data []byte, order string) []byte {
	result := append([]byte(nil), data...)
	switch order {
	case "CDAB":
		return []byte{result[2], result[3], result[0], result[1]}
	case "BADC":
		return []byte{result[1], result[0], result[3], result[2]}
	case "DCBA":
		return []byte{result[3], result[2], result[1], result[0]}
	default:
		return result
	}
}

func wireBytes(logical []byte, order string) []byte {
	result := append([]byte(nil), logical...)
	switch order {
	case "CDAB":
		return []byte{result[2], result[3], result[0], result[1]}
	case "BADC":
		return []byte{result[1], result[0], result[3], result[2]}
	case "DCBA":
		return []byte{result[3], result[2], result[1], result[0]}
	default:
		return result
	}
}

func byteParam(params map[string]any, key string, fallback byte) byte {
	value, ok := params[key]
	if !ok {
		return fallback
	}
	switch n := value.(type) {
	case float64:
		return byte(n)
	case int:
		return byte(n)
	case string:
		parsed, err := strconv.Atoi(n)
		if err == nil {
			return byte(parsed)
		}
	}
	return fallback
}

func stringParam(params map[string]any, key, fallback string) string {
	if value, ok := params[key].(string); ok && value != "" {
		return value
	}
	return fallback
}

func boolRegister(value bool) uint16 {
	if value {
		return 0xff00
	}
	return 0
}
