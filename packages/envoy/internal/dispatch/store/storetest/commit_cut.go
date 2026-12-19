package storetest

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// CutAfterCommit opens a pool on database through a TCP proxy. It forwards COMMIT
// but closes the client side before its answer can cross the proxy.
func CutAfterCommit(t testing.TB, database *store.Store) *store.Pool {
	t.Helper()
	front, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for commit cut: %v", err)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	var relays sync.WaitGroup
	stopped := make(chan struct{})
	// A separate connection per accepted socket keeps a pool's cancellations and health checks
	// independent of the transaction whose COMMIT is being cut.
	go func() {
		defer close(stopped)
		for {
			client, err := front.Accept()
			if err != nil {
				return
			}
			relays.Go(func() {
				defer client.Close()
				// The dial target travels in the fixture's configuration, not in the proxy address.
				cfg := database.Pool.Config().ConnConfig
				address := net.JoinHostPort(cfg.Host, strconv.Itoa(int(cfg.Port)))
				server, err := cfg.DialFunc(ctx, "tcp", address)
				if err != nil {
					return
				}
				defer server.Close()
				stop := context.AfterFunc(ctx, func() { _ = client.Close(); _ = server.Close() })
				defer stop()
				relayUntilCommit(client, server)
			})
		}
	}()
	testcleanup.Add(t, func() {
		_ = front.Close()
		cancel()
		<-stopped
		relays.Wait()
	})
	return reopenedPool(t, database.Pool, func(config *pgxpool.Config) {
		config.ConnConfig.TLSConfig, config.ConnConfig.Fallbacks = nil, nil
		config.ConnConfig.DialFunc = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", front.Addr().String())
		}
	})
}

func relayUntilCommit(client, server net.Conn) {
	var answers sync.Mutex
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer client.Close()
		buf := make([]byte, 8192)
		for {
			n, err := server.Read(buf)
			if n != 0 {
				answers.Lock()
				_, writeErr := client.Write(buf[:n])
				answers.Unlock()
				if writeErr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	defer func() { _ = server.Close(); _ = client.Close(); <-done }()
	in := bufio.NewReader(client)
	startup, err := readCommitFrame(in, false)
	if err != nil {
		return
	}
	if _, err := server.Write(startup); err != nil {
		return
	}
	prepared, portals := make(map[string]bool), make(map[string]bool)
	for {
		frame, err := readCommitFrame(in, true)
		if err != nil {
			return
		}
		body := frame[5:]
		var commit bool
		switch frame[0] {
		case 'Q':
			var query pgproto3.Query
			if query.Decode(body) == nil {
				commit = commitText(query.String)
			}
		case 'P':
			var parse pgproto3.Parse
			if parse.Decode(body) == nil {
				prepared[parse.Name] = commitText(parse.Query)
			}
		case 'B':
			var bind pgproto3.Bind
			if bind.Decode(body) == nil {
				portals[bind.DestinationPortal] = prepared[bind.PreparedStatement]
			}
		case 'E':
			var execute pgproto3.Execute
			if execute.Decode(body) == nil {
				commit = portals[execute.Portal]
			}
		}
		if commit {
			answers.Lock()
			_, err := server.Write(frame)
			_ = client.Close()
			answers.Unlock()
			if err == nil && frame[0] == 'E' {
				// The client can no longer send its Sync, so finish the extended exchange here.
				_, _ = server.Write([]byte{'S', 0, 0, 0, 4})
			}
			return
		}
		if _, err := server.Write(frame); err != nil {
			return
		}
	}
}

func commitText(sql string) bool {
	return strings.EqualFold(strings.TrimSuffix(strings.TrimSpace(sql), ";"), "commit")
}

func readCommitFrame(in *bufio.Reader, typed bool) ([]byte, error) {
	offset := 0
	if typed {
		offset = 1
	}
	header, err := in.Peek(4 + offset)
	if err != nil {
		return nil, err
	}
	length := int(binary.BigEndian.Uint32(header[offset:]))
	if length < 4 {
		return nil, io.ErrUnexpectedEOF
	}
	frame := make([]byte, length+offset)
	_, err = io.ReadFull(in, frame)
	return frame, err
}
