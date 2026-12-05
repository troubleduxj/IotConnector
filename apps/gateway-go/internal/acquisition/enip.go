package acquisition

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Standard CIP elementary type codes: BOOL=0xC1, INT=0xC3, DINT=0xC4, UINT=0xC7, REAL=0xCA
var cipTypes = map[string]uint16{"Bool": 0xC1, "Int16": 0xC3, "UInt16": 0xC7, "Int32": 0xC4, "Float": 0xCA}

type cipStatusError struct {
	status byte
}

func (e *cipStatusError) Error() string {
	return fmt.Sprintf("CIP response status 0x%02x", e.status)
}

type enipDriver struct {
	channel           Channel
	tags              []Tag
	publish           func(Sample)
	setStatus         func(ChannelStatus)
	legacyUnconnected bool
	mu                sync.Mutex
	conn              net.Conn
	session           uint32
	cancel            context.CancelFunc
	done              chan struct{}
	sequence          uint32
}

func newEnipDriver(channel Channel, tags []Tag, publish func(Sample), setStatus func(ChannelStatus)) Driver {
	legacy := false
	if channel.Params != nil {
		if v, ok := channel.Params["legacyUnconnected"].(bool); ok {
			legacy = v
		}
	}
	return &enipDriver{
		channel:           channel,
		tags:              tags,
		publish:           publish,
		setStatus:         setStatus,
		legacyUnconnected: legacy,
	}
}

