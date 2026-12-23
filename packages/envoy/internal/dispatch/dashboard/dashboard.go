// Package dashboard keeps the dashboard builds Dispatch's server processes run in Dispatch's own
// database, so that every process can answer every build's assets. A rolling update or a rollback
// runs two builds behind one load balancer, and each image carries one build's web dist alone: a
// tab holding one build's page asks for that build's content-hashed chunks, and whichever process
// answers must have them. The migrate step (or boot with the step off) publishes the build
// (Publish) and prunes the builds no process needs (Prune). Every process answers a local miss
// from the database (Store, the router's routes.AssetStore). The tables are migration 0136's.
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
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/poolguard"
)

// KeepNewest is how many of the most recently published or started builds Prune keeps beside the
// live ones: a tab may hold the page of a build no process runs any more, and a rollback starts
// an earlier build again.
const KeepNewest = 20

// lockName names the advisory lock every publish takes shared and every prune exclusive, so a prune
// never deletes an asset between a publish's check that it is stored and the link that keeps it.
const lockName = "dispatch-dashboard-assets"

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
// under its key (`assets/<relative path>` or `source-maps/<relative path>`), the build's row, and
// the build's link to each file. It holds lockName shared for the whole publish (holdLock), so
// publishes run together and a prune waits for them. A build already stored with all its files
// only has its retention time renewed, and no file of it is read or sent. A file another build
// stored first is linked, not written; one stored with other bytes than this build's is a
// content-hash collision, logged at ERROR naming its path, and the stored bytes are kept. Two
// files named for an asset rather than their own bytes are exceptions when that asset is stored
// with this build's bytes (storeAssets): a compressed copy (routes.CompressedCopyOf), whose bytes
// differ by compressor, and a source map (sourceMapOf), whose line mappings can differ even when
// the chunk's code does not; both keep the stored bytes with no log. A file over
// routes.MaxRetainedAssetSize refuses the whole publish, naming it, since that is the most memory
// the router reserves for one store read. Every time is the database's clock. A dist with no
// index.html is ErrNoBuild and stores nothing.
//
// No transaction stays open across the publish: the lock is the session's, on the one connection
// of pool the publish holds, and each file is read and hashed with no transaction open on it. The
// files no build stored yet are written in transactions of their own of at most assetBatchBytes
// each (storeAssets), and the build's row and its links to every file go in one last transaction
// (recordBuild), so a reader finds the build with all its files or not at all. A file a batch
// stored and no build links yet stays while the lock is held, since a prune deletes only under the
// lock's exclusive form; a publish that fails before its last transaction leaves such files for
// the next prune to delete.
func Publish(ctx context.Context, pool *store.Pool, distDir string) (Published, error) {
	build, entry, err := BuildID(distDir)
	if err != nil {
		return Published{}, err
	}
	assets, err := listAssets(distDir)
	if err != nil {
		return Published{}, err
	}
	published := Published{Build: build, Entry: entry, Assets: len(assets)}

	conn, ctx, release, err := holdLock(ctx, pool, lockShared, unlockShared)
	if err != nil {
		return Published{}, fmt.Errorf("lock the dashboard assets: %w", err)
	}
	defer release()
	rows, err := conn.Query(ctx, `select path from dashboard_build_assets where build = $1`, build)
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
	var missing []asset
	for _, file := range assets {
		if !linked[file.key] {
			missing = append(missing, file)
		}
	}
	if len(missing) > 0 {
		if published.Written, err = storeAssets(ctx, conn, build, missing); err != nil {
			return Published{}, err
		}
	}
	if err := recordBuild(ctx, conn, build, entry, missing); err != nil {
		return Published{}, err
	}
	return published, nil
}

// ListAssets returns the sorted asset keys a publish of distDir would link to its build: the
// files of its assets and source-maps directories (listAssets).
func ListAssets(distDir string) ([]string, error) {
	files, err := listAssets(distDir)
	if err != nil {
		return nil, err
	}
	keys := make([]string, len(files))
	for i, file := range files {
		keys[i] = file.key
	}
	return keys, nil
}

// The forms of lockName a publish and a prune take on their connection's session, and give back.
// A session-level lock and the transaction-level form of the same key exclude each other, so a
// publish also waits for a prune of a build that takes the lock inside its transaction
// (pg_advisory_xact_lock), and a prune for a publish that takes it so (pg_advisory_xact_lock_shared).
const (
	lockShared      = `select pg_advisory_lock_shared(hashtext($1))`
	unlockShared    = `select pg_advisory_unlock_shared(hashtext($1))`
	lockExclusive   = `select pg_advisory_lock(hashtext($1))`
	unlockExclusive = `select pg_advisory_unlock(hashtext($1))`
)

