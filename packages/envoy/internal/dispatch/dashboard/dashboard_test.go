package dashboard

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	api.PanicOnMisnamedAbsentForTest()
	os.Exit(storetest.MainEager(m))
}

// page is an index.html as Vite writes it, naming entry as its module script and a stylesheet
// after it, with marker making two pages of one entry differ.
func page(entry, marker string) []byte {
	return []byte(`<!doctype html><html><head><title>Dispatch ` + marker + `</title>` +
		`<script type="module" crossorigin src="` + entry + `"></script>` +
		`<link rel="stylesheet" crossorigin href="/assets/index-styles.css"></head><body><div id="root"></div></body></html>`)
}

// writeDist writes files, by slash-separated path below the dist, into a new dist directory.
func writeDist(t *testing.T, files map[string][]byte) string {
	t.Helper()
	dist := t.TempDir()
	for name, content := range files {
		file := filepath.Join(dist, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dist
}

// captureLogs sends slog's records to a JSON buffer until the test ends.
func captureLogs(t *testing.T) *logtest.Buffer {
	t.Helper()
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
	return &logs
}

// errorRecords is every ERROR record of logs, each by its path attribute.
func errorRecords(t *testing.T, logs *logtest.Buffer) []string {
	t.Helper()
	var paths []string
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var record struct {
			Level string `json:"level"`
			Path  string `json:"path"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Level == "ERROR" {
			paths = append(paths, record.Path)
		}
	}
	return paths
}

// requireAsset fails the test unless the store answers key, asked alone, with want.
func requireAsset(t *testing.T, assets *Store, key string, want []byte) {
	t.Helper()
	answered, got, err := assets.GetAsset(context.Background(), []string{key})
	if err != nil || answered != key || !bytes.Equal(got, want) {
		t.Fatalf("GetAsset(%q) = %q, %d bytes, %v; want the %d bytes published", key, answered, len(got), err, len(want))
	}
}

// requireNoAsset fails the test unless the store holds nothing under key.
func requireNoAsset(t *testing.T, assets *Store, key string) {
	t.Helper()
	if answered, got, err := assets.GetAsset(context.Background(), []string{key}); !errors.Is(err, routes.ErrAssetNotFound) {
		t.Fatalf("GetAsset(%q) = %q, %d bytes, %v; want ErrAssetNotFound", key, answered, len(got), err)
	}
}

func count(t *testing.T, pool *store.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// ageBuildsPastKeepNewest dates every stored build a day back and stores KeepNewest newer ones.
func ageBuildsPastKeepNewest(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `update dashboard_builds set last_started_at = now() - interval '1 day'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into dashboard_builds (build, entry, last_started_at, owner_lock_protocol)
		select 'filler-' || n, '', now() - make_interval(mins => n), $2 from generate_series(1, $1) n`, KeepNewest, store.OwnerLockProtocol); err != nil {
		t.Fatal(err)
	}
}

// A build's every file is stored under the key the router asks for, and read back byte for byte;
// the build is recorded with the entry its page names.
func TestPublishStoresEveryFileOfTheBuild(t *testing.T) {
	pool := storetest.Open(t).Pool
	files := map[string][]byte{
		"index.html":               page("/assets/index-a1.js", "a"),
		"assets/index-a1.js":       []byte("import './lib-a1.js'"),
		"assets/lib-a1.js":         bytes.Repeat([]byte("export const x = 1;\n"), 50_000),
		"assets/index-styles.css":  []byte("body{margin:0}"),
		"assets/fonts/inter.woff2": {0x77, 0x4f, 0x46, 0x32, 0x00, 0xff, 0x00},
		"favicon.svg":              []byte("<svg/>"),
	}
	dist := writeDist(t, files)

	published, err := Publish(context.Background(), pool, dist)
	if err != nil {
		t.Fatal(err)
	}

	build, entry, err := BuildID(dist)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Published{Build: build, Entry: "/assets/index-a1.js", Assets: 4, Written: 4}); published != want || entry != want.Entry {
		t.Fatalf("Publish = %+v (BuildID entry %q), want %+v", published, entry, want)
	}
	// The registry of live server processes records this id for the process serving the dist, and
	// the builds route joins the two on it.
	if registered := routes.DashboardBuild(dist); build != registered || registered == "" {
		t.Errorf("build id %q, want the registry's %q", build, registered)
	}
	assets := NewStore(pool)
	for name, content := range files {
		if strings.HasPrefix(name, "assets/") {
			requireAsset(t, assets, name, content)
		}
	}
	requireNoAsset(t, assets, "index.html")
	requireNoAsset(t, assets, "favicon.svg")
	requireNoAsset(t, assets, "assets/never-built.js")
	var storedEntry string
	if err := pool.QueryRow(context.Background(), `select entry from dashboard_builds where build = $1`, build).Scan(&storedEntry); err != nil {
		t.Fatal(err)
	}
	if storedEntry != "/assets/index-a1.js" {
		t.Errorf("build row: entry %q", storedEntry)
	}
	if n := count(t, pool, `select count(*) from dashboard_build_assets where build = $1`, build); n != 4 {
		t.Errorf("the build links %d assets, want 4", n)
	}
}

func TestPublishWritesNoServerCommitAndKeepsTheColumns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	dist := writeDist(t, map[string][]byte{"index.html": page("/assets/index-new.js", "new")})
	published, err := Publish(ctx, pool, dist)
	if err != nil {
		t.Fatal(err)
	}
	var commit string
	var protocol int
	if err := pool.QueryRow(ctx, `select commit, owner_lock_protocol from dashboard_builds where build = $1`,
		published.Build).Scan(&commit, &protocol); err != nil {
		t.Fatal(err)
	}
	if commit != "" {
		t.Errorf("dashboard_builds.commit = %q, want its empty default", commit)
	}
	if n := count(t, pool, `select count(*) from server_processes`); n != 0 {
		t.Errorf("Publish registered %d server processes", n)
	}
	if _, err := pool.Exec(ctx, `
		insert into dashboard_builds (build, entry, commit, owner_lock_protocol)
		values ('older-build', '/assets/index-old.js', 'older-server-commit', $1)`, store.OwnerLockProtocol); err != nil {
		t.Fatalf("publish through the older columns: %v", err)
	}
}

func TestPublishPassesTheOwnerLockProtocol(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	dist := writeDist(t, map[string][]byte{"index.html": page("/assets/index-new.js", "new")})
	published, err := Publish(ctx, pool, dist)
	if err != nil {
		t.Fatal(err)
	}
	if got := count(t, pool, `select owner_lock_protocol from dashboard_builds where build = $1`, published.Build); got != store.OwnerLockProtocol {
		t.Errorf("owner_lock_protocol = %d, want %d", got, store.OwnerLockProtocol)
	}
}

// A key no text value can hold — invalid UTF-8, as a request for /assets/%ff.js decodes to, or a
// NUL byte — is an asset no build published, never a store failure: Postgres refuses such a
// parameter (SQLSTATE 22021), and the router answers a store failure with a 502 and an ERROR.
func TestGetAssetOfAKeyNoTextCanHoldIsNotFound(t *testing.T) {
	assets := NewStore(storetest.Open(t).Pool)
	requireNoAsset(t, assets, "assets/\xff.js")
	requireNoAsset(t, assets, "assets/foo\x00.js")
}

// A browser that takes brotli asks for an asset's brotli sibling first and for the asset itself
// after it, in one read: the store answers the first key of the list that a build published, in
// whichever order the list names them, and leaves out a key no text value can hold, which Postgres
// would refuse for the whole read.
func TestGetAssetAnswersTheFirstKeyItHolds(t *testing.T) {
	pool := storetest.Open(t).Pool
	files := map[string][]byte{
		"index.html":            page("/assets/index-b1.js", "b"),
		"assets/index-b1.js":    []byte("console.log('b1')"),
		"assets/index-b1.js.br": []byte("console.log('b1') in brotli"),
	}
	if _, err := Publish(context.Background(), pool, writeDist(t, files)); err != nil {
		t.Fatal(err)
	}
	assets := NewStore(pool)
	for _, test := range []struct {
		keys []string
		want string
	}{
		{keys: []string{"assets/index-b1.js.br", "assets/index-b1.js"}, want: "assets/index-b1.js.br"},
		{keys: []string{"assets/index-b1.js", "assets/index-b1.js.br"}, want: "assets/index-b1.js"},
		{keys: []string{"assets/index-b1.js.br", "assets/index-b1.js.gz", "assets/index-b1.js"}, want: "assets/index-b1.js.br"},
		{keys: []string{"assets/index-b1.js.gz", "assets/index-b1.js"}, want: "assets/index-b1.js"},
		{keys: []string{"assets/\xff.js", "assets/index-b1.js"}, want: "assets/index-b1.js"},
	} {
		answered, content, err := assets.GetAsset(context.Background(), test.keys)
		if err != nil || answered != test.want || !bytes.Equal(content, files[test.want]) {
			t.Errorf("GetAsset(%q) = %q, %q, %v; want %q, %q", test.keys, answered, content, err, test.want, files[test.want])
		}
	}
	for _, keys := range [][]string{
		{"assets/index-b1.js.gz", "assets/never-built.js"},
		{"assets/\xff.js", "assets/foo\x00.js"},
		{},
	} {
		if answered, content, err := assets.GetAsset(context.Background(), keys); !errors.Is(err, routes.ErrAssetNotFound) {
			t.Errorf("GetAsset(%q) = %q, %d bytes, %v; want ErrAssetNotFound", keys, answered, len(content), err)
		}
	}
}

// A process restarted on a build already stored writes no asset: it neither reads nor sends a file
// (a file changed on disk since is never compared, so nothing is logged) and leaves every asset
// row as it was, and it renews only the build's last start, on the database's clock.
func TestPublishOfAStoredBuildWritesNoAsset(t *testing.T) {
	pool := storetest.Open(t).Pool
	ctx := context.Background()
	dist := writeDist(t, map[string][]byte{
		"index.html":         page("/assets/index-b1.js", "b"),
		"assets/index-b1.js": []byte("console.log('b')"),
		"assets/chunk-b1.js": []byte("export default 1"),
	})
	first, err := Publish(ctx, pool, dist)
	if err != nil {
		t.Fatal(err)
	}
	rowVersions := func() string {
		var versions string
		if err := pool.QueryRow(ctx, `select string_agg(path || ':' || xmin::text || ':' || created_at::text, ',' order by path) from dashboard_assets`).Scan(&versions); err != nil {
			t.Fatal(err)
		}
		return versions
	}
	starts := func() (firstStarted, lastStarted time.Time) {
		if err := pool.QueryRow(ctx, `select first_started_at, last_started_at from dashboard_builds where build = $1`, first.Build).Scan(&firstStarted, &lastStarted); err != nil {
			t.Fatal(err)
		}
		return firstStarted, lastStarted
	}
	before := rowVersions()
	firstStart, lastStart := starts()
	logs := captureLogs(t)
	if err := os.WriteFile(filepath.Join(dist, "assets", "chunk-b1.js"), []byte("changed on disk"), 0o600); err != nil {
		t.Fatal(err)
	}

	again, err := Publish(ctx, pool, dist)
	if err != nil {
		t.Fatal(err)
	}

	if again.Written != 0 || again.Assets != 2 || again.Build != first.Build {
		t.Errorf("second publish = %+v, want build %s with 2 assets and none written", again, first.Build)
	}
	if after := rowVersions(); after != before {
		t.Errorf("asset rows changed: before %s, after %s", before, after)
	}
	if paths := errorRecords(t, logs); len(paths) != 0 {
		t.Errorf("the second publish compared files it has no reason to read: ERROR records for %q", paths)
	}
	renewedFirst, renewedLast := starts()
	if !renewedFirst.Equal(firstStart) || !renewedLast.After(lastStart) {
		t.Errorf("starts: first %s then %s, last %s then %s; want first unchanged and last later", firstStart, renewedFirst, lastStart, renewedLast)
	}
	requireAsset(t, NewStore(pool), "assets/chunk-b1.js", []byte("export default 1"))
}

// A file larger than the router serves refuses the whole publish, naming the file, and stores
// nothing of the build.
func TestPublishRefusesAFileOverTheLimit(t *testing.T) {
	pool := storetest.Open(t).Pool
	dist := writeDist(t, map[string][]byte{
		"index.html":         page("/assets/index-c1.js", "c"),
		"assets/index-c1.js": []byte("console.log('c')"),
		"assets/huge-c1.js":  bytes.Repeat([]byte("/"), 9<<20),
	})

	published, err := Publish(context.Background(), pool, dist)

	if err == nil || !strings.Contains(err.Error(), filepath.Join("assets", "huge-c1.js")) {
		t.Fatalf("Publish = %+v, %v; want an error naming assets/huge-c1.js", published, err)
	}
	if n := count(t, pool, `select (select count(*) from dashboard_builds) + (select count(*) from dashboard_assets)`); n != 0 {
		t.Errorf("a refused publish stored %d rows, want none", n)
	}
}

// A dist with no index.html is no build (the Go test rigs serve an empty directory): nothing is
// stored, whatever its assets directory holds.
func TestPublishWithoutAnIndexPageStoresNothing(t *testing.T) {
	pool := storetest.Open(t).Pool
	dist := writeDist(t, map[string][]byte{"assets/orphan.js": []byte("console.log('orphan')")})

	published, err := Publish(context.Background(), pool, dist)

	if !errors.Is(err, ErrNoBuild) {
		t.Fatalf("Publish = %+v, %v; want ErrNoBuild", published, err)
	}
	if _, _, err := BuildID(dist); !errors.Is(err, ErrNoBuild) {
		t.Errorf("BuildID: %v, want ErrNoBuild", err)
	}
	if n := count(t, pool, `select (select count(*) from dashboard_builds) + (select count(*) from dashboard_assets)`); n != 0 {
		t.Errorf("a dist with no index.html stored %d rows, want none", n)
	}
}

// Two builds of one source share the files whose bytes did not change, under one path: the second
// build links the stored file and writes nothing for it. A path stored with other bytes is a
// content-hash collision: one ERROR names it, and the stored bytes stay.
func TestPublishSharesAStoredPathAndKeepsItsBytes(t *testing.T) {
	pool := storetest.Open(t).Pool
	ctx := context.Background()
	shared := []byte("export const yjs = true")
	first := writeDist(t, map[string][]byte{
		"index.html":         page("/assets/index-d1.js", "d1"),
		"assets/index-d1.js": []byte("console.log('d1')"),
		"assets/yjs-0.js":    shared,
		"assets/clash-0.js":  []byte("the first build's bytes"),
	})
	if _, err := Publish(ctx, pool, first); err != nil {
		t.Fatal(err)
	}
	logs := captureLogs(t)
	second := writeDist(t, map[string][]byte{
		"index.html":         page("/assets/index-d2.js", "d2"),
		"assets/index-d2.js": []byte("console.log('d2')"),
		"assets/yjs-0.js":    shared,
		"assets/clash-0.js":  []byte("the second build's bytes"),
	})

	published, err := Publish(ctx, pool, second)
	if err != nil {
		t.Fatal(err)
	}

	if published.Written != 1 || published.Assets != 3 {
		t.Errorf("second build: %+v, want 3 assets and only its entry written", published)
	}
	if paths := errorRecords(t, logs); len(paths) != 1 || paths[0] != "assets/clash-0.js" {
		t.Errorf("ERROR records for %q, want one for assets/clash-0.js", paths)
	}
	assets := NewStore(pool)
	requireAsset(t, assets, "assets/clash-0.js", []byte("the first build's bytes"))
	requireAsset(t, assets, "assets/yjs-0.js", shared)
	if n := count(t, pool, `select count(*) from dashboard_build_assets where build = $1`, published.Build); n != 3 {
		t.Errorf("the second build links %d assets, want 3", n)
	}
}

// A compressed copy the build writes beside an asset (packages/dispatch/web/src/precompressed-assets.ts)
// is named for the asset, not for its own bytes, and two compressors write different bytes for one
// input: Node's zlib and Bun's do for every shared chunk of the dashboard. So two builds that share an
// unchanged asset can hold different copies of it under one path, and that is no content-hash
// collision: the asset itself is the same. Publishing the second build logs no ERROR for the copy,
// and the stored copy, which decodes to the same asset, stays.
func TestPublishOfAnotherCompressorsCopyOfASharedAssetIsNoCollision(t *testing.T) {
	pool := storetest.Open(t).Pool
	ctx := context.Background()
	shared := bytes.Repeat([]byte("export const yjs = true;\n"), 200)
	gzipAt := func(level int) []byte {
		var out bytes.Buffer
		writer, err := gzip.NewWriterLevel(&out, level)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(shared); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		return out.Bytes()
	}
	firstCopy, secondCopy := gzipAt(gzip.BestCompression), gzipAt(gzip.BestSpeed)
	if bytes.Equal(firstCopy, secondCopy) {
		t.Fatal("the two compressors wrote the same bytes, so the row tests nothing")
	}
	first := writeDist(t, map[string][]byte{
		"index.html":         page("/assets/index-g1.js", "g1"),
		"assets/index-g1.js": []byte("console.log('g1')"),
		"assets/yjs-0.js":    shared,
		"assets/yjs-0.js.gz": firstCopy,
		"assets/clash-0.js":  []byte("the first build's bytes"),
	})
	if _, err := Publish(ctx, pool, first); err != nil {
		t.Fatal(err)
	}
	logs := captureLogs(t)
	second := writeDist(t, map[string][]byte{
		"index.html":         page("/assets/index-g2.js", "g2"),
		"assets/index-g2.js": []byte("console.log('g2')"),
		"assets/yjs-0.js":    shared,
		"assets/yjs-0.js.gz": secondCopy,
		"assets/clash-0.js":  []byte("the second build's bytes"),
	})
	if _, err := Publish(ctx, pool, second); err != nil {
		t.Fatal(err)
	}

	// The row's control: a real collision still names itself.
	if paths := errorRecords(t, logs); len(paths) != 1 || paths[0] != "assets/clash-0.js" {
		t.Errorf("ERROR records for %q, want one for assets/clash-0.js and none for the compressed copy assets/yjs-0.js.gz", paths)
	}
	requireAsset(t, NewStore(pool), "assets/yjs-0.js.gz", firstCopy)
}

// The exception for a compressed copy holds only beside an asset stored with this build's bytes: a
// copy of an asset that is itself a collision decodes to other bytes than the stored copy does, so
// it is a collision of its own, and both are named.
func TestPublishNamesTheCompressedCopyOfACollidingAsset(t *testing.T) {
	pool := storetest.Open(t).Pool
	ctx := context.Background()
	first := writeDist(t, map[string][]byte{
		"index.html":           page("/assets/index-c1.js", "c1"),
		"assets/index-c1.js":   []byte("console.log('c1')"),
		"assets/clash-0.js":    []byte("the first build's bytes"),
		"assets/clash-0.js.gz": []byte("the first build's bytes, compressed"),
	})
	if _, err := Publish(ctx, pool, first); err != nil {
		t.Fatal(err)
	}
	logs := captureLogs(t)
	second := writeDist(t, map[string][]byte{
		"index.html":           page("/assets/index-c2.js", "c2"),
		"assets/index-c2.js":   []byte("console.log('c2')"),
		"assets/clash-0.js":    []byte("the second build's bytes"),
		"assets/clash-0.js.gz": []byte("the second build's bytes, compressed"),
	})
	if _, err := Publish(ctx, pool, second); err != nil {
		t.Fatal(err)
	}
	want := []string{"assets/clash-0.js", "assets/clash-0.js.gz"}
	if paths := errorRecords(t, logs); !slices.Equal(paths, want) {
		t.Errorf("ERROR records for %q, want %q", paths, want)
	}
}

// The exception for a source map holds only beside a chunk stored with this build's bytes, as the
// compressed copy's does: the map of a chunk that is itself a collision maps other code than the
// stored map does, so it is a collision of its own, and both are named. This is the control of
// TestAStoredMapOfAnUnchangedChunkIsKeptWithNoCollision, whose map is kept with no log.
func TestPublishNamesTheSourceMapOfACollidingChunk(t *testing.T) {
	pool := storetest.Open(t).Pool
	ctx := context.Background()
	firstMap := []byte(`{"version":3,"file":"clash-0.js","sources":["src/clash.ts"],"mappings":"AAAA"}`)
	first := writeDist(t, map[string][]byte{
		"index.html":                 page("/assets/index-k1.js", "k1"),
		"assets/index-k1.js":         []byte("console.log('k1')"),
		"assets/clash-0.js":          []byte("the first build's bytes"),
		"source-maps/clash-0.js.map": firstMap,
	})
	if _, err := Publish(ctx, pool, first); err != nil {
		t.Fatal(err)
	}
	logs := captureLogs(t)
	second := writeDist(t, map[string][]byte{
		"index.html":                 page("/assets/index-k2.js", "k2"),
		"assets/index-k2.js":         []byte("console.log('k2')"),
		"assets/clash-0.js":          []byte("the second build's bytes"),
		"source-maps/clash-0.js.map": []byte(`{"version":3,"file":"clash-0.js","sources":["src/clash.ts"],"mappings":";AAAA"}`),
	})
	if _, err := Publish(ctx, pool, second); err != nil {
		t.Fatal(err)
	}
	want := []string{"assets/clash-0.js", "source-maps/clash-0.js.map"}
	if paths := errorRecords(t, logs); !slices.Equal(paths, want) {
		t.Errorf("ERROR records for %q, want %q", paths, want)
	}
	requireAsset(t, NewStore(pool), "source-maps/clash-0.js.map", firstMap)
}

// publishNumbered publishes build n, holding its own chunk and the shared one, and dates its last
// start age before now on the database's clock.
func publishNumbered(t *testing.T, pool *store.Pool, n int, age time.Duration, shared []byte) Published {
	t.Helper()
	ctx := context.Background()
	entry := fmt.Sprintf("/assets/index-n%d.js", n)
	dist := writeDist(t, map[string][]byte{
		"index.html":                       page(entry, fmt.Sprint(n)),
		strings.TrimPrefix(entry, "/"):     []byte(fmt.Sprintf("console.log(%d)", n)),
		"assets/shared-0.js":               shared,
		fmt.Sprintf("assets/own-%d.js", n): []byte(fmt.Sprintf("export default %d", n)),
	})
	published, err := Publish(ctx, pool, dist)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update dashboard_builds set last_started_at = now() - make_interval(secs => $2) where build = $1`,
		published.Build, age.Seconds()); err != nil {
		t.Fatal(err)
	}
	return published
}

// The prune keeps every build a live process runs and the KeepNewest started most recently, and
// deletes every other build with each asset only it held; an asset a deleted build shared with a
// kept one stays.
func TestPruneKeepsLiveAndNewestBuildsAndTheirAssets(t *testing.T) {
	pool := storetest.Open(t).Pool
	shared := []byte("export const shared = true")
	const total = KeepNewest + 5
	builds := make([]Published, total)
	for n := range total {
		// Build 0 is the oldest, and build total-1 the newest.
		builds[n] = publishNumbered(t, pool, n, time.Duration(total-n)*time.Hour, shared)
	}
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `
		insert into server_processes (instance, dashboard_build, signing_keys, owner_lock_protocol)
		values (gen_random_uuid(), $1, '{shared-key}', $2)`, builds[1].Build, store.OwnerLockProtocol); err != nil {
		t.Fatal(err)
	}

	pruned, err := Prune(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}

	// Kept: the live build 1 and the newest KeepNewest (5 to 24); dropped: 0, 2, 3 and 4.
	dropped := map[int]bool{0: true, 2: true, 3: true, 4: true}
	if pruned.Builds != int64(len(dropped)) || pruned.Assets != int64(2*len(dropped)) {
		t.Errorf("Prune = %+v, want %d builds and their %d own assets", pruned, len(dropped), 2*len(dropped))
	}
	assets := NewStore(pool)
	for n, build := range builds {
		stored := count(t, pool, `select count(*) from dashboard_builds where build = $1`, build.Build) == 1
		own := fmt.Sprintf("assets/own-%d.js", n)
		if dropped[n] {
			if stored {
				t.Errorf("build %d was kept, want it pruned", n)
			}
			requireNoAsset(t, assets, own)
			requireNoAsset(t, assets, strings.TrimPrefix(build.Entry, "/"))
			continue
		}
		if !stored {
			t.Errorf("build %d was pruned, want it kept", n)
		}
		requireAsset(t, assets, own, []byte(fmt.Sprintf("export default %d", n)))
	}
	requireAsset(t, assets, "assets/shared-0.js", shared)

	// With no live build, the newest KeepNewest alone stay: build 1 goes too.
	if _, err := pool.Exec(ctx, `delete from server_processes`); err != nil {
		t.Fatal(err)
	}
	if pruned, err := Prune(ctx, pool); err != nil || pruned.Builds != 1 {
		t.Errorf("Prune with no live build = %+v, %v; want build 1 pruned", pruned, err)
	}
	requireNoAsset(t, assets, "assets/own-1.js")
	requireAsset(t, assets, "assets/shared-0.js", shared)
}

func TestPruneReadsTheLiveBuildsUnderTheRegistryLock(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := storetest.Open(t).Pool
	old := publishNumbered(t, pool, 0, 24*time.Hour, []byte("shared"))
	if _, err := pool.Exec(ctx, `
		insert into dashboard_builds (build, entry, owner_lock_protocol)
		select 'filler-' || n, '', $2 from generate_series(1, $1) n`, KeepNewest, store.OwnerLockProtocol); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := processes.LockRegistry(ctx, tx); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := Prune(ctx, pool)
		done <- err
	}()
	testwait.Eventually(t, "Prune to wait for the registry lock", func() bool {
		select {
		case err := <-done:
			t.Fatalf("Prune finished without waiting for the registry lock: %v", err)
		default:
		}
		waiters, err := storetest.LockWaiters(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		return waiters == 1
	})
	// Commit the admission row in the session that held the registry lock. The build's old
	// retention timestamp is unchanged, so only the newly visible live process can save it.
	if _, err := tx.Exec(ctx, `
		insert into server_processes (instance, dashboard_build, signing_keys, owner_lock_protocol)
		values (gen_random_uuid(), $1, '{same-key}', $2)`, old.Build, store.OwnerLockProtocol); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "Prune to finish", done); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `select count(*) from dashboard_builds where build = $1`, old.Build); n != 1 {
		t.Fatal("Prune deleted the build admitted while it waited")
	}
	requireAsset(t, NewStore(pool), "assets/own-0.js", []byte("export default 0"))
}

