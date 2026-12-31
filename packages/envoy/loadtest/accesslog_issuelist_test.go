package main

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func fixtureText(t *testing.T, name string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "accesslog", name))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		if strings.Contains(line, `msg="`+accesslog.Message+`"`) {
			out = append(out, line)
		}
	}
	return out
}

func capturedFixture(t *testing.T, name, writtenBy string) []accessLine {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "accesslog", name))
	if errors.Is(err, fs.ErrNotExist) {
		t.Skipf("testdata/accesslog/%s is not committed yet: %s. This row runs once the file is committed.", name, writtenBy)
	}
	if err != nil {
		t.Fatal(err)
	}
	return judgedLines(t, string(b))
}

func fieldPattern(key string) *regexp.Regexp {
	return regexp.MustCompile(`(?:^| )` + regexp.QuoteMeta(key) + `=(?:"(?:[^"\\]|\\.)*"|[^ ]*)`)
}

func withFields(line string, set map[string]string, drop ...string) string {
	for _, key := range drop {
		line = fieldPattern(key).ReplaceAllLiteralString(line, "")
	}
	for _, key := range slices.Sorted(maps.Keys(set)) {
		field := key + "=" + set[key]
		re := fieldPattern(key)
		if !re.MatchString(line) {
			line += " " + field
			continue
		}
		line = re.ReplaceAllStringFunc(line, func(m string) string {
			if strings.HasPrefix(m, " ") {
				return " " + field
			}
			return field
		})
	}
	return line
}

func linesOf(t *testing.T, text ...string) []accessLine {
	t.Helper()
	return judgedLines(t, strings.Join(text, "\n"))
}

func issueListMix(t *testing.T) *routeMix {
	t.Helper()
	mix, err := loadRouteMix(issueListMixName)
	if err != nil {
		t.Fatal(err)
	}
	return &mix
}

func formAgent(form string) string { return issueListUserAgent + form }

func listReportOf(t *testing.T, lines []accessLine, mix *routeMix, offered map[string]int) issueListReport {
	t.Helper()
	rep, err := issueListReportOf(lines, mix, offered)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func rowNamed(t *testing.T, rows []issueListRow, name string) issueListRow {
	t.Helper()
	for _, r := range rows {
		if r.Route == name {
			return r
		}
	}
	t.Fatalf("the report has no row %s", name)
	return issueListRow{}
}

func lineTime(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z07:00") }

// TestTheAccessLogJudgeGroupsByFormAndSizeClass holds the issue list's report to the rows it puts
// each line in: production's lines by what they log, advances_form=one alone in the list of one
// priority (the four forms of ?advances= the head's line names), and production's answers in their
// size classes by bytes, each line whatever its advances_form, since production's shares were read
// over every line of the route; and the stack's lines by the form their User-Agent names, at the
// base, which logs no advances_form and no query_keys, and at the head alike, the priority page's
// forms in the list of one priority and in no size class, and a form of one priority of another id
// in both. The rows over the lines the Job's load runs write are skipped while those files are not
// committed.
func TestTheAccessLogJudgeGroupsByFormAndSizeClass(t *testing.T) {
	mix := issueListMix(t)
	t.Run("production's advances forms", func(t *testing.T) {
		lines := readFixture(t, "issue-list-advances-forms.txt")
		forms := map[string]int{}
		for _, l := range lines {
			forms[l.AdvancesForm]++
		}
		if !maps.Equal(forms, map[string]int{"one": 1, "keyword": 2, "several": 1}) {
			t.Fatalf("issue-list-advances-forms.txt holds the forms %v, want one id, any, none and two ids", forms)
		}
		for _, m := range []*routeMix{nil, mix} {
			rep := listReportOf(t, lines, m, nil)
			if r := rowNamed(t, rep.Routes, issueListOnePriority); r.Completed != 1 || r.ElapsedMs.P99 != 15 {
				t.Fatalf("the list of one priority holds %d lines (p99 %d ms), want the advances_form=one line of 15 ms alone", r.Completed, r.ElapsedMs.P99)
			}
			if r := rowNamed(t, rep.Routes, issueListV1Route); r.Completed != 4 || rep.Requests != 4 {
				t.Fatalf("GET /api/v1/issues holds %d lines and its size classes %d, want all four in both", r.Completed, rep.Requests)
			}
		}
	})
	t.Run("production's sizes", func(t *testing.T) {
		rep := listReportOf(t, readFixture(t, "issue-list-production.txt"), nil, nil)
		if want := []int{2, 1, 1, 1, 1}; rep.Requests != 6 || !slices.Equal(rep.ClassLines, want) {
			t.Fatalf("production's lines read %d requests in the classes %v, want 6 in %v", rep.Requests, rep.ClassLines, want)
		}
		for name, elapsed := range map[string]int64{"below 2 KB": 19, "2 KB to 100 KB": 450, "100 KB to 1 MB": 209, "1 MB to 5 MB": 1840, "5 MB or more": 1166} {
			if r := rowNamed(t, rep.Classes, name); r.ElapsedMs.P50 != elapsed || r.Offered != -1 {
				t.Errorf("the class %s read p50 %d ms offered %d, want %d ms and no offer known", name, r.ElapsedMs.P50, r.Offered, elapsed)
			}
		}
		if r := rowNamed(t, rep.Routes, issueListV2Route); r.Completed != 1 || r.DBMs.P50 != 140 {
			t.Fatalf("GET /api/v2/issues read %+v, want its one line", r)
		}
		if r := rowNamed(t, rep.Routes, issueListOnePriority); r.Completed != 0 {
			t.Fatalf("the list of one priority holds %d of production's lines, want none", r.Completed)
		}
	})
	t.Run("the stack's lines by their form's agent", func(t *testing.T) {
		production := fixtureText(t, "issue-list-production.txt")
		curl, v2 := production[3], production[6]
		one := fixtureText(t, "issue-list-advances-forms.txt")[0]
		lines := linesOf(t,
			withFields(curl, map[string]string{"user_agent": formAgent("v1-advances")}),
			withFields(one, map[string]string{"user_agent": formAgent("v1-advances")}),
			withFields(curl, map[string]string{"user_agent": formAgent("v1-open-priority"), "bytes": "200000"}),
			withFields(curl, map[string]string{"user_agent": formAgent("v1-big-project"), "bytes": "9500000"}),
			withFields(v2, map[string]string{"user_agent": formAgent("v2-ancestor"), "status": "400"}),
			withFields(v2, map[string]string{"user_agent": formAgent("v2-project-keys"), "route": "/api/v2/projects/{key}/issues", "path": "/api/v2/projects/P01/issues"}),
			withFields(v2, map[string]string{"query_keys": "changed_after,limit"}),
		)
		rep := listReportOf(t, lines, mix, nil)
		for name, want := range map[string]int{"v1-advances": 2, "v1-open-priority": 1, "v1-big-project": 1, "v2-ancestor": 1, "v2-project-keys": 1, "v2-keys": 0} {
			if r := rowNamed(t, rep.Forms, name); r.Completed != want {
				t.Errorf("the form %s holds %d lines, want %d", name, r.Completed, want)
			}
		}
		for name, want := range map[string]int{issueListV1Route: 4, issueListOnePriority: 3, issueListV2Route: 2, issueListProjectRoute: 1, "ancestor=": 1, "changed_after=": 1, "key=": 1} {
			if r := rowNamed(t, rep.Routes, name); r.Completed != want {
				t.Errorf("the row %s holds %d lines, want %d", name, r.Completed, want)
			}
		}
		if want := []int{0, 0, 1, 0, 1}; rep.Requests != 2 || !slices.Equal(rep.ClassLines, want) {
			t.Errorf("the stack's lines read %d requests in the classes %v, want 2 in %v: the priority page's two in none", rep.Requests, rep.ClassLines, want)
		}
	})
	t.Run("the base run's captured advances lines", func(t *testing.T) {
		lines := capturedFixture(t, "issue-list-base-advances.txt",
			"job/issue-list-run.sh load at the base (ISSUE_LIST_SIDE=base) writes it to its bucket from its step's dispatch.log: the priority page's lines, hosts and addresses made placeholders")
		holdsLinesOfItsForms(t, lines, mix)
		for _, l := range lines {
			if l.AdvancesForm != "" || l.QueryKeys != "" {
				t.Errorf("a base line logs advances_form %q and query_keys %q, which the base does not write", l.AdvancesForm, l.QueryKeys)
			}
		}
	})
	t.Run("the head run's captured stack lines", func(t *testing.T) {
		lines := capturedFixture(t, "issue-list-stack.txt",
			"job/issue-list-run.sh load at the head (ISSUE_LIST_SIDE=head) writes it to its bucket from its step's dispatch.log: the forms' lines with first_byte_ms, stream_end, status=499 or query_keys, hosts and addresses made placeholders")
		holdsLinesOfItsForms(t, lines, mix)
		for _, l := range lines {
			if l.FirstByte && (!l.Streamed || !l.Held) {
				t.Errorf("a head line with first_byte_ms reads no stream_fetches or no hold: %+v", l)
			}
		}
	})
}

func holdsLinesOfItsForms(t *testing.T, lines []accessLine, mix *routeMix) {
	t.Helper()
	if len(lines) == 0 {
		t.Fatal("the fixture holds no request line")
	}
	templates := map[string]string{}
	for _, rt := range mix.Routes {
		templates[rt.Caller] = rt.Template
	}
	perForm, onePriority, classes := map[string]int{}, 0, 0
	for _, l := range lines {
		form, ok := issueListFormOf(l.UserAgent)
		template, inMix := templates[form]
		if !ok || !inMix {
			t.Fatalf("a line's User-Agent %q names no form of %s", l.UserAgent, mix.Source)
		}
		perForm[form]++
		f := templateForm(template)
		if f.onePriority {
			onePriority++
		}
		if f.route == issueListV1Route && !f.priorityPage {
			classes++
		}
	}
	rep := listReportOf(t, lines, mix, nil)
	for form, n := range perForm {
		if r := rowNamed(t, rep.Forms, form); r.Completed != n {
			t.Errorf("the form %s holds %d lines, want %d", form, r.Completed, n)
		}
	}
	if r := rowNamed(t, rep.Routes, issueListOnePriority); r.Completed != onePriority || rep.Requests != classes {
		t.Errorf("the list of one priority holds %d lines and the size classes %d, want %d and %d", r.Completed, rep.Requests, onePriority, classes)
	}
}

// TestTheAccessLogJudgeJudgesAStreamedFormToItsFirstByte holds the time each line is judged to: a
// line that carries first_byte_ms to it, which the stream writes only where a fetch after its first
// flush returned a row (B+1 rows or more), and every other line to elapsed_ms: an empty
// result, B-1 rows, exactly B rows (whose second fetch returns none), a route_status=unknown
// listing of several blocks of which none matches or only the last row does, and a form that does
// not stream. The rows are the new-shapes fixture's streamed line, its fields set to each shape.
// The route's verdict reads the judged time: a stream whose last byte took 5 s passes on its first.
func TestTheAccessLogJudgeJudgesAStreamedFormToItsFirstByte(t *testing.T) {
	mix := issueListMix(t)
	streamed := withFields(fixtureText(t, "issue-list-new-shapes.txt")[0], map[string]string{"user_agent": formAgent("v1-big-project")})
	noFirstByte := func(fetches, bytes string, set map[string]string) string {
		fields := map[string]string{"stream_fetches": fetches, "bytes": bytes}
		maps.Copy(fields, set)
		return withFields(streamed, fields, "first_byte_ms")
	}
	unknown := map[string]string{"query_keys": "project,route_status"}
	cases := []struct {
		name        string
		line        string
		judged      int64
		toFirstByte int
	}{
		{"a line with first_byte_ms", streamed, 34, 1},
		{"an empty result", noFirstByte("1", "3", nil), 813, 0},
		{"B-1 rows", noFirstByte("1", "623750", nil), 813, 0},
		{"exactly B rows, whose second fetch returns none", noFirstByte("2", "625000", nil), 813, 0},
		{"B+1 rows", withFields(streamed, map[string]string{"stream_fetches": "2", "bytes": "626250"}), 34, 1},
		{"route_status=unknown, several blocks of which none matches", noFirstByte("3", "3", unknown), 813, 0},
		{"route_status=unknown, several blocks of which only the last row matches", noFirstByte("3", "1250", unknown), 813, 0},
		{"a form that does not stream", withFields(streamed, nil, "stream_hold_start_ms", "stream_hold_ms", "stream_fetches", "first_byte_ms"), 813, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rep := listReportOf(t, linesOf(t, c.line), mix, nil)
			form := rowNamed(t, rep.Forms, "v1-big-project")
			if toFirstByte := form.FirstByteMs.N; form.P50Ms != c.judged || toFirstByte != c.toFirstByte || form.Completed-toFirstByte != 1-c.toFirstByte {
				t.Fatalf("the form judged %d ms, %d to its first byte and %d to its last; want %d ms, %d to its first byte", form.P50Ms, toFirstByte, form.Completed-toFirstByte, c.judged, c.toFirstByte)
			}
			if form.ElapsedMs.P50 != 813 {
				t.Fatalf("the form's elapsed_ms read %+v, want 813 ms", form.ElapsedMs)
			}
			if route := rowNamed(t, rep.Routes, issueListV1Route); route.P50Ms != c.judged {
				t.Fatalf("GET /api/v1/issues judged %d ms, want %d", route.P50Ms, c.judged)
			}
		})
	}
	t.Run("the verdict reads the judged time", func(t *testing.T) {
		slow := map[string]string{"elapsed_ms": "5000", "stream_fetches": "16"}
		for _, c := range []struct {
			line string
			fail string
		}{
			{withFields(streamed, slow), ""},
			{withFields(streamed, slow, "first_byte_ms"), "p95 5000 ms is over 300 ms"},
		} {
			rep := listReportOf(t, linesOf(t, slices.Repeat([]string{c.line}, 100)...), mix, nil)
			rep.judgeRows(true)
			route := rowNamed(t, rep.Routes, issueListV1Route)
			if failures := strings.Join(route.Failures, "; "); (c.fail == "") != (failures == "") || !strings.Contains(failures, c.fail) {
				t.Fatalf("100 streams of 5 s judged %q, want %q (first byte %t)", failures, c.fail, c.fail == "")
			}
			if route.ElapsedMs.P95 != 5000 {
				t.Fatalf("the route's elapsed_ms p95 read %d, want 5000 beside its judged time", route.ElapsedMs.P95)
			}
		}
	})
}

// TestTheAccessLogJudgeFailsASizeClassOverItsLimit holds each size class of GET /api/v1/issues to
// the read limits as its route is held: a run of 1,000 lines of the route in production's shares
// of the classes, whose 19 answers of 5 MB or more are streams that write their first issue at
// 400 ms, fails that class on its p95 and names it in the class's row, while the route's line, 98%
// small answers, is within the limits; its control, the same run with those first bytes at 250 ms,
// passes, though each of those streams took 5 s to its last byte, since a class of streamed
// answers is judged to its first byte. The run measures every other row of the report: the lines
// below 2 KB name one priority (advances_form=one), and a line of each /api/v2 route carries every
// filter.
func TestTheAccessLogJudgeFailsASizeClassOverItsLimit(t *testing.T) {
	production := fixtureText(t, "issue-list-production.txt")
	shapes := fixtureText(t, "issue-list-new-shapes.txt")
	onePriority := fixtureText(t, "issue-list-advances-forms.txt")[0]
	quick := map[string]string{"elapsed_ms": "40"}
	run := func(firstByte string) []accessLine {
		byClass := []string{
			withFields(onePriority, quick),
			withFields(production[1], quick),
			withFields(production[2], quick),
			withFields(production[3], quick),
			withFields(shapes[0], map[string]string{"bytes": "6729489", "elapsed_ms": "5000", "stream_fetches": "16", "first_byte_ms": firstByte}),
		}
		var text []string
		for k, n := range []int{296, 451, 222, 12, 19} {
			text = append(text, slices.Repeat([]string{byClass[k]}, n)...)
		}
		v2 := shapes[5]
		text = append(text, v2, withFields(v2, map[string]string{"route": "/api/v2/projects/{key}/issues", "path": "/api/v2/projects/P01/issues"}))
		return linesOf(t, text...)
	}
	for _, c := range []struct {
		name, firstByte, fail string
	}{
		{"a class over its p95", "400", "p95 400 ms is over 300 ms"},
		{"the same class within the limits", "250", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			rep := listReportOf(t, run(c.firstByte), nil, nil)
			var out strings.Builder
			err := issueListVerdict(&out, &rep, true, true, false)
			text := out.String()
			if route := rowNamed(t, rep.Routes, issueListV1Route); len(route.Failures) != 0 || route.P95Ms != 40 {
				t.Fatalf("GET /api/v1/issues judged p95 %d ms and %q, want 40 ms and a pass", route.P95Ms, route.Failures)
			}
			for _, class := range rep.Classes {
				want := ""
				if class.Route == "5 MB or more" {
					want = c.fail
					if class.FirstByteMs.N != 19 || class.ElapsedMs.P95 != 5000 {
						t.Fatalf("the class of 5 MB or more read %d lines to their first byte and elapsed_ms p95 %d, want 19 and 5000", class.FirstByteMs.N, class.ElapsedMs.P95)
					}
				}
				if failures := strings.Join(class.Failures, "; "); failures != want {
					t.Fatalf("the class %s judged %q, want %q", class.Route, failures, want)
				}
			}
			if c.fail == "" {
				if err != nil || !strings.Contains(text, "\nPASS: every one of 12 rows of the issue list meets the read limits") {
					t.Fatalf("a run whose every class is within the limits judged %v:\n%s", err, text)
				}
				return
			}
			if err == nil || err.Error() != "1 of 12 rows of the issue list fail the read limits" {
				t.Fatalf("a run whose class of 5 MB or more is over its p95 judged %v, want 1 of 12 rows failed", err)
			}
			row := slices.IndexFunc(strings.Split(text, "\n"), func(line string) bool {
				return strings.HasPrefix(line, "| `5 MB or more` |") && strings.HasSuffix(line, "| FAIL: "+c.fail+" |")
			})
			if row < 0 {
				t.Fatalf("the report names no failure of the class of 5 MB or more:\n%s", text)
			}
		})
	}
}