// holdLock takes a connection of pool and lockName on its session in the form lock takes, waiting
// for it in tries (store.WaitForSessionLock), each its own short implicit transaction. No
// transaction spans the whole wait. It answers the connection, ctx marked as holding it
// (poolguard.HoldsConnection), and the release that gives the lock back with unlock and the connection
// to pool, through duty.FreeSessionLock, which closes the connection out of pool where Postgres
// does not answer that the unlock freed the lock; a failed release is logged, since the session's
// end frees what it held. A wait that fails where the session may hold the lock gives it back the
// same way.
func holdLock(ctx context.Context, pool *store.Pool, lock, unlock string) (*pgxpool.Conn, context.Context, func(), error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, ctx, nil, err
	}
	marked, unmark := poolguard.HoldsConnection(ctx)
	release := func() {
		defer unmark()
		if err := duty.FreeSessionLock(conn, unlock, lockName); err != nil && !errors.Is(err, duty.ErrSessionClosed) {
			slog.Error("dispatch: give back the dashboard assets' lock; its connection leaves the pool", "error", err)
		}
	}
	held, err := store.WaitForSessionLock(marked, conn, lock, unlock, lockName)
	if err != nil {
		if held {
			release()
		} else {
			conn.Release()
			unmark()
		}
		return nil, ctx, nil, err
	}
	return conn, marked, release, nil
}

// recordBuild records build and entry (the build's row, its last start renewed where it is stored)
// and, where missing names files the build does not link yet, links the build to every one of
// them, in one transaction on conn, which holds lockName: a reader finds the build linked to all
// its files or not stored, never to some of them.
func recordBuild(ctx context.Context, conn *pgxpool.Conn, build, entry string, missing []asset) error {
	keys := make([]string, len(missing))
	for i, file := range missing {
		keys[i] = file.key
	}
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		// The protocol is the only server fact written here: a publish must name a supported owner
		// lock protocol, and the column's default 0 is refused.
		if _, err := tx.Exec(ctx, `
			insert into dashboard_builds (build, entry, owner_lock_protocol) values ($1, $2, $3)
			on conflict (build) do update set last_started_at = now()`, build, entry, store.OwnerLockProtocol); err != nil {
			return fmt.Errorf("record build %s: %w", build, err)
		}
		if len(keys) == 0 {
			return nil
		}
		if _, err := tx.Exec(ctx, `
			insert into dashboard_build_assets (build, path) select $1, unnest($2::text[])
			on conflict do nothing`, build, keys); err != nil {
			return fmt.Errorf("link build %s to its assets: %w", build, err)
		}
		return nil
	})
}

// assetBatchBytes bounds the bytes of the files one transaction of storeAssets writes: a
// mebibyte, keeping a publish from sending the whole build in one transaction. This is a byte
// limit, not a deadline. A batch holds at least one file, whatever its size, and
// routes.MaxRetainedAssetSize bounds that.
const assetBatchBytes = 1 << 20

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

