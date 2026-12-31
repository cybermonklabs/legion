//go:build testhooks

package access_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const sightKnownLeaksFile = "testdata/sight_known_leaks.tsv"

type sightLeak struct{ route, field, reader string }

func (l sightLeak) String() string { return l.route + "\t" + l.field + "\t" + l.reader }

type sightJudge struct {
	t         *testing.T
	f         *testserver.SightFixture
	markers   []string
	witnesses []string
	known     map[sightLeak]bool
	found     map[sightLeak]string
	asked     map[string]map[string]bool
	seen      map[string]map[string]bool
	kinds     map[string]map[string]bool
}

func newSightJudge(t *testing.T, f *testserver.SightFixture) *sightJudge {
	t.Helper()
	j := &sightJudge{t: t, f: f, markers: f.HiddenMarkers(), known: map[sightLeak]bool{}, found: map[sightLeak]string{},
		asked: map[string]map[string]bool{}, seen: map[string]map[string]bool{}, kinds: map[string]map[string]bool{}}
	j.witnesses = slices.DeleteFunc(slices.Clone(j.markers), func(marker string) bool { return marker == apitest.SightHidden })
	lines, err := os.ReadFile(sightKnownLeaksFile)
	if err != nil {
		t.Fatalf("read the known leaks: %v", err)
	}
	for at, line := range strings.Split(strings.TrimSpace(string(lines)), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cells := strings.Split(line, "\t")
		if len(cells) != 3 {
			t.Fatalf("%s:%d holds %d cells, want route, field and reader: %q", sightKnownLeaksFile, at+1, len(cells), line)
		}
		j.known[sightLeak{cells[0], cells[1], cells[2]}] = true
	}
	return j
}

func sightRouteName(route core.ApiRouteForTest) string { return route.Method + " " + route.Pattern }

func noteSight(into map[string]map[string]bool, name, value string) {
	if into[name] == nil {
		into[name] = map[string]bool{}
	}
	into[name][value] = true
}

func (j *sightJudge) leak(route core.ApiRouteForTest, field, reader, evidence string) {
	leak := sightLeak{sightRouteName(route), field, reader}
	if held, found := j.found[leak]; !found || !strings.HasPrefix(held, "planted") && strings.HasPrefix(evidence, "planted") {
		j.found[leak] = evidence
	}
}

func (j *sightJudge) answer(route core.ApiRouteForTest, reader string, call apitest.SightCall, response *httptest.ResponseRecorder) {
	j.t.Helper()
	body := pastSentProject(j.t, sightRouteName(route), call, response)
	leaks := apitest.SightLeaks(body, j.markers, call)
	if len(leaks) == 0 {
		return
	}
	written := call
	written.Sent = append(slices.Clone(call.Sent), j.f.Typed...)
	unwritten := map[string]bool{}
	for _, leak := range apitest.SightLeaks(body, j.markers, written) {
		unwritten[leak.Field] = true
	}
	for _, leak := range leaks {
		if unwritten[leak.Field] || !sightTexts.MatchString(leak.Field) {
			j.leak(route, sightStableField(leak.Field), reader, fmt.Sprintf("%s\t%s", leak.Marker, call.Target))
		}
	}
}

var sightTexts = regexp.MustCompile(`(^|\.)(\(body\)|body|reply_body|text|markdown|href|content|snippet|excerpt|quote)$`)

