package mergebotstore

import (
	"context"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type queueChange struct {
	number             int
	head, issue, state string
	refusals           []mergebot.CheckRefusal
}

func groupQueueChanges(previous, next mergebot.Group) []queueChange {
	var changes []queueChange
	for _, member := range next.Members {
		if slices.ContainsFunc(previous.Members, func(old mergebot.Member) bool {
			return old.Number == member.Number && old.Head == member.Head && old.Rank.IssueKey == member.Rank.IssueKey
		}) {
			continue
		}
		changes = append(changes, queueChange{number: member.Number, head: member.Head, issue: member.Rank.IssueKey, state: mergebot.QueueQueued})
	}
	for _, left := range next.LeftOut {
		refusals := left.QueueRefusals()
		state := mergebot.QueueLeft
		if len(refusals) != 0 {
			state = mergebot.QueueFailed
		}
		if slices.ContainsFunc(previous.LeftOut, func(old mergebot.LeftOut) bool {
			return old.Number == left.Number && old.Head == left.Head && old.Rank.IssueKey == left.Rank.IssueKey &&
				old.Reason == left.Reason && slices.Equal(old.QueueRefusals(), refusals)
		}) {
			continue
		}
		changes = append(changes, queueChange{number: left.Number, head: left.Head, issue: left.Rank.IssueKey, state: state, refusals: refusals})
	}
	return changes
}

func stagingQueueChanges(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID, state string) ([]queueChange, error) {
	var members []memberRow
	if err := tx.QueryRow(ctx, `select members from merge_bot_stagings where repo=$1 and id=$2`, repo, id).Scan(&members); err != nil {
		return nil, err
	}
	if state == mergebot.QueueLeft {
		rows, err := tx.Query(ctx, `select (l->>'number')::integer,l->>'head'
			from merge_bot_merges m, jsonb_array_elements(m.layers) l where m.repo=$1 and m.staging=$2 and m.confirmed_at is not null`, repo, id)
		if err != nil {
			return nil, err
		}
		type landedHead struct {
			Number int
			Head   string
		}
		landed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[landedHead])
		if err != nil {
			return nil, err
		}
		members = slices.DeleteFunc(members, func(m memberRow) bool {
			return slices.Contains(landed, landedHead{m.Number, m.Head})
		})
	}
	changes := make([]queueChange, 0, len(members))
	for _, m := range members {
		changes = append(changes, queueChange{number: m.Number, head: m.Head, issue: m.Rank.IssueKey, state: state})
	}
	return changes, nil
}

type queueRecipient struct {
	issue, project string
	task           *string
}

type issueQueueChange struct {
	queueChange
	queueRecipient
}

func queueRecipients(ctx context.Context, tx pgx.Tx, repo string, change queueChange) ([]queueRecipient, error) {
	rows, err := tx.Query(ctx, `with carrier(key) as (
		select coalesce(nullif($4,''), (select issue_key from pull_request_heads where lower(repo)=lower($1)
		  and number=$2 and head_sha=$3 and read_via is null limit 1))
	)
	select i.key,i.project_key,b.task_id from carrier c join issues own on own.key=c.key
	join issues i on i.project_key=own.project_key
	left join work_pr_bindings b on b.repo=lower($1) and b.number=$2 and b.issue_key=i.key and b.carrier_issue=c.key
	where i.key=c.key or (b.task_id is not null and exists (
		select from work_delivery_sets d, jsonb_array_elements(d.pull_requests) pr
		where d.issue_key=i.key and d.invalidated_at_revision is null and lower(pr->>'repo')=lower($1)
		  and pr->'number'=to_jsonb($2::bigint)))
	order by i.key`, repo, change.number, change.head, change.issue)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (queueRecipient, error) {
		var r queueRecipient
		err := row.Scan(&r.issue, &r.project, &r.task)
		return r, err
	})
}

