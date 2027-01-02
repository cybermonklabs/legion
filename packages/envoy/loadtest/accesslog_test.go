package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

func TestTheAccessLogReaderReadsEveryShapeOfLine(t *testing.T) {
	t.Parallel()
	fixtures, err := filepath.Glob(filepath.Join("testdata", "accesslog", "*.txt"))
	if err != nil || len(fixtures) == 0 {
		t.Fatalf("no access-log fixture under testdata/accesslog: %v", err)
	}
	for _, path := range fixtures {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := readAccessLog(f, time.Time{}, time.Time{})
		_ = f.Close()
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if want := strings.Count(string(raw), `"dispatch: request"`); len(lines) != want {
			t.Fatalf("%s: read %d request lines of %d", path, len(lines), want)
		}
		for i, l := range lines {
			if l.At.IsZero() || l.Method == "" || !strings.HasPrefix(l.Route, "/") || l.Status < 100 || l.ElapsedMs < 0 {
				t.Errorf("%s line %d read as %+v", path, i+1, l)
			}
		}
	}

	lines := readFixture(t, "production.txt")
	byShape := map[string]accessLine{}
	for _, l := range lines {
		switch {
		case l.Aborted:
			byShape["aborted"] = l
		case l.SearchKey != "":
			byShape["search"] = l
		case l.Credential != "":
			byShape["credential"] = l
		default:
			byShape[fmt.Sprint(l.Status)] = l
		}
	}
	for _, shape := range []string{"200", "304", "499", "503", "credential", "search", "aborted"} {
		if _, ok := byShape[shape]; !ok {
			t.Errorf("production.txt holds no line of shape %s", shape)
		}
	}
	if l := byShape["503"]; l.Route != "/api/v1/agents" || l.RosterWaitMs != 121 || l.ElapsedMs != 123 || l.DBCalls != 3 || l.CallerKind != "user" {
		t.Errorf("the 503 line read as %+v", l)
	}
	if l := byShape["499"]; l.Caller != "" || l.CallerKind != "shared-token" || l.Bytes != 52 {
		t.Errorf("the 499 line, its caller quoted empty, read as %+v", l)
	}
	if l := byShape["credential"]; l.Method != "POST" || l.Status != 201 || l.Credential != "person@example.com" || l.CallerKind != "session" {
		t.Errorf("the line with credential= read as %+v", l)
	}
	if l := byShape["search"]; l.SearchKey != "0123456789abcdef" || l.SearchShape != "meaning-every" || l.ElapsedMs != 15337 {
		t.Errorf("the search line read as %+v", l)
	}
	if l := byShape["aborted"]; l.Status != 200 || l.Bytes != 197120 || l.Route != "/api/v1/issues/{key}/artifacts/{slug}/versions/{number}" {
		t.Errorf("the aborted line read as %+v", l)
	}
	if l := byShape["304"]; l.Bytes != 0 || l.ElapsedMs != 4 || l.At != time.Date(2026, 12, 3, 8, 3, 30, 516_000_000, time.UTC) {
		t.Errorf("the 304 line read as %+v", l)
	}

	sizes := map[int64]accessLine{}
	for _, l := range readFixture(t, "issue-list-production.txt") {
		sizes[l.Bytes] = l
	}
	for _, n := range []int64{1772, 3971, 424284, 3681594, 6729489, 47} {
		if l, ok := sizes[n]; !ok || l.Route != "/api/v1/issues" || l.Status != 200 || l.Streamed || l.FirstByte || l.Held {
			t.Errorf("issue-list-production.txt's answer of %d bytes read as %+v", n, l)
		}
	}
	if l := sizes[3681594]; l.UserAgent != "curl/8.14.1" || l.ElapsedMs != 1840 || l.DBMs != 1507 || l.RosterWaitMs != 22 || l.CallerKind != "token" {
		t.Errorf("production's 3.7 MB listing read as %+v", l)
	}
	if l := sizes[3971]; !strings.HasPrefix(l.UserAgent, "Mozilla/5.0 (X11; Linux x86_64)") || l.CallerKind != "user" {
		t.Errorf("production's web app listing, its user agent quoted, read as %+v", l)
	}
	if l := sizes[74697]; l.Route != "/api/v2/issues" || l.CallerKind != "broker-token" || l.ElapsedMs != 141 {
		t.Errorf("production's /api/v2/issues line read as %+v", l)
	}
	shapes := readFixture(t, "issue-list-new-shapes.txt")
	if len(shapes) != 6 {
		t.Fatalf("issue-list-new-shapes.txt read %d lines, want 6", len(shapes))
	}
	if l := shapes[0]; !l.Streamed || l.StreamFetches != 3 || !l.Held || l.StreamHoldStartMs != 3 || l.StreamHoldMs != 810 ||
		!l.FirstByte || l.FirstByteMs != 34 || l.ElapsedMs != 813 || l.QueryKeys != "project" || l.StreamEnd != "" || l.Aborted || l.UserAgent != "dispatch-cli/1.0" {
		t.Errorf("the whole stream read as %+v", l)
	}
	for i, end := range []string{"database", "write", "timeout"} {
		if l := shapes[i+1]; l.StreamEnd != end || !l.Aborted || l.Status != 200 || l.StreamFetches != 2 || l.StreamHoldMs != 808 || l.FirstByteMs != 34 {
			t.Errorf("the stream that ended early by %s read as %+v", end, l)
		}
	}
	if l := shapes[4]; l.Status != accesslog.StatusClientClosed || l.Aborted || l.StreamEnd != "" || !l.Streamed {
		t.Errorf("the stream its client closed read as %+v", l)
	}
	if l := shapes[5]; l.Route != "/api/v2/issues" || l.QueryKeys != "ancestor,changed_after,key" || l.Streamed || l.Held || l.FirstByte {
		t.Errorf("the /api/v2 line with query_keys read as %+v", l)
	}
	var forms []string
	for _, l := range readFixture(t, "issue-list-advances-forms.txt") {
		if l.QueryKeys != "advances" || l.UserAgent != "" {
			t.Errorf("an advances line read as %+v", l)
		}
		forms = append(forms, l.AdvancesForm)
	}
	if want := []string{"one", "keyword", "keyword", "several"}; !slices.Equal(forms, want) {
		t.Errorf("issue-list-advances-forms.txt read the advances forms %v, want %v", forms, want)
	}

	mixed := strings.Join([]string{
		`time=2026-12-03T08:00:00.000Z level=INFO msg="dispatch: listening" addr=127.0.0.1:10005`,
		`{"time":"2026-12-03T08:00:00Z","level":"INFO","msg":"dispatch: rate reading"}`,
		`time=2026-12-03T08:00:01.000Z level=WARN msg="dispatch: request served with the previous shared token" caller=x`,
		`{"time":"2026-12-03T08:00:01Z","severity":"WARNING","message":"dispatch: request served with the previous shared token","caller":"x","detail":"dispatch: request"}`,
		accessText(time.Date(2026, 12, 3, 8, 0, 2, 0, time.UTC), "GET", "/api/v2/me", 200, 3),
	}, "\n")
	got, err := readAccessLog(strings.NewReader(mixed), time.Time{}, time.Time{})
	if err != nil || len(got) != 1 || got[0].Route != "/api/v2/me" {
		t.Fatalf("a log of mixed lines read as %+v, %v; want the one request line", got, err)
	}
	broken := mixed + "\n" + strings.NewReplacer("elapsed_ms=3", "elapsed_ms=three", "db_ms=1", "db_ms=one").Replace(accessText(time.Now(), "GET", "/api/v2/me", 200, 3))
	if _, err := readAccessLog(strings.NewReader(broken), time.Time{}, time.Time{}); err == nil || !strings.Contains(err.Error(), "line 6") ||
		!strings.Contains(err.Error(), `elapsed_ms "three"`) || strings.Contains(err.Error(), "db_ms") {
		t.Fatalf("a request line whose elapsed_ms and db_ms do not read was refused with %v, want its line and its first field, elapsed_ms", err)
	}
	for name, line := range map[string]string{
		"a JSON line whose elapsed_ms does not read": strings.Replace(accessJSON(time.Now(), "GET", "/api/v2/me", 200, 3), `"elapsed_ms":3`, `"elapsed_ms":"three"`, 1),
		"a cut JSON line":                                    strings.TrimSuffix(accessJSON(time.Now(), "GET", "/api/v2/me", 200, 3), "}"),
		"a JSON line that lost its front":                    strings.SplitN(accessJSON(time.Now(), "GET", "/api/v2/me", 200, 3), "INFO", 2)[1],
		"a JSON line behind a partial JSON line":             `{"time":"2026-12-03T08:00:01Z","severity":"ERROR","message":"dispatch: stream wri` + accessJSON(time.Now(), "GET", "/api/v2/me", 200, 3),
		"a text line with another text line right behind it": accessText(time.Now(), "GET", "/api/v2/me", 200, 3) + `time=2026-12-03T08:00:01.000Z level=INFO msg="dispatch: listening"`,
		"a JSON line behind another writer's partial line":   "gc 52 @0.554s 28%: 0.18" + accessJSON(time.Now(), "GET", "/api/v2/me", 200, 3),
	} {
		if _, err := readAccessLog(strings.NewReader(mixed+"\n"+line), time.Time{}, time.Time{}); err == nil || !strings.Contains(err.Error(), "line 6") {
			t.Errorf("%s was refused with %v, want its line named", name, err)
		}
	}
	at := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	window := strings.Join([]string{
		accessText(at.Add(-time.Second), "GET", "/api/v2/me", 200, 1),
		accessText(at, "GET", "/api/v2/me", 200, 2),
		accessText(at.Add(time.Minute), "GET", "/api/v2/me", 200, 3),
		accessText(at.Add(time.Minute+time.Millisecond), "GET", "/api/v2/me", 200, 4),
	}, "\n")
	got, err = readAccessLog(strings.NewReader(window), at, at.Add(time.Minute))
	if err != nil || len(got) != 2 || got[0].ElapsedMs != 2 || got[1].ElapsedMs != 3 {
		t.Fatalf("the window [from, to] kept %+v, %v; want the two lines inside it", got, err)
	}
}

