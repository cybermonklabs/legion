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
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	lapsedMessage        = "dispatch architecture: a read's claim was too old to begin its read; it asked GitHub nothing and gave the claim back"
	readStoppedMessage   = "dispatch architecture: the process stopped during a read; the source stays owed to the next claim"
	partsUnkeptMessage   = "dispatch architecture: a read the database failed did not keep the parts it got; the next read asks GitHub for them again"
)

// readsEnded holds once no read holds the source, or the read whose claim holds it may ask GitHub
// nothing more: a read's requests end syncTimeout after its claim (readWindow), claimFor -
// syncTimeout before the claim's end. A person's sync takes no claim before then, so it cuts none
// of a read's requests; a read still storing then, which its claim allows until the claim's end,
// loses the claim to the person's sync and stores nothing (errFenced), and the person's own read
// stores the answer. A read of the person's process that a failure of the database ended
// (keepClaim) asks nothing more too; the statements that use readsEnded also take its claim.
var readsEnded = fmt.Sprintf(`(read_claim_until is null or read_claim_until <= now() + make_interval(secs => %d))`,
	int((claimFor - syncTimeout).Seconds()))

// keepClaim records the claim of a read of this process that a failure of the database ended with
// the claim kept (endRead), until the claim ends. That read asks GitHub nothing more, so a person's
// sync in this process takes its claim at once (keptClaims), as main's sync reads again at once
// after a failed commit; a person's sync in another process cannot know that the read ended, and
// waits for the read's time to pass, 2 minutes after the claim. It forgets the kept claims that
// ended first, so a process whose reads fail on the database and that no person's sync reaches
// keeps only the claims of the last 5 minutes.
func (i *Importer) keepClaim(claim *readClaim) {
	i.keptMu.Lock()
	defer i.keptMu.Unlock()
	if i.kept == nil {
		i.kept = map[string]time.Time{}
	}
	now := time.Now()
	i.forgetEndedClaimsLocked(now)
	i.kept[claim.token] = now.Add(claimFor)
}

// keepsClaim says a read that ended with err keeps its claim (endRead): a failure of the database
// ended it, an error the source's row does not record, while the process runs.
func (i *Importer) keepsClaim(err error) bool {
	return err != nil && !storedNothing(err) && !errors.Is(err, ErrNoSource) && i.owner.Err() == nil
}

// keepReadParts stores the parts a read got (read_parts) when a failure of the database ended it
// with its claim kept and nothing of its end stored (endRead): GitHub answered every request of
// those parts, so the read after the claim ends takes them, asks GitHub for none of them again, and
// makes no probe the read made (Probed). It writes under the read's claim and settings_saves, as
// the read's end would, with the source's last_sync_at, which the read did not move, so the next
// read takes the parts as those of the source's last read (loadSourceWhere). It gives back no claim
// and writes nothing else. A failure of this write leaves the parts the read began with.
func (i *Importer) keepReadParts(ctx context.Context, source loadedSource, claim *readClaim) {
	kept, err := source.kept.stored()
	if err == nil {
		_, err = i.store.Pool.Exec(ctx, `
			update architecture_sources
			set read_parts = $3::jsonb || jsonb_build_object('synced_at', last_sync_at)
			where project_key = $1 and id = $2 and read_claim = $4 and settings_saves = $5
			  and read_claim_until > clock_timestamp()
		`, source.Project, source.ID, kept, claim.token, claim.saves)
	}
	if err != nil {
		cmp.Or(i.PassLog, slog.Default()).Warn(partsUnkeptMessage, "project", source.Project, "repo", source.Repo, "error", err)
	}
}

// keptClaims answers the claims keepClaim recorded that have not ended, and forgets the others.
func (i *Importer) keptClaims() []string {
	i.keptMu.Lock()
	defer i.keptMu.Unlock()
	i.forgetEndedClaimsLocked(time.Now())
	tokens := make([]string, 0, len(i.kept))
	for token := range i.kept {
		tokens = append(tokens, token)
	}
	return tokens
}

