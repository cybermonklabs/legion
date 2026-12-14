package envoyload

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/jsapitap"
)

// apiAssemblyReads are the contract capture's /metrics answers of each listener lifetime, in the
// order the capture took them: api-a's seven cuts, then api-b's two after the restart.
var apiAssemblyReads = []struct{ instance, name string }{
	{"api-a", "api/api-lifetime-start"}, {"api-a", "api/calls/cut-before-calls"}, {"api-a", "api/calls/cut-after-calls"},
	{"api-a", "api/calls/cut-after-held-publish"}, {"api-a", "api-valid"}, {"api-a", "api-raw-refusal"}, {"api-a", "api-lifetime-before"},
	{"api-b", "api/restart/held-at-startup"}, {"api-b", "api-lifetime-after"},
}

// apiAssemblyServers are the contract capture's three servers, each of whose own log the capture
// keeps as servers/<name>.log.
var apiAssemblyServers = []string{"nats-0", "nats-1", "nats-2"}

// apiHeldPublishEvidence is the evidence of the contract capture's held publish, the operation
// apiHeldPublish builds: its native result, its settled report and the listener's count of its
// outcome across the two cuts around it.
func apiHeldPublishEvidence(t *testing.T) APIOperationEvidence {
	t.Helper()
	open, closing := ReadAPICut(apiCaptured(t, "api/calls/cut-after-calls", 2).read), ReadAPICut(apiCaptured(t, "api/calls/cut-after-held-publish", 3).read)
	delta := closing.OperationCount("stored_publish", "publish", "success", "none") - open.OperationCount("stored_publish", "publish", "success", "none")
	settled := apiSettledOf(t, apiHookEvents(t, "api/calls/events.json.gz"), 905)
	return APIOperationEvidence{
		Event: "contract-held-publish", Caller: "stored_publish", Kind: "publish",
		Native:  apiNativeOf(t, "api/calls/operation-settled/held-publish.json"),
		Settled: &settled, SettledReport: apiSettledRef("operation-settled/held-publish.json"), ProgramDelta: &delta,
		Coverage: APIOperationCoverage{Kind: APICoverageOneOperation},
	}
}

