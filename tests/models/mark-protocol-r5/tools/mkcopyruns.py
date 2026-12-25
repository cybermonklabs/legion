#!/usr/bin/env python3
"""Writes mark_copy_test.qnt beside this tools directory: round 5b's scripted runs of mark_copy, one for each check case
of the copy design that the module draws, one for each planted fault (it passes here and fails on the fault's patch),
and one for each counterexample against the design (it reproduces the violation). Every run checks every hold
invariant after every step; a fault's run checks its target first; a counterexample's run checks every invariant after
every step but the last, and then that the target fails.

Usage: mkcopyruns.py
"""
import os

TOOLS = os.path.dirname(os.path.abspath(__file__))
DIR = os.path.dirname(TOOLS)
CHUNK = 10

# S's mark N=1 applied and heard; then resumed with end (a) applied and heard.
MARK = ['ownerSuspend("S")', 'fanMark', 'fanCopy', 'fanRecord', 'fanAnswer', 'hear("S")']
END = ['ownerEnd("S")', 'fanEnd("S", "own")', 'fanCopy', 'fanRecord', 'fanAnswer', 'hear("S")']
SETTLE = ['reconLists', 'reconSettle("S")', 'reconSettle("T")', 'plainFinishes']
GATED = ['fanStarts', 'reconSettle("S")', 'reconSettle("T")', 'reconNextPass', 'reconSettle("S")', 'reconSettle("T")',
         'reconFinishes']
WRITE = ['fanCopy', 'fanRecord', 'fanAnswer']
# S's record deleted: its end taken, `EndKeyKeep` passed since the end and its key, the tombstone written.
DELETE = ['tick', 'tick', 'tick', 'tick', 'fanEndKeyGoes("S", "own")', 'fanDelete("S")', 'fanCopy', 'fanRecord']
# The same three for session T.
MARK_T = [x.replace('"S"', '"T"') for x in MARK]
END_T = [x.replace('"S"', '"T"') for x in END]
DELETE_T = [x.replace('"S"', '"T"') for x in DELETE]