func (i *Importer) forgetEndedClaimsLocked(now time.Time) {
	for token, until := range i.kept {
		if now.After(until) {
			delete(i.kept, token)
		}
	}
}

// retryAfter is when a read GitHub did not answer is read again: 15 minutes after the first such
// read, then 30 minutes, then each hour, never sooner than main's pass interval of 5 minutes. Main
// reads the source again 4.5 to 5 minutes after its last pass ended, plus the time its next pass
// spends on the sources before it, so no fixed delay follows main's next read on every path.
const retryAfter = `now() + least(interval '1 hour', interval '15 minutes' * power(2, least(read_failures, 6)))`

// grantDue selects a source whose last answer refused the App's access and that a grant reached
// since that read began (answerColumns clears an older grant), once the answer is 5 minutes old: the
// grant (the App installed or unsuspended, repositories added, new permissions accepted) may have
// restored the access. Such a source is otherwise read only when an event marks it owed (a push, a
// save in Settings, a person's sync) or the daily mark finds no answer for a day (markStale).
const grantDue = `(grant_owed_at is not null and failed_tree_kind = '` + failedAuthority + `' and ` + currentFailure + `
	and answered_at <= now() - interval '5 minutes')`

// notesRefused holds while the source's last read refused its notes for what they hold (a parse
// failure or a size limit) at the tree it read, as the release before's currentFailure with
// succeeded_at set: a save in Settings clears the refusal (the settings trigger), and the release
// before's push sets succeeded_at to null. That release reads such a source at no pass while its
// push intake runs. An authority failure records its kind on the same columns and is no refusal of
// the notes.
const notesRefused = `coalesce(` + currentFailure + ` and succeeded_at is not null and failed_tree_kind is distinct from '` + failedAuthority + `', false)`

var errFenced = errors.New("another read took the architecture source; this read stored nothing")

var errClaimLapsed = errors.New("the read's claim was too old to begin its read; it asked GitHub nothing")

// readClaim is a read's claim of a source. stored says the read wrote its end to the row (an answer
// or a failure), which gave the claim back; answered says that end was an answer, which covers the
// marks the claim read.
type readClaim struct {
	project  string
	id       int64
	repo     string
	token    string
	marks    int64
	saves    int64
	stored   bool
	answered bool
	retryMap bool
}

func newClaimToken() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

// CanMarkGrant reports whether the importer can mark a source without making a GitHub read.
func (i *Importer) CanMarkGrant() bool { return i != nil }

