package legionsession

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/legionacp"
)

func TestStandaloneHarnessCreationAttempt(t *testing.T) {
	m := modeltest.New(t)
	h := harnessRig(t, m.URL, "")
	mcpEndpoint := httptest.NewServer(http.NotFoundHandler())
	defer mcpEndpoint.Close()
	open := func(addr, caller string) *ACPClient {
		t.Helper()
		c, err := New(Settings{URL: "tcp://" + addr, TokenFile: caller, MCPURL: mcpEndpoint.URL})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	attemptA, attemptB := uuid.New(), uuid.New()
	dispatch := open(h.addr, h.caller)
	for _, order := range []struct {
		name                      string
		first, second             uuid.UUID
		firstBearer, secondBearer string
	}{
		{"A_then_B", attemptA, attemptB, "first-a", "second-b"},
		{"B_then_A", attemptB, attemptA, "first-b", "second-a"},
	} {
		t.Run(order.name, func(t *testing.T) {
			key := uuid.New()
			var receipts atomic.Int32
			addr := startPeer(t, func(client net.Conn) {
				var d net.Dialer
				upstream, err := d.DialContext(h.ctx, "tcp", h.addr)
				if err != nil {
					t.Error(err)
					return
				}
				defer upstream.Close()
				go func() { _, _ = io.Copy(upstream, client); _ = upstream.Close() }()
				lines := bufio.NewScanner(upstream)
				for lines.Scan() {
					line := lines.Bytes()
					var msg struct{ Result struct{ SessionID string } }
					if json.Unmarshal(line, &msg) == nil && msg.Result.SessionID != "" && receipts.Add(1) == 1 {
						// The gateway already returned its committed session ID. Drop only that response.
						return
					}
					if _, err := client.Write(append(line, '\n')); err != nil {
						return
					}
				}
			})
			proxy := open(addr, h.caller)
			id, err := proxy.Start(h.ctx, StartRequest{Run: key, Definition: shape, Bearer: order.firstBearer, CreationAttempt: order.first})
			if err != nil || receipts.Load() != 2 {
				t.Fatalf("Start did not recover the lost commit response: receipts=%d, error=%v", receipts.Load(), err)
			}
			if again, err := dispatch.Start(h.ctx, StartRequest{Run: key, Definition: shape, Bearer: order.secondBearer, CreationAttempt: order.second}); err != nil || again != id {
				t.Fatalf("different attempt did not resolve the first session: %s, %v", again, err)
			}
			var n int
			var winner uuid.UUID
			var header string
			if err := h.db.QueryRow(h.ctx, `select s.creation_attempt, m.servers->0->'headers'->>'Authorization'
				from sessions s join session_mcp_servers m on m.session=s.id where s.id=$1`, id).Scan(&winner, &header); err != nil {
				t.Fatalf("read committed attempt and header: %v", err)
			}
			if err := h.db.QueryRow(h.ctx, `select count(*) from sessions where parent_id is null and owner='service:dispatch' and create_key=$1`, "run:"+key.String()).Scan(&n); err != nil || n != 1 {
				t.Fatalf("attempt replay created %d roots: %v", n, err)
			}
			if winner != order.first || header != "Bearer "+order.firstBearer {
				t.Fatal("replay replaced the first creation attempt or its credential")
			}
			if got := h.assertOwnerLookup(key, id); got == nil || *got != order.first {
				t.Fatalf("the reader did not recover the winning attempt: %v", got)
			}
		})
	}
	other := open(h.addr, h.otherCaller)
	req := StartRequest{Run: uuid.New(), Definition: shape, Bearer: "other", CreationAttempt: uuid.New()}
	_, err := other.Start(h.ctx, req)
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Code != legionacp.ErrForbidden {
		t.Fatalf("a different caller could set a Dispatch creation attempt: %v", err)
	}
	req.CreationAttempt = uuid.Nil
	if id, err := other.Start(h.ctx, req); err != nil || h.state(other, id).Owner != "service:other" {
		t.Fatalf("omitting the new optional field changed ordinary Start: %v", err)
	}
}
