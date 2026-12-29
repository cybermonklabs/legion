#!/usr/bin/env python3
"""INFRA-3663 #13935 mutants: scratch runner, not for merge.

Runs each killer label once unmutated with its tests (the control: each must pass), then applies
each mutant alone (exact-string replacements, each anchor found exactly once), runs the tests that
must fail it, and restores the tree with git checkout. A mutant is CAUGHT when bazel exits 3 and a
named test's log has a FAIL line, SURVIVED when bazel exits 0, and UNKNOWN otherwise (a build
failure, or a failure of no named test). `mutants.py --check` only checks that every anchor occurs
once, without Bazel.
"""
import os
import re
import subprocess
import sys

ROOT = subprocess.run(["git", "-C", os.path.dirname(os.path.abspath(__file__)), "rev-parse", "--show-toplevel"],
                      stdout=subprocess.PIPE, text=True, check=True).stdout.strip()
D = "packages/envoy/internal/dispatch/"
MET = D + "githubapp/repair_meter.go"
TR = D + "githubapp/repair_transport.go"
CL = D + "githubapp/client.go"
RE = D + "githubapp/rest.go"
STP = D + "githubreads/stops.go"
BUD = D + "githubreads/budget.go"
PROC = D + "processes/processes.go"
LOSS = D + "cievents/repair_loss.go"
RUN = D + "cievents/repair.go"
PUB = D + "lanerepair/publisher.go"
SDL = "packages/envoy/cmd/dispatch/startup_delivery.go"
MIG = D + "store/migrations/20261229062353_ci_repair_budget.up.sql"

GA = "//packages/envoy/internal/dispatch/githubapp:githubapp_test"
CE = "//packages/envoy/internal/dispatch/cievents:cievents_test"
GR = "//packages/envoy/internal/dispatch/githubreads:githubreads_test"
PR = "//packages/envoy/internal/dispatch/processes:processes_test"
LR = "//packages/envoy/internal/dispatch/lanerepair:lanerepair_test"
ST = "//packages/envoy/internal/dispatch/store:store_test"
DL = "//packages/envoy/internal/dispatch/delivery:delivery_test"
CMD = "//packages/envoy/cmd/dispatch:dispatch_test"

CLOCK_ADMITS = "\treturn !t.Before(w1.Add(-repairClockBound)) && !t.After(w0.Add(repairClockBound))\n"
FENCE_CHECK = "\tif !seen.own || seen.opened == nil || seen.opened.After(t.Add(-RepairOpenWait)) {\n"

