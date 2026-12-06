package acquisition

import (
	"context"
	"encoding/binary"
	"io"
	"math"
	"net"
	"sync"
	"testing"
	"time"
)

func TestModbusRTUOverTCPReadWriteBatchAndCRC(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var mu sync.Mutex
	holding := map[uint16]uint16{
		0: 1234, // 40001
		1: 5678, // 40002
	}
	coils := map[uint16]bool{0: false}
	corruptNextCRC := false

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				for {
					hdr := make([]byte, 2)
					if _, err := io.ReadFull(c, hdr); err != nil {
						return
					}
					unitID, fn := hdr[0], hdr[1]
					var reqBody []byte
					switch fn {
					case 1, 2, 3, 4, 5, 6:
						reqBody = make([]byte, 6) // addr(2)+val/cnt(2)+crc(2)
						if _, err := io.ReadFull(c, reqBody); err != nil {
							return
						}
					case 16:
						fixed := make([]byte, 5) // addr(2)+qty(2)+bc(1)
						if _, err := io.ReadFull(c, fixed); err != nil {
							return
						}
						tail := make([]byte, int(fixed[4])+2)
						if _, err := io.ReadFull(c, tail); err != nil {
							return
						}
						reqBody = append(fixed, tail...)
					default:
						return
					}
					fullReq := append(hdr, reqBody...)
					if err := verifyModbusRTUCRC(fullReq); err != nil {
						return
					}

					var respPayload []byte
					mu.Lock()
					switch fn {
					case 3:
						offset := binary.BigEndian.Uint16(reqBody[0:2])
						count := binary.BigEndian.Uint16(reqBody[2:4])
						if offset == 99 {
							// Simulate Illegal Data Address exception (0x02)
							respPayload = []byte{unitID, fn | 0x80, 0x02}
						} else {
							respPayload = make([]byte, 3+int(count)*2)
							respPayload[0] = unitID
							respPayload[1] = fn
							respPayload[2] = byte(count * 2)
							for i := uint16(0); i < count; i++ {
								binary.BigEndian.PutUint16(respPayload[3+int(i)*2:], holding[offset+i])
							}
						}
					case 1:
						offset := binary.BigEndian.Uint16(reqBody[0:2])
						var b byte
						if coils[offset] {
							b = 1
						}
						respPayload = []byte{unitID, 1, 1, b}
					case 5:
						offset := binary.BigEndian.Uint16(reqBody[0:2])
						val := binary.BigEndian.Uint16(reqBody[2:4])
						coils[offset] = val == 0xFF00
						respPayload = append([]byte{unitID, 5}, reqBody[:4]...)
					case 6:
						offset := binary.BigEndian.Uint16(reqBody[0:2])
						val := binary.BigEndian.Uint16(reqBody[2:4])
						holding[offset] = val
						respPayload = append([]byte{unitID, 6}, reqBody[:4]...)
					case 16:
						offset := binary.BigEndian.Uint16(reqBody[0:2])
						qty := binary.BigEndian.Uint16(reqBody[2:4])
						for i := uint16(0); i < qty; i++ {
							holding[offset+i] = binary.BigEndian.Uint16(reqBody[5+int(i)*2:])
						}
						respPayload = append([]byte{unitID, 16}, reqBody[:4]...)
					}
					corrupt := corruptNextCRC
					corruptNextCRC = false
					mu.Unlock()

					crc := modbusCRC16(respPayload)
					if corrupt {
						crc ^= 0xFFFF
					}
					wire := make([]byte, len(respPayload)+2)
					copy(wire, respPayload)
					binary.LittleEndian.PutUint16(wire[len(respPayload):], crc)
					_, _ = c.Write(wire)
				}
			}(conn)
		}
	}()

	addr := ln.Addr().(*net.TCPAddr)
	tags := []Tag{
		{ID: "t1", ChannelID: "ch-rtu", Name: "Reg1", Address: "40001", DataType: "UInt16", Scale: 1},
		{ID: "t2", ChannelID: "ch-rtu", Name: "Reg2", Address: "40002", DataType: "UInt16", Scale: 1},
		{ID: "tbad", ChannelID: "ch-rtu", Name: "BadAddr", Address: "40100", DataType: "UInt16", Scale: 1},
		{ID: "tcoil", ChannelID: "ch-rtu", Name: "Coil1", Address: "00001", DataType: "Bool", Scale: 1},
	}
	drv := newModbusDriver(Channel{
		ID: "ch-rtu", Protocol: "Modbus TCP", Host: "127.0.0.1", Port: addr.Port,
		Enabled: true, PollIntervalMs: 500,
		Params: map[string]any{"framing": "rtu-over-tcp", "slaveId": 7, "byteOrder32": "ABCD"},
	}, tags, func(Sample) {}, func(ChannelStatus) {}).(*modbusDriver)
	defer func() { _ = drv.Stop(context.Background()) }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Batch read + per-tag exception isolation
	samples, err := drv.Read(ctx, tags)
	if err != nil {
		t.Fatalf("RTU over TCP Read failed: %v", err)
	}
	if len(samples) != 4 {
		t.Fatalf("expected 4 samples, got %d", len(samples))
	}
	if samples[0].Quality != QualityGood || *samples[0].Value.Number != 1234 {
		t.Fatalf("t1 = %+v, want 1234 Good", samples[0])
	}
	if samples[1].Quality != QualityGood || *samples[1].Value.Number != 5678 {
		t.Fatalf("t2 = %+v, want 5678 Good", samples[1])
	}
	if samples[2].Quality != QualityBad {
		t.Fatalf("tbad expected QualityBad on exception 0x02, got %+v", samples[2])
	}

	// 2. FC06 single register write + FC05 coil write + FC16 Float write
	if err := drv.Write(ctx, tags[0], NumberValue(4321)); err != nil {
		t.Fatalf("FC06 write failed: %v", err)
	}
	if err := drv.Write(ctx, tags[3], BoolValue(true)); err != nil {
		t.Fatalf("FC05 coil write failed: %v", err)
	}
	floatTag := Tag{ID: "tf", ChannelID: "ch-rtu", Name: "Float1", Address: "40001", DataType: "Float", Scale: 1}
	if err := drv.Write(ctx, floatTag, NumberValue(12.5)); err != nil {
		t.Fatalf("FC16 float write failed: %v", err)
	}
	gotFloat, err := drv.readTag(ctx, floatTag)
	if err != nil || gotFloat.Number == nil || math.Abs(*gotFloat.Number-12.5) > 0.01 {
		t.Fatalf("read back float = %+v, err=%v", gotFloat, err)
	}

	// 3. Corrupted CRC must be detected and rejected!
	mu.Lock()
	corruptNextCRC = true
	mu.Unlock()
	if _, err := drv.readTag(ctx, tags[0]); err == nil {
		t.Fatal("expected CRC mismatch error on corrupted RTU response")
	}
}
