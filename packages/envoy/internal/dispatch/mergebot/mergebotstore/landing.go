package mergebotstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/cireports"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

var _ mergebot.LandStore = (*Store)(nil)

// IntendMerge journals the merge of unit, bottom first, every layer a member at its head of a
// staging that passed, is in flight and whose landing has not failed, with main, the commit main
// stood at when the bot read it, and answers its row: the unit's open row where one is open.
func (s *Store) IntendMerge(ctx context.Context, repo string, staging uuid.UUID, unit []mergebot.Member, main string) (int64, error) {
	if repo == "" || staging == uuid.Nil || len(unit) == 0 || main == "" {
		return 0, errors.New("invalid merge intent")
	}
	layers := make([]mergebot.MergeLayer, len(unit))
	for i, m := range unit {
		if m.Number <= 0 || m.Head == "" {
			return 0, errors.New("invalid merge intent")
		}
		layers[i] = mergebot.MergeLayer{Number: m.Number, Head: m.Head}
	}
	encoded, err := json.Marshal(layers)
	if err != nil {
		return 0, err
	}
	var id int64
	err = s.pool.QueryRow(ctx, `with authority as (
		select s.repo,s.id from merge_bot_stagings s
		where s.repo=$1 and s.id=$2 and s.ended_at is null and s.verdict in ('passed','lands')
		and s.discarded_at is null and s.landing_failure=''
		and not exists (select 1 from jsonb_array_elements($3::jsonb) l where not exists (
			select 1 from jsonb_array_elements(s.members) m where (m->>'number')::integer=(l->>'number')::integer and m->>'head'=l->>'head'))
		for update)
		insert into merge_bot_merges(repo,staging,action,main_before,layers)
		select $1,$2,'merge',$4,$3::jsonb from authority
		on conflict (repo,staging,((layers->0->>'number')::integer)) where action in ('merge','success_posted') and confirmed_at is null
		do update set main_before=excluded.main_before
		returning id`, repo, staging, string(encoded), main).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errors.New("merge does not name members of a passed staging whose landing is in flight")
	}
	return id, err
}

// PostedSuccess records that merge-bot success went out on every head of row id, once the posts
// returned: a row whose merge is confirmed or whose failure went out takes none.
func (s *Store) PostedSuccess(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, `update merge_bot_merges set action='success_posted',posted_at=clock_timestamp()
		where id=$1 and action in ('merge','success_posted') and confirmed_at is null`, id)
	return oneRow(tag, err, fmt.Sprintf("merge %d is absent, confirmed, or failed", id))
}

// RecordStackMerge records the asynchronous merge request of row id's stack.
func (s *Store) RecordStackMerge(ctx context.Context, id int64, request string) error {
	if request == "" {
		return errors.New("a stack merge needs its request")
	}
	tag, err := s.pool.Exec(ctx, `update merge_bot_merges set stack_request=$2
		where id=$1 and confirmed_at is null and jsonb_array_length(layers)>0 and (stack_request='' or stack_request=$2)`, id, request)
	return oneRow(tag, err, fmt.Sprintf("merge %d is absent, confirmed, or in another stack merge", id))
}

// ConfirmMerge confirms row id's merge with layers, the row's layers bottom first, each with its
// squash commit and when it landed, once: a row already confirmed keeps its commits and times.
// found says the bot found the unit merged rather than read its own call's answer.
func (s *Store) ConfirmMerge(ctx context.Context, id int64, layers []mergebot.MergeLayer, found bool) error {
	commits := commitsOf(layers)
	if len(commits) == 0 || slices.Contains(commits, "") {
		return errors.New("a confirmed merge needs each layer's commit")
	}
	action := mergebot.MergeSuccessPosted
	if found {
		action = mergebot.MergeFoundDone
	}
	return s.updateMerge(ctx, id, layers, func(tx pgx.Tx, a mergebot.MergeAction, encoded string) error {
		if !a.ConfirmedAt.IsZero() {
			if slices.Equal(commitsOf(a.Layers), commits) {
				return nil
			}
			return fmt.Errorf("merge %d is confirmed with other commits", id)
		}
		_, err := tx.Exec(ctx, `update merge_bot_merges set confirmed_at=clock_timestamp(),action=$2,layers=$3::jsonb where id=$1`, id, action, encoded)
		return err
	})
}

