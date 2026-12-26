//go:build storeaudit

package storesites

import (
	"bytes"
	"encoding/json"
	"errors"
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
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/requestboundary"
	"github.com/sjawhar/envoy/internal/storeaudit"
	register "github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/internal/testnats"
)

type requestBoundaryCandidate struct {
	ID         uint64 `json:"id"`
	Event      string `json:"event"`
	Subject    string `json:"subject"`
	LocalAddr  string `json:"local_addr"`
	RemoteAddr string `json:"remote_addr"`
	storeaudit.Record
}

func TestRecordedRequestsKeepExecutionBoundaries(t *testing.T) {
	const root = "github.com/sjawhar/envoy/internal/lint/storesites/testdata/requestboundary"
	const subject = "$JS.API.STREAM.INFO.S"
	list := register.List{
		Sites: []register.Site{
			site(root, "Named", streamInfo, "S", 0, register.VerbInfo),
			site(root, "alternate", streamInfo, "S", 0, register.VerbInfo),
			site(root, "Literal", streamInfo, "S", 0, register.VerbInfo),
			site(root, "chooseLiteral", streamInfo, "S", 0, register.VerbInfo),
			site(root, "Transparent", streamInfo, "S", 0, register.VerbInfo),
			site(root, "transparentMiddle", root+".transparentLeaf", "S", 0, register.VerbInfo),
			site(root, "ObserverInner", streamInfo, "S", 0, register.VerbInfo),
			site(root, "ObserverOuter", streamInfo, "S", 0, register.VerbInfo),
			site(root, "ObserverHelperOuter", root+".observerHelper", "S", 0, register.VerbInfo),
			site(root, "Interface", root+".interfaceWithin", "S", 0, register.VerbInfo),
			site(root, "Asserted", root+".assertedWithin", "S", 0, register.VerbInfo),
			site(root, "MultiOperation", root+".multiOperation", "S", 0, register.VerbDelete, register.VerbInfo),
			site(root, "SiblingOperations", root+".multiOperation", "S", 0, register.VerbDelete, register.VerbInfo),
			site(root, "SiblingOperations", root+".multiOperation", "S", 1, register.VerbDelete, register.VerbInfo),
			site(root, "NativeInterface", root+".nativeWithin", "S", 0, register.VerbInfo),
			site(root, "RawUnhooked", "(*github.com/nats-io/nats.go.Conn).RequestWithContext", "S", 0, register.VerbInfo),
			site(root, "RawCallback", root+".rawMessage", "S", 0, register.VerbInfo),
		},
		Helpers: []register.Helper{
			{Call: root + ".transparentLeaf", Param: 1, Names: register.FormStream, Verbs: []register.Verb{register.VerbInfo}},
			{Call: "(" + root + ".streamLookup).StreamInfo", Param: 0, Names: register.FormStream, Verbs: []register.Verb{register.VerbInfo}},
			{Call: "(" + root + ".nativeLookup).StreamInfo", Param: 0, Names: register.FormStream, Verbs: []register.Verb{register.VerbInfo}},
		},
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
		t.Fatalf("request-boundary fixture loading: %v", loaded)
	}
	graph, err := checker.Analyze([]*analysis.Analyzer{IndexAnalyzer(list, []string{root})}, loaded, &checker.Options{Sequential: true})
	if err != nil {
		t.Fatal(err)
	}
	for action := range graph.All() {
		if action.Err != nil || len(action.Diagnostics) != 0 {
			t.Fatalf("request-boundary fixture analysis: %v, %v", action.Err, action.Diagnostics)
		}
	}
	if len(graph.Roots) != 1 || graph.Roots[0].Result == nil {
		t.Fatalf("request-boundary fixture results: %v", graph.Roots)
	}
	index := graph.Roots[0].Result.(*register.Index)
	consumer, err := storeaudit.NewAttributor(index)
	if err != nil {
		t.Fatal(err)
	}
	_, uri := testnats.Start(t)
	conn, err := bus.Dial("request-boundary", []string{uri}, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := bus.RecordedJetStream(conn, testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	requestboundary.Legacy = js
	t.Cleanup(func() { requestboundary.Legacy = nil })

	key := func(function, call string) register.SiteKey {
		return register.SiteKey{Package: root, Function: function, Call: call, Store: "S", Ordinal: 0}
	}
	assertKeys := func(t *testing.T, records []storeaudit.Record, want []register.SiteKey) {
		t.Helper()
		reached, unlisted, err := consumer.Attribute(root, records)
		if err != nil || len(unlisted) != 0 || len(reached) != len(want) {
			t.Fatalf("reached %v, unlisted %v, error %v; want exactly %v; confirmed records: %+v", reached, unlisted, err, want, records)
		}
		for _, entry := range list.Sites {
			if reached[entry.SiteKey] != slices.Contains(want, entry.SiteKey) {
				t.Errorf("reached[%s] = %t, want exactly %v", entry.SiteKey, reached[entry.SiteKey], want)
			}
		}
	}
	assertRefused := func(t *testing.T, record storeaudit.Record) {
		t.Helper()
		reached, unlisted, err := consumer.Attribute(root, []storeaudit.Record{record})
		if err == nil || len(reached) != 0 || len(unlisted) != 0 {
			t.Fatalf("incomplete request reached %v, unlisted %v, error %v; want refusal with no keys", reached, unlisted, err)
		}
	}
	withoutFrames := func(t *testing.T, record storeaudit.Record, omit func(storeaudit.Frame) bool) storeaudit.Record {
		t.Helper()
		frames := slices.DeleteFunc(slices.Clone(record.Frames), omit)
		if len(frames) == len(record.Frames) {
			t.Fatal("required evidence omission removed no frames")
		}
		record.Frames = frames
		return record
	}
	firstCaller := func(record storeaudit.Record) string {
		for _, frame := range record.Frames {
			if strings.HasPrefix(frame.Function, root+".") {
				return strings.TrimPrefix(frame.Function, root+".")
			}
		}
		return ""
	}
	nativeDepth := func(record storeaudit.Record) int {
		depth := 0
		for _, frame := range record.Frames {
			if strings.ReplaceAll(frame.Function, "%2e", ".") == "github.com/nats-io/nats.go.(*js).StreamInfo" {
				depth++
			}
		}
		return depth
	}
	readCandidates := func(t *testing.T, path string) ([]requestBoundaryCandidate, map[uint64]string) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var candidates []requestBoundaryCandidate
		seen, ends := map[uint64]bool{}, map[uint64]string{}
		for line := range bytes.Lines(data) {
			var event requestBoundaryCandidate
			if err := json.Unmarshal(line, &event); err != nil {
				t.Fatal(err)
			}
			if event.ID == 0 {
				t.Fatalf("recorder event has no causal identity: %+v", event)
			}
			switch event.Event {
			case "candidate":
				if seen[event.ID] || ends[event.ID] != "" {
					t.Fatalf("duplicate or out-of-order candidate %d", event.ID)
				}
				raw := slices.ContainsFunc(event.Frames, func(frame storeaudit.Frame) bool {
					return frame.Function == "github.com/sjawhar/envoy/internal/siterecord.Raw"
				})
				if event.Subject != subject || event.Store != "S" || event.Verb != register.VerbInfo || event.LocalAddr != conn.LocalAddr() || event.RemoteAddr == "" || firstCaller(event.Record) == "" || nativeDepth(event.Record) == 0 && !raw {
					t.Fatalf("candidate lacks native/raw application/connection evidence: %+v", event)
				}
				seen[event.ID] = true
				candidates = append(candidates, event)
			case "confirmed", "dropped":
				if !seen[event.ID] || ends[event.ID] != "" {
					t.Fatalf("orphan or duplicate terminal for %d: %s", event.ID, event.Event)
				}
				ends[event.ID] = event.Event
			default:
				t.Fatalf("unexpected recorder event %q", event.Event)
			}
		}
		if len(ends) != len(candidates) {
			t.Fatalf("candidates without terminal evidence: %+v, ends %v", candidates, ends)
		}
		return candidates, ends
	}
	for _, row := range []struct {
		name    string
		run     func() (*nats.StreamInfo, error)
		callers []string
		want    []register.SiteKey
	}{
		{"named replacement", func() (*nats.StreamInfo, error) { return requestboundary.Named(true) }, []string{"alternate"}, []register.SiteKey{key("alternate", streamInfo)}},
		{"named incoming", func() (*nats.StreamInfo, error) { return requestboundary.Named(false) }, []string{"chooseNamed"}, []register.SiteKey{key("Named", streamInfo)}},
		{"literal replacement", func() (*nats.StreamInfo, error) { return requestboundary.Literal(true) }, []string{"chooseLiteral.1", "chooseLiteral.func1"}, []register.SiteKey{key("chooseLiteral", streamInfo)}},
		{"literal incoming", func() (*nats.StreamInfo, error) { return requestboundary.Literal(false) }, []string{"chooseLiteral"}, []register.SiteKey{key("Literal", streamInfo)}},
		{"transparent helper levels", requestboundary.Transparent, []string{"transparentLeaf"}, []register.SiteKey{key("Transparent", streamInfo), key("transparentMiddle", root+".transparentLeaf")}},
		{"typed interface forwarding", requestboundary.Interface, []string{"forwardLookup"}, []register.SiteKey{key("Interface", root+".interfaceWithin")}},
		{"typed asserted interface forwarding", requestboundary.Asserted, []string{"forwardLookup"}, []register.SiteKey{key("Asserted", root+".assertedWithin")}},
		{"typed direct native interface", requestboundary.NativeInterface, []string{"nativeWithin"}, []register.SiteKey{key("NativeInterface", root+".nativeWithin")}},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "records.jsonl")
			t.Setenv("ENVOY_STOREAUDIT_SITES", path)
			if _, err := row.run(); !errors.Is(err, nats.ErrStreamNotFound) {
				t.Fatalf("fixture request returned %v, want stream not found", err)
			}
			candidates, ends := readCandidates(t, path)
			if len(candidates) != 1 || ends[candidates[0].ID] != "confirmed" || !slices.Contains(row.callers, firstCaller(candidates[0].Record)) || nativeDepth(candidates[0].Record) != 1 {
				t.Fatalf("request evidence = %+v, ends %v; want one confirmed request through one of %v", candidates, ends, row.callers)
			}
			assertKeys(t, []storeaudit.Record{candidates[0].Record}, row.want)
			if row.name == "typed interface forwarding" {
				incomplete := withoutFrames(t, candidates[0].Record, func(frame storeaudit.Frame) bool {
					return strings.HasPrefix(frame.Function, root+".") &&
						(strings.HasSuffix(frame.Function, ".forwardLookup") || strings.HasSuffix(frame.Function, ".forwardedLookup.StreamInfo"))
				})
				assertRefused(t, incomplete)
				incomplete = withoutFrames(t, incomplete, func(frame storeaudit.Frame) bool {
					return strings.Contains(strings.ReplaceAll(frame.Function, "%2e", "."), "github.com/nats-io/nats.go.") ||
						strings.HasPrefix(frame.Function, "github.com/sjawhar/envoy/internal/siterecord.")
				})
				assertRefused(t, incomplete)
			}
			assertKeys(t, nil, nil)
		})
	}
	t.Run("multi-operation helper keeps one public key", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "records.jsonl")
		t.Setenv("ENVOY_STOREAUDIT_SITES", path)
		if err := requestboundary.MultiOperation(); !errors.Is(err, nats.ErrStreamNotFound) {
			t.Fatalf("multi-operation fixture returned %v, want stream not found", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var candidates []requestBoundaryCandidate
		ends := map[uint64]string{}
		for line := range bytes.Lines(data) {
			var event requestBoundaryCandidate
			if err := json.Unmarshal(line, &event); err != nil {
				t.Fatal(err)
			}
			if event.Event == "candidate" {
				candidates = append(candidates, event)
			} else {
				ends[event.ID] = event.Event
			}
		}
		if len(candidates) != 2 || ends[candidates[0].ID] != "confirmed" || ends[candidates[1].ID] != "confirmed" {
			t.Fatalf("multi-operation evidence = %+v, ends %v", candidates, ends)
		}
		if candidates[0].Subject != "$JS.API.STREAM.INFO.S" || candidates[1].Subject != "$JS.API.STREAM.DELETE.S" {
			t.Fatalf("multi-operation subjects = %q, %q", candidates[0].Subject, candidates[1].Subject)
		}
		want := []register.SiteKey{key("MultiOperation", root+".multiOperation")}
		assertKeys(t, []storeaudit.Record{candidates[0].Record, candidates[1].Record}, want)
		assertKeys(t, []storeaudit.Record{candidates[0].Record}, want)
		assertKeys(t, []storeaudit.Record{candidates[1].Record}, want)
		mismatched := candidates[0].Record
		mismatched.Verb = register.VerbDelete
		if reached, _, err := consumer.Attribute(root, []storeaudit.Record{mismatched}); err == nil || len(reached) != 0 {
			t.Fatalf("StreamInfo record with Delete verb reached %v, error %v", reached, err)
		}
	})
	t.Run("same-line siblings cannot share one confirmed request", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "records.jsonl")
		t.Setenv("ENVOY_STOREAUDIT_SITES", path)
		if err := requestboundary.SiblingOperations(); !errors.Is(err, nats.ErrStreamNotFound) {
			t.Fatalf("sibling fixture returned %v, want stream not found", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var retained []requestBoundaryCandidate
		ends := map[uint64]string{}
		count := 0
		for line := range bytes.Lines(data) {
			var event requestBoundaryCandidate
			if err := json.Unmarshal(line, &event); err != nil {
				t.Fatal(err)
			}
			if event.Event == "candidate" {
				count++
				if event.Subject == subject {
					retained = append(retained, event)
				}
			} else {
				ends[event.ID] = event.Event
			}
		}
		if count != 4 || len(retained) != 2 || len(ends) != 4 {
			t.Fatalf("sibling evidence has %d candidates, retained %+v, ends %v", count, retained, ends)
		}
		for _, candidate := range retained {
			if ends[candidate.ID] != "confirmed" || firstCaller(candidate.Record) != "multiOperation" || nativeDepth(candidate.Record) != 1 {
				t.Fatalf("sibling request lacks independent confirmation: %+v, ends %v", candidate, ends)
			}
			assertRefused(t, candidate.Record)
		}
		assertKeys(t, nil, nil)
	})
	t.Run("typed raw transport loads without invented confirmation", func(t *testing.T) {
		rawKey := key("RawUnhooked", "(*github.com/nats-io/nats.go.Conn).RequestWithContext")
		typed := false
		for _, indexed := range index.Sites {
			if !slices.Contains(indexed.Keys, rawKey) {
				continue
			}
			for _, location := range indexed.Runtime {
				typed = typed || location.Target != nil && location.Target.Package == "github.com/nats-io/nats.go" && location.Target.Function == "(*Conn).RequestWithContext"
			}
		}
		if !typed {
			t.Fatalf("unhooked key %s has no typed Conn transport target", rawKey)
		}
		path := filepath.Join(t.TempDir(), "records.jsonl")
		t.Setenv("ENVOY_STOREAUDIT_SITES", path)
		ctx := testnats.Context(t)
		answer, err := requestboundary.RawUnhooked(ctx, conn)
		if err != nil || answer == nil || !bytes.Contains(answer.Data, []byte("stream not found")) {
			t.Fatalf("unhooked transport reply = %+v, error %v", answer, err)
		}
		if data, err := os.ReadFile(path); !errors.Is(err, os.ErrNotExist) && (err != nil || len(data) != 0) {
			t.Fatalf("unhooked transport invented recording %q, error %v", data, err)
		}
		assertKeys(t, nil, nil)
		wrong := *index
		wrong.Sites = slices.Clone(index.Sites)
		for i := range wrong.Sites {
			if !slices.Contains(wrong.Sites[i].Keys, rawKey) {
				continue
			}
			wrong.Sites[i].Runtime = slices.Clone(wrong.Sites[i].Runtime)
			for j := range wrong.Sites[i].Runtime {
				location := &wrong.Sites[i].Runtime[j]
				if location.Target != nil && location.Target.Package == "github.com/nats-io/nats.go" {
					target := *location.Target
					target.Function = "JetStreamManager.UnknownRequest"
					location.Target = &target
				}
			}
		}
		if _, err := storeaudit.NewAttributor(&wrong); err == nil || !strings.Contains(err.Error(), "unknown native target") {
			t.Fatalf("unknown JetStream target error = %v", err)
		}
	})
	t.Run("parameterized raw publication callback", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "records.jsonl")
		t.Setenv("ENVOY_STOREAUDIT_SITES", path)
		ctx := testnats.Context(t)
		answer, err := requestboundary.RawCallback(ctx, conn)
		if err != nil || answer == nil || !bytes.Contains(answer.Data, []byte("stream not found")) {
			t.Fatalf("raw callback reply = %+v, error %v", answer, err)
		}
		candidates, ends := readCandidates(t, path)
		if len(candidates) != 1 || ends[candidates[0].ID] != "confirmed" || firstCaller(candidates[0].Record) != "rawMessage" || nativeDepth(candidates[0].Record) != 0 {
			t.Fatalf("raw callback evidence = %+v, ends %v; want one independently confirmed raw request", candidates, ends)
		}
		assertKeys(t, []storeaudit.Record{candidates[0].Record}, []register.SiteKey{key("RawCallback", root+".rawMessage")})
		incomplete := withoutFrames(t, candidates[0].Record, func(frame storeaudit.Frame) bool {
			return frame.Function == "github.com/sjawhar/envoy/internal/siterecord.Raw"
		})
		assertRefused(t, incomplete)
		incomplete = withoutFrames(t, candidates[0].Record, func(frame storeaudit.Frame) bool {
			return frame.Function == root+".rawMessage"
		})
		if reached, unlisted, err := consumer.Attribute(root, []storeaudit.Record{incomplete}); len(reached) != 0 || err == nil && len(unlisted) != 1 {
			t.Fatalf("raw request without its publication caller reached %v, unlisted %v, error %v", reached, unlisted, err)
		}
		assertKeys(t, nil, nil)
	})
	for _, phase := range []string{"RequestSent", "ResponseReceived"} {
		t.Run(phase, func(t *testing.T) {
			for _, outer := range []struct {
				name   string
				run    func(string) (*nats.StreamInfo, error)
				caller string
				key    register.SiteKey
			}{
				{"direct", requestboundary.ObserverOuter, "ObserverOuter", key("ObserverOuter", streamInfo)},
				{"helper", requestboundary.ObserverHelperOuter, "observerHelper", key("ObserverHelperOuter", root+".observerHelper")},
			} {
				t.Run(outer.name, func(t *testing.T) {
					path := filepath.Join(t.TempDir(), "records.jsonl")
					t.Setenv("ENVOY_STOREAUDIT_SITES", path)
					var nestedErr error
					entered := false
					var sent, answered []string
					reenter := func() {
						if entered {
							return
						}
						entered = true
						_, nestedErr = requestboundary.ObserverInner()
					}
					traced, err := bus.RecordedJetStream(conn, testnats.MaxWait(t), nats.ClientTrace{
						RequestSent: func(observed string, _ []byte) {
							sent = append(sent, observed)
							if observed == subject && phase == "RequestSent" {
								reenter()
							}
						},
						ResponseReceived: func(observed string, _ []byte, _ nats.Header) {
							answered = append(answered, observed)
							if observed == subject && phase == "ResponseReceived" {
								reenter()
							}
						},
					})
					if err != nil {
						t.Fatal(err)
					}
					requestboundary.Legacy = traced
					t.Cleanup(func() { requestboundary.Legacy = js })
					filter := ""
					var wantOuterErr error = nats.ErrStreamNotFound
					wantAnswered := []string{subject, subject}
					if phase == "RequestSent" {
						filter = strings.Repeat("x", int(conn.MaxPayload())+1)
						wantOuterErr = nats.ErrMaxPayload
						wantAnswered = []string{subject}
					}
					if _, err := outer.run(filter); !errors.Is(err, wantOuterErr) {
						t.Fatalf("outer request returned %v, want %v", err, wantOuterErr)
					}
					if !entered || !errors.Is(nestedErr, nats.ErrStreamNotFound) {
						t.Fatalf("observer entered = %t, inner error = %v; want one nested stream-not-found request", entered, nestedErr)
					}
					if !slices.Equal(sent, []string{subject, subject}) || !slices.Equal(answered, wantAnswered) {
						t.Fatalf("trace sent %v, answered %v; want two same-subject requests and answers %v", sent, answered, wantAnswered)
					}
					candidates, ends := readCandidates(t, path)
					if len(candidates) != 2 {
						t.Fatalf("got %d candidates, want independent outer and inner requests: %+v", len(candidates), candidates)
					}
					var innerID, outerID uint64
					byID := map[uint64]storeaudit.Record{}
					for _, candidate := range candidates {
						byID[candidate.ID] = candidate.Record
						switch caller := firstCaller(candidate.Record); caller {
						case "ObserverInner":
							if innerID != 0 || nativeDepth(candidate.Record) != 2 || !slices.ContainsFunc(candidate.Frames, func(frame storeaudit.Frame) bool { return frame.Function == root+"."+outer.key.Function }) {
								t.Fatalf("inner request lost its distinct native ancestry: %+v", candidate)
							}
							innerID = candidate.ID
						case outer.caller:
							if outerID != 0 || nativeDepth(candidate.Record) != 1 {
								t.Fatalf("outer request has unexpected native ancestry: %+v", candidate)
							}
							outerID = candidate.ID
						default:
							t.Fatalf("unexpected request-specific caller %q: %+v", caller, candidate)
						}
					}
					if innerID == 0 || outerID == 0 || innerID == outerID || ends[innerID] != "confirmed" {
						t.Fatalf("request identities inner %d, outer %d; terminal evidence %v", innerID, outerID, ends)
					}
					innerKey := key("ObserverInner", streamInfo)
					var confirmed []storeaudit.Record
					for _, candidate := range candidates {
						if ends[candidate.ID] == "confirmed" {
							confirmed = append(confirmed, candidate.Record)
						}
					}
					if phase == "RequestSent" {
						if ends[outerID] != "dropped" || len(confirmed) != 1 {
							t.Fatalf("oversized outer request ended %q; confirmed %d requests, want only the inner", ends[outerID], len(confirmed))
						}
						assertKeys(t, confirmed, []register.SiteKey{innerKey})
					} else {
						if ends[outerID] != "confirmed" || len(confirmed) != 2 {
							t.Fatalf("response observer ended requests %v, want two independent confirmations", ends)
						}
						t.Run("complete", func(t *testing.T) {
							assertKeys(t, confirmed, []register.SiteKey{innerKey, outer.key})
						})
						t.Run("outer withheld by identity", func(t *testing.T) {
							assertKeys(t, []storeaudit.Record{byID[innerID]}, []register.SiteKey{innerKey})
						})
						t.Run("inner withheld by identity", func(t *testing.T) {
							assertKeys(t, []storeaudit.Record{byID[outerID]}, []register.SiteKey{outer.key})
						})
					}
					assertKeys(t, nil, nil)
				})
			}
		})
	}
}
