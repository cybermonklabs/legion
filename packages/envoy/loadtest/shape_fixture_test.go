package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// shapeTestAdmin is the test Postgres server's admin URL with a connect deadline, skipping the
// test where DISPATCH_TEST_DATABASE_URL names none.
func shapeTestAdmin(t *testing.T) string {
	t.Helper()
	admin := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("DISPATCH_TEST_DATABASE_URL must be set to run this Postgres test")
	}
	return testdb.WithConnectDeadline(t, admin)
}

func at(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// counted is a meaning graph of a count, an index on a partition of meaning_vectors, with its bytes
// and distinct values.
func counted(name string, bytes, distinct int64) hnswIndexCount {
	return hnswIndexCount{Name: name, Meaning: true, Bytes: bytes, Distinct: distinct}
}

// requestLineAt is one Dispatch request line as its slog text handler writes it.
func requestLineAt(at time.Time, method, route string, status int, elapsedMS int64) string {
	return fmt.Sprintf(`time=%s level=INFO msg="dispatch: request" method=%s route=%s path=/x caller_kind=user caller=person-1 status=%d elapsed_ms=%d bytes=10 db_ms=1`,
		at.Format(time.RFC3339Nano), method, route, status, elapsedMS)
}

// The marks a search's request line carries when its answer was degraded, by reason and cause,
// with the statement shape that tells a busy search from an embedder's failure; the today* marks
// are a build's whose lines carry no search_degraded, only the shape and the fallback.
const (
	markMeaningTimeout   = " search_degraded=meaning_timeout"
	markGraphCold        = " search_degraded=meaning_partial search_meaning_partial=graph_cold"
	markGraphMissing     = " search_degraded=meaning_partial search_meaning_partial=graph_missing"
	markReachFailed      = " search_degraded=meaning_partial search_meaning_partial=reach_failed"
	markIndexesBuilding  = " search_degraded=indexes_building"
	markBusy             = " search_shape=keyword-busy search_degraded=embedder_unavailable"
	markEmbedderDegraded = " search_shape=keyword-degraded search_degraded=embedder_unavailable"
	todayBusy            = " search_shape=keyword-busy"
	todayEmbedder        = " search_shape=keyword-degraded"
	todayTimeout         = " search_shape=meaning-every search_fallback=keyword"
)

// searchAnswers are n request lines of the search family a second apart from at, each carrying
// marks ("" for none), every other one the related-issues search.
func searchAnswers(at time.Time, n int, marks string) []string {
	var out []string
	for i := range n {
		method, route := "GET", "/api/v1/search"
		if i%2 == 1 {
			method, route = "POST", "/api/v1/projects/{key}/related"
		}
		out = append(out, requestLineAt(at.Add(time.Duration(i)*time.Second), method, route, 200, 40)+marks)
	}
	return out
}

// restoreTestSeedIssue is the issue whose file artifacts a test seed's parts are.
const restoreTestSeedIssue = "EXAMPLE-639"

// restoreTestSeedWindowTo is the end of a test manifest's replay window, the seed's snapshot.
var restoreTestSeedWindowTo = time.Date(2026, 10, 26, 23, 34, 0, 0, time.UTC)

// restoreTestSeed is a seed the seed restore reads: the replay manifest at manifest naming the
// dump's parts in order, and the source database the dump was taken from.
type restoreTestSeed struct {
	manifest string
	names    []string
	parts    [][]byte
	dump     []byte
	srcDSN   string
}

// writeRestoreTestSeedParts cuts dump's bytes into three parts of unequal size and writes a schema 1
// replay manifest whose seed names them in order, each a file artifact of restoreTestSeedIssue,
// with the dump's SHA-256.
func writeRestoreTestSeedParts(t *testing.T, dump []byte) restoreTestSeed {
	t.Helper()
	cuts := []int{len(dump) / 5, len(dump) / 2}
	seed := restoreTestSeed{parts: [][]byte{dump[:cuts[0]], dump[cuts[0]:cuts[1]], dump[cuts[1]:]}, dump: dump}
	var listed []map[string]any
	for i, p := range seed.parts {
		name := "linux-replay-seed-0114.dump.part0" + string(rune('0'+i))
		seed.names = append(seed.names, name)
		listed = append(listed, map[string]any{"file": name, "slug": strings.ReplaceAll(name, ".", "-"), "version": 1, "bytes": len(p), "sha256": sha256Hex(p)})
	}
	manifest := map[string]any{
		"schema":  1,
		"project": "LINUX",
		"window":  map[string]any{"from": restoreTestSeedWindowTo.Add(-39 * time.Minute).Format(time.RFC3339), "to": restoreTestSeedWindowTo.Format(time.RFC3339)},
		"seed":    map[string]any{"dump_sha256": sha256Hex(dump), "bytes": len(dump), "migration": 114, "parts": listed},
		"bundle":  map[string]any{"tar_zst_sha256": strings.Repeat("b", 64), "parts": []any{}},
	}
	seed.manifest = filepath.Join(t.TempDir(), "replay-2026-10-26.json")
	b, err := json.Marshal(manifest)
	if err == nil {
		err = os.WriteFile(seed.manifest, b, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	return seed
}

// testRestoredSeedSource is the source the seed restore records for a test manifest's seed, its
// build started now: a seed whose snapshot, its replay window's end, is weeks before that start.
func testRestoredSeedSource(t *testing.T) copySource {
	t.Helper()
	seed := writeRestoreTestSeedParts(t, []byte("a seed's dump"))
	m, raw, err := readSeedManifest(seed.manifest)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Truncate(time.Microsecond)
	return seedSource(m, raw, filepath.Base(seed.manifest), restoreTestSeedIssue, start, start.Add(time.Hour))
}
