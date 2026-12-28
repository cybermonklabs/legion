package architecture

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

const (
	claimFor        = 5 * time.Minute
	claimEvery      = time.Minute
	readers         = 4
	staleAfter      = 24 * time.Hour
	staleCheckEvery = time.Hour
	claimWaitEvery  = 250 * time.Millisecond
	releaseTimeout  = 5 * time.Second
)

const (
	readMessage          = "dispatch architecture: read a source"
	claimFailedMessage   = "dispatch architecture: the claim of an owed read failed; the next wake or the claim each minute tries again"
	releaseFailedMessage = "dispatch architecture: a read's claim was not given back; another read takes the source once the claim ends"
	wakeRefusedMessage   = "dispatch architecture: a wake reached the importer after it began to close; the next process reads each owed source"
	staleMarkedMessage   = "dispatch architecture: marked each source no answer of GitHub reached for a day"
	staleMarkFailed      = "dispatch architecture: the mark of the sources no answer reached for a day failed; the next mark tries again"
	fencedMessage        = "dispatch architecture: another read took the source during this read; this read stored nothing"
	readStoppedMessage   = "dispatch architecture: the process stopped during a read; the source stays owed to the next claim"
)

const claimFree = `(read_claim_until is null or read_claim_until < now())`

const retryAfter = `now() + least(interval '1 hour', interval '1 minute' * power(2, least(read_failures, 6)))`

var errFenced = errors.New("another read took the architecture source; this read stored nothing")

type readClaim struct {
	project string
	id      int64
	repo    string
	token   string
	marks   int64
	saves   int64
	stored  bool
}

func newClaimToken() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

// MarkReached writes, in tx, the mark of each enabled source a grant or an end of the App's access
// reaches: each source on repo when repo is not empty (an event of that repository), else each
// source whose installation is installationID or whose repository's owner is account. The caller's
// transaction is the one that claims the event's delivery, so the mark and the claim commit
// together, and Wake after the commit starts the reads. It locks the rows it marks in the order of
// project_key and id, the order a store's lockProjectSources locks a project's rows in, so the two
// never wait on each other.
func (i *Importer) MarkReached(ctx context.Context, tx pgx.Tx, installationID int64, account, repo string) (int64, error) {
	if !i.HasApp() {
		return 0, nil
	}
	tag, err := tx.Exec(ctx, `
		with locked as materialized (
			select project_key, id from architecture_sources
			where enabled and case
				when $3::text <> '' then lower(repo) = lower($3::text)
				else installation_id = $1 or ($2::text <> '' and lower(split_part(repo, '/', 1)) = lower($2::text))
			end
			order by project_key, id
			for update
		)
		update architecture_sources s
		set read_owed_at = coalesce(s.read_owed_at, now()), read_marks = s.read_marks + 1
		from locked where s.project_key = locked.project_key and s.id = locked.id
	`, installationID, account, repo)
	if err != nil {
		return 0, fmt.Errorf("mark the architecture sources installation %d, account %s or repository %s reaches: %w",
			installationID, githubapp.ShownBody(account), githubapp.ShownBody(repo), err)
	}
	return tag.RowsAffected(), nil
}

// Wake starts reads of the owed sources: up to four reads at once in this process, each of a
// source it claims first. A wake while four reads run makes one of them look again for owed
// sources when it ends its own.
func (i *Importer) Wake() {
	if !i.HasApp() {
		return
	}
	i.drainMu.Lock()
	start := readers - i.draining
	if start == 0 {
		i.wakeAgain = true
	}
	i.draining += start
	i.drainMu.Unlock()
	for started := range start {
		if !i.running.Go(i.drain) {
			i.drainMu.Lock()
			i.draining -= start - started
			i.drainMu.Unlock()
			slog.Warn(wakeRefusedMessage)
			return
		}
	}
}

