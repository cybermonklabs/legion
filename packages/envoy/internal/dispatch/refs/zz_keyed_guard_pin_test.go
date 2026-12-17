package refs

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Scratch-only: each statement the keyed-guard change now writes at its call is held, byte for
// byte and with its arguments in order, to the statement main built for the same inputs. The old
// builders below are main's code, copied, returning the statement instead of sending it: the
// prefix reads as today's main (8a40708ecac4) writes them, with F0's project predicate, and the
// rest as b8d5819464c5 did, whose files main has not changed since.

var errPinStop = errors.New("pin: stop")

type pinRecorder struct {
	sql  []string
	args [][]any
}

func (r *pinRecorder) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.sql, r.args = append(r.sql, sql), append(r.args, args)
	return nil, errPinStop
}

func (r *pinRecorder) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	r.sql, r.args = append(r.sql, sql), append(r.args, args)
	return pinRow{}
}

type pinRow struct{}

func (pinRow) Scan(...any) error { return errPinStop }

func pinDiff(r *pinRecorder, wantSQL string, wantArgs []any) string {
	if len(r.sql) != 1 {
		return fmt.Sprintf("sent %d statements, want 1", len(r.sql))
	}
	if r.sql[0] != wantSQL {
		return fmt.Sprintf("sends\n%q\nwant main's\n%q", r.sql[0], wantSQL)
	}
	if !reflect.DeepEqual(r.args[0], wantArgs) {
		return fmt.Sprintf("binds %#v, want main's %#v", r.args[0], wantArgs)
	}
	return ""
}

func pinCompare(t *testing.T, name string, r *pinRecorder, wantSQL string, wantArgs []any) {
	t.Helper()
	if diff := pinDiff(r, wantSQL, wantArgs); diff != "" {
		t.Errorf("%s: %s", name, diff)
	}
}

// TestPinStatementsRefsControl: the comparison the pins use fails on a statement one byte off
// main's, on one more argument and on no statement, and passes on main's own.
func TestPinStatementsRefsControl(t *testing.T) {
	t.Parallel()
	who := &model.Actor{Kind: "user", ID: "pin@example.com"}
	r := &pinRecorder{}
	_, _ = commentScope(context.Background(), r, who, pinID)
	sql, args := oldCommentScope(who, pinID)
	if diff := pinDiff(r, sql, args); diff != "" {
		t.Errorf("the control's own statement differs: %s", diff)
	}
	if pinDiff(r, sql+" ", args) == "" {
		t.Error("the comparison passes a statement one byte off main's")
	}
	if pinDiff(r, sql, append(append([]any{}, args...), "extra")) == "" {
		t.Error("the comparison passes one more argument than main's")
	}
	if pinDiff(&pinRecorder{}, sql, args) == "" {
		t.Error("the comparison passes a call that sent no statement")
	}
}

const pinID = "1f0c6a52-6a59-4c3e-9b7e-2d3c4b5a6f70"

func pinWho() []*model.Actor {
	return []*model.Actor{nil, {Kind: "user", ID: "pin@example.com"}}
}

func oldScopeOf(who *model.Actor, kind, id string) (string, []any) {
	var args queryArgs
	key := args.param(id)
	var query string
	switch kind {
	case "ask":
		query = `
			select (` + askScope + `)::text,
			       k.issue_key,
			       k.artifact_id::text,
			       ` + ownerRevisionSQL(`k.issue_key`, `k.artifact_id`) + `
			from asks k ` + askScopeJoin + `
			left join artifacts s on s.id = ` + askScope + `
			where k.id = ` + key + args.andVisible(who, "ask", `k.id::text`) + args.andVisible(who, "artifact", `s.ref_key`)
	case "message":
		query = `
			select s.id::text,
			       m.issue_key,
			       null::text,
			       ` + ownerRevisionSQL(`m.issue_key`, `null::uuid`) + `
			from messages m ` + messageScopeJoin + `
			where m.id = ` + key + args.andVisible(who, "message", `m.id::text`) + args.andVisible(who, "artifact", `s.ref_key`)
	}
	return query, args.values
}

