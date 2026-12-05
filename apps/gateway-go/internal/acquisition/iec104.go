package acquisition

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	iecStart     = 0x68
	iecMSp       = 1   // Single-point information
	iecMDp       = 3   // Double-point information
	iecMMeNa     = 9   // Measured value, normalized
	iecMMeNb     = 11  // Measured value, scaled
	iecMMeNc     = 13  // Measured value, short float
	iecCSingle   = 45  // Single command (C_SC_NA_1)
	iecCScaled   = 49  // Set-point command, scaled (C_SE_NB_1)
	iecCFloat    = 50  // Set-point command, short float (C_SE_NC_1)
	iecCic       = 100 // Interrogation command
	iecCotAct    = 6
	iecCotInterr = 20

	iecStartDTAct = 0x07
	iecStartDTCon = 0x0B
	iecTestFRAct  = 0x43
	iecTestFRCon  = 0x83
	iecSeqMask    = 0x7FFF
)

type iecPoint struct {
	ioa   uint32
	value Value
	qds   byte
}

type iecFrame struct {
	kind    byte
	sendSeq uint16
	recvSeq uint16
	typeID  byte
	cot     uint16
	common  uint16
	points  []iecPoint
}

type iec104Driver struct {
	channel   Channel
	tags      []Tag
	publish   func(Sample)
	setStatus func(ChannelStatus)

	mu       sync.RWMutex
	writeMu  sync.Mutex
	conn     net.Conn
	latest   map[string]Sample
	sendSeq  uint16
	recvSeq  uint16
	cancel   context.CancelFunc
	done     chan struct{}
}

func newIEC104Driver(channel Channel, tags []Tag, publish func(Sample), setStatus func(ChannelStatus)) Driver {
	return &iec104Driver{channel: channel, tags: tags, publish: publish, setStatus: setStatus, latest: make(map[string]Sample)}
}

