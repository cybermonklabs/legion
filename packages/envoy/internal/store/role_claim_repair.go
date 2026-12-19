// The role claim copy's repair: the check that compares the copy every claim view answers from
// with the role bucket's metadata and asks the role claim watcher for a whole read only when the
// two differ (checkRoleCopy, StartRoleCopyCheck), what each whole read of the bucket repaired in
// that copy (roleClaimRepair, which the copy's hooks in roleCache feed), and the report and bound
// /healthz and the grant guard read it by (RoleClaimRepair, RoleClaimRepairReport.Err,
// RoleClaimRepairBound). It is a concern of its own, split from roles.go the way role_renewal.go
// is: nothing here writes the bucket, takes a role or gives one away, and the copy itself stays
// roleCache's.

package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// roleCopyCheckInterval is how often the role copy's check runs (StartRoleCopyCheck).
// Later checks count from the preceding check's start; after an immediate first check the wait
// counts from its end. With one attempt's deadline (roleCopyCheckDeadline), the whole read's scan
// idle timeout (kvwatch.ScanIdleTimeout) and one setup retry (kvwatch.RereadDelay) it comes to 90 s,
// which leaves 30 s of
// RoleClaimRepairBound for the whole read's requests and delivery; a caught-up copy is shown
// complete no longer than it and the deadline, 75 s, ago.
const roleCopyCheckInterval = 65 * time.Second

// roleCopyCheckDeadline bounds one attempt of the check: its stream read, its scan and its
// comparison. An attempt that does not finish inside it fails, and is tried again after
// kvwatch.RereadDelay.
const roleCopyCheckDeadline = 10 * time.Second

// roleMissedChangeBound is how long the role claim copy may stay behind the last sequence a stream
// probe found before the role claim watcher reads the bucket whole (kvwatch.WithMissedChangeRead):
// records it was to be delivered went missing. With the probe's spacing, its stream read's timeout,
// the check's interval and its deadline it comes to 117 s, inside RoleClaimRepairBound, for a copy
// behind a probe that answered.
const roleMissedChangeBound = 30 * time.Second

// roleCopyDiffersCause names the whole read a check that found the copy differs from the bucket
// asks for (kvwatch.Watcher.ReadAgain), in the line a failed re-read logs.
const roleCopyDiffersCause = "the role copy differs from the bucket"

// roleCopyCheckName names the check's scan in the errors it fails with.
const roleCopyCheckName = "role copy check"

// RoleClaimRepairBound is the longest the role claim copy may go without being shown complete -
// by a certified whole read of the bucket that completed, or by a check that found the copy equal to
// the bucket - before its repair is reported late (RoleClaimRepairReport.Err): the live window
// (contracts.SessionLiveWindow, 5 minutes) less two 90-second heartbeats
// (contracts.SessionHeartbeat). A claim the copy lost is back within the bound, and its holder's
// next heartbeat renews it within one heartbeat more, so the claim is renewed again before the live
// window its last renewal opened ends and before another session may take the role. It is a
// constant and no setting: a setting would have to refuse every value above the bound, and no
// caller needs another value.
const RoleClaimRepairBound = contracts.SessionLiveWindow - 2*contracts.SessionHeartbeat

// roleClaimRepairLoggedRoles is how many roles the line a repairing read logs names, put back and
// taken out together, and how many the line a check that found a difference logs, missing and
// surplus together: enough to name what one lost write or one missed delete left behind, and few
// enough that a line about a whole bucket's drift is of bounded size.
const roleClaimRepairLoggedRoles = 10

