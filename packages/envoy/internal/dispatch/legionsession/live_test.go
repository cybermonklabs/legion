package legionsession

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/legionacp"
)

func TestStandaloneHarnessFollowStreamsLiveToolInput(t *testing.T) {
	const tool = "mcp__dispatch__fixture"
	const budget = "tree:live-tool"
	release := make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(release) }) }
	var modelCalls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages" || modelCalls.Add(1) != 1 {
			http.Error(w, "unexpected provider request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		emit := func(kind, body string) {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, body)
			w.(http.Flusher).Flush()
		}
		part := func(s string) {
			raw, _ := json.Marshal(s)
			emit("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%s}}`, raw))
		}
		emit("message_start", `{"type":"message_start","message":{"id":"msg_c4","type":"message","role":"assistant","model":"model","content":[],"stop_reason":null,"usage":{"input_tokens":10,"output_tokens":1}}}`)
		emit("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_c4","name":"`+tool+`","input":{}}}`)
		part(`{"text":"first`)
		part(` and second`)
		select {
		case <-release:
		case <-req.Context().Done():
			return
		}
		part(`"}`)
		emit("content_block_stop", `{"type":"content_block_stop","index":0}`)
		emit("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":12}}`)
		emit("message_stop", `{"type":"message_stop"}`)
	}))
	defer model.Close()
	defer finish()

	h := newHarnessRig(t, model.URL, standaloneBudgetConfig)
	toolwrap := os.Getenv("LEGION_HARNESS_TOOLWRAP")
	if toolwrap == "" {
		toolwrap = filepath.Join(filepath.Dir(h.binary), "legion-toolwrap")
	} else if !filepath.IsAbs(toolwrap) {
		toolwrap = filepath.Join(os.Getenv("TEST_SRCDIR"), toolwrap)
	}
	h.spawn("run", "--listen", h.addr, "--caller", "service:dispatch="+h.caller,
		"--agents-dir", h.dir, "--models-file", h.models, "--toolwrap", toolwrap,
		"--record-dir", filepath.Join(h.dir, "records"), "--output-dir", filepath.Join(h.dir, "output"))
	h.waitGateway()

	calls := make(chan string, 1)
	server := mcp.NewServer(&mcp.Implementation{Name: "dispatch", Version: "fixture"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "fixture"}, func(_ context.Context, _ *mcp.CallToolRequest, input struct {
		Text string `json:"text"`
	}) (*mcp.CallToolResult, any, error) {
		select {
		case calls <- input.Text:
		default:
			t.Error("the harness ran the tool twice")
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "completed"}}}, nil, nil
	})
	remote := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true}))
	defer remote.Close()
	settings := Settings{URL: "tcp://" + h.addr, TokenFile: h.caller, MCPURL: remote.URL}
	client, err := New(settings)
	if err != nil {
		t.Fatal(err)
	}
	definition := strings.Replace(shape, "\ntools:", "\nends_turn: ["+tool+"]\ntools:", 1)
	sid, err := client.Start(h.ctx, StartRequest{
		Run: uuid.New(), CreationAttempt: uuid.New(), BudgetKey: budget, Definition: definition, Bearer: "fixture-live-grant",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.state(client, sid).BudgetKey; got != budget {
		t.Fatalf("live session budget was %q, want %q", got, budget)
	}
	loaded := make(chan struct{}, 1)
	settings.URL = "tcp://" + startPeer(t, func(client net.Conn) {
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
			var msg struct {
				Result struct {
					Meta map[string]json.RawMessage `json:"_meta"`
				}
			}
			if json.Unmarshal(line, &msg) == nil && msg.Result.Meta[legionacp.KeyLoad] != nil {
				loaded <- struct{}{}
			}
			if _, err := client.Write(append(line, '\n')); err != nil {
				return
			}
		}
	})
	follower, err := New(settings)
	if err != nil {
		t.Fatal(err)
	}
	drafts := make(chan Update, 8)
	ended := make(chan legionacp.TurnEnded, 1)
	done := make(chan error, 1)
	stop := errors.New("turn finished")
	go func() {
		done <- follower.Follow(h.ctx, sid, 0, func(up Update) error {
			if up.Kind == "tool_input" {
				drafts <- up
			}
			if up.TurnEnded != nil {
				ended <- *up.TurnEnded
				return stop
			}
			return nil
		})
	}()
	select {
	case <-loaded:
	case err := <-done:
		t.Fatalf("Follow did not load the real session: %v", err)
	case <-h.ctx.Done():
		t.Fatal("gateway did not finish loading the real session")
	}
	seq, dup, err := client.Submit(h.ctx, sid, Input{DeliveryID: "live-tool-draft", Text: "Write and submit the fixture", Wake: true})
	if err != nil || dup {
		t.Fatalf("submit: %d/%t %v", seq, dup, err)
	}
	var callID string
	for _, want := range []string{"first", "first and second"} {
		select {
		case update := <-drafts:
			var args struct{ Text string }
			if err := json.Unmarshal(update.RawInput, &args); err != nil || args.Text != want || update.Seq != 0 || update.ToolName != tool || update.ToolCallID == "" || callID != "" && callID != update.ToolCallID {
				t.Fatalf("live draft: %+v, text %q, want %q: %v", update, args.Text, want, err)
			}
			callID = update.ToolCallID
		case err := <-done:
			t.Fatalf("Follow exited before live draft %q: %v", want, err)
		case <-h.ctx.Done():
			t.Fatalf("missing live draft %q before provider completion", want)
		}
	}
	select {
	case <-calls:
		t.Fatal("the tool ran before the provider finished")
	default:
	}
	var charged bool
	if err := h.db.QueryRow(h.ctx, "select exists(select 1 from budget_spend where key=$1)", budget).Scan(&charged); err != nil || charged {
		t.Fatalf("provisional tool input was treated as committed spend: charged=%v, %v", charged, err)
	}
	finish()
	select {
	case got := <-calls:
		if got != "first and second" {
			t.Fatalf("tool executed with %q rather than the completed input", got)
		}
	case <-h.ctx.Done():
		t.Fatal("completed tool never reached Dispatch MCP")
	}
	select {
	case err := <-done:
		if !errors.Is(err, stop) {
			t.Fatal(err)
		}
	case <-h.ctx.Done():
		t.Fatal("Follow missed the committed turn end")
	}
	if end := <-ended; end.Code != "done" || len(end.InputSeqs) != 1 || end.InputSeqs[0] != seq {
		t.Fatalf("end did not identify the submitted input: %+v", end)
	}
	if err := h.db.QueryRow(h.ctx, `select exists (
		select 1 from budget_spend b where b.key=$1 and b.usd > 0 and b.usd = (
			select sum((body #>> '{usage,cost_usd}')::numeric) from events where session_id=$2 and kind='model_reply' having count(*)=1
		))`, budget, sid).Scan(&charged); err != nil || !charged {
		t.Fatalf("the completed reply was not charged once to the session's budget: charged=%v, %v", charged, err)
	}

	replayed := errors.New("replayed committed result")
	err = client.Follow(h.ctx, sid, 0, func(update Update) error {
		if update.Kind == "tool_input" {
			return errors.New("session/load replayed a speculative draft")
		}
		if update.Kind == "tool_result" && update.Seq > seq && update.ToolCallID == callID {
			return replayed
		}
		return nil
	})
	if !errors.Is(err, replayed) {
		t.Fatalf("reconnect did not replay the committed result: %v", err)
	}
}