# name: (doc, steps, final expectation, target: None, an invariant name, or "CX")
RUNS = {
    "deposedCreateAppliedTest": (
        "Check case: a deposed owner's create lands after a takeover's write-back of that create to its `prior` and\n"
        "  /// before the new owner's fenced write; a live head names the owner and binding and no end of that N stands.\n"
        "  /// Fan-out copies the record and the replay at P answers the mark applied once; the record stands.",
        ['ownerSuspend("S")', 'fanMark', 'fanCopy', 'takeover'] + SETTLE + ['land("S")', 'fanDecide("S")', 'fanMark', 'hear("S")'],
        'rec("S").has and not(rec("S").ended) and agree(rec("S"), cpy("S")) and believed("S") and deposedWriteCopied', None),
    "deposedCreateAfterEndTest": (
        "Check case: the same, but the owner put end (a) for that N: the deposed create lands, fan-out copies it, the end\n"
        "  /// applies, and the mark is answered ended, never applied first.",
        ['ownerSuspend("S")', 'fanMark', 'fanCopy', 'takeover', 'ownerEnd("S")'] + SETTLE
        + ['land("S")', 'fanDecide("S")', 'fanEnd("S", "own")'] + WRITE + ['hear("S")', 'fanMark', 'hear("S")'],
        'rec("S").ended and rec("S").kind == "a" and rec("S").n == 1', None),
    "fencedEndBeatsDeposedRaiseTest": (
        "Check case: a takeover writes back a raise while the deposed owner's raise of the same N is in flight; the\n"
        "  /// owner's end (a) for that N stands, so the new owner writes it by compare-and-set at the revision it read; the\n"
        "  /// deposed raise is refused and the record stands ended (a) at N.",
        MARK + END + ['ownerSuspend("S")', 'fanMark', 'fanCopy', 'takeover', 'ownerEnd("S")'] + SETTLE
        + ['fanDecide("S")'] + WRITE + ['resolve("S")', 'fanEnd("S", "own")', 'hear("S")', 'fanMark', 'hear("S")'],
        'rec("S").ended and rec("S").kind == "a" and rec("S").n == 2 and fencedEndLanded and w.flights == Set()', None),
    "noLiveHeadCaseMTest": (
        "Check case: at a takeover no live head names a written-back create's session; the new owner writes case m ended\n"
        "  /// at revision 0, and the deposed create is refused.",
        ['ownerSuspend("S")', 'fanMark', 'fanCopy', 'headRetires("S")', 'takeover'] + SETTLE
        + ['fanDecide("S")'] + WRITE + ['resolve("S")'],
        'rec("S").ended and rec("S").kind == "m" and w.flights == Set()', None),
    "notOwnerThenDeposedCreateTest": (
        "Check case (deposed paths): at a takeover the replay at P answers S's mark not_owner with no write (no live\n"
        "  /// head; marks do not wait for the reconcile, spec v19 line 135); the old process's create then lands before\n"
        "  /// the listing, so its copy matches the record and the reconcile settles S with nothing (copy rules v7 lines\n"
        "  /// 75-80 write back only a copy still newer than its record); the session's stored retirement, held until S is\n"
        "  /// settled, then ends the record with (c).",
        ['ownerSuspend("S")', 'fanMark', 'fanCopy', 'headRetires("S")', 'takeover', 'fanMark', 'land("S")'] + SETTLE
        + ['fanRetire("S")', 'fanCopy', 'fanRecord'],
        'rec("S").ended and rec("S").kind == "c" and w.lane.exists(a => a.s == "S" and a.res == "not_owner")', None),
    "plainStartEndWaitsTest": (
        "Check case: a plain start where a create has a copy and no record while the old process's put is in flight;\n"
        "  /// the owner's end (a) arrives before the listing returns and waits until the write-back set the pending view,\n"
        "  /// then lands by the fenced ended write; the old process's create never stands.",
        ['ownerSuspend("S")', 'fanMark', 'fanCopy', 'fanStops', 'ownerEnd("S")', 'fanStarts'] + SETTLE
        + ['fanDecide("S")'] + WRITE + ['resolve("S")', 'fanEnd("S", "own")', 'hear("S")'],
        'rec("S").ended and rec("S").kind == "a" and w.flights == Set()', None),
    "refusedRaiseRewritesCopyTest": (
        "Check case: a raise that the full bucket refuses: fan-out rewrites the copy from the record and only then\n"
        "  /// answers refused; room frees, a takeover follows, and its reconcile writes nothing forward.",
        MARK + END + ['ownerSuspend("S")', 'fills', 'fanMark', 'fanCopy', 'fanRecord', 'fanWriteBack', 'hear("S")',
                      'roomFrees', 'takeover'] + SETTLE,
        'rec("S").n == 1 and rec("S").ended and agree(rec("S"), cpy("S")) and ownKey("S").n == 2', None),
    "crashRefusedRaiseTakeoverTest": (
        "Check case: a crash after a raise that the full bucket refused and before the copy's write-back, then a takeover\n"
        "  /// while the bucket is still full: the reconcile rewrites the copy from the record and writes nothing forward.",
        MARK + END + ['ownerSuspend("S")', 'fills', 'fanMark', 'fanCopy', 'fanRecord', 'takeover'] + SETTLE,
        'rec("S").n == 1 and rec("S").ended and cpy("S").ver == rec("S").ver and w.fo.pendv.get("S").has', None),
    "crashRaiseBeforeRecordTest": (
        "Check case: a crash after a raise's copy and before its record write, then a plain restart: the reconcile\n"
        "  /// rewrites the copy from the record, writes nothing forward, and the replay at P applies the raise.",
        MARK + END + ['ownerSuspend("S")', 'fanMark', 'fanCopy', 'fanStops', 'fanStarts', 'lose("S")'] + SETTLE
        + ['fanDecide("S")'] + WRITE + ['fanMark', 'hear("S")'],
        'rec("S").n == 2 and not(rec("S").ended) and believed("S")', None),
    "endRefusedRetriedTest": (
        "Check case: an end that the full bucket refuses is retried in the background; its mark stands meanwhile, and\n"
        "  /// the end lands once room frees.",
        MARK + ['fills', 'ownerEnd("S")', 'fanEnd("S", "own")', 'fanCopy', 'fanRecord', 'roomFrees', 'fanEndRetry("S")',
                'hear("S")'],
        'rec("S").ended and rec("S").kind == "a" and endRetryLanded', None),
    "endThenRaiseRefusedRestartTest": (
        "Check case: an end that the full bucket refuses, then the owner's next mark, also refused, then a restart\n"
        "  /// before the end lands: the raise's write-back keeps the end, and the end lands after the restart.",
        MARK + ['fills', 'ownerEnd("S")', 'fanEnd("S", "own")', 'fanCopy', 'fanRecord', 'ownerSuspend("S")', 'fanMark',
                'fanCopy', 'fanRecord', 'fanWriteBack', 'hear("S")', 'fanStops', 'fanStarts', 'reconLists',
                'reconSettle("S")', 'roomFrees', 'reconSettle("S")', 'reconSettle("T")', 'plainFinishes'],
        'rec("S").ended and rec("S").kind == "a" and rec("S").n == 1', None),
    "marksRepairRestoresRecordTest": (
        "Check case (M1): a repair of envoy_session_marks from a backup before the mark; the reconcile under its new\n"
        "  /// identity writes the record forward from its copy, partition 0 stores the restore wake, and the owner's\n"
        "  /// republished mark is answered applied.",
        ['takeBackup'] + MARK + ['repairMarks'] + GATED + ['ownerRepublish("S", true)', 'fanMark', 'hear("S")'],
        'rec("S").has and not(rec("S").ended) and agree(rec("S"), cpy("S")) and believed("S") and forwardUnderGate', None),
    "marksRepairDeletesRestoredTest": (
        "Check case (M5): a repair brings back a record deleted after the backup; the reconcile deletes it by its\n"
        "  /// tombstone, and a returned session's first mark under a new binding creates its record.",
        MARK + END + ['tick', 'takeBackup', 'tick', 'tick', 'tick', 'fanEndKeyGoes("S", "own")',
                      'fanDelete("S")', 'fanCopy', 'fanRecord', 'repairMarks'] + GATED
        + ['headRetires("S")', 'sessionReturns("S")'] + MARK,
        'rec("S").g == 2 and rec("S").n == 1 and not(rec("S").ended) and reconDeletedRecord', None),
    "fanoutRepairAfterMarksRepairTest": (
        "Q2 as decided: after M5's case (a marks repair brings back a record deleted after the backup, and the reconcile\n"
        "  /// deletes it by its tombstone), envoy_fanout is repaired from the same backup. fanout-identity was written\n"
        "  /// under the current marks identity, so the repair counts as envoy_fanout alone: the record stays deleted, its\n"
        "  /// tombstone is written again, and that reconcile stores no restore wake.",
        MARK + END + ['tick', 'takeBackup', 'tick', 'tick', 'tick', 'fanEndKeyGoes("S", "own")',
                      'fanDelete("S")', 'fanCopy', 'fanRecord', 'repairMarks'] + GATED
        + ['ownerRepublish("S", true)', 'ownerRepublish("T", true)', 'repairFanout'] + GATED,
        'not(rec("S").has) and cpy("S").key == "tomb" and not(own("S").wake) and not(own("T").wake) and reconDeletedRecord',
        "tombstoneHolds"),
    "lateMarkAtTombstoneTest": (
        "Check case: a mark that retire's end (m) ended and that fan-out deleted; the owner's restart republishes its\n"
        "  /// mark, which meets the tombstone and is answered ended.",
        MARK + ['headRetires("S")', 'fanRetire("S")'] + WRITE + ['tick', 'tick', 'tick',
                                                                 'fanDelete("S")', 'fanCopy', 'fanRecord',
                                                                 'ownerRepublish("S", false)', 'fanMark'],
        'not(rec("S").has) and cpy("S").key == "tomb" and w.lane.exists(a => a.what == "mark" and a.res == "ended")', None),
    "activationTermCopyTest": (
        "Spec v19 line 135 and copy rules v7 lines 75-80: after a plain start the replay at P does not wait for the\n"
        "  /// reconcile; the new process creates the copy, and the reconcile leaves a copy of this activation's term as\n"
        "  /// written; the record lands and the mark is answered applied.",
        ['ownerSuspend("S")', 'fanStops', 'fanStarts', 'fanMark', 'fanCopy'] + SETTLE + ['fanRecord', 'fanAnswer', 'hear("S")'],
        'rec("S").has and agree(rec("S"), cpy("S")) and believed("S")', None),
    "notOwnerTest": (
        "Spec v19 line 139: a first mark that meets no live head is answered not_owner, and the owner abandons it.",
        ['ownerSuspend("S")', 'headRetires("S")', 'fanMark', 'hear("S")'],
        'not(rec("S").has) and ownKey("S").n == 1 and notOwner', None),
    "mEndNoHeadTest": (
        "Spec v19 line 139, the second source of case m: the owner's restart republishes its mark, which meets its\n"
        "  /// standing record with no live head; fan-out writes the record ended with case m, then answers not_owner.",
        MARK + ['headRetires("S")', 'ownerRepublish("S", false)', 'fanMark'] + WRITE + ['hear("S")'],
        'rec("S").ended and rec("S").kind == "m" and mEndNoHead and notOwner', None),
    "moveBackCaseMTest": (
        "Spec v19 line 137, the first source of case m: a move back's retire ends the standing mark with case m.",
        MARK + ['moveBack("S")', 'fanRetire("S")'] + WRITE,
        'rec("S").ended and rec("S").kind == "m"', None),
    "sessionEndsCaseCTest": (
        "Spec v19 line 131: the session's own stored retirement of its contexts ends its mark with (c).",
        MARK + ['headRetires("S")', 'fanRetire("S")'] + WRITE,
        'rec("S").ended and rec("S").kind == "c"', None),
    "endBOverATest": (
        "Copy rules v7 lines 239-241: an end (b) of N on a record that (a) ended at N applies (b).",
        MARK + END + ['ownerDeletes("S")', 'fanEnd("S", "own")'] + WRITE + ['hear("S")'],
        'rec("S").ended and rec("S").kind == "b"', None),
    "endBOverARefusedFullTest": (
        "Copy rules v7 lines 239-241 with spec v19's background retry: the full bucket refuses the record write of an end\n"
        "  /// (b) over (a) at one N; its copy holds (b), the record (a), and the retry from the copy lands once room frees.",
        MARK + END + ['ownerDeletes("S")', 'fanEnd("S", "own")', 'fanCopy', 'fills', 'fanRecord', 'roomFrees',
                      'fanEndRetry("S")', 'hear("S")'],
        'rec("S").ended and rec("S").kind == "b" and agree(rec("S"), cpy("S"))', None),
    "refusedFullUnderGateTest": (
        "Spec v19 line 135: under the gate a mark is answered refused: full where the bucket is full.",
        ['takeBackup', 'repairMarks', 'fanStarts', 'fills', 'ownerSuspend("S")', 'fanMarkGated', 'hear("S")'],
        'not(rec("S").has) and ownKey("S").n == 1 and refusedFullUnderGate', None),
    "restoreEndsRepublishTest": (
        "Check case: a restore of envoy_session_ends loses the owner's end key before fan-out applied it; partition 0\n"
        "  /// stores the restore wake, the owner puts its end again, and the mark ends.",
        MARK + ['takeBackup', 'ownerEnd("S")', 'restoreEnds', 'fanSeesNewEnds', 'ownerRepublish("S", true)',
                'fanEnd("S", "own")'] + WRITE + ['hear("S")'],
        'rec("S").ended and rec("S").kind == "a" and restoreWakeRepublished', None),
    "forcedBothKeepsEndTest": (
        "Check case: a forced recovery of both buckets keeps M5's record delete and loses its tombstone; the record comes\n"
        "  /// back, ended, and the owner's republished end is answered.",
        MARK + END + ['quorumPoint(false)', 'tick', 'tick', 'tick', 'tick', 'fanEndKeyGoes("S", "own")',
                      'fanDelete("S")', 'fanCopy', 'fanRecord', 'quorumPoint(true)', 'forcedRecovery(true, true)'] + GATED
        + ['ownerRepublish("S", true)', 'fanEnd("S", "own")', 'hear("S")'],
        'rec("S").has and rec("S").ended and gh.copyLost.contains("S")', None),
    "fanoutRepairRewritesCopiesTest": (
        "Check case: a repair of envoy_fanout alone: the copies are written again from the records.",
        ['takeBackup'] + MARK + ['repairFanout'] + GATED,
        'agree(rec("S"), cpy("S")) and rec("S").has and not(own("S").wake)', "settledAgree"),
    "fanoutRepairInsideMarksReconcileTest": (
        "Finding A (accepted, INFRA-9512's case CR76): a repair of envoy_session_marks brings back S's deleted, ended\n"
        "  /// record; its reconcile deletes it again by its tombstone; envoy_fanout is repaired from the same backup before\n"
        "  /// that reconcile writes marks-reconciled, so the change is of both stores and the restored copy is written\n"
        "  /// forward: the record comes back, ended, and the copy-loss exemption covers it.",
        MARK + END + ['tick', 'takeBackup', 'tick', 'tick', 'tick', 'fanEndKeyGoes("S", "own")', 'fanDelete("S")',
                      'fanCopy', 'fanRecord', 'repairMarks', 'fanStarts', 'reconSettle("S")', 'reconSettle("T")',
                      'repairFanout'] + GATED,
        'rec("S").has and rec("S").ended and gh.copyLost.contains("S") and reconDeletedRecord', "tombstoneHolds"),
    "tombstoneFanoutAloneTest": (
        "Copy rules v7 line 55: a repair of envoy_fanout alone brings back a tombstone newer than its session's later\n"
        "  /// record (created after the tombstone's purge, so at version 1); the reconcile rewrites the copy from the\n"
        "  /// record and deletes no record. Target of fault fanout-alone-tombstone-deletes.",
        MARK + END + DELETE + ['takeBackup', 'tick', 'tick', 'tick', 'tick', 'fanTombGoes("S")'] + MARK
        + ['repairFanout'] + GATED,
        'rec("S").has and rec("S").n == 2 and agree(rec("S"), cpy("S")) and believed("S")', "believedMarkStands"),
    # Fault runs: each passes here and fails its target on the fault's patch.
    "deposedCopyRefusedTest": (
        "Fault copy-batch-without-owner-key: the deposed owner's decided copy batch is refused after the takeover.",
        ['ownerSuspend("S")', 'fanMark', 'takeover', 'resolve("S")'],
        'w.flights == Set() and cpy("S").key == "none"', "noDeposedCopy"),
    "deposedRecordRefusedTest": (
        "Fault record-put-without-cas: the deposed owner's late create is refused after the new owner's fenced write.",
        ['ownerSuspend("S")', 'fanMark', 'fanCopy', 'takeover'] + SETTLE + ['fanDecide("S")'] + WRITE + ['resolve("S")'],
        'rec("S").has and not(rec("S").ended) and w.flights == Set()', "versionRises"),
    "fencedApplyWithHeadTest": (
        "Faults fence-ends-with-live-head and fence-applies-without-head: the fenced decision of a written-back create\n"
        "  /// applies it where a live head names the owner and binding.",
        ['ownerSuspend("S")', 'fanMark', 'fanCopy', 'takeover'] + SETTLE + ['fanDecide("S")'] + WRITE,
        'rec("S").has and not(rec("S").ended) and fencedApplyLanded', "caseMOnlyWithoutHead"),
    "fencedCaseMWithoutHeadTest": (
        "Fault fence-applies-without-head: with no live head the fenced decision writes case m.",
        ['ownerSuspend("S")', 'fanMark', 'fanCopy', 'headRetires("S")', 'takeover'] + SETTLE + ['fanDecide("S")'] + WRITE,
        'rec("S").ended and rec("S").kind == "m"', "appliedOnlyLive"),
    "fanoutRepairRaiseBackTest": (
        "Fault fanout-alone-writes-raise-forward (check case: a restore of envoy_fanout alone from a backup taken between\n"
        "  /// a refused raise's copy and its write-back): the reconcile writes the copy back from the record, nothing forward.",
        MARK + END + ['ownerSuspend("S")', 'fills', 'fanMark', 'fanCopy', 'takeBackup', 'fanRecord', 'fanWriteBack',
                      'roomFrees', 'repairFanout'] + GATED,
        'rec("S").n == 1 and rec("S").ended and agree(rec("S"), cpy("S"))', "refusedNotForward"),
    "fanoutRepairKeepsDeletedTest": (
        "Fault missing-record-forward-whatever-changed (check case: a repair of envoy_fanout alone from a backup taken\n"
        "  /// before M5's deletion): fan-out writes M5's tombstone, and the record does not come back.",
        MARK + END + ['takeBackup', 'tick', 'tick', 'tick', 'tick', 'fanEndKeyGoes("S", "own")',
                      'fanDelete("S")', 'fanCopy', 'fanRecord', 'repairFanout'] + GATED,
        'not(rec("S").has) and cpy("S").key == "tomb"', "tombstoneHolds"),
    "refusedRetryAnsweredRefusedTest": (
        "Fault writeback-tombstone-of-refused-create: a create refused at the full bucket writes its copy back to no\n"
        "  /// copy, so the owner's retry of that N is decided again, never answered ended.",
        ['ownerSuspend("S")', 'fills', 'fanMark', 'fanCopy', 'fanRecord', 'fanWriteBack', 'ownerRetry("S")', 'fanMark'],
        'cpy("S").key == "none" and w.fo.work.op == "create"', "endedIsTrue"),
    # Contract v3's case for finding F2's history (dispatch://INFRA-8633/comment/37cda35b-3fff-439a-9c36-fa2762203b71).
    "otherBindingReturnTest": (
        "Contract v3 case: S holds claims under binding 1, its mark N=1 ends and its claims are released; the session\n"
        "  /// returns under binding 2, whose suspend numbers start again at 1; its first mark takes the kept record again;\n"
        "  /// while that mark stands the role service keeps binding 2's claims, never taking binding 1's ended state as\n"
        "  /// its end; then that mark ends, the claims are released, and the record is deleted. Target of control\n"
        "  /// claims-end-by-n-alone.",
        ['rsClaims("S")'] + MARK + END + ['rsDecides("S")', 'headRetires("S")', 'sessionReturns("S")', 'rsClaims("S")']
        + MARK + ['rsDecides("S")'] + END + ['rsDecides("S")', 'tick', 'tick', 'tick', 'tick', 'fanEndKeyGoes("S", "own")',
                                         'fanDelete("S")', 'fanCopy', 'fanRecord'],
        'not(w.rs.claims.get("S").has) and not(rec("S").has) and cpy("S").g == 2 and gh.paths.contains("otherBindingReleased")',
        "claimsKeptWhileStanding"),
    # Question Q1, as INFRA-9512's architect decided it: a create over the previous process's live create copy.
    "replayOverLiveCopyTest": (
        "Q1 as decided: binding 1's record is deleted, leaving its tombstone; the session returns under binding 2, whose\n"
        "  /// first mark creates over the tombstone (prior: the tombstone); a takeover follows with that create's record put\n"
        "  /// in flight; the replay at P creates again over the old process's live copy, whose own prior it takes; the\n"
        "  /// full bucket refuses it, and the write-back puts binding 1's tombstone back on the key.",
        MARK + END + DELETE + ['headRetires("S")', 'sessionReturns("S")', 'ownerSuspend("S")', 'fanMark', 'fanCopy',
                               'takeover', 'fanMark', 'fills', 'fanCopy', 'fanRecord', 'fanWriteBack'],
        'cpy("S").key == "tomb" and cpy("S").g == 1 and cpy("S").n == 1 and not(rec("S").has) and w.flights != Set()',
        "priorKeepsTombstone"),
    "replayOverLiveCopyTwinTest": (
        "Question Q1, continued: the owner hears refused and puts end (a) of that N; room frees and the deposed create\n"
        "  /// lands, so binding 2's mark stands until that end applies (copy rules v7 CR43's cover); the end then ends it.",
        MARK + END + DELETE + ['headRetires("S")', 'sessionReturns("S")', 'ownerSuspend("S")', 'fanMark', 'fanCopy',
                               'takeover', 'fanMark', 'fills', 'fanCopy', 'fanRecord', 'fanWriteBack', 'hear("S")',
                               'roomFrees', 'land("S")'] + SETTLE + ['fanEnd("S", "own")', 'fanCopy', 'fanRecord',
                                                                     'fanAnswer'],
        'rec("S").has and rec("S").g == 2 and rec("S").ended and rec("S").kind == "a"', None),
    "forwardEndClockTest": (
        "Spec v19 line 122: a repair of envoy_session_marks loses the write that ended S's record; the reconcile writes\n"
        "  /// the end forward from the copy a tick later, and the record's end clock is the forward write's time.",
        MARK + ['tick', 'takeBackup'] + END + ['tick', 'repairMarks'] + GATED,
        'rec("S").ended and rec("S").kind == "a" and rec("S").endAt == 2 and cpy("S").endAt == 1', None),
    "fanoutRepairTombDeletesLaterTest": (
        "Q2's inferred case of CR11, under the decision: T's record is deleted and a backup holds its tombstone; a repair\n"
        "  /// of envoy_session_marks follows; the tombstone goes at its keep, and T returns and is marked again (a create\n"
        "  /// with no copy key, version 1); envoy_fanout is then repaired from the backup, which counts as envoy_fanout\n"
        "  /// alone, so the restored tombstone, of a higher version, is rewritten from T's later record, which stands.",
        MARK_T + END_T + DELETE_T + ['tick', 'takeBackup', 'repairMarks'] + GATED
        + ['tick', 'tick', 'tick', 'fanTombGoes("T")', 'headRetires("T")', 'sessionReturns("T")'] + MARK_T
        + ['repairFanout'] + GATED,
        'rec("T").has and rec("T").g == 2 and not(rec("T").ended) and agree(rec("T"), cpy("T")) and believed("T")', None),
    "fanoutRepairRefusedRaiseForwardTest": (
        "Q2's inferred case of CR12, under the decision: a backup taken between a refused raise's copy and its\n"
        "  /// write-back; a repair of envoy_session_marks follows; envoy_fanout is then repaired from the backup, which\n"
        "  /// counts as envoy_fanout alone, so the raise's copy, newer than its record, is written back from the record.",
        MARK + END + ['ownerSuspend("S")', 'fills', 'fanMark', 'fanCopy', 'takeBackup', 'fanRecord', 'fanWriteBack',
                      'roomFrees', 'repairMarks'] + GATED + ['repairFanout'] + GATED,
        'rec("S").n == 1 and rec("S").ended and agree(rec("S"), cpy("S"))', None),
    "reverseOrderRepairsTest": (
        "INFRA-9512's reverse order: S's ended record is deleted after a backup and T is marked after it; envoy_fanout\n"
        "  /// is repaired from the backup and its reconcile (envoy_fanout alone) ends; envoy_session_marks is then repaired\n"
        "  /// from the same backup, which today's rules read as a change of both stores: S's restored record is deleted\n"
        "  /// by its tombstone, and T's lost record is written forward from its copy.",
        MARK + END + ['tick', 'takeBackup', 'tick', 'tick', 'tick', 'fanEndKeyGoes("S", "own")', 'fanDelete("S")',
                      'fanCopy', 'fanRecord'] + MARK_T + ['repairFanout'] + GATED + ['repairMarks'] + GATED,
        'not(rec("S").has) and cpy("S").key == "tomb" and rec("T").has and not(rec("T").ended)'
        ' and agree(rec("T"), cpy("T"))', None),
    "deposedCopyAcrossRestoreTest": (
        "Copy rules v7 CR3 (line 310) and line 151: after a takeover, T's create sends its copy batch; a whole-store\n"
        "  /// restore from a backup taken before the takeover replaces envoy_fanout, whose sequences start again from the\n"
        "  /// backup's; the restart's owner-key write takes the batch's revision again, and the batch lands.\n"
        "  /// noDeposedCopy does not count it (focused failure initDeposedCreateInFlight, seed 61).",
        ['takeBackup', 'takeover', 'ownerSuspend("T")', 'fanMark', 'wholeRestore', 'fanStarts', 'land("T")'],
        'gh.paths.contains("deposedCopyLanded") and gh.acrossRestore == Set() and not(gh.deposedCopy)', None),
    "deposedCopyAcrossRepairTest": (
        "The same across a repair of envoy_fanout alone (focused failure initEndAndRaiseRefused, seed 68).",
        ['takeBackup', 'takeover', 'ownerSuspend("T")', 'fanMark', 'repairFanout', 'fanStarts', 'land("T")'],
        'gh.paths.contains("deposedCopyLanded") and gh.acrossRestore == Set() and not(gh.deposedCopy)', None),
    "deposedCopyAfterRestoreTakeoverTest": (
        "Copy rules v7 line 16 after CR3: T's copy batch is in flight across a repair of envoy_fanout and is lost, which\n"
        "  /// ends its exemption; the reconcile settles; T's mark is created again, and an ordinary takeover deposes that\n"
        "  /// create's copy batch, which the owner key's revision then refuses. With a copy put outside the owner-key batch\n"
        "  /// it would land and count against noDeposedCopy, which an exemption keyed by session would have hidden.",
        ['takeBackup', 'takeover', 'ownerSuspend("T")', 'fanMark', 'repairFanout', 'fanStarts', 'lose("T")',
         'reconSettle("S")', 'reconSettle("T")', 'reconNextPass', 'reconSettle("S")', 'reconSettle("T")', 'reconFinishes',
         'fanMark', 'takeover', 'resolve("T")'],
        'w.flights == Set() and gh.acrossRestore == Set() and not(gh.deposedCopy)', "noDeposedCopy"),
}