// roleClaimRepair is what the role claim watcher's whole reads of the bucket repaired in the copy
// (roleCache), and what the copy's check needs beside the copy, guarded by holdersMu. The counts of
// the read under way and those of the last read that completed are kept apart, so a read that
// begins and never completes - a scan that timed out, a read a rewatch replaced - leaves the last
// completed read's report as it was.
type roleClaimRepair struct {
	// repairing says the read under way repairs the copy and counts what it repairs (begin); it
	// is false between a completed read and the next begin, so a record the watcher delivers
	// while following counts nothing.
	repairing bool
	// sweeping is on only while sweep runs the copy's sweep at the read's completion
	// (roleCache.CompleteRead), the one time an entry the copy removes is counted taken out by
	// swept. The copy hands swept every entry a delivered record or an Evict removes too:
	// delivered counts the first, and the second is this registry's own delete, which repairs
	// nothing.
	sweeping bool
	// read is what the read under way has repaired so far.
	read roleClaimRepairCounts
	// completed is how many whole reads have completed, certified or not, completedEpoch the epoch
	// of the last of them (kvwatch.Read.Epoch), and last what it repaired. completedAt is when the
	// copy was last shown complete, on the registry's clock: the latest stream-read send of a
	// certified whole read that completed, or of a check that found the copy equal (checkRoleCopy),
	// and zero until one of them has, however many uncertified whole reads completed.
	completed      int
	completedEpoch uint64
	completedAt    time.Time
	last           roleClaimRepairCounts
	// refused is the revision of the record of each role whose last record the copy refused to
	// decode (a claim this build cannot read), which gives the role to nobody and leaves the copy
	// no entry, and whose fence the copy forgets once it is complete through it: a check finds the
	// bucket holding a live record the copy lacks, which is no difference while that record is the
	// role's last. A later record of the role, a put, a delete or a purge marker, replaces or
	// clears it (noteRecord). readRefused is what the whole read under way refused, nil while none
	// is under way: its completion makes it the refused map (complete), since that read delivered
	// each role's last record.
	refused     map[string]uint64
	readRefused map[string]uint64
	// removals is, while a check compares (checkRoleCopy), the highest revision the copy held of
	// each role a record the watcher delivered or this registry's own delete removed from it during
	// the check, nil otherwise: a role the check's scan found live at a revision the copy held is
	// no difference once such a removal took it out (removed).
	removals map[string]uint64
}

// begin starts the counts of read (roleCache.BeginRead). The read repairs the copy, and counts
// what it repairs, when a read of its epoch completed before it, it is not the first read of a new
// revision space (a recreated bucket, or a stream that went back), and it reads the whole bucket:
// the copy it reads into was then filled by a complete read of that same space, so what it
// changes there is drift. The first read of an epoch, the start's or a new space's, fills the copy
// rather than repairing it and counts nothing, so a start does not report every claim of the
// bucket put back; a resumed read (kvwatch.Read.Resumed) delivers only what changed while the copy
// was away, which is no drift, and counts nothing either. The counts of the read under way start
// at zero here, apart from the last completed read's, which only complete moves. A whole read also
// starts the refusals it collects afresh.
func (repair *roleClaimRepair) begin(read kvwatch.Read) {
	repair.repairing = !read.Resumed && repair.completed > 0 && repair.completedEpoch == read.Epoch && !read.Recreated
	repair.read = roleClaimRepairCounts{}
	repair.readRefused = nil
	if !read.Resumed {
		repair.readRefused = map[string]uint64{}
	}
}

// delivered counts what one record a repairing read delivered (roleCache.Apply, which calls it
// only while the read under way repairs) did to role's entry: held and before are the entry before
// the record, holds and after the entry after it. A holder stored where the copy held none or held
// another is put back, and an entry the record removed - a delete marker, or a claim this build
// cannot read - is taken out.
func (repair *roleClaimRepair) delivered(role, before string, held bool, after string, holds bool) {
	switch {
	case holds && (!held || after != before):
		repair.read.notePutBack(role)
	case held && !holds:
		repair.read.noteTookOut(role)
	}
}

// noteRecord records what a record of role at revision that reached the copy says of its
// refusals: refused is a record the copy could not decode, which becomes the role's refusal; any
// other record later than the refusal replaces it, and the role has none.
func (repair *roleClaimRepair) noteRecord(role string, revision uint64, refused bool) {
	if refused {
		if repair.refused == nil {
			repair.refused = map[string]uint64{}
		}
		repair.refused[role] = revision
		if repair.readRefused != nil {
			repair.readRefused[role] = revision
		}
		return
	}
	if at, ok := repair.refused[role]; ok && revision > at {
		delete(repair.refused, role)
	}
	if at, ok := repair.readRefused[role]; ok && revision > at {
		delete(repair.readRefused, role)
	}
}

// removed records that a record or this registry's own delete removed role's entry, which the copy
// held at held, while a check compares (removals); with no check comparing it records nothing.
func (repair *roleClaimRepair) removed(role string, held uint64) {
	if repair.removals != nil {
		repair.removals[role] = max(repair.removals[role], held)
	}
}

