//go:build testhooks

package access_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const sightKnownLeaksFile = "testdata/sight_known_leaks.tsv"

type sightLeak struct{ route, field, reader string }

const (
	sightOnHidden = "(on HIDDEN) "
	sightLater    = "(after the writes) "
	sightKeptSaid = "(kept from before) "
)

func (l sightLeak) asked() string {
	for _, place := range []string{sightOnHidden, sightLater, sightKeptSaid} {
		if strings.HasPrefix(l.field, place) {
			return l.route + " " + place
		}
	}
	return l.route
}

func (l sightLeak) String() string { return l.route + "\t" + l.field + "\t" + l.reader }

type sightJudge struct {
	t         *testing.T
	f         *testserver.SightFixture
	world     sightWorld
	place     string
	markers   []string
	witnesses []string
	known     map[sightLeak]bool
	found     map[sightLeak]string
	asked     map[string]map[string]bool
	seen      map[string]map[string]bool
	kinds     map[string]map[string]bool
	proving   map[string]bool
	shown     map[string]map[string]bool
	searching sync.Mutex
	searched  map[string]map[string]bool
	steps     map[string]string
	own       map[string]map[string]bool
	echoed    map[string]bool
	strict    bool
	decided   []sightDecided
	let       map[sightDecided]map[string]bool
	// titles is whether the known file lists sightAgentTitleKind.
	titles bool
}

func newSightJudge(t *testing.T, f *testserver.SightFixture, world sightWorld) *sightJudge {
	t.Helper()
	j := &sightJudge{t: t, f: f, world: world, markers: f.HiddenMarkers(), known: map[sightLeak]bool{}, found: map[sightLeak]string{},
		asked: map[string]map[string]bool{}, seen: map[string]map[string]bool{}, kinds: map[string]map[string]bool{}, proving: map[string]bool{}, shown: map[string]map[string]bool{}, searched: map[string]map[string]bool{}, steps: map[string]string{},
		own: map[string]map[string]bool{}, echoed: map[string]bool{}, strict: sightStrict(t), decided: readSightDecided(t), let: map[sightDecided]map[string]bool{}}
	j.witnesses = slices.DeleteFunc(slices.Clone(j.markers), func(marker string) bool { return marker == apitest.SightHidden })
	file, cells := world.knownFile()
	lines, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read the known leaks: %v", err)
	}
	for at, line := range strings.Split(strings.TrimSpace(string(lines)), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		held := strings.Split(line, "\t")
		if len(held) != len(cells) || slices.Contains(held, "") {
			t.Fatalf("%s:%d holds %d cells, want %s: %q", file, at+1, len(held), strings.Join(cells, ", "), line)
		}
		switch {
		case held[0] == "*" && world != sightWhilePrivate && held[1] == sightAgentTitleKind && held[2] == "*":
			j.titles = true
		case held[0] == "*":
			t.Fatalf("%s:%d stands for no form that the walk knows, want %q: %q", file, at+1, "*\t"+sightAgentTitleKind+"\t*", line)
		default:
			j.known[sightLeak{held[0], held[1], held[2]}] = true
		}
	}
	return j
}

func (j *sightJudge) unmounted(line string) {
	j.t.Helper()
	if j.strict {
		j.t.Errorf("the server no longer mounts a row of the walk: %s", line)
	} else {
		fmt.Println("UNMOUNTED\t" + line)
	}
}

func (j *sightJudge) searches(reader, target string) {
	path, query, _ := strings.Cut(target, "?")
	if !strings.Contains(path, "/search") {
		return
	}
	values, err := url.ParseQuery(query)
	if err != nil || values.Get("q") == "" {
		return
	}
	j.searching.Lock()
	defer j.searching.Unlock()
	noteSight(j.searched, reader, values.Get("q"))
}

