package main

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const failoverTestIntakeRule = "R1 of EXAMPLE-1"

func TestTheFailoverJournalHoldsEachWriteAndCountsACutLine(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	journal, err := openWriteJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	const route = "/api/v1/issues/LGA-1/comments"
	tag := markerTag(newMarkerNonce(), 1)
	answered := time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC)
	result := func(status int, body string, err error) callResult {
		return callResult{status: status, body: []byte(body), err: err, start: answered.Add(-time.Second).UnixNano(), end: answered.UnixNano()}
	}
	payload := []byte(`{"body":"` + tag + ` words"}`)
	journal.record(http.MethodPost, route+"?wait=1", plantedLogin, "key-1", payload, result(http.StatusCreated, `{"id":"c1","write_recipients":{"event_ids":[7,8]}}`, nil))
	journal.record(http.MethodPost, route, "", "", payload, result(http.StatusServiceUnavailable, `{}`, nil))
	journal.record(http.MethodPost, route, "", "", payload, result(0, "", errors.New("connection reset")))
	journal.record(http.MethodPost, "/api/v1/no-such-route", "", "", nil, result(http.StatusOK, `{}`, nil))
	journal.record(http.MethodPost, "/api/v1/artifacts/a-1/plan-reviews", plantedLogin, "", nil,
		result(http.StatusCreated, `{"id":"r1","created_at":"2026-12-29T07:00:00Z","actor":{"kind":"user","id":"`+plantedLogin+`"}}`, nil))
	journal.record(http.MethodPost, route, "someone.else", "", payload, result(http.StatusForbidden, `{}`, nil))
	<-journal.firstAcknowledged
	if err := journal.finish(); err != nil {
		t.Fatal(err)
	}
	if acknowledged, not := journal.acknowledged.Load(), journal.unacknowledged.Load(); acknowledged != 3 || not != 3 {
		t.Errorf("the journal counted %d acknowledged writes and %d others, want 3 and 3", acknowledged, not)
	}
	holdNoLogin(t, dir)

	acknowledged := filepath.Join(dir, journalAcknowledgedFile)
	text, err := os.ReadFile(acknowledged)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(acknowledged, append(text, `{"seq":7,"sent":"20`...), 0o600); err != nil {
		t.Fatal(err)
	}
	writes, cut, err := readWriteJournal(dir)
	if err != nil || cut != 1 || len(writes) != 6 {
		t.Fatalf("the journal reads as %d writes and %d cut lines (%v), want 6 and 1", len(writes), cut, err)
	}
	if shipped, cut := readShippedJournal(t, dir); cut != 1 || !reflect.DeepEqual(shipped, writes) {
		t.Errorf("the journal that a Job's log carried reads as %+v and %d cut lines, want %+v and 1", shipped, cut, writes)
	}
	first := writes[0]
	if first.name() != failoverDoubledRoute || first.Path != route || first.Key != "key-1" || first.Person != "person-1" || first.Marker != tag ||
		first.Named["id"] != "c1" || first.Named["path.key"] != "LGA-1" || !slices.Equal(first.Events, []int64{7, 8}) || !first.Answered.Equal(answered) {
		t.Errorf("the acknowledged comment reads as %+v", first)
	}
	if writes[1].name() != "POST /api/v1/no-such-route" || !writes[1].acknowledged() {
		t.Errorf("the write of a route with no rule reads as %+v", writes[1])
	}
	if review := writes[2]; review.Person != "person-1" || review.Named["actor"] != "person-1" || review.named(map[string]string{"person-1": plantedLogin})["actor"] != plantedLogin {
		t.Errorf("the plan review by the same person reads as %+v, want person-1 as its sender and its actor", review)
	}
	if writes[3].Status != http.StatusServiceUnavailable || writes[4].Status != 0 || writes[4].Error != "connection reset" || writes[5].Person != "person-2" {
		t.Errorf("the writes with no acknowledgement read as %+v, %+v and %+v", writes[3], writes[4], writes[5])
	}
	if one := first.people["person-1"]; !one.is(plantedLogin) || one.is("someone.else") {
		t.Errorf("the digest of person-1, %+v, does not find that person's login, or finds another's", one)
	}
	for _, name := range []string{journalPeopleFile, journalPeopleFile + ".gz"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := readWriteJournal(dir); err == nil || !strings.Contains(err.Error(), "the journal names person-1, and "+journalPeopleFile) {
		t.Errorf("a journal without the digests of its people reads with the error %v, want its first person named", err)
	}
	if _, err := openWriteJournal(dir); !errors.Is(err, os.ErrExist) {
		t.Errorf("a second run opened the journal of the first: %v", err)
	}

	const copied = "lgm0000000071x"
	const uploads, creates = "/api/v1/issues/LGA-1/artifacts", "/api/v1/issues"
	for name, c := range map[string]struct {
		path string
		body any
	}{
		"a further version of a document whose text holds another marker": {uploads, mixUpload{Name: "notes.md", Type: mixMarkdownType, Text: "Look for " + copied + ".", Summary: tag}},
		"a further version of a document whose name holds another marker": {uploads, mixUpload{Name: copied + ".md", Type: mixMarkdownType, Text: "A text.", Summary: tag}},
		"a further version of a file whose name holds another marker":     {uploads, mixUpload{Name: copied + ".bin", Summary: tag, Actor: sessionActor("ses-1"), Size: 64}},
		"a new document whose text holds another marker":                  {uploads, mixUpload{Name: tag + ".md", Type: mixMarkdownType, Text: "Look for " + copied + "."}},
		"a new file": {uploads, mixUpload{Name: tag + ".bin", Actor: sessionActor("ses-1"), Size: 64}},
		"an issue whose spec holds another marker":  {creates, map[string]any{"project": "LGA", "title": tag + " a title", "spec": "Look for " + copied + "."}},
		"a comment whose words hold another marker": {route, map[string]any{"body": tag + "\n\nLook for " + copied + "."}},
	} {
		_, payload, err := requestPayload(c.body)
		if err != nil {
			t.Fatal(err)
		}
		w := journalWrite{Method: http.MethodPost, Path: c.path}
		if w.describe(payload, nil); w.Marker != tag {
			t.Errorf("the journal gives %s the marker %q, want its own, %q", name, w.Marker, tag)
		}
	}
}

