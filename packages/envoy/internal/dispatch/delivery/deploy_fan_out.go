package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const DeployFanOutBatch = 50

const DeployFanOutScan = time.Minute

const deployFanOutWaiting = 5

func RunDeployFanOut(ctx context.Context, pool *store.Pool, broker *events.Broker, wake <-chan struct{}) {
	scan := time.NewTicker(DeployFanOutScan)
	defer scan.Stop()
	for {
		appended, err := FanOutDeploys(ctx, pool, broker)
		if err != nil && ctx.Err() == nil {
			slog.Error("dispatch delivery: announce recorded deploys; the next scan tries again", "error", err)
		}
		if appended > 0 {
			slog.Info("dispatch delivery: announced recorded deploys", "events", appended)
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-scan.C:
		}
	}
}

type fanOutPass struct {
	waitingLeft int
	waitingRead map[int64]string
	putOff      []int64
}

func newFanOutPass() *fanOutPass {
	return &fanOutPass{waitingLeft: deployFanOutWaiting, waitingRead: map[int64]string{}, putOff: []int64{}}
}

func FanOutDeploys(ctx context.Context, pool *store.Pool, broker *events.Broker) (int, error) {
	ctx = store.WithBackgroundPass(ctx)
	pass := newFanOutPass()
	total := 0
	for {
		appended, worked, err := fanOutBatch(ctx, pool, broker, pass)
		total += appended
		if err != nil || !worked {
			return total, err
		}
	}
}

const allResultsTold = `(select max(key) from issues)`

type fanOutStage int

const (
	tellingResults fanOutStage = iota
	toldResults
	noStoredMerge
	waitingPutOff
	tellingWaiting
	toldWaiting
)

type fanOutStep struct {
	deploy      model.Deploy
	merge       *deployedMerge
	stage       fanOutStage
	issues      []string
	waitingRead string
}

func openFanOutStep(ctx context.Context, tx pgx.Tx, pass *fanOutPass, most int) (*fanOutStep, error) {
	share := func(limit int) int {
		if most > 0 {
			return min(limit, most)
		}
		return limit
	}
	step := &fanOutStep{}
	var cursor *string
	var err error
	step.deploy, err = scanDeploy(tx.QueryRow(ctx, `select `+deployColumns+`, fan_out_cursor from deploys
		where fanned_out_at is null and id <> all($1) order by id limit 1 for no key update skip locked`, pass.putOff), &cursor)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	after := ""
	if cursor != nil {
		after = *cursor
	}
	limit := share(DeployFanOutBatch)
	if step.issues, err = liveCheckIssues(ctx, tx, step.deploy.Repo, step.deploy.Program, after, limit); err != nil {
		return nil, err
	}
	if len(step.issues) == limit {
		return step, nil
	}
	if step.merge, err = readDeployedMerge(ctx, tx, step.deploy.Repo, step.deploy.Commit); err != nil {
		return nil, err
	}
	switch {
	case step.merge == nil:
		step.stage = noStoredMerge
		return step, nil
	case len(step.issues) > 0:
		step.stage = toldResults
		return step, nil
	case pass.waitingLeft == 0:
		step.stage = waitingPutOff
		return step, nil
	}
	candidates, err := waitingIssues(ctx, tx, step.deploy, *step.merge, pass.waitingRead[step.deploy.ID], nil)
	if err != nil {
		return nil, err
	}
	read := 0
	if step.issues, read, err = issuesThatCheck(ctx, tx, candidates, step.deploy.Program, share(pass.waitingLeft)); err != nil {
		return nil, err
	}
	step.stage = toldWaiting
	if read < len(candidates) || read == DeployFanOutBatch {
		step.stage, step.waitingRead = tellingWaiting, candidates[read-1].Key
	}
	return step, nil
}

