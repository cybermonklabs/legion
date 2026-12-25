package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// issueReadsFixtures is the directory of the issue-read run's committed fixtures.
const issueReadsFixtures = "testdata/issue-reads"

// The placeholders a committed file may name (the contract's table), by what they stand for.
var (
	placeholderIssue     = regexp.MustCompile(`^PRJ[A-Z]+-[0-9]+$`)
	placeholderProject   = regexp.MustCompile(`^PRJ[A-Z]+$`)
	placeholderSession   = regexp.MustCompile(`^session-[0-9]+$`)
	placeholderRef       = regexp.MustCompile(`^(doc|file)-[0-9]+(\.[a-z0-9]+)?$`)
	placeholderUUID      = regexp.MustCompile(`^00000000-0000-4000-8000-[0-9]{12}$`)
	placeholderBlock     = regexp.MustCompile(`^block-[0-9]+$`)
	placeholderUserAgent = regexp.MustCompile(`^user-agent-[0-9]+$`)
	placeholderAnyValue  = regexp.MustCompile(`^(PRJ[A-Z]+(-[0-9]+)?|session-[0-9]+|(doc|file)-[0-9]+(\.[a-z0-9]+)?|00000000-0000-4000-8000-[0-9]{12})$`)
)

// versionNumber is what a path's {number} may hold: a version's number, which names no object.
var versionNumber = regexp.MustCompile(`^[0-9]+$`)

// Anywhere in a committed file: a key is what Dispatch's keys look like (anyKey), and a uuid any
// uuid (anyUUIDPattern).
var anyKey = regexp.MustCompile(`[A-Z][A-Z0-9]*-[0-9]+`)

// copiedUnchanged is what the census's own files, copied unchanged from the census the controller
// ran, hold that the rules below would otherwise refuse, each exact text with why it names no
// production identity: census.sql's header names the issue of this tooling, which the repository's
// history names; its usage line's example keys; the nil uuid a keyset starts after; and
// census.sh's two bash expansions of an array and of its arguments.
var copiedUnchanged = map[string][]string{
	"census.sql": {"the INFRA-7290 load test", `keys='["KEY-1","KEY-2"]'`, `'00000000-0000-0000-0000-000000000000'::uuid`},
	"census.sh":  {`"${connection[@]}"`, `"$@"`},
}

// fixtureHeaderSource is the one name a fixture's header line may hold: the Dispatch document
// that holds the capture's commands.
const fixtureHeaderSource = "dispatch://INFRA-7290/artifact/commands-md"

