package mergebotstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// NewMergeGroups discovers a bounded batch of head intents before returning unseen merge groups.
// Head intent uniqueness makes simultaneous discovery by two pods harmless.
func (s *Store) NewMergeGroups(ctx context.Context, repo string, limit int) ([]mergebot.MergeGroup, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `select s.id, s.sha, s.members from merge_bot_stagings s
		where s.repo=$1 and s.ended_mode='land' and `+stagingAuthoritySQL+` and s.tree_heads_recorded_at is null
		order by `+stagingPassedAtSQL+`,s.id limit $2 for update skip locked`, repo, limit)
	if err != nil {
		return nil, err
	}
	type headStaging struct {
		id      uuid.UUID
		sha     string
		members []memberRow
	}
	stagings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (headStaging, error) {
		var s headStaging
		err := row.Scan(&s.id, &s.sha, &s.members)
		return s, err
	})
	if err != nil {
		return nil, err
	}
	for _, s := range stagings {
		for _, m := range s.members {
			id, err := uuid.NewV7()
			if err != nil {
				return nil, err
			}
			if _, err := tx.Exec(ctx, `insert into merge_bot_tree_checks(repo,id,kind,head_sha,head_ref,base_sha,staging,state,verdict,number,conclusion)
				values($1,$2,'head',$3,'',$4,$5,'post_intended','head_tested',$6,'success') on conflict do nothing`, repo, id, m.Head, s.sha, s.id, m.Number); err != nil {
				return nil, err
			}
		}
		if _, err := tx.Exec(ctx, `update merge_bot_stagings set tree_heads_recorded_at=now() where repo=$1 and id=$2`, repo, s.id); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	rows, err = s.pool.Query(ctx, `select g.repo,g.head_sha,g.head_ref,g.base_sha,g.received_at from merge_window_merge_groups g
 where g.repo=$1 and g.head_ref<>'' and g.destroyed_at is null
 and not exists(select 1 from merge_bot_tree_checks c where c.repo=g.repo and c.kind='merge_group' and c.head_sha=g.head_sha)
 order by g.received_at,g.head_sha limit $2`, repo, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.MergeGroup, error) {
		var g mergebot.MergeGroup
		err := row.Scan(&g.Repo, &g.HeadSHA, &g.HeadRef, &g.BaseSHA, &g.ReceivedAt)
		return g, err
	})
}

