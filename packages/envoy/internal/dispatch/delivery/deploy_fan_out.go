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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const DeployFanOutBatch = 50

const DeployFanOutScan = time.Minute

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

func FanOutDeploys(ctx context.Context, pool *store.Pool, broker *events.Broker) (int, error) {
	ctx = store.WithBackgroundPass(ctx)
	total := 0
	for {
		appended, worked, err := fanOutBatch(ctx, pool, broker)
		total += appended
		if err != nil || !worked {
			return total, err
		}
	}
}

func fanOutBatch(ctx context.Context, pool *store.Pool, broker *events.Broker) (appended int, worked bool, err error) {
	var (
		deploy     model.Deploy
		merge      deployedMerge
		candidates []liveCheckIssue
		issues     []string
		limit      int
		recorded   []model.Event
	)
	err = pool.InBackground(ctx, store.BackgroundStep{
		Name: "deploy-fan-out",
		Opening: func(ctx context.Context, tx pgx.Tx, most int) error {
			limit = DeployFanOutBatch
			if most > 0 {
				limit = min(limit, most)
			}
			worked = false
			var cursor *string
			var err error
			deploy, err = scanDeploy(tx.QueryRow(ctx, `select `+deployColumns+`, fan_out_cursor from deploys
				where fanned_out_at is null order by id limit 1 for no key update skip locked`), &cursor)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			worked = true
			after := ""
			if cursor != nil {
				after = *cursor
			}
			if merge, err = readDeployedMerge(ctx, tx, deploy.Repo, deploy.Commit); err != nil {
				return err
			}
			if candidates, err = liveCheckIssues(ctx, tx, deploy, merge, after, limit); err != nil {
				return err
			}
			if issues, err = issuesThatCheck(ctx, tx, candidates, deploy.Program); err != nil {
				return err
			}
			owners := make([]store.Owner, len(issues))
			for index, issue := range issues {
				owners[index] = store.IssueOwner(issue)
			}
			return store.LockOwners(ctx, tx, owners...)
		},
		Work: func(ctx context.Context, tx pgx.Tx) error {
			if !worked {
				return nil
			}
			for index := range issues {
				event, err := broker.Append(ctx, tx, model.DeployRecorded.New(model.Event{IssueKey: &issues[index]}, deploy.RecordedBy, model.DeployRecordedEventPayload{
					Repo: deploy.Repo, Program: deploy.Program, Commit: deploy.Commit,
					DeployedAt: deploy.DeployedAt, Source: deploy.Source,
				}))
				if err != nil {
					return err
				}
				recorded = append(recorded, event)
			}
			if len(candidates) < limit {
				_, err := tx.Exec(ctx, `update deploys set fanned_out_at = now(), fan_out_cursor = null where id = $1`, deploy.ID)
				return err
			}
			_, err := tx.Exec(ctx, `update deploys set fan_out_cursor = $2 where id = $1`, deploy.ID, candidates[len(candidates)-1].Key)
			return err
		},
	})
	if err != nil {
		return 0, false, err
	}
	broker.Publish(recorded...)
	if worked && len(candidates) < limit && merge.At == nil {
		slog.Info("dispatch delivery: a deploy's commit is no stored merge, so no issue that waits for its first live result hears it",
			"repo", deploy.Repo, "program", deploy.Program, "commit", deploy.Commit)
	}
	return len(recorded), worked, nil
}

type deployedMerge struct {
	Branch *string
	At     *time.Time
}

func readDeployedMerge(ctx context.Context, q store.Queryer, repo, commit string) (deployedMerge, error) {
	var merge deployedMerge
	err := q.QueryRow(ctx, `select base_ref, merged_at from pull_request_heads
		where lower(repo) = lower($1) and merge_commit_sha = $2 and state = 'merged' and merged_at is not null
		order by merged_at desc limit 1`, repo, commit).Scan(&merge.Branch, &merge.At)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return deployedMerge{}, fmt.Errorf("read the merge that commit %s of %s is: %w", commit, repo, err)
	}
	return merge, nil
}

