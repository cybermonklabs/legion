package onesource_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

const judgeReport = `{"measures": [
	{"id": "family.comments.read.p95", "value": 0.25, "unit": "s", "limit": 0.3, "gated": true, "state": "pass"},
	{"id": "family.comments.write.p99", "value": 2.5, "unit": "s", "limit": 2, "gated": true, "state": "fail"},
	{"id": "family.comments.read.5xx_rate", "value": 0, "unit": "ratio", "limit": 0.001, "gated": true, "state": "pass"},
	{"id": "family.comments.read.p50", "value": 0.1, "unit": "s", "gated": false, "state": "pass"},
	{"id": "family.shares.read.p95", "value": null, "unit": "s", "limit": 0.3, "gated": true, "state": "unmeasured"},
	{"id": "route.GET /api/v1/issues/{key}.p95", "value": 0.9, "unit": "s", "limit": 0.3, "gated": true, "state": "fail"},
	{"id": "db.cpu.p95_1m", "value": 0.41, "unit": "ratio", "limit": 0.65, "gated": true, "state": "pass"},
	{"id": "db.cpu.max_1m", "value": null, "unit": "ratio", "gated": true, "state": "unmeasured"},
	{"id": "family.comments.write.5xx_rate", "value": 0.002, "unit": "ratio", "limit": 0.001, "gated": true, "state": "fail"},
	{"id": "family.shares.read.5xx_rate", "value": null, "unit": "ratio", "limit": 0.001, "gated": true, "state": "unmeasured"},
	{"id": "errors.all.5xx_rate", "value": 0.0001, "unit": "ratio", "limit": 0.0005, "gated": true, "state": "pass"},
	{"id": "load.live_sessions", "value": 12, "unit": "sessions", "limit": 22890, "gated": false, "state": "fail"},
	{"id": "load.route_calls", "value": 3, "unit": "count", "limit": 0, "gated": true, "state": "pass, not yet explained: lighter than production"},
	{"id": "copy.snapshot_to_build_hours", "value": 30, "unit": "h", "limit": 24, "gated": true, "state": "fail"},
	{"id": "run.ready_to_start_hours", "value": 1, "unit": "h", "limit": 24, "gated": true, "state": "pass"},
	{"id": "load.sent_over_offered", "value": 0.99, "unit": "ratio", "limit": 0.95, "gated": false, "state": "pass"}]}`

func TestTheJudgesReportGivesTheFamiliesInMilliseconds(t *testing.T) {
	t.Parallel()
	judged, err := onesource.ReadJudged([]byte(judgeReport))
	if err != nil {
		t.Fatal(err)
	}
	want := []onesource.Number{
		{Name: "p95 of the routes of comments, read", Subject: "the routes of comments, read", Limit: 300, Value: 250},
		{Name: "p99 of the routes of comments, write", Subject: "the routes of comments, write", Limit: 2000, Value: 2500},
	}
	if !slices.Equal(judged.Numbers, want) {
		t.Errorf("the numbers are %+v; want %+v", judged.Numbers, want)
	}
	if !slices.Equal(judged.Unread, []string{"p95 of the routes of shares, read"}) || len(judged.Unlike) > 0 || !slices.Equal(judged.Besides, []string{"copy.snapshot_to_build_hours"}) {
		t.Errorf("unread %q, of another load %q, beside it %q", judged.Unread, judged.Unlike, judged.Besides)
	}
	errors := []onesource.Number{
		{Name: "the share of answers 5xx of the routes of comments, read", Subject: "the routes of comments, read", Limit: 0.001},
		{Name: "the share of answers 5xx of the routes of comments, write", Subject: "the routes of comments, write", Limit: 0.001, Value: 0.002},
		{Name: "the share of answers 5xx of every route", Subject: "every route", Limit: 0.0005, Value: 0.0001},
	}
	if !slices.Equal(judged.Errors, errors) || len(judged.Middle) != 1 || judged.Middle["the routes of comments, read"] != 100 {
		t.Errorf("the errors are %+v and the medians %v; want %+v", judged.Errors, judged.Middle, errors)
	}
	if p95 := judged.Processors["p95"]; p95 == nil || *p95 != 0.41 || judged.Processors["max"] != nil {
		t.Errorf("the processors: %v", judged.Processors)
	}
	without := func(id string) string {
		return strings.Replace(judgeReport, `"id": "`+id+`"`, `"id": "a-planted-word"`, 1)
	}
	for _, broken := range []string{
		`a-planted-word`, `{"measures": []}`, strings.ReplaceAll(judgeReport, `"unit": "s"`, `"unit": "ms"`), strings.ReplaceAll(judgeReport, `"unit": "ratio"`, `"unit": "a-planted-word"`),
		without("errors.all.5xx_rate"), without("family.comments.read.5xx_rate"), strings.Replace(judgeReport, `"value": 0.002`, `"value": null`, 1),
	} {
		if _, err := onesource.ReadJudged([]byte(broken)); err == nil || strings.Contains(err.Error(), "planted") {
			t.Errorf("%.40q: %v; want a refusal without a word of it", broken, err)
		}
	}
}