func (s *Store) StartTreeCheck(ctx context.Context, c mergebot.TreeCheck) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if c.Staging != uuid.Nil {
		allowed, err := lockStagingAuthority(ctx, tx, c.Repo, c.Staging)
		if err != nil || !allowed {
			return false, err
		}
	}
	result, err := tx.Exec(ctx, `insert into merge_bot_tree_checks(repo,id,kind,head_sha,head_ref,base_sha,members,verdict,staging,state,check_run,ci_run,ci_sends,conclusion,claimant,number,check_runs,sending_at)
 values($1,$2,$3,$4,$5,$6,$7,nullif($8,''),$9,$10,nullif($11,0),nullif($12,0),$13,nullif($14,''),$15,$16,coalesce($17,'[]'::jsonb),case when $10='post_sending' then clock_timestamp() end) on conflict do nothing`,
		c.Repo, c.ID, c.Kind, c.HeadSHA, c.HeadRef, c.BaseSHA, queueEntryRowsOf(c.Members), c.Verdict, optionalUUID(c.Staging), c.State, c.CheckRun, c.CIRun, c.CISends, c.Conclusion, optionalUUID(c.Claimant), c.Number, c.CheckRuns)
	if err != nil || result.RowsAffected() != 1 {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

func lockStagingAuthority(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID) (bool, error) {
	var marker int
	err := tx.QueryRow(ctx, `select 1 from merge_bot_stagings s where s.repo=$1 and s.id=$2 and `+stagingAuthoritySQL+` for share`, repo, id).Scan(&marker)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
func optionalUUID(id uuid.UUID) any {
	if id == uuid.Nil {
		return nil
	}
	return id
}

// queueEntryRowsOf keeps a tree check's members under the queue reads' lowercase keys, so SQL
// that reads number or head finds them. Nil stays nil: an unbound check has no members.
func queueEntryRowsOf(entries []mergebot.QueueEntry) []queueEntryRow {
	if entries == nil {
		return nil
	}
	rows := make([]queueEntryRow, len(entries))
	for i, e := range entries {
		rows[i] = queueEntryRow{Number: e.Number, Head: e.Head, Position: e.Position}
	}
	return rows
}

func queueEntriesOf(rows []queueEntryRow) []mergebot.QueueEntry {
	if rows == nil {
		return nil
	}
	entries := make([]mergebot.QueueEntry, len(rows))
	for i, r := range rows {
		entries[i] = mergebot.QueueEntry{Number: r.Number, Head: r.Head, Position: r.Position}
	}
	return entries
}

const treeCheckColumns = `c.repo,c.id,c.kind,c.head_sha,c.head_ref,c.base_sha,c.members,coalesce(c.verdict,''),c.staging,c.state,
 coalesce(c.check_run,0),coalesce(c.ci_run,0),c.ci_sends,coalesce(c.conclusion,''),c.intended_at,c.sending_at,c.claimant,c.number,c.check_runs,c.revoked_at,coalesce(c.revoked_reason,'')`

func scanTreeCheck(row pgx.Row, now *time.Time) (mergebot.TreeCheck, error) {
	var c mergebot.TreeCheck
	var members []queueEntryRow
	var staging, claimant *uuid.UUID
	var sending, revoked *time.Time
	err := row.Scan(now, &c.SubjectActive, &c.Repo, &c.ID, &c.Kind, &c.HeadSHA, &c.HeadRef, &c.BaseSHA, &members, &c.Verdict, &staging, &c.State, &c.CheckRun, &c.CIRun, &c.CISends, &c.Conclusion, &c.IntendedAt, &sending, &claimant, &c.Number, &c.CheckRuns, &revoked, &c.RevokedReason)
	c.Members = queueEntriesOf(members)
	if staging != nil {
		c.Staging = *staging
	}
	if claimant != nil {
		c.Claimant = *claimant
	}
	if sending != nil {
		c.SendingAt = *sending
	}
	if revoked != nil {
		c.RevokedAt = *revoked
	}
	return c, err
}

// Both work queues use the same database-time subject lifetime.
// received_at uses the merge-group row's now() default.
const treeCheckSubjectActiveSQL = `case when c.kind='head' then exists(
 select 1 from merge_bot_stagings s where s.repo=c.repo and s.id=c.staging and ` + stagingAuthoritySQL + `
 ) else exists(
 select 1 from merge_window_merge_groups g where g.repo=c.repo and g.head_sha=c.head_sha and g.destroyed_at is null
 and coalesce(g.received_at,(select min(q.read_at) from merge_bot_queue_reads q where q.repo=c.repo
 and q.groups @> jsonb_build_array(jsonb_build_object('group_sha',c.head_sha))))>clock_timestamp()-$3::bigint*interval '1 microsecond'
 ) end`

func (s *Store) TreeCheck(ctx context.Context, repo string, id uuid.UUID) (mergebot.TreeCheck, bool, error) {
	var now time.Time
	c, err := scanTreeCheck(s.pool.QueryRow(ctx, `select clock_timestamp(),`+treeCheckSubjectActiveSQL+`,`+treeCheckColumns+` from merge_bot_tree_checks c where c.repo=$1 and c.id=$2`, repo, id, mergebot.OutcomeReach.Microseconds()), &now)
	if errors.Is(err, pgx.ErrNoRows) {
		return mergebot.TreeCheck{}, false, nil
	}
	return c, err == nil, err
}

// UnfinishedTreeChecks rotates a bounded batch and omits subjects already retired.
func (s *Store) UnfinishedTreeChecks(ctx context.Context, repo string, limit int) ([]mergebot.TreeCheck, time.Time, error) {
	rows, err := s.pool.Query(ctx, `with picked as (
 select repo,id from merge_bot_tree_checks where repo=$1 and reconcile_active and state<>'done'
 order by reconciled_at nulls first,id limit $2 for update skip locked
 ), touched as (
 update merge_bot_tree_checks c set reconciled_at=clock_timestamp() from picked p where c.repo=p.repo and c.id=p.id returning c.*
 )
 select clock_timestamp(),`+treeCheckSubjectActiveSQL+`,`+treeCheckColumns+` from touched c`, repo, limit, mergebot.OutcomeReach.Microseconds())
	if err != nil {
		return nil, time.Time{}, err
	}
	var now time.Time
	checks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.TreeCheck, error) { return scanTreeCheck(row, &now) })
	return checks, now, err
}

