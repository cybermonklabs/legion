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

func publicNamesIn(sql string) (relations, calls []string, err error) {
	if parserTrapped.Load() {
		return nil, nil, errors.New("the SQL parser trapped earlier in this process")
	}
	defer func() {
		if trap := recover(); trap != nil {
			parserTrapped.Store(true)
			relations, calls, err = nil, nil, fmt.Errorf("the SQL parser trapped: %v", trap)
		}
	}()
	tree, err := pgquery.Parse(sql)
	if err != nil {
		return nil, nil, err
	}
	eachMessage(tree.ProtoReflect(), func(message protoreflect.Message) {
		switch named := message.Interface().(type) {
		case *pg_query.RangeVar:
			if schema := named.GetSchemaname(); schema == "" || schema == "public" {
				relations = append(relations, strings.ToLower(named.GetRelname()))
			}
		case *pg_query.FuncCall:
			parts := named.GetFuncname()
			if last := len(parts) - 1; last == 0 || last > 0 && parts[last-1].GetString_().GetSval() == "public" {
				calls = append(calls, strings.ToLower(parts[last].GetString_().GetSval()))
			}
		}
	})
	return relations, calls, nil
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
	Query      string
	overloads  []func() []string `db:"-"`
}

func (b catalogBody) names() []string {
	if b.Query != "" {
		if relations, calls, err := publicNamesIn(b.Query); err == nil {
			return slices.Concat(relations, calls)
		}
	}
	return bodyWord.FindAllString(nameLiteral.ReplaceAllString(b.Text, "''"), -1)
}

func (b catalogBody) namesWithoutLiterals() []string {
	if len(b.overloads) == 0 {
		return b.names()
	}
	var names []string
	for _, overload := range b.overloads {
		names = append(names, overload()...)
	}
	return names
}

func readBodies(ctx context.Context, tx pgx.Tx) (map[string]catalogBody, error) {
	rows, err := tx.Query(ctx, `
		select p.proname::text, p.prosecdef,
			p.prosecdef and p.prorettype <> 'pg_catalog.trigger'::regtype
				and has_function_privilege($1::name, p.oid, 'EXECUTE'),
			false, lower(pg_get_functiondef(p.oid)),
			case when l.lanname <> 'sql' then '' when p.prosqlbody is null then lower(p.prosrc) else lower(pg_get_functiondef(p.oid)) end
		from pg_proc p join pg_language l on l.oid = p.prolang
		where p.pronamespace = 'public'::regnamespace and p.prokind in ('f', 'p') and not exists (select from pg_depend d
			where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
		union all
		select c.relname::text, false, false, true, lower(pg_get_viewdef(c.oid)), ''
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
		held.overloads = append(held.overloads, sync.OnceValue(body.names))
		bodies[key] = held
	}
	return bodies, nil
}

// mayCall says that sql holds the name of a function: the parser takes milliseconds for a text. An identifier with a
// Unicode escape can spell a name that its text does not hold.
func (c checkCatalog) mayCall(sql string) bool {
	text := strings.ToLower(sql)
	if strings.Contains(text, `u&"`) {
		return true
	}
	for word := range strings.FieldsFuncSeq(text, func(r rune) bool { return r != '_' && (r < '0' || r > '9') && (r < 'a' || r > 'z') }) {
		if body, known := c.bodies[word]; known && !body.View {
			return true
		}
	}
	return false
}

