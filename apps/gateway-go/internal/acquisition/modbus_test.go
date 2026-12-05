package acquisition

import (
	"context"
	"encoding/binary"
	"io"
	"math"
	"net"
	"sync/atomic"
	"testing"
)

func TestParseModbusAddress(t *testing.T) {
	tests := []struct {
		address  string
		function byte
		offset   uint16
	}{
		{"00001", 1, 0},
		{"10001", 2, 0},
		{"30011", 4, 10},
		{"40001", 3, 0},
		{"40125", 3, 124},
		{"400001", 3, 0},
		{"410001", 3, 10000},
	}
	for _, test := range tests {
		got, err := parseModbusAddress(test.address)
		if err != nil {
			t.Fatalf("parse %s: %v", test.address, err)
		}
		if got.function != test.function || got.offset != test.offset {
			t.Fatalf("parse %s = %#v, want function=%d offset=%d", test.address, got, test.function, test.offset)
		}
	}
	if _, err := parseModbusAddress("DB1.Real0"); err == nil {
		t.Fatal("expected invalid address error")
	}
}

func TestDecodeModbusValues(t *testing.T) {
	got, err := decodeModbusValue([]byte{0x04, 0xD2}, "Int16", "CDAB")
	if err != nil || got.Number == nil || *got.Number != 1234 {
		t.Fatalf("Int16 decode: %#v, %v", got, err)
	}
	// Logical 12.5 = 0x41480000, wire order CDAB is 00 00 41 48.
	got, err = decodeModbusValue([]byte{0x00, 0x00, 0x41, 0x48}, "Float", "CDAB")
	if err != nil || got.Number == nil || *got.Number != 12.5 {
		t.Fatalf("Float decode: %#v, %v", got, err)
	}
	got, err = decodeModbusValue([]byte{0, 1}, "Bool", "ABCD")
	if err != nil || got.Bool == nil || !*got.Bool {
		t.Fatalf("Bool decode: %#v, %v", got, err)
	}
	// FC01/FC02 coils & discrete inputs return a single byte.
	got, err = decodeModbusValue([]byte{0x01}, "Bool", "ABCD")
	if err != nil || got.Bool == nil || !*got.Bool {
		t.Fatalf("1-byte coil true decode: %#v, %v", got, err)
	}
	got, err = decodeModbusValue([]byte{0x00}, "Bool", "ABCD")
	if err != nil || got.Bool == nil || *got.Bool {
		t.Fatalf("1-byte coil false decode: %#v, %v", got, err)
	}
}

func TestModbusCoilAndExceptionKeepConnectionAlive(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var accepted atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			go func(c net.Conn) {
				defer c.Close()
				for {
					req := make([]byte, 12)
					if _, err := io.ReadFull(c, req); err != nil {
						return
					}
					fn := req[7]
					offset := binary.BigEndian.Uint16(req[8:10])
					if offset == 99 {
						// Modbus exception (Illegal Data Address = 0x02)
						resp := []byte{req[0], req[1], 0, 0, 0, 3, req[6], fn | 0x80, 0x02}
						_, _ = c.Write(resp)
						continue
					}
					if fn == 1 || fn == 2 {
						// 1-byte coil/discrete payload
						resp := []byte{req[0], req[1], 0, 0, 0, 4, req[6], fn, 1, 0x01}
						_, _ = c.Write(resp)
						continue
					}
					resp := []byte{req[0], req[1], 0, 0, 0, 5, req[6], fn, 2, 0x00, 0x2A}
					_, _ = c.Write(resp)
				}
			}(conn)
		}
	}()

	addr := ln.Addr().(*net.TCPAddr)
	driver := newModbusDriver(
		Channel{ID: "mb-t", Host: "127.0.0.1", Port: addr.Port, PollIntervalMs: 1000, Params: map[string]any{"unitId": 1}},
		nil, func(Sample) {}, func(ChannelStatus) {},
	)
	defer driver.Stop(context.Background())

	samples, err := driver.Read(context.Background(), []Tag{
		{ID: "t-bad", Address: "40100", DataType: "Int16"},  // triggers exception
		{ID: "t-coil", Address: "00001", DataType: "Bool"},  // 1-byte FC01
		{ID: "t-di", Address: "10001", DataType: "Bool"},    // 1-byte FC02
		{ID: "t-hr", Address: "40001", DataType: "Int16"},   // holding register
	})
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	if len(samples) != 4 {
		t.Fatalf("len(samples)=%d, want 4", len(samples))
	}
	if samples[0].Quality != QualityBad {
		t.Fatalf("expected bad quality for exception tag, got %#v", samples[0])
	}
	if samples[1].Quality != QualityGood || samples[1].Value.Bool == nil || !*samples[1].Value.Bool {
		t.Fatalf("FC01 coil sample unexpected: %#v", samples[1])
	}
	if samples[2].Quality != QualityGood || samples[2].Value.Bool == nil || !*samples[2].Value.Bool {
		t.Fatalf("FC02 discrete input sample unexpected: %#v", samples[2])
	}
	if samples[3].Quality != QualityGood || samples[3].Value.Number == nil || *samples[3].Value.Number != 42 {
		t.Fatalf("FC03 register sample unexpected: %#v", samples[3])
	}
	if got := accepted.Load(); got != 1 {
		t.Fatalf("expected connection to remain open across Modbus exception, accepted=%d", got)
	}
}