// A publish and a prune started at the same moment, in either order, leave every file of the
// published build readable. Each round's build stores nothing of its own at first: every file it
// holds is already stored by an old build the prune deletes, so a prune that ran between the
// publish's check that a file is stored and its link to it would delete what the publish relies
// on.
func TestPublishAndPruneTogetherLeaveThePublishedBuildReadable(t *testing.T) {
	pool := storetest.Open(t).Pool
	ctx := context.Background()
	files := map[string][]byte{
		"assets/index-x1.js":      []byte("import './lib-x1.js'"),
		"assets/lib-x1.js":        []byte("export const lib = 1"),
		"assets/index-styles.css": []byte("body{margin:0}"),
	}
	withPage := func(marker string) map[string][]byte {
		dist := map[string][]byte{"index.html": page("/assets/index-x1.js", marker)}
		for name, content := range files {
			dist[name] = content
		}
		return dist
	}
	old := writeDist(t, withPage("old"))
	published := writeDist(t, withPage("published"))
	assets := NewStore(pool)

	for round := range 30 {
		if _, err := pool.Exec(ctx, `delete from dashboard_builds; delete from dashboard_assets`); err != nil {
			t.Fatal(err)
		}
		if _, err := Publish(ctx, pool, old); err != nil {
			t.Fatal(err)
		}
		// KeepNewest builds newer than the old one and older than the publish: a prune deletes the
		// old build, and with it every file, unless the published build links them first.
		ageBuildsPastKeepNewest(t, ctx, pool)

		var wg sync.WaitGroup
		var publishErr, pruneErr error
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, publishErr = Publish(ctx, pool, published)
		}()
		go func() {
			defer wg.Done()
			<-start
			_, pruneErr = Prune(ctx, pool)
		}()
		close(start)
		wg.Wait()

		if publishErr != nil || pruneErr != nil {
			t.Fatalf("round %d: publish %v, prune %v", round, publishErr, pruneErr)
		}
		for name, content := range files {
			answered, got, err := assets.GetAsset(ctx, []string{name})
			if err != nil || answered != name || !bytes.Equal(got, content) {
				t.Fatalf("round %d: GetAsset(%q) = %q, %q, %v; want %q", round, name, answered, got, err, content)
			}
		}
	}
}

