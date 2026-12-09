// Package dashboard keeps the dashboard builds Dispatch's server processes run in Dispatch's own
// database, so that every process can answer every build's assets. A rolling update or a rollback
// runs two builds behind one load balancer, and each image carries one build's web dist alone: a
// tab holding one build's page asks for that build's content-hashed chunks, and whichever process
// answers must have them. Every process publishes its build at boot, before it listens (Publish),
// prunes the builds no process needs (Prune), and answers a local miss from the database (Store,
// the router's routes.AssetStore). The tables are migration 0136's.
package dashboard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// KeepNewest is how many of the most recently started builds Prune keeps beside the live ones: a
// tab may hold the page of a build no process runs any more, for as long as it stays open, and a
// rollback starts an earlier build again.
const KeepNewest = 20

// ErrNoBuild is the answer for a web dist with no index.html: there is no build to publish. The Go
// test rigs serve an empty directory.
var ErrNoBuild = errors.New("no build: the web dist holds no index.html")

var (
	scriptSource = regexp.MustCompile(`(?i)<script\b[^>]*\bsrc=["']([^"']+)["'][^>]*>`)
	entryChunk   = regexp.MustCompile(contracts.DashboardEntryChunkPattern)
)

// BuildID returns the build id of the web dist at distDir — routes.DashboardBuild's name for it,
// the one each process records in the registry of live server processes — and the entry chunk
// its page names (`/assets/index-*.js`, contracts.DashboardEntryChunkPattern: the path a tab
// compares to tell builds apart and names its build by, as web/src/api/build.ts reads it), or an
// empty entry when the page names none. It returns ErrNoBuild when there is no index.html.
func BuildID(distDir string) (build, entry string, err error) {
	page, err := os.ReadFile(filepath.Join(distDir, "index.html"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", ErrNoBuild
	}
	if err != nil {
		return "", "", fmt.Errorf("read the dashboard's index.html: %w", err)
	}
	if build = routes.DashboardBuild(distDir); build == "" {
		return "", "", errors.New("read the dashboard's index.html: it could not be read a second time")
	}
	for _, match := range scriptSource.FindAllSubmatch(page, -1) {
		source, _, _ := strings.Cut(string(match[1]), "?")
		source, _, _ = strings.Cut(source, "#")
		if entryChunk.MatchString(source) {
			entry = source
			break
		}
	}
	return build, entry, nil
}

// Published is what a Publish stored.
type Published struct {
	Build, Entry string
	// Assets is how many files the build's assets and source-maps directories hold.
	Assets int
	// Written is how many of them this publish wrote the bytes of: none for a build already
	// stored, and none for a file another build already stored under its path.
	Written int
}

// asset is one file of a build's assets or source-maps directory: its key (`assets/<relative path>`
// or `source-maps/<relative path>`, the path under which it is stored) and where it is on disk.
type asset struct {
	key, file string
}

// Publish stores the build at distDir: every file below its assets and source-maps directories
// under its key (`assets/<relative path>` or `source-maps/<relative path>`), the build's row with
// commit (the image's stamped commit, or empty), and the build's link to each file, in one
// transaction that holds the dashboard assets lock shared, so publishes run together and a prune
// waits for them. A build already stored with all its files only has its last start renewed, and
// no file of it is read or sent, so a restart writes no bytes. A file another build stored first
// is linked, not written; one stored with other bytes than this build's is a content-hash
// collision, logged at ERROR naming its path, and the stored bytes are kept. Two files named for
// an asset rather than their own bytes are exceptions when that asset is stored with this build's
// bytes (storeAssets): a compressed copy (routes.CompressedCopyOf), whose bytes differ by
// compressor, and a source map (sourceMapOf), whose line mappings can differ even when the
// chunk's code does not; both keep the stored bytes with no log. A file over
// routes.MaxRetainedAssetSize refuses the whole publish, naming it, since that is the most memory
// the router reserves for one store read. Every time is the database's clock. A dist with no
// index.html is ErrNoBuild and stores nothing.
// The build row records store.DependencyLockProtocol (1) beside OwnerLockProtocol.
// A protocol-0 build omits that column and its BEFORE INSERT arrival trigger,
// including on an upsert, takes the dependency gate and stamps the arrival mark.
// The boot publishes before its parent-status fix and process admission, so an
// earlier build with a dashboard announces itself before repairs can unlink children.
func Publish(ctx context.Context, pool *store.Pool, distDir, commit string) (Published, error) {
	build, entry, err := BuildID(distDir)
	if err != nil {
		return Published{}, err
	}
	assets, err := listAssets(distDir)
	if err != nil {
		return Published{}, err
	}
	published := Published{Build: build, Entry: entry, Assets: len(assets)}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return Published{}, fmt.Errorf("begin the dashboard publish: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockAssetsShared(ctx, tx); err != nil {
		return Published{}, err
	}
	rows, err := tx.Query(ctx, `select path from dashboard_build_assets where build = $1`, build)
	if err != nil {
		return Published{}, fmt.Errorf("read build %s's assets: %w", build, err)
	}
	linked := map[string]bool{}
	var linkedPath string
	if _, err := pgx.ForEachRow(rows, []any{&linkedPath}, func() error {
		linked[linkedPath] = true
		return nil
	}); err != nil {
		return Published{}, fmt.Errorf("read build %s's assets: %w", build, err)
	}
	// The arrival triggers from 20261115200014_owner_lock_legacy_gate and
	// 20261202050203_dependency_lock_protocol read these columns before the upsert.
	// Write store.OwnerLockProtocol and store.DependencyLockProtocol so this build does
	// not take the gates that an earlier build's default 0 takes.
	if _, err := tx.Exec(ctx, `
		insert into dashboard_builds (build, entry, commit, owner_lock_protocol, dependency_lock_protocol)
		values ($1, $2, $3, $4, $5)
		on conflict (build) do update set last_started_at = now()`,
		build, entry, commit, store.OwnerLockProtocol, store.DependencyLockProtocol); err != nil {
		return Published{}, fmt.Errorf("record build %s: %w", build, err)
	}
	var missing []asset
	for _, file := range assets {
		if !linked[file.key] {
			missing = append(missing, file)
		}
	}
	if len(missing) > 0 {
		if published.Written, err = storeAssets(ctx, tx, build, missing); err != nil {
			return Published{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Published{}, fmt.Errorf("commit the dashboard publish: %w", err)
	}
	return published, nil
}

// listAssets lists every file below distDir's assets and source-maps directories in key order, and
// refuses one over routes.MaxRetainedAssetSize by its size on disk, before anything is read or
// stored. A dist missing either directory has no files from it.
func listAssets(distDir string) ([]asset, error) {
	var assets []asset
	for _, dir := range []string{"assets", "source-maps"} {
		root := filepath.Join(distDir, dir)
		err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) && file == root {
				return fs.SkipDir
			}
			if err != nil || entry.IsDir() {
				return err
			}
			info, err := os.Stat(file)
			if err != nil {
				return err
			}
			if info.IsDir() {
				return nil
			}
			relative, err := filepath.Rel(distDir, file)
			if err != nil {
				return err
			}
			if info.Size() > routes.MaxRetainedAssetSize {
				return fmt.Errorf("dashboard asset %s is %d bytes, over the %d-byte limit the server serves", file, info.Size(), routes.MaxRetainedAssetSize)
			}
			assets = append(assets, asset{key: filepath.ToSlash(relative), file: file})
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("list the dashboard's assets: %w", err)
		}
	}
	// Every publish inserts its paths in this one order, so two publishes of builds sharing paths
	// wait on each other's inserts in turn and never each hold a path the other waits for.
	// Path order also puts each chunk (`assets/<name>`) before its compressed copies
	// (`assets/<name>.br`/`.gz`) and its source map (`source-maps/<name>.map`), which storeAssets
	// relies on.
	slices.SortFunc(assets, func(a, b asset) int { return strings.Compare(a.key, b.key) })
	return assets, nil
}

// sourceMapOf reports whether key names a hidden source map (`source-maps/<chunk>.map`) and
// returns the key of the asset it maps (`assets/<chunk>`). A map is named for its chunk, not for
// its own bytes, so two builds sharing an unchanged chunk can hold different maps under one key.
func sourceMapOf(key string) (asset string, ok bool) {
	name, ok := strings.CutPrefix(key, "source-maps/")
	if !ok {
		return "", false
	}
	chunk, ok := strings.CutSuffix(name, ".map")
	if !ok || chunk == "" {
		return "", false
	}
	return "assets/" + chunk, true
}

// storeAssets stores each file of missing whose path no build has stored yet, checks the hash of
// each one stored before, and links them all to build. It returns how many files it wrote. A file
// stored with other bytes is logged as a collision, except for two kinds of companion whose asset
// this call found stored with this build's bytes: a compressed copy (routes.CompressedCopyOf),
// made from the same asset by another compressor, and a source map (sourceMapOf), whose mappings
// can change (for instance, from a comment changing line numbers) while the chunk's emitted code
// and content hash do not. Because missing is in key order, every `assets/<name>` entry is
// checked before its compressed copies and before `source-maps/<name>.map`.
func storeAssets(ctx context.Context, tx pgx.Tx, build string, missing []asset) (int, error) {
	keys := make([]string, len(missing))
	for i, file := range missing {
		keys[i] = file.key
	}
	stored := map[string][]byte{}
	rows, err := tx.Query(ctx, `select path, sha256 from dashboard_assets where path = any($1)`, keys)
	if err != nil {
		return 0, fmt.Errorf("read the stored dashboard assets: %w", err)
	}
	var key string
	var sum []byte
	if _, err := pgx.ForEachRow(rows, []any{&key, &sum}, func() error {
		stored[key] = sum
		return nil
	}); err != nil {
		return 0, fmt.Errorf("read the stored dashboard assets: %w", err)
	}

	written := 0
	// The keys of missing that were stored before with this build's bytes.
	sameAsStored := map[string]bool{}
	for _, file := range missing {
		content, err := os.ReadFile(file.file)
		if err != nil {
			return 0, fmt.Errorf("read dashboard asset %s: %w", file.file, err)
		}
		if int64(len(content)) > routes.MaxRetainedAssetSize {
			return 0, fmt.Errorf("dashboard asset %s is %d bytes, over the %d-byte limit the server serves", file.file, len(content), routes.MaxRetainedAssetSize)
		}
		hash := sha256.Sum256(content)
		storedHash, found := stored[file.key]
		if !found {
			tag, err := tx.Exec(ctx, `
				insert into dashboard_assets (path, content, size, sha256) values ($1, $2, $3, $4)
				on conflict (path) do nothing`, file.key, content, len(content), hash[:])
			if err != nil {
				return 0, fmt.Errorf("store dashboard asset %s: %w", file.key, err)
			}
			if tag.RowsAffected() == 1 {
				written++
				continue
			}
			// A publish of another build stored it between the read above and this insert.
			if err := tx.QueryRow(ctx, `select sha256 from dashboard_assets where path = $1`, file.key).Scan(&storedHash); err != nil {
				return 0, fmt.Errorf("read stored dashboard asset %s: %w", file.key, err)
			}
		}
		if bytes.Equal(storedHash, hash[:]) {
			sameAsStored[file.key] = true
			continue
		}
		if asset, isCopy := routes.CompressedCopyOf(file.key); isCopy && sameAsStored[asset] {
			continue
		}
		if asset, isMap := sourceMapOf(file.key); isMap && sameAsStored[asset] {
			continue
		}
		slog.Error("dispatch: dashboard asset differs from the one stored under its path; keeping the stored bytes",
			"path", file.key, "build", build, "sha256", hex.EncodeToString(hash[:]), "stored_sha256", hex.EncodeToString(storedHash))
	}
	if _, err := tx.Exec(ctx, `
		insert into dashboard_build_assets (build, path) select $1, unnest($2::text[])
		on conflict do nothing`, build, keys); err != nil {
		return 0, fmt.Errorf("link build %s to its assets: %w", build, err)
	}
	return written, nil
}

// Pruned is what a Prune deleted.
type Pruned struct {
	Builds, Assets int64
}

// Prune deletes every build that is not in live and not among the KeepNewest started most
// recently, and then every asset no build still links, in one transaction holding the dashboard
// assets lock exclusive. It waits for every publish in flight and none starts until it ends: an
// asset is deleted only once no build links it, and a publish that links one after the prune sees it gone
// and stores it again.
func Prune(ctx context.Context, pool *store.Pool, live []string) (Pruned, error) {
	// A nil slice is SQL null, and `<> all(null)` is never true, which would keep every build.
	if live == nil {
		live = []string{}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return Pruned{}, fmt.Errorf("begin the dashboard prune: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockAssets(ctx, tx); err != nil {
		return Pruned{}, err
	}
	builds, err := tx.Exec(ctx, `
		delete from dashboard_builds
		where build <> all($1::text[])
		  and build not in (select build from dashboard_builds order by last_started_at desc, build limit $2)`,
		live, KeepNewest)
	if err != nil {
		return Pruned{}, fmt.Errorf("prune dashboard builds: %w", err)
	}
	assets, err := tx.Exec(ctx, `
		delete from dashboard_assets a
		where not exists (select from dashboard_build_assets l where l.path = a.path)`)
	if err != nil {
		return Pruned{}, fmt.Errorf("prune dashboard assets: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Pruned{}, fmt.Errorf("commit the dashboard prune: %w", err)
	}
	return Pruned{Builds: builds.RowsAffected(), Assets: assets.RowsAffected()}, nil
}

// lockAssetsShared takes the dashboard assets lock shared in tx, as a publish holds it, a wait that
// lifts the session's default statement_timeout and keeps any bound the transaction set of its own,
// as every registry take that waits does (advisorystore's lockwait.go): a prune ahead holds the
// lock through its whole transaction, which deletes every build and asset it prunes.
func lockAssetsShared(ctx context.Context, tx pgx.Tx) error {
	if _, err := advisorystore.LockDashboardAssets(advisorystore.Shared).Exec(ctx, tx); err != nil {
		return fmt.Errorf("lock the dashboard assets: %w", err)
	}
	return nil
}

// lockAssets takes the dashboard assets lock exclusive in tx, as a prune holds it, a wait that
// lifts the default as lockAssetsShared's does: each publish in flight holds the lock shared
// through its whole transaction, which stores a build's every missing asset.
func lockAssets(ctx context.Context, tx pgx.Tx) error {
	if _, err := advisorystore.LockDashboardAssets(advisorystore.Exclusive).Exec(ctx, tx); err != nil {
		return fmt.Errorf("lock the dashboard assets: %w", err)
	}
	return nil
}

// Store is the router's asset store (routes.AssetStore) over the published assets.
type Store struct {
	pool *store.Pool
}

var _ routes.AssetStore = (*Store)(nil)

// NewStore reads published assets through pool.
func NewStore(pool *store.Pool) *Store {
	return &Store{pool: pool}
}

// GetAsset returns the first of keys, in order, that a build published, with its bytes, in one
// statement, or routes.ErrAssetNotFound when no build published any of them. A key is a Postgres
// text value, which cannot hold a NUL byte or invalid UTF-8: Postgres refuses such a parameter
// (SQLSTATE 22021) rather than finding no row, and that refusal would be a store failure for a
// name no build can hold, since every stored path is a text value. Such a key is left out of the
// statement, and a list of nothing else is answered as missing without asking.
func (s *Store) GetAsset(ctx context.Context, keys []string) (string, []byte, error) {
	unstorable := func(key string) bool { return !text.Storable(key) }
	if slices.ContainsFunc(keys, unstorable) {
		keys = slices.DeleteFunc(slices.Clone(keys), unstorable)
	}
	if len(keys) == 0 {
		return "", nil, routes.ErrAssetNotFound
	}
	var key string
	var content []byte
	err := s.pool.QueryRow(ctx,
		`select path, content from dashboard_assets where path = any($1) order by array_position($1, path) limit 1`,
		keys).Scan(&key, &content)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, routes.ErrAssetNotFound
	}
	if err != nil {
		return "", nil, fmt.Errorf("read dashboard asset %q: %w", keys, err)
	}
	return key, content, nil
}