func TestTheAccessLogReaderReadsBothFormsAlike(t *testing.T) {
	text, object := readFixture(t, "issue-list-new-shapes.txt"), readFixture(t, "issue-list-new-shapes-json.txt")
	for i := range text {
		text[i].At = time.Time{}
	}
	for i := range object {
		object[i].At = time.Time{}
	}
	if len(text) == 0 || !slices.Equal(object, text) {
		t.Fatalf("the JSON lines read as\n%+v\nwant the text lines' reading\n%+v", object, text)
	}
}

func TestTheRefusalOfAJSONLineQuotesNoneOfIt(t *testing.T) {
	line := accessJSON(time.Now(), "GET", "/api/v1/whoami", 200, 3)
	for name, bad := range map[string]string{
		"a cut line":              strings.TrimSuffix(line, "}"),
		"words after the object":  line + " person@example.com",
		"an object for a number":  strings.Replace(line, `"status":200`, `"status":{"caller":"person@example.com"}`, 1),
		"a list of request lines": `{"message":"dispatch: request","lines":[` + line + `]}`,
	} {
		if _, ok, err := parseAccessLine(bad); ok || err == nil || strings.Contains(err.Error(), "person@") {
			t.Errorf("%s was read (%t) or refused with %v, want a refusal that quotes none of the line", name, ok, err)
		}
	}
}