// MarkGranted records a grant on the enabled sources it reaches. The next independently claimed
// read can clear the mark. The grant does not set read_owed_at or extend an active read's work; a
// source whose last answer refused the App's access is due on the mark alone (grantDue).
func (i *Importer) MarkGranted(ctx context.Context, tx pgx.Tx, installationID int64, account string, repositories []string) error {
	if !i.CanMarkGrant() {
		return nil
	}
	_, err := tx.Exec(ctx, `
		with locked as materialized (
			select project_key, id from architecture_sources
			where enabled and case
				when $3::text[] is not null then lower(repo) in (select lower(name) from unnest($3::text[]) as added(name))
				else installation_id = $1 or ($2::text <> '' and lower(split_part(repo, '/', 1)) = lower($2::text))
			end
			order by project_key, id
			for update
		)
		update architecture_sources s set grant_owed_at = clock_timestamp()
		from locked where s.project_key = locked.project_key and s.id = locked.id
	`, installationID, account, repositories)
	if err != nil {
		return fmt.Errorf("mark an architecture grant on installation %d: %w", installationID, err)
	}
	return nil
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
			set read_claim = $1, read_claim_until = now() + make_interval(secs => $2::double precision),
			    read_owed_at = coalesce(s.read_owed_at, now())
			from (
				select project_key, id from architecture_sources
				where enabled and (read_owed_at is not null or `+grantDue+`)
				  and (read_retry_at is null or read_retry_at <= now())
				  and (read_claim_until is null or read_claim_until < now())
				order by coalesce(read_owed_at, grant_owed_at), project_key, id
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

// personMark is the mark a person's sync wrote on a source: marks is the read_marks the mark made.
// A stored answer covers the mark once answered_marks reaches it, since that answer's read claimed
// the source after the mark, at the settings the mark saw or later ones.
type personMark struct {
	project string
	repo    string
	id      int64
	marks   int64
}

// claimForPerson writes a person's mark on the source, turned off in Settings or not, and claims
// its read in the same statement unless a read holds the source and may still ask GitHub
// (readsEnded). That read keeps its claim, so none of its requests is cut, and claimForPerson
// answers no claim: the person waits for an answer that covers the mark, and reads the source
// itself once that read ends or may ask GitHub nothing more (awaitAnswer), as a person's sync on
// main waits for the read its process runs and then looks the head up again. A read still storing
// then loses its claim and stores nothing.
func (i *Importer) claimForPerson(ctx context.Context, project, repo string) (*personMark, *readClaim, error) {
	claim := &readClaim{project: project, repo: repo, token: newClaimToken()}
	tx, err := i.store.Pool.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := duty.CheckFence(ctx, tx); err != nil {
			return err
		}
		return store.LockOwner(ctx, tx, store.ProjectOwner(project))
	})
	if err != nil {
		return nil, nil, fmt.Errorf("begin the read claim of %s from %s: %w", project, repo, err)
	}
	defer tx.Rollback(ctx)
	var took bool
	err = tx.QueryRow(ctx, `
		update architecture_sources
		set read_owed_at = coalesce(read_owed_at, now()), read_marks = read_marks + 1,
		    read_claim = case when `+readsEnded+` or read_claim = any($5::text[]) then $3 else read_claim end,
		    read_claim_until = case when `+readsEnded+` or read_claim = any($5::text[])
		        then now() + make_interval(secs => $4::double precision) else read_claim_until end
		where project_key = $1 and repo = $2
		returning id, read_marks, settings_saves, read_claim is not distinct from $3
	`, project, repo, claim.token, claimFor.Seconds(), i.keptClaims()).Scan(&claim.id, &claim.marks, &claim.saves, &took)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, fmt.Errorf("%w for %s from %s", ErrNoSource, project, repo)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("claim the read of %s from %s: %w", project, repo, err)
	}
	mark := &personMark{project: project, repo: repo, id: claim.id, marks: claim.marks}
	if !took {
		return mark, nil, nil
	}
	return mark, claim, nil
}

