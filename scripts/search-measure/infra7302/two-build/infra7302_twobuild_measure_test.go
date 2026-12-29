//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// measureBaseVariable names the commit whose build DISPATCH_PREVIOUS_BUILD holds: the pull
// request's merge base with main, which launch.sh resolves and measure.sh builds with
// build-dispatch-build.sh.
const measureBaseVariable = "MEASURE_BASE_COMMIT"

// openMeasureBase opens the base build, failing rather than skipping where an input is missing,
// since a skip measures nothing.
func openMeasureBase(t *testing.T) previousBuild {
	t.Helper()
	commit := os.Getenv(measureBaseVariable)
	if !currentCommitPattern.MatchString(commit) {
		t.Fatalf("could not run: %s=%q names no commit of 40 lower-case hex, and a skip measures nothing", measureBaseVariable, commit)
	}
	if _, set := os.LookupEnv(previousBuildVariable); !set {
		t.Fatalf("could not run: %s is unset, and a skip measures nothing. Build it with packages/envoy/scripts/build-dispatch-build.sh --commit %s --out <dir>, then set %s=<dir>.",
			previousBuildVariable, commit, previousBuildVariable)
	}
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("could not run: %s is unset, and a skip measures nothing. Set it to a disposable test Postgres server.", storetest.DatabaseURLEnv)
	}
	return openPinnedBuild(t, previousBuildVariable, commit, "merge base", measureBaseVariable)
}

// emitMeasurement logs line as one JSON line after prefix, which measure.sh takes from the log.
func emitMeasurement(t *testing.T, prefix string, line map[string]any) {
	t.Helper()
	line["observed_at"] = time.Now().UTC()
	out, err := json.Marshal(line)
	if err != nil {
		t.Fatalf("could not reach the phase %v: encode its line: %v", line["phase"], err)
	}
	t.Logf("%s %s", prefix, out)
}

// searchItemsIndex is one index on search_items as the catalog holds it.
type searchItemsIndex struct {
	Name       string `json:"name"`
	OID        int64  `json:"oid"`
	Definition string `json:"definition"`
	Method     string `json:"method"`
	Valid      bool   `json:"valid"`
	Ready      bool   `json:"ready"`
	Live       bool   `json:"live"`
	OnSearch   bool   `json:"on_search"`
}

const searchItemsIndexesSQL = `
	select c.relname::text, c.oid::bigint, pg_get_indexdef(c.oid), am.amname::text,
	       i.indisvalid, i.indisready, i.indislive,
	       exists (select from unnest(i.indkey::int2[]) as k (attnum)
	                 join pg_attribute a on a.attrelid = i.indrelid and a.attnum = k.attnum
	                where a.attname = 'search')
	  from pg_index i
	  join pg_class c on c.oid = i.indexrelid
	  join pg_am am on am.oid = c.relam
	 where i.indrelid = 'search_items'::regclass
	 order by c.relname`

func readSearchItemsIndexes(t *testing.T, database *store.Store) []searchItemsIndex {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), searchItemsIndexesSQL)
	if err != nil {
		t.Fatalf("could not reach the phase: read the indexes of search_items: %v", err)
	}
	indexes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (searchItemsIndex, error) {
		var index searchItemsIndex
		err := row.Scan(&index.Name, &index.OID, &index.Definition, &index.Method, &index.Valid, &index.Ready, &index.Live, &index.OnSearch)
		return index, err
	})
	if err != nil {
		t.Fatalf("could not reach the phase: read the indexes of search_items: %v", err)
	}
	return indexes
}

// indexBuildActivity names each session that holds the search index build's advisory lock or runs
// a statement that builds or drops an index, so a phase is read only once every build has ended.
func indexBuildActivity(ctx context.Context, database *store.Store) ([]string, error) {
	key := uint64(store.SearchIndexLockKey)
	rows, err := database.Pool.Query(ctx, `
		select format('pid %s holds the search index build lock', l.pid)
		  from pg_locks l
		 where l.locktype = 'advisory' and l.granted and l.classid = $1::bigint::oid and l.objid = $2::bigint::oid and l.objsubid = 1
		union all
		select format('pid %s runs %s', a.pid, left(regexp_replace(a.query, '\s+', ' ', 'g'), 160))
		  from pg_stat_activity a
		 where a.pid <> pg_backend_pid() and a.state <> 'idle'
		   and a.query ~* '^\s*(create|drop|alter)\s+index'`, int64(key>>32), int64(key&0xffffffff))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// awaitNoIndexBuild waits until no session builds an index of the database for quiet in a row.
func awaitNoIndexBuild(t *testing.T, what string, database *store.Store, output fmt.Stringer, quiet time.Duration) {
	t.Helper()
	var calmSince time.Time
	testwait.Until(t, what, func() (withOutput[[]string], bool) {
		active, err := indexBuildActivity(testwait.Context(t), database)
		if err != nil {
			t.Fatalf("could not reach the phase: read the sessions that build an index: %v", err)
		}
		if len(active) > 0 {
			calmSince = time.Time{}
			return readWith(active, output), false
		}
		if calmSince.IsZero() {
			calmSince = time.Now()
		}
		calm := time.Since(calmSince)
		return readWith([]string{fmt.Sprintf("no index build for %s of %s", calm.Round(time.Millisecond), quiet)}, output), calm >= quiet
	})
}

// outputLinesHolding is each line of a process's output that holds one of words.
func outputLinesHolding(output fmt.Stringer, words ...string) []string {
	lines := []string{}
	for line := range strings.Lines(output.String()) {
		for _, word := range words {
			if strings.Contains(line, word) {
				lines = append(lines, strings.TrimRight(line, "\n"))
				break
			}
		}
	}
	return lines
}
