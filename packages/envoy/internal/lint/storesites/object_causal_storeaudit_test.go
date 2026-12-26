//go:build storeaudit

package storesites

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/objectcausal"
	"github.com/sjawhar/envoy/internal/storeaudit"
	register "github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type objectCandidate struct {
	ID      uint64             `json:"id"`
	Event   string             `json:"event"`
	Store   string             `json:"store"`
	Subject string             `json:"subject"`
	Verb    string             `json:"verb"`
	Frames  []storeaudit.Frame `json:"frames"`
}

func TestRecordedObjectLinksKeepIndependentObligations(t *testing.T) {
	const root = "github.com/sjawhar/envoy/internal/lint/storesites/testdata/objectcausal"
	legacy := "(github.com/nats-io/nats.go.ObjectStore).GetBytes"
	modern := "(github.com/nats-io/nats.go/jetstream.ObjectStore).GetBytes"
	var list register.List
	for _, row := range []struct{ function, call string }{{"ReadLegacy", legacy}, {"ReadModern", modern}} {
		for _, ordinal := range []int{0, 2} {
			for _, store := range []string{"OBJ_A", "OBJ_B"} {
				list.Sites = append(list.Sites, site(root, row.function, row.call, store, ordinal, register.VerbMsgGet))
			}
			for _, store := range []string{"OBJ_B", "OBJ_C"} {
				list.Sites = append(list.Sites, site(root, row.function, row.call, store, ordinal+1, register.VerbInfo, register.VerbMsgGet))
			}
		}
	}
	for _, row := range []struct{ function, call string }{{"SameLegacy", legacy}, {"SameModern", modern}} {
		list.Sites = append(list.Sites,
			site(root, row.function, row.call, "OBJ_A", 0, register.VerbMsgGet),
			site(root, row.function, row.call, "OBJ_A", 1, register.VerbInfo, register.VerbMsgGet))
	}
	module, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	results := analysistest.Run(t, module, IndexAnalyzer(list, []string{root}), root)
	if len(results) != 1 || results[0].Result == nil {
		t.Fatalf("index analysis results: %v", results)
	}
	consumer, err := storeaudit.NewAttributor(results[0].Result.(*register.Index))
	if err != nil {
		t.Fatal(err)
	}
	_, uri := testnats.Start(t)
	conn, err := bus.Dial("object-causal", []string{uri}, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := bus.RecordedJetStream(conn, testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: "causal_handles", Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	kv, err := bus.OpenKeyValue(ctx, conn, js, "causal_handles")
	if err != nil {
		t.Fatal(err)
	}
	typed := kv.Streams()
	var legacyStores [3]nats.ObjectStore
	for i, bucket := range []string{"A", "B", "C"} {
		legacyStores[i], err = js.CreateObjectStore(&nats.ObjectStoreConfig{Bucket: bucket, Storage: nats.MemoryStorage})
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := range 3 {
		info, err := legacyStores[i].PutBytes("target", []byte{byte('A' + i)})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			_, err = legacyStores[0].AddLink("same", info)
		} else {
			_, err = legacyStores[i-1].AddLink("link", info)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	objectcausal.Legacy = [2]nats.ObjectStore{legacyStores[0], legacyStores[1]}
	for _, bucket := range []string{"A", "B", "C"} {
		info, err := js.StreamInfo("OBJ_" + bucket)
		if err != nil {
			t.Fatal(err)
		}
		info.Config.AllowDirect = false
		if _, err := js.UpdateStream(&info.Config); err != nil {
			t.Fatal(err)
		}
	}
	for i, bucket := range []string{"A", "B"} {
		objectcausal.Modern[i], err = typed.ObjectStore(ctx, bucket)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, api := range []string{"legacy", "modern"} {
		t.Run(api, func(t *testing.T) {
			for _, same := range []bool{false, true} {
				name, function, call := "cross bucket", "ReadLegacy", legacy
				if api == "modern" {
					function, call = "ReadModern", modern
				}
				if same {
					name, function = "same bucket", "SameLegacy"
					if api == "modern" {
						function = "SameModern"
					}
				}
				t.Run(name, func(t *testing.T) {
					path := filepath.Join(t.TempDir(), "records.jsonl")
					t.Setenv("ENVOY_STOREAUDIT_SITES", path)
					if same {
						var got []byte
						if api == "legacy" {
							got, err = objectcausal.SameLegacy()
						} else {
							got, err = objectcausal.SameModern(ctx)
						}
						if err != nil || !bytes.Equal(got, []byte("A")) {
							t.Fatalf("same-bucket read = %q, %v", got, err)
						}
					} else {
						var got [][]byte
						if api == "legacy" {
							got, err = objectcausal.ReadLegacy()
						} else {
							got, err = objectcausal.ReadModern(ctx)
						}
						if err != nil || len(got) != 2 || !bytes.Equal(got[0], []byte("B")) || !bytes.Equal(got[1], []byte("C")) {
							t.Fatalf("overlapping reads = %q, %v", got, err)
						}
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
					wantSubjects := []string{"$JS.API.STREAM.MSG.GET.OBJ_A", "$JS.API.STREAM.INFO.OBJ_B", "$JS.API.STREAM.MSG.GET.OBJ_B", "$JS.API.STREAM.MSG.GET.OBJ_B", "$JS.API.STREAM.INFO.OBJ_C", "$JS.API.STREAM.MSG.GET.OBJ_C"}
					if same {
						wantSubjects = []string{"$JS.API.STREAM.MSG.GET.OBJ_A", "$JS.API.STREAM.MSG.GET.OBJ_A"}
					}
					var subjects []string
					var records []storeaudit.Record
					for _, candidate := range candidates {
						if ends[candidate.ID] != "confirmed" {
							t.Fatalf("request %s ended %q", candidate.Subject, ends[candidate.ID])
						}
						subjects = append(subjects, candidate.Subject)
						encoded, err := json.Marshal(candidate)
						if err != nil {
							t.Fatal(err)
						}
						var record storeaudit.Record
						if err := json.Unmarshal(encoded, &record); err != nil {
							t.Fatal(err)
						}
						records = append(records, record)
					}
					if !slices.Equal(subjects, wantSubjects) {
						t.Fatalf("confirmed subjects = %v, want %v", subjects, wantSubjects)
					}
					if same {
						incomplete := records[0]
						incomplete.Frames = slices.DeleteFunc(slices.Clone(incomplete.Frames), func(frame storeaudit.Frame) bool {
							return !slices.ContainsFunc([]string{root + ".SameLegacy", root + ".SameModern"}, func(function string) bool { return frame.Function == function })
						})
						if reached, _, err := consumer.Attribute(root, []storeaudit.Record{incomplete}); err == nil || len(reached) != 0 {
							t.Fatalf("same-bucket record without native causal frames reached %v, error %v", reached, err)
						}
					}
					key := func(store string, ordinal int) register.SiteKey {
						return register.SiteKey{Package: root, Function: function, Call: call, Store: store, Ordinal: ordinal}
					}
					cases := []struct {
						name     string
						selected []int
						want     []register.SiteKey
					}{
						{"complete", []int{0, 1, 2, 3, 4, 5}, []register.SiteKey{key("OBJ_A", 0), key("OBJ_B", 1), key("OBJ_B", 2), key("OBJ_C", 3)}},
						{"second omitted", []int{0, 1, 2}, []register.SiteKey{key("OBJ_A", 0), key("OBJ_B", 1)}},
						{"receiver omitted", []int{1, 2, 3, 4, 5}, []register.SiteKey{key("OBJ_B", 1), key("OBJ_B", 2), key("OBJ_C", 3)}},
						{"link omitted", []int{0, 3, 4, 5}, []register.SiteKey{key("OBJ_A", 0), key("OBJ_B", 2), key("OBJ_C", 3)}},
						{"metadata without INFO", []int{0, 2, 3, 5}, []register.SiteKey{key("OBJ_A", 0), key("OBJ_B", 1), key("OBJ_B", 2), key("OBJ_C", 3)}},
						{"linked INFO only", []int{1}, []register.SiteKey{key("OBJ_B", 1)}},
						{"linked MSG.GET only", []int{2}, []register.SiteKey{key("OBJ_B", 1)}},
						{"second receiver only", []int{3}, []register.SiteKey{key("OBJ_B", 2)}},
					}
					if same {
						cases = []struct {
							name     string
							selected []int
							want     []register.SiteKey
						}{
							{"complete", []int{0, 1}, []register.SiteKey{key("OBJ_A", 0), key("OBJ_A", 1)}},
							{"receiver omitted", []int{1}, []register.SiteKey{key("OBJ_A", 1)}},
							{"link omitted", []int{0}, []register.SiteKey{key("OBJ_A", 0)}},
						}
					}
					for _, row := range cases {
						t.Run(row.name, func(t *testing.T) {
							var selected []storeaudit.Record
							for _, i := range row.selected {
								selected = append(selected, records[i])
							}
							reached, unlisted, err := consumer.Attribute(root, selected)
							if err != nil || len(unlisted) != 0 || len(reached) != len(row.want) {
								t.Fatalf("reached %v, unlisted %v, error %v; actual confirmed records: %+v", reached, unlisted, err, selected)
							}
							for _, entry := range list.Sites {
								if entry.Function == function && entry.Call == call && reached[entry.SiteKey] != slices.Contains(row.want, entry.SiteKey) {
									t.Errorf("reached[%s] = %t, want %v", entry.SiteKey, reached[entry.SiteKey], row.want)
								}
							}
						})
					}
				})
			}
		})
	}
}
