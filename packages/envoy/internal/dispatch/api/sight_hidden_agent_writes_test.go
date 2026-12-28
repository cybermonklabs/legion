package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	hiddenWriteLanes = 6
	hiddenWriteTitle = "HIDDEN's work beside the drive"
)

const hiddenWriteFunctions = `
create function public.sight_named(doc jsonb, named jsonb, kept text[]) returns jsonb language plpgsql as $$
begin
	case jsonb_typeof(doc)
	when 'object' then
		if doc->>'kind' in ('user', 'session') and jsonb_typeof(doc->'id') = 'string' then
			return case when named is null or doc->>'id' = any(kept) then doc else (doc - 'owner' - 'project' - 'origin') || named end;
		end if;
		return (select coalesce(jsonb_object_agg(key, public.sight_named(value, named, kept)), '{}') from jsonb_each(doc));
	when 'array' then
		return (select coalesce(jsonb_agg(public.sight_named(value, named, kept) order by ordinality), '[]')
			from jsonb_array_elements(doc) with ordinality);
	else return doc;
	end case;
end $$;
create function public.sight_dress(since bigint, agent jsonb, session text, writer jsonb, kept text[], authored boolean) returns text[]
language plpgsql as $$
declare
	held record;
	refused text[] := '{}';
	step text;
begin
	for held in
		select c.relname as "table", a.attname as "column", a.atttypid = 'jsonb'::regtype as document,
			a.attname in ('author', 'created_by', 'made_by') and not authored as written
		from pg_class c join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'r' and not c.relispartition
			and (a.atttypid = 'jsonb'::regtype or a.atttypid = 'text'::regtype and a.attname ~ '(^|_)session(_id)?$')
			and c.relname !~ '^(agent_|session_|user_|going_|request_key|route_roster|podview|people|project_access|workflow_run|write_suggestions|broker_|github_|merge_|delivery_|deploys|new_issue|issue_facts|text_tree)'
			and (c.relname, a.attname) not in (('artifacts', 'session_id'))
		order by 1, 2
	loop
		begin
			if held.document then
				execute format('update public.%1$I set %2$I = public.sight_named(%2$I, $1, $2) where xmin::text::bigint >= $3 and %2$I is not null',
					held."table", held."column") using case when held.written then writer else agent end, kept, since;
			else
				execute format('update public.%1$I set %2$I = $1 where xmin::text::bigint >= $2 and %2$I is not null and not (%2$I = any($3))',
					held."table", held."column") using session, since, kept;
			end if;
		exception when others then
			refused := refused || (held."table" || '.' || held."column" || ': ' || sqlerrm);
		end;
	end loop;
	foreach step in array array[
		'update public.issues set claimed_by = $2, claimed_at = now(), route = coalesce(route, ''session:'' || $3)
			where xmin::text::bigint >= $1 and claimed_by is null and closed_at is null',
		'insert into public.issue_role_holders (issue_key, role, session, recorded_at, daemon_proven)
			select key, ''implementer'', $3, now(), true from public.issues where xmin::text::bigint >= $1 and $2 is not null on conflict do nothing',
		'insert into public.ask_followers (ask_id, session_id, since)
			select id, $3, now() from public.asks where xmin::text::bigint >= $1 and $2 is not null on conflict do nothing',
		'insert into public.comment_mentions (comment_id, target, delivery, resolved_session_id, added_at)
			select id, ''role:night-watch'', ''btw'', $3, now() from public.comments where xmin::text::bigint >= $1 and issue_key is not null and $2 is not null
			on conflict do nothing',
		'insert into public.comment_deliveries (comment_id, target, attempt, delivery, session_id, state, requested_by)
			select id, ''role:night-watch'', 1, ''btw'', $3, ''sent'', $2 from public.comments where xmin::text::bigint >= $1 and issue_key is not null
			on conflict do nothing',
		'insert into public.message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
			select id, 1, ''btw'', $3, ''sent'', $2 from public.messages where xmin::text::bigint >= $1 and issue_key is not null
			on conflict do nothing'
	] loop
		begin
			execute step using since, agent, session;
		exception when others then
			refused := refused || (left(regexp_replace(step, '\s+', ' ', 'g'), 60) || ': ' || sqlerrm);
		end;
	end loop;
	return refused;
end $$;`