func oldCommentScope(who *model.Actor, id string) (string, []any) {
	var args queryArgs
	key := args.param(id)
	ownVisible := args.visible(who, "artifact", `own.ref_key`)
	specVisible := args.visible(who, "artifact", `cs.ref_key`)
	commentVisible := args.andVisible(who, "comment", `c.id::text`)
	query := `
		with recursive walk (
			depth, id, own_doc, own_visible, reply_to, spec_doc, spec_visible,
			issue_key, artifact_id, ask_present, ask_issue_key, ask_artifact_id, path
		) as (
			select 1, c.id, ` + commentOwnScope + `, ` + ownVisible + `, c.reply_to, cs.id, ` + specVisible + `,
			       c.issue_key, c.artifact_id, k.id is not null, k.issue_key, k.artifact_id, array[c.id]
			from comments c ` + commentOwnScopeJoin + ` ` + commentSpecJoin + `
			left join artifacts own on own.id = ` + commentOwnScope + `
			where c.id = ` + key + commentVisible + `
			union all
			select w.depth + 1, c.id, ` + commentOwnScope + `, ` + ownVisible + `, c.reply_to, cs.id, ` + specVisible + `,
			       c.issue_key, c.artifact_id, k.id is not null, k.issue_key, k.artifact_id, w.path || c.id
			from walk w
			join comments c on c.id = w.reply_to ` + commentOwnScopeJoin + ` ` + commentSpecJoin + `
			left join artifacts own on own.id = ` + commentOwnScope + `
			where w.own_doc is null
			  and w.reply_to is not null
			  and not (w.reply_to = any(w.path))` + commentVisible + `
		),
		start_row as (
			select issue_key, artifact_id from walk where depth = 1
		),
		ending as (
			select own_doc, own_visible, reply_to, spec_doc, spec_visible
			from walk
			order by depth desc
			limit 1
		),
		resolved as (
			select case
			         when e.own_doc is not null then case when e.own_visible then e.own_doc end
			         when e.reply_to is not null then null::uuid
			         when e.spec_doc is not null then case when e.spec_visible then e.spec_doc end
			       end as doc_id
			from ending e
		)
		select r.doc_id::text,
		       s.issue_key,
		       s.artifact_id::text,
		       ` + ownerRevisionSQL(`s.issue_key`, `s.artifact_id`) + `,
		       exists (
		           select 1 from walk w
		           where w.issue_key is distinct from s.issue_key
		              or w.artifact_id is distinct from s.artifact_id
		              or (w.ask_present and (w.ask_issue_key is distinct from s.issue_key or w.ask_artifact_id is distinct from s.artifact_id))
		       )
		from start_row s
		cross join resolved r`
	return query, args.values
}

func oldDocumentQuestions(who *model.Actor, doc string, queued bool, cache *QuestionBlocksCache) (string, []any) {
	var args queryArgs
	key := args.param(doc)
	var (
		cachedNumbers []int32
		cachedStamps  []int64
		latestSelect  string
		latestJoin    string
	)
	if queued {
		latestSelect = `null::integer, 0::bigint, false, null::text`
	} else {
		cachedNumbers, cachedStamps, _ = cache.snapshot(doc)
		numParam := args.param(cachedNumbers)
		stampParam := args.param(cachedStamps)
		skipped := `not dv.visible`
		if who != nil {
			skipped += ` or (a_deletion.deleted_at is not null and a_deletion.deleted_by is not null)`
		}
		latestSelect = `v.number, coalesce(vs.stamp, 0)::bigint, coalesce(vs.own, false),
			case when v.number is null or ` + skipped + ` then null::text
			     when not coalesce(vs.own, false) and exists (
			         select 1 from unnest(` + numParam + `::int[], ` + stampParam + `::bigint[]) as cached(number, stamp)
			         where cached.number = v.number and cached.stamp = coalesce(vs.stamp, 0)
			     ) then null::text
			     else v.markdown end`
		latestJoin = `
		left join lateral (
			select av.number, av.markdown
			from artifact_versions av
			where av.artifact_id = d.id and av.markdown is not null
			order by av.number desc
			limit 1
		) v on true
		left join lateral (
			select coalesce(sum(vr.weight), 0)::bigint as stamp,
			       coalesce(bool_or(vr.xid = pg_current_xact_id_if_assigned()), false) as own
			from question_version_revisions vr
			where v.number is not null and vr.artifact_id = d.id and vr.number = v.number
		) vs on true`
	}
	docVisible := args.visible(who, "artifact", `a.ref_key`)
	askVisible := args.andVisible(who, "ask", `k.id::text`)
	query := `
		select dv.visible, a.id is not null, a.project_key, coalesce(a.slug, ''),
		       a.issue_key, coalesce(a.name, ''), a_deletion.deleted_at, a_deletion.deleted_by,
		       ` + documentRevisionSQL(`d.id`) + `,
		       ` + ownerRevisionSQL(`a.issue_key`, `case when a.issue_key is null then a.id end`) + `,
		       ` + projectRevisionSQL(`a.project_key`) + `,
		       ` + latestSelect + `,
		       coalesce(b.block_ids, '{}'), coalesce(b.ids, '{}'), coalesce(b.issue_keys, '{}'),
		       coalesce(cp.block_ids, '{}'), coalesce(cp.ask_ids, '{}')
		from (values (` + key + `::uuid)) d (id)
		left join artifacts a on a.id = d.id
		left join artifact_deletions a_deletion on a_deletion.artifact_id = a.id
		cross join lateral (select ` + docVisible + ` as visible) dv` + latestJoin + `
		cross join lateral (
			select array_agg(k.block_id order by k.block_id) as block_ids,
			       array_agg(k.id::text order by k.block_id) as ids,
			       array_agg(k.issue_key order by k.block_id) as issue_keys
			from asks k
			where k.block_artifact_id = d.id and k.block_id is not null` + askVisible + `
		) b
		cross join lateral (
			select array_agg(db.block_id order by db.block_id, c.to_id) as block_ids,
			       array_agg(c.to_id order by db.block_id, c.to_id) as ask_ids
			from document_blocks db
			` + copiedFromTupleJoin("db") + `
			where db.artifact_id = d.id and db.node_address is not null and c.asserted
		) cp`
	return query, args.values
}

