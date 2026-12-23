package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// copyAgeBandCutoffs are the upper day bounds for issue age bands relative to the clone's
// recovery point; 0 is the open-ended oldest band.
var copyAgeBandCutoffs = []int{1, 7, 30, 90, 365, 0}

// copySearchWindowKinds are the window kinds GET /api/v1/search/coverage counts from rows of
// embeddings. The load test's module note does not admit dispatch-embedqueue to its non-test
// code, so the list is written here and a test holds it to embedqueue.WindowCoverageKinds.
var copySearchWindowKinds = []string{"document_block", "comment_block", "message_block", "ask_part"}

// copySearchCoverageKinds are the kinds GET /api/v1/search/coverage counts: issues, which the
// census counts from issues, and the window kinds.
var copySearchCoverageKinds = append([]string{"issue"}, copySearchWindowKinds...)

// runCopyCensus reads every count, distribution, 30-day event breakdown, search coverage window
// count, and named-day write_targets from pool by SQL, BEFORE any mutation or migration runs, at
// recoveryPoint, the source's snapshot (readCopySource).
func runCopyCensus(ctx context.Context, pool *store.Pool, recoveryPoint, writeTargetsFrom, writeTargetsTo time.Time, targetInfo copyTargetInfo) (*copyRecord, error) {
	recoveryPoint = recoveryPoint.UTC()
	if writeTargetsTo.IsZero() && writeTargetsFrom.IsZero() {
		writeTargetsTo = recoveryPoint
		writeTargetsFrom = recoveryPoint.Add(-24 * time.Hour)
	} else {
		writeTargetsFrom = writeTargetsFrom.UTC()
		writeTargetsTo = writeTargetsTo.UTC()
	}

	kinds, err := countCopyKinds(ctx, pool)
	if err != nil {
		return nil, err
	}
	byProjStatus, err := countIssuesByProjectStatus(ctx, pool)
	if err != nil {
		return nil, err
	}
	eventsByTypeHour, err := countEventsByTypeHour(ctx, pool, recoveryPoint.Add(-30*24*time.Hour), recoveryPoint)
	if err != nil {
		return nil, err
	}
	searchWindows, err := countSearchWindows(ctx, pool)
	if err != nil {
		return nil, err
	}
	dists, err := measureSizeDistributions(ctx, pool, recoveryPoint)
	if err != nil {
		return nil, err
	}
	writeTargets, err := countWriteTargets(ctx, pool, writeTargetsFrom, writeTargetsTo)
	if err != nil {
		return nil, err
	}

	var dbBytes int64
	if err := pool.QueryRow(ctx, `select pg_database_size(current_database())::bigint`).Scan(&dbBytes); err != nil {
		return nil, fmt.Errorf("census pg_database_size: %w", err)
	}

	rec := &copyRecord{
		Schema:    copySchema,
		StartedAt: time.Now().UTC(),
		Clone: copyClone{
			Instance:        targetInfo.Instance,
			RecoveryPoint:   recoveryPoint,
			Tier:            targetInfo.Tier,
			PostgresVersion: targetInfo.PostgresVersion,
		},
		KeyRule: copyKeyRule,
		IDRule:  copyIDRule,
		Kinds:   kinds,
		Census: copyCensus{
			IssuesByProjectStatus: byProjStatus,
			EventsByTypeHour:      eventsByTypeHour,
			SearchWindows:         searchWindows,
			Sizes: copySizes{
				Clone: dists,
			},
		},
		WriteTargets: writeTargets,
		Disk: copyDisk{
			DatabaseBytes: dbBytes,
		},
	}
	return rec, nil
}

