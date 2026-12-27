package storetest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

var ownerRunFunctions = struct {
	sync.Mutex
	templates, names map[string]bool
}{templates: map[string]bool{}, names: map[string]bool{}}

func learnOwnerRunFunctions(ctx context.Context, template string, q store.Queryer) error {
	ownerRunFunctions.Lock()
	defer ownerRunFunctions.Unlock()
	if ownerRunFunctions.templates[template] {
		return nil
	}
	var names []string
	if err := q.QueryRow(ctx, `select array(
		select proname::text from pg_proc where prosecdef and pronamespace = 'public'::regnamespace)`).Scan(&names); err != nil {
		return fmt.Errorf("read the functions that run as their owner: %w", err)
	}
	for _, name := range names {
		ownerRunFunctions.names[strings.ToLower(name)] = true
	}
	ownerRunFunctions.templates[template] = true
	return nil
}

func mayCallOwnerRunFunction(sql string) bool {
	text := strings.ToLower(sql)
	ownerRunFunctions.Lock()
	defer ownerRunFunctions.Unlock()
	for name := range ownerRunFunctions.names {
		if strings.Contains(text, name) {
			return true
		}
	}
	return false
}

var parserTrapped atomic.Bool

func publicCallsIn(sql string) (names []string, err error) {
	if parserTrapped.Load() {
		return nil, errors.New("the SQL parser trapped earlier in this process")
	}
	defer func() {
		if trap := recover(); trap != nil {
			parserTrapped.Store(true)
			names, err = nil, fmt.Errorf("the SQL parser trapped: %v", trap)
		}
	}()
	tree, err := pgquery.Parse(sql)
	if err != nil {
		return nil, err
	}
	eachMessage(tree.ProtoReflect(), func(message protoreflect.Message) {
		call, ok := message.Interface().(*pg_query.FuncCall)
		if !ok {
			return
		}
		parts := call.GetFuncname()
		if last := len(parts) - 1; last == 0 || last > 0 && parts[last-1].GetString_().GetSval() == "public" {
			names = append(names, strings.ToLower(parts[last].GetString_().GetSval()))
		}
	})
	return names, nil
}

func eachMessage(message protoreflect.Message, visit func(protoreflect.Message)) {
	visit(message)
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case field.Kind() != protoreflect.MessageKind:
		case field.IsList():
			list := value.List()
			for index := range list.Len() {
				eachMessage(list.Get(index).Message(), visit)
			}
		default:
			eachMessage(value.Message(), visit)
		}
		return true
	})
}

type catalogBody struct {
	Name       string
	OwnerRun   bool
	Executable bool
	View       bool
	Text       string
}