func readShippedJournal(t *testing.T, dir string) ([]journalWrite, int) {
	t.Helper()
	var log bytes.Buffer
	for _, name := range []string{journalAcknowledgedFile, journalUnacknowledgedFile, journalPeopleFile} {
		text, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		var packed bytes.Buffer
		zip := gzip.NewWriter(&packed)
		if _, err := zip.Write(text); err != nil {
			t.Fatal(err)
		}
		if err := zip.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name+".gz"), packed.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := frameStepFile(&log, dir, "run-1", name+".gz"); err != nil {
			t.Fatal(err)
		}
	}
	files := newFileAssembler()
	for line := range strings.Lines(log.String()) {
		files.line("run-1", line)
	}
	fetched, refused := files.assemble()
	if len(refused) > 0 {
		t.Fatalf("the files do not come whole from the Job's log: %v", refused)
	}
	into := t.TempDir()
	for name, text := range fetched {
		if err := os.WriteFile(filepath.Join(into, name), text, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writes, cut, err := readWriteJournal(into)
	if err != nil {
		t.Fatal(err)
	}
	return writes, cut
}

func TestAFailoverRunRefusesWhatItCannotJudgeBeforeTheLoad(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dsn := filepath.Join(dir, "dsn")
	if err := os.WriteFile(dsn, []byte("postgres://u:p@192.0.2.7/dispatch"), 0o600); err != nil {
		t.Fatal(err)
	}
	instance := filepath.Join(dir, "instance.json")
	own := []string{"-out", filepath.Join(dir, "out"), "-instance", "scratch-1", "-dsn-file", dsn, "-earlier-instance", "scratch-0", "-earlier-dsn-file", dsn,
		"-instance-prefix", "scratch-", "-prod-address", "192.0.2.1", "-proxy-address", "127.0.0.1:1", "-instance-file", instance,
		"-web", "web-0=http://127.0.0.1:1", "-failover-command", "exit 9", "-workers", "2", "-proxy-image", "proxy:1", "-harness-commit", "h", "-intake-merge", "none", "-intake-requirement", failoverTestIntakeRule}
	load := []string{"-source", sourceMix, "-out", dir, "-rate-multiple", "11.7", "-pg-file", dsn, "-token-file", dsn, "-url", "http://127.0.0.1:1"}
	with := func(args []string, name, value string) []string {
		args = slices.Clone(args)
		args[slices.Index(args, name)+1] = value
		return args
	}
	held := t.TempDir()
	if err := os.WriteFile(filepath.Join(held, journalAcknowledgedFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	beside := with(own, "-out", held)
	scheduled := func(change func(*mixScheduleDocument), flags ...string) []string {
		document := scheduleOf(time.Date(2026, 11, 30, 22, 0, 0, 0, time.UTC), 2)
		change(&document)
		text, err := json.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "schedule.json")
		if err := os.WriteFile(path, text, 0o600); err != nil {
			t.Fatal(err)
		}
		return slices.Concat(load, []string{"-mix", mixFixtureFile, "-mix-hour", "22", "-duration", "1h", "-schedule", path}, flags)
	}
	for name, c := range map[string]struct {
		own, load []string
		want      string
	}{
		"a schedule of 59 factors":      {beside, scheduled(func(d *mixScheduleDocument) { d.Factors = d.Factors[:59] }), "factors holds 59 minutes, not 60"},
		"a schedule whose mean is 2":    {beside, scheduled(func(d *mixScheduleDocument) { d.Factors = slices.Repeat([]float64{2}, 60) }), "factors[0] is 2, not"},
		"a schedule that ends too soon": {beside, scheduled(func(*mixScheduleDocument) {}, "-schedule-start-minute", "1"), "would cross the end of source minute 59"},
		"a schedule too short to end":   {beside, scheduled(func(*mixScheduleDocument) {}, "-duration", "19m59s"), "-duration 19m59s is under -lead, -wait and -tail together (20m0s)"},
		"a schedule that just fits":     {beside, scheduled(func(*mixScheduleDocument) {}, "-duration", "20m"), "holds the journal of another run"},
		"no schedule, and too short":    {beside, append(slices.Clone(load), "-duration", "10m"), "holds the journal of another run"},
		"a schedule at the peak":        {beside, scheduled(func(*mixScheduleDocument) {}, "-mix-hour", "peak"), "holds the journal of another run"},
		"another run's journal":         {beside, scheduled(func(*mixScheduleDocument) {}), "holds the journal of another run"},
		"no instance":                   {with(own, "-instance", ""), load, "required: -instance"},
		"an instance off prefix":        {with(own, "-instance", "main"), load, "scratch-"},
		"production's address":          {with(own, "-prod-address", "192.0.2.7"), load, "production"},
		"no worker":                     {with(own, "-workers", "0"), load, "-workers must be more than 0"},
		"no proxy image":                {with(own, "-proxy-image", ""), load, "required: -proxy-image"},
		"a web server twice":            {append(slices.Clone(own), "-web", "web-0=http://127.0.0.1:2"), load, "given twice"},
		"another load":                  {own, with(load, "-source", "synthetic"), "-source mix"},
		"no rate multiple":              {own, with(load, "-rate-multiple", ""), "needs -rate-multiple"},
		"the load's own end":            {own, append(slices.Clone(load), "-window-end-file", dsn), "-window-end-file"},
		"the access probe":              {own, append(slices.Clone(load), "-probe", "both"), "-probe"},
		"a warm-up that is none":        {own, append(slices.Clone(load), "-warmup", "soon"), "the load's -warmup"},
		"load flags without a --":       {append(slices.Clone(own), "stray"), load, `"stray" is no flag`},
		"no web server's commit":        {with(own, "-harness-commit", ""), load, "required: -harness-commit"},
		"no word about the intake":      {with(own, "-intake-merge", ""), load, "required: -intake-merge"},
		"no requirement to name":        {with(own, "-intake-requirement", ""), load, "required: -intake-requirement"},
	} {
		if err := runFailover(slices.Concat(c.own, []string{"--"}, c.load)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: the run answered %v, want %q", name, err, c.want)
		}
	}
	for text, want := range map[string]string{
		`{"name":"scratch-2","availabilityType":"REGIONAL"}`: "describes scratch-2",
		`{"name":"scratch-1","availabilityType":"ZONAL"}`:    "no standby",
		`[]`: "-instance-file",
	} {
		if err := os.WriteFile(instance, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		r := &failoverRun{record: &failoverRecord{}}
		r.instanceFile, r.target.instance = instance, "scratch-1"
		if err := r.readInstance(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("the instance %s: %v, want %q", text, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "out", journalAcknowledgedFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused run left a journal: %v", err)
	}
}

func scheduleOf(hour time.Time, first int64) mixScheduleDocument {
	d := mixScheduleDocument{Schema: mixScheduleSchema, Hour: hour, Source: mixScheduleSource{Complete: true}, Counts: slices.Repeat([]int64{2}, 60)}
	d.Counts[0] = first
	d.derive()
	return d
}

var failoverTestStart = time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC)

func failoverSecond(seconds float64) *time.Time {
	when := failoverTestStart.Add(time.Duration(seconds * float64(time.Second)))
	return &when
}

type probeSpan struct {
	from, to float64
	ok       bool
}

func probesOf(spans ...probeSpan) (log []failoverProbe) {
	for _, span := range spans {
		for at := span.from; at < span.to; at++ {
			log = append(log, failoverProbe{Sent: *failoverSecond(at), Answered: *failoverSecond(at + 0.5), OK: span.ok})
		}
	}
	return log
}

func watchOf(back, started float64) *databaseWatch {
	before, after := databaseServer{Started: *failoverSecond(-600)}, databaseServer{Started: *failoverSecond(started), Database: failoverDatabase}
	watch := &databaseWatch{}
	for at := -2.0; at < 2; at++ {
		watch.add(*failoverSecond(at), *failoverSecond(at + 0.1), before, before, nil)
	}
	for at := 2.0; at < back; at++ {
		watch.add(*failoverSecond(at), *failoverSecond(at + 0.1), before, databaseServer{}, errors.New("gone"))
	}
	watch.add(*failoverSecond(back), *failoverSecond(back + 0.1), before, after, nil)
	return watch
}

func operationAt(seconds float64) *failoverOperation {
	kind, end := failoverOperationType, failoverSecond(seconds).Format(time.RFC3339Nano)
	return &failoverOperation{Clock: failoverOperationClock, EndTime: &end, Instance: "scratch-1", Operation: "op-1", OperationType: &kind}
}

func recordOf(times failoverTimes, back float64, servers ...[]failoverProbe) *failoverRecord {
	probes := &failoverProbes{direct: watchOf(back, back-1), proxied: watchOf(90, back-1)}
	for i, answers := range servers {
		watch := &webWatch{webServer: webServer{name: fmt.Sprintf("web-%d", i)}}
		watch.reads.answers, watch.writes.answers = answers, answers
		probes.servers = append(probes.servers, watch)
	}
	times.Started = failoverTestStart
	return &failoverRecord{IntakeMerge: failoverNoIntakeMerge, IntakeRule: failoverTestIntakeRule, Workers: 2, ProxyImage: "proxy:1", Times: probes.read(times),
		Moments: failoverMoments{Before: 5, LastSeconds: 2, After: 5}, Load: failoverLoad{Multiple: "11.7", OfferedPerS: 40, SentPerS: 39,
			Asked: *failoverSecond(160), Window: windowRecord{EndedBy: endedByFile, End: *failoverSecond(162)}},
		Match:   &matchResult{Total: matchCount{Acknowledged: 10, Matched: 10}},
		Earlier: &earlierControl{Total: matchCount{Missing: 9}},
		Double:  &doubledControl{Before: matchCount{Matched: 10}, After: matchCount{Matched: 9, Doubled: 1}}}
}

func TestTheFailoverTimesAServerFromItsLastFailedProbe(t *testing.T) {
	t.Parallel()
	well := probesOf(probeSpan{-2, 2, true}, probeSpan{2, 40, false}, probeSpan{40, 200, true})
	for name, c := range map[string]struct {
		operation *failoverOperation
		direct    float64
		server    []failoverProbe
		verdict   string
		again     float64
	}{
		"back 20 s after the end":                           {operationAt(20), 30, well, failoverPassed, 40.5},
		"good at 10 s and failing until 90 s":               {operationAt(20), 20, probesOf(probeSpan{0, 9, false}, probeSpan{9, 12, true}, probeSpan{12, 90, false}, probeSpan{90, 200, true}), failoverFailed, 90.5},
		"the operation ends at 20 s and is read at 120 s":   {operationAt(20), 95, probesOf(probeSpan{0, 90, false}, probeSpan{90, 200, true}), failoverFailed, 90.5},
		"the database is back at 20 s, the proxy at 90 s":   {operationAt(100), 20, probesOf(probeSpan{0, 90, false}, probeSpan{90, 200, true}), failoverFailed, 90.5},
		"back at the limit, as near as the probes can tell": {operationAt(100), 20, probesOf(probeSpan{0, 79, false}, probeSpan{79, 200, true}), failoverNotJudged, 79.5},
		"never seen to fail":                                {operationAt(30), 20, probesOf(probeSpan{0, 200, true}), failoverPassed, 0.5},
		"failing until the end":                             {operationAt(20), 20, probesOf(probeSpan{0, 40, true}, probeSpan{40, 200, false}), failoverFailed, 0},
	} {
		record := recordOf(failoverTimes{OperationRead: failoverSecond(120), Operation: c.operation}, c.direct, well, c.server)
		record.Waited = 15 * time.Minute
		record.judge()
		if record.Verdict != c.verdict {
			t.Errorf("%s: %s (failed: %v, not judged: %v), want %s", name, record.Verdict, record.Failures, record.Unjudged, c.verdict)
		}
		again, ok := record.Times.Servers[1].again()
		if ok != (c.again > 0) || (ok && !again.Equal(*failoverSecond(c.again))) {
			t.Errorf("%s: the server reads as back at %v (%t), want %v s", name, again, ok, c.again)
		}
	}
}

func TestTheFailoverIsNotJudgedAfterASecondStart(t *testing.T) {
	t.Parallel()
	type answer struct{ sent, answered, started float64 }
	const old, first, second = -600, 19, 45
	well := probesOf(probeSpan{-2, 2, true}, probeSpan{2, 40, false}, probeSpan{40, 200, true})
	late := probesOf(probeSpan{-2, 2, true}, probeSpan{2, 120, false}, probeSpan{120, 200, true})
	for name, c := range map[string]struct {
		early, direct, proxied []answer
		server                 []failoverProbe
		missing                int
		verdict                string
		proven                 bool
	}{
		"one start":             {server: well, verdict: failoverPassed, proven: true},
		"one start, seen again": {direct: []answer{{50, 50.1, first}}, proxied: []answer{{95, 95.1, first}}, server: well, verdict: failoverPassed, proven: true},
		"a second start":        {direct: []answer{{50, 50.1, second}}, server: well, verdict: failoverNotJudged},
		"a second start that answered before the first was recorded":  {early: []answer{{50, 50.1, second}}, server: well, verdict: failoverNotJudged},
		"a second start that only the proxy reached":                  {proxied: []answer{{95, 95.1, second}}, server: well, verdict: failoverNotJudged},
		"the old server, asked after the new one had answered":        {direct: []answer{{21, 21.1, old}}, server: well, verdict: failoverNotJudged},
		"the old server, asked before the new one had answered":       {direct: []answer{{20.05, 21, old}}, server: well, verdict: failoverPassed, proven: true},
		"the old server behind the proxy, after the new one answered": {proxied: []answer{{30, 30.1, old}}, server: well, verdict: failoverNotJudged},
		"a second start and a missing write":                          {direct: []answer{{50, 50.1, second}}, server: well, missing: 1, verdict: failoverFailed},
		"a second start and a server that came back late":             {direct: []answer{{50, 50.1, second}}, server: late, verdict: failoverFailed},
	} {
		record := recordOf(failoverTimes{OperationRead: failoverSecond(120), Operation: operationAt(20)}, 20, c.server)
		add := func(watch *databaseWatch, answers []answer) {
			for _, a := range answers {
				watch.add(*failoverSecond(a.sent), *failoverSecond(a.answered), databaseServer{Started: *failoverSecond(old)}, databaseServer{Started: *failoverSecond(a.started), Database: failoverDatabase}, nil)
			}
		}
		direct, proxied := &databaseWatch{}, watchOf(90, first)
		add(direct, c.early)
		add(direct, []answer{{-2, -1.9, old}, {20, 20.1, first}})
		add(direct, c.direct)
		add(proxied, c.proxied)
		record.Times.Direct, record.Times.Proxied = direct.times(), proxied.times()
		record.Match.Total.Missing = c.missing
		record.judge()
		if record.Verdict != c.verdict {
			t.Errorf("%s: %s (failed: %v, not judged: %v), want %s", name, record.Verdict, record.Failures, record.Unjudged, c.verdict)
		}
		proof := record.proof()
		if proof.serverAfter == nil || !proof.serverAfter.Equal(*failoverSecond(first)) || (proof.acceptedFrom != nil) != c.proven {
			t.Errorf("%s: the match takes the new server's start as %v and its first answer as %v, want %v and an answer only where one start is shown (%t)",
				name, proof.serverAfter, proof.acceptedFrom, failoverSecond(first), c.proven)
		}
	}
}

func TestASecondStartSoonAfterTheFirstIsNamedAndNoFault(t *testing.T) {
	t.Parallel()
	const old, first, soon = -600, 19.25, 46.75
	started := func(at float64) databaseServer {
		return databaseServer{Started: *failoverSecond(at), Database: failoverDatabase}
	}
	judged := func(second float64) *failoverRecord {
		web := &webWatch{webServer: webServer{name: "web-0"}}
		web.reads.answers = probesOf(probeSpan{-2, 2, true}, probeSpan{2, 48, false}, probeSpan{48, 200, true})
		web.writes.answers = web.reads.answers
		probes := &failoverProbes{direct: &databaseWatch{}, proxied: &databaseWatch{}, servers: []*webWatch{web}}
		for _, watch := range []*databaseWatch{probes.direct, probes.proxied} {
			for at := -2.0; at < 120; at++ {
				server, err := started(old), error(nil)
				switch {
				case at > second:
					server = started(second)
				case at > second-3:
					err = errors.New("connection refused")
				case at > first:
					server = started(first)
				case at >= 2:
					err = errors.New("connection refused")
				}
				watch.add(*failoverSecond(at), *failoverSecond(at + 0.1), started(old), server, err)
			}
		}
		r := recordOf(failoverTimes{}, 20)
		r.Times = probes.read(failoverTimes{Started: failoverTestStart, OperationRead: failoverSecond(25), Operation: operationAt(20)})
		r.Later = probes.databaseFailures(*failoverSecond(30), time.Time{})
		r.judge()
		return r
	}

	r := judged(soon)
	if report := r.markdown(); r.Verdict != failoverPassed || !strings.Contains(report, clockText(*failoverSecond(soon))) {
		t.Errorf("a second start 27.5 s after the first: %s (failed: %v, not judged: %v), want a pass that names the start at %s:\n%s", r.Verdict, r.Failures, r.Unjudged, clockText(*failoverSecond(soon)), report)
	}
	sent := func(at float64) journalWrite {
		return journalWrite{Sent: *failoverSecond(at), Answered: *failoverSecond(at + 0.2)}
	}
	log := r.proof()
	log.prove(sent(35), *failoverSecond(35.1))
	if !log.settled(sent(30)) || log.settled(sent(36)) || !log.settled(sent(50)) {
		t.Errorf("writes at 30, 36 and 50 s are shown to have outlived their server: %t, %t, %t; want the first by the one at 35 s that did, and the last by the second start",
			log.settled(sent(30)), log.settled(sent(36)), log.settled(sent(50)))
	}
	if r := judged(first + 61); r.Verdict != failoverNotJudged || !strings.Contains(strings.Join(r.Unjudged, "\n"), "started 2 times") {
		t.Errorf("a second start 61 s after the first: %s (not judged: %v), want it not judged for its two starts", r.Verdict, r.Unjudged)
	}
}

func TestTheFailoverJudgesWhatItReadOfTheDatabase(t *testing.T) {
	t.Parallel()
	judged := func(started, database, commit string) (verdict, said string) {
		t.Helper()
		r := recordOf(failoverTimes{OperationRead: failoverSecond(120), Operation: operationAt(20)}, 20, probesOf(probeSpan{-2, 2, true}, probeSpan{2, 40, false}, probeSpan{40, 200, true}))
		if err := json.Unmarshal(fmt.Appendf(nil, `{"times": {"proxied": {"before": {"started": "2026-12-29T06:50:00Z", "database": "dispatch", "synchronous_commit": "on"}, `+
			`"window_end": {"started": %q, "database": %q, "synchronous_commit": %q}}}}`, started, database, commit), r); err != nil {
			t.Fatal(err)
		}
		r.judge()
		return r.Verdict, strings.Join(r.Unjudged, "\n")
	}
	const old, restarted = "2026-12-29T06:50:00Z", "2026-12-29T07:00:19Z"
	if verdict, said := judged(restarted, "dispatch", "on"); verdict != failoverPassed {
		t.Errorf("a new start, dispatch and synchronous_commit on: %s (%s), want a pass", verdict, said)
	}
	if verdict, said := judged(old, "dispatch", "on"); verdict != failoverNotJudged || !strings.Contains(said, old) {
		t.Errorf("the start from before the failover at the end of the window: %s (%s), want it not judged and that start named", verdict, said)
	}
	if verdict, said := judged(restarted, "postgres", "on"); verdict != failoverNotJudged || !strings.Contains(said, "postgres") {
		t.Errorf("another database: %s (%s), want it not judged and the database named", verdict, said)
	}
	if verdict, said := judged(restarted, "dispatch", "off"); verdict != failoverNotJudged || !strings.Contains(said, "synchronous_commit") {
		t.Errorf("synchronous_commit off: %s (%s), want it not judged and the setting named", verdict, said)
	}
}

func TestTheFailoverTakesGooglesEndOfItsOwnOperationAlone(t *testing.T) {
	t.Parallel()
	const line = `operation {"clock": "sqladmin.googleapis.com", "endTime": "2026-12-29T07:00:20.123456789Z", "instance": "scratch-1", "operation": "op-1", "operationType": "FAILOVER"}`
	read := *failoverSecond(120)
	operation, err := readFailoverOperation("scratch-1: operation op-1 done\n"+line+"\n", "scratch-1", failoverTestStart, read)
	if err != nil || operation.EndTime == nil || *operation.EndTime != "2026-12-29T07:00:20.123456789Z" {
		t.Fatalf("the operation reads as %+v (%v)", operation, err)
	}
	if end, ok := operation.end(); !ok || !end.Equal(time.Date(2026, 12, 29, 7, 0, 20, 123456789, time.UTC)) {
		t.Errorf("the operation ended at %v (%t)", end, ok)
	}
	for name, c := range map[string]struct{ text, want string }{
		"no line":              {"scratch-1: operation op-1 done\n", "0 lines"},
		"two lines":            {line + "\n" + line + "\n", "2 lines"},
		"a line cut short":     {line[:60] + "\n", "does not parse"},
		"another instance":     {strings.Replace(line, "scratch-1", "scratch-2", 1), "scratch-2"},
		"no name":              {strings.Replace(line, `"op-1"`, `""`, 1), "no name"},
		"another operation":    {strings.Replace(line, "FAILOVER", "RESTART", 1), "RESTART"},
		"no type":              {strings.Replace(line, `"FAILOVER"`, "null", 1), "no operationType"},
		"another clock":        {strings.Replace(line, "sqladmin.googleapis.com", "runner", 1), "runner"},
		"no end":               {strings.Replace(line, `"2026-12-29T07:00:20.123456789Z"`, "null", 1), "no endTime"},
		"an end that is none":  {strings.Replace(line, "2026-12-29T07:00:20.123456789Z", "soon", 1), "soon"},
		"an end before it":     {strings.Replace(line, "07:00:20", "06:59:59", 1), "is not between"},
		"an end after reading": {strings.Replace(line, "07:00:20", "07:02:01", 1), "is not between"},
	} {
		if _, err := readFailoverOperation(c.text, "scratch-1", failoverTestStart, read); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

func TestTheFailoverVerdictAndItsExitStatus(t *testing.T) {
	t.Parallel()
	well := probesOf(probeSpan{-2, 2, true}, probeSpan{2, 40, false}, probeSpan{40, 200, true})
	for name, c := range map[string]struct {
		change  func(*failoverRecord)
		verdict string
	}{
		"as it should be":          {func(*failoverRecord) {}, failoverPassed},
		"a missing write":          {func(r *failoverRecord) { r.Match.Total.Missing = 1 }, failoverFailed},
		"a doubled write":          {func(r *failoverRecord) { r.Match.Total.Doubled = 1 }, failoverFailed},
		"a double of no answer":    {func(r *failoverRecord) { r.Match.Total.Unexplained = 1 }, failoverNotJudged},
		"cut short after the wait": {func(r *failoverRecord) { r.Interrupted = "the load ended before its last 2m0s were over" }, failoverNotJudged},
		"cut short before it is":   {func(r *failoverRecord) { r.Times.Servers[0].Served, r.Interrupted = nil, "stopped" }, failoverNotJudged},
		"the same database server": {func(r *failoverRecord) { r.Times.Direct.Accepted = nil }, failoverNotJudged},
		"a command that failed":    {func(r *failoverRecord) { r.Times.Operation, r.Times.OperationError = nil, "exit status 1" }, failoverNotJudged},
		"no end of the operation":  {func(r *failoverRecord) { r.Times.Operation, r.Times.OperationRead = nil, nil }, failoverNotJudged},
		"no write just before":     {func(r *failoverRecord) { r.Moments.LastSeconds = 0 }, failoverNotJudged},
		"a cut line":               {func(r *failoverRecord) { r.JournalCut = 1 }, failoverNotJudged},
		"no match":                 {func(r *failoverRecord) { r.Match, r.MatchError = nil, "connection refused" }, failoverNotJudged},
		"a route with no rule":     {func(r *failoverRecord) { r.Match.Routes = []*matchRoute{{matchCount: matchCount{NotJudged: 1}}} }, failoverNotJudged},
		"an earlier copy with it":  {func(r *failoverRecord) { r.Earlier.Total.Missing = 0 }, failoverNotJudged},
		"a rule that is blind":     {func(r *failoverRecord) { r.Earlier.Blind = []string{failoverDoubledRoute} }, failoverNotJudged},
		"a double that is unseen":  {func(r *failoverRecord) { r.Double.After = r.Double.Before }, failoverNotJudged},
		"a double that never ran":  {func(r *failoverRecord) { r.Double, r.DoubleError = nil, "context deadline exceeded" }, failoverNotJudged},
		"a load with no summary":   {func(r *failoverRecord) { r.Load.SummaryError = "no such file" }, failoverNotJudged},
		"a load that sent none":    {func(r *failoverRecord) { r.Load.SentPerS = 0 }, failoverNotJudged},
		"a load that offers none":  {func(r *failoverRecord) { r.Load.OfferedPerS = 0 }, failoverNotJudged},
		"a load over at the end":   {func(r *failoverRecord) { r.Load.Window = windowRecord{windowEndedByDuration, *failoverSecond(160)} }, failoverPassed},
		"a load over in the tail":  {func(r *failoverRecord) { r.Load.Window = windowRecord{windowEndedByDuration, *failoverSecond(159)} }, failoverNotJudged},
		"a load over in the wait":  {func(r *failoverRecord) { r.Load.Window = windowRecord{windowEndedByDuration, *failoverSecond(39)} }, failoverNotJudged},
		"a load with no window":    {func(r *failoverRecord) { r.Load.Window = windowRecord{} }, failoverNotJudged},
		"a load never asked":       {func(r *failoverRecord) { r.Load.Asked = time.Time{} }, failoverNotJudged},
		"a loss and a cut line":    {func(r *failoverRecord) { r.Match.Total.Missing, r.JournalCut = 1, 1 }, failoverFailed},
	} {
		r := recordOf(failoverTimes{OperationRead: failoverSecond(120), Operation: operationAt(20)}, 20, well)
		c.change(r)
		r.judge()
		status := 0
		var exit exitStatusError
		if errors.As(r.exit(), &exit) {
			status = exit.status
		}
		if want := map[string]int{failoverPassed: 0, failoverFailed: failoverExitFailed, failoverNotJudged: failoverExitNotJudged}[c.verdict]; r.Verdict != c.verdict || status != want {
			t.Errorf("%s: %s with exit status %d (failed: %v, not judged: %v), want %s and %d", name, r.Verdict, status, r.Failures, r.Unjudged, c.verdict, want)
		}
		if report := r.markdown(); !strings.Contains(report, "under load: "+c.verdict+"**") || !strings.Contains(report, "\n"+fmt.Sprintf(failoverIntakeWarning, failoverTestIntakeRule)+"\n") {
			t.Errorf("%s: the report reads\n%s", name, report)
		}
		if claimed, shown := strings.Contains(r.markdown(), "at least one of each route that stores a row"), r.Earlier.Total.Missing > 0 && len(r.Earlier.Blind) == 0; claimed != shown {
			t.Errorf("%s: the report says that the control misses a write of each route: %t, want %t", name, claimed, shown)
		}
	}
}

func TestTheFailoverReportNamesNoDatabaseAddressOrUser(t *testing.T) {
	t.Parallel()
	const refused = "failed to connect to `user=dispatch-owner database=dispatch`: 192.0.2.7:5432 (192.0.2.7): dial error: connection refused"
	for field, set := range map[string]func(*failoverRecord){
		"match_error":           func(r *failoverRecord) { r.Match, r.MatchError = nil, refused },
		"earlier_control_error": func(r *failoverRecord) { r.Earlier, r.EarlierError = nil, refused },
		"double_control_error":  func(r *failoverRecord) { r.Double, r.DoubleError = nil, refused },
		"load.error":            func(r *failoverRecord) { r.Load.Error = refused },
		"window_end_error": func(r *failoverRecord) {
			_ = json.Unmarshal(fmt.Appendf(nil, `{"times": {"proxied": {"window_end_error": %q}}}`, refused), r)
		},
	} {
		r := recordOf(failoverTimes{OperationRead: failoverSecond(120), Operation: operationAt(20)}, 20, probesOf(probeSpan{-2, 2, true}, probeSpan{2, 40, false}, probeSpan{40, 200, true}))
		set(r)
		r.judge()
		if report := r.markdown(); strings.Contains(report, "192.0.2.7") || strings.Contains(report, "dispatch-owner") || !strings.Contains(report, "`"+field+"`") {
			t.Errorf("with the error %q the report must name neither the address nor the user, and say that `%s` holds it:\n%s", refused, field, report)
		}
		if text, err := json.Marshal(r); err != nil || !strings.Contains(string(text), refused) {
			t.Errorf("the record does not hold the whole error of %s (%v):\n%s", field, err, text)
		}
	}
}

func scheduleFailover(t *testing.T, r *failoverRecord, later string, minutes ...mixScheduleMinute) {
	t.Helper()
	rows, err := json.Marshal(minutes)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"load": {"schedule": {"name": "schedule-2026-12-29T06.json", "sha256": "5c", "hour": "2026-12-29T06:00:00Z", "start_minute": 0, "planned_failover_minute": 29, `+
		`"planned_ns": 3600000000000, "window_start": "2026-12-29T06:29:50Z", "write_share": 0.25, "minutes_sent": 60, "probe_nonce": 123456789, "minutes": `+string(rows)+`}}, `+
		`"later_failures": [`+later+`]}`), r); err != nil {
		t.Fatal(err)
	}
}

func hourOffering(offered map[int]int64) []mixScheduleMinute {
	minutes := make([]mixScheduleMinute, 60)
	for i := range minutes {
		n, given := offered[i]
		if !given {
			n = 2400
		}
		minutes[i] = mixScheduleMinute{Minute: i, Factor: float64(n) / 2400, Seconds: 60, Offered: n, Sent: n}
	}
	return minutes
}

// The hour of the load opens at 06:29:50, so its minute 30 holds the failover at 07:00:00 and its
// minute 32 the end of the load after it at 07:02:40.
func TestAScheduledFailoverIsJudgedByTheWritesItsMinutesOffered(t *testing.T) {
	t.Parallel()
	well := probesOf(probeSpan{-2, 2, true}, probeSpan{2, 40, false}, probeSpan{40, 200, true})
	gone := probesOf(probeSpan{-2, 2, true}, probeSpan{2, 200, false})
	whole := windowRecord{EndedBy: windowEndedByDuration, End: time.Date(2026, 12, 29, 7, 29, 50, 0, time.UTC)}
	for name, c := range map[string]struct {
		server  []failoverProbe
		offered map[int]int64
		window  windowRecord
		later   string
		verdict string
		why     []string
	}{
		"writes in each minute":                              {server: well, window: whole, verdict: failoverPassed},
		"a low factor that still offers a write":             {server: well, offered: map[int]int64{30: 4}, window: whole, verdict: failoverPassed},
		"less than one write in the failover's minute":       {server: well, offered: map[int]int64{30: 3}, window: whole, verdict: failoverNotJudged, why: []string{"30 (factor 0.00125)"}},
		"none in the last minute of the load after it":       {server: well, offered: map[int]int64{32: 0}, window: whole, verdict: failoverNotJudged, why: []string{"32 (factor 0)"}},
		"none before the failover, and none after that load": {server: well, offered: map[int]int64{29: 0, 33: 0}, window: whole, verdict: failoverPassed},
		"no write offered, and a server that stays away":     {server: gone, offered: map[int]int64{30: 0}, window: whole, verdict: failoverFailed, why: []string{"web server web-0", "30 (factor 0)"}},
		"a load that ends before its hour": {server: well, window: windowRecord{EndedBy: endedByFile, End: time.Date(2026, 12, 29, 7, 2, 42, 0, time.UTC)},
			verdict: failoverNotJudged, why: []string{"32m52s", "1h0m0s"}},
		"a load that was stopped within its hour": {server: well, verdict: failoverNotJudged, why: []string{"1h0m0s"}},
		"a server that fails again within the hour": {server: well, window: whole, later: `{"name": "web server web-0", "failed_probes": 3, "first": "2026-12-29T07:20:00Z", "last": "2026-12-29T07:20:02Z"}`,
			verdict: failoverNotJudged, why: []string{"web server web-0", "07:20:00", "07:20:02"}},
	} {
		r := recordOf(failoverTimes{OperationRead: failoverSecond(120), Operation: operationAt(20)}, 20, c.server)
		r.Load.Window = c.window
		scheduleFailover(t, r, c.later, hourOffering(c.offered)...)
		r.judge()
		if r.Verdict != c.verdict {
			t.Errorf("%s: %s (failed: %v, not judged: %v), want %s", name, r.Verdict, r.Failures, r.Unjudged, c.verdict)
		}
		said := strings.Join(slices.Concat(r.Failures, r.Unjudged), "\n")
		for _, why := range c.why {
			if !strings.Contains(said, why) {
				t.Errorf("%s: the verdict's reasons are %q, want them to name %q", name, said, why)
			}
		}
	}

	r := recordOf(failoverTimes{OperationRead: failoverSecond(120), Operation: operationAt(20)}, 20, gone)
	r.Load.Window = whole
	scheduleFailover(t, r, "", hourOffering(nil)...)
	if err := json.Unmarshal([]byte(`{"times": {"servers": [{"name": "web-0", "last_failed": "2026-12-29T07:02:39Z", "returned_after_load": "2026-12-29T07:02:41.5Z"}]}}`), r); err != nil {
		t.Fatal(err)
	}
	r.judge()
	if said := strings.Join(r.Failures, "\n"); r.Verdict != failoverFailed || !strings.Contains(said, "web-0") || !strings.Contains(said, "07:02:41.5") {
		t.Errorf("a server that served again only after the load that follows: %s for %q, want a failure that names its return at 07:02:41.5", r.Verdict, said)
	}
}

func TestADatabaseThatRefusesPastItsRecoveryFailsAgain(t *testing.T) {
	t.Parallel()
	const direct, proxied = "the database at its own address", "the database through the Auth Proxy"
	well := probesOf(probeSpan{-2, 2, true}, probeSpan{2, 40, false}, probeSpan{40, 200, true})
	for name, c := range map[string]struct {
		path            string
		refused, waited float64
		verdict         string
	}{
		"65 s after the failover's end, in the wait":               {direct, 85, 100, failoverNotJudged},
		"65 s after the failover's end, in the wait, by the proxy": {proxied, 85, 100, failoverNotJudged},
		"59 s after the failover's end, in the wait":               {direct, 79, 100, failoverPassed},
		"55 s after the failover's end, after the wait":            {direct, 75, 70, failoverNotJudged},
	} {
		server := &webWatch{webServer: webServer{name: "web-0"}}
		server.reads.answers, server.writes.answers = well, well
		probes := &failoverProbes{direct: watchOf(20, 19), proxied: watchOf(20, 19), servers: []*webWatch{server}}
		map[string]*databaseWatch{direct: probes.direct, proxied: probes.proxied}[c.path].add(*failoverSecond(c.refused), *failoverSecond(c.refused + 0.1),
			databaseServer{Started: *failoverSecond(-600)}, databaseServer{}, errors.New("connection refused"))
		r := recordOf(failoverTimes{}, 20, well)
		r.Load.Window = windowRecord{EndedBy: windowEndedByDuration, End: time.Date(2026, 12, 29, 7, 29, 50, 0, time.UTC)}
		scheduleFailover(t, r, "", hourOffering(nil)...)
		r.Times = probes.read(failoverTimes{Started: failoverTestStart, OperationRead: failoverSecond(100), Operation: operationAt(20)})
		r.Later = probes.databaseFailures(*failoverSecond(c.waited), time.Time{})
		r.judge()
		if named := strings.Contains(strings.Join(r.Unjudged, "\n"), c.path); r.Verdict != c.verdict || named != (c.verdict == failoverNotJudged) {
			t.Errorf("a refusal %s: %s (failed: %v, not judged: %v), want %s, and %s named only where it is not judged", name, r.Verdict, r.Failures, r.Unjudged, c.verdict, c.path)
		}
	}
}

func TestAServerThatReturnsAfterTheTailIsHeldToTheLimit(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		back, again  float64
		verdict, why string
	}{
		"within the limit":                       {40, 200, failoverPassed, ""},
		"within the limit, and fails once again": {40, 120, failoverNotJudged, "web server web-0 failed 2 probes from 07:02:00.000"},
		"past the limit":                         {100, 200, failoverFailed, "07:01:40.5"},
		"never":                                  {200, 200, failoverFailed, "acknowledged no write"},
	} {
		r := recordOf(failoverTimes{OperationRead: failoverSecond(30), Operation: operationAt(20)}, 20, probesOf(probeSpan{-2, 2, true}, probeSpan{2, c.back, false}))
		r.Load.Window = windowRecord{EndedBy: windowEndedByDuration, End: time.Date(2026, 12, 29, 7, 29, 50, 0, time.UTC)}
		scheduleFailover(t, r, "", hourOffering(nil)...)
		server := &webWatch{webServer: webServer{name: "web-0"}}
		server.reads.answers = probesOf(probeSpan{c.back, c.again, true}, probeSpan{c.again, min(c.again+1, 200), false}, probeSpan{c.again + 1, 200, true})
		server.writes.answers = server.reads.answers
		later := &failoverProbes{direct: &databaseWatch{}, proxied: &databaseWatch{}, servers: []*webWatch{server}}
		r.Later = joinFailures(r.Later, later.failures(r.Load.Window.End))
		later.findReturns(r.Times.Servers)
		r.judge()
		if said := strings.Join(slices.Concat(r.Failures, r.Unjudged), "\n"); r.Verdict != c.verdict || !strings.Contains(said, c.why) {
			t.Errorf("a server that only the probes after the tail see back, %s: %s (failed: %v, not judged: %v), want %s for %q", name, r.Verdict, r.Failures, r.Unjudged, c.verdict, c.why)
		}
	}
}

func TestAScheduledFailoverIsNotJudgedWhenTheLoadSentLessThanItOffered(t *testing.T) {
	t.Parallel()
	well := probesOf(probeSpan{-2, 2, true}, probeSpan{2, 40, false}, probeSpan{40, 200, true})
	gone := probesOf(probeSpan{-2, 2, true}, probeSpan{2, 200, false})
	const route = "GET /api/v1/search"
	const claim = "POST /api/v1/issues/{key}/claim"
	const ask = "POST /api/v1/issues/{key}/asks"
	const topUp = " (top-up)"
	oftenSent := hourOffering(nil)
	for i := range oftenSent {
		oftenSent[i].Offered, oftenSent[i].Sent = 45_587, 45_587
	}
	oftenSent[12].Offered, oftenSent[12].Sent = 45_613, 45_593
	for name, c := range map[string]struct {
		server  []failoverProbe
		minutes []mixScheduleMinute
		sent    map[int]int64
		route   mixEntryRecord
		write   mixEntryRecord
		verdict string
		why     []string
		report  []string
	}{
		"95% of a minute before the failover": {server: well, sent: map[int]int64{12: 2280}, verdict: failoverPassed},
		"less than that before the failover":  {server: well, sent: map[int]int64{12: 2279}, verdict: failoverNotJudged, why: []string{"minute 12", "2279", "2400"}},
		"less than that after the tail":       {server: well, sent: map[int]int64{33: 1200}, verdict: failoverNotJudged, why: []string{"minute 33", "1200", "2400"}},
		"less than that from the failover to the tail's end": {server: well, sent: map[int]int64{30: 100, 31: 0, 32: 1200}, verdict: failoverPassed,
			report: []string{"1300 of 7200", "30: 100 of 2400", "31: 0 of 2400", "32: 1200 of 2400"}},
		"a route short of more than the failover's minutes left unsent": {server: well, sent: map[int]int64{30: 2350}, route: mixEntryRecord{Offered: 1000, Sent: 899, Unmeasured: true},
			verdict: failoverNotJudged, why: []string{route, "899", "1000"}},
		"a route short of no more than the failover's minutes left unsent": {server: well, sent: map[int]int64{30: 2350}, route: mixEntryRecord{Offered: 1000, Sent: 900, Unmeasured: true},
			verdict: failoverPassed, report: []string{"`" + route + "`: 900 of 1000, not judged"}},
		"a route short of more than those minutes left unsent, but of no more than its share of them": {server: well, sent: map[int]int64{30: 2390}, route: mixEntryRecord{Offered: 1000, Sent: 939, Unmeasured: true},
			verdict: failoverNotJudged, why: []string{route, "939", "1000"}},
		"a common route that sent nothing, in a load whose failover left more than its requests unsent": {server: well, sent: map[int]int64{30: 0, 31: 0, 32: 0}, route: mixEntryRecord{Offered: 7000, Unmeasured: true},
			verdict: failoverNotJudged, why: []string{route, "0 of 7000"}},
		"a common route short of no more than its share of those minutes": {server: well, sent: map[int]int64{30: 0, 31: 0, 32: 0}, route: mixEntryRecord{Offered: 7000, Sent: 6300, Unmeasured: true},
			verdict: failoverPassed, report: []string{"`" + route + "`: 6300 of 7000, not judged"}},
		"a rare write that was never sent": {server: well, route: mixEntryRecord{Offered: 999, Sent: 990}, write: mixEntryRecord{Name: ask, Offered: 250, Unmeasured: true},
			verdict: failoverPassed, report: []string{"`" + ask + "`: 0 of 250, not judged", "990 of 1249 requests sent, and 0 of 250 of the writes among them"}},
		"a route of under 1,000 requests that sent none": {server: well, route: mixEntryRecord{Offered: 999, Unmeasured: true},
			verdict: failoverPassed, report: []string{"`" + route + "`: 0 of 999, not judged"}},
		"a write route of 900 requests from the mix and 900 from the top-up that sent none": {server: well, route: mixEntryRecord{Name: ask, Kind: kindWrite, Offered: 900, Unmeasured: true},
			write: mixEntryRecord{Name: ask + topUp, Offered: 900, Unmeasured: true}, verdict: failoverNotJudged, why: []string{ask, "0 of 1800"}},
		"a write route whose 900 requests from the top-up were sent and whose 900 from the mix were not": {server: well, route: mixEntryRecord{Name: ask, Kind: kindWrite, Offered: 900, Unmeasured: true},
			write: mixEntryRecord{Name: ask + topUp, Offered: 900, Sent: 900}, verdict: failoverNotJudged, why: []string{ask, "900 of 1800"}},
		"a write that was never sent, on a path whose reads all were": {server: well, route: mixEntryRecord{Name: "PATCH /api/v1/issues/{key}", Kind: kindWrite, Offered: 1000, Unmeasured: true},
			verdict: failoverNotJudged, why: []string{"PATCH /api/v1/issues/{key}", "0 of 1000"}},
		"a rare route out of targets in a load of 2,735,226 requests sent": {server: well, minutes: oftenSent, route: mixEntryRecord{Name: claim, Offered: 84, Sent: 73, Unmeasured: true},
			verdict: failoverPassed, report: []string{"`" + claim + "`: 73 of 84, not judged"}},
		"that load, and a server that stays away": {server: gone, minutes: oftenSent, route: mixEntryRecord{Name: claim, Offered: 84, Sent: 73, Unmeasured: true},
			verdict: failoverFailed, why: []string{"web server web-0"}},
		"less than that, and a server that stays away": {server: gone, sent: map[int]int64{12: 1200}, verdict: failoverFailed, why: []string{"web server web-0", "minute 12"}},
	} {
		minutes := c.minutes
		if minutes == nil {
			minutes = hourOffering(nil)
		}
		for i, sent := range c.sent {
			minutes[i].Sent = sent
		}
		c.route.Name, c.route.PerSecond = cmp.Or(c.route.Name, route), 30
		c.write.Kind, c.write.PerSecond = kindWrite, 10
		entries := []mixEntryRecord{c.route, c.write, {Name: "GET /api/v1/issues/{key}", Offered: 100_000, Sent: 100_000}}
		for i := range entries {
			entries[i].Method, entries[i].Route, _ = strings.Cut(strings.TrimSuffix(entries[i].Name, topUp), " ")
		}
		text, err := json.Marshal(map[string]any{"requests": requestsSummary{SentPerS: 39}, "warmup": warmupRecord{End: time.Date(2026, 12, 29, 6, 29, 50, 0, time.UTC)},
			"window": windowRecord{EndedBy: windowEndedByDuration, End: time.Date(2026, 12, 29, 7, 29, 50, 0, time.UTC)},
			"mix":    map[string]any{"entries": entries, "schedule": mixScheduleRecord{Minutes: minutes}}})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "summary.json")
		if err := os.WriteFile(path, text, 0o600); err != nil {
			t.Fatal(err)
		}
		r := &failoverRun{lg: newLogger("failover", os.Stderr), record: recordOf(failoverTimes{OperationRead: failoverSecond(120), Operation: operationAt(20)}, 20, c.server)}
		scheduleFailover(t, r.record, "")
		r.readLoad(path)
		r.record.judge()
		if r.record.Verdict != c.verdict {
			t.Errorf("%s: %s (failed: %v, not judged: %v), want %s", name, r.record.Verdict, r.record.Failures, r.record.Unjudged, c.verdict)
		}
		said := strings.Join(slices.Concat(r.record.Failures, r.record.Unjudged), "\n")
		for _, why := range c.why {
			if !strings.Contains(said, why) {
				t.Errorf("%s: the verdict's reasons are %q, want them to name %q", name, said, why)
			}
		}
		report := r.record.markdown()
		for _, want := range c.report {
			if !strings.Contains(report, want) {
				t.Errorf("%s: the report does not say %q:\n%s", name, want, report)
			}
		}
	}
}

func TestAScheduledFailoverRunThatIsStoppedSaysSo(t *testing.T) {
	t.Parallel()
	const why = "the run was stopped before the load's end"
	stopped, stop := context.WithCancel(t.Context())
	stop()
	ended := make(chan error, 1)
	ended <- nil
	for name, loadEnded := range map[string]chan error{"a load that still runs": make(chan error), "a load that has ended since": ended} {
		r := &failoverRun{lg: newLogger("failover", os.Stderr)}
		if cut := r.wholeWindow(stopped, loadEnded); cut == nil || cut.why != why {
			t.Errorf("%s: a signal cut the run short with %+v, want it to say %q", name, cut, why)
		}
	}
	for name, c := range map[string]struct {
		server  []failoverProbe
		verdict string
	}{
		"every server back":        {probesOf(probeSpan{-2, 2, true}, probeSpan{2, 40, false}, probeSpan{40, 200, true}), failoverNotJudged},
		"a server that stays away": {probesOf(probeSpan{-2, 2, true}, probeSpan{2, 200, false}), failoverFailed},
	} {
		r := recordOf(failoverTimes{OperationRead: failoverSecond(120), Operation: operationAt(20)}, 20, c.server)
		r.Load.Window = windowRecord{EndedBy: windowEndedByDuration, End: time.Date(2026, 12, 29, 7, 29, 50, 0, time.UTC)}
		scheduleFailover(t, r, "", hourOffering(nil)...)
		r.Interrupted = why
		r.judge()
		if r.Verdict != c.verdict || !slices.Contains(r.Unjudged, why) {
			t.Errorf("a signal after the tail, with %s: %s (failed: %v, not judged: %v), want %s and the signal named", name, r.Verdict, r.Failures, r.Unjudged, c.verdict)
		}
	}
}

func TestALaterFailureCountsTheOldServersAnswers(t *testing.T) {
	t.Parallel()
	type laterFailed struct {
		Name        string    `json:"name"`
		Failed      int       `json:"failed_probes"`
		First       time.Time `json:"first"`
		Last        time.Time `json:"last"`
		FirstReason string    `json:"first_reason"`
		LastReason  string    `json:"last_reason"`
	}
	before, after := databaseServer{Started: *failoverSecond(-600)}, databaseServer{Started: *failoverSecond(19)}
	direct, proxied := &databaseWatch{}, &databaseWatch{}
	direct.add(*failoverSecond(200), *failoverSecond(200.1), before, before, nil)
	direct.add(*failoverSecond(210), *failoverSecond(210.1), before, databaseServer{}, errors.New("connection refused"))
	direct.add(*failoverSecond(220), *failoverSecond(220.1), before, after, nil)
	direct.add(*failoverSecond(301), *failoverSecond(301.1), before, databaseServer{}, errors.New("sent after the window"))
	proxied.add(*failoverSecond(230), *failoverSecond(230.1), before, before, nil)
	server := &webWatch{webServer: webServer{name: "web-0"}}
	server.reads.answers = probesOf(probeSpan{200, 300, true})
	text, err := json.Marshal((&failoverProbes{direct: direct, proxied: proxied, servers: []*webWatch{server}}).failures(*failoverSecond(300)))
	if err != nil {
		t.Fatal(err)
	}
	var got []laterFailed
	if err := json.Unmarshal(text, &got); err != nil {
		t.Fatal(err)
	}
	if want := []laterFailed{
		{"the database at its own address", 2, *failoverSecond(200), *failoverSecond(210), "the old server answered", "connection refused"},
		{"the database through the Auth Proxy", 1, *failoverSecond(230), *failoverSecond(230), "the old server answered", "the old server answered"},
	}; !slices.Equal(got, want) {
		t.Errorf("the probes after the load that follows count as %+v, want %+v", got, want)
	}
}

func TestAScheduledFailoverNamesItsMinutesFactorAndRates(t *testing.T) {
	t.Parallel()
	const probeNonce = 123456789
	var writes []journalWrite
	add := func(status int, marker string, seconds ...float64) {
		for _, at := range seconds {
			writes = append(writes, journalWrite{Status: status, Marker: marker, Sent: *failoverSecond(at - 0.5), Answered: *failoverSecond(at)})
		}
	}
	add(http.StatusCreated, markerTag(probeNonce-1, 1), -10, -5, 0, 5, 10, 15, 20, 25, 30, 35, 40, 45)
	add(http.StatusCreated, "", -10.001, 50)
	add(http.StatusServiceUnavailable, "", 12)
	add(http.StatusCreated, markerTag(probeNonce, 1), 1, 2, 3, 4)
	r := recordOf(failoverTimes{OperationRead: failoverSecond(120), Operation: operationAt(20)}, 20, probesOf(probeSpan{-2, 2, true}, probeSpan{2, 40, false}, probeSpan{40, 200, true}))
	scheduleFailover(t, r, "", hourOffering(map[int]int64{30: 3000})...)
	r.moments(writes)
	text, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Load struct {
			Schedule struct {
				Failover struct {
					Minute       int     `json:"minute"`
					Factor       float64 `json:"factor"`
					Offered      float64 `json:"offered_per_s"`
					Acknowledged float64 `json:"acknowledged_writes_per_s"`
				} `json:"failover_minute"`
			} `json:"schedule"`
		} `json:"load"`
	}
	if err := json.Unmarshal(text, &saved); err != nil {
		t.Fatal(err)
	}
	if got := saved.Load.Schedule.Failover; got.Minute != 30 || got.Factor != 1.25 || got.Offered != 50 || got.Acknowledged != 0.2 {
		t.Errorf("the failover's minute reads as %+v, want source minute 30, factor 1.25, 50 requests/s offered and 0.2 writes/s acknowledged", got)
	}
	report := r.markdown()
	for _, want := range []string{"source minute 30", "planned for source minute 29", "factor 1.25", "0.20 writes/s", "60 of the 60 minutes", "1h0m0s", "4 of them from the run's own probes"} {
		if !strings.Contains(report, want) {
			t.Errorf("the report does not say %q:\n%s", want, report)
		}
	}
}

func TestAnAcknowledgedPersonalWriteIsNotJudgedWithoutItsPerson(t *testing.T) {
	t.Parallel()
	_, route, _ := strings.Cut(failoverThreadReadRoute, " ")
	write := journalWrite{Seq: 1, Status: http.StatusOK, Method: http.MethodPut, Route: route, Named: map[string]string{"path.id": "t-1", "read_through": "2026-12-29T07:00:00Z"}}
	rule := failoverRules[failoverThreadReadRoute]
	if why := rule.lacks(write); why != "the request names no person" {
		t.Errorf("the write lacks %q, want its person", why)
	}
	write.Person = "person-1"
	other := write
	other.Person = "person-2"
	if rule.lacks(write) != "" || rule.slot(write) == rule.slot(other) {
		t.Errorf("two people's marks on one thread share the slot %s", rule.slot(write))
	}
}

func TestTheFailoverWaitsForTheLoadsWarmup(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		load []string
		want time.Duration
	}{{nil, loadWarmupDefault}, {[]string{"-warmup", "30m"}, 30 * time.Minute}, {[]string{"-warmup=0", "-grace", "1s"}, 0}} {
		if got, err := loadWarmup(c.load); err != nil || got != c.want {
			t.Errorf("the load %v warms up for %s (%v), want %s", c.load, got, err, c.want)
		}
	}
}

func TestTheFailoverRecordReadsTheLoadsOfferedRate(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "summary.json")
	window := windowRecord{EndedBy: windowEndedByDuration, End: *failoverSecond(16)}
	text, err := json.Marshal(map[string]any{"requests": requestsSummary{SentPerS: 39}, "window": window, "mix": map[string]any{"entries": []mixEntryRecord{{PerSecond: 30}, {PerSecond: 10}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, text, 0o600); err != nil {
		t.Fatal(err)
	}
	r := &failoverRun{lg: newLogger("failover", os.Stderr), record: &failoverRecord{}}
	r.readLoad(path)
	if r.record.Load.OfferedPerS != 40 || r.record.Load.SentPerS != 39 || r.record.Load.Window != window {
		t.Errorf("the load reads as %+v, want 40 requests/s offered, 39 sent and the window %+v", r.record.Load, window)
	}
	if err := os.WriteFile(path, text[:20], 0o600); err != nil {
		t.Fatal(err)
	}
	for _, unreadable := range []string{path, path + ".none"} {
		r := &failoverRun{lg: newLogger("failover", os.Stderr), record: &failoverRecord{}}
		if r.readLoad(unreadable); r.record.Load.SummaryError == "" {
			t.Errorf("the summary %s reads as %+v with no error", unreadable, r.record.Load)
		}
	}
}

func TestAScheduledLoadIsReadByWhatItsMinutesOffered(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "summary.json")
	text, err := json.Marshal(map[string]any{"requests": requestsSummary{SentPerS: 9}, "warmup": warmupRecord{End: *failoverSecond(0)},
		"window": windowRecord{EndedBy: windowEndedByDuration, End: *failoverSecond(90)},
		"mix": map[string]any{"entries": []mixEntryRecord{{PerSecond: 30, Offered: 600}, {Kind: kindWrite, PerSecond: 10, Offered: 300}},
			"schedule": mixScheduleRecord{StartMinute: 10, Minutes: []mixScheduleMinute{{Minute: 10, Factor: 0.375, Seconds: 60, Offered: 900, Sent: 880}, {Minute: 11, Seconds: 30}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, text, 0o600); err != nil {
		t.Fatal(err)
	}
	r := &failoverRun{lg: newLogger("failover", os.Stderr), record: &failoverRecord{}}
	if err := json.Unmarshal([]byte(`{"load": {"schedule": {"start_minute": 10, "planned_ns": 90000000000}}}`), r.record); err != nil {
		t.Fatal(err)
	}
	r.readLoad(path)
	if r.record.Load.SummaryError != "" || r.record.Load.OfferedPerS != 10 {
		t.Errorf("the load reads as %+v, want the 900 requests of its 90 s as 10 requests/s offered, not the hour's mean of 40", r.record.Load)
	}
	saved, err := json.Marshal(r.record.Load)
	if err != nil {
		t.Fatal(err)
	}
	var load struct {
		Schedule struct {
			WindowStart time.Time           `json:"window_start"`
			WriteShare  float64             `json:"write_share"`
			MinutesSent int                 `json:"minutes_sent"`
			Minutes     []mixScheduleMinute `json:"minutes"`
		} `json:"schedule"`
	}
	if err := json.Unmarshal(saved, &load); err != nil {
		t.Fatal(err)
	}
	if got := load.Schedule; !got.WindowStart.Equal(failoverTestStart) || got.WriteShare != 0.25 || got.MinutesSent != 1 || len(got.Minutes) != 2 || got.Minutes[1].Offered != 0 {
		t.Errorf("the schedule reads as %+v, want its window from %s, a quarter of writes and one of its two minutes sent", got, failoverTestStart)
	}
}
