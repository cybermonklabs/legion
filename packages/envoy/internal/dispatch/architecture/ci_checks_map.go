package architecture

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

const (
	ciChecksImportedMessage            = "dispatch: imported the CI checks map"
	ciChecksRefusedMessage             = "dispatch: refused the CI checks map"
	ciChecksDefaultBranchUnreadMessage = "dispatch: read no default branch for the CI checks map"
	ciChecksRetiredMessage             = "dispatch: retired the CI checks map no source on its default branch refreshes"
)

// defaultBranchTTL is how long the importer believes a read of a repository's default branch that
// answered, so a pass over unchanged heads asks GitHub nothing more for the repository within the
// hour, and a change of a repository's default branch moves the authority over its CI checks map
// within the hour. Syncs of one repository that find no such read each make one.
const defaultBranchTTL = time.Hour

// isDispatchEntry is the keep rule of a sync's first listing, the one of .dispatch: the
// architecture subtree, whose id says whether the notes moved, and the CI checks map.
func isDispatchEntry(name string, kind notes.Kind) bool {
	return (name == archSubdirName && kind == notes.KindDirectory) ||
		(name == cichecks.FileName && kind == notes.KindFile)
}

// defaultBranchRead is one read of a repository's default branch: the branch GitHub named and when
// the read began, or, where the read failed, failed and no branch; and its place among the reads of
// the repository this process began (seq).
type defaultBranchRead struct {
	branch string
	readAt time.Time
	failed bool
	seq    uint64
}

// answers reports whether r names a default branch the importer still believes at now.
func (r defaultBranchRead) answers(now time.Time) bool {
	return !r.failed && r.branch != "" && now.Sub(r.readAt) < defaultBranchTTL
}

// defaultBranchState is what the importer holds of one repository's default branch: how many reads
// of it this process began (began), and the read every sync decides by (held).
type defaultBranchState struct {
	began uint64
	held  defaultBranchRead
}

// mapAuthority answers the default branch of the repository owner/name (mapRepo, its key) as the
// importer believes it, "" where it believes none, and whether branch, a source's branch, is it: the
// one branch whose .dispatch/ci-checks.yaml the repository's map head takes, since sources of one
// repository on two branches would otherwise each put their own version back on every pass. The
// importer reads the default branch from the repository object (githubapp.Client.Repository)
// under the sync's token and believes a read that answered for defaultBranchTTL on its clock. Two
// syncs of one repository can read it at once, and the read that began later can answer first, so
// a read replaces the held one only where it began later: neither an older answer nor an older
// failure replaces a newer read, and each sync decides by the held read once its own read is done,
// never by its own answer. A held read that failed names no default branch, so the sync writes no
// map head: the failure is noted as a failed GitHub read, logged once until a read answers, and the
// next sync reads again.
func (i *Importer) mapAuthority(ctx context.Context, token, owner, name, mapRepo, branch string) (string, bool) {
	now := cmp.Or[clock.Clock](i.Clock, clock.Real()).Now()
	i.defaultBranchesMu.Lock()
	if i.defaultBranches == nil {
		i.defaultBranches = map[string]*defaultBranchState{}
	}
	state := i.defaultBranches[mapRepo]
	if state == nil {
		state = &defaultBranchState{}
		i.defaultBranches[mapRepo] = state
	}
	if state.held.answers(now) {
		named := state.held.branch
		i.defaultBranchesMu.Unlock()
		return named, named == branch
	}
	state.began++
	seq := state.began
	i.defaultBranchesMu.Unlock()

	repository, err := i.github.Repository(ctx, token, owner, name)
	named := repository.DefaultBranch
	if err != nil {
		githubreads.NoteFailure(ctx, err)
	}
	i.defaultBranchesMu.Lock()
	defer i.defaultBranchesMu.Unlock()
	switch {
	case seq < state.held.seq:
	case err == nil:
		state.held = defaultBranchRead{branch: named, readAt: now, seq: seq}
	default:
		if !state.held.failed {
			slog.Warn(ciChecksDefaultBranchUnreadMessage, "repo", mapRepo, "error", err.Error())
		}
		state.held = defaultBranchRead{failed: true, seq: seq}
	}
	if !state.held.answers(now) {
		return "", false
	}
	return state.held.branch, state.held.branch == branch
}

// sourceImports reports whether an enabled architecture source of the repository whose key is repo
// (refs.RepoKey), of any project, imports branch. A source's stored owner/name may end in .git,
// which the key trims, so both spellings of the name match.
func (i *Importer) sourceImports(ctx context.Context, repo, branch string) (bool, error) {
	var found bool
	err := i.store.Pool.QueryRow(ctx, `
		select exists (
			select 1 from architecture_sources
			where enabled and lower(repo) in ($1, $1 || '.git') and branch = $2
		)
	`, repo, branch).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("find a source of %s on %s: %w", repo, branch, err)
	}
	return found, nil
}

