package store

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

const (
	InterestReapGrace        = 10 * time.Minute
	InterestRefreshAge       = 5 * time.Minute
	StoppedInterestRetention = bus.KnownSessionBucketMaxAge
)

func InterestReapAllowance(grace time.Duration) time.Duration {
	return grace + InterestRefreshAge
}

type InterestSweep struct {
	Reaped  int
	Stopped int
}

// Reap stops the interest rows of sessions that are gone once the later of the row's UpdatedAt
// and the session's last heartbeat is past the grace window plus InterestRefreshAge
// (InterestReapAllowance); a row exactly that old is left as it is. heartbeat answers the
// session's last heartbeat in Unix ms, or 0 where the listener knows none, and then the grace
// counts from the row's UpdatedAt alone. A row it stops keeps the session's subscriptions
// (keptTopics) for its next registration. The reaper deletes a row with nothing to keep, a row it
// cannot stop because the bucket refuses it, a row not yet stopped whose later time is past the
// session's life (StoppedInterestRetention plus InterestRefreshAge), and a stopped row whose own
// UpdatedAt is past that life. A row exactly at that lifetime is kept.
//
// A row not yet stopped whose session's heartbeat the listener does not know is stopped however
// old its UpdatedAt is: on a listener that started after the session's entry left the session
// bucket, that age says nothing of when the session last heartbeat, and a delete could cut the
// life a listener that knew the heartbeat would keep. Its stop writes the pass's time, so such a
// row keeps its subscriptions at most one life more, and no row loses them sooner.
//
// A stopped row names no listener (Interest.MachineID), so no listener's Match fans a topic out
// to it and every listener answers for the session's inbox, as for a session with no row. Its
// UpdatedAt is the time its stop wrote (stopInterest): the later of its last write and its
// session's last heartbeat, or the pass's time where the heartbeat was unknown. The life of the
// subscriptions is counted from that time and from nothing later, not a later heartbeat, pass or
// partial unsubscribe, so repeated passes cannot extend a stopped row's retention.
//
// Reap collects the interests due by their own UpdatedAt from the cache under its read lock,
// asking nothing of any session there: a row younger than the allowance by its last write is
// younger by the later time too. Only then, outside every lock, since either may read this
// registry, does it ask heartbeat of each row not yet stopped, keeping one still inside the
// allowance of the later time with no question asked of its session, and then live of the rest.
// So a session whose heartbeat is inside the allowance, as the heartbeat of a session the
// listener's copy holds live is (contracts.SessionLiveWindow), is never asked about. live answers
// from the session's own record (the listener's reads the session's key in the session bucket
// when its cache does not hold it): a session missing from a session copy that is reading its
// bucket again, or has not read it yet, is not gone. live's error is a read that did not answer,
// and keeps the interest for the next pass, as does an interest written again since it was
// collected.
// A role claim is intentionally not an interest: it remains available for its holder to
// re-register after a listener restart, and the role delivery path drops it if that holder never
// becomes live again.
//
// A candidate is deleted at exactly the revision the copy holds for it when the delete is sent
// (reapInterest), so a write that lands after the re-read is kept: the delete fails with
// JetStream's wrong last sequence (bus.IsCASConflict), and the candidate counts as skipped. Where
// the copy holds no revision for it, the row and the revision come from the bucket instead, and
// the delete is made only for the very row this pass judged. A stop is fenced on the revision
// the bucket answers for the row the pass judged (stopInterest) and skips a competing write too.
//
// Each bucket call a stop or a delete makes waits no longer than ctx, and each write is sent under
// it (stopInterest, reapInterest): once ctx has ended, the pass sends no further write and returns
// the error of the first call ctx ended, and a write already sent may still land, on its fence.
func (r *Registry) Reap(ctx context.Context, live func(sessionID string) (bool, error), heartbeat func(string) int64, graceWindow time.Duration) (InterestSweep, error) {
	now := r.now().UnixMilli()
	allowanceMs := InterestReapAllowance(graceWindow).Milliseconds()
	lifetimeMs := InterestReapAllowance(StoppedInterestRetention).Milliseconds()

	type candidate struct {
		sessionID string
		updatedAt int64
		stopped   bool
	}
	r.mu.RLock()
	var candidates []candidate
	for sid, item := range r.cache.All() {
		age := now - item.UpdatedAt
		if (item.Stopped && age > lifetimeMs) || (!item.Stopped && age > allowanceMs) {
			candidates = append(candidates, candidate{sessionID: sid, updatedAt: item.UpdatedAt, stopped: item.Stopped})
		}
	}
	r.mu.RUnlock()

	var sweep InterestSweep
	for _, c := range candidates {
		basis, heartbeatKnown := c.updatedAt, false
		if !c.stopped {
			last := heartbeat(c.sessionID)
			basis, heartbeatKnown = max(c.updatedAt, last), last > 0
			if now-basis <= allowanceMs {
				continue
			}
		}
		alive, err := live(c.sessionID)
		if err != nil {
			r.logger().Warn("reaper kept the interest of a session whose record it could not read", slog.String("session_id", c.sessionID), slog.String("error", err.Error()))
			continue
		}
		if alive {
			continue
		}
		item, ok := r.Cached(c.sessionID)
		if !ok || item.UpdatedAt != c.updatedAt || item.Stopped != c.stopped {
			continue
		}
		var stopRefusal error
		if !c.stopped && (!heartbeatKnown || now-basis <= lifetimeMs) && slices.ContainsFunc(item.Topics, func(topic string) bool {
			return keepsTopic(c.sessionID, topic)
		}) {
			stamp := now
			if heartbeatKnown {
				stamp = basis
			}
			stopped, err := r.stopInterest(ctx, c.sessionID, c.updatedAt, stamp)
			if err == nil {
				if stopped {
					sweep.Stopped++
				}
				continue
			}
			if !errors.Is(err, bus.ErrRefused) {
				return InterestSweep{}, err
			}
			stopRefusal = err
		}
		deleted, err := r.reapInterest(ctx, c.sessionID, c.updatedAt, c.stopped)
		if errors.Is(err, bus.ErrRefused) {
			r.logger().Warn("reaper skipped an interest it cannot delete", slog.Int("key_bytes", len(c.sessionID)), slog.String("error", err.Error()))
			continue
		}
		if err != nil {
			return InterestSweep{}, err
		}
		if deleted {
			sweep.Reaped++
			if stopRefusal != nil {
				r.logger().Warn("reaper deleted an interest it could not stop",
					slog.String("session_id", c.sessionID), slog.String("error", stopRefusal.Error()))
			}
		}
	}
	return sweep, nil
}