func (d *iec104Driver) Start(parent context.Context) error {
	d.mu.Lock()
	if d.cancel != nil {
		d.mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithCancel(parent)
	d.cancel = cancel
	d.done = make(chan struct{})
	d.mu.Unlock()
	go d.loop(ctx)
	return nil
}

func (d *iec104Driver) Stop(ctx context.Context) error {
	d.mu.Lock()
	cancel, done, conn := d.cancel, d.done, d.conn
	d.cancel, d.conn = nil, nil
	d.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	if conn != nil {
		_ = conn.Close()
	}
	select {
	case <-done:
		d.setStatus(ChannelStatus{ID: d.channel.ID, State: "disabled", Detail: "stopped"})
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (d *iec104Driver) Read(ctx context.Context, tags []Tag) ([]Sample, error) {
	d.mu.RLock()
	values := make(map[string]Sample, len(d.latest))
	for id, sample := range d.latest {
		values[id] = sample
	}
	d.mu.RUnlock()
	if len(values) == 0 {
		return nil, fmt.Errorf("IEC104 has not received interrogation data")
	}
	now := time.Now().UnixMilli()
	result := make([]Sample, 0, len(tags))
	for _, tag := range tags {
		if sample, ok := values[tag.ID]; ok {
			sample.ReceivedAt = now
			result = append(result, sample)
		}
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("IEC104 has no values for configured IOA")
	}
	return result, nil
}

func (d *iec104Driver) Write(ctx context.Context, tag Tag, value Value) error {
	ioa, err := parseIECIOA(tag.Address)
	if err != nil {
		return err
	}
	d.mu.RLock()
	conn := d.conn
	d.mu.RUnlock()
	if conn == nil {
		return fmt.Errorf("IEC104 not connected")
	}
	common := d.commonAddress()
	var asdu []byte
	switch tag.DataType {
	case "Bool":
		if value.Bool == nil {
			return fmt.Errorf("IEC104 Bool write requires bool value")
		}
		sco := byte(0)
		if *value.Bool {
			sco = 1
		}
		asdu = []byte{iecCSingle, 1, iecCotAct, 0, byte(common), byte(common >> 8), byte(ioa), byte(ioa >> 8), byte(ioa >> 16), sco}
	case "Int16", "UInt16":
		if value.Number == nil {
			return fmt.Errorf("IEC104 numeric write requires numeric value")
		}
		scaled := uint16(int16(*value.Number))
		asdu = []byte{iecCScaled, 1, iecCotAct, 0, byte(common), byte(common >> 8), byte(ioa), byte(ioa >> 8), byte(ioa >> 16), byte(scaled), byte(scaled >> 8), 0}
	default:
		if value.Number == nil {
			return fmt.Errorf("IEC104 numeric write requires numeric value")
		}
		bits := math.Float32bits(float32(*value.Number))
		asdu = []byte{
			iecCFloat, 1, iecCotAct, 0, byte(common), byte(common >> 8),
			byte(ioa), byte(ioa >> 8), byte(ioa >> 16),
			byte(bits), byte(bits >> 8), byte(bits >> 16), byte(bits >> 24), 0,
		}
	}
	return d.sendIFrame(conn, asdu)
}

func (d *iec104Driver) Test(ctx context.Context, tags []Tag) error {
	address := net.JoinHostPort(d.channel.Host, strconv.Itoa(d.channel.Port))
	timeout := 3 * time.Second
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < timeout {
		timeout = time.Until(deadline)
	}
	conn, err := dialCaptured(d.channel.ID, "tcp", address, timeout)
	if err != nil {
		return fmt.Errorf("IEC104 connect %s: %w", address, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if _, err := conn.Write([]byte{iecStart, 0x04, iecStartDTAct, 0, 0, 0}); err != nil {
		return err
	}
	resp := make([]byte, 6)
	if _, err := conn.Read(resp); err != nil {
		return err
	}
	if resp[0] != iecStart || resp[2] != iecStartDTCon {
		return fmt.Errorf("IEC104 STARTDT not confirmed")
	}
	return nil
}

func (d *iec104Driver) loop(ctx context.Context) {
	defer close(d.done)
	if offset := StartOffsetFromContext(ctx); offset > 0 {
		timer := time.NewTimer(offset)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
	interval := time.Duration(d.channel.PollIntervalMs) * time.Millisecond
	if interval < time.Second {
		interval = time.Second
	}
	failures := 0
	for {
		if ctx.Err() != nil {
			return
		}
		address := net.JoinHostPort(d.channel.Host, strconv.Itoa(d.channel.Port))
		conn, err := dialCaptured(d.channel.ID, "tcp", address, 3*time.Second)
		if err != nil {
			failures++
			d.setStatus(ChannelStatus{ID: d.channel.ID, State: "offline", Detail: "IEC104 connect " + address + ": " + err.Error()})
			timer := time.NewTimer(ComputeBackoff(2*time.Second, failures))
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
				continue
			}
		}
		failures = 0
		d.mu.Lock()
		d.conn = conn
		d.sendSeq, d.recvSeq = 0, 0
		d.mu.Unlock()
		err = d.session(ctx, conn, interval)
		_ = conn.Close()
		d.mu.Lock()
		if d.conn == conn {
			d.conn = nil
		}
		d.mu.Unlock()
		if err != nil && ctx.Err() == nil {
			d.setStatus(ChannelStatus{ID: d.channel.ID, State: "offline", Detail: err.Error()})
		}
	}
}

func (d *iec104Driver) session(ctx context.Context, conn net.Conn, interval time.Duration) error {
	if err := d.writeRaw(conn, []byte{iecStart, 0x04, iecStartDTAct, 0, 0, 0}); err != nil {
		return err
	}
	buf := make([]byte, 0, 4096)
	started := false
	lastInterrogation := time.Time{}
	lastActivity := time.Now()
	const t3Keepalive = 15 * time.Second

	for {
		_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		chunk := make([]byte, 2048)
		n, err := conn.Read(chunk)
		if n > 0 {
			lastActivity = time.Now()
			buf = append(buf, chunk[:n]...)
			frames, rest := splitIECFrames(buf)
			buf = rest
			for _, raw := range frames {
				frame := decodeIECFrame(raw)
				switch frame.kind {
				case iecStartDTCon:
					started = true
					ms := int64(0)
					d.setStatus(ChannelStatus{ID: d.channel.ID, State: "online", Detail: "OK 0ms (STARTDT confirmed)", CycleMs: &ms})
				case iecTestFRAct:
					if werr := d.writeRaw(conn, []byte{iecStart, 0x04, iecTestFRCon, 0, 0, 0}); werr != nil {
						return werr
					}
				case iecTestFRCon:
					// keepalive acknowledged
				case 0x00:
					cycleStart := time.Now()
					d.handleIECData(frame)
					d.mu.Lock()
					d.recvSeq = (frame.sendSeq + 1) & iecSeqMask
					ack := d.recvSeq
					d.mu.Unlock()
					if werr := d.writeRaw(conn, encodeIECSFrame(ack)); werr != nil {
						return werr
					}
					ms := time.Since(cycleStart).Milliseconds()
					d.setStatus(ChannelStatus{ID: d.channel.ID, State: "online", Detail: fmt.Sprintf("OK %dms", ms), CycleMs: &ms})
				}
			}
		}
		if err != nil && !isTimeout(err) {
			return err
		}
		if started && (lastInterrogation.IsZero() || time.Since(lastInterrogation) >= interval) {
			if err := d.sendInterrogation(conn); err != nil {
				return err
			}
			lastInterrogation = time.Now()
		}
		if started && time.Since(lastActivity) >= t3Keepalive {
			if err := d.writeRaw(conn, []byte{iecStart, 0x04, iecTestFRAct, 0, 0, 0}); err != nil {
				return err
			}
			lastActivity = time.Now()
		}
		select {
		case <-ctx.Done():
			return nil
		default:
		}
	}
}

func (d *iec104Driver) writeRaw(conn net.Conn, data []byte) error {
	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	_, err := conn.Write(data)
	return err
}

func (d *iec104Driver) sendIFrame(conn net.Conn, asdu []byte) error {
	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	d.mu.Lock()
	seq, ack := d.sendSeq, d.recvSeq
	d.sendSeq = (d.sendSeq + 1) & iecSeqMask
	d.mu.Unlock()
	frame := encodeIECIFrame(asdu, seq, ack)
	_, err := conn.Write(frame)
	return err
}

func (d *iec104Driver) commonAddress() int {
	common := 1
	if raw, ok := d.channel.Params["commonAddress"]; ok {
		if n, err := strconv.Atoi(fmt.Sprint(raw)); err == nil && n > 0 {
			common = n
		}
	}
	return common
}

func (d *iec104Driver) sendInterrogation(conn net.Conn) error {
	common := d.commonAddress()
	qoi := byte(20)
	asdu := []byte{iecCic, 1, iecCotAct, 0, byte(common), byte(common >> 8), 0, 0, 0, qoi}
	return d.sendIFrame(conn, asdu)
}

func parseIECIOA(address string) (uint32, error) {
	ioa := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(address)), "IOA:")
	n, err := strconv.ParseUint(ioa, 10, 24)
	if err != nil {
		return 0, fmt.Errorf("invalid IEC104 IOA %q: %w", address, err)
	}
	return uint32(n), nil
}

func iecQualityFromQDS(qds byte) Quality {
	if qds&0x80 != 0 { // IV (Invalid)
		return QualityBad
	}
	if qds&0x70 != 0 { // NT / SB / BL
		return QualityUncertain
	}
	return QualityGood
}

func (d *iec104Driver) handleIECData(frame iecFrame) {
	for _, point := range frame.points {
		for _, tag := range d.tags {
			want, err := parseIECIOA(tag.Address)
			if err != nil || want != point.ioa {
				continue
			}
			isBoolType := frame.typeID == iecMSp || frame.typeID == iecMDp
			isNumType := frame.typeID == iecMMeNc || frame.typeID == iecMMeNb || frame.typeID == iecMMeNa
			if (isBoolType && tag.DataType == "Bool") || (isNumType && tag.DataType != "Bool") {
				now := time.Now().UnixMilli()
				sample := Sample{
					TagID:      tag.ID,
					Value:      point.value,
					Quality:    iecQualityFromQDS(point.qds),
					SampledAt:  now,
					ReceivedAt: now,
				}
				d.mu.Lock()
				d.latest[tag.ID] = sample
				d.mu.Unlock()
				d.publish(sample)
			}
		}
	}
}

func isTimeout(err error) bool {
	if e, ok := err.(net.Error); ok {
		return e.Timeout()
	}
	return false
}

func splitIECFrames(buf []byte) ([][]byte, []byte) {
	frames := make([][]byte, 0, 2)
	for len(buf) >= 2 {
		if buf[0] != iecStart {
			buf = buf[1:]
			continue
		}
		length := int(buf[1])
		if len(buf) < length+2 {
			break
		}
		frames = append(frames, append([]byte(nil), buf[:length+2]...))
		buf = buf[length+2:]
	}
	return frames, buf
}

func decodeIECFrame(buf []byte) iecFrame {
	if len(buf) < 6 {
		return iecFrame{kind: 0xff}
	}
	c0 := buf[2]
	if c0&3 == 3 {
		return iecFrame{kind: c0}
	}
	if c0&3 == 1 {
		return iecFrame{kind: 0x01, recvSeq: (uint16(buf[4]>>1) | uint16(buf[5])<<7) & iecSeqMask}
	}
	f := iecFrame{
		kind:    0,
		sendSeq: (uint16(buf[2]>>1) | uint16(buf[3])<<7) & iecSeqMask,
		recvSeq: (uint16(buf[4]>>1) | uint16(buf[5])<<7) & iecSeqMask,
	}
	if len(buf) < 12 {
		return f
	}
	b := buf[6:]
	f.typeID = b[0]
	sq := (b[1] & 0x80) != 0
	count := int(b[1] & 0x7f)
	f.cot = binary.LittleEndian.Uint16(b[2:4])
	f.common = binary.LittleEndian.Uint16(b[4:6])
	o := 6
	var baseIOA uint32
	if sq {
		if o+3 > len(b) {
			return f
		}
		baseIOA = uint32(b[o]) | uint32(b[o+1])<<8 | uint32(b[o+2])<<16
		o += 3
	}
	for i := 0; i < count; i++ {
		var ioa uint32
		if sq {
			ioa = baseIOA + uint32(i)
		} else {
			if o+3 > len(b) {
				break
			}
			ioa = uint32(b[o]) | uint32(b[o+1])<<8 | uint32(b[o+2])<<16
			o += 3
		}
		switch f.typeID {
		case iecMSp:
			if o+1 > len(b) {
				return f
			}
			q := b[o]
			o++
			f.points = append(f.points, iecPoint{ioa: ioa, value: BoolValue(q&1 != 0), qds: q & 0xF0})
		case iecMDp:
			if o+1 > len(b) {
				return f
			}
			q := b[o]
			o++
			f.points = append(f.points, iecPoint{ioa: ioa, value: BoolValue((q & 0x03) == 2), qds: q & 0xF0})
		case iecMMeNa:
			if o+3 > len(b) {
				return f
			}
			raw := int16(binary.LittleEndian.Uint16(b[o : o+2]))
			q := b[o+2]
			o += 3
			f.points = append(f.points, iecPoint{ioa: ioa, value: NumberValue(float64(raw) / 32768.0), qds: q})
		case iecMMeNb:
			if o+3 > len(b) {
				return f
			}
			raw := int16(binary.LittleEndian.Uint16(b[o : o+2]))
			q := b[o+2]
			o += 3
			f.points = append(f.points, iecPoint{ioa: ioa, value: NumberValue(float64(raw)), qds: q})
		case iecMMeNc:
			if o+5 > len(b) {
				return f
			}
			v := math.Float32frombits(binary.LittleEndian.Uint32(b[o : o+4]))
			q := b[o+4]
			o += 5
			f.points = append(f.points, iecPoint{ioa: ioa, value: NumberValue(float64(v)), qds: q})
		default:
			return f
		}
	}
	return f
}

func encodeIECIFrame(asdu []byte, send, recv uint16) []byte {
	send &= iecSeqMask
	recv &= iecSeqMask
	f := make([]byte, len(asdu)+6)
	f[0], f[1] = iecStart, byte(len(asdu)+4)
	f[2], f[3] = byte(send<<1), byte(send>>7)
	f[4], f[5] = byte(recv<<1), byte(recv>>7)
	copy(f[6:], asdu)
	return f
}

func encodeIECSFrame(recv uint16) []byte {
	recv &= iecSeqMask
	return []byte{iecStart, 4, 1, 0, byte(recv << 1), byte(recv >> 7)}
}
