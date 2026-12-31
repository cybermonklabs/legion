package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

type captureEvent struct{ kind, body string }

func replayRequestBundle(t *testing.T, text string, versions []int, payloads ...captureEvent) string {
	t.Helper()
	const docPath = "docs/D1.md"
	at := time.Unix(1000, 0).UTC()
	state := replayState{Project: "ACME", At: at, Until: at.Add(time.Minute), Issues: []replayIssue{{
		Key: "ACME-1", Number: 1, Exists: true, Title: "Sample issue", Status: "open",
		Artifacts: []replayArtifact{{ID: "D1", Name: "spec", Kind: "doc", Primary: true, Version: len(versions),
			TextPath: docPath, TextVersion: len(versions), VersionSizes: versions}},
	}}}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	meta := replayMeta{Project: state.Project, At: state.At, Until: state.Until, Files: make(map[string]string)}
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, path), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	marshal := func(v any) []byte {
		t.Helper()
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	var window strings.Builder
	for i, p := range payloads {
		key := "ACME-1"
		event := replayEvent{ID: int64(i + 1), IssueKey: &key, Project: state.Project, Seq: i + 1, Type: p.kind,
			Actor: replayActor{Kind: "session", ID: "session-fixture"}, CreatedAt: at.Add(time.Duration(i+1) * time.Second), Payload: json.RawMessage(p.body)}
		window.Write(marshal(event))
		window.WriteByte('\n')
	}
	for path, data := range map[string][]byte{
		"state.json": marshal(state), "roster.json": []byte("[]"), "window.jsonl": []byte(window.String()), docPath: []byte(text),
	} {
		write(path, data)
		meta.Files[path] = sha256Hex(data)
	}
	write("bundle.meta.json", marshal(meta))
	return dir
}