func (d *enipDriver) Start(parent context.Context) error {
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

func (d *enipDriver) Stop(ctx context.Context) error {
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

func (d *enipDriver) Read(ctx context.Context, tags []Tag) ([]Sample, error) {
	result := make([]Sample, 0, len(tags))
	var firstErr error
	good := 0
	for _, tag := range tags {
		value, err := d.readTag(ctx, tag)
		now := time.Now().UnixMilli()
		if err != nil {
			var cipErr *cipStatusError
			if errors.As(err, &cipErr) {
				result = append(result, Sample{TagID: tag.ID, Quality: QualityBad, SampledAt: now, ReceivedAt: now})
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if good == 0 && len(result) == 0 {
				return nil, err
			}
			result = append(result, Sample{TagID: tag.ID, Quality: QualityBad, SampledAt: now, ReceivedAt: now})
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		good++
		result = append(result, Sample{TagID: tag.ID, Value: value, Quality: QualityGood, SampledAt: now, ReceivedAt: now})
	}
	if len(tags) > 0 && good == 0 && firstErr != nil {
		return nil, firstErr
	}
	return result, nil
}

func (d *enipDriver) Write(ctx context.Context, tag Tag, value Value) error {
	typeCode, ok := cipTypes[tag.DataType]
	if !ok {
		return fmt.Errorf("unsupported EtherNet/IP data type %s", tag.DataType)
	}
	data, err := encodeCIPValue(tag.DataType, value)
	if err != nil {
		return err
	}
	ioi := cipSymbolicPath(tag.Address)
	embedded := make([]byte, 0, 8+len(ioi)+len(data))
	embedded = append(embedded, 0x4D, byte(len(ioi)/2))
	embedded = append(embedded, ioi...)
	typeBytes := make([]byte, 2)
	binary.LittleEndian.PutUint16(typeBytes, typeCode)
	embedded = append(embedded, typeBytes...)
	if !d.legacyUnconnected {
		// Standard CIP Write Tag (0x4D) includes 2-byte Element Count = 1 before data.
		embedded = append(embedded, 0x01, 0x00)
	}
	embedded = append(embedded, data...)
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.ensureSessionLocked(ctx); err != nil {
		return err
	}
	frame := enipUnconnectedWithMode(d.session, embedded, d.slot(), d.legacyUnconnected)
	response, err := d.roundTripLocked(ctx, frame)
	if err != nil {
		d.closeLocked()
		return err
	}
	if err := parseCIPResponseStatus(response); err != nil {
		var cipErr *cipStatusError
		if !errors.As(err, &cipErr) {
			d.closeLocked()
		}
		return err
	}
	return nil
}

func (d *enipDriver) Test(ctx context.Context, tags []Tag) error {
	if len(tags) == 0 {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.ensureSessionLocked(ctx)
	}
	_, err := d.readTag(ctx, tags[0])
	return err
}

func (d *enipDriver) readTag(ctx context.Context, tag Tag) (Value, error) {
	ioi := cipSymbolicPath(tag.Address)
	embedded := make([]byte, 0, 4+len(ioi))
	embedded = append(embedded, 0x4C, byte(len(ioi)/2))
	embedded = append(embedded, ioi...)
	if !d.legacyUnconnected {
		// Standard CIP Read Tag (0x4C) includes 2-byte Element Count = 1.
		embedded = append(embedded, 0x01, 0x00)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.ensureSessionLocked(ctx); err != nil {
		return Value{}, err
	}
	frame := enipUnconnectedWithMode(d.session, embedded, d.slot(), d.legacyUnconnected)
	response, err := d.roundTripLocked(ctx, frame)
	if err != nil {
		d.closeLocked()
		return Value{}, err
	}
	data, typeCode, err := parseCIPReadResponse(response)
	if err != nil {
		var cipErr *cipStatusError
		if !errors.As(err, &cipErr) {
			d.closeLocked()
		}
		return Value{}, err
	}
	return decodeCIPValue(data, typeCode, tag.DataType)
}

func (d *enipDriver) ensureSessionLocked(ctx context.Context) error {
	if d.conn != nil && d.session != 0 {
		return nil
	}
	timeout := 4 * time.Second
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < timeout {
		timeout = time.Until(deadline)
	}
	conn, err := dialCaptured(d.channel.ID, "tcp", net.JoinHostPort(d.channel.Host, strconv.Itoa(d.channel.Port)), timeout)
	if err != nil {
		return fmt.Errorf("EtherNet/IP connect %s:%d: %w", d.channel.Host, d.channel.Port, err)
	}
	d.conn = conn
	body := make([]byte, 4)
	binary.LittleEndian.PutUint16(body, 1)
	response, err := d.roundTripLocked(ctx, enipEncap(0x0065, 0, body))
	if err != nil {
		d.closeLocked()
		return err
	}
	if len(response) < 8 {
		d.closeLocked()
		return io.ErrUnexpectedEOF
	}
	d.session = binary.LittleEndian.Uint32(response[4:8])
	if d.session == 0 {
		d.closeLocked()
		return fmt.Errorf("EtherNet/IP returned empty session")
	}
	return nil
}

func (d *enipDriver) roundTripLocked(ctx context.Context, frame []byte) ([]byte, error) {
	if d.conn == nil {
		return nil, fmt.Errorf("EtherNet/IP not connected")
	}
	deadline := time.Now().Add(4 * time.Second)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := d.conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	if _, err := d.conn.Write(frame); err != nil {
		return nil, err
	}
	header := make([]byte, 24)
	if _, err := io.ReadFull(d.conn, header); err != nil {
		return nil, err
	}
	length := int(binary.LittleEndian.Uint16(header[2:4]))
	if length < 0 || length > 65535 {
		return nil, fmt.Errorf("invalid EtherNet/IP frame length %d", length)
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(d.conn, body); err != nil {
		return nil, err
	}
	response := append(header, body...)
	if status := binary.LittleEndian.Uint32(response[8:12]); status != 0 {
		return nil, fmt.Errorf("EtherNet/IP encapsulation status 0x%08x", status)
	}
	return response, nil
}

func (d *enipDriver) closeLocked() {
	if d.conn != nil {
		_ = d.conn.Close()
		d.conn = nil
	}
	d.session = 0
}

func (d *enipDriver) slot() byte {
	if value, ok := d.channel.Params["slot"].(float64); ok && value >= 0 && value <= 255 {
		return byte(value)
	}
	if value, ok := d.channel.Params["slot"].(int); ok && value >= 0 && value <= 255 {
		return byte(value)
	}
	return 1
}

func enipEncap(command uint16, session uint32, body []byte) []byte {
	header := make([]byte, 24)
	binary.LittleEndian.PutUint16(header[0:2], command)
	binary.LittleEndian.PutUint16(header[2:4], uint16(len(body)))
	binary.LittleEndian.PutUint32(header[4:8], session)
	return append(header, body...)
}

// cipSymbolicPath encodes Logix symbolic paths including struct members (A.B)
// and array element indices (Arr[3], A.B[12]).
func cipSymbolicPath(name string) []byte {
	var path []byte
	for _, segment := range strings.Split(strings.TrimSpace(name), ".") {
		if segment == "" {
			continue
		}
		symbol := segment
		var indices []uint32
		if bracket := strings.IndexByte(segment, '['); bracket >= 0 {
			symbol = segment[:bracket]
			rest := segment[bracket:]
			for len(rest) > 0 && rest[0] == '[' {
				end := strings.IndexByte(rest, ']')
				if end < 0 {
					break
				}
				if idx, err := strconv.ParseUint(strings.TrimSpace(rest[1:end]), 10, 32); err == nil {
					indices = append(indices, uint32(idx))
				}
				rest = rest[end+1:]
			}
		}
		if symbol != "" {
			b := []byte(symbol)
			path = append(path, 0x91, byte(len(b)))
			path = append(path, b...)
			if len(b)%2 != 0 {
				path = append(path, 0)
			}
		}
		for _, idx := range indices {
			if idx <= 0xFF {
				path = append(path, 0x28, byte(idx))
			} else {
				buf := make([]byte, 4)
				buf[0], buf[1] = 0x29, 0x00
				binary.LittleEndian.PutUint16(buf[2:4], uint16(idx))
				path = append(path, buf...)
			}
		}
	}
	return path
}

func enipUnconnected(session uint32, embedded []byte, slot byte) []byte {
	return enipUnconnectedWithMode(session, embedded, slot, false)
}

func enipUnconnectedWithMode(session uint32, embedded []byte, slot byte, legacy bool) []byte {
	var rr []byte
	if legacy {
		route := []byte{0x01, 0x00, 0x20, 0x02, 0x24, slot}
		rr = append([]byte{}, embedded...)
		rr = append(rr, route...)
		if len(rr)%2 != 0 {
			rr = append(rr, 0)
		}
	} else {
		// Standard CIP Connection Manager Unconnected Send (0x52) to Class 0x06 Instance 0x01
		// Routing via Backplane (port 1) to controller slot.
		rr = make([]byte, 0, 14+len(embedded))
		rr = append(rr,
			0x52,       // Unconnected Send service
			0x02,       // Request path size (2 words)
			0x20, 0x06, // Class 0x06 (Connection Manager)
			0x24, 0x01, // Instance 0x01
			0x0A, 0xF0, // Priority/tick_time + timeout_ticks (~2.5s)
			byte(len(embedded)), byte(len(embedded)>>8),
		)
		rr = append(rr, embedded...)
		if len(embedded)%2 != 0 {
			rr = append(rr, 0x00)
		}
		// Route path: 1 word, backplane port 1, target chassis slot
		rr = append(rr, 0x01, 0x00, 0x01, slot)
	}
	body := make([]byte, 6)
	items := []byte{0x02, 0x00}
	addrItem := []byte{0x00, 0x00, 0x00, 0x00} // Null Address Item (standard for SendRRData)
	if legacy {
		addrItem = []byte{0xA1, 0x00, 0x04, 0x00, 0, 0, 0, 0}
	}
	dataItem := []byte{0xB2, 0x00, byte(len(rr)), byte(len(rr) >> 8)}
	body = append(body, items...)
	body = append(body, addrItem...)
	body = append(body, dataItem...)
	body = append(body, rr...)
	return enipEncap(0x006F, session, body)
}

func parseCIPReadResponse(frame []byte) ([]byte, uint16, error) {
	rr, err := extractCIPResponseData(frame)
	if err != nil {
		return nil, 0, err
	}
	if len(rr) < 7 {
		return nil, 0, io.ErrUnexpectedEOF
	}
	// Standard Logix 0xCC reply: [0xCC, 0x00, status, extSize, typeLo, typeHi, value...]
	// Legacy simulator reply:    [0xCC, 0x00, status, extSize, typeByte, lenLo, lenHi, value...]
	if rr[5] == 0x00 {
		typeCode := binary.LittleEndian.Uint16(rr[4:6])
		return rr[6:], typeCode, nil
	}
	typeCode := uint16(rr[4])
	size := int(binary.LittleEndian.Uint16(rr[5:7]))
	if size < 1 || 7+size > len(rr) {
		return nil, 0, io.ErrUnexpectedEOF
	}
	if typeCode == 0xC1 {
		size = 1
	}
	return rr[7 : 7+size], typeCode, nil
}

func parseCIPResponseStatus(frame []byte) error {
	rr, err := extractCIPResponseData(frame)
	if err != nil {
		return err
	}
	if len(rr) < 4 {
		return io.ErrUnexpectedEOF
	}
	if rr[2] != 0 {
		return &cipStatusError{status: rr[2]}
	}
	return nil
}

func extractCIPResponseData(frame []byte) ([]byte, error) {
	if len(frame) < 32 {
		return nil, io.ErrUnexpectedEOF
	}
	base := 24
	if binary.LittleEndian.Uint16(frame[base+6:base+8]) != 2 {
		return nil, fmt.Errorf("unexpected EtherNet/IP item count")
	}
	p := base + 8
	addrLength := int(binary.LittleEndian.Uint16(frame[p+2 : p+4]))
	p += 4 + addrLength
	if p+4 > len(frame) {
		return nil, fmt.Errorf("missing EtherNet/IP data item")
	}
	itemType := binary.LittleEndian.Uint16(frame[p : p+2])
	if itemType != 0x00B1 && itemType != 0x00B2 {
		return nil, fmt.Errorf("missing EtherNet/IP data item")
	}
	dataLength := int(binary.LittleEndian.Uint16(frame[p+2 : p+4]))
	p += 4
	if p+dataLength > len(frame) || dataLength < 4 {
		return nil, io.ErrUnexpectedEOF
	}
	rr := frame[p : p+dataLength]
	if len(rr) < 4 || (rr[0] != 0xCC && rr[0] != 0xCD) || rr[1] != 0 || rr[2] != 0 {
		status := byte(0xFF)
		if len(rr) > 2 {
			status = rr[2]
		}
		return nil, &cipStatusError{status: status}
	}
	return rr, nil
}

func encodeCIPValue(dataType string, value Value) ([]byte, error) {
	result := make([]byte, 0, 4)
	switch dataType {
	case "Bool":
		if value.Bool == nil {
			return nil, fmt.Errorf("Bool write requires bool value")
		}
		if *value.Bool {
			return []byte{1}, nil
		}
		return []byte{0}, nil
	case "Float":
		if value.Number == nil {
			return nil, fmt.Errorf("Float write requires numeric value")
		}
		result = make([]byte, 4)
		binary.LittleEndian.PutUint32(result, math.Float32bits(float32(*value.Number)))
		return result, nil
	case "Int32":
		if value.Number == nil {
			return nil, fmt.Errorf("Int32 write requires numeric value")
		}
		result = make([]byte, 4)
		binary.LittleEndian.PutUint32(result, uint32(int32(*value.Number)))
		return result, nil
	default:
		if value.Number == nil {
			return nil, fmt.Errorf("numeric write requires numeric value")
		}
		result = make([]byte, 2)
		binary.LittleEndian.PutUint16(result, uint16(*value.Number))
		return result, nil
	}
}

func decodeCIPValue(data []byte, typeCode uint16, dataType string) (Value, error) {
	if dataType == "Bool" || typeCode == 0xC1 {
		if len(data) < 1 {
			return Value{}, io.ErrUnexpectedEOF
		}
		return BoolValue(data[0] != 0), nil
	}
	if dataType == "Float" || typeCode == 0xCA {
		if len(data) < 4 {
			return Value{}, io.ErrUnexpectedEOF
		}
		return NumberValue(float64(math.Float32frombits(binary.LittleEndian.Uint32(data)))), nil
	}
	if len(data) < 2 {
		return Value{}, io.ErrUnexpectedEOF
	}
	if dataType == "UInt16" || typeCode == 0xC7 {
		return NumberValue(float64(binary.LittleEndian.Uint16(data))), nil
	}
	if dataType == "Int32" || typeCode == 0xC4 {
		if len(data) < 4 {
			return Value{}, io.ErrUnexpectedEOF
		}
		return NumberValue(float64(int32(binary.LittleEndian.Uint32(data)))), nil
	}
	return NumberValue(float64(int16(binary.LittleEndian.Uint16(data)))), nil
}
