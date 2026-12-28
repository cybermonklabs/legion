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
create function public.sight_dress(since bigint, agent jsonb, session text, writer jsonb, kept text[], authored boolean, item text, login text)
returns text[] language plpgsql as $$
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
			and c.relname !~ '^(agent_|session_|user_|going_|request_key|route_roster|podview|people|project_access|write_suggestions|broker_|github_|merge_|delivery_|deploys|new_issue|issue_facts|text_tree)'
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
			exception
				when unique_violation then failed := null;
				when others then failed := held."table" || '.' || held."column" || ': ' || sqlerrm;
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
			on conflict do nothing',
		'update public.search_records set caller_kind = ''user'', caller_id = $4->>''id'' where xmin::text::bigint >= $1 and $4 is not null',
		'update public.going_requests set author = $4 where xmin::text::bigint >= $1 and $4 is not null',
		'update public.going_runs set author_login = $4->>''id'' where xmin::text::bigint >= $1 and $4 is not null',
		'update public.messages set target = ''session:'' || $3 where xmin::text::bigint >= $1 and target like ''session:%''
			and (substr(target, 9) = any($7)) is not true and $2 is not null',
		'insert into public.comment_mentions (comment_id, target, delivery, resolved_session_id, added_at)
			select id, ''session:'' || $3, ''btw'', $3, now() from public.comments where xmin::text::bigint >= $1 and issue_key is not null and $2 is not null
			on conflict do nothing',
		'insert into public.comment_deliveries (comment_id, target, attempt, delivery, session_id, state, requested_by)
			select id, ''session:'' || $3, 1, ''btw'', $3, ''sent'', $2 from public.comments where xmin::text::bigint >= $1 and issue_key is not null
			on conflict do nothing',
		'insert into public.answer_agreements (login, ask_id, answer_event_id, answer_at, session)
			select $6, a.id, e.id, e.created_at, $3 from public.asks a join public.events e on e.type = ''ask.answered'' and e.payload->>''id'' = a.id::text
			where a.xmin::text::bigint >= $1 and $2 is not null on conflict do nothing',
		'update public.check_results set check_issue_key = $5, check_artifact_id = (
				select id from public.artifacts where issue_key = $5 and kind = ''doc'' order by created_at limit 1)
			where xmin::text::bigint >= $1 and $5 is not null',
		'delete from public.design_gates where issue = $5 and step = ''spec''',
		'insert into public.design_gates (issue, step, artifact_id, holds)
			select $5, ''spec'', id::text, true from public.artifacts where xmin::text::bigint >= $1 and kind = ''doc'' and $5 is not null on conflict do nothing'
	] loop
		begin
			execute step using since, agent, session, case when not authored and writer->>'kind' = 'user' then writer end, item, login, kept;
		exception
			when unique_violation then null;
			when others then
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

// hiddenWriteExceptions are what an answer may still show of HIDDEN. An answer of the drive at has to show it, so that an
// exception that is no longer needed fails.
func hiddenWriteExceptions() []hiddenWriteException {
	const plain = "INFRA-10020 hides an agent wherever its id stands alone: remove this once that is in"
	return []hiddenWriteException{
		{"a recipient of the write", plain, "PATCH /api/v2/issues/{key}",
			func(_ string, text shownAgentText) bool { return strings.HasPrefix(text.field, "write_recipients.") }},
		{"the session that a mention or a delivery reached", plain, "POST /api/v2/comments/{id}/deliveries",
			func(_ string, text shownAgentText) bool {
				return !text.targeted && text.endsIn("mentions[].session_id", "deliveries[].session_id", "deliveries[].error", "deliveries[].resolve_error")
			}},
		{"the recorder of a result", plain, "PUT /api/v2/results/{id}/state",
			func(route string, text shownAgentText) bool {
				return strings.Contains(route, "/results") && text.is("session")
			}},
		{"the token behind an answer", plain, "PUT /api/v1/asks/{id}/agreement",
			func(_ string, text shownAgentText) bool { return text.endsIn("through_token.session") }},
		{"the session of a run's receipt", plain, "PUT /api/v2/issues/{key}/runs/{run}/report-applications/{receipt}",
			func(route string, text shownAgentText) bool {
				return strings.Contains(route, "/runs/{run}/") && text.is("session")
			}},
		{"the session of a step", plain, "PUT /api/v2/issues/{key}/steps/{id}/rating",
			func(route string, text shownAgentText) bool {
				return strings.Contains(route, "/steps/{id}") && text.field == "session"
			}},
		{"the agent of a definition", "a known leak of this base", "POST /api/v2/definitions",
			func(route string, text shownAgentText) bool {
				return strings.HasSuffix(route, "/definitions") && text.field == "agent.session"
			}},
		{"the stored session of a controller", "a known leak of this base", "PUT /api/v2/projects/{key}/controller: an older revision",
			func(route string, text shownAgentText) bool {
				return strings.HasSuffix(route, "/controller") && text.is("session", "status_session")
			}},
		{"an agent whose stored project alone is HIDDEN", "a known leak of this base", "POST /api/v1/asks/{id}/resolve: retracted",
			func(_ string, text shownAgentText) bool { return strings.Contains(text.value, hiddenWriteStoredAgent) }},
		{"the agent behind a person", "a known leak of this base", "POST /api/v1/asks/{id}/resolve: retracted",
			func(_ string, text shownAgentText) bool { return text.endsIn("act.session") }},
	}
}

