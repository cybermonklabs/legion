//go:build testhooks

package routes_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

const mixRequests = 20

func (w sideBySideWorld) mixes() bool { return !w.server.hooks && !w.server.issueCreateScope }

type mixWriter struct {
	as, own string
	body    func(session string) map[string]any
}

var mixWriters = map[string]mixWriter{
	"PATCH /api/v1/asks/{id}":      {own: `update asks set author = $2::jsonb where id = $1::uuid`},
	"PATCH /api/v1/comments/{id}":  {own: `update comments set author = $2::jsonb where id = $1::uuid`},
	"DELETE /api/v1/comments/{id}": {own: `update comments set author = $2::jsonb where id = $1::uuid`},
	"POST /api/v1/results/{id}/retract": {own: `update issues set claimed_by = $2::jsonb, claimed_at = now()
		where key = (select issue_key from check_results where id = $1::uuid)`},
	"DELETE /api/v1/issues/{key}/claim": {own: `update issues set claimed_by = $2::jsonb, claimed_at = now() where key = $1`,
		body: func(session string) map[string]any {
			return map[string]any{"actor": map[string]any{"kind": "session", "id": session}}
		}},
	"PUT /api/v1/projects/{key}/controller": {as: "daemon", body: func(session string) map[string]any {
		return map[string]any{"session": session, "status_session": session, "revision": 1}
	}},
	"PATCH /api/v1/priorities/{id}": {as: callerSessionOfPerson},
}

func (w *callerWorld) writesAsSession(t *testing.T, mount callerMount, writer mixWriter, kind capturedCaller, built callerBuilt) (capturedCaller, callerBuilt) {
	t.Helper()
	if writer.as != "" {
		kind = sideBySideCaller(t, writer.as)
	}
	session := cmp.Or(built.target.session, w.session)
	if writer.own != "" {
		actor, err := json.Marshal(model.Actor{Kind: "session", ID: session})
		if err != nil {
			t.Fatalf("encode the actor of %s: %v", session, err)
		}
		named := mount.pathValues(built.send.target)
		apitest.SeedExec(t, w.database, "what "+mount.Name()+" writes given to "+session, writer.own, cmp.Or(named["id"], named["key"]), string(actor))
	}
	if writer.body != nil {
		built.send.body, built.send.raw, built.send.contentType = writer.body(session), nil, ""
	}
	return kind, built
}

var mixItems = map[string]struct {
	list string
	of   []string
}{
	"issues/{key}":   {list: `select key from issues order by created_at, key`},
	"projects/{key}": {list: `select key from projects where key <> '` + callerOtherProject + `' order by created_at, key`},
	"artifacts/{id}": {list: `select id::text from artifacts where issue_key is not null or project_key is not null order by created_at, id`},
	"asks/{id}":      {list: `select id::text from asks order by created_at, id`},
	"comments/{id}":  {list: `select id::text from comments order by created_at, id`},
	"messages/{id}":  {list: `select id::text from messages order by created_at, id`},
	"issues/{key}/artifacts/{slug}": {of: []string{"key"},
		list: `select slug from artifacts where issue_key = $1 order by created_at, id`},
	"projects/{key}/artifacts/{slug}": {of: []string{"key"},
		list: `select slug from artifacts where project_key = $1 order by created_at, id`},
	"artifacts/{id}/versions/{number}": {of: []string{"id"},
		list: `select number::text from artifact_versions where artifact_id::text = $1 order by number`},
	"issues/{key}/artifacts/{slug}/versions/{number}": {of: []string{"key", "slug"},
		list: `select v.number::text from artifact_versions v join artifacts a on a.id = v.artifact_id where a.issue_key = $1 and a.slug = $2 order by v.number`},
	"projects/{key}/artifacts/{slug}/versions/{number}": {of: []string{"key", "slug"},
		list: `select v.number::text from artifact_versions v join artifacts a on a.id = v.artifact_id where a.project_key = $1 and a.slug = $2 order by v.number`},
	"me/documents/{id}": {list: `select id::text from artifacts where issue_key is not null or project_key is not null order by created_at, id`},
	"handoffs/{id}":     {list: `select id::text from handoffs order by created_at, id`},
	"issues/{key}/messages/{id}": {of: []string{"key"},
		list: `select id::text from messages where issue_key = $1 order by created_at, id`},
	"issues/{key}/handoffs/{phase}": {of: []string{"key"},
		list: `select phase from handoffs where issue_key = $1 group by phase order by min(created_at), phase`},
	"definitions/{id}": {list: `select id::text from definitions where person = 'alice' order by id`},
	"priorities/{id}":  {list: `select id from priority_nodes where kind = 'priority' order by made_at, id`},
	"artifacts/{id}/blocks/{block_id}": {of: []string{"id"},
		list: `select block_id from document_blocks where artifact_id::text = $1 order by created_at, block_id`},
	"/ws/doc/{room}": {list: `select id::text from artifacts where kind = 'doc' and (issue_key is not null or project_key is not null) order by created_at, id`},
	"agents/{session_id}": {list: `select session from (
		select author ->> 'id' as session, created_at from comments where author ->> 'kind' = 'session'
		union all select author ->> 'id', created_at from asks where author ->> 'kind' = 'session'
		union all select author ->> 'id', created_at from messages where author ->> 'kind' = 'session') written group by session order by min(created_at), session`},
}