func (s *Store) appendQueueChanges(ctx context.Context, tx pgx.Tx, repo string, changes []queueChange, projectOwners []string) ([]model.Event, error) {
	var issueChanges []issueQueueChange
	owners := make([]store.Owner, 0, len(projectOwners)+len(changes))
	projects := make([]string, 0, len(changes))
	for _, project := range projectOwners {
		owners = append(owners, store.ProjectOwner(project))
	}
	for _, change := range changes {
		if change.number <= 0 || change.head == "" {
			continue
		}
		recipients, err := queueRecipients(ctx, tx, repo, change)
		if err != nil {
			return nil, err
		}
		for _, recipient := range recipients {
			owners = append(owners, store.IssueOwner(recipient.issue))
			projects = append(projects, recipient.project)
			issueChanges = append(issueChanges, issueQueueChange{change, recipient})
		}
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return nil, err
	}
	if err := events.LockEngineProjects(ctx, tx, projects); err != nil {
		return nil, err
	}
	var written []model.Event
	for _, change := range issueChanges {
		var arch engineevent.MergeQueueEntryChangedArchitect
		if err := tx.QueryRow(ctx, `select run_epoch,mode,mode_epoch from issues where key=$1`, change.queueRecipient.issue).
			Scan(&arch.RunEpoch, &arch.Mode, &arch.ModeEpoch); err != nil {
			return nil, err
		}
		arch.Payload.EntryID, arch.Payload.State = mergebot.QueueEntryID(repo, change.number, change.head), change.state
		arch.Payload.Repo, arch.Payload.Number = strings.ToLower(repo), int64(change.number)
		if commitid.Valid(change.head) {
			arch.Payload.CandidateCommit = &change.head
		}
		arch.Payload.Refusals = []engineevent.MergeQueueRefusal{}
		if change.queueChange.issue == change.queueRecipient.issue {
			for _, refusal := range change.refusals {
				r := engineevent.MergeQueueRefusal{IssueKey: change.queueRecipient.issue, TaskID: change.task, CheckID: refusal.CheckID, Reason: refusal.Reason}
				if refusal.TaskID != "" {
					r.TaskID = &refusal.TaskID
				}
				if refusal.RequestID != "" {
					r.RequestID = &refusal.RequestID
				}
				arch.Payload.Refusals = append(arch.Payload.Refusals, r)
			}
		}
		engine := engineevent.MergeQueueEntryChangedEngine{RunEpoch: arch.RunEpoch, Mode: arch.Mode, ModeEpoch: arch.ModeEpoch}
		engine.Payload.EntryID, engine.Payload.State = arch.Payload.EntryID, arch.Payload.State
		event, err := s.broker.Append(ctx, tx, events.EngineWorkEvent(model.Event{
			IssueKey: &change.queueRecipient.issue, Type: engineevent.EngineEventMergeQueueEntryChanged,
			Actor: model.Actor{Kind: "system", ID: "merge-bot"},
		}, arch, engine))
		if err != nil {
			return nil, err
		}
		var requests []string
		var direct []string
		if change.queueChange.issue == change.queueRecipient.issue {
			for _, refusal := range change.refusals {
				if refusal.SessionID != "" {
					direct = append(direct, refusal.SessionID)
				}
			}
		}
		for _, refusal := range arch.Payload.Refusals {
			if refusal.RequestID != nil && !slices.ContainsFunc(change.refusals, func(r mergebot.CheckRefusal) bool {
				return r.RequestID == *refusal.RequestID && r.SessionID != ""
			}) {
				requests = append(requests, *refusal.RequestID)
			}
		}
		if _, err := tx.Exec(ctx, `insert into engine_session_recipients(event_id,session_id)
			select $1, target.session_id from issues i cross join lateral (
				select i.claimed_by->>'id' as session_id where i.claimed_by->>'kind'='session'
				union
				select h.session from issue_role_session_holders h where i.mode='a1' and h.issue_key=i.key
					and h.role='merger' and h.works_step and h.daemon_proven
				union select unnest($5::text[])
				union
				select r.session_id from work_session_requests r where r.issue_key=i.key and r.run_epoch=i.run_epoch
					and r.mode_epoch=i.mode_epoch and ((r.role='merger' and r.state='wanted' and r.task_id=$3)
					or (r.role in ('tester','reviewer','attester') and r.request_id::text=any($4::text[])))
			) target where i.key=$2 and btrim(target.session_id)<>''`, event.ID, change.queueRecipient.issue, change.task, requests, direct); err != nil {
			return nil, err
		}
		written = append(written, event)
	}
	return written, nil
}

func (s *Store) publishQueueChanges(written []model.Event) {
	for _, event := range written {
		s.broker.Publish(event)
	}
}