func oldCopiedQuestions(who *model.Actor, sources []string) (string, []any) {
	var args queryArgs
	query := `
		select k.id::text,
		       k.issue_key,
		       a.id::text,
		       a.project_key,
		       coalesce(a.slug, ''),
		       ` + documentRevisionSQL(`a.id`) + `,
		       ` + args.visible(who, "ask", `k.id::text`) + `,
		       ` + args.visible(who, "artifact", `a.ref_key`) + `
		from asks k
		left join artifacts a on a.id = ` + copySourceDocument + `
		where k.id = any(` + args.param(sources) + `::uuid[])`
	return query, args.values
}

func oldItemPrefix(who *model.Actor, kind string, scope Scope, reads model.Viewer, lower, upper string) (string, []any) {
	table, column := "asks", "question"
	if kind == "comment" {
		table, column = "comments", "body"
	}
	var args queryArgs
	query := `select item.id::text, item.issue_key, coalesce(issue.project_key, doc.project_key, ''), coalesce(doc.slug, ''), item.` + column + `,
		       ` + ItemKind(kind).postMarkColumns("item") + `
		from ` + table + ` item
		left join issues issue on issue.key = item.issue_key
		left join artifacts doc on doc.id = item.artifact_id
		where item.id >= ` + args.param(lower) + `::uuid and item.id <= ` + args.param(upper) + `::uuid`
	switch {
	case scope.IssueKey != "":
		query += ` and item.issue_key = ` + args.param(scope.IssueKey)
	case scope.Document != "":
		query += ` and item.artifact_id = (select id from artifacts where ref_key = ` + args.param(scope.Document) + `)`
	}
	query += args.andVisible(who, kind, `item.id::text`) + args.andReads(reads, itemProject) +
		` order by item.id limit ` + prefixLimit
	return query, args.values
}

func oldArtifactPrefix(who *model.Actor, scope Scope, reads model.Viewer, lower, upper string) (string, []any) {
	var args queryArgs
	query := `select ` + documentColumns("a") + `, a.name
		from artifacts a
		where a.id >= ` + args.param(lower) + `::uuid and a.id <= ` + args.param(upper) + `::uuid`
	if scope.IssueKey != "" {
		query += ` and a.issue_key = ` + args.param(scope.IssueKey)
	}
	query += args.andVisible(who, "artifact", `a.ref_key`) + args.andReads(reads, `a.project_key`) + ` order by a.id limit ` + prefixLimit
	return query, args.values
}

func oldBlockPrefix(who *model.Actor, scope Scope, reads model.Viewer, prefix string) (string, []any) {
	var args queryArgs
	document, written := args.param(scope.Document), args.param(strings.ToLower(prefix))
	query := `select d.block_id, d.excerpt, ` + documentColumns("a") + `
		from document_blocks d
		join artifacts a on a.id = d.artifact_id
		where a.ref_key = ` + document + ` and starts_with(lower(d.block_id), ` + written + `)` +
		args.andVisible(who, "block", `d.node_id`) + args.andReads(reads, `a.project_key`) + `
		order by d.block_id limit ` + prefixLimit
	if scope.Version > 0 {
		version := args.param(scope.Version)
		query = `select t.block_id, t.text, ` + documentColumns("a") + `
			from artifacts a
			cross join lateral (
				select distinct on (b.block_id) b.block_id, b.text
				from document_block_texts b
				where b.artifact_id = a.id and b.version <= ` + version + ` and starts_with(lower(b.block_id), ` + written + `)
				order by b.block_id, b.version desc
			) t
			where a.ref_key = ` + document + ` and t.text is not null
			  and exists (select 1 from document_indexed_versions i where i.artifact_id = a.id and i.version = ` + version + `)` +
			args.andVisible(who, "block", `a.ref_key || '#' || t.block_id`) + args.andReads(reads, `a.project_key`) + `
			order by t.block_id limit ` + prefixLimit
	}
	return query, args.values
}

