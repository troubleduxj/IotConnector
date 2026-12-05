package acquisition

import (
	"context"
	"io"
	"net"
	"testing"
	"time"
)

func TestIEC104InterrogationFrameRoundTrip(t *testing.T) {
	asdu := []byte{iecCic, 1, iecCotAct, 0, 1, 0, 0, 0, 0, 20}
	frame := encodeIECIFrame(asdu, 3, 7)
	decoded := decodeIECFrame(frame)
	if decoded.kind != 0 || decoded.sendSeq != 3 || decoded.recvSeq != 7 {
		t.Fatalf("unexpected APCI decode: %+v", decoded)
	}
	if decoded.typeID != iecCic || decoded.cot != iecCotAct {
		t.Fatalf("unexpected ASDU decode: %+v", decoded)
	}
	// 15-bit sequence wrap check (32767 -> 0)
	wrapped := decodeIECFrame(encodeIECIFrame(asdu, 32767, 32767))
	if wrapped.sendSeq != 32767 || wrapped.recvSeq != 32767 {
		t.Fatalf("15-bit max seq decode failed: %+v", wrapped)
	}
	if (wrapped.sendSeq+1)&iecSeqMask != 0 {
		t.Fatalf("expected 15-bit sequence wrap to 0")
	}
}

func TestIEC104MeasurementAndStatusDecode(t *testing.T) {
	asdu := []byte{iecMMeNc, 1, iecCotInterr, 0, 1, 0, 42, 0, 0, 0x00, 0x00, 0x20, 0x41, 0}
	frame := decodeIECFrame(encodeIECIFrame(asdu, 1, 0))
	if len(frame.points) != 1 || frame.points[0].ioa != 42 {
		t.Fatalf("unexpected measurement points: %+v", frame.points)
	}
	if frame.points[0].value.Number == nil || *frame.points[0].value.Number != 10 {
		t.Fatalf("unexpected measurement value: %+v", frame.points[0].value)
	}
	if got := iecQualityFromQDS(frame.points[0].qds); got != QualityGood {
		t.Fatalf("expected QualityGood, got %s", got)
	}
}

func TestIEC104SequentialSQ1AndQualityMapping(t *testing.T) {
	// Type 13 (Short Float), SQ=1 (0x80) | count=2 => VSQ=0x82, base IOA=100
	// Point 0 (IOA 100): 10.0 with QDS=0x80 (IV -> QualityBad)
	// Point 1 (IOA 101): 20.0 with QDS=0x40 (NT -> QualityUncertain)
	asdu := []byte{
		iecMMeNc, 0x82, iecCotInterr, 0, 1, 0,
		100, 0, 0, // base IOA = 100
		0x00, 0x00, 0x20, 0x41, 0x80, // 10.0, IV
		0x00, 0x00, 0xA0, 0x41, 0x40, // 20.0, NT
	}
	frame := decodeIECFrame(encodeIECIFrame(asdu, 2, 0))
	if len(frame.points) != 2 {
		t.Fatalf("expected 2 SQ=1 points, got %d: %+v", len(frame.points), frame.points)
	}
	if frame.points[0].ioa != 100 || iecQualityFromQDS(frame.points[0].qds) != QualityBad || *frame.points[0].value.Number != 10 {
		t.Fatalf("unexpected point[0]: %+v", frame.points[0])
	}
	if frame.points[1].ioa != 101 || iecQualityFromQDS(frame.points[1].qds) != QualityUncertain || *frame.points[1].value.Number != 20 {
		t.Fatalf("unexpected point[1]: %+v", frame.points[1])
	}
}

func TestIEC104TestHandshakeAndWriteCommands(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	receivedWrite := make(chan byte, 16)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				var acc []byte
				buf := make([]byte, 256)
				for {
					n, err := c.Read(buf)
					if err != nil {
						if err != io.EOF {
							return
						}
						return
					}
					acc = append(acc, buf[:n]...)
					frames, rest := splitIECFrames(acc)
					acc = rest
					for _, raw := range frames {
						if len(raw) >= 6 && raw[2] == iecStartDTAct {
							_, _ = c.Write([]byte{iecStart, 0x04, iecStartDTCon, 0, 0, 0})
						} else if len(raw) >= 7 && (raw[2]&0x01) == 0 {
							select {
							case receivedWrite <- raw[6]:
							default:
							}
						}
					}
				}
			}(conn)
		}
	}()

	driver := newIEC104Driver(
		Channel{ID: "iec-1", Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, PollIntervalMs: 5000},
		[]Tag{{ID: "t1", Address: "IOA:1001", DataType: "Bool"}},
		func(Sample) {}, func(ChannelStatus) {},
	).(*iec104Driver)

	if err := driver.Test(context.Background(), driver.tags); err != nil {
		t.Fatalf("IEC104 Test STARTDT failed: %v", err)
	}
	if err := driver.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer driver.Stop(context.Background())

	// Wait briefly for Start to establish TCP session
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		driver.mu.Lock()
		connected := driver.conn != nil
		driver.mu.Unlock()
		if connected {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := driver.Write(context.Background(), Tag{ID: "t1", Address: "IOA:1001", DataType: "Bool"}, BoolValue(true)); err != nil {
		t.Fatalf("IEC104 single command write failed: %v", err)
	}
	// Drain interrogation I-frame if it arrived first, check for type 45 (iecCSingle)
	gotSingle := false
	timeout := time.After(2 * time.Second)
	for !gotSingle {
		select {
		case tid := <-receivedWrite:
			if tid == iecCSingle {
				gotSingle = true
			}
		case <-timeout:
			t.Fatal("did not receive IEC104 single command (type 45)")
		}
	}
}