func (c checkCatalog) calledIn(sql string) ([]string, error) {
	if !c.mayCall(sql) {
		return nil, nil
	}
	_, names, err := publicNamesIn(sql)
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

var viewerFunctions = []string{
	"dispatch_privacy_active", "dispatch_viewer_closed_repositories", "dispatch_viewer_hidden_named_repositories", "dispatch_viewer_projects",
}

// viewerProjectsAsInstalled takes the place of dispatch_viewer_projects while another function is proved. The real one reads
// every project to say whether the viewer sees them all, and a counter does not tell that read from one of the function that
// asks for the list.
const viewerProjectsAsInstalled = `create or replace function public.dispatch_viewer_projects() returns text[]
	language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
	as $$ select string_to_array(current_setting('dispatch.viewer_sees', true), ',') || '*'::text $$`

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
		words := bodyWord.FindAllString(text, -1)
		if withoutLiterals {
			words = c.bodies[name].namesWithoutLiterals()
		}
		for _, word := range words {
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
// Setup holds the SQL that the tables' owner runs before this call alone: it is rolled back with the
// call and its own reads are not counted.
type OwnerFunctionCall struct {
	Setup []string
	SQL   string
	Args  []any
}

// OwnerFunctionProof holds the fixture rows and standalone calls that prove one owner-run function
// finds rows by index in every protected table it reaches. Dynamic-SQL functions also name their
// reached protected tables in Tables.
type OwnerFunctionProof struct {
	Rows   []string
	Calls  []OwnerFunctionCall
	Tables []string
	// Unread holds the tables that the function's text names and that no call of it can read, each with the reason.
	Unread map[string]string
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

const (
	catalogueArtifactID      = "ca7a0000-0000-4000-8000-000000000001"
	catalogueAskID           = "ca7a0000-0000-4000-8000-000000000002"
	catalogueCommentID       = "ca7a0000-0000-4000-8000-000000000003"
	catalogueStatusCommentID = "ca7a0000-0000-4000-8000-000000000004"
	catalogueMessageID       = "ca7a0000-0000-4000-8000-000000000005"
	catalogueDirectMessageID = "ca7a0000-0000-4000-8000-000000000006"
	catalogueGoingRequestID  = "ca7a0000-0000-4000-8000-000000000007"
	catalogueFileID          = "ca7a0000-0000-4000-8000-000000000008"
	catalogueDirectPostID    = "ca7a0000-0000-4000-8000-000000000009"

	catalogueProject = `insert into public.projects (key, name, default_assignee) values ('CAT', 'catalogue', 'a') on conflict do nothing`
	catalogueSession = `insert into public.agent_sessions (id, project_key, placed_by_broker, person) values ('cat-session', 'CAT', true, 'a') on conflict do nothing`
	catalogueIssues  = `insert into public.issues (key, project_key, number, title, created_by, rank, parent_key) values
		('CAT-1', 'CAT', 1, 'catalogue parent', '{"kind":"user","id":"a"}', 'r000001', null),
		('CAT-2', 'CAT', 2, 'catalogue child', '{"kind":"user","id":"a"}', 'r000002', 'CAT-1') on conflict do nothing`
	catalogueClaim         = `update public.issues set claimed_by = '{"kind":"session","id":"cat-session","project":"CAT"}', claimed_at = now() where key = 'CAT-1'`
	catalogueSearchedIssue = `insert into public.issues (key, project_key, number, title, created_by, rank, search) values
		('CAT-3', 'CAT', 3, 'catalogueword', '{"kind":"user","id":"a"}', 'r000003', 'catalogueword') on conflict do nothing`
	catalogueIssueComponents = `insert into public.issue_components (issue_key, mode, project_key) values ('CAT-1', 'explicit', 'CAT') on conflict do nothing`
	catalogueResultID        = "ca7a0000-0000-4000-8000-000000000008"
	catalogueHandoffID       = "ca7a0000-0000-4000-8000-000000000009"

	catalogueIssueNode = `insert into public.graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('issue', 'CAT-1', 'issue', 'project', 'active', timestamptz '2026-01-01 00:00:00+00', '{"kind":"user","id":"a"}', 1) on conflict do nothing`
	catalogueExternalLink = `insert into public.issue_external_links (issue_key, url, kind) values ('CAT-1', 'https://example.test/Catalogue', 'link') on conflict do nothing`
	catalogueComponents   = `insert into public.components (project_key, id, title, prose, parent, snapshot_id, source_id)
		values ('CAT', 'cat-child', 'catalogue', 'catalogue', 'cat-parent', 1, 1) on conflict do nothing`
	catalogueComponentDepends = `insert into public.component_depends (project_key, from_id, to_id) values ('CAT', 'cat-child', 'cat-target') on conflict do nothing`
	catalogueComponentMembers = `insert into public.issue_component_members (issue_key, project_key, component_id) values ('CAT-1', 'CAT', 'cat-child') on conflict do nothing`
	catalogueResult           = `insert into public.check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
		values ('` + catalogueResultID + `', 'CAT-1', 'CAT-1', '` + catalogueArtifactID + `', 'b1', 1, '', '', repeat('0', 40), 'fail', '{"kind":"user","id":"a"}') on conflict do nothing`
	catalogueHandoff = `insert into public.handoffs (id, issue_key, phase, version, body, author)
		values ('` + catalogueHandoffID + `', 'CAT-1', 'plan', 1, 'catalogue', '{"kind":"user","id":"a"}') on conflict do nothing`
	catalogueArtifact = `insert into public.artifacts (id, slug, name, kind, created_by, project_key)
		values ('` + catalogueArtifactID + `', 'catalogue', 'catalogue', 'doc', '{"kind":"user","id":"a"}', 'CAT') on conflict do nothing`
	catalogueArtifactDeletion = `insert into public.artifact_deletions (artifact_id) values ('` + catalogueArtifactID + `') on conflict do nothing`
	catalogueDocumentSearch   = `insert into public.document_search (artifact_id, number, created_at, search, project_key)
		values ('` + catalogueArtifactID + `', 1, now(), 'catalogueword', 'CAT') on conflict do nothing`
	catalogueFile = `insert into public.artifacts (id, slug, name, kind, created_by, project_key)
		values ('` + catalogueFileID + `', 'catalogue-file', 'catalogue-file', 'file', '{"kind":"user","id":"a"}', 'CAT') on conflict do nothing`
	catalogueFileText = `insert into public.file_text (artifact_id, number, state, text, project_key)
		values ('` + catalogueFileID + `', 1, 'text', 'catalogueword', 'CAT') on conflict do nothing`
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
	catalogueDirectPost = `insert into public.comments (id, author, body, direct_session_id) values
		('` + catalogueDirectPostID + `', '{"kind":"user","id":"a"}', 'catalogueword', 'cat-session') on conflict do nothing`
	catalogueTextVersion = `insert into public.search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
		values ('comment', '` + catalogueCommentID + `', 'CAT', 1, 1, now(), 'catalogueword', 'event', 'catalogueword') on conflict do nothing`
	catalogueSearchItems = `insert into public.search_items (kind, id, project_key, subject_project, author, written_at, node_kind, node_id, text, search)
		select item.kind, item.id, 'CAT', 'CAT', jsonb_build_object('kind', item.author_kind, 'id', item.author), now(), item.kind, item.id, 'catalogueword', 'catalogueword'
		from (values ('issue', 'CAT-1', 'user', 'a'), ('document', '` + catalogueArtifactID + `', 'user', 'a'),
			('document', '` + catalogueFileID + `', 'user', 'a'),
			('comment', '` + catalogueStatusCommentID + `', 'system', 'parent-status-rule'), ('ask', '` + catalogueAskID + `', 'session', 'cat-session'),
			('message', '` + catalogueMessageID + `', 'user', 'a')) item(kind, id, author_kind, author) on conflict do nothing`
	catalogueSearchItemTerms = `insert into public.search_items_bm25_terms (kind, id, lexemes, counts, length, stamp)
		values ('issue', 'CAT-1', '{catalogueword}', '{1}', 1, 'catalogue stamp') on conflict do nothing`
	catalogueEmbedding = `insert into public.embeddings (kind, id, text_snapshot, content_hash)
		values ('document_block', 'cat-window#0', 'catalogueword', 'catalogue hash') on conflict do nothing`
	catalogueQueuedWindow = `insert into public.embedding_queue (kind, id, text_snapshot, content_hash)
		values ('document_block', '` + catalogueArtifactID + `#b1', 'catalogueword', 'catalogue hash') on conflict do nothing`
	catalogueGoing = `insert into public.going_requests (id, author, project, words, ends_at)
		values ('` + catalogueGoingRequestID + `', '{"kind":"user","id":"a"}', 'CAT', 'catalogue', now()) on conflict do nothing`
	catalogueGoingRun = `insert into public.going_runs (id, author_login, words) values ('` + catalogueGoingRequestID + `', 'a', 'catalogue') on conflict do nothing`
	catalogueTree     = `insert into public.text_trees (sum, mode, version, tree) values ('\xca7a', 1, -1, '\x00') on conflict do nothing`
	cataloguePriority = `with node as (
			insert into public.priority_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('priority', 'cat-priority', 'priority', 'project', 'live', timestamptz '2001-01-01 00:00:00+00', '{"kind":"user","id":"a"}', 1) on conflict do nothing)
		insert into public.priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select fact.from_kind, fact.from_id, fact.kind, fact.to_kind, fact.to_id, timestamptz '2001-01-01 00:00:00+00', '{"kind":"user","id":"a"}', 1
		from (values ('priority', 'cat-priority', 'state', 'value', 'live'), ('issue', 'CAT-1', 'advances', 'priority', 'cat-priority')) fact(from_kind, from_id, kind, to_kind, to_id)`
	catalogueEvents = `insert into public.events (issue_key, seq, type, actor, payload, notify, created_at)
		select event.issue_key, event.seq, event.type, jsonb_build_object('kind', event.actor_kind, 'id', event.actor), event.payload::jsonb,
			false, timestamptz '2001-01-01 00:00:00+00'
		from (values
			('CAT-1', 1, 'issue.created', 'user', 'a', '{"status":"triage"}'),
			('CAT-2', 1, 'issue.created', 'user', 'a', '{"parent":"CAT-1","blocked_by":["CAT-1"]}'),
			('CAT-1', 2, 'message.created', 'session', 'cat-session', '{"id":"` + catalogueMessageID + `"}'),
			(null, 1, 'message.delivery', 'session', 'cat-session', '{"state":"failed"}'),
			('CAT-1', 3, 'comment.delivery', 'user', 'a', '{"comment_id":"` + catalogueCommentID + `"}'),
			(null, 1, 'comment.created', 'user', 'a', '{"id":"` + catalogueCommentID + `"}'),
			(null, 1, 'ask.opened', 'user', 'a', '{"id":"` + catalogueAskID + `","approval":{"artifact_id":"` + catalogueArtifactID + `","documents":[{"artifact_id":"` + catalogueArtifactID + `"}]}}'),
			(null, 1, 'ask.follower_added', 'user', 'a', '{"ask_id":"` + catalogueAskID + `"}'),
			(null, 1, 'artifact.version', 'user', 'a', '{"artifact_id":"` + catalogueArtifactID + `","version":{"number":1}}'),
			(null, 1, 'artifact.renamed', 'user', 'a', '{"artifact":{"id":"` + catalogueArtifactID + `"}}'),
			(null, 1, 'artifact.removed', 'user', 'a', '{"artifact":{"id":"` + catalogueArtifactID + `"}}')
		) event(issue_key, seq, type, actor_kind, actor, payload) on conflict do nothing`
	catalogueSentEvent = `insert into public.events (seq, type, actor, payload, published_destinations, notify, created_at) values
		(1, 'comment.created', '{"kind":"user","id":"a"}', '{"id":"` + catalogueCommentID + `"}', '{cat-topic}', false, '2001-01-01 00:00:00+00')`

	cataloguePrivateProject  = `update public.projects set visibility = 'private' where key = 'CAT'`
	cataloguePublicProjects  = `update public.projects set visibility = 'public' where visibility = 'private'`
	catalogueNothingPrepared = `update public.project_privacy_preparations set state = 'cancelled'`
	catalogueLimitedViewer   = `select set_config('dispatch.viewer_open', 'false', true)`
	catalogueSeesNothing     = `select set_config('dispatch.viewer_sees', '', true)`
	catalogueUnseenProject   = `insert into public.projects (key, name, default_assignee, visibility) values ('CATUNSEEN', 'catalogue unseen', 'a', 'private') on conflict do nothing`
	catalogueReachedProject  = `insert into public.session_reached_projects (session_id, project_key) values ('cat-session', 'CAT') on conflict do nothing`
	catalogueListedSessions  = `insert into public.agent_sessions (id, seen_before) values ('cat-wrote', true), ('cat-acted', true), ('cat-tied', true) on conflict do nothing`
	catalogueListedWrites    = `insert into public.events (seq, type, actor, payload, notify) values
		(1, 'user_state.updated', '{"kind":"session","id":"cat-wrote"}', '{}', false),
		(1, 'user_state.updated', '{"kind":"user","id":"a","act":{"session":"cat-acted"}}', '{}', false)`
	catalogueTiedSession  = `insert into public.session_owners (session_id, login) values ('cat-tied', 'a') on conflict do nothing`
	catalogueUnseenAccess = `insert into public.project_access (project_key, principal_kind, principal, added_by) values ('CATUNSEEN', 'person', 'a', '{"kind":"user","id":"a"}') on conflict do nothing`

	catalogueAllButUnseen = `select set_config('dispatch.viewer_sees', (select string_agg(key, ',') from public.projects where key <> 'CATUNSEEN'), true)`

	catalogueCount  = `public.dispatch_search_items('count', 'catalogueword', '', null, null, null, null, null, null, null, 100, null, null, null)`
	catalogueSearch = `public.dispatch_search_items('condition_words', '', 'catalogueword'::tsquery, null, null, null, null, null, null, null, 100, null, null, null)`

	catalogueSearchByAuthor = `public.dispatch_search_items('condition_words', '', 'catalogueword'::tsquery, null, null, null, 'cat-session', null, null, null, 100, null, null, null)`
)

var (
	catalogueSearched = []string{
		catalogueProject, catalogueSession, catalogueIssues, catalogueIssueNode, catalogueArtifact, catalogueArtifactDeletion, catalogueDocumentSearch,
		catalogueFile, catalogueFileText, catalogueAsk,
		catalogueComments, catalogueMessages, catalogueSearchItems, catalogueSearchItemTerms,
	}
	catalogueSearchedTables = []string{
		"artifact_deletions", "artifacts", "asks", "comments", "document_search", "file_text", "issues", "messages", "projects", "search_items",
	}
)

const catalogueRepositoryNames = `insert into public.github_repository_observations
	(source, source_key, repository_id, repository, previous_repository, action, observed_at, last_observed_at)
	values ('github_delivery', 'catalogue-renamed', 1, 'acme/catalogue', 'acme/catalogue-before', 'renamed', now(), now()),
		('github_delivery', 'catalogue-unseen-renamed', 2, 'acme/unseen', 'acme/unseen-before', 'renamed', now(), now())`

// cataloguePullRequests gives the pull request 2 of acme/catalogue a stored item with a mark, a head, a delivery, a link and
// a task, and the pull request 1 an item alone. The hidden project names acme/unseen in each other table, and
// acme/unseen-result in a result of a check.
var cataloguePullRequests = []string{
	catalogueProject, catalogueIssues, catalogueArtifact, catalogueUnseenProject, catalogueRepositoryNames,
	`insert into public.issues (key, project_key, number, title, created_by, rank) values
		('CATUNSEEN-1', 'CATUNSEEN', 1, 'catalogue unseen', '{"kind":"user","id":"a"}', 'r000001'),
		('CATUNSEEN-2', 'CATUNSEEN', 2, 'catalogue unseen', '{"kind":"user","id":"a"}', 'r000002')`,
	`insert into public.pull_request_items (repo, number, item_claims_unread) values ('acme/catalogue', 1, false), ('acme/catalogue', 2, false)`,
	`insert into public.pull_request_item_claim_marks (id, repo, number) overriding system value values (-1, 'acme/catalogue', 2)`,
	`insert into public.pull_request_heads (repo, number, head_sha, state, issue_key) values ('acme/catalogue', 2, repeat('0', 40), 'open', 'CAT-1')`,
	`insert into public.delivery_pull_requests (repo, number, title, url, author, issue_key)
		values ('acme/catalogue', 2, 'catalogue', 'https://github.com/acme/catalogue/pull/2', 'a', 'CAT-1')`,
	`insert into public.workflow_task_pull_requests (repo, number, issue_key, task_key) values ('acme/catalogue', 2, 'CAT-1', 'catalogue')`,
	`insert into public.issue_external_links (issue_key, url, kind) values ('CAT-1', 'https://github.com/acme/catalogue/pull/2', 'link')`,
	`insert into public.architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('CATUNSEEN', 'acme/unseen', 'main', 1, '{"kind":"user","id":"a"}')`,
	`insert into public.spec_sources (project_key, repo, branch, created_by) values ('CATUNSEEN', 'acme/unseen', 'main', '{"kind":"user","id":"a"}')`,
	`insert into public.pull_request_closes (id, repo, number, issue_key, rule, status, idle_since, entered_at) overriding system value
		values (-1, 'acme/unseen', 1, 'CATUNSEEN-1', 'idle', 'todo', now(), now())`,
	`insert into public.merge_window_stack_lending (repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at)
		values ('acme/unseen', 1, 'CATUNSEEN-1', 2, 'CATUNSEEN-2', 1, 'main', now())`,
	`insert into public.merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test)
		values ('acme/unseen', '` + catalogueArtifactID + `', 1, '', 'CATUNSEEN-1', 'own_failure', 1, '')`,
	`insert into public.merge_bot_stagings (repo, id, group_id, base_sha, members, commits, verdict) values ('acme/unseen', '` + catalogueArtifactID + `',
		'` + catalogueArtifactID + `', '', '[{"number":1,"rank":{"issue_key":"CATUNSEEN-1"}}]', '[]', 'unknown')`,
	`insert into public.check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha,
		commit_repo, verdict, actor) values ('CATUNSEEN-1', 'CATUNSEEN-1', '` + catalogueArtifactID + `', 'b1', 1, '', '', repeat('0', 40),
		'acme/unseen-result', 'fail', '{"kind":"user","id":"a"}')`,
}

// pullRequestCalls calls admission, a statement with a place for the repository and one for the number, for the two stored
// pull requests and for two that nobody stored.
func pullRequestCalls(admission string) []OwnerFunctionCall {
	calls := ownerCalls(fmt.Sprintf(admission, "acme/catalogue", 1), fmt.Sprintf(admission, "acme/catalogue", 2),
		fmt.Sprintf(admission, "acme/catalogue", 3), fmt.Sprintf(admission, "acme/unseen-result", 1))
	for index := range calls {
		calls[index].Setup = []string{catalogueLimitedViewer, catalogueAllButUnseen}
	}
	return calls
}

func ownerCalls(statements ...string) []OwnerFunctionCall {
	calls := make([]OwnerFunctionCall, len(statements))
	for index, sql := range statements {
		calls[index].SQL = sql
	}
	return calls
}

var ownerFunctionProofs = map[string]OwnerFunctionProof{
	"dispatch_agent_standings": {
		Rows: []string{catalogueProject, catalogueSession},
		Calls: []OwnerFunctionCall{{
			Setup: []string{catalogueLimitedViewer, catalogueUnseenProject, catalogueUnseenAccess},
			SQL:   `select * from public.dispatch_agent_standings(array['cat-session', 'no-session'], array['a', null])`,
		}},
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
	"dispatch_block_live_placement": {
		Rows: []string{`insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('block', 'CAT-1/spec#placed', 'part_of', 'artifact', 'CAT-1/spec', now(), '{"kind":"user","id":"a"}', 1),
				('block', 'CAT-1/spec#placed', 'state', 'value', 'gone', now(), '{"kind":"user","id":"a"}', 2)`},
		Calls: ownerCalls(`select public.dispatch_block_live_placement('CAT-1/spec#placed')`),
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
	"dispatch_comment_receipt_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_comment_receipt_event_keys(array['` + catalogueCommentID + `'])`),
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
	"dispatch_conversation_first": {
		Rows: []string{catalogueProject, catalogueSession, catalogueIssues, catalogueMessages, catalogueComments},
		Calls: ownerCalls(
			`select public.dispatch_conversation_first('message', '`+catalogueDirectMessageID+`')`,
			`select public.dispatch_conversation_first('message', '`+catalogueMessageID+`')`,
			`select public.dispatch_conversation_first('comment', '`+catalogueCommentID+`')`,
		),
	},
	"dispatch_direct_message_keys": {
		Rows:  []string{catalogueMessages, catalogueDirectPost},
		Calls: ownerCalls(`select * from public.dispatch_direct_message_keys('a')`),
	},
	"dispatch_document_search_keys": {
		Rows:  []string{catalogueProject, catalogueDocumentSearch},
		Calls: ownerCalls(`select * from public.dispatch_document_search_keys('catalogueword'::tsquery, null, 10)`),
	},
	"dispatch_embedding_window_keys": {
		Rows:  []string{catalogueEmbedding},
		Calls: ownerCalls(`select * from public.dispatch_embedding_window_keys('document_block', array['cat-window'])`),
	},
	"dispatch_event_actor": {
		Rows: []string{`insert into public.events (id, seq, type, actor, payload, notify)
			values (900000001, 1, 'user_state.updated', '{"kind":"user","id":"a"}', '{}', false) on conflict do nothing`},
		Calls: ownerCalls(`select public.dispatch_event_actor(900000001)`),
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
		Rows: []string{catalogueProject, catalogueIssues, catalogueEvents, cataloguePriority},
		Calls: ownerCalls(
			`select * from public.dispatch_issue_inherited_values(array['CAT-2'], null)`,
			`select * from public.dispatch_issue_inherited_values(array['CAT-2'], '2002-01-01 00:00:00+00')`,
		),
		Unread: map[string]string{"projects": "projects is the name of a column there, which holds the viewer's list"},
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
		Rows: []string{catalogueProject, catalogueSession, catalogueIssues, catalogueClaim, catalogueArtifact, catalogueAsk, catalogueComments, catalogueMessages, catalogueGoing},
		Calls: ownerCalls(`select public.dispatch_lock_going_inputs('` + catalogueGoingRequestID + `', array['issue', 'document', 'ask', 'comment', 'message', 'session'],
			array['CAT-1', '` + catalogueArtifactID + `', '` + catalogueAskID + `', '` + catalogueCommentID + `', '` + catalogueMessageID + `', 'cat-session'],
			array['` + catalogueStatusCommentID + `']::uuid[], array['` + catalogueDirectMessageID + `']::uuid[])`),
	},
	"dispatch_lock_graph_inputs": {
		Rows: []string{
			catalogueSession, catalogueIssues, catalogueIssueNode, catalogueArtifact, catalogueAsk, catalogueComments, catalogueMessages,
			catalogueComponents, catalogueResult, catalogueHandoff, catalogueGoing, catalogueGoingRun,
		},
		Calls: ownerCalls(`select public.dispatch_lock_graph_inputs(
			array['artifact', 'ask', 'comment', 'component', 'handoff', 'interaction', 'message', 'result'],
			array['` + catalogueArtifactID + `', '` + catalogueAskID + `', '` + catalogueCommentID + `', 'CAT/cat-child',
				'` + catalogueHandoffID + `', '` + catalogueGoingRequestID + `', '` + catalogueMessageID + `', '` + catalogueResultID + `'],
			array_fill(''::text, array[8]),
			array['issue'], array['CAT-1'], array['delivered_to'], array['session'], array['cat-session'],
			null, null, null, null, null, null, null, null, null, null, null, null, null, null, null, null)`),
	},
	"dispatch_read_issue_rank_revision": {
		Rows:  []string{catalogueProject, catalogueIssues},
		Calls: ownerCalls(`select public.dispatch_read_issue_rank_revision('CAT-1')`),
	},
	"dispatch_read_issue_rank_revisions": {
		Rows:  []string{catalogueProject, catalogueIssues},
		Calls: ownerCalls(`select * from public.dispatch_read_issue_rank_revisions(array['CAT-1'])`),
	},
	"dispatch_read_project_rank_revision": {
		Rows:  []string{catalogueProject},
		Calls: ownerCalls(`select public.dispatch_read_project_rank_revision('CAT')`),
	},
	"dispatch_read_project_rank_revisions": {
		Rows:  []string{catalogueProject},
		Calls: ownerCalls(`select * from public.dispatch_read_project_rank_revisions(array['CAT'])`),
	},
	"dispatch_meaning_owners_queued": {
		Rows: []string{`insert into public.meaning_vectors_owner_repairs (id, kind, owner_id)
			overriding system value values (900000001, 'message_block', 'message/` + catalogueMessageID + `') on conflict do nothing`},
		Calls: ownerCalls(`select public.dispatch_meaning_owners_queued('message_block')`),
	},
	"dispatch_message_search_keys": {
		Rows:  []string{catalogueProject, catalogueMessages},
		Calls: ownerCalls(`select * from public.dispatch_message_search_keys('catalogueword'::tsquery, null, 10)`),
	},
	"dispatch_message_copy_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_message_copy_event_keys(array['` + catalogueMessageID + `'])`),
	},
	"dispatch_message_state_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_message_state_event_keys(array['` + catalogueMessageID + `'])`),
	},
	"dispatch_person_words_event_keys": {
		Rows:  []string{catalogueSentEvent},
		Calls: ownerCalls(`select * from public.dispatch_person_words_event_keys('cat-topic', '2000-01-01 00:00:00+00', '2002-01-01 00:00:00+00')`),
	},
	"dispatch_privacy_active": {
		Rows: []string{catalogueProject},
		Calls: []OwnerFunctionCall{
			{SQL: `select public.dispatch_privacy_active()`},
			{Setup: []string{cataloguePublicProjects}, SQL: `select public.dispatch_privacy_active()`},
		},
	},
	"dispatch_hidden_projects": {
		Rows: []string{catalogueProject},
		Calls: []OwnerFunctionCall{
			{Setup: []string{catalogueLimitedViewer, catalogueUnseenProject}, SQL: `select * from public.dispatch_hidden_projects(array['CAT', 'NONE'])`},
		},
	},
	"dispatch_project_hidden_private": {
		Rows:  []string{catalogueProject, cataloguePrivateProject},
		Calls: ownerCalls(`select public.dispatch_project_hidden_private('CAT', '{}')`),
	},
	"dispatch_projects_unseen": {
		Rows:  []string{catalogueProject},
		Calls: ownerCalls(`select public.dispatch_projects_unseen(array['CAT', 'NONE'], '{}')`),
	},
	"dispatch_projects_cover_all": {
		Calls: ownerCalls(`select public.dispatch_projects_cover_all(public.dispatch_viewer_projects())`),
	},
	"dispatch_read_display_trees": {
		Rows:  []string{catalogueTree},
		Calls: ownerCalls(`select * from public.dispatch_read_display_trees(-1, array['\xca7a']::bytea[], array[1]::smallint[])`),
	},
	"dispatch_role_held_hidden": {
		Rows: []string{
			catalogueProject, catalogueUnseenProject, catalogueSession, catalogueReachedProject, catalogueTiedSession,
			catalogueListedSessions, catalogueListedWrites,
			`insert into public.agent_sessions (id, person) values ('cat-older', 'a')`,
			`insert into public.session_projects (session_id, project_key) values ('cat-older', 'CAT'), ('cat-older', 'CATUNSEEN')`,
			`insert into public.session_projects_filled default values on conflict do nothing`,
			`insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				values ('role', 'cat-role', 'held_by', 'session', 'cat-older', now(), '{"kind":"session","id":"cat-older"}', 1),
					('role', 'cat-role-known', 'held_by', 'session', 'cat-session', now(), '{"kind":"session","id":"cat-session"}', 1),
					('role', 'cat-role-tied', 'held_by', 'session', 'cat-tied', now(), '{"kind":"session","id":"cat-tied"}', 1),
					('role', 'cat-role-wrote', 'held_by', 'session', 'cat-wrote', now(), '{"kind":"session","id":"cat-wrote"}', 1)`,
		},
		Calls: ownerCalls(
			`select public.dispatch_role_held_hidden('cat-role', '{"open":true,"private":true,"sees":["CAT"],"person":"a"}')`,
			`select public.dispatch_role_held_hidden('cat-role-known', '{"open":true,"private":true,"sees":["CAT"],"person":"a"}')`,
			`select public.dispatch_role_held_hidden('cat-role-tied', '{"open":true,"private":true,"sees":["CAT"],"person":"a"}')`,
			`select public.dispatch_role_held_hidden('cat-role-wrote', '{"open":true,"private":true,"sees":["CAT"],"person":"a"}')`,
			`select public.dispatch_role_held_hidden('cat-role', '{"private":true,"sees":["CAT"],"person":"a"}')`,
		),
	},
	"dispatch_search_builtin_candidates": {
		Rows: catalogueSearched,
		Calls: ownerCalls(`select * from public.dispatch_search_builtin_candidates('catalogueword', null, ''::tsquery, null, null, null, null, null, null, null)`,
			`select * from public.dispatch_search_builtin_candidates('catalogueword', null, ''::tsquery, null, null, null, 'cat-session', null, null, null)`),
		Tables: catalogueSearchedTables,
	},
	"dispatch_search_condition_words": {
		Rows:   catalogueSearched,
		Calls:  ownerCalls(`select * from public.dispatch_search_condition_words('catalogueword'::tsquery, 100, interval '1 minute', null)`),
		Tables: catalogueSearchedTables,
		Unread: map[string]string{"agent_sessions": "only a filter by author reads it, and this function passes none; dispatch_search_items proves the same statement with one"},
	},
	"dispatch_role_for_build": {
		Calls: ownerCalls(`select public.dispatch_role_for_build(2)`),
	},
	"dispatch_may_hide": {
		Calls: ownerCalls(`select public.dispatch_may_hide()`),
	},
	"dispatch_search_items": {
		Rows:   catalogueSearched,
		Calls:  ownerCalls(`select * from `+catalogueSearch, `select * from `+catalogueCount, `select * from `+catalogueSearchByAuthor),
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
	"dispatch_session_ask_keys": {
		Rows:  []string{catalogueProject, catalogueSession, catalogueAsk},
		Calls: ownerCalls(`select * from public.dispatch_session_ask_keys(array['cat-session'])`),
	},
	"dispatch_session_content_visible": {
		Rows: []string{
			`insert into public.projects (key, name, default_assignee) values ('CAT', 'catalogue', 'a') on conflict do nothing`,
			`insert into public.agent_sessions (id, project_key, placed_by_broker, person) values ('cat-session', 'CAT', true, 'a') on conflict do nothing`,
			`insert into public.agent_sessions (id, target_project_keys) values ('cat-token', '{CAT}') on conflict do nothing`,
			catalogueListedSessions, catalogueListedWrites, catalogueTiedSession,
		},
		Calls: []OwnerFunctionCall{
			{SQL: `select public.dispatch_session_content_visible('cat-session')`},
			{SQL: `select public.dispatch_session_content_visible('cat-wrote')`},
			{SQL: `select public.dispatch_session_content_visible('cat-tied')`},
			{Setup: []string{cataloguePrivateProject, catalogueSeesNothing}, SQL: `select public.dispatch_session_content_visible('cat-token')`},
		},
	},
	"dispatch_session_failed_delivery_event_keys": {
		Rows:  []string{catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_session_failed_delivery_event_keys('cat-session', '2000-01-01 00:00:00+00', '2002-01-01 00:00:00+00')`),
	},
	"dispatch_session_last_event_keys": {
		Rows:  []string{catalogueProject, catalogueSession, catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_session_last_event_keys(array['cat-session'])`),
	},
	"dispatch_session_of_another": {
		Rows:  []string{catalogueTiedSession},
		Calls: ownerCalls(`select public.dispatch_session_of_another('cat-tied', 'b')`),
	},
	"dispatch_session_hidden": {
		Rows: []string{
			catalogueProject, cataloguePrivateProject, catalogueSession, catalogueReachedProject,
			`insert into public.session_projects (session_id, project_key) values ('cat-older', 'CAT')`,
			`insert into public.agent_sessions (id, target_project_keys) values ('cat-token', '{CAT}') on conflict do nothing`,
			`insert into public.session_projects_filled default values on conflict do nothing`,
			catalogueTiedSession,
		},
		Calls: []OwnerFunctionCall{
			{Setup: []string{catalogueSeesNothing}, SQL: `select public.dispatch_session_hidden('cat-older', null)`},
			{Setup: []string{catalogueSeesNothing}, SQL: `select public.dispatch_session_hidden('cat-session', null)`},
			{Setup: []string{catalogueSeesNothing}, SQL: `select public.dispatch_session_hidden('cat-token', null)`},
			{Setup: []string{catalogueLimitedViewer, catalogueSeesNothing}, SQL: `select public.dispatch_session_hidden('cat-older', null)`},
			{Setup: []string{catalogueLimitedViewer, catalogueSeesNothing}, SQL: `select public.dispatch_session_hidden('cat-tied', null)`},
		},
		Unread: map[string]string{
			"events": "only the branch of an open reader in session_clause_visible reads it, and this function asks that one only for a reader who is not open",
		},
	},
	"dispatch_session_recorded": {
		Rows: []string{catalogueListedSessions, catalogueListedWrites, catalogueTiedSession},
		Calls: ownerCalls(
			`select public.dispatch_session_recorded('cat-wrote')`,
			`select public.dispatch_session_recorded('cat-acted')`,
			`select public.dispatch_session_recorded('cat-tied')`,
		),
	},
	"dispatch_session_visible": {
		Rows: []string{
			`insert into public.projects (key, name, default_assignee) values ('CAT', 'catalogue', 'a') on conflict do nothing`,
			`insert into public.agent_sessions (id, project_key, placed_by_broker, person) values ('cat-session', 'CAT', true, 'a') on conflict do nothing`,
		},
		Calls: ownerCalls(`select public.dispatch_session_visible('cat-session')`),
	},
	"dispatch_session_write_event_keys": {
		Rows:  []string{catalogueProject, catalogueSession, catalogueEvents},
		Calls: ownerCalls(`select * from public.dispatch_session_write_event_keys('CAT-1', 'cat-session', 0, 10)`),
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
	"dispatch_viewer_closed_repositories": {
		Rows:  cataloguePullRequests,
		Calls: []OwnerFunctionCall{{Setup: []string{catalogueAllButUnseen}, SQL: `select public.dispatch_viewer_closed_repositories()`}},
	},
	"dispatch_viewer_hidden_named_repositories": {
		Rows:  cataloguePullRequests,
		Calls: []OwnerFunctionCall{{Setup: []string{catalogueAllButUnseen}, SQL: `select public.dispatch_viewer_hidden_named_repositories()`}},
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
	"document_version_words_may_wait": {
		Calls: ownerCalls(`select public.document_version_words_may_wait()`),
	},
	"embedding_windows_dequeue": {
		Rows:  []string{catalogueQueuedWindow},
		Calls: ownerCalls(`select public.embedding_windows_dequeue('document_block', '` + catalogueArtifactID + `', '{}')`),
	},
	"embedding_windows_enqueue": {
		Rows: []string{
			catalogueProject, catalogueSession, catalogueIssues, catalogueArtifact, catalogueAsk, catalogueComments, catalogueMessages, catalogueQueuedWindow,
			`insert into public.embeddings (kind, id, text_snapshot, content_hash)
				values ('document_block', '` + catalogueArtifactID + `#b1', 'catalogueword', 'catalogue hash') on conflict do nothing`,
		},
		Calls: ownerCalls(
			`select public.embedding_windows_enqueue('document_block', '`+catalogueArtifactID+`', '[{"suffix":"b1","text":"catalogueword","covers":["b1"]}]')`,
			`select public.embedding_windows_enqueue('comment_block', 'comment/`+catalogueCommentID+`', '[{"suffix":"b1","text":"catalogueword","covers":["b1"]}]')`,
			`select public.embedding_windows_enqueue('message_block', 'message/`+catalogueMessageID+`', '[{"suffix":"b1","text":"catalogueword","covers":["b1"]}]')`,
			`select public.embedding_windows_enqueue('ask_part', 'ask/`+catalogueAskID+`', '[{"suffix":"b1","text":"catalogueword","covers":["b1"]}]')`,
		),
	},
	"issue_resolved_recompute": {
		Rows:   []string{catalogueIssues, catalogueIssueComponents},
		Calls:  ownerCalls(`select public.issue_resolved_recompute(array['CAT-1'], true)`),
		Unread: map[string]string{"priority_members": "only a comment of the function names it"},
	},
	"priority_members_recompute": {
		Rows:  []string{catalogueIssues, cataloguePriority},
		Calls: ownerCalls(`select public.priority_members_recompute(array['CAT-1'], null, true)`),
	},
	"pull_request_item_admission": {
		Rows:  cataloguePullRequests,
		Calls: pullRequestCalls(`select * from public.pull_request_item_admission('%s', %d)`),
	},
	"pull_request_repository_names": {
		Rows:  []string{catalogueRepositoryNames},
		Calls: ownerCalls(`select * from public.pull_request_repository_names(array['acme/catalogue', 'acme/unseen'])`),
	},
	"pull_request_items_admission": {
		Rows:  cataloguePullRequests,
		Calls: pullRequestCalls(`select * from public.pull_request_items_admission(array['%s'], array[%d])`),
	},
	"session_addressed_visible": {
		Rows: []string{
			catalogueProject, catalogueUnseenProject, catalogueSession, catalogueReachedProject,
			`insert into public.agent_sessions (id, target_project_keys) values ('cat-token', '{CAT}') on conflict do nothing`,
			`insert into public.session_projects (session_id, project_key) values ('cat-token', 'CAT')`,
			`insert into public.session_projects_filled default values on conflict do nothing`,
			catalogueUnseenAccess, catalogueTiedSession,
		},
		Calls: ownerCalls(
			`select public.session_addressed_visible('cat-token', '{"private":true,"sees":["CAT"],"person":"a"}')`,
			`select public.session_addressed_visible('cat-session', '{"private":true,"sees":["CAT"],"person":"a"}')`,
			`select public.session_addressed_visible('cat-tied', '{"private":true,"sees":["CAT"],"person":"a"}')`,
		),
		Unread: map[string]string{"events": "session_clause_visible reads it for an open reader alone, and this function passes no agent to one"},
	},
	"session_clause_visible": {
		Rows: []string{
			catalogueProject, catalogueUnseenProject, catalogueSession, catalogueReachedProject, catalogueTiedSession,
			`insert into public.agent_sessions (id, person) values ('cat-older', 'a')`,
			`insert into public.session_projects (session_id, project_key) values ('cat-older', 'CAT'), ('cat-older', 'CATUNSEEN')`,
			catalogueListedSessions, catalogueListedWrites,
		},
		Calls: ownerCalls(
			`select public.session_clause_visible('cat-wrote', '{"open":true,"private":true,"sees":["CAT"],"person":"a"}', true)`,
			`select public.session_clause_visible('cat-older', '{"open":true,"private":true,"sees":["CAT"],"person":"a"}', true)`,
			`select public.session_clause_visible('cat-session', '{"open":true,"private":true,"sees":["CAT"],"person":"a"}', true)`,
			`select public.session_clause_visible('cat-tied', '{"open":true,"private":true,"sees":["CAT"],"person":"a"}', true)`,
			`select public.session_clause_visible('cat-older', '{"private":true,"sees":["CAT"],"person":"a"}', true)`,
		),
	},
	"session_content_visible": {
		Rows: []string{
			catalogueProject, catalogueUnseenProject, catalogueSession,
			`insert into public.session_projects (session_id, project_key) values ('cat-older', 'CAT')`,
			`insert into public.session_projects_filled default values on conflict do nothing`,
			`insert into public.session_owners (session_id, login) values ('cat-older', 'a'), ('cat-shared', 'a'), ('cat-shared', 'b'), ('cat-listed', 'a')`,
			`insert into public.agent_sessions (id, person, target_project_keys) values
				('cat-older', 'a', '{CAT}'), ('cat-shared', 'a', '{CAT}'), ('cat-listed', 'a', '{CATUNSEEN}') on conflict do nothing`,
			`insert into public.session_reached_projects (session_id, project_key) values ('cat-older', 'CAT')`,
			catalogueUnseenAccess, catalogueListedSessions, catalogueListedWrites,
		},
		Calls: ownerCalls(
			`select public.session_content_visible('cat-wrote', '{"open":true,"private":true,"sees":["CAT"],"person":"a"}')`,
			`select public.session_content_visible('cat-older', '{"open":true,"private":true,"sees":["CAT"],"person":"a"}')`,
			`select public.session_content_visible('cat-session', '{"open":true,"private":true,"sees":["CAT"],"person":"a"}')`,
			`select public.session_content_visible('cat-older', '{"private":true,"sees":["CAT"],"person":"a"}')`,
			`select public.session_content_visible('cat-shared', '{"private":true,"sees":["CAT"],"person":"a"}')`,
			`select public.session_content_visible('cat-listed', '{"private":true,"sees":["CAT"],"person":"a"}')`,
		),
	},
	"session_title_readable": {
		Rows: []string{
			`insert into public.projects (key, name, default_assignee) values ('CAT', 'catalogue', 'a') on conflict do nothing`,
			`insert into public.session_titles (session_id, title, titled_at, project_key) values ('cat-session', 'catalogue title', timestamptz '2026-01-01 00:00:00+00', 'CAT') on conflict do nothing`,
		},
		Calls: ownerCalls(`select * from public.session_title_readable('cat-session')`),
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
//
// The two functions by which every policy asks what the viewer sees are judged by their own calls, and a function that
// asks them by its other reads. A table named only in a string literal counts as reached where the function builds SQL.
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
	tx, err := beginCheck(ctx, conn)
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
		required := slices.DeleteFunc(unionSorted(tables, proof.Tables), func(table string) bool { return proof.Unread[table] != "" })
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
	if !slices.Contains(viewerFunctions, name) {
		if _, err := fnTx.Exec(ctx, viewerProjectsAsInstalled); err != nil {
			return nil, fmt.Errorf("give %s the viewer's projects as installed: %w", name, err)
		}
	}
	if _, err := fnTx.Exec(ctx, "set local role "+store.RequestRole); err != nil {
		return nil, fmt.Errorf("become %s for %s: %w", store.RequestRole, name, err)
	}
	if err := setViewer(ctx, fnTx, store.Viewer{Open: true, Sees: projects}); err != nil {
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
			if why := proof.Unread[table]; why != "" {
				faults = append(faults, OwnerFunctionFault{Function: name, Table: table, Refused: fmt.Errorf("%s reads the table, which the catalogue calls unread: %s", call.SQL, why)})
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

func (c OwnerFunctionCall) setUp(ctx context.Context, tx pgx.Tx) error {
	if len(c.Setup) == 0 {
		return nil
	}
	for _, sql := range slices.Concat([]string{"set local role none"}, c.Setup, []string{"set local role " + store.RequestRole}) {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return fmt.Errorf("set up the call with %s: %w", excerpt(sql), err)
		}
	}
	return nil
}

func runOwnerCall(ctx context.Context, tx pgx.Tx, call OwnerFunctionCall) (map[string]tableReads, error) {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = savepoint.Rollback(ctx) }()
	if err := call.setUp(ctx, savepoint); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &ownerCallError{err: err}
	}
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

// callAnswer is what one execution of a statement read, and why Postgres refused it.
type callAnswer struct {
	reads   map[string]tableReads
	refused error
	noWord  bool
}

func askCall(ctx context.Context, tx pgx.Tx, statement requestStatement, before map[string]scanCount) (callAnswer, map[string]scanCount, error) {
	answer := callAnswer{refused: executeAgain(ctx, tx, statement)}
	if ctx.Err() != nil {
		return callAnswer{}, nil, ctx.Err()
	}
	after, err := scanCounts(ctx, tx)
	if err != nil {
		return callAnswer{}, nil, err
	}
	answer.reads = readsBetween(before, after)
	if answer.noWord, err = asksForNoWord(ctx, tx, statement.args); err != nil {
		return callAnswer{}, nil, err
	}
	return answer, after, nil
}

func judgeCalls(statement requestStatement, answer statementAnswer, catalog checkCatalog, found faultList, oneRow oneRowReads, proofs map[string]OwnerFunctionProof, deferred deferredList) {
	reads, refused := answer.call.reads, answer.call.refused
	for _, function := range answer.called {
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
			whole, unproved, kind := judgeReads(reads[table], rows.held, answer.request.byTable[len(bitmapScans)-1][table])
			switch {
			case whole && listed && wholeReaderBeside(answer.called, function, table, catalog):
				deferred.add(statement, name, table, "a function beside it reads the whole table on purpose, so the counters do not show what this one reads")
			case whole && listed && answer.call.noWord:
				deferred.add(statement, name, table, "a text query of the statement names no word that a row must hold, so an index gives it every row")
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
}

// asksForNoWord says that one of args is a text query that a row can meet without any of its words, such as !'red'. The
// check keeps the arguments that a test sends first, so without this rule the order of the tests decides its verdict.
func asksForNoWord(ctx context.Context, tx pgx.Tx, args []any) (bool, error) {
	texts := []string{}
	for _, arg := range args {
		if text, ok := arg.(string); ok {
			texts = append(texts, text)
		}
	}
	var found bool
	if err := tx.QueryRow(ctx, `select exists (select from unnest($1::text[]) sent (query)
		where case when pg_input_is_valid(query, 'tsquery') then numnode(query::tsquery) > 0 and querytree(query::tsquery) = 'T' end)`, texts).Scan(&found); err != nil {
		return false, fmt.Errorf("read which text queries name no word: %w", err)
	}
	return found, nil
}

// wholeReaderBeside says that functions holds another function than function that indexExceptions lets read table whole.
func wholeReaderBeside(functions []string, function, table string, catalog checkCatalog) bool {
	return slices.ContainsFunc(functions, func(beside string) bool {
		return beside != function && slices.ContainsFunc(indexExceptions, func(exception indexException) bool {
			return exception.table == table && exception.function == catalog.bodies[beside].Name
		})
	})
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
