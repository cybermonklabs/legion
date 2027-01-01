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

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ mergebot.LandStore = (*Store)(nil)

func (s *Store) BindLandingTargetChecks(ctx context.Context, staging mergebot.Staging, push int, checks map[int][]mergebot.GroupTargetCheck, first bool) (bool, []int, error) {
	const scope = `
		where repo=$1 and id=$2 and ended_at is null and tester='build' and landing_failure='' and discarded_at is null
		  and $3::integer = (select max(n) from merge_bot_staging_pushes where repo=$1 and staging=$2)
		  and exists (select 1 from merge_bot_staging_pushes where repo=$1 and staging=$2 and n=$3 and sent_at is not null)`
	if first {
		tag, err := duty.ExecFenced(ctx, s.pool, `update merge_bot_stagings
			set landing_target_checks=jsonb_build_object('push',$3::integer,'members',$4::jsonb)`+scope, staging.Repo, staging.ID, push, checks)
		return tag.RowsAffected() == 1, nil, err
	}
	var bound bool
	var changed []int
	err := s.pool.QueryRow(ctx, `select coalesce((landing_target_checks->>'push')::integer=$3, false),
		array(select c.key::integer from jsonb_each($4::jsonb) c
			where landing_target_checks->'members'->c.key is distinct from c.value)
		from merge_bot_stagings`+scope, staging.Repo, staging.ID, push, checks).Scan(&bound, &changed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil, nil
	}
	return bound, changed, err
}

func (s *Store) IntendMerge(ctx context.Context, repo string, staging uuid.UUID, unit []mergebot.Member, main string) (int64, error) {
	return s.intendMerge(ctx, repo, staging, unit, main, "", "")
}

func (s *Store) IntendRefusedMerge(ctx context.Context, repo string, staging uuid.UUID, unit []mergebot.Member, main, reason string) error {
	if reason == "" {
		return errors.New("a merge refusal needs a reason")
	}
	_, err := s.intendMerge(ctx, repo, staging, unit, main, mergebot.RefusedMergedOutside, reason)
	return err
}

func (s *Store) intendMerge(ctx context.Context, repo string, staging uuid.UUID, unit []mergebot.Member, main, kind, reason string) (int64, error) {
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
	ids, err := duty.CollectFenced(ctx, s.pool, pgx.RowTo[int64], `with authority as (
		select s.repo,s.id from merge_bot_stagings s
		where s.repo=$1 and s.id=$2 and s.ended_at is null and s.verdict in ('passed','lands')
		and s.discarded_at is null and s.landing_failure=''
		and not exists (select 1 from jsonb_array_elements($3::jsonb) l where not exists (
			select 1 from jsonb_array_elements(s.members) m where (m->>'number')::integer=(l->>'number')::integer and m->>'head'=l->>'head'))
		for update)
		insert into merge_bot_merges(repo,staging,action,main_before,layers,refused_kind,refused_reason,refused_at,notice_issues)
		select $1,$2,'merge',$4,$3::jsonb,$5,$6,case when $6<>'' then clock_timestamp() end,
			coalesce((select jsonb_object_agg(l->>'number',claim.issue) from jsonb_array_elements($3::jsonb) l
				cross join lateral (select merge_bot_claimed_issue(h) as issue from pull_request_heads h
					where lower(h.repo)=lower($1) and h.number=(l->>'number')::integer and h.head_sha=l->>'head') claim
				where claim.issue is not null),'{}'::jsonb)
		from authority
		on conflict (repo,staging,((layers->0->>'number')::integer)) where action in ('merge','success_posted') and confirmed_at is null
		do update set main_before=excluded.main_before,notice_issues=excluded.notice_issues
		where excluded.refused_kind=''
		returning id`, repo, staging, string(encoded), main, kind, reason)
	if err != nil {
		return 0, err
	}
	if len(ids) != 1 {
		return 0, errors.New("merge does not name members of a passed staging whose landing is in flight")
	}
	return ids[0], nil
}