func fanOutBatch(ctx context.Context, pool *store.Pool, broker *events.Broker, pass *fanOutPass) (appended int, worked bool, err error) {
	var (
		step     *fanOutStep
		recorded []model.Event
	)
	err = pool.InBackground(ctx, store.BackgroundStep{
		Name: "deploy-fan-out",
		Opening: func(ctx context.Context, tx pgx.Tx, most int) error {
			var err error
			if step, err = openFanOutStep(ctx, tx, pass, most); err != nil || step == nil {
				return err
			}
			owners := make([]store.Owner, len(step.issues))
			for index, issue := range step.issues {
				owners[index] = store.IssueOwner(issue)
			}
			return store.LockOwners(ctx, tx, owners...)
		},
		Work: func(ctx context.Context, tx pgx.Tx) error {
			if step == nil || step.stage == waitingPutOff {
				return nil
			}
			if (step.stage == tellingWaiting || step.stage == toldWaiting) && len(step.issues) > 0 {
				still, err := waitingIssues(ctx, tx, step.deploy, *step.merge, "", step.issues)
				if err != nil {
					return err
				}
				step.issues = step.issues[:0]
				for _, issue := range still {
					step.issues = append(step.issues, issue.Key)
				}
			}
			deploy := step.deploy
			for index := range step.issues {
				event, err := broker.Append(ctx, tx, model.DeployRecorded.New(model.Event{IssueKey: &step.issues[index]}, deploy.RecordedBy, model.DeployRecordedEventPayload{
					Repo: deploy.Repo, Program: deploy.Program, Commit: deploy.Commit,
					DeployedAt: deploy.DeployedAt, Source: deploy.Source,
				}))
				if err != nil {
					return err
				}
				recorded = append(recorded, event)
			}
			var err error
			switch step.stage {
			case tellingResults:
				_, err = tx.Exec(ctx, `update deploys set fan_out_cursor = $2 where id = $1`, deploy.ID, step.issues[len(step.issues)-1])
			case toldResults, tellingWaiting:
				_, err = tx.Exec(ctx, `update deploys set fan_out_cursor = `+allResultsTold+` where id = $1`, deploy.ID)
			case noStoredMerge, toldWaiting:
				_, err = tx.Exec(ctx, `update deploys set fanned_out_at = now(), fan_out_cursor = null where id = $1`, deploy.ID)
			default:
				err = fmt.Errorf("the fan-out of deploy %d has no write for stage %d", deploy.ID, step.stage)
			}
			return err
		},
	})
	if err != nil {
		return 0, false, err
	}
	broker.Publish(recorded...)
	if step == nil {
		return 0, false, nil
	}
	switch step.stage {
	case waitingPutOff:
		pass.putOff = append(pass.putOff, step.deploy.ID)
	case tellingWaiting, toldWaiting:
		pass.waitingLeft -= len(recorded)
		pass.waitingRead[step.deploy.ID] = step.waitingRead
	case noStoredMerge:
		slog.Info("dispatch delivery: a deploy's commit is no stored merge, so no issue that waits for its first live result hears it",
			"repo", step.deploy.Repo, "program", step.deploy.Program, "commit", step.deploy.Commit)
	}
	return len(recorded), true, nil
}