func (r *Registry) reapInterest(ctx context.Context, sessionID string, judged int64, stopped bool) (bool, error) {
	r.mu.RLock()
	_, epoch := r.watcher.Handle()
	revision := r.cache.FenceFor(epoch, sessionID)
	cached, ok := r.cache.Get(sessionID)
	r.mu.RUnlock()
	if !ok || cached.UpdatedAt != judged || cached.Stopped != stopped {
		return false, nil
	}
	layout := cached.layout
	if revision == 0 {
		item, read, err := r.readRow(ctx, sessionID, readBucket)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound), errors.Is(err, ErrMalformedInterest):
			return false, nil
		case err != nil:
			return false, err
		case item.UpdatedAt != judged || item.Stopped != stopped:
			return false, nil
		}
		revision, layout = read, item.layout
	}
	return r.deleteInterestAt(ctx, sessionID, revision, layout, r.reaperCounters.Deleted)
}

func (r *Registry) stopInterest(ctx context.Context, sessionID string, judged, stamp int64) (bool, error) {
	read, revision, err := r.readRow(ctx, sessionID, readBucket)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound), errors.Is(err, ErrMalformedInterest):
		return false, nil
	case err != nil:
		return false, err
	case read.UpdatedAt != judged || read.Stopped:
		return false, nil
	}
	item := read.Interest
	item.Topics = keptTopics(sessionID, item.Topics)
	if len(item.Topics) == 0 {
		return false, nil
	}
	item.MachineID = ""
	item.Stopped = true
	item.UpdatedAt = stamp
	buf, err := encodeInterest(item)
	if err != nil {
		return false, err
	}
	written, epoch, err := r.putInterestAt(ctx, sessionID, item, buf, revision, read.layout, r.reaperCounters.Stopped)
	if err != nil || !written.Stored {
		return false, err
	}
	r.recordInterest(storedRow{Interest: item, layout: written.Layout}, written.Revision, epoch, nil)
	return true, nil
}

type RoleClaimSweep struct {
	Reaped  int
	Skipped int
}