func readBodies(ctx context.Context, tx pgx.Tx) (map[string]catalogBody, error) {
	rows, err := tx.Query(ctx, `
		select p.proname::text, p.prosecdef,
			p.prosecdef and p.prorettype <> 'pg_catalog.trigger'::regtype
				and has_function_privilege($1::name, p.oid, 'EXECUTE'),
			false, lower(pg_get_functiondef(p.oid))
		from pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.prokind in ('f', 'p') and not exists (select from pg_depend d
			where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
		union all
		select c.relname::text, false, false, true, lower(pg_get_viewdef(c.oid))
		from pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'v' and not exists (select from pg_depend d
			where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')`, store.RequestRole)
	if err != nil {
		return nil, fmt.Errorf("read the functions and views: %w", err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowToStructByPos[catalogBody])
	if err != nil {
		return nil, fmt.Errorf("read the functions and views: %w", err)
	}
	bodies := map[string]catalogBody{}
	for _, body := range read {
		key := strings.ToLower(body.Name)
		held := bodies[key]
		if held.Name == "" {
			held.Name = body.Name
		}
		held.OwnerRun = held.OwnerRun || body.OwnerRun
		held.Executable = held.Executable || body.Executable
		held.View = held.View || body.View
		if held.Text != "" {
			held.Text += "\n" + body.Text
		} else {
			held.Text = body.Text
		}
		bodies[key] = held
	}
	return bodies, nil
}

func (c checkCatalog) calledIn(sql string) ([]string, error) {
	names, err := publicCallsIn(sql)
	if err != nil {
		return nil, fmt.Errorf("the functions that it calls cannot be read: %w", err)
	}
	called := slices.DeleteFunc(names, func(name string) bool {
		body, known := c.bodies[name]
		return !known || body.View
	})
	slices.Sort(called)
	return slices.Compact(called), nil
}

var (
	bodyWord    = regexp.MustCompile(`[a-z_][a-z0-9_]*`)
	dynamicSQL  = regexp.MustCompile(`\bexecute\b`)
	nameLiteral = regexp.MustCompile(`'[a-z_][a-z0-9_]*(?:\([a-z0-9_, \[\]]*\))?'`)
)

// viewerFunctions are the functions by which every policy asks what the viewer sees. Each is judged by its own calls,
// and a function that asks them by its other reads.
var viewerFunctions = []string{"dispatch_privacy_active", "dispatch_viewer_projects"}

// reachedFrom does not count a name that is a whole string literal, such as 'asks' in to_regclass('asks'): the text
// names the relation and reads no row of it. Where a reached function builds SQL, the literal can become a table that
// this SQL reads, so there each one counts.
func (c checkCatalog) reachedFrom(function string) (tables []string, dynamic bool) {
	if tables, dynamic = c.namedFrom(function, false); !dynamic {
		tables, _ = c.namedFrom(function, true)
	}
	return tables, dynamic
}

func (c checkCatalog) namedFrom(function string, withoutLiterals bool) (tables []string, dynamic bool) {
	reached, seen := map[string]bool{}, map[string]bool{}
	tableNamed := map[string]string{}
	for table := range c.protected {
		tableNamed[strings.ToLower(table)] = table
	}
	for pending := []string{function}; len(pending) > 0; {
		name := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if seen[name] {
			continue
		}
		seen[name] = true
		text := c.bodies[name].Text
		dynamic = dynamic || dynamicSQL.MatchString(text)
		if withoutLiterals {
			text = nameLiteral.ReplaceAllString(text, "''")
		}
		for _, word := range bodyWord.FindAllString(text, -1) {
			if table, known := tableNamed[word]; known {
				reached[table] = true
			}
			if _, known := c.bodies[word]; known && !seen[word] && !slices.Contains(viewerFunctions, word) {
				pending = append(pending, word)
			}
		}
	}
	return slices.Sorted(maps.Keys(reached)), dynamic
}

type scanCount struct {
	Relation, Table           string
	Index                     bool
	Scans, Returned, Inserted int64
	Fetched                   int64
}

func scanCounts(ctx context.Context, tx pgx.Tx) (map[string]scanCount, error) {
	rows, err := tx.Query(ctx, `
		select c.relname::text, root.relname::text, false, pg_stat_get_xact_numscans(c.oid),
			pg_stat_get_xact_tuples_returned(c.oid), pg_stat_get_xact_tuples_inserted(c.oid), pg_stat_get_xact_tuples_fetched(c.oid)
		from pg_class c join pg_class root on root.oid = coalesce(pg_partition_root(c.oid)::oid, c.oid)
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'r'
		union all
		select i.relname::text, root.relname::text, true, pg_stat_get_xact_numscans(i.oid),
			pg_stat_get_xact_tuples_returned(i.oid), 0::bigint, pg_stat_get_xact_tuples_fetched(i.oid)
		from pg_index x join pg_class i on i.oid = x.indexrelid join pg_class c on c.oid = x.indrelid
			join pg_class root on root.oid = coalesce(pg_partition_root(c.oid)::oid, c.oid)
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'r'`)
	if err != nil {
		return nil, fmt.Errorf("read the transaction's scan counters: %w", err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowToStructByPos[scanCount])
	if err != nil {
		return nil, fmt.Errorf("read the transaction's scan counters: %w", err)
	}
	counts := map[string]scanCount{}
	for _, count := range read {
		counts[count.Relation] = count
	}
	return counts, nil
}

type tableReads struct{ wholeScans, indexScans, found, widest, inserted int64 }

func readsBetween(before, after map[string]scanCount) map[string]tableReads {
	reads := map[string]tableReads{}
	for relation, count := range after {
		scans, returned := count.Scans-before[relation].Scans, count.Returned-before[relation].Returned
		table := reads[count.Table]
		table.found += count.Fetched - before[relation].Fetched
		if !count.Index {
			table.wholeScans += scans
			table.inserted += count.Inserted - before[relation].Inserted
		} else if scans > 0 {
			table.indexScans += scans
			table.widest = max(table.widest, returned/scans)
		}
		reads[count.Table] = table
	}
	return reads
}

// OwnerFunctionCall is one standalone call that exercises an owner-run function as store.RequestRole.
type OwnerFunctionCall struct {
	SQL  string
	Args []any
}

// OwnerFunctionProof holds the fixture rows and standalone calls that prove one owner-run function
// finds rows by index in every protected table it reaches. Dynamic-SQL functions also name their
// reached protected tables in Tables.
type OwnerFunctionProof struct {
	Rows   []string
	Calls  []OwnerFunctionCall
	Tables []string
}

// OwnerFunctionFault is one reason an owner-run function did not pass the catalogue index proof.
type OwnerFunctionFault struct {
	Function string
	Table    string
	Call     string
	Whole    bool
	Refused  error
}

func (f OwnerFunctionFault) String() string {
	var what string
	switch {
	case f.Whole:
		what = fmt.Sprintf("lost index: %s reads %s whole", f.Function, f.Table)
	case f.Table != "":
		what = fmt.Sprintf("not proved: %s on %s: %v", f.Function, f.Table, f.Refused)
	default:
		what = fmt.Sprintf("not proved: %s: %v", f.Function, f.Refused)
	}
	if f.Call != "" {
		return fmt.Sprintf("%s | %s", what, excerpt(f.Call))
	}
	return what
}

<<<<<<< 05a4f6ee
||||||| d853902591c6066fe414bd7f2036c97f2a665487
const (
	catalogueArtifactID      = "ca7a0000-0000-4000-8000-000000000001"
	catalogueAskID           = "ca7a0000-0000-4000-8000-000000000002"
	catalogueCommentID       = "ca7a0000-0000-4000-8000-000000000003"
	catalogueStatusCommentID = "ca7a0000-0000-4000-8000-000000000004"
	catalogueMessageID       = "ca7a0000-0000-4000-8000-000000000005"
	catalogueDirectMessageID = "ca7a0000-0000-4000-8000-000000000006"
	catalogueGoingRequestID  = "ca7a0000-0000-4000-8000-000000000007"

	catalogueProject = `insert into public.projects (key, name, default_assignee) values ('CAT', 'catalogue', 'a') on conflict do nothing`
	catalogueSession = `insert into public.agent_sessions (id, project_key, placed_by_broker, person) values ('cat-session', 'CAT', true, 'a') on conflict do nothing`
	catalogueIssues  = `insert into public.issues (key, project_key, number, title, created_by, rank, parent_key) values
		('CAT-1', 'CAT', 1, 'catalogue parent', '{"kind":"user","id":"a"}', 'r000001', null),
		('CAT-2', 'CAT', 2, 'catalogue child', '{"kind":"user","id":"a"}', 'r000002', 'CAT-1') on conflict do nothing`
	catalogueSearchedIssue = `insert into public.issues (key, project_key, number, title, created_by, rank, search) values
		('CAT-3', 'CAT', 3, 'catalogueword', '{"kind":"user","id":"a"}', 'r000003', 'catalogueword') on conflict do nothing`
	catalogueIssueComponents = `insert into public.issue_components (issue_key, mode, project_key) values ('CAT-1', 'explicit', 'CAT') on conflict do nothing`
	catalogueExternalLink    = `insert into public.issue_external_links (issue_key, url, kind) values ('CAT-1', 'https://example.test/Catalogue', 'link') on conflict do nothing`
	catalogueComponents      = `insert into public.components (project_key, id, title, prose, parent, snapshot_id, source_id)
		values ('CAT', 'cat-child', 'catalogue', 'catalogue', 'cat-parent', 1, 1) on conflict do nothing`
	catalogueComponentDepends = `insert into public.component_depends (project_key, from_id, to_id) values ('CAT', 'cat-child', 'cat-target') on conflict do nothing`
	catalogueComponentMembers = `insert into public.issue_component_members (issue_key, project_key, component_id) values ('CAT-1', 'CAT', 'cat-child') on conflict do nothing`
	catalogueArtifact         = `insert into public.artifacts (id, slug, name, kind, created_by, project_key)
		values ('` + catalogueArtifactID + `', 'catalogue', 'catalogue', 'doc', '{"kind":"user","id":"a"}', 'CAT') on conflict do nothing`
	catalogueArtifactDeletion = `insert into public.artifact_deletions (artifact_id) values ('` + catalogueArtifactID + `') on conflict do nothing`
	catalogueDocumentSearch   = `insert into public.document_search (artifact_id, number, created_at, search, project_key)
		values ('` + catalogueArtifactID + `', 1, now(), 'catalogueword', 'CAT') on conflict do nothing`
	catalogueAsk = `insert into public.asks (id, issue_key, author, question, anchor, block_id, block_artifact_id, search, project_key)
		values ('` + catalogueAskID + `', 'CAT-1', '{"kind":"session","id":"cat-session"}', 'catalogueword',
			'{"artifact_id":"` + catalogueArtifactID + `","block_id":"b1"}', 'b1', '` + catalogueArtifactID + `', 'catalogueword', 'CAT') on conflict do nothing`
	catalogueComments = `insert into public.comments (id, issue_key, artifact_id, author, body, anchor, search, project_key) values
		('` + catalogueCommentID + `', null, '` + catalogueArtifactID + `', '{"kind":"user","id":"a"}', 'catalogueword',
			'{"artifact_id":"` + catalogueArtifactID + `","block_id":"b1"}', 'catalogueword', 'CAT'),
		('` + catalogueStatusCommentID + `', 'CAT-1', null, '{"kind":"system","id":"parent-status-rule"}', 'catalogueword', null, 'catalogueword', 'CAT') on conflict do nothing`
	catalogueMessages = `insert into public.messages (id, issue_key, author, body, search, project_key, target) values
		('` + catalogueMessageID + `', 'CAT-1', '{"kind":"user","id":"a"}', 'catalogueword', 'catalogueword', 'CAT', null),
		('` + catalogueDirectMessageID + `', null, '{"kind":"user","id":"a"}', 'catalogueword', null, null, 'session:cat-session') on conflict do nothing`
	catalogueTextVersion = `insert into public.search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
		values ('comment', '` + catalogueCommentID + `', 'CAT', 1, 1, now(), 'catalogueword', 'event', 'catalogueword') on conflict do nothing`
	catalogueSearchItems = `insert into public.search_items (kind, id, project_key, subject_project, author, written_at, node_kind, node_id, text, search)
		select item.kind, item.id, 'CAT', 'CAT', jsonb_build_object('kind', item.author_kind, 'id', item.author), now(), item.kind, item.id, 'catalogueword', 'catalogueword'
		from (values ('issue', 'CAT-1', 'user', 'a'), ('document', '` + catalogueArtifactID + `', 'user', 'a'),
			('comment', '` + catalogueStatusCommentID + `', 'system', 'parent-status-rule'), ('ask', '` + catalogueAskID + `', 'session', 'cat-session'),
			('message', '` + catalogueMessageID + `', 'user', 'a')) item(kind, id, author_kind, author) on conflict do nothing`
	catalogueSearchItemTerms = `insert into public.search_items_bm25_terms (kind, id, lexemes, counts, length, stamp)
		values ('issue', 'CAT-1', '{catalogueword}', '{1}', 1, 'catalogue stamp') on conflict do nothing`
	catalogueTermCounts = `insert into public.search_term_stats (project_key, lexeme, ndoc) values ('CAT', 'catalogueword', 5) on conflict do nothing`
	catalogueTermTotals = `insert into public.search_term_totals (project_key, items, refreshed_at) values ('CAT', 5, now()) on conflict do nothing`
	catalogueKeyFills   = `insert into public.key_fills (table_name, done_at)
		select name, now() from unnest(array['asks', 'comments', 'document_search', 'messages']) name on conflict (table_name) do update set done_at = excluded.done_at`
	catalogueQueuedComment = `insert into public.search_term_queue (kind, artifact_id, item_id, old_search)
		values ('comment', '` + catalogueArtifactID + `', '` + catalogueCommentID + `', 'catalogueword') on conflict do nothing`
	catalogueEmbedding = `insert into public.embeddings (kind, id, text_snapshot, content_hash)
		values ('document_block', 'cat-window#0', 'catalogueword', 'catalogue hash') on conflict do nothing`
	catalogueCoverageIssue = `insert into public.search_coverage_issues (key, has_text, matched, model, dead, waited_since, inputs)
		values ('CAT-1', true, false, 'cat-model', false, now(), '') on conflict do nothing`
	catalogueRoster = `update public.route_roster set sessions = '[{"session_id":"cat-session"}]'`
	catalogueGoing  = `insert into public.going_requests (id, author, project, words, ends_at)
		values ('` + catalogueGoingRequestID + `', '{"kind":"user","id":"a"}', 'CAT', 'catalogue', now()) on conflict do nothing`
	catalogueTree   = `insert into public.text_trees (sum, mode, version, tree) values ('\xca7a', 1, -1, '\x00') on conflict do nothing`
	catalogueEvents = `insert into public.events (issue_key, seq, type, actor, payload, published_destinations, notify, created_at)
		select event.issue_key, event.seq, event.type, jsonb_build_object('kind', event.actor_kind, 'id', event.actor), event.payload::jsonb, event.sent::text[],
			false, timestamptz '2001-01-01 00:00:00+00'
		from (values
			('CAT-1', 1, 'issue.created', 'user', 'a', '{"status":"triage"}', '{}'),
			('CAT-2', 1, 'issue.created', 'user', 'a', '{"parent":"CAT-1","blocked_by":["CAT-1"]}', '{}'),
			('CAT-1', 2, 'message.created', 'session', 'cat-session', '{"id":"` + catalogueMessageID + `"}', '{}'),
			(null, 1, 'message.delivery', 'session', 'cat-session', '{"state":"failed"}', '{}'),
			(null, 1, 'comment.created', 'user', 'a', '{"id":"` + catalogueCommentID + `"}', '{cat-topic}'),
			(null, 1, 'ask.opened', 'user', 'a', '{"id":"` + catalogueAskID + `","approval":{"artifact_id":"` + catalogueArtifactID + `","documents":[{"artifact_id":"` + catalogueArtifactID + `"}]}}', '{}'),
			(null, 1, 'ask.follower_added', 'user', 'a', '{"ask_id":"` + catalogueAskID + `"}', '{}'),
			(null, 1, 'artifact.version', 'user', 'a', '{"artifact_id":"` + catalogueArtifactID + `","version":{"number":1}}', '{}'),
			(null, 1, 'artifact.renamed', 'user', 'a', '{"artifact":{"id":"` + catalogueArtifactID + `"}}', '{}'),
			(null, 1, 'artifact.removed', 'user', 'a', '{"artifact":{"id":"` + catalogueArtifactID + `"}}', '{}')
		) event(issue_key, seq, type, actor_kind, actor, payload, sent) on conflict do nothing`

	cataloguePrivateProject = `update public.projects set visibility = 'private' where key = 'CAT'`
	catalogueHiddenMessage  = `update public.messages set target_owner_required = true where id = '` + catalogueMessageID + `'`
	catalogueLimitedViewer  = `select set_config('dispatch.viewer_open', 'false', true)`

	catalogueSearch = `public.dispatch_search_items('condition_words', '', 'catalogueword'::tsquery, null, null, null, null, null, null, null, 100, null, null, null)`
)

var (
	catalogueSearched = []string{
		catalogueProject, catalogueIssues, catalogueArtifact, catalogueArtifactDeletion, catalogueDocumentSearch, catalogueAsk,
		catalogueComments, catalogueMessages, catalogueSearchItems, catalogueSearchItemTerms,
	}
	catalogueSearchedTables = []string{
		"artifact_deletions", "artifacts", "asks", "comments", "document_search", "issues", "messages", "projects", "search_items",
	}
)

func ownerCalls(statements ...string) []OwnerFunctionCall {
	calls := make([]OwnerFunctionCall, len(statements))
	for index, sql := range statements {
		calls[index].SQL = sql
	}
	return calls
}

=======
const (
	catalogueArtifactID      = "ca7a0000-0000-4000-8000-000000000001"
	catalogueAskID           = "ca7a0000-0000-4000-8000-000000000002"
	catalogueCommentID       = "ca7a0000-0000-4000-8000-000000000003"
	catalogueStatusCommentID = "ca7a0000-0000-4000-8000-000000000004"
	catalogueMessageID       = "ca7a0000-0000-4000-8000-000000000005"
	catalogueDirectMessageID = "ca7a0000-0000-4000-8000-000000000006"
	catalogueGoingRequestID  = "ca7a0000-0000-4000-8000-000000000007"

	catalogueProject = `insert into public.projects (key, name, default_assignee) values ('CAT', 'catalogue', 'a') on conflict do nothing`
	catalogueSession = `insert into public.agent_sessions (id, project_key, placed_by_broker, person) values ('cat-session', 'CAT', true, 'a') on conflict do nothing`
	catalogueIssues  = `insert into public.issues (key, project_key, number, title, created_by, rank, parent_key) values
		('CAT-1', 'CAT', 1, 'catalogue parent', '{"kind":"user","id":"a"}', 'r000001', null),
		('CAT-2', 'CAT', 2, 'catalogue child', '{"kind":"user","id":"a"}', 'r000002', 'CAT-1') on conflict do nothing`
	catalogueSearchedIssue = `insert into public.issues (key, project_key, number, title, created_by, rank, search) values
		('CAT-3', 'CAT', 3, 'catalogueword', '{"kind":"user","id":"a"}', 'r000003', 'catalogueword') on conflict do nothing`
	catalogueIssueComponents = `insert into public.issue_components (issue_key, mode, project_key) values ('CAT-1', 'explicit', 'CAT') on conflict do nothing`
	catalogueExternalLink    = `insert into public.issue_external_links (issue_key, url, kind) values ('CAT-1', 'https://example.test/Catalogue', 'link') on conflict do nothing`
	catalogueComponents      = `insert into public.components (project_key, id, title, prose, parent, snapshot_id, source_id)
		values ('CAT', 'cat-child', 'catalogue', 'catalogue', 'cat-parent', 1, 1) on conflict do nothing`
	catalogueComponentDepends = `insert into public.component_depends (project_key, from_id, to_id) values ('CAT', 'cat-child', 'cat-target') on conflict do nothing`
	catalogueComponentMembers = `insert into public.issue_component_members (issue_key, project_key, component_id) values ('CAT-1', 'CAT', 'cat-child') on conflict do nothing`
	catalogueArtifact         = `insert into public.artifacts (id, slug, name, kind, created_by, project_key)
		values ('` + catalogueArtifactID + `', 'catalogue', 'catalogue', 'doc', '{"kind":"user","id":"a"}', 'CAT') on conflict do nothing`
	catalogueArtifactDeletion = `insert into public.artifact_deletions (artifact_id) values ('` + catalogueArtifactID + `') on conflict do nothing`
	catalogueDocumentSearch   = `insert into public.document_search (artifact_id, number, created_at, search, project_key)
		values ('` + catalogueArtifactID + `', 1, now(), 'catalogueword', 'CAT') on conflict do nothing`
	catalogueAsk = `insert into public.asks (id, issue_key, author, question, anchor, block_id, block_artifact_id, search, project_key)
		values ('` + catalogueAskID + `', 'CAT-1', '{"kind":"session","id":"cat-session"}', 'catalogueword',
			'{"artifact_id":"` + catalogueArtifactID + `","block_id":"b1"}', 'b1', '` + catalogueArtifactID + `', 'catalogueword', 'CAT') on conflict do nothing`
	catalogueComments = `insert into public.comments (id, issue_key, artifact_id, author, body, anchor, search, project_key) values
		('` + catalogueCommentID + `', null, '` + catalogueArtifactID + `', '{"kind":"user","id":"a"}', 'catalogueword',
			'{"artifact_id":"` + catalogueArtifactID + `","block_id":"b1"}', 'catalogueword', 'CAT'),
		('` + catalogueStatusCommentID + `', 'CAT-1', null, '{"kind":"system","id":"parent-status-rule"}', 'catalogueword', null, 'catalogueword', 'CAT') on conflict do nothing`
	catalogueMessages = `insert into public.messages (id, issue_key, author, body, search, project_key, target) values
		('` + catalogueMessageID + `', 'CAT-1', '{"kind":"user","id":"a"}', 'catalogueword', 'catalogueword', 'CAT', null),
		('` + catalogueDirectMessageID + `', null, '{"kind":"user","id":"a"}', 'catalogueword', null, null, 'session:cat-session') on conflict do nothing`
	catalogueTextVersion = `insert into public.search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
		values ('comment', '` + catalogueCommentID + `', 'CAT', 1, 1, now(), 'catalogueword', 'event', 'catalogueword') on conflict do nothing`
	catalogueSearchItems = `insert into public.search_items (kind, id, project_key, subject_project, author, written_at, node_kind, node_id, text, search)
		select item.kind, item.id, 'CAT', 'CAT', jsonb_build_object('kind', item.author_kind, 'id', item.author), now(), item.kind, item.id, 'catalogueword', 'catalogueword'
		from (values ('issue', 'CAT-1', 'user', 'a'), ('document', '` + catalogueArtifactID + `', 'user', 'a'),
			('comment', '` + catalogueStatusCommentID + `', 'system', 'parent-status-rule'), ('ask', '` + catalogueAskID + `', 'session', 'cat-session'),
			('message', '` + catalogueMessageID + `', 'user', 'a')) item(kind, id, author_kind, author) on conflict do nothing`
	catalogueSearchItemTerms = `insert into public.search_items_bm25_terms (kind, id, lexemes, counts, length, stamp)
		values ('issue', 'CAT-1', '{catalogueword}', '{1}', 1, 'catalogue stamp') on conflict do nothing`
	catalogueTermCounts = `insert into public.search_term_stats (project_key, lexeme, ndoc) values ('CAT', 'catalogueword', 5) on conflict do nothing`
	catalogueTermTotals = `insert into public.search_term_totals (project_key, items, refreshed_at) values ('CAT', 5, now()) on conflict do nothing`
	catalogueKeyFills   = `insert into public.key_fills (table_name, done_at)
		select name, now() from unnest(array['asks', 'comments', 'document_search', 'messages']) name on conflict (table_name) do update set done_at = excluded.done_at`
	catalogueQueuedComment = `insert into public.search_term_queue (kind, artifact_id, item_id, old_search)
		values ('comment', '` + catalogueArtifactID + `', '` + catalogueCommentID + `', 'catalogueword') on conflict do nothing`
	catalogueEmbedding = `insert into public.embeddings (kind, id, text_snapshot, content_hash)
		values ('document_block', 'cat-window#0', 'catalogueword', 'catalogue hash') on conflict do nothing`
	catalogueCoverageIssue = `insert into public.search_coverage_issues (key, has_text, matched, model, dead, waited_since, inputs)
		values ('CAT-1', true, false, 'cat-model', false, now(), '') on conflict do nothing`
	catalogueRoster = `update public.route_roster set sessions = '[{"session_id":"cat-session"}]'`
	catalogueGoing  = `insert into public.going_requests (id, author, project, words, ends_at)
		values ('` + catalogueGoingRequestID + `', '{"kind":"user","id":"a"}', 'CAT', 'catalogue', now()) on conflict do nothing`
	catalogueTree   = `insert into public.text_trees (sum, mode, version, tree) values ('\xca7a', 1, -1, '\x00') on conflict do nothing`
	catalogueEvents = `insert into public.events (issue_key, seq, type, actor, payload, published_destinations, notify, created_at)
		select event.issue_key, event.seq, event.type, jsonb_build_object('kind', event.actor_kind, 'id', event.actor), event.payload::jsonb, event.sent::text[],
			false, timestamptz '2001-01-01 00:00:00+00'
		from (values
			('CAT-1', 1, 'issue.created', 'user', 'a', '{"status":"triage"}', '{}'),
			('CAT-2', 1, 'issue.created', 'user', 'a', '{"parent":"CAT-1","blocked_by":["CAT-1"]}', '{}'),
			('CAT-1', 2, 'message.created', 'session', 'cat-session', '{"id":"` + catalogueMessageID + `"}', '{}'),
			(null, 1, 'message.delivery', 'session', 'cat-session', '{"state":"failed"}', '{}'),
			(null, 1, 'comment.created', 'user', 'a', '{"id":"` + catalogueCommentID + `"}', '{cat-topic}'),
			(null, 1, 'ask.opened', 'user', 'a', '{"id":"` + catalogueAskID + `","approval":{"artifact_id":"` + catalogueArtifactID + `","documents":[{"artifact_id":"` + catalogueArtifactID + `"}]}}', '{}'),
			(null, 1, 'ask.follower_added', 'user', 'a', '{"ask_id":"` + catalogueAskID + `"}', '{}'),
			(null, 1, 'artifact.version', 'user', 'a', '{"artifact_id":"` + catalogueArtifactID + `","version":{"number":1}}', '{}'),
			(null, 1, 'artifact.renamed', 'user', 'a', '{"artifact":{"id":"` + catalogueArtifactID + `"}}', '{}'),
			(null, 1, 'artifact.removed', 'user', 'a', '{"artifact":{"id":"` + catalogueArtifactID + `"}}', '{}')
		) event(issue_key, seq, type, actor_kind, actor, payload, sent) on conflict do nothing`

	cataloguePrivateProject  = `update public.projects set visibility = 'private' where key = 'CAT'`
	cataloguePublicProjects  = `update public.projects set visibility = 'public' where visibility = 'private'`
	catalogueNothingPrepared = `update public.project_privacy_preparations set state = 'cancelled'`
	catalogueHiddenMessage   = `update public.messages set target_owner_required = true where id = '` + catalogueMessageID + `'`
	catalogueLimitedViewer   = `select set_config('dispatch.viewer_open', 'false', true)`
	catalogueUnseenProject   = `insert into public.projects (key, name, default_assignee, visibility) values ('CATUNSEEN', 'catalogue unseen', 'a', 'private') on conflict do nothing`

	catalogueSearch = `public.dispatch_search_items('condition_words', '', 'catalogueword'::tsquery, null, null, null, null, null, null, null, 100, null, null, null)`
)

var (
	catalogueSearched = []string{
		catalogueProject, catalogueIssues, catalogueArtifact, catalogueArtifactDeletion, catalogueDocumentSearch, catalogueAsk,
		catalogueComments, catalogueMessages, catalogueSearchItems, catalogueSearchItemTerms,
	}
	catalogueSearchedTables = []string{
		"artifact_deletions", "artifacts", "asks", "comments", "document_search", "issues", "messages", "projects", "search_items",
	}
)

func ownerCalls(statements ...string) []OwnerFunctionCall {
	calls := make([]OwnerFunctionCall, len(statements))
	for index, sql := range statements {
		calls[index].SQL = sql
	}
	return calls
}

>>>>>>> origin/legion/i19-e812
var ownerFunctionProofs = map[string]OwnerFunctionProof{
<<<<<<< 05a4f6ee
	"dispatch_read_issue_rank_revision": {
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	"dispatch_any_project_private": {
		Rows:  []string{catalogueProject, cataloguePrivateProject},
		Calls: ownerCalls(`select public.dispatch_any_project_private()`),
	},
	"dispatch_approval_document_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_approval_document_event_keys(array['` + catalogueArtifactID + `'])`),
	},
	"dispatch_artifact_deleted_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_artifact_deleted_event_keys(array['` + catalogueArtifactID + `'])`),
	},
	"dispatch_artifact_renamed_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_artifact_renamed_event_keys(array['` + catalogueArtifactID + `'])`),
	},
	"dispatch_artifact_version_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_artifact_version_event_keys(array['` + catalogueArtifactID + `'], array['1'])`),
	},
	"dispatch_ask_anchor_keys": {
		Rows:  []string{catalogueAsk},
		Calls: ownerCalls(`select * from public.dispatch_ask_anchor_keys(array['` + catalogueArtifactID + `']::uuid[])`),
	},
	"dispatch_ask_block_anchor_keys": {
		Rows:  []string{catalogueAsk},
		Calls: ownerCalls(`select * from public.dispatch_ask_block_anchor_keys('` + catalogueArtifactID + `')`),
	},
	"dispatch_ask_block_keys": {
		Rows:  []string{catalogueAsk},
		Calls: ownerCalls(`select * from public.dispatch_ask_block_keys(array['` + catalogueArtifactID + `']::uuid[], array['b1'])`),
	},
	"dispatch_ask_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_ask_event_keys(array['` + catalogueAskID + `'])`),
	},
	"dispatch_ask_follower_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_ask_follower_event_keys(array['` + catalogueAskID + `'])`),
	},
	"dispatch_ask_search_keys": {
		Rows:  []string{catalogueProject, catalogueAsk},
		Calls: ownerCalls(`select * from public.dispatch_ask_search_keys('catalogueword'::tsquery, null, 10)`),
	},
	"dispatch_ask_state_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_ask_state_event_keys(array['` + catalogueAskID + `'])`),
	},
	"dispatch_comment_anchor_keys": {
		Rows:  []string{catalogueComments},
		Calls: ownerCalls(`select * from public.dispatch_comment_anchor_keys(array['` + catalogueArtifactID + `']::uuid[])`),
	},
	"dispatch_comment_block_anchor_keys": {
		Rows:  []string{catalogueComments},
		Calls: ownerCalls(`select * from public.dispatch_comment_block_anchor_keys('` + catalogueArtifactID + `')`),
	},
	"dispatch_comment_created_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_comment_created_event_keys(array['` + catalogueCommentID + `'])`),
	},
	"dispatch_comment_search_keys": {
		Rows:  []string{catalogueProject, catalogueComments},
		Calls: ownerCalls(`select * from public.dispatch_comment_search_keys('catalogueword'::tsquery, null, 10)`),
	},
	"dispatch_comment_state_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_comment_state_event_keys(array['` + catalogueCommentID + `'])`),
	},
	"dispatch_component_child_keys": {
		Rows:  []string{catalogueComponents},
		Calls: ownerCalls(`select * from public.dispatch_component_child_keys(array['CAT/cat-parent'])`),
	},
	"dispatch_component_dependent_keys": {
		Rows:  []string{catalogueComponentDepends},
		Calls: ownerCalls(`select * from public.dispatch_component_dependent_keys(array['CAT/cat-target'])`),
	},
	"dispatch_component_member_keys": {
		Rows:  []string{catalogueComponentMembers},
		Calls: ownerCalls(`select * from public.dispatch_component_member_keys(array['CAT/cat-child'])`),
	},
	"dispatch_direct_message_keys": {
		Rows:  []string{catalogueMessages},
		Calls: ownerCalls(`select * from public.dispatch_direct_message_keys('a')`),
	},
	"dispatch_document_search_keys": {
		Rows:  []string{catalogueProject, catalogueDocumentSearch},
		Calls: ownerCalls(`select * from public.dispatch_document_search_keys('catalogueword'::tsquery, null, 10)`),
	},
	"dispatch_embedding_project_keys_filled": {
		Calls: ownerCalls(`select public.dispatch_embedding_project_keys_filled()`),
	},
	"dispatch_embedding_window_keys": {
		Rows:  []string{catalogueEmbedding},
		Calls: ownerCalls(`select * from public.dispatch_embedding_window_keys('document_block', array['cat-window'])`),
	},
	"dispatch_every_search_item_readable": {
		Rows: []string{catalogueProject},
		Calls: []OwnerFunctionCall{
			{Setup: []string{cataloguePrivateProject}, SQL: `select public.dispatch_every_search_item_readable()`},
		},
	},
	"dispatch_external_link_keys": {
		Rows:  []string{catalogueExternalLink},
		Calls: ownerCalls(`select * from public.dispatch_external_link_keys(array['https://example.test/catalogue'])`),
	},
	"dispatch_issue_blocker_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_issue_blocker_event_keys('CAT-1', '2002-01-01 00:00:00+00')`),
	},
	"dispatch_issue_inheritance": {
		Rows: []string{catalogueProject, catalogueIssues, catalogueEvents},
		Calls: ownerCalls(
			`select * from public.dispatch_issue_inheritance(array['CAT-2'], null)`,
			`select * from public.dispatch_issue_inheritance(array['CAT-2'], '2002-01-01 00:00:00+00')`,
		),
	},
	"dispatch_issue_parent_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_issue_parent_event_keys(array['CAT-1'], '2002-01-01 00:00:00+00')`),
	},
	"dispatch_issue_search_keys": {
		Rows:  []string{catalogueProject, catalogueSearchedIssue},
		Calls: ownerCalls(`select * from public.dispatch_issue_search_keys('catalogueword'::tsquery, null, 10)`),
	},
	"dispatch_lock_going_inputs": {
		Rows: []string{catalogueArtifact, catalogueAsk, catalogueComments, catalogueMessages, catalogueGoing},
		Calls: ownerCalls(`select public.dispatch_lock_going_inputs('` + catalogueGoingRequestID + `', array['document', 'ask', 'comment', 'message'],
			array['` + catalogueArtifactID + `', '` + catalogueAskID + `', '` + catalogueCommentID + `', '` + catalogueMessageID + `'],
			array['` + catalogueStatusCommentID + `']::uuid[], array['` + catalogueDirectMessageID + `']::uuid[])`),
	},
	"dispatch_message_search_keys": {
		Rows:  []string{catalogueProject, catalogueMessages},
		Calls: ownerCalls(`select * from public.dispatch_message_search_keys('catalogueword'::tsquery, null, 10)`),
	},
	"dispatch_message_state_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_message_state_event_keys(array['` + catalogueMessageID + `'])`),
	},
	"dispatch_person_words_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_person_words_event_keys('cat-topic', '2000-01-01 00:00:00+00', '2002-01-01 00:00:00+00')`),
	},
	"dispatch_project_hidden_private": {
		Rows:  []string{catalogueProject, cataloguePrivateProject},
		Calls: ownerCalls(`select public.dispatch_project_hidden_private('CAT', '{}')`),
	},
	"dispatch_projects_cover_all": {
		Calls: ownerCalls(`select public.dispatch_projects_cover_all(public.dispatch_viewer_projects())`),
	},
	"dispatch_read_display_trees": {
		Rows:  []string{catalogueTree},
		Calls: ownerCalls(`select * from public.dispatch_read_display_trees(-1, array['\xca7a']::bytea[], array[1]::smallint[])`),
	},
	"dispatch_search_condition_words": {
		Rows:   catalogueSearched,
		Calls:  ownerCalls(`select * from public.dispatch_search_condition_words('catalogueword'::tsquery, 100, interval '1 minute', null)`),
		Tables: catalogueSearchedTables,
	},
	"dispatch_search_coverage": {
		Rows:  []string{catalogueProject, catalogueEmbedding, catalogueCoverageIssue},
		Calls: ownerCalls(`select * from public.dispatch_search_coverage('cat-model')`),
	},
	"dispatch_search_coverage_facts": {
		Rows:  []string{catalogueProject, cataloguePrivateProject, catalogueSession, catalogueRoster},
		Calls: ownerCalls(`select * from public.dispatch_search_coverage_facts()`),
	},
	"dispatch_search_items": {
		Rows:   catalogueSearched,
		Calls:  ownerCalls(`select * from ` + catalogueSearch),
		Tables: catalogueSearchedTables,
	},
	"dispatch_search_items_terms": {
		Rows: catalogueSearched,
		Calls: ownerCalls(`select * from public.dispatch_search_items_terms(
			(select array_agg(found.item) from ` + catalogueSearch + ` found), 'catalogue stamp', null)`),
		Tables: append([]string{"search_items_bm25_terms"}, catalogueSearchedTables...),
	},
	"dispatch_search_sees_every_project": {
		Calls: ownerCalls(`select public.dispatch_search_sees_every_project()`),
	},
	"dispatch_search_term_counts": {
=======
	"dispatch_approval_document_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_approval_document_event_keys(array['` + catalogueArtifactID + `'])`),
	},
	"dispatch_artifact_deleted_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_artifact_deleted_event_keys(array['` + catalogueArtifactID + `'])`),
	},
	"dispatch_artifact_renamed_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_artifact_renamed_event_keys(array['` + catalogueArtifactID + `'])`),
	},
	"dispatch_artifact_version_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_artifact_version_event_keys(array['` + catalogueArtifactID + `'], array['1'])`),
	},
	"dispatch_ask_anchor_keys": {
		Rows:  []string{catalogueAsk},
		Calls: ownerCalls(`select * from public.dispatch_ask_anchor_keys(array['` + catalogueArtifactID + `']::uuid[])`),
	},
	"dispatch_ask_block_anchor_keys": {
		Rows:  []string{catalogueAsk},
		Calls: ownerCalls(`select * from public.dispatch_ask_block_anchor_keys('` + catalogueArtifactID + `')`),
	},
	"dispatch_ask_block_keys": {
		Rows:  []string{catalogueAsk},
		Calls: ownerCalls(`select * from public.dispatch_ask_block_keys(array['` + catalogueArtifactID + `']::uuid[], array['b1'])`),
	},
	"dispatch_ask_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_ask_event_keys(array['` + catalogueAskID + `'])`),
	},
	"dispatch_ask_follower_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_ask_follower_event_keys(array['` + catalogueAskID + `'])`),
	},
	"dispatch_ask_search_keys": {
		Rows:  []string{catalogueProject, catalogueAsk},
		Calls: ownerCalls(`select * from public.dispatch_ask_search_keys('catalogueword'::tsquery, null, 10)`),
	},
	"dispatch_ask_state_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_ask_state_event_keys(array['` + catalogueAskID + `'])`),
	},
	"dispatch_comment_anchor_keys": {
		Rows:  []string{catalogueComments},
		Calls: ownerCalls(`select * from public.dispatch_comment_anchor_keys(array['` + catalogueArtifactID + `']::uuid[])`),
	},
	"dispatch_comment_block_anchor_keys": {
		Rows:  []string{catalogueComments},
		Calls: ownerCalls(`select * from public.dispatch_comment_block_anchor_keys('` + catalogueArtifactID + `')`),
	},
	"dispatch_comment_created_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_comment_created_event_keys(array['` + catalogueCommentID + `'])`),
	},
	"dispatch_comment_search_keys": {
		Rows:  []string{catalogueProject, catalogueComments},
		Calls: ownerCalls(`select * from public.dispatch_comment_search_keys('catalogueword'::tsquery, null, 10)`),
	},
	"dispatch_comment_state_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_comment_state_event_keys(array['` + catalogueCommentID + `'])`),
	},
	"dispatch_component_child_keys": {
		Rows:  []string{catalogueComponents},
		Calls: ownerCalls(`select * from public.dispatch_component_child_keys(array['CAT/cat-parent'])`),
	},
	"dispatch_component_dependent_keys": {
		Rows:  []string{catalogueComponentDepends},
		Calls: ownerCalls(`select * from public.dispatch_component_dependent_keys(array['CAT/cat-target'])`),
	},
	"dispatch_component_member_keys": {
		Rows:  []string{catalogueComponentMembers},
		Calls: ownerCalls(`select * from public.dispatch_component_member_keys(array['CAT/cat-child'])`),
	},
	"dispatch_direct_message_keys": {
		Rows:  []string{catalogueMessages},
		Calls: ownerCalls(`select * from public.dispatch_direct_message_keys('a')`),
	},
	"dispatch_document_search_keys": {
		Rows:  []string{catalogueProject, catalogueDocumentSearch},
		Calls: ownerCalls(`select * from public.dispatch_document_search_keys('catalogueword'::tsquery, null, 10)`),
	},
	"dispatch_embedding_project_keys_filled": {
		Calls: ownerCalls(`select public.dispatch_embedding_project_keys_filled()`),
	},
	"dispatch_embedding_window_keys": {
		Rows:  []string{catalogueEmbedding},
		Calls: ownerCalls(`select * from public.dispatch_embedding_window_keys('document_block', array['cat-window'])`),
	},
	"dispatch_every_search_item_readable": {
		Rows:  []string{catalogueProject, cataloguePublicProjects, catalogueNothingPrepared},
		Calls: ownerCalls(`select public.dispatch_every_search_item_readable()`),
	},
	"dispatch_external_link_keys": {
		Rows:  []string{catalogueExternalLink},
		Calls: ownerCalls(`select * from public.dispatch_external_link_keys(array['https://example.test/catalogue'])`),
	},
	"dispatch_issue_blocker_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_issue_blocker_event_keys('CAT-1', '2002-01-01 00:00:00+00')`),
	},
	"dispatch_issue_inherited_values": {
		Rows: []string{catalogueProject, catalogueIssues, catalogueEvents},
		Calls: ownerCalls(
			`select * from public.dispatch_issue_inherited_values(array['CAT-2'], null)`,
			`select * from public.dispatch_issue_inherited_values(array['CAT-2'], '2002-01-01 00:00:00+00')`,
		),
	},
	"dispatch_issue_parent_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_issue_parent_event_keys(array['CAT-1'], '2002-01-01 00:00:00+00')`),
	},
	"dispatch_issue_search_keys": {
		Rows:  []string{catalogueProject, catalogueSearchedIssue},
		Calls: ownerCalls(`select * from public.dispatch_issue_search_keys('catalogueword'::tsquery, null, 10)`),
	},
	"dispatch_lock_going_inputs": {
		Rows: []string{catalogueArtifact, catalogueAsk, catalogueComments, catalogueMessages, catalogueGoing},
		Calls: ownerCalls(`select public.dispatch_lock_going_inputs('` + catalogueGoingRequestID + `', array['document', 'ask', 'comment', 'message'],
			array['` + catalogueArtifactID + `', '` + catalogueAskID + `', '` + catalogueCommentID + `', '` + catalogueMessageID + `'],
			array['` + catalogueStatusCommentID + `']::uuid[], array['` + catalogueDirectMessageID + `']::uuid[])`),
	},
	"dispatch_message_search_keys": {
		Rows:  []string{catalogueProject, catalogueMessages},
		Calls: ownerCalls(`select * from public.dispatch_message_search_keys('catalogueword'::tsquery, null, 10)`),
	},
	"dispatch_message_state_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_message_state_event_keys(array['` + catalogueMessageID + `'])`),
	},
	"dispatch_person_words_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_person_words_event_keys('cat-topic', '2000-01-01 00:00:00+00', '2002-01-01 00:00:00+00')`),
	},
	"dispatch_privacy_active": {
		Rows: []string{catalogueProject},
		Calls: []OwnerFunctionCall{
			{SQL: `select public.dispatch_privacy_active()`},
			{Setup: []string{cataloguePublicProjects}, SQL: `select public.dispatch_privacy_active()`},
		},
	},
	"dispatch_project_hidden_private": {
		Rows:  []string{catalogueProject, cataloguePrivateProject},
		Calls: ownerCalls(`select public.dispatch_project_hidden_private('CAT', '{}')`),
	},
	"dispatch_projects_cover_all": {
		Calls: ownerCalls(`select public.dispatch_projects_cover_all(public.dispatch_viewer_projects())`),
	},
	"dispatch_read_display_trees": {
		Rows:  []string{catalogueTree},
		Calls: ownerCalls(`select * from public.dispatch_read_display_trees(-1, array['\xca7a']::bytea[], array[1]::smallint[])`),
	},
	"dispatch_search_builtin_candidates": {
		Rows:   catalogueSearched,
		Calls:  ownerCalls(`select * from public.dispatch_search_builtin_candidates('catalogueword', null, ''::tsquery, null, null, null, null, null, null, null)`),
		Tables: catalogueSearchedTables,
	},
	"dispatch_search_condition_words": {
		Rows:   catalogueSearched,
		Calls:  ownerCalls(`select * from public.dispatch_search_condition_words('catalogueword'::tsquery, 100, interval '1 minute', null)`),
		Tables: catalogueSearchedTables,
	},
	"dispatch_search_coverage": {
		Rows:  []string{catalogueProject, catalogueEmbedding, catalogueCoverageIssue, cataloguePublicProjects, catalogueNothingPrepared},
		Calls: ownerCalls(`select * from public.dispatch_search_coverage('cat-model')`),
	},
	"dispatch_search_coverage_facts": {
		Rows:  []string{catalogueProject, cataloguePrivateProject, catalogueSession, catalogueRoster},
		Calls: ownerCalls(`select * from public.dispatch_search_coverage_facts()`),
	},
	"dispatch_search_items": {
		Rows:   catalogueSearched,
		Calls:  ownerCalls(`select * from ` + catalogueSearch),
		Tables: catalogueSearchedTables,
	},
	"dispatch_search_items_terms": {
		Rows: catalogueSearched,
		Calls: ownerCalls(`select * from public.dispatch_search_items_terms(
			(select array_agg(found.item) from ` + catalogueSearch + ` found), 'catalogue stamp', null)`),
		Tables: append([]string{"search_items_bm25_terms"}, catalogueSearchedTables...),
	},
	"dispatch_search_sees_every_project": {
		Calls: ownerCalls(`select public.dispatch_search_sees_every_project()`),
	},
	"dispatch_search_term_counts": {
>>>>>>> origin/legion/i19-e812
		Rows: []string{
			`insert into public.projects (key, name, default_assignee) values ('CAT', 'catalogue', 'a') on conflict do nothing`,
			`insert into public.issues (key, project_key, number, title, created_by, rank) values ('CAT-1', 'CAT', 1, 'catalogue', '{"kind":"user","id":"a"}', 'a') on conflict do nothing`,
			`update public.projects set visibility = 'public' where visibility <> 'public'`,
			`update public.project_privacy_preparations set state = 'cancelled' where state <> 'cancelled'`,
		},
		Calls: []OwnerFunctionCall{
<<<<<<< 05a4f6ee
			{SQL: `select public.dispatch_read_issue_rank_revision($1)`, Args: []any{"CAT-1"}},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
			{Setup: []string{catalogueLimitedViewer}, SQL: `select * from public.dispatch_search_term_counts('CAT', array['catalogueword'])`},
=======
			{Setup: []string{catalogueLimitedViewer, catalogueUnseenProject}, SQL: `select * from public.dispatch_search_term_counts('CAT', array['catalogueword'])`},
>>>>>>> origin/legion/i19-e812
		},
	},