HEADER = '''// -*- mode: Bluespec; -*-
/// Round 5b's scripted runs of mark_copy: the check cases that still apply under contract v3, spec v19 and copy rules
/// v7, rewritten where those change them; one run for each planted fault (it passes here and fails its target on the
/// fault's patch); and contract v3's case for F2's history. Every run checks every hold invariant after every step.
/// Generated by tools/mkcopyruns.py.
module mark_copy_test {
  import mark_copy.* from "./mark_copy"

  /// The owner hears the one answer on its lane.
  action hear(s: str): bool = all {
    w.lane.exists(a => a.s == s),
    nondet a = w.lane.filter(a => a.s == s).oneOf()
    ownerHears(a),
  }
  /// The old or deposed process's write for s lands.
  action land(s: str): bool = all {
    w.flights.exists(f => f.s == s),
    nondet f = w.flights.filter(f => f.s == s).oneOf()
    flightLands(f),
  }
  /// It lands where its compare-and-set holds, and is refused otherwise.
  action resolve(s: str): bool = all {
    w.flights.exists(f => f.s == s),
    nondet f = w.flights.filter(f => f.s == s).oneOf()
    any { flightLands(f), flightRefused(f) },
  }
  /// It never reaches the server.
  action lose(s: str): bool = all {
    w.flights.exists(f => f.s == s),
    nondet f = w.flights.filter(f => f.s == s).oneOf()
    flightLost(f),
  }
  /// A state check that changes nothing.
  action check(p: bool): bool = all {
    p,
    w' = w, gh' = gh, act' = act, bk' = bk, qp' = qp, now' = now, budget' = budget,
  }
'''