// RefuseMerge records the refusal of row id's merge, of kind, one of mergebot.RefusalKinds, and
// with reason, its words, and, on the row's first refusal, when it recorded it. A row already
// refused takes the same refusal again and keeps its time; a row whose same refusal a release
// before the kind recorded takes its kind, and keeps the null time that release left. A confirmed
// row, and a row refused otherwise, take none.
func (s *Store) RefuseMerge(ctx context.Context, id int64, kind, reason string) error {
	if !slices.Contains(mergebot.RefusalKinds, kind) {
		return fmt.Errorf("a merge refusal of kind %q is none of %v", kind, mergebot.RefusalKinds)
	}
	if reason == "" {
		return errors.New("a merge refusal needs a reason")
	}
	tag, err := s.pool.Exec(ctx, `update merge_bot_merges set refused_kind=$2,refused_reason=$3,refused_at=case when refused_reason='' then clock_timestamp() else refused_at end
		where id=$1 and confirmed_at is null and (refused_reason='' or (refused_reason=$3 and refused_kind in ('',$2)))`, id, kind, reason)
	return oneRow(tag, err, fmt.Sprintf("merge %d cannot record this refusal", id))
}

// PostedFailure records that merge-bot failure went out on each head of row id that did not
// merge, with layers, the row's layers bottom first, each with its squash commit and when it
// landed where it merged, and when it first recorded so.
func (s *Store) PostedFailure(ctx context.Context, id int64, layers []mergebot.MergeLayer) error {
	return s.updateMerge(ctx, id, layers, func(tx pgx.Tx, a mergebot.MergeAction, encoded string) error {
		if !a.ConfirmedAt.IsZero() {
			return fmt.Errorf("merge %d is confirmed", id)
		}
		_, err := tx.Exec(ctx, `update merge_bot_merges set action='failure_posted',failure_posted_at=coalesce(failure_posted_at,clock_timestamp()),layers=$2::jsonb where id=$1`, id, encoded)
		return err
	})
}

// updateMerge runs update on unit row id, locked, with its layers taking each one's squash commit
// and landing time from layers, the row's layers in order, as JSON.
func (s *Store) updateMerge(ctx context.Context, id int64, layers []mergebot.MergeLayer, update func(pgx.Tx, mergebot.MergeAction, string) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := scanMerges(tx.Query(ctx, `select `+mergeColumns+` from merge_bot_merges where id=$1 and staging is not null for update`, id))
	if err != nil {
		return err
	}
	if len(rows) != 1 {
		return fmt.Errorf("merge %d is absent", id)
	}
	a := rows[0]
	if len(a.Layers) != len(layers) {
		return fmt.Errorf("merge %d has %d layers, not %d", id, len(a.Layers), len(layers))
	}
	written := slices.Clone(a.Layers)
	for i, layer := range layers {
		written[i].Commit, written[i].LandedAt = layer.Commit, layer.LandedAt.UTC()
	}
	encoded, err := json.Marshal(written)
	if err != nil {
		return err
	}
	if err := update(tx, a, string(encoded)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func commitsOf(layers []mergebot.MergeLayer) []string {
	out := make([]string, len(layers))
	for i, l := range layers {
		out[i] = l.Commit
	}
	return out
}

// Drained is whether the latest row of repo's journal is drained: drain read no standing success
// of the bot's, and the bot posted no success since.
func (s *Store) Drained(ctx context.Context, repo string) (bool, error) {
	var drained bool
	err := s.pool.QueryRow(ctx, `select coalesce((select action='drained' from merge_bot_merges where repo=$1 order by id desc limit 1),false)`, repo).Scan(&drained)
	return drained, err
}

// JournalDrained writes repo's drained row, unless the journal's latest row is one.
func (s *Store) JournalDrained(ctx context.Context, repo string) error {
	if repo == "" {
		return errors.New("a drained row needs its repository")
	}
	_, err := s.pool.Exec(ctx, `insert into merge_bot_merges(repo,action) select $1,'drained'
		where coalesce((select action<>'drained' from merge_bot_merges where repo=$1 order by id desc limit 1),true)`, repo)
	return err
}

// oneRow is err, or absent where the update changed no row.
func oneRow(tag pgconn.CommandTag, err error, absent string) error {
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New(absent)
	}
	return nil
}

const mergeColumns = `id,staging,action,main_before,intended_at,posted_at,confirmed_at,refused_at,failure_posted_at,refused_kind,refused_reason,stack_request,layers`

func scanMerges(rows pgx.Rows, err error) ([]mergebot.MergeAction, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.MergeAction, error) {
		var a mergebot.MergeAction
		var staging *uuid.UUID
		var posted, confirmed, refused, failed *time.Time
		err := row.Scan(&a.ID, &staging, &a.Action, &a.Main, &a.IntendedAt, &posted, &confirmed, &refused, &failed, &a.RefusedKind, &a.Refused, &a.Request, &a.Layers)
		if staging != nil {
			a.Staging = *staging
		}
		if posted != nil {
			a.PostedAt = *posted
		}
		if confirmed != nil {
			a.ConfirmedAt = *confirmed
		}
		if refused != nil {
			a.RefusedAt = *refused
		}
		if failed != nil {
			a.FailurePostedAt = *failed
		}
		return a, err
	})
}

