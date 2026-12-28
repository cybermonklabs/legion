package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	hiddenWriteParts       = 24
	hiddenWriteTitle       = "HIDDEN's work beside the drive"
	hiddenWriteStoredAgent = "session-of-HIDDEN-by-its-row"
)

const hiddenWriteFunctions = `
create function public.sight_named(doc jsonb, named jsonb, session text, kept text[]) returns jsonb language plpgsql as $$
begin
	if named is null then
		return doc;
	end if;
	case jsonb_typeof(doc)
	when 'object' then
		if doc->>'kind' in ('user', 'session') and jsonb_typeof(doc->'id') = 'string' then
			return case when doc->>'id' = any(kept) then doc else (doc - 'owner' - 'project' - 'origin') || named end;
		end if;
		return (select coalesce(jsonb_object_agg(key, case
				when key = 'session' and jsonb_typeof(value) = 'string' and not value #>> '{}' = any(kept) then to_jsonb(session)
				else public.sight_named(value, named, session, kept) end), '{}')
			from jsonb_each(doc));
	when 'array' then
		return (select coalesce(jsonb_agg(public.sight_named(value, named, session, kept) order by ordinality), '[]')
			from jsonb_array_elements(doc) with ordinality);
	else return doc;
	end case;
end $$;
create function public.sight_dress(since bigint, agent jsonb, session text, writer jsonb, kept text[], authored boolean) returns text[]
language plpgsql as $$
declare
	held record;
	refused text[] := '{}';
	failed text;
	rows text;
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
		foreach rows in array case when held.document then array['%2$I is not null'] else array['true', '%2$I is not null',
			'ctid = (select one.ctid from public.%1$I one where one.xmin::text::bigint >= $3 and one.%2$I is not null limit 1)'] end
		loop
			begin
				if held.document then
					execute format('update public.%1$I set %2$I = public.sight_named(%2$I, $1, $4, $2) where xmin::text::bigint >= $3 and ' || rows,
						held."table", held."column") using case when held.written then writer else agent end, kept, since, session;
				else
					execute format('update public.%1$I set %2$I = $1 where xmin::text::bigint >= $3 and (%2$I = any($2)) is not true and ' || rows,
						held."table", held."column") using session, kept, since;
				end if;
				failed := null;
				exit;
			exception when others then
				failed := held."table" || '.' || held."column" || ': ' || sqlerrm;
			end;
		end loop;
		refused := refused || case when failed is null then '{}' else array[failed] end;
	end loop;
	foreach step in array array[
		'update public.workflow_nodes set attributes = attributes || jsonb_build_object(''session'', $3)
			where xmin::text::bigint >= $1 and attributes ?& array[''task'', ''role''] and $2 is not null',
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

type hiddenWriteAgentKind int

const (
	hiddenByItsActor hiddenWriteAgentKind = iota
	hiddenByItsRow
	hiddenBehindItsPerson
)

type hiddenWriteAgent struct{ actor, session string }

type hiddenWriteDress struct {
	name                   string
	authored, named, items bool
}

// hiddenWriteDresses are what a drive's rows can hold of HIDDEN. A caller goes on to the next one until an answer accepts the
// write: some writes are the author's alone, and some are refused beside an open blocker.
var hiddenWriteDresses = []hiddenWriteDress{
	{name: "the agent wrote the rows", authored: true, named: true, items: true},
	{name: "the caller wrote the rows and the agent did the rest", named: true, items: true},
	{name: "the caller wrote the rows and the agent did the rest beside no item of HIDDEN", named: true},
	{name: "the rows as they were made beside items of HIDDEN", items: true},
}

type hiddenWriteReader struct {
	name, login string
	token       bool
	agent       hiddenWriteAgentKind
}

// hiddenWriteReaders are the callers outside HIDDEN. Each meets HIDDEN's agent in another form.
var hiddenWriteReaders = []hiddenWriteReader{
	{name: "a full member without the grant", login: sightOutsider, agent: hiddenByItsActor},
	{name: "a limited member", login: sightRestricted, agent: hiddenByItsRow},
	{name: "a token of the project", login: sightOutsider, token: true, agent: hiddenBehindItsPerson},
}

type hiddenWriteException struct {
	what, reason string
	at           string
	holds        func(route string, text shownAgentText) bool
}

// hiddenWriteExceptions are what an answer may still show of HIDDEN. The answer of at has to show it, so that an exception
// that is no longer needed fails.
func hiddenWriteExceptions() []hiddenWriteException {
	return []hiddenWriteException{
		{"a recipient of the write", "INFRA-10021 leaves a hidden recipient out: remove this once that is in", "PATCH /api/v2/issues/{key}",
			func(_ string, text shownAgentText) bool { return strings.HasPrefix(text.field, "write_recipients.") }},
		{"the agent of a definition", "a known leak of this base", "POST /api/v2/definitions",
			func(route string, text shownAgentText) bool {
				return strings.HasSuffix(route, "/definitions") && text.field == "agent.session"
			}},
		{"the stored session of a controller", "a known leak of this base", "PUT /api/v2/projects/{key}/controller",
			func(route string, text shownAgentText) bool {
				return strings.HasSuffix(route, "/controller") && text.is("session", "status_session")
			}},
		{"the session of a step", "a known leak of this base", "PUT /api/v2/issues/{key}/steps/{id}/rating",
			func(route string, text shownAgentText) bool {
				return strings.Contains(route, "/steps/{id}") && text.field == "session"
			}},
		{"an agent whose stored project alone is HIDDEN", "a known leak of this base", "POST /api/v1/asks/{id}/resolve",
			func(_ string, text shownAgentText) bool { return strings.Contains(text.value, hiddenWriteStoredAgent) }},
		{"the agent behind a person", "a known leak of this base", "POST /api/v1/asks/{id}/resolve",
			func(_ string, text shownAgentText) bool { return text.endsIn("act.session") }},
	}
}

// hiddenWriteRefusals are the routes that rightly accept nobody outside HIDDEN, by the end of their pattern. Their refusals
// are the answers that this walk searches.
var hiddenWriteRefusals = map[string]string{
	"/projects/{key}/access":                 "the project's owner alone changes who sees it",
	"/projects/{key}/access/persons/{email}": "the project's owner alone changes who sees it",
	"/artifacts/{id}/restores":               "the drive's document already holds the version that it names",
	"/search-records/{id}/opened-hits":       "a search belongs to the person who made it",
	"/going-requests/{id}/cancellation":      "a run belongs to the person who asked for it",
	"/going-runs/{id}/state":                 "a run belongs to the person who asked for it",
}

type hiddenWriteFieldKind struct {
	what, reason string
	alike        bool
	fields       *regexp.Regexp
}

// hiddenWriteFieldKinds sort the declared fields that the walk need not show one by one. Fields that are alike hold the same
// thing by the same rule, so one of them that shows HIDDEN speaks for all. The others can hold nothing of HIDDEN.
var hiddenWriteFieldKinds = []hiddenWriteFieldKind{
	{"an actor", "one rule hides an actor by its form, wherever it stands", true, regexp.MustCompile(`^\w+\.\w+\.id$`)},
	{"the written row and where it stands", "the request names or makes the row, and its issue, document and project are what the caller writes to", false,
		regexp.MustCompile(`^(AcceptSuggestionResponse|Comment\w*|Message(WithTrees|ReplyResult|Delivery)?|AcceptedMessageDelivery|IssueMessageResponse\w*|` +
			`Ask(WithTrees|WriteV2\w*|MentionResponse|RewriteAnswer|AnchorArtifact|BlockArtifact|Approval|ApprovalDocument)|Artifact(V2|Review)?|` +
			`Approval(RequestResponse|RequestV2)|Anchor|AnswerAgreement|AttestationSubject|BroadcastCreated|CheckResult(Retraction)?|CreatedProject|Project(V2)?|` +
			`DecisionKeep|Definition|DocumentRead|GoingRequest|Run|HandoffSummary|Holder|Inbox(Document|Issue)|Issue(PatchAnswer\w*|With\w+|DesignGates?|` +
			`RoleHolders|RoleHolderSet)?|LegionOutageRecord|MarkV2|SpecCheckResult)\.` +
			`(id|key|name|title|slug|ref|ref_key|issue|issue_key|\w*artifact_id|ask_id|message_id|comment_id|result_id|broadcast_id|pinned_items)$`)},
	{"a session that the caller names", "the request itself holds the id", false,
		regexp.MustCompile(`^(AskFollower|BroadcastRecipient|BroadcastExclusion|Artifact(V2)?)\.session_id$`)},
	{"a place in a document, a number or a credential of the caller", "it names no agent and no item", false,
		regexp.MustCompile(`\.(block_id|mark_id|envelope_id|check_block_id|question_block_id|content_sha256_source|rank_source|token_id|token_name|agent)$|` +
			`^(AskAnswerWithTrees|AskOptionWithTrees|CommentBody(Block)?V2|BlockPath(Entry)?|BlockTable(Cell|Row)|TablePosition|EditBlockPrecondition|ArtifactBlock)\.id$|` +
			`^(BlockAttributeValue\.name|TextWordingWithTrees\.title|CheckResult\.carried_from|SpecCheckRun\.\w+|SpecCheckRead\.run_id|SpecCheckRecorder\.session)$`)},
	{"another post of the same thread or issue", "a reply, an answer and a question stand in the issue of the post that they belong to", false,
		regexp.MustCompile(`\.(reply_to|in_reply_to|answers|reply_id|question_document)$|^ReplyBlock(WithTrees)?\.\w+$|^Advice(Declined)?Ask\.id$`)},
	{"a duplicate", "the check for duplicates reads the request's own project", false, regexp.MustCompile(`^DuplicateCandidate\.\w+$`)},
	{"a suggestion", "it stays in the project, but for the one that needs an embedder, which this server lacks", false,
		regexp.MustCompile(`^(WriteSuggestion|SearchOwner|SearchArtifactRef)\.\w+$`)},
}

type hiddenWriteWorld struct {
	f          *sightFixture
	tour       *routeTour
	agents     map[hiddenWriteAgentKind]hiddenWriteAgent
	types      map[apiVersion]answerTypes
	broker     *brokerCaller
	exceptions []hiddenWriteException
	needed     map[string]bool
	reported   map[string]bool
	undressed  map[string]int
}

func (types answerTypes) written(route apiRoute, status int) map[string]any {
	return openAPIAt(types.document, "paths", route.Pattern, strings.ToLower(route.Method), "responses", strconv.Itoa(status),
		"content", "application/json", "schema")
}

func newHiddenWriteWorld(t *testing.T) *hiddenWriteWorld {
	t.Helper()
	tour := newRouteTour(t)
	tour.served.deps.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: tour.database}, ids)
	}
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) {
		seedHiddenReads(t, tour, f)
		seedHiddenAgentInSeen(t, tour, f)
	})
	awaitBackgroundWrites(t, tour.served)
	tour.listener.mu.Lock()
	tour.listener.interests[f.hiddenSession] = []string{"notifications.dispatch.>"}
	tour.listener.sessions = append(tour.listener.sessions, map[string]any{
		"session_id": hiddenWriteStoredAgent, "state": envoy.StateLive, "capabilities": []string{"btw"},
	})
	tour.listener.mu.Unlock()
	expireStoredRoster(t, tour.served)
	seedExec(t, tour.database, "the functions that name HIDDEN's agent on a drive's rows", hiddenWriteFunctions)
	actor := f.lookup(`select author::text from comments where author->>'id' = $1 order by created_at limit 1`, f.hiddenSession)
	if !strings.Contains(actor, f.hiddenSession) {
		t.Fatalf("HIDDEN's agent is stored as %s", actor)
	}
	seedExec(t, tour.database, "store the project of an agent whose actor names none", `
		insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys) values ($1, $2, true, array[$2::text])`,
		hiddenWriteStoredAgent, sightHidden)
	return &hiddenWriteWorld{f: f, tour: tour, broker: newBrokerCaller(t),
		agents: map[hiddenWriteAgentKind]hiddenWriteAgent{
			hiddenByItsActor:      {actor: actor, session: f.hiddenSession},
			hiddenByItsRow:        {actor: fmt.Sprintf(`{"kind":"session","id":%q}`, hiddenWriteStoredAgent), session: hiddenWriteStoredAgent},
			hiddenBehindItsPerson: {actor: fmt.Sprintf(`{"kind":"user","id":"alice","act":{"session":%q,"session_proven":true}}`, f.hiddenSession), session: f.hiddenSession},
		},
		types:      map[apiVersion]answerTypes{apiV1: answerTypesOf(t, apiV1), apiV2: answerTypesOf(t, apiV2)},
		exceptions: hiddenWriteExceptions(), needed: map[string]bool{}, reported: map[string]bool{}, undressed: map[string]int{}}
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

// agentsTakeQuestions says whether HIDDEN's agents can be asked something beside their work. A rewrite waits a minute for the
// answer of a question's writer who can.
func (world *hiddenWriteWorld) agentsTakeQuestions(able bool) {
	capabilities := []string{}
	if able {
		capabilities = append(capabilities, "btw")
	}
	world.tour.listener.mu.Lock()
	defer world.tour.listener.mu.Unlock()
	for _, session := range world.tour.listener.sessions {
		if session["session_id"] == world.f.hiddenSession || session["session_id"] == hiddenWriteStoredAgent {
			session["capabilities"] = capabilities
		}
	}
}

func hiddenWriteDrives(t *testing.T) []compatibilityDrive {
	t.Helper()
	var drives []compatibilityDrive
	families := compatibilityDrives(t)
	for _, family := range slices.Sorted(maps.Keys(families)) {
		for _, drive := range families[family] {
			drives = append(drives, drive)
			if drive.route.Method == http.MethodPut && strings.HasSuffix(drive.route.Pattern, "/projects/{key}/controller") {
				drives = append(drives, compatibilityDrive{route: drive.route, name: drive.route.Method + " " + drive.route.Pattern + ": an older revision",
					setup: olderControllerRequest, status: http.StatusOK})
			}
		}
	}
	return drives
}

func olderControllerRequest(t *testing.T, tour *routeTour) tourRequest {
	t.Helper()
	project := tour.project(t)
	seedExec(t, tour.database, "publish a controller", `insert into project_controllers
		(project_key, session, status_session, written_at, publication_revision, published_session, published_status_session)
		values ($1, $2, $2, now(), 5, $2, $2)`, project, tourRecipient)
	caller, token := newBrokerCaller(t), "a-token-of-the-daemon-of-"+project
	tour.brokerSays(token, liveDaemonTokenOf(caller.jkt, project))
	return tourRequest{
		Path: map[string]string{"key": project},
		Body: map[string]any{"session": nil, "revision": 1, "actor": map[string]any{"kind": "session", "id": legionDaemonSessionPrefix + project}},
		As:   tourCaller{Token: token, Broker: caller},
	}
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
		prefix := sent.As.Token[len(PersonalAgentTokenPrefix) : len(PersonalAgentTokenPrefix)+agentTokenPrefixLength]
		scopes := world.keys(t, "the drive's token", `select unnest(scopes) from agent_tokens where prefix = $1`, prefix)
		sent.As = tourBearer(personalTokenOwnedBy(t, world.tour.database, reader.login, scopes...))
		return sent, true
	case sent.As.Broker != nil:
		world.tour.brokerAnswersMu.Lock()
		answer, told := world.tour.brokerAnswers[sent.As.Token]
		world.tour.brokerAnswersMu.Unlock()
		if !told || answer.Person == "" {
			return sent, first
		}
		answer.Person = reader.login
		token := "a-token-of-the-drive-" + uuid.NewString()
		world.tour.brokerSays(token, answer)
		sent.As = tourCaller{Token: token, Broker: sent.As.Broker}
		return sent, true
	}
	return sent, first
}

func hiddenWriteSessions(t *testing.T, sent tourRequest) []string {
	t.Helper()
	kept := []string{}
	if session := sent.Path["session_id"]; session != "" {
		kept = append(kept, session)
	}
	encoded, err := json.Marshal(sent.Body)
	if err != nil {
		t.Fatalf("encode the drive's body: %v", err)
	}
	var body struct {
		Actor struct {
			ID string `json:"id"`
		} `json:"actor"`
	}
	if upload, isUpload := sent.Body.(tourUpload); isUpload {
		_ = json.Unmarshal([]byte(upload.Fields["actor"]), &body.Actor)
	} else {
		_ = json.Unmarshal(encoded, &body)
	}
	if body.Actor.ID != "" {
		kept = append(kept, body.Actor.ID)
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

// nameItems ties each issue to HIDDEN's items on every side: its parent, its blocker, a child and an issue that it blocks.
func (world *hiddenWriteWorld) nameItems(t *testing.T, issues []string) {
	t.Helper()
	for _, key := range issues {
		blocked := map[string]any{"blocked_by": []string{world.f.hiddenChild}}
		both := maps.Clone(blocked)
		both["parent"] = world.f.hidden.issue
		if linked := dispatchRequest(t, world.tour.handler, http.MethodPatch, "/api/v1/issues/"+key, both, "alice"); linked.Code != http.StatusOK {
			dispatchRequest(t, world.tour.handler, http.MethodPatch, "/api/v1/issues/"+key, blocked, "alice")
		}
		for _, tie := range []map[string]any{{"parent": key}, {"blocked_by": []string{key}}} {
			tie["project"], tie["title"], tie["force"] = sightHidden, hiddenWriteTitle, true
			dispatchRequest(t, world.tour.handler, http.MethodPost, "/api/v1/issues", tie, "alice")
		}
	}
}

type hiddenWriteAnswer struct {
	call     sightCall
	response *httptest.ResponseRecorder
}

func (answer hiddenWriteAnswer) accepted() bool {
	return answer.response.Code >= 200 && answer.response.Code < 300
}

// send makes the drive's rows, dresses them, and sends its request as reader. It answers false where the reader cannot take the
// place of the drive's own caller, or where naming is asked for and the request names no session.
func (world *hiddenWriteWorld) send(t *testing.T, drive compatibilityDrive, dress hiddenWriteDress, reader hiddenWriteReader, naming bool) (hiddenWriteAnswer, bool) {
	t.Helper()
	database := world.tour.database
	world.agentsTakeQuestions(!strings.HasSuffix(drive.route.Pattern, "/rewrites"))
	world.tour.compatibilityPremortem = nil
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
	if naming && stands {
		sent, stands = world.askingFor(t, sent)
	}
	if !stands {
		return hiddenWriteAnswer{}, false
	}
	if dress.items {
		world.nameItems(t, world.keys(t, "the drive's issues", `select key from issues where xmin::text::bigint >= $1 and project_key = any($2) order by number`, since, projects))
		world.awaitWork(t)
	}
	if dress.named {
		var writer *string
		switch {
		case reader.token:
			writer = new(fmt.Sprintf(`{"kind":"session","id":%q}`, brokerTestSession))
		case sent.As.Login != "" || strings.HasPrefix(sent.As.Token, PersonalAgentTokenPrefix):
			writer = new(fmt.Sprintf(`{"kind":"user","id":%q}`, reader.login))
		}
		var refused []string
		agent := world.agents[reader.agent]
		if err := database.Pool.QueryRow(t.Context(), `select public.sight_dress($1, $2::jsonb, $3, $4::jsonb, $5, $6)`,
			since, agent.actor, agent.session, writer, hiddenWriteSessions(t, sent), dress.authored).Scan(&refused); err != nil {
			t.Fatalf("name HIDDEN's agent on the drive's rows: %v", err)
		}
		for _, reason := range refused {
			world.undressed[reason]++
		}
	}
	world.f.hiddenTexts = slices.Concat(hiddenAgentTexts, []string{hiddenWriteStoredAgent}, hiddenItemTexts(t, world.f))
	request := world.tour.request(t, drive.route, sent, "")
	encoded, err := json.Marshal(sent.Body)
	if err != nil {
		t.Fatalf("encode the drive's body: %v", err)
	}
	if sent.As.Cookie != nil {
		restore := compatibilityCommandSignIn(world.tour)
		defer restore()
	}
	target := request.URL.String()
	return hiddenWriteAnswer{call: sightCall{target: target, sent: []string{target, string(encoded)}}, response: world.tour.serve(request)}, true
}

func (world *hiddenWriteWorld) search(t *testing.T, drive compatibilityDrive, what string, reader hiddenWriteReader, answer hiddenWriteAnswer) {
	t.Helper()
	name := drive.route.Method + " " + drive.route.Pattern
	texts := world.f.shownHiddenTexts(answer.response.Body.String(), answer.call)
	for header, values := range answer.response.Header() {
		for _, value := range values {
			if world.f.hiddenIn(value, answer.call) {
				texts = append(texts, shownAgentText{field: "(header " + header + ")", value: value})
			}
		}
	}
	for _, text := range texts {
		if at := slices.IndexFunc(world.exceptions, func(exception hiddenWriteException) bool { return exception.holds(name, text) }); at >= 0 {
			world.needed[world.exceptions[at].what] = true
			t.Logf("KNOWN %s | %s | %s", world.exceptions[at].what, name, text.field)
			continue
		}
		if slices.ContainsFunc(hiddenAgentExceptions(), func(exception agentTextRule) bool { return exception.holds(name, text) }) {
			continue
		}
		if key := fmt.Sprintf("%s %t %s", name, answer.accepted(), text.field); !world.reported[key] {
			world.reported[key] = true
			t.Errorf("%s at %s to %s, where %s: %d, the field %q shows %q of HIDDEN: %.300q", name, answer.call.target, reader.name, what,
				answer.response.Code, text.field, world.f.hiddenTextsIn(text.value), text.value)
		}
	}
}

func (world *hiddenWriteWorld) walk(t *testing.T, drive compatibilityDrive) {
	t.Helper()
	name, accepted := drive.route.Method+" "+drive.route.Pattern, false
	for _, reader := range hiddenWriteReaders {
		for _, dress := range hiddenWriteDresses {
			answer, stands := world.send(t, drive, dress, reader, false)
			if !stands {
				break
			}
			t.Logf("ANSWER %s | %s | %s: %d", drive.name, reader.name, dress.name, answer.response.Code)
			world.search(t, drive, dress.name, reader, answer)
			if answer.accepted() {
				accepted = true
				break
			}
		}
	}
	if answer, stands := world.send(t, drive, hiddenWriteDress{}, hiddenWriteReaders[0], true); stands {
		t.Logf("ANSWER %s | %s | the request names the agent: %d", drive.name, hiddenWriteReaders[0].name, answer.response.Code)
		world.search(t, drive, "the request names the agent", hiddenWriteReaders[0], answer)
	}
	if contentSecurityRoute(drive.route) {
		_, path, _ := strings.Cut(strings.TrimPrefix(drive.route.Pattern, "/api/"), "/")
		if reason, refused := hiddenWriteRefusals["/"+path]; refused == accepted {
			t.Errorf("%s accepts a caller outside HIDDEN: %t, and hiddenWriteRefusals says %q", drive.name, accepted, reason)
		}
	}
	for _, exception := range world.exceptions {
		if exception.at == name && !world.needed[exception.what] {
			t.Errorf("%s shows %s no more, so its exception is not needed: remove it from hiddenWriteExceptions (%s)", name, exception.what, exception.reason)
		}
	}
}

func walkHiddenWrites(t *testing.T, part int) {
	t.Helper()
	t.Parallel()
	world := newHiddenWriteWorld(t)
	for at, drive := range hiddenWriteDrives(t) {
		if at%hiddenWriteParts == part-1 {
			t.Run(drive.name, func(t *testing.T) { world.walk(t, drive) })
		}
	}
	for _, reason := range slices.Sorted(maps.Keys(world.undressed)) {
		t.Logf("UNDRESSED %d %s", world.undressed[reason], reason)
	}
}

// TestNoWriteAnswerNamesAHiddenProjectsAgent sends every write route, at rows of a public project on which HIDDEN's agent stands
// wherever a person or a session can, and which HIDDEN's items surround, as callers who see neither. No answer, a refusal
// included, holds the agent's id or title, or the key, id or title of an item, but for what the request itself named and the
// exceptions of this walk and of the walk over the reads. TestAWritesAnswerNamesHiddenToWhoMaySeeIt is its control.
func TestNoWriteAnswerNamesAHiddenProjectsAgent(t *testing.T) {
	t.Parallel()
	for part := range hiddenWriteParts {
		t.Run(strconv.Itoa(part+1), func(t *testing.T) { walkHiddenWrites(t, part+1) })
	}
}

type hiddenWriteShown struct {
	mu              sync.Mutex
	declared, shown map[string]bool
	routes          map[string][]string
}

func (seen *hiddenWriteShown) missing(fields []string) []string {
	seen.mu.Lock()
	defer seen.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(fields), func(field string) bool {
		return seen.shown[field] || slices.ContainsFunc(hiddenWriteFieldKinds, func(kind hiddenWriteFieldKind) bool {
			return !kind.alike && kind.fields.MatchString(field)
		})
	})
}

// TestAWritesAnswerNamesHiddenToWhoMaySeeIt is the control of the walk: with every project public, each field that the answer of
// a write of content declares, and that can name an agent or an item, shows one of HIDDEN. hiddenWriteFieldKinds says which
// fields need not, and a field that shows one all the same fails there.
func TestAWritesAnswerNamesHiddenToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	const lanes = 4
	seen := &hiddenWriteShown{declared: map[string]bool{}, shown: map[string]bool{}, routes: map[string][]string{}}
	drives := slices.DeleteFunc(hiddenWriteDrives(t), func(drive compatibilityDrive) bool { return !contentSecurityRoute(drive.route) })
	t.Run("lanes", func(t *testing.T) {
		for lane := range lanes {
			t.Run(strconv.Itoa(lane), func(t *testing.T) {
				t.Parallel()
				world := newHiddenWriteWorld(t)
				world.f.hiddenNoLonger(t)
				for at := lane; at < len(drives); at += lanes {
					t.Run(drives[at].name, func(t *testing.T) { world.show(t, drives[at], seen) })
				}
			})
		}
	})
	for _, field := range seen.missing(slices.Sorted(maps.Keys(seen.declared))) {
		if alike := slices.IndexFunc(hiddenWriteFieldKinds, func(kind hiddenWriteFieldKind) bool { return kind.alike && kind.fields.MatchString(field) }); alike >= 0 &&
			slices.ContainsFunc(slices.Collect(maps.Keys(seen.shown)), hiddenWriteFieldKinds[alike].fields.MatchString) {
			continue
		}
		t.Errorf("%s shows nothing of HIDDEN with every project public, so the walk could not see it leak, at %s", field,
			strings.Join(slices.Compact(slices.Sorted(slices.Values(seen.routes[field]))), ", "))
	}
	for _, kind := range hiddenWriteFieldKinds {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(seen.declared)), kind.fields.MatchString) {
			t.Errorf("no answer declares %s: remove it from hiddenWriteFieldKinds (%s)", kind.what, kind.reason)
		}
		for _, field := range slices.Sorted(maps.Keys(seen.shown)) {
			if !kind.alike && kind.fields.MatchString(field) {
				t.Errorf("%s shows something of HIDDEN, and hiddenWriteFieldKinds calls it %s: %s", field, kind.what, kind.reason)
			}
		}
	}
	t.Logf("SHOWN %q", slices.Sorted(maps.Keys(seen.shown)))
}

func (world *hiddenWriteWorld) show(t *testing.T, drive compatibilityDrive, seen *hiddenWriteShown) {
	t.Helper()
	types := world.types[drive.route.Version]
	schema := types.written(drive.route, drive.status)
	if schema == nil {
		return
	}
	var fields []string
	types.declared(schema, "", "", nil, func(field string) { fields = append(fields, field) })
	seen.mu.Lock()
	for _, field := range fields {
		seen.declared[field] = true
		seen.routes[field] = append(seen.routes[field], drive.route.Method+" "+drive.route.Pattern)
	}
	seen.mu.Unlock()
	for _, naming := range []bool{false, true} {
		for _, dress := range hiddenWriteDresses[:3] {
			if len(seen.missing(fields)) == 0 || naming && dress.authored {
				continue
			}
			answer, stands := world.send(t, drive, dress, hiddenWriteReaders[0], naming)
			if !stands {
				break
			}
			var body any
			if !answer.accepted() || json.Unmarshal(answer.response.Body.Bytes(), &body) != nil {
				continue
			}
			call := answer.call
			if naming {
				call.sent = nil
			}
			seen.mu.Lock()
			types.shown(schema, "", "", body, func(field, text string) {
				if world.f.hiddenIn(text, call) {
					seen.shown[field] = true
				}
			})
			seen.mu.Unlock()
		}
	}
}