<<<<<<< 05a4f6ee
	"dispatch_read_project_rank_revision": {
		Rows: []string{
			`insert into public.projects (key, name, default_assignee) values ('CAT', 'catalogue', 'a') on conflict do nothing`,
		},
		Calls: []OwnerFunctionCall{
			{SQL: `select public.dispatch_read_project_rank_revision($1)`, Args: []any{"CAT"}},
		},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	"dispatch_session_ask_keys": {
		Rows:  []string{catalogueAsk},
		Calls: ownerCalls(`select * from public.dispatch_session_ask_keys(array['cat-session'])`),
	},
	"dispatch_session_failed_delivery_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_session_failed_delivery_event_keys('cat-session', '2000-01-01 00:00:00+00', '2002-01-01 00:00:00+00')`),
	},
	"dispatch_session_last_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_session_last_event_keys(array['cat-session'])`),
	},
	"dispatch_session_write_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_session_write_event_keys('CAT-1', 'cat-session', 0, '{}', 10)`),
	},
	"dispatch_status_comments": {
		Rows:  []string{catalogueComments},
		Calls: ownerCalls(`select * from public.dispatch_status_comments()`),
	},
	"dispatch_text_version_search_keys": {
		Rows:  []string{catalogueProject, catalogueTextVersion},
		Calls: ownerCalls(`select * from public.dispatch_text_version_search_keys('catalogueword'::tsquery, null, 10)`),
	},
	"dispatch_title_writer_keys": {
		Rows: []string{catalogueProject, catalogueSession},
		Calls: ownerCalls(
			`select * from public.dispatch_title_writer_keys('{"kind":"session","id":"cat-session"}'::jsonb, 'CAT', 'a', true, null, 'session:cat-session')`,
			`select * from public.dispatch_title_writer_keys('{"kind":"session","id":"cat-session"}'::jsonb, null, null, false, null, null, 'credential')`,
		),
	},
	"dispatch_writer_keys": {
		Rows: []string{catalogueProject, catalogueSession},
		Calls: ownerCalls(
			`select * from public.dispatch_writer_keys('{"kind":"session","id":"cat-session"}'::jsonb, 'CAT', 'a', true, null, 'session:cat-session')`,
			`select * from public.dispatch_writer_keys('{"kind":"session","id":"cat-session"}'::jsonb, null, null, false, null, null, 'credential')`,
		),
	},
	"issue_resolved_recompute": {
		Rows:  []string{catalogueIssues, catalogueIssueComponents},
		Calls: ownerCalls(`select public.issue_resolved_recompute(array['CAT-1'], true)`),
	},
	"priority_members_recompute": {
		Rows:  []string{catalogueIssues},
		Calls: ownerCalls(`select public.priority_members_recompute(array['CAT-1'], null, true)`),
=======
	"dispatch_session_ask_keys": {
		Rows:  []string{catalogueAsk},
		Calls: ownerCalls(`select * from public.dispatch_session_ask_keys(array['cat-session'])`),
	},
	"dispatch_session_failed_delivery_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_session_failed_delivery_event_keys('cat-session', '2000-01-01 00:00:00+00', '2002-01-01 00:00:00+00')`),
	},
	"dispatch_session_last_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_session_last_event_keys(array['cat-session'])`),
	},
	"dispatch_session_write_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_session_write_event_keys('CAT-1', 'cat-session', 0, '{}', 10)`),
	},
	"dispatch_status_comments": {
		Rows:  []string{catalogueComments},
		Calls: ownerCalls(`select * from public.dispatch_status_comments()`),
	},
	"dispatch_text_version_search_keys": {
		Rows:  []string{catalogueProject, catalogueTextVersion},
		Calls: ownerCalls(`select * from public.dispatch_text_version_search_keys('catalogueword'::tsquery, null, 10)`),
	},
	"dispatch_title_writer_keys": {
		Rows: []string{catalogueProject, catalogueSession},
		Calls: ownerCalls(
			`select * from public.dispatch_title_writer_keys('{"kind":"session","id":"cat-session"}'::jsonb, 'CAT', 'a', true, null, 'session:cat-session')`,
			`select * from public.dispatch_title_writer_keys('{"kind":"session","id":"cat-session"}'::jsonb, null, null, false, null, null, 'credential')`,
		),
	},
	"dispatch_viewer_projects": {
		Rows: []string{catalogueProject},
		Calls: []OwnerFunctionCall{
			{SQL: `select public.dispatch_viewer_projects()`},
			{Setup: []string{cataloguePublicProjects, catalogueNothingPrepared}, SQL: `select public.dispatch_viewer_projects()`},
		},
	},
	"dispatch_writer_keys": {
		Rows: []string{catalogueProject, catalogueSession},
		Calls: ownerCalls(
			`select * from public.dispatch_writer_keys('{"kind":"session","id":"cat-session"}'::jsonb, 'CAT', 'a', true, null, 'session:cat-session')`,
			`select * from public.dispatch_writer_keys('{"kind":"session","id":"cat-session"}'::jsonb, null, null, false, null, null, 'credential')`,
		),
	},
	"issue_resolved_recompute": {
		Rows:  []string{catalogueIssues, catalogueIssueComponents},
		Calls: ownerCalls(`select public.issue_resolved_recompute(array['CAT-1'], true)`),
	},
	"priority_members_recompute": {
		Rows:  []string{catalogueIssues},
		Calls: ownerCalls(`select public.priority_members_recompute(array['CAT-1'], null, true)`),
>>>>>>> origin/legion/i19-e812
	},
	"session_clause_visible": {
		Rows: []string{
			`insert into public.projects (key, name, default_assignee) values ('CAT', 'catalogue', 'a') on conflict do nothing`,
			`insert into public.agent_sessions (id, project_key, placed_by_broker, person) values ('cat-session', 'CAT', true, 'a') on conflict do nothing`,
		},
		Calls: []OwnerFunctionCall{
			{SQL: `select public.session_clause_visible($1, $2::jsonb, $3)`, Args: []any{"cat-session", `{"open":true,"sees":["CAT"],"person":"a"}`, true}},
		},
	},
	"session_content_visible": {
		Rows: []string{
			`insert into public.projects (key, name, default_assignee) values ('CAT', 'catalogue', 'a') on conflict do nothing`,
			`insert into public.agent_sessions (id, project_key, placed_by_broker, person) values ('cat-session', 'CAT', true, 'a') on conflict do nothing`,
			`insert into public.agent_sessions (id, target_project_keys) values ('cat-token', '{CAT}') on conflict do nothing`,
		},
		Calls: []OwnerFunctionCall{
			{SQL: `select public.session_content_visible($1, $2::jsonb)`, Args: []any{"cat-session", `{"open":true,"sees":["CAT"],"person":"a"}`}},
			{SQL: `select public.session_content_visible($1, $2::jsonb)`, Args: []any{"cat-token", `{"open":true,"sees":[],"person":"a"}`}},
		},
	},
	"session_title_readable": {
		Rows: []string{
			`insert into public.projects (key, name, default_assignee) values ('CAT', 'catalogue', 'a') on conflict do nothing`,
			`insert into public.session_titles (session_id, title, titled_at, project_key) values ('cat-session', 'catalogue title', timestamptz '2026-01-01 00:00:00+00', 'CAT') on conflict do nothing`,
		},
		Calls: []OwnerFunctionCall{
			{SQL: `select * from public.session_title_readable($1, $2::jsonb)`, Args: []any{"cat-session", `{"open":true,"sees":["CAT"],"person":"a"}`}},
		},
	},
	"dispatch_graph_node_recorded": {
		Rows: []string{
			`insert into public.graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				values ('issue', 'CAT-1', 'issue', 'project', 'active', timestamptz '2026-01-01 00:00:00+00', '{"kind":"user","id":"a"}', 1) on conflict do nothing`,
		},
		Calls: []OwnerFunctionCall{
			{SQL: `select public.dispatch_graph_node_recorded($1, $2)`, Args: []any{"issue", "CAT-1"}},
		},
	},
	"dispatch_kept_ask_counts_v1": {
		Rows: []string{
			// The function answers nothing while a row of this kind stands. Deleting them all would leave the table with
			// too few rows to prove anything.
			`update public.backlink_pending set kind = 'graph_node', key = 'issue:CAT-' || id where kind = 'everything'`,
			`insert into public.backlink_pending (id, kind, key) overriding system value
				select 1000 + row_number() over (), arm.kind, arm.key from (values
					('graph_node', 'issue:CAT-1'),
					('graph_node', 'block:lens/cat#b1'),
					('graph_node', 'block:CAT-1/spec#b1'),
					('document_block', 'CAT-1/spec#b1'),
					('document_block', 'CAT-1/spec#b2'),
					('graph_node', 'artifact:CAT-1/spec'),
					('artifact', 'dddddddd-dddd-4ddd-8ddd-dddddddddddd'),
					('graph_node', 'comment:cccccccc-cccc-4ccc-8ccc-cccccccccccc'),
					('graph_node', 'comment_block:comment/cccccccc-cccc-4ccc-8ccc-cccccccccccc#b1'),
					('comment_block_row', 'cccccccc-cccc-4ccc-8ccc-cccccccccccc/b1'),
					('graph_node', 'message:eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee'),
					('graph_node', 'message_block:message/eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee#b1'),
					('message_block_row', 'eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee/b1'),
					('graph_node', 'ask:aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1'),
					('graph_node', 'ask_block:ask/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1#b1'),
					('ask_block_row', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1/b1'),
					('ask_block_target', 'ask/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2#question')
				) arm (kind, key)`,
			`insert into public.artifacts (id, project_key, slug, name, kind, created_by, ref_key)
				values ('dddddddd-dddd-4ddd-8ddd-dddddddddddd', 'CAT', 'spec', 'spec', 'doc', '{"kind":"user","id":"a"}', 'CAT-1/spec')`,
			`insert into public.refs (from_kind, from_id, to_kind, to_id) values
				('issue', 'CAT-1', 'ask', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2'),
				('lens_block', 'lens/cat#b1', 'ask', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2'),
				('artifact', 'dddddddd-dddd-4ddd-8ddd-dddddddddddd', 'ask', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2')`,
			`insert into public.block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version, to_types) values
				('dddddddd-dddd-4ddd-8ddd-dddddddddddd', 'b1', 'CAT-1/spec#b1', 'ask', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2', 1, null),
				('dddddddd-dddd-4ddd-8ddd-dddddddddddd', 'b3', 'CAT-1/spec#b3', 'ask_block', 'CAT-1/spec#b2', 1, '{decision}')`,
			`insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
				('block', 'CAT-1/spec#b1', 'mentions', 'ask', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2', timestamptz '2026-01-01 00:00:00+00', '{"kind":"user","id":"a"}', 1),
				('block', 'CAT-1/spec#b3', 'mentions', 'ask_block', 'CAT-1/spec#b2', timestamptz '2026-01-01 00:00:00+00', '{"kind":"user","id":"a"}', 1)`,
			// These statistics are of the migrations' own tuples, none of which is at a block or an ask. By them the planner
			// searches for the kind alone, and the call would not show the search for the id.
			`select pg_clear_attribute_stats('public', 'graph_tuples', named, false) from unnest(array['from_kind', 'to_kind']) named`,
			`insert into public.comment_block_refs (comment_id, block_id, from_node, to_kind, to_id)
				values ('cccccccc-cccc-4ccc-8ccc-cccccccccccc', 'b1', 'comment/cccccccc-cccc-4ccc-8ccc-cccccccccccc#b1', 'ask', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2')`,
			`insert into public.message_block_refs (message_id, block_id, from_node, to_kind, to_id)
				values ('eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee', 'b1', 'message/eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee#b1', 'ask', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2')`,
			`insert into public.ask_block_refs (ask_id, block_id, from_node, to_kind, to_id)
				values ('aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1', 'b1', 'ask/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1#b1', 'ask', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2')`,
			`insert into public.ask_blocks (ask_id, block_id, node_id, type, text_sha256, excerpt, changed_revision, changed_at, position)
				values ('aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2', 'question', 'ask/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2#question', 'paragraph', '', '', 1, timestamptz '2026-01-01 00:00:00+00', 0)`,
			// The check turns the marking triggers off, so the storage identity that the function compares is empty.
			`insert into public.backlink_counts (target_kind, target_id, definition, storage, count, keys, deltas, counted_at, source_restricted) values
				('ask', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa3', 'catalogue', '', 1, '{}', '{}', timestamptz '2026-01-01 00:00:00+00', false),
				('ask', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa4', 'catalogue', '', 1, '{}', '{}', timestamptz '2026-01-01 00:00:00+00', false)`,
			`insert into public.backlink_marks (id, target_kind, target_id) overriding system value values (1001, 'ask', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa4')`,
		},
		Calls: []OwnerFunctionCall{
			{
				SQL: `select * from public.dispatch_kept_ask_counts_v1($1, $2, $3)`,
				Args: []any{
					[]string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa3", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa4"},
					"catalogue", `{"author":{"kind":"person","id":"a"}}`,
				},
			},
		},
	},
}