// IntentStands refuses where merge id is settled or a later pass took the caller's lease.
func (s *Store) IntentStands(ctx context.Context, id int64) error {
	standing, err := duty.CollectFenced(ctx, s.pool, pgx.RowTo[int64], `select id from merge_bot_merges
		where id=$1 and action in ('merge','success_posted') and confirmed_at is null`, id)
	if err != nil {
		return err
	}
	if len(standing) != 1 {
		return fmt.Errorf("merge %d is absent, confirmed, or failed", id)
	}
	return nil
}

// LeaseStands refuses where a later pass took the caller's lease.
func (s *Store) LeaseStands(ctx context.Context) error {
	return inTx(ctx, s.beginFenced, func(pgx.Tx) error { return nil })
}

func (s *Store) PostedSuccess(ctx context.Context, id int64) error {
	tag, err := duty.ExecFenced(ctx, s.pool, `update merge_bot_merges set action='success_posted',posted_at=clock_timestamp()
		where id=$1 and action in ('merge','success_posted') and confirmed_at is null`, id)
	return oneRow(tag, err, fmt.Sprintf("merge %d is absent, confirmed, or failed", id))
}

// SetDirectMergePending marks merge id as a direct squash that the bot is about to send. What the
// call answers clears the mark: RecordDirectMerge, RefuseMerge, or MarkStackCall for one never sent.
func (s *Store) SetDirectMergePending(ctx context.Context, id int64) error {
	tag, err := duty.ExecFenced(ctx, s.pool, `update merge_bot_merges set layers=jsonb_set(layers,'{0,direct_pending}','true'::jsonb)
		where id=$1 and action='success_posted' and confirmed_at is null and refused_reason=''
		  and stack_request='' and jsonb_array_length(layers)=1
		  and coalesce(layers->0->>'direct_reply','')=''`, id)
	return oneRow(tag, err, fmt.Sprintf("merge %d cannot update the pending direct merge", id))
}

func (s *Store) RecordDirectMerge(ctx context.Context, id int64, commit string) error {
	if commit == "" {
		return errors.New("a direct merge reply needs its commit")
	}
	tag, err := s.pool.Exec(ctx, `update merge_bot_merges set layers=jsonb_set(layers #- '{0,direct_pending}','{0,direct_reply}',to_jsonb($2::text))
		where id=$1 and action='success_posted' and confirmed_at is null and refused_reason=''
		  and stack_request='' and jsonb_array_length(layers)=1
		  and coalesce(layers->0->>'direct_reply',$2)=$2`, id, commit)
	return oneRow(tag, err, fmt.Sprintf("merge %d cannot record this direct reply", id))
}

// MarkStackCall marks merge id as a stack's merge-async call, right before the bot sends it, or,
// with call false, as a call, a stack's or a direct one, that never reached GitHub. A marked row with no recorded request is a
// call that GitHub may have taken. Only the pass that made the call knows that it was never sent,
// so clearing the mark takes no fence.
func (s *Store) MarkStackCall(ctx context.Context, id int64, call bool) error {
	const mark = `update merge_bot_merges set stack_call=$2,layers=case when $2 then layers else layers #- '{0,direct_pending}' end
		where id=$1 and action in ('merge','success_posted') and confirmed_at is null`
	var tag pgconn.CommandTag
	var err error
	if call {
		tag, err = duty.ExecFenced(ctx, s.pool, mark, id, call)
	} else {
		tag, err = s.pool.Exec(ctx, mark, id, call)
	}
	return oneRow(tag, err, fmt.Sprintf("merge %d is absent, confirmed, or failed", id))
}

func (s *Store) RecordStackMerge(ctx context.Context, id int64, request string) error {
	if request == "" {
		return errors.New("a stack merge needs its request")
	}
	tag, err := s.pool.Exec(ctx, `update merge_bot_merges set stack_request=$2
		where id=$1 and confirmed_at is null and jsonb_array_length(layers)>0 and (stack_request='' or stack_request=$2)`, id, request)
	return oneRow(tag, err, fmt.Sprintf("merge %d is absent, confirmed, or in another stack merge", id))
}

func (s *Store) ConfirmMerge(ctx context.Context, id int64, layers []mergebot.MergeLayer, found bool) error {
	return inTx(ctx, s.pool.Begin, func(tx pgx.Tx) error { return confirmMergeTx(ctx, tx, id, layers, found) })
}