func TestRequestBodiesBundle(t *testing.T) {
	first := "# First\n\n" + strings.Repeat("&", 170_000) + "\n\n"
	second := "# Second\n\n" + strings.Repeat("p", 70_000) + "\n"
	text := first + second
	b, err := readBundle(replayRequestBundle(t, text, []int{20_000, len(text)}))
	if err != nil {
		t.Fatal(err)
	}
	issue := &b.State.Issues[0]
	artifact := &issue.Artifacts[0]
	contents, err := b.readFile(artifact.TextPath)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := docPlan(issue, artifact, string(contents))
	if err != nil {
		t.Fatal(err)
	}
	initial := firstVersionText(issue, artifact, string(contents), plan)
	pad := currentPad(initial)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.String() == "/api/v2/artifacts/local-D1?include=blocks" {
			if err := json.NewEncoder(w).Encode(map[string]any{"token": "read-token", "blocks": []map[string]any{
				{"id": "second", "from": 0}, {"id": "padding", "from": strings.LastIndex(initial, pad)},
			}}); err != nil {
				t.Error(err)
			}
			return
		}
		const jsonLimit = contracts.JSONRequestMaxBytes
		var request struct {
			Content string `json:"content"`
			Ops     []struct {
				Op       string `json:"op"`
				Block    string `json:"block"`
				Before   string `json:"before"`
				Markdown string `json:"markdown"`
			} `json:"ops"`
			Precondition struct {
				Document string `json:"document"`
			} `json:"precondition"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, jsonLimit)).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v2/issues/ACME-1/artifacts":
			if len(request.Content) > contracts.MarkdownDocumentMaxBytes || !strings.HasPrefix(request.Content, second) {
				http.Error(w, "seed did not leave the second section", http.StatusBadRequest)
				return
			}
		case "POST /api/v2/artifacts/local-D1/edits":
			if len(request.Ops) != 2 || request.Ops[0].Op != "delete" || request.Ops[0].Block != "padding" ||
				request.Ops[1].Op != "insert" || request.Ops[1].Before != "block:second" || request.Ops[1].Markdown != first {
				http.Error(w, "restore did not replace padding with the first section", http.StatusBadRequest)
				return
			}
			if request.Precondition.Document != "read-token" {
				http.Error(w, "the delete of the padding carries no token of a read", http.StatusPreconditionRequired)
				return
			}
		default:
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	client := newAPI(server.URL, "fixture", 1)
	seeder := &replaySeeder{api: client}
	ops, token, err := seeder.restoreOps(t.Context(), &issueDoc{a: artifact, plan: plan, text: string(contents), local: "local-D1"}, initial, pad)
	if err != nil {
		t.Fatal(err)
	}
	for _, req := range []struct {
		path string
		body map[string]any
	}{
		{"/api/v2/issues/ACME-1/artifacts", docCreateBody("spec", initial)},
		{"/api/v2/artifacts/local-D1/edits", historyEditBody(ops, token)},
	} {
		if res := client.call(t.Context(), http.MethodPost, req.path, who{}, req.body); !res.ok() {
			t.Errorf("%s did not fit or round-trip: HTTP %d %s (%v)", req.path, res.status, res.body, res.err)
		}
	}
}

func TestReplayEditsBundle(t *testing.T) {
	const initial = "Starter phrase.\n\nFooter stays.\n"
	const final = "Final phrase.\n\nFooter stays.\n"
	dir := replayRequestBundle(t, initial, []int{len(initial)},
		captureEvent{"artifact.version", `{"artifact_id":"D1","name":"spec","diff":"@@ -1 +1 @@\n-Starter phrase.\n+Revised phrase.\n","version":{"size":31}}`},
		captureEvent{"artifact.version", `{"artifact_id":"D1","name":"spec","diff":"@@ -1 +1 @@\n-Revised phrase.\n+Final phrase.\n","version":{"size":29}}`},
		captureEvent{"comment.created", `{"id":"C1","body":"Review this","anchor":{"artifact_id":"D1","quote":"Final phrase."}}`},
	)
	_, plan, err := loadReplay(replayOptions{inputs: dir, rate: 1, to: time.Minute, rngSeed: 1})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	held := initial
	var edits, comments int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/issues/ACME-1":
		case "POST /api/v2/artifacts/local-D1/edits":
			var req struct {
				Ops []struct{ Op, Find, With string }
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Ops) != 1 || req.Ops[0].Op != "replace" ||
				req.Ops[0].Find == "" || strings.Count(held, req.Ops[0].Find) != 1 {
				http.Error(w, fmt.Sprintf("edit does not match the held document: %+v (%v)", req, err), http.StatusConflict)
				return
			}
			held = strings.Replace(held, req.Ops[0].Find, req.Ops[0].With, 1)
			edits++
		case "POST /api/v1/issues/ACME-1/comments":
			var req struct {
				Body   string
				Anchor struct{ Artifact, Quote string }
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Body != "Review this" ||
				req.Anchor.Artifact != "local-D1" || req.Anchor.Quote != "Final phrase." || strings.Count(held, req.Anchor.Quote) != 1 {
				http.Error(w, fmt.Sprintf("anchor does not name the final quote: %+v (%v)", req, err), http.StatusConflict)
				return
			}
			comments++
		default:
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	client := newAPI(server.URL, "fixture", 1)
	run := &replayRun{}
	local := map[replayRef]string{issueRef("ACME-1"): "ACME-1", {idArtifact, "D1"}: "local-D1"}
	for _, action := range plan.Actions {
		for _, stage := range action.Stages {
			for _, req := range stage {
				if res := run.send(t.Context(), client, req, local, &replayActionState{}); !res.ok() {
					t.Fatalf("event %d: HTTP %d %s (%v)", action.EventID, res.status, res.body, res.err)
				}
			}
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if held != final || edits != 2 || comments != 1 {
		t.Errorf("after %d edits and %d comments, document = %q; want two edits, one anchored comment, and %q", edits, comments, held, final)
	}
}
