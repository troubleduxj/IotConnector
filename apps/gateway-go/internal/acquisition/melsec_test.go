package acquisition

import (
	"context"
	"encoding/binary"
	"io"
	"math"
	"net"
	"testing"
	"time"
)

func TestParseMCAddressAndDecode(t *testing.T) {
	address, err := parseMCAddress("D100")
	if err != nil || address.device != "D" || address.number != 100 {
		t.Fatalf("unexpected address: %#v %v", address, err)
	}
	// Hex devices X/Y/B/W parse in base-16
	hexAddr, err := parseMCAddress("X1A")
	if err != nil || hexAddr.device != "X" || hexAddr.number != 0x1A {
		t.Fatalf("unexpected hex X address: %#v %v", hexAddr, err)
	}
	wAddr, err := parseMCAddress("W1F")
	if err != nil || wAddr.device != "W" || wAddr.number != 0x1F {
		t.Fatalf("unexpected hex W address: %#v %v", wAddr, err)
	}
	zrAddr, err := parseMCAddress("ZR1024")
	if err != nil || zrAddr.device != "ZR" || zrAddr.number != 1024 {
		t.Fatalf("unexpected ZR address: %#v %v", zrAddr, err)
	}
	if _, err := parseMCAddress("DB100"); err == nil {
		t.Fatal("expected invalid MELSEC address")
	}
	// Default standard Q/FX5U Little-Endian decode: -2 = 0xFFFE -> [0xFE, 0xFF]
	value, err := decodeMCValue([]byte{0xFE, 0xFF}, "Int16")
	if err != nil || value.Number == nil || *value.Number != -2 {
		t.Fatalf("unexpected LE decoded value: %#v %v", value, err)
	}
	// Big-Endian compatibility mode: -2 = [0xFF, 0xFE]
	beValue, err := decodeMCValueWithOrder([]byte{0xFF, 0xFE}, "Int16", true)
	if err != nil || beValue.Number == nil || *beValue.Number != -2 {
		t.Fatalf("unexpected BE decoded value: %#v %v", beValue, err)
	}
	// Bit device nibble encoding (high nibble = 1st bit -> 0x10 or 0x11 => true, 0x01 => false)
	bTrue, err := decodeMCValue([]byte{0x10}, "Bool")
	if err != nil || bTrue.Bool == nil || !*bTrue.Bool {
		t.Fatalf("expected Bool true for 0x10, got %#v %v", bTrue, err)
	}
	// Double (64-bit IEEE-754 LE)
	dblBytes := make([]byte, 8)
	binary.LittleEndian.PutUint64(dblBytes, math.Float64bits(123.456))
	dblVal, err := decodeMCValue(dblBytes, "Double")
	if err != nil || dblVal.Number == nil || *dblVal.Number != 123.456 {
		t.Fatalf("unexpected Double decode: %#v %v", dblVal, err)
	}
}

func TestMelsecDriverReadsAndWritesMC3E(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	serverDone := make(chan error, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			serverDone <- acceptErr
			return
		}
		defer conn.Close()
		for i := 0; i < 3; i++ {
			header := make([]byte, 9)
			if _, err := io.ReadFull(conn, header); err != nil {
				serverDone <- err
				return
			}
			body := make([]byte, int(binary.LittleEndian.Uint16(header[7:9])))
			if _, err := io.ReadFull(conn, body); err != nil {
				serverDone <- err
				return
			}
			var responseData []byte
			switch i {
			case 0:
				// Good read: 42 in Little-Endian = 0x2A, 0x00
				responseData = []byte{0x00, 0x00, 0x2A, 0x00}
			case 1:
				// Per-tag PLC error end code (0xC051) should NOT close connection
				responseData = []byte{0x51, 0xC0}
			case 2:
				// Good write response
				responseData = []byte{0x00, 0x00}
			}
			response := mcHeader(len(responseData))
			response[0] = 0xD0
			response = append(response, responseData...)
			if _, err := conn.Write(response); err != nil {
				serverDone <- err
				return
			}
		}
		serverDone <- nil
	}()

	driver := newMelsecDriver(
		Channel{ID: "mc-1", Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, PollIntervalMs: 1000},
		[]Tag{
			{ID: "tag-1", Address: "D100", DataType: "Int16"},
			{ID: "tag-bad", Address: "D99999", DataType: "Int16"},
		},
		func(Sample) {},
		func(ChannelStatus) {},
	).(*melsecDriver)
	read, err := driver.Read(context.Background(), driver.tags)
	if err != nil {
		t.Fatal(err)
	}
	if len(read) != 2 || read[0].Quality != QualityGood || read[0].Value.Number == nil || *read[0].Value.Number != 42 {
		t.Fatalf("unexpected read[0]: %#v", read)
	}
	if read[1].Quality != QualityBad {
		t.Fatalf("expected bad quality for PLC end-code tag, got %#v", read[1])
	}
	if err := driver.Write(context.Background(), driver.tags[0], NumberValue(7)); err != nil {
		t.Fatal(err)
	}
	_ = driver.Stop(context.Background())
	select {
	case err := <-serverDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("MC server did not receive read and write")
	}
}

func TestMelsecDriverBigEndianCompat(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		header := make([]byte, 9)
		if _, err := io.ReadFull(conn, header); err != nil {
			return
		}
		body := make([]byte, int(binary.LittleEndian.Uint16(header[7:9])))
		if _, err := io.ReadFull(conn, body); err != nil {
			return
		}
		// Big-Endian 42 = 0x00, 0x2A
		responseData := []byte{0x00, 0x00, 0x00, 0x2A}
		response := mcHeader(len(responseData))
		response[0] = 0xD0
		_, _ = conn.Write(append(response, responseData...))
	}()

	driver := newMelsecDriver(
		Channel{
			ID: "mc-be", Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port,
			Params: map[string]any{"byteOrder": "big"},
		},
		[]Tag{{ID: "tag-1", Address: "D100", DataType: "Int16"}},
		func(Sample) {},
		func(ChannelStatus) {},
	).(*melsecDriver)
	read, err := driver.Read(context.Background(), driver.tags)
	if err != nil {
		t.Fatal(err)
	}
	if len(read) != 1 || read[0].Value.Number == nil || *read[0].Value.Number != 42 {
		t.Fatalf("unexpected big-endian read: %#v", read)
	}
	_ = driver.Stop(context.Background())
}