# (name, rule, [(label, [tests])], [(path, old, new)])
MUTANTS = [
    ("t1-no-count-lock", "T1 the key's lock holds each count from its sum to its commit",
     [(GA, ["TestTwoMetersAdmitNoMoreThanTheAllowanceBetweenThem"])],
     [(MET, "\tif err := lockRepairCount(ctx, tx, key); err != nil {\n", "\tif err := ctx.Err(); err != nil {\n")]),
    ("t2-window-62-rows", "T2 the count reads 63 minute rows",
     [(GA, ["TestTheCountReadsTheCurrentMinuteAndTheSixtyTwoBefore"])],
     [(MET, "key, t, RepairWindowRows-1).Scan(&sum)", "key, t, RepairWindowRows-2).Scan(&sum)")]),
    ("t2-second-clock-sample", "T2 the row is the minute of the one sample the admission checked",
     [(GA, ["TestTheCountReadsTheCurrentMinuteAndTheSixtyTwoBefore"])],
     [(MET, "\t\tvalues ($1, date_trunc('minute', $2::timestamptz), 1)\n",
       "\t\tvalues ($1, date_trunc('minute', clock_timestamp() + ($2::timestamptz - $2::timestamptz)), 1)\n")]),
    ("t3-no-write-deadline", "T3 an admitted request writes only before its write deadline",
     [(GA, ["TestAFlightPastItsWriteDeadlineSendsNothing"])],
     [(TR, "\tif !f.closed && now.After(f.admission.deadline) {\n",
       "\tif !f.closed && now.After(f.admission.deadline.Add(time.Hour)) {\n"),
      (TR, "\tdialer := net.Dialer{Deadline: flight.admission.deadline}\n", "\tdialer := net.Dialer{}\n"),
      (TR, "\tif err := c.Conn.SetWriteDeadline(c.flight.admission.deadline); err != nil {\n",
       "\tif err := c.Conn.SetWriteDeadline(time.Time{}); err != nil {\n")]),
    ("t3-linger-error-sends", "T3 a connection whose linger is not 0 sends nothing",
     [(GA, ["TestAFlightPastItsWriteDeadlineSendsNothing"])],
     [(TR, "\t\tif err := setLinger(tcp); err != nil {\n", "\t\tif err := setLinger(tcp); err != nil && tcp == nil {\n")]),
    ("t4-reused-connection-resends", "T4 one connection per request, never resent",
     [(GA, ["TestAConnectionClosedUnansweredIsNotResent"])],
     [(TR, "\t\tDisableKeepAlives:   true,\n", "\t\tDisableKeepAlives:   false,\n")]),
    ("t5-redirect-hop-uncounted", "T5 each redirect hop is counted",
     [(GA, ["TestEachRedirectHopIsCountedAndNoneLeavesTheOrigin"])],
     [(TR, "\tctx := req.Context()\n\tif !t.client.isAPIOrigin(req.URL) {\n",
       "\tctx := req.Context()\n\tif req.Response != nil {\n"
       "\t\thop := &repairFlight{admission: repairAdmission{deadline: time.Now().Add(time.Minute)}}\n"
       "\t\treturn t.wire.RoundTrip(req.WithContext(context.WithValue(ctx, flightKey{}, hop)))\n"
       "\t}\n\tif !t.client.isAPIOrigin(req.URL) {\n")]),
    ("t5-off-origin-sent", "T5 a hop to another origin is refused",
     [(GA, ["TestEachRedirectHopIsCountedAndNoneLeavesTheOrigin"])],
     [(TR, "\tif !t.client.isAPIOrigin(req.URL) {\n\t\tcloseRequestBody(req)\n"
           "\t\treturn nil, t.meter.refuse(ctx, githubreads.PassKey, githubreads.ReasonOffOrigin)\n\t}\n", "")]),
    ("t6a-pool-closed-sends", "T6(a) a count the database cannot start sends nothing",
     [(GA, ["TestTheMeterFailsClosed"])],
     [(MET, "\ttx, err := m.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})\n\tif err != nil {\n"
            "\t\treturn repairAdmission{}, m.refuse(ctx, key, githubreads.ReasonCountUnavailable)\n\t}\n",
       "\ttx, err := m.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})\n\tif err != nil {\n"
       "\t\treturn repairAdmission{key: key, admitted: time.Now(), deadline: time.Now().Add(m.writeWindow)}, nil\n\t}\n")]),
    ("t6b-rest-held-read-failure-sends", "T6(b) REST: a hold that cannot be read sends nothing",
     [(GA, ["TestTheMeterFailsClosed"])],
     [(RE, "\t\t\tif err != nil && c.meter != nil {\n\t\t\t\tcloseRequestBody(req)\n",
       "\t\t\tif err != nil && c.meter != nil && req == nil {\n\t\t\t\tcloseRequestBody(req)\n")]),
    ("t6b-graphql-held-read-failure-sends", "T6(b) GraphQL: a hold that cannot be read sends nothing",
     [(GA, ["TestTheMeterFailsClosed"])],
     [(CL, "\tif failed != nil && c.meter != nil {\n", "\tif failed != nil && c.meter != nil && key < githubreads.PassKey {\n"),
      (CL, "\tif err != nil && c.meter != nil {\n\t\treturn nil, 0, nil, c.meter.refuse(ctx, key, githubreads.ReasonHeldReadFailed)\n",
       "\tif err != nil && c.meter != nil && key < githubreads.PassKey {\n\t\treturn nil, 0, nil, c.meter.refuse(ctx, key, githubreads.ReasonHeldReadFailed)\n")]),
    ("t6c-lock-wait-past-its-bound", "T6(c) a count lock not taken within 2 s sends nothing",
     [(GA, ["TestTheMeterFailsClosed"])],
     [(MET, "set local lock_timeout = '2s'", "set local lock_timeout = '10s'")]),
    ("t6d-abort-after-insert-ignored", "T6(d) a count whose transaction failed after its insert sends nothing",
     [(GA, ["TestTheMeterFailsClosed"])],
     [(MET, "\t\tif err := m.hooks.afterInsert(ctx, tx); err != nil {\n",
       "\t\tif err := m.hooks.afterInsert(ctx, tx); err != nil && tx == nil {\n")]),
    ("t7-send-on-commit-error", "T7 a count whose commit answered an error sends nothing",
     [(GA, ["TestAnAmbiguousCommitSendsNothing"])],
     [(MET, "\t\tm.note(key, func(s *RepairKeyStats) { s.AmbiguousCommits++ })\n"
            "\t\treturn repairAdmission{}, m.refuse(ctx, key, githubreads.ReasonAmbiguousCommit)\n",
       "\t\tm.note(key, func(s *RepairKeyStats) { s.AmbiguousCommits++ })\n")]),
    ("t8-sent-before-the-meter", "T8 a request the meter refused is not sent, so its receipt stays unclaimed",
     [(CE, ["TestARefusedFirstRequestLeavesTheReceiptUnclaimed"])],
     [(RE, "\t\t\tif c.meter == nil {\n\t\t\t\tgithubreads.NoteSent(call.caller)\n\t\t\t}\n",
       "\t\t\tgithubreads.NoteSent(call.caller)\n")]),
    ("t9a-installation-stop-ends-pass", "T9 an installation's stop stops that installation alone",
     [(CE, ["TestARateLimitedInstallationStopsAloneAndPinsItsCursor"])],
     [(LOSS, "\t\tfrom = before\n\t}\n\treturn out, nil\n}\n",
       "\t\tif out.pinned {\n\t\t\treturn out, nil\n\t\t}\n\t\tfrom = before\n\t}\n\treturn out, nil\n}\n")]),
    ("t9b-cursor-follows-reads", "T9 the cursor is pinned before the stopped receipt",
     [(CE, ["TestARateLimitedInstallationStopsAloneAndPinsItsCursor"])],
     [(LOSS, "\t\tif !out.pinned && batch.processed > 0 {\n", "\t\tif batch.processed > 0 {\n")]),
    ("t9c-unfiltered-requery", "T9/T14 the scan goes on without the stopped installation's owners",
     [(CE, ["TestARateLimitedInstallationStopsAloneAndPinsItsCursor", "TestAHeldInstallationLeavesItsTurnToOthersAndKeepsItsPin"])],
     [(LOSS, "\t\tfiltered := len(p.without) != 0\n", "\t\tfiltered := len(p.without) < 0\n")]),
    ("t10a-app-calls-under-installation", "T10 every App-signed request counts under key 0",
     [(GA, ["TestEveryAppSignedRequestIsCountedUnderKeyZero"]), (CE, ["TestAColdReceiptCountsItsAppRequestsUnderKeyZero"])],
     [(TR, "\tadmission, err := t.meter.admit(ctx, key)\n",
       "\tif i := strings.Index(req.URL.Path, \"/app/installations/\"); key == githubreads.AppKey && i >= 0 {\n"
       "\t\tid := strings.TrimSuffix(req.URL.Path[i+len(\"/app/installations/\"):], \"/access_tokens\")\n"
       "\t\tif n, err := strconv.ParseInt(id, 10, 64); err == nil {\n\t\t\tkey = n\n\t\t}\n\t}\n"
       "\tadmission, err := t.meter.admit(ctx, key)\n")]),
    ("t10b-app-refusal-stops-one-installation", "T10 a refusal of an App request stops the pass",
     [(LR, ["TestARefusedMintStopsTheReadBeforeTheStreamBoundary"]), (CE, ["TestAColdReceiptCountsItsAppRequestsUnderKeyZero"])],
     [(STP, "\tif r.Key <= 0 {\n\t\treturn false\n\t}\n", "\tif r.Key < 0 {\n\t\treturn false\n\t}\n")]),
    ("t11-raise-only-the-scan", "T11 shape B reads 350 objects a pass",
     [(CE, ["TestShapeBReadsThreeHundredFiftyObjectsFromOnePage"])],
     [(RUN, "\tcase s.Shape.Reads > 0:\n", "\tcase s.Shape.Reads > 1<<30:\n")]),
    ("t12-census-62-rows", "T12 the census sums 63 minute rows",
     [(GA, ["TestTheCensusIsEachKeysSumOverTheSixtyThreeRows"])],
     [(MET, "\t\tgroup by installation_id`, RepairWindowRows-1)\n", "\t\tgroup by installation_id`, RepairWindowRows-2)\n")]),
    ("t13-grant-dropped", "T13 the read role reads every column of the budget tables",
     [(ST, ["TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchema"])],
     [(MIG, "    grant select (id, opened_at, opened_by, builds) on public.ci_repair_open to dispatch_reader;\n",
       "    grant select (id, opened_at, opened_by) on public.ci_repair_open to dispatch_reader;\n")]),
    ("t14-prefetched-rows-charged", "T14 only the receipts up to the stopped one are charged to the scan",
     [(CE, ["TestAHeldInstallationLeavesItsTurnToOthersAndKeepsItsPin"])],
     [(LOSS, "\t\tout.scanned += stop.index + 1\n\t\tp.scanned += stop.index + 1\n\t\tlimit -= stop.index + 1\n",
       "\t\tout.scanned += len(page)\n\t\tp.scanned += len(page)\n\t\tlimit -= len(page)\n")]),
    ("t15-m7-refused-receipt-processed", "T15/M7 a pass-budget refusal saves the cursor at the first unread receipt",
     [(CE, ["TestAPassBudgetRefusalSavesTheCursorAtTheFirstUnreadReceipt"])],
     [(LOSS, "\t\t\tb.stop = &receiptStop{index: i, refusal: refusal, claim: s.claimAtStop(ctx, r.receiptDebt, read, refusal)}\n",
       "\t\t\tb.processed++\n\t\t\tb.stop = &receiptStop{index: i, refusal: refusal, claim: s.claimAtStop(ctx, r.receiptDebt, read, refusal)}\n")]),
    ("t16-rest-limit-unnoted", "T16 a REST limit GitHub answered reaches the register",
     [(GA, ["TestEachRefusalReachesTheStopRegisterWithItsInstallation"])],
     [(RE, "\t\t\tkey, _ := c.scopeKey(call.scope)\n\t\t\tnoteLimited(call.caller, key, call.answer.limited)\n", "")]),
    ("t16-rest-hold-unnoted", "T16 a REST hold read before sending reaches the register",
     [(GA, ["TestEachRefusalReachesTheStopRegisterWithItsInstallation"])],
     [(RE, "\t\t\t\tkey, _ := c.scopeKey(call.scope)\n\t\t\t\tnoteHeld(call.caller, key, held)\n", "")]),
    ("t16-graphql-send-hold-unnoted", "T16 a GraphQL send held on the installation's scope reaches the register",
     [(GA, ["TestEachRefusalReachesTheStopRegisterWithItsInstallation"])],
     [(CL, "\t\tc.countRefused(ctx, scope, \"Bearer \"+token, githubrate.GraphQL)\n\t\tnoteHeld(ctx, key, held)\n",
       "\t\tc.countRefused(ctx, scope, \"Bearer \"+token, githubrate.GraphQL)\n")]),
    ("t16-graphql-preflight-hold-unnoted", "T16 a GraphQL preflight hold reaches the register",
     [(GA, ["TestEachRefusalReachesTheStopRegisterWithItsInstallation", "TestAFollowingRequestInsideARecordedWaitReachesNoGitHub"])],
     [(CL, "\tif held != nil {\n\t\tnoteHeld(ctx, key, held)\n\t\treturn held, nil\n\t}\n", "\tif held != nil {\n\t\treturn held, nil\n\t}\n")]),
    ("t16-graphql-cutoff-limit-unnoted", "T16 a GraphQL limit named by a cut-off answer reaches the register",
     [(GA, ["TestEachRefusalReachesTheStopRegisterWithItsInstallation"])],
     [(CL, "\t\t\tnoteFailure(ctx, limitNoted(http.MethodPost, target, limited))\n\t\t\tnoteLimited(ctx, key, limited)\n"
           "\t\t\treturn nil, status, header, times, limited\n",
       "\t\t\tnoteFailure(ctx, limitNoted(http.MethodPost, target, limited))\n\t\t\treturn nil, status, header, times, limited\n")]),
    ("t16-graphql-unheld-limit-unnoted", "T16 a GraphQL limit of a client with no shared holds reaches the register",
     [(GA, ["TestEachRefusalReachesTheStopRegisterWithItsInstallation"]), (CE, ["TestARateLimitedInstallationStopsAloneAndPinsItsCursor"])],
     [(CL, "\t\t\tnoteFailure(ctx, limitNoted(http.MethodPost, target, limited))\n\t\t\tnoteLimited(ctx, key, limited)\n\t\t}\n",
       "\t\t\tnoteFailure(ctx, limitNoted(http.MethodPost, target, limited))\n\t\t}\n")]),
    ("t16-graphql-whole-limit-unnoted", "T16 a GraphQL RATE_LIMITED answer reaches the register",
     [(CE, ["TestARateLimitedInstallationStopsAloneAndPinsItsCursor"])],
     [(CL, "\tnoteFailure(ctx, limitNoted(http.MethodPost, target, limited))\n\tnoteLimited(ctx, key, limited)\n"
           "\treturn body, status, header, times, limited\n",
       "\tnoteFailure(ctx, limitNoted(http.MethodPost, target, limited))\n\treturn body, status, header, times, limited\n")]),
    ("t16-budget-refusal-unnoted", "T16 a refused Spend reaches the register",
     [(GR, ["TestASpentBudgetIsAPassStop"])],
     [(BUD, "\t\tNoteRefused(ctx, Refusal{Key: PassKey, Reason: ReasonPassBudget})\n", "")]),
    ("t16d-stream-read-first", "T16(d) a refused mint is the read's error before the stream is asked",
     [(LR, ["TestARefusedMintStopsTheReadBeforeTheStreamBoundary"])],
     [(PUB, "stops.Since(mark), func(r githubreads.Refusal)", "stops.Since(mark+1<<30), func(r githubreads.Refusal)")]),
    ("t16e-prefix-after-interior-stop", "T16(e) an interior pass stop reads no prefix page",
     [(DL, ["TestAnInteriorPassStopReadsNoPrefixPage"])],
     [(LOSS, "\tif p.stop != nil {\n\t\treturn probeErr\n\t}\n\treturn errors.Join(", "\treturn errors.Join("),
      (LOSS, "\t\tif ctx.Err() != nil || scanLeft <= 0 || requestsLeft <= 0 || p.stop != nil {\n",
       "\t\tif ctx.Err() != nil || scanLeft <= 0 || requestsLeft <= 0 {\n")]),
    ("t16-graphql-hold-under-pass-key", "T16 a GraphQL hold of the global scope is the installation's refusal",
     [(GA, ["TestEachRefusalReachesTheStopRegisterWithItsInstallation"])],
     [(CL, "\tkey := githubreads.PassKey\n\tif installationID != 0 {\n", "\tkey := githubreads.PassKey\n\tif installationID < 0 {\n")]),
    ("hold-record-failure-uncounted", "visibility: a limit the holds did not take is counted",
     [(GA, ["TestALimitTheHoldsDidNotTakeIsCounted"])],
     [(RE, "\t\tkey, _ := c.scopeKey(scope)\n\t\tgithubreads.NoteHoldRecordFailed(ctx, key)\n", "")]),
    ("t17-lower-bound-at-w0", "T17 the sample is bounded at both ends: w1 - 5 s <= t",
     [(GA, ["TestTheClockCheckBoundsTheSampleAtBothEnds"])],
     [(MET, CLOCK_ADMITS, "\treturn !t.Before(w0.Add(-repairClockBound)) && !t.After(w0.Add(repairClockBound))\n")]),
    ("t17-upper-bound-at-w1", "T17 the sample is bounded at both ends: t <= w0 + 5 s",
     [(GA, ["TestTheClockCheckBoundsTheSampleAtBothEnds"])],
     [(MET, CLOCK_ADMITS, "\treturn !t.Before(w1.Add(-repairClockBound)) && !t.After(w1.Add(repairClockBound))\n")]),
    ("t17-charge-the-default", "T17 a clock outside the bound charges the key's largest allowance",
     [(GA, ["TestADatabaseClockOutsideTheHostsChargesTheLargestAllowance"])],
     [(MET, "\t\t\tkey, t, m.largest(key)); err == nil && m.commit(ctx, tx) == nil {\n",
       "\t\t\tkey, t, RepairAllowanceDefault); err == nil && m.commit(ctx, tx) == nil {\n")]),
    ("t17-unchecked-sample-prunes", "T17 only a checked sample prunes",
     [(GA, ["TestADatabaseClockOutsideTheHostsChargesTheLargestAllowance"])],
     [(MET, "\tif !repairClockAdmits(w0, t, w1) {\n\t\tif _, err := tx.Exec(ctx, `insert into ci_repair_calls",
       "\tif !repairClockAdmits(w0, t, w1) {\n"
       "\t\t_, _ = tx.Exec(ctx, `delete from ci_repair_calls where installation_id = $1 and minute < date_trunc('minute', $2::timestamptz) - make_interval(secs => $3)`, key, t, repairPruneAge.Seconds())\n"
       "\t\tif _, err := tx.Exec(ctx, `insert into ci_repair_calls")]),
    ("t18-61-minute-wait", "T18 the meter admits 62 minutes after the open",
     [(GA, ["TestTheMeterWaitsSixtyTwoMinutesAfterTheOpen"])],
     [(MET, "\tRepairOpenWait = 62 * time.Minute\n", "\tRepairOpenWait = 61 * time.Minute\n")]),
    ("t18-open-ignores-unmetered-builds", "T18 open refuses while a live row runs an unmetered build",
     [(GA, ["TestOpenChecksTheRegistryAndStoresTheSampleItChecked"])],
     [(MET, "filter (where p.commit <> '' and not (p.commit = any(o.builds))), '{}')",
       "filter (where p.commit <> '' and p.commit = '-'), '{}')")]),
    ("t18-open-with-an-empty-registry", "D3 open refuses while the registry is empty",
     [(GA, ["TestOpenChecksTheRegistryAndStoresTheSampleItChecked"])],
     [(MET, "\tcase live == 0:\n", "\tcase live < 0:\n")]),
    ("t18-no-auto-close", "T18 an unmetered build seen at an admission closes the fence",
     [(GA, ["TestAnUnmeteredBuildSeenAtAnAdmissionClosesTheFence"])],
     [(MET, "\tif len(seen.older) > 0 {\n\t\tif seen.opened != nil {\n\t\t\t_ = m.closeForOlderBuild(ctx, tx)\n\t\t}\n",
       "\tif len(seen.older) > 0 {\n")]),
    ("t18-closed-fence-admits", "T18 a closed fence admits nothing",
     [(GA, ["TestTheFenceAdmitsNothingWhileClosed"])],
     [(MET, FENCE_CHECK, "\tif !seen.own || seen.opened != nil && seen.opened.After(t.Add(-RepairOpenWait)) {\n")]),
    ("own-row-unchecked", "v4.2 ruling 1: the meter admits only while it reads its own live row",
     [(GA, ["TestTheMeterAdmitsOnlyWhileItSeesItsOwnLiveRow"])],
     [(MET, FENCE_CHECK, "\tif seen.opened == nil || seen.opened.After(t.Add(-RepairOpenWait)) {\n")]),
    ("heartbeat-error-ignored", "v4.2 ruling 1: a failed heartbeat stops admission",
     [(GA, ["TestTheMeterAdmitsOnlyWhileItSeesItsOwnLiveRow"])],
     [(MET, "\tseen.own = seen.own && id != \"\" && beatErr == nil\n", "\tseen.own = seen.own && id != \"\"\n\t_ = beatErr\n")]),
    ("heartbeat-error-unrecorded", "v4.2 ruling 1: a failed heartbeat is the registration's error",
     [(PR, ["TestAFailedHeartbeatIsTheRegistrationsErrorUntilOneSucceeds"])],
     [(PROC, "\t\t\tr.beatErr.Store(&err)\n", "")]),
    ("t19-allowance-read-once", "T19 the allowance is read at each admission",
     [(GA, ["TestEachInstallationHasItsOwnAllowance"])],
     [(MET, "const repairPruneAge = 2 * time.Hour\n", "const repairPruneAge = 2 * time.Hour\n\nvar mutantAllowances = map[int64]int64{}\n"),
      (MET, "\tm.note(key, func(s *RepairKeyStats) {\n\t\ts.Rolling, s.Allowance, s.AllowanceSetAt = int(sum), int(allowance), setAt\n",
       "\tif seen, ok := mutantAllowances[key]; ok {\n\t\tallowance = seen\n\t} else {\n\t\tmutantAllowances[key] = allowance\n\t}\n"
       "\tm.note(key, func(s *RepairKeyStats) {\n\t\ts.Rolling, s.Allowance, s.AllowanceSetAt = int(sum), int(allowance), setAt\n")]),
    ("t19-default-1501", "T19 an installation with no row has 1,500",
     [(GA, ["TestEachInstallationHasItsOwnAllowance"])],
     [(MET, "\tRepairAllowanceDefault = 1500\n", "\tRepairAllowanceDefault = 1501\n")]),
    ("t19-cap-2001", "T19 the table refuses an allowance above 2,000",
     [(GA, ["TestEachInstallationHasItsOwnAllowance"])],
     [(MIG, "    calls bigint not null check (calls between 1 and 2000),\n", "    calls bigint not null check (calls between 1 and 2001),\n")]),
    ("t20-constant-prefix", "T20 the pass log names the scan path it ran",
     [(CE, ["TestThePassLogNamesTheScanPath"])],
     [(RUN, "\t\tp.scanPath = scanPathLegacy\n", "\t\tp.scanPath = scanPathPrefix\n")]),
    ("register-every-refusal-an-installation-stop", "register: only rate_limited, held and allowance stop one installation",
     [(GR, ["TestARefusalStopsOneInstallationOnlyForItsOwnLimits"])],
     [(STP, "\tswitch r.Reason {\n\tcase ReasonRateLimited, ReasonHeld, ReasonAllowance:\n\t\treturn true\n\t}\n\treturn false\n",
       "\treturn r.Reason != \"\"\n")]),
    ("register-owner-unfilled", "register: each refusal keeps its receipt's owner",
     [(GR, ["TestTheRegisterKeepsEachRefusalWithItsOwner"])],
     [(STP, "\tif r.Owner == \"\" {\n\t\tr.Owner = OwnerOf(ctx)\n\t}\n", "")]),
    ("fence-build-added-twice", "the fence adds each build once",
     [(GA, ["TestAddRepairBuildAddsEachBuildOnce"])],
     [(MET, "where id and not ($1::text = any(builds))`", "where id`")]),
    ("pass-scanned-uncounted", "visibility: the pass line counts the receipts it scanned (red proof of its test)",
     [(CE, ["TestShapeBReadsThreeHundredFiftyObjectsFromOnePage"])],
     [(LOSS, "\t\t\tp.scanned += len(page)\n", ""), (LOSS, "\t\tp.scanned += stop.index + 1\n", "")]),
    ("key-allowance-dropped", "the allowance bounds the reads under a key's claim",
     [(CE, ["TestTheAllowanceBoundsTheReadsUnderAKeysClaim"])],
     [(MET, "\tif sum+1 > allowance {\n", "\tif false && sum+1 > allowance {\n")]),
    ("key-server-unmetered", "the server's repair client counts each request before it is sent",
     [(CMD, ["TestEveryGitHubCallerCountsUnderItsOwnKind"])],
     [(SDL, "\t\tgithubapp.WithRepairMeter(meter))\n", "\t\tgithubapp.WithUserAgent(ciRepairUserAgent))\n")]),
    ("stall-claimed-receipts-scanned", "a pinned scan skips owed receipts whose claim is live",
     [(CE, ["TestAHeldInstallationLeavesItsTurnToOthersAndKeepsItsPin"])],
     [(LOSS, "\t\tand (c.covered or not exists (select from ci_receipt_repairs k\n", "\t\tand (true or not exists (select from ci_receipt_repairs k\n")]),
]