type liveCheckIssue struct {
	Key             string
	WaitingDocument *string
}

func liveCheckIssues(ctx context.Context, q store.Queryer, deploy model.Deploy, merge deployedMerge, after string, limit int) ([]liveCheckIssue, error) {
	rows, err := q.Query(ctx, `with recursive decided as (
			select distinct candidate.issue_key as key
			from check_results r
			cross join lateral (values (r.issue_key), (r.check_issue_key)) candidate(issue_key)
			join issues issue on issue.key = candidate.issue_key and issue.closed_at is null and issue.key > $3
			where r.check_subject in ('production', 'graph')
				and (r.check_program = $1 or r.check_program = '')
				and not exists (select 1 from check_result_retractions x where x.result_id = r.id)
		), named as materialized (
			select issue.key, document.id::text as document, merge.at as merged_at
			from artifacts document
			join issues issue on issue.key = document.issue_key and issue.closed_at is null and issue.key > $3
			cross join lateral (
				select max(h.merged_at) filter (where h.state = 'merged' and lower(h.repo) = lower($2) and h.base_ref = $5) as at
				from pull_request_heads h where h.issue_key = issue.key
			) merge
			cross join lateral (
				select `+versions.TextOf("v")+` as text from artifact_versions v
				where v.artifact_id = document.id order by v.number desc limit 1
			) newest
			where document.role = '`+model.ArtifactRoleVerification+`' and merge.at <= $6
				and strpos(newest.text, 'program="' || $1 || '"') > 0
				and not exists (select 1 from artifact_deletions d where d.artifact_id = document.id and d.deleted_at is not null)
				and not exists (select 1 from decided where decided.key = issue.key)
		), subjects as (
			select key, null as waiting_document from decided
			union all
			select key, document from named
			where (select true from events told
				where told.issue_key = named.key and told.type = 'deploy.recorded' and told.created_at > named.merged_at
					and told.payload->>'program' = $1 and lower(told.payload->>'repo') = lower($2)
				limit 1) is null
		), `+refs.IssueRepoTerms+`
		select i.key, subject.waiting_document
		from subjects subject
		join issues i on i.key = subject.key `+refs.IssueRepoJoin+`
		where not `+refs.IssueRepoTooDeep+` and lower(`+refs.IssueRepoResolved+`) = lower($2)
		order by i.key
		limit $4`, deploy.Program, deploy.Repo, after, limit, merge.Branch, merge.At)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[liveCheckIssue])
}

func issuesThatCheck(ctx context.Context, q store.Queryer, candidates []liveCheckIssue, program string) ([]string, error) {
	var documents []string
	for _, candidate := range candidates {
		if candidate.WaitingDocument != nil {
			documents = append(documents, *candidate.WaitingDocument)
		}
	}
	texts, err := versions.NewestTexts(ctx, q, documents)
	if err != nil {
		return nil, err
	}
	var issues []string
	for _, candidate := range candidates {
		if candidate.WaitingDocument != nil {
			names, err := checksProgramLive(texts[*candidate.WaitingDocument], program)
			if err != nil {
				slog.Warn("dispatch delivery: a Verification document is unreadable, so its issue hears no deploy before its first live result",
					"issue", candidate.Key, "program", program, "error", err)
			}
			if !names {
				continue
			}
		}
		issues = append(issues, candidate.Key)
	}
	return issues, nil
}

func checksProgramLive(text versions.Stored, program string) (bool, error) {
	tree, err := text.Tree()
	if err != nil {
		return false, err
	}
	names := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "check" {
			check := docs.CheckBlockOf(node)
			names = names || docs.ReadsTheLiveDeploy(check) && docs.CheckAttributesOfBlock(check).Program == program
		}
		return !names
	})
	return names, nil
}
