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
	"strconv"
	"strings"
	"sync"
	"time"
)

var finsAddressPattern = regexp.MustCompile(`^(D|W|CIO|H)(\d{1,5})(?:\.(\d{1,2}))?$`)

type finsAddress struct {
	area  byte
	word  uint16
	bit   byte
	isBit bool
}

type finsEndCodeError struct {
	code uint16
}

func (e *finsEndCodeError) Error() string {
	return fmt.Sprintf("FINS end code 0x%04x", e.code)
}

func parseFINSAddress(address string) (finsAddress, error) {
	matches := finsAddressPattern.FindStringSubmatch(strings.ToUpper(strings.TrimSpace(address)))
	if len(matches) != 4 {
		return finsAddress{}, fmt.Errorf("invalid FINS address %q", address)
	}
	word, err := strconv.ParseUint(matches[2], 10, 16)
	if err != nil {
		return finsAddress{}, fmt.Errorf("invalid FINS address %q: %w", address, err)
	}
	wordAreas := map[string]byte{"D": 0x82, "W": 0xB1, "CIO": 0xB0, "H": 0xB2}
	bitAreas := map[string]byte{"D": 0x02, "W": 0x31, "CIO": 0x30, "H": 0x32}
	result := finsAddress{area: wordAreas[matches[1]], word: uint16(word)}
	if matches[3] != "" {
		bit, parseErr := strconv.ParseUint(matches[3], 10, 8)
		if parseErr != nil || bit > 15 {
			return finsAddress{}, fmt.Errorf("invalid FINS bit address %q", address)
		}
		result.area, result.bit, result.isBit = bitAreas[matches[1]], byte(bit), true
	}
	return result, nil
}

type finsDriver struct {
	channel       Channel
	tags          []Tag
	publish       func(Sample)
	setStatus     func(ChannelStatus)
	skipHandshake bool
	clientNode    byte
	serverNode    byte
	mu            sync.Mutex
	conn          net.Conn
	cancel        context.CancelFunc
	done          chan struct{}
	sid           byte
}

func newFinsDriver(channel Channel, tags []Tag, publish func(Sample), setStatus func(ChannelStatus)) Driver {
	skipHandshake := false
	clientNode := byte(1)
	serverNode := byte(1)
	if channel.Params != nil {
		if v, ok := channel.Params["skipHandshake"].(bool); ok {
			skipHandshake = v
		}
		if v, ok := parseParamByte(channel.Params["sourceNode"]); ok && v > 0 {
			clientNode = v
		}
		if v, ok := parseParamByte(channel.Params["destNode"]); ok && v > 0 {
			serverNode = v
		}
	}
	return &finsDriver{
		channel:       channel,
		tags:          tags,
		publish:       publish,
		setStatus:     setStatus,
		skipHandshake: skipHandshake,
		clientNode:    clientNode,
		serverNode:    serverNode,
	}
}

func parseParamByte(v any) (byte, bool) {
	switch n := v.(type) {
	case int:
		if n >= 0 && n <= 255 {
			return byte(n), true
		}
	case float64:
		if n >= 0 && n <= 255 {
			return byte(n), true
		}
	}
	return 0, false
}