# Rerun after the restack onto the client's head: the mutants on lines the restack moved, or whose
# killer test the new base changed.
MUTANTS = [m for m in MUTANTS if m[0] in {"t1-no-count-lock", "t2-window-62-rows", "t2-second-clock-sample", "t3-no-write-deadline", "t3-linger-error-sends", "t4-reused-connection-resends", "t5-redirect-hop-uncounted", "t5-off-origin-sent", "t6a-pool-closed-sends", "t6b-rest-held-read-failure-sends", "t6b-graphql-held-read-failure-sends", "t6c-lock-wait-past-its-bound", "t6d-abort-after-insert-ignored", "t7-send-on-commit-error", "t8-sent-before-the-meter", "t9a-installation-stop-ends-pass", "t9b-cursor-follows-reads", "t9c-unfiltered-requery", "t10a-app-calls-under-installation", "t10b-app-refusal-stops-one-installation", "t11-raise-only-the-scan", "t12-census-62-rows", "t13-grant-dropped", "t14-prefetched-rows-charged", "t15-m7-refused-receipt-processed", "t16-rest-limit-unnoted", "t16-rest-hold-unnoted", "t16-graphql-send-hold-unnoted", "t16-graphql-preflight-hold-unnoted", "t16-graphql-cutoff-limit-unnoted", "t16-graphql-unheld-limit-unnoted", "t16-graphql-whole-limit-unnoted", "t16-budget-refusal-unnoted", "t16d-stream-read-first", "t16e-prefix-after-interior-stop", "t16-graphql-hold-under-pass-key", "hold-record-failure-uncounted", "t17-lower-bound-at-w0", "t17-upper-bound-at-w1", "t17-charge-the-default", "t17-unchecked-sample-prunes", "t18-61-minute-wait", "t18-open-ignores-unmetered-builds", "t18-open-with-an-empty-registry", "t18-no-auto-close", "t18-closed-fence-admits", "own-row-unchecked", "heartbeat-error-ignored", "heartbeat-error-unrecorded", "t19-allowance-read-once", "t19-default-1501", "t19-cap-2001", "t20-constant-prefix", "register-every-refusal-an-installation-stop", "register-owner-unfilled", "fence-build-added-twice", "pass-scanned-uncounted", "key-allowance-dropped", "key-server-unmetered", "stall-claimed-receipts-scanned"}]