func confirmMergeTx(ctx context.Context, tx pgx.Tx, id int64, layers []mergebot.MergeLayer, found bool) error {
	if len(layers) == 0 {
		return errors.New("a confirmed merge needs each layer's commit")
	}
	for _, layer := range layers {
		if layer.Commit == "" {
			return errors.New("a confirmed merge needs each layer's commit")
		}
	}
	action := mergebot.MergeSuccessPosted
	if found {
		action = mergebot.MergeFoundDone
	}
	return updateMergeTx(ctx, tx, id, layers, func(a mergebot.MergeAction, written []mergebot.MergeLayer) error {
		if !a.ConfirmedAt.IsZero() {
			if slices.EqualFunc(a.Layers, layers, func(recorded, given mergebot.MergeLayer) bool {
				return recorded.Commit == given.Commit && recorded.Parent == given.Parent && recorded.Tree == given.Tree
			}) {
				return appendConfirmedMainIntent(ctx, tx, id, a.ConfirmedAt)
			}
			return fmt.Errorf("merge %d is confirmed with a different commit, parent, or tree", id)
		}
		var at time.Time
		if err := tx.QueryRow(ctx, `update merge_bot_merges set confirmed_at=clock_timestamp(),action=$2,layers=$3::jsonb
			where id=$1 returning confirmed_at`, id, action, written).Scan(&at); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update merge_bot_stagings s set landing_wait=null from merge_bot_merges a
			where a.id=$1 and (s.repo,s.id)=(a.repo,a.staging) and s.landing_wait is not null`, id); err != nil {
			return err
		}
		if err := appendConfirmedMainIntent(ctx, tx, id, at); err != nil {
			return err
		}
		return appendDiscardedMainIntent(ctx, tx, settledMergeStaging, `settled.id=$1`, id)
	})
}

// RefuseMerge records that GitHub refused merge id's call, or that the merge is none of the landing's.
// GitHub's refusal also answers a direct squash that the bot sent. The first refusal of a call stands,
// but a merge that somebody else made replaces it: GitHub also refuses a call for that merge.
func (s *Store) RefuseMerge(ctx context.Context, id int64, kind, reason string) error {
	if !slices.Contains(mergebot.RefusalKinds, kind) {
		return fmt.Errorf("a merge refusal of kind %q is none of %v", kind, mergebot.RefusalKinds)
	}
	if reason == "" {
		return errors.New("a merge refusal needs a reason")
	}
	tag, err := s.pool.Exec(ctx, `update merge_bot_merges set refused_kind=$2,refused_reason=$3,refused_at=case when refused_reason='' then clock_timestamp() else refused_at end,
		layers=case when $2='merged_outside_landing' then layers else layers #- '{0,direct_pending}' end
		where id=$1 and confirmed_at is null and (refused_reason='' or (refused_reason=$3 and refused_kind in ('',$2))
			or ($2='merged_outside_landing' and refused_kind in ('github_refused','stack_merge_failed')))`, id, kind, reason)
	return oneRow(tag, err, fmt.Sprintf("merge %d cannot record this refusal", id))
}

// RecordLayerMerges records which of merge id's layers GitHub merged at their tested heads. Nothing
// takes that back, so it takes no fence, and a former holder still records GitHub's answer after it.
func (s *Store) RecordLayerMerges(ctx context.Context, id int64, layers []mergebot.MergeLayer) error {
	return inTx(ctx, s.pool.Begin, func(tx pgx.Tx) error {
		return updateMergeTx(ctx, tx, id, layers, func(_ mergebot.MergeAction, written []mergebot.MergeLayer) error {
			_, err := tx.Exec(ctx, `update merge_bot_merges set layers=$2::jsonb where id=$1`, id, written)
			return err
		})
	})
}

const mergesGivenAt = `coalesce(a.confirmed_at,case when a.action='failure_posted' and a.refused_kind<>'merged_outside_landing' then a.failure_posted_at end)`

// RecordTestedTrees records the tree that the staging tested for each merged layer of the merge id,
// which is confirmed, or of whose stack GitHub merged only a part.
// The bot compares with no lease. The staging row lock serializes comparisons of the same squash
// across attempts, and the first recorded comparison decides whether it owes a notice.
func (s *Store) RecordTestedTrees(ctx context.Context, id int64, layers []mergebot.MergeLayer) error {
	return inTx(ctx, s.pool.Begin, func(tx pgx.Tx) error {
		return updateMergeTx(ctx, tx, id, layers, func(a mergebot.MergeAction, written []mergebot.MergeLayer) error {
			owed := []int{}
			for i, recorded := range a.Layers {
				if recorded.TestedTree != "" {
					written[i].TestedTree = recorded.TestedTree
				} else if written[i].TestedTree != "" && written[i].TestedTree != written[i].Tree {
					owed = append(owed, written[i].Number)
				}
			}
			tag, err := tx.Exec(ctx, `update merge_bot_merges a set layers=$2::jsonb,untold_layers=untold_layers||array(
				select (layer->>'number')::bigint
				from jsonb_array_elements($2::jsonb) with ordinality as layers(layer,ordinal)
				where (layer->>'number')::bigint=any($3::bigint[])
				and not exists (
					select 1 from merge_bot_merges sibling
					cross join lateral jsonb_array_elements(sibling.layers) recorded
					where (sibling.repo,sibling.staging)=(a.repo,a.staging) and sibling.id<>a.id
					and (recorded->>'number',recorded->>'head',recorded->>'commit')=(layer->>'number',layer->>'head',layer->>'commit')
					and coalesce(recorded->>'tested_tree','')<>'')
				order by ordinal)
				where a.id=$1 and `+mergesGivenAt+` is not null`, id, written, owed)
			return oneRow(tag, err, fmt.Sprintf("merge %d is absent, or gave the default branch nothing", id))
		})
	})
}

const uncomparedFor = 24 * time.Hour

// UncomparedStagings is each staging of repo that holds a merge, or the merged part of a stack, which
// the bot has not compared with the change that the staging tested, oldest first. A merge that could not be compared for a
// day, such as one of a release that recorded no commit of its staging, is not compared at all.
func (s *Store) UncomparedStagings(ctx context.Context, repo string) ([]uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, `select a.staging from merge_bot_merges a
		where a.repo=$1 and a.staging is not null and `+mergesGivenAt+` > clock_timestamp()-$2::bigint*interval '1 microsecond'
		and exists (select 1 from jsonb_array_elements(a.layers) l
			where l->>'tree'<>'' and l->>'parent'<>'' and coalesce(l->>'tested_tree','')='')
		group by a.staging order by min(a.id)`, repo, uncomparedFor.Microseconds())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

func (s *Store) PlanFailure(ctx context.Context, id int64, layers []mergebot.MergeLayer, reason string) (mergebot.MergeAction, error) {
	if reason == "" {
		return mergebot.MergeAction{}, errors.New("a merge failure plan needs its reason")
	}
	var saved mergebot.MergeAction
	err := inTx(ctx, s.beginFenced, func(tx pgx.Tx) error {
		return updateMergeTx(ctx, tx, id, layers, func(a mergebot.MergeAction, written []mergebot.MergeLayer) error {
			saved = a
			if a.FailurePlan.Reason != "" {
				return nil
			}
			if !a.ConfirmedAt.IsZero() || a.Action == mergebot.MergeFailurePosted {
				return fmt.Errorf("merge %d is already settled", id)
			}
			plan := mergebot.MergeFailurePlan{Reason: reason}
			for _, layer := range written {
				if !layer.ObservedMerged && layer.Commit == "" {
					plan.Heads = append(plan.Heads, layer.Head)
				}
			}
			if len(plan.Heads) == 0 {
				return fmt.Errorf("merge %d has no unmerged heads for a failure post", id)
			}
			return tx.QueryRow(ctx, `update merge_bot_merges set layers=$2::jsonb,failure_plan=$3::jsonb where id=$1
				returning layers,failure_plan`, id, written, plan).Scan(&saved.Layers, &saved.FailurePlan)
		})
	})
	return saved, err
}

func (s *Store) SetFailurePostAttempt(ctx context.Context, id int64, index int, at *time.Time) error {
	tag, err := duty.ExecFenced(ctx, s.pool, `update merge_bot_merges
		set failure_plan=case when $3::timestamptz is null then failure_plan-'attempted_at'
			else jsonb_set(failure_plan,'{attempted_at}',to_jsonb($3::timestamptz)) end
		where id=$1 and action in ('merge','success_posted') and confirmed_at is null
		and coalesce((failure_plan->>'posted')::int,0)=$2
		and jsonb_array_length(failure_plan->'heads')>$2`, id, index, at)
	return oneRow(tag, err, fmt.Sprintf("merge %d is not awaiting failure post %d", id, index))
}

func (s *Store) AcknowledgeFailurePost(ctx context.Context, id int64, index int, runID int64) error {
	if runID <= 0 {
		return errors.New("a failure post acknowledgement needs its check run ID")
	}
	tag, err := duty.ExecFenced(ctx, s.pool, `update merge_bot_merges
		set failure_plan=(failure_plan-'attempted_at') || jsonb_build_object(
			'posted',$2::int+1,
			'run_ids',coalesce(failure_plan->'run_ids','{}'::jsonb)||jsonb_build_object($2::int::text,$3::bigint))
		where id=$1 and action in ('merge','success_posted') and confirmed_at is null
		and coalesce((failure_plan->>'posted')::int,0)=$2
		and jsonb_array_length(failure_plan->'heads')>$2`, id, index, runID)
	return oneRow(tag, err, fmt.Sprintf("merge %d is not awaiting failure post %d", id, index))
}

func (s *Store) SkipMergedFailurePost(ctx context.Context, id int64, index int) error {
	tag, err := duty.ExecFenced(ctx, s.pool, `update merge_bot_merges
		set failure_plan=(failure_plan-'attempted_at') || jsonb_build_object('posted',$2::int+1)
		where id=$1 and action in ('merge','success_posted') and confirmed_at is null
		and coalesce((failure_plan->>'posted')::int,0)=$2
		and exists (select 1 from jsonb_array_elements(layers) layer
			where layer->>'head' = (failure_plan->'heads')->>$2::int
			and ((layer->>'observed_merged')::boolean or layer->>'commit' <> ''))`, id, index)
	return oneRow(tag, err, fmt.Sprintf("merge %d cannot skip failure post %d without a recorded merge", id, index))
}

func (s *Store) PostedFailure(ctx context.Context, id int64, layers []mergebot.MergeLayer) error {
	return inTx(ctx, s.beginFenced, func(tx pgx.Tx) error {
		return updateMergeTx(ctx, tx, id, layers, func(a mergebot.MergeAction, written []mergebot.MergeLayer) error {
			if !a.ConfirmedAt.IsZero() {
				return fmt.Errorf("merge %d is confirmed", id)
			}
			if plan := a.FailurePlan; plan.Reason != "" && plan.Posted != len(plan.Heads) {
				return fmt.Errorf("merge %d has %d failure posts still unacknowledged", id, len(plan.Heads)-plan.Posted)
			}
			if _, err := tx.Exec(ctx, `update merge_bot_merges set action='failure_posted',failure_posted_at=coalesce(failure_posted_at,clock_timestamp()),layers=$2::jsonb where id=$1`, id, written); err != nil {
				return err
			}
			return appendDiscardedMainIntent(ctx, tx, settledMergeStaging, `settled.id=$1`, id)
		})
	})
}

func (s *Store) beginFenced(ctx context.Context) (pgx.Tx, error) {
	return duty.BeginFenced(ctx, s.pool, pgx.TxOptions{})
}

func inTx(ctx context.Context, begin func(context.Context) (pgx.Tx, error), write func(pgx.Tx) error) error {
	tx, err := begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := write(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func updateMergeTx(ctx context.Context, tx pgx.Tx, id int64, layers []mergebot.MergeLayer, update func(mergebot.MergeAction, []mergebot.MergeLayer) error) error {
	if err := lockMergeStaging(ctx, tx, id); err != nil {
		return err
	}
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
		written[i].ObservedMerged = written[i].ObservedMerged || layer.ObservedMerged
		if layer.Commit != "" {
			written[i].Commit = layer.Commit
		}
		if !layer.LandedAt.IsZero() {
			written[i].LandedAt = layer.LandedAt.UTC()
		}
		if layer.Parent != "" {
			written[i].Parent = layer.Parent
		}
		if layer.Tree != "" {
			written[i].Tree = layer.Tree
		}
		if layer.TestedTree != "" {
			written[i].TestedTree = layer.TestedTree
		}
	}
	return update(a, written)
}

func lockMergeStaging(ctx context.Context, tx pgx.Tx, id int64) error {
	tag, err := store.ExecLockWaitTag(ctx, tx, `select 1 from merge_bot_stagings s
		join merge_bot_merges a on (a.repo,a.staging)=(s.repo,s.id)
		where a.id=$1 for update of s`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("merge %d is absent", id)
	}
	return nil
}

// Drained reports whether the repository's newest journal row certifies drainID.
func (s *Store) Drained(ctx context.Context, repo, drainID string) (bool, error) {
	if drainID == "" {
		return false, errors.New("a drained row is read by its drain id")
	}
	var drained bool
	err := s.pool.QueryRow(ctx, `select coalesce((select action='drained' and drain_id=$2 from merge_bot_merges where repo=$1 order by id desc limit 1),false)`,
		repo, drainID).Scan(&drained)
	return drained, err
}

// JournalDrained records a fresh drain ID. An existing ID is idempotent only while its row remains newest.
// The write names no conflict target, because its unique index (merge_bot_merges_drain_id) is a
// marked build that can be owed, and PostgreSQL takes no index that is not valid as an arbiter.
// While that index is owed, two writers of one ID at once could both add it; the merge bot
// writes under one lease.
func (s *Store) JournalDrained(ctx context.Context, repo, drainID string) error {
	if repo == "" || drainID == "" {
		return errors.New("a drained row needs its repository and its drain id")
	}
	tag, err := duty.ExecFenced(ctx, s.pool, `insert into merge_bot_merges(repo,action,drain_id) select $1,'drained',$2
		where not exists (select 1 from merge_bot_merges where repo=$1 and action='drained' and drain_id=$2)
		on conflict do nothing`, repo, drainID)
	if err != nil || tag.RowsAffected() == 1 {
		return err
	}
	if done, err := s.Drained(ctx, repo, drainID); err != nil || done {
		return err
	}
	return fmt.Errorf("drain id %q has already been used for %s", drainID, repo)
}

func oneRow(tag pgconn.CommandTag, err error, absent string) error {
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New(absent)
	}
	return nil
}

const mergeColumns = `id,staging,action,main_before,intended_at,posted_at,confirmed_at,refused_at,failure_posted_at,refused_kind,refused_reason,stack_request,drain_id,stack_call,layers,failure_plan`

func scanMerges(rows pgx.Rows, err error) ([]mergebot.MergeAction, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.MergeAction, error) {
		var a mergebot.MergeAction
		var staging *uuid.UUID
		var posted, confirmed, refused, failed *time.Time
		err := row.Scan(&a.ID, &staging, &a.Action, &a.Main, &a.IntendedAt, &posted, &confirmed, &refused, &failed, &a.RefusedKind, &a.Refused, &a.Request, &a.DrainID, &a.StackCall, &a.Layers, &a.FailurePlan)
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

// MergedOnto is whether a merge of repo's journal landed on commit: the bot read it as the main
// before the merge, or a layer's squash has it as its parent. The merge is confirmed, or GitHub
// merged a layer of it, as where GitHub merged a stack's lower layers alone and the row holds the
// stack's failure. The merge then moved main past commit, unless main was set back to it since.
func (s *Store) MergedOnto(ctx context.Context, repo, commit string) (bool, error) {
	var merged bool
	err := s.pool.QueryRow(ctx, `select exists(select 1 from merge_bot_merges a where a.repo=$1
		and (a.confirmed_at is not null or exists(select 1 from jsonb_array_elements(a.layers) l
			where l->>'commit'<>'' or coalesce((l->>'observed_merged')::boolean,false)))
		and (a.main_before=$2 or exists(select 1 from jsonb_array_elements(a.layers) l where l->>'parent'=$2)))`, repo, commit).Scan(&merged)
	return merged, err
}

func (s *Store) UnsettledMerges(ctx context.Context, repo string) ([]mergebot.MergeAction, error) {
	return scanMerges(s.pool.Query(ctx, `select `+mergeColumns+` from merge_bot_merges
		where repo=$1 and staging is not null and action in ('merge','success_posted') and confirmed_at is null order by id`, repo))
}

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

func (s *Store) MergedHeads(ctx context.Context, repo string, heads []string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `select distinct l->>'head'
		from merge_bot_merges a cross join lateral jsonb_array_elements(a.layers) l
		where a.repo=$1 and l->>'head'=any($2::text[])
		and ((l->>'observed_merged')::boolean or l->>'commit'<>'')`, repo, heads)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *Store) TopHeadMovedAfter(ctx context.Context, repo string, number int, currentHead string, cutoff time.Time) (bool, error) {
	var found bool
	err := s.pool.QueryRow(ctx, `select exists (
		select from pull_request_former_heads f
		join pull_request_heads h on h.repo=f.repo and h.number=f.number
		where lower(f.repo)=any(check_states_repo_spellings($1)) and f.number=$2
		  and h.state='open' and h.head_sha=$3 and f.head_sha<>h.head_sha and f.event_at>$4)`,
		repo, number, currentHead, cutoff).Scan(&found)
	return found, err
}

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

// SetLandingWait writes what the landing in flight waits for, or that it waits for nothing (nil).
func (s *Store) SetLandingWait(ctx context.Context, repo string, staging uuid.UUID, wait *mergebot.LandingHold) error {
	_, err := duty.ExecFenced(ctx, s.pool, `update merge_bot_stagings set landing_wait=$3::jsonb where repo=$1 and id=$2 and ended_at is null`, repo, staging, wait)
	return err
}

// FailLanding stops the landing of staging for reason and records lefts, the departures that end
// it, in the same transaction: a stop before the commit leaves neither, so the next pass reads the
// members again and lands the group where each is ready. Where each member merged or left, and one
// left, it also writes the main build intent of the last merge, as FinishLanding does: the full
// run on main tests the merges that a landing which failed after them leaves on main.
func (s *Store) FailLanding(ctx context.Context, repo string, staging uuid.UUID, reason string, lefts ...mergebot.StagingLeft) error {
	return inTx(ctx, s.beginFenced, func(tx pgx.Tx) error {
		stopped, err := stopLandingTx(ctx, tx, repo, staging, reason)
		if err == nil && !stopped {
			err = errors.New("landing is no longer in flight")
		}
		if err != nil {
			return err
		}
		if err := insertLandingDeparturesTx(ctx, tx, lefts); err != nil {
			return err
		}
		return appendFailedMainIntent(ctx, tx, repo, staging)
	})
}

func stopLandingTx(ctx context.Context, tx pgx.Tx, repo string, staging uuid.UUID, reason string) (bool, error) {
	if reason == "" {
		return false, errors.New("landing failure needs a reason")
	}
	var previous string
	err := tx.QueryRow(ctx, `select landing_failure from merge_bot_stagings where repo=$1 and id=$2 and ended_at is null for update`, repo, staging).Scan(&previous)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if previous != "" {
		reason = previous
	}
	if _, err := tx.Exec(ctx, `update merge_bot_stagings set landing_failure=$3,landing_wait=case when landing_failure='' then null else landing_wait end
		where repo=$1 and id=$2`, repo, staging, reason); err != nil {
		return false, err
	}
	return true, revokeStagingTx(ctx, tx, repo, staging, reason)
}

// RecordLandingDeparture records, in one transaction, that members left their landing, and ends the
// landing's wait: a member and the stack layers above it leave together or not at all. Every entry
// names the same landing; departures of two landings are refused whole.
func (s *Store) RecordLandingDeparture(ctx context.Context, lefts ...mergebot.StagingLeft) error {
	if len(lefts) == 0 {
		return nil
	}
	for _, l := range lefts[1:] {
		if l.Repo != lefts[0].Repo || l.Staging != lefts[0].Staging {
			return fmt.Errorf("departures of %s staging %s and %s staging %s are of two landings", lefts[0].Repo, lefts[0].Staging, l.Repo, l.Staging)
		}
	}
	return inTx(ctx, s.beginFenced, func(tx pgx.Tx) error {
		if err := insertLandingDeparturesTx(ctx, tx, lefts); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update merge_bot_stagings set landing_wait=null where repo=$1 and id=$2 and landing_wait is not null`, lefts[0].Repo, lefts[0].Staging)
		return err
	})
}

