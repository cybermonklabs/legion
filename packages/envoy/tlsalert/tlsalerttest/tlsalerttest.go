package tlsalerttest

import (
	"io"
	"net"
	"net/http"
	"testing"
)

func Get(t testing.TB, addr string) error {
	t.Helper()
	response, err := http.Get("https://" + addr + "/")
	if err == nil {
		_ = response.Body.Close()
		t.Fatalf("a GET at %s answered %d; want it to fail", addr, response.StatusCode)
	}
	return err
}

func Remote(t testing.TB) string {
	return serve(t, []byte{0x15, 0x03, 0x03, 0x00, 0x02, 0x02, 0x28})
}

func Local(t testing.TB) string {
	return serve(t, []byte{0x15, 0x03, 0x03, 0x00, 0x03, 0x02, 0x28, 0x00})
}

func serve(t testing.TB, answer []byte) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lis.Close() })
	go func() {
		for {
			conn, err := lis.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				header := make([]byte, 5)
				if _, err := io.ReadFull(conn, header); err != nil {
					return
				}
				if _, err := io.CopyN(io.Discard, conn, int64(header[3])<<8|int64(header[4])); err != nil {
					return
				}
				if _, err := conn.Write(answer); err != nil {
					return
				}
				_, _ = io.Copy(io.Discard, conn)
			}()
		}
	}()
	return lis.Addr().String()
}