// TestTheAccessLogJudgeCountsAnAbortedStreamAsAFault holds a line with aborted=true, which every
// early end of a stream writes whatever status it had sent (stream_end of each cause, the
// new-shapes fixture's lines), to one 5xx, so two in 1,000 fail the route and one passes; a
// client's close to a 499 and no 5xx, which at the head fails a form whose answers streamed and at
// the base is counted alone; and production's aborted download to a 5xx too.
func TestTheAccessLogJudgeCountsAnAbortedStreamAsAFault(t *testing.T) {
	shapes := fixtureText(t, "issue-list-new-shapes.txt")
	whole, database, write, timeout, closed := shapes[0], shapes[1], shapes[2], shapes[3], shapes[4]
	rep := listReportOf(t, linesOf(t, whole, database, write, timeout, closed), nil, nil)
	if r := rowNamed(t, rep.Routes, issueListV1Route); r.Completed != 5 || r.Faults != 3 || r.Left != 1 || r.Refused != 0 {
		t.Fatalf("a whole stream, three early ends and a client's close read %d 5xx, %d 499 and %d 4xx of %d; want 3, 1 and 0 of 5", r.Faults, r.Left, r.Refused, r.Completed)
	}
	download := accessReport(readFixture(t, "production.txt"), nil, nil)
	if i := slices.IndexFunc(download, func(r routeReport) bool {
		return r.Route == "GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}"
	}); i < 0 || download[i].Faults != 1 {
		t.Fatalf("production's aborted download, a 200 with aborted=true, is no 5xx: %+v", download)
	}
	for _, c := range []struct {
		aborted int
		fail    string
	}{{1, ""}, {2, "2 5xx in 1000 is over 1 in 1000"}} {
		lines := append(slices.Repeat([]string{whole}, 1000-c.aborted), slices.Repeat([]string{database}, c.aborted)...)
		rep := listReportOf(t, linesOf(t, lines...), nil, nil)
		rep.judgeRows(false)
		route := rowNamed(t, rep.Routes, issueListV1Route)
		if failures := strings.Join(route.Failures, "; "); failures != c.fail {
			t.Fatalf("%d early ends in 1,000 judged %q, want %q", c.aborted, failures, c.fail)
		}
	}
	mix := issueListMix(t)
	tagged := func(line string) string {
		return withFields(line, map[string]string{"user_agent": formAgent("v1-big-project")})
	}
	for _, c := range []struct {
		head bool
		fail string
	}{{false, ""}, {true, "1 answers of a streamed form were 499 at the head"}} {
		rep := listReportOf(t, linesOf(t, tagged(whole), tagged(closed)), mix, nil)
		rep.judgeRows(c.head)
		form := rowNamed(t, rep.Forms, "v1-big-project")
		if failures := strings.Join(form.Failures, "; "); (c.fail == "") != (failures == "") || !strings.Contains(failures, c.fail) || form.Faults != 0 {
			t.Fatalf("a streamed form with one client's close (head %t) judged %q with %d 5xx, want %q and none", c.head, failures, form.Faults, c.fail)
		}
	}
}

// TestTheAccessLogJudgeFailsAnUnmeasuredForm: a log of one line for every form of the issue list's
// mix measures every row, and one that lacks a form's lines fails that form as unmeasured, a
// filter whose every form is gone, a size class no answer fell in and a route no line read; a
// production log, whose build logs no query_keys, fails each filter as unmeasured, never a pass.
func TestTheAccessLogJudgeFailsAnUnmeasuredForm(t *testing.T) {
	mix := issueListMix(t)
	production := fixtureText(t, "issue-list-production.txt")
	byClass, v2 := production[:5], production[6]
	byForm := map[string]string{}
	var order []string
	k := 0
	for _, rt := range mix.Routes {
		if rt.form == nil {
			continue
		}
		line := v2
		switch templateForm(rt.Template).route {
		case issueListV1Route:
			line = byClass[k%len(byClass)]
			k++
		case issueListProjectRoute:
			line = withFields(v2, map[string]string{"route": "/api/v2/projects/{key}/issues", "path": "/api/v2/projects/P01/issues"})
		}
		byForm[rt.Caller] = withFields(line, map[string]string{"user_agent": formAgent(rt.Caller)})
		order = append(order, rt.Caller)
	}
	judgedWithout := func(drop func(form string, l accessLine) bool) issueListReport {
		var kept []accessLine
		for _, form := range order {
			if l := linesOf(t, byForm[form])[0]; !drop(form, l) {
				kept = append(kept, l)
			}
		}
		rep := listReportOf(t, kept, mix, nil)
		rep.judgeRows(true)
		return rep
	}
	unmeasuredRows := func(rep issueListReport) []string {
		var out []string
		for _, rows := range [][]issueListRow{rep.Routes, rep.Classes, rep.Forms} {
			for _, r := range rows {
				if slices.Contains(r.Failures, unmeasured) {
					out = append(out, r.Route)
				}
			}
		}
		return out
	}
	if got := unmeasuredRows(judgedWithout(func(string, accessLine) bool { return false })); len(got) != 0 {
		t.Fatalf("a log with every form's line left %v unmeasured", got)
	}
	for _, c := range []struct {
		name string
		drop func(form string, l accessLine) bool
		want []string
	}{
		{"a form with no line", func(form string, _ accessLine) bool { return form == "v2-ancestor" }, []string{"v2-ancestor"}},
		{"a filter whose every form has no line", func(form string, _ accessLine) bool { return strings.HasSuffix(form, "-ancestor") },
			[]string{"ancestor=", "v2-ancestor", "v2-project-ancestor"}},
		{"a size class no answer fell in", func(_ string, l accessLine) bool { return l.Bytes >= 5_000_000 }, nil},
		{"a route no line read", func(_ string, l accessLine) bool { return l.routeKey() == issueListProjectRoute }, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			rep := judgedWithout(c.drop)
			got := unmeasuredRows(rep)
			want := c.want
			if want == nil {
				for _, form := range order {
					if l := linesOf(t, byForm[form])[0]; c.drop(form, l) {
						want = append(want, form)
					}
				}
				if c.name == "a size class no answer fell in" {
					want = append(want, "5 MB or more")
				} else {
					want = append(want, issueListProjectRoute)
				}
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("unmeasured %v, want %v", got, want)
			}
		})
	}
	t.Run("production's lines carry no filter", func(t *testing.T) {
		rep := listReportOf(t, readFixture(t, "issue-list-production.txt"), nil, nil)
		rep.judgeRows(false)
		for _, filter := range issueListFilters {
			if r := rowNamed(t, rep.Routes, filterRow(filter)); !slices.Equal(r.Failures, []string{unmeasured}) {
				t.Errorf("the filter %s over production's lines judged %q, want it unmeasured", filter, r.Failures)
			}
		}
		if len(rep.Forms) != 0 {
			t.Errorf("a report with no mix has form rows %v", rep.Forms)
		}
	})
}