func (i *Importer) drain() {
	for {
		for i.owner.Err() == nil {
			claim, err := i.claimOwed(i.owner)
			if err != nil {
				if i.owner.Err() == nil {
					slog.Warn(claimFailedMessage, "error", err)
				}
				break
			}
			if claim == nil {
				break
			}
			i.readClaimed(claim)
		}
		i.drainMu.Lock()
		if i.wakeAgain && i.owner.Err() == nil {
			i.wakeAgain = false
			i.drainMu.Unlock()
			continue
		}
		i.draining--
		i.drainMu.Unlock()
		return
	}
}

func (i *Importer) claimOwed(ctx context.Context) (*readClaim, error) {
	claim := &readClaim{token: newClaimToken()}
	found := false
	err := i.inTransaction(ctx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			update architecture_sources s
			set read_claim = $1, read_claim_until = now() + make_interval(secs => $2::double precision)
			from (
				select project_key, id from architecture_sources
				where enabled and read_owed_at is not null
				  and (read_retry_at is null or read_retry_at <= now())
				  and (read_claim_until is null or read_claim_until < now())
				order by read_owed_at, project_key, id
				limit 1
				for update skip locked
			) owed
			where s.project_key = owed.project_key and s.id = owed.id
			returning s.project_key, s.id, s.repo, s.read_marks, s.settings_saves
		`, claim.token, claimFor.Seconds()).Scan(&claim.project, &claim.id, &claim.repo, &claim.marks, &claim.saves)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		found = err == nil
		return err
	})
	if err != nil || !found {
		return nil, err
	}
	return claim, nil
}

// claimForPerson writes a person's mark on an enabled source, and claims its read in the same
// statement when no other read holds the source. A read that holds it was claimed before the mark,
// so its head may be older than the person's call: claimForPerson waits for it to end, then claims
// the read itself. When another read claims the source after the mark, that read's head is newer
// than the call: claimForPerson waits for it to end and answers nil, and the caller answers with
// what that read stored. A claim whose read stopped without giving it back is taken once it lapses.
// Each wait ends with ctx.
func (i *Importer) claimForPerson(ctx context.Context, project, repo string) (*readClaim, error) {
	claim := &readClaim{project: project, repo: repo, token: newClaimToken()}
	var holder *string
	err := i.inTransaction(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			update architecture_sources
			set read_owed_at = coalesce(read_owed_at, now()), read_marks = read_marks + 1,
			    read_claim = case when `+claimFree+` then $3 else read_claim end,
			    read_claim_until = case when `+claimFree+`
			        then now() + make_interval(secs => $4::double precision) else read_claim_until end
			where project_key = $1 and repo = $2 and enabled
			returning id, read_marks, settings_saves, read_claim
		`, project, repo, claim.token, claimFor.Seconds()).Scan(&claim.id, &claim.marks, &claim.saves, &holder)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w enabled for %s from %s", ErrNoSource, project, repo)
	}
	if err != nil {
		return nil, fmt.Errorf("claim the read of %s from %s: %w", project, repo, err)
	}
	if holder != nil && *holder == claim.token {
		return claim, nil
	}
	newer := false
	for {
		if i.afterClaimWaits != nil {
			i.afterClaimWaits()
		}
		if err := clock.Real().Sleep(ctx, claimWaitEvery); err != nil {
			return nil, err
		}
		var current *string
		var lapsed bool
		err = i.store.Pool.QueryRow(ctx, `
			select read_claim, coalesce(read_claim_until < now(), true)
			from architecture_sources where project_key = $1 and id = $2 and enabled
		`, project, claim.id).Scan(&current, &lapsed)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("%w enabled for %s from %s", ErrNoSource, project, repo)
		}
		if err != nil {
			return nil, fmt.Errorf("read the claim of %s from %s: %w", project, repo, err)
		}
		switch {
		case current == nil && newer:
			return nil, nil
		case current != nil && (holder == nil || *current != *holder):
			holder, newer = current, true
			if !lapsed {
				continue
			}
		case current != nil && !lapsed:
			continue
		}
		took := false
		err = i.inTransaction(ctx, func(tx pgx.Tx) error {
			err := tx.QueryRow(ctx, `
				update architecture_sources
				set read_claim = $3, read_claim_until = now() + make_interval(secs => $4::double precision)
				where project_key = $1 and id = $2 and enabled and `+claimFree+`
				returning read_marks, settings_saves
			`, project, claim.id, claim.token, claimFor.Seconds()).Scan(&claim.marks, &claim.saves)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			took = err == nil
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("claim the read of %s from %s: %w", project, repo, err)
		}
		if took {
			return claim, nil
		}
	}
}