// ciChecksMapWrite is the version of a repository's CI checks map a sync names in the repository's
// head row, in the transaction of the write that ends the sync: the repository's key
// (refs.RepoKey), the commit the sync read, the file's blob id, empty where the commit holds no
// file, and the count of the version's old names, which the log line of a moved head row states.
// id is the ci_check_maps row of the version where the table holds it already (ciChecksMapRead,
// storedCIChecksMap), and 0 for a version the sync read from GitHub, which the write stores as a
// new row from parsed. readSeq is the sync's place in the order of the importer's reads
// (ciChecksMapRead): sources of one repository in two projects write one head row and share no
// source row, so the head row keeps the version of the newest read. retiredFor, where it is not
// empty, is the default branch no enabled source of the repository imports: the write then retires
// the head row, which names no version after it, and names none of its own.
type ciChecksMapWrite struct {
	id         int64
	repo       string
	commitSHA  string
	blobSHA    string
	oldNames   int
	parsed     cichecks.Map
	readSeq    int64
	retiredFor string
}

// readCIChecksMap reads and checks .dispatch/ci-checks.yaml, the file at commit that mapEntry
// lists, as a new version of mapRepo's CI checks map: syncOnce calls it only where the file is
// another version than the repository's head row names and the table holds no version of its blob
// id. A commit holding no file (a nil mapEntry) is the empty map with an empty blob id. A file that
// breaks a rule of cichecks.Parse, its size among them, is logged and skipped, so the rest of the
// sync goes on, and the blob this process refused last for the repository is skipped again with no
// read and no log (Importer.refusedMaps). A failed GitHub read is returned, to fail the sync.
//
// The file's checks member maps an old check-run name to the check runs that prove it now. An
// entry names only check runs that each prove the old name, never a roll-up of other jobs and
// never a packed leg whose tests move from run to run: Parse cannot tell either from a name, so
// the rule is the file's writer's. Parse refuses the merge window's and the merge bot's own checks
// as a mapped name and as an apps or workflows name, since their runs prove no check.
func (i *Importer) readCIChecksMap(
	ctx context.Context,
	token, owner, name, mapRepo, commit string,
	mapEntry *githubapp.DirFile,
) (*ciChecksMapWrite, error) {
	if mapEntry == nil {
		return &ciChecksMapWrite{
			repo:      mapRepo,
			commitSHA: commit,
			parsed:    cichecks.Map{Apps: map[string]int64{}, Checks: map[string][]string{}, Workflows: map[string]string{}},
		}, nil
	}
	if i.refusedBlob(mapRepo, mapEntry.SHA) {
		i.keepRefusedMap(mapRepo, commit, mapEntry.SHA)
		return nil, nil
	}
	if err := notes.CheckSize(cichecks.Path, mapEntry.Size); err != nil {
		i.logRefusedMap(mapRepo, commit, mapEntry.SHA, err)
		return nil, nil
	}
	blobs, err := i.github.DirFiles(ctx, token, owner, name, githubapp.Dir{Files: []githubapp.DirFile{*mapEntry}})
	if err != nil {
		if errors.Is(err, notes.ErrFileTooLarge) {
			i.logRefusedMap(mapRepo, commit, mapEntry.SHA, err)
			return nil, nil
		}
		return nil, err
	}
	parsed, err := cichecks.Parse(blobs[cichecks.FileName])
	if err != nil {
		i.logRefusedMap(mapRepo, commit, mapEntry.SHA, err)
		return nil, nil
	}
	return &ciChecksMapWrite{
		repo: mapRepo, commitSHA: commit, blobSHA: mapEntry.SHA, oldNames: len(parsed.Checks), parsed: parsed,
	}, nil
}

// refusedCIChecksMap is the blob of a repository's .dispatch/ci-checks.yaml this process refused
// last, and the newest commit it listed that blob at (Importer.refusedMaps).
type refusedCIChecksMap struct {
	commit, blob string
}

// logRefusedMap logs the refusal of blob, the file at commit of mapRepo, for reason, and keeps it
// in Importer.refusedMaps. A refused file fails no sync.
func (i *Importer) logRefusedMap(mapRepo, commit, blob string, reason error) {
	slog.Warn(ciChecksRefusedMessage, "repo", mapRepo, "commit", commit, "reason", reason.Error())
	i.keepRefusedMap(mapRepo, commit, blob)
}