func TestTheAccessLogAndServerLatencyReadAbortedOneWay(t *testing.T) {
	at := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	route := routeKey{method: "GET", route: "/api/v2/me"}
	for _, c := range []struct {
		value     string
		fault     bool
		malformed bool
	}{
		{"true", true, false},
		{"false", false, false},
		{"yes", false, true},
	} {
		for form, line := range map[string]string{
			"text": accessText(at, route.method, route.route, 200, 3) + " aborted=" + c.value,
			"JSON": strings.TrimSuffix(accessJSON(at, route.method, route.route, 200, 3), "}") + `,"aborted":` + map[string]string{"true": "true", "false": "false", "yes": `"yes"`}[c.value] + "}",
		} {
			t.Run(form+" aborted="+c.value, func(t *testing.T) {
				lines, err := readAccessLog(strings.NewReader(line), time.Time{}, time.Time{})
				latency, latencyErr := readLatencyLog(strings.NewReader(line), time.Time{}, time.Time{}, nil)
				if latencyErr != nil {
					t.Fatal(latencyErr)
				}
				if c.malformed {
					if want := `line 1: a request line whose aborted "yes" does not read`; err == nil || err.Error() != want {
						t.Errorf("accesslog read the line as %+v, %v; want the refusal %q", lines, err, want)
					}
					if want := []malformedLine{{line: 1, reason: `aborted="yes" does not parse`}}; !slices.Equal(latency.malformed, want) {
						t.Errorf("server-latency counted %+v malformed, want %+v", latency.malformed, want)
					}
					return
				}
				if err != nil || len(lines) != 1 || lines[0].fault() != c.fault {
					t.Errorf("accesslog read the line as %+v, %v; want one line whose fault is %t", lines, err, c.fault)
				}
				fiveXX := 0
				if c.fault {
					fiveXX = 1
				}
				if rl := latency.routes[route]; len(latency.malformed) != 0 || rl == nil || rl.fiveXX != fiveXX {
					t.Errorf("server-latency read the line as %+v, malformed %+v; want %d 5xx of %s", rl, latency.malformed, fiveXX, route)
				}
			})
		}
	}
}

