package store

import (
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

const roleClaimRepairInterval = time.Minute

// RoleClaimRepairBound is the longest the role claim copy may go without a whole read of the bucket
// that completed before its repair is reported late (RoleClaimRepairReport.Err): the live window
// (contracts.SessionLiveWindow, 5 minutes) less two 90-second heartbeats
// (contracts.SessionHeartbeat). A claim the copy lost is back within the bound, and its holder's
// next heartbeat renews it within one heartbeat more, so the claim is renewed again before the live
// window its last renewal opened ends and before another session may take the role. It is a
// constant and no setting: a setting would have to refuse every value above the bound, and no
// caller needs another value.
const RoleClaimRepairBound = contracts.SessionLiveWindow - 2*contracts.SessionHeartbeat

const roleClaimRepairLoggedRoles = 10

type roleClaimRepair struct {
	repairing      bool
	scanned        bool
	sweeping       bool
	read           roleClaimRepairCounts
	completed      int
	completedEpoch uint64
	completedAt    time.Time
	last           roleClaimRepairCounts
}

func (repair *roleClaimRepair) begin(read kvwatch.Read) {
	repair.repairing = repair.completed > 0 && repair.completedEpoch == read.Epoch && !read.Recreated
	repair.scanned = false
	repair.read = roleClaimRepairCounts{}
}

func (repair *roleClaimRepair) endScan() { repair.scanned = true }

func (repair *roleClaimRepair) counting() bool { return repair.repairing && !repair.scanned }

func (repair *roleClaimRepair) delivered(role, before string, held bool, after string, holds bool) {
	switch {
	case holds && (!held || after != before):
		repair.read.notePutBack(role)
	case held && !holds:
		repair.read.noteTookOut(role)
	}
}

func (repair *roleClaimRepair) swept(role, _ string) {
	if repair.sweeping && repair.repairing {
		repair.read.noteTookOut(role)
	}
}

func (repair *roleClaimRepair) sweep(holders *kvwatch.Copy[string]) {
	repair.sweeping = true
	holders.CompleteRead()
	repair.sweeping = false
}

func (repair *roleClaimRepair) complete(read kvwatch.Read, at time.Time) roleClaimRepairCounts {
	repair.repairing = false
	repair.completed++
	repair.completedEpoch = read.Epoch
	repair.completedAt = at
	repair.last = repair.read
	return repair.read
}

type roleClaimRepairCounts struct {
	putBack, tookOut           int
	putBackRoles, tookOutRoles []string
}

func (c *roleClaimRepairCounts) notePutBack(role string) {
	c.putBack++
	if len(c.putBackRoles)+len(c.tookOutRoles) < roleClaimRepairLoggedRoles {
		c.putBackRoles = append(c.putBackRoles, role)
	}
}

func (c *roleClaimRepairCounts) noteTookOut(role string) {
	c.tookOut++
	if len(c.putBackRoles)+len(c.tookOutRoles) < roleClaimRepairLoggedRoles {
		c.tookOutRoles = append(c.tookOutRoles, role)
	}
}

// RoleClaimRepairReport is what the role claim watcher's last whole read of the bucket that
// completed found in the copy every claim view answers from (RoleClaimRepair).
type RoleClaimRepairReport struct {
	CompletedAt time.Time
	PutBack     int
	TookOut     int
	Completed   int
	Age         time.Duration
}

// RoleClaimRepair reports the role claim watcher's last whole read of the bucket that completed:
// when, how long ago, and what it put back and took out of the copy. Every read that completes
// counts - the start's, a rewatch's, a re-read after a timed-out scan or a recreate, and the
// scheduled read roleClaimRepairInterval after each of them - so the time is the copy's last repair
// however it came. It makes no bucket call, so a report of the repair never waits on the bus.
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
	if report.Completed > 0 {
		report.Age = r.now().Sub(report.CompletedAt)
	}
	return report
}

// Err is nil while the read report names completed no longer ago than RoleClaimRepairBound, as of
// the report, and otherwise an error that says no such read has completed, or how long ago the
// last one did. A copy past the bound may have lost a claim, or kept one the bucket no longer
// holds, for longer than the live window leaves its holder to renew it, so a caller that would
// decide on that copy reads this first. It is a report on the repair, not on whether the view
// answers (RoleViewErr): a copy that goes on following its bucket while no whole read completes -
// each scheduled read's setup failing, say - still answers RolesHeldBy past the bound.
func (report RoleClaimRepairReport) Err() error {
	if report.Completed == 0 {
		return errors.New("no whole read of the role claims has completed")
	}
	if report.Age > RoleClaimRepairBound {
		return fmt.Errorf("the last whole read of the role claims completed %s ago, past the %s bound",
			report.Age.Round(time.Millisecond), RoleClaimRepairBound)
	}
	return nil
}