type hiddenWriteDress struct {
	name                          string
	authored, named, items, asked bool
}

var hiddenWriteDresses = []hiddenWriteDress{
	{name: "the agent wrote the rows", authored: true, named: true, items: true},
	{name: "the caller wrote the rows and the agent did the rest", named: true, items: true},
	{name: "the caller wrote the rows and the agent did the rest beside no item of HIDDEN", named: true},
	{name: "the rows as they were made beside items of HIDDEN", items: true},
	{name: "the request names the agent", asked: true},
}

type hiddenWriteReader struct {
	name, login string
	token       bool
}

var hiddenWriteReaders = []hiddenWriteReader{
	{name: "a full member without the grant", login: sightOutsider},
	{name: "a limited member", login: sightRestricted},
	{name: "a token of the project", login: sightOutsider, token: true},
}

type hiddenWriteWorld struct {
	f       *sightFixture
	tour    *routeTour
	agent   string
	types   map[apiVersion]answerTypes
	broker  *brokerCaller
	results *hiddenWriteResults
}

type hiddenWriteResults struct {
	mu        sync.Mutex
	reported  map[string]bool
	declared  map[string]map[string]bool
	shown     map[string]map[string]bool
	present   map[string]map[string]string
	refusals  map[string]bool
	answered  map[string]map[string]int
	undressed map[string]int
}

func (results *hiddenWriteResults) count(route, what string) {
	if results.answered[route] == nil {
		results.answered[route] = map[string]int{}
	}
	results.answered[route][what]++
}

func (types answerTypes) written(route apiRoute, status int) map[string]any {
	return openAPIAt(types.document, "paths", route.Pattern, strings.ToLower(route.Method), "responses", strconv.Itoa(status),
		"content", "application/json", "schema")
}

func newHiddenWriteWorld(t *testing.T, results *hiddenWriteResults) *hiddenWriteWorld {
	t.Helper()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) {
		seedHiddenReads(t, tour, f)
		seedHiddenAgentInSeen(t, tour, f)
	})
	awaitBackgroundWrites(t, tour.served)
	seedExec(t, tour.database, "the functions that name HIDDEN's agent on a drive's rows", hiddenWriteFunctions)
	f.hiddenTexts = append(f.hiddenTexts, hiddenWriteTitle)
	agent := f.lookup(`select author::text from comments where author->>'id' = $1 order by created_at limit 1`, f.hiddenSession)
	if !strings.Contains(agent, f.hiddenSession) {
		t.Fatalf("HIDDEN's agent is stored as %s", agent)
	}
	return &hiddenWriteWorld{f: f, tour: tour, agent: agent, broker: newBrokerCaller(t), results: results,
		types: map[apiVersion]answerTypes{apiV1: answerTypesOf(t, apiV1), apiV2: answerTypesOf(t, apiV2)}}
}

func (world *hiddenWriteWorld) keys(t *testing.T, what, query string, args ...any) []string {
	t.Helper()
	rows, err := world.tour.database.Pool.Query(t.Context(), query, args...)
	if err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	return keys
}

func (world *hiddenWriteWorld) awaitWork(t *testing.T) {
	t.Helper()
	idle := make(chan struct{})
	go func() {
		defer close(idle)
		world.tour.served.detached.Wait()
	}()
	testwait.Receive(t, "the server's detached work to end", idle)
}

