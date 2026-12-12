package envoyload

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// apiSources is each source of kinds read whole at at.
func apiSources(at time.Time, kinds ...string) []APISampleSource {
	out := make([]APISampleSource, 0, len(kinds))
	for _, k := range kinds {
		out = append(out, APISampleSource{Source: k, Time: at, Complete: true})
	}
	return out
}

// apiLifetimePrefixes are the inbox prefixes of the contract capture's first listener lifetime: its
// own connections and its fixture's clients, which the same process's bank counts.
var apiLifetimePrefixes = []string{"_INBOX.api-a", "_INBOX.capture_api_fixture", "_INBOX.capture_denied_fixture"}

// apiQ is the recorder's requests of a sample on prefixes.
func apiQ(s apiRecorderSample, prefixes ...string) int64 {
	var q int64
	for _, p := range prefixes {
		q += s.Counts[p]
	}
	return q
}

// apiDeniedAt is when the contract capture's denied CONSUMER.INFO was refused: every cut from
// cut-after-calls on is requested after it, so its D counts one.
var apiDeniedAt = time.Date(2026, 12, 12, 8, 16, 58, 579814584, time.UTC)

// apiCapturedLifetime is a lifetime of the contract capture's listener as the comparison writer
// reads it: each captured cut, the interval of each two in order, and each cut's outside samples,
// whose after sample is the last cut's later complete recorder sample. The reply view's P of a code
// is the last cut's own answers of that code, a fake: the capture holds no reply view.
func apiCapturedLifetime(t *testing.T, id APILifetimeIdentity, install *APIInstallation, prefixes []string, names ...string) APILifetime {
	t.Helper()
	var captured []apiCapturedCut
	var cuts []APICut
	for i, name := range names {
		c := apiCaptured(t, name, i)
		captured, cuts = append(captured, c), append(cuts, ReadAPICut(c.read))
	}
	var intervals []APIInterval
	if install != nil {
		intervals = append(intervals, APIZeroStartInterval(cuts[0], install))
	}
	for i := 1; i < len(cuts); i++ {
		intervals = append(intervals, APICutInterval(cuts[i-1], cuts[i]))
	}
	last := captured[len(captured)-1]
	end := last.after.EndedAt.Add(time.Second)
	after := APISampleAfter{TakenAt: end.Add(time.Second), QHi: apiQ(last.after, prefixes...), PHi: cuts[len(cuts)-1].Codes(), Fence: apiFence(end),
		Sources: apiSources(end, APISourceRecorder, APISourceReplyView), Complete: true}
	l := APILifetimeOf(id, install, cuts, intervals)
	for i, c := range captured {
		var denied int64
		if id.InstanceID == "api-a" && c.hostBefore.After(apiDeniedAt) {
			denied = 1
		}
		l.Samples = append(l.Samples, APISampleOf(cuts[i],
			APISampleBefore{TakenAt: c.before.EndedAt, QLo: apiQ(c.before, prefixes...), DLo: denied, Sources: apiSources(c.before.EndedAt, APISourceRecorder, APISourceDenialLogs), Complete: true},
			after))
	}
	l.Status = l.derivedStatus()
	return l
}

