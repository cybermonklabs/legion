//go:build storeaudit

package storesites

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/checker"
	"golang.org/x/tools/go/packages"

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
	for _, row := range []struct{ function, call string }{
		{"ReadHelpersLegacy", root + ".nestedLegacy"},
		{"ReadHelpersModern", root + ".nestedModern"},
		{"SameHelpersLegacy", root + ".nestedLegacy"},
		{"SameHelpersModern", root + ".nestedModern"},
	} {
		for _, store := range []string{"OBJ_A", "OBJ_B"} {
			list.Sites = append(list.Sites, site(root, row.function, row.call, store, 0, register.VerbMsgGet))
			if row.function == "ReadHelpersLegacy" || row.function == "ReadHelpersModern" {
				list.Sites = append(list.Sites, site(root, row.function, row.call, store, 1, register.VerbMsgGet))
			}
		}
	}
	for _, row := range []struct{ function, call string }{{"readLegacy", legacy}, {"readModern", modern}} {
		for _, store := range []string{"OBJ_A", "OBJ_B", "OBJ_C"} {
			list.Sites = append(list.Sites, site(root, row.function, row.call, store, 0, register.VerbInfo, register.VerbMsgGet))
		}
	}
	for ordinal := range 2 {
		list.Sites = append(list.Sites, site(root, "MixedStreamAPIs", root+".mixedStreamAPIs", "OBJ_A", ordinal, register.VerbInfo))
	}
	for _, row := range []struct{ function, helper, call string }{
		{"MixedOperationsLegacy", "mixedOperationsLegacy", legacy},
		{"MixedOperationsModern", "mixedOperationsModern", modern},
	} {
		for ordinal := range 2 {
			list.Sites = append(list.Sites, site(root, row.function, root+"."+row.helper, "OBJ_A", ordinal, register.VerbMsgGet))
		}
		list.Sites = append(list.Sites, site(root, row.helper, row.call, "OBJ_A", 0, register.VerbInfo, register.VerbMsgGet))
	}
	for ordinal := range 2 {
		list.Sites = append(list.Sites, site(root, "MixedReadAPIs", root+".mixedReadAPIs", "OBJ_A", ordinal, register.VerbMsgGet))
	}
	for _, call := range []string{legacy, modern} {
		list.Sites = append(list.Sites, site(root, "mixedReadAPIs", call, "OBJ_A", 0, register.VerbInfo, register.VerbMsgGet))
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
		t.Fatalf("object fixture loading: %v", loaded)
	}
	graph, err := checker.Analyze([]*analysis.Analyzer{IndexAnalyzer(list, []string{root})}, loaded, &checker.Options{Sequential: true})
	if err != nil {
		t.Fatal(err)
	}
	for action := range graph.All() {
		if action.Err != nil || len(action.Diagnostics) != 0 {
			t.Fatalf("object fixture analysis: %v, %v", action.Err, action.Diagnostics)
		}
	}
	if len(graph.Roots) != 1 || graph.Roots[0].Result == nil {
		t.Fatalf("object fixture results: %v", graph.Roots)
	}
	consumer, err := storeaudit.NewAttributor(graph.Roots[0].Result.(*register.Index))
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
	for _, mode := range []struct {
		api     string
		helpers bool
	}{{"legacy", false}, {"modern", false}, {"legacy", true}, {"modern", true}} {
		api, helpers := mode.api, mode.helpers
		group := api
		if helpers {
			group += " helpers"
		}
		t.Run(group, func(t *testing.T) {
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
				if helpers {
					function, call = "ReadHelpersLegacy", root+".nestedLegacy"
					if api == "modern" {
						function, call = "ReadHelpersModern", root+".nestedModern"
					}
					if same {
						function = "SameHelpersLegacy"
						if api == "modern" {
							function = "SameHelpersModern"
						}
					}
				}
				t.Run(name, func(t *testing.T) {
					path := filepath.Join(t.TempDir(), "records.jsonl")
					t.Setenv("ENVOY_STOREAUDIT_SITES", path)
					if same {
						var got []byte
						switch {
						case helpers && api == "legacy":
							got, err = objectcausal.SameHelpersLegacy()
						case helpers:
							got, err = objectcausal.SameHelpersModern(ctx)
						case api == "legacy":
							got, err = objectcausal.SameLegacy()
						default:
							got, err = objectcausal.SameModern(ctx)
						}
						if err != nil || !bytes.Equal(got, []byte("A")) {
							t.Fatalf("same-bucket read = %q, %v", got, err)
						}
					} else {
						var got [][]byte
						switch {
						case helpers && api == "legacy":
							got, err = objectcausal.ReadHelpersLegacy()
						case helpers:
							got, err = objectcausal.ReadHelpersModern(ctx)
						case api == "legacy":
							got, err = objectcausal.ReadLegacy()
						default:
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
							return frame.Function != root+"."+function
						})
						if reached, _, err := consumer.Attribute(root, []storeaudit.Record{incomplete}); err == nil || len(reached) != 0 {
							t.Fatalf("same-bucket record without native causal frames reached %v, error %v", reached, err)
						}
					}
					key := func(store string, ordinal int) register.SiteKey {
						if helpers {
							if ordinal%2 == 1 {
								leaf, native := "readLegacy", legacy
								if api == "modern" {
									leaf, native = "readModern", modern
								}
								return register.SiteKey{Package: root, Function: leaf, Call: native, Store: store}
							}
							ordinal /= 2
						}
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
								if reached[entry.SiteKey] != slices.Contains(row.want, entry.SiteKey) {
									t.Errorf("reached[%s] = %t, want %v", entry.SiteKey, reached[entry.SiteKey], row.want)
								}
							}
						})
					}
				})
			}
		})
	}
	recordRequests := func(t *testing.T, wantSubjects []string, run func()) []storeaudit.Record {
		t.Helper()
		path := filepath.Join(t.TempDir(), "records.jsonl")
		t.Setenv("ENVOY_STOREAUDIT_SITES", path)
		run()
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
		if !slices.Equal(subjects, wantSubjects) {
			t.Fatalf("confirmed subjects = %v, want %v", subjects, wantSubjects)
		}
		return records
	}
	assertReached := func(t *testing.T, records []storeaudit.Record, want ...register.SiteKey) {
		t.Helper()
		reached, unlisted, err := consumer.Attribute(root, records)
		if err != nil || len(unlisted) != 0 || len(reached) != len(want) {
			t.Fatalf("reached %v, unlisted %v, error %v, want %v; actual confirmed records: %+v", reached, unlisted, err, want, records)
		}
		for _, entry := range list.Sites {
			if reached[entry.SiteKey] != slices.Contains(want, entry.SiteKey) {
				t.Errorf("reached[%s] = %t, want %v", entry.SiteKey, reached[entry.SiteKey], want)
			}
		}
	}
	withoutFrames := func(t *testing.T, record storeaudit.Record, omit func(storeaudit.Frame) bool) storeaudit.Record {
		t.Helper()
		frames := slices.DeleteFunc(slices.Clone(record.Frames), omit)
		if len(frames) == len(record.Frames) {
			t.Fatal("native evidence omission removed no frames")
		}
		record.Frames = frames
		return record
	}
	assertRefused := func(t *testing.T, record storeaudit.Record) {
		t.Helper()
		reached, _, err := consumer.Attribute(root, []storeaudit.Record{record})
		if err == nil || len(reached) != 0 {
			t.Fatalf("record without required native evidence reached %v, error %v; record: %+v", reached, err, record)
		}
	}
	key := func(function, call string, ordinal int) register.SiteKey {
		return register.SiteKey{Package: root, Function: function, Call: call, Store: "OBJ_A", Ordinal: ordinal}
	}
	t.Run("mixed stream APIs", func(t *testing.T) {
		records := recordRequests(t, []string{"$JS.API.STREAM.INFO.OBJ_A", "$JS.API.STREAM.INFO.OBJ_A"}, func() {
			if err := objectcausal.MixedStreamAPIs(ctx, js, typed); err != nil {
				t.Fatal(err)
			}
		})
		legacyKey := key("MixedStreamAPIs", root+".mixedStreamAPIs", 0)
		modernKey := key("MixedStreamAPIs", root+".mixedStreamAPIs", 1)
		for _, row := range []struct {
			name     string
			selected []int
			want     []register.SiteKey
		}{
			{"complete", []int{0, 1}, []register.SiteKey{legacyKey, modernKey}},
			{"modern omitted", []int{0}, []register.SiteKey{legacyKey}},
			{"legacy omitted", []int{1}, []register.SiteKey{modernKey}},
		} {
			t.Run(row.name, func(t *testing.T) {
				var selected []storeaudit.Record
				for _, i := range row.selected {
					selected = append(selected, records[i])
				}
				assertReached(t, selected, row.want...)
			})
		}
		for i, api := range []string{"legacy", "modern"} {
			t.Run(api+" native evidence omitted", func(t *testing.T) {
				incomplete := withoutFrames(t, records[i], func(frame storeaudit.Frame) bool {
					return strings.HasPrefix(frame.Function, "github.com/nats-io/nats")
				})
				assertRefused(t, incomplete)
			})
		}
	})
	for _, api := range []string{"legacy", "modern"} {
		t.Run("mixed operations "+api, func(t *testing.T) {
			function, helper := "MixedOperationsLegacy", "mixedOperationsLegacy"
			if api == "modern" {
				function, helper = "MixedOperationsModern", "mixedOperationsModern"
			}
			records := recordRequests(t, []string{"$JS.API.STREAM.MSG.GET.OBJ_A", "$JS.API.STREAM.MSG.GET.OBJ_A"}, func() {
				var got []byte
				var err error
				if api == "legacy" {
					got, err = objectcausal.MixedOperationsLegacy()
				} else {
					got, err = objectcausal.MixedOperationsModern(ctx)
				}
				if err != nil || !bytes.Equal(got, []byte("A")) {
					t.Fatalf("mixed metadata and receiver read = %q, %v", got, err)
				}
			})
			metadataKey := key(function, root+"."+helper, 0)
			receiverKey := key(function, root+"."+helper, 1)
			for _, row := range []struct {
				name     string
				selected []int
				want     []register.SiteKey
			}{
				{"complete", []int{0, 1}, []register.SiteKey{metadataKey, receiverKey}},
				{"receiver omitted", []int{0}, []register.SiteKey{metadataKey}},
				{"metadata omitted", []int{1}, []register.SiteKey{receiverKey}},
			} {
				t.Run(row.name, func(t *testing.T) {
					var selected []storeaudit.Record
					for _, i := range row.selected {
						selected = append(selected, records[i])
					}
					assertReached(t, selected, row.want...)
				})
			}
			t.Run("metadata operation evidence omitted", func(t *testing.T) {
				incomplete := withoutFrames(t, records[0], func(frame storeaudit.Frame) bool {
					return strings.HasPrefix(frame.Function, "github.com/nats-io/nats") && strings.HasSuffix(frame.Function, ".(*obs).GetInfo")
				})
				assertRefused(t, incomplete)
			})
			t.Run("receiver role evidence omitted", func(t *testing.T) {
				incomplete := withoutFrames(t, records[1], func(frame storeaudit.Frame) bool {
					return strings.HasPrefix(frame.Function, "github.com/nats-io/nats") &&
						(strings.HasSuffix(frame.Function, ".(*obs).Get") || strings.HasSuffix(frame.Function, ".(*obs).get"))
				})
				assertRefused(t, incomplete)
			})
		})
	}
	t.Run("mixed object APIs", func(t *testing.T) {
		records := recordRequests(t, []string{
			"$JS.API.STREAM.MSG.GET.OBJ_A", "$JS.API.STREAM.MSG.GET.OBJ_A",
			"$JS.API.STREAM.MSG.GET.OBJ_A", "$JS.API.STREAM.MSG.GET.OBJ_A",
		}, func() {
			got, err := objectcausal.MixedReadAPIs(ctx)
			if err != nil || len(got) != 2 || !bytes.Equal(got[0], []byte("A")) || !bytes.Equal(got[1], []byte("A")) {
				t.Fatalf("mixed native reads = %q, %v", got, err)
			}
		})
		legacyReceiver := key("MixedReadAPIs", root+".mixedReadAPIs", 0)
		modernReceiver := key("MixedReadAPIs", root+".mixedReadAPIs", 1)
		legacyLink := key("mixedReadAPIs", legacy, 0)
		modernLink := key("mixedReadAPIs", modern, 0)
		for _, row := range []struct {
			name     string
			selected []int
			want     []register.SiteKey
		}{
			{"complete", []int{0, 1, 2, 3}, []register.SiteKey{legacyReceiver, legacyLink, modernReceiver, modernLink}},
			{"modern omitted", []int{0, 1}, []register.SiteKey{legacyReceiver, legacyLink}},
			{"legacy omitted", []int{2, 3}, []register.SiteKey{modernReceiver, modernLink}},
			{"legacy receiver only", []int{0}, []register.SiteKey{legacyReceiver}},
			{"legacy link only", []int{1}, []register.SiteKey{legacyLink}},
			{"modern receiver only", []int{2}, []register.SiteKey{modernReceiver}},
			{"modern link only", []int{3}, []register.SiteKey{modernLink}},
			{"receivers omitted", []int{1, 3}, []register.SiteKey{legacyLink, modernLink}},
			{"links omitted", []int{0, 2}, []register.SiteKey{legacyReceiver, modernReceiver}},
		} {
			t.Run(row.name, func(t *testing.T) {
				var selected []storeaudit.Record
				for _, i := range row.selected {
					selected = append(selected, records[i])
				}
				assertReached(t, selected, row.want...)
			})
		}
		for i, api := range []string{"legacy", "modern"} {
			t.Run(api+" role evidence omitted", func(t *testing.T) {
				incomplete := withoutFrames(t, records[2*i], func(frame storeaudit.Frame) bool {
					return strings.HasPrefix(frame.Function, "github.com/nats-io/nats") &&
						(strings.HasSuffix(frame.Function, ".(*obs).Get") || strings.HasSuffix(frame.Function, ".(*obs).get"))
				})
				assertRefused(t, incomplete)
			})
		}
	})
}
