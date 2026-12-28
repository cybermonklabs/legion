package specquery

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type Answer struct {
	Revision     int64  `json:"revision"`
	Digest       string `json:"digest"`
	Requirements []Item `json:"requirements"`
	Checks       []Item `json:"checks"`
}

type Item struct {
	Node
	Parent       Source   `json:"parent"`
	Decisions    []Source `json:"decisions,omitempty"`
	Checks       []string `json:"checks,omitempty"`
	Targets      []Source `json:"targets,omitempty"`
	NewestResult *Result  `json:"newest_result,omitempty"`
}

type Source struct {
	Kind    string      `json:"kind"`
	ID      string      `json:"id"`
	Ref     string      `json:"ref"`
	Project string      `json:"project"`
	Author  model.Actor `json:"author"`
	Text    string      `json:"text"`
	Removed bool        `json:"removed,omitempty"`
}

type Result struct {
	ID              string                      `json:"id"`
	IssueKey        string                      `json:"issue_key"`
	Project         string                      `json:"project"`
	CheckIssueKey   string                      `json:"check_issue_key"`
	CheckBlockID    string                      `json:"check_block_id"`
	CheckVersion    int                         `json:"check_version"`
	CheckSHA256     string                      `json:"check_sha256"`
	Role            string                      `json:"role"`
	Surface         string                      `json:"surface"`
	Run             string                      `json:"run"`
	Observed        string                      `json:"observed"`
	CommitSHA       string                      `json:"commit_sha"`
	NegativeControl string                      `json:"negative_control"`
	Failed          int                         `json:"failed"`
	Skipped         int                         `json:"skipped"`
	Excluded        int                         `json:"excluded"`
	Verdict         string                      `json:"verdict"`
	Screenshots     []string                    `json:"screenshots"`
	Session         string                      `json:"session"`
	Actor           model.Actor                 `json:"actor"`
	CreatedAt       time.Time                   `json:"created_at"`
	EventSeq        *int64                      `json:"event_seq,omitempty"`
	CarriedFrom     *string                     `json:"carried_from,omitempty"`
	Retracted       *model.CheckResultRetracted `json:"retracted,omitempty"`
}

// A snapshot preserves who owned each dependency. The issue's viewer can
// lose access to an ancestor after the review, even when the issue is public.
func (a *Answer) Restrict(sees func(string) bool) (hiddenCheckTarget bool) {
	hidden := func(s Source) bool { return s.Project == "" || !sees(s.Project) }
	for _, items := range [][]Item{a.Requirements, a.Checks} {
		for i := range items {
			item := &items[i]
			if hidden(item.Parent) {
				item.Parent, item.ParentKind, item.ParentID = Source{}, "", ""
			}
			item.Decisions = slices.DeleteFunc(item.Decisions, hidden)
			targetCount := len(item.Targets)
			item.Targets = slices.DeleteFunc(item.Targets, hidden)
			if item.Kind == graphstore.KindCheck && len(item.Targets) != targetCount {
				hiddenCheckTarget = true
			}
			item.Serves = nil
			for _, target := range item.Targets {
				item.Serves = append(item.Serves, target.Ref)
			}
			if item.NewestResult != nil && !sees(item.NewestResult.Project) {
				item.NewestResult = nil
			}
		}
	}
	return hiddenCheckTarget
}

func render(ctx context.Context, tx pgx.Tx, issue string, query Query) (Answer, error) {
	answer := Answer{Requirements: make([]Item, len(query.Requirements)), Checks: make([]Item, len(query.Checks))}
	byID := make(map[string]*Item, len(query.Requirements))
	var ids []string
	for i, node := range query.Requirements {
		byID[node.ID] = &answer.Requirements[i]
		ids = append(ids, node.ID)
	}
	shapes, err := shapingDecisions(ctx, tx, ids)
	if err != nil {
		return Answer{}, err
	}
	results, err := newestResults(ctx, tx, issue)
	if err != nil {
		return Answer{}, err
	}
	wanted := make(map[graphstore.NodeKey]Source)
	for _, nodes := range [][]Node{query.Requirements, query.Checks} {
		for _, node := range nodes {
			wanted[graphstore.NodeKey{Kind: node.ParentKind, ID: node.ParentID}] = Source{}
			for _, to := range node.ServedKeys {
				wanted[to] = Source{}
			}
			for _, decision := range shapes[node.ID] {
				wanted[decision] = Source{}
			}
		}
	}
	if err := sources(ctx, tx, wanted); err != nil {
		return Answer{}, err
	}
	item := func(n Node) Item {
		it := Item{Node: n, Parent: wanted[graphstore.NodeKey{Kind: n.ParentKind, ID: n.ParentID}]}
		it.Serves = nil
		for _, target := range n.ServedKeys {
			source := wanted[target]
			it.Targets = append(it.Targets, source)
			it.Serves = append(it.Serves, source.Ref)
		}
		return it
	}
	for i, n := range query.Requirements {
		answer.Requirements[i] = item(n)
		for _, key := range shapes[n.ID] {
			answer.Requirements[i].Decisions = append(answer.Requirements[i].Decisions, wanted[key])
		}
	}
	for i, n := range query.Checks {
		answer.Checks[i] = item(n)
		answer.Checks[i].NewestResult = results[n.ID]
		for _, id := range n.Serves {
			if req := byID[id]; req != nil {
				req.Checks = append(req.Checks, n.Ref)
			}
		}
	}
	return answer, nil
}