func TestALoadOfAnotherKindThanTheOneThatWasOrderedBreaksItsHour(t *testing.T) {
	t.Parallel()
	more := func(measure string) string {
		return strings.Replace(judgeReport, `{"measures": [`, `{"measures": [`+measure+",", 1)
	}
	for name, c := range map[string]struct{ report, unlike string }{
		"as it was ordered":              {judgeReport, ""},
		"half of it was sent":            {strings.Replace(judgeReport, `"gated": false, "state": "pass"}]`, `"gated": false, "state": "fail"}]`, 1), "load.sent_over_offered"},
		"nobody says what was sent":      {strings.Replace(judgeReport, `"load.sent_over_offered"`, `"load.another"`, 1), "load.sent_over_offered"},
		"a share of the load":            {more(`{"id": "load.share", "value": 0.5, "gated": false, "state": "unmeasured"}`), "load.share"},
		"the whole share of the load":    {more(`{"id": "load.share", "value": 1, "gated": false, "state": "pass"}`), ""},
		"one project gets more":          {more(`{"id": "load.one_project", "value": null, "gated": true, "state": "unmeasured"}`), "load.one_project"},
		"a route far from its plan":      {more(`{"id": "load.route.GET /a-planted-word/{key}", "value": 1, "gated": true, "state": "fail"}`), "load.route"},
		"a route of its own is too slow": {more(`{"id": "route.GET /a-planted-word/{key}.p95", "value": 1, "gated": true, "state": "fail"}`), ""},
	} {
		judged, err := onesource.ReadJudged([]byte(c.report))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var log bytes.Buffer
		hour := onesource.Hour{}
		hour.With(onesource.NewLog(&log, time.Now), judged)
		if (hour.Broken != "") != (c.unlike != "") || c.unlike != "" && !strings.Contains(log.String(), `"measure":"`+c.unlike+`"`) || strings.Contains(log.String(), "planted") {
			t.Errorf("%s: broken by %q:\n%s", name, hour.Broken, log.String())
		}
	}
}

