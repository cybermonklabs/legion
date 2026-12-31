package mergebotstore

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const acceptedTargetReports = `with complete as (
	select staging, push, digest from merge_bot_target_report_chunks
	where repo=$1 and commit_sha=$2 and ($3::uuid is null or staging=$3) and ($4::integer is null or push=$4)
	group by staging, push, digest
	having count(*)=min(chunk_count) and min(chunk_count)=max(chunk_count)
)
select s.id, p.n, s.base_sha, case when c.chunk_index=0 then s.members end,
       c.digest, c.chunk_index, c.chunk_count, c.data, coalesce(p.named, '{}'::text[])
from complete b
join merge_bot_stagings s on s.repo=$1 and s.id=b.staging and s.sha=$2 and s.tester='build'
join merge_bot_staging_pushes p on p.repo=s.repo and p.staging=s.id and p.n=b.push and p.sent_at is not null
join lateral (
	select e.payload from merge_bot_build_journal e
	where e.repo=s.repo and e.staging=s.id and e.push=b.push and e.kind='result'
		and (not $5::boolean or ` + replayableBuildResultSQL + `)
	order by ` + replayableBuildResultSQL + ` desc, e.id limit 1
) accepted on accepted.payload->>'Result' in ('passed','failed') and accepted.payload->>'target_reports_digest'=b.digest
join merge_bot_target_report_chunks c on c.repo=s.repo and c.commit_sha=s.sha and c.staging=s.id and c.push=b.push and c.digest=b.digest
order by s.id, p.n, c.chunk_index`

// TargetReportBatches gives all complete accepted batches for a repository and staging commit. A
// named-test run's batch covers only its named targets, so it is not one of them.
func (s *Store) TargetReportBatches(ctx context.Context, repo, commit string) ([]mergebot.BuildTargetReportBatch, error) {
	return s.targetReportBatches(ctx, repo, commit, nil, nil, false)
}

func (s *Store) targetReportBatches(ctx context.Context, repo, commit string, staging *uuid.UUID, push *int, requireBound bool) ([]mergebot.BuildTargetReportBatch, error) {
	rows, err := s.pool.Query(ctx, acceptedTargetReports, repo, commit, staging, push, requireBound)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	batches := []mergebot.BuildTargetReportBatch{}
	var body, memberJSON []byte
	for rows.Next() {
		var id uuid.UUID
		var n, idx, count int
		var base, digest string
		var part, members []byte
		var named []string
		if err := rows.Scan(&id, &n, &base, &members, &digest, &idx, &count, &part, &named); err != nil {
			return nil, err
		}
		if idx == 0 {
			body, memberJSON = nil, members
		}
		body = append(body, part...)
		if idx != count-1 {
			continue
		}
		if fmt.Sprintf("%x", sha256.Sum256(body)) != digest {
			continue
		}
		var batch mergebot.BuildTargetReportBatch
		var expected []mergebot.BuildReportMember
		if json.Unmarshal(body, &batch) != nil || json.Unmarshal(memberJSON, &expected) != nil {
			continue
		}
		if batch.Run != mergebot.BuildTargetRun(mergebot.Staging{ID: id}, n) || batch.Commit != commit {
			continue
		}
		switch {
		case len(named) == 0 && !completeTargetBatch(batch, base, expected):
			continue
		case len(named) > 0 && (staging == nil || !namedTargetBatch(batch, base, expected, named)):
			continue
		}
		batches = append(batches, batch)
	}
	return batches, rows.Err()
}

func completeTargetBatch(batch mergebot.BuildTargetReportBatch, base string, expected []mergebot.BuildReportMember) bool {
	sel := batch.Selection
	if sel == nil || sel.Commit != batch.Commit || sel.Base != base || len(expected) == 0 || !slices.Equal(sel.Members, expected) ||
		len(sel.Reached) == 0 || sel.NotSelected == nil || len(sel.NotSelected) != 0 || len(sel.Reached) != len(sel.Universe) ||
		batch.Reports == nil || len(sel.Reached) != len(batch.Reports) {
		return false
	}
	inventory := make(map[string]bool, len(sel.Universe))
	for _, label := range sel.Universe {
		if _, exists := inventory[label]; label == "" || exists {
			return false
		}
		inventory[label] = false
	}
	for _, label := range sel.Reached {
		if reached, exists := inventory[label]; !exists || reached {
			return false
		}
		inventory[label] = true
	}
	for _, report := range batch.Reports {
		if !inventory[report.Target] || report.Cases == nil || !slices.Equal(report.Members, expected) {
			return false
		}
		delete(inventory, report.Target)
	}
	return len(inventory) == 0
}