func readFixture(t *testing.T, name string) []accessLine {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "accesslog", name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	lines, err := readAccessLog(f, time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

func accessText(at time.Time, method, route string, status int, elapsedMs int64) string {
	return fmt.Sprintf(`time=%s level=INFO msg="dispatch: request" method=%s route=%s path=%s caller_kind=token caller=person@example.com host=<name>.<tailnet>.ts.net address=192.0.2.1 peer=192.0.2.2 user_agent="loadgen test" status=%d elapsed_ms=%d bytes=10 db_ms=1 db_calls=1 db_wait_ms=0 roster_wait_ms=0`,
		at.UTC().Format("2006-01-02T15:04:05.000Z07:00"), method, route, strings.ReplaceAll(route, "{key}", "LGA-1"), status, elapsedMs)
}

func accessJSON(at time.Time, method, route string, status int, elapsedMs int64) string {
	return fmt.Sprintf(`{"time":%q,"severity":"INFO","message":"dispatch: request","method":%q,"route":%q,"path":%q,"caller_kind":"token","caller":"person@example.com","host":"<name>.<tailnet>.ts.net","address":"192.0.2.1","peer":"192.0.2.2","user_agent":"loadgen test","status":%d,"elapsed_ms":%d,"bytes":10,"db_ms":1,"db_calls":1,"db_wait_ms":0,"roster_wait_ms":0}`,
		at.UTC().Format(time.RFC3339Nano), method, route, strings.ReplaceAll(route, "{key}", "LGA-1"), status, elapsedMs)
}

func accessLogOf(route string, n int, elapsed func(int) int64, status func(int) int) string {
	var b strings.Builder
	at := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	for i := range n {
		b.WriteString(accessText(at.Add(time.Duration(i)*time.Millisecond), "GET", route, status(i), elapsed(i)))
		b.WriteByte('\n')
	}
	return b.String()
}

func judged(t *testing.T, log string, mix *routeMix, offered map[string]int) map[string]routeReport {
	t.Helper()
	out := map[string]routeReport{}
	for _, r := range accessReport(judgedLines(t, log), mix, offered) {
		r.judge()
		out[r.Route] = r
	}
	return out
}

func ok(int) int { return 200 }

func TestTheAccessLogJudgeFailsARouteOverItsLimit(t *testing.T) {
	t.Parallel()
	if r := reportRoute("GET /x", judgedLines(t, accessLogOf("/x", 100, func(i int) int64 { return int64(i + 1) }, ok)), -1); r.P50Ms != 50 || r.P95Ms != 95 || r.P99Ms != 99 {
		t.Fatalf("1 to 100 ms read p50 %d, p95 %d, p99 %d; want 50, 95, 99 by nearest rank", r.P50Ms, r.P95Ms, r.P99Ms)
	}
	cases := []struct {
		name    string
		elapsed func(int) int64
		status  func(int) int
		fail    string
	}{
		{"p95 at 300 ms", func(i int) int64 { return map[bool]int64{true: 301, false: 300}[i >= 950] }, ok, ""},
		{"p95 over 300 ms", func(i int) int64 { return map[bool]int64{true: 301, false: 10}[i >= 940] }, ok, "p95 301 ms is over 300 ms"},
		{"p99 at 1,000 ms", func(i int) int64 {
			switch {
			case i >= 990:
				return 5000
			case i >= 980:
				return 1000
			}
			return 10
		}, ok, ""},
		{"p99 over 1,000 ms", func(i int) int64 { return map[bool]int64{true: 1001, false: 10}[i >= 985] }, ok, "p99 1001 ms is over 1000 ms"},
		{"one 5xx in 1,000", func(int) int64 { return 5 }, func(i int) int { return map[bool]int{true: 503, false: 200}[i == 7] }, ""},
		{"two 5xx in 1,000", func(int) int64 { return 5 }, func(i int) int { return map[bool]int{true: 500, false: 200}[i == 7 || i == 8] }, "2 5xx in 1000 is over 1 in 1000"},
		{"a client that left is no 5xx", func(int) int64 { return 5 }, func(i int) int { return map[bool]int{true: 499, false: 304}[i < 10] }, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := judged(t, accessLogOf("/api/v2/agents", 1000, c.elapsed, c.status), nil, nil)["GET /api/v2/agents"]
			failures := strings.Join(r.Failures, "; ")
			if c.fail == "" && failures != "" {
				t.Fatalf("the route fails with %q, want a pass (%+v)", failures, r)
			}
			if c.fail != "" && !strings.Contains(failures, c.fail) {
				t.Fatalf("the route fails with %q, want %q (%+v)", failures, c.fail, r)
			}
		})
	}
	mix, err := parseRouteMix("test", "1 cli agent GET /api/v2/me\n1 cli agent GET /api/v2/agents\n")
	if err != nil {
		t.Fatal(err)
	}
	refused := accessLogOf("/api/v2/me", 100, func(int) int64 { return 2 }, func(i int) int { return map[bool]int{true: 429, false: 200}[i == 0] })
	rows := judged(t, refused, &mix, nil)
	if r := rows["GET /api/v2/me"]; len(r.Failures) != 1 || !strings.Contains(r.Failures[0], "1 requests were refused (4xx)") {
		t.Fatalf("a route that refused one request judged %q, want the refusal named", r.Failures)
	}
	if r := rows["GET /api/v2/agents"]; r.Completed != 0 || len(r.Failures) != 1 || !strings.Contains(r.Failures[0], "no request of the route was served") {
		t.Fatalf("a route of the mix the log never served judged %+v", r)
	}
}

func TestTheAccessLogJudgesAStreamToItsFirstByteAndAWholeListToItsLast(t *testing.T) {
	t.Parallel()
	const streamed, whole, paged = "/api/v1/issues", "/api/v1/projects/{key}/artifacts", "/api/v2/projects/{key}/artifacts"
	at := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	const firstByte = " stream_fetches=3 first_byte_ms=80\n"
	reports := judged(t, accessText(at, "GET", streamed, 200, 1200)+firstByte+accessText(at, "GET", whole, 200, 1200)+firstByte+
		accessText(at, "GET", paged, 200, 1200), nil, nil)
	for _, want := range []struct {
		route       string
		ms          int64
		failedRules int
	}{
		{streamed, 80, 0},
		{whole, 1200, 2},
		{paged, 1200, 2},
	} {
		r := reports["GET "+want.route]
		if r.Completed != 1 || r.P50Ms != want.ms || r.P95Ms != want.ms || r.P99Ms != want.ms || len(r.Failures) != want.failedRules {
			t.Errorf("GET %s report = %+v, want one read at %d ms and %d failed rules", want.route, r, want.ms, want.failedRules)
		}
	}
}

func judgedLines(t *testing.T, log string) []accessLine {
	t.Helper()
	lines, err := readAccessLog(strings.NewReader(log), time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

func TestTheAccessLogJudgeFailsAnUnderDrivenRoute(t *testing.T) {
	t.Parallel()
	mix, err := parseRouteMix("test", strings.Join([]string{
		"16.65 pod agent GET /api/v2/me",
		"16.65 cli token GET /api/v2/me",
		"1 cli token GET /api/v2/issues/LS-1/comments?offset=0",
		"1 cli token GET /api/v2/issues/LS-1/comments?offset=9950",
	}, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	summary := filepath.Join(t.TempDir(), "summary.json")
	if err := os.WriteFile(summary, []byte(`{"requests":{"routes":{
		"pod GET /api/v2/me":{"count":600},
		"cli GET /api/v2/me":{"count":400},
		"cli GET /api/v2/issues/LS-1/comments?offset=0":{"count":50},
		"cli GET /api/v2/issues/LS-1/comments?offset=9950":{"count":50}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	offered, _, err := summaryOffered(summary)
	if err != nil {
		t.Fatal(err)
	}
	fast := func(int) int64 { return 2 }
	log := accessLogOf("/api/v2/me", 949, fast, ok) + accessLogOf("/api/v2/issues/{key}/comments", 95, fast, ok)
	rows := judged(t, log, &mix, offered)
	whoami, comments := rows["GET /api/v2/me"], rows["GET /api/v2/issues/{key}/comments"]
	if whoami.Offered != 1000 || whoami.Completed != 949 {
		t.Fatalf("whoami read offered %d, completed %d; want the two lines' 1000 and the log's 949", whoami.Offered, whoami.Completed)
	}
	if len(whoami.Failures) != 1 || !strings.Contains(whoami.Failures[0], "served 949 of 1000 offered, under 95%") {
		t.Fatalf("a route that served 949 of 1000 judged %q, want it under-driven", whoami.Failures)
	}
	if comments.Offered != 100 || comments.Completed != 95 || len(comments.Failures) != 0 {
		t.Fatalf("a route that served 95 of 100 judged %+v, want a pass at the bound", comments)
	}
	if r := judged(t, log, &mix, nil)["GET /api/v2/me"]; r.Offered != -1 || len(r.Failures) != 0 {
		t.Fatalf("with no summary.json whoami judged %+v, want no offer and a pass", r)
	}
}

func TestAccessLogCommandRequiresCompleteJudgmentInputs(t *testing.T) {
	if os.Getenv("LOADTEST_ACCESSLOG_COMMAND_TEST") == "1" {
		for i, arg := range os.Args {
			if arg == "--" {
				if err := runAccessLog(os.Args[i+1:]); err != nil {
					fmt.Fprintln(os.Stderr, err)
					os.Exit(1)
				}
				os.Exit(0)
			}
		}
		os.Exit(2)
	}
	t.Parallel()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fast := func(int) int64 { return 2 }
	const mix = "1 cli agent GET /api/v2/me\n"
	notFound := func(int) int { return 404 }
	const offers = `{"requests":{"routes":{"cli GET /api/v2/me":{"count":1000}}}}`
	for _, c := range []struct {
		name, log, mix, summary string
		args                    []string
		want                    string
		fail, verdict           bool
	}{
		{name: "summary without route mapping", log: accessLogOf("/api/v2/me", 1, fast, ok), summary: offers, fail: true},
		{name: "empty log", fail: true},
		{name: "window excludes every route", log: accessLogOf("/api/v2/me", 1, fast, ok),
			args: []string{"-from", "2026-12-04T00:00:00Z"}, fail: true},
		{name: "empty mix", log: accessLogOf("/api/v2/me", 1, fast, ok), mix: "# no routes\n", fail: true},
		{name: "missing summary route", log: accessLogOf("/api/v2/me", 1, fast, ok), mix: mix, summary: `{"requests":{"routes":{}}}`, fail: true},
		{name: "missing count", log: accessLogOf("/api/v2/me", 1, fast, ok), mix: mix,
			summary: `{"requests":{"routes":{"cli GET /api/v2/me":{}}}}`, fail: true},
		{name: "explicit zero", log: accessLogOf("/api/v2/me", 1, fast, ok), mix: mix,
			summary: `{"requests":{"routes":{"cli GET /api/v2/me":{"count":0}}}}`, want: "| 0 | 1 |"},
		{name: "under driven route", log: accessLogOf("/api/v2/me", 1, fast, ok), mix: mix, summary: offers,
			fail: true, verdict: true, want: "served 1 of 1000 offered"},
		{name: "fully specified comparison", log: accessLogOf("/api/v2/me", 1000, fast, ok), mix: mix, summary: offers,
			want: "| 1000 | 1000 |"},
		{name: "latency only", log: accessLogOf("/api/v2/me", 1, fast, ok), want: "| - | 1 |"},
		{name: "routes the mix does not name", log: accessLogOf("/api/v2/me", 1000, fast, ok) + accessLogOf("/api/v1/whoami", 2, fast, ok) + accessLogOf("unmatched", 3, fast, notFound), mix: mix, summary: offers,
			want: "Not read, as no line of the mix names the route: `GET /api/v1/whoami` 2, `GET unmatched` 3\n\nPASS: every one of 1 routes meets the read limits"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			logPath := filepath.Join(dir, "dispatch.log")
			if err := os.WriteFile(logPath, []byte(c.log), 0o600); err != nil {
				t.Fatal(err)
			}
			args := []string{"-test.run=^TestAccessLogCommandRequiresCompleteJudgmentInputs$", "--", "-log", logPath, "-judge"}
			for _, input := range []struct{ flag, name, text string }{
				{"-mix", "mix.txt", c.mix}, {"-summary", "summary.json", c.summary},
			} {
				if input.text != "" {
					path := filepath.Join(dir, input.name)
					if err := os.WriteFile(path, []byte(input.text), 0o600); err != nil {
						t.Fatal(err)
					}
					args = append(args, input.flag, path)
				}
			}
			cmd := exec.Command(executable, append(args, c.args...)...)
			cmd.Env = append(os.Environ(), "LOADTEST_ACCESSLOG_COMMAND_TEST=1")
			output, err := cmd.CombinedOutput()
			text := string(output)
			if (err != nil) != c.fail {
				t.Fatalf("exit error %v, want failure %t; output:\n%s", err, c.fail, text)
			}
			if c.fail && !c.verdict && (strings.Contains(text, "routes fail the read limits") || strings.Contains(text, "PASS:")) {
				t.Errorf("invalid judgment inputs produced a route verdict:\n%s", text)
			}
			if c.verdict && !strings.Contains(text, "routes fail the read limits") {
				t.Errorf("route failure was not distinct from malformed input:\n%s", text)
			}
			if c.want != "" && !strings.Contains(text, c.want) {
				t.Errorf("output lacks %q:\n%s", c.want, text)
			}
		})
	}
}

func TestAccessLogReportKeepsUnmappedAndMissingOffersUnknown(t *testing.T) {
	t.Parallel()
	lines := judgedLines(t, accessLogOf("/api/v2/me", 1, func(int) int64 { return 2 }, ok))
	mix := mustMix(t, "1 cli agent GET /api/v2/me\n1 pod agent GET /api/v2/me\n")
	for _, c := range []struct {
		name string
		mix  *routeMix
	}{
		{"without a mapping", nil},
		{"missing one mapped count", &mix},
	} {
		t.Run(c.name, func(t *testing.T) {
			rows := accessReport(lines, c.mix, map[string]int{"cli GET /api/v2/me": 1000})
			if len(rows) != 1 || rows[0].Offered != -1 {
				t.Errorf("report rows %+v, want the offered count unknown", rows)
			}
		})
	}
}