def check():
    bad = 0
    for name, _, _, edits in MUTANTS:
        for path, old, _ in edits:
            n = open(os.path.join(ROOT, path)).read().count(old)
            if n != 1:
                bad += 1
                print(f"ANCHOR {name}: found {n} times in {path}: {old!r}")
    names = [m[0] for m in MUTANTS]
    if len(names) != len(set(names)):
        bad += 1
        print("ANCHOR duplicate mutant names")
    print(f"ANCHORS {len(MUTANTS)} mutants, {bad} problems")
    return bad == 0


def apply(edits):
    for path, old, new in edits:
        full = os.path.join(ROOT, path)
        text = open(full).read()
        if text.count(old) != 1:
            raise RuntimeError(f"anchor found {text.count(old)} times in {path}")
        open(full, "w").write(text.replace(old, new))


def restore():
    subprocess.run(["git", "-C", ROOT, "checkout", "--", "packages/envoy"], check=True)
    dirty = subprocess.run(["git", "-C", ROOT, "status", "--porcelain", "--untracked-files=no"],
                           stdout=subprocess.PIPE, text=True, check=True).stdout
    if dirty.strip():
        raise SystemExit("tree not clean after restore:\n" + dirty)


CONTROL = re.compile(r"[\x00-\x08\x0b-\x1f]")