// apiTrafficEvidence is comparison.api of the contract capture's listener: its first lifetime's
// seven cuts and its restarted lifetime's zero start and two cuts, the observers, the mode it did
// not start, the three denials of the denied client (one API request, one stream publish, one
// NEXT), the held publish's operation and a passing native proof of head.
func apiTrafficEvidence(t *testing.T, head string) *APIEvidence {
	t.Helper()
	old, first := apiCaptured(t, "api-lifetime-before", 6), apiCaptured(t, "api/api-lifetime-start", 0)
	install := APIInstallation{RecorderSubscribedAt: first.before.StartedAt, HostBeforeExec: old.hostAfter, FreshPrefixOnEveryConnection: true, J9InstallationProof: true}
	a := apiCapturedLifetime(t, APILifetimeIdentity{Program: cmdListener, InstanceID: "api-a", MachineID: new("contract-api"), NATSUser: "api-a", InboxPrefix: "_INBOX.api-a"},
		nil, apiLifetimePrefixes, "api/api-lifetime-start", "api/calls/cut-before-calls", "api/calls/cut-after-calls", "api/calls/cut-after-held-publish",
		"api-valid", "api-raw-refusal", "api-lifetime-before")
	b := apiCapturedLifetime(t, APILifetimeIdentity{Program: cmdListener, InstanceID: "api-b", MachineID: new("contract-api"), NATSUser: "api-b", InboxPrefix: "_INBOX.api-b"},
		&install, []string{"_INBOX.api-b"}, "api/restart/held-at-startup", "api-lifetime-after")
	part := APIDenialPart{ServerID: "NCONTRACT", ServerGeneration: 0, Offset: 0, Length: 4096, SHA256: jsha('d'),
		Object: ObjectRef{Object: "artifacts/servers/server-0.log", Bytes: 4096, SHA256: jsha('d'), ObjectGeneration: "1"}}
	denied := func(offset uint64, subject string) APIAttributedDenial {
		d, err := APIAttributedDenialOf("NCONTRACT", 0, offset, "capture_denied_fixture", "capture-denied", "api-a", subject)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	ev := &APIEvidence{
		Lifetimes:   []APILifetime{a, b},
		ModesNotRun: []APIModeNotRun{{Program: cmdDispatch, Mode: new("redeliver-webhooks"), Reason: "the contract capture starts no Dispatch"}},
		Observers:   []APIObserver{{Name: "recorder", NATSUser: "harness-audit", InboxPrefix: "_INBOX.harness-audit"}},
		Denials: APIDenials{Parts: []APIDenialPart{part}, Attributed: []APIAttributedDenial{
			denied(100, "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.denied"),
			denied(200, "notifications.team.contract_denied"),
			denied(300, "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.denied"),
		}, Complete: true},
		Operations: []APIOperation{apiHeldPublish(t)},
		Proof:      APIProof{SourceCommit: head, RunID: "h-v-api-accounting-run", Record: ObjectRef{Object: "results.json", Bytes: 10, SHA256: jsha('b'), ObjectGeneration: "1"}, Verdict: VerdictPass, CasesPassed: 10},
	}
	return ev
}

// apiSeriesRows are a passing row of each API series of the listener's first lifetime, each judged
// by its class's rule from the lifetime's evidence.
func apiSeriesRows(t *testing.T, ev *APIEvidence) []SeriesRow {
	t.Helper()
	l := &ev.Lifetimes[0]
	var rows []SeriesRow
	for _, f := range apiSeriesFields {
		row, ok := LookupComparatorRow(cmdListener, f.series, map[string]string{}, "")
		if !ok {
			t.Fatalf("no comparator row of %s", f.series)
		}
		j := JudgeSeries(SeriesEvidence{Class: row.Class, Program: f64(1), Extension: APIRowEvidence{Series: f.series, Lifetime: l, Operations: ev.Operations, Proof: &ev.Proof}})
		if j.Verdict != RowPass {
			t.Fatalf("%s's rule reads %s (%s) on the captured lifetime", f.series, j.Verdict, j.Reason)
		}
		rows = append(rows, SeriesRow{Program: cmdListener, InstanceID: new(l.InstanceID), Series: f.series, Labels: map[string]string{}, Type: row.Type, Class: row.Class,
			Source: row.Source, ProgramValue: f64(1), Exercised: true, Tolerance: j.Tolerance, Verdict: j.Verdict, Reason: new(j.Reason), BlockedBy: []string{}})
	}
	return rows
}

// apiClauses are the API clauses of h-v-traffic that the API readers decide.
var apiClauses = []string{"traffic.api-coherent", "traffic.api-cumulative", "traffic.api-interval", "traffic.api-attribution",
	"traffic.operation-outcomes", "traffic.next-excluded", "traffic.api-source-proof"}

// apiTrafficRecord is an h-v-traffic end record whose comparison holds ev and the API rows.
func apiTrafficRecord(t *testing.T, ev *APIEvidence) *EndRecord {
	t.Helper()
	rec := NewComparisonRecord([]string{"h-v-traffic"}, []string{"core", "counters"}, false)
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	rec.API, rec.Series = raw, apiSeriesRows(t, ev)
	return countersRecord(t, "h-v-traffic", rec, nil)
}

// Every cut's outside samples bound it: the recorder's and the denial logs' sample before the cut
// was requested holds Q_lo + D_lo <= A - F, and a later complete sample, after the terminal fence,
// holds R <= Q_hi and R_k <= P_hi,k for each code, each slack kept. The captured cuts meet them with
// their lifetime's own prefixes and the one denied API request: background work that continues
// after a cut, an observation the before sample missed, and a denied stream publish and NEXT kept
// out of D all pass, and the comparison reads the lifetime's totals whatever its family table
// says. No quiet interval is completion: a before sample taken after the request, an after sample
// with no terminal fence or an incomplete source, and an incomplete cut leave the sample
// incomplete. Once complete, a false relation fails: answers the recorder never saw, a code the
// reply view never saw, and a pass the record wrote that its values do not give.
func TestAPIOutsideSamplesBoundTheCutWithoutInventingS(t *testing.T) {
	t.Parallel()
	c, later := apiCaptured(t, "api/calls/cut-after-calls", 2), apiCaptured(t, "api-lifetime-before", 6)
	cut := ReadAPICut(c.read)
	end := later.after.EndedAt.Add(time.Second)
	before := APISampleBefore{TakenAt: c.before.EndedAt, QLo: apiQ(c.before, apiLifetimePrefixes...), DLo: 1, Sources: apiSources(c.before.EndedAt, APISourceRecorder, APISourceDenialLogs), Complete: true}
	after := APISampleAfter{TakenAt: end.Add(time.Second), QHi: apiQ(later.after, apiLifetimePrefixes...), PHi: cut.Codes(), Fence: apiFence(end),
		Sources: apiSources(end, APISourceRecorder, APISourceReplyView), Complete: true}
	s := APISampleOf(cut, before, after)
	if v, why := s.judge(cut, true); v != RowPass || apiVal(s.Relations.AttemptSlack) != 4 || apiVal(s.Relations.AnswerSlack) != 1 || s.Verdict != RowPass {
		t.Fatalf("the captured cut's samples read %s (%s) with slacks %v and %v, want pass with 259 - (254 + 1) = 4 and 255 - 254 = 1", v, why, s.Relations.AttemptSlack, s.Relations.AnswerSlack)
	}
	if err := comparisonSchemaError(t, "#/$defs/sample", s); err != nil {
		t.Errorf("the sample violates comparison-v1: %v", err)
	}

	denials := []APIAttributedDenial{}
	for i, subject := range []string{"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.denied", "notifications.team.contract_denied", "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.denied"} {
		d, err := APIAttributedDenialOf("NCONTRACT", 0, uint64(i), "capture_denied_fixture", "capture-denied", "api-a", subject)
		if err != nil {
			t.Fatal(err)
		}
		denials = append(denials, d)
	}
	if got := []string{denials[0].Kind, denials[1].Kind, denials[2].Kind}; !slices.Equal(got, []string{"api", "publish", "next"}) {
		t.Errorf("the denied requests read as %v, want api, publish and next", got)
	}
	if got := APIDeniedRequests(denials, "api-a"); got != 1 {
		t.Errorf("D counts %d denials, want the one API request: a denied stream publish or NEXT adds none", got)
	}

	shuffled := cut
	shuffled.Families = maps.Clone(cut.Families)
	shuffled.Families["INFO"], shuffled.Families["STREAM.INFO"] = cut.Families["STREAM.INFO"], cut.Families["INFO"]
	incompleteCut := cut
	incompleteCut.Valid = new(0.0)
	recorderLate := before
	recorderLate.TakenAt = c.read.RequestStartedAt.Add(time.Millisecond)
	noFence := after
	noFence.Fence.LogEOFAt = nil
	afterBeforeFence := after
	afterBeforeFence.TakenAt = end.Add(-time.Second)
	partial := after
	partial.Sources = []APISampleSource{{Source: APISourceRecorder, Time: end, Complete: false}, {Source: APISourceReplyView, Time: end, Complete: true}}
	noReplyView := after
	noReplyView.Sources = apiSources(end, APISourceRecorder)
	missed := before
	missed.QLo--
	continuing := after
	continuing.QHi += 40
	unseen := after
	unseen.QHi = cut.Totals.R - 1
	noCode := after
	noCode.PHi = maps.Clone(cut.Codes())
	delete(noCode.PHi, "10059")
	for _, row := range []struct {
		name   string
		cut    APICut
		before APISampleBefore
		after  APISampleAfter
		change func(*APISample)
		want   RowVerdict
	}{
		{"background work that continues after the cut", cut, before, continuing, nil, RowPass},
		{"an observation the before sample missed", cut, missed, after, nil, RowPass},
		{"the lifetime's totals, whatever its family table says", shuffled, before, after, nil, RowPass},
		{"a before sample taken after the cut was requested", cut, recorderLate, after, nil, RowIncomplete},
		{"an after sample with no terminal fence", cut, before, noFence, nil, RowIncomplete},
		{"an after sample taken before its fence ended", cut, before, afterBeforeFence, nil, RowIncomplete},
		{"an incomplete source", cut, before, partial, nil, RowIncomplete},
		{"no reply view", cut, before, noReplyView, nil, RowIncomplete},
		{"an incomplete cut", incompleteCut, before, after, nil, RowIncomplete},
		{"answers the recorder never saw, after a complete fence", cut, before, unseen, nil, RowFail},
		{"a code the reply view never saw", cut, before, noCode, nil, RowFail},
		{"a pass the record wrote on a false relation", cut, before, unseen, func(s *APISample) { s.Verdict = RowPass }, RowFail},
		{"a pass the record wrote on incomplete evidence", cut, before, noFence, func(s *APISample) { s.Verdict = RowPass }, RowFail},
	} {
		s := APISampleOf(row.cut, row.before, row.after)
		if row.change != nil {
			row.change(&s)
		}
		if v, why := s.judge(row.cut, true); v != row.want {
			t.Errorf("%s: reads %s (%s), want %s", row.name, v, why, row.want)
		}
		if err := comparisonSchemaError(t, "#/$defs/sample", s); err != nil {
			t.Errorf("%s: violates comparison-v1: %v", row.name, err)
		}
	}
	if v, _ := s.judge(APICut{}, false); v != RowFail {
		t.Errorf("a sample the record calls a pass, of a cut the lifetime does not hold, reads %s, want fail", v)
	}
	unjudged := s
	unjudged.Verdict = RowIncomplete
	if v, _ := unjudged.judge(APICut{}, false); v != RowIncomplete {
		t.Errorf("a sample of a cut the lifetime does not hold reads %s, want incomplete", v)
	}

	ev := apiTrafficEvidence(t, testHarnessCommit)
	verdicts := fieldVerdicts(t, "h-v-traffic", func(rec *ComparisonRecord) {
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		rec.API, rec.Series = raw, apiSeriesRows(t, ev)
	})
	want := map[string]ClauseStatus{}
	for _, id := range apiClauses {
		want[id] = ClausePass
	}
	requireStatuses(t, "the captured lifetimes", verdicts, want, "")
	if err := comparisonSchemaError(t, "#/$defs/api", ev); err != nil {
		t.Errorf("comparison.api violates comparison-v1: %v", err)
	}
}

// The API fields are declared before any reading: the nine series with their types, labels, class
// and source, the origins, the callers, the operation prefixes and the exclusion cases, each as the
// pinned catalogue and the contract capture's catalogue hold them and as the comparator rows take
// them. Every API sample of every /metrics answer of the contract capture is a declared series with
// exactly its declared labels and declared values, and every declared series is exercised there; a
// stream publish, an accepted or denied NEXT, a publish acknowledgement, a pull's delivery, the
// view's own marker and a no-responders status are kept apart from the API counts.
func TestEveryAPIFieldHasItsDeclaredSourceAndLabels(t *testing.T) {
	t.Parallel()
	type catalogue struct {
		Origins  []string          `json:"origins"`
		Callers  []string          `json:"callers"`
		Families map[string]string `json:"families"`
		Kinds    []string          `json:"operation_kinds"`
		Outcomes []string          `json:"operation_outcomes"`
		Causes   map[string]string `json:"raw_refusal_causes"`
		Series   map[string]struct {
			Type        string              `json:"type"`
			Labels      []string            `json:"labels"`
			LabelValues map[string][]string `json:"label_values"`
		} `json:"series"`
	}
	read := func(path string) catalogue {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var c catalogue
		if err := json.Unmarshal(data, &c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	for _, path := range []string{filepath.Join("..", "..", "internal", "bus", "testdata", "jetstream-api-catalogue.json"), filepath.Join("testdata", "captured", apiContract, "catalogue.json")} {
		c := read(path)
		if !slices.Equal(withoutOther(c.Origins), withoutOther(apiOrigins)) || !slices.Equal(c.Callers, apiCallers) {
			t.Errorf("%s: origins %v and callers %v, the reader's %v and %v", path, c.Origins, c.Callers, apiOrigins, apiCallers)
		}
		if got := withoutOther(slices.Collect(maps.Values(c.Families))); !slices.Equal(got, withoutOther(apiFamilies)) {
			t.Errorf("%s: families %v, the reader's %v", path, got, apiFamilies)
		}
		if !slices.Equal(c.Kinds, apiOperationKinds) || !slices.Equal(c.Outcomes, apiOperationOutcomes) ||
			!slices.Equal(slices.Sorted(maps.Values(c.Causes)), slices.Sorted(slices.Values(apiRawRefusalCauses))) {
			t.Errorf("%s: kinds %v, outcomes %v and causes %v, the reader's %v, %v and %v", path, c.Kinds, c.Outcomes, c.Causes, apiOperationKinds, apiOperationOutcomes, apiRawRefusalCauses)
		}
		if len(c.Series) != len(apiSeriesFields) {
			t.Errorf("%s holds %d series, the reader declares %d", path, len(c.Series), len(apiSeriesFields))
		}
		for _, f := range apiSeriesFields {
			s, ok := c.Series[f.series]
			if !ok || s.Type != f.typ || !slices.Equal(s.Labels, f.labels) {
				t.Errorf("%s: %s is %+v, the reader declares %s with %v", path, f.series, s, f.typ, f.labels)
			}
			for _, label := range f.labels {
				if got, want := withoutOther(s.LabelValues[label]), withoutOther(f.values(label)); !slices.Equal(got, want) {
					t.Errorf("%s: %s's %s holds %d values, the reader declares %d", path, f.series, label, len(got), len(want))
				}
			}
		}
	}
	for _, f := range apiSeriesFields {
		for _, program := range []string{cmdListener, cmdDispatch, cmdMCP, cmdNatstail} {
			row, ok := LookupComparatorRow(program, f.series, map[string]string{}, "")
			if !ok || row.Class != f.class || row.Source != f.source {
				t.Errorf("%s of %s: the comparator row %+v, the reader declares class %s and source %q", f.series, program, row, f.class, f.source)
			}
		}
	}

	exercised := map[string]bool{}
	root := filepath.Join("testdata", "captured", apiContract)
	answers := 0
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !(strings.HasSuffix(path, ".prom") || strings.HasSuffix(path, ".prom.gz")) {
			return err
		}
		rel, _ := filepath.Rel(filepath.Join("testdata", "captured"), path)
		exp, err := parseExposition(capturedUnzipped(t, filepath.ToSlash(rel)))
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		answers++
		for _, s := range exp.samples {
			if !strings.HasPrefix(s.name, "envoy_jetstream_") {
				continue
			}
			i := slices.IndexFunc(apiSeriesFields, func(f apiSeriesField) bool { return f.series == s.name })
			if i < 0 {
				t.Errorf("%s serves %s, a field the reader would ignore", rel, s.name)
				continue
			}
			f := apiSeriesFields[i]
			exercised[f.series] = true
			if got := slices.Sorted(maps.Keys(s.labels)); !slices.Equal(got, slices.Sorted(slices.Values(f.labels))) {
				t.Errorf("%s serves %s with the labels %v, an unknown shape: the reader declares %v", rel, s.name, got, f.labels)
				continue
			}
			for label, value := range s.labels {
				if !slices.Contains(f.values(label), value) {
					t.Errorf("%s serves %s with %s=%q, outside the declared values", rel, s.name, label, value)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if answers == 0 {
		t.Fatal("the contract capture holds no /metrics answer")
	}
	for _, f := range apiSeriesFields {
		if !exercised[f.series] {
			t.Errorf("no answer of the contract capture serves %s", f.series)
		}
	}

	for _, x := range apiRequestExclusions {
		got, err := ClassifyRequestSubject(x.subject)
		if err != nil || got != x.class || got == RequestAPI {
			t.Errorf("%s (%s) is classed %s (%v), want %s, apart from the API counts", x.name, x.subject, got, err, x.class)
		}
	}
	if got := slices.Sorted(slices.Values(apiReplyExclusions)); !slices.Equal(got, slices.Sorted(slices.Values([]ReplyExclusion{ExcludedObserverMarker, ExcludedNextDelivery, ExcludedPublishAck, ExcludedNoResponders}))) {
		t.Errorf("the reply view keeps apart %v", got)
	}
	if got, _ := ClassifyRequestSubject("$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.x"); got != RequestAPI {
		t.Errorf("a CONSUMER.INFO request is classed %s, want an API request", got)
	}
	if bus.JetStreamAPIFamily("$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.x") != "CONSUMER.INFO" || !slices.Contains(apiFamilies, "CONSUMER.INFO") {
		t.Error("the reader's families do not hold the bank's CONSUMER.INFO")
	}
}

// Each reader copy changes the saved fields of a passing h-v-traffic record as its committed file
// under controls/ says, leaving the reader's own verdicts as they were, and the real reader judges
// it again: the copy's clause fails, as do the clauses that need it, and every other API clause
// still passes, each copy expecting exactly its clause.
func TestTheTrafficReaderCopiesFailTheirClause(t *testing.T) {
	t.Parallel()
	original := apiTrafficRecord(t, apiTrafficEvidence(t, testHarnessCommit))
	_, verdicts := countersReport(t, "h-v-traffic", original)
	for _, id := range apiClauses {
		if verdicts[id].Status != ClausePass {
			t.Fatalf("the original reads %s %s (%s)", id, verdicts[id].Status, verdicts[id].Detail)
		}
	}
	files, err := filepath.Glob(filepath.Join("controls", "traffic-reader-*.json"))
	if err != nil || len(files) != 10 {
		t.Fatalf("controls/ holds %d traffic reader copies (%v), want ten", len(files), err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var c struct {
			ID             string `json:"id"`
			Check          string `json:"check"`
			ExpectedClause string `json:"expected_clause"`
		}
		if err := json.Unmarshal(data, &c); err != nil {
			t.Fatal(err)
		}
		t.Run(c.ID, func(t *testing.T) {
			t.Parallel()
			if want := strings.TrimSuffix(filepath.Base(file), ".json"); c.ID != want || c.Check != "h-v-traffic" {
				t.Fatalf("%s names the copy %s of %s", file, c.ID, c.Check)
			}
			copyOf, ok := LookupCopyKind(c.ID)
			if !ok {
				t.Fatalf("no copy kind %s is registered", c.ID)
			}
			clone, err := deepCopyRecord(original)
			if err != nil {
				t.Fatal(err)
			}
			copied, err := copyOf(clone)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(copied.Run.ExpectFail, []string{c.ExpectedClause}) || copied.Run.MustPass {
				t.Errorf("the copy expects %v (must_pass %v), want exactly %s", copied.Run.ExpectFail, copied.Run.MustPass, c.ExpectedClause)
			}
			before, _ := json.Marshal(original.Comparison["api"])
			after, _ := json.Marshal(copied.Comparison["api"])
			if string(before) == string(after) {
				t.Fatal("the copy changed nothing")
			}
			expanded, err := ExpandExpectedFailures("h-v-traffic", []string{c.ExpectedClause})
			if err != nil {
				t.Fatal(err)
			}
			_, got := countersReport(t, "h-v-traffic", copied)
			for _, id := range apiClauses {
				want := ClausePass
				if slices.Contains(expanded, id) {
					want = ClauseFail
				}
				if got[id].Status != want {
					t.Errorf("%s reads %s (%s), want %s", id, got[id].Status, got[id].Detail, want)
				}
			}
		})
	}
}
