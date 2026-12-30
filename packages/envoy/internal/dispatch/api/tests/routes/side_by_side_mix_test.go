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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// mixRequests is how many requests the recorder sends of each route of the plan: a share of a
// twentieth is one request.
const mixRequests = 20

// mixes is whether the recorder sends the world the plan's requests: the worlds of the default server.
// The one whose projects are private refuses the callers that list no project, which production's
// public projects answer, and the one whose projects are public answers them.
func (w sideBySideWorld) mixes() bool { return !w.server.hooks && !w.server.issueCreateScope }

// mixWriter is how a session comes to make a write whose drive makes its target for a person: as is the
// caller, where it is not the session of the request; own the statement that gives the session the
// record, $1 the id or the key the path names and $2 the session's actor; body what it sends.
type mixWriter struct {
	as, own string
	body    func(session string) map[string]any
}

// mixWriters are the writes that a mix's sessions are answered 2xx and that refuse a session what the
// drive made.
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

// writesAsSession answers the caller and the request of a session that makes the write.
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

// mixItems are, for each wildcard by the path before it, the statement that lists the seed's items
// it can name in the order they were made. A statement that takes arguments takes the values of the
// wildcards before it, by the names listed.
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

// mixUnlisted is why a wildcard has no list of items.
var mixUnlisted = map[string]string{
	"owner": anyRepository,
	"repo":  anyRepository,
}

const anyRepository = "the seed holds no repositories, since the worlds' GitHub fake answers for any name, so every rank names the valid request's"

// itemsOf answers the items the wildcard can name on the seed: the valid request's own first, since
// the drive made it for this route, then the others in the order they were made. known is false where
// the run has no list of the wildcard's kind.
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

// mixedTarget names, in a read's valid target, the items of the ranks: rank i is the i-th of
// itemsOf, wrapping past the last.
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

// mixCaller is the caller that stands for a mix's caller kind on the mount: of the kind's callers, the
// first whose valid request the mount answered 2xx (admitted), else the first. A kind the run does not
// know has none.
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

// mixSessions are the caller kinds of a mix that name a session.
var mixSessions = []string{"session", "broker-token", "shared-token"}

// mix sends the route's planned requests (sidebyside.PlanRoute.Requests), each with the query and the
// body of the route's valid request. A read names the seed's item of each rank. A write names the
// target its drive made for the rank, since a write needs its target in the state the drive gives it.
func (rec *sideBySideRecording) mix(t *testing.T, w *callerWorld, mount callerMount, request callerRequest, route sidebyside.PlanRoute, answers map[string]sidebyside.Answer) {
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
		}
		return built
	}
	type tagged struct {
		built  callerBuilt
		caller string
		kind   capturedCaller
		tag    string
	}
	var tags []tagged
	missing := map[sidebyside.Unmade]bool{}
	for at, planned := range route.Requests(mixRequests) {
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
		if planned.Conditional {
			earlier := slices.IndexFunc(tags, func(read tagged) bool { return read.caller == planned.Caller })
			if earlier < 0 && len(tags) > 0 {
				earlier = 0
			}
			if earlier >= 0 {
				detail += ", conditional"
				read := tags[earlier]
				built, kind = read.built, read.kind
				built.send.header = built.send.header.Clone()
				if built.send.header == nil {
					built.send.header = http.Header{}
				}
				built.send.header.Set("If-None-Match", read.tag)
			} else {
				missing[sidebyside.Unmade{Kind: sidebyside.KindMix, Detail: "a conditional read", Reason: "the route answered none of its requests with an ETag"}] = true
			}
		}
		selected, bound := w.forCaller(t, mount, kind)
		rec.detail = detail
		presented := kind.present(t, selected, built.send, built.target)
		rec.sends(kind.id)
		selected.Send(t, bound, presented)
		if tag := rec.answered.Header.Get("Etag"); !mount.socket && tag != "" && rec.answered.Status == http.StatusOK && !planned.Conditional {
			tags = append(tags, tagged{built: built, caller: planned.Caller, kind: kind, tag: tag})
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

// mixedSearch gives a search's target a shape of the mix's, where the route declares the keys the
// shape needs, and says which it does not.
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

// The recorder splits a route's planned requests by its shares: a read names the seed's items by
// their rank, the item named most the most, as each caller of the mix, and its conditional reads name a
// tag the route answered.
func TestTheRecorderSendsAPlansRequestsInItsShares(t *testing.T) {
	t.Parallel()
	const read, write = "GET /api/v1/issues/{key}/comments", "POST /api/v1/issues/{key}/comments"
	service, iap := apitest.NewServiceTokenIssuer(t), newCallerIAP(t)
	shares := sidebyside.PlanRoute{Holes: []sidebyside.PlanHole{{Name: "key", Weights: []float64{0.5, 0.25}, Rest: 0.25}},
		Callers: map[string]float64{"user": 0.7, "broker-token": 0.2, "anonymous": 0.1}, NotModified: 0.1, Statuses: map[string]int{"2xx": 1}}
	send := func(w *callerWorld, name string) []sidebyside.Request {
		t.Helper()
		route := shares
		route.Method, route.Pattern, _ = strings.Cut(name, " ")
		if route.Method != http.MethodGet {
			route.NotModified = 0
		}
		lines, _ := recordMounts(t, w, []string{name}, func(t *testing.T, rec *sideBySideRecording, mount callerMount, request callerRequest) {
			rec.mix(t, w, mount, request, route, rec.Callers(t, w, mount, request))
		})
		return lines
	}
	count := func(lines []sidebyside.Request) (targets, callers map[string]int, statuses map[int]int, planned int) {
		targets, callers, statuses = map[string]int{}, map[string]int{}, map[int]int{}
		for _, line := range lines {
			if line.Kind != sidebyside.KindMix || line.Setup > 0 || !line.Sent() {
				continue
			}
			planned++
			targets[line.Target]++
			callers[line.Caller]++
			statuses[line.Answer.Status]++
		}
		return targets, callers, statuses, planned
	}
	targets, callers, statuses, planned := count(send(newCallerReads(t, callerServer{}, service, iap, callerQuiet), read))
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
	targets, _, statuses, planned = count(send(newCallerWrites(t, callerServer{}, service, iap, callerQuiet), write))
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
		rec.mix(t, w, mount, request, sidebyside.PlanRoute{Method: mount.method, Pattern: mount.pattern, Callers: map[string]float64{"session": 1}},
			rec.Callers(t, w, mount, request))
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
