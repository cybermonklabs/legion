#!/usr/bin/env python3
"""Round 4b: writes tests/models/mark-protocol-r4/manifest-entry.json from logs/r4g-chain.txt (which faults the simulator caught,
with which property, at which bound) and the model's properties.

A fault that the simulator did not catch has no property to name and is left out (its patch stays in faults/). A
property that some fault violated only at the second, larger bound is marked deep-only.

Usage: mkmanifest4.py <ci samples> <ci steps> <ci timeout>
"""
import json
import re
import sys

SCRATCH = __file__.rsplit("/tools/", 1)[0]
DIR = "tests/models/mark-protocol-r4"

HOLDS = """oneSlotPerSession countMatchesRecords countWithinCap recordKeepsItsMail noEndLost endNeverAnsweredStale
staleEndNeverEndsNewer endFromMarkOwner endKeysBounded boundPerSession boundTotal limitCountsCopies chargeHeld
settledStoredHoldsCharge chargeHasRecord settledNoOrphanCharge takenAfterApplied settledEndTaken olderEndNeverApplied
markedHolderAnswers markedHolderKeepsRoles chargeOnce roleExpiryAfterAppliedEnd roleMailKeptWhileMarked
freezeLeavesNoUncountedRoleMail firstRecordFromNamedOwner recordOwnerIsSessionOwner settledCountExact thenItGoes
goneSessionFrees operatorEndsAbandonedMark settledOwnerMarkHolds settledNoStrayMark cleanupKeepsNewContexts
noneWaitsHolds decidedOnce flaggedMailKept noActWithoutFlag openKeyIffUnsettled settledNoOwedWrite
keyKeptWhileMarked""".split()
WITNESSES = """freedAfterResume deletedFreesAfterRoleMail operatorEndApplied restoredRecordFreed refusedAtCap retakenRecord
earlyEndApplied longStopEndApplied heldEndTakesNoRecord freedWithoutRoles restoredMarkRetaken claimWhileMailWaits
bEndWhileMailWaits restartBeforeTaken sendRacedFanout refusedNotOwner foreignMarkRefused returnedSessionMarked
olderMarkAnsweredEnded wokenForMail wokenForRoleMail countConflictRetried twoRecordsAtOnce lateAnswerArrived
strayChargeReleased receiptThenRelease removeGuardCaught chargeBatchRefused storedAsToday flagWritten openKeyFound
nameCleared storedUnderExistingCharge zeroKeyCreated owedKeyWritten noneWaitsRetried expiryBlockedByMark
claimRefusedByFlag twoAttemptsAtOnce flagOfAnotherMarkReplaced sameNRewriteApplied flipBackKept
absenceRetiredOutsideFence settledReached""".split()
FIRST_BOUND = (500, 40)


def caught_faults():
    found = {}
    for line in open(SCRATCH + "/logs/r4g-chain.txt"):
        m = re.match(r"fault (\S+): caught, (.+?) ?violated \(seed \d+, samples (\d+), steps (\d+)", line)
        if m:
            found[m.group(1)] = (m.group(2).split()[0], (int(m.group(3)), int(m.group(4))))
    return found


def main():
    samples, steps, timeout = int(sys.argv[1]), int(sys.argv[2]), sys.argv[3]
    caught = caught_faults()
    deep_only = {p for p, bound in caught.values() if bound != FIRST_BOUND}
    deep_only -= {p for p, bound in caught.values() if bound == FIRST_BOUND}
    props = []
    # Round 4b's findings 1 and 2 violate chargeHeld from reachable states (REPORT-r4b.md), so it is not a hold until
    # the contract answers. flaggedMailKept holds again once the minute pass anchors at its write (r4b2).
    for name in [h for h in HOLDS if h != "chargeHeld"]:
        p = {"name": name, "kind": "hold"}
        if name in deep_only:
            p["depths"] = ["deep"]
        props.append(p)
    # noChargeWithoutMessage is false between a charge and its store, but round 4's simulator did not reach that state
    # (REPORT-r4.md, "Coverage"), so it is not listed as a violation the pipeline must find.
    # A witness is listed only where r4g's witness run (seed 7, 1,000 x 100) reached it at least once.
    seen = dict((n, int(c)) for n, c in re.findall(r"(\w+) was observed in (\d+) trace",
                                                   open(SCRATCH + "/logs/r4g-witnesses-c1.out").read()))
    props += [{"name": w, "kind": "witness"} for w in WITNESSES if seen.get(w, 0) > 0]
    faults = [{"name": n, "patch": "%s/faults/%s.patch" % (DIR, n), "violates": caught[n][0]} for n in sorted(caught)]
    # Faults whose scripted run in mark_protocol_r4b_test.qnt fails on the named invariant (REPORT-r4b.md, items 2 and
    # finding 3); no simulation has caught them.
    for n, v in (("m4-5-admit-on-flag-alone", "roleExpiryAfterAppliedEnd"), ("sweep-anchor-at-read-time", "flaggedMailKept"),
                 ("v84-zero-without-mark-check", "recordKeepsItsMail")):
        if n not in caught:
            faults.append({"name": n, "patch": "%s/faults/%s.patch" % (DIR, n), "violates": v})
    entry = {
        "id": "mark-protocol-r4",
        "kind": "quint",
        "protocol": "An owner marks an agent's session so that its mail is kept while the agent suspends; fan-out keeps "
        "one record per marked session as its slot and frees it once nothing kept under it remains, and the role "
        "service decides each send once from leader reads, answers 'none waits' from open keys and stored messages, "
        "names each charge for one session and mark, and keeps the mark's protection as a flag and wait anchor in each "
        "role's lease, as mark contract v84 states it with INFRA-7055's mechanism version 12, whose words for rows 12 and 15 contract v88 carries.",
        "owner": "INFRA-7053",
        "dir": DIR,
        "code": [],
        "quint": {"main": "mark_protocol.qnt", "module": "mark_protocol_c1",
                  "tests": ["mark_protocol_test.qnt", "mark_protocol_cap2_test.qnt", "mark_protocol_r4b_test.qnt"]},
        "properties": props,
        "faults": faults,
        "depths": {
            "ci": {"limit": "5m", "simulate": {"seed": "0x51a7", "samples": samples, "steps": steps, "timeout": timeout}},
            "deep": {
                "simulate": {"samples": 20000, "steps": 100, "timeout": "60m"},
                "exhaustive": {"workers": 2, "heap": "8G", "timeout": "30m", "timeouts": {"transpile": "5m"}},
            },
        },
        "inputs": [],
    }
    with open("%s/%s/manifest-entry.json" % (SCRATCH, DIR), "w") as f:
        f.write(json.dumps(entry, indent=2) + "\n")
    print(len(props), len(faults), sorted(deep_only))


if __name__ == "__main__":
    main()
