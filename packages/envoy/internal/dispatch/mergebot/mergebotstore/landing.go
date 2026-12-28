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
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ mergebot.LandStore = (*Store)(nil)

func (s *Store) BindLandingTargetChecks(ctx context.Context, staging mergebot.Staging, push int, checks map[int][]mergebot.GroupTargetCheck, first bool) (bool, error) {
	const scope = `
		where repo=$1 and id=$2 and ended_at is null and tester='build' and landing_failure='' and discarded_at is null
		  and $3::integer = (select max(n) from merge_bot_staging_pushes where repo=$1 and staging=$2)
		  and exists (select 1 from merge_bot_staging_pushes where repo=$1 and staging=$2 and n=$3 and sent_at is not null)`
	if first {
		tag, err := s.pool.Exec(ctx, `update merge_bot_stagings
			set landing_target_checks=jsonb_build_object('push',$3::integer,'members',$4::jsonb)`+scope, staging.Repo, staging.ID, push, checks)
		return tag.RowsAffected() == 1, err
	}
	var same bool
	err := s.pool.QueryRow(ctx, `select coalesce((landing_target_checks->>'push')::integer=$3, false)
		and not exists (
			select 1 from jsonb_each($4::jsonb) c
			where landing_target_checks->'members'->c.key is distinct from c.value
		) from merge_bot_stagings`+scope, staging.Repo, staging.ID, push, checks).Scan(&same)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return same, err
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
	var id int64
	err = s.pool.QueryRow(ctx, `with authority as (
		select s.repo,s.id from merge_bot_stagings s
		where s.repo=$1 and s.id=$2 and s.ended_at is null and s.verdict in ('passed','lands')
		and s.discarded_at is null and s.landing_failure=''
		and not exists (select 1 from jsonb_array_elements($3::jsonb) l where not exists (
			select 1 from jsonb_array_elements(s.members) m where (m->>'number')::integer=(l->>'number')::integer and m->>'head'=l->>'head'))
		for update)
		insert into merge_bot_merges(repo,staging,action,main_before,layers,refused_kind,refused_reason,refused_at)
		select $1,$2,'merge',$4,$3::jsonb,$5,$6,case when $6<>'' then clock_timestamp() end from authority
		on conflict (repo,staging,((layers->0->>'number')::integer)) where action in ('merge','success_posted') and confirmed_at is null
		do update set main_before=excluded.main_before
		where excluded.refused_kind=''
		returning id`, repo, staging, string(encoded), main, kind, reason).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errors.New("merge does not name members of a passed staging whose landing is in flight")
	}
	return id, err
}

func (s *Store) PostedSuccess(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, `update merge_bot_merges set action='success_posted',posted_at=clock_timestamp()
		where id=$1 and action in ('merge','success_posted') and confirmed_at is null`, id)
	return oneRow(tag, err, fmt.Sprintf("merge %d is absent, confirmed, or failed", id))
}

