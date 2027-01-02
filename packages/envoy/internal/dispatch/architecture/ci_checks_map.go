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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	ciChecksImportedMessage            = "dispatch: imported the CI checks map"
	ciChecksRefusedMessage             = "dispatch: refused the CI checks map"
	ciChecksDefaultBranchUnreadMessage = "dispatch: read no default branch for the CI checks map"
	ciChecksRetiredMessage             = "dispatch: retired the CI checks map no source on its default branch refreshes"
)

const defaultBranchTTL = time.Hour

func isDispatchEntry(name string, kind notes.Kind) bool {
	return (name == archSubdirName && kind == notes.KindDirectory) ||
		(name == cichecks.FileName && kind == notes.KindFile)
}

type defaultBranchRead struct {
	branch     string
	readAt     time.Time
	failed     bool
	unanswered bool
	seq        uint64
}

func (r defaultBranchRead) answers(now time.Time) bool {
	return !r.failed && r.branch != "" && now.Sub(r.readAt) < defaultBranchTTL
}

type defaultBranchState struct {
	began uint64
	held  defaultBranchRead
}

// mapAuthority answers the repository's default branch and whether branch is it, from the read the
// process holds while it is an hour old at most, else from a read of the repository object. The
// third result says the read still owes the map because GitHub did not answer its metadata
// request. A definitive refusal gives no map authority and schedules no retry by itself.
func (i *Importer) mapAuthority(ctx context.Context, token, owner, name, mapRepo, branch string) (string, bool, bool) {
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
		return named, named == branch, false
	}
	state.began++
	seq := state.began
	i.defaultBranchesMu.Unlock()

	repository, err := i.github.Repository(ctx, token, owner, name)
	if err != nil {
		githubreads.NoteFailure(ctx, err)
	}
	i.defaultBranchesMu.Lock()
	defer i.defaultBranchesMu.Unlock()
	switch {
	case seq < state.held.seq:
	case err == nil:
		state.held = defaultBranchRead{branch: repository.DefaultBranch, readAt: now, seq: seq}
	default:
		if !state.held.failed {
			slog.Warn(ciChecksDefaultBranchUnreadMessage, append([]any{"repo", mapRepo}, apirefusal.LogFields(err)...)...)
		}
		state.held = defaultBranchRead{failed: true, unanswered: !errors.Is(err, githubapp.ErrRepositoryUnreadable), seq: seq}
	}
	if !state.held.answers(now) {
		return "", false, state.held.unanswered
	}
	return state.held.branch, state.held.branch == branch, false
}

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

// readCIChecksMap reads the source's CI checks map at commit. It takes the map's blob from known
// when a read GitHub stopped answering got it already, and keeps the blob it reads in known.
func (i *Importer) readCIChecksMap(
	ctx context.Context,
	token, owner, name, mapRepo, commit string,
	mapEntry *githubapp.DirFile, known map[string][]byte,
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
	blobs, err := i.github.DirFilesFrom(ctx, token, owner, name, githubapp.Dir{Files: []githubapp.DirFile{*mapEntry}}, known)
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

type refusedCIChecksMap struct {
	commit, blob string
}

func (i *Importer) logRefusedMap(mapRepo, commit, blob string, reason error) {
	slog.Warn(ciChecksRefusedMessage, "repo", mapRepo, "commit", commit, "reason", reason.Error())
	i.keepRefusedMap(mapRepo, commit, blob)
}

func (i *Importer) keepRefusedMap(mapRepo, commit, blob string) {
	i.refusedMaps.Store(mapRepo, refusedCIChecksMap{commit: commit, blob: blob})
}

func (i *Importer) refusedBlob(mapRepo, blob string) bool {
	held, ok := i.refusedMaps.Load(mapRepo)
	return ok && held.(refusedCIChecksMap).blob == blob
}

func (i *Importer) refusedAtCommit(mapRepo, commit string) bool {
	held, ok := i.refusedMaps.Load(mapRepo)
	return ok && held.(refusedCIChecksMap).commit == commit
}

type ciChecksMapHead struct {
	id       int64
	blob     string
	oldNames int
	commit   string
}

func (h *ciChecksMapHead) write(repo, commit string) *ciChecksMapWrite {
	return &ciChecksMapWrite{id: h.id, repo: repo, commitSHA: commit, blobSHA: h.blob, oldNames: h.oldNames}
}

func (i *Importer) ciChecksMapRead(ctx context.Context, repo string) (int64, *ciChecksMapHead, error) {
	var seq int64
	var id *int64
	var blob, commit *string
	var oldNames int
	err := store.AsOwnerIn(ctx, i.store.Pool, store.OwnerKeepsCheckMaps, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select nextval('ci_check_map_read_seq'), m.id, m.blob_sha, h.commit_sha,
				(select count(*) from jsonb_object_keys(m.entries))
			from (select 1) one
			left join ci_check_map_heads h on h.repo = $1
			left join ci_check_maps m on m.id = h.map_id
		`, repo).Scan(&seq, &id, &blob, &commit, &oldNames)
	})
	if err != nil {
		return 0, nil, fmt.Errorf("read the head CI checks map of %s: %w", repo, err)
	}
	if id == nil {
		return seq, nil, nil
	}
	return seq, &ciChecksMapHead{id: *id, blob: *blob, oldNames: oldNames, commit: *commit}, nil
}

func (i *Importer) storedCIChecksMap(ctx context.Context, repo, commit, blob string) (*ciChecksMapWrite, error) {
	var id int64
	var oldNames int
	err := store.AsOwnerIn(ctx, i.store.Pool, store.OwnerKeepsCheckMaps, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select id, (select count(*) from jsonb_object_keys(entries)) from ci_check_maps where repo = $1 and blob_sha = $2
		`, repo, blob).Scan(&id, &oldNames)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the CI checks map of %s at blob %q: %w", repo, blob, err)
	}
	return &ciChecksMapWrite{id: id, repo: repo, commitSHA: commit, blobSHA: blob, oldNames: oldNames}, nil
}

// HeadChecksMapStandsAt says whether the CI checks map of repo, lower-case owner/name, is the one read at commit.
func HeadChecksMapStandsAt(ctx context.Context, q store.Queryer, repo, commit string) (stands bool, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerKeepsCheckMaps, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select exists (select from ci_check_map_heads
			where repo = $1 and map_id is not null and commit_sha = $2)`, repo, commit).Scan(&stands)
	})
	if err != nil {
		return false, fmt.Errorf("read whether the CI checks map of %s stands at %s: %w", repo, commit, err)
	}
	return stands, nil
}

func writeCIChecksMap(ctx context.Context, tx pgx.Tx, write *ciChecksMapWrite) (moved, added bool, err error) {
	if write == nil {
		return false, false, nil
	}
	err = store.AsOwner(ctx, tx, store.OwnerKeepsCheckMaps, func(tx pgx.Tx) (err error) {
		moved, added, err = storeCIChecksMap(ctx, tx, write)
		return err
	})
	return moved, added, err
}

func storeCIChecksMap(ctx context.Context, tx pgx.Tx, write *ciChecksMapWrite) (moved, added bool, err error) {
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

func sameMap(a, b *int64) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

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