// fieldGrammar is what each field of a redacted access line may hold: a placeholder, or a value
// that names no caller, place or object. path is judged segment by segment (pathRefusal).
var fieldGrammar = map[string]*regexp.Regexp{
	"time":           regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+Z$`),
	"level":          regexp.MustCompile(`^(DEBUG|INFO|WARN|ERROR)$`),
	"msg":            regexp.MustCompile(`^dispatch: request$`),
	"method":         regexp.MustCompile(`^[A-Z]+$`),
	"route":          regexp.MustCompile(`^(/[a-z0-9{}_.-]+)+$`),
	"caller_kind":    regexp.MustCompile(`^(user|session|token|service|broker-token|shared-token|anonymous)$`),
	"caller":         regexp.MustCompile(`^(caller-[0-9]+)?$`),
	"host":           regexp.MustCompile(`^dispatch\.example\.invalid$`),
	"address":        regexp.MustCompile(`^192\.0\.2\.[0-9]+$`),
	"peer":           regexp.MustCompile(`^192\.0\.2\.[0-9]+$`),
	"status":         regexp.MustCompile(`^[0-9]+$`),
	"elapsed_ms":     regexp.MustCompile(`^[0-9]+$`),
	"bytes":          regexp.MustCompile(`^[0-9]+$`),
	"db_ms":          regexp.MustCompile(`^[0-9]+$`),
	"db_calls":       regexp.MustCompile(`^[0-9]+$`),
	"db_wait_ms":     regexp.MustCompile(`^[0-9]+$`),
	"roster_wait_ms": regexp.MustCompile(`^[0-9]+$`),
	"read_shape":     regexp.MustCompile(`^[a-z_=;,0-9]*$`),
	"cut":            regexp.MustCompile(`^(as_of|token)$`),
	"credential":     regexp.MustCompile(`^(shared-token|token:owner-[0-9]+|service:subject-[0-9]+|broker-token:person-[0-9]+|broker-token:service:subject-[0-9]+)$`),
}

// fieldRefusal says why one field of a redacted line holds more than a placeholder, "" when it
// does not.
func fieldRefusal(l accessLine, f accessField) string {
	switch f.key {
	case "path":
		return pathRefusal(l.get("route"), f.value)
	case "user_agent":
		if f.value == "" || placeholderUserAgent.MatchString(f.value) {
			return ""
		}
		name, version, ok := strings.Cut(f.value, "/")
		if ok && keptUserAgentProducts[name] && userAgentVersion.MatchString(version) {
			return ""
		}
		return "user_agent holds more than a program and its version"
	}
	grammar, ok := fieldGrammar[f.key]
	if !ok {
		return "a field no fixture may hold: " + f.key
	}
	if !grammar.MatchString(f.value) {
		return f.key + " holds a value outside its placeholders"
	}
	return ""
}

// pathRefusal says why a path holds more than its route's literals and placeholders.
func pathRefusal(route, escaped string) string {
	rs := strings.Split(strings.Trim(route, "/"), "/")
	ps := strings.Split(strings.Trim(escaped, "/"), "/")
	if len(rs) != len(ps) {
		return "path does not align with its route"
	}
	for i, r := range rs {
		seg, err := url.PathUnescape(ps[i])
		if err != nil {
			return "path holds a segment that does not decode"
		}
		prev := ""
		if i > 0 {
			prev = rs[i-1]
		}
		var grammar *regexp.Regexp
		switch {
		case !strings.HasPrefix(r, "{"):
			if seg != r {
				return "path does not align with its route"
			}
			continue
		case r == "{key}" && prev == "issues":
			grammar = placeholderIssue
		case r == "{key}" && prev == "projects":
			grammar = placeholderProject
		case r == "{session_id}":
			grammar = placeholderSession
		case r == "{slug}":
			grammar = placeholderRef
		case r == "{id}":
			grammar = placeholderUUID
		case r == "{number}":
			grammar = versionNumber
		case r == "{block_id}":
			grammar = placeholderBlock
		default:
			return "path holds a wildcard no fixture may hold: " + r
		}
		if !grammar.MatchString(seg) {
			return "path segment " + r + " holds a value outside its placeholders"
		}
	}
	return ""
}

// lineRefusals is every field of a redacted line that holds more than a placeholder.
func lineRefusals(l accessLine) []string {
	var out []string
	for _, f := range l.fields {
		if why := fieldRefusal(l, f); why != "" {
			out = append(out, why)
		}
	}
	return out
}

// textRefusals is every way text holds a name: an @, a key that is no placeholder, a uuid that is
// no placeholder uuid.
func textRefusals(text string) []string {
	var out []string
	if strings.Contains(text, "@") {
		out = append(out, "an @")
	}
	for _, key := range anyKey.FindAllString(text, -1) {
		if !placeholderIssue.MatchString(key) {
			out = append(out, "a key that is no placeholder ("+strings.Repeat("X", len(key))+")")
		}
	}
	for _, id := range anyUUIDPattern.FindAllString(text, -1) {
		if !placeholderUUID.MatchString(id) {
			out = append(out, "a uuid that is no placeholder")
		}
	}
	return out
}

// censusIdentityMembers are the members of a census line that name an issue, a project, a session,
// a document or an artifact.
var censusIdentityMembers = map[string]bool{
	"key": true, "owner": true, "owner_key": true, "project": true, "project_key": true, "session": true,
	"ref": true, "slug": true, "filename": true, "id": true, "segment": true,
}

// jsonTypeNames are the values an actor's signature gives a member (the facts contract,
// dispatch://INFRA-7290/artifact/facts-contract-md, §1): a
// JSON type name names nothing, so an identity member that holds one (a signature's id, owner or
// act.session) names no identity.
var jsonTypeNames = map[string]bool{"string": true, "number": true, "boolean": true, "null": true}

// jsonRefusals is every identity member of a decoded JSON value that holds no placeholder and no
// JSON type name.
func jsonRefusals(v any, member string) []string {
	var out []string
	switch x := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(x)) {
			out = append(out, jsonRefusals(x[k], k)...)
		}
	case []any:
		for _, e := range x {
			out = append(out, jsonRefusals(e, member)...)
		}
	case string:
		if censusIdentityMembers[member] && !placeholderAnyValue.MatchString(x) && !jsonTypeNames[x] {
			out = append(out, member+" holds a value outside the placeholders")
		}
	}
	return out
}

// TestTheFixturesHoldNoProductionIdentity holds the redaction of the issue-read run (plan task 6
// step 1) and every committed file it made. A session line under a token names an identity in its
// caller (the session) and another in its credential (the token's owner or subject), besides its
// host, address, peer, user agent and path: the redaction leaves only placeholders, each identity
// its own number. And every file under testdata/issue-reads holds no @, no key that is no
// placeholder, no uuid but the placeholder uuids, and, line by line and member by member, no field
// value outside the placeholders.
func TestTheFixturesHoldNoProductionIdentity(t *testing.T) {
	t.Run("redaction", func(t *testing.T) {
		names := []string{"someone@example.com", "0f0e0d0c-0b0a-4909-8807-060504030201", "ZZTOP-418", "ZZTOP", "design-notes-md", "Design Notes.md", "proxy.corp.example", "10.9.8.7", "10.9.8.6", "laptop of someone", "a7f00000-1111-4222-8333-444455556666", "robot-subject"}
		for _, row := range []struct {
			name, route, path, credential, wantCredential string
		}{
			{"a session's file under a personal token", "/api/v1/agents/{session_id}/artifacts/{slug}", "/api/v1/agents/0f0e0d0c-0b0a-4909-8807-060504030201/artifacts/design-notes-md", "token:someone@example.com", "token:owner-2"},
			{"an issue's document by filename under a service token", "/api/v1/issues/{key}/artifacts/{slug}", "/api/v1/issues/ZZTOP-418/artifacts/Design%20Notes.md", "service:robot-subject", "service:subject-2"},
			{"an artifact's version under a broker token", "/api/v1/artifacts/{id}/versions/{number}", "/api/v1/artifacts/a7f00000-1111-4222-8333-444455556666/versions/3", "broker-token:someone@example.com", "broker-token:person-2"},
			{"a project's list under a broker token of a service", "/api/v1/projects/{key}/artifacts", "/api/v1/projects/ZZTOP/artifacts", "broker-token:service:robot-subject", "broker-token:service:subject-2"},
		} {
			t.Run(row.name, func(t *testing.T) {
				raw := `time=2026-12-01T06:00:43.859Z level=INFO msg="dispatch: request" method=GET route=` + row.route +
					` path=` + row.path + ` caller_kind=session caller=0f0e0d0c-0b0a-4909-8807-060504030201 host=proxy.corp.example address=10.9.8.7 peer=10.9.8.6` +
					` user_agent="omp/18.16.0 (laptop of someone)" status=200 elapsed_ms=4 bytes=731 db_ms=3 db_calls=4 db_wait_ms=0 roster_wait_ms=0 credential=` + row.credential
				l, err := parseAccessLine(raw)
				if err != nil {
					t.Fatal(err)
				}
				p := newPlaceholders(nil)
				redacted, err := p.redactLine(l)
				if err != nil {
					t.Fatal(err)
				}
				text := redacted.String()
				for _, why := range append(lineRefusals(redacted), textRefusals(text)...) {
					t.Errorf("the redacted line holds %s: %s", why, text)
				}
				for _, name := range names {
					if strings.Contains(text, name) || strings.Contains(text, url.PathEscape(name)) {
						t.Errorf("the redacted line still names %q: %s", name, text)
					}
				}
				if got := redacted.get("credential"); got != row.wantCredential {
					t.Errorf("credential = %q, want %q: the token's owner is a second identity after the caller", got, row.wantCredential)
				}
				if got := redacted.get("caller"); got != "caller-1" {
					t.Errorf("caller = %q, want caller-1", got)
				}
			})
		}
	})

	t.Run("files", func(t *testing.T) {
		entries, err := os.ReadDir(issueReadsFixtures)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) == 0 {
			t.Fatal("no committed fixture to judge")
		}
		for _, e := range entries {
			name := e.Name()
			t.Run(name, func(t *testing.T) {
				b, err := os.ReadFile(filepath.Join(issueReadsFixtures, name))
				if err != nil {
					t.Fatal(err)
				}
				text := string(b)
				for _, allowed := range copiedUnchanged[name] {
					if !strings.Contains(text, allowed) {
						t.Errorf("%s no longer holds %q, which this test allows it: drop it from copiedUnchanged", name, allowed)
					}
					text = strings.ReplaceAll(text, allowed, "")
				}
				for n, line := range strings.Split(text, "\n") {
					if strings.HasPrefix(line, "#") && strings.HasSuffix(name, ".log") {
						line = strings.ReplaceAll(line, fixtureHeaderSource, "")
					}
					for _, why := range textRefusals(line) {
						t.Errorf("%s line %d holds %s", name, n+1, why)
					}
					if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
						continue
					}
					switch filepath.Ext(name) {
					case ".log":
						l, err := parseAccessLine(line)
						if err != nil {
							t.Errorf("%s line %d: %v", name, n+1, err)
							continue
						}
						for _, why := range lineRefusals(l) {
							t.Errorf("%s line %d: %s", name, n+1, why)
						}
					case ".jsonl":
						var v any
						if err := json.Unmarshal([]byte(line), &v); err != nil {
							t.Errorf("%s line %d: %v", name, n+1, err)
							continue
						}
						for _, why := range jsonRefusals(v, "") {
							t.Errorf("%s line %d: %s", name, n+1, why)
						}
					}
				}
				// A JSON fixture (an answer's fixture, formatted over many lines) is judged whole.
				if filepath.Ext(name) == ".json" {
					var v any
					if err := json.Unmarshal(b, &v); err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					for _, why := range jsonRefusals(v, "") {
						t.Errorf("%s: %s", name, why)
					}
				}
			})
		}
	})
}

// sourceOf is the capture's source a production line came from: the 5xx scan for a 5xx line, the
// slow scan for a line of 1 s or more, the sample for any other.
func sourceOf(t *testing.T, l accessLine) string {
	t.Helper()
	elapsed, err := l.intField("elapsed_ms")
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case status5xx.MatchString(l.get("status")):
		return source5xx
	case elapsed >= slowElapsedMs:
		return sourceSlow
	}
	return sourceSample
}

// fixtureLine is the first line of a fixture whose route and path are these.
func fixtureLine(t *testing.T, lines []accessLine, route, path string) accessLine {
	t.Helper()
	for _, l := range lines {
		if l.get("route") == route && l.get("path") == path {
			return l
		}
	}
	t.Fatalf("no fixture line of %s at %s", route, path)
	return accessLine{}
}

// withPath is a copy of a fixture line read at another path of its route, and with another
// status where status is not "": a row the fixture holds no line of, made from a line it does.
func withPath(l accessLine, path, status string) accessLine {
	c := l.clone()
	c.set("path", path)
	if status != "" {
		c.set("status", status)
	}
	return c
}

// withRoute is a copy of a fixture line read on another route at path: a line of a route the
// fixture holds no line of, made from a line of a route that reads the same target.
func withRoute(l accessLine, route, path string) accessLine {
	c := withPath(l, path, "")
	c.set("route", route)
	return c
}

// The newest window of TestTheRatesReachEachSeededTarget: one minute, so a few lines give a
// route a rate over the floor or under it.
var (
	ratesRecentFrom = time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC)
	ratesRecentTo   = ratesRecentFrom.Add(time.Minute)
)

// buildRates builds the rates of lines over census, each line at the weight of the source it
// came from, with no published count to hold a route to (the fixture is a few lines of the day),
// and, where recent holds any, the newest window's lines, each weighing 1.
func buildRates(t *testing.T, census *issueCensus, shapes *shapesCensus, lines, recent []accessLine) (*placeholders, issueReadsWorkload, error) {
	t.Helper()
	ph := newPlaceholders(census)
	b := newRatesBuild(census, ph)
	b.published, b.shapes = nil, shapes
	for _, l := range lines {
		source := sourceOf(t, l)
		weight, err := lineWeight(l, source)
		if err != nil {
			t.Fatal(err)
		}
		if err := b.add(l, weight, source); err != nil {
			return ph, issueReadsWorkload{}, err
		}
	}
	if len(recent) > 0 {
		b.withRecent(ratesRecentFrom, ratesRecentTo)
		for _, l := range recent {
			weight, err := lineWeight(l, sourceRecent)
			if err != nil {
				t.Fatal(err)
			}
			if err := b.recent.add(l, weight, sourceRecent); err != nil {
				return ph, issueReadsWorkload{}, err
			}
		}
	}
	w, _, err := b.finish(10, time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC), cohortInput{})
	return ph, w, err
}

// TestTheRatesReachEachSeededTarget holds the rates' build (plan task 6 step 1, P3, P10) over the
// committed production lines and a census of their placeholders: each line of each document
// target kind (an owner's list, an owner and a slug, a filename, an artifact id, and a version
// number), for an issue, a project and a session owner, reaches the one target the census names
// for it, at its line's weight. A filename line of an issue's or a project's document is a target
// apart from a slug line of the same document; a session's line reaches its file by slug, and a
// session line whose segment is a filename, which loadAgentArtifact does not read, is a recorded
// miss, a variant of its own at its line's weight expected to answer 404, apart from the file's
// reads; a v2 project list line and a v2 issue read line, whose queries the log hid, are
// hidden-query traffic of their target; and a line whose target the census lacks stops the build,
// naming the target, rather than being dropped. The fixture holds no slug line of the project
// document it holds filename lines of, no filename line of an issue's document and no session
// line of a filename, so those rows read a fixture line at another path of its route (withPath).
//
// A route the baseline day holds no line of takes its count over the newest window, every line
// weighing 1, at ten times its count over the window's length (the architect's decision,
// dispatch://INFRA-7290/comment/c381be50-c52c-4d97-a92b-76077602e951): the v2 row, at a rate over
// the floor of 600 requests in 30 minutes, keeps its rate; the v1 project text read, under it, is
// raised to the floor; a newest line of a route the day holds lines of counts for nothing; and an
// agent route neither window holds a line of, the v2 session list, takes the floor over every
// session the census names. A project document route whose newest-window lines are all misses,
// the v1 project version read, takes the floor over the census's project documents at their
// newest version, and its miss keeps its own newest-window rate.
func TestTheRatesReachEachSeededTarget(t *testing.T) {
	shapes, census, err := readShapesCensus([]string{filepath.Join(issueReadsFixtures, "census-sample.jsonl")})
	if err != nil {
		t.Fatal(err)
	}
	lines, err := readAccessLines(filepath.Join(issueReadsFixtures, "rates-lines.log"))
	if err != nil {
		t.Fatal(err)
	}
	production, err := readAccessLines(filepath.Join(issueReadsFixtures, "access-production.log"))
	if err != nil {
		t.Fatal(err)
	}
	const (
		issueRow   = "/api/v1/issues/{key}/artifacts/{slug}"
		projectRow = "/api/v1/projects/{key}/artifacts/{slug}"
		sessionRow = "/api/v1/agents/{session_id}/artifacts/{slug}"
	)
	derived := []accessLine{
		withPath(fixtureLine(t, lines, issueRow, "/api/v1/issues/PRJC-2/artifacts/doc-18"), "/api/v1/issues/PRJC-2/artifacts/doc-18.md", ""),
		withPath(fixtureLine(t, lines, projectRow, "/api/v1/projects/PRJC/artifacts/doc-24.md"), "/api/v1/projects/PRJC/artifacts/doc-24", ""),
		withPath(fixtureLine(t, lines, sessionRow, "/api/v1/agents/session-3/artifacts/file-1"), "/api/v1/agents/session-3/artifacts/file-1.png", "404"),
		fixtureLine(t, production, "/api/v2/issues/{key}", "/api/v2/issues/PRJB-6"),
	}
	artifactLine := fixtureLine(t, lines, "/api/v1/artifacts/{id}", "/api/v1/artifacts/"+fmt.Sprintf(placeholderUUIDForm, 2))
	v2Row := withRoute(artifactLine, "/api/v2/artifacts/{id}", "/api/v2/artifacts/"+fmt.Sprintf(placeholderUUIDForm, 2))
	recent := []accessLine{
		v2Row, v2Row, v2Row,
		withRoute(artifactLine, "/api/v1/projects/{key}/artifacts/{slug}/text", "/api/v1/projects/PRJC/artifacts/doc-24/text"),
		withPath(artifactLine, "/api/v1/artifacts/"+fmt.Sprintf(placeholderUUIDForm, 3), ""),
		withPath(withRoute(artifactLine, "/api/v1/projects/{key}/artifacts/{slug}/versions/{number}", "/api/v1/projects/PRJB/artifacts/doc-26.md/versions/1"),
			"/api/v1/projects/PRJB/artifacts/doc-26.md/versions/1", "404"),
	}
	ph, w, err := buildRates(t, census, shapes, append(slices.Clone(lines), derived...), recent)
	if err != nil {
		t.Fatal(err)
	}
	// The census's names are the fixtures' placeholders, and the build names each by the
	// placeholder it gives it in turn, as it names a production key: these read that map.
	issue := func(key string) readTarget { return readTarget{Issue: ph.Issues[key]} }
	owner := func(kind, key string) readTarget {
		return readTarget{OwnerKind: kind, Owner: ph.ownerPlaceholder(ownerRef{ownerKind: kind, owner: key})}
	}
	byID := func(n int) artifactPlaceholder { return ph.Artifacts[fmt.Sprintf(placeholderUUIDForm, n)] }
	ref := func(kind, key string, n int, spelling string, number int) readTarget {
		r := owner(kind, key)
		r.Ref, r.Spelling, r.Number = byID(n).Name, spelling, number
		if spelling == "filename" {
			r.Ref = byID(n).Filename
		}
		return r
	}
	artifact := func(n, number int) readTarget { return readTarget{Artifact: byID(n).Name, Number: number} }
	missed := owner("project", "PRJB")
	missed.Ref, missed.Spelling = ph.Refs["project/PRJB/doc-26.md"], "filename"
	missedVersion := missed
	missedVersion.Number = 1
	type want struct {
		target readTarget
		weight float64
	}
	// The newest window's rate is ten times its count over its minute; the floor's, 600 requests
	// in 30 minutes.
	recentRate := func(lines float64) float64 { return 10 * lines / ratesRecentTo.Sub(ratesRecentFrom).Seconds() }
	floorRate := float64(routeFloorRequests) / cohortWindow.Seconds()
	if recentRate(3) <= floorRate || recentRate(1) >= floorRate {
		t.Fatalf("the newest window's rows need 3 lines over the floor and 1 under it: %g and %g against %g", recentRate(3), recentRate(1), floorRate)
	}
	rows := []struct {
		variant string
		status  int
		hidden  bool
		want    []want
		// window is where the count was read, the baseline day where it is ""; rate the rate it
		// gives, ten times the weights over the day where it is 0; floored whether it was raised.
		window  string
		rate    float64
		floored bool
	}{
		{variant: "v1-issue-artifacts", status: 200, hidden: true, want: []want{{owner("issue", "PRJA-1"), 180}, {owner("issue", "PRJA-2"), 180}}},
		{variant: "v1-project-artifacts", status: 200, hidden: true, want: []want{{owner("project", "PRJB"), 2}}},
		{variant: "v1-session-artifacts", status: 200, want: []want{{owner("session", "session-1"), 180}, {owner("session", "session-2"), 180}}},
		{variant: "v2-issue-artifacts", status: 200, hidden: true, want: []want{{owner("issue", "PRJB-1"), 360}}},
		{variant: "v2-project-artifacts", status: 200, hidden: true, want: []want{{owner("project", "PRJB"), 360}}},
		{variant: "v1-issue-artifact", status: 200, hidden: true, want: []want{{ref("issue", "PRJC-1", 17, "slug", 0), 180}, {ref("issue", "PRJC-2", 18, "slug", 0), 180}, {ref("issue", "PRJC-2", 18, "filename", 0), 180}}},
		{variant: "v1-project-artifact", status: 200, hidden: true, want: []want{{ref("project", "PRJC", 24, "filename", 0), 360}, {ref("project", "PRJB", 4, "slug", 0), 180}, {ref("project", "PRJC", 24, "slug", 0), 180}}},
		{variant: "v1-project-artifact-miss", status: 404, want: []want{{missed, 180}}},
		{variant: "v1-session-artifact", status: 200, hidden: true, want: []want{{ref("session", "session-3", 1, "slug", 0), 180}}},
		{variant: "v1-session-artifact-miss", status: 404, want: []want{{ref("session", "session-3", 1, "filename", 0), 180}}},
		{variant: "v1-session-artifact-version", status: 200, hidden: true, want: []want{{ref("session", "session-3", 1, "slug", 1), 180}}},
		{variant: "v1-issue-artifact-text", status: 200, hidden: true, want: []want{{ref("issue", "PRJE-1", 21, "slug", 0), 180}, {ref("issue", "PRJE-2", 22, "slug", 0), 180}}},
		{variant: "v1-issue-artifact-version", status: 200, hidden: true, want: []want{{ref("issue", "PRJC-1", 17, "slug", 1), 180}, {ref("issue", "PRJC-2", 23, "slug", 27), 180}}},
		{variant: "v1-artifact", status: 200, hidden: true, want: []want{{artifact(2, 0), 180}, {artifact(3, 0), 180}}},
		{variant: "v1-artifact-text", status: 200, hidden: true, want: []want{{artifact(2, 0), 180}, {artifact(11, 0), 180}}},
		{variant: "v1-artifact-version", status: 200, hidden: true, want: []want{{artifact(12, 6), 180}, {artifact(12, 7), 180}}},
		{variant: "v2-artifact-versions", status: 200, hidden: true, want: []want{{artifact(14, 0), 180}, {artifact(16, 0), 180}}},
		{variant: "v2-artifact-version", status: 200, hidden: true, want: []want{{artifact(14, 24), 180}, {artifact(16, 35), 180}}},
		{variant: "v2-issue-read", status: 200, hidden: true, want: []want{{issue("PRJB-6"), 180}}},
		{variant: "v2-artifact", status: 200, hidden: true, want: []want{{artifact(2, 0), 3}}, window: windowRecent, rate: recentRate(3)},
		{variant: "v1-project-artifact-text", status: 200, hidden: true, want: []want{{ref("project", "PRJC", 24, "slug", 0), 1}}, window: windowRecent, rate: floorRate, floored: true},
		{variant: "v2-session-artifacts", status: 200, hidden: true, want: []want{{owner("session", "session-1"), 1}, {owner("session", "session-2"), 1}, {owner("session", "session-3"), 1}},
			window: windowCensus, rate: floorRate, floored: true},
		{variant: "v1-project-artifact-version", status: 200, hidden: true, want: []want{{ref("project", "PRJB", 3, "slug", 2), 1}, {ref("project", "PRJB", 4, "slug", 9), 1},
			{ref("project", "PRJB", 16, "slug", 40), 1}, {ref("project", "PRJC", 24, "slug", 3), 1}}, window: windowCensusMisses, rate: floorRate, floored: true},
		{variant: "v1-project-artifact-version-miss", status: 404, want: []want{{missedVersion, 1}}, window: windowRecent, rate: recentRate(1)},
	}
	variants := map[string]workloadVariant{}
	for _, v := range w.Variants {
		variants[v.Name] = v
	}
	judged := map[string]bool{}
	for _, row := range rows {
		judged[row.variant] = true
		t.Run(row.variant, func(t *testing.T) {
			v, ok := variants[row.variant]
			if !ok {
				t.Fatalf("the workload holds no variant %s", row.variant)
			}
			if v.ExpectedStatus != row.status || v.HiddenQuery != row.hidden {
				t.Errorf("expected status %d, hidden query %t; want %d, %t", v.ExpectedStatus, v.HiddenQuery, row.status, row.hidden)
			}
			got := map[string]float64{}
			total := 0.0
			for _, tw := range v.Weights {
				got[targetText(tw.Target)] += tw.Weight
				total += tw.Weight
			}
			wanted := map[string]float64{}
			for _, wt := range row.want {
				wanted[targetText(wt.target)] += wt.weight
			}
			if !maps.Equal(got, wanted) {
				t.Errorf("weights by target:\n got %v\nwant %v", got, wanted)
			}
			rate := 10 * total / 86400
			if row.rate != 0 {
				rate = row.rate
			}
			if math.Abs(v.RatePerSecond-rate) > 1e-9 {
				t.Errorf("rate %g/s of weights %g, want %g/s", v.RatePerSecond, total, rate)
			}
			window := cmp.Or(row.window, windowBaseline)
			if v.Count == nil || v.Count.Window != window || v.Count.Floored != row.floored {
				t.Errorf("count %+v, want the window %q, floored %t", v.Count, window, row.floored)
			}
			if row.hidden && len(v.Forms) < 2 {
				t.Errorf("a hidden-query variant with forms %q: the dry pass has no form to choose between", v.Forms)
			}
		})
	}
	t.Run("no other variant takes a line", func(t *testing.T) {
		for _, v := range w.Variants {
			if !judged[v.Name] && len(v.Weights) > 0 {
				t.Errorf("%s takes %d targets the fixture's lines should not reach", v.Name, len(v.Weights))
			}
		}
	})
	t.Run("a line whose target the census lacks stops the build", func(t *testing.T) {
		lacking := withPath(fixtureLine(t, lines, "/api/v1/issues/{key}/artifacts", "/api/v1/issues/PRJA-1/artifacts"), "/api/v1/issues/PRJZ-1/artifacts", "")
		_, _, err := buildRates(t, census, shapes, append(slices.Clone(lines), lacking), nil)
		if err == nil || !strings.Contains(err.Error(), "the census holds no issue PRJZ-1") {
			t.Fatalf("build = %v, want the refusal naming PRJZ-1", err)
		}
	})
}

// driverTargets is the targets file of TestTheDriverSpreadsEachVariantByItsWeights: one file of
// three versions, newest 5, seeded at its own stack id.
var driverTargets = issueReadsTargets{Artifacts: map[string]seededArtifact{
	"file-4": {ID: "11111111-2222-4333-8444-555555555555", OwnerKind: "issue", Owner: "PRJA-1", Slug: "file-4", Filename: "file-4.pdf", Newest: 5, Kind: "file"},
}}

// TestTheDriverSpreadsEachVariantByItsWeights holds the driver's draw of each request's target
// (plan task 6 step 3): over the planned schedule of a seeded random source, each target of each
// variant takes its weight's share of the variant's requests within 2%, and each request's path
// names the target its weight is for. Rows: issues; projects' and sessions' lists; one issue
// document and one project document each read by its slug and by its filename at different
// weights, each path naming its spelling; a session's files read by their slugs; and two older
// versions of one file, of different byte sizes in the census, at different weights, each path
// naming its number. The v1 issue read is a hidden-query variant, sent in each target's form.
func TestTheDriverSpreadsEachVariantByItsWeights(t *testing.T) {
	weights := func(pairs ...any) []targetWeight {
		var out []targetWeight
		for i := 0; i < len(pairs); i += 2 {
			out = append(out, targetWeight{Target: pairs[i].(readTarget), Weight: pairs[i+1].(float64)})
		}
		return out
	}
	variant := func(name, path, kind string, ws []targetWeight) workloadVariant {
		return workloadVariant{Name: name, Method: "GET", Path: path, TargetKind: kind, Credential: credentialAgent,
			UserAgent: issueReadsAgentProduct + "/" + name, RatePerSecond: 1000, ExpectedStatus: 200, Weights: ws}
	}
	issueRead := variant("v1-issue-read", "/api/v1/issues/{key}", targetIssue, weights(
		readTarget{Issue: "PRJA-1"}, 5.0, readTarget{Issue: "PRJA-2"}, 3.0, readTarget{Issue: "PRJB-1"}, 2.0))
	issueRead.HiddenQuery, issueRead.Forms = true, []string{"", "as_of=" + cutPlaceholder}
	w := issueReadsWorkload{Variants: []workloadVariant{
		issueRead,
		variant("v1-project-artifacts", "/api/v1/projects/{project}/artifacts", targetOwnerList, weights(
			readTarget{OwnerKind: "project", Owner: "PRJA"}, 3.0, readTarget{OwnerKind: "project", Owner: "PRJB"}, 1.0)),
		variant("v1-session-artifacts", "/api/v1/agents/{session}/artifacts", targetOwnerList, weights(
			readTarget{OwnerKind: "session", Owner: "session-1"}, 1.0, readTarget{OwnerKind: "session", Owner: "session-2"}, 1.0)),
		variant("v1-issue-artifact", "/api/v1/issues/{key}/artifacts/{doc}", targetOwnerRef, weights(
			readTarget{OwnerKind: "issue", Owner: "PRJA-1", Ref: "doc-1", Spelling: "slug"}, 7.0,
			readTarget{OwnerKind: "issue", Owner: "PRJA-1", Ref: "doc-1.md", Spelling: "filename"}, 3.0)),
		variant("v1-project-artifact", "/api/v1/projects/{project}/artifacts/{doc}", targetOwnerRef, weights(
			readTarget{OwnerKind: "project", Owner: "PRJB", Ref: "doc-2", Spelling: "slug"}, 2.0,
			readTarget{OwnerKind: "project", Owner: "PRJB", Ref: "doc-2.md", Spelling: "filename"}, 6.0)),
		variant("v1-session-artifact", "/api/v1/agents/{session}/artifacts/{doc}", targetOwnerRef, weights(
			readTarget{OwnerKind: "session", Owner: "session-1", Ref: "file-3", Spelling: "slug"}, 4.0,
			readTarget{OwnerKind: "session", Owner: "session-1", Ref: "file-5", Spelling: "slug"}, 1.0)),
		variant("v1-artifact-version", "/api/v1/artifacts/{id}/versions/{number}", targetArtifact, weights(
			readTarget{Artifact: "file-4", Number: 2}, 5.0, readTarget{Artifact: "file-4", Number: 3}, 2.0)),
	}, Cohort: []string{"PRJA-1", "PRJC-9"}}
	forms := issueReadsForms{Choices: []formChoice{
		{Variant: "v1-issue-read", Target: readTarget{Issue: "PRJA-1"}, Query: "as_of=2026-12-01T00:00:00Z"},
		{Variant: "v1-issue-read", Target: readTarget{Issue: "PRJA-2"}, Query: ""},
		{Variant: "v1-issue-read", Target: readTarget{Issue: "PRJB-1"}, Query: ""},
	}}
	// The path each weight's target is sent to, in the variants' order and their weights' order.
	wantPaths := [][]string{
		{"/api/v1/issues/PRJA-1?as_of=2026-12-01T00:00:00Z", "/api/v1/issues/PRJA-2", "/api/v1/issues/PRJB-1"},
		{"/api/v1/projects/PRJA/artifacts", "/api/v1/projects/PRJB/artifacts"},
		{"/api/v1/agents/session-1/artifacts", "/api/v1/agents/session-2/artifacts"},
		{"/api/v1/issues/PRJA-1/artifacts/doc-1", "/api/v1/issues/PRJA-1/artifacts/doc-1.md"},
		{"/api/v1/projects/PRJB/artifacts/doc-2", "/api/v1/projects/PRJB/artifacts/doc-2.md"},
		{"/api/v1/agents/session-1/artifacts/file-3", "/api/v1/agents/session-1/artifacts/file-5"},
		{"/api/v1/artifacts/11111111-2222-4333-8444-555555555555/versions/2", "/api/v1/artifacts/11111111-2222-4333-8444-555555555555/versions/3"},
	}
	variants, err := prepareIssueReads(w, driverTargets, forms, buildHead)
	if err != nil {
		t.Fatal(err)
	}
	plans := planIssueReads(variants, 20261203, 300*time.Second)
	for i, v := range variants {
		t.Run(v.Name, func(t *testing.T) {
			if !slices.Equal(v.requests, wantPaths[i]) {
				t.Fatalf("requests = %q, want %q", v.requests, wantPaths[i])
			}
			picks := make([]int, len(v.requests))
			for _, a := range plans[i] {
				picks[a.target]++
			}
			if len(plans[i]) < 250000 {
				t.Fatalf("%d arrivals planned at 1,000/s over 300 s", len(plans[i]))
			}
			total := 0.0
			for _, tw := range v.Weights {
				total += tw.Weight
			}
			for j, tw := range v.Weights {
				want := tw.Weight / total
				got := float64(picks[j]) / float64(len(plans[i]))
				if math.Abs(got/want-1) > 0.02 {
					t.Errorf("%s took %.4f of the requests, want its weight's %.4f within 2%%", v.requests[j], got, want)
				}
			}
		})
	}
	t.Run("a hidden-query target with no chosen form is refused", func(t *testing.T) {
		_, err := prepareIssueReads(w, driverTargets, issueReadsForms{Choices: forms.Choices[1:]}, buildHead)
		if err == nil || !strings.Contains(err.Error(), "forms.json chose no form") {
			t.Fatalf("prepareIssueReads = %v, want a refusal naming the target forms.json chose no form for", err)
		}
	})
	t.Run("an artifact targets.json does not hold is refused", func(t *testing.T) {
		_, err := prepareIssueReads(w, issueReadsTargets{}, forms, buildHead)
		if err == nil || !strings.Contains(err.Error(), "targets.json holds no artifact file-4") {
			t.Fatalf("prepareIssueReads = %v, want a refusal naming file-4", err)
		}
	})
	t.Run("a cohort issue planned fewer than 30 v1 issue reads is named", func(t *testing.T) {
		short := cohortShortfall(w, variants, plans)
		if !slices.Equal(short, []string{"PRJC-9: 0"}) {
			t.Fatalf("cohortShortfall = %q, want only PRJC-9, which no target of the v1 issue read names", short)
		}
	})
	t.Run("a cohort issue's planned parts are those due before the window's end", func(t *testing.T) {
		split := driverVariant{workloadVariant: workloadVariant{CallerForms: v1IssueReadCallerForms}, cohortOf: []int{0, 0, 1}, parts: []string{partCut, partPresent, partCut}}
		plan := [][]plannedArrival{{{at: 0, target: 1}, {at: time.Second, target: 0}, {at: 2 * time.Second, target: 2}, {at: 3 * time.Second, target: 1}, {at: 3 * time.Second, target: 0}}}
		for _, row := range []struct {
			window time.Duration
			want   map[string]int
		}{{4 * time.Second, map[string]int{partCut: 2, partPresent: 2}}, {3 * time.Second, map[string]int{partCut: 1, partPresent: 1}}, {time.Second, map[string]int{partCut: 0, partPresent: 1}}} {
			if got := plannedParts([]driverVariant{split}, plan, 0, row.window); !maps.Equal(got, row.want) {
				t.Errorf("planned parts of a window of %s = %v, want %v", row.window, got, row.want)
			}
		}
	})
	t.Run("each caller of the v1 issue read sends its own query, a page's at the present alone and every other caller's half at a cut", func(t *testing.T) {
		callers := issueRead
		callers.CallerForms = v1IssueReadCallerForms
		callers.Weights = []targetWeight{
			{Target: readTarget{Issue: "PRJA-1"}, Weight: 6, Callers: map[string]float64{callerTodaysPage: 0.25, callerNewPage: 0.25, callerDispatch: 0.5}},
			{Target: readTarget{Issue: "PRJB-1"}, Weight: 2, Callers: map[string]float64{callerOther: 1}},
		}
		measured := func(issue, cut string) formsTarget {
			return formsTarget{Variant: "v1-issue-read", Target: readTarget{Issue: issue}, Forms: []formMeasurement{
				{Candidate: ""}, {Candidate: "as_of=" + cutPlaceholder, Query: "as_of=" + cut}}}
		}
		split := forms
		split.Targets = []formsTarget{measured("PRJA-1", "2026-12-01T00:00:00Z"), measured("PRJB-1", "2026-12-02T00:00:00Z")}
		for _, build := range []struct {
			build string
			want  []string
		}{
			{buildHead, []string{
				"/api/v1/issues/PRJA-1?as_of=2026-12-01T00:00:00Z&referenced_by_count=none",
				"/api/v1/issues/PRJA-1?referenced_by_count=none",
				"/api/v1/issues/PRJA-1?referenced_by_count=stored",
				"/api/v1/issues/PRJA-1?artifacts=documents&referenced_by_count=stored_or_live&versions=latest",
				"/api/v1/issues/PRJB-1?as_of=2026-12-02T00:00:00Z",
				"/api/v1/issues/PRJB-1"}},
			{buildBase, []string{
				"/api/v1/issues/PRJA-1?as_of=2026-12-01T00:00:00Z&referenced_by_count=none",
				"/api/v1/issues/PRJA-1?referenced_by_count=none",
				"/api/v1/issues/PRJA-1",
				"/api/v1/issues/PRJA-1?artifacts=documents&versions=latest",
				"/api/v1/issues/PRJB-1?as_of=2026-12-02T00:00:00Z",
				"/api/v1/issues/PRJB-1"}},
		} {
			prepared, err := prepareIssueReads(issueReadsWorkload{Variants: []workloadVariant{callers}, Cohort: w.Cohort}, driverTargets, split, build.build)
			if err != nil {
				t.Fatal(err)
			}
			v := prepared[0]
			if !slices.Equal(v.requests, build.want) {
				t.Fatalf("at the %s the requests are %q, want %q", build.build, v.requests, build.want)
			}
			// PRJA-1's 6 give the command 3, half at a cut, and each page 1.5 at the present; PRJB-1's
			// 2 go half at a cut. The target's total stays its weight.
			if want := []float64{1.5, 3, 4.5, 6, 7, 8}; !slices.Equal(v.cumulative, want) {
				t.Errorf("at the %s the cumulative weights are %v, want %v", build.build, v.cumulative, want)
			}
			if want := []string{partCut, partPresent, partPresent, partPresent, partCut, partPresent}; !slices.Equal(v.parts, want) {
				t.Errorf("at the %s the parts are %v, want %v", build.build, v.parts, want)
			}
		}
		if _, err := prepareIssueReads(issueReadsWorkload{Variants: []workloadVariant{callers}}, driverTargets, forms, buildHead); err == nil ||
			!strings.Contains(err.Error(), "forms.json measured no read of it at a cut") {
			t.Errorf("a caller that reads at a cut is sent where the dry pass measured none: %v", err)
		}
		bare := callers
		bare.Weights = []targetWeight{{Target: readTarget{Issue: "PRJA-1"}, Weight: 1}}
		if _, err := prepareIssueReads(issueReadsWorkload{Variants: []workloadVariant{bare}}, driverTargets, forms, buildHead); err == nil ||
			!strings.Contains(err.Error(), "names no caller") {
			t.Errorf("a target of the v1 issue read that names no caller is sent: %v", err)
		}
		if _, err := prepareIssueReads(issueReadsWorkload{Variants: []workloadVariant{callers}}, driverTargets, forms, "main"); err == nil {
			t.Error("a run of a build neither head nor base is sent")
		}
	})
}

// TestTheDriverStartsAtTheServersFirstHealthyAnswer runs the driver with -wait-healthy against a
// server that answers /healthz five times without being healthy, twice of them ok with no NATS: the
// driver sends nothing else before the first healthy answer, starts its window at that answer and
// records it. The run also holds the split end to end: each request of the v1 issue read goes under
// its part's user agent, one at a cut with as_of and one at the present without, and the driver's
// counts of each part are the requests the server saw.
func TestTheDriverStartsAtTheServersFirstHealthyAnswer(t *testing.T) {
	var mu sync.Mutex
	var healthReads int
	var healthyAt time.Time
	var early []string
	seen := map[string]int64{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/healthz" {
			healthReads++
			switch {
			case healthReads <= 3:
				w.WriteHeader(http.StatusServiceUnavailable)
			case healthReads <= 5:
				_, _ = fmt.Fprint(w, `{"ok":true,"nats":false}`)
			default:
				if healthyAt.IsZero() {
					healthyAt = time.Now()
				}
				_, _ = fmt.Fprint(w, `{"ok":true,"nats":true}`)
			}
			return
		}
		if healthyAt.IsZero() {
			early = append(early, r.URL.Path)
		}
		if r.URL.Path == "/v1/sessions" && r.Header.Get("Authorization") != "Bearer listener-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/api/v1/issues/PRJA-1" {
			seen[fmt.Sprintf("%s as_of=%t", r.Header.Get("User-Agent"), r.URL.Query().Has("as_of"))]++
		}
		_, _ = fmt.Fprint(w, "[]")
	}))
	defer server.Close()
	dir := t.TempDir()
	target := readTarget{Issue: "PRJA-1"}
	for name, value := range map[string]any{
		"workload.json": issueReadsWorkload{Variants: []workloadVariant{{Name: v1IssueVariant, Method: http.MethodGet, Path: "/api/v1/issues/{key}",
			TargetKind: targetIssue, Credential: credentialAgent, UserAgent: issueReadsAgentProduct + "/" + v1IssueVariant,
			RatePerSecond: 200, ExpectedStatus: http.StatusOK, HiddenQuery: true, Forms: []string{"", "as_of=" + cutPlaceholder},
			CallerForms: v1IssueReadCallerForms, Weights: []targetWeight{{Target: target, Weight: 1, Callers: map[string]float64{callerOther: 1}}}}}},
		"targets.json": issueReadsTargets{},
		"forms.json": issueReadsForms{
			Choices: []formChoice{{Variant: v1IssueVariant, Target: target, Query: ""}},
			Targets: []formsTarget{{Variant: v1IssueVariant, Target: target, Forms: []formMeasurement{
				{Candidate: ""}, {Candidate: "as_of=" + cutPlaceholder, Query: "as_of=2026-12-01T00:00:00Z"}}}},
		},
	} {
		if err := writeJSONOut(filepath.Join(dir, name), value, false); err != nil {
			t.Fatal(err)
		}
	}
	for name, value := range map[string]string{"token": "agent-token", "listener-token": "listener-token"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	step := filepath.Join(dir, "step")
	if err := runIssueReads([]string{"-allow-foreign", "-url", server.URL, "-listener", server.URL, "-nats", "nats://127.0.0.1:1",
		"-nats-mon", server.URL, "-pprof", server.URL, "-pg", "postgres://127.0.0.1:1/none", "-token-file", filepath.Join(dir, "token"),
		"-listener-token-file", filepath.Join(dir, "listener-token"), "-workload", filepath.Join(dir, "workload.json"),
		"-targets", filepath.Join(dir, "targets.json"), "-forms", filepath.Join(dir, "forms.json"), "-build", buildHead,
		"-duration", "500ms", "-out", step, "-wait-healthy", "30s"}); err != nil {
		t.Fatal(err)
	}
	if len(early) > 0 {
		t.Fatalf("the driver sent %d requests before the server's first healthy answer, the first to %s", len(early), early[0])
	}
	var driver driverFile
	if err := readJSONFile(filepath.Join(step, "issue-reads-driver.json"), &driver); err != nil {
		t.Fatal(err)
	}
	recorded, err := time.Parse(time.RFC3339Nano, driver.HealthyAt)
	if err != nil {
		t.Fatalf("the driver recorded healthy_at %q: %v", driver.HealthyAt, err)
	}
	start, err := time.Parse(time.RFC3339Nano, driver.WindowStart)
	if err != nil {
		t.Fatal(err)
	}
	if recorded.Before(healthyAt.Round(0)) || start.Before(recorded) {
		t.Errorf("the server was healthy at %s, the driver recorded %s and its window starts at %s: want them in that order", healthyAt, recorded, start)
	}
	parts := driver.Variants[0].Parts
	want := map[string]int64{
		"loadgen-issue-reads/v1-issue-read.cut as_of=true":      parts[partCut].Sent,
		"loadgen-issue-reads/v1-issue-read.present as_of=false": parts[partPresent].Sent,
	}
	if !maps.Equal(seen, want) || parts[partCut].Sent == 0 || parts[partPresent].Sent == 0 ||
		parts[partCut].Sent+parts[partPresent].Sent != driver.Variants[0].Sent {
		t.Errorf("the server saw %v, and the driver counts %+v of %d sent: want each part's reads under its agent, in its form", seen, parts, driver.Variants[0].Sent)
	}
}

// TestTheUntilFileEndsTheWindowAndLetsEachRequestFinish holds the driver's early end, the fill
// window's: once the -until-file appears no arrival is offered, and a request already in flight
// gets its answer rather than failing on transport, so the window's lines and counts stay whole.
func TestTheUntilFileEndsTheWindowAndLetsEachRequestFinish(t *testing.T) {
	arrived, release := make(chan struct{}, 1), make(chan struct{})
	var released sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		arrived <- struct{}{}
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	// A test that stops early releases the held request first, so server.Close can return.
	releaseHeld := func() { released.Do(func() { close(release) }) }
	defer releaseHeld()
	v := driverVariant{workloadVariant: workloadVariant{Name: v1IssueVariant, Method: "GET", Credential: credentialAgent, UserAgent: "loadgen-issue-reads/" + v1IssueVariant},
		requests: []string{"/api/v1/issues/PRJA-1"}, cumulative: []float64{1}, cohortOf: []int{-1}}
	s := &issueReadsSender{base: server.URL, token: "token", client: server.Client(), inFlight: make(chan struct{}, 4),
		variants: []driverVariant{v}, counts: make([]sendCounts, 1), cohort: [][]sendCounts{{}}, statuses: []map[int]int{{}}}
	until := filepath.Join(t.TempDir(), "fill-ended")
	arrivals, endArrivals := context.WithCancel(context.Background())
	defer endArrivals()
	seen := make(chan time.Time, 1)
	go func() { seen <- endWhenFileAppears(arrivals, until, endArrivals) }()
	sent := make(chan struct{})
	go func() {
		s.send(arrivals, context.Background(), time.Now(), 0, []plannedArrival{{at: 0}, {at: time.Hour}})
		close(sent)
	}()
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("the first arrival reached no server")
	}
	if err := os.WriteFile(until, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case at := <-seen:
		if at.IsZero() {
			t.Fatal("the driver saw no -until-file")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the driver did not see the -until-file within 10 s")
	}
	select {
	case <-sent:
	case <-time.After(10 * time.Second):
		t.Fatal("the driver still waited for the arrival an hour on after the -until-file appeared")
	}
	releaseHeld()
	s.work.Wait()
	if got, want := s.counts[0].record(), (requestCounts{Offered: 1, Sent: 1, Answered: 1}); got != want {
		t.Errorf("the counts are %+v, want %+v: the arrival before the file offered, sent and answered, none failed on transport", got, want)
	}
	if got := s.statuses[0][http.StatusOK]; got != 1 {
		t.Errorf("%d answers of 200, want the one in flight when the file appeared", got)
	}
}

// TestTheDriverFloorsOnlyVariantsBelowThirtyExpectedRequests checks the expected-count boundary,
// even spacing, weighted target stream and the original Poisson schedule above the boundary.
func TestTheDriverFloorsOnlyVariantsBelowThirtyExpectedRequests(t *testing.T) {
	const seed = 20261203
	duration := 30 * time.Second
	w := issueReadsWorkload{}
	for i, rate := range []float64{0.0001, math.Nextafter(1, 0), 1, 2, 0} {
		w.Variants = append(w.Variants, workloadVariant{
			Name: fmt.Sprintf("variant-%d", i), Method: "GET", Path: "/api/v1/issues/{key}",
			TargetKind: targetIssue, Credential: credentialAgent, RatePerSecond: rate,
			Weights: []targetWeight{
				{Target: readTarget{Issue: "PRJA-0"}, Weight: 0},
				{Target: readTarget{Issue: "PRJA-1"}, Weight: 1},
				{Target: readTarget{Issue: "PRJA-2"}, Weight: 3},
				{Target: readTarget{Issue: "PRJB-1"}, Weight: 6},
			},
		})
	}
	w.Variants = append(w.Variants, workloadVariant{
		Name: "no-targets", Method: "GET", TargetKind: targetIssue, Credential: credentialAgent,
	})
	variants, err := prepareIssueReads(w, issueReadsTargets{}, issueReadsForms{}, buildHead)
	if err != nil {
		t.Fatal(err)
	}
	plans := planIssueReads(variants, seed, duration)
	for i, v := range variants {
		t.Run(v.Name, func(t *testing.T) {
			if len(v.requests) == 0 {
				if len(plans[i]) != 0 || v.runFloorRequests(duration) != 0 {
					t.Fatal("a variant with no executable target received a plan or floor")
				}
				return
			}
			if i == 2 || i == 3 {
				start := time.Unix(0, 0)
				var original []plannedArrival
				openLoopPlan(seed, uint64(i+1), []rateSegment{{from: start, rate: v.RatePerSecond}},
					start, start.Add(duration), func(r *rand.Rand, next time.Time, _ bool) bool {
						original = append(original, plannedArrival{at: next.Sub(start), target: int32(v.pick(r.Float64()))})
						return true
					})
				if !slices.Equal(plans[i], original) || v.runFloorRequests(duration) != 0 {
					t.Fatal("a variant at or above 30 expected requests changed its Poisson schedule or acquired a floor")
				}
				return
			}
			if len(plans[i]) != 30 || v.runFloorRequests(duration) != 30 {
				t.Fatalf("planned %d requests with floor %d, want exactly 30", len(plans[i]), v.runFloorRequests(duration))
			}
			r := rand.New(rand.NewPCG(seed, uint64(i+1)))
			picks := [4]int{}
			for j, a := range plans[i] {
				if a.at != time.Duration(j)*time.Second || a.at < 0 || a.at >= duration {
					t.Errorf("arrival %d at %s, want %s within [0, %s)", j, a.at, time.Duration(j)*time.Second, duration)
				}
				u := r.Float64()
				wantTarget := int32(3)
				switch {
				case u < 0.1:
					wantTarget = 1
				case u < 0.4:
					wantTarget = 2
				}
				if a.target != wantTarget {
					t.Fatalf("arrival %d picked target %d, want weighted draw %d", j, a.target, wantTarget)
				}
				picks[a.target]++
			}
			if picks[0] != 0 || picks[1] == 0 || picks[2] == 0 || picks[3] == 0 {
				t.Errorf("weighted picks %v, want each positive-weight target and no zero-weight target", picks)
			}
		})
	}
	t.Run("spacing rounds each offset to nanoseconds", func(t *testing.T) {
		window := duration + 7*time.Nanosecond
		plan := planIssueReads(variants[:1], seed, window)[0]
		if len(plan) != 30 {
			t.Fatalf("%d arrivals, want 30", len(plan))
		}
		for j, a := range plan {
			skew := a.at*30 - window*time.Duration(j)
			if a.at < 0 || a.at >= window || skew > 0 || skew < -29*time.Nanosecond {
				t.Errorf("arrival %d at %s is not its evenly spread offset rounded down within [0, %s)", j, a.at, window)
			}
		}
	})
}

// TestARecordedMissOfVersionZeroFillsItsPath holds the driver's path fill to the committed
// workload's recorded miss of a version below 1 (v1-issue-artifact-version-miss-400, production's
// /versions/0, answered 400): its targets carry the number 0, which JSON leaves out of them, and
// each still fills {number}, as /versions/0, rather than being refused.
func TestARecordedMissOfVersionZeroFillsItsPath(t *testing.T) {
	var w issueReadsWorkload
	if err := readJSONFile("issue-reads-workload.json", &w); err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(w.Variants, func(v workloadVariant) bool { return v.Name == "v1-issue-artifact-version-miss-400" })
	if at < 0 || len(w.Variants[at].Weights) == 0 {
		t.Fatal("the committed workload holds no target of v1-issue-artifact-version-miss-400")
	}
	v := w.Variants[at]
	for _, weight := range v.Weights {
		if weight.Target.Number != 0 {
			t.Errorf("a target of %s names version %d, want 0 (production's /versions/0)", v.Name, weight.Target.Number)
			continue
		}
		path, _, err := fillPath(v.Path, v.TargetKind, weight.Target, issueReadsTargets{})
		if err != nil || !strings.HasSuffix(path, "/versions/0") {
			t.Errorf("fillPath(%s, %+v) = %q, %v; want a path ending /versions/0", v.Path, weight.Target, path, err)
		}
	}
}