func (world *hiddenWriteWorld) sendingAs(t *testing.T, reader hiddenWriteReader, route apiRoute, sent tourRequest, projects []string) (tourRequest, bool) {
	t.Helper()
	first := reader == hiddenWriteReaders[0]
	if len(projects) > maxTokenProjects {
		t.Fatalf("the drive made %d projects, and a token lists at most %d", len(projects), maxTokenProjects)
	}
	if reader.login == sightRestricted {
		seedExec(t, world.tour.database, "name the limited member on the drive's projects", `
			insert into project_access (project_key, principal_kind, principal, added_by)
			select unnest($1::text[]), 'person', $2, '{"kind":"user","id":"alice"}'::jsonb on conflict do nothing`, projects, sightRestricted)
	}
	personal := strings.HasPrefix(sent.As.Token, PersonalAgentTokenPrefix)
	says := func(answer func() (tourCaller, bool)) (tourRequest, bool) {
		as, stands := answer()
		if !stands {
			return sent, first
		}
		sent.As = as
		return sent, true
	}
	switch {
	case sent.As.Cookie != nil:
		return sent, first
	case reader.token:
		if sent.As.Login == "" && !personal {
			return sent, false
		}
		answer := personScopedTokenAnswer(world.broker.jkt)
		answer.Person, answer.Projects = reader.login, projects
		token := "a-token-of-the-drive-" + uuid.NewString()
		world.tour.brokerSays(token, answer)
		sent.As = tourCaller{Token: token, Broker: world.broker}
		return compatibilitySessionRequest(t, route, sent, sent.As), true
	case sent.As.Login != "":
		sent.As = tourPerson(reader.login)
		return sent, true
	case personal:
		return says(func() (tourCaller, bool) {
			prefix := sent.As.Token[len(PersonalAgentTokenPrefix) : len(PersonalAgentTokenPrefix)+agentTokenPrefixLength]
			scopes := world.keys(t, "the drive's token", `select unnest(scopes) from agent_tokens where prefix = $1`, prefix)
			return tourBearer(personalTokenOwnedBy(t, world.tour.database, reader.login, scopes...)), true
		})
	case sent.As.Broker != nil:
		return says(func() (tourCaller, bool) {
			world.tour.brokerAnswersMu.Lock()
			answer, told := world.tour.brokerAnswers[sent.As.Token]
			world.tour.brokerAnswersMu.Unlock()
			if !told || answer.Person == "" {
				return tourCaller{}, false
			}
			answer.Person = reader.login
			token := "a-token-of-the-drive-" + uuid.NewString()
			world.tour.brokerSays(token, answer)
			return tourCaller{Token: token, Broker: sent.As.Broker}, true
		})
	}
	return sent, first
}

func hiddenWriteSessions(t *testing.T, sent tourRequest) []string {
	t.Helper()
	kept := []string{}
	if session := sent.Path["session_id"]; session != "" {
		kept = append(kept, session)
	}
	if upload, isUpload := sent.Body.(tourUpload); isUpload {
		var actor map[string]any
		if json.Unmarshal([]byte(upload.Fields["actor"]), &actor) == nil {
			if id, named := actor["id"].(string); named {
				kept = append(kept, id)
			}
		}
		return kept
	}
	encoded, err := json.Marshal(sent.Body)
	if err != nil {
		t.Fatalf("encode the drive's body: %v", err)
	}
	var body map[string]any
	if json.Unmarshal(encoded, &body) == nil {
		if actor, isObject := body["actor"].(map[string]any); isObject {
			if id, named := actor["id"].(string); named {
				kept = append(kept, id)
			}
		}
	}
	return kept
}

func (world *hiddenWriteWorld) askingFor(t *testing.T, sent tourRequest) (tourRequest, bool) {
	t.Helper()
	asked := false
	named := func(text string) string {
		for _, session := range []string{tourRecipient, tourSession} {
			asked = asked || strings.Contains(text, session)
			text = strings.ReplaceAll(text, session, world.f.hiddenSession)
		}
		return text
	}
	sent.Path = maps.Clone(sent.Path)
	for name, value := range sent.Path {
		sent.Path[name] = named(value)
	}
	if _, isUpload := sent.Body.(tourUpload); !isUpload && sent.Body != nil {
		encoded, err := json.Marshal(sent.Body)
		if err != nil {
			t.Fatalf("encode the drive's body: %v", err)
		}
		var body any
		if err := json.Unmarshal([]byte(named(string(encoded))), &body); err != nil {
			t.Fatalf("read the drive's body: %v", err)
		}
		sent.Body = body
	}
	return sent, asked
}

func (world *hiddenWriteWorld) nameItems(t *testing.T, issues []string) {
	t.Helper()
	for _, key := range issues {
		linked := dispatchRequest(t, world.tour.handler, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"parent": world.f.hidden.issue, "blocked_by": []string{world.f.hiddenChild}}, "alice")
		if linked.Code != http.StatusOK {
			linked = dispatchRequest(t, world.tour.handler, http.MethodPatch, "/api/v1/issues/"+key,
				map[string]any{"blocked_by": []string{world.f.hiddenChild}}, "alice")
		}
		world.results.mu.Lock()
		world.results.count("(items)", fmt.Sprintf("link %d", linked.Code))
		world.results.mu.Unlock()
		for _, tie := range []map[string]any{{"parent": key}, {"blocked_by": []string{key}}} {
			tie["project"], tie["title"], tie["force"] = sightHidden, hiddenWriteTitle, true
			if made := dispatchRequest(t, world.tour.handler, http.MethodPost, "/api/v1/issues", tie, "alice"); made.Code == http.StatusCreated {
				world.f.hiddenTexts = append(world.f.hiddenTexts, decodeBody[tourIssue](t, made).Key)
			}
		}
	}
}

