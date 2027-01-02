package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestKeepIssueDeterministicAndProportional(t *testing.T) {
	for _, f := range []float64{0.1, 0.5, 0.9} {
		kept := 0
		const n = 20000
		for i := 1; i <= n; i++ {
			key := fmt.Sprintf("ACME-%d", i)
			k := keepIssue(7, key, f)
			if k != keepIssue(7, key, f) {
				t.Fatalf("keepIssue(%s) not deterministic", key)
			}
			if k {
				kept++
			}
		}
		if share := float64(kept) / n; math.Abs(share-f) > 0.02 {
			t.Errorf("f=%g kept share %.4f, want within 0.02", f, share)
		}
	}
	for i := range 100 {
		key := fmt.Sprintf("ACME-%d", i)
		if !keepIssue(1, key, 1) || keepIssue(1, key, 0) {
			t.Fatalf("f=1 must keep and f=0 drop %s", key)
		}
	}
	differ := false
	for i := 0; i < 100 && !differ; i++ {
		key := fmt.Sprintf("ACME-%d", i)
		differ = keepIssue(1, key, 0.5) != keepIssue(2, key, 0.5)
	}
	if !differ {
		t.Error("the seed does not change the sample")
	}
}

var archiveFixtureStart = time.Unix(1_000, 0).UTC()

func writeTestBundle(t *testing.T, dir string) {
	t.Helper()
	key := "PRJ-1"
	at := archiveFixtureStart
	actor := servedActor{Kind: "session", ID: "s1", Origin: &servedActorOrigin{SessionTitle: "archive fixture"}}
	event := replayEvent{servedEvent: servedEvent{ID: 5, IssueKey: &key, Seq: 1, Type: "message.created",
		Actor: actor, CreatedAt: at.Add(time.Minute)}, Payload: json.RawMessage(`{"id":"m1","body":"synthetic"}`)}
	encode := func(v any) []byte {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	st := replayState{Project: "PRJ", At: at, Until: at.Add(2 * time.Minute), Issues: []replayIssue{
		{servedIssue: servedIssue{Key: "PRJ-1", Number: 1, Title: "synthetic"}, Exists: true, Artifacts: []replayArtifact{
			{servedArtifact: servedArtifact{ID: "d1", Kind: "doc"}, Version: 1, TextPath: "docs/d1.md", TextVersion: 1}}},
	}}
	stateJSON := encode(st)
	rosterJSON := encode([]replayRosterEntry{{SessionID: "s1", Source: "window"}})
	files := map[string][]byte{
		bundleStateFile:      stateJSON,
		bundleRosterFile:     rosterJSON,
		bundleWindowFile:     append(encode(event), '\n'),
		"docs/d1.md":         []byte("# synthetic doc\n"),
		"created-docs/d2.md": []byte("new doc\n"),
		"raw/issues.json":    []byte("[]"),
	}
	for rel, data := range files {
		if err := writeFileAtomic(filepath.Join(dir, filepath.FromSlash(rel)), data); err != nil {
			t.Fatal(err)
		}
	}
	hashes, err := hashBundleFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	metaJSON := encode(replayMeta{Project: "PRJ", At: st.At, Until: st.Until, Files: hashes})
	if err := os.WriteFile(filepath.Join(dir, bundleMetaFile), metaJSON, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadBundleRoundTripAndRefusal(t *testing.T) {
	dir := t.TempDir()
	writeTestBundle(t, dir)
	b, err := readBundle(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := b.Meta.Files["raw/issues.json"]; ok {
		t.Fatal("raw/ is hashed as a bundle file")
	}
	if len(b.State.Issues) != 1 || len(b.State.Issues[0].Artifacts) != 1 || b.State.Issues[0].Title != "synthetic" ||
		len(b.Roster) != 1 || b.Roster[0].SessionID != "s1" || len(b.Window) != 1 {
		t.Fatalf("bundle read back wrong: %+v", b)
	}
	w := b.Window[0]
	var payload struct{ ID, Body string }
	if err := json.Unmarshal(w.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if w.ID != 5 || w.IssueKey == nil || *w.IssueKey != "PRJ-1" || w.Type != "message.created" ||
		!w.CreatedAt.Equal(archiveFixtureStart.Add(time.Minute)) || w.Actor.Origin == nil ||
		w.Actor.Origin.SessionTitle != "archive fixture" || payload.ID != "m1" || payload.Body != "synthetic" {
		t.Fatalf("window event %+v", w)
	}
	if text, err := b.readFile(b.State.Issues[0].Artifacts[0].TextPath); err != nil || string(text) != "# synthetic doc\n" {
		t.Fatalf("doc text %q %v", text, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "docs", "d1.md"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readBundle(dir); err == nil || !strings.Contains(err.Error(), "docs/d1.md") {
		t.Fatalf("a changed file was not refused by name: %v", err)
	}
}

// TestReplayDecodePayloadNamesTheEvent: a payload its handler cannot read is refused by event id
// and type.
func TestReplayDecodePayloadNamesTheEvent(t *testing.T) {
	var payload struct {
		N int `json:"n"`
	}
	if err := decodePayload(replayEvent{servedEvent: servedEvent{ID: 7, Type: "comment.created"}, Payload: json.RawMessage(`{"n":"x"}`)}, &payload); err == nil ||
		!strings.Contains(err.Error(), "event 7 (comment.created): ") {
		t.Errorf("decodePayload error %v", err)
	}
}