// swept is handed every entry the role claim copy removes (its Rows.Removed, newRoleHolderCopy): it
// counts role's entry as taken out when the sweep at a repairing read's completion removed it
// (sweeping), since that read found no evidence the bucket still holds the claim.
func (repair *roleClaimRepair) swept(role, _ string) {
	if repair.sweeping && repair.repairing {
		repair.read.noteTookOut(role)
	}
}

// sweep runs holders' completion of read (kvwatch.Copy.CompleteRead) with sweeping on, so swept
// counts what a whole read's sweep removes and nothing the copy removes at any other time.
func (repair *roleClaimRepair) sweep(holders *kvwatch.Copy[string], read kvwatch.Read) {
	repair.sweeping = true
	holders.CompleteRead(read)
	repair.sweeping = false
}

// finish ends the read under way's counting once its sweep is done (roleCache.CompleteRead),
// whether or not its completion is recorded: the read delivered every record of the stream it
// read, so, as its sweep does, the refusals a whole read collected stand and are the copy's from
// now on. A resumed read collected none and leaves them as they were.
func (repair *roleClaimRepair) finish() {
	repair.repairing = false
	if repair.readRefused != nil {
		repair.refused, repair.readRefused = repair.readRefused, nil
	}
}

// complete records read, finished, as the last whole read that completed, with what it repaired,
// which RoleClaimRepair reports, and, when the read is certified (kvwatch.Read.Certified), shows
// the copy complete at the read's stream-read send (kvwatch.Read.Sent, on the registry's clock:
// newRoleWatcher), unless a check showed it later already. An uncertified whole read still counts
// as completed in its epoch, with what it repaired: completion and certification are separate, and
// only the freshness waits for a certificate. It runs only while the watcher grants read the right
// to complete (kvwatch.Watcher.PublishCompletion), so a read that began before an invalidation
// records nothing. It returns what the read repaired, for the line its completion logs. A resumed
// read (kvwatch.Read.Resumed) read no whole bucket and repaired nothing: it leaves the count of
// whole reads, the last one's counts and the time as they were, and returns no counts; its
// completion schedules a check instead (roleReadCompleted).
func (repair *roleClaimRepair) complete(read kvwatch.Read) roleClaimRepairCounts {
	if read.Resumed {
		return roleClaimRepairCounts{}
	}
	repair.completed++
	repair.completedEpoch = read.Epoch
	if read.Certified {
		repair.showAt(read.Sent)
	}
	repair.last = repair.read
	return repair.read
}

// showAt moves the time the copy was last shown complete to at, never back.
func (repair *roleClaimRepair) showAt(at time.Time) {
	if at.After(repair.completedAt) {
		repair.completedAt = at
	}
}

// roleClaimRepairCounts is what one read repaired: how many claims it put back and took out, and
// the first roleClaimRepairLoggedRoles of their roles, for the line its completion logs.
type roleClaimRepairCounts struct {
	putBack, tookOut           int
	putBackRoles, tookOutRoles []string
}

// notePutBack counts role's claim as one the read stored where the copy held none or held another
// holder.
func (c *roleClaimRepairCounts) notePutBack(role string) {
	c.putBack++
	if len(c.putBackRoles)+len(c.tookOutRoles) < roleClaimRepairLoggedRoles {
		c.putBackRoles = append(c.putBackRoles, role)
	}
}

// noteTookOut counts role's claim as one the read removed while the copy held it.
func (c *roleClaimRepairCounts) noteTookOut(role string) {
	c.tookOut++
	if len(c.putBackRoles)+len(c.tookOutRoles) < roleClaimRepairLoggedRoles {
		c.tookOutRoles = append(c.tookOutRoles, role)
	}
}

// roleCheckOutcome is what one attempt of the role copy's check found (checkRoleCopy).
type roleCheckOutcome uint8