func (world *hiddenWriteWorld) send(t *testing.T, drive compatibilityDrive, dress hiddenWriteDress, reader hiddenWriteReader, public bool) {
	t.Helper()
	database := world.tour.database
	world.awaitWork(t)
	var since int64
	if err := database.Pool.QueryRow(t.Context(), `select pg_current_xact_id()::text::bigint`).Scan(&since); err != nil {
		t.Fatalf("read where the drive's rows start: %v", err)
	}
	sent := drive.setup(t, world.tour)
	world.awaitWork(t)
	projects := world.keys(t, "the drive's projects", `select key from projects where xmin::text::bigint >= $1 and visibility = 'public' and key <> $2 order by key`,
		since, sightHidden)
	sent, stands := world.sendingAs(t, reader, drive.route, sent, projects)
	if !stands {
		return
	}
	if dress.asked {
		if sent, stands = world.askingFor(t, sent); !stands {
			return
		}
	}
	if dress.items {
		world.nameItems(t, world.keys(t, "the drive's issues", `select key from issues where xmin::text::bigint >= $1 and project_key = any($2) order by number`, since, projects))
		world.awaitWork(t)
	}
	if dress.named {
		kept := hiddenWriteSessions(t, sent)
		var writer *string
		if sent.As.Login != "" || strings.HasPrefix(sent.As.Token, PersonalAgentTokenPrefix) {
			writer = new(fmt.Sprintf(`{"kind":"user","id":%q}`, reader.login))
		}
		if reader.token {
			writer = new(fmt.Sprintf(`{"kind":"session","id":%q}`, brokerTestSession))
		}
		var refused []string
		if err := storeQueryRow(t, database, `select public.sight_dress($1, $2::jsonb, $3, $4::jsonb, $5, $6)`,
			since, world.agent, world.f.hiddenSession, writer, kept, dress.authored).Scan(&refused); err != nil {
			t.Fatalf("name HIDDEN's agent on the drive's rows: %v", err)
		}
		world.results.mu.Lock()
		for _, reason := range refused {
			world.results.undressed[reason]++
		}
		world.results.mu.Unlock()
	}
	request := world.tour.request(t, drive.route, sent, "")
	encoded, err := json.Marshal(sent.Body)
	if err != nil {
		t.Fatalf("encode the drive's body: %v", err)
	}
	call := sightCall{target: request.URL.String(), sent: []string{request.URL.String(), string(encoded)}}
	if sent.As.Cookie != nil {
		restore := compatibilityCommandSignIn(world.tour)
		defer restore()
	}
	world.judge(t, drive, dress, reader, public, call, world.tour.serve(request))
}

func storeQueryRow(t *testing.T, database *store.Store, query string, args ...any) pgx.Row {
	t.Helper()
	return database.Pool.QueryRow(t.Context(), query, args...)
}