var mixUnlisted = map[string]string{
	"owner": anyRepository,
	"repo":  anyRepository,
}

const anyRepository = "the seed holds no repositories, since the worlds' GitHub fake answers for any name, so every rank names the valid request's"

func (w *callerWorld) itemsOf(t *testing.T, pattern, hole string, named map[string]string) (items []string, known bool) {
	t.Helper()
	before, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(pattern, "/api/v1/"), "/api/v2/"), "{"+hole+"}")
	items = []string{named[hole]}
	list, known := mixItems[before+"{"+hole+"}"]
	if !known {
		return items, false
	}
	args := make([]any, len(list.of))
	for k, name := range list.of {
		args[k] = named[name]
	}
	rows, err := w.database.Pool.Query(t.Context(), list.list, args...)
	if err != nil {
		t.Fatalf("list the seed's items of %s{%s}: %v", before, hole, err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the seed's items of %s{%s}: %v", before, hole, err)
	}
	if !slices.Contains(held, named[hole]) && len(held) > 0 && len(list.of) > 0 {
		return held, true
	}
	return append(items, slices.DeleteFunc(held, func(item string) bool { return item == named[hole] })...), true
}

func (w *callerWorld) mixedTarget(t *testing.T, mount callerMount, target string, ranks map[string]int) string {
	t.Helper()
	path, query, asks := strings.Cut(target, "?")
	named := mount.pathValues(path)
	for _, hole := range core.PatternWildcards(mount.pattern) {
		if rank, ranked := ranks[hole]; ranked {
			items, _ := w.itemsOf(t, mount.pattern, hole, named)
			named[hole] = items[rank%len(items)]
		}
	}
	filled := callerFilled(t, mount.pattern, named, nil)
	if asks {
		filled += "?" + query
	}
	return filled
}

func mixCaller(t *testing.T, kind string, answers map[string]sidebyside.Answer) (caller capturedCaller, admitted, known bool) {
	t.Helper()
	callers := sidebyside.MixCallers[kind]
	if len(callers) == 0 {
		return capturedCaller{}, false, false
	}
	for _, id := range callers {
		if answer, sent := answers[id]; sent && answer.Status/100 == 2 {
			return sideBySideCaller(t, id), true, true
		}
	}
	return sideBySideCaller(t, callers[0]), false, true
}

var mixSessions = []string{"session", "broker-token", "shared-token"}

type mixedRead struct{ caller, target string }

type mixedTag struct{ tag, reason string }

func mixedTagOf(answer sidebyside.Answer) mixedTag {
	tag := answer.Header.Get("Etag")
	switch {
	case answer.Status != http.StatusOK:
		return mixedTag{reason: fmt.Sprintf("the same read without a condition is answered %d to this caller", answer.Status)}
	case tag == "":
		return mixedTag{reason: "the same read without a condition is answered 200 with no ETag"}
	}
	return mixedTag{tag: tag}
}

func unconditional(planned sidebyside.PlannedRequest) string {
	said := "a conditional read as " + planned.Caller
	if planned.Search != "" {
		said += ", " + planned.Search
	}
	for _, hole := range slices.Sorted(maps.Keys(planned.Ranks)) {
		said += fmt.Sprintf(", the item of rank %d of {%s}", planned.Ranks[hole], hole)
	}
	return said
}