// A build's asset can pass 64 KiB on its own, so its publish passes it in a kind of argument a
// released connection counts (store.CountedArgumentBytesForTest), or the connection that stored
// it would keep it while idle. The publish runs at a server's boot and through no route, so api's
// TestNoLargeStoreWritePassesAnArgumentTheReleaseCannotCount cannot drive it (this package
// imports routes, which imports api): it is held here, on a pool that reads every statement's
// arguments.
func TestPublishPassesALargeAssetInAKindTheReleaseCounts(t *testing.T) {
	reader := storetest.NewLargeArguments()
	pool := storetest.Traced(t, storetest.Open(t).Pool, reader, nil)
	dist := writeDist(t, map[string][]byte{
		"index.html":         page("/assets/index-a1.js", "a"),
		"assets/index-a1.js": bytes.Repeat([]byte("export const x = 1;\n"), 5_000),
	})
	const publish = "a build's publish"
	reader.Begin(publish)
	if _, err := Publish(context.Background(), pool, dist); err != nil {
		t.Fatalf("publish the build: %v", err)
	}
	reader.RequireLarge(t, publish)
	reader.RequireCounted(t)
}

// Every hidden source map in a build's source-maps directory is stored under `source-maps/<name>`
// beside its chunks and linked to the build, and can be read back byte for byte from Store.
func TestPublishStoresEverySourceMapOfTheBuild(t *testing.T) {
	pool := storetest.Open(t).Pool
	files := map[string][]byte{
		"index.html":                  page("/assets/index-m1.js", "m1"),
		"assets/index-m1.js":          []byte("import './chart-m1.js'"),
		"assets/chart-m1.js":          []byte("export const chart = 1"),
		"source-maps/index-m1.js.map": []byte(`{"version":3,"file":"index-m1.js","sources":["src/main.ts"],"mappings":"AAAA"}`),
		"source-maps/chart-m1.js.map": []byte(`{"version":3,"file":"chart-m1.js","sources":["src/chart.ts"],"mappings":"AAAA"}`),
	}
	dist := writeDist(t, files)

	published, err := Publish(context.Background(), pool, dist)
	if err != nil {
		t.Fatal(err)
	}
	if published.Assets != 4 || published.Written != 4 {
		t.Fatalf("Publish = %+v, want 4 assets and 4 written", published)
	}
	assets := NewStore(pool)
	for _, key := range []string{"assets/index-m1.js", "assets/chart-m1.js", "source-maps/index-m1.js.map", "source-maps/chart-m1.js.map"} {
		requireAsset(t, assets, key, files[key])
	}
	if n := count(t, pool, `select count(*) from dashboard_build_assets where build = $1`, published.Build); n != 4 {
		t.Errorf("the build links %d assets, want 4", n)
	}
}