// TreeChecksWithRefsToDelete is a bounded batch of repo's done or retired tree checks whose CI
// branches are not yet deleted.
func (s *Store) TreeChecksWithRefsToDelete(ctx context.Context, repo string, limit int) ([]mergebot.TreeCheck, error) {
	rows, err := s.pool.Query(ctx, `select clock_timestamp(),`+treeCheckSubjectActiveSQL+`,`+treeCheckColumns+` from merge_bot_tree_checks c
 where c.repo=$1 and c.ci_sends>0 and c.refs_deleted_at is null and (c.state='done' or not c.reconcile_active) order by c.id limit $2`, repo, limit, mergebot.OutcomeReach.Microseconds())
	if err != nil {
		return nil, err
	}
	var now time.Time
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.TreeCheck, error) { return scanTreeCheck(row, &now) })
}

// RecordTreeRefsDeleted records that check id's CI branches are deleted, once.
func (s *Store) RecordTreeRefsDeleted(ctx context.Context, repo string, id uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `update merge_bot_tree_checks set refs_deleted_at=clock_timestamp() where repo=$1 and id=$2 and refs_deleted_at is null`, repo, id)
	return err
}

// AdvanceTreeCheck compares the source state; sending counts and timestamps belong to this write.
// Reopening a CI send also compares the observed send generation: the same state can recur.
func (s *Store) AdvanceTreeCheck(ctx context.Context, repo string, id uuid.UUID, from mergebot.TreeCheckState, to mergebot.TreeCheck) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if from == mergebot.TreeBinding && to.Staging != uuid.Nil {
		allowed, err := lockStagingAuthority(ctx, tx, repo, to.Staging)
		if err != nil || !allowed {
			return false, err
		}
	}
	result, err := tx.Exec(ctx, `update merge_bot_tree_checks set members=$4,verdict=nullif($5,''),staging=$6,state=$7,
 check_run=least(check_run,nullif($8,0)),ci_run=coalesce(ci_run,nullif($9,0)),conclusion=coalesce(conclusion,nullif($10,'')),
 ci_sends=case when $3='ci_intended' and $7='ci_sending' then ci_sends+1 else ci_sends end,
 sending_at=case when $7 in ('ci_sending','post_sending') and ($7<>$3 or $7='post_sending') then clock_timestamp() else sending_at end,
 claimant=case when $7='post_sending' then $11 else claimant end,
 check_runs=(select coalesce(jsonb_agg(id order by id),'[]'::jsonb) from
 (select distinct value::bigint id from jsonb_array_elements_text(check_runs||coalesce($12,'[]'::jsonb))) ids),
 done_at=case when $7='done' then now() else done_at end
 where repo=$1 and id=$2 and state=$3 and
 ($3<>'post_sending' or ($7<>'post_sending' and claimant=$11) or
 ($7='post_sending' and coalesce(sending_at,'-infinity'::timestamptz)<=clock_timestamp()-$13::bigint*interval '1 microsecond'))
 and ($7<>'ci_intended' or $3<>'ci_sending' or ci_sends=$14)
 and (revoked_at is null or $10='' or $10='failure')`,
		repo, id, from, queueEntryRowsOf(to.Members), to.Verdict, optionalUUID(to.Staging), to.State, to.CheckRun, to.CIRun, to.Conclusion, optionalUUID(to.Claimant), to.CheckRuns, mergebot.PostClaimGrace.Microseconds(), to.CISends)
	if err != nil || result.RowsAffected() != 1 {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) QueueReadHolding(ctx context.Context, repo, groupSHA string) (mergebot.QueueRead, bool, error) {
	rows, err := s.pool.Query(ctx, `select read_at,groups from merge_bot_queue_reads
 where repo=$1 and groups @> jsonb_build_array(jsonb_build_object('group_sha',$2::text)) order by read_at desc limit 1`, repo, groupSHA)
	reads, err := collectQueueReads(repo, rows, err)
	if err != nil || len(reads) == 0 {
		return mergebot.QueueRead{}, false, err
	}
	return reads[0], true, nil
}