const (
	// roleCheckFailed is an attempt whose stream read or scan failed or ran past its deadline:
	// it shows nothing, and the loop tries again after kvwatch.RereadDelay.
	roleCheckFailed roleCheckOutcome = iota
	// roleCheckSkipped is an attempt that found no watcher following the bucket: a read under
	// way, or one due, repairs the copy, and its completion shows it.
	roleCheckSkipped
	// roleCheckAbandoned is an attempt whose point the watcher moved past before it could act on
	// what it found - a new read, an invalidation, a new revision space, a disconnect, another
	// stream - so it repairs nothing and shows nothing.
	roleCheckAbandoned
	// roleCheckEqual is an attempt that found the copy equal to the bucket and showed it complete.
	roleCheckEqual
	// roleCheckDiffers is an attempt that found the copy differs from the bucket and asked the
	// watcher for one whole read.
	roleCheckDiffers
	// roleCheckRolledBack is an attempt that found the stream back at a lower sequence under the
	// same identity and handed that to the watcher's rollback transition.
	roleCheckRolledBack
)

func (o roleCheckOutcome) String() string {
	switch o {
	case roleCheckFailed:
		return "failed"
	case roleCheckSkipped:
		return "skipped"
	case roleCheckAbandoned:
		return "abandoned"
	case roleCheckEqual:
		return "equal"
	case roleCheckDiffers:
		return "differs"
	case roleCheckRolledBack:
		return "rolled back"
	}
	return fmt.Sprintf("roleCheckOutcome(%d)", uint8(o))
}

// roleCheckSeams are the role copy check's test seams, each nil, and so off, unless this package's
// tests set them through Open's options (withRoleCheckSeams, in role_claim_repair_test.go). The
// listener and every other caller of Open set none.
type roleCheckSeams struct {
	// scanned is called once an attempt's scan has ended, before its second point is taken.
	scanned func()
	// compared is called under holdersMu before the attempt acts on its comparison.
	compared func()
	// attempted is called with what each attempt the loop makes found (runRoleCopyCheck).
	attempted func(outcome roleCheckOutcome, err error)
}

// roleRecord is one role's last record as a check's scan or leader settlement found it:
// its revision, and whether it is a claim (a put) or a delete or purge marker.
type roleRecord struct {
	revision uint64
	live     bool
}

// StartRoleCopyCheck runs the role copy's check (checkRoleCopy) every roleCopyCheckInterval until
// ctx ends, its waits and each attempt's deadline armed on clk, and returns a channel closed once
// it has returned, as StartRoleClaimReaper's is; the listener starts it after the registry's cache
// warm-up and stops it before draining NATS. A test hands it a clocktest fake, as the listener's
// own sweeps take theirs (cmd/listener's startSweep). Its first wait is the interval less the age
// of the copy's last showing, or zero when that showing is already an interval old. When whole
// reads have completed but none was certified and no check has shown the copy complete, there is
// no showing to age, and the first check runs at once as well: until a certified check finds the
// copy equal, its repair is reported late (RoleClaimRepairReport.Err). With no whole read completed
// the first wait is the interval.
// It also runs a check at once when a resumed role read completes (roleReadCompleted), once the
// copy follows the bucket again, rather than at the next interval: a resumed read shows the copy
// complete only through its own replay, and the
// check is what shows it equal again. One such notification waits while a check runs, whatever
// that check finds, and runs the next check as soon as it ends. Each check starts the next
// interval's wait.
//
// An attempt that fails, or runs past roleCopyCheckDeadline, is tried again after
// kvwatch.RereadDelay, each try with a point, a stream read and a send time of its own, until one
// compares, skips, or finds its point overtaken: two failures do not wait out a whole interval.
// Each failure logs a WARN, and freshness does not move, so failures that last make the repair late
// (RoleClaimRepairReport.Err). A failure after ctx ended is the listener's shutdown and logs INFO.
// Open does not start it: a store's own tests drive the check themselves.
func (r *Registry) StartRoleCopyCheck(ctx context.Context, clk clock.Clock) <-chan struct{} {
	done := make(chan struct{})
	interval := r.roleCheckInterval()
	go func() {
		defer close(done)
		firstWait := interval
		switch report := r.RoleClaimRepair(); {
		case !report.CompletedAt.IsZero():
			firstWait = max(interval-report.Age, 0)
		case report.Completed > 0:
			firstWait = 0
		}
		if firstWait == 0 {
			r.runRoleCopyCheck(ctx, clk)
			firstWait = interval
		}
		next := clk.NewTimer(firstWait)
		defer next.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-next.C():
			case <-r.roleChecks:
			}
			// A wait and the end can both be ready, and select picks either.
			if ctx.Err() != nil {
				return
			}
			next.Reset(interval)
			r.runRoleCopyCheck(ctx, clk)
		}
	}()
	return done
}