// ReapRoleClaims removes claims whose holders have stopped answering for them and did not
// re-register before the session TTL elapsed. It is intentionally separate from Reap: the
// interest reaper must not tear down a role during a listener restart grace window. A
// claim this build cannot read (one stored under a key NATS refuses, too long or
// outside its key alphabet, which bus.KeyValue.RefusesRead answers for the key
// the scan handed over) no build can resolve, so it is deleted too, at the
// revision the sweep's scan saw, which keeps a claim an earlier build without
// the key check wrote there in the meantime; one it cannot delete either (a key
// outside the alphabet) is passed over, uncounted, and the sweep goes on.
//
// What a pass weighs is the liveness of the session id a claim's holder registered under,
// whether or not the claim names the process holding it: a claim whose holder answered
// for it less than liveWindow ago (RoleClaim.LastAnsweredAt, through
// Registry.ClaimRenewedWithin) is kept, and one whose renewal has lapsed is kept while isAlive
// reports its holder session alive and freed once that session is gone. The same rule
// applies to a claim that names a process (RoleClaim.ClientInstanceID) and a claim that names
// none alike: a holder that has stopped
// answering keeps its role, and the paths that need a live holder report an unresponsive one
// rather than taking the role from it.
//
// The one thing that moves a claim past a live holder session is the hand-back mark
// (RoleClaim.HandedBack): a marked claim whose own renewal has lapsed is freed whatever isAlive
// says. Nothing can move that renewal again, since no registration renews a marked claim
// (renewRoleClaim), so the lapse is final rather than a holder briefly out of touch. The mark
// is the session's own word that it gave the role up, written by a hand-back of that role's lane
// topic that stated no process (Registry.markRoleClaimHandedBack, over a claim of that session
// the release could not free, whether it names a process or none). Any process of the session
// can send that release - a client built before a release named its process, or any caller that
// leaves client_instance_id out of POST /v1/interests/unsubscribe; no current client sends it for
// a role's lane, since pi-envoy's and claude-envoy's hand-back of a role states its instance - so
// the mark is not proof that the holder itself gave the role up; it is what the window below is
// for.
//
// A marked claim is freed one live window after its last renewal and not at once, and that
// window is load-bearing: a holder whose claim names its process and a hand-back marked wrongly
// claims the role again at its next heartbeat and has it back, the record that grant writes
// carrying no mark (SetRoleWithPrevious). A marked claim that names no process is not granted
// back to a soft claim inside the window (POST /v1/roles/set weighs it by its renewal); its
// holder takes it back with an outright claim, or claims it once the reaper has freed it. The
// window must stay longer than a heartbeat. Nothing else holds a marked claim: the restart grace
// is for a holder to register again and no registration renews a marked claim, so the release
// gives it none (releaseReadExpiredRoleClaim).
//
// Only a claim neither rule keeps is released (releaseReadExpiredRoleClaim, which weighs
// sessionTTL, the restart grace, and reads the renewal no second time: this pass has read it
// already, over the very claim it hands on). The renewal and the mark are read off the record
// the scan carried, so no test costs the pass a bucket call of its own.
//
// Right before such a release the pass runs what the program set for it (RoleFreeing.Reap), which
// the listener uses to record what the former holder left unread. Where that fails, the claim stays
// and counts as a release that failed.
//
// Every bucket call the pass makes after its scan - each release, and the delete of a key this
// build cannot read - waits no longer than ctx (bus.BoundedOn), which is the reaper loop's own
// context (StartRoleClaimReaper): the end of the listener's receive term, which its shutdown
// makes, ends that context and then waits for this loop to return up to five seconds from that
// end (cmd/listener's holderLoopsStopWait), inside the shared 10 s shutdown bound. A pass that
// returns inside those five seconds fails each call it has left on the ended context alone,
// against a bus that is still answering; past them the shutdown goes on to drain the bus with the
// pass still running. The scan itself (roleClaimsUntil) is not under bus.BoundedOn: it
// reads ctx at each record delivered to it and ends at the first one after ctx has ended, so a
// scan the bucket delivers nothing to ends at its own idle bound (kvwatch.ScanIdleTimeout) instead.
// The pass owns that scan's Stop, the delete of the consumer nats.go made for the scan's watch,
// and waits for it before it reads the scan's claims or returns its error (kvwatch.ScanStops), so
// a loop that has returned leaves no such delete in flight for the drain to race.
//
// The delete of a key this build cannot read carries nats.LastRevision, the revision the pass's
// scan saw the record at, as releaseReadRoleClaim and releaseReadExpiredRoleClaim do.
// bus.BoundedOn's contract is that a call ctx abandoned runs on to its own end, so the delete may
// land after this pass has answered, and the revision is what makes that safe: it can take
// nothing but the record the scan read, and a claim an earlier build without the key check wrote
// there in the meantime is kept. The server answers that delete as a lost compare-and-swap
// (bus.IsCASConflict): 10071, or 10164 from a replicated bucket whose winning write is still being
// replicated. The pass logs the kept claim.
// The other kind of refused key, one outside nats.go's key alphabet, is refused locally before
// anything is sent, so its delete leaves nothing in flight to land at all.
//
// A pass is that one streamed read of the role bucket, which carries each record's value and
// revision, and then nothing per role but the deletes it owes and what RoleFreeing.Reap does before
// each release: no Get of its own per key. One
// role's undecodable record, failed delete or failed release costs that one role: it is logged
// in a line of its own, counted in Skipped, and the pass goes on. This reaper is the backstop
// for the claim a deregistration left standing - the one its interest record did not name and its
// role claim view had not been delivered when the session left, which releaseAllRoleClaims leaves
// here, and the one that deregistration was not authorised to free (RoleReleaseAuthority) - and a
// pass that ends at the first transient failure is no backstop at the role count that made the
// view miss the claim: one failure would leave every role after it unswept until the next
// interval, and a failure that lasts would leave them unswept for as long as it does. A role
// counted Skipped for a read is a stored record this build cannot decode (ErrMalformedRoleClaim),
// which reads the same on every pass.
//
// Two failures still end the pass. The scan, because a pass over part of the bucket is not the
// pass over every role its counts would claim it was, and because there is no per-role read
// failure left to isolate from it: the one read either completes or fails wholly. And a bucket
// call of the pass that failed once ctx has ended - a release with what runs before it, or the
// delete of a key it cannot read - because every call the pass has left would fail the same way: it returns the counts it
// had reached and ctx's error, and StartRoleClaimReaper writes that in one line, where a pass
// that went on would write a WARN for each of the thousands of roles behind this one - what a
// shutdown, or a bus outage under a deadline, would otherwise cost.
// scanClaimsToRelease ends its scan on an ended context for this reason too.
//
// The release and the delete of a key this build cannot read are the arms that read ctx, because
// they are the only calls an ended context can fail, and each ends the pass where it failed on an
// ended ctx rather than writing a line for its role and going on. A bus.BoundedOn that did not
// answer (answered false) on an ended ctx is that call failing on ctx alone: it would otherwise be
// counted the way any other failed delete of an unreadable key is, Skipped and logged, which is
// exactly what the ctx.Err() check is there to stop at the first such role. A delete lost with
// its connection (bus.ErrRequestLostWithConnection) is not answered either, but ctx still holds:
// it is that ordinary failed delete, Skipped and logged, and the next pass sends it again. A
// record this build cannot decode is no call at all - the scan carried it, and the decode of bytes
// already in hand reads the same whatever ctx says - so its WARN is at most one per malformed
// record in the bucket, never one per role left: a pass that ends early on an ended ctx warns for
// none of the malformed records past the point where it ended.
//
// An expired claim costs one bucket call of its own, the conditional delete, on top of what
// RoleFreeing.Reap does and the pass's one scan: the release is handed the claim that scan carried
// (releaseReadExpiredRoleClaim) rather than reading it again, because a pass runs over the whole
// bucket on every interval.
//
// Each pass also prunes this registry's record of the renewals that failed
// (renewalFailures.prune) at liveWindow, before its scan, so a pass whose scan fails prunes it
// too: the reaper is the one caller handed the deployment's live window, and a failure older
// than that window answers no reader of it (RenewalFailedWithin).
func (r *Registry) ReapRoleClaims(ctx context.Context, isAlive func(string) bool, sessionTTL, liveWindow time.Duration) (RoleClaimSweep, error) {
	r.renewalFailures.prune(r.now(), liveWindow)
	var stops kvwatch.ScanStops
	claims, err := r.roleClaimsUntil(stops.Context(ctx))
	stops.Wait()
	if err != nil {
		return RoleClaimSweep{}, err
	}
	var record func(ctx context.Context, role, holder string) error
	if reap := r.freeing().Reap; reap != nil {
		record = reap()
	}
	var sweep RoleClaimSweep
	for _, scanned := range claims {
		role := scanned.Role
		if !r.Serves(role) {
			continue
		}
		if roles := r.roles(); roles.RefusesRead(role) != nil {
			if _, controller := bus.ControllerNoticeLane(role); controller && r.controllerDelivery != nil {
				sweep.Skipped++
				r.logger().Warn("role reaper could not identify the holder of a controller claim", "role", role)
				continue
			}
			_, _, err := bus.BoundedOn(ctx, roles, func() (struct{}, error) {
				return struct{}{}, roles.DeleteWithin(ctx, role, jetstream.LastRevision(scanned.Claim.Revision))
			})
			if ended := ctx.Err(); err != nil && ended != nil {
				return sweep, ended
			}
			switch {
			case err == nil:
				r.logger().Warn("role reaper deleted a claim it cannot read", slog.Int("key_bytes", len(role)))
				sweep.Reaped++
			case bus.IsCASConflict(err):
				r.logger().Warn("role reaper kept a claim it cannot read, rewritten since its scan", slog.Int("key_bytes", len(role)))
			case errors.Is(err, bus.ErrRefused):
				r.logger().Warn("role reaper skipped a claim it cannot delete", slog.Int("key_bytes", len(role)), slog.String("error", err.Error()))
			default:
				r.logger().Warn("role reaper skipped a claim it cannot read whose delete failed", slog.Int("key_bytes", len(role)), slog.String("error", err.Error()))
				sweep.Skipped++
			}
			continue
		}
		if scanned.Err != nil {
			r.logger().Warn("role reaper skipped a claim it could not read", slog.String("role", role), slog.String("error", scanned.Err.Error()))
			sweep.Skipped++
			continue
		}
		claim := scanned.Claim
		if claim.HolderSessionID == "" || r.ClaimRenewedWithin(claim, liveWindow) {
			continue
		}
		if !claim.HandedBack && isAlive(claim.HolderSessionID) {
			continue
		}
		release, err := r.releaseReadExpiredRoleClaim(ctx, role, claim, sessionTTL, record)
		if err != nil {
			if ended := ctx.Err(); ended != nil {
				return sweep, ended
			}
			r.logger().Warn("role reaper skipped a claim it could not release", slog.String("role", role), slog.String("holder_session_id", claim.HolderSessionID), slog.String("error", err.Error()))
			sweep.Skipped++
			continue
		}
		if release == ExpiredRoleClaimReleased {
			sweep.Reaped++
		}
	}
	return sweep, nil
}

