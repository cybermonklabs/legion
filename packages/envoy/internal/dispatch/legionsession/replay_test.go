package legionsession

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/envoy/modelreplay/dispatchrun"
)

func TestDispatchRunSessionReplay(t *testing.T) {
	if os.Getenv("LEGION_HARNESS_BIN") == "" || os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("C15 replay needs LEGION_HARNESS_BIN and a private LEGION_TEST_PG_DSN")
	}
	hold := make(chan struct{})
	model := modeltest.New(t, modeltest.Rule{Contains: "c15-run-input", Reply: modeltest.Reply{Hold: hold, Text: "done"}})
	h := harnessRig(t, model.URL, "")
	server := mcp.NewServer(&mcp.Implementation{Name: "dispatch", Version: "test"}, nil)
	endpoint := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true}))
	defer endpoint.Close()
	client, err := New(Settings{URL: "tcp://" + h.addr, TokenFile: h.caller, MCPURL: endpoint.URL})
	if err != nil {
		t.Fatal(err)
	}
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("late=%t", late), func(t *testing.T) {
			run := uuid.New()
			attempts := [3]uuid.UUID{1: uuid.New(), 2: uuid.New()}
			var sid uuid.UUID
			var seq int64
			closed := false
			dispatchrun.Trace(t, late, func(step dispatchrun.Step) error {
				switch step.Op {
				case "start":
					id, err := client.Start(h.ctx, StartRequest{Run: run, Name: "dispatch-test", Definition: shape,
						Bearer: fmt.Sprintf("fixture-%d", step.Arg), CreationAttempt: attempts[step.Arg]})
					if err != nil || (sid != uuid.Nil && id != sid) || id == uuid.Nil {
						return fmt.Errorf("Start returned %s, existing %s: %v", id, sid, err)
					}
					sid = id
				case "input", "duplicate":
					got, dup, err := client.Submit(h.ctx, sid, Input{DeliveryID: "run-input", Text: "c15-run-input", Wake: true})
					wantDup := step.Op == "duplicate"
					if err != nil || dup != wantDup || got <= 0 || (wantDup && got != seq) {
						return fmt.Errorf("submit receipt %d/%v, first %d: %v", got, dup, seq, err)
					}
					seq = got
				case "finish":
					close(hold)
					end := followedEnd(t, client, h.ctx, sid, seq-1, func(*legionacp.TurnEnded) bool { return true })
					if end.Turn != step.Turn || end.Code != "done" || len(end.InputSeqs) != 1 || end.InputSeqs[0] != seq {
						return fmt.Errorf("unexpected committed completion: %+v", end)
					}
				case "sweep":
					if step.Phase == "closing" {
						if err := client.Close(h.ctx, sid, "run-end:"+run.String()); err != nil {
							return err
						}
					}
				case "closed":
					h.wait("replay session to end durably after Close", func() bool {
						var ended bool
						err := h.db.QueryRow(h.ctx, `select exists (select from events where session_id=$1 and kind='session_ended')`, sid).Scan(&ended)
						return err == nil && ended
					})
					closed = true
					if err := client.Close(h.ctx, sid, "run-end:"+run.String()); err != nil {
						return fmt.Errorf("repeat Close: %w", err)
					}
					_, _, err := client.Submit(h.ctx, sid, Input{DeliveryID: "late-side-answer", Text: "late", Wake: true})
					var refused *Refusal
					if !errors.As(err, &refused) || refused.Code != legionacp.ErrSessionEnded {
						return fmt.Errorf("the closed session did not refuse a late side answer as ended: %v", err)
					}
				case "init", "claim", "mint", "send", "crash", "expire", "bind", "probe", "terminal":
					// These actions address the Dispatch row, checked in the API replay.
				default:
					return fmt.Errorf("unhandled replay action %q", step.Op)
				}
				if step.Root != 0 {
					if committed := h.assertOwnerLookup(run, sid); committed == nil || *committed != attempts[step.Root] {
						return fmt.Errorf("committed root attempt %v, want attempt %d", committed, step.Root)
					}
					if closed && h.state(client, sid).State != "ended" {
						return fmt.Errorf("session state reopened after confirmed closure")
					}
				}
				return nil
			})
			if !closed {
				t.Fatal("the model trace never reached a durably closed harness session")
			}
		})
	}
}