// roleCheckInterval is the check's interval: roleCopyCheckInterval unless a test set another
// (WithRoleCopyCheckInterval).
func (r *Registry) roleCheckInterval() time.Duration {
	if r.checkInterval > 0 {
		return r.checkInterval
	}
	return roleCopyCheckInterval
}

// runRoleCopyCheck runs attempts of the check until one ends without failing, waiting
// kvwatch.RereadDelay on clk after each that failed; a resumed read's completion
// (roleReadCompleted) ends that wait at once. It returns when ctx ends.
func (r *Registry) runRoleCopyCheck(ctx context.Context, clk clock.Clock) {
	for {
		outcome, err := r.checkRoleCopy(ctx, clk)
		if r.roleCheck.attempted != nil {
			r.roleCheck.attempted(outcome, err)
		}
		if outcome != roleCheckFailed {
			return
		}
		if ctx.Err() != nil {
			r.logger().Info("role copy check ended with its loop", slog.String("error", err.Error()))
			return
		}
		r.logger().Warn("role copy check failed; it is tried again",
			slog.String("error", err.Error()), slog.Duration("retry_in", kvwatch.RereadDelay))
		retry := clk.NewTimer(kvwatch.RereadDelay)
		select {
		case <-ctx.Done():
		case <-retry.C():
		case <-r.roleChecks:
		}
		retry.Stop()
		if ctx.Err() != nil {
			return
		}
	}
}

// roleReadCompleted is the role claim watcher's completion call (kvwatch.WithCompleted): a resumed
// read that completed asks the check loop for a check at once (StartRoleCopyCheck). The request
// waits in a channel of one, so a second before the loop takes the first asks for nothing more,
// and a registry with no loop running keeps one and drops the rest.
func (r *Registry) roleReadCompleted(read kvwatch.Read) {
	if !read.Resumed {
		return
	}
	select {
	case r.roleChecks <- struct{}{}:
	default:
	}
}