// StagingPushes is the number of the last push of staging id of repo, 0 for none.
func (s *Store) StagingPushes(ctx context.Context, repo string, id uuid.UUID) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `select coalesce(max(n),0) from merge_bot_staging_pushes where repo=$1 and staging=$2`, repo, id).Scan(&n)
	return n, err
}

// PassedStagingFor returns the exact and applicable larger tested groups for one queue snapshot.
// A prior queue stay or an older larger group cannot override the current final group.
// An ended larger group applies only when its later members entered the queue after it passed.
// The landing staging stays in flight while the bot enters its members one at a time, so a queue
// read between two entries holds none of its later members; it applies without that evidence.
func (s *Store) PassedStagingFor(ctx context.Context, repo string, members []mergebot.Member, at time.Time) (exact, prefix mergebot.Staging, hasExact, hasPrefix bool, err error) {
	if len(members) == 0 {
		return
	}
	rows, err := s.pool.Query(ctx, `select read_at,groups from merge_bot_queue_reads where repo=$1 and read_at=$2`, repo, at)
	reads, err := collectQueueReads(repo, rows, err)
	if err != nil || len(reads) == 0 {
		return exact, prefix, false, false, err
	}
	snapshot := reads[0]
	var after *time.Time
	for _, member := range members {
		_, previousEnd, found, ambiguous, readErr := s.QueueEntryStart(ctx, repo, member.Number, member.Head, at)
		if readErr != nil {
			return exact, prefix, false, false, readErr
		}
		if !found || ambiguous {
			return exact, prefix, false, false, nil
		}
		if previousEnd != nil && (after == nil || previousEnd.After(*after)) {
			after = previousEnd
		}
	}
	pairs := make([][2]any, len(members))
	for i, m := range members {
		pairs[i] = [2]any{m.Number, m.Head}
	}
	key, err := json.Marshal(pairs)
	if err != nil {
		return exact, prefix, false, false, err
	}
	for _, whole := range []bool{true, false} {
		var suffixes []snapshotSuffixStay
		if !whole {
			suffixes, err = s.snapshotSuffixStays(ctx, repo, members, snapshot)
			if err != nil {
				return exact, prefix, hasExact, false, err
			}
		}
		var staging mergebot.Staging
		var ended *time.Time
		var entries []memberRow
		err = s.pool.QueryRow(ctx, `select s.repo,s.id,s.group_id,s.base_sha,s.members,s.sha,s.tree,s.commits,s.verdict,s.started_at,s.ended_at,passed.at
   from merge_bot_staging_prefixes p join merge_bot_stagings s on s.repo=p.repo and s.id=p.staging
   cross join lateral (select `+stagingPassedAtSQL+` as at) passed
   where p.repo=$1 and p.prefix_key=$2::jsonb::text and p.is_whole=$3 and `+stagingAuthoritySQL+`
   and ($4::timestamptz is null or passed.at>$4) and passed.at<=$5
   and ($3 or s.ended_at is null or (
     select count(queued.position)=jsonb_array_length(s.members)-$7::int
       and coalesce(bool_and(coalesce(queued.started_at>passed.at and queued.position>queued.previous_position,false)),false)
     from (
       select stay.position,stay.started_at,lag(stay.position,1,$7::int) over(order by member.ordinal) previous_position
       from jsonb_array_elements(s.members) with ordinality member(value,ordinal)
       left join jsonb_to_recordset(coalesce($6,'[]'::jsonb))
         as stay(number int,head text,position int,started_at timestamptz)
         on stay.number=(member.value->>'number')::int and stay.head=member.value->>'head'
       where member.ordinal>$7::int
     ) queued
   ))
   order by passed.at desc,s.id desc limit 1`, repo, key, whole, after, at, suffixes, len(members)).Scan(&staging.Repo, &staging.ID, &staging.Group, &staging.BaseSHA, &entries, &staging.SHA, &staging.Tree, &staging.Commits, &staging.Verdict, &staging.StartedAt, &ended, &staging.TestedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			err = nil
			continue
		}
		if err != nil {
			return exact, prefix, hasExact, hasPrefix, err
		}
		staging.Members = membersOf(entries)
		if ended != nil {
			staging.EndedAt = *ended
		}
		if whole {
			exact, hasExact = staging, true
		} else {
			prefix, hasPrefix = staging, true
		}
	}
	if hasPrefix && hasExact && (prefix.TestedAt.Before(exact.TestedAt) ||
		(prefix.TestedAt.Equal(exact.TestedAt) && bytes.Compare(prefix.ID[:], exact.ID[:]) < 0)) {
		hasPrefix = false
	}
	if !hasPrefix {
		prefix = mergebot.Staging{}
	}
	return
}