// keepRefusedMap keeps blob as the refused file of mapRepo, listed at commit.
func (i *Importer) keepRefusedMap(mapRepo, commit, blob string) {
	i.refusedMaps.Store(mapRepo, refusedCIChecksMap{commit: commit, blob: blob})
}

// refusedBlob answers whether blob is the file of mapRepo this process refused last.
func (i *Importer) refusedBlob(mapRepo, blob string) bool {
	held, ok := i.refusedMaps.Load(mapRepo)
	return ok && held.(refusedCIChecksMap).blob == blob
}

// refusedAtCommit answers whether this process refused the file of mapRepo it listed at commit.
func (i *Importer) refusedAtCommit(mapRepo, commit string) bool {
	held, ok := i.refusedMaps.Load(mapRepo)
	return ok && held.(refusedCIChecksMap).commit == commit
}

// ciChecksMapHead is the version of a repository's CI checks map that its head row names: its
// ci_check_maps row, the file's blob id, empty for the version of a commit that held no file, the
// count of its old names, and the commit the row's newest read read, which holds that version.
type ciChecksMapHead struct {
	id       int64
	blob     string
	oldNames int
	commit   string
}

// write is the write of h for a sync of repo at commit: the version h names, at commit.
func (h *ciChecksMapHead) write(repo, commit string) *ciChecksMapWrite {
	return &ciChecksMapWrite{id: h.id, repo: repo, commitSHA: commit, blobSHA: h.blob, oldNames: h.oldNames}
}

// ciChecksMapRead is a sync's read of repo's map head, made before the sync asks GitHub for its
// branch's head: the sync's place in the order of the importer's reads, which nextval of
// ci_check_map_read_seq gives every process from one sequence, and the head row's version, nil where
// the repository has no head row or its row is retired.
func (i *Importer) ciChecksMapRead(ctx context.Context, repo string) (int64, *ciChecksMapHead, error) {
	var seq int64
	var id *int64
	var blob, commit *string
	var oldNames int
	err := i.store.Pool.QueryRow(ctx, `
		select nextval('ci_check_map_read_seq'), m.id, m.blob_sha, h.commit_sha,
			(select count(*) from jsonb_object_keys(m.entries))
		from (select 1) one
		left join ci_check_map_heads h on h.repo = $1
		left join ci_check_maps m on m.id = h.map_id
	`, repo).Scan(&seq, &id, &blob, &commit, &oldNames)
	if err != nil {
		return 0, nil, fmt.Errorf("read the head CI checks map of %s: %w", repo, err)
	}
	if id == nil {
		return seq, nil, nil
	}
	return seq, &ciChecksMapHead{id: *id, blob: *blob, oldNames: oldNames, commit: *commit}, nil
}

// storedCIChecksMap is the version of the CI checks map of repo whose blob id is blob, as
// ci_check_maps holds it, for a sync at commit to name in the head row; nil where the table holds
// no such version.
func (i *Importer) storedCIChecksMap(ctx context.Context, repo, commit, blob string) (*ciChecksMapWrite, error) {
	var id int64
	var oldNames int
	err := i.store.Pool.QueryRow(ctx, `
		select id, (select count(*) from jsonb_object_keys(entries)) from ci_check_maps where repo = $1 and blob_sha = $2
	`, repo, blob).Scan(&id, &oldNames)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the CI checks map of %s at blob %q: %w", repo, blob, err)
	}
	return &ciChecksMapWrite{id: id, repo: repo, commitSHA: commit, blobSHA: blob, oldNames: oldNames}, nil
}

// writeCIChecksMap writes write, where it is not nil, in tx, unless the repository's head row
// holds a later read than write's (readSeq), which leaves the row as it is and stores nothing: it
// stores write's version as a new row of ci_check_maps where write holds no row's id
// (insertCIChecksMap, added), and points the head row at that version, with write's commit and
// read. A retirement (retiredFor) stores a head row that names no version, with write's read,
// whether the row named a version, named none already, or was absent: a read that found no source
// on the default branch is as new a read as a version's, so an older read never puts a version
// back over it. moved is a head row that names another version, or none, than the row write
// replaced named, as lockCIChecksMapHead read it under the lock the write holds.
func writeCIChecksMap(ctx context.Context, tx pgx.Tx, write *ciChecksMapWrite) (moved, added bool, err error) {
	if write == nil {
		return false, false, nil
	}
	priorID, priorSeq, err := lockCIChecksMapHead(ctx, tx, write.repo)
	if err != nil {
		return false, false, err
	}
	if priorSeq > write.readSeq {
		return false, false, nil
	}
	var mapID *int64
	var commit *string
	if write.retiredFor == "" {
		id := write.id
		if id == 0 {
			if id, added, err = insertCIChecksMap(ctx, tx, write); err != nil {
				return false, false, err
			}
		}
		mapID, commit = &id, &write.commitSHA
	}
	if _, err := tx.Exec(ctx, `
		update ci_check_map_heads
		set map_id = $2::bigint, commit_sha = $3::text, read_seq = $4,
		    updated_at = case when map_id is not distinct from $2::bigint then updated_at else now() end
		where repo = $1
	`, write.repo, mapID, commit, write.readSeq); err != nil {
		return false, false, fmt.Errorf("write the CI checks map head of %s: %w", write.repo, err)
	}
	return !sameMap(priorID, mapID), added, nil
}