// hiddenWriteRefusals are the routes that rightly accept nobody outside HIDDEN, by the end of their pattern. Their refusals
// are the answers that this walk searches.
var hiddenWriteRefusals = map[string]string{
	"/projects/{key}/access":                 "the project's owner alone changes who sees it",
	"/projects/{key}/access/persons/{email}": "the project's owner alone changes who sees it",
	"/artifacts/{id}/restores":               "the drive's document already holds the version that it names",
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
	{"a document of an issue", "each stands on the row of the same issue", true, regexp.MustCompile(`^Issue\.\w+_artifact_id$`)},
	{"the written row and where it stands", "the request names or makes the row; its issue, document and project are what the caller writes to, " +
		"and an approval request, a copied question and the components of an issue stay with one owner", false,
		regexp.MustCompile(`^(AcceptSuggestionResponse|Comment\w*|Message(WithTrees|ReplyResult|Delivery)?|AcceptedMessageDelivery|IssueMessageResponse\w*|` +
			`Ask(WithTrees|WriteV2\w*|MentionResponse|RewriteAnswer|AnchorArtifact|BlockArtifact|Approval|ApprovalDocument)|` +
			`Artifact(V2|Review|Approval|ApprovalWithTrees)?|Approval(RequestResponse|RequestV2)|MovedApproval(Request|Document)|Anchor|AnswerAgreement|` +
			`AttestationSubject|BroadcastCreated|CheckResult(Retraction)?|CreatedProject|Project(V2)?|DecisionKeep|Definition|DocumentRead|TextAsk|` +
			`Going(Request|Cancellation|RunWithPlan)|Run|HandoffSummary|Holder|Inbox(Document|Issue)|IssueComponents|` +
			`Issue(PatchAnswer\w*|With\w+|DesignGates?|RoleHolders|RoleHolderSet)|LegionOutageRecord|MarkV2|Premortem\w+|SearchOpenedHit|SpecCheckResult|` +
			`WriteRecipientAttempt)\.` +
			`(id|ids|key|name|title|slug|ref|ref_key|address|moved_to|issue|issue_key|artifact_id|(scope|plan|decisions|primary|verification)_artifact_id|ask_id|` +
			`message_id|comment_id|result_id|broadcast_id|search_id|item_id|pinned_items|copied_from|copied_from_document|inherited_from)$`)},
	{"a session that the caller names, or the caller itself", "the caller knows the id", false,
		regexp.MustCompile(`^((AskFollower|BroadcastRecipient|BroadcastExclusion|Artifact(V2)?|AcceptedMessageDelivery)\.session_id|HandoffSummary\.step_session|` +
			`IssueRoleHolder(Set)?Record\.session|CheckResultRetraction\.session|IssueMessageResponse\w*\.target|ArtifactReview\.parent_issue_key)$`)},
	{"a place in a document, a number or a credential of the caller", "it names no agent and no item", false,
		regexp.MustCompile(`\.(block_id|mark_id|envelope_id|check_block_id|question_block_id|content_sha256_source|rank_source|token_id|token_name|agent)$|` +
			`^(AskAnswerWithTrees|AskOptionWithTrees|CommentBody(Block)?V2|BlockPath(Entry)?|BlockTable(Cell|Row)|TablePosition|EditBlockPrecondition|ArtifactBlock)\.id$|` +
			`^(BlockAttributeValue\.name|TextWordingWithTrees\.title|CheckResult\.carried_from|SpecCheckRun\.\w+|SpecCheckRead\.run_id|SpecCheckRecorder\.session)$`)},
	{"another post of the same thread or issue", "a reply, an answer and a question stand in the issue of the post that they belong to", false,
		regexp.MustCompile(`\.(reply_to|in_reply_to|answers|reply_id|question_document)$|^ReplyBlock(WithTrees)?\.\w+$|^Advice(Declined)?Ask\.id$`)},
	{"a priority", "it belongs to no project", false, regexp.MustCompile(`^IssueAdvance\.id$`)},
	{"a duplicate", "the check for duplicates reads the request's own project", false, regexp.MustCompile(`^DuplicateCandidate\.\w+$`)},
	{"a suggestion", "it stays in the project, but for the one that needs an embedder, which this server lacks", false,
		regexp.MustCompile(`^(WriteSuggestion|SearchOwner|SearchArtifactRef)\.\w+$`)},
	{"an issue in a rank order", "the request names the issues, and TestDeliveryRankOrderHidesPrivateDoneBoundaries holds the rest", false,
		regexp.MustCompile(`^(OrderEntry|RankLink|StackLending)\.\w+$`)},
	{"what the spec form could not read", "TestTheSpecFormNamesNoRootItsReaderMayNotRead and TestTheSpecFormTellsNoReaderATermOrFindingOfAHiddenIssue hold it", false,
		regexp.MustCompile(`^SpecForm\w+\.\w+$`)},
	{"an item of a command-bar run", "TestAPlanHidesAHolderThatItsPersonMayNotSee and TestCommandReversalNamesNoLaterAgentOfAHiddenProject hold it", false,
		regexp.MustCompile(`^(GoingPlanRow\.\w+|(GoingRunWithPlan|Run)\.issues|UndoWriter\.id)$`)},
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
			switch name := drive.route.Method + " " + drive.route.Pattern; name {
			case "PUT /api/v1/projects/{key}/controller", "PUT /api/v2/projects/{key}/controller":
				if !slices.ContainsFunc(drives, func(held compatibilityDrive) bool { return held.name == name+": an older revision" }) {
					drives = append(drives, compatibilityDrive{route: drive.route, name: name + ": an older revision", setup: olderControllerRequest, status: http.StatusOK})
				}
			case "POST /api/v1/issues/{key}/artifacts":
				if drive.name == name {
					drives = append(drives, compatibilityDrive{route: drive.route, name: name + ": a version past an approval",
						setup: versionPastAnApprovalRequest, status: http.StatusCreated})
				}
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

func versionPastAnApprovalRequest(t *testing.T, tour *routeTour) tourRequest {
	t.Helper()
	issue := tour.issue(t).Key
	owner := "/api/v1/issues/" + issue
	document := uploadDocument(t, tour.handler, owner, "gated.md", "# Gated\n\nThe approved text.\n").Artifact.ID
	requireTaken(t, "approve the document", dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/artifacts/"+document+"/reviews",
		map[string]any{"state": "approved"}, "alice"), http.StatusCreated)
	return tourRequest{
		Path: map[string]string{"key": issue},
		Body: map[string]any{"name": "gated.md", "content": "# Gated\n\nA later text.\n", "precondition": uploadBaseNamed(t, tour.handler, owner+"/artifacts", "gated.md")},
		As:   tourPerson("alice"),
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

func (world *hiddenWriteWorld) askingFor(t *testing.T, sent tourRequest, naming hiddenWriteNaming) (tourRequest, bool) {
	t.Helper()
	asked := false
	named := func(text string) string {
		for _, session := range []string{tourRecipient, tourSession} {
			hidden := world.f.hiddenSession
			if naming == hiddenWriteNamesRole {
				session, hidden = "session:"+session, "role:"+sightHiddenRole
			}
			asked = asked || strings.Contains(text, session)
			text = strings.ReplaceAll(text, session, hidden)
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

type hiddenWriteNaming string

const (
	hiddenWriteNamesNobody hiddenWriteNaming = ""
	hiddenWriteNamesAgent  hiddenWriteNaming = "the request names the agent"
	hiddenWriteNamesRole   hiddenWriteNaming = "the request names the agent's role"
)

var hiddenWriteNamings = []hiddenWriteNaming{hiddenWriteNamesAgent, hiddenWriteNamesRole}

// send makes the drive's rows, dresses them, and sends its request as reader. It answers false where the reader cannot take the
// place of the drive's own caller, or where the request names no session that naming could replace.
func (world *hiddenWriteWorld) send(t *testing.T, drive compatibilityDrive, dress hiddenWriteDress, reader hiddenWriteReader, naming hiddenWriteNaming) (hiddenWriteAnswer, bool) {
	t.Helper()
	database := world.tour.database
	world.agentsTakeQuestions(!strings.HasSuffix(drive.route.Pattern, "/rewrites") &&
		(naming == hiddenWriteNamesNobody || !strings.HasSuffix(drive.route.Pattern, "/broadcasts")))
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
	if naming != hiddenWriteNamesNobody && stands {
		sent, stands = world.askingFor(t, sent, naming)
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
		var item *string
		if dress.items {
			item = &world.f.hidden.issue
		}
		var refused []string
		agent := world.agents[reader.agent]
		if err := database.Pool.QueryRow(t.Context(), `select public.sight_dress($1, $2::jsonb, $3, $4::jsonb, $5, $6, $7, $8)`,
			since, agent.actor, agent.session, writer, hiddenWriteSessions(t, sent), dress.authored, item, reader.login).Scan(&refused); err != nil {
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
		typed := text
		typed.value = strings.ReplaceAll(text.value, hiddenWriteStoredAgent, sightHiddenSession)
		if slices.ContainsFunc(hiddenAgentExceptions(), func(exception agentTextRule) bool { return exception.holds(name, typed) }) {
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
	accepted := false
	for _, reader := range hiddenWriteReaders {
		for _, dress := range hiddenWriteDresses {
			answer, stands := world.send(t, drive, dress, reader, hiddenWriteNamesNobody)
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
	for _, naming := range hiddenWriteNamings {
		if answer, stands := world.send(t, drive, hiddenWriteDress{}, hiddenWriteReaders[0], naming); stands {
			t.Logf("ANSWER %s | %s | %s: %d", drive.name, hiddenWriteReaders[0].name, naming, answer.response.Code)
			world.search(t, drive, string(naming), hiddenWriteReaders[0], answer)
		}
	}
	if contentSecurityRoute(drive.route) {
		_, path, _ := strings.Cut(strings.TrimPrefix(drive.route.Pattern, "/api/"), "/")
		if reason, refused := hiddenWriteRefusals["/"+path]; refused == accepted {
			t.Errorf("%s accepts a caller outside HIDDEN: %t, and hiddenWriteRefusals says %q", drive.name, accepted, reason)
		}
	}
	for _, exception := range world.exceptions {
		if exception.at == drive.name && !world.needed[exception.what] {
			t.Errorf("%s shows %s no more, so its exception is not needed: remove it from hiddenWriteExceptions (%s)", drive.name, exception.what, exception.reason)
		}
	}
}

// walkHiddenWrites sends the routes of one part as callers outside HIDDEN, at rows of a public project on which HIDDEN's agent
// stands wherever a person or a session can, and which HIDDEN's items surround. No answer, a refusal included, holds the
// agent's id or title, or the key, id or title of an item, but for what the request itself named and the exceptions of this
// walk and of the walk over the reads.
func walkHiddenWrites(t *testing.T, part int) {
	t.Helper()
	t.Parallel()
	if !strings.HasSuffix(t.Name(), "Agent"+strconv.Itoa(part)) {
		t.Fatalf("%s walks part %d", t.Name(), part)
	}
	world := newHiddenWriteWorld(t)
	for at, drive := range hiddenWriteDrives(t) {
		if at%hiddenWriteParts == part-1 {
			t.Run(drive.name, func(t *testing.T) { world.walk(t, drive) })
		}
	}
	for _, reason := range slices.Sorted(maps.Keys(world.undressed)) {
		t.Errorf("%d times the agent could not be named on a drive's rows: %s", world.undressed[reason], reason)
	}
}

// Every write route is sent by one of these tests: an array of another length does not compile.
var _ [hiddenWriteParts]func(*testing.T) = [...]func(*testing.T){
	TestNoWriteAnswerNamesAHiddenProjectsAgent1, TestNoWriteAnswerNamesAHiddenProjectsAgent2, TestNoWriteAnswerNamesAHiddenProjectsAgent3,
	TestNoWriteAnswerNamesAHiddenProjectsAgent4, TestNoWriteAnswerNamesAHiddenProjectsAgent5, TestNoWriteAnswerNamesAHiddenProjectsAgent6,
	TestNoWriteAnswerNamesAHiddenProjectsAgent7, TestNoWriteAnswerNamesAHiddenProjectsAgent8, TestNoWriteAnswerNamesAHiddenProjectsAgent9,
	TestNoWriteAnswerNamesAHiddenProjectsAgent10, TestNoWriteAnswerNamesAHiddenProjectsAgent11, TestNoWriteAnswerNamesAHiddenProjectsAgent12,
	TestNoWriteAnswerNamesAHiddenProjectsAgent13, TestNoWriteAnswerNamesAHiddenProjectsAgent14, TestNoWriteAnswerNamesAHiddenProjectsAgent15,
	TestNoWriteAnswerNamesAHiddenProjectsAgent16, TestNoWriteAnswerNamesAHiddenProjectsAgent17, TestNoWriteAnswerNamesAHiddenProjectsAgent18,
	TestNoWriteAnswerNamesAHiddenProjectsAgent19, TestNoWriteAnswerNamesAHiddenProjectsAgent20, TestNoWriteAnswerNamesAHiddenProjectsAgent21,
	TestNoWriteAnswerNamesAHiddenProjectsAgent22, TestNoWriteAnswerNamesAHiddenProjectsAgent23, TestNoWriteAnswerNamesAHiddenProjectsAgent24,
}

func TestNoWriteAnswerNamesAHiddenProjectsAgent1(t *testing.T)  { walkHiddenWrites(t, 1) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent2(t *testing.T)  { walkHiddenWrites(t, 2) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent3(t *testing.T)  { walkHiddenWrites(t, 3) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent4(t *testing.T)  { walkHiddenWrites(t, 4) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent5(t *testing.T)  { walkHiddenWrites(t, 5) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent6(t *testing.T)  { walkHiddenWrites(t, 6) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent7(t *testing.T)  { walkHiddenWrites(t, 7) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent8(t *testing.T)  { walkHiddenWrites(t, 8) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent9(t *testing.T)  { walkHiddenWrites(t, 9) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent10(t *testing.T) { walkHiddenWrites(t, 10) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent11(t *testing.T) { walkHiddenWrites(t, 11) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent12(t *testing.T) { walkHiddenWrites(t, 12) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent13(t *testing.T) { walkHiddenWrites(t, 13) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent14(t *testing.T) { walkHiddenWrites(t, 14) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent15(t *testing.T) { walkHiddenWrites(t, 15) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent16(t *testing.T) { walkHiddenWrites(t, 16) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent17(t *testing.T) { walkHiddenWrites(t, 17) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent18(t *testing.T) { walkHiddenWrites(t, 18) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent19(t *testing.T) { walkHiddenWrites(t, 19) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent20(t *testing.T) { walkHiddenWrites(t, 20) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent21(t *testing.T) { walkHiddenWrites(t, 21) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent22(t *testing.T) { walkHiddenWrites(t, 22) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent23(t *testing.T) { walkHiddenWrites(t, 23) }
func TestNoWriteAnswerNamesAHiddenProjectsAgent24(t *testing.T) { walkHiddenWrites(t, 24) }

type hiddenWriteShown struct {
	mu              sync.Mutex
	declared, shown map[string]bool
	routes          map[string][]string
}

func (seen *hiddenWriteShown) missing(fields []string) []string {
	seen.mu.Lock()
	defer seen.mu.Unlock()
	shown := slices.Collect(maps.Keys(seen.shown))
	return slices.DeleteFunc(slices.Clone(fields), func(field string) bool {
		return seen.shown[field] || slices.ContainsFunc(hiddenWriteFieldKinds, func(kind hiddenWriteFieldKind) bool {
			return kind.fields.MatchString(field) && (!kind.alike || slices.ContainsFunc(shown, kind.fields.MatchString))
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
	if schema == nil || drive.status >= http.StatusMultipleChoices {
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
	record := func(answer hiddenWriteAnswer) {
		var body any
		if !answer.accepted() || json.Unmarshal(answer.response.Body.Bytes(), &body) != nil {
			return
		}
		seen.mu.Lock()
		defer seen.mu.Unlock()
		types.shown(schema, "", "", body, func(field, text string) {
			if world.f.hiddenIn(text, answer.call) {
				seen.shown[field] = true
			}
		})
	}
	for _, dress := range hiddenWriteDresses {
		if len(seen.missing(fields)) == 0 {
			return
		}
		answer, stands := world.send(t, drive, dress, hiddenWriteReaders[0], hiddenWriteNamesNobody)
		if !stands {
			break
		}
		record(answer)
	}
	for _, naming := range hiddenWriteNamings {
		if len(seen.missing(fields)) == 0 {
			return
		}
		if answer, stands := world.send(t, drive, hiddenWriteDress{}, hiddenWriteReaders[0], naming); stands {
			record(answer)
		}
	}
}