func countCopyKinds(ctx context.Context, pool *store.Pool) ([]copyKindCount, error) {
	tables := []string{
		copyKindIssues,
		copyKindDocuments,
		copyKindDocumentVersions,
		copyKindComments,
		copyKindEvents,
		copyKindAsks,
		copyKindResults,
		copyKindSessionTitles,
		copyKindSessionOwners,
		copyKindWorkflowNodes,
		copyKindWorkflowTuples,
	}
	out := make([]copyKindCount, 0, len(tables))
	for _, tbl := range tables {
		var n int64
		if err := pool.QueryRow(ctx, `select count(*)::bigint from `+tbl).Scan(&n); err != nil {
			return nil, fmt.Errorf("census count %s: %w", tbl, err)
		}
		out = append(out, copyKindCount{Kind: tbl, Clone: n})
	}
	return out, nil
}

func countIssuesByProjectStatus(ctx context.Context, pool *store.Pool) ([]copyProjectStatusCount, error) {
	rows, err := pool.Query(ctx, `
		select project_key, status, count(*)::bigint
		from issues
		group by project_key, status
		order by project_key, status
	`)
	if err != nil {
		return nil, fmt.Errorf("census issues by project and status: %w", err)
	}
	defer rows.Close()
	var out []copyProjectStatusCount
	for rows.Next() {
		var r copyProjectStatusCount
		if err := rows.Scan(&r.Project, &r.Status, &r.Clone); err != nil {
			return nil, fmt.Errorf("scan issues by project and status: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func countEventsByTypeHour(ctx context.Context, pool *store.Pool, from, to time.Time) ([]copyEventTypeHour, error) {
	rows, err := pool.Query(ctx, `
		select type, (date_trunc('hour', created_at at time zone 'UTC') at time zone 'UTC') as hour, count(*)::bigint
		from events
		where created_at >= $1 and created_at <= $2
		group by type, hour
		order by hour, type
	`, from.UTC(), to.UTC())
	if err != nil {
		return nil, fmt.Errorf("census events by type and UTC hour: %w", err)
	}
	defer rows.Close()
	var out []copyEventTypeHour
	for rows.Next() {
		var r copyEventTypeHour
		if err := rows.Scan(&r.Type, &r.Hour, &r.Count); err != nil {
			return nil, fmt.Errorf("scan events by type and UTC hour: %w", err)
		}
		r.Hour = r.Hour.UTC()
		out = append(out, r)
	}
	return out, rows.Err()
}

// countSearchWindows counts searchable items per kind using the exact predicates of
// GET /api/v1/search/coverage (embedqueue/coverage.go): issues with non-whitespace
// issue_embedding_text(title, issue_embedding_spec(key)), and embeddings rows of the window kinds
// (copySearchWindowKinds) with non-whitespace text_snapshot.
func countSearchWindows(ctx context.Context, pool *store.Pool) ([]copyKindCount, error) {
	counts := map[string]int64{}

	var issueItems int64
	if err := pool.QueryRow(ctx, `
		select count(*)::bigint
		from issues i
		where issue_embedding_text(i.title, issue_embedding_spec(i.key)) ~ '[^[:space:]]'
	`).Scan(&issueItems); err != nil {
		return nil, fmt.Errorf("census search coverage issues: %w", err)
	}
	counts["issue"] = issueItems

	rows, err := pool.Query(ctx, `
		select kind, count(*)::bigint
		from embeddings
		where kind = any($1::text[])
		  and text_snapshot ~ '[^[:space:]]'
		group by kind
	`, copySearchWindowKinds)
	if err != nil {
		return nil, fmt.Errorf("census search coverage windows: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind string
		var n int64
		if err := rows.Scan(&kind, &n); err != nil {
			return nil, fmt.Errorf("scan search coverage window: %w", err)
		}
		counts[kind] = n
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]copyKindCount, 0, len(copySearchCoverageKinds))
	for _, kind := range copySearchCoverageKinds {
		out = append(out, copyKindCount{Kind: kind, Clone: counts[kind]})
	}
	return out, nil
}

// scanDistribution reads valueSQL's v: its count and its quantiles, each the nearest-rank value of
// the set (percentile_disc). A copy holds each clone value m times, and a nearest rank lands on the
// same value of the set at any m, where percentile_cont's rank q(n-1) moves toward the top as n
// grows: with one issue far above the rest, a faithful copy's p99 is far above its clone's.
func scanDistribution(ctx context.Context, pool *store.Pool, label, valueSQL string, args ...any) (copyDistribution, error) {
	q := `
		with vals as (` + valueSQL + `)
		select
			count(*)::bigint,
			coalesce(percentile_disc(0.50) within group (order by v), 0)::float8,
			coalesce(percentile_disc(0.90) within group (order by v), 0)::float8,
			coalesce(percentile_disc(0.95) within group (order by v), 0)::float8,
			coalesce(percentile_disc(0.99) within group (order by v), 0)::float8,
			coalesce(max(v), 0)::float8
		from vals
	`
	var d copyDistribution
	if err := pool.QueryRow(ctx, q, args...).Scan(&d.Count, &d.P50, &d.P90, &d.P95, &d.P99, &d.Max); err != nil {
		return copyDistribution{}, fmt.Errorf("census distribution %s: %w", label, err)
	}
	return d, nil
}

// measureSizeDistributions reads the census's size distributions. A version's bytes are its
// text's (versions.Form.DocumentSizeOf), read in form, the database's (versionForm): the census
// reads the clone before the copy migrates it.
func measureSizeDistributions(ctx context.Context, pool *store.Pool, recoveryPoint time.Time) (copySizeDistributions, error) {
	form, err := versionForm(ctx, pool)
	if err != nil {
		return copySizeDistributions{}, fmt.Errorf("census version form: %w", err)
	}
	// Bytes per issue: title + the text of the latest version of each issue artifact + comments + asks + messages.
	issueBytes, err := scanDistribution(ctx, pool, "issue_bytes", `
		with latest_docs as (
			select distinct on (v.artifact_id)
				a.issue_key,
				coalesce(`+form.DocumentSizeOf("v")+`, 0)::bigint as bytes
			from artifact_versions v
			join artifacts a on a.id = v.artifact_id
			where a.issue_key is not null
			order by v.artifact_id, v.number desc
		),
		doc_sum as (
			select issue_key, sum(bytes)::bigint as bytes from latest_docs group by issue_key
		),
		comment_sum as (
			select issue_key, sum(octet_length(coalesce(body, '')))::bigint as bytes
			from comments
			where issue_key is not null
			group by issue_key
		),
		ask_sum as (
			select issue_key, sum(octet_length(coalesce(question, '')))::bigint as bytes
			from asks
			where issue_key is not null
			group by issue_key
		),
		msg_sum as (
			select issue_key, sum(octet_length(coalesce(body, '')))::bigint as bytes
			from messages
			where issue_key is not null
			group by issue_key
		)
		select (
			octet_length(coalesce(i.title, ''))::bigint
			+ coalesce(d.bytes, 0)
			+ coalesce(c.bytes, 0)
			+ coalesce(k.bytes, 0)
			+ coalesce(m.bytes, 0)
		)::float8 as v
		from issues i
		left join doc_sum d on d.issue_key = i.key
		left join comment_sum c on c.issue_key = i.key
		left join ask_sum k on k.issue_key = i.key
		left join msg_sum m on m.issue_key = i.key
	`)
	if err != nil {
		return copySizeDistributions{}, err
	}

	versionsPerDoc, err := scanDistribution(ctx, pool, "versions_per_document", `
		select count(v.id)::float8 as v
		from artifacts a
		left join artifact_versions v on v.artifact_id = a.id
		group by a.id
	`)
	if err != nil {
		return copySizeDistributions{}, err
	}

	backlinksPerIssue, err := scanDistribution(ctx, pool, "backlinks_per_issue", `
		with incoming as (
			select to_id as issue_key, count(*)::bigint as n
			from refs
			where to_kind = 'issue'
			group by to_id
		)
		select coalesce(inc.n, 0)::float8 as v
		from issues i
		left join incoming inc on inc.issue_key = i.key
	`)
	if err != nil {
		return copySizeDistributions{}, err
	}

	ageBands, err := measureIssueAgeBands(ctx, pool, recoveryPoint)
	if err != nil {
		return copySizeDistributions{}, err
	}

	return copySizeDistributions{
		IssueBytes:          issueBytes,
		VersionsPerDocument: versionsPerDoc,
		BacklinksPerIssue:   backlinksPerIssue,
		AgeBands:            ageBands,
	}, nil
}

func measureIssueAgeBands(ctx context.Context, pool *store.Pool, recoveryPoint time.Time) ([]copyAgeBand, error) {
	rows, err := pool.Query(ctx, `select created_at from issues`)
	if err != nil {
		return nil, fmt.Errorf("census issue created_at for age bands: %w", err)
	}
	defer rows.Close()

	bands := make([]copyAgeBand, len(copyAgeBandCutoffs))
	for i, cutoff := range copyAgeBandCutoffs {
		bands[i] = copyAgeBand{BelowDays: cutoff}
	}
	for rows.Next() {
		var createdAt time.Time
		if err := rows.Scan(&createdAt); err != nil {
			return nil, fmt.Errorf("scan issue created_at: %w", err)
		}
		ageDays := recoveryPoint.Sub(createdAt.UTC()).Hours() / 24.0
		if ageDays < 0 {
			ageDays = 0
		}
		placed := false
		for i := range bands {
			if bands[i].BelowDays > 0 && ageDays < float64(bands[i].BelowDays) {
				bands[i].Count++
				placed = true
				break
			}
		}
		if !placed {
			bands[len(bands)-1].Count++
		}
	}
	return bands, rows.Err()
}

// countWriteTargets counts the named day's events [from, to) by event type and by the project
// resolved through Dispatch's own owner join coalesce(e.project_key, i.project_key, ar.project_key)
// (internal/dispatch/api's eventSelect).
func countWriteTargets(ctx context.Context, pool *store.Pool, from, to time.Time) (copyWriteTargets, error) {
	rows, err := pool.Query(ctx, `
		select e.type,
		       coalesce(e.project_key, i.project_key, ar.project_key, '') as project,
		       count(*)::bigint
		from events e
		left join issues i on i.key = e.issue_key
		left join artifacts ar on ar.id = e.artifact_id
		where e.created_at >= $1 and e.created_at < $2
		  and coalesce(e.project_key, i.project_key, ar.project_key, '') <> ''
		group by e.type, project
		order by e.type, project
	`, from.UTC(), to.UTC())
	if err != nil {
		return copyWriteTargets{}, fmt.Errorf("census write_targets: %w", err)
	}
	defer rows.Close()
	out := copyWriteTargets{
		From:    from.UTC(),
		To:      to.UTC(),
		Targets: []copyWriteTarget{},
	}
	for rows.Next() {
		var r copyWriteTarget
		if err := rows.Scan(&r.EventType, &r.Project, &r.Count); err != nil {
			return copyWriteTargets{}, fmt.Errorf("scan write_target: %w", err)
		}
		out.Targets = append(out.Targets, r)
	}
	return out, rows.Err()
}

// censusMarkdownFilename returns census-<recovery point>.md with a filename-safe UTC timestamp.
func censusMarkdownFilename(recoveryPoint time.Time) string {
	return "census-" + recoveryPoint.UTC().Format("2006-01-02T15-04-05Z") + ".md"
}

// renderCensusMarkdown formats the clone census into Markdown for census-<recovery point>.md.
func renderCensusMarkdown(rec *copyRecord) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Dispatch Clone Census (%s)\n\n", rec.Clone.RecoveryPoint.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "- **Instance:** `%s`\n", rec.Clone.Instance)
	fmt.Fprintf(&b, "- **Tier:** `%s`\n", rec.Clone.Tier)
	fmt.Fprintf(&b, "- **Postgres:** `%s`\n", rec.Clone.PostgresVersion)
	fmt.Fprintf(&b, "- **Database size:** %d bytes\n\n", rec.Disk.DatabaseBytes)

	b.WriteString("## Item Counts (R1)\n\n")
	b.WriteString("| Kind | Clone |\n| --- | ---: |\n")
	for _, k := range rec.Kinds {
		fmt.Fprintf(&b, "| `%s` | %d |\n", k.Kind, k.Clone)
	}

	b.WriteString("\n## Issues by Project and Status\n\n")
	b.WriteString("| Project | Status | Clone |\n| --- | --- | ---: |\n")
	for _, ps := range rec.Census.IssuesByProjectStatus {
		fmt.Fprintf(&b, "| `%s` | `%s` | %d |\n", ps.Project, ps.Status, ps.Clone)
	}

	b.WriteString("\n## Search Windows (Search Coverage)\n\n")
	b.WriteString("| Kind | Items |\n| --- | ---: |\n")
	for _, sw := range rec.Census.SearchWindows {
		fmt.Fprintf(&b, "| `%s` | %d |\n", sw.Kind, sw.Clone)
	}

	b.WriteString("\n## Size Distributions\n\n")
	b.WriteString("| Distribution | Count | p50 | p90 | p95 | p99 | Max |\n| --- | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	writeDist := func(name string, d copyDistribution) {
		fmt.Fprintf(&b, "| %s | %d | %.1f | %.1f | %.1f | %.1f | %.1f |\n", name, d.Count, d.P50, d.P90, d.P95, d.P99, d.Max)
	}
	writeDist("Issue bytes", rec.Census.Sizes.Clone.IssueBytes)
	writeDist("Versions per document", rec.Census.Sizes.Clone.VersionsPerDocument)
	writeDist("Backlinks per issue", rec.Census.Sizes.Clone.BacklinksPerIssue)

	b.WriteString("\n## Issue Age Bands (at Recovery Point)\n\n")
	b.WriteString("| Band | Issues |\n| --- | ---: |\n")
	prev := 0
	for _, band := range rec.Census.Sizes.Clone.AgeBands {
		if band.BelowDays > 0 {
			fmt.Fprintf(&b, "| %d–%d days | %d |\n", prev, band.BelowDays, band.Count)
			prev = band.BelowDays
		} else {
			fmt.Fprintf(&b, "| >= %d days | %d |\n", prev, band.Count)
		}
	}

	b.WriteString("\n## Write Targets\n\n")
	fmt.Fprintf(&b, "Window: `%s` to `%s` (half-open).\n\n",
		rec.WriteTargets.From.UTC().Format(time.RFC3339),
		rec.WriteTargets.To.UTC().Format(time.RFC3339))
	b.WriteString("| Event Type | Project | Count |\n| --- | --- | ---: |\n")
	for _, wt := range rec.WriteTargets.Targets {
		fmt.Fprintf(&b, "| `%s` | `%s` | %d |\n", wt.EventType, wt.Project, wt.Count)
	}

	b.WriteString("\n## Events by Type (Last 30 Days)\n\n")
	totalsByType := map[string]int64{}
	var types []string
	for _, row := range rec.Census.EventsByTypeHour {
		if _, seen := totalsByType[row.Type]; !seen {
			types = append(types, row.Type)
		}
		totalsByType[row.Type] += row.Count
	}
	b.WriteString("| Event Type | Events (30d) |\n| --- | ---: |\n")
	for _, typ := range types {
		fmt.Fprintf(&b, "| `%s` | %d |\n", typ, totalsByType[typ])
	}
	return b.String()
}

func writeCensusMarkdownFile(outDir string, rec *copyRecord) (string, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", fmt.Errorf("create output dir %s: %w", outDir, err)
	}
	path := filepath.Join(outDir, censusMarkdownFilename(rec.Clone.RecoveryPoint))
	if err := os.WriteFile(path, []byte(renderCensusMarkdown(rec)), 0o644); err != nil {
		return "", fmt.Errorf("write %s: %w", path, err)
	}
	return path, nil
}