func heldLine(t *testing.T, start time.Time, holdStart, hold, elapsed int64) string {
	t.Helper()
	return withFields(fixtureText(t, "issue-list-new-shapes.txt")[0], map[string]string{
		"time":                 lineTime(start.Add(time.Duration(elapsed) * time.Millisecond)),
		"elapsed_ms":           strconv.FormatInt(elapsed, 10),
		"stream_hold_start_ms": strconv.FormatInt(holdStart, 10),
		"stream_hold_ms":       strconv.FormatInt(hold, 10),
	})
}

// TestTheAccessLogJudgeCountsTheMostStreamsHeldAtOnce holds the most holds open at one time to
// each line's own hold interval: the request's start (the line's time less elapsed_ms) plus
// stream_hold_start_ms, for stream_hold_ms. Two holds that overlap are two; two one after the
// other are one, though the first answer's trailer ends after the second hold begins, so the
// lines' own spans overlap; a hold that begins as the other ends is one beside it; a line with no
// hold holds none.
func TestTheAccessLogJudgeCountsTheMostStreamsHeldAtOnce(t *testing.T) {
	at := time.Date(2026, 12, 3, 14, 16, 20, 0, time.UTC)
	ms := func(n int64) time.Time { return at.Add(time.Duration(n) * time.Millisecond) }
	unheld := withFields(fixtureText(t, "issue-list-new-shapes.txt")[5], map[string]string{"time": lineTime(ms(150))})
	for _, c := range []struct {
		name    string
		lines   []string
		most    int
		longest int64
	}{
		{"two holds that overlap", []string{heldLine(t, at, 3, 900, 1000), heldLine(t, ms(500), 3, 900, 1000)}, 2, 900},
		{"one hold after the other, the first answer's trailer ending after the second hold begins",
			[]string{heldLine(t, at, 3, 100, 500), heldLine(t, ms(200), 3, 120, 200)}, 1, 120},
		{"a hold that begins as the other ends", []string{heldLine(t, at, 3, 100, 500), heldLine(t, ms(100), 3, 50, 200)}, 1, 100},
		{"three at once beside a line that holds none",
			[]string{heldLine(t, at, 3, 400, 450), heldLine(t, ms(100), 3, 400, 450), heldLine(t, ms(200), 3, 400, 450), unheld}, 3, 400},
	} {
		t.Run(c.name, func(t *testing.T) {
			rep := listReportOf(t, linesOf(t, c.lines...), nil, nil)
			held := len(c.lines)
			if slices.Contains(c.lines, unheld) {
				held--
			}
			if rep.Holds.Most != c.most || rep.Holds.LongestMs != c.longest || rep.Holds.Lines != held {
				t.Fatalf("the holds read %+v, want the most %d, the longest %d ms over %d lines", rep.Holds, c.most, c.longest, held)
			}
		})
	}
}

func postgresSamples(cores func(i int) float64) []sample {
	at := time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC)
	ticks := 0.0
	var ss []sample
	for i := range 37 {
		if i > 0 {
			ticks += cores(i-1) * 5 * clkTck
		}
		ss = append(ss, sample{At: at.Add(time.Duration(i) * 5 * time.Second), InWindow: true, CPUTicks: map[string]float64{postgresProcess: ticks}})
	}
	return ss
}

// TestTheAccessLogJudgeReportsTheStreamsCostBesideItsBudgets holds the report's lines of the
// streams' cost: the most streams held at one time beside the shared pool's 42 connections, which
// are the server's own (store's production Shared pool), and the stack's Postgres cores from a
// step's samples.json, their mean and their highest 1-minute mean. One 5-second sample's spike
// moves the highest minute less than a sustained minute does, though its 5-second peak, the one
// summary.json keeps, is far above the sustained minute's.
func TestTheAccessLogJudgeReportsTheStreamsCostBesideItsBudgets(t *testing.T) {
	production, err := store.ScaledPoolSizes(store.ConnectionsPerTestProcess)
	if err != nil {
		t.Fatal(err)
	}
	if production.Shared != dispatchSharedPool || store.IndexBuildConnections != dispatchIndexBuildConnections {
		t.Fatalf("the server's shared pool holds %d connections beside the index builds' %d, and the report's budget %d beside %d", production.Shared, store.IndexBuildConnections, dispatchSharedPool, dispatchIndexBuildConnections)
	}
	dir := t.TempDir()
	spikePath, sustainedPath := filepath.Join(dir, "spike.json"), filepath.Join(dir, "sustained.json")
	writeFixtureJSON(t, spikePath, postgresSamples(func(i int) float64 { return map[bool]float64{true: 8, false: 1}[i == 18] }))
	writeFixtureJSON(t, sustainedPath, postgresSamples(func(i int) float64 { return map[bool]float64{true: 2, false: 1}[i >= 12 && i < 24] }))
	readSamplesOf := func(path string) []sample {
		t.Helper()
		ss, err := readSamples(path)
		if err != nil {
			t.Fatal(err)
		}
		return ss
	}
	at := time.Date(2026, 12, 3, 14, 16, 20, 0, time.UTC)
	lines := linesOf(t, heldLine(t, at, 3, 900, 1000), heldLine(t, at.Add(500*time.Millisecond), 3, 900, 1000))
	report := func(samplesPath string) (issueListReport, string) {
		t.Helper()
		rep := listReportOf(t, lines, nil, nil)
		var ss []sample
		if samplesPath != "" {
			ss = readSamplesOf(samplesPath)
		}
		rep.coresFrom(ss, samplesPath != "")
		var out strings.Builder
		if err := issueListVerdict(&out, &rep, false, false, false); err != nil {
			t.Fatal(err)
		}
		return rep, out.String()
	}
	spike, spikeText := report(spikePath)
	sustained, sustainedText := report(sustainedPath)
	for _, c := range []struct {
		name          string
		cores         *postgresCores
		mean, highest float64
	}{{"a spike", spike.Cores, 215.0 / 180, 95.0 / 60}, {"a sustained minute", sustained.Cores, 240.0 / 180, 2}} {
		if c.cores == nil || c.cores.Samples != 37 || c.cores.Minutes != 3 ||
			fmt.Sprintf("%.4f %.4f", c.cores.Mean, c.cores.HighestMinute) != fmt.Sprintf("%.4f %.4f", c.mean, c.highest) {
			t.Fatalf("%s read Postgres's cores %+v, want a mean of %.4f and a highest minute of %.4f over 37 samples", c.name, c.cores, c.mean, c.highest)
		}
	}
	if spike.Cores.HighestMinute >= sustained.Cores.HighestMinute {
		t.Fatalf("a spike's highest minute %.2f is not below a sustained minute's %.2f", spike.Cores.HighestMinute, sustained.Cores.HighestMinute)
	}
	if p, q := summarizeResources(readSamplesOf(spikePath), 0, 180).CPUCoresPeak5s[postgresProcess], summarizeResources(readSamplesOf(sustainedPath), 0, 180).CPUCoresPeak5s[postgresProcess]; p != 8 || q != 2 {
		t.Fatalf("the 5-second peaks read %g and %g, want 8 for the spike and 2 for the sustained minute", p, q)
	}
	for text, rows := range map[string][]string{
		spikeText: {"| most streams held at one time | 2 | the shared pool's 42 connections by default: the log names no size |", "| longest `stream_hold_ms` | 900 | - |",
			"| Postgres cores, mean over the window | 1.19 over 37 samples | - |", "| Postgres cores, highest 1-minute mean | 1.58 over 3 whole minutes | - |"},
		sustainedText: {"| Postgres cores, mean over the window | 1.33 over 37 samples | - |", "| Postgres cores, highest 1-minute mean | 2.00 over 3 whole minutes | - |"},
	} {
		for _, row := range rows {
			if !strings.Contains(text, row) {
				t.Errorf("the report holds no row %q:\n%s", row, text)
			}
		}
	}
	if _, text := report(""); !strings.Contains(text, "| Postgres cores, mean over the window | - | - |") || !strings.Contains(text, "Postgres's cores are not known: no samples.json was given.") {
		t.Fatalf("a report with no samples.json does not say its cores are not known:\n%s", text)
	}
}

func shareCounts(k, n int) []int {
	counts := make([]int, len(answerClasses))
	for i, c := range answerClasses {
		counts[i] = int(c.share) * 10
	}
	diff := counts[k] - n
	counts[k] = n
	var others []int
	for i := range 3 {
		if i != k {
			others = append(others, i)
		}
	}
	for j, i := range others {
		counts[i] += diff / len(others)
		if j == 0 {
			counts[i] += diff % len(others)
		}
	}
	return counts
}