// lockCIChecksMapHead locks repo's head row in tx and answers the version it names, nil for none,
// and its read_seq. A repository with no head row takes one naming no version at read_seq 0 first,
// so the lock holds whichever process inserts the row: where another process inserted it since
// this one looked, the insert waits for that process's commit and adds nothing, and the lock reads
// what that process wrote.
func lockCIChecksMapHead(ctx context.Context, tx pgx.Tx, repo string) (*int64, int64, error) {
	var mapID *int64
	var readSeq int64
	lock := func() error {
		return tx.QueryRow(ctx, `
			select map_id, read_seq from ci_check_map_heads where repo = $1 for update
		`, repo).Scan(&mapID, &readSeq)
	}
	err := lock()
	if errors.Is(err, pgx.ErrNoRows) {
		if _, err := tx.Exec(ctx, `
			insert into ci_check_map_heads (repo, read_seq) values ($1, 0) on conflict (repo) do nothing
		`, repo); err != nil {
			return nil, 0, fmt.Errorf("add the CI checks map head of %s: %w", repo, err)
		}
		err = lock()
	}
	if err != nil {
		return nil, 0, fmt.Errorf("lock the CI checks map head of %s: %w", repo, err)
	}
	return mapID, readSeq, nil
}

// sameMap reports whether a and b name the same version, or both none.
func sameMap(a, b *int64) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// insertCIChecksMap stores write's version as a new row of ci_check_maps in tx, and answers the
// row's id and whether this insert added it: a version of the same repository and blob id that
// another sync stored first adds no row, and its id is that row's.
func insertCIChecksMap(ctx context.Context, tx pgx.Tx, write *ciChecksMapWrite) (int64, bool, error) {
	appsJSON, err := json.Marshal(write.parsed.Apps)
	if err != nil {
		return 0, false, fmt.Errorf("encode CI checks map apps: %w", err)
	}
	entriesJSON, err := json.Marshal(write.parsed.Checks)
	if err != nil {
		return 0, false, fmt.Errorf("encode CI checks map entries: %w", err)
	}
	workflowsJSON, err := json.Marshal(write.parsed.Workflows)
	if err != nil {
		return 0, false, fmt.Errorf("encode CI checks map workflows: %w", err)
	}
	var creatorLogin *string
	var creatorID *int64
	if creator := write.parsed.StatusCreator; creator != nil {
		creatorLogin, creatorID = &creator.Login, &creator.ID
	}
	var id int64
	err = tx.QueryRow(ctx, `
		insert into ci_check_maps (repo, commit_sha, blob_sha, app_id, apps, entries, workflows, status_creator_login, status_creator_id)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		on conflict (repo, blob_sha) do nothing
		returning id
	`, write.repo, write.commitSHA, write.blobSHA, write.parsed.AppID, appsJSON, entriesJSON, workflowsJSON,
		creatorLogin, creatorID).Scan(&id)
	added := err == nil
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `
			select id from ci_check_maps where repo = $1 and blob_sha = $2
		`, write.repo, write.blobSHA).Scan(&id)
	}
	if err != nil {
		return 0, false, fmt.Errorf("record CI checks map for %s at %s: %w", write.repo, write.commitSHA, err)
	}
	return id, added, nil
}

// logStoredCIChecksMap logs write once its transaction committed it, where the repository's head
// row moved to its version or to none (moved): the repository, and the commit, the count of old
// names and whether the version is a row the write added (added), or the default branch no source
// imports. A write that moved no head row logs nothing.
func logStoredCIChecksMap(write *ciChecksMapWrite, moved, added bool) {
	if !moved {
		return
	}
	if write.retiredFor != "" {
		slog.Warn(ciChecksRetiredMessage, "repo", write.repo, "default_branch", write.retiredFor)
		return
	}
	slog.Info(ciChecksImportedMessage, "repo", write.repo, "commit", write.commitSHA, "old_names", write.oldNames, "new", added)
}