func (j *sightJudge) pastOwnSearches(route core.ApiRouteForTest, reader, body string) string {
	var answer map[string]any
	if !strings.HasSuffix(route.Pattern, "/search-records") || json.Unmarshal([]byte(body), &answer) != nil {
		return body
	}
	items, _ := answer["items"].([]any)
	for _, item := range items {
		record, _ := item.(map[string]any)
		if words, _ := record["words"].(string); j.searched[reader][words] {
			record["words"] = ""
		}
	}
	rest, err := json.Marshal(answer)
	if err != nil {
		j.t.Fatalf("write the rest of %s: %v", body, err)
	}
	return string(rest)
}

func (j *sightJudge) pastDescribed(route core.ApiRouteForTest, body string) string {
	var answer any
	if !strings.HasSuffix(route.Pattern, "/priorities") || json.Unmarshal([]byte(body), &answer) != nil {
		return body
	}
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case []any:
			for _, entry := range value {
				walk(entry)
			}
		case map[string]any:
			description, _ := value["description"].(string)
			references, _ := value["description_references"].([]any)
			for _, entry := range references {
				reference, _ := entry.(map[string]any)
				if ref, _ := reference["ref"].(string); ref != "" && len(sightHeldBy(description, nil, []string{strings.TrimPrefix(ref, "dispatch://")})) > 0 {
					reference["ref"] = ""
				}
			}
			for _, inner := range value {
				walk(inner)
			}
		}
	}
	walk(answer)
	rest, err := json.Marshal(answer)
	if err != nil {
		j.t.Fatalf("write the rest of %s: %v", body, err)
	}
	return string(rest)
}

func sightRouteName(route core.ApiRouteForTest) string { return route.Method + " " + route.Pattern }

func noteSight(into map[string]map[string]bool, name, value string) {
	if into[name] == nil {
		into[name] = map[string]bool{}
	}
	into[name][value] = true
}

func (j *sightJudge) leak(route core.ApiRouteForTest, field, reader, evidence string) {
	leak := sightLeak{sightRouteName(route), j.place + field, reader}
	for _, kind := range sightTellingKinds {
		if one := (sightDecided{kind, leak.route, leak.field}); slices.Contains(j.decided, one) && j.world.lets(kind) {
			j.lets(one, reader)
			return
		}
	}
	if j.world.letsLimited(leak.route, leak.field, evidence) {
		return
	}
	if held, found := j.found[leak]; !found || !strings.HasPrefix(held, "planted") && strings.HasPrefix(evidence, "planted") {
		j.found[leak] = evidence
	}
}

func (j *sightJudge) answer(route core.ApiRouteForTest, reader string, call apitest.SightCall, response *httptest.ResponseRecorder) {
	j.t.Helper()
	address, _, _ := strings.Cut(call.Target, " (")
	for name, values := range response.Header() {
		for _, leak := range apitest.SightLeaks(strings.Join(values, "\n"), j.markers, call) {
			if !strings.Contains(address, leak.Marker) {
				j.leak(route, "(header "+name+")", reader, fmt.Sprintf("%s\t%s\t%.160q", leak.Marker, call.Target, leak.Text))
			}
		}
	}
	body := j.pastDescribed(route, j.pastOwnSearches(route, reader, pastSentProject(j.t, sightRouteName(route), call, response)))
	body = j.pastDecided(route, reader, call, j.pastEchoes(route, reader, call, response, body))
	leaks := apitest.SightLeaks(body, j.markers, call)
	if len(leaks) == 0 {
		return
	}
	written := call
	written.Sent = append(slices.Clone(call.Sent), j.f.Typed...)
	var held []string
	for _, leak := range leaks {
		if !slices.Contains(held, leak.Marker) {
			held = append(held, leak.Marker)
		}
	}
	plain := sightUnmarked(body)
	if plain != body {
		held = j.markers
	}
	unwritten := map[string]bool{}
	for _, leak := range apitest.SightLeaks(plain, held, written) {
		unwritten[leak.Field] = true
	}
	for _, leak := range leaks {
		if unwritten[leak.Field] || !sightIsText(route, leak.Field) {
			j.leak(route, sightStableField(leak.Field), reader, fmt.Sprintf("%s\t%s\t%.160q", leak.Marker, call.Target, leak.Text))
		}
	}
}

