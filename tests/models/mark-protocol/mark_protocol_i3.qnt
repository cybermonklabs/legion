module mark_starts_i3 {
  import mark_copy.* from "./mark_copy"
  pure val v0: Context = { g: 1, s: "S", seq: 1 }
  pure val v1: Context = { g: 1, s: "T", seq: 1 }
  pure val v2: EndKey = { ans: -1, at: 0, g: 0, has: false, kind: "", n: 0 }
  pure val v3: Ends = { id: 1, op: Map("S" -> v2, "T" -> v2), own: Map("S" -> v2, "T" -> v2) }
  pure val v4: Flow = { checkpoint: 1, copy: 0, elapsed: 0, outcome: "stored", source: 1, takeover: 0 }
  pure val v5: Held = { endAt: 0, g: 0, has: false, kind: "", n: 0, snapshot: Set(), ver: 0 }
  pure val v6: Pend = { g: 0, has: false, n: 0, op: "" }
  pure val v7: Prior = { delAt: 0, g: 0, n: 0, term: 0, tomb: false, ver: 0 }
  pure val v8: Copy = { delAt: 0, endAt: 0, ended: true, g: 1, hasPrior: false, heldEnd: v5, key: "live", kind: "a", n: 1, pend: v6, prior: v7, priorEnds: Set(), rev: 3, snapshot: Set(v0), term: 100, ver: 2 }
  pure val v9: Copy = { delAt: 0, endAt: 0, ended: false, g: 0, hasPrior: false, heldEnd: v5, key: "none", kind: "", n: 0, pend: v6, prior: v7, priorEnds: Set(), rev: 0, snapshot: Set(), term: 0, ver: 0 }
  pure val v10: Copy = { delAt: 0, endAt: 0, ended: false, g: 1, hasPrior: true, heldEnd: v5, key: "live", kind: "", n: 1, pend: v6, prior: v7, priorEnds: Set(), rev: 1, snapshot: Set(), term: 100, ver: 1 }
  pure val v11: Fan = { copies: Map("S" -> v8, "T" -> v9), cp: 1, ctr: 1, endsSeen: 1, id: 2, midSeen: 1, okRev: 5, prev: Map("S" -> v10, "T" -> v9), recFid: 1, recMid: 1, seq: 5 }
  pure val v12: MarkRec = { endAt: 0, ended: false, g: 0, has: false, kind: "", n: 0, priorEnds: Set(), rev: 0, snapshot: Set(), term: 0, ver: 0, writeId: 0 }
  pure val v13: Work = { copy: v9, copyRev: 0, has: false, key: "", mg: 0, mn: 0, msg: false, op: "", rec: v12, recRev: 0, s: "", step: "", wb: v9 }
  pure val v14: FanOut = { listed: true, okRev: 5, pendv: Map("S" -> v6, "T" -> v6), recon: "fwd", settled: Set(), term: 201, up: true, work: v13 }
  pure val v15: Head = { g: 1, live: true }
  pure val v16: MarkRec = { endAt: 0, ended: true, g: 1, has: true, kind: "a", n: 1, priorEnds: Set(), rev: 2, snapshot: Set(v0), term: 100, ver: 2, writeId: 20 }
  pure val v17: Marks = { fidMid: 1, fidSeen: 1, id: 1, prev: Map("S" -> v16, "T" -> v12), recs: Map("S" -> v12, "T" -> v12), seq: 2 }
  pure val v18: Own = { endKind: "a", g: 1, held: false, intent: "end", n: 1, phase: "run", wake: false }
  pure val v19: Own = { endKind: "", g: 1, held: false, intent: "", n: 0, phase: "run", wake: false }
  pure val v20: Claim = { g: 0, has: false, n: 0 }
  pure val v21: RS = { claims: Map("S" -> v20, "T" -> v20), seenEnd: Map("S" -> v20, "T" -> v20) }
  pure val v22: Msg = { at: 0, g: 1, n: 1, s: "S" }
  pure val v23: World = { contexts: Set(v0, v1), en: v3, endWrites: Set(), flights: Set(), flow: v4, fn: v11, fo: v14, heads: Map("S" -> v15, "T" -> v15), ids: 2, lane: Set(), mk: v17, mkFull: false, moved: Set(), nextAns: 3, ow: Map("S" -> v18, "T" -> v19), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v21, stream: List(v22) }
  pure val v24: EndKey = { ans: 0, at: 0, g: 1, has: true, kind: "a", n: 1 }
  pure val v25: Ends = { id: 1, op: Map("S" -> v2, "T" -> v2), own: Map("S" -> v24, "T" -> v2) }
  pure val v26: Fan = { copies: Map("S" -> v8, "T" -> v9), cp: 1, ctr: 0, endsSeen: 1, id: 1, midSeen: 1, okRev: 4, prev: Map("S" -> v10, "T" -> v9), recFid: 1, recMid: 1, seq: 4 }
  pure val v27: MarkRec = { endAt: 0, ended: false, g: 1, has: true, kind: "", n: 1, priorEnds: Set(), rev: 1, snapshot: Set(), term: 100, ver: 1, writeId: 8 }
  pure val v28: Marks = { fidMid: 1, fidSeen: 1, id: 1, prev: Map("S" -> v27, "T" -> v12), recs: Map("S" -> v16, "T" -> v12), seq: 2 }
  pure val v29: Backup = { at: 0, en: v25, fn: v26, has: true, mk: v28, order: 13 }
  pure val v30: Fan = { copies: Map("S" -> v9, "T" -> v9), cp: 0, ctr: 0, endsSeen: 1, id: 1, midSeen: 1, okRev: 0, prev: Map("S" -> v9, "T" -> v9), recFid: 1, recMid: 1, seq: 0 }
  pure val v31: Marks = { fidMid: 1, fidSeen: 1, id: 1, prev: Map("S" -> v12, "T" -> v12), recs: Map("S" -> v12, "T" -> v12), seq: 0 }
  pure val v32: QP = { fn: v30, hasFn: false, hasMk: false, mk: v31 }
  pure val v33: Act = { n: 0, name: "reconForwardPass", s: "", why: "" }
  pure val v34: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v9, "T" -> v9), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set((1, 1)), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 26, paths: Set("endApplied", "fanoutRepaired", "recordDeleted"), priorDropped: false, realEnded: Map("S" -> Set((1, 1)), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val v35: Flow = { checkpoint: 2, copy: 0, elapsed: 0, outcome: "stored", source: 2, takeover: 0 }
  pure val v36: Copy = { delAt: 4, endAt: 0, ended: true, g: 1, hasPrior: false, heldEnd: v5, key: "tomb", kind: "a", n: 1, pend: v6, prior: v7, priorEnds: Set(), rev: 5, snapshot: Set(), term: 100, ver: 3 }
  pure val v37: Fan = { copies: Map("S" -> v36, "T" -> v9), cp: 1, ctr: 1, endsSeen: 1, id: 2, midSeen: 1, okRev: 7, prev: Map("S" -> v8, "T" -> v9), recFid: 1, recMid: 1, seq: 7 }
  pure val v38: FanOut = { listed: true, okRev: 7, pendv: Map("S" -> v6, "T" -> v6), recon: "del", settled: Set(), term: 201, up: true, work: v13 }
  pure val v39: MarkRec = { endAt: 0, ended: false, g: 1, has: true, kind: "", n: 2, priorEnds: Set(), rev: 3, snapshot: Set(), term: 100, ver: 1, writeId: 60 }
  pure val v40: Marks = { fidMid: 1, fidSeen: 1, id: 1, prev: Map("S" -> v12, "T" -> v12), recs: Map("S" -> v39, "T" -> v12), seq: 3 }
  pure val v41: Own = { endKind: "a", g: 1, held: false, intent: "mark", n: 2, phase: "suspended", wake: false }
  pure val v42: Msg = { at: 8, g: 1, n: 2, s: "S" }
  pure val v43: World = { contexts: Set(v0, v1), en: v3, endWrites: Set(), flights: Set(), flow: v35, fn: v37, fo: v38, heads: Map("S" -> v15, "T" -> v15), ids: 2, lane: Set(), mk: v40, mkFull: false, moved: Set(), nextAns: 4, ow: Map("S" -> v41, "T" -> v19), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v21, stream: List(v22, v42) }
  pure val v44: Fan = { copies: Map("S" -> v36, "T" -> v9), cp: 1, ctr: 0, endsSeen: 1, id: 1, midSeen: 1, okRev: 6, prev: Map("S" -> v8, "T" -> v9), recFid: 1, recMid: 1, seq: 6 }
  pure val v45: Backup = { at: 4, en: v3, fn: v44, has: true, mk: v17, order: 21 }
  pure val v46: Act = { n: 0, name: "fanoutStarts", s: "", why: "" }
  pure val v47: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v9, "T" -> v9), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set((1, 1)), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 34, paths: Set("endApplied", "fanoutRepaired", "recordDeleted", "tombstoneGone"), priorDropped: false, realEnded: Map("S" -> Set((1, 1)), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val v48: Fan = { copies: Map("S" -> v36, "T" -> v9), cp: 1, ctr: 1, endsSeen: 1, id: 1, midSeen: 1, okRev: 7, prev: Map("S" -> v8, "T" -> v9), recFid: 1, recMid: 1, seq: 7 }
  pure val v49: FanOut = { listed: true, okRev: 7, pendv: Map("S" -> v6, "T" -> v6), recon: "del", settled: Set("S", "T"), term: 101, up: true, work: v13 }
  pure val v50: MarkRec = { endAt: 0, ended: true, g: 1, has: true, kind: "a", n: 1, priorEnds: Set(), rev: 2, snapshot: Set(v0), term: 100, ver: 2, writeId: 44 }
  pure val v51: Marks = { fidMid: 1, fidSeen: 1, id: 2, prev: Map("S" -> v50, "T" -> v12), recs: Map("S" -> v12, "T" -> v12), seq: 2 }
  pure val v52: World = { contexts: Set(v0, v1), en: v3, endWrites: Set(), flights: Set(), flow: v4, fn: v48, fo: v49, heads: Map("S" -> v15, "T" -> v15), ids: 2, lane: Set(), mk: v51, mkFull: false, moved: Set(), nextAns: 3, ow: Map("S" -> v18, "T" -> v19), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v21, stream: List(v22) }
  pure val v53: Backup = { at: 1, en: v25, fn: v26, has: true, mk: v28, order: 14 }
  pure val v54: Act = { n: 0, name: "reconFindsSettled", s: "T", why: "" }
  pure val v55: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v9, "T" -> v9), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set((1, 1)), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 25, paths: Set("endApplied", "marksRepaired", "reconDeletedRecord", "recordDeleted"), priorDropped: false, realEnded: Map("S" -> Set((1, 1)), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val v56: Context = { g: 2, s: "S", seq: 2 }
  pure val v57: FanOut = { listed: true, okRev: 6, pendv: Map("S" -> v6, "T" -> v6), recon: "", settled: Set(), term: 100, up: true, work: v13 }
  pure val v58: Head = { g: 2, live: true }
  pure val v59: Own = { endKind: "", g: 2, held: true, intent: "mark", n: 1, phase: "suspending", wake: false }
  pure val v60: Msg = { at: 4, g: 2, n: 1, s: "S" }
  pure val v61: World = { contexts: Set(v0, v1, v56), en: v3, endWrites: Set(), flights: Set(), flow: v4, fn: v44, fo: v57, heads: Map("S" -> v58, "T" -> v15), ids: 1, lane: Set(), mk: v17, mkFull: false, moved: Set(), nextAns: 3, ow: Map("S" -> v59, "T" -> v19), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v21, stream: List(v22, v60) }
  pure val v62: Backup = { at: 0, en: v3, fn: v30, has: false, mk: v31, order: 0 }
  pure val v63: Act = { n: 1, name: "ownerSuspend", s: "S", why: "" }
  pure val v64: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v9, "T" -> v9), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set((1, 1)), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 23, paths: Set("endApplied", "recordDeleted"), priorDropped: false, realEnded: Map("S" -> Set((1, 1)), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val v65: EndKey = { ans: -1, at: 4, g: 1, has: true, kind: "a", n: 1 }
  pure val v66: Ends = { id: 1, op: Map("S" -> v2, "T" -> v2), own: Map("S" -> v65, "T" -> v2) }
  pure val v67: Fan = { copies: Map("S" -> v8, "T" -> v9), cp: 1, ctr: 1, endsSeen: 1, id: 3, midSeen: 1, okRev: 5, prev: Map("S" -> v10, "T" -> v9), recFid: 1, recMid: 1, seq: 5 }
  pure val v68: FanOut = { listed: true, okRev: 5, pendv: Map("S" -> v6, "T" -> v6), recon: "fwd", settled: Set(), term: 301, up: true, work: v13 }
  pure val v69: Marks = { fidMid: 2, fidSeen: 1, id: 2, prev: Map("S" -> v50, "T" -> v12), recs: Map("S" -> v12, "T" -> v12), seq: 2 }
  pure val v70: Own = { endKind: "a", g: 1, held: true, intent: "end", n: 1, phase: "run", wake: false }
  pure val v71: World = { contexts: Set(v0, v1), en: v66, endWrites: Set(), flights: Set(), flow: v4, fn: v67, fo: v68, heads: Map("S" -> v15, "T" -> v15), ids: 3, lane: Set(), mk: v69, mkFull: false, moved: Set(), nextAns: 3, ow: Map("S" -> v70, "T" -> v19), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v21, stream: List(v22) }
  pure val v72: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v9, "T" -> v9), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set((1, 1)), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 36, paths: Set("endApplied", "fanoutRepaired", "marksRepaired", "reconDeletedRecord", "recordDeleted", "restoreWakeRepublished", "restoreWakeStored"), priorDropped: false, realEnded: Map("S" -> Set((1, 1)), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val v73: FanOut = { listed: true, okRev: 7, pendv: Map("S" -> v6, "T" -> v6), recon: "del", settled: Set(), term: 101, up: true, work: v13 }
  pure val v74: Marks = { fidMid: 1, fidSeen: 1, id: 2, prev: Map("S" -> v27, "T" -> v12), recs: Map("S" -> v50, "T" -> v12), seq: 2 }
  pure val v75: World = { contexts: Set(v0, v1), en: v3, endWrites: Set(), flights: Set(), flow: v4, fn: v48, fo: v73, heads: Map("S" -> v15, "T" -> v15), ids: 2, lane: Set(), mk: v74, mkFull: false, moved: Set(), nextAns: 3, ow: Map("S" -> v18, "T" -> v19), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v21, stream: List(v22) }
  pure val v76: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v9, "T" -> v9), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set((1, 1)), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 23, paths: Set("endApplied", "marksRepaired", "recordDeleted"), priorDropped: false, realEnded: Map("S" -> Set((1, 1)), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val start_missing_record_forward_whatever_changed = { w: v23, bk: v29, qp: v32, now: 4, act: v33, gh: v34 }
  pure val start_fanout_alone_tombstone_deletes = { w: v43, bk: v45, qp: v32, now: 8, act: v46, gh: v47 }
  pure val start_repair_inside_reconcile_unexempt = { w: v52, bk: v53, qp: v32, now: 4, act: v54, gh: v55 }
  pure val start_prior_of_live_copy_absent = { w: v61, bk: v62, qp: v32, now: 4, act: v63, gh: v64 }
  pure val start_marks_change_by_marks_identity_alone = { w: v71, bk: v53, qp: v32, now: 4, act: v33, gh: v72 }
  pure val start_reconcile_without_tombstone = { w: v75, bk: v53, qp: v32, now: 4, act: v46, gh: v76 }
}