def bazel_test(args, label, tests):
    bazel, cache, base, snapshots, resources = args
    head = subprocess.run(["git", "-C", ROOT, "rev-parse", "HEAD"], stdout=subprocess.PIPE, text=True).stdout.strip()
    cmd = [bazel, "--host_jvm_args=-Xmx16g", "test", "--config=ci", f"--disk_cache={cache}", "--nocache_test_results",
           "--remote_download_minimal", *resources, f"--repo_env=LEGION_BASE_SHA={base}",
           "--repo_env=LEGION_BASE_KIND=merged-range", f"--repo_env=LEGION_BASE_SNAPSHOTS={snapshots}",
           f"--build_metadata=COMMIT_SHA={head}", "--noshow_progress", label,
           "--test_arg=-test.run=^(" + "|".join(tests) + ")$"]
    pkg, target = label[2:].split(":")
    log = os.path.join(TESTLOGS, pkg, target, "test.log")
    xml = os.path.join(TESTLOGS, pkg, target, "test.xml")
    for stale in (log, xml):
        if os.path.exists(stale):
            os.remove(stale)
    proc = subprocess.run(cmd, cwd=ROOT, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    text = CONTROL.sub("", open(log, errors="replace").read()) if os.path.exists(log) and proc.returncode in (0, 3) else ""
    cases = CONTROL.sub("", open(xml, errors="replace").read()) if os.path.exists(xml) and proc.returncode in (0, 3) else ""
    return proc.returncode, text, CONTROL.sub("", proc.stdout), cases


def xml_results(cases):
    """Top-level test name -> passed, from rules_go's test.xml (the log has no PASS lines: no -test.v)."""
    out = {}
    for m in re.finditer(r'<testcase [^>]*name="([^"/]+)"[^>]*?(/>|>(.*?)</testcase>)', cases, re.S):
        out[m.group(1)] = "<failure" not in (m.group(3) or "") and "<error" not in (m.group(3) or "")
    return out


def failing_lines(text, tests, cases):
    fails = [l.strip() for l in text.splitlines() if re.match(r"\s*--- FAIL: ", l)]
    named = [l for l in fails if any(l.startswith(f"--- FAIL: {t} ") or l.startswith(f"--- FAIL: {t}/") for t in tests)]
    named += [f"(test.xml) {t} failed" for t, ok in xml_results(cases).items() if not ok and t in tests]
    asserts = [l.strip() for l in text.splitlines()
               if re.match(r"\s+\S+_test\.go:\d+: ", l) and "storetest:" not in l and "testdb:" not in l]
    return named, fails, asserts


def main():
    if sys.argv[1:] == ["--check"]:
        sys.exit(0 if check() else 1)
    if not check():
        sys.exit(2)
    args = (sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4], sys.argv[5:])
    global TESTLOGS
    TESTLOGS = subprocess.run([args[0], "info", "bazel-testlogs"], cwd=ROOT, stdout=subprocess.PIPE,
                              text=True, check=True).stdout.strip()
    print("RESULT head " + subprocess.run(["git", "-C", ROOT, "rev-parse", "HEAD"], stdout=subprocess.PIPE, text=True).stdout.strip())
    controls = {}
    for _, _, runs, _ in MUTANTS:
        for label, tests in runs:
            controls.setdefault(label, set()).update(tests)
    ok = True
    for label in sorted(controls):
        tests = sorted(controls[label])
        rc, text, out, cases = bazel_test(args, label, tests)
        results = xml_results(cases)
        missing = [t for t in tests if not results.get(t)]
        good = rc == 0 and not missing
        ok &= good
        print(f"RESULT control {label}: {'PASS' if good else 'FAIL'} (bazel exit {rc}, test.xml passes {len(tests) - len(missing)} of {len(tests)} tests; not passed: {missing})")
        if not good:
            print("\n".join("    | " + l for l in (text or out).splitlines()[-40:]))
    counts = {"CAUGHT": 0, "SURVIVED": 0, "UNKNOWN": 0}
    for name, rule, runs, edits in MUTANTS:
        apply(edits)
        verdicts = []
        try:
            for label, tests in runs:
                rc, text, out, cases = bazel_test(args, label, tests)
                named, fails, asserts = failing_lines(text, tests, cases)
                if rc == 3 and named:
                    verdict = "CAUGHT"
                elif rc == 0:
                    verdict = "SURVIVED"
                else:
                    verdict = "UNKNOWN"
                verdicts.append(verdict)
                print(f"--- {name} on {label}: bazel exit {rc}: {verdict}")
                for l in named[:6]:
                    print("    " + l)
                for l in asserts[:6]:
                    print("    " + l[:400])
                if verdict == "UNKNOWN":
                    print("\n".join("    | " + l[:300] for l in (text or out).splitlines()[-30:]))
        finally:
            restore()
        verdict = "CAUGHT" if "CAUGHT" in verdicts else ("UNKNOWN" if "UNKNOWN" in verdicts else "SURVIVED")
        counts[verdict] += 1
        ok &= verdict == "CAUGHT"
        print(f"RESULT {name}: {verdict} ({rule})")
    print(f"RESULT all: {'PASS' if ok else 'FAIL'} {counts}")
    sys.exit(0 if ok else 1)


if __name__ == "__main__":
    main()