// snapshotSuffixStay is current-queue evidence, not a staging-history page.
type snapshotSuffixStay struct {
	Number    int       `json:"number"`
	Head      string    `json:"head"`
	Position  int       `json:"position"`
	StartedAt time.Time `json:"started_at"`
}

// Resolve every possible suffix stay once for this complete snapshot. The indexed
// candidate query applies this evidence before ordering and limiting the result.
func (s *Store) snapshotSuffixStays(ctx context.Context, repo string, members []mergebot.Member, snapshot mergebot.QueueRead) ([]snapshotSuffixStay, error) {
	var suffixes []snapshotSuffixStay
	position := 0
	for _, group := range snapshot.Groups {
		for _, entry := range group.Entries {
			if entry.Number <= 0 || entry.Head == "" {
				return nil, nil
			}
			if position < len(members) {
				if entry.Number != members[position].Number || entry.Head != members[position].Head {
					return nil, nil
				}
			} else {
				suffixes = append(suffixes, snapshotSuffixStay{Number: entry.Number, Head: entry.Head, Position: position + 1})
			}
			position++
		}
	}
	if position < len(members) {
		return nil, nil
	}
	known := suffixes[:0]
	for _, suffix := range suffixes {
		start, _, found, ambiguous, err := s.QueueEntryStart(ctx, repo, suffix.Number, suffix.Head, snapshot.ReadAt)
		if err != nil {
			return nil, err
		}
		if found && !ambiguous {
			suffix.StartedAt = start
			known = append(known, suffix)
		}
	}
	return known, nil
}

// TreeChecksToReconcile rotates an indexed batch, including done checks that can still matter.
func (s *Store) TreeChecksToReconcile(ctx context.Context, repo string, limit int) ([]mergebot.TreeCheck, time.Time, error) {
	rows, err := s.pool.Query(ctx, `with picked as (
 select repo,id from merge_bot_tree_checks where repo=$1 and reconcile_active
 and state not in ('binding','post_intended','post_sending') order by reconciled_at nulls first,id limit $2 for update skip locked
 ), touched as (
 update merge_bot_tree_checks c set reconciled_at=clock_timestamp() from picked p where c.repo=p.repo and c.id=p.id returning c.*
 )
 select clock_timestamp(),`+treeCheckSubjectActiveSQL+`,`+treeCheckColumns+` from touched c`, repo, limit, mergebot.OutcomeReach.Microseconds())
	if err != nil {
		return nil, time.Time{}, err
	}
	var now time.Time
	checks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.TreeCheck, error) { return scanTreeCheck(row, &now) })
	return checks, now, err
}

func (s *Store) RecordTreeReconciled(ctx context.Context, repo string, id uuid.UUID, checks []int64, active bool) error {
	var first int64
	if len(checks) > 0 {
		first = checks[0]
	}
	_, err := s.pool.Exec(ctx, `update merge_bot_tree_checks set
 check_runs=(select coalesce(jsonb_agg(id order by id),'[]'::jsonb) from
 (select distinct value::bigint id from jsonb_array_elements_text(check_runs||coalesce($3,'[]'::jsonb))) ids),
 check_run=least(check_run,nullif($4,0)),reconcile_active=reconcile_active and $5 where repo=$1 and id=$2`, repo, id, checks, first, active)
	return err
}

// RevokeTreeCheck marks a revoked check done and failed, which takes it off the unfinished-check
// queue; settled also takes it off reconciliation.
func (s *Store) RevokeTreeCheck(ctx context.Context, repo string, id uuid.UUID, settled bool) error {
	_, err := s.pool.Exec(ctx, `update merge_bot_tree_checks set conclusion='failure', state='done', reconcile_active=reconcile_active and not $3 where repo=$1 and id=$2`, repo, id, settled)
	return err
}