def run_text(name, doc, steps, final, target):
    cx = target == "CX"
    chk = ".expect(allInvariants)" if cx or not target else ".expect(%s)\n    .expect(allInvariants)" % target
    lines = ["  /// %s" % doc]
    body_steps = steps[:-1] if cx else steps
    chunks = [body_steps[i:i + CHUNK] for i in range(0, len(body_steps), CHUNK)] or [[]]
    prev = "init\n    %s" % chk
    for k, chunk in enumerate(chunks[:-1]):
        body = "".join("\n    .then(%s)%s" % (s, chk) for s in chunk)
        lines.append("  action %s_%d = %s%s" % (name, k + 1, prev, body))
        prev = "%s_%d" % (name, k + 1)
    body = "".join("\n    .then(%s)%s" % (s, chk) for s in chunks[-1])
    if cx:
        body += "\n    .then(%s)" % steps[-1]
    lines.append("  run %s = %s%s\n    .expect(%s)" % (name, prev, body, final))
    return "\n".join(lines)


def main():
    out = [HEADER]
    for name, (doc, steps, final, target) in RUNS.items():
        out.append(run_text(name, doc, steps, final, target))
        out.append("")
    out.append("}")
    open(os.path.join(DIR, "mark_copy_test.qnt"), "w").write("\n".join(out) + "\n")
    print(len(RUNS), "runs")


if __name__ == "__main__":
    main()