func (rec *sideBySideRecording) mix(t *testing.T, w *callerWorld, mount callerMount, request callerRequest, route sidebyside.PlanRoute, answers map[string]sidebyside.Answer, count int, checks ...func(*testing.T, string, sidebyside.Answer)) {
	t.Helper()
	rec.kind, rec.detail = sidebyside.KindMix, ""
	build := w.builds(request(t, w, mount))
	targets := map[string]callerBuilt{}
	targetOf := func(planned sidebyside.PlannedRequest, at int) callerBuilt {
		key := ""
		if mount.Writes() {
			key = fmt.Sprint(at)
			if len(planned.Ranks) > 0 {
				key = fmt.Sprint(planned.Ranks)
			}
		}
		built, made := targets[key]
		if !made {
			rec.Setup("")
			built = build(t)
			targets[key] = built
		}
		built.send = built.send.rekeyed()
		if !mount.Writes() {
			built.send.target = w.mixedTarget(t, mount, built.send.target, planned.Ranks)
			built.target.session = cmp.Or(mount.sessionOf(built.send.target), built.target.session)
			if project := callerPathProject(built.send.target); project != "" && project != built.target.project {
				built.target.project, built.target.projects = project, append(slices.Clone(built.target.projects), project)
			}
		}
		return built
	}
	tags := map[mixedRead]mixedTag{}
	missing := map[sidebyside.Unmade]bool{}
	for at, planned := range route.Requests(count) {
		detail := planned.Caller
		kind, admitted, known := mixCaller(t, planned.Caller, answers)
		if !known {
			missing[sidebyside.Unmade{Kind: sidebyside.KindMix, Detail: "a caller kind the plan does not know", Reason: "the mix names a caller kind that sidebyside.MixCallers does not hold"}] = true
			continue
		}
		built := targetOf(planned, at)
		if writer, held := mixWriters[mount.Name()]; held && !admitted && slices.Contains(mixSessions, planned.Caller) {
			kind, built = w.writesAsSession(t, mount, writer, kind, built)
		}
		if planned.Search != "" {
			detail += ", " + planned.Search
			target, reason := mixedSearch(mount, built.send.target, built.target.project, w.cut, planned.Search)
			if reason != "" {
				missing[sidebyside.Unmade{Kind: sidebyside.KindMix, Detail: "the search " + planned.Search, Reason: reason}] = true
			}
			built.send.target = target
		}
		built.send = callerReleaseProof(t, mount, kind, built.send)
		selected, bound := w.forCaller(t, mount, kind)
		read := mixedRead{caller: kind.id, target: built.send.target}
		if planned.Conditional {
			given, answered := tags[read]
			switch {
			case mount.socket:
				given = mixedTag{reason: "it opens a socket, whose answer carries no ETag"}
			case mount.method != http.MethodGet:
				given = mixedTag{reason: "it is no GET, and only a GET is answered 304"}
			case !answered:
				rec.detail = detail
				rec.Setup(kind.id)
				selected.Send(t, bound, kind.present(t, selected, built.send, built.target))
				for _, check := range checks {
					check(t, built.send.target, rec.answered)
				}
				given = mixedTagOf(rec.answered)
				tags[read] = given
			}
			if given.tag != "" {
				detail += ", conditional"
				built.send.header = built.send.header.Clone()
				if built.send.header == nil {
					built.send.header = http.Header{}
				}
				built.send.header.Set("If-None-Match", given.tag)
			} else {
				missing[sidebyside.Unmade{Kind: sidebyside.KindMix, Detail: unconditional(planned), Reason: given.reason}] = true
			}
		}
		rec.detail = detail
		presented := kind.present(t, selected, built.send, built.target)
		rec.sends(kind.id)
		selected.Send(t, bound, presented)
		for _, check := range checks {
			check(t, built.send.target, rec.answered)
		}
		if !planned.Conditional && mount.method == http.MethodGet && !mount.socket {
			tags[read] = mixedTagOf(rec.answered)
		}
	}
	if !mount.Writes() {
		named := mount.pathValues(targets[""].send.target)
		for _, hole := range route.Holes {
			if _, holds := named[hole.Name]; !holds {
				missing[sidebyside.Unmade{Kind: sidebyside.KindMix, Detail: "the items of a wildcard the plan does not know", Reason: "the mix names a wildcard that the route's pattern does not hold"}] = true
			} else if _, known := w.itemsOf(t, mount.pattern, hole.Name, named); !known {
				missing[sidebyside.Unmade{Kind: sidebyside.KindMix, Detail: "the items of {" + hole.Name + "}", Reason: cmp.Or(mixUnlisted[hole.Name], "the run holds no list of the seed's items of that kind, so every rank names the valid request's")}] = true
			}
		}
	}
	rec.cannot(mount.Name(), slices.Collect(maps.Keys(missing))...)
}