func (r *Registry) StartReaper(ctx context.Context, live func(sessionID string) (bool, error), heartbeat func(string) int64, interval, graceWindow time.Duration) <-chan struct{} {
	return everyInterval(ctx, r.timerClock(), interval, func() {
		started := time.Now()
		sweep, reapErr := r.Reap(ctx, live, heartbeat, graceWindow)
		collected, err := r.collectInterestChunks(ctx)
		stopping := ctx.Err() != nil
		if err != nil {
			failed := r.logger().Error
			if stopping {
				failed = r.logger().Info
			}
			failed("reaper could not collect the chunks no interest record names",
				slog.Int("chunks_collected", collected), slog.String("error", err.Error()))
		}
		switch {
		case reapErr != nil && stopping:
			r.logger().Info("reaper cycle ended with its loop", slog.String("error", reapErr.Error()), slog.Int("chunks_collected", collected))
		case reapErr != nil:
			r.logger().Error("reaper cycle failed", slog.String("error", reapErr.Error()), slog.Int("chunks_collected", collected))
		default:
			r.logger().Info("reaper cycle", slog.Int("reaped", sweep.Reaped), slog.Int("stopped", sweep.Stopped),
				slog.Int("chunks_collected", collected), slog.Int64("elapsed_ms", time.Since(started).Milliseconds()))
		}
	})
}