func sightIsText(route core.ApiRouteForTest, field string) bool {
	named := field == "targets[].name" || field == "items[].name"
	return sightTexts.MatchString(field) || named && strings.HasSuffix(route.Pattern, "/reference-targets")
}

var sightMarks = strings.NewReplacer("<mark>", "", "</mark>", "")

func sightUnmarked(body string) string {
	var answer any
	if !strings.Contains(body, "mark>") && !strings.Contains(body, `mark\u003e`) || json.Unmarshal([]byte(body), &answer) != nil {
		return body
	}
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			for name, inner := range value {
				if text, worded := inner.(string); worded && name == "snippet" {
					value[name] = sightMarks.Replace(text)
				}
				walk(inner)
			}
		case []any:
			for _, inner := range value {
				walk(inner)
			}
		}
	}
	walk(answer)
	rest, err := json.Marshal(answer)
	if err != nil {
		return body
	}
	return string(rest)
}

var sightTexts = regexp.MustCompile(`(^|\.)(\(body\)|body|reply_body|text|markdown|href|content|snippet|excerpt|quote|title|description|value|note|question|reason|observed)$`)

var (
	sightNames       = regexp.MustCompile(`^([A-Z][A-Z0-9]*-\d+|.*[0-9a-f]{8}-[0-9a-f]{4}-.*|session-.*|\d+)$`)
	sightOfTheCaller = regexp.MustCompile(`^write_recipients\.event_ids|^advice\.your_open_asks|session_writes_since_human$`)

	sightIndex        = regexp.MustCompile(`\[\d+\]`)
	sightNested       = regexp.MustCompile(`(content\[\]\.){2,}`)
	sightTimes        = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)`)
	sightNobodysIssue = regexp.MustCompile(`ZNOPE-\d+`)
	sightNobodysAgent = regexp.MustCompile(`session-of-nobody-\d+`)
	sightID           = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
)

func sightStableField(field string) string {
	segments := strings.Split(sightIndex.ReplaceAllString(field, "[]"), ".")
	for at, segment := range segments {
		name := strings.TrimRight(segment, "[]{}")
		if strings.Contains(name, apitest.SightHidden) || strings.Contains(name, "planted") || sightNames.MatchString(name) {
			segments[at] = "*" + segment[len(name):]
		}
	}
	return sightNested.ReplaceAllString(strings.Join(segments, "."), "content[].")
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
	text := sightNobodysAgent.ReplaceAllString(sightNobodysIssue.ReplaceAllString(j.f.NobodysText(response.Body.String()), "ZNOPE-1"), "session-of-nobody")
	return sightID.ReplaceAllString(sightTimes.ReplaceAllString(text, "<time>"), "<id>")
}

func (j *sightJudge) tells(route core.ApiRouteForTest, reader string, call apitest.SightCall, response, nobodys *httptest.ResponseRecorder) {
	j.t.Helper()
	if response.Code != nobodys.Code {
		j.leak(route, fmt.Sprintf("(tells) status %d, not %d", response.Code, nobodys.Code), reader, "as at a made-up name\t"+call.Target)
		return
	}
	here, there := sightFlat(j.bare(response)), sightFlat(j.bare(nobodys))
	for _, side := range []map[string]string{here, there} {
		maps.DeleteFunc(side, func(field, _ string) bool { return sightOfTheCaller.MatchString(field) })
	}
	if session, mark := strings.CutPrefix(call.Target, "/api/v2/me/marks/agent/"); mark && j.own[reader][sightOwnMark+session] {
		for _, side := range []map[string]string{here, there} {
			delete(side, "pinned")
			delete(side, "pinned_at")
		}
	}
	differs := map[string]string{}
	for _, side := range []map[string]string{here, there} {
		for field := range side {
			one, inHere := here[field]
			other, inThere := there[field]
			if one != other || inHere != inThere {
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

func (j *sightJudge) witness(route core.ApiRouteForTest, reader string, call apitest.SightCall, response *httptest.ResponseRecorder) {
	j.t.Helper()
	if call.Short {
		return
	}
	name := sightRouteName(route)
	body := pastSentProject(j.t, name, call, response)
	held := apitest.HeldMarkers(j.witnesses, call, body)
	for _, marker := range held {
		noteSight(j.seen, name, marker)
		if reader == sightMember && taken(response) {
			noteSight(j.shown, name, marker)
		}
	}
	if len(held) > 0 && sightListsKinds(name) {
		for kind := range sightKindsOf(body, func(entry string) bool { return len(apitest.HeldMarkers(held, call, entry)) > 0 }) {
			noteSight(j.kinds, name, kind)
		}
	}
}

func sightPlantedName(planted testserver.SightPlanted) string {
	if strings.HasPrefix(planted.Word, "planted") {
		return planted.Word
	}
	return planted.What
}

func (j *sightJudge) words(part int, mine map[string]bool) {
	j.t.Helper()
	planted := map[string]string{}
	for _, one := range j.f.Planted {
		planted[sightPlantedName(one)] = one.Word
	}
	for _, name := range slices.Sorted(maps.Keys(planted)) {
		home, named := sightShownAt[name]
		// The hidden agent answers a direct message by somebody who does not see HIDDEN, whom the
		// world where no project is private does not hold beside its limited readers, who may not send it.
		if j.world != sightWhilePrivate && name == sightDirectAnswer {
			continue
		}
		if reason, never := sightNeverShown[name]; never {
			// What no route shows of a private project, its member neither, a public HIDDEN shows.
			for _, route := range slices.Sorted(maps.Keys(j.shown)) {
				if j.world == sightWhilePrivate && j.shown[route][planted[name]] {
					j.t.Errorf("%q stands in sightNeverShown (%s), yet %s shows it to the member", name, reason, route)
					break
				}
			}
			continue
		}
		showing := func() string {
			var shows []string
			for route, held := range j.shown {
				if held[planted[name]] {
					shows = append(shows, route)
				}
			}
			slices.SortFunc(shows, func(a, b string) int {
				return cmp.Or(cmp.Compare(len(j.shown[a]), len(j.shown[b])), strings.Compare(a, b))
			})
			return fmt.Sprintf("in this part %d do: %s", len(shows), strings.Join(shows[:min(len(shows), 5)], ", "))
		}
		if !named {
			j.t.Errorf("sightShownAt names no route that shows the member %q; %s", name, showing())
			continue
		}
		_, here := j.proving[home]
		here = here || mine[home] && strings.HasPrefix(home, http.MethodGet)
		if after, route, late := strings.Cut(home, ": "); late {
			home, here = route, after == fmt.Sprintf("after the writes of part %d", part+1)
		}
		if here && !j.shown[home][planted[name]] {
			j.t.Errorf("%s does not show the member %q, so nothing in this walk asks for it (sightShownAt); %s", home, name, showing())
		}
	}
	for _, name := range slices.Sorted(maps.Keys(sightShownAt)) {
		if _, held := planted[name]; !held {
			j.t.Errorf("sightShownAt names %q, which nothing plants", name)
		}
	}
}

func (j *sightJudge) step(name, step string, call apitest.SightCall, response *httptest.ResponseRecorder) {
	key := name + " " + step
	if refusal, tried := j.steps[key]; tried && refusal == "" {
		return
	}
	j.steps[key] = ""
	if !taken(response) && len(apitest.HeldMarkers(j.witnesses, call, response.Body.String())) == 0 {
		j.steps[key] = fmt.Sprintf("%d %.300s", response.Code, response.Body.String())
	}
}

func (j *sightJudge) leaks() []string { return j.finds("LEAK", j.strict) }

func (j *sightJudge) finds(word string, known bool) []string {
	var finds []string
	for leak, evidence := range j.found {
		if known || !j.known[leak] && !j.titled(leak, evidence) {
			finds = append(finds, word+"\t"+leak.String()+"\t"+evidence)
		}
	}
	slices.Sort(finds)
	return finds
}

// titled says whether the known file lists the form of an agent's title and the row shows one.
func (j *sightJudge) titled(leak sightLeak, evidence string) bool {
	return j.titles && sightIsAgentTitle(leak.route, leak.field, evidence)
}

// titlesUnneeded names the form of an agent's title where the known file lists it, the member of
// this part gets an agent's title, and no reader of the part gets one.
func (j *sightJudge) titlesUnneeded() bool {
	if !j.titles {
		return false
	}
	for leak, evidence := range j.found {
		if j.titled(leak, evidence) {
			return false
		}
	}
	for _, planted := range j.f.Planted {
		if !sightAgentTitleWord(planted) {
			continue
		}
		for _, held := range j.shown {
			if held[planted.Word] {
				return true
			}
		}
	}
	return false
}

func (j *sightJudge) report(routes map[string]core.ApiRouteForTest) {
	j.t.Helper()
	for _, key := range slices.Sorted(maps.Keys(j.steps)) {
		reason, listed := sightRefusedSteps[key]
		method, rest, _ := strings.Cut(key, " ")
		pattern, _, _ := strings.Cut(rest, " ")
		refusal := j.steps[key]
		switch {
		case refusal == "" && listed:
			j.t.Errorf("%q stands in sightRefusedSteps (%s), yet the member's is taken", key, reason)
		case refusal != "" && !listed && !strings.HasPrefix(sightWriteReasons[method+" "+pattern], sightRefusesAll):
			j.t.Errorf("%q proves nothing: it is refused to the member, and sightRefusedSteps does not name it: %s", key, refusal)
		}
	}
	if leaks := j.leaks(); len(leaks) > 0 {
		file, _ := j.world.knownFile()
		j.t.Errorf("%d leaks that %s does not list, or any leak in the strict form (route, field, reader, what it shows, the call):\n%s", len(leaks), file, strings.Join(leaks, "\n"))
	}
	for _, name := range slices.Sorted(maps.Keys(j.proving)) {
		reason, exempt := sightWriteReasons[name]
		proven := len(j.seen[name]) > 0
		switch {
		case !proven && !exempt && j.proving[name]:
			j.t.Errorf("%s proves nothing: its answer shows the member no planted word and no planted id, and sightWriteReasons does not name it", name)
		case !proven && !exempt:
			j.t.Errorf("%s proves nothing: it refuses the member, and sightWriteReasons does not name it", name)
		case j.proving[name] && strings.HasPrefix(reason, sightRefusesAll):
			j.t.Errorf("%s stands in sightWriteReasons as refused to every caller (%s), yet the member's write there is taken", name, reason)
		case proven && exempt:
			j.t.Errorf("%s stands in sightWriteReasons (%s), yet the member gets %s there", name, reason, slices.Sorted(maps.Keys(j.seen[name]))[0])
		}
	}
	var gone []string
	for leak := range j.known {
		if _, mounted := routes[leak.route]; !mounted {
			gone = append(gone, "GONE\t"+leak.String())
			continue
		}
		if _, found := j.found[leak]; !found && j.asked[leak.asked()][leak.reader] {
			gone = append(gone, "GONE\t"+leak.String())
		}
	}
	slices.Sort(gone)
	for _, line := range gone {
		fmt.Println(line)
	}
	if len(gone) > 0 && j.world == sightWhilePublic {
		file, _ := j.world.knownFile()
		j.t.Errorf("%s lists %d rows that are right now, so take them out:\n%s", file, len(gone), strings.Join(gone, "\n"))
	}
	if j.titlesUnneeded() {
		file, _ := j.world.knownFile()
		j.t.Errorf("%s lists %q, yet the member of this part gets an agent's title and none of its readers does, so take it out", file, sightAgentTitleKind)
	}
}