func lookupOwnerProof(proofs map[string]OwnerFunctionProof, key string) (OwnerFunctionProof, bool) {
	if proof, ok := proofs[key]; ok {
		return proof, true
	}
	for name, proof := range proofs {
		if strings.ToLower(name) == key {
			return proof, true
		}
	}
	return OwnerFunctionProof{}, false
}

func unionSorted(a, b []string) []string {
	merged := slices.Concat(a, b)
	slices.Sort(merged)
	return slices.Compact(merged)
}

// ProveOwnerFunctionIndexes checks every security-definer function of schema public that
// store.RequestRole may execute, that is not a trigger, and whose text reaches a protected table.
// Each function must have listed calls in ownerFunctionProofs that together find a row by an index
// in every reached protected table without reading any protected table or index whole. A whole read
// that indexExceptions names by its table and its function is no fault.
func ProveOwnerFunctionIndexes(t testing.TB, database *store.Store) {
	t.Helper()
	ctx := testwait.Context(t)
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("storetest: acquire connection for owner-function index proof: %v", err)
	}
	defer connection.Release()
	faults, err := proveOwnerFunctions(ctx, connection.Conn(), ownerFunctionProofs)
	if err == nil {
		faults, err = withoutExceptedReads(faults, indexExceptions)
	}
	if err != nil {
		t.Fatalf("storetest: prove owner-function indexes: %v", err)
	}
	for _, fault := range faults {
		t.Errorf("storetest: FAIL: %s", fault)
	}
}