// endClaim gives back a claim whose read stored nothing: a read that failed before any store waits
// read_retry_at, and a read the process's stop ended leaves the source to the next claim at once.
// A claim another read took, or a store already gave back, is left as it is.
func (i *Importer) endClaim(claim *readClaim, failed bool) {
	if claim == nil || claim.stored {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), releaseTimeout)
	defer cancel()
	err := i.inTransaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			update architecture_sources
			set read_claim = null, read_claim_until = null,
			    read_failures = read_failures + case when $4 then 1 else 0 end,
			    read_retry_at = case when $4 then `+retryAfter+` else read_retry_at end
			where project_key = $1 and id = $2 and read_claim = $3
		`, claim.project, claim.id, claim.token, failed)
		return err
	})
	if err != nil {
		slog.Warn(releaseFailedMessage, "project", claim.project, "repo", githubapp.ShownBody(claim.repo), "error", err)
	}
}

func (i *Importer) readClaimed(claim *readClaim) {
	ctx, attempt := githubreads.Begin(i.owner, githubreads.ArchitectureImport)
	counted, count := accesslog.CountGitHubCalls(ctx)
	flight, err := i.flight(counted, claim.project, claim.repo, claim)
	githubreads.Finish(i.owner, attempt, i.GitHubReads, nil)
	log := cmp.Or(i.PassLog, slog.Default())
	fields := []any{"project", claim.project, "repo", githubapp.ShownBody(claim.repo),
		"github_requests", count.Load(), "stored", claim.stored}
	switch {
	case err == nil:
		commit := ""
		if flight.source.LastCommit != nil {
			commit = *flight.source.LastCommit
		}
		log.Info(readMessage, append(fields, "commit", commit)...)
	case errors.Is(err, errFenced):
		log.Info(fencedMessage, fields...)
	case i.owner.Err() != nil:
		log.Info(readStoppedMessage, append(fields, "error", err)...)
	default:
		log.Warn(readMessage, append(fields, "error", err)...)
	}
	if i.afterRead != nil {
		i.afterRead(claim, err)
	}
}

// markStale marks, in the database's time, each enabled source with no owed read that no answer of
// GitHub reached for a day, or that the release before marked by setting succeeded_at to null. It
// asks GitHub nothing. It locks the rows it marks in the order of project_key and id, as MarkReached
// does.
func (i *Importer) markStale(ctx context.Context) {
	var marked int64
	err := i.inTransaction(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			with locked as materialized (
				select project_key, id from architecture_sources
				where enabled and read_owed_at is null
				  and (answered_at is null or succeeded_at is null
				       or answered_at < now() - make_interval(secs => $1::double precision))
				order by project_key, id
				for update
			)
			update architecture_sources s
			set read_owed_at = now(), read_marks = s.read_marks + 1
			from locked where s.project_key = locked.project_key and s.id = locked.id
		`, staleAfter.Seconds())
		marked = tag.RowsAffected()
		return err
	})
	log := cmp.Or(i.PassLog, slog.Default())
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			log.Warn(staleMarkFailed, "error", err)
		}
		return
	}
	log.Info(staleMarkedMessage, "sources", marked)
}
