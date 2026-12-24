package docs

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func VerifyTaskRunStartsSample(ctx context.Context, pool *store.Pool) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("begin task run start comparison: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	rows, err := tx.Query(ctx, `
		with histories as (
			select v.artifact_id, count(*) as versions
			from artifact_versions v join artifacts a on a.id = v.artifact_id
			where a.kind = 'doc' group by v.artifact_id
		), longest as (
			select artifact_id from histories order by versions desc, artifact_id limit 2
		), sampled as (
			select artifact_id from histories
			where artifact_id not in (select artifact_id from longest)
			order by hashtextextended(artifact_id::text, 0), artifact_id limit 8
		)
		select artifact_id::text from longest union all select artifact_id::text from sampled`)
	if err != nil {
		return fmt.Errorf("sample document histories: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read sampled document IDs: %w", err)
	}
	var total taskRunComparison
	for _, id := range ids {
		compared, err := compareDocumentTaskRunStarts(ctx, tx, id)
		if err != nil {
			return err
		}
		slog.Info("dispatch: compared document task run starts", "artifact", id,
			"versions", compared.versions, "tasks", compared.tasks, "mismatches", compared.mismatches)
		total.versions += compared.versions
		total.tasks += compared.tasks
		total.mismatches += compared.mismatches
	}
	if total.mismatches != 0 {
		return fmt.Errorf("task run start comparison found %d mismatches across %d versions", total.mismatches, total.versions)
	}
	slog.Info("dispatch: finished task run start comparison", "documents", len(ids), "versions", total.versions, "tasks", total.tasks)
	return nil
}

type taskRunComparison struct{ versions, tasks, mismatches int }

type taskRunCheckVersion struct {
	number   int
	document bool
	tasks    []string
	stored   map[string]int
}

func compareDocumentTaskRunStarts(ctx context.Context, q store.Queryer, artifactID string) (taskRunComparison, error) {
	var history []taskRunCheckVersion
	memberships := make(map[string][]int)
	for after := 0; ; {
		const batchSize = 128
		rows, err := q.Query(ctx, `
			select v.number, `+versions.TextOf("v")+`, coalesce(f.schema_version, 0), f.task_run_starts
			from artifact_versions v left join public.artifact_version_forms f on f.version_id = v.id
			where v.artifact_id = $1 and v.number > $2 order by v.number limit $3`, artifactID, after, batchSize)
		if err != nil {
			return taskRunComparison{}, fmt.Errorf("read document %s after version %d: %w", artifactID, after, err)
		}
		var number, schemaVersion int
		var markdown *string
		var stored map[string]int
		tag, err := pgx.ForEachRow(rows, []any{&number, &markdown, &schemaVersion, &stored}, func() error {
			version := taskRunCheckVersion{number: number, document: markdown != nil, stored: stored}
			stored = nil
			if markdown != nil {
				source := versions.Stored{Number: number, Text: *markdown, SchemaVersion: schemaVersion}
				if err := source.Admit(); err != nil {
					return fmt.Errorf("cannot admit document %s version %d at schema version %d", artifactID, number, schemaVersion)
				}
				blocks, err := pmdoc.VersionSource(*markdown)
				if err != nil {
					return fmt.Errorf("cannot parse stored blocks for document %s version %d", artifactID, number)
				}
				for _, block := range blocks {
					if block.Type != planTaskBlockType || block.SavedID == "" {
						continue
					}
					held := memberships[block.SavedID]
					if len(held) != 0 && held[len(held)-1] == number {
						continue
					}
					memberships[block.SavedID] = append(held, number)
					version.tasks = append(version.tasks, block.SavedID)
				}
			}
			history = append(history, version)
			after = number
			return nil
		})
		if err != nil {
			return taskRunComparison{}, fmt.Errorf("compare document %s after version %d: %w", artifactID, after, err)
		}
		if tag.RowsAffected() < batchSize {
			break
		}
	}
	result := taskRunComparison{versions: len(history)}
	for _, version := range history {
		result.tasks += len(version.tasks)
		if version.document && version.stored == nil && len(version.tasks) == 0 {
			slog.Error("dispatch: missing task run starts", "artifact", artifactID, "version", version.number)
			result.mismatches++
		}
		for _, id := range version.tasks {
			want := consecutiveTaskStart(memberships[id], version.number)
			if got := version.stored[id]; got != want {
				logTaskRunMismatch(artifactID, version.number, id, got, want)
				result.mismatches++
			}
		}
		for id, got := range version.stored {
			if _, found := slices.BinarySearch(memberships[id], version.number); !found {
				logTaskRunMismatch(artifactID, version.number, id, got, 0)
				result.mismatches++
			}
		}
	}
	return result, nil
}

func consecutiveTaskStart(membership []int, number int) int {
	end, _ := slices.BinarySearch(membership, number)
	offset := number - end
	first := sort.Search(end, func(i int) bool { return membership[i]-i == offset })
	return membership[first]
}

func logTaskRunMismatch(artifactID string, number int, task string, got, want int) {
	slog.Error("dispatch: task run start differs from document history", "artifact", artifactID,
		"version", number, "task", task, "stored_start", got, "expected_start", want)
}