// TestTheAccessLogJudgeFailsAMixOutsideProductionsShares holds the share bound to its edges, the
// smaller of 1 point and a fifth of production's share: the 5 MB-and-up class (1.9%) at 1.52% and
// at 2.28% passes and just outside each fails, as 0.1% and 0.9% do; the 1 MB-to-5 MB class (1.2%)
// at 0.96% and 1.44% passes and just outside each fails; and a large class one point off passes
// and just past it fails. A run outside the bound fails on its shares alone, and its report gives
// each share beside production's and no latency; a run within them reports its latency. The
// INFRA-7548 mix at its own rates (each line of GET /api/v1/issues 1,000 times its weight, as
// TestTheIssueListMixNamesEveryFormAtItsRate reads the weights, each answer in its form's class)
// puts every class within its tolerance, the priority page's forms counted in the list of one
// priority and in no class; the same lines with no form's agent, as production's carry none, put
// the priority page's lines in their class, and the shares leave production's.
func TestTheAccessLogJudgeFailsAMixOutsideProductionsShares(t *testing.T) {
	for _, c := range []struct {
		class, n int
		outside  bool
	}{
		{4, 1520, false}, {4, 1519, true}, {4, 2280, false}, {4, 2281, true}, {4, 100, true}, {4, 900, true},
		{3, 960, false}, {3, 959, true}, {3, 1440, false}, {3, 1441, true},
		{0, 28600, false}, {0, 28599, true}, {0, 30600, false}, {0, 30601, true},
		{2, 21200, false}, {2, 21199, true},
	} {
		name := answerClasses[c.class].name
		t.Run(fmt.Sprintf("%s at %.3f%%", name, float64(c.n)/1000), func(t *testing.T) {
			counts := shareCounts(c.class, c.n)
			rep := issueListReport{Requests: 100_000, ClassLines: counts}
			var want []string
			if c.outside {
				want = []string{name}
			}
			if got := rep.sharesOutside(); !slices.Equal(got, want) {
				t.Fatalf("the shares %v of 100,000 put %v outside, want %v", counts, got, want)
			}
		})
	}
	production := fixtureText(t, "issue-list-production.txt")
	logAt := func(counts []int) []accessLine {
		var text []string
		for k, n := range counts {
			text = append(text, slices.Repeat([]string{production[k]}, n)...)
		}
		return linesOf(t, text...)
	}
	for _, c := range []struct {
		name    string
		counts  []int
		outside string
	}{
		{"within production's shares", []int{296, 451, 222, 12, 19}, ""},
		{"the 5 MB-and-up class at 0.9%", []int{296, 461, 222, 12, 9}, "5 MB or more"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rep := listReportOf(t, logAt(c.counts), nil, nil)
			var out strings.Builder
			err := issueListVerdict(&out, &rep, true, true, false)
			text := out.String()
			if !strings.Contains(text, "| 5 MB or more | "+strconv.Itoa(c.counts[4])+" | "+fmt.Sprintf("%.2f%%", float64(c.counts[4])/10)+" | 1.9% | ±0.38 |") {
				t.Fatalf("the report gives no share of the 5 MB-and-up class beside production's:\n%s", text)
			}
			latency := strings.Contains(text, "## The issue list's routes and filters")
			if c.outside == "" {
				if !latency || (err != nil && strings.Contains(err.Error(), "shares")) {
					t.Fatalf("a run within production's shares judged %v with latency %t:\n%s", err, latency, text)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.outside) || latency || strings.Contains(text, "p95") {
				t.Fatalf("a run outside production's shares judged %v and reported latency %t:\n%s", err, latency, text)
			}
		})
	}
	class := map[string]int{}
	for _, f := range issueListForms {
		class[f.name] = f.class
	}
	mix := issueListMix(t)
	for _, c := range []struct {
		name    string
		tagged  bool
		outside bool
	}{
		{"the INFRA-7548 mix at its own rates", true, false},
		{"the same lines with no form's agent, as production's carry none", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var lines []accessLine
			route, onePriority, classes := 0, 0, 0
			for _, rt := range mix.Routes {
				f := templateForm(rt.Template)
				if f.route != issueListV1Route {
					continue
				}
				k, agent, n := class[rt.Caller], formAgent(rt.Caller), int(math.Round(1000*rt.Weight))
				tagged := c.tagged || !f.priorityPage
				if f.priorityPage {
					k = 2
				}
				if !tagged {
					agent = `""`
				}
				line := linesOf(t, withFields(production[k], map[string]string{"user_agent": agent}))[0]
				lines = append(lines, slices.Repeat([]accessLine{line}, n)...)
				route += n
				if f.onePriority && tagged {
					onePriority += n
				}
				if !f.priorityPage || !tagged {
					classes += n
				}
			}
			rep := listReportOf(t, lines, mix, nil)
			outside := rep.sharesOutside()
			if (len(outside) > 0) != c.outside || rep.Requests != classes {
				t.Fatalf("%d lines in the classes %v of %d put %v outside production's shares, want %d in the classes and outside %t", rep.Requests, rep.ClassLines, route, outside, classes, c.outside)
			}
			if v1, one := rowNamed(t, rep.Routes, issueListV1Route), rowNamed(t, rep.Routes, issueListOnePriority); v1.Completed != route || one.Completed != onePriority {
				t.Fatalf("GET /api/v1/issues holds %d lines and the list of one priority %d, want %d and %d", v1.Completed, one.Completed, route, onePriority)
			}
		})
	}
}

// TestTheV2FormsJudgeHoldsEachFormToTheReadLimits: under -v2-forms (keepV2Forms) the issue list's
// report of routes-INFRA-7548-v2-tenfold.txt holds the two /api/v2 routes, the filters and each
// form, and no row of GET /api/v1/issues, of the list of one priority or of a size class, and
// judges each form on the read limits as a route is. Over a fixture of 100 lines of each form at
// 40 ms (production's line of GET /api/v2/issues with the form's User-Agent), a form with 6 lines
// at 400 ms fails on its p95, one with 2 at 1,500 ms on its p99 and one with a 5xx on its 5xx,
// each naming the limit, and the verdict names the failed row; the control, a form at both bounds
// (p95 300 ms and p99 1,000 ms), passes with every other row, and the verdict says PASS. Without
// -v2-forms the report keeps its verdict of the same lines: each form is measured, and none fails.
// A mix with a line of GET /api/v1/issues is refused.
func TestTheV2FormsJudgeHoldsEachFormToTheReadLimits(t *testing.T) {
	mix, err := loadRouteMix(issueListV2TenfoldMixName)
	if err != nil {
		t.Fatal(err)
	}
	v2 := fixtureText(t, "issue-list-production.txt")[6]
	lineOf := func(rt route, ms, status int) accessLine {
		fields := map[string]string{"user_agent": formAgent(rt.Caller), "elapsed_ms": strconv.Itoa(ms), "db_ms": strconv.Itoa(ms / 2), "status": strconv.Itoa(status)}
		if templateForm(rt.Template).route == issueListProjectRoute {
			fields["route"], fields["path"] = "/api/v2/projects/{key}/issues", "/api/v2/projects/P01/issues"
		}
		return linesOf(t, withFields(v2, fields))[0]
	}
	logWith := func(form string, ms []int, faults int) []accessLine {
		var lines []accessLine
		for _, rt := range mix.Routes {
			n := 100
			if rt.Caller == form {
				for _, d := range ms {
					lines = append(lines, lineOf(rt, d, http.StatusOK))
				}
				lines = append(lines, slices.Repeat([]accessLine{lineOf(rt, 40, http.StatusInternalServerError)}, faults)...)
				n -= len(ms) + faults
			}
			lines = append(lines, slices.Repeat([]accessLine{lineOf(rt, 40, http.StatusOK)}, n)...)
			if rt.cycle != nil {
				for _, request := range rt.cycle.routes {
					line := lineOf(rt, 40, http.StatusOK)
					line.UserAgent += "/" + request.value + "/0/1/250"
					lines = append(lines, slices.Repeat([]accessLine{line}, 100)...)
				}
			}
		}
		return lines
	}
	for _, c := range []struct {
		name, form string
		ms         []int
		faults     int
		fail       string
	}{
		{"a p95 over 300 ms", "v2-plain", slices.Repeat([]int{400}, 6), 0, "p95 400 ms is over 300 ms"},
		{"a p99 over 1 s", "v2-project-ancestor", []int{1500, 1500}, 0, "p99 1500 ms is over 1000 ms"},
		{"a 5xx in 100", "v2-open", nil, 1, "1 5xx in 100 is over 1 in 1000"},
		{"the control at both bounds", "v2-changed-after", []int{300, 300, 300, 300, 1000, 5000}, 0, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			lines := logWith(c.form, c.ms, c.faults)
			plain := listReportOf(t, lines, &mix, nil)
			plain.judgeRows(true)
			if form := rowNamed(t, plain.Forms, c.form); len(form.Failures) != 0 {
				t.Fatalf("without -v2-forms the form %s judged %q, want it measured and not failed", c.form, form.Failures)
			}

			rep := listReportOf(t, lines, &mix, nil)
			if err := rep.keepV2Forms(&mix); err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			verdict := issueListVerdict(&out, &rep, true, true, false)
			var names []string
			for _, r := range rep.Routes {
				names = append(names, r.Route)
			}
			if want := []string{issueListV2Route, issueListProjectRoute, "ancestor=", "changed_after=", "key="}; !slices.Equal(names, want) || len(rep.Classes) != 0 || len(rep.Forms) != len(mix.Routes) {
				t.Fatalf("the report holds the rows %v, %d size classes and %d forms, want %v, none and the mix's %d", names, len(rep.Classes), len(rep.Forms), want, len(mix.Routes))
			}
			for _, r := range append(slices.Clone(rep.Routes), rep.Forms...) {
				failures := strings.Join(r.Failures, "; ")
				switch {
				case r.Route == c.form && (c.fail == "") != (failures == ""):
					t.Errorf("the form %s judged %q, want %q", r.Route, failures, c.fail)
				case r.Route == c.form && !strings.Contains(failures, c.fail):
					t.Errorf("the form %s judged %q, want %q", r.Route, failures, c.fail)
				case r.Route != c.form && failures != "":
					t.Errorf("%s judged %q, want a pass", r.Route, failures)
				}
			}
			if form := rowNamed(t, rep.Forms, c.form); form.DBMs.N != 100 || form.DBMs.P50 != 20 {
				t.Errorf("the form %s's db_ms is %+v, want its 100 lines at p50 20", c.form, form.DBMs)
			}
			text := out.String()
			if strings.Contains(text, "size classes of GET /api/v1/issues") {
				t.Errorf("the report gives the size classes' shares:\n%s", text)
			}
			rows := rep.rows()
			if c.fail == "" {
				if want := fmt.Sprintf("PASS: every one of %d rows of the /api/v2 issue list meets the read limits", rows); verdict != nil || !strings.Contains(text, want) {
					t.Fatalf("the control's verdict is %v, want %q:\n%s", verdict, want, text)
				}
				return
			}
			if want := fmt.Sprintf("1 of %d rows of the /api/v2 issue list fail the read limits", rows); verdict == nil || verdict.Error() != want || !strings.Contains(text, "FAIL: "+c.fail) {
				t.Fatalf("the verdict is %v, want %q and the row's FAIL naming %q:\n%s", verdict, want, c.fail, text)
			}
		})
	}
	if rep := listReportOf(t, nil, issueListMix(t), nil); rep.keepV2Forms(issueListMix(t)) == nil {
		t.Fatal("-v2-forms took routes-INFRA-7548.txt, whose lines of GET /api/v1/issues it would leave out")
	}
}