func liveCheckIssues(ctx context.Context, q store.Queryer, repo, program, after string, limit int) ([]string, error) {
	rows, err := q.Query(ctx, `with recursive subjects as (
			select distinct candidate.issue_key as key
			from check_results r
			cross join lateral (values (r.issue_key), (r.check_issue_key)) candidate(issue_key)
			join issues issue on issue.key = candidate.issue_key and issue.closed_at is null and issue.key > $3
			where r.check_subject in ('production', 'graph')
				and (r.check_program = $1 or r.check_program = '')
				and not exists (select 1 from check_result_retractions x where x.result_id = r.id)
		), `+refs.IssueRepoTerms+`
		select i.key
		from issues i `+refs.IssueRepoJoin+`
		where i.key in (select key from subjects)
			and not `+refs.IssueRepoTooDeep+` and lower(`+refs.IssueRepoResolved+`) = lower($2)
		order by i.key
		limit $4`, program, repo, after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

type deployedMerge struct {
	Branch string
	At     time.Time
}

func readDeployedMerge(ctx context.Context, q store.Queryer, repo, commit string) (*deployedMerge, error) {
	var merge deployedMerge
	err := q.QueryRow(ctx, `select base_ref, merged_at from pull_request_heads
		where lower(repo) = lower($1) and merge_commit_sha = $2 and state = 'merged' and merged_at is not null
		order by merged_at desc limit 1`, repo, commit).Scan(&merge.Branch, &merge.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the merge that commit %s of %s is: %w", commit, repo, err)
	}
	return &merge, nil
}

type waitingIssue struct {
	Key      string
	Document string
}

func waitingIssues(ctx context.Context, q store.Queryer, deploy model.Deploy, merge deployedMerge, after string, among []string) ([]waitingIssue, error) {
	const role = model.ArtifactRoleVerification
	scope, told, keys := `issue.key > $5`, `true`, any(after)
	if among != nil {
		scope, told, keys = `issue.key = any($5)`, `told.issue_key = any($5)`, any(among)
	}
	rows, err := q.Query(ctx, `with recursive named as materialized (
			select issue.key, issue.project_key, document.id::text as document, merge.at as merged_at
			from issues issue
			cross join lateral (
				select max(h.merged_at) filter (where h.state = 'merged' and h.read_via is null and lower(h.repo) = lower($2) and h.base_ref = $3) as at
				from pull_request_heads h where h.issue_key = issue.key
			) merge
			cross join lateral (
				select a.id from `+refs.RoleDocumentCandidates("issue.key", role, model.RoleDocumentSlugs[role])+` a
				where a.issue_key = issue.key and `+inboxsql.AliasedVerificationRole+`
					and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)
				order by a.role nulls last limit 1
			) document
			cross join lateral (
				select `+versions.TextOf("v")+` as text from artifact_versions v
				where v.artifact_id = document.id order by v.number desc limit 1
			) newest
			where issue.closed_at is null and `+scope+` and merge.at <= $4
				and strpos(newest.text, 'program="' || $1 || '"') > 0
		), heard as materialized (
			select told.issue_key as key, max(merge.merged_at) as merged_at
			from events told
			join pull_request_heads merge on merge.merge_commit_sha = told.payload->>'commit' and lower(merge.repo) = lower($2)
				and merge.state = 'merged' and merge.base_ref = $3
			where told.type = 'deploy.recorded' and `+told+`
				and told.payload->>'program' = $1 and lower(told.payload->>'repo') = lower($2)
			group by told.issue_key
		), subjects as materialized (
			select named.key, named.project_key, named.document
			from named left join heard on heard.key = named.key
			where heard.merged_at is null or heard.merged_at < named.merged_at
		), `+refs.IssueRepoTerms+`
		select i.key, i.document
		from subjects i `+refs.IssueRepoJoin+`
		where not `+refs.IssueRepoTooDeep+` and lower(`+refs.IssueRepoResolved+`) = lower($2)
		order by i.key
		limit $6`, deploy.Program, deploy.Repo, merge.Branch, merge.At, keys, DeployFanOutBatch)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[waitingIssue])
}

func issuesThatCheck(ctx context.Context, q store.Queryer, candidates []waitingIssue, program string, most int) (issues []string, read int, err error) {
	documents := make([]string, len(candidates))
	for index, candidate := range candidates {
		documents[index] = candidate.Document
	}
	texts, err := versions.NewestTexts(ctx, q, documents)
	if err != nil {
		return nil, 0, err
	}
	for read < len(candidates) && len(issues) < most {
		candidate := candidates[read]
		read++
		tree, err := texts[candidate.Document].Tree()
		if err != nil {
			slog.Warn("dispatch delivery: a Verification document is unreadable, so its issue hears no deploy before its first live result",
				"issue", candidate.Key, "program", program, "error", err)
			continue
		}
		if docs.ChecksProgramLive(tree, program) {
			issues = append(issues, candidate.Key)
		}
	}
	return issues, read, nil
}
