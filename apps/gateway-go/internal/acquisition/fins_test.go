package acquisition

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"testing"
	"time"
)

func TestParseFINSAddress(t *testing.T) {
	word, err := parseFINSAddress("D100")
	if err != nil || word.area != 0x82 || word.word != 100 || word.isBit {
		t.Fatalf("unexpected word address: %#v %v", word, err)
	}
	bit, err := parseFINSAddress("CIO5.03")
	if err != nil || bit.area != 0x30 || bit.word != 5 || bit.bit != 3 || !bit.isBit {
		t.Fatalf("unexpected CIO bit address: %#v %v", bit, err)
	}
	// Bit addressing supported across D/W/H areas too
	dBit, err := parseFINSAddress("D100.1")
	if err != nil || dBit.area != 0x02 || dBit.word != 100 || dBit.bit != 1 || !dBit.isBit {
		t.Fatalf("unexpected D bit address: %#v %v", dBit, err)
	}
	wBit, err := parseFINSAddress("W20.15")
	if err != nil || wBit.area != 0x31 || wBit.word != 20 || wBit.bit != 15 || !wBit.isBit {
		t.Fatalf("unexpected W bit address: %#v %v", wBit, err)
	}
	if _, err := parseFINSAddress("D100.16"); err == nil {
		t.Fatal("expected out-of-range bit 16 to fail")
	}
}

func TestFinsTCPFrameLayout(t *testing.T) {
	address, _ := parseFINSAddress("D0")
	frame := finsReadWords(address, 1)
	// Standard FINS/TCP Memory Area Read = 8(FINS/TCP hdr) + 8(cmd/err) + 10(FINS hdr) + 2(01 01) + 1(area) + 3(addr+bit) + 2(count) = 34 bytes
	if len(frame) != 34 || string(frame[:4]) != "FINS" {
		t.Fatalf("unexpected FINS frame length/header: len=%d frame=%x", len(frame), frame)
	}
	if frame[8] != 0 || frame[9] != 0 || frame[10] != 0 || frame[11] != 2 || frame[12] != 0 || frame[13] != 0 || frame[14] != 0 || frame[15] != 0 {
		t.Fatalf("unexpected FINS/TCP command prefix: %x", frame[8:16])
	}
	if frame[32] != 0 || frame[33] != 1 {
		t.Fatalf("unexpected word count: %x", frame[32:34])
	}
}

func TestFinsDriverHandshakeReadsAndWrites(t *testing.T) {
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

		// 1. Expect standard FINS/TCP node handshake (20 bytes, cmd 0x00000000)
		hsReq := make([]byte, 20)
		if _, err := io.ReadFull(conn, hsReq); err != nil {
			serverDone <- err
			return
		}
		if string(hsReq[:4]) != "FINS" || binary.BigEndian.Uint32(hsReq[8:12]) != 0x00000000 {
			serverDone <- fmt.Errorf("expected FINS handshake cmd 0x00000000, got %x", hsReq)
			return
		}
		hsResp := make([]byte, 24)
		copy(hsResp[:4], []byte("FINS"))
		binary.BigEndian.PutUint32(hsResp[4:8], 16)
		binary.BigEndian.PutUint32(hsResp[8:12], 0x00000001)
		binary.BigEndian.PutUint32(hsResp[12:16], 0)
		binary.BigEndian.PutUint32(hsResp[16:20], 0x11) // client node SA1
		binary.BigEndian.PutUint32(hsResp[20:24], 0x22) // server node DA1
		if _, err := conn.Write(hsResp); err != nil {
			serverDone <- err
			return
		}

		// 2. Expect 2 FINS frames (read + write), verifying negotiated DA1/SA1
		for i := 0; i < 2; i++ {
			header := make([]byte, 8)
			if _, err := io.ReadFull(conn, header); err != nil {
				serverDone <- err
				return
			}
			payload := make([]byte, int(binary.BigEndian.Uint32(header[4:8])))
			if _, err := io.ReadFull(conn, payload); err != nil {
				serverDone <- err
				return
			}
			// FINS header begins at payload[8]: DA1=payload[12], SA1=payload[15]
			if payload[12] != 0x22 || payload[15] != 0x11 {
				serverDone <- fmt.Errorf("unexpected FINS negotiated nodes DA1=0x%02x SA1=0x%02x", payload[12], payload[15])
				return
			}
			responseData := []byte{0x00, 0x00, 0x00, 0x00}
			if i == 0 {
				responseData[3] = 0x2A
			}
			responsePayload := append([]byte{0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00, 0x00}, finsHeaderNodes(0x11, 0x22)...)
			responsePayload = append(responsePayload, 0x01, 0x01)
			responsePayload = append(responsePayload, responseData...)
			response := make([]byte, 8)
			copy(response[:4], []byte("FINS"))
			binary.BigEndian.PutUint32(response[4:8], uint32(len(responsePayload)))
			response = append(response, responsePayload...)
			if _, err := conn.Write(response); err != nil {
				serverDone <- err
				return
			}
		}
		serverDone <- nil
	}()

	driver := newFinsDriver(
		Channel{ID: "fins-1", Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, PollIntervalMs: 1000},
		[]Tag{{ID: "tag-1", Address: "D100", DataType: "Int16"}},
		func(Sample) {},
		func(ChannelStatus) {},
	).(*finsDriver)
	read, err := driver.Read(context.Background(), driver.tags)
	if err != nil {
		t.Fatal(err)
	}
	if len(read) != 1 || read[0].Value.Number == nil || *read[0].Value.Number != 42 {
		t.Fatalf("unexpected read: %#v", read)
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
		t.Fatal("FINS server did not receive handshake, read, and write")
	}
}

func TestFinsDriverSkipHandshakeCompat(t *testing.T) {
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
		header := make([]byte, 8)
		if _, err := io.ReadFull(conn, header); err != nil {
			return
		}
		payload := make([]byte, int(binary.BigEndian.Uint32(header[4:8])))
		if _, err := io.ReadFull(conn, payload); err != nil {
			return
		}
		responsePayload := append([]byte{0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00, 0x00}, finsHeader()...)
		responsePayload = append(responsePayload, 0x01, 0x01, 0x00, 0x00, 0x00, 0x2A)
		response := make([]byte, 8)
		copy(response[:4], []byte("FINS"))
		binary.BigEndian.PutUint32(response[4:8], uint32(len(responsePayload)))
		_, _ = conn.Write(append(response, responsePayload...))
	}()

	driver := newFinsDriver(
		Channel{
			ID: "fins-compat", Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port,
			Params: map[string]any{"skipHandshake": true},
		},
		[]Tag{{ID: "tag-1", Address: "D100", DataType: "Int16"}},
		func(Sample) {},
		func(ChannelStatus) {},
	).(*finsDriver)
	read, err := driver.Read(context.Background(), driver.tags)
	if err != nil {
		t.Fatal(err)
	}
	if len(read) != 1 || read[0].Value.Number == nil || *read[0].Value.Number != 42 {
		t.Fatalf("unexpected skipHandshake read: %#v", read)
	}
	_ = driver.Stop(context.Background())
}