// TestTheV2FormsJudgeJudgesTheWindowsLastFiveMinutesAlone: under -v2-forms the report judges each
// row over the whole window and again over the window's last 5 minutes alone (withLastSpan), the
// lines taken by their time as -from and -to bound the window, and writes each row's two spans side
// by side on its line. Over a window of 30 minutes and 100 lines of each form at 40 ms, 80 before
// its last 5 minutes and 20 in them: a form two of whose last 20 lines take 400 ms meets the limits
// over the whole window (p95 40 ms, p99 400 ms) and fails its last 5 minutes on its p95 there, and
// the verdict names that span alone; a form six of whose earlier lines take 400 ms fails the whole
// window on its p95 and passes its last 5 minutes, and the verdict names the whole window alone; a
// form with no line in the last 5 minutes meets the limits over the whole window and fails the
// span as unmeasured, and the verdict names the span; and the control, every form at 40 ms in both
// spans, passes, and the verdict says PASS over both.
func TestTheV2FormsJudgeJudgesTheWindowsLastFiveMinutesAlone(t *testing.T) {
	mix, err := loadRouteMix(issueListV2TenfoldMixName)
	if err != nil {
		t.Fatal(err)
	}
	v2 := fixtureText(t, "issue-list-production.txt")[6]
	start := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	end := start.Add(30 * time.Minute)
	spanFrom := end.Add(-lastSpan)
	const spanWords = "the window's last 5 minutes, 2026-12-04T12:25:00Z to 2026-12-04T12:30:00Z"
	logWith := func(form string, early, late []int, gone bool) []accessLine {
		var text []string
		for _, rt := range mix.Routes {
			for i := range 100 {
				at, ms := start.Add(time.Duration(i)*15*time.Second), 40
				if i >= 80 && (rt.Caller != form || !gone) {
					at = spanFrom.Add(time.Duration(i-80) * 15 * time.Second)
				}
				if rt.Caller == form {
					switch {
					case i < len(early):
						ms = early[i]
					case i >= 80 && i-80 < len(late):
						ms = late[i-80]
					}
				}
				fields := map[string]string{"time": lineTime(at), "user_agent": formAgent(rt.Caller), "elapsed_ms": strconv.Itoa(ms), "db_ms": strconv.Itoa(ms / 2)}
				if templateForm(rt.Template).route == issueListProjectRoute {
					fields["route"], fields["path"] = "/api/v2/projects/{key}/issues", "/api/v2/projects/P01/issues"
				}
				text = append(text, withFields(v2, fields))
				if rt.cycle != nil {
					for _, request := range rt.cycle.routes {
						valueFields := maps.Clone(fields)
						valueFields["user_agent"] += "/" + request.value + "/0/1/250"
						text = append(text, withFields(v2, valueFields))
					}
				}
			}
		}
		return linesOf(t, text...)
	}
	for _, c := range []struct {
		name, form  string
		early, late []int
		gone        bool
		whole, last string
		verdict     string
	}{
		{"slow in its last 5 minutes alone", "v2-plain", nil, []int{400, 400}, false, "", "p95 400 ms is over 300 ms",
			"1 of %d rows of the /api/v2 issue list fail the read limits over " + spanWords},
		{"slow before its last 5 minutes alone", "v2-open", slices.Repeat([]int{400}, 6), nil, false, "p95 400 ms is over 300 ms", "",
			"1 of %d rows of the /api/v2 issue list fail the read limits over the whole window"},
		{"no request in its last 5 minutes", "v2-project-ancestor", nil, nil, true, "", unmeasured,
			"1 of %d rows of the /api/v2 issue list fail the read limits over " + spanWords},
		{"the control within both", "v2-changed-after", nil, nil, false, "", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			lines := logWith(c.form, c.early, c.late, c.gone)
			rep := listReportOf(t, lines, &mix, nil)
			if err := rep.keepV2Forms(&mix); err != nil {
				t.Fatal(err)
			}
			if err := rep.withLastSpan(lines, &mix, end); err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			verdict := issueListVerdict(&out, &rep, true, true, false)
			text := out.String()
			if !rep.LastFrom.Equal(spanFrom) || !rep.LastTo.Equal(end) || rep.Last == nil || len(rep.Last.Routes) != len(rep.Routes) || len(rep.Last.Forms) != len(rep.Forms) {
				t.Fatalf("the last span is %v to %v with %v, want %v to %v with the whole window's rows", rep.LastFrom, rep.LastTo, rep.Last, spanFrom, end)
			}
			for _, span := range []struct {
				name string
				rows []issueListRow
				fail string
				n    int
			}{
				{"the whole window", append(slices.Clone(rep.Routes), rep.Forms...), c.whole, 100},
				{"the last 5 minutes", append(slices.Clone(rep.Last.Routes), rep.Last.Forms...), c.last, 20},
			} {
				for _, r := range span.rows {
					failures := strings.Join(r.Failures, "; ")
					switch {
					case r.Route == c.form && (span.fail == "") != (failures == ""):
						t.Errorf("over %s the form %s judged %q, want %q", span.name, r.Route, failures, span.fail)
					case r.Route == c.form && !strings.Contains(failures, span.fail):
						t.Errorf("over %s the form %s judged %q, want %q", span.name, r.Route, failures, span.fail)
					case r.Route != c.form && failures != "":
						t.Errorf("over %s %s judged %q, want a pass", span.name, r.Route, failures)
					}
				}
				want := span.n
				if c.gone && span.n == 20 {
					want = 0
				}
				if form := rowNamed(t, span.rows, c.form); form.Completed != want {
					t.Errorf("over %s the form %s holds %d lines, want %d", span.name, c.form, form.Completed, want)
				}
			}
			var row string
			for _, l := range strings.Split(text, "\n") {
				if strings.HasPrefix(l, "| `"+c.form+"` |") {
					row = l
				}
			}
			verdictCell := func(fail string) string {
				if fail == "" {
					return "pass"
				}
				return "FAIL: " + fail
			}
			if !strings.Contains(row, " | "+verdictCell(c.whole)+" | ") || !strings.HasSuffix(row, " | "+verdictCell(c.last)+" |") {
				t.Errorf("the form %s's line is %q, want its whole window's verdict %q and then its last 5 minutes' %q", c.form, row, verdictCell(c.whole), verdictCell(c.last))
			}
			rows := rep.rows()
			if c.verdict == "" {
				if want := fmt.Sprintf("PASS: every one of %d rows of the /api/v2 issue list meets the read limits over the whole window, and over %s, judged alone, each value set over the whole window alone", rows, spanWords); verdict != nil || !strings.Contains(text, want) {
					t.Fatalf("the control's verdict is %v, want %q:\n%s", verdict, want, text)
				}
				return
			}
			if strings.Contains(c.verdict, spanWords) {
				rows = rep.Last.rows()
			}
			if want := fmt.Sprintf(c.verdict, rows); verdict == nil || verdict.Error() != want {
				t.Fatalf("the verdict is %v, want %q:\n%s", verdict, want, text)
			}
		})
	}
}

// TestTheV2FormsJudgeJudgesEachGroupsFormsOverTheirGroupsSpan: under -v2-forms, a -mix whose
// rows run in groups (routes-INFRA-7548-v2-tenfold.txt) is judged by span (v2FormsReportOf). Over
// a measured window of 100 minutes from 12:05 and a group warm-up of 5 minutes, the groups are
// judged from 12:05 to 12:35, 12:40 to 13:10 and 13:15 to 13:45, each after its 5-minute warm-up.
// Each route, filter and form that runs throughout is judged over the three judged spans together
// and over the window's last 5 minutes; each form of a group over its group's judged span and that
// span's last 5 minutes, in a table of its own whose title names the group and its span. No line of
// a warm-up counts on any row: each form's warm-up lines take 2,000 ms, one of them a 5xx, and the
// control passes. Over 100 lines of each form in each span it is judged over, at 40 ms with 20 of
// them in the span's last 5 minutes: a form of group 1 two of whose last 20 lines take 400 ms
// fails group 1's last 5 minutes alone; a form of group 2 six of whose earlier lines take 400 ms
// fails group 2's judged span alone; a throughout form six of whose earlier lines in each span
// take 400 ms fails the judged spans together alone; a form of group 3 whose lines all fall in
// group 1's span fails its group's span and that span's last 5 minutes as unmeasured; each verdict
// names its span, and the control's PASS names each form's own spans.
func TestTheV2FormsJudgeJudgesEachGroupsFormsOverTheirGroupsSpan(t *testing.T) {
	mix, err := loadRouteMix(issueListV2TenfoldMixName)
	if err != nil {
		t.Fatal(err)
	}
	v2 := fixtureText(t, "issue-list-production.txt")[6]
	from := time.Date(2026, 12, 4, 12, 5, 0, 0, time.UTC)
	to := from.Add(100 * time.Minute)
	spans := []groupSpan{
		{Group: 1, Start: from.Add(-5 * time.Minute), From: from, To: from.Add(30 * time.Minute)},
		{Group: 2, Start: from.Add(30 * time.Minute), From: from.Add(35 * time.Minute), To: from.Add(65 * time.Minute)},
		{Group: 3, Start: from.Add(65 * time.Minute), From: from.Add(70 * time.Minute), To: to},
	}
	formOf := func(group int) string {
		i := slices.IndexFunc(mix.Routes, func(rt route) bool { return rt.Group == group && rt.cycle == nil })
		if i < 0 {
			t.Fatalf("group %d holds no form without a value cycle", group)
		}
		return mix.Routes[i].Caller
	}
	group1, group2, group3 := formOf(1), formOf(2), formOf(3)
	logWith := func(form string, early, late int, moved bool) []accessLine {
		var text []string
		add := func(rt route, at time.Time, ms, status int) {
			fields := map[string]string{"time": lineTime(at), "user_agent": formAgent(rt.Caller), "elapsed_ms": strconv.Itoa(ms), "db_ms": strconv.Itoa(ms / 2), "status": strconv.Itoa(status)}
			if templateForm(rt.Template).route == issueListProjectRoute {
				fields["route"], fields["path"] = "/api/v2/projects/{key}/issues", "/api/v2/projects/P01/issues"
			}
			text = append(text, withFields(v2, fields))
			if rt.cycle != nil {
				for _, request := range rt.cycle.routes {
					valueFields := maps.Clone(fields)
					valueFields["user_agent"] += "/" + request.value + "/0/1/250"
					text = append(text, withFields(v2, valueFields))
				}
			}
		}
		for _, rt := range mix.Routes {
			for _, s := range spans {
				if rt.Group != 0 && rt.Group != s.Group {
					continue
				}
				if rt.Caller == form && moved {
					s = spans[0]
				}
				for i := range 10 {
					status := http.StatusOK
					if i == 0 {
						status = http.StatusInternalServerError
					}
					add(rt, s.Start.Add(time.Duration(i)*20*time.Second), 2000, status)
				}
				for i := range 100 {
					at, ms := s.From.Add(time.Duration(i)*15*time.Second), 40
					if i >= 80 {
						at = s.To.Add(-lastSpan + time.Duration(i-80)*15*time.Second)
					}
					if rt.Caller == form && (i < early || i >= 80 && i-80 < late) {
						ms = 400
					}
					add(rt, at, ms, http.StatusOK)
				}
			}
		}
		return linesOf(t, text...)
	}
	const (
		group1Whole = "group 1's judged minutes, 2026-12-04T12:05:00Z to 2026-12-04T12:35:00Z"
		group1Last  = "group 1's last 5 minutes, 2026-12-04T12:30:00Z to 2026-12-04T12:35:00Z"
		group2Whole = "group 2's judged minutes, 2026-12-04T12:40:00Z to 2026-12-04T13:10:00Z"
		group3Whole = "group 3's judged minutes, 2026-12-04T13:15:00Z to 2026-12-04T13:45:00Z"
		group3Last  = "group 3's last 5 minutes, 2026-12-04T13:40:00Z to 2026-12-04T13:45:00Z"
		together    = "the groups' judged minutes together"
		windowLast  = "the window's last 5 minutes, 2026-12-04T13:40:00Z to 2026-12-04T13:45:00Z"
	)
	slow := "p95 400 ms is over 300 ms"
	for _, c := range []struct {
		name, form  string
		early, late int
		moved       bool
		fails       map[string]string
		lines       map[string]int
	}{
		{"a form of group 1 slow in its group's last 5 minutes", group1, 0, 2, false,
			map[string]string{group1Last: slow}, map[string]int{group1Whole: 100, group1Last: 20}},
		{"a form of group 2 slow before its group's last 5 minutes", group2, 6, 0, false,
			map[string]string{group2Whole: slow}, map[string]int{group2Whole: 100}},
		{"a throughout form slow before each group's last 5 minutes", "v2-plain", 6, 0, false,
			map[string]string{together: slow}, map[string]int{together: 300, windowLast: 20}},
		{"a form of group 3 whose lines fall in group 1's span", group3, 0, 0, true,
			map[string]string{group3Whole: unmeasured, group3Last: unmeasured}, map[string]int{group3Whole: 0, group3Last: 0}},
		{"the control", "v2-changed-after", 0, 0, false, nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			lines := logWith(c.form, c.early, c.late, c.moved)
			rep, err := v2FormsReportOf(lines, &mix, nil, from, to, 5*time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			verdict := issueListVerdict(&out, &rep, true, true, false)
			text := out.String()
			if len(rep.Groups) != len(spans) {
				t.Fatalf("the report holds %d groups, want %d:\n%s", len(rep.Groups), len(spans), text)
			}
			type judged struct {
				words string
				rep   *issueListReport
				forms []issueListRow
			}
			all := []judged{{together, &rep, rep.Forms}, {windowLast, rep.Last, rep.Last.Forms}}
			for k, g := range rep.Groups {
				if g.Span.Group != spans[k].Group || !g.Span.From.Equal(spans[k].From) || !g.Span.To.Equal(spans[k].To) {
					t.Fatalf("group %d is judged over %+v, want %+v", k+1, g.Span, spans[k])
				}
				for _, r := range g.Report.Forms {
					rt := mix.Routes[slices.IndexFunc(mix.Routes, func(rt route) bool { return rt.Caller == r.Route })]
					if rt.Group != g.Span.Group {
						t.Errorf("group %d's table holds %s, of group %d", g.Span.Group, r.Route, rt.Group)
					}
				}
				whole := fmt.Sprintf("group %d's judged minutes, %s to %s", k+1, spans[k].From.Format(time.RFC3339), spans[k].To.Format(time.RFC3339))
				last := fmt.Sprintf("group %d's last 5 minutes, %s to %s", k+1, spans[k].To.Add(-lastSpan).Format(time.RFC3339), spans[k].To.Format(time.RFC3339))
				all = append(all, judged{whole, &g.Report, g.Report.Forms}, judged{last, g.Report.Last, g.Report.Last.Forms})
			}
			for _, r := range rep.Forms {
				if rt := mix.Routes[slices.IndexFunc(mix.Routes, func(rt route) bool { return rt.Caller == r.Route })]; rt.Group != 0 {
					t.Errorf("the throughout forms' table holds %s, of group %d", r.Route, rt.Group)
				}
			}
			var want []string
			for _, j := range all {
				failed := 0
				for _, r := range append(slices.Clone(j.rep.Routes), j.forms...) {
					failures := strings.Join(r.Failures, "; ")
					fail, named := c.fails[j.words]
					switch {
					case r.Route == c.form && named && !strings.Contains(failures, fail):
						t.Errorf("over %s the form %s judged %q, want %q", j.words, r.Route, failures, fail)
					case (r.Route != c.form || !named) && failures != "":
						t.Errorf("over %s %s judged %q, want a pass", j.words, r.Route, failures)
					}
					if failures != "" {
						failed++
					}
					if n, ok := c.lines[j.words]; ok && r.Route == c.form && r.Completed != n {
						t.Errorf("over %s the form %s holds %d lines, want %d", j.words, r.Route, r.Completed, n)
					}
				}
				if _, named := c.fails[j.words]; named {
					want = append(want, fmt.Sprintf("%d of %d rows of the /api/v2 issue list fail the read limits over %s", failed, j.rep.rows(), j.words))
				}
			}
			if c.fails == nil {
				rows := rep.rows()
				for _, g := range rep.Groups {
					rows += g.Report.rows()
				}
				if want := fmt.Sprintf("PASS: every one of %d rows of the /api/v2 issue list meets the read limits over the time each is judged", rows); verdict != nil || !strings.Contains(text, want) {
					t.Fatalf("the control's verdict is %v, want %q:\n%s", verdict, want, text)
				}
				at := func(heading string) int {
					i := strings.Index(text, "\n## "+heading+"\n")
					if i < 0 {
						t.Fatalf("the report has no table %q:\n%s", heading, text)
					}
					return i
				}
				throughoutAt := at("The forms that run throughout")
				groupAt := []int{at("Group 1's forms, 2026-12-04T12:05:00Z to 2026-12-04T12:35:00Z"), at("Group 2's forms, 2026-12-04T12:40:00Z to 2026-12-04T13:10:00Z"), at("Group 3's forms, 2026-12-04T13:15:00Z to 2026-12-04T13:45:00Z")}
				for _, f := range []struct {
					form       string
					from, upTo int
				}{{"v2-plain", throughoutAt, groupAt[0]}, {group1, groupAt[0], groupAt[1]}, {group2, groupAt[1], groupAt[2]}, {group3, groupAt[2], len(text)}} {
					if i := strings.Index(text[f.from:f.upTo], "\n| `"+f.form+"` |"); i < 0 {
						t.Errorf("the form %s's row is not in its table:\n%s", f.form, text)
					}
				}
				return
			}
			if verdict == nil || verdict.Error() != strings.Join(want, "; ") {
				t.Fatalf("the verdict is %v, want %q:\n%s", verdict, strings.Join(want, "; "), text)
			}
		})
	}
}