func withoutExceptedReads(faults []OwnerFunctionFault, exceptions []indexException) ([]OwnerFunctionFault, error) {
	if err := checkExceptions(exceptions); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(faults), func(fault OwnerFunctionFault) bool {
		return fault.Whole && slices.ContainsFunc(exceptions, func(exception indexException) bool {
			return exception.table == fault.Table && exception.function == fault.Function
		})
	}), nil
}

func proveOwnerFunctions(ctx context.Context, conn *pgx.Conn, proofs map[string]OwnerFunctionProof) ([]OwnerFunctionFault, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin the catalogue proof transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	catalog, err := prepareTables(ctx, tx, nil)
	if err != nil {
		return nil, err
	}
	var faults []OwnerFunctionFault
	for _, key := range slices.Sorted(maps.Keys(catalog.bodies)) {
		body := catalog.bodies[key]
		if !body.Executable {
			continue
		}
		tables, dynamic := catalog.reachedFrom(key)
		if len(tables) == 0 && !dynamic {
			continue
		}
		proof, listed := lookupOwnerProof(proofs, key)
		if !listed || len(proof.Calls) == 0 {
			faults = append(faults, OwnerFunctionFault{
				Function: body.Name,
				Refused:  errors.New("the function has no calls in the owner-function index proof catalogue"),
			})
			continue
		}
		if dynamic && len(proof.Tables) == 0 {
			faults = append(faults, OwnerFunctionFault{
				Function: body.Name,
				Refused:  errors.New("the function executes SQL that it builds and names no reached protected tables in the catalogue"),
			})
			continue
		}
		unknownListed := false
		for _, table := range proof.Tables {
			if _, known := catalog.protected[table]; !known {
				unknownListed = true
				faults = append(faults, OwnerFunctionFault{
					Function: body.Name,
					Table:    table,
					Refused:  errors.New("the listed table is not a protected table"),
				})
			}
		}
		if unknownListed {
			continue
		}
		required := unionSorted(tables, proof.Tables)
		fnFaults, err := proveOneOwnerFunction(ctx, tx, body.Name, required, proof, catalog)
		if err != nil {
			return nil, err
		}
		faults = append(faults, fnFaults...)
	}
	return faults, nil
}