func insertLandingDeparturesTx(ctx context.Context, tx pgx.Tx, lefts []mergebot.StagingLeft) error {
	for _, left := range lefts {
		if _, err := tx.Exec(ctx, `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test,log,named_pull_requests)
			select $1,$2,$3,$4,$5,$6,$7,$8,$9,$10 where exists (select 1 from merge_bot_stagings where repo=$1 and id=$2 and ended_at is null)
			on conflict do nothing`, stagingLeftRow(left.Repo, left.Staging, left)...); err != nil {
			return err
		}
	}
	return nil
}

// LandingDepartures answers, by number, the head of each member of staging that left it, at its
// staging's end or from its landing. A departure stands after the landing fails, as the members that
// merged stand on main.
func (s *Store) LandingDepartures(ctx context.Context, repo string, staging uuid.UUID) (map[int]string, error) {
	rows, err := s.pool.Query(ctx, `select number,head from merge_bot_staging_left where repo=$1 and staging=$2`, repo, staging)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int]string{}
	for rows.Next() {
		var number int
		var head string
		if err := rows.Scan(&number, &head); err != nil {
			return nil, err
		}
		out[number] = head
	}
	return out, rows.Err()
}

const everyStagingMemberMerged = `not exists (select 1 from jsonb_array_elements(s.members) m
	where not exists (select 1 from merge_bot_merges a cross join lateral jsonb_array_elements(a.layers) l
		where a.repo=s.repo and a.staging=s.id and a.confirmed_at is not null and l->>'commit'<>''
		and (l->>'number')::integer=(m->>'number')::integer and l->>'head'=m->>'head'))`