module mark_protocol_i3 {
  import mark_copy as M from "./mark_copy"
  import mark_starts_i3 as S
  action init = any {
    M::init,
    M::loadState(S::start_missing_record_forward_whatever_changed.w, S::start_missing_record_forward_whatever_changed.bk, S::start_missing_record_forward_whatever_changed.qp, S::start_missing_record_forward_whatever_changed.now, S::start_missing_record_forward_whatever_changed.act, S::start_missing_record_forward_whatever_changed.gh, M::PLANTED_FAULT),
    M::loadState(S::start_fanout_alone_tombstone_deletes.w, S::start_fanout_alone_tombstone_deletes.bk, S::start_fanout_alone_tombstone_deletes.qp, S::start_fanout_alone_tombstone_deletes.now, S::start_fanout_alone_tombstone_deletes.act, S::start_fanout_alone_tombstone_deletes.gh, M::PLANTED_FAULT),
    M::loadState(S::start_repair_inside_reconcile_unexempt.w, S::start_repair_inside_reconcile_unexempt.bk, S::start_repair_inside_reconcile_unexempt.qp, S::start_repair_inside_reconcile_unexempt.now, S::start_repair_inside_reconcile_unexempt.act, S::start_repair_inside_reconcile_unexempt.gh, M::PLANTED_FAULT),
    M::loadState(S::start_prior_of_live_copy_absent.w, S::start_prior_of_live_copy_absent.bk, S::start_prior_of_live_copy_absent.qp, S::start_prior_of_live_copy_absent.now, S::start_prior_of_live_copy_absent.act, S::start_prior_of_live_copy_absent.gh, M::PLANTED_FAULT),
    M::loadState(S::start_marks_change_by_marks_identity_alone.w, S::start_marks_change_by_marks_identity_alone.bk, S::start_marks_change_by_marks_identity_alone.qp, S::start_marks_change_by_marks_identity_alone.now, S::start_marks_change_by_marks_identity_alone.act, S::start_marks_change_by_marks_identity_alone.gh, M::PLANTED_FAULT),
    M::loadState(S::start_reconcile_without_tombstone.w, S::start_reconcile_without_tombstone.bk, S::start_reconcile_without_tombstone.qp, S::start_reconcile_without_tombstone.now, S::start_reconcile_without_tombstone.act, S::start_reconcile_without_tombstone.gh, M::PLANTED_FAULT)
  }
  action step = M::step
  val tombstoneHolds = M::tombstoneHolds
  val believedMarkStands = M::believedMarkStands
  val priorKeepsTombstone = M::priorKeepsTombstone
}