// TestPinStatementsRefsScopes: scopeOf (an ask, a message) and commentScope, each for no person
// and for a person.
func TestPinStatementsRefsScopes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, who := range pinWho() {
		for _, kind := range []string{"ask", "message"} {
			r := &pinRecorder{}
			_, _ = scopeOf(ctx, r, who, kind, pinID)
			sql, args := oldScopeOf(who, kind, pinID)
			pinCompare(t, "scopeOf "+kind+" who="+pinName(who), r, sql, args)
		}
		r := &pinRecorder{}
		_, _ = commentScope(ctx, r, who, pinID)
		sql, args := oldCommentScope(who, pinID)
		pinCompare(t, "commentScope who="+pinName(who), r, sql, args)
	}
}

// TestPinStatementsRefsQuestions: documentQuestions stored and queued, and copiedQuestions, each
// for no person and for a person.
func TestPinStatementsRefsQuestions(t *testing.T) {
	t.Parallel()
	for _, who := range pinWho() {
		for _, queued := range []bool{false, true} {
			ctx := context.Background()
			if queued {
				ctx = WithPending(ctx, queuedDocument{id: pinID, markdown: ":::ask{#q1}\nWhich?\n:::\n"})
			}
			r := &pinRecorder{}
			_, _ = documentQuestions(ctx, r, who, pinID, NewQuestionBlocksCache())
			sql, args := oldDocumentQuestions(who, pinID, queued, NewQuestionBlocksCache())
			pinCompare(t, "documentQuestions queued="+map[bool]string{false: "no", true: "yes"}[queued]+" who="+pinName(who), r, sql, args)
		}
		sources := []string{pinID, "2f0c6a52-6a59-4c3e-9b7e-2d3c4b5a6f71"}
		meta := QuestionMapMeta{document: pinID}
		for _, ask := range sources {
			meta.pendingCopies = append(meta.pendingCopies, pendingCopy{ask: ask})
		}
		r := &pinRecorder{}
		_, _ = copiedQuestions(context.Background(), r, who, meta)
		sql, args := oldCopiedQuestions(who, sources)
		pinCompare(t, "copiedQuestions who="+pinName(who), r, sql, args)
	}
}

// TestPinStatementsRefsPrefixes: each prefix read in each scope, for a person (readPrefixCandidates
// always passes one) and for no person, and for a caller who reads every project (no project
// predicate), one who reads none (the zero Viewer) and one who reads some.
func TestPinStatementsRefsPrefixes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const prefix = "1f0c6a"
	lower, upper, ok := uuidRange(prefix)
	if !ok {
		t.Fatal("uuidRange refused the pin's prefix")
	}
	readers := map[string]model.Viewer{
		"all":  {Open: true, All: true},
		"none": {},
		"some": {Person: "pin@example.com", Sees: []string{"PIN"}, AnyPrivate: true, Lists: []string{"PIN"}},
	}
	for _, who := range pinWho() {
		for name, reads := range readers {
			for _, kind := range []string{"ask", "comment"} {
				for _, scope := range []Scope{{}, {IssueKey: "PIN-1"}, {Document: "PIN/doc"}} {
					r := &pinRecorder{}
					_, _ = itemPrefixCandidates(ctx, r, who, kind, scope, prefix, reads, text.Origins{})
					sql, args := oldItemPrefix(who, kind, scope, reads, lower, upper)
					pinCompare(t, "itemPrefixCandidates "+kind+" "+pinScope(scope)+" who="+pinName(who)+" reads="+name, r, sql, args)
				}
			}
			for _, scope := range []Scope{{}, {IssueKey: "PIN-1"}} {
				r := &pinRecorder{}
				_, _ = artifactPrefixCandidates(ctx, r, who, scope, prefix, reads, text.Origins{})
				sql, args := oldArtifactPrefix(who, scope, reads, lower, upper)
				pinCompare(t, "artifactPrefixCandidates "+pinScope(scope)+" who="+pinName(who)+" reads="+name, r, sql, args)
			}
			for _, scope := range []Scope{{Document: "PIN/doc"}, {Document: "PIN/doc", Version: 3}} {
				r := &pinRecorder{}
				_, _ = blockPrefixCandidates(ctx, r, who, scope, "Ab1", reads, text.Origins{})
				sql, args := oldBlockPrefix(who, scope, reads, "Ab1")
				pinCompare(t, "blockPrefixCandidates "+pinScope(scope)+" who="+pinName(who)+" reads="+name, r, sql, args)
			}
		}
	}
}

func pinName(who *model.Actor) string {
	if who == nil {
		return "nil"
	}
	return who.ID
}

func pinScope(scope Scope) string {
	switch {
	case scope.IssueKey != "":
		return "issue"
	case scope.Version > 0:
		return "version"
	case scope.Document != "":
		return "document"
	}
	return "none"
}
