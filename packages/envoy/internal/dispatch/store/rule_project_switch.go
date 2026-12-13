package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// RuleProjectGateNamespace and RuleProjectGateKey are the two keys of R1's gate ("RPRJ", 0;
// copied-project gate), a transaction advisory lock that migration 20261212195003's arrival
// triggers take exclusively, at an earlier build's dashboard publish and its registration, and that
// every path of this change that keeps a copy tries shared, never waiting, before it acts (its
// trigger functions, graphstore's repair, and the ordered refs and outbox statements, through
// public.dispatch_rule_project_writing): so an arrival, which then turns the copies off, waits for
// every transaction that acted. RuleProjectDeregisterKey ("RPRJ", 1) is the key the trigger at the
// last graceful deregistration of this build takes first, which orders two deregistrations. The
// first key is a namespace of its own among the module's two-key locks (OwnerLockNamespace's
// list): it is not OwnerLockGateNamespace, since an earlier build of this rollout writes at
// owner_lock_protocol 1 and rule_project_writer 0, so the two gates guard different arrivals. They
// are exported, and spelled here as the migrations spell them, so a test reads the gate out of
// pg_locks.
const (
	RuleProjectGateNamespace int32 = 0x5250524A
	RuleProjectGateKey       int32 = 0
	RuleProjectDeregisterKey int32 = 1
)

// rowQuerier is what the reads of R1's switch read through: a pool, a transaction or a connection.
type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// selectEarlierRuleProjectProcess is the registry's half of the fleet read of an earlier build for
// R1's copies: a server_processes row at rule_project_writer 0, the column's default, which only a
// build before this change writes (migration 20261212195001), whose heartbeat is within $1 seconds
// of the database's now().
const selectEarlierRuleProjectProcess = `
	select exists (
		select from public.server_processes
		where rule_project_writer = 0
			and heartbeat_at > now() - make_interval(secs => $1))`

// selectEarlierRuleProjectWriter is the whole fleet read: the registry's half, or the mark the last
// arrival of an earlier build stamped (rule_project_earlier_mark, migration 20261212195002) younger
// than $2 seconds, which covers an earlier build's boot from its dashboard publish to its
// registration, as the owner lock's fleet read (public.owner_lock_fleet_read) covers it.
const selectEarlierRuleProjectWriter = `
	select exists (
			select from public.server_processes
			where rule_project_writer = 0
				and heartbeat_at > now() - make_interval(secs => $1))
		or exists (
			select from public.rule_project_earlier_mark
			where singleton and seen_at > now() - make_interval(secs => $2))`

// EarlierRuleProjectProcessLive reports whether the registry holds a live process of a build before
// R1's copies: a server_processes row at rule_project_writer 0 that has heartbeated within
// OwnerLockLegacyWindow of the database's now(), so until that row is deregistered or pruned. It
// reads the heartbeats alone: a database this tree's runner migrated, or a restored copy of
// production whose rows' heartbeats are older than the window, answers false, while
// EarlierRuleProjectWriter answers true on both until the mark ages (plan section 12's setup,
// storetest.MakeCopiesActing).
func EarlierRuleProjectProcessLive(ctx context.Context, q rowQuerier) (bool, error) {
	var live bool
	if err := q.QueryRow(ctx, selectEarlierRuleProjectProcess, OwnerLockLegacyWindow.Seconds()).Scan(&live); err != nil {
		return false, fmt.Errorf("store: read whether a Dispatch process of a build before the copied projects is live: %w", err)
	}
	return live, nil
}

// EarlierRuleProjectWriter reports whether a build before R1's copies may be in the fleet (plan
// section 6, "When"): a server_processes row at rule_project_writer 0 that has heartbeated within
// OwnerLockLegacyWindow (EarlierRuleProjectProcessLive), or the mark an earlier build's arrival
// stamped younger than OwnerLockMarkWindow. The fill turns the copies on only where it answers
// false, so every row and node an earlier build wrote is read by the pass. It reads the mark, which
// is the owner's alone (class OW), so q runs as the owner. It is in store, not processes, since
// storetest imports store and may not import processes.
func EarlierRuleProjectWriter(ctx context.Context, q rowQuerier) (bool, error) {
	var earlier bool
	if err := q.QueryRow(ctx, selectEarlierRuleProjectWriter, OwnerLockLegacyWindow.Seconds(), OwnerLockMarkWindow.Seconds()).Scan(&earlier); err != nil {
		return false, fmt.Errorf("store: read whether a Dispatch build before the copied projects may be in the fleet: %w", err)
	}
	return earlier, nil
}
