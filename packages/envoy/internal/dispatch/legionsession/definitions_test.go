package legionsession

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"
	"gopkg.in/yaml.v3"
)

func TestDispatchDefinitionsLoad(t *testing.T) {
	h := newHarnessRig(t, "http://127.0.0.1:1", "")
	models := h.file("dispatch-models", fmt.Sprintf(`providers:
  anthropic:
    api: anthropic-messages
    base_url: http://127.0.0.1:1
    token_file: %q
    models:
      claude-opus-5-5: {}
`, filepath.Join(h.dir, "model-token")))
	h.spawn("gateway", "--listen", h.addr, "--caller", "service:dispatch="+h.caller,
		"--agents-dir", h.dir, "--models-file", models)
	h.waitGateway()
	settings := Settings{URL: "tcp://" + h.addr, TokenFile: h.caller}
	client, err := New(settings)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, terminal, other string
		seconds               int
	}{
		{"dispatch-rewrite", "mcp__dispatch__submit_rewrite", "mcp__dispatch__record_definitions", 120},
		{"dispatch-define", "mcp__dispatch__record_definitions", "mcp__dispatch__submit_rewrite", 140},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := Definition(tc.name, settings)
			if err != nil {
				t.Fatal(err)
			}
			id, err := client.Start(h.ctx, StartRequest{Run: uuid.New(), Name: tc.name, Definition: body})
			if err != nil {
				t.Fatalf("gateway refused %s: %v", tc.name, err)
			}
			state := h.state(client, id)
			if state.Workspace != nil || state.AgentDigest == "" {
				t.Fatalf("expected a pinned definition and no workspace; got digest %q, workspace %+v", state.AgentDigest, state.Workspace)
			}
			var stored []byte
			if err := h.db.QueryRow(h.ctx, `select body from agent_definitions where digest=$1`, state.AgentDigest).Scan(&stored); err != nil || string(stored) != body {
				t.Fatalf("the session did not pin the submitted definition: %v", err)
			}
			raw, open := strings.CutPrefix(string(stored), "---\n")
			meta, prompt, close := strings.Cut(raw, "\n---\n")
			if !open || !close {
				t.Fatal("missing definition front matter")
			}
			var spec struct {
				Name, Model string
				Tools       []string
				EndsTurn    []string `yaml:"ends_turn"`
				Limits      struct {
					Calls  int `yaml:"model_calls"`
					Time   int `yaml:"turn_seconds"`
					Output int `yaml:"output_tokens"`
				}
			}
			if err := yaml.Unmarshal([]byte(meta), &spec); err != nil {
				t.Fatal(err)
			}
			if spec.Name != tc.name || spec.Model != "anthropic/claude-opus-5-5:off" ||
				spec.Limits.Calls != 3 || spec.Limits.Time != tc.seconds || spec.Limits.Output != 32768 ||
				!slices.Equal(spec.EndsTurn, []string{tc.terminal}) {
				t.Fatalf("wrong definition for %s: %+v", tc.name, spec)
			}
			want := []string{"mcp__dispatch__dispatch_read", "mcp__dispatch__dispatch_search", tc.terminal}
			if !slices.Equal(spec.Tools, want) {
				t.Fatalf("%s exposes %v; want exactly %v", tc.name, spec.Tools, want)
			}
			for _, tool := range want {
				if !strings.Contains(prompt, tool) {
					t.Errorf("prompt does not name %s", tool)
				}
			}
			if strings.Contains(prompt, tc.other) || strings.Contains(prompt, "{{") {
				t.Fatal("prompt mentions the other feature's terminal tool or contains unrendered template syntax")
			}

			const unknown = "mcp__dispatch__unknown_terminal"
			mutated := strings.Replace(body, "ends_turn: ["+tc.terminal+"]", "ends_turn: ["+unknown+"]", 1)
			if mutated == body {
				t.Fatal("the unlisted terminal control did not change the definition")
			}
			peer, err := client.connect(h.ctx, ignoreNotification)
			if err != nil {
				t.Fatal(err)
			}
			defer peer.close()
			_, err = acp.SendRequest[acp.NewSessionResponse](peer.rpc, h.ctx, acp.AgentMethodSessionNew, acp.NewSessionRequest{
				Cwd: "/",
				Meta: acp.Meta{
					legionacp.KeyWorkspace:       jsonValue(nil),
					legionacp.KeyAgentDefinition: jsonValue(legionacp.AgentDefinition{Name: tc.name, Body: mutated}),
				},
			})
			var refused *acp.RequestError
			var detail legionacp.ErrorData
			if !errors.As(err, &refused) || refused.Code != -32602 || json.Unmarshal(refused.Data, &detail) != nil ||
				detail.Code != "invalid_params" || !strings.Contains(detail.Detail, "ends_turn") || !strings.Contains(detail.Detail, unknown) {
				t.Fatalf("gateway did not refuse the unlisted terminal tool: %v", err)
			}
			t.Logf("gateway pinned %s and refused the unlisted terminal tool", tc.name)
		})
	}
}

func TestUnknownDispatchDefinitionFailsClosed(t *testing.T) {
	for _, name := range []string{"", "dispatch-unknown", "../rewrite", "mcp__dispatch__submit_rewrite"} {
		if got, err := Definition(name, Settings{}); err == nil || got != "" {
			t.Errorf("unknown definition %q was not refused", name)
		}
	}
}