// awaitAnswer waits for a stored answer that covers a person's mark, and answers that stored row,
// read in the statement that finds the cover, once one is stored, with the failure the answer
// stored (storedFailure), as the read's own process answers with its error. A read that ends with
// no stored answer (one a save in Settings fenced, one GitHub did not answer, one a stop ended)
// covers nothing, and a save in Settings sets answered_marks to 0, so only an answer for the
// settings in force covers the mark. Once the read that holds the source may ask GitHub nothing
// more (readsEnded) and no stored answer covers the mark, awaitAnswer claims the read itself, in a
// statement that requires the mark still unanswered, so it starts no read once another read served
// the mark. A source moved to another repository is errSourceMoved. The wait ends with ctx.
func (i *Importer) awaitAnswer(ctx context.Context, mark *personMark) (*readClaim, *coveredAnswer, error) {
	for {
		if err := clock.Real().Sleep(ctx, claimWaitEvery); err != nil {
			return nil, nil, err
		}
		claim := &readClaim{project: mark.project, id: mark.id, repo: mark.repo, token: newClaimToken()}
		took := false
		err := i.inTransaction(ctx, func(tx pgx.Tx) error {
			err := tx.QueryRow(ctx, `
				update architecture_sources
				set read_owed_at = coalesce(read_owed_at, now()),
				    read_claim = $3, read_claim_until = now() + make_interval(secs => $4::double precision)
				where project_key = $1 and id = $2 and (`+readsEnded+` or read_claim = any($6::text[])) and answered_marks < $5
				returning read_marks, settings_saves
			`, mark.project, mark.id, claim.token, claimFor.Seconds(), mark.marks, i.keptClaims()).Scan(&claim.marks, &claim.saves)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			took = err == nil
			return err
		})
		if err != nil {
			return nil, nil, fmt.Errorf("claim the read of %s from %s: %w", mark.project, mark.repo, err)
		}
		if took {
			return claim, nil, nil
		}
		var class *string
		covered, err := scanOneSource(i.store.Pool.QueryRow(ctx, `
			select `+SourceColumns+`, case when answered_at = last_sync_at then last_error_class end
			from architecture_sources where project_key = $1 and id = $2 and answered_marks >= $3
		`, mark.project, mark.id, mark.marks), mark.project+" from "+mark.repo, &class)
		if err == nil {
			if covered.Repo != mark.repo {
				return nil, nil, errSourceMoved
			}
			answer := &coveredAnswer{source: covered}
			if covered.LastError != nil {
				answer.err = &storedFailure{message: *covered.LastError, class: classError(class)}
			}
			return nil, answer, nil
		}
		if !errors.Is(err, ErrNoSource) {
			return nil, nil, fmt.Errorf("read the answer of %s from %s: %w", mark.project, mark.repo, err)
		}
		var exists bool
		if err := i.store.Pool.QueryRow(ctx, `
			select exists (select from architecture_sources where project_key = $1 and id = $2)
		`, mark.project, mark.id).Scan(&exists); err != nil {
			return nil, nil, fmt.Errorf("read the answer of %s from %s: %w", mark.project, mark.repo, err)
		}
		if !exists {
			return nil, nil, fmt.Errorf("%w for %s from %s", ErrNoSource, mark.project, mark.repo)
		}
	}
}

// readWindow checks, before a read asks GitHub anything, that the read still holds the source:
// its claim token is the row's claim, no save in Settings came after the claim, and the claim has
// not ended by the database's clock. It answers two moments on clk, each measured from a reading
// of clk taken before the check, so that a pause after the check counts against them: readBy,
// syncTimeout after the claim (claimFor - syncTimeout before the claim's end), by which the read
// ends, and leaseEnd, the claim's end, by which any write of the read ends. A claim another read
// holds, or that ended, is errFenced; a claim whose read time has passed (its process paused after
// the claim) is errClaimLapsed.
func (i *Importer) readWindow(ctx context.Context, clk clock.Clock, claim *readClaim) (readBy, leaseEnd time.Time, err error) {
	before := clk.Now()
	var left float64
	err = i.store.Pool.QueryRow(ctx, `
		select extract(epoch from read_claim_until - clock_timestamp())::float8 from architecture_sources
		where project_key = $1 and id = $2 and read_claim = $3 and settings_saves = $4
		  and read_claim_until > clock_timestamp()
	`, claim.project, claim.id, claim.token, claim.saves).Scan(&left)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, time.Time{}, errFenced
	}
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("check the claim of %s from %s: %w", claim.project, claim.repo, err)
	}
	leaseEnd = before.Add(time.Duration(left * float64(time.Second)))
	readBy = leaseEnd.Add(-(claimFor - syncTimeout))
	if !readBy.After(clk.Now()) {
		return time.Time{}, time.Time{}, errClaimLapsed
	}
	return readBy, leaseEnd, nil
}

// readMarks reads the marks a read's answer will cover, fenced as readWindow is. A read counts them
// just before it asks GitHub for the branch head: every push committed before the head lookup is one
// that lookup sees, so the answer clears it, and only a mark after it leaves the source owed. probe
// counts them before it asks for a kept part, so a mark since the claim stops the probe.
func (i *Importer) readMarks(ctx context.Context, claim *readClaim) error {
	err := i.store.Pool.QueryRow(ctx, `
		select read_marks from architecture_sources
		where project_key = $1 and id = $2 and read_claim = $3 and settings_saves = $4
		  and read_claim_until > clock_timestamp()
	`, claim.project, claim.id, claim.token, claim.saves).Scan(&claim.marks)
	if errors.Is(err, pgx.ErrNoRows) {
		return errFenced
	}
	if err != nil {
		return fmt.Errorf("read the marks of %s from %s: %w", claim.project, claim.repo, err)
	}
	return nil
}

