//go:build storeaudit

package storesites

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/checker"
	"golang.org/x/tools/go/packages"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/objectfolded"
	"github.com/sjawhar/envoy/internal/storeaudit"
	register "github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRecordedFoldedObjectLinkKeepsIndependentObligations(t *testing.T) {
	const root = "github.com/sjawhar/envoy/internal/lint/storesites/testdata/objectfolded"
	rows := []struct {
		name, function, open, get string
	}{
		{"legacy", "ReadLegacy", "(github.com/nats-io/nats.go.ObjectStoreManager).ObjectStore", "(github.com/nats-io/nats.go.ObjectStore).GetBytes"},
		{"modern", "ReadModern", "(github.com/nats-io/nats.go/jetstream.ObjectStoreManager).ObjectStore", "(github.com/nats-io/nats.go/jetstream.ObjectStore).GetBytes"},
	}
	var list register.List
	for _, row := range rows {
		list.Sites = append(list.Sites,
			site(root, row.function, row.open, "OBJ_A", 0, register.VerbInfo),
			site(root, row.function, row.get, "OBJ_A", 0, register.VerbMsgGet),
			site(root, row.function, row.get, "OBJ_A", 1, register.VerbInfo, register.VerbMsgGet))
	}
	module, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := packages.Load(&packages.Config{Dir: module, Mode: packages.LoadAllSyntax, Tests: false, Env: append(os.Environ(), "GOPACKAGESDRIVER=off")}, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 1 || packages.PrintErrors(loaded) != 0 {
		t.Fatalf("folded object fixture loading: %v", loaded)
	}
	graph, err := checker.Analyze([]*analysis.Analyzer{IndexAnalyzer(list, []string{root})}, loaded, &checker.Options{Sequential: true})
	if err != nil {
		t.Fatal(err)
	}
	for action := range graph.All() {
		if action.Err != nil || len(action.Diagnostics) != 0 {
			t.Fatalf("folded object fixture analysis: %v, %v", action.Err, action.Diagnostics)
		}
	}
	if len(graph.Roots) != 1 || graph.Roots[0].Result == nil {
		t.Fatalf("folded object fixture results: %v", graph.Roots)
	}
	consumer, err := storeaudit.NewAttributor(graph.Roots[0].Result.(*register.Index))
	if err != nil {
		t.Fatal(err)
	}
	_, uri := testnats.Start(t)
	conn, err := bus.Dial("object-folded", []string{uri}, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := bus.RecordedJetStream(conn, testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: "folded_handles", Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	kv, err := bus.OpenKeyValue(ctx, conn, js, "folded_handles")
	if err != nil {
		t.Fatal(err)
	}
	store, err := js.CreateObjectStore(&nats.ObjectStoreConfig{Bucket: "A", Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	info, err := store.PutBytes("target", []byte("A"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddLink("same", info); err != nil {
		t.Fatal(err)
	}
	stream, err := js.StreamInfo("OBJ_A")
	if err != nil {
		t.Fatal(err)
	}
	stream.Config.AllowDirect = false
	if _, err := js.UpdateStream(&stream.Config); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "records.jsonl")
			t.Setenv("ENVOY_STOREAUDIT_SITES", path)
			var got []byte
			var err error
			if row.name == "legacy" {
				got, err = objectfolded.ReadLegacy(js)
			} else {
				got, err = objectfolded.ReadModern(ctx, kv.Streams())
			}
			if err != nil || !bytes.Equal(got, []byte("A")) {
				t.Fatalf("folded same-bucket read = %q, %v", got, err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var candidates []objectCandidate
			ends := map[uint64]string{}
			for line := range bytes.Lines(data) {
				var event objectCandidate
				if err := json.Unmarshal(line, &event); err != nil {
					t.Fatal(err)
				}
				if event.Event == "candidate" {
					candidates = append(candidates, event)
				} else {
					if ends[event.ID] != "" {
						t.Fatalf("duplicate terminal for %d", event.ID)
					}
					ends[event.ID] = event.Event
				}
			}
			var subjects []string
			var records []storeaudit.Record
			for _, candidate := range candidates {
				if ends[candidate.ID] != "confirmed" {
					t.Fatalf("request %s ended %q", candidate.Subject, ends[candidate.ID])
				}
				subjects = append(subjects, candidate.Subject)
				records = append(records, storeaudit.Record{Store: candidate.Store, Verb: register.Verb(candidate.Verb), Frames: candidate.Frames})
			}
			wantSubjects := []string{"$JS.API.STREAM.INFO.OBJ_A", "$JS.API.STREAM.MSG.GET.OBJ_A", "$JS.API.STREAM.MSG.GET.OBJ_A"}
			if !slices.Equal(subjects, wantSubjects) {
				t.Fatalf("confirmed subjects = %v, want %v", subjects, wantSubjects)
			}
			open := register.SiteKey{Package: root, Function: row.function, Call: row.open, Store: "OBJ_A", Ordinal: 0}
			receiver := register.SiteKey{Package: root, Function: row.function, Call: row.get, Store: "OBJ_A", Ordinal: 0}
			link := register.SiteKey{Package: root, Function: row.function, Call: row.get, Store: "OBJ_A", Ordinal: 1}
			for _, selected := range []struct {
				name    string
				records []storeaudit.Record
				want    []register.SiteKey
			}{
				{"complete", records, []register.SiteKey{open, receiver, link}},
				{"receiver omitted", []storeaudit.Record{records[0], records[2]}, []register.SiteKey{open, link}},
				{"link omitted", []storeaudit.Record{records[0], records[1]}, []register.SiteKey{open, receiver}},
			} {
				t.Run(selected.name, func(t *testing.T) {
					reached, unlisted, err := consumer.Attribute(root, selected.records)
					if err != nil || len(unlisted) != 0 || len(reached) != len(selected.want) {
						t.Fatalf("reached %v, unlisted %v, error %v; want %v; confirmed records: %+v", reached, unlisted, err, selected.want, selected.records)
					}
					for _, entry := range list.Sites {
						if reached[entry.SiteKey] != slices.Contains(selected.want, entry.SiteKey) {
							t.Errorf("reached[%s] = %t, want %v", entry.SiteKey, reached[entry.SiteKey], selected.want)
						}
					}
				})
			}
			incomplete := records[2]
			incomplete.Frames = slices.DeleteFunc(slices.Clone(incomplete.Frames), func(frame storeaudit.Frame) bool {
				return frame.Function != root+"."+row.function
			})
			if reached, _, err := consumer.Attribute(root, []storeaudit.Record{incomplete}); err == nil || len(reached) != 0 {
				t.Fatalf("linked record without native causal frames reached %v, error %v", reached, err)
			}
		})
	}
}