func (s *Store) Merges(ctx context.Context, repo string, staging uuid.UUID) ([]mergebot.MergeAction, error) {
	return scanMerges(s.pool.Query(ctx, `select `+mergeColumns+` from merge_bot_merges where repo=$1 and staging=$2 order by id`, repo, staging))
}

func (s *Store) UnsettledMerges(ctx context.Context, repo string) ([]mergebot.MergeAction, error) {
	return scanMerges(s.pool.Query(ctx, `select `+mergeColumns+` from merge_bot_merges
		where repo=$1 and staging is not null and action in ('merge','success_posted') and confirmed_at is null order by id`, repo))
}

// JournalHeads reads the unit rows of repo's journal written after its latest drained row: the
// drain that wrote that row read every head of the rows before it clear, and the bot posts each
// later success on a row of its own.
func (s *Store) JournalHeads(ctx context.Context, repo string) ([]mergebot.MergeLayer, error) {
	rows, err := s.pool.Query(ctx, `select (l->>'number')::integer,l->>'head',max(l->>'commit')
		from merge_bot_merges a cross join lateral jsonb_array_elements(a.layers) l
		where a.repo=$1 and a.id > coalesce((select max(id) from merge_bot_merges where repo=$1 and action='drained'),0)
		group by 1,2 order by 1,2`, repo)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.MergeLayer, error) {
		var l mergebot.MergeLayer
		err := row.Scan(&l.Number, &l.Head, &l.Commit)
		return l, err
	})
}

// DayMergeJournal is every row of repo's journal written, posted or confirmed on the UTC day of
// day, or a layer of which landed on it, and every unit row open at that day's start: written
// before it, and neither confirmed nor its failure posted before it. A row belongs to each day it is
// open, so it is also on each day the bot refused it or posted its failure, and the merge GitHub
// makes of a unit the bot has not settled yet, such as a stack merge it runs after the bot stopped
// its landing, is on a day whose answer holds the unit's row. A layer's landing day names a row the
// bot found merged and wrote after the merge. Oldest write first.
//
// The open-row clause is mergebot.MergeAction.settled read at the day's start: a row with a staging
// is open there unless its merge was confirmed, or its failure posted, before it. It reads the
// failure from action, not from a null failure_posted_at, because a release before that column
// posted failures and left it null: such a row is settled, and open on no later day.
func (s *Store) DayMergeJournal(ctx context.Context, repo string, day time.Time) ([]mergebot.MergeAction, error) {
	start, end := dayBounds(day)
	return scanMerges(s.pool.Query(ctx, `select `+mergeColumns+` from merge_bot_merges where repo=$1 and (
		(intended_at >= $2 and intended_at < $3) or (posted_at >= $2 and posted_at < $3) or (confirmed_at >= $2 and confirmed_at < $3)
		or exists (select 1 from jsonb_array_elements(layers) l where (l->>'landed_at')::timestamptz >= $2 and (l->>'landed_at')::timestamptz < $3)
		or (staging is not null and intended_at < $2 and (confirmed_at is null or confirmed_at >= $2)
			and (action <> 'failure_posted' or failure_posted_at >= $2)))
		order by intended_at,id`, repo, start, end))
}

func (s *Store) LandingFailure(ctx context.Context, repo string, staging uuid.UUID) (string, error) {
	var failure string
	err := s.pool.QueryRow(ctx, `select landing_failure from merge_bot_stagings where repo=$1 and id=$2`, repo, staging).Scan(&failure)
	return failure, err
}

