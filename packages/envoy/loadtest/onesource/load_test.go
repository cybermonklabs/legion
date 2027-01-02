package onesource_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

var (
	judgedFrom = time.Date(2027, 1, 14, 7, 0, 0, 0, time.UTC)
	judgedTo   = judgedFrom.Add(time.Hour)
)

const judgeReport = `{"run": {"server_commit": "aaa", "window": {"from": "2027-01-14T07:00:00Z", "to": "2027-01-14T08:00:00Z"}},
	"minutes": [{"5xx": 3, "resets": 1, "aborted": 0}, {"5xx": 2}], "refusals": {"entries": [{"codes": {"OVERLOADED": 4, "a-planted-word": 1}}]},
	"measures": [
	{"id": "family.comments.read.p95", "value": 0.25, "unit": "s", "limit": 0.3, "gated": true, "state": "pass"},
	{"id": "family.comments.write.p99", "value": 2.5, "unit": "s", "limit": 2, "gated": true, "state": "fail"},
	{"id": "family.comments.read.5xx_rate", "value": 0, "unit": "ratio", "limit": 0.001, "gated": true, "state": "pass"},
	{"id": "family.comments.read.p50", "value": 0.1, "unit": "s", "gated": false, "state": "pass"},
	{"id": "family.shares.read.p95", "value": null, "unit": "s", "limit": 0.3, "gated": true, "state": "unmeasured"},
	{"id": "route.GET /api/v1/issues/{key}/comments.p95", "value": 0.2, "unit": "s", "limit": 0.3, "gated": true, "state": "pass"},
	{"id": "route.GET /api/v1/issues/{key}/comments.5xx_rate", "value": 0.0002, "unit": "ratio", "limit": 0.001, "gated": true, "state": "pass"},
	{"id": "route.GET /api/v1/issues/{key}/comments.p50", "value": 0.05, "unit": "s", "gated": false, "state": "pass"},
	{"id": "replay.GET /api/v1/issues/{key}/comments.answered", "value": 700, "unit": "count", "gated": false, "state": "pass"},
	{"id": "replay.GET /api/v1/issues/{key}/comments?after=x&limit=20.answered", "value": 200, "unit": "count", "gated": false, "state": "pass"},
	{"id": "replay.POST /a-route/that/nobody/knows close.answered", "value": 7, "unit": "count", "gated": false, "state": "pass"},
	{"id": "replay.GET /api/v1/issues/{key}/comments.sent", "value": 9999, "unit": "count", "gated": false, "state": "pass"},
	{"id": "family.search.write.p95", "value": null, "unit": "s", "limit": 1, "gated": false, "state": "unmeasured"},
	{"id": "family.search.write.5xx_rate", "value": null, "unit": "ratio", "limit": 0.001, "gated": false, "state": "unmeasured"},
	{"id": "route.POST /api/v1/issues/{key}/artifacts.p99", "value": 9, "unit": "s", "limit": 2, "gated": false, "state": "fail"},
	{"id": "route.GET /api/v1/projects/{key}/artifacts.p95", "value": 0.7, "unit": "s", "gated": false, "state": "pass"},
	{"id": "route.GET /api/v1/projects/{key}/artifacts.largest_answer_bytes", "value": 7, "unit": "bytes", "gated": false, "state": "pass"},
	{"id": "db.cpu.p95_1m", "value": 0.41, "unit": "ratio", "limit": 0.65, "gated": true, "state": "pass"},
	{"id": "db.cpu.max_1m", "value": null, "unit": "ratio", "gated": true, "state": "unmeasured"},
	{"id": "family.comments.write.5xx_rate", "value": 0.002, "unit": "ratio", "limit": 0.001, "gated": true, "state": "fail"},
	{"id": "family.shares.read.5xx_rate", "value": null, "unit": "ratio", "limit": 0.001, "gated": true, "state": "unmeasured"},
	{"id": "errors.all.5xx_rate", "value": 0.0001, "unit": "ratio", "limit": 0.0005, "gated": true, "state": "pass", "basis": {"total": 84000}},
	{"id": "load.live_sessions", "value": 12, "unit": "sessions", "limit": 22890, "gated": false, "state": "fail"},
	{"id": "load.route_calls", "value": 3, "unit": "count", "limit": 0, "gated": true, "state": "pass, not yet explained: lighter than production"},
	{"id": "copy.snapshot_to_build_hours", "value": 30, "unit": "h", "limit": 24, "gated": true, "state": "fail"},
	{"id": "run.ready_to_start_hours", "value": 1, "unit": "h", "limit": 24, "gated": true, "state": "pass"},
	{"id": "load.socket_opens.GET /ws/live", "value": 3, "unit": "count", "limit": 9, "gated": false, "state": "fail"},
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
		{Name: "p95 of GET /api/v1/issues/{key}/comments", Subject: "GET /api/v1/issues/{key}/comments", Limit: 300, Value: 200},
	}
	if !slices.Equal(judged.Numbers, want) {
		t.Errorf("the numbers are %+v; want %+v", judged.Numbers, want)
	}
	if !slices.Equal(judged.Unread, []string{"p95 of the routes of shares, read"}) || len(judged.Unlike) > 0 || !slices.Equal(judged.Besides, []string{"copy.snapshot_to_build_hours"}) {
		t.Errorf("unread %q, of another load %q, beside it %q", judged.Unread, judged.Unlike, judged.Besides)
	}
	if !slices.Equal(judged.Light, []string{"load.live_sessions", "load.plan"}) || !maps.Equal(judged.Failures, map[string]int64{"5xx": 5, "resets": 1, "OVERLOADED": 4}) || judged.Commit != "aaa" || !judged.Window.From.Equal(judgedFrom) || !judged.Window.To.Equal(judgedTo) {
		t.Errorf("less than R1 %q, failures %v, commit %q, hour %v", judged.Light, judged.Failures, judged.Commit, judged.Window)
	}
	var loose []string
	for _, one := range judged.Ungated {
		loose = append(loose, fmt.Sprint(one.Name, " | ", one.Limit, " | ", one.Value != nil, " | ", one.Why))
	}
	if want := []string{
		"p95 of the routes of search, write | 1000 | false | the hour held no request of it",
		"p99 of POST /api/v1/issues/{key}/artifacts | 2000 | true | a part of the load that stands in for another service can have made it",
		"p95 of GET /api/v1/projects/{key}/artifacts | 0 | true | the judge gives it no limit",
	}; !slices.Equal(loose, want) || *judged.Ungated[1].Value != 9000 {
		t.Errorf("not held to a limit are %q; want %q", loose, want)
	}
	errors := []onesource.Number{
		{Name: "the share of answers 5xx of the routes of comments, read", Subject: "the routes of comments, read", Limit: 0.001},
		{Name: "the share of answers 5xx of GET /api/v1/issues/{key}/comments", Subject: "GET /api/v1/issues/{key}/comments", Limit: 0.001, Value: 0.0002},
		{Name: "the share of answers 5xx of the routes of comments, write", Subject: "the routes of comments, write", Limit: 0.001, Value: 0.002},
		{Name: "the share of answers 5xx of every route", Subject: "every route", Limit: 0.0005, Value: 0.0001},
	}
	if !slices.Equal(judged.Errors, errors) || len(judged.Middle) != 2 || judged.Middle["the routes of comments, read"] != 100 || judged.Middle["GET /api/v1/issues/{key}/comments"] != 50 {
		t.Errorf("the errors are %+v and the medians %v; want %+v", judged.Errors, judged.Middle, errors)
	}
	if judged.Sent != 84000 || !maps.Equal(judged.Asked, map[string]int64{"GET /api/v1/issues/{key}/comments": 900, "POST /a-route/that/nobody/knows": 7}) {
		t.Errorf("the load sent %d requests, to the routes %v", judged.Sent, judged.Asked)
	}
	if p95 := judged.Processors["p95"]; p95 == nil || *p95 != 0.41 || judged.Processors["max"] != nil {
		t.Errorf("the processors: %v", judged.Processors)
	}
	without := func(id string) string {
		return strings.Replace(judgeReport, `"id": "`+id+`"`, `"id": "a-planted-word"`, 1)
	}
	for _, broken := range []string{
		`a-planted-word`, `{"measures": []}`, strings.ReplaceAll(judgeReport, `"unit": "s"`, `"unit": "ms"`), strings.ReplaceAll(judgeReport, `"unit": "ratio"`, `"unit": "a-planted-word"`),
		without("errors.all.5xx_rate"), without("family.comments.read.5xx_rate"), without("route.GET /api/v1/issues/{key}/comments.5xx_rate"), strings.Replace(judgeReport, `"value": 0.002`, `"value": null`, 1),
		strings.Replace(judgeReport, "family.search.write.p95", "family.a-planted-word.p95", 1), strings.Replace(judgeReport, "route.POST /api", "route.POST a-planted-word", 1),
	} {
		if _, err := onesource.ReadJudged([]byte(broken)); err == nil || strings.Contains(err.Error(), "planted") {
			t.Errorf("%.40q: %v; want a refusal without a word of it", broken, err)
		}
	}
}

func TestALoadOfAnotherKindThanTheOneThatWasOrderedBreaksItsHour(t *testing.T) {
	t.Parallel()
	more := func(measure string) string {
		return strings.Replace(judgeReport, `"measures": [`, `"measures": [`+measure+",", 1)
	}
	const another = "the judge's report is that of another hour"
	for name, c := range map[string]struct{ report, unlike string }{
		"another hour":                   {strings.Replace(judgeReport, "07:00:00Z", "06:00:00Z", 1), another},
		"an hour that ends elsewhere":    {strings.Replace(judgeReport, "08:00:00Z", "08:00:03Z", 1), another},
		"as it was ordered":              {judgeReport, ""},
		"half of it was sent":            {strings.Replace(judgeReport, `"gated": false, "state": "pass"}]}`, `"gated": false, "state": "fail"}]}`, 1), "load.sent_over_offered"},
		"nobody says what was sent":      {strings.Replace(judgeReport, `"load.sent_over_offered"`, `"load.another"`, 1), "load.sent_over_offered"},
		"a share of the load":            {more(`{"id": "load.share", "value": 0.5, "gated": true, "state": "unmeasured"}`), ""},
		"the whole share of the load":    {more(`{"id": "load.share", "value": 1, "gated": false, "state": "pass"}`), ""},
		"one project gets more":          {more(`{"id": "load.one_project", "value": null, "gated": true, "state": "unmeasured"}`), "load.one_project"},
		"a route far from its plan":      {more(`{"id": "load.route.GET /a-planted-word/{key}", "value": 1, "gated": true, "state": "fail"}`), "load.route"},
		"a route of its own is too slow": {more(`{"id": "route.GET /another/{key}.p95", "value": 1, "unit": "s", "limit": 0.3, "gated": true, "state": "fail"}, {"id": "route.GET /another/{key}.5xx_rate", "value": 0, "unit": "ratio", "limit": 0.001, "gated": true, "state": "pass"}`), ""},
	} {
		judged, err := onesource.ReadJudged([]byte(c.report))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var log bytes.Buffer
		hour := onesource.Hour{From: judgedFrom.Add(time.Second / 2), To: judgedTo}
		hour.With(onesource.NewLog(&log, time.Now), judged, nil)
		said := `"measure":"` + c.unlike + `"`
		if c.unlike == another {
			said = another
		}
		if (hour.Broken != "") != (c.unlike != "") || c.unlike != "" && !strings.Contains(log.String(), said) || strings.Contains(log.String(), "planted") {
			t.Errorf("%s: broken by %q:\n%s", name, hour.Broken, log.String())
		}
		if part := name == "a share of the load"; part != slices.Contains(hour.Light, "load.share") {
			t.Errorf("%s: the load is less than that of R1 by %q", name, hour.Light)
		}
	}
}

func TestAnHourTakesWhatTheJudgeSaysOfItsFamilies(t *testing.T) {
	t.Parallel()
	judged, err := onesource.ReadJudged([]byte(judgeReport))
	if err != nil {
		t.Fatal(err)
	}
	judged.LeftOut = []string{"GET /api/v1/lenses", "PATCH /api/v1/comments/{id}", "DELETE /api/v1/a-route/{id}", "PUT /api/v1/a-route/{id}"}
	hour := onesource.Hour{From: judgedFrom, To: judgedTo, Numbers: []onesource.Number{{Name: "p95 of a list", Subject: "a list"}}}
	var log bytes.Buffer
	hour.With(onesource.NewLog(&log, time.Now), judged, func(method, path string) onesource.Route {
		family := map[string]string{"GET": "comments", "DELETE": "other", "PUT": "other"}[method]
		if family == "" {
			return onesource.Route{}
		}
		return onesource.Route{Name: method + " " + path, Family: onesource.FamilyName(family, map[bool]string{true: "read", false: "write"}[method == "GET"])}
	})
	var unheard []string
	for _, one := range hour.Ungated[len(judged.Ungated):] {
		unheard = append(unheard, one.Name+" | "+one.Subject+" | "+string(one.Why))
	}
	if want := []string{
		"p95 of the routes of other, write | the routes of other, write | the load leaves out every route of it", "p99 of the routes of other, write | the routes of other, write | the load leaves out every route of it",
	}; !slices.Equal(unheard, want) || !slices.Equal(hour.LeftOut, judged.LeftOut) || len(judged.Ungated) != 3 {
		t.Errorf("the families that the load leaves out are %q; want %q once, and the routes %q", unheard, want, hour.LeftOut)
	}
	if !slices.Equal(hour.Unread, judged.Unread) || len(hour.Unread) != 1 {
		t.Errorf("the hour forgets the families without a number: %q", hour.Unread)
	}
	if nobody, err := (onesource.Nobody{}).Finish(context.Background()); err != nil || len(nobody.Unread) != 1 {
		t.Errorf("a load that nobody sends says %+v, %v; want that no family was measured", nobody, err)
	}
	if want := map[string]string{"GET /api/v1/issues/{key}/comments": onesource.FamilyName("comments", "read"), "POST /a-route/that/nobody/knows": ""}; len(hour.Numbers) != 4 || hour.Sent != 84000 || !maps.Equal(hour.Families, want) {
		t.Errorf("the hour has %d numbers, %d requests and the families %v; want 4, 84000 and %v", len(hour.Numbers), hour.Sent, hour.Families, want)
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
	if err != nil || len(judged.Numbers) != 3 {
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

func TestALoadThatIsNotReadyInTimeNamesTheStatementThatRanLongest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn := connected(t)
	mustExec(t, conn, `create table slow_list (id int); insert into slow_list values (1); create table later_list (id int); insert into later_list values (1)`)
	over := make(chan error, 2)
	for _, table := range []string{"slow_list", "later_list"} {
		busy, err := pgx.ConnectConfig(ctx, conn.Config())
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			_, err := busy.Exec(ctx, `select pg_sleep(300) from `+table)
			over <- err
		}()
		for runs := false; !runs; {
			if err := conn.QueryRow(ctx, `select exists (select from pg_stat_activity where datname = current_database() and query = 'select pg_sleep(300) from ' || $1 and state = 'active')`, table).Scan(&runs); err != nil {
				t.Fatal(err)
			}
		}
	}
	started := func(script string, within time.Duration, ctx context.Context) (onesource.Hour, error, string) {
		var log, unread bytes.Buffer
		load, _ := commands(t, &unread, `cd "$HOME"; `+script)
		load.Ready = within
		station := &onesource.Station{Database: conn.Config(), Log: onesource.NewLog(&log, time.Now), Now: time.Now}
		ready, err := onesource.Begun(ctx, station, load, onesource.Pacing{Warm: time.Minute, Hour: time.Hour})
		return ready, err, log.String()
	}
	ready, err, said := started("exec sleep 60", 3*time.Second, ctx)
	if err == nil || !ready.Late || !strings.Contains(said, `"tables":"slow_list"`) || !strings.Contains(said, "ran longest") || strings.Contains(said, "pg_sleep") {
		t.Errorf("a load that is not ready in time gives %+v, %v and says %s", ready, err, said)
	}
	if ready, err, said := started("exit 1", time.Minute, ctx); err == nil || ready.Late || said != "" {
		t.Errorf("a load that ends gives %+v, %v and says %s; want no word of a limit", ready, err, said)
	}
	ending, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	if ready, err, said := started("exec sleep 60", time.Minute, ending); err == nil || ready.Late || said != "" {
		t.Errorf("where the program itself ends: %+v, %v, %s; want no word of a limit", ready, err, said)
	}
	from := time.Now().Add(6 * time.Minute).UTC()
	window := `echo '{"window_start": "` + from.Format(time.RFC3339Nano) + `", "window_end": "` + from.Add(time.Hour).Format(time.RFC3339Nano) + `"}' > one.json; exec sleep 60`
	if ready, err, _ := started(window, time.Minute, ctx); err != nil || ready.Late || ready.Readied < 250 || ready.Readied > 300 {
		t.Errorf("a load whose hour begins in six minutes, one of them to warm up, was ready after %+v, %v; want nearly 300 seconds", ready, err)
	}

	if ended, err := onesource.Freed(ctx, conn, time.Hour); err != nil || ended != 0 {
		t.Errorf("%d statements of over an hour were ended, %v; want none", ended, err)
	}
	if ended, err := onesource.Freed(ctx, conn, 0); err != nil || ended != 2 {
		t.Errorf("%d statements were ended, %v; want the two that still ran", ended, err)
	}
	for range 2 {
		var closed *pgconn.PgError
		if err := <-over; !errors.As(err, &closed) || closed.Code != "57P01" {
			t.Errorf("a statement that counts as ended came to its end with %v; want the code 57P01", err)
		}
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
		if (err == nil) != (c.says == "") || err != nil && !strings.HasPrefix(err.Error(), c.says) || (len(judged.Numbers) == 3) != (c.says == "") {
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

func TestALoadIsThatOfTheOrderOnlyWhereTheJudgeSaysSo(t *testing.T) {
	t.Parallel()
	without := regexp.MustCompile(`\{"id": "load\.live_sessions"[^}]*\},`).ReplaceAllString(judgeReport, "")
	with := func(measures ...string) string {
		return strings.Replace(without, `"measures": [`, `"measures": [`+strings.Join(measures, ",")+",", 1)
	}
	live, plan := `{"id": "load.live_sessions", "value": 9, "gated": false, "state": "%s"}`, `{"id": "load.plan", "gated": false, "state": "%s"}`
	pass := []string{fmt.Sprintf(live, "pass"), fmt.Sprintf(plan, "pass")}
	for name, c := range map[string]struct {
		report string
		light  []string
	}{
		"all of it is there":                  {with(pass...), nil},
		"fewer sessions":                      {with(fmt.Sprintf(live, "fail"), pass[1]), []string{"load.live_sessions"}},
		"nobody counted the sessions":         {with(fmt.Sprintf(live, "unmeasured"), pass[1]), []string{"load.live_sessions"}},
		"another plan":                        {with(pass[0], fmt.Sprintf(plan, "fail")), []string{"load.plan"}},
		"another multiple":                    {with(append(pass, `{"id": "load.rate_multiple", "value": 1, "gated": false, "state": "fail"}`)...), []string{"load.rate_multiple"}},
		"more sockets opened than in the day": {with(append(pass, `{"id": "load.socket_opens.GET /ws/live", "value": 1, "gated": false, "state": "fail"}`)...), nil},
		"the copy is older than a day":        {with(append(pass, `{"id": "run.ready_to_start_hours", "value": 30, "gated": false, "state": "fail"}`)...), nil},
		"nobody says either":                  {without, []string{"load.live_sessions", "load.plan"}},
		"it leaves a route out":               {with(append(pass, `{"id": "load.route.DELETE /api/v1/comments/{id}", "unit": "count", "limit": 9, "gated": false, "state": "unmeasured"}`)...), nil},
		"a route in another form":             {with(append(pass, `{"id": "load.route.DELETE a-planted-word", "unit": "count", "limit": 9, "gated": false, "state": "unmeasured"}`)...), []string{"load.route"}},
	} {
		judged, err := onesource.ReadJudged([]byte(c.report))
		if err != nil || !slices.Equal(judged.Light, c.light) {
			t.Errorf("%s: %q, %v; want %q", name, judged.Light, err, c.light)
		}
		if left := slices.Equal(judged.LeftOut, []string{"DELETE /api/v1/comments/{id}"}); left != (name == "it leaves a route out") || !left && len(judged.LeftOut) > 0 {
			t.Errorf("%s: the routes that the load leaves out are %q", name, judged.LeftOut)
		}
	}
}