// TestTheV2FormsReportGivesTheAllVisibleShareAfterTheUpdatesAndAtTheWindowsStartAndEnd: under
// -v2-forms with -visibility (withVisibility), the report gives, right after the start state's
// updates, at the window's start and at its end, the share of the heap pages of issues that are
// all-visible (relallvisible over relpages of pg_class, which job/issue-list-run.sh's
// v2_visibility_reading reads just after an analyze of issues), the autovacuum runs on issues from
// the reading after the updates to the window's start, and those in the window, each the later
// reading's autovacuum_count less the earlier's. Over readings of 4,000 of 10,000 pages after the
// updates (40.00%), 9,000 of 10,000 at the start (90.00%) and 5,020 of 10,040 at the end (50.00%),
// with autovacuum_count 0, 2 and then 5, the report gives the three rows, 2 runs before the window
// and 3 in it; a reading of no page gives no share; readings without the reading after the updates
// or the window's end, or with another reading than the three, are refused, naming it.
func TestTheV2FormsReportGivesTheAllVisibleShareAfterTheUpdatesAndAtTheWindowsStartAndEnd(t *testing.T) {
	mix, err := loadRouteMix(issueListV2TenfoldMixName)
	if err != nil {
		t.Fatal(err)
	}
	const (
		updated = `{"reading": "after the updates", "at": "2026-12-14T09:58:10.250000+00:00", "relpages": 10000, "relallvisible": 4000, "autovacuum_count": 0, "tries": 1}`
		start   = `{"reading": "window start", "at": "2026-12-14T10:05:00.120000+00:00", "relpages": 10000, "relallvisible": 9000, "autovacuum_count": 2, "tries": 1}`
		end     = `{"reading": "window end", "at": "2026-12-14T10:35:00.480000+00:00", "relpages": 10040, "relallvisible": 5020, "autovacuum_count": 5, "tries": 1}`
	)
	readingsOf := func(t *testing.T, lines ...string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "readings.jsonl")
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	reportWith := func(t *testing.T, path string) (string, error) {
		t.Helper()
		rep := listReportOf(t, nil, &mix, nil)
		if err := rep.keepV2Forms(&mix); err != nil {
			t.Fatal(err)
		}
		if err := rep.withVisibility(path); err != nil {
			return "", err
		}
		var out strings.Builder
		if err := issueListVerdict(&out, &rep, false, true, false); err != nil {
			t.Fatal(err)
		}
		return out.String(), nil
	}
	t.Run("the three readings", func(t *testing.T) {
		text, err := reportWith(t, readingsOf(t, updated, start, end))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			"\n## The all-visible share of issues\n",
			"| after the updates | 2026-12-14T09:58:10.25Z | 4000 | 10000 | 40.00% |",
			"| window start | 2026-12-14T10:05:00.12Z | 9000 | 10000 | 90.00% |",
			"| window end | 2026-12-14T10:35:00.48Z | 5020 | 10040 | 50.00% |",
			"Autovacuum runs on `issues` from the reading after the updates to the window's start: 2 (its autovacuum_count 0 after the updates and 2 at the window's start).",
			"Autovacuum runs on `issues` in the window: 3 (its autovacuum_count 2 at the window's start and 5 at its end).",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("the report lacks %q:\n%s", want, text)
			}
		}
	})
	t.Run("a reading of no page", func(t *testing.T) {
		text, err := reportWith(t, readingsOf(t, updated, strings.Replace(strings.Replace(start, `"relpages": 10000`, `"relpages": 0`, 1), `"relallvisible": 9000`, `"relallvisible": 0`, 1), end))
		if err != nil {
			t.Fatal(err)
		}
		if want := "| window start | 2026-12-14T10:05:00.12Z | 0 | 0 | - |"; !strings.Contains(text, want) {
			t.Errorf("the report lacks %q:\n%s", want, text)
		}
	})
	for _, c := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"no reading after the updates", []string{start, end}, `no reading "after the updates"`},
		{"no reading at the window's end", []string{updated, start}, `no reading "window end"`},
		{"a reading of another moment", []string{updated, start, strings.Replace(end, "window end", "warm-up start", 1), end}, `"warm-up start"`},
		{"the start state's updates both made and skipped", []string{updated, strings.Replace(updated, "after the updates", visibilitySkipped, 1), start, end},
			`a reading "start state skipped" beside "after the updates"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := reportWith(t, readingsOf(t, c.lines...)); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("the readings gave %v, want an error naming %s", err, c.want)
			}
		})
	}
}

func v2FormLines(t *testing.T, mix routeMix, n int) []accessLine {
	t.Helper()
	v2 := fixtureText(t, "issue-list-production.txt")[6]
	var text []string
	for _, rt := range mix.Routes {
		fields := map[string]string{"user_agent": formAgent(rt.Caller), "elapsed_ms": "40", "db_ms": "20"}
		if templateForm(rt.Template).route == issueListProjectRoute {
			fields["route"], fields["path"] = "/api/v2/projects/{key}/issues", "/api/v2/projects/P01/issues"
		}
		text = append(text, slices.Repeat([]string{withFields(v2, fields)}, n)...)
		if rt.cycle != nil {
			for _, request := range rt.cycle.routes {
				valueFields := maps.Clone(fields)
				valueFields["user_agent"] += "/" + request.value + "/0/1/250"
				text = append(text, slices.Repeat([]string{withFields(v2, valueFields)}, n)...)
			}
		}
	}
	return linesOf(t, text...)
}

func visibilityReadings(t *testing.T, first string, firstAllVisible, runs, allVisible int64, startTries int) string {
	t.Helper()
	tries := ""
	if startTries > 0 {
		tries = fmt.Sprintf(`, "tries": %d`, startTries)
	}
	lines := []string{
		fmt.Sprintf(`{"reading": %q, "at": "2026-12-14T09:58:10Z", "relpages": 1000, "relallvisible": %d, "autovacuum_count": 3, "tries": 1}`, first, firstAllVisible),
		fmt.Sprintf(`{"reading": "window start", "at": "2026-12-14T10:05:00Z", "relpages": 1000, "relallvisible": %d, "autovacuum_count": %d%s}`, allVisible, 3+runs, tries),
		fmt.Sprintf(`{"reading": "window end", "at": "2026-12-14T10:35:00Z", "relpages": 1000, "relallvisible": 500, "autovacuum_count": %d, "tries": 1}`, 5+runs),
	}
	path := filepath.Join(t.TempDir(), "readings.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestTheV2FormsJudgeFailsAStartStateWhoseVisibilityDidNotRecover: under -v2-forms with -visibility
// and -judge, the visibility recovery of issues is a verdict of its own beside the read limits: at
// least 50% of its heap pages not all-visible at the reading after the start state's updates
// (relpages less relallvisible, over relpages), at least one autovacuum of issues from that reading
// to the window's start (autovacuum_count at the start less after the updates), and at least 90%
// of its heap pages all-visible at the window's start (relallvisible over relpages). Over a log in
// which every row meets the read limits: readings shaped as the run whose build lacks the settings
// of issues (no autovacuum, 38.80% all-visible) fail, the FAIL line and the verdict naming every
// reading, and the rows' PASS stands; readings shaped as the head's (60.00% not all-visible, 6
// autovacuums, 98.30%) pass, and a PASS line names the recovery; one autovacuum with 89.90%
// all-visible fails on the share, no autovacuum with 95.00% on the autovacuums, and the head's
// recovery from a start state of 49.90% not all-visible on that start, which 50.00% passes.
func TestTheV2FormsJudgeFailsAStartStateWhoseVisibilityDidNotRecover(t *testing.T) {
	mix, err := loadRouteMix(issueListV2TenfoldMixName)
	if err != nil {
		t.Fatal(err)
	}
	lines := v2FormLines(t, mix, 100)
	const dirtied = "the share of the heap pages of issues not all-visible after the updates: 60.00% (600 of 1000), at least 50%; "
	for _, c := range []struct {
		name                              string
		firstAllVisible, runs, allVisible int64
		pass                              bool
		words                             string
	}{
		{"the build without the settings of issues", 400, 0, 388, false,
			dirtied + "autovacuum runs of issues from the reading after the updates to the window's start: 0 (its autovacuum_count 3 and then 3), under 1; the share of its heap pages all-visible at the window's start: 38.80% (388 of 1000), under 90%"},
		{"the head", 400, 6, 983, true,
			dirtied + "autovacuum runs of issues from the reading after the updates to the window's start: 6 (its autovacuum_count 3 and then 9), at least 1; the share of its heap pages all-visible at the window's start: 98.30% (983 of 1000), at least 90%"},
		{"one autovacuum and 89.90% all-visible", 400, 1, 899, false,
			dirtied + "autovacuum runs of issues from the reading after the updates to the window's start: 1 (its autovacuum_count 3 and then 4), at least 1; the share of its heap pages all-visible at the window's start: 89.90% (899 of 1000), under 90%"},
		{"no autovacuum and 95.00% all-visible", 400, 0, 950, false,
			dirtied + "autovacuum runs of issues from the reading after the updates to the window's start: 0 (its autovacuum_count 3 and then 3), under 1; the share of its heap pages all-visible at the window's start: 95.00% (950 of 1000), at least 90%"},
		{"the head's recovery from 49.90% not all-visible after the updates", 501, 6, 983, false,
			"the share of the heap pages of issues not all-visible after the updates: 49.90% (499 of 1000), under 50%; autovacuum runs of issues from the reading after the updates to the window's start: 6 (its autovacuum_count 3 and then 9), at least 1; the share of its heap pages all-visible at the window's start: 98.30% (983 of 1000), at least 90%"},
		{"the head's recovery from 50.00% not all-visible after the updates", 500, 6, 983, true,
			"the share of the heap pages of issues not all-visible after the updates: 50.00% (500 of 1000), at least 50%; autovacuum runs of issues from the reading after the updates to the window's start: 6 (its autovacuum_count 3 and then 9), at least 1; the share of its heap pages all-visible at the window's start: 98.30% (983 of 1000), at least 90%"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rep := listReportOf(t, lines, &mix, nil)
			if err := rep.keepV2Forms(&mix); err != nil {
				t.Fatal(err)
			}
			if err := rep.withVisibility(visibilityReadings(t, visibilityMoments[0], c.firstAllVisible, c.runs, c.allVisible, 1)); err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			verdict := issueListVerdict(&out, &rep, true, true, false)
			text := out.String()
			if rows := fmt.Sprintf("PASS: every one of %d rows of the /api/v2 issue list meets the read limits", rep.rows()); !strings.Contains(text, rows) {
				t.Fatalf("the report lacks the rows' %q:\n%s", rows, text)
			}
			if c.pass {
				if want := "\nPASS: the visibility of issues recovered before the window: " + c.words + ".\n"; verdict != nil || !strings.Contains(text, want) {
					t.Fatalf("the verdict is %v, want none and %q:\n%s", verdict, want, text)
				}
				return
			}
			if want := "the visibility of issues did not recover before the window: " + c.words; verdict == nil || verdict.Error() != want {
				t.Fatalf("the verdict is %v, want %q:\n%s", verdict, want, text)
			}
			if want := "\nFAIL: the visibility of issues did not recover before the window: " + c.words + ".\n"; !strings.Contains(text, want) {
				t.Fatalf("the report lacks %q:\n%s", want, text)
			}
		})
	}
}

// TestTheV2FormsReportJudgesNoRecoveryOfASkippedStartState: where ISSUE_LIST_V2_START_STATE=skip
// skipped the start state's updates on the base side, the first reading is named "start state
// skipped" (visibilitySkipped), taken where the updates would have been made; the report gives it
// with the window's two, says the start state was skipped and judges no recovery, so readings that
// would fail it (no autovacuum, 38.80% all-visible) leave the verdict the rows' alone.
func TestTheV2FormsReportJudgesNoRecoveryOfASkippedStartState(t *testing.T) {
	mix, err := loadRouteMix(issueListV2TenfoldMixName)
	if err != nil {
		t.Fatal(err)
	}
	rep := listReportOf(t, v2FormLines(t, mix, 100), &mix, nil)
	if err := rep.keepV2Forms(&mix); err != nil {
		t.Fatal(err)
	}
	if err := rep.withVisibility(visibilityReadings(t, visibilitySkipped, 400, 0, 388, 1)); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	verdict := issueListVerdict(&out, &rep, true, false, false)
	text := out.String()
	if verdict != nil {
		t.Fatalf("the verdict is %v, want the rows' pass alone:\n%s", verdict, text)
	}
	for _, want := range []string{
		"| start state skipped | 2026-12-14T09:58:10Z | 400 | 1000 | 40.00% |",
		"The start state's updates of `issues` were skipped (ISSUE_LIST_V2_START_STATE=skip)",
		"Autovacuum runs on `issues` from the reading where the start state was skipped to the window's start: 0",
		"\nVisibility recovery is not judged: the start state's updates were skipped, so no update dirtied the pages of `issues` before the window.\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the report lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "the visibility of issues did not recover") || strings.Contains(text, "the visibility of issues recovered") {
		t.Errorf("the report judges the recovery of a skipped start state:\n%s", text)
	}
}

// TestTheV2FormsJudgeRefusesReadingsItCannotJudge holds `loadgen accesslog -v2-forms -visibility
// -judge` to a refusal, before any report, of readings that cannot show the recovery of the start
// state before the window: a reading at the window's start whose analyze of issues took more than
// one try, since an autovacuum held issues at each try but the last, and that autovacuum may have
// ended in the window and would count as one before it; a reading at the window's start that gives
// no tries; and under -expect-head a start state whose updates were skipped, since the head's run
// judges its recovery. A reading at the window's start of one try taken 5 s after -from, a skipped
// start state of the base side and the start state's updates at the head are judged. Without
// -judge the command gives the readings it would refuse, and refuses none.
func TestTheV2FormsJudgeRefusesReadingsItCannotJudge(t *testing.T) {
	for _, c := range []struct {
		name       string
		first      string
		startTries int
		head       bool
		refusal    string
	}{
		{"a reading at the window's start of one try", visibilityMoments[0], 1, true, ""},
		{"a reading at the window's start of 2 tries", visibilityMoments[0], 2, true,
			`the reading "window start" took 2 tries of its analyze of issues, an autovacuum holding issues at each but the last: it waited for an autovacuum, which may have ended in the window and would count as one before it`},
		{"a reading at the window's start that gives no tries", visibilityMoments[0], 0, true,
			`the reading "window start" gives no tries of its analyze of issues, so whether it waited for an autovacuum is not known`},
		{"a skipped start state at the head", visibilitySkipped, 1, true,
			`the start state's updates were skipped (the reading "start state skipped"), and the head's run judges the recovery from them: run the head without ISSUE_LIST_V2_START_STATE=skip`},
		{"a skipped start state at the base", visibilitySkipped, 1, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			var rep issueListReport
			if err := rep.withVisibility(visibilityReadings(t, c.first, 400, 6, 983, c.startTries)); err != nil {
				t.Fatal(err)
			}
			err := rep.refuseVisibility(c.head)
			if c.refusal == "" {
				if err != nil {
					t.Fatalf("the readings are refused, want them judged: %v", err)
				}
				return
			}
			if err == nil || err.Error() != c.refusal {
				t.Fatalf("the readings gave %v, want the refusal %q", err, c.refusal)
			}
		})
	}
	log := filepath.Join(t.TempDir(), "dispatch.log")
	if err := os.WriteFile(log, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	retried := visibilityReadings(t, visibilityMoments[0], 400, 6, 983, 2)
	t.Run("the command judges a reading at the window's start of one try taken 5 s after -from", func(t *testing.T) {
		out, err := accessLogOutput(t, []string{"-log", log, "-from", "2026-12-14T10:04:55Z", "-to", "2026-12-14T10:35:00Z",
			"-mix", issueListV2TenfoldMixName, "-v2-forms", "-visibility", visibilityReadings(t, visibilityMoments[0], 400, 6, 983, 1), "-judge", "-expect-head"})
		if err == nil || strings.Contains(err.Error(), `the reading "window start"`) {
			t.Fatalf("loadgen accesslog answered %v, want the verdict of an empty log's rows and no refusal of the readings", err)
		}
		if want := "\nPASS: the visibility of issues recovered before the window: "; !strings.Contains(out, want) {
			t.Errorf("the report lacks %q:\n%s", want, out)
		}
	})
	t.Run("the command refuses a reading at the window's start after a retry", func(t *testing.T) {
		_, err := accessLogOutput(t, []string{"-log", log, "-from", "2026-12-14T10:05:00Z", "-to", "2026-12-14T10:35:00Z",
			"-mix", issueListV2TenfoldMixName, "-v2-forms", "-visibility", retried, "-judge", "-expect-head"})
		if err == nil || !strings.Contains(err.Error(), `the reading "window start" took 2 tries of its analyze of issues`) {
			t.Fatalf("loadgen accesslog answered %v, want the refusal of the reading at the window's start", err)
		}
	})
	t.Run("without -judge the command gives the readings and refuses none", func(t *testing.T) {
		out, err := accessLogOutput(t, []string{"-log", log, "-mix", issueListV2TenfoldMixName, "-v2-forms", "-visibility", retried, "-expect-head"})
		if err != nil {
			t.Fatalf("loadgen accesslog without -judge answered %v, want its report:\n%s", err, out)
		}
		for _, want := range []string{"\n## The all-visible share of issues\n", "| window start | 2026-12-14T10:05:00Z | 983 | 1000 | 98.30% |"} {
			if !strings.Contains(out, want) {
				t.Errorf("the report lacks %q:\n%s", want, out)
			}
		}
	})
}

func accessLogOutput(t *testing.T, args []string) (string, error) {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	runErr := func() error {
		stdout := os.Stdout
		os.Stdout = f
		defer func() { os.Stdout = stdout }()
		return runAccessLog(args)
	}()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(out), runErr
}

// TestTheV2TenfoldRenderRefusesASkippedStartStateAtTheHead holds job/issue-list-run.sh render
// v2-tenfold to a refusal (exit 2), before it renders a Job, of ISSUE_LIST_V2_START_STATE=skip at
// ISSUE_LIST_SIDE=head, since the head's run judges the start state of issues and its recovery; the
// base side's skip, which the control of aefc0ed5 takes, it does not refuse.
func TestTheV2TenfoldRenderRefusesASkippedStartStateAtTheHead(t *testing.T) {
	const refusal = "ISSUE_LIST_V2_START_STATE=skip is the base side's alone"
	for _, side := range []string{"head", "base"} {
		t.Run(side, func(t *testing.T) {
			cmd := exec.Command("bash", heapOnlyScript, "render", "v2-tenfold")
			cmd.Env = append(os.Environ(), "OMP_SESSION_ID=01a239ae-0987-756b-8d82-d93665fcc664",
				"ISSUE_LIST_IMAGE=registry.example/legion/worker@sha256:"+strings.Repeat("0", 64), "ISSUE_LIST_BUCKET=gs://render-test/out",
				"ISSUE_LIST_COMMIT="+strings.Repeat("1", 40), "ISSUE_LIST_BASE_COMMIT="+strings.Repeat("2", 40),
				"ISSUE_LIST_RUN=v2-tenfold-"+side+"-1", "ISSUE_LIST_SIDE="+side, "ISSUE_LIST_V2_START_STATE=skip", "ISSUE_LIST_QUALITY_REPORT=")
			var stderr strings.Builder
			cmd.Stderr = &stderr
			err := cmd.Run()
			refused := strings.Contains(stderr.String(), refusal)
			if side == "base" {
				if refused {
					t.Fatalf("render refused the base side's skip: %s", stderr.String())
				}
				return
			}
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 2 || !refused {
				t.Fatalf("render answered %v saying %q, want exit 2 naming %q", err, stderr.String(), refusal)
			}
		})
	}
}

// TestTheV2FormsJudgeFailsAFormWhosePagerReachedNoLastPage: under -v2-forms with a summary.json,
// each form's row gives what its answers did to its pager over the whole window
// (requests.routes.<route name>.cursor, summaryOffered's pagers): the pages it read on from, the
// last pages, after each of which it read its answer from its first page again, and the faults;
// a form whose pager reached no last page in the window, last_pages 0 or no cursor at all, fails,
// and the verdict names it apart from the read limits; a form that reached one passes, its faults
// counted and not judged, since the 5xx limit judges those. Without a summary no pager is known,
// and none is judged.
func TestTheV2FormsJudgeFailsAFormWhosePagerReachedNoLastPage(t *testing.T) {
	mix, err := loadRouteMix(issueListV2TenfoldMixName)
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]string{}
	for _, rt := range mix.Routes {
		cursor := `, "cursor": {"pages": 99, "refusals": 0, "faults": 0, "last_pages": 1}`
		switch rt.Caller {
		case "v2-plain":
			cursor = `, "cursor": {"pages": 99, "refusals": 0, "faults": 0}`
		case "v2-open":
			cursor = ""
		case "v2-status":
			cursor = `, "cursor": {"pages": 96, "refusals": 0, "faults": 3, "last_pages": 1}`
		}
		values := ""
		count := 100
		if rt.cycle != nil {
			var entries []string
			for _, request := range rt.cycle.routes {
				entries = append(entries, strconv.Quote(request.value)+`: {"count":100,"cursor":{"pages":99,"last_pages":1}}`)
			}
			values = `, "values": {` + strings.Join(entries, ",") + `}`
			count *= len(rt.cycle.routes) + 1
		}
		routes[rt.Name] = fmt.Sprintf(`{"count": %d`, count) + cursor + values + `}`
	}
	var entries []string
	for name, route := range routes {
		entries = append(entries, strconv.Quote(name)+": "+route)
	}
	summary := filepath.Join(t.TempDir(), "summary.json")
	if err := os.WriteFile(summary, []byte(`{"requests": {"routes": {`+strings.Join(entries, ", ")+`}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	offered, pagers, err := summaryOffered(summary)
	if err != nil {
		t.Fatal(err)
	}
	lines := v2FormLines(t, mix, 100)
	rep := listReportOf(t, lines, &mix, offered)
	if err := rep.keepV2Forms(&mix); err != nil {
		t.Fatal(err)
	}
	rep.withPagers(&mix, pagers)
	var out strings.Builder
	verdict := issueListVerdict(&out, &rep, true, true, true)
	text := out.String()
	if want := "2 forms of the /api/v2 issue list reached no last page of their answer in the window: v2-plain, v2-open"; verdict == nil || verdict.Error() != want {
		t.Fatalf("the verdict is %v, want %q:\n%s", verdict, want, text)
	}
	if want := "\nFAIL: 2 forms of the /api/v2 issue list reached no last page of their answer in the window: v2-plain, v2-open.\n"; !strings.Contains(text, want) {
		t.Errorf("the report lacks %q:\n%s", want, text)
	}
	if want := fmt.Sprintf("PASS: every one of %d rows of the /api/v2 issue list meets the read limits", rep.rows()); !strings.Contains(text, want) {
		t.Errorf("the report lacks the rows' %q:\n%s", want, text)
	}
	if !strings.Contains(text, "| 499 | pages | last pages | pager faults | verdict |") {
		t.Errorf("the forms' table has no pages, last pages and pager faults before its verdict:\n%s", text)
	}
	for form, cells := range map[string]string{
		"v2-plain":         " | 99 | 0 | 0 | FAIL: its pager reached no last page in the window: 99 pages and 0 last pages |",
		"v2-open":          " | - | - | - | FAIL: its pager reached no last page in the window: summary.json holds no cursor of it |",
		"v2-status":        " | 96 | 1 | 3 | pass |",
		"v2-changed-after": " | 99 | 1 | 0 | pass |",
	} {
		var row string
		for _, l := range strings.Split(text, "\n") {
			if strings.HasPrefix(l, "| `"+form+"` |") {
				row = l
			}
		}
		if !strings.Contains(row, cells) {
			t.Errorf("the form %s's line is %q, want %q", form, row, cells)
		}
	}

	plain := listReportOf(t, lines, &mix, offered)
	if err := plain.keepV2Forms(&mix); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := issueListVerdict(&out, &plain, true, true, true); err != nil || strings.Contains(out.String(), "pager") {
		t.Fatalf("with no pager known the verdict is %v, want a pass that names no pager:\n%s", err, out.String())
	}
}

func TestTheV2FormsJudgeSeparatesValueLatencyAndMissingValues(t *testing.T) {
	mix := mustMix(t, "1 v2-priority token GET /api/v2/issues?priority=0&limit=250&offset={il_page_offset} identity cycle-priority")
	end := time.Date(2026, 12, 20, 12, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, want string
		slow, gone bool
	}{
		{"all values measured", "", false, false},
		{"slow value hidden by fast siblings", "p95 400 ms is over 300 ms", true, false},
		{"required value unmeasured", unmeasured, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lines []accessLine
			for _, value := range []string{"0", "none", "all", "levels", "3"} {
				if tc.gone && value == "none" {
					continue
				}
				for i := range 100 {
					ms := int64(40)
					if tc.slow && value == "none" && i < 6 {
						ms = 400
					}
					lines = append(lines, accessLine{At: end.Add(-time.Minute), Method: "GET", Route: "/api/v2/issues",
						UserAgent: "loadgen-issue-list/v2-priority/" + value, Status: 200, ElapsedMs: ms})
				}
			}
			rep := listReportOf(t, lines, &mix, nil)
			if err := rep.keepV2Forms(&mix); err != nil {
				t.Fatal(err)
			}
			if err := rep.withLastSpan(lines, &mix, end); err != nil {
				t.Fatal(err)
			}
			whole := rep.judgeRows(true)
			last := rep.Last.judgeRows(true)
			if aggregate := rowNamed(t, rep.Forms, "v2-priority"); aggregate.P95Ms != 40 || len(aggregate.Failures) != 0 {
				t.Fatalf("aggregate should pass while siblings hide the defect: %+v", aggregate)
			}
			value := rowNamed(t, rep.Values, "v2-priority/none")
			if got := strings.Join(value.Failures, "; "); (got == "") != (tc.want == "") || !strings.Contains(got, tc.want) {
				t.Fatalf("none value failures over the whole window %q, want %q", got, tc.want)
			}
			reading := rowNamed(t, rep.Last.Values, "v2-priority/none")
			if len(reading.Failures) != 0 {
				t.Fatalf("none value failures over the last span %q, want none: a value set is judged over the whole window alone", reading.Failures)
			}
			if !tc.gone && (value.Completed != 100 || value.P50Ms != 40 || reading.Completed != 100) {
				t.Fatalf("none value did not retain its own count/percentiles: whole %+v, last span %+v", value, reading)
			}
			others := func(r *issueListReport) int {
				n := 0
				for _, rows := range [][]issueListRow{r.Routes, r.Classes, r.Forms} {
					for _, row := range rows {
						if len(row.Failures) > 0 {
							n++
						}
					}
				}
				return n
			}
			wantWhole := others(&rep)
			if tc.want != "" {
				wantWhole++
			}
			if whole != wantWhole || last != others(rep.Last) {
				t.Errorf("%d rows fail over the whole window and %d over the last span; want %d and %d: a value set counts over the whole window alone", whole, last, wantWhole, others(rep.Last))
			}
			var out strings.Builder
			_ = issueListVerdict(&out, &rep, true, true, false)
			if !strings.Contains(out.String(), "| `v2-priority/none` |") {
				t.Fatalf("report omitted consumer-visible value row:\n%s", out.String())
			}
		})
	}
}

func TestTheV2ValueCoverageRejectsMissingPagesAndReportsOffsetQuarters(t *testing.T) {
	mix := mustMix(t, "1 v2-priority token GET /api/v2/issues?priority=0&limit=250&offset={il_page_offset} identity cycle-priority")
	for _, tc := range []struct {
		name, fail string
		drop       int64
		lastPages  int
	}{
		{"ordered original and strided siblings", "", -1, 1},
		{"original missing an interior page", "did not read every ordered page", 250, 1},
		{"a sibling never reached its last page", "value pager reached no last page", -1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lines []accessLine
			pagers := map[string]*cursorSummary{mix.Routes[0].Name: {Pages: 4, LastPages: 1}}
			for _, value := range []string{"0", "none", "all", "levels", "3"} {
				lastPages := 1
				if value == "none" {
					lastPages = tc.lastPages
				}
				pagers[mix.Routes[0].Name+"/"+value] = &cursorSummary{Pages: 3, LastPages: lastPages}
				for _, offset := range []int64{0, 250, 500, 750} {
					if value == "0" && offset == tc.drop {
						continue
					}
					ms := int64(40)
					if offset == 750 {
						ms = 90
					}
					lines = append(lines, accessLine{Method: "GET", Route: "/api/v2/issues", Status: 200, ElapsedMs: ms,
						UserAgent: fmt.Sprintf("loadgen-issue-list/v2-priority/%s/%d/1000/250", value, offset)})
				}
			}
			rep := listReportOf(t, lines, &mix, nil)
			if err := rep.keepV2Forms(&mix); err != nil {
				t.Fatal(err)
			}
			rep.withPagers(&mix, pagers)
			failed := rep.judgePagers()
			var out strings.Builder
			_ = issueListVerdict(&out, &rep, false, true, true)
			failures := ""
			for _, row := range rep.Values {
				failures += strings.Join(row.Failures, "; ")
			}
			if (len(failed) == 0) != (tc.fail == "") || tc.fail != "" && !strings.Contains(failures, tc.fail) {
				t.Fatalf("coverage failures %v (%s), want %q:\n%s", failed, failures, tc.fail, out.String())
			}
			value := rowNamed(t, rep.Values, "v2-priority/levels")
			if value.PageCount != 4 || value.LastOffset != 750 || value.FirstQuarterMs.P95 != 40 || value.LastQuarterMs.P95 != 90 {
				t.Fatalf("offset evidence lost its first/last quarter: %+v", value)
			}
			if !strings.Contains(out.String(), "| v2-priority/levels | 4 | 750 | 40 | 90 |") {
				t.Fatalf("report omitted offset coverage:\n%s", out.String())
			}
		})
	}
}

func TestTheV2SummaryKeepsValueOffersAndPagerOutcomes(t *testing.T) {
	mix := mustMix(t, "1 v2-advances token GET /api/v2/issues?advances={il_largest_priority}&limit=250&offset={il_page_offset} identity cycle-advances")
	if err := bindIssueList(testIssueListCorpus(), "test", mix); err != nil {
		t.Fatal(err)
	}
	var records []reqRec
	for _, outcome := range []string{cursorPage, cursorLast, cursorLast, cursorFault} {
		request := mix.Routes[0].nextRequest()
		records = append(records, requestRecord(request, callResult{status: 200}, outcome))
	}
	summary := summarizeRequests(records, requestSendSnapshot{}, 0, nil, 1, 4)
	path := filepath.Join(t.TempDir(), "summary.json")
	writeFixtureJSON(t, path, struct {
		Requests requestsSummary `json:"requests"`
	}{summary})
	offers, pagers, err := summaryOffered(path)
	if err != nil {
		t.Fatal(err)
	}
	name := mix.Routes[0].Name
	if offers[name] != 4 || offers[name+"/id"] != 2 || offers[name+"/none"] != 2 ||
		pagers[name+"/id"] == nil || pagers[name+"/id"].LastPages != 1 ||
		pagers[name+"/none"] == nil || pagers[name+"/none"].Faults != 1 {
		t.Fatalf("value offers/outcomes differ from aggregate records: offers=%v pagers=%v", offers, pagers)
	}
}