func mixedSearch(mount callerMount, target, project, cut, name string) (string, string) {
	shape, known := sidebyside.MixSearches[name]
	if !known {
		return target, "the mix names a search shape that sidebyside.MixSearches does not hold"
	}
	path, raw, _ := strings.Cut(target, "?")
	query, err := url.ParseQuery(raw)
	if err != nil {
		return target, "the valid request's query does not parse"
	}
	declared := testserver.DeclaredQueryKeys(mount.route)
	reason := ""
	set := func(wanted bool, key, value string) {
		query.Del(key)
		if !wanted {
			return
		}
		if !slices.Contains(declared, key) {
			reason = "the route declares no " + key
			return
		}
		query.Set(key, value)
	}
	set(shape.Keywords, "keywords_only", "true")
	set(shape.Scoped, "project", project)
	set(shape.Past, "as_of", cut)
	if shape.NoWords {
		query.Del("q")
	}
	return path + "?" + query.Encode(), reason
}

func seedRecorderShareReads(t *testing.T, drive *testserver.DriveWorld) {
	t.Helper()
	project, session, person := apitest.DriveProject, apitest.DriveSession, apitest.DrivePerson
	handler := drive.Rig.Handler
	apitest.CreateReferenceAPIProject(t, handler, project)
	issue := apitest.CreateIssue(t, handler, map[string]any{
		"project": project, "title": "Release discussion", "spec": apitest.DriveSpec,
	}, "alice")
	child := apitest.CreateIssue(t, handler, map[string]any{"project": project, "title": "Check the backup", "parent": issue.Key}, "alice")
	other := apitest.CreateIssue(t, handler, map[string]any{"project": project, "title": "Plan the upgrade"}, "alice")
	drive.Values["issue"], drive.Values["session"] = issue.Key, session
	apitest.SeedSession(t, drive.Raw, session, project)
	remark := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "A remark on the drive."}, "alice")
	apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "A reply to the remark.", "in_reply_to": remark.ID}, person)
	apitest.CreateThreadComment(t, handler, child.Key, map[string]any{"body": "The backup is checked."}, "alice")
	apitest.CreateThreadComment(t, handler, other.Key, map[string]any{"body": "The upgrade has a plan."}, "alice")
	apitest.SeedExec(t, drive.Raw, "one comment from each ranked session", `
		insert into comments (issue_key, author, body)
		select $1, jsonb_build_object('kind', 'session', 'id', session), 'A session comment.'
		from unnest($2::text[]) session`, issue.Key, []string{session, callerSentSession})
	actor := model.Actor{Kind: "user", ID: "alice"}
	topic := contracts.LegacyDispatchIssueSubject(issue.Key, ">")
	for _, target := range []string{session, callerSentSession} {
		testserver.SeedUnsubscribeEvent(t, drive.Raw, core.IssueOwnerForTest(issue.Key), "subscription.remove_requested", actor,
			model.SubscriptionRemovedEventPayload{SessionID: target, By: actor, Topics: []string{topic}, Pending: true}, time.Time{})
	}
	testserver.AwaitSettledDocuments(t, drive.Raw)
}

