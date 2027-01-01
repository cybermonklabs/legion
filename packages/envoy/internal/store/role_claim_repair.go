package store

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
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

type RoleClaimRepairReport struct {
	CompletedAt time.Time
	PutBack     int
	TookOut     int
	Completed   int
	Age         time.Duration
}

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

// RoleClaimUnread reports whether the last whole read of the role claims left role out because the
// stream's leader could not read its claim (kvwatch.Watcher.Unread). This registry may then not have
// renewed the claim, so the claim's age does not show that its holder is gone.
func (r *Registry) RoleClaimUnread(role string) bool {
	return slices.Contains(r.roleWatcher.Unread(), role)
}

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