func (r *Registry) StartRoleClaimReaper(ctx context.Context, isAlive func(string) bool, interval, sessionTTL, liveWindow time.Duration) <-chan struct{} {
	return everyInterval(ctx, r.timerClock(), interval, func() {
		sweep, err := r.ReapRoleClaims(ctx, isAlive, sessionTTL, liveWindow)
		if err != nil {
			if ctx.Err() != nil {
				r.logger().Info("role claim reaper cycle ended with its loop",
					slog.String("error", err.Error()),
					slog.Int("reaped", sweep.Reaped),
					slog.Int("skipped", sweep.Skipped),
				)
				return
			}
			r.logger().Error("role claim reaper cycle failed",
				slog.String("error", err.Error()),
				slog.Int("reaped", sweep.Reaped),
				slog.Int("skipped", sweep.Skipped),
			)
			return
		}
		cycle := r.logger().Info
		if sweep.Skipped > 0 {
			cycle = r.logger().Warn
		}
		cycle("role claim reaper cycle", slog.Int("reaped", sweep.Reaped), slog.Int("skipped", sweep.Skipped))
	})
}

func everyInterval(ctx context.Context, c clock.Clock, interval time.Duration, pass func()) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticks := clock.NewTicker(c, interval, false)
		defer ticks.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticks.C():
				ticks.Took()
			}
			if ctx.Err() != nil {
				return
			}
			pass()
			ticks.Next()
		}
	}()
	return done
}