func requireRecorderShareRows(t *testing.T, target string, answer sidebyside.Answer) {
	t.Helper()
	switch {
	case answer.Status == http.StatusCreated:
		var row apitest.WrittenRecord
		if err := json.Unmarshal(answer.Body, &row); err != nil || row.ID == "" {
			t.Errorf("%s: the created comment has no id: %s (%v)", target, answer.Body, err)
		}
	case answer.Status == http.StatusOK && strings.HasSuffix(target, "/comments"):
		var rows []struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(answer.Body, &rows); err != nil || len(rows) == 0 || rows[0].ID == "" {
			t.Errorf("%s: want a seeded comment, got %s (%v)", target, answer.Body, err)
		}
	case answer.Status == http.StatusOK && strings.HasSuffix(target, "/unsubscribe-requests"):
		var page struct {
			Items []struct {
				EventID string `json:"event_id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(answer.Body, &page); err != nil || len(page.Items) != 1 || page.Items[0].EventID == "" {
			t.Errorf("%s: want one seeded unsubscribe request, got %s (%v)", target, answer.Body, err)
		}
	}
}

// The recorder splits a route's planned requests by its shares: a read names the seed's items by
// their rank, the item named most the most, as each caller of the mix. A conditional read keeps its
// own item and caller, and names the tag that the same read gave that caller; where the read gives
// none, it is sent without a condition and named with the reason. A read that only the session it names
// may do goes with that session's token, whichever session its rank gives.
func TestTheRecorderSendsAPlansRequestsInItsShares(t *testing.T) {
	t.Parallel()
	const read, write = "GET /api/v1/issues/{key}/comments", "POST /api/v1/issues/{key}/comments"
	const own, ranked = "GET /api/v2/agents/{session_id}/unsubscribe-requests", "two sessions, each half of the reads"
	service, iap := apitest.NewServiceTokenIssuer(t), newCallerIAP(t)
	shares := sidebyside.PlanRoute{Holes: []sidebyside.PlanHole{{Name: "key", Weights: []float64{0.5, 0.25}, Rest: 0.25}},
		Callers: map[string]float64{"user": 0.7, "broker-token": 0.2, "anonymous": 0.1}, NotModified: 0.1, Statuses: map[string]int{"2xx": 1}}
	const halved, refused = "two items, each half of the reads", "a caller no read admits"
	send := func(w *callerWorld, name string, beside ...string) ([]sidebyside.Request, []sidebyside.UnmadeFor) {
		t.Helper()
		route := shares
		route.Method, route.Pattern, _ = strings.Cut(name, " ")
		if route.Method != http.MethodGet {
			route.NotModified = 0
		}
		return recordMounts(t, w, append(beside, name), func(t *testing.T, rec *sideBySideRecording, mount callerMount, request callerRequest) {
			if mount.Name() == own {
				rec.drive(t, own, ranked, false)
				rec.mix(t, w, mount, request, sidebyside.PlanRoute{Method: mount.method, Pattern: mount.pattern,
					Holes: []sidebyside.PlanHole{{Name: "session_id", Weights: []float64{0.5, 0.5}}}, Callers: map[string]float64{"session": 1}}, nil, mixRequests, requireRecorderShareRows)
				return
			}
			answers := rec.Callers(t, w, mount, request)
			rec.mix(t, w, mount, request, route, answers, mixRequests, requireRecorderShareRows)
			if mount.Writes() {
				return
			}
			route.NotModified = 0.5
			route.Holes, route.Callers = []sidebyside.PlanHole{{Name: "key", Weights: []float64{0.5, 0.5}}}, map[string]float64{"user": 1}
			rec.drive(t, mount.Name(), halved, false)
			rec.mix(t, w, mount, request, route, answers, mixRequests, requireRecorderShareRows)
			route.Holes, route.Callers = nil, map[string]float64{"anonymous": 1}
			rec.drive(t, mount.Name(), refused, false)
			rec.mix(t, w, mount, request, route, answers, 2)
		})
	}
	count := func(lines []sidebyside.Request) (targets, callers map[string]int, statuses map[int]int, planned int) {
		targets, callers, statuses = map[string]int{}, map[string]int{}, map[int]int{}
		for _, line := range lines {
			if line.Kind != sidebyside.KindMix || line.Step != "" || line.Setup > 0 || !line.Sent() {
				continue
			}
			planned++
			targets[line.Target]++
			callers[line.Caller]++
			statuses[line.Answer.Status]++
		}
		return targets, callers, statuses, planned
	}
	reads, unmade := send(newCallerReadsWithSeed(t, callerServer{}, service, iap, callerQuiet, seedRecorderShareReads), read, own)
	targets, callers, statuses, planned := count(reads)
	most := 0
	for _, times := range targets {
		most = max(most, times)
	}
	if planned != mixRequests || len(targets) < 3 || most < 8 {
		t.Errorf("%d reads name %v, want %d of 3 items or more, one of them about half", planned, targets, mixRequests)
	}
	if callers["none"] != 2 || callers["cookie"] < 12 || callers["session-own"] < 3 {
		t.Errorf("the reads go as %v, want 2 with no credential, some 14 as the cookie and 4 as the session", callers)
	}
	if statuses[http.StatusNotModified] != 2 || statuses[http.StatusOK] < 14 || statuses[http.StatusUnauthorized] != 2 {
		t.Errorf("the reads are answered %v, want two 304, two 401 and 200 else", statuses)
	}
	halves, given, conditional := map[string]int{}, map[string]string{}, 0
	for _, line := range reads {
		tag := line.Header.Get("If-None-Match")
		if line.Step == refused && tag != "" {
			t.Errorf("a read refused to a caller with no credential names the tag %s", tag)
		}
		if line.Step != halved || line.Caller != "cookie" || !line.Sent() {
			continue
		}
		if line.Setup == 0 {
			halves[line.Target]++
		}
		if tag == "" {
			given[line.Target] = line.Answer.Header.Get("Etag")
			continue
		}
		conditional++
		if tag != given[line.Target] || line.Answer.Status != http.StatusNotModified {
			t.Errorf("a conditional read of %s names the tag %s and is answered %d, want the tag %s of the same read, and 304", line.Target, tag, line.Answer.Status, given[line.Target])
		}
	}
	if len(halves) != 2 || conditional != mixRequests/2 {
		t.Errorf("the reads name %v, %d of them conditional, want 2 items and %d", halves, conditional, mixRequests/2)
	}
	for target, times := range halves {
		if times != mixRequests/2 {
			t.Errorf("%d of %d reads name %s, want half", times, mixRequests, target)
		}
	}
	if !slices.ContainsFunc(unmade, func(missing sidebyside.UnmadeFor) bool {
		return missing.Kind == sidebyside.KindMix && missing.Detail == "a conditional read as anonymous" && strings.Contains(missing.Reason, "401")
	}) {
		t.Errorf("the conditional read of a caller that every read refuses is not named with its reason: %+v", unmade)
	}
	sessions := map[string]int{}
	for _, line := range reads {
		if line.Step != ranked || line.Setup > 0 || !line.Sent() {
			continue
		}
		sessions[line.Target]++
		if line.Answer.Status != http.StatusOK {
			t.Errorf("%s is answered %d, want 200 to the session it names", line.Target, line.Answer.Status)
		}
	}
	if len(sessions) != 2 {
		t.Errorf("the reads of a session's own requests name %v, want 2 sessions", sessions)
	}
	writes, _ := send(newCallerWrites(t, callerServer{}, service, iap, callerQuiet), write)
	targets, _, statuses, planned = count(writes)
	if planned != mixRequests || len(targets) < 5 || statuses[http.StatusCreated] < 16 {
		t.Errorf("%d writes name %v and are answered %v, want %d of 5 targets or more, 201 but for the two with no credential", planned, targets, statuses, mixRequests)
	}
}

// A drive makes a write's target for a person. A session that production answers 2xx on such a write owns
// the record there, so the recorder gives it the target and the write is answered 2xx here too.
func TestTheRecorderSendsAMixedSessionsWriteToARecordTheSessionMayWrite(t *testing.T) {
	t.Parallel()
	w := newCallerWrites(t, callerServer{}, apitest.NewServiceTokenIssuer(t), newCallerIAP(t), callerQuiet)
	mounts := slices.Sorted(maps.Keys(mixWriters))
	answered := map[string]map[int]int{}
	lines, _ := recordMounts(t, w, mounts, func(t *testing.T, rec *sideBySideRecording, mount callerMount, request callerRequest) {
		rec.mix(t, w, mount, request, sidebyside.PlanRoute{Method: mount.method, Pattern: mount.pattern, Callers: map[string]float64{"session": 1}}, nil, 2)
	})
	for _, line := range lines {
		if line.Kind == sidebyside.KindMix && line.Setup == 0 && line.Sent() {
			if answered[line.Mount] == nil {
				answered[line.Mount] = map[int]int{}
			}
			answered[line.Mount][line.Answer.Status/100]++
		}
	}
	for _, mount := range mounts {
		if answered[mount][2] == 0 {
			t.Errorf("%s answers a session's planned requests, by status class, %v; want a 2xx", mount, answered[mount])
		}
	}
}