// checkRoleCopy is one attempt of the role copy's check: it compares the copy every claim view
// answers from with the bucket's metadata, through the role claim watcher's handle, and repairs
// the copy only when the two differ.
//
// It takes the watcher's point (kvwatch.Watcher.ReadPoint), and skips when the copy does not
// follow the bucket. It notes when it sends its stream read, then reads the stream: a stream of
// another identity is the watcher's to read again, and a stream whose last sequence is below the
// revision the copy is complete through, under the same identity, went back, which it hands the
// watcher's one rollback transition (kvwatch.Watcher.ObserveRollback) and asks for nothing else.
// Otherwise it scans every record of the bucket, markers included and values left out
// (kvwatch.ScanExistingRecords, kvwatch.ScanMetaOnly), and takes the point again: one the watcher
// moved past since the first changes nothing. It compares through the lower of the stream's last
// sequence and the revision the copy is complete through (roleCopyDiffersLocked). Where they agree
// it shows the copy complete: at its send when the copy was complete through the stream's last
// sequence, and otherwise no later than the watcher's own last showing, since a record past that
// revision the copy has not applied is no part of what it compared; the publication holds the
// point (kvwatch.Watcher.PublishWhileCurrent). Where they differ it asks the watcher for one whole
// read of that point (kvwatch.Watcher.ReadAgain) and logs the roles. The whole attempt is bound by
// roleCopyCheckDeadline on clk, its publication or its request for a whole read included: an
// attempt whose deadline passed once it had compared fails and acts on nothing it found, so a
// comparison that ran long neither moves the copy's freshness nor repairs it, and the loop tries
// again with a point and a stream read of its own.
// The attempt owns every scan Stop it starts and joins them before returning: StartRoleCopyCheck's
// done precedes the listener's NATS drain, so no consumer delete may still be in flight.
func (r *Registry) checkRoleCopy(ctx context.Context, clk clock.Clock) (roleCheckOutcome, error) {
	w := r.roleWatcher
	if w == nil {
		return roleCheckSkipped, nil
	}
	ctx, cancel := clk.WithTimeout(ctx, roleCopyCheckDeadline)
	defer cancel()
	r.holdersMu.Lock()
	first := w.ReadPoint()
	if !first.Following {
		r.holdersMu.Unlock()
		return roleCheckSkipped, nil
	}
	r.roleRepair.removals = map[string]uint64{}
	r.holdersMu.Unlock()
	defer func() {
		r.holdersMu.Lock()
		r.roleRepair.removals = nil
		r.holdersMu.Unlock()
	}()
	kv := w.KV()
	sent := r.now()
	state, err := kv.ReadStreamState(ctx)
	if err != nil {
		return roleCheckFailed, fmt.Errorf("%s: read the role bucket's stream: %w", roleCopyCheckName, err)
	}
	identity := bus.StreamState{Created: first.Created, RaftGroup: first.RaftGroup}
	if !state.SameIdentity(identity) {
		return roleCheckAbandoned, nil
	}
	if state.LastSeq < first.Through {
		if w.ObserveRollback(first, state) {
			return roleCheckRolledBack, nil
		}
		return roleCheckAbandoned, nil
	}
	scanned := map[string]roleRecord{}
	ctx = bus.WithSnapshotObserver(ctx, func() func(bus.StreamState) {
		point := w.ReadPoint()
		return func(state bus.StreamState) { w.ObserveRollback(point, state) }
	})
	var stops kvwatch.ScanStops
	defer stops.Wait()
	scan, err := kvwatch.ScanExistingRecords(stops.Context(ctx), kv, jetstream.AllKeys, roleCopyCheckName, kvwatch.ScanIdleTimeout, clk, r.logger(), func(entry kvwatch.Entry) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if record, ok := scanned[entry.Key]; newerRevision(record.revision, ok, entry.Revision) {
			scanned[entry.Key] = roleRecord{revision: entry.Revision, live: entry.Op == kvwatch.OpPut}
		}
		return nil
	}, kvwatch.ScanMetaOnly(), kvwatch.ScanCertified(state))
	if err != nil {
		return roleCheckFailed, err
	}
	// The scan's consumer can run on a copy of the stream behind its leader, whose first delivery
	// ends below the stream read's last sequence, or holds a key whose delete marker the leader
	// purged: only the scan's own certificate, covering that last sequence, makes it the bucket.
	if !scan.Certificate.Covers(state) {
		return roleCheckFailed, fmt.Errorf("%s: no certificate of the scan covers the role bucket's stream through %d", roleCopyCheckName, state.LastSeq)
	}
	if r.roleCheck.scanned != nil {
		r.roleCheck.scanned()
	}
	var point kvwatch.ReadPoint
	var missing, surplus []string
	for {
		r.holdersMu.Lock()
		point = w.ReadPoint()
		if point.Generation != first.Generation || point.ProofGeneration != first.ProofGeneration || point.Epoch != first.Epoch ||
			point.Following != first.Following || !identity.SameIdentity(bus.StreamState{Created: point.Created, RaftGroup: point.RaftGroup}) {
			r.holdersMu.Unlock()
			return roleCheckAbandoned, nil
		}
		if err := ctx.Err(); err != nil {
			r.holdersMu.Unlock()
			return roleCheckFailed, roleCheckExpired(err)
		}
		through := min(state.LastSeq, point.Through)
		missing, surplus = r.roleCopyDiffersLocked(scanned, through, point.Epoch)
		var unsettled map[string]uint64
		for _, role := range surplus {
			if _, named := scanned[role]; !named {
				if unsettled == nil {
					unsettled = make(map[string]uint64)
				}
				unsettled[role] = r.roleHolders.FenceFor(point.Epoch, role)
			}
		}
		if len(unsettled) == 0 {
			break
		}
		r.holdersMu.Unlock()
		// A rewrite can remove a key's old message before the scan reaches it and deliver its
		// replacement after the nil. Settle each omitted key on the leader, outside holdersMu,
		// even when another claim is missing, so the surplus roles logged are differences too.
		for role, fence := range unsettled {
			entry, err := kv.NewestFromLeader(ctx, role)
			switch {
			case errors.Is(err, nats.ErrKeyNotFound):
				scanned[role] = roleRecord{}
			case err != nil:
				return roleCheckFailed, fmt.Errorf("%s: settle role %s from the stream's leader: %w", roleCopyCheckName, role, err)
			case entry.Revision() > through || entry.Operation() == nats.KeyValuePut && entry.Revision() >= fence:
				scanned[role] = roleRecord{revision: entry.Revision(), live: entry.Operation() == nats.KeyValuePut}
			default:
				scanned[role] = roleRecord{}
			}
		}
		// Recheck the point, deadline and copy after the leader reads before publishing or
		// requesting a whole read. A local result can have changed the copy while they ran.
	}
	if len(missing) == 0 && len(surplus) == 0 {
		// The copy equals the bucket through the lower of the stream's last sequence and the
		// revision it is complete through. Complete through the last sequence, it is shown
		// complete at the stream read's send; behind it, no later than the watcher's own last
		// showing, and only while the point's lineage is the current view's: continuity history
		// that a whole read has since replaced is no freshness of this copy.
		shown, publishes := sent, true
		if point.Through < state.LastSeq {
			publishes = point.LineageValid
			if point.ShownAt.Before(sent) {
				shown = point.ShownAt
			}
		}
		if r.roleCheck.compared != nil {
			r.roleCheck.compared()
		}
		if err := ctx.Err(); err != nil {
			r.holdersMu.Unlock()
			return roleCheckFailed, roleCheckExpired(err)
		}
		published := w.PublishWhileCurrent(point, func() {
			if publishes {
				r.roleRepair.showAt(shown)
			}
		})
		r.holdersMu.Unlock()
		if !published {
			return roleCheckAbandoned, nil
		}
		return roleCheckEqual, nil
	}
	if r.roleCheck.compared != nil {
		r.roleCheck.compared()
	}
	if err := ctx.Err(); err != nil {
		r.holdersMu.Unlock()
		return roleCheckFailed, roleCheckExpired(err)
	}
	asked := w.ReadAgain(point, roleCopyDiffersCause)
	r.holdersMu.Unlock()
	if !asked {
		return roleCheckAbandoned, nil
	}
	logged := min(len(missing), roleClaimRepairLoggedRoles)
	r.logger().Info("role copy check found the copy differs from the bucket; it reads the bucket whole",
		slog.String("cause", roleCopyDiffersCause),
		slog.Int("missing", len(missing)),
		slog.Int("surplus", len(surplus)),
		slog.Any("missing_roles", missing[:logged]),
		slog.Any("surplus_roles", surplus[:min(len(surplus), roleClaimRepairLoggedRoles-logged)]),
		slog.Uint64("through", min(state.LastSeq, point.Through)),
	)
	return roleCheckDiffers, nil
}

