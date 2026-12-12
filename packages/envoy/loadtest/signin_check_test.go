package main

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// signInCheckFixtures are the capture-only scenario step's files that signin_check_test.go reads,
// each cut with the command its first lines name: its dispatch.log, signins.json and
// scenario-summary.json, and the people rows its stack's Postgres held after it.
type signInCheckFixtures struct {
	log         string
	signins     []signInRecord
	scenario    pageScenarioSummary
	scenarioAt  string
	people      map[string]*time.Time
	windowStart time.Time
}

func readSignInCheckFixtures(t *testing.T) signInCheckFixtures {
	t.Helper()
	var fx signInCheckFixtures
	fx.log = readTestdata(t, "signin-check-cookie.log")
	var signins struct {
		Signins []signInRecord `json:"signins"`
	}
	if err := json.Unmarshal([]byte(readTestdata(t, "signin-check-signins.json")), &signins); err != nil {
		t.Fatal(err)
	}
	fx.signins = signins.Signins
	fx.scenarioAt = filepath.Join("testdata", "signin-check-scenario-summary.json")
	if err := readJSONFile(fx.scenarioAt, &fx.scenario); err != nil {
		t.Fatal(err)
	}
	fx.windowStart = fx.scenario.WindowStart
	fx.people = map[string]*time.Time{}
	for _, line := range strings.Split(readTestdata(t, "signin-check-people.tsv"), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "|")
		if len(f) != 3 {
			t.Fatalf("signin-check-people.tsv: %q is not email|signed_in_at|confirmed_at", line)
		}
		if f[2] == "" {
			fx.people[f[0]] = nil
			continue
		}
		at, err := time.Parse("2006-01-02 15:04:05.999999999-07", f[2])
		if err != nil {
			t.Fatalf("signin-check-people.tsv: %v", err)
		}
		fx.people[f[0]] = &at
	}
	if len(fx.signins) == 0 || len(fx.people) != len(fx.signins) || fx.windowStart.IsZero() {
		t.Fatalf("the fixtures hold %d sign-ins, %d people rows and window start %v; want as many rows as sign-ins and a window",
			len(fx.signins), len(fx.people), fx.windowStart)
	}
	return fx
}