module mark_faults_i3 {
  import mark_copy as M from "./mark_copy"
  import mark_starts_i3 as S
  action init = any {
    M::loadState(S::start_missing_record_forward_whatever_changed.w, S::start_missing_record_forward_whatever_changed.bk, S::start_missing_record_forward_whatever_changed.qp, S::start_missing_record_forward_whatever_changed.now, S::start_missing_record_forward_whatever_changed.act, S::start_missing_record_forward_whatever_changed.gh, "missing-record-forward-whatever-changed"),
    M::loadState(S::start_fanout_alone_tombstone_deletes.w, S::start_fanout_alone_tombstone_deletes.bk, S::start_fanout_alone_tombstone_deletes.qp, S::start_fanout_alone_tombstone_deletes.now, S::start_fanout_alone_tombstone_deletes.act, S::start_fanout_alone_tombstone_deletes.gh, "fanout-alone-tombstone-deletes"),
    M::loadState(S::start_repair_inside_reconcile_unexempt.w, S::start_repair_inside_reconcile_unexempt.bk, S::start_repair_inside_reconcile_unexempt.qp, S::start_repair_inside_reconcile_unexempt.now, S::start_repair_inside_reconcile_unexempt.act, S::start_repair_inside_reconcile_unexempt.gh, "repair-inside-reconcile-unexempt"),
    M::loadState(S::start_prior_of_live_copy_absent.w, S::start_prior_of_live_copy_absent.bk, S::start_prior_of_live_copy_absent.qp, S::start_prior_of_live_copy_absent.now, S::start_prior_of_live_copy_absent.act, S::start_prior_of_live_copy_absent.gh, "prior-of-live-copy-absent"),
    M::loadState(S::start_marks_change_by_marks_identity_alone.w, S::start_marks_change_by_marks_identity_alone.bk, S::start_marks_change_by_marks_identity_alone.qp, S::start_marks_change_by_marks_identity_alone.now, S::start_marks_change_by_marks_identity_alone.act, S::start_marks_change_by_marks_identity_alone.gh, "marks-change-by-marks-identity-alone"),
    M::loadState(S::start_reconcile_without_tombstone.w, S::start_reconcile_without_tombstone.bk, S::start_reconcile_without_tombstone.qp, S::start_reconcile_without_tombstone.now, S::start_reconcile_without_tombstone.act, S::start_reconcile_without_tombstone.gh, "reconcile-without-tombstone")
  }
  action step = any { M::step, all { M::faultIs("fanout-alone-tombstone-deletes"), any { M::reconSettle("S"), M::reconSettle("T"), M::reconNextPass, M::reconFinishes } }, all { M::faultIs("repair-inside-reconcile-unexempt"), any { M::repairFanout, M::fanStarts, M::reconSettle("S"), M::reconSettle("T"), M::reconNextPass, M::reconFinishes } }, all { M::faultIs("prior-of-live-copy-absent"), any { M::fanMark, M::fanCopy } } }
  val caught_missing_record_forward_whatever_changed = M::faultIs("missing-record-forward-whatever-changed") and not(M::tombstoneHolds)
  val caught_fanout_alone_tombstone_deletes = M::faultIs("fanout-alone-tombstone-deletes") and not(M::believedMarkStands)
  val caught_repair_inside_reconcile_unexempt = M::faultIs("repair-inside-reconcile-unexempt") and not(M::tombstoneHolds)
  val caught_prior_of_live_copy_absent = M::faultIs("prior-of-live-copy-absent") and not(M::priorKeepsTombstone)
  val caught_marks_change_by_marks_identity_alone = M::faultIs("marks-change-by-marks-identity-alone") and not(M::tombstoneHolds)
  val caught_reconcile_without_tombstone = M::faultIs("reconcile-without-tombstone") and not(M::tombstoneHolds)
}

