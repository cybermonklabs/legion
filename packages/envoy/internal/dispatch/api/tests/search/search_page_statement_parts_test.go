//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// pageBenchPodCPU reads the processor time of the PostgreSQL container's cgroup, every session and parallel worker
// together, in milliseconds.
func pageBenchPodCPU(database *store.Store) (float64, bool) {
	var text string
	ctx := context.Background()
	if err := database.Pool.QueryRow(ctx, `select pg_read_file('/sys/fs/cgroup/cpu.stat', 0, 4000)`).Scan(&text); err == nil {
		for _, line := range strings.Split(text, "\n") {
			if fields := strings.Fields(line); len(fields) == 2 && fields[0] == "usage_usec" {
				if value, err := strconv.ParseFloat(fields[1], 64); err == nil {
					return value / 1000, true
				}
			}
		}
	}
	if err := database.Pool.QueryRow(ctx, `select pg_read_file('/sys/fs/cgroup/cpuacct/cpuacct.usage', 0, 100)`).Scan(&text); err == nil {
		if value, err := strconv.ParseFloat(strings.TrimSpace(text), 64); err == nil {
			return value / 1e6, true
		}
	}
	return 0, false
}

// pageBenchBackendCPU reads the processor time of the session's own backend in milliseconds, from schedstat where
// the kernel keeps it and else from stat's ticks of 10 ms.
func pageBenchBackendCPU(ctx context.Context, tx pgx.Tx) (float64, bool) {
	var text string
	if err := tx.QueryRow(ctx, `select pg_read_file('/proc/self/schedstat', 0, 200)`).Scan(&text); err == nil {
		if fields := strings.Fields(text); len(fields) >= 1 {
			if value, err := strconv.ParseFloat(fields[0], 64); err == nil {
				return value / 1e6, true
			}
		}
	}
	if err := tx.QueryRow(ctx, `select pg_read_file('/proc/self/stat', 0, 2000)`).Scan(&text); err == nil {
		if end := strings.LastIndex(text, ")"); end >= 0 {
			fields := strings.Fields(text[end+1:])
			if len(fields) > 12 {
				user, errUser := strconv.ParseFloat(fields[11], 64)
				system, errSystem := strconv.ParseFloat(fields[12], 64)
				if errUser == nil && errSystem == nil {
					return (user + system) * 10, true
				}
			}
		}
	}
	return 0, false
}

var pageBenchItemMarker = regexp.MustCompile(`/\* meaning (\w+) (\w+) \*/`)

type pageBenchPart struct {
	name, kind string
	statement  pageBenchStatement
	before     []pageBenchStatement
}

// pageBenchParts names the statements of one search that a part of the cost split stands for: the keyword read, each
// meaning item of a batch with the settings its batch sent before it, and the page. rest adds up the recorded times
// of the other statements, batches left out.
func pageBenchParts(statements []pageBenchStatement) (parts []pageBenchPart, rest float64) {
	for index, statement := range statements {
		inBatch := strings.HasPrefix(statement.sql, "/* in batch */ ")
		switch {
		case inBatch && pageBenchItemMarker.MatchString(statement.sql):
			found := pageBenchItemMarker.FindStringSubmatch(statement.sql)
			part := pageBenchPart{name: found[1], kind: found[2], statement: statement}
			part.statement.sql = strings.TrimPrefix(statement.sql, "/* in batch */ ")
			for back := index - 1; back >= 0; back-- {
				earlier := statements[back]
				if earlier.conn != statement.conn {
					continue
				}
				if earlier.sql == "/* batch */" {
					break
				}
				sql := strings.TrimPrefix(earlier.sql, "/* in batch */ ")
				if strings.Contains(sql, "set_config(") && !strings.Contains(sql, "pg_advisory") {
					part.before = append([]pageBenchStatement{{sql: sql, args: earlier.args}}, part.before...)
				}
			}
			parts = append(parts, part)
		case inBatch || statement.sql == "/* batch */":
		case strings.Contains(statement.sql, "bm25_probe as materialized"):
			parts = append(parts, pageBenchPart{name: "keyword", kind: "all", statement: statement})
		case strings.Contains(statement.sql, "fused_lists as ("):
			parts = append(parts, pageBenchPart{name: "page", kind: "all", statement: statement})
		default:
			rest += statement.took
		}
	}
	return parts, rest
}

