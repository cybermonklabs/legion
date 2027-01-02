package legionsession

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/legionacp"
)

func TestBTWAgainstTheHarness(t *testing.T) {
	m := modeltest.New(t,
		modeltest.Rule{Contains: "c11-held-forever", Reply: modeltest.Reply{Hold: make(chan struct{}), Text: "not an answer"}},
		modeltest.Rule{Contains: "c11-side-question", Reply: modeltest.Reply{Text: "The fork's answer."}},
		modeltest.Rule{Contains: "c11-original", Reply: modeltest.Reply{Text: "The original session answered."}},
	)
	h := newHarnessRig(t, m.URL, "")
	h.spawn("gateway", "--listen", h.addr, "--caller", "service:dispatch="+h.caller,
		"--operator", "op@example.com", "--agents-dir", h.dir, "--models-file", h.models)
	h.waitGateway()
	h.driver("c11-driver")
	c, err := New(Settings{URL: "tcp://" + h.addr, TokenFile: h.caller})
	if err != nil {
		t.Fatal(err)
	}
	definition := strings.Replace(shape, "tools: [mcp__dispatch__fixture]", "tools: []", 1)
	source, err := c.Start(h.ctx, StartRequest{Run: uuid.New(), Definition: definition, Name: "dispatch-test"})
	if err != nil {
		t.Fatal(err)
	}
	if stop, err := c.Prompt(h.ctx, source, Input{Text: "c11-original", DeliveryID: "source"}); err != nil || stop != "end_turn" {
		t.Fatalf("source prompt: %q: %v", stop, err)
	}
	var before int64
	if err := h.db.QueryRow(h.ctx, `select max(seq) from events where session_id=$1`, source).Scan(&before); err != nil {
		t.Fatal(err)
	}
	q := BTWQuestion{Question: "c11-side-question", DeliveryID: "side:one", ActingFor: "person:op@example.com", Deadline: 10 * time.Second}
	first, err := c.BTW(h.ctx, source, q)
	if err != nil || first.Answer != "The fork's answer." || first.SessionID == source.String() || first.Code != "done" {
		t.Fatalf("wrong fork answer: %+v, %v", first, err)
	}
	again, err := c.BTW(h.ctx, source, q)
	if err != nil || again != first {
		t.Fatalf("retry returned a different fork or answer: %+v, %v", again, err)
	}
	var actor, question string
	if err := h.db.QueryRow(h.ctx, `select actor, body #>> '{items,0,content,0,text}' from events
		where session_id=$1 and kind='input' and body->>'delivery_id'=$2`, first.SessionID, q.DeliveryID).Scan(&actor, &question); err != nil || actor != q.ActingFor || question != q.Question {
		t.Fatalf("fork input has actor %q, question %q: %v", actor, question, err)
	}
	q.ActingFor, q.DeliveryID = "person:stranger@example.com", "side:forbidden"
	if _, err := c.BTW(h.ctx, source, q); !errors.Is(err, ErrForbidden) {
		t.Fatalf("unrelated person's fork: %v, want forbidden", err)
	}
	q.ActingFor, q.DeliveryID, q.Question, q.Deadline = "person:op@example.com", "side:timeout", "c11-held-forever", 200*time.Millisecond
	if _, err := c.BTW(h.ctx, source, q); !errors.Is(err, ErrSideQuestionTimeout) {
		t.Fatalf("held fork: %v, want side question timeout", err)
	}
	var after int64
	if err := h.db.QueryRow(h.ctx, `select max(seq) from events where session_id=$1`, source).Scan(&after); err != nil || after != before {
		t.Fatalf("source log changed from %d to %d: %v", before, after, err)
	}
	if _, err := request[any](h.ctx, c, legionacp.MethodClose, legionacp.CloseParams{SessionID: source.String(), DeliveryID: "close-c11-source"}); err != nil {
		t.Fatal(err)
	}
	h.wait("source session to finish closing", func() bool { return h.state(c, source).State == "ended" })
	q.DeliveryID = "side:ended"
	if _, err := c.BTW(h.ctx, source, q); !errors.Is(err, ErrSessionEnded) {
		t.Fatalf("ended source: %v, want session ended", err)
	}
}