// storeAssets stores each file of missing whose path no build has stored yet and checks the hash
// of each one stored before, on conn, which holds lockName; recordBuild links them to build. It
// returns how many files it wrote. A file stored with other bytes is logged as a collision, except
// for two kinds of companion whose asset this call found stored with this build's bytes: a
// compressed copy (routes.CompressedCopyOf), made from the same asset by another compressor, and a
// source map (sourceMapOf), whose mappings can change (for instance, from a comment changing line
// numbers) while the chunk's emitted code and content hash do not. Because missing is in key
// order, every `assets/<name>` entry is judged before its compressed copies and before
// `source-maps/<name>.map`.
//
// Each file is read and hashed with no transaction open on conn. The files to write go in batches
// of at most assetBatchBytes, each batch its inserts in one transaction of its own, so none is open
// across a file's read or another batch: a file that would take a batch past assetBatchBytes
// starts the next one, and a file larger than assetBatchBytes is a batch alone. A batch is judged
// once it has committed, in key order, and a file found stored with other bytes is judged only once
// the batch before it has, since its companion rule reads what was judged of the files before it.
func storeAssets(ctx context.Context, conn *pgxpool.Conn, build string, missing []asset) (int, error) {
	keys := make([]string, len(missing))
	for i, file := range missing {
		keys[i] = file.key
	}
	stored := map[string][]byte{}
	rows, err := conn.Query(ctx, `select path, sha256 from dashboard_assets where path = any($1)`, keys)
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
	judge := func(file asset, hash [sha256.Size]byte, storedHash []byte) {
		if bytes.Equal(storedHash, hash[:]) {
			sameAsStored[file.key] = true
			return
		}
		if asset, isCopy := routes.CompressedCopyOf(file.key); isCopy && sameAsStored[asset] {
			return
		}
		if asset, isMap := sourceMapOf(file.key); isMap && sameAsStored[asset] {
			return
		}
		slog.Error("dispatch: dashboard asset differs from the one stored under its path; keeping the stored bytes",
			"path", file.key, "build", build, "sha256", hex.EncodeToString(hash[:]), "stored_sha256", hex.EncodeToString(storedHash))
	}
	type pendingAsset struct {
		file    asset
		content []byte
		hash    [sha256.Size]byte
		// written is whether the insert wrote the row, and stored the hash of the row it found
		// where another publish stored the path first.
		written bool
		stored  []byte
	}
	var batch []*pendingAsset
	batchBytes := 0
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			for _, p := range batch {
				tag, err := tx.Exec(ctx, `
					insert into dashboard_assets (path, content, size, sha256) values ($1, $2, $3, $4)
					on conflict (path) do nothing`, p.file.key, p.content, len(p.content), p.hash[:])
				if err != nil {
					return fmt.Errorf("store dashboard asset %s: %w", p.file.key, err)
				}
				if p.written = tag.RowsAffected() == 1; p.written {
					continue
				}
				// A publish of another build stored it between the read above and this insert.
				if err := tx.QueryRow(ctx, `select sha256 from dashboard_assets where path = $1`, p.file.key).Scan(&p.stored); err != nil {
					return fmt.Errorf("read stored dashboard asset %s: %w", p.file.key, err)
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		for _, p := range batch {
			if p.written {
				written++
				continue
			}
			judge(p.file, p.hash, p.stored)
		}
		batch, batchBytes = nil, 0
		return nil
	}
	for _, file := range missing {
		content, err := os.ReadFile(file.file)
		if err != nil {
			return 0, fmt.Errorf("read dashboard asset %s: %w", file.file, err)
		}
		if int64(len(content)) > routes.MaxRetainedAssetSize {
			return 0, fmt.Errorf("dashboard asset %s is %d bytes, over the %d-byte limit the server serves", file.file, len(content), routes.MaxRetainedAssetSize)
		}
		hash := sha256.Sum256(content)
		if storedHash, found := stored[file.key]; found {
			if !bytes.Equal(storedHash, hash[:]) {
				if err := flush(); err != nil {
					return 0, err
				}
			}
			judge(file, hash, storedHash)
			continue
		}
		if len(batch) > 0 && batchBytes+len(content) > assetBatchBytes {
			if err := flush(); err != nil {
				return 0, err
			}
		}
		batch = append(batch, &pendingAsset{file: file, content: content, hash: hash})
		if batchBytes += len(content); batchBytes >= assetBatchBytes {
			if err := flush(); err != nil {
				return 0, err
			}
		}
	}
	if err := flush(); err != nil {
		return 0, err
	}
	return written, nil
}

// Pruned is what a Prune deleted.
type Pruned struct {
	Builds, Assets int64
}

// Prune deletes builds neither live nor among the KeepNewest published or started most recently,
// then deletes assets no build links, in one transaction, holding lockName exclusive, so it waits
// for every publish in flight and none starts until it ends: an asset is deleted only once no build
// links it, and a publish that links one after the prune sees it gone and stores it again. It holds
// lockName and then the server process registry's lock (processes.RegistryKey) before its
// transaction begins (store.Pool.BeginHolding), waiting for each in tries outside any transaction,
// and the transaction takes both at once: a publish that holds lockName for its whole length, and a
// registration or a heartbeat, are waited for outside it, and the registry lock keeps the live
// build read and any registration in separate transactions.
func Prune(ctx context.Context, pool *store.Pool) (Pruned, error) {
	conn, ctx, release, err := holdLock(ctx, pool, lockExclusive, unlockExclusive)
	if err != nil {
		return Pruned{}, fmt.Errorf("lock the dashboard assets: %w", err)
	}
	defer release()
	var pruned Pruned
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if err := processes.LockRegistry(ctx, tx); err != nil {
			return err
		}
		live, err := processes.LiveDashboardBuilds(ctx, tx)
		if err != nil {
			return err
		}
		builds, err := tx.Exec(ctx, `
			delete from dashboard_builds
			where build <> all($1::text[])
			  and build not in (select build from dashboard_builds order by last_started_at desc, build limit $2)`,
			live, KeepNewest)
		if err != nil {
			return fmt.Errorf("prune dashboard builds: %w", err)
		}
		assets, err := tx.Exec(ctx, `
			delete from dashboard_assets a
			where not exists (select from dashboard_build_assets l where l.path = a.path)`)
		if err != nil {
			return fmt.Errorf("prune dashboard assets: %w", err)
		}
		pruned = Pruned{Builds: builds.RowsAffected(), Assets: assets.RowsAffected()}
		return nil
	})
	if err != nil {
		return Pruned{}, err
	}
	return pruned, nil
}

// pruneAssetsKey is lockName exclusive as a prune holds it before its transaction begins: the
// transaction-level form excludes a publish's session-level shared lock (lockShared) as the
// session-level exclusive does.
var pruneAssetsKey = store.AdvisoryKey{
	What:    "the dashboard assets",
	Session: lockExclusive,
	Xact:    `select pg_advisory_xact_lock(hashtext($1))`,
	Unlock:  unlockExclusive,
	Args:    []any{lockName},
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