// FailLanding records why a landing in flight stops, once, and revokes its staging. The
// departures that caused the stop commit with it, or none of these changes commit.
func (s *Store) FailLanding(ctx context.Context, repo string, staging uuid.UUID, reason string, departures []mergebot.StagingLeft) error {
	if reason == "" {
		return errors.New("landing failure needs a reason")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var previous string
	err = tx.QueryRow(ctx, `select landing_failure from merge_bot_stagings where repo=$1 and id=$2 and ended_at is null for update`, repo, staging).Scan(&previous)
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("landing is no longer in flight")
	}
	if err != nil {
		return err
	}
	cooldownCount := 0
	if previous != "" {
		reason = previous
	} else if slices.ContainsFunc(departures, func(left mergebot.StagingLeft) bool {
		return left.Reason == mergebot.LeftSelectionMissing
	}) {
		cooldownCount, err = nextStagingCooldownCount(ctx, tx, repo, staging)
		if err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `update merge_bot_stagings set landing_failure=$3,cooldown_count=greatest(cooldown_count,$4) where repo=$1 and id=$2`, repo, staging, reason, cooldownCount); err != nil {
		return err
	}
	if err := revokeStagingTx(ctx, tx, repo, staging, reason); err != nil {
		return err
	}
	if previous == "" {
		for _, left := range departures {
			if left.Repo != repo || left.Staging != staging {
				return errors.New("landing departure must name the failed staging")
			}
			if err := insertLandingDeparture(ctx, tx, left); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}

// RecordLandingDeparture records the departure of the member whose own change ends a landing still
// in flight, once: the staging passed, so it holds no departure of that member already.
func (s *Store) RecordLandingDeparture(ctx context.Context, left mergebot.StagingLeft) error {
	return insertLandingDeparture(ctx, s.pool, left)
}

type departureWriter interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func insertLandingDeparture(ctx context.Context, q departureWriter, left mergebot.StagingLeft) error {
	_, err := q.Exec(ctx, `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test,log,recorded_at)
		select $1,$2,$3,$4,$5,$6,$7,$8,$9,clock_timestamp() where exists (select 1 from merge_bot_stagings where repo=$1 and id=$2 and ended_at is null)
		on conflict do nothing`, left.Repo, left.Staging, left.Number, left.Head, left.IssueKey, left.Reason, left.Run, left.Test, left.Log)
	return err
}

func (s *Store) GroupTargetFailures(ctx context.Context, repo, commit string, runID int64, proofs []mergebot.GroupTargetProof) ([]mergebot.GroupTargetFailure, bool, error) {
	if len(proofs) == 0 {
		return nil, true, nil
	}
	run := cireports.GroupRun{Repository: repo, Commit: commit, ID: runID, Attempt: 1}
	var revision cireports.GroupRevision
	var failures []mergebot.GroupTargetFailure
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		revision, err = cireports.ReadGroupRevision(ctx, tx, run)
		if err != nil {
			return err
		}
		for _, proof := range proofs {
			failure, err := groupTargetFailure(ctx, tx, run, proof)
			if err != nil {
				return err
			}
			if failure.SelectionMissing || len(failure.Blocks) != 0 {
				failures = append(failures, failure)
			}
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	// A consistent old snapshot cannot authorize a write after a report
	// changes during the read. Compare outside the transaction, at READ COMMITTED.
	current, err := cireports.ReadGroupRevision(ctx, s.pool, run)
	if err != nil || current != revision {
		return nil, false, err
	}
	return failures, true, nil
}

func groupTargetFailure(ctx context.Context, q cireports.Querier, run cireports.GroupRun, proof mergebot.GroupTargetProof) (mergebot.GroupTargetFailure, error) {
	member, commit := proof.Member, run.Commit
	failure := mergebot.GroupTargetFailure{Member: member}
	key := citarget.GroupMember{Number: member.Number, Head: member.Head}
	reached, found, err := cireports.GroupReachedTargets(ctx, q, run, key)
	if err != nil || !found {
		failure.SelectionMissing = !found
		return failure, err
	}
	for _, check := range proof.Checks {
		label := citarget.NormalizeLabel(check.Target)
		if !slices.Contains(reached, label) {
			continue
		}
		evidence, _, err := cireports.GroupEvidenceAt(ctx, q, run, key, label)
		if err != nil {
			return failure, err
		}
		if citarget.DeriveAt(evidence, commit, citarget.Selector{Target: label, Test: check.Test, Config: check.Config}).State != citarget.StatePass {
			failure.Blocks = append(failure.Blocks, check.Block)
		}
	}
	return failure, nil
}

// FinishLanding ends a landing in flight as landed once its journal holds a confirmed unit for
// every member, each layer at its tested head.
func (s *Store) FinishLanding(ctx context.Context, repo string, staging uuid.UUID) (bool, error) {
	tag, err := s.pool.Exec(ctx, `update merge_bot_stagings s set ended_at=clock_timestamp()
		where s.repo=$1 and s.id=$2 and s.ended_at is null and s.discarded_at is null and s.landing_failure=''
		and s.verdict in ('passed','lands') and not exists (select 1 from jsonb_array_elements(s.members) m
			where not exists (select 1 from merge_bot_merges a cross join lateral jsonb_array_elements(a.layers) l
				where a.repo=s.repo and a.staging=s.id and a.confirmed_at is not null
				and (l->>'number')::integer=(m->>'number')::integer and l->>'head'=m->>'head'))`, repo, staging)
	return tag.RowsAffected() == 1, err
}