// endClaim gives back a claim whose read stored nothing, with no failure and no retry time, so the
// next claim may take the source at once (endRead says which reads give their claim back). A claim
// another read took, a store already gave back, or that ended by the database's clock is left as it
// is. It locks the row before it compares the claim's end with the clock: a statement that waits on
// a lock another transaction holds without changing the row compares with the moment before its
// wait.
func (i *Importer) endClaim(claim *readClaim) {
	if claim == nil || claim.stored {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), releaseTimeout)
	defer cancel()
	err := i.inTransaction(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			select 1 from architecture_sources where project_key = $1 and id = $2 and read_claim = $3 for update
		`, claim.project, claim.id, claim.token); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			update architecture_sources set read_claim = null, read_claim_until = null
			where project_key = $1 and id = $2 and read_claim = $3 and read_claim_until > clock_timestamp()
		`, claim.project, claim.id, claim.token)
		return err
	})
	if err != nil {
		slog.Warn(releaseFailedMessage, "project", claim.project, "repo", githubapp.ShownBody(claim.repo), "error", err)
	}
}

func (i *Importer) readClaimed(claim *readClaim) {
	ctx, attempt := githubreads.Begin(i.owner, githubreads.ArchitectureImport)
	counted, count := accesslog.CountGitHubCalls(ctx)
	key := syncKey(claim.project, claim.repo)
	background := i.ended.beginBackground(key)
	flight, err := i.flight(counted, claim.project, claim.repo, claim)
	var result *syncFlight
	if claim.stored {
		flight.err = err
		result = flight
	}
	i.ended.endBackground(key, background, result)
	githubreads.Finish(i.owner, attempt, i.GitHubReads, nil)
	log := cmp.Or(i.PassLog, slog.Default())
	fields := []any{"project", claim.project, "repo", githubapp.ShownBody(claim.repo),
		"github_requests", count.Load(), "stored", claim.stored, "answered", claim.answered}
	switch {
	case err == nil:
		commit := ""
		if flight.source.LastCommit != nil {
			commit = *flight.source.LastCommit
		}
		log.Info(readMessage, append(fields, "commit", commit)...)
	case errors.Is(err, errFenced):
		log.Info(fencedMessage, fields...)
	case errors.Is(err, errClaimLapsed):
		log.Info(lapsedMessage, fields...)
	case i.owner.Err() != nil:
		log.Info(readStoppedMessage, append(fields, "error", loggedFailure(err))...)
	default:
		log.Warn(readMessage, append(fields, "error", loggedFailure(err))...)
	}
	i.runAfterRead(claim, err)
}

// markStale marks, in the database's time, each enabled source with no owed read that no answer of
// GitHub reached for a day, or that the release before marked by setting succeeded_at to null.
// While the push intake's hold (PushIntakeHold) is live it leaves out a source whose last read
// refused its notes (notesRefused), as the release before's pass does: a push, a save or a
// person's sync reads such a source. With no live hold no push reaches the importer, so it marks
// such a source too once its last answer is a day old, where the release before reads it at each
// pass. It asks GitHub nothing. It locks the rows it marks in the order of project_key and id, as
// MarkGranted does.
func (i *Importer) markStale(ctx context.Context) {
	var marked int64
	err := i.inTransaction(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			with locked as materialized (
				select project_key, id from architecture_sources
				where enabled and read_owed_at is null
				  and not (`+notesRefused+` and exists (select 1 from duty_holds where name = $2 and expires_at > now()))
				  and (answered_at is null or succeeded_at is null
				       or answered_at < now() - make_interval(secs => $1::double precision))
				order by project_key, id
				for update
			)
			update architecture_sources s
			set read_owed_at = now(), read_marks = s.read_marks + 1
			from locked where s.project_key = locked.project_key and s.id = locked.id
		`, staleAfter.Seconds(), i.PushIntakeHold)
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