func proveOneOwnerFunction(ctx context.Context, tx pgx.Tx, name string, required []string, proof OwnerFunctionProof, catalog checkCatalog) ([]OwnerFunctionFault, error) {
	fnTx, err := tx.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin savepoint for %s: %w", name, err)
	}
	defer func() { _ = fnTx.Rollback(ctx) }()

	if _, err := fnTx.Exec(ctx, "set local role none"); err != nil {
		return nil, fmt.Errorf("become the tables' owner for %s: %w", name, err)
	}
	for _, sql := range proof.Rows {
		if _, err := fnTx.Exec(ctx, sql); err != nil {
			return []OwnerFunctionFault{{Function: name, Refused: fmt.Errorf("seed the function's rows: %w", err)}}, nil
		}
	}
	if len(proof.Rows) > 0 {
		if _, err := fnTx.Exec(ctx, "set constraints all immediate"); err != nil {
			return []OwnerFunctionFault{{Function: name, Refused: fmt.Errorf("check the function's seeded rows: %w", err)}}, nil
		}
	}

	heldRows := make(map[string]tableRows, len(required))
	var faults []OwnerFunctionFault
	hasNonSingleton := false
	for _, table := range required {
		rows := catalog.protected[table]
		if len(proof.Rows) > 0 {
			if err := fnTx.QueryRow(ctx, "select count(*) from "+publicTable(table)).Scan(&rows.held); err != nil {
				return nil, fmt.Errorf("count the rows of %s for %s: %w", table, name, err)
			}
			needed := int64(seededRows)
			if rows.oneRow != "" {
				needed = 1
			}
			if rows.held >= needed {
				rows.refused = nil
			}
		}
		heldRows[table] = rows
		if rows.oneRow == "" {
			hasNonSingleton = true
			if rows.refused != nil || rows.held < seededRows {
				faults = append(faults, OwnerFunctionFault{
					Function: name,
					Table:    table,
					Refused:  cmp.Or(rows.refused, fmt.Errorf("the table holds %d rows in the check's database, fewer than the %d that tell a search from a whole read", rows.held, seededRows)),
				})
			}
		} else if rows.refused != nil || rows.held < 1 {
			faults = append(faults, OwnerFunctionFault{
				Function: name,
				Table:    table,
				Refused:  cmp.Or(rows.refused, fmt.Errorf("the one-row table holds %d rows in the check's database", rows.held)),
			})
		}
	}

	projects := catalog.projects
	if len(proof.Rows) > 0 {
		if err := fnTx.QueryRow(ctx, "select array(select key from projects)").Scan(&projects); err != nil {
			return nil, fmt.Errorf("read projects for %s: %w", name, err)
		}
	}
	if _, err := fnTx.Exec(ctx, "set local role "+store.RequestRole); err != nil {
		return nil, fmt.Errorf("become %s for %s: %w", store.RequestRole, name, err)
	}
	if err := store.SetViewer(ctx, fnTx, store.Viewer{Open: true, Sees: projects}); err != nil {
		return nil, fmt.Errorf("set viewer for %s: %w", name, err)
	}

	reachedByIndex := map[string]bool{}
	wholeOnTable := map[string]bool{}
	for _, call := range proof.Calls {
		reads, err := runOwnerCall(ctx, fnTx, call)
		if err != nil {
			var callErr *ownerCallError
			if errors.As(err, &callErr) {
				faults = append(faults, OwnerFunctionFault{Function: name, Call: call.SQL, Refused: callErr.err})
				continue
			}
			return nil, err
		}
		callWhole := false
		for _, table := range slices.Sorted(maps.Keys(reads)) {
			rows, isProtected := catalog.protected[table]
			if !isProtected {
				continue
			}
			if updated, ok := heldRows[table]; ok {
				rows = updated
			}
			if rows.oneRow != "" && rows.refused == nil {
				continue
			}
			read := reads[table]
			if read == (tableReads{}) {
				continue
			}
			if whole, _, _ := judgeReads(read, rows.held, nil); whole {
				callWhole = true
				wholeOnTable[table] = true
				faults = append(faults, OwnerFunctionFault{Function: name, Table: table, Call: call.SQL, Whole: true})
			}
		}
		callFound := false
		for _, table := range required {
			rows := heldRows[table]
			if rows.oneRow != "" && rows.refused == nil {
				continue
			}
			read := reads[table]
			whole, unproved, _ := judgeReads(read, rows.held, nil)
			if !whole && unproved == nil {
				callFound = true
				reachedByIndex[table] = true
			}
		}
		if hasNonSingleton && !callFound && !callWhole {
			faults = append(faults, OwnerFunctionFault{
				Function: name,
				Call:     call.SQL,
				Refused:  errors.New("the call found no row of any reached protected table by an index"),
			})
		}
	}

	for _, table := range required {
		rows := heldRows[table]
		if rows.oneRow != "" && rows.refused == nil {
			continue
		}
		if rows.refused != nil || rows.held < seededRows || wholeOnTable[table] {
			continue
		}
		if !reachedByIndex[table] {
			faults = append(faults, OwnerFunctionFault{
				Function: name,
				Table:    table,
				Refused:  errors.New("no listed call found a row of the table by an index"),
			})
		}
	}
	return faults, nil
}