// signInCheckStep writes a step directory: log as its dispatch.log, a meta.json whose window_start
// is windowStart, and signins as its signins.json, which a nil signins leaves out.
func signInCheckStep(t *testing.T, log string, signins []signInRecord, windowStart time.Time) string {
	t.Helper()
	dir := t.TempDir()
	meta, err := json.Marshal(map[string]any{"window_start": windowStart})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{"dispatch.log": []byte(log), "meta.json": meta}
	if signins != nil {
		if files[signInsFile], err = json.MarshalIndent(signins, "", "  "); err != nil {
			t.Fatal(err)
		}
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// standInPeopleRows answers signin-check's read of the people rows from rows, as Postgres would: each
// login's confirmed_at, and nothing for a login rows has no row of.
func standInPeopleRows(rows map[string]*time.Time) readPeopleConfirmed {
	return func(_ context.Context, _ string, logins []string) (map[string]*time.Time, error) {
		out := map[string]*time.Time{}
		for _, login := range logins {
			if at, ok := rows[login]; ok {
				out[login] = at
			}
		}
		return out, nil
	}
}

// signInCheckResult is one signin-check run: its output, the condition each FAIL line names with
// that line, and the error it answered.
type signInCheckResult struct {
	out    string
	failed map[string]string
	err    error
}

func signInCheckOver(t *testing.T, dir, scenario string, people map[string]*time.Time) signInCheckResult {
	t.Helper()
	var out strings.Builder
	err := signInCheck([]string{"--step", dir, "--scenario", scenario}, &out, io.Discard, standInPeopleRows(people))
	r := signInCheckResult{out: out.String(), failed: map[string]string{}, err: err}
	for _, line := range strings.Split(r.out, "\n") {
		if rest, ok := strings.CutPrefix(line, "FAIL: "); ok {
			name, _, _ := strings.Cut(rest, ": ")
			r.failed[name] = line
		}
	}
	return r
}

func (r signInCheckResult) wantPass(t *testing.T) {
	t.Helper()
	if r.err != nil || len(r.failed) > 0 || !strings.Contains(r.out, "verdict: pass") {
		t.Errorf("signin-check fails (%v), want a pass:\n%s", r.err, r.out)
	}
}

// wantFail requires the run to fail on exactly the conditions of want, each FAIL line naming each
// of its mentions, and its error to name each of them.
func (r signInCheckResult) wantFail(t *testing.T, want map[string][]string) {
	t.Helper()
	if r.err == nil {
		t.Errorf("signin-check passes, want it to fail:\n%s", r.out)
	}
	for _, name := range slices.Sorted(maps.Keys(r.failed)) {
		if _, ok := want[name]; !ok {
			t.Errorf("signin-check fails on %q too, want only %v:\n%s", name, slices.Sorted(maps.Keys(want)), r.out)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		mentions := want[name]
		line, ok := r.failed[name]
		if !ok {
			t.Errorf("signin-check does not fail on %q:\n%s", name, r.out)
			continue
		}
		for _, m := range mentions {
			if !strings.Contains(line, m) {
				t.Errorf("the %q line does not name %q: %s", name, m, line)
			}
		}
		if r.err != nil && !strings.Contains(r.err.Error(), name+": ") {
			t.Errorf("the error does not name %q: %v", name, r.err)
		}
	}
}

// cookieLogLine is the first line of log that keep holds for.
func cookieLogLine(t *testing.T, log string, keep func(line string) bool) string {
	t.Helper()
	for _, line := range strings.Split(log, "\n") {
		if !strings.HasPrefix(line, "#") && keep(line) {
			return line
		}
	}
	t.Fatal("signin-check-cookie.log holds no such line")
	return ""
}

// holding is a cookieLogLine test for a line that holds each of parts.
func holding(parts ...string) func(string) bool {
	return func(line string) bool {
		for _, p := range parts {
			if !strings.Contains(line, p) {
				return false
			}
		}
		return true
	}
}

// TestSignInCheckReadsCapturedCookieRequestLines holds loadgen signin-check to the capture-only
// scenario step's dispatch.log (testdata/signin-check-cookie.log, a cut of it), its signins.json
// and scenario-summary.json, and the people rows its stack's Postgres held after it, each cut with
// the command its first lines name: the captured step passes, and each fault fails naming the
// condition it breaks and its first line or address. The stack's header fixture
// (testdata/request-lines-stack.txt), whose callers the identity header named, fails.
func TestSignInCheckReadsCapturedCookieRequestLines(t *testing.T) {
	fx := readSignInCheckFixtures(t)
	ws := fx.windowStart
	inWindow := func(line string, after time.Duration) string {
		return withFields(line, "time", ws.Add(after).UTC().Format(time.RFC3339Nano))
	}
	run := func(t *testing.T, log string, signins []signInRecord, people map[string]*time.Time) signInCheckResult {
		t.Helper()
		return signInCheckOver(t, signInCheckStep(t, log, signins, ws), fx.scenarioAt, people)
	}
	without := func(name string) []signInRecord {
		return slices.DeleteFunc(slices.Clone(fx.signins), func(s signInRecord) bool { return s.Name == name })
	}
	withPerson := func(login string, at *time.Time) map[string]*time.Time {
		people := maps.Clone(fx.people)
		people[login] = at
		return people
	}
	mapRead := cookieLogLine(t, fx.log, holding(`msg="dispatch: request" `, " caller=person-3@loadtest.test "))
	if !strings.HasPrefix(mapRead, "time=") || !strings.Contains(mapRead, " route=/api/v1/references/questions ") {
		t.Fatalf("person-3's line is no map read: %s", mapRead)
	}

	t.Run("the captured step passes", func(t *testing.T) {
		r := run(t, fx.log, fx.signins, fx.people)
		r.wantPass(t)
		if !strings.Contains(r.out, "signins.json lists 53 addresses") {
			t.Errorf("the run does not read the 53 sign-ins:\n%s", r.out)
		}
	})

	t.Run("a person signins.json does not list fails", func(t *testing.T) {
		// person-3, an original poll person, left out of signins.json.
		r := run(t, fx.log, without("person-3"), fx.people)
		r.wantFail(t, map[string][]string{"unsigned callers": {"caller=person-3@loadtest.test", "/api/v1/references/questions"}})
		// A caller no sign-in made, in a line made from person-3's.
		stranger := withFields(mapRead, "caller", "person-7@loadtest.test")
		r = run(t, fx.log+stranger+"\n", fx.signins, fx.people)
		r.wantFail(t, map[string][]string{"unsigned callers": {"caller=person-7@loadtest.test"}})
	})

	t.Run("a step with no signins.json reads it as an empty list and fails on its first person line", func(t *testing.T) {
		r := run(t, fx.log, nil, fx.people)
		r.wantFail(t, map[string][]string{"unsigned callers": {"caller=person-3@loadtest.test"}})
		if !strings.Contains(r.out, "the step has no signins.json, read as an empty list") {
			t.Errorf("the run does not say signins.json is absent:\n%s", r.out)
		}
	})

	t.Run("a 401 in the window fails", func(t *testing.T) {
		// The capture's own 401: the identity header alone, before the window, answered at /auth/whoami.
		refused := cookieLogLine(t, fx.log, holding(" route=/auth/whoami ", " status=401 "))
		r := run(t, fx.log+inWindow(refused, time.Minute)+"\n", fx.signins, fx.people)
		r.wantFail(t, map[string][]string{"401 answers": {"/auth/whoami", "status 401"}, "anonymous requests": {"/auth/whoami"}})
		// A signed-in person's read answered 401.
		r = run(t, fx.log+withFields(mapRead, "status", "401")+"\n", fx.signins, fx.people)
		r.wantFail(t, map[string][]string{"401 answers": {"caller=person-3@loadtest.test", "status 401"}})
	})

	t.Run("an anonymous request on /ws/live or a map route fails, and one on /healthz does not", func(t *testing.T) {
		socket := cookieLogLine(t, fx.log, holding(" route=/ws/live ", " caller=viewer-0@loadtest.test "))
		r := run(t, fx.log+withFields(socket, "caller_kind", "anonymous", "caller", `""`)+"\n", fx.signins, fx.people)
		r.wantFail(t, map[string][]string{"anonymous requests": {"/ws/live", "caller_kind=anonymous"}})
		r = run(t, fx.log+withFields(mapRead, "caller_kind", "anonymous", "caller", `""`)+"\n", fx.signins, fx.people)
		r.wantFail(t, map[string][]string{"anonymous requests": {"/api/v1/references/questions", "caller_kind=anonymous"}})
		healthz := withFields(mapRead, "route", "/healthz", "path", "/healthz", "caller_kind", "anonymous", "caller", `""`)
		run(t, fx.log+healthz+"\n", fx.signins, fx.people).wantPass(t)
	})

	t.Run("a sign-in in the window fails", func(t *testing.T) {
		start := cookieLogLine(t, fx.log, holding(" route=/auth/start "))
		r := run(t, fx.log+inWindow(start, time.Minute)+"\n", fx.signins, fx.people)
		r.wantFail(t, map[string][]string{"sign-in lines": {"/auth/start"}, "anonymous requests": {"/auth/start"}})
		callback := cookieLogLine(t, fx.log, holding(" route=/auth/callback ", " caller_kind=user "))
		r = run(t, fx.log+inWindow(callback, time.Minute)+"\n", fx.signins, fx.people)
		r.wantFail(t, map[string][]string{"sign-in lines": {"/auth/callback", "caller=person-seed@loadtest.test"}})
	})

	t.Run("a scenario User-Agent with no line fails", func(t *testing.T) {
		var kept []string
		for _, line := range strings.Split(fx.log, "\n") {
			if !strings.Contains(line, " user_agent=dispatch-map-scenario/client-03 ") {
				kept = append(kept, line)
			}
		}
		r := run(t, strings.Join(kept, "\n"), fx.signins, fx.people)
		r.wantFail(t, map[string][]string{"scenario clients": {"dispatch-map-scenario/client-03, which has no request line in the window"}})

		// A scenario-summary.json that does not list client-09, though its lines are in the log.
		sum := fx.scenario
		sum.Clients = sum.Clients[:9]
		b, err := json.Marshal(sum)
		if err != nil {
			t.Fatal(err)
		}
		short := writeTemp(t, "scenario-summary.json", string(b))
		r = signInCheckOver(t, signInCheckStep(t, fx.log, fx.signins, ws), short, fx.people)
		r.wantFail(t, map[string][]string{"scenario clients": {"dispatch-map-scenario/client-09, which " + short + " does not list"}})
	})

	t.Run("a membership confirmed in the window or never fails", func(t *testing.T) {
		const login = "person-3@loadtest.test"
		r := run(t, fx.log, fx.signins, withPerson(login, nil))
		r.wantFail(t, map[string][]string{"memberships": {login + ": its confirmed_at is null"}})
		late := ws.Add(time.Minute)
		r = run(t, fx.log, fx.signins, withPerson(login, &late))
		r.wantFail(t, map[string][]string{"memberships": {login + ": its confirmed_at 2026-12-12T14:56:39.188691259Z is not before the window's start"}})
		at := ws
		r = run(t, fx.log, fx.signins, withPerson(login, &at))
		r.wantFail(t, map[string][]string{"memberships": {login + ": its confirmed_at " + ws.Format(time.RFC3339Nano) + " is not before"}})
		just := ws.Add(-time.Nanosecond)
		run(t, fx.log, fx.signins, withPerson(login, &just)).wantPass(t)
		people := maps.Clone(fx.people)
		delete(people, login)
		r = run(t, fx.log, fx.signins, people)
		r.wantFail(t, map[string][]string{"memberships": {login + ": no people row"}})
	})

	t.Run("a request line in the window that does not parse fails", func(t *testing.T) {
		openQuote := cookieLogLine(t, fx.log, holding(` caller="person-seed@loadtest.test `))
		r := run(t, fx.log+inWindow(openQuote, time.Minute)+"\n", fx.signins, fx.people)
		r.wantFail(t, map[string][]string{"unparsed lines": {"field caller has an unterminated quoted value"}})
		noKind := cookieLogLine(t, fx.log, func(line string) bool {
			return strings.Contains(line, " route=/auth/callback ") && !strings.Contains(line, " caller_kind=")
		})
		r = run(t, fx.log+inWindow(noKind, time.Minute)+"\n", fx.signins, fx.people)
		r.wantFail(t, map[string][]string{"unparsed lines": {"no caller_kind"}})
		// A line cut before its elapsed_ms still names its caller, which is all signin-check reads.
		cut := cookieLogLine(t, fx.log, func(line string) bool {
			return strings.Contains(line, " route=/auth/whoami ") && strings.HasSuffix(line, " status=200")
		})
		run(t, fx.log+inWindow(cut, time.Minute)+"\n", fx.signins, fx.people).wantPass(t)
	})

	t.Run("the stack's header request lines fail", func(t *testing.T) {
		dir := signInCheckStep(t, readTestdata(t, "request-lines-stack.txt"), nil, time.Date(2026, 12, 3, 17, 0, 0, 0, time.UTC))
		r := signInCheckOver(t, dir, fx.scenarioAt, nil)
		r.wantFail(t, map[string][]string{
			"unsigned callers": {"caller=caller-a@example.test"},
			"scenario clients": {"dispatch-map-scenario/client-00, which has no request line in the window"},
		})
	})
}