// apiAssemblyInput is the contract capture's evidence as a run gives it to the assembler, with the
// attempt's store the cuts' answers are written to: each listener lifetime's /metrics answers with
// the host's readings around them and the request tap's sample before each; api-b's host reading
// before its exec (api-a started before the capture's first reading, so it has none); the three
// servers' own logs; the held publish; and the h-v-api-accounting proof the capture's native
// command gives at the harness commit. Three parts are derived, each labelled: the capture keeps no
// record of the request tap, so each prefix holds as many requests as the recorder's last sample
// counts; it keeps no reply view, so each lifetime's requests get as many JSON replies of each code
// as its last cut counts answers of that code; and its /connz reads list controlled connections
// with the capture's server process id, including a generation's other clients, another
// generation's and the observer's.
func apiAssemblyInput(t *testing.T) (APIAssemblyInput, memoryStore) {
	t.Helper()
	captured := map[string]apiCapturedCut{}
	for _, r := range apiAssemblyReads {
		captured[r.name] = apiCaptured(t, r.name, 0)
	}
	beforeExec := captured["api-lifetime-before"].hostAfter
	generations := []ProgramLifetime{
		{ProgramGeneration: ProgramGeneration{Program: cmdListener, Generation: 1}, MachineID: "contract-api", InstanceID: "api-a",
			NATSUser: "envoy-listener-api-a", AdditionalNATSUsers: []string{"envoy-listener-denied"}, InboxPrefixes: apiLifetimePrefixes},
		{ProgramGeneration: ProgramGeneration{Program: cmdListener, Generation: 2}, MachineID: "contract-api", InstanceID: "api-b",
			NATSUser: "envoy-listener-api-b", InboxPrefixes: []string{"_INBOX.api-b"}, Started: beforeExec},
	}
	lifetimes, err := NewProgramLifetimes(generations, []HarnessObserverIdentity{{Name: "recorder", NATSUser: "harness-audit", InboxPrefixes: []string{"_INBOX.harness-audit"}}})
	if err != nil {
		t.Fatal(err)
	}
	in := APIAssemblyInput{
		HarnessCommit: testHarnessCommit,
		Programs: []RunProgram{{Program: cmdListener, MachineID: "contract-api", Generations: []RunGeneration{
			{InstanceID: "api-a", InboxPrefix: "_INBOX.api-a", NATSUser: "envoy-listener-api-a"},
			{InstanceID: "api-b", InboxPrefix: "_INBOX.api-b", NATSUser: "envoy-listener-api-b"},
		}}},
		Lifetimes:            lifetimes,
		ModesNotRun:          []APIModeNotRun{{Program: cmdDispatch, Mode: new("redeliver-webhooks"), Reason: "the contract capture starts no Dispatch"}},
		RecorderSubscribedAt: captured["api/api-lifetime-start"].before.StartedAt,
		Servers:              apiAssemblyServers,
		ClockMargin:          time.Second,
		Operations:           []APIOperationEvidence{apiHeldPublishEvidence(t)},
	}
	for _, r := range apiAssemblyReads {
		c := captured[r.name]
		counts := map[string]int{}
		for prefix, n := range c.before.Counts {
			counts[prefix] = int(n)
		}
		in.Scrapes = append(in.Scrapes, APIScrape{
			Before:  &APIRecorderSample{StartedAt: c.before.StartedAt, EndedAt: c.before.EndedAt, Counts: counts},
			Metrics: []ProgramMetrics{{Program: cmdListener, InstanceID: r.instance, StartedAt: c.hostBefore, CompletedAt: c.hostAfter, Body: c.read.Body}},
		})
	}

	last := captured["api-lifetime-after"]
	in.Requests = map[string][]jsapitap.Request{jsapitap.Unattributed: {}}
	for _, prefix := range lifetimes.Prefixes() {
		requests := []jsapitap.Request{}
		for i := range last.after.Counts[prefix] {
			requests = append(requests, jsapitap.Request{Subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", Reply: fmt.Sprintf("%s.%d", prefix, i)})
		}
		in.Requests[prefix] = requests
	}
	end := last.after.EndedAt.Add(time.Second)
	for _, l := range []struct{ instance, lastCut string }{{"api-a", "api-lifetime-before"}, {"api-b", "api-lifetime-after"}} {
		g := generations[slices.IndexFunc(generations, func(g ProgramLifetime) bool { return g.InstanceID == l.instance })]
		var replies []jsapitap.Request
		for _, prefix := range g.InboxPrefixes {
			replies = append(replies, in.Requests[prefix]...)
		}
		codes := ReadAPICut(captured[l.lastCut].read).Codes()
		for _, code := range slices.Sorted(maps.Keys(codes)) {
			for range codes[code] {
				request := replies[0]
				replies = replies[1:]
				payload := `{"type":"io.nats.jetstream.api.v1.stream_info_response"}`
				if code != "none" {
					payload = fmt.Sprintf(`{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":404,"err_code":%s,"description":"the capture's code"}}`, code)
				}
				in.Replies = append(in.Replies, ReplyObservation{Source: liveReplySource, Offset: int64(len(in.Replies)), Via: request.Reply[:strings.LastIndexByte(request.Reply, '.')],
					Taken: end, Subject: request.Reply, Payload: []byte(payload)})
			}
		}
	}
	in.Fence, in.RecordsReadAt = apiFence(end), end.Add(time.Second)
	read := ConnzRead{ServerID: "NDXUVAGQW3M524SFSTZUYVGCQRB42E45ZOGCAW4KKLIEYGLF6TWFUGER", Now: end, Connections: []ConnzConnection{
		{CID: 10, Name: "api-a-main", AuthorizedUser: "envoy-listener-api-a"},
		{CID: 11, Name: "api-a-operation", AuthorizedUser: "envoy-listener-denied"},
		{CID: 12, Name: "api-b-main", AuthorizedUser: "envoy-listener-api-b"},
		{CID: 13, Name: "recorder", AuthorizedUser: "harness-audit"},
	}}
	in.Connz = []ConnzRead{read, read}

	for _, server := range apiAssemblyServers {
		log := capturedBytes(t, apiContract+"/servers/"+server+".log")
		parts := logParts(server, "servers/"+server+".log", log, len(log)/3, 2*len(log)/3)
		for i := range parts {
			parts[i].ObjectGeneration = "1"
		}
		in.LogParts = append(in.LogParts, parts...)
	}

	lines := apiProofLines(t)
	native := apiProofRun(t, lines, apiProofOutput(t, nil), 0)
	proofEnd, attempt := apiProofEnd(t, apiProofRecordOfRun(native, testHarnessCommit), testHarnessCommit, lines, nil)
	data, err := json.Marshal(proofEnd)
	if err != nil {
		t.Fatal(err)
	}
	in.Proof = &APIProofRun{End: proofEnd, Record: ObjectRef{Object: resultsObject, Bytes: uint64(len(data)), SHA256: sha256Hex(data), ObjectGeneration: "1"}, Attempt: attempt}

	store := newMemoryStore()
	in.Store = store
	return in, store
}

// A run's API evidence assembles comparison.api: each listener lifetime with its cuts read from the
// answers the store now keeps, its intervals, and each cut's outside samples, whose D_lo counts the
// lifetime's denied API requests the servers logged before the sample; the denial logs read whole;
// the held publish; and the same-head proof. ParseAPIEvidence reads the section, comparison-v1 takes
// it, and the API readers judge it as they judge the committed fixture. The one reason it is
// incomplete is api-a's: its exec has no host reading before it, so its first interval does not
// open at zero, and no installation evidence is made up for it.
func TestARunsAPIEvidenceAssemblesASectionTheReadersJudge(t *testing.T) {
	t.Parallel()
	in, store := apiAssemblyInput(t)
	ev, reasons := AssembleAPIEvidence(context.Background(), in)
	if len(reasons) != 1 || !strings.Contains(reasons[0], "listener api-a's first interval does not open at zero") || !strings.Contains(reasons[0], "no host reading before its exec") {
		t.Errorf("the reasons are %q, want only api-a's first interval, which has no host reading before its exec", reasons)
	}

	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseAPIEvidence(raw)
	if err != nil || parsed == nil {
		t.Fatalf("ParseAPIEvidence reads %v (%v)", parsed, err)
	}
	if err := comparisonSchemaError(t, "#/$defs/api", ev); err != nil {
		t.Fatalf("comparison-v1 refuses the section: %v", err)
	}

	if len(parsed.Lifetimes) != 2 {
		t.Fatalf("the section holds %d lifetimes, want api-a and api-b", len(parsed.Lifetimes))
	}
	a, b := parsed.Lifetimes[0], parsed.Lifetimes[1]
	if a.InstanceID != "api-a" || b.InstanceID != "api-b" || a.Status != APIComplete || b.Status != APIComplete || len(a.Cuts) != 7 || len(b.Cuts) != 2 {
		t.Errorf("the lifetimes are %s (%s, %d cuts) and %s (%s, %d cuts), want api-a's seven cuts and api-b's two, both complete",
			a.InstanceID, a.Status, len(a.Cuts), b.InstanceID, b.Status, len(b.Cuts))
	}
	if a.Installation != nil || slices.ContainsFunc(a.Intervals, func(iv APIInterval) bool { return iv.Open.Kind == APIOpenZeroStart }) {
		t.Errorf("api-a holds installation evidence %+v or a zero-start interval, with no host reading before its exec", a.Installation)
	}
	if b.Installation == nil || len(b.Intervals) == 0 || b.Intervals[0].Open.Kind != APIOpenZeroStart || b.Intervals[0].Status != APIComplete {
		t.Errorf("api-b's first interval is %+v with installation %+v, want a complete zero-start interval", b.Intervals, b.Installation)
	}
	names := store.names()
	for _, l := range parsed.Lifetimes {
		for _, c := range l.Cuts {
			if c.Response == nil || !slices.Contains(names, c.Response.Object) {
				t.Errorf("%s's cut %d names the answer %+v, which the store does not hold (%v)", l.InstanceID, c.Index, c.Response, names)
			}
		}
	}
	wantDLo := map[string][]int64{"api-a": {0, 0, 4, 4, 4, 4, 4}, "api-b": {0, 0}}
	for _, l := range parsed.Lifetimes {
		var got []int64
		for _, s := range l.Samples {
			got = append(got, s.Before.DLo)
		}
		if !slices.Equal(got, wantDLo[l.InstanceID]) {
			t.Errorf("%s's samples count D_lo %v, want %v: its denied API requests logged before each sample", l.InstanceID, got, wantDLo[l.InstanceID])
		}
	}
	if !parsed.Denials.Complete || parsed.Denials.Unattributed != 0 || len(parsed.Denials.Parts) != 3*len(apiAssemblyServers) {
		t.Errorf("the denials are %+v, want every server's three parts read whole and every denial attributed", parsed.Denials)
	}
	if parsed.Proof.SourceCommit != testHarnessCommit || parsed.Proof.Verdict != VerdictPass || parsed.Proof.CasesPassed != 10 {
		t.Errorf("the proof reads %+v, want the head's pass of all ten cases", parsed.Proof)
	}
	for _, row := range []struct {
		lifetime APILifetime
		users    []string
	}{{a, []string{"envoy-listener-api-a", "envoy-listener-denied"}}, {b, []string{"envoy-listener-api-b"}}} {
		var got []string
		for _, c := range row.lifetime.Connections {
			got = append(got, c.NATSUser)
		}
		if !slices.Equal(got, row.users) {
			t.Errorf("%s's connections use NATS users %v, want %v without the other generation's or observer's", row.lifetime.InstanceID, got, row.users)
		}
	}

	_, committed := countersReport(t, "h-v-traffic", apiTrafficRecord(t, apiTrafficEvidence(t, testHarnessCommit)))
	_, got := countersReport(t, "h-v-traffic", apiTrafficRecord(t, parsed))
	for _, id := range apiClauses {
		if got[id].Status != committed[id].Status {
			t.Errorf("%s reads %s (%s) on the assembled section, and %s (%s) on the committed fixture", id, got[id].Status, got[id].Detail, committed[id].Status, committed[id].Detail)
		}
	}
}

// The section writes its cuts' answers to the store together, at most apiStoreConcurrency at a
// time: one at a time, a run's hundreds of answers outlast the finalization's bound. Each insert
// here waits until another runs beside it, which one at a time never happens.
func TestTheAPISectionStoresItsCutsTogether(t *testing.T) {
	t.Parallel()
	in, store := apiAssemblyInput(t)
	together := &overlapStore{memoryStore: store}
	together.reached = make(chan struct{})
	together.reach = sync.OnceFunc(func() { close(together.reached) })
	in.Store = together
	_, reasons := AssembleAPIEvidence(context.Background(), in)
	if slices.ContainsFunc(reasons, func(r string) bool { return strings.Contains(r, "storing its answer") }) {
		t.Errorf("an answer was not stored: %q", reasons)
	}
	if together.most < 2 || together.most > apiStoreConcurrency {
		t.Errorf("at most %d inserts ran at once, want 2 to %d", together.most, apiStoreConcurrency)
	}
}

// overlapStore is a store each insert of which waits, at most 2 s, until another insert runs beside
// it, and records the most that ran at once.
type overlapStore struct {
	memoryStore
	mu             sync.Mutex
	inFlight, most int
	reached        chan struct{}
	reach          func()
}

func (s *overlapStore) InsertOnce(ctx context.Context, object, contentType string, data []byte) (ObjectRef, error) {
	s.mu.Lock()
	s.inFlight++
	s.most = max(s.most, s.inFlight)
	if s.inFlight >= 2 {
		s.reach()
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.inFlight--
		s.mu.Unlock()
	}()
	select {
	case <-s.reached:
	case <-time.After(2 * time.Second):
		return ObjectRef{}, fmt.Errorf("insert %s: no other insert ran beside it", object)
	}
	return s.memoryStore.InsertOnce(ctx, object, contentType, data)
}

// Each kind of missing or invalid evidence leaves the section incomplete with a reason of its own,
// and the section shows it rather than filling it in: a read with no host bracket, a cut of
// another lifetime, a reply or request tap that may have lost records, a missing part of a
// server's log, no proof, and another head's proof. A section with no proof has none to give, so
// comparison-v1, which requires the same-head proof, refuses it.
func TestEachKindOfMissingAPIEvidenceGivesItsOwnReason(t *testing.T) {
	t.Parallel()
	base, _ := apiAssemblyInput(t)
	_, baseReasons := AssembleAPIEvidence(context.Background(), base)
	lifetime := func(ev APIEvidence, instance string) APILifetime {
		i := slices.IndexFunc(ev.Lifetimes, func(l APILifetime) bool { return l.InstanceID == instance })
		if i < 0 {
			return APILifetime{}
		}
		return ev.Lifetimes[i]
	}
	// bothIncomplete is a section whose two lifetimes are incomplete, as every later sample is.
	bothIncomplete := func(ev APIEvidence) bool {
		return lifetime(ev, "api-a").Status == APIIncomplete && lifetime(ev, "api-b").Status == APIIncomplete
	}
	for _, row := range []struct {
		name   string
		change func(in *APIAssemblyInput)
		reason string
		shows  func(ev APIEvidence) bool
		schema bool
	}{
		{"a read with no host bracket", func(in *APIAssemblyInput) { in.Scrapes[3].Metrics[0].StartedAt = time.Time{} },
			"listener api-a's /metrics read 3 has no host bracket",
			func(ev APIEvidence) bool {
				cuts := lifetime(ev, "api-a").Cuts
				return len(cuts) == 7 && cuts[3].Status == APIIncomplete && slices.Contains(cuts[3].IncompleteReasons, APICutOutsideHostBracket)
			}, true},
		{"a cut of another lifetime", func(in *APIAssemblyInput) {
			other := in.Scrapes[len(in.Scrapes)-1]
			m := other.Metrics[0]
			m.InstanceID = "api-a"
			in.Scrapes = slices.Insert(in.Scrapes, 7, APIScrape{Before: other.Before, Metrics: []ProgramMetrics{m}})
		}, "listener api-a's cut 7 serves another lifetime",
			func(ev APIEvidence) bool {
				l := lifetime(ev, "api-a")
				return len(l.Cuts) == 8 && len(l.Intervals) == 7 && !maps.Equal(l.Cuts[7].Parts, l.LifetimeID) && l.Intervals[6].Status == APIIncomplete
			}, true},
		{"a reply tap that lost replies", func(in *APIAssemblyInput) {
			in.RepliesLost = TapHealth{Dropped: map[string]int{"_INBOX.api-a.>": 2}}.Check("reply tap")
		}, "the reply tap's record may lack replies",
			bothIncomplete, true},
		{"a request tap that lost requests", func(in *APIAssemblyInput) {
			in.RequestsLost = TapHealth{Reconnects: 1}.Check("request tap")
		}, "the request tap's record may lack requests",
			bothIncomplete, true},
		{"a missing part of a server's log", func(in *APIAssemblyInput) {
			in.LogParts = slices.DeleteFunc(in.LogParts, func(p ServerLogPart) bool { return p.Server == "nats-0" && p.Index == 1 })
		}, "server nats-0: part 1 is missing",
			func(ev APIEvidence) bool {
				return !ev.Denials.Complete && lifetime(ev, "api-a").Status == APIIncomplete
			}, true},
		{"no proof", func(in *APIAssemblyInput) { in.Proof = nil }, "no h-v-api-accounting end record",
			func(ev APIEvidence) bool { return ev.Proof == (APIProof{}) }, false},
		{"another head's proof", func(in *APIAssemblyInput) { in.HarnessCommit = strings.Repeat("e", 40) }, "not the harness commit " + strings.Repeat("e", 40),
			func(ev APIEvidence) bool { return ev.Proof.SourceCommit == testHarnessCommit }, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if slices.ContainsFunc(baseReasons, func(r string) bool { return strings.Contains(r, row.reason) }) {
				t.Fatalf("the unchanged evidence already gives %q: %q", row.reason, baseReasons)
			}
			in, _ := apiAssemblyInput(t)
			row.change(&in)
			ev, reasons := AssembleAPIEvidence(context.Background(), in)
			if !slices.ContainsFunc(reasons, func(r string) bool { return strings.Contains(r, row.reason) }) {
				t.Errorf("the reasons %q name no %q", reasons, row.reason)
			}
			raw, err := json.Marshal(ev)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := ParseAPIEvidence(raw)
			if err != nil || parsed == nil {
				t.Fatalf("ParseAPIEvidence reads %v (%v)", parsed, err)
			}
			if !row.shows(*parsed) {
				t.Errorf("the section does not show it: %s", raw)
			}
			if err := comparisonSchemaError(t, "#/$defs/api", ev); (err == nil) != row.schema {
				t.Errorf("comparison-v1 reads the section with %v, want it taken: %v", err, row.schema)
			}
		})
	}
}
