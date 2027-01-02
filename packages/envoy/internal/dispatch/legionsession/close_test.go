package legionsession

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/legionacp"
)

func TestStandaloneHarnessCloseRetriesCommittedRequest(t *testing.T) {
	model := modeltest.New(t)
	h := harnessRig(t, model.URL, "")
	open := func(addr, caller string) *ACPClient {
		t.Helper()
		c, err := New(Settings{URL: "tcp://" + addr, TokenFile: caller})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	dispatch := open(h.addr, h.caller)
	run := uuid.New()
	sid, err := dispatch.Start(h.ctx, StartRequest{Run: run, Definition: shape})
	if err != nil {
		t.Fatal(err)
	}
	var receipts atomic.Int32
	retry := open(startPeer(t, func(client net.Conn) {
		var dialer net.Dialer
		upstream, err := dialer.DialContext(h.ctx, "tcp", h.addr)
		if err != nil {
			t.Error(err)
			return
		}
		defer upstream.Close()
		go func() { _, _ = io.Copy(upstream, client); _ = upstream.Close() }()
		lines := bufio.NewScanner(upstream)
		for lines.Scan() {
			line := lines.Bytes()
			var frame struct{ Result legionacp.Committed }
			if json.Unmarshal(line, &frame) == nil && frame.Result.Seq > 0 {
				if receipts.Add(1) == 1 {
					return
				}
				if !frame.Result.Dup {
					t.Error("retried Close did not recover the original receipt")
				}
			}
			if _, err := client.Write(append(line, '\n')); err != nil {
				return
			}
		}
	}), h.caller)
	key := "run-end:" + run.String()
	if err := retry.Close(h.ctx, sid, key); err != nil || receipts.Load() != 2 {
		t.Fatalf("lost commit response did not retry the existing Close: receipts=%d error=%v", receipts.Load(), err)
	}
	h.wait("the driver to end the session", func() bool { return h.state(dispatch, sid).State == "ended" })
	if err := dispatch.Close(h.ctx, sid, key); err != nil {
		t.Fatalf("repeated Close on ended root: %v", err)
	}
	if err := dispatch.Close(h.ctx, sid, "other-end:"+run.String()); err != nil {
		t.Fatalf("already ended root: %v", err)
	}
	refused := open(h.addr, h.otherCaller)
	var refusal *Refusal
	if err := refused.Close(h.ctx, sid, key); !errors.As(err, &refusal) || refusal.Code != legionacp.ErrForbidden {
		t.Fatalf("someone other than the owner was not refused: %v", err)
	}
	var requested, ended int
	if err := h.db.QueryRow(h.ctx, `select count(*) filter(where kind='close_requested' and body->>'delivery_id'=$2),
		count(*) filter(where kind='session_ended') from events where session_id=$1`, sid, key).Scan(&requested, &ended); err != nil || requested != 1 || ended != 1 {
		t.Fatalf("wanted one Close request and one session end, got %d/%d: %v", requested, ended, err)
	}
}

func TestCloseReportsQuarantinedReceipt(t *testing.T) {
	addr := startPeer(t, func(c net.Conn) {
		dec, enc := json.NewDecoder(c), json.NewEncoder(c)
		for {
			var req struct {
				ID     json.RawMessage
				Method string
				Params json.RawMessage
			}
			if dec.Decode(&req) != nil {
				return
			}
			var result any = struct{}{}
			if req.Method == legionacp.MethodClose {
				result = legionacp.Committed{Seq: 4, QuarantineReason: "repair the session log"}
			}
			if enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}) != nil {
				return
			}
		}
	})
	if err := fixtureClient(t, addr).Close(t.Context(), uuid.New(), "run-end:fixture"); !errors.Is(err, ErrQuarantined) {
		t.Fatalf("quarantined close is pending, got %v", err)
	}
}