// roleCheckExpired is the error of an attempt of the check whose context ended, at its deadline
// or at the loop's end, after its comparison and before it acted on what it found.
func roleCheckExpired(err error) error {
	return fmt.Errorf("%s: the attempt ended past its comparison, before it acted on it: %w", roleCopyCheckName, err)
}

// roleCopyDiffersLocked compares the copy, under holdersMu, with scanned, a check's scan of the
// bucket, through revision through, the lower of the stream's last sequence and the revision the
// copy is complete through, in the revision space epoch. It returns, sorted, each role whose claim
// is missing from the copy and each the copy keeps that the bucket no longer holds.
//
// A claim the scan found live at a revision at or below through is missing unless the copy holds
// it at that revision or a later one, the copy holds a later record of the role that removed it
// (its fence past the revision), the copy refused that very record (refused), or a record or this
// registry's own delete removed the entry during the check after the copy held that revision or a
// later one (removals). A claim the scan found past through is one the copy has not applied yet,
// which the missed-change read covers (roleMissedChangeBound), and no difference. An entry the copy
// holds at or below through is a surplus candidate when the scan found no live record of its role
// and no record of it past through; one past through is newer than the compared revision.
// checkRoleCopy settles a candidate the scan did not name with a leader read before acting.
func (r *Registry) roleCopyDiffersLocked(scanned map[string]roleRecord, through, epoch uint64) (missing, surplus []string) {
	repair := &r.roleRepair
	for role, record := range scanned {
		if !record.live || record.revision > through {
			continue
		}
		_, held := r.roleHolders.Get(role)
		fence := r.roleHolders.FenceFor(epoch, role)
		switch {
		case held && fence >= record.revision:
		case !held && fence > record.revision:
		case repair.refused[role] >= record.revision:
		case repair.removals[role] >= record.revision:
		default:
			missing = append(missing, role)
		}
	}
	for role := range r.roleHolders.All() {
		if r.roleHolders.FenceFor(epoch, role) > through {
			continue
		}
		if record, ok := scanned[role]; ok && (record.live || record.revision > through) {
			continue
		}
		surplus = append(surplus, role)
	}
	slices.Sort(missing)
	slices.Sort(surplus)
	return missing, surplus
}