// logPageBenchParts replays each part of one search alone, runs times, in a transaction of the kind and with the
// settings that the search sent, and prints the median of its time, its backend's processor time and the
// PostgreSQL container's processor time.
func logPageBenchParts(t *testing.T, database *store.Store, kinds, form, class string, statements []pageBenchStatement, runs int) {
	t.Helper()
	parts, rest := pageBenchParts(statements)
	t.Logf("PARTREST kinds=%s form=%s class=%s other_statements_recorded_ms=%.1f", kinds, form, class, rest)
	for _, part := range parts {
		var walls, backends, pods []float64
		rows := 0
		search := ""
		var failure error
		for range runs {
			wall, backend, pod, count, ef, err := replayPageBenchPart(database, part)
			if err != nil {
				failure = err
				break
			}
			walls, rows, search = append(walls, wall), count, ef
			if backend >= 0 {
				backends = append(backends, backend)
			}
			if pod >= 0 {
				pods = append(pods, pod)
			}
		}
		if failure != nil {
			t.Logf("PART kinds=%s form=%s class=%s part=%s kind=%s error %v", kinds, form, class, part.name, part.kind, failure)
			continue
		}
		t.Logf("PART kinds=%s form=%s class=%s part=%s kind=%s wall_median_ms=%.2f backend_cpu_median_ms=%.2f pod_cpu_median_ms=%.2f wall_p95_ms=%.2f runs=%d rows=%d recorded_ms=%.2f ef_search=%s",
			kinds, form, class, part.name, part.kind, pageBenchPercentile(walls, 0.5), pageBenchPercentile(backends, 0.5), pageBenchPercentile(pods, 0.5),
			pageBenchPercentile(walls, 0.95), len(walls), rows, part.statement.took, search)
	}
}

func replayPageBenchPart(database *store.Store, part pageBenchPart) (wall, backend, pod float64, count int, search string, err error) {
	ctx := context.Background()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, 0, 0, 0, "", fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range replayedSettings(part.statement.settings) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return 0, 0, 0, 0, "", fmt.Errorf("send the recorded settings: %w", err)
		}
	}
	for _, earlier := range part.before {
		if _, err := tx.Exec(ctx, earlier.sql, earlier.args...); err != nil {
			return 0, 0, 0, 0, "", fmt.Errorf("send the batch's settings: %w", pageBenchFailure(err))
		}
	}
	if _, err := tx.Exec(ctx, "set local statement_timeout = '120s'"); err != nil {
		return 0, 0, 0, 0, "", err
	}
	if err := tx.QueryRow(ctx, `select coalesce(current_setting('hnsw.ef_search', true), '')`).Scan(&search); err != nil {
		return 0, 0, 0, 0, "", err
	}
	backendBefore, backendOK := pageBenchBackendCPU(ctx, tx)
	podBefore, podOK := pageBenchPodCPU(database)
	started := time.Now()
	rows, err := tx.Query(ctx, part.statement.sql, part.statement.args...)
	if err != nil {
		return 0, 0, 0, 0, "", pageBenchFailure(err)
	}
	for rows.Next() {
		count++
		values, err := rows.Values()
		if err != nil {
			continue
		}
		for _, value := range values {
			var elements []json.RawMessage
			switch text := value.(type) {
			case string:
				if json.Unmarshal([]byte(text), &elements) == nil {
					count += len(elements) - 1
				}
			case []byte:
				if json.Unmarshal(text, &elements) == nil {
					count += len(elements) - 1
				}
			case []any:
				count += len(text) - 1
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, 0, 0, "", pageBenchFailure(err)
	}
	wall = pageBenchMS(time.Since(started))
	backend, pod = -1, -1
	if backendAfter, ok := pageBenchBackendCPU(ctx, tx); ok && backendOK {
		backend = backendAfter - backendBefore
	}
	if podAfter, ok := pageBenchPodCPU(database); ok && podOK {
		pod = podAfter - podBefore
	}
	return wall, backend, pod, count, search, nil
}