func TestTheErrorsAreJudgedByTheMedianAndByTheOriginalBuildWhereThatMissesToo(t *testing.T) {
	t.Parallel()
	hours := func(shares ...float64) (out []onesource.Hour) {
		for _, share := range shares {
			out = append(out, onesource.Hour{Errors: []onesource.Number{{Name: "errors", Subject: "a family", Limit: 0.001, Value: share}}})
		}
		return out
	}
	broken, none := hours(0, 0, 0), hours(0, 0, 0)
	broken[2].Broken, none[1].Errors = "it broke off", nil
	for name, c := range map[string]struct {
		original, head []onesource.Hour
		pass           bool
	}{
		"within the limit":                            {hours(0), hours(0.001), true},
		"over the limit":                              {hours(0), hours(0.0011), false},
		"the original build is over it too":           {hours(0.01), hours(0.011), true},
		"more than a tenth over the original build's": {hours(0.01), hours(0.0111), false},
		"the original build misses by a little":       {hours(0.00105), hours(0.0011), true},
		"only the first hour is over it":              {hours(0, 0, 0), hours(0.9, 0, 0, 0), true},
		"most of the later hours are over it":         {hours(0, 0, 0), hours(0, 0.9, 0.9, 0), false},
		"an hour broke off":                           {hours(0), broken, false},
		"an hour has no share":                        {hours(0), none, false},
		"the head has no share at all":                {hours(0), []onesource.Hour{{}}, false},
	} {
		got := onesource.JudgeErrors(c.original, c.head)
		if len(got) != 1 || got[0].Pass != c.pass {
			t.Errorf("%s: %+v; want pass %v", name, got, c.pass)
		}
	}
}

func TestAFamilyCarriesTheStatementsOfItsLists(t *testing.T) {
	t.Parallel()
	judged, err := onesource.ReadJudged([]byte(judgeReport))
	if err != nil {
		t.Fatal(err)
	}
	reads, writes := onesource.FamilyName("comments", "read"), onesource.FamilyName("comments", "write")
	of := func(calls float64) map[string]onesource.Statement {
		return map[string]onesource.Statement{"1": {Use: onesource.Use{Calls: calls}}}
	}
	hour := onesource.Hour{
		Numbers:    []onesource.Number{{Name: "p95 of a list", Subject: "a list"}},
		Families:   map[string]string{"a list": reads, "a write": writes, "a question": "another"},
		Statements: map[string]map[string]onesource.Statement{"a list": of(3), "another list": of(4), "a write": of(5), "a question": of(6)},
	}
	var log bytes.Buffer
	hour.With(onesource.NewLog(&log, time.Now), judged)
	if !slices.Equal(hour.Unread, judged.Unread) || len(hour.Unread) != 1 {
		t.Errorf("the hour forgets the families without a number: %q", hour.Unread)
	}
	if nobody, err := (onesource.Nobody{}).Finish(context.Background()); err != nil || len(nobody.Unread) != 1 {
		t.Errorf("a load that nobody sends says %+v, %v; want that no family was measured", nobody, err)
	}
	if len(hour.Numbers) != 3 || hour.Statements[reads]["1"].Use.Calls != 3 || hour.Statements[writes]["1"].Use.Calls != 5 || len(hour.Statements) != 6 {
		t.Errorf("the hour has %d numbers and the statements %+v", len(hour.Numbers), hour.Statements)
	}
	for _, want := range []string{`"number":"p95 of the routes of shares, read"`, `"of_the_minutes":"p95","share":0.41`, `nobody read the database's processors in this hour","of_the_minutes":"max"`} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the log lacks %s:\n%s", want, log.String())
		}
	}
}

func commands(t *testing.T, log *bytes.Buffer, script string) (*onesource.Commands, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "made.json"), []byte(judgeReport), 0o600); err != nil {
		t.Fatal(err)
	}
	return &onesource.Commands{
		Load: []string{"/bin/sh", "-c", script, "load", "{name}", "{server}", "{warm}", "{hour}", "{clone}"}, Window: "{dir}/{name}.json",
		Judge: [][]string{{"/bin/sh", "-c", "exit 0"}, {"/bin/sh", "-c", `cp made.json "$1"; exit 2`, "judge", "{dir}/{name}.report"}}, Report: "{dir}/{name}.report",
		Environment: []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir}, Dir: dir, Clone: "second", Log: onesource.NewLog(log, time.Now), Ready: 10 * time.Second,
	}, dir
}

