package api

import (
	"bufio"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCloseAfterDrainWaitsForALateLiveSocketWhoseCloseHandshakeIsHeld(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := register(http.NewServeMux(), t.Context(), Deps{CredentialCheck: time.Hour, LiveSocketClock: clocktest.Held()})
		served.waitBackground()
		serverEnd, clientEnd := net.Pipe()
		defer func() { _ = clientEnd.Close() }()

		request := httptest.NewRequest(http.MethodGet, "/ws/live", nil)
		request.Header.Set("Connection", "Upgrade")
		request.Header.Set("Upgrade", "websocket")
		request.Header.Set("Sec-WebSocket-Version", "13")
		request.Header.Set("Sec-WebSocket-Key", base64.StdEncoding.EncodeToString([]byte("a sixteen-byte k")))
		request = admitCaller(request, resolvedCaller{actor: model.Actor{Kind: "user", ID: "alice"}})
		handler := served.whileCallerResolves(func(*http.Request) error { return nil }, nil, served.serveLiveSocket)
		handled := make(chan struct{})
		go func() {
			defer close(handled)
			handler(pipedUpgrade{ResponseRecorder: httptest.NewRecorder(), conn: serverEnd}, request)
		}()

		type closeFrame struct {
			code int
			err  error
		}
		closing := make(chan closeFrame, 1)
		go func() {
			reader := bufio.NewReader(clientEnd)
			response, err := http.ReadResponse(reader, nil)
			if err != nil {
				closing <- closeFrame{err: err}
				return
			}
			if response.StatusCode != http.StatusSwitchingProtocols {
				closing <- closeFrame{err: fmt.Errorf("the upgrade answered %s", response.Status)}
				return
			}
			var frame [4]byte
			if _, err := io.ReadFull(reader, frame[:]); err != nil {
				closing <- closeFrame{err: err}
				return
			}
			if frame[0] != 0x80|gws.CloseMessage || frame[1] != 2 {
				closing <- closeFrame{err: fmt.Errorf("the socket's first frame began %x, want an unmasked close frame that holds a code alone", frame[:2])}
				return
			}
			closing <- closeFrame{code: int(binary.BigEndian.Uint16(frame[2:]))}
		}()
		if got := testwait.Receive(t, "the close frame of the socket upgraded once socket admission closed", closing); got.err != nil || got.code != gws.CloseServiceRestart {
			t.Fatalf("the socket upgraded once socket admission closed sent close code %d (%v), want %d", got.code, got.err, gws.CloseServiceRestart)
		}

		waited := make(chan struct{})
		go func() {
			defer close(waited)
			served.closeAfterDrain()
		}()
		synctest.Wait()
		select {
		case <-handled:
			t.Fatal("the late socket's handler returned while its client held the close handshake")
		default:
		}
		select {
		case <-waited:
			t.Fatal("closeAfterDrain returned, so shutdown would close the pools, while the late socket's handler held its close handshake and its credential-check loop still ran")
		default:
		}
		if got := served.running()["socket_handlers"]; got != 1 {
			t.Fatalf("Running counts %d socket handlers while the late socket's close handshake is held, want 1", got)
		}
		_ = clientEnd.Close()
		testwait.Receive(t, "the late socket's handler to return once its client closed the connection", handled)
		select {
		case <-waited:
		case <-time.After(time.Second):
			t.Fatal("closeAfterDrain did not return within 1 s after the late socket's handler returned")
		}
	})
}

type pipedUpgrade struct {
	*httptest.ResponseRecorder
	conn net.Conn
}

func (w pipedUpgrade) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.conn, bufio.NewReadWriter(bufio.NewReader(w.conn), bufio.NewWriter(w.conn)), nil
}