// RoleClaimRepairReport is when the role claim copy every claim view answers from was last shown
// complete, and what the role claim watcher's last whole read of the bucket that completed found in
// that copy (RoleClaimRepair).
type RoleClaimRepairReport struct {
	// CompletedAt is when the copy was last shown complete, on the registry's clock (WithClock):
	// the stream-read send of the last certified whole read that completed (kvwatch.Read.Certified),
	// or of a later check that found the copy equal to the bucket (checkRoleCopy). It is zero until
	// one of them has shown the copy complete: before any whole read completes, and while every
	// whole read that completed was uncertified, whose time no certificate vouches for.
	CompletedAt time.Time
	// PutBack is how many claims the last whole read stored where the copy held none or held
	// another holder, and TookOut how many it removed while the copy held them: by a delete marker
	// it delivered, by a claim it delivered that this build cannot read, which gives its role to
	// nobody, or by the sweep at its completion. Both are zero for the first read of an epoch, the
	// start's, a recreated bucket's or a stream's that went back, which fills the copy rather than
	// repairing it. A claim another listener wrote while the read ran can count as put back: the
	// count does not tell that from drift.
	PutBack int
	TookOut int
	// Completed is how many whole reads of the bucket have completed since Open, certified or not.
	// PutBack and TookOut are reported from the first of them on, whether or not CompletedAt is.
	Completed int
	// Age is how long before the report the copy was last shown complete, on the registry's clock,
	// and zero while CompletedAt is zero: a copy never shown complete has no age, and Err reports
	// it as never shown rather than judge that zero. It is the age Err judges against
	// RoleClaimRepairBound, so a reader that reports it beside that error (/healthz) reports the
	// very reading the error was judged on.
	Age time.Duration
}

// RoleClaimRepair reports when the role claim copy was last shown complete, how long ago, and what
// the role claim watcher's last whole read of the bucket put back and took out of it. Every
// certified whole read that completes shows the copy complete at its stream read's send - the
// start's, a rewatch's that read in full, a re-read after a timed-out scan or a recreate, one a
// check that found a difference asked for, and one a missed change started - and so does every
// check that found the copy equal to the bucket. An uncertified whole read that completes counts,
// with what it repaired, and shows nothing: until a certified read or check shows the copy
// complete, the report carries no time and no age. A rewatch that resumed read no whole bucket,
// and leaves the report as it was until the check its completion runs. It makes no bucket call, so
// a report of the repair never waits on the bus.
func (r *Registry) RoleClaimRepair() RoleClaimRepairReport {
	r.holdersMu.RLock()
	defer r.holdersMu.RUnlock()
	repair := &r.roleRepair
	report := RoleClaimRepairReport{
		CompletedAt: repair.completedAt,
		PutBack:     repair.last.putBack,
		TookOut:     repair.last.tookOut,
		Completed:   repair.completed,
	}
	if !report.CompletedAt.IsZero() {
		report.Age = r.now().Sub(report.CompletedAt)
	}
	return report
}

// Err is nil while the copy the report names was last shown complete no longer ago than
// RoleClaimRepairBound, as of the report, and otherwise an error that says no whole read has
// completed, that no certified whole read or check has shown the copy complete yet, or how long
// ago the copy was last shown complete - by a certified whole read that completed or by a check
// that found it equal to the bucket. A copy past the bound may have lost a claim, or kept one the
// bucket no longer holds, for longer than the live window leaves its holder to renew it, so a
// caller that would decide on that copy reads this first; so may a copy never shown complete,
// however many uncertified whole reads filled it. It is a report on the repair, not on whether the
// view answers (RoleViewErr): a copy that goes on following its bucket while no check compares -
// each check's setup failing, say - still answers RolesHeldBy past the bound.
func (report RoleClaimRepairReport) Err() error {
	if report.Completed == 0 {
		return errors.New("no whole read of the role claims has completed")
	}
	if report.CompletedAt.IsZero() {
		return errors.New("no certified whole read or check has shown the role claim copy complete")
	}
	if report.Age > RoleClaimRepairBound {
		return fmt.Errorf("the role claim copy was last shown complete %s ago, past the %s bound",
			report.Age.Round(time.Millisecond), RoleClaimRepairBound)
	}
	return nil
}