func TestALoadGivesTheHourThatItWritesDownAndThenItsReport(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var log bytes.Buffer
	from, to := time.Now().Truncate(time.Second).UTC(), time.Now().Add(500*time.Millisecond).UTC()
	load, dir := commands(t, &log, `cd "$HOME"; echo '{"window' > "$1.json"; sleep 0.3; echo '{"window_start": "0001-01-01T00:00:00Z"}' > "$1.json"; sleep 0.3
echo '{"window_start": "`+from.Format(time.RFC3339Nano)+`", "window_end": "`+to.Format(time.RFC3339Nano)+`"}' > "$1.json"; echo "$2 $3 $4 $5" > said; sleep 0.5`)
	load.Judge[1][2] = `cd "$HOME"; ` + load.Judge[1][2]
	window, ended, err := load.Start(ctx, "head-1", "http://127.0.0.1:7", 2*time.Minute, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !window.From.Equal(from) || !window.To.Equal(to) {
		t.Errorf("the hour is %v; want %v to %v", window, from, to)
	}
	judged, err := load.Finish(ctx)
	if err != nil || len(judged.Numbers) != 2 {
		t.Errorf("%d numbers, %v", len(judged.Numbers), err)
	}
	if said, err := os.ReadFile(filepath.Join(dir, "said")); err != nil || string(said) != "http://127.0.0.1:7 2m0s 1h0m0s second\n" {
		t.Errorf("the load was called with %q, %v", said, err)
	}
	select {
	case err := <-ended:
		t.Errorf("a load that lasted its hour counts as ended early: %v", err)
	default:
	}
}

func TestALoadOrAJudgeThatEndsWithAnErrorGivesNoNumbers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for name, c := range map[string]struct {
		ends, first, judge string
		says               string
	}{
		"each of them ends well":             {"0", "0", "0", ""},
		"the judge names a missed limit":     {"0", "0", "1", ""},
		"the judge names an unread number":   {"0", "0", "2", ""},
		"the judge could not read its input": {"0", "0", "3", "the judge"},
		"what the judge needs failed":        {"0", "1", "0", "the judge"},
		"the load failed":                    {"1", "0", "0", "the command of the load"},
	} {
		var log bytes.Buffer
		load, _ := commands(t, &log, `cd "$HOME"; echo '{"window_start": "`+now+`", "window_end": "`+now+`"}' > "$1.json"; sleep 0.3; exit `+c.ends)
		load.Judge = [][]string{{"/bin/sh", "-c", "exit " + c.first}, {"/bin/sh", "-c", `cd "$HOME"; cp made.json "$1"; exit ` + c.judge, "judge", "{dir}/{name}.report"}}
		if _, _, err := load.Start(ctx, "head-1", "", 0, time.Hour); err != nil {
			t.Fatal(err)
		}
		judged, err := load.Finish(ctx)
		if (err == nil) != (c.says == "") || err != nil && !strings.HasPrefix(err.Error(), c.says) || (len(judged.Numbers) == 2) != (c.says == "") {
			t.Errorf("%s: %d numbers, %v; want %q", name, len(judged.Numbers), err, c.says)
		}
	}
}

func TestALoadThatEndsTooEarlyIsSeen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var log bytes.Buffer
	load, _ := commands(t, &log, `cd "$HOME"; echo '{"window_start": "2027-01-01T00:00:00Z", "window_end": "`+time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+`"}' > "$1.json"; sleep 0.5`)
	_, ended, err := load.Start(ctx, "head-1", "", 0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		if err == nil {
			t.Error("the early end has no word")
		}
	case <-time.After(10 * time.Second):
		t.Error("nobody saw the end")
	}
	load, _ = commands(t, &log, `exit 3`)
	if _, _, err := load.Start(ctx, "head-1", "", 0, time.Hour); err == nil || !strings.Contains(err.Error(), "ended before it was ready") {
		t.Errorf("a load that never gives its hour: %v", err)
	}
}