type ownerCallError struct{ err error }

func (e *ownerCallError) Error() string { return e.err.Error() }

func (e *ownerCallError) Unwrap() error { return e.err }

func runOwnerCall(ctx context.Context, tx pgx.Tx, call OwnerFunctionCall) (map[string]tableReads, error) {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = savepoint.Rollback(ctx) }()
	before, err := scanCounts(ctx, savepoint)
	if err != nil {
		return nil, err
	}
	if err := withoutIndexOnlyScans(ctx, savepoint); err != nil {
		return nil, err
	}
	rows, callErr := savepoint.Query(ctx, call.SQL, call.Args...)
	if callErr == nil {
		rows.Close()
		callErr = rows.Err()
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if callErr != nil {
		return nil, &ownerCallError{err: callErr}
	}
	after, err := scanCounts(ctx, savepoint)
	if err != nil {
		return nil, err
	}
	return readsBetween(before, after), nil
}

type deferredFunction struct {
	function string
	table    string
	reason   string
	sent     map[string]bool
}

type deferredList map[string]*deferredFunction

func (l deferredList) add(statement requestStatement, function, table, reason string) {
	if l == nil {
		return
	}
	key := strings.Join([]string{function, table, reason}, "\x00")
	held := l[key]
	if held == nil {
		held = &deferredFunction{function: function, table: table, reason: reason, sent: map[string]bool{}}
		l[key] = held
	}
	held.sent[statement.sql] = true
}