func (s *Store) SetDirectMergePending(ctx context.Context, id int64, pending bool) error {
	tag, err := s.pool.Exec(ctx, `update merge_bot_merges set layers=case
		when $2 then jsonb_set(layers,'{0,direct_pending}','true'::jsonb)
		else layers #- '{0,direct_pending}' end
		where id=$1 and action='success_posted' and confirmed_at is null and refused_reason=''
		  and stack_request='' and jsonb_array_length(layers)=1
		  and coalesce(layers->0->>'direct_reply','')=''`, id, pending)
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

func (s *Store) RecordStackMerge(ctx context.Context, id int64, request string) error {
	if request == "" {
		return errors.New("a stack merge needs its request")
	}
	tag, err := s.pool.Exec(ctx, `update merge_bot_merges set stack_request=$2
		where id=$1 and confirmed_at is null and jsonb_array_length(layers)>0 and (stack_request='' or stack_request=$2)`, id, request)
	return oneRow(tag, err, fmt.Sprintf("merge %d is absent, confirmed, or in another stack merge", id))
}

func (s *Store) ConfirmMerge(ctx context.Context, id int64, layers []mergebot.MergeLayer, found bool) error {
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
	return s.updateMerge(ctx, id, layers, func(tx pgx.Tx, a mergebot.MergeAction, encoded string) error {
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
			where id=$1 returning confirmed_at`, id, action, encoded).Scan(&at); err != nil {
			return err
		}
		return appendConfirmedMainIntent(ctx, tx, id, at)
	})
}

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

func (s *Store) PostedFailure(ctx context.Context, id int64, layers []mergebot.MergeLayer) error {
	return s.updateMerge(ctx, id, layers, func(tx pgx.Tx, a mergebot.MergeAction, encoded string) error {
		if !a.ConfirmedAt.IsZero() {
			return fmt.Errorf("merge %d is confirmed", id)
		}
		_, err := tx.Exec(ctx, `update merge_bot_merges set action='failure_posted',failure_posted_at=coalesce(failure_posted_at,clock_timestamp()),layers=$2::jsonb where id=$1`, id, encoded)
		return err
	})
}

func (s *Store) updateMerge(ctx context.Context, id int64, layers []mergebot.MergeLayer, update func(pgx.Tx, mergebot.MergeAction, string) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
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
		written[i].Commit, written[i].LandedAt = layer.Commit, layer.LandedAt.UTC()
		written[i].Parent, written[i].Tree = layer.Parent, layer.Tree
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

func (s *Store) Drained(ctx context.Context, repo string) (bool, error) {
	var drained bool
	err := s.pool.QueryRow(ctx, `select coalesce((select action='drained' from merge_bot_merges where repo=$1 order by id desc limit 1),false)`, repo).Scan(&drained)
	return drained, err
}

func (s *Store) JournalDrained(ctx context.Context, repo string) error {
	if repo == "" {
		return errors.New("a drained row needs its repository")
	}
	_, err := s.pool.Exec(ctx, `insert into merge_bot_merges(repo,action) select $1,'drained'
		where coalesce((select action<>'drained' from merge_bot_merges where repo=$1 order by id desc limit 1),true)`, repo)
	return err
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

func (s *Store) FailLanding(ctx context.Context, repo string, staging uuid.UUID, reason string) error {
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
	if previous != "" {
		reason = previous
	}
	if _, err := tx.Exec(ctx, `update merge_bot_stagings set landing_failure=$3 where repo=$1 and id=$2`, repo, staging, reason); err != nil {
		return err
	}
	if err := revokeStagingTx(ctx, tx, repo, staging, reason); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) RecordLandingDeparture(ctx context.Context, left mergebot.StagingLeft) error {
	_, err := s.pool.Exec(ctx, `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test,log)
		select $1,$2,$3,$4,$5,$6,$7,$8,$9 where exists (select 1 from merge_bot_stagings where repo=$1 and id=$2 and ended_at is null)
		on conflict do nothing`, left.Repo, left.Staging, left.Number, left.Head, left.IssueKey, left.Reason, left.Run, left.Test, left.Log)
	return err
}

const allStagingMembersConfirmed = `not exists (select 1 from jsonb_array_elements(s.members) m
	where not exists (select 1 from merge_bot_merges a cross join lateral jsonb_array_elements(a.layers) l
		where a.repo=s.repo and a.staging=s.id and a.confirmed_at is not null and l->>'commit'<>''
		and (l->>'number')::integer=(m->>'number')::integer and l->>'head'=m->>'head'))`

const openSuccessfulLanding = `s.repo=$1 and s.id=$2 and s.ended_at is null and s.discarded_at is null and s.landing_failure=''
	and s.verdict in ('passed','lands') and ` + allStagingMembersConfirmed

func (s *Store) FinishLanding(ctx context.Context, repo string, staging uuid.UUID) (bool, error) {
	tag, err := s.pool.Exec(ctx, `update merge_bot_stagings s set ended_at=clock_timestamp() where `+openSuccessfulLanding+`
		and (not (`+landBuildStaging+`) or exists (
			select 1 from merge_bot_build_journal i cross join `+confirmedLastLayer+`
			where (i.repo,i.staging)=(s.repo,s.id) and `+boundMainBuildIntent+` and landed.tree=s.tree
		))`, repo, staging)
	return tag.RowsAffected() == 1, err
}