// Prune deletes a build's source maps once no kept build still links them, and keeps a map shared
// with a kept build until that build is pruned too.
func TestPruneDeletesASourceMapWithTheLastBuildThatLinksIt(t *testing.T) {
	pool := storetest.Open(t).Pool
	ctx := context.Background()
	sharedChunk := []byte("export const shared = true")
	sharedMap := []byte(`{"version":3,"file":"shared-m0.js","sources":["src/shared.ts"],"mappings":"AAAA"}`)
	first := writeDist(t, map[string][]byte{
		"index.html":                   page("/assets/index-m0.js", "m0"),
		"assets/index-m0.js":           []byte("console.log('m0')"),
		"assets/shared-m0.js":          sharedChunk,
		"source-maps/index-m0.js.map":  []byte(`{"version":3,"file":"index-m0.js","sources":["src/m0.ts"],"mappings":"AAAA"}`),
		"source-maps/shared-m0.js.map": sharedMap,
	})
	second := writeDist(t, map[string][]byte{
		"index.html":                   page("/assets/index-m1.js", "m1"),
		"assets/index-m1.js":           []byte("console.log('m1')"),
		"assets/shared-m0.js":          sharedChunk,
		"source-maps/index-m1.js.map":  []byte(`{"version":3,"file":"index-m1.js","sources":["src/m1.ts"],"mappings":"AAAA"}`),
		"source-maps/shared-m0.js.map": sharedMap,
	})
	firstBuild, err := Publish(ctx, pool, first)
	if err != nil {
		t.Fatal(err)
	}
	secondBuild, err := Publish(ctx, pool, second)
	if err != nil {
		t.Fatal(err)
	}
	ageBuildsPastKeepNewest(t, ctx, pool)

	// The second build is live: a process serving it is in the registry the prune reads.
	if _, err := pool.Exec(ctx, `
		insert into server_processes (instance, dashboard_build, signing_keys, owner_lock_protocol)
		values (gen_random_uuid(), $1, '{shared-key}', $2)`, secondBuild.Build, store.OwnerLockProtocol); err != nil {
		t.Fatal(err)
	}
	assets := NewStore(pool)
	if _, err := Prune(ctx, pool); err != nil {
		t.Fatal(err)
	}
	requireNoAsset(t, assets, "source-maps/index-m0.js.map")
	requireAsset(t, assets, "source-maps/shared-m0.js.map", sharedMap)
	if n := count(t, pool, `select count(*) from dashboard_builds where build = $1`, firstBuild.Build); n != 0 {
		t.Errorf("first build still stored after prune")
	}

	// With no live build, the second build goes too, and with it the map the two shared.
	if _, err := pool.Exec(ctx, `delete from server_processes`); err != nil {
		t.Fatal(err)
	}
	if _, err := Prune(ctx, pool); err != nil {
		t.Fatal(err)
	}
	requireNoAsset(t, assets, "source-maps/index-m1.js.map")
	requireNoAsset(t, assets, "source-maps/shared-m0.js.map")
}