func (l deferredList) sorted() []deferredFunction {
	var out []deferredFunction
	for _, key := range slices.Sorted(maps.Keys(l)) {
		out = append(out, *l[key])
	}
	return out
}

type unprovedKind int

const (
	unprovedNone unprovedKind = iota
	unprovedStatementReadsTable
	unprovedTooFewRows
	unprovedNoRow
)

func judgeCalls(ctx context.Context, tx pgx.Tx, statement requestStatement, functions []string, request statementSearches, catalog checkCatalog, found faultList, oneRow oneRowReads, proofs map[string]OwnerFunctionProof, deferred deferredList) (map[string]tableReads, error) {
	if len(functions) == 0 {
		return nil, nil
	}
	before, err := scanCounts(ctx, tx)
	if err != nil {
		return nil, err
	}
	refused := executeAgain(ctx, tx, statement)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	after, err := scanCounts(ctx, tx)
	if err != nil {
		return nil, err
	}
	reads := readsBetween(before, after)
	for _, function := range functions {
		tables, dynamic := catalog.reachedFrom(function)
		name := catalog.bodies[function].Name
		if refused != nil {
			found.add(statement, IndexFault{Function: name, Refused: refused})
		}
		allTables := tables
		listed := false
		if proofs != nil && (len(tables) > 0 || dynamic) {
			var proof OwnerFunctionProof
			proof, listed = lookupOwnerProof(proofs, function)
			if !listed || len(proof.Calls) == 0 {
				listed = false
				found.add(statement, IndexFault{Function: name, Refused: errors.New("the function has no calls in the owner-function index proof catalogue")})
			} else if len(proof.Tables) > 0 {
				allTables = unionSorted(tables, proof.Tables)
			}
		}
		if dynamic {
			reason := "it executes SQL that it builds, so its text does not name every table that it reads"
			if listed {
				deferred.add(statement, name, "", reason)
			} else {
				found.add(statement, IndexFault{Function: name, Refused: errors.New(reason)})
			}
		}
		for _, table := range allTables {
			rows, known := catalog.protected[table]
			if !known {
				continue
			}
			if rows.oneRow != "" && rows.refused == nil {
				if reads[table].wholeScans+reads[table].indexScans > 0 {
					oneRow.add(table, rows, statement)
				}
				continue
			}
			whole, unproved, kind := judgeReads(reads[table], rows.held, request.byTable[len(bitmapScans)-1][table])
			switch {
			case whole:
				found.add(statement, IndexFault{Table: table, Function: name, Whole: true})
			case unproved != nil && refused == nil:
				if listed && (kind == unprovedNoRow || kind == unprovedStatementReadsTable) {
					deferred.add(statement, name, table, unproved.Error())
				} else {
					found.add(statement, IndexFault{Table: table, Function: name, Refused: unproved})
				}
			}
		}
	}
	return reads, nil
}

func judgeReads(reads tableReads, rows int64, beside []indexSearch) (whole bool, unproved error, kind unprovedKind) {
	switch {
	case reads.wholeScans > 0 && wholeReads(beside) == 0,
		len(beside) == 0 && rows >= seededRows && reads.widest*2 >= rows:
		return true, nil, unprovedNone
	case len(beside) > 0:
		return false, errors.New("the statement also reads the table itself, so the counters do not show what the function reads"), unprovedStatementReadsTable
	case reads.inserted > 0 && reads.indexScans == 0:
		return false, nil, unprovedNone
	case rows < seededRows:
		return false, fmt.Errorf("the table holds %d rows in the check's database, fewer than the %d that tell a search from a whole read", rows, seededRows), unprovedTooFewRows
	case reads.found == 0:
		return false, errors.New("the call found no row of the table by an index"), unprovedNoRow
	}
	return false, nil, unprovedNone
}

func executeAgain(ctx context.Context, tx pgx.Tx, statement requestStatement) error {
	if !statement.kept {
		return errors.New("its arguments were not kept")
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return errWithoutValues(err)
	}
	defer func() { _ = savepoint.Rollback(ctx) }()
	if err := withoutIndexOnlyScans(ctx, savepoint); err != nil {
		return errWithoutValues(err)
	}
	rows, err := savepoint.Query(ctx, statement.sql, statement.args...)
	if err == nil {
		rows.Close()
		err = rows.Err()
	}
	return errWithoutValues(err)
}

func withoutIndexOnlyScans(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "set local enable_indexonlyscan = off")
	return err
}

func errWithoutValues(err error) error {
	if err == nil {
		return nil
	}
	var refused *pgconn.PgError
	if errors.As(err, &refused) {
		return fmt.Errorf("the call failed with SQLSTATE %s", refused.Code)
	}
	return errors.New("the call could not be sent")
}