func TestWireBytesMatchesDecodeOrder(t *testing.T) {
	logical := []byte{0x41, 0x48, 0x00, 0x00} // Float32 12.5
	for _, order := range []string{"ABCD", "CDAB", "BADC", "DCBA"} {
		wire := wireBytes(logical, order)
		decoded := logicalBytes(wire, order)
		for i := range logical {
			if decoded[i] != logical[i] {
				t.Fatalf("order %s round trip = %x, want %x", order, decoded, logical)
			}
		}
	}
}

func TestModbusDoubleAndContiguousBatchCoalescing(t *testing.T) {
	// Double 4-register decode
	dblBuf := make([]byte, 8)
	binary.BigEndian.PutUint64(dblBuf, math.Float64bits(9876.54321))
	got, err := decodeModbusValue(dblBuf, "Double", "ABCD")
	if err != nil || got.Number == nil || *got.Number != 9876.54321 {
		t.Fatalf("Double decode: %#v %v", got, err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var requestCount atomic.Int32
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			req := make([]byte, 12)
			if _, err := io.ReadFull(conn, req); err != nil {
				return
			}
			requestCount.Add(1)
			fn := req[7]
			start := binary.BigEndian.Uint16(req[8:10])
			qty := binary.BigEndian.Uint16(req[10:12])
			payload := make([]byte, int(qty)*2)
			for i := uint16(0); i < qty; i++ {
				binary.BigEndian.PutUint16(payload[int(i)*2:], 100+start+i)
			}
			resp := make([]byte, 9+len(payload))
			resp[0], resp[1] = req[0], req[1]
			binary.BigEndian.PutUint16(resp[4:6], uint16(3+len(payload)))
			resp[6] = req[6]
			resp[7] = fn
			resp[8] = byte(len(payload))
			copy(resp[9:], payload)
			_, _ = conn.Write(resp)
		}
	}()

	driver := newModbusDriver(
		Channel{ID: "mb-batch", Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, Params: map[string]any{"unitId": 1}},
		nil, func(Sample) {}, func(ChannelStatus) {},
	)
	defer driver.Stop(context.Background())

	samples, err := driver.Read(context.Background(), []Tag{
		{ID: "t1", Address: "40001", DataType: "UInt16"},
		{ID: "t2", Address: "40002", DataType: "UInt16"},
		{ID: "t3", Address: "40005", DataType: "UInt16"}, // gap=2 <= maxGap(8), coalesced!
	})
	if err != nil {
		t.Fatalf("batch read failed: %v", err)
	}
	if len(samples) != 3 || *samples[0].Value.Number != 100 || *samples[1].Value.Number != 101 || *samples[2].Value.Number != 104 {
		t.Fatalf("unexpected batch samples: %#v", samples)
	}
	if gotReqs := requestCount.Load(); gotReqs != 1 {
		t.Fatalf("expected 1 coalesced Modbus TCP request for 3 nearby registers, got %d", gotReqs)
	}
}