// stagingMemberLeft holds where member m of staging s left it at the head that s holds, at the
// staging's end or from its landing.
const stagingMemberLeft = `exists (select 1 from merge_bot_staging_left d
		where (d.repo,d.staging)=(s.repo,s.id) and d.number=(m->>'number')::integer and d.head=m->>'head')`

const everyStagingMemberSettled = `not exists (select 1 from jsonb_array_elements(s.members) m
	where not exists (select 1 from merge_bot_merges a cross join lateral jsonb_array_elements(a.layers) l
		where a.repo=s.repo and a.staging=s.id and a.confirmed_at is not null and l->>'commit'<>''
		and (l->>'number')::integer=(m->>'number')::integer and l->>'head'=m->>'head')
	and not ` + stagingMemberLeft + `)`

const openSuccessfulLanding = `s.repo=$1 and s.id=$2 and s.ended_at is null and s.discarded_at is null and s.landing_failure=''
	and s.verdict in ('passed','lands') and ` + everyStagingMemberSettled

// FinishLanding ends the staging in flight as landed, once each of its members merged or left. Where a
// member left, it also writes the main build intent of the last merge: a build that reads no
// departure still merges the member that left, and its own confirmation then writes that intent.
func (s *Store) FinishLanding(ctx context.Context, repo string, staging uuid.UUID) (bool, error) {
	finished := false
	err := inTx(ctx, s.beginFenced, func(tx pgx.Tx) error {
		if err := appendFinishedMainIntent(ctx, tx, repo, staging); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update merge_bot_stagings s set ended_at=clock_timestamp() where `+openSuccessfulLanding+`
			and (not (`+landBuildStaging+`) or not exists (`+confirmedLandingMerge+`) or exists (
				select 1 from merge_bot_build_journal i cross join `+confirmedLastLayer+`
				where (i.repo,i.staging)=(s.repo,s.id) and `+boundMainBuildIntent+`
			))`, repo, staging)
		finished = tag.RowsAffected() == 1
		return err
	})
	return finished && err == nil, err
}