func namedTargetBatch(batch mergebot.BuildTargetReportBatch, base string, expected []mergebot.BuildReportMember, named []string) bool {
	sel := batch.Selection
	if sel == nil || sel.Commit != batch.Commit || sel.Base != base || len(expected) == 0 || !slices.Equal(sel.Members, expected) ||
		sel.Reached == nil || sel.NotSelected == nil || batch.Reports == nil || len(sel.Reached) != len(batch.Reports) ||
		len(sel.Universe) != len(sel.Reached)+len(sel.NotSelected) {
		return false
	}
	const (
		unassigned = iota
		reached
		notSelected
		reported
	)
	state := make(map[string]int, len(sel.Universe))
	for _, label := range sel.Universe {
		if _, exists := state[label]; label == "" || exists {
			return false
		}
		state[label] = unassigned
	}
	for _, label := range sel.Reached {
		if at, exists := state[label]; !exists || at != unassigned || !slices.Contains(named, label) {
			return false
		}
		state[label] = reached
	}
	for _, label := range sel.NotSelected {
		if at, exists := state[label]; !exists || at != unassigned || slices.Contains(named, label) {
			return false
		}
		state[label] = notSelected
	}
	for _, report := range batch.Reports {
		if state[report.Target] != reached || report.Cases == nil || !slices.Equal(report.Members, expected) {
			return false
		}
		state[report.Target] = reported
	}
	return true
}

type groupTargetEvidence struct {
	members []mergebot.BuildReportMember
	reports map[string]mergebot.BuildTargetReport
}

// GroupTargetReports reads only the complete batch of this exact accepted staging push.
func (s *Store) GroupTargetReports(ctx context.Context, staging mergebot.Staging, push int) (mergebot.GroupTargetEvidence, error) {
	if staging.Tester != mergebot.TesterBuild || staging.ID == uuid.Nil || push <= 0 || staging.SHA == "" {
		return nil, nil
	}
	batches, err := s.targetReportBatches(ctx, staging.Repo, staging.SHA, &staging.ID, &push, true)
	if err != nil || len(batches) != 1 {
		return nil, err
	}
	batch := batches[0]
	members := make([]mergebot.BuildReportMember, 0, len(staging.Members))
	for _, member := range staging.Members {
		members = append(members, mergebot.BuildReportMember{Number: member.Number, Head: member.Head})
	}
	if batch.Selection.Base != staging.BaseSHA || !slices.Equal(batch.Selection.Members, members) {
		return nil, nil
	}
	evidence := groupTargetEvidence{members: members, reports: make(map[string]mergebot.BuildTargetReport, len(batch.Reports))}
	for _, report := range batch.Reports {
		evidence.reports[report.Target] = report
	}
	return evidence, nil
}

func (e groupTargetEvidence) Proves(number int, head string, check mergebot.GroupTargetCheck) (selected, passed bool) {
	member := mergebot.BuildReportMember{Number: number, Head: head}
	if !slices.Contains(e.members, member) {
		return true, false
	}
	r, selected := e.reports[check.Target]
	if !selected {
		return false, false
	}
	if !slices.Contains(r.Members, member) || r.MissingOutput || r.Failure != "" || r.Result != "PASSED" || r.External && r.Cached {
		return true, false
	}
	if check.Test == "" {
		return true, true
	}
	for _, c := range r.Cases {
		if c.Name != check.Test {
			continue
		}
		if c.Status == "FAILED" {
			return true, false
		}
		passed = passed || c.Status == "PASSED"
	}
	return true, passed
}