// A source map larger than routes.MaxRetainedAssetSize refuses the whole publish, naming the map,
// and stores nothing of the build.
func TestPublishRefusesASourceMapOverTheLimit(t *testing.T) {
	pool := storetest.Open(t).Pool
	dist := writeDist(t, map[string][]byte{
		"index.html":                   page("/assets/index-big.js", "big"),
		"assets/index-big.js":          []byte("console.log('big')"),
		"source-maps/index-big.js.map": bytes.Repeat([]byte("a"), int(routes.MaxRetainedAssetSize)+1),
	})

	published, err := Publish(context.Background(), pool, dist)

	if err == nil || !strings.Contains(err.Error(), filepath.Join("source-maps", "index-big.js.map")) {
		t.Fatalf("Publish = %+v, %v; want an error naming source-maps/index-big.js.map", published, err)
	}
	if n := count(t, pool, `select (select count(*) from dashboard_builds) + (select count(*) from dashboard_assets)`); n != 0 {
		t.Errorf("a refused publish stored %d rows, want none", n)
	}
}

// A chunk whose emitted code did not change keeps its content-hashed name from build to build,
// while its source map can differ (for instance, when a comment changes line numbers). Keeping the
// stored map logs no collision as long as the chunk itself is stored with this build's bytes.
func TestAStoredMapOfAnUnchangedChunkIsKeptWithNoCollision(t *testing.T) {
	pool := storetest.Open(t).Pool
	ctx := context.Background()
	shared := []byte("export const yjs = true")
	firstMap := []byte(`{"version":3,"file":"yjs-0.js","sources":["src/yjs.ts"],"mappings":"AAAA"}`)
	secondMap := []byte(`{"version":3,"file":"yjs-0.js","sources":["src/yjs.ts"],"mappings":";AAAA"}`)
	first := writeDist(t, map[string][]byte{
		"index.html":               page("/assets/index-s1.js", "s1"),
		"assets/index-s1.js":       []byte("console.log('s1')"),
		"assets/yjs-0.js":          shared,
		"source-maps/yjs-0.js.map": firstMap,
	})
	if _, err := Publish(ctx, pool, first); err != nil {
		t.Fatal(err)
	}
	logs := captureLogs(t)
	second := writeDist(t, map[string][]byte{
		"index.html":               page("/assets/index-s2.js", "s2"),
		"assets/index-s2.js":       []byte("console.log('s2')"),
		"assets/yjs-0.js":          shared,
		"source-maps/yjs-0.js.map": secondMap,
	})

	published, err := Publish(ctx, pool, second)
	if err != nil {
		t.Fatal(err)
	}
	if published.Assets != 3 || published.Written != 1 {
		t.Errorf("second build: %+v, want 3 assets and only its entry written", published)
	}
	if strings.Contains(logs.String(), "dispatch: dashboard asset differs") {
		t.Errorf("unexpected collision log: %s", logs.String())
	}
	if paths := errorRecords(t, logs); len(paths) != 0 {
		t.Errorf("ERROR records for %q, want none", paths)
	}
	requireAsset(t, NewStore(pool), "source-maps/yjs-0.js.map", firstMap)
	if n := count(t, pool, `select count(*) from dashboard_build_assets where build = $1`, published.Build); n != 3 {
		t.Errorf("the second build links %d assets, want 3", n)
	}
}
