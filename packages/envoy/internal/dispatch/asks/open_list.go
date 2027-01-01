package asks

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// OpenScope is whose open asks a request lists: those of a session, or those of a project.
type OpenScope struct{ Session, Project string }

// OpenList are the open asks of a scope, by priority and then by age.
type OpenList struct {
	AsOf time.Time
	// OpenedSince says whether an ask of the scope, open or not, was opened since the time asked
	// for.
	OpenedSince bool
	// Asks is a JSON list of the asks, each as GET /api/v1/asks/open answers it.
	Asks json.RawMessage
}

func inOpenScope(viewer, session, project string) string {
	return access.OwnedRowClause(`coalesce(i.project_key, ar.project_key)`, `ar.session_id`, viewer) + `
				and ((` + session + ` <> '' and a.author->>'kind' = 'session' and a.author->>'id' = ` + session + `
					and ` + access.NamedAuthorClause(session, viewer) + `)
				or (` + project + ` <> '' and coalesce(i.project_key, ar.project_key) = ` + project + `))`
}

// ListOpen reads the open asks of the scope that the reader with the credential may open
// (access.CredentialArgument).
func (r *Reads) ListOpen(ctx context.Context, credential []byte, scope OpenScope, since *time.Time) (OpenList, error) {
	clock, args := `statement_timestamp()`, []any{scope.Session, since, scope.Project, credential}
	inScope := inOpenScope(`(select arg from ask_visibility)`, `$1`, `$3`)
	ofScope := `
			left join issues i on i.key = a.issue_key
			left join artifacts ar on ar.id = a.artifact_id
			where ` + inScope
	source, anySince := `asks a`, `exists (select 1 from mine where $2::timestamptz is not null and created_at >= $2)`
	if cut, atCut := asof.CutFrom(ctx); atCut {
		clock, args = `$5::timestamptz`, append(args, cut.Time())
		built := func(candidates string) string {
			return `(` + candidates + `) candidate
			cross join lateral (select one.* from asks one where one.id = candidate.id offset 0) a`
		}
		source = built(asof.OpenAskCandidates(clock, inScope))
		anySince = `exists (select 1 from ` + built(asof.AskCandidatesSince(clock, `$2::timestamptz`, inScope)) + ofScope + `)`
	}
	var list OpenList
	var reader []byte
	if err := r.db.QueryRow(ctx, `
		with recursive ask_visibility as materialized (select `+access.ResolveArgumentSQL(`$4`)+` as arg), mine as (
			select a.id, a.issue_key, a.artifact_id, a.question, a.kind, a.urgency, a.state, a.created_at,
				a.approval, a.asked_of, a.handed_back_reply_id, a.node_kind, a.turn
			from `+source+ofScope+`
		), subjects as (
			-- The priority walk climbs from the issues of the asks listed below, once for them all.
			select distinct a.issue_key as key from mine a
			where `+rows.OpenOf(`a`)+` and a.issue_key is not null
		), `+refs.IssuePriorityTerms+`, active as (
			select
				a.id::text,
				`+rows.ItemRoute+` as ref,
				a.question,
				a.kind,
				a.urgency,
				a.created_at,
				greatest(0, floor(extract(epoch from (`+clock+` - a.created_at))))::bigint as age_seconds,
				i.priority,
				`+refs.IssuePriorityResolved+` as resolved_priority,
				case when `+access.ProjectClause(access.KeyProjectSQL(refs.IssuePrioritySource), `(select arg from ask_visibility)`)+`
					then `+refs.IssuePrioritySource+` end as priority_from,
				-- The issue's assignee need not be whom the ask waits on, which waiting_on_person is.
				case
					when i.key is not null then jsonb_build_object('issue', jsonb_build_object('key', i.key, 'title', i.title, 'assignee', i.assignee))
					else jsonb_build_object('document', jsonb_build_object('project', ar.project_key, 'slug', ar.slug, 'name', ar.name))
				end as owner,
				exists (
					select 1 from comments c
					where c.ask_id = a.id and c.author->>'kind' = 'user'
				) as human_replied,
				case when lr.created_at is null then null else jsonb_build_object(
					'author', lr.author,
					'created_at', lr.created_at
				) end as last_reply,
				`+rows.WhoseTurn+` as waiting_on,
				`+rows.AskedOfPersonExpression+` as waiting_on_person
			from mine a`+rows.AskedOfPersonJoins+`
			`+refs.IssuePriorityJoin+`
			left join lateral (`+rows.NewestReply+`) lr on true
			where `+rows.OpenOf(`a`)+` and (`+rows.IssueIsOpen+`)
		)
		select
			`+clock+`,
			`+anySince+`,
			coalesce((select jsonb_agg(to_jsonb(active) order by resolved_priority asc nulls last, created_at asc, id) from active), '[]'::jsonb),
			(select arg from ask_visibility)
	`, args...).Scan(&list.AsOf, &list.OpenedSince, &list.Asks, &reader); err != nil {
		return OpenList{}, fmt.Errorf("list the open asks: %w", err)
	}
	viewer, err := access.ArgumentViewer(reader)
	if err != nil {
		return OpenList{}, err
	}
	access.KeepReader(ctx, viewer)
	return list, nil
}