func (world *hiddenWriteWorld) judge(t *testing.T, drive compatibilityDrive, dress hiddenWriteDress, reader hiddenWriteReader, public bool, call sightCall, response *httptest.ResponseRecorder) {
	t.Helper()
	route, results := drive.route, world.results
	name, body := route.Method+" "+route.Pattern, response.Body.String()
	texts := world.f.shownHiddenTexts(body, call)
	for header, values := range response.Header() {
		for _, value := range values {
			if world.f.hiddenIn(value, call) {
				texts = append(texts, shownAgentText{field: "(header " + header + ")", value: value})
			}
		}
	}
	accepted := response.Code >= 200 && response.Code < 300
	schema := world.types[route.Version].written(route, response.Code)
	results.mu.Lock()
	defer results.mu.Unlock()
	phase := reader.name
	if public {
		phase = "with every project public"
	}
	results.count(name, fmt.Sprintf("%s | %s: %d", phase, dress.name, response.Code))
	if accepted && schema != nil && results.declared[name] == nil {
		results.declared[name] = map[string]bool{}
		world.types[route.Version].declared(schema, "", "", nil, func(field string) { results.declared[name][field] = true })
	}
	if public {
		if results.shown[name] == nil {
			results.shown[name], results.present[name] = map[string]bool{}, map[string]string{}
		}
		var decoded any
		if accepted && schema != nil && json.Unmarshal([]byte(body), &decoded) == nil {
			world.types[route.Version].shown(schema, "", "", decoded, func(field, text string) {
				if world.f.hiddenIn(text, call) {
					results.shown[name][field] = true
				}
				results.present[name][field] = text
			})
		}
		if !accepted {
			for _, text := range texts {
				results.refusals[fmt.Sprintf("%s %d %s: %.160q", name, response.Code, text.field, text.value)] = true
			}
		}
		return
	}
	for _, text := range texts {
		if slices.ContainsFunc(hiddenAgentExceptions(), func(exception agentTextRule) bool { return exception.holds(name, text) }) {
			continue
		}
		if key := name + " " + strconv.FormatBool(accepted) + " " + text.field; !results.reported[key] {
			results.reported[key] = true
			t.Errorf("LEAK %s at %s to %s, where %s: %d, the field %q shows %q of HIDDEN: %.300q", name, call.target, reader.name, dress.name,
				response.Code, text.field, world.f.hiddenTextsIn(text.value), text.value)
		}
	}
}

// TestNoWriteAnswerNamesAHiddenProjectsAgent sends each write route of content, at rows of a public project on which HIDDEN's
// agent stands wherever a person or a session can, and which HIDDEN's items surround, as callers who see neither. No answer,
// a refusal included, holds the agent's id or title, or the key, id or title of an item, but for what the request itself
// named and hiddenAgentExceptions. The control is the same caller with every project public.
func TestNoWriteAnswerNamesAHiddenProjectsAgent(t *testing.T) {
	t.Parallel()
	results := &hiddenWriteResults{reported: map[string]bool{}, declared: map[string]map[string]bool{}, shown: map[string]map[string]bool{},
		present: map[string]map[string]string{}, refusals: map[string]bool{}, answered: map[string]map[string]int{}, undressed: map[string]int{}}
	var drives []compatibilityDrive
	families := compatibilityDrives(t)
	for _, family := range slices.Sorted(maps.Keys(families)) {
		for _, drive := range families[family] {
			if contentSecurityRoute(drive.route) {
				drives = append(drives, drive)
			}
		}
	}
	t.Logf("%d drives", len(drives))
	t.Run("lanes", func(t *testing.T) {
		for lane := range hiddenWriteLanes {
			t.Run(strconv.Itoa(lane), func(t *testing.T) {
				t.Parallel()
				world := newHiddenWriteWorld(t, results)
				for _, public := range []bool{false, true} {
					readers := hiddenWriteReaders
					if public {
						world.f.hiddenNoLonger(t)
						readers = readers[:1]
					}
					for at := lane; at < len(drives); at += hiddenWriteLanes {
						for _, dress := range hiddenWriteDresses {
							for _, reader := range readers {
								t.Run(fmt.Sprintf("%s/%s/%s/%t", drives[at].name, dress.name, reader.name, public), func(t *testing.T) {
									world.send(t, drives[at], dress, reader, public)
								})
							}
						}
					}
				}
			})
		}
	})
	for _, reason := range slices.Sorted(maps.Keys(results.undressed)) {
		t.Logf("UNDRESSED %d %s", results.undressed[reason], reason)
	}
	for _, name := range slices.Sorted(maps.Keys(results.answered)) {
		for _, what := range slices.Sorted(maps.Keys(results.answered[name])) {
			t.Logf("ANSWER %s | %s x%d", name, what, results.answered[name][what])
		}
	}
	for _, text := range slices.Sorted(maps.Keys(results.refusals)) {
		t.Logf("REFUSAL %s", text)
	}
	for _, name := range slices.Sorted(maps.Keys(results.declared)) {
		for _, field := range slices.Sorted(maps.Keys(results.declared[name])) {
			state := "ABSENT"
			if value, present := results.present[name][field]; present {
				state = "OWN " + value
			}
			if results.shown[name][field] {
				state = "SHOWN"
			}
			t.Logf("FIELD %s | %s | %.80s", name, field, state)
		}
	}
}