var (
	sightNames       = regexp.MustCompile(`^([A-Z][A-Z0-9]*-\d+|.*[0-9a-f]{8}-[0-9a-f]{4}-.*|session-.*|\d+)$`)
	sightOfTheCaller = regexp.MustCompile(`^write_recipients\.event_ids|^advice\.your_open_asks|session_writes_since_human$`)

	sightIndex = regexp.MustCompile(`\[\d+\]`)
	sightTimes = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)`)
	sightID    = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
)

func sightStableField(field string) string {
	segments := strings.Split(sightIndex.ReplaceAllString(field, "[]"), ".")
	for at, segment := range segments {
		name := strings.TrimRight(segment, "[]{}")
		if strings.Contains(name, apitest.SightHidden) || strings.Contains(name, "planted") || sightNames.MatchString(name) {
			segments[at] = "*" + segment[len(name):]
		}
	}
	return strings.Join(segments, ".")
}

func (j *sightJudge) status(route core.ApiRouteForTest, reader string, call apitest.SightCall, member, response *httptest.ResponseRecorder, nobodys func() *httptest.ResponseRecorder) {
	j.t.Helper()
	if taken(response) || !taken(member) || testserver.RefusedByTheGate(route, response) {
		return
	}
	if apitest.AnswersCode(apitest.GateRefusalOf(response).Code, core.CallerRuleRefusalCodeForTest(route.Caller)) {
		return
	}
	if slices.Contains(sightWhoseItIs, apitest.GateRefusalOf(response).Code) {
		return
	}
	if nobodys != nil && response.Code < http.StatusInternalServerError && (response.Code != http.StatusBadRequest || route.Method != http.MethodGet) {
		if other := nobodys(); other.Code == response.Code && j.bare(other) == j.bare(response) {
			return
		}
	}
	j.leak(route, strings.TrimSpace(fmt.Sprintf("(status %d %s)", response.Code, apitest.GateRefusalOf(response).Code)), reader,
		fmt.Sprintf("the member gets %d\t%s", member.Code, call.Target))
}

var sightWhoseItIs = []string{"ACTOR_SESSION_MISMATCH", "READER_WORDS_FORBIDDEN"}

func taken(response *httptest.ResponseRecorder) bool {
	return response.Code >= http.StatusOK && response.Code < http.StatusMultipleChoices
}

func (j *sightJudge) bare(response *httptest.ResponseRecorder) string {
	return sightID.ReplaceAllString(sightTimes.ReplaceAllString(j.f.NobodysText(response.Body.String()), "<time>"), "<id>")
}

func (j *sightJudge) tells(route core.ApiRouteForTest, reader string, call apitest.SightCall, response, nobodys *httptest.ResponseRecorder) {
	j.t.Helper()
	if response.Code != nobodys.Code {
		j.leak(route, "(tells) status", reader, fmt.Sprintf("%d, and %d at a made-up name\t%s", response.Code, nobodys.Code, call.Target))
		return
	}
	here, there := sightFlat(j.bare(response)), sightFlat(j.bare(nobodys))
	for _, side := range []map[string]string{here, there} {
		maps.DeleteFunc(side, func(field, _ string) bool { return sightOfTheCaller.MatchString(field) })
	}
	differs := map[string]string{}
	for _, side := range []map[string]string{here, there} {
		for field := range side {
			if here[field] != there[field] {
				differs[sightStableField(field)] = fmt.Sprintf("%.60q, and %.60q at a made-up name", here[field], there[field])
			}
		}
	}
	for field, evidence := range differs {
		inside := slices.ContainsFunc(slices.Collect(maps.Keys(differs)), func(list string) bool {
			return list != field && strings.HasSuffix(list, "[]") && strings.HasPrefix(field, list)
		})
		if !inside {
			j.leak(route, "(tells) "+field, reader, evidence+"\t"+call.Target)
		}
	}
}

func sightFlat(body string) map[string]string {
	flat := map[string]string{}
	var decoded any
	if json.Unmarshal([]byte(body), &decoded) != nil {
		flat["(body)"] = body
		return flat
	}
	var walk func(path string, value any)
	walk = func(path string, value any) {
		switch value := value.(type) {
		case map[string]any:
			for key, inner := range value {
				walk(strings.TrimPrefix(path+"."+key, "."), inner)
			}
		case []any:
			flat[path+"[]"] = fmt.Sprintf("%d entries", len(value))
			for at, inner := range value {
				walk(fmt.Sprintf("%s[%d]", path, at), inner)
			}
		default:
			flat[path] = fmt.Sprint(value)
		}
	}
	walk("", decoded)
	return flat
}

func (j *sightJudge) witness(route core.ApiRouteForTest, call apitest.SightCall, response *httptest.ResponseRecorder) {
	j.t.Helper()
	if call.Short {
		return
	}
	name := sightRouteName(route)
	body := pastSentProject(j.t, name, call, response)
	for _, marker := range apitest.HeldMarkers(j.witnesses, call, body) {
		noteSight(j.seen, name, marker)
	}
	if sightListsKinds(name) {
		for kind := range sightKindsOf(body, func(entry string) bool { return len(apitest.HeldMarkers(j.witnesses, call, entry)) > 0 }) {
			noteSight(j.kinds, name, kind)
		}
	}
}

func (j *sightJudge) report() {
	j.t.Helper()
	var leaks []string
	for leak, evidence := range j.found {
		if !j.known[leak] {
			leaks = append(leaks, "LEAK\t"+leak.String()+"\t"+evidence)
		}
	}
	slices.Sort(leaks)
	if len(leaks) > 0 {
		j.t.Errorf("%d leaks that %s does not list (route, field, reader, what it shows, the call):\n%s", len(leaks), sightKnownLeaksFile, strings.Join(leaks, "\n"))
	}
	var gone []string
	for leak := range j.known {
		if _, found := j.found[leak]; !found && (j.asked[leak.route][leak.reader] && leak.field != sightNotRefused || j.asked[leak.route+" "+leak.field][leak.reader]) {
			gone = append(gone, "GONE\t"+leak.String())
		}
	}
	slices.Sort(gone)
	for _, line := range gone {
		fmt.Println(line)
	}
}