func (d *finsDriver) Start(parent context.Context) error {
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

func (d *finsDriver) Stop(ctx context.Context) error {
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

func (d *finsDriver) Read(ctx context.Context, tags []Tag) ([]Sample, error) {
	result := make([]Sample, 0, len(tags))
	var firstErr error
	good := 0
	for _, tag := range tags {
		value, err := d.readTag(ctx, tag)
		now := time.Now().UnixMilli()
		if err != nil {
			var endErr *finsEndCodeError
			if errors.As(err, &endErr) {
				result = append(result, Sample{TagID: tag.ID, Quality: QualityBad, SampledAt: now, ReceivedAt: now})
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if good == 0 && len(result) == 0 {
				return nil, fmt.Errorf("FINS read %s: %w", tag.Address, err)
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

func (d *finsDriver) Write(ctx context.Context, tag Tag, value Value) error {
	address, err := parseFINSAddress(tag.Address)
	if err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.ensureConnectedLocked(ctx); err != nil {
		return err
	}
	var frame []byte
	if address.isBit {
		if value.Bool == nil {
			return fmt.Errorf("FINS bit write requires bool value")
		}
		frame = finsWriteBitNodes(address, *value.Bool, d.serverNode, d.clientNode)
	} else {
		if value.Number == nil {
			return fmt.Errorf("FINS numeric write requires numeric value")
		}
		words, err := encodeFINSWords(tag.DataType, *value.Number)
		if err != nil {
			return err
		}
		frame = finsWriteWordsNodes(address, words, d.serverNode, d.clientNode)
	}
	_, err = d.transceiveLocked(ctx, frame)
	if err != nil {
		var endErr *finsEndCodeError
		if !errors.As(err, &endErr) {
			d.closeLocked()
		}
	}
	return err
}

func (d *finsDriver) Test(ctx context.Context, tags []Tag) error {
	if len(tags) == 0 {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.ensureConnectedLocked(ctx)
	}
	_, err := d.readTag(ctx, tags[0])
	return err
}

func (d *finsDriver) readTag(ctx context.Context, tag Tag) (Value, error) {
	address, err := parseFINSAddress(tag.Address)
	if err != nil {
		return Value{}, err
	}
	count := uint16(1)
	if tag.DataType == "Float" || tag.DataType == "Int32" {
		count = 2
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.ensureConnectedLocked(ctx); err != nil {
		return Value{}, err
	}
	var frame []byte
	if address.isBit {
		frame = finsReadBitNodes(address, d.serverNode, d.clientNode)
	} else {
		frame = finsReadWordsNodes(address, count, d.serverNode, d.clientNode)
	}
	data, err := d.transceiveLocked(ctx, frame)
	if err != nil {
		var endErr *finsEndCodeError
		if !errors.As(err, &endErr) {
			d.closeLocked()
		}
		return Value{}, err
	}
	value, err := decodeFINSValue(data, tag.DataType, address.isBit)
	if err != nil {
		return Value{}, fmt.Errorf("FINS response for %s has %d data bytes: %w", tag.Address, len(data), err)
	}
	return value, nil
}

func (d *finsDriver) ensureConnectedLocked(ctx context.Context) error {
	if d.conn != nil {
		return nil
	}
	timeout := 4 * time.Second
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < timeout {
		timeout = time.Until(deadline)
	}
	conn, err := dialCaptured(d.channel.ID, "tcp", net.JoinHostPort(d.channel.Host, strconv.Itoa(d.channel.Port)), timeout)
	if err != nil {
		return fmt.Errorf("FINS connect %s:%d: %w", d.channel.Host, d.channel.Port, err)
	}
	d.conn = conn
	if !d.skipHandshake {
		if err := d.handshakeLocked(ctx); err != nil {
			d.closeLocked()
			return err
		}
	}
	return nil
}

// handshakeLocked executes the standard FINS/TCP node address exchange (cmd 0x00000000 -> 0x00000001)
// required by real Omron CJ2/NJ/NX PLCs to negotiate client (SA1) and server (DA1) node addresses.
func (d *finsDriver) handshakeLocked(ctx context.Context) error {
	req := make([]byte, 20)
	copy(req[:4], []byte("FINS"))
	binary.BigEndian.PutUint32(req[4:8], 12)
	binary.BigEndian.PutUint32(req[8:12], 0x00000000) // FINS/TCP node address data send
	binary.BigEndian.PutUint32(req[12:16], 0)
	binary.BigEndian.PutUint32(req[16:20], 0) // 0 = request auto-assigned client node

	deadline := time.Now().Add(4 * time.Second)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := d.conn.SetDeadline(deadline); err != nil {
		return err
	}
	if _, err := d.conn.Write(req); err != nil {
		return fmt.Errorf("FINS handshake write: %w", err)
	}
	resp := make([]byte, 24)
	if _, err := io.ReadFull(d.conn, resp); err != nil {
		return fmt.Errorf("FINS handshake read: %w", err)
	}
	if string(resp[:4]) != "FINS" {
		return fmt.Errorf("FINS handshake invalid header")
	}
	cmd := binary.BigEndian.Uint32(resp[8:12])
	errCode := binary.BigEndian.Uint32(resp[12:16])
	if cmd != 0x00000001 || errCode != 0 {
		return fmt.Errorf("FINS handshake rejected cmd=0x%08x err=0x%08x", cmd, errCode)
	}
	clientNode := byte(binary.BigEndian.Uint32(resp[16:20]))
	serverNode := byte(binary.BigEndian.Uint32(resp[20:24]))
	if clientNode != 0 {
		d.clientNode = clientNode
	}
	if serverNode != 0 {
		d.serverNode = serverNode
	}
	return nil
}

func (d *finsDriver) transceiveLocked(ctx context.Context, frame []byte) ([]byte, error) {
	if d.conn == nil {
		return nil, fmt.Errorf("FINS not connected")
	}
	d.sid++
	if d.sid == 0 {
		d.sid = 1
	}
	// The FINS header starts after the 8-byte TCP command/error prefix.
	// SID is the last byte of that 10-byte header: 8 + 8 + 9 = 25.
	frame[25] = d.sid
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
	header := make([]byte, 8)
	if _, err := io.ReadFull(d.conn, header); err != nil {
		return nil, err
	}
	if string(header[:4]) != "FINS" {
		return nil, fmt.Errorf("invalid FINS/TCP response header")
	}
	length := int(binary.BigEndian.Uint32(header[4:8]))
	if length < 14 || length > 8192 {
		return nil, fmt.Errorf("invalid FINS/TCP response length %d", length)
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(d.conn, body); err != nil {
		return nil, err
	}
	if len(body) < 22 || binary.BigEndian.Uint32(body[4:8]) != 0 || binary.BigEndian.Uint16(body[20:22]) != 0 {
		if len(body) >= 8 && binary.BigEndian.Uint32(body[4:8]) != 0 {
			return nil, fmt.Errorf("FINS/TCP error 0x%08x", binary.BigEndian.Uint32(body[4:8]))
		}
		if len(body) >= 22 {
			return nil, &finsEndCodeError{code: binary.BigEndian.Uint16(body[20:22])}
		}
		return nil, io.ErrUnexpectedEOF
	}
	return body[22:], nil
}

func (d *finsDriver) closeLocked() {
	if d.conn != nil {
		_ = d.conn.Close()
		d.conn = nil
	}
}

func finsWrap(payload []byte) []byte {
	header := make([]byte, 8)
	copy(header[:4], []byte("FINS"))
	binary.BigEndian.PutUint32(header[4:8], uint32(8+len(payload)))
	body := make([]byte, 8, 8+len(payload))
	binary.BigEndian.PutUint32(body[0:4], 0x00000002)
	binary.BigEndian.PutUint32(body[4:8], 0x00000000)
	return append(append(header, body...), payload...)
}

func finsHeader() []byte {
	return finsHeaderNodes(0x01, 0x01)
}

func finsHeaderNodes(da1, sa1 byte) []byte {
	return []byte{0x80, 0x00, 0x02, 0x00, da1, 0x00, 0x00, sa1, 0x00, 0x00}
}

func finsAddressBytes(address finsAddress) []byte {
	result := make([]byte, 3)
	binary.BigEndian.PutUint16(result[0:2], address.word)
	if address.isBit {
		result[2] = address.bit
	}
	return result
}

func finsReadWords(address finsAddress, count uint16) []byte {
	return finsReadWordsNodes(address, count, 0x01, 0x01)
}

func finsReadWordsNodes(address finsAddress, count uint16, da1, sa1 byte) []byte {
	payload := append(finsHeaderNodes(da1, sa1), 0x01, 0x01, address.area)
	payload = append(payload, finsAddressBytes(address)...)
	countBytes := make([]byte, 2)
	binary.BigEndian.PutUint16(countBytes, count)
	return finsWrap(append(payload, countBytes...))
}

func finsReadBitNodes(address finsAddress, da1, sa1 byte) []byte {
	payload := append(finsHeaderNodes(da1, sa1), 0x01, 0x01, address.area)
	payload = append(payload, finsAddressBytes(address)...)
	return finsWrap(append(payload, 0x00, 0x01))
}

func finsWriteWordsNodes(address finsAddress, words []uint16, da1, sa1 byte) []byte {
	payload := append(finsHeaderNodes(da1, sa1), 0x01, 0x02, address.area)
	payload = append(payload, finsAddressBytes(address)...)
	countBytes := make([]byte, 2)
	binary.BigEndian.PutUint16(countBytes, uint16(len(words)))
	payload = append(payload, countBytes...)
	for _, word := range words {
		value := make([]byte, 2)
		binary.BigEndian.PutUint16(value, word)
		payload = append(payload, value...)
	}
	return finsWrap(payload)
}

func finsWriteBitNodes(address finsAddress, value bool, da1, sa1 byte) []byte {
	payload := append(finsHeaderNodes(da1, sa1), 0x01, 0x02, address.area)
	payload = append(payload, finsAddressBytes(address)...)
	payload = append(payload, 0x00, 0x01)
	if value {
		payload = append(payload, 0x01)
	} else {
		payload = append(payload, 0x00)
	}
	return finsWrap(payload)
}

func encodeFINSWords(dataType string, value float64) ([]uint16, error) {
	switch dataType {
	case "Float":
		bits := math.Float32bits(float32(value))
		return []uint16{uint16(bits >> 16), uint16(bits)}, nil
	case "Int32":
		bits := uint32(int32(value))
		return []uint16{uint16(bits >> 16), uint16(bits)}, nil
	case "Double":
		return nil, fmt.Errorf("FINS Double writes are not supported")
	default:
		return []uint16{uint16(int16(value))}, nil
	}
}

func decodeFINSValue(data []byte, dataType string, isBit bool) (Value, error) {
	if isBit || dataType == "Bool" {
		if len(data) < 1 {
			return Value{}, io.ErrUnexpectedEOF
		}
		return BoolValue(data[0] != 0), nil
	}
	if len(data) < 2 {
		return Value{}, io.ErrUnexpectedEOF
	}
	if dataType == "Float" || dataType == "Int32" {
		if len(data) < 4 {
			return Value{}, io.ErrUnexpectedEOF
		}
		bits := binary.BigEndian.Uint32(data)
		if dataType == "Float" {
			return NumberValue(float64(math.Float32frombits(bits))), nil
		}
		return NumberValue(float64(int32(bits))), nil
	}
	word := binary.BigEndian.Uint16(data)
	if dataType == "UInt16" {
		return NumberValue(float64(word)), nil
	}
	return NumberValue(float64(int16(word))), nil
}
