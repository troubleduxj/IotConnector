package acquisition

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"testing"
	"time"
)

func TestCIPSymbolicPathAndTypes(t *testing.T) {
	if cipTypes["UInt16"] != 0xC7 {
		t.Fatalf("UInt16 CIP type = 0x%X, want 0xC7", cipTypes["UInt16"])
	}
	// Struct + array index encoding: A.B[3] -> 0x91 1 'A' 0 | 0x91 1 'B' 0 | 0x28 3
	got := cipSymbolicPath("A.B[3]")
	want := []byte{0x91, 1, 'A', 0, 0x91, 1, 'B', 0, 0x28, 3}
	if !bytes.Equal(got, want) {
		t.Fatalf("cipSymbolicPath(A.B[3]) = %x, want %x", got, want)
	}
	// 16-bit array index > 255 uses 0x29 0x00 <uint16 LE>
	got16 := cipSymbolicPath("Arr[300]")
	want16 := []byte{0x91, 3, 'A', 'r', 'r', 0, 0x29, 0x00, 0x2C, 0x01}
	if !bytes.Equal(got16, want16) {
		t.Fatalf("cipSymbolicPath(Arr[300]) = %x, want %x", got16, want16)
	}
}

func TestCIPSymbolicReadResponse(t *testing.T) {
	// Standard Logix 0xCC reply: [0xCC, 0x00, status, extSize, typeLo, typeHi, value...]
	stdRR := []byte{0xCC, 0x00, 0x00, 0x00, 0xC3, 0x00, 0x2A, 0x00}
	stdBody := make([]byte, 6)
	stdBody = append(stdBody, 0x02, 0x00)
	stdBody = append(stdBody, 0x00, 0x00, 0x00, 0x00)
	stdBody = append(stdBody, 0xB2, 0x00, byte(len(stdRR)), 0x00)
	stdBody = append(stdBody, stdRR...)
	data, typeCode, err := parseCIPReadResponse(enipEncap(0x006F, 123, stdBody))
	if err != nil || typeCode != 0xC3 || len(data) != 2 || binary.LittleEndian.Uint16(data) != 42 {
		t.Fatalf("unexpected standard CIP response: data=%x type=0x%x err=%v", data, typeCode, err)
	}

	// Legacy simulator reply: [0xCC, 0x00, status, extSize, typeByte, lenLo, lenHi, value...]
	rr := []byte{0xCC, 0x00, 0x00, 0x00, 0xC3, 0x02, 0x00, 0x2A, 0x00}
	body := make([]byte, 6)
	body = append(body, 0x02, 0x00)
	body = append(body, 0xA1, 0x00, 0x04, 0x00, 0, 0, 0, 0)
	body = append(body, 0xB1, 0x00, byte(len(rr)), 0x00)
	body = append(body, rr...)
	data, typeCode, err = parseCIPReadResponse(enipEncap(0x006F, 123, body))
	if err != nil || typeCode != 0xC3 || len(data) != 2 || binary.LittleEndian.Uint16(data) != 42 {
		t.Fatalf("unexpected legacy CIP response: data=%x type=0x%x err=%v", data, typeCode, err)
	}
}

func TestEnipDefaultRouteUsesSlotOne(t *testing.T) {
	if got := (&enipDriver{channel: Channel{Params: map[string]any{}}}).slot(); got != 1 {
		t.Fatalf("default EtherNet/IP slot = %d, want 1", got)
	}
	if got := (&enipDriver{channel: Channel{Params: map[string]any{"slot": float64(0)}}}).slot(); got != 0 {
		t.Fatalf("explicit EtherNet/IP slot = %d, want 0", got)
	}
}

func TestEnipDriverStandardUnconnectedSendAndLegacyCompat(t *testing.T) {
	runCase := func(t *testing.T, legacy bool) {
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
			for i := 0; i < 2; i++ {
				header := make([]byte, 24)
				if _, err := io.ReadFull(conn, header); err != nil {
					serverDone <- err
					return
				}
				body := make([]byte, int(binary.LittleEndian.Uint16(header[2:4])))
				if _, err := io.ReadFull(conn, body); err != nil {
					serverDone <- err
					return
				}
				if i == 0 {
					if _, err := conn.Write(enipEncap(0x0065, 123, nil)); err != nil {
						serverDone <- err
						return
					}
					continue
				}
				if !legacy {
					// Verify standard Null Address Item + Unconnected Send 0x52 wrapper
					if len(body) < 17 || body[8] != 0x00 || body[16] != 0x52 {
						serverDone <- fmt.Errorf("expected CIP 0x52 Unconnected Send, got body=%x", body)
						return
					}
					rr := []byte{0xCC, 0x00, 0x00, 0x00, 0xC3, 0x00, 0x2A, 0x00}
					respBody := make([]byte, 6)
					respBody = append(respBody, 0x02, 0x00, 0x00, 0x00, 0x00, 0x00, 0xB2, 0x00, byte(len(rr)), 0x00)
					respBody = append(respBody, rr...)
					if _, err := conn.Write(enipEncap(0x006F, 123, respBody)); err != nil {
						serverDone <- err
						return
					}
				} else {
					rr := []byte{0xCC, 0x00, 0x00, 0x00, 0xC3, 0x02, 0x00, 0x2A, 0x00}
					respBody := make([]byte, 6)
					respBody = append(respBody, 0x02, 0x00, 0xA1, 0x00, 0x04, 0x00, 0, 0, 0, 0, 0xB1, 0x00, byte(len(rr)), 0x00)
					respBody = append(respBody, rr...)
					if _, err := conn.Write(enipEncap(0x006F, 123, respBody)); err != nil {
						serverDone <- err
						return
					}
				}
			}
			serverDone <- nil
		}()

		params := map[string]any{"slot": float64(0)}
		if legacy {
			params["legacyUnconnected"] = true
		}
		driver := newEnipDriver(
			Channel{ID: "enip-1", Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, Params: params},
			[]Tag{{ID: "tag-1", Address: "Line1.Speed", DataType: "Int16"}},
			func(Sample) {}, func(ChannelStatus) {},
		).(*enipDriver)
		read, err := driver.Read(context.Background(), driver.tags)
		if err != nil {
			t.Fatal(err)
		}
		if len(read) != 1 || read[0].Value.Number == nil || *read[0].Value.Number != 42 {
			t.Fatalf("unexpected read: %#v", read)
		}
		_ = driver.Stop(context.Background())
		select {
		case err := <-serverDone:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("EtherNet/IP server did not complete")
		}
	}

	t.Run("standard_0x52", func(t *testing.T) { runCase(t, false) })
	t.Run("legacy_compat", func(t *testing.T) { runCase(t, true) })
}