func shapingDecisions(ctx context.Context, tx pgx.Tx, ids []string) (map[string][]graphstore.NodeKey, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select s.to_id,s.from_kind,s.from_id from (`+graphstore.CurrentTupleRead(
		`t.to_id,t.from_kind,t.from_id`, `t.to_id,t.from_kind,t.from_id,t.asserted`,
		`t.to_kind='requirement' and t.kind='shaped' and t.to_id=any($1)`)+`) s
		join graph_nodes n on n.kind=s.from_kind and n.id=s.from_id
		where s.asserted and n.state<>'gone' and n.visibility='project'
		  and (n.kind='ask' or (n.kind='block' and n.supertag='decision'))
		order by s.to_id,n.made_at,n.kind,n.id`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := make(map[string][]graphstore.NodeKey)
	for rows.Next() {
		var id string
		var key graphstore.NodeKey
		if err := rows.Scan(&id, &key.Kind, &key.ID); err != nil {
			return nil, err
		}
		byID[id] = append(byID[id], key)
	}
	return byID, rows.Err()
}

func sources(ctx context.Context, tx pgx.Tx, wanted map[graphstore.NodeKey]Source) error {
	if len(wanted) == 0 {
		return nil
	}
	var kinds, ids []string
	for key := range wanted {
		kinds, ids = append(kinds, key.Kind), append(ids, key.ID)
	}
	rows, err := tx.Query(ctx, `with requested as materialized (
		select kind,id,case when pg_input_is_valid(id,'uuid') then id::uuid end as uuid
		from unnest($1::text[],$2::text[]) q(kind,id)
	)
	select n.kind,n.id,coalesce(n.project_key,i.project_key,doc.project_key,''),
		coalesce(c.issue_key,m.issue_key,a.issue_key,''),coalesce(c.author,m.author,a.author,n.made_by),
		coalesce(c.body,m.body,a.question,words.text,attr.to_id,''),
		n.state='gone' or c.deleted_at is not null or m.deleted_at is not null or coalesce(a.state='retracted',false)
	from requested q join graph_nodes n on n.kind=q.kind and n.id=q.id
	left join comments c on n.kind='comment' and c.id=q.uuid
	left join messages m on n.kind='message' and m.id=q.uuid
	left join asks a on n.kind='ask' and a.id=q.uuid
	left join document_blocks b on n.kind='block' and b.node_id=n.id
	left join artifacts doc on doc.id=b.artifact_id
	left join issues i on i.key=coalesce(c.issue_key,m.issue_key,a.issue_key,doc.issue_key)
	left join lateral (select text from document_block_texts where artifact_id=b.artifact_id and block_id=b.block_id
		order by version desc limit 1) words on true
	left join lateral (select to_id,asserted from graph_tuples where from_kind=q.kind and from_id=q.id
		and kind='text' and to_kind='value' order by seq desc limit 1) attr on attr.asserted
	where n.visibility='project' and cardinality(coalesce(n.parties,'{}'))=0`, kinds, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var s Source
		var owner string
		if err := rows.Scan(&s.Kind, &s.ID, &s.Project, &owner, &s.Author, &s.Text, &s.Removed); err != nil {
			return err
		}
		s.Ref = graphstore.ConversationAddress(graphstore.NodeKey{Kind: s.Kind, ID: s.ID})
		if owner != "" {
			s.Ref = "dispatch://" + owner + "/" + s.Kind + "/" + s.ID
		}
		if s.Removed {
			s.Text = ""
		}
		wanted[graphstore.NodeKey{Kind: s.Kind, ID: s.ID}] = s
	}
	return rows.Err()
}

func newestResults(ctx context.Context, tx pgx.Tx, issue string) (map[string]*Result, error) {
	rows, err := tx.Query(ctx, `select distinct on (r.check_block_id) r.id::text,r.issue_key,i.project_key,
		r.check_issue_key,r.check_block_id,r.check_version,r.check_sha256,r.role,r.surface,r.run,r.observed,
		r.commit_sha,r.negative_control,r.failed,r.skipped,r.excluded,r.verdict,r.screenshots,r.session,r.actor,
		r.created_at,r.event_seq,r.carried_from,
		case when x.result_id is not null then jsonb_build_object('reason',x.reason,'actor',x.actor,'created_at',x.created_at) end
		from check_results r join issues i on i.key=r.issue_key
		left join check_result_retractions x on x.result_id=r.id
		where r.check_artifact_id is null and r.check_issue_key=$1
		order by r.check_block_id,r.created_at desc,r.id desc`, issue)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := make(map[string]*Result)
	for rows.Next() {
		r := &Result{}
		if err := rows.Scan(&r.ID, &r.IssueKey, &r.Project, &r.CheckIssueKey, &r.CheckBlockID, &r.CheckVersion,
			&r.CheckSHA256, &r.Role, &r.Surface, &r.Run, &r.Observed, &r.CommitSHA, &r.NegativeControl,
			&r.Failed, &r.Skipped, &r.Excluded, &r.Verdict, &r.Screenshots, &r.Session, &r.Actor, &r.CreatedAt,
			&r.EventSeq, &r.CarriedFrom, &r.Retracted); err != nil {
			return nil, err
		}
		byID[r.CheckBlockID] = r
	}
	return byID, rows.Err()
}
