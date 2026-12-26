module mark_starts_i5 {
  import mark_copy.* from "./mark_copy"
  pure val v0: Context = { g: 1, s: "S", seq: 1 }
  pure val v1: Context = { g: 1, s: "T", seq: 1 }
  pure val v2: EndKey = { ans: -1, at: 0, g: 0, has: false, kind: "", n: 0 }
  pure val v3: EndKey = { ans: 0, at: 0, g: 1, has: true, kind: "a", n: 1 }
  pure val v4: Ends = { id: 1, op: Map("S" -> v2, "T" -> v2), own: Map("S" -> v3, "T" -> v2) }
  pure val v5: Flow = { checkpoint: 2, copy: 0, elapsed: 0, outcome: "refused", source: 2, takeover: 0 }
  pure val v6: Held = { endAt: 0, g: 0, has: false, kind: "", n: 0, snapshot: Set(), ver: 0 }
  pure val v7: Pend = { g: 0, has: false, n: 0, op: "" }
  pure val v8: Prior = { delAt: 0, g: 0, n: 0, term: 0, tomb: false, ver: 0 }
  pure val v9: EndSnapshot = { g: 1, kind: "a", n: 1, s: "S", snapshot: Set(v0) }
  pure val v10: Copy = { delAt: 0, endAt: 0, ended: false, g: 1, hasPrior: false, heldEnd: v6, key: "live", kind: "", n: 2, pend: v7, prior: v8, priorEnds: Set(v9), rev: 5, snapshot: Set(), term: 100, ver: 3 }
  pure val v11: Copy = { delAt: 0, endAt: 0, ended: false, g: 0, hasPrior: false, heldEnd: v6, key: "none", kind: "", n: 0, pend: v7, prior: v8, priorEnds: Set(), rev: 0, snapshot: Set(), term: 0, ver: 0 }
  pure val v12: Copy = { delAt: 0, endAt: 0, ended: true, g: 1, hasPrior: false, heldEnd: v6, key: "live", kind: "a", n: 1, pend: v7, prior: v8, priorEnds: Set(), rev: 3, snapshot: Set(v0), term: 100, ver: 2 }
  pure val v13: Fan = { copies: Map("S" -> v10, "T" -> v11), cp: 1, ctr: 1, endsSeen: 1, id: 2, midSeen: 1, okRev: 7, prev: Map("S" -> v12, "T" -> v11), recFid: 1, recMid: 1, seq: 7 }
  pure val v14: MarkRec = { endAt: 0, ended: false, g: 0, has: false, kind: "", n: 0, priorEnds: Set(), rev: 0, snapshot: Set(), term: 0, ver: 0, writeId: 0 }
  pure val v15: Work = { copy: v11, copyRev: 0, has: false, key: "", mg: 0, mn: 0, msg: false, op: "", rec: v14, recRev: 0, s: "", step: "", wb: v11 }
  pure val v16: FanOut = { listed: true, okRev: 7, pendv: Map("S" -> v7, "T" -> v7), recon: "fwd", settled: Set(), term: 201, up: true, work: v15 }
  pure val v17: Head = { g: 1, live: true }
  pure val v18: Ans = { g: 1, id: 3, n: 2, res: "refused", s: "S", what: "mark" }
  pure val v19: MarkRec = { endAt: 0, ended: false, g: 1, has: true, kind: "", n: 1, priorEnds: Set(), rev: 1, snapshot: Set(), term: 100, ver: 1, writeId: 8 }
  pure val v20: MarkRec = { endAt: 0, ended: true, g: 1, has: true, kind: "a", n: 1, priorEnds: Set(), rev: 2, snapshot: Set(v0), term: 100, ver: 2, writeId: 20 }
  pure val v21: Marks = { fidMid: 1, fidSeen: 1, id: 1, prev: Map("S" -> v19, "T" -> v14), recs: Map("S" -> v20, "T" -> v14), seq: 2 }
  pure val v22: Own = { endKind: "a", g: 1, held: true, intent: "mark", n: 2, phase: "suspending", wake: false }
  pure val v23: Own = { endKind: "", g: 1, held: false, intent: "", n: 0, phase: "run", wake: false }
  pure val v24: Claim = { g: 0, has: false, n: 0 }
  pure val v25: RS = { claims: Map("S" -> v24, "T" -> v24), seenEnd: Map("S" -> v24, "T" -> v24) }
  pure val v26: Msg = { at: 0, g: 1, n: 1, s: "S" }
  pure val v27: Msg = { at: 0, g: 1, n: 2, s: "S" }
  pure val v28: World = { contexts: Set(v0, v1), en: v4, endWrites: Set(), flights: Set(), flow: v5, fn: v13, fo: v16, heads: Map("S" -> v17, "T" -> v17), ids: 2, lane: Set(v18), mk: v21, mkFull: false, moved: Set(), nextAns: 4, ow: Map("S" -> v22, "T" -> v23), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v25, stream: List(v26, v27) }
  pure val v29: Fan = { copies: Map("S" -> v10, "T" -> v11), cp: 1, ctr: 0, endsSeen: 1, id: 1, midSeen: 1, okRev: 6, prev: Map("S" -> v12, "T" -> v11), recFid: 1, recMid: 1, seq: 6 }
  pure val v30: Backup = { at: 0, en: v4, fn: v29, has: true, mk: v21, order: 17 }
  pure val v31: Fan = { copies: Map("S" -> v11, "T" -> v11), cp: 0, ctr: 0, endsSeen: 1, id: 1, midSeen: 1, okRev: 0, prev: Map("S" -> v11, "T" -> v11), recFid: 1, recMid: 1, seq: 0 }
  pure val v32: Marks = { fidMid: 1, fidSeen: 1, id: 1, prev: Map("S" -> v14, "T" -> v14), recs: Map("S" -> v14, "T" -> v14), seq: 0 }
  pure val v33: QP = { fn: v31, hasFn: false, hasMk: false, mk: v32 }
  pure val v34: Act = { n: 0, name: "reconForwardPass", s: "", why: "" }
  pure val v35: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v11, "T" -> v11), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set(), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 25, paths: Set("endApplied", "fanoutRepaired", "refusedWriteBack"), priorDropped: false, realEnded: Map("S" -> Set((1, 1)), "T" -> Set()), recordBeforeKey: false, refused: Set(("S", 1, 2)), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val v36: Ends = { id: 1, op: Map("S" -> v2, "T" -> v2), own: Map("S" -> v2, "T" -> v2) }
  pure val v37: Flow = { checkpoint: 1, copy: 0, elapsed: 0, outcome: "stored", source: 1, takeover: 0 }
  pure val v38: Fan = { copies: Map("S" -> v11, "T" -> v11), cp: 0, ctr: 1, endsSeen: 1, id: 2, midSeen: 1, okRev: 1, prev: Map("S" -> v11, "T" -> v11), recFid: 1, recMid: 1, seq: 1 }
  pure val v39: FanOut = { listed: true, okRev: 1, pendv: Map("S" -> v7, "T" -> v7), recon: "fwd", settled: Set(), term: 201, up: true, work: v15 }
  pure val v40: MarkRec = { endAt: 0, ended: false, g: 1, has: true, kind: "", n: 1, priorEnds: Set(), rev: 1, snapshot: Set(), term: 100, ver: 1, writeId: 10 }
  pure val v41: Marks = { fidMid: 1, fidSeen: 1, id: 1, prev: Map("S" -> v14, "T" -> v14), recs: Map("S" -> v40, "T" -> v14), seq: 1 }
  pure val v42: Own = { endKind: "", g: 1, held: false, intent: "mark", n: 1, phase: "suspended", wake: false }
  pure val v43: World = { contexts: Set(v0, v1), en: v36, endWrites: Set(), flights: Set(), flow: v37, fn: v38, fo: v39, heads: Map("S" -> v17, "T" -> v17), ids: 2, lane: Set(), mk: v41, mkFull: false, moved: Set(), nextAns: 2, ow: Map("S" -> v42, "T" -> v23), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v25, stream: List(v26) }
  pure val v44: Backup = { at: 0, en: v36, fn: v31, has: true, mk: v32, order: 1 }
  pure val v45: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v11, "T" -> v11), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set(), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 12, paths: Set("fanoutRepaired"), priorDropped: false, realEnded: Map("S" -> Set(), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val v46: Flow = { checkpoint: 1, copy: 0, elapsed: 0, outcome: "refused", source: 1, takeover: 0 }
  pure val v47: Copy = { delAt: 0, endAt: 0, ended: false, g: 0, hasPrior: false, heldEnd: v6, key: "none", kind: "", n: 0, pend: v7, prior: v8, priorEnds: Set(), rev: 6, snapshot: Set(), term: 0, ver: 0 }
  pure val v48: Copy = { delAt: 0, endAt: 0, ended: false, g: 1, hasPrior: true, heldEnd: v6, key: "live", kind: "", n: 1, pend: v7, prior: v8, priorEnds: Set(), rev: 4, snapshot: Set(), term: 101, ver: 2 }
  pure val v49: Fan = { copies: Map("S" -> v47, "T" -> v11), cp: 1, ctr: 1, endsSeen: 1, id: 1, midSeen: 1, okRev: 7, prev: Map("S" -> v48, "T" -> v11), recFid: 1, recMid: 1, seq: 7 }
  pure val v50: FanOut = { listed: true, okRev: 7, pendv: Map("S" -> v7, "T" -> v7), recon: "", settled: Set("S", "T"), term: 101, up: true, work: v15 }
  pure val v51: Ans = { g: 1, id: 1, n: 1, res: "refused", s: "S", what: "mark" }
  pure val v52: MarkRec = { endAt: 0, ended: false, g: 1, has: true, kind: "", n: 1, priorEnds: Set(), rev: 1, snapshot: Set(), term: 100, ver: 1, writeId: 30 }
  pure val v53: Marks = { fidMid: 1, fidSeen: 1, id: 1, prev: Map("S" -> v14, "T" -> v14), recs: Map("S" -> v52, "T" -> v14), seq: 1 }
  pure val v54: Own = { endKind: "", g: 1, held: true, intent: "mark", n: 1, phase: "suspending", wake: false }
  pure val v55: World = { contexts: Set(v0, v1), en: v36, endWrites: Set(), flights: Set(), flow: v46, fn: v49, fo: v50, heads: Map("S" -> v17, "T" -> v17), ids: 1, lane: Set(v51), mk: v53, mkFull: false, moved: Set(), nextAns: 2, ow: Map("S" -> v54, "T" -> v23), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v25, stream: List(v26) }
  pure val v56: Backup = { at: 0, en: v36, fn: v31, has: false, mk: v32, order: 0 }
  pure val v57: Act = { n: 1, name: "deposedRecordLands", s: "S", why: "" }
  pure val v58: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v11, "T" -> v11), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set(), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 15, paths: Set("deposedLanded", "refusedWriteBack"), priorDropped: false, realEnded: Map("S" -> Set(), "T" -> Set()), recordBeforeKey: false, refused: Set(("S", 1, 1)), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val v59: Copy = { delAt: 0, endAt: 0, ended: false, g: 1, hasPrior: true, heldEnd: v6, key: "live", kind: "", n: 1, pend: v7, prior: v8, priorEnds: Set(), rev: 1, snapshot: Set(), term: 100, ver: 1 }
  pure val v60: Fan = { copies: Map("S" -> v59, "T" -> v11), cp: 0, ctr: 0, endsSeen: 1, id: 1, midSeen: 1, okRev: 2, prev: Map("S" -> v11, "T" -> v11), recFid: 1, recMid: 1, seq: 2 }
  pure val v61: Copy = { delAt: 0, endAt: 0, ended: false, g: 1, hasPrior: true, heldEnd: v6, key: "live", kind: "", n: 1, pend: v7, prior: v8, priorEnds: Set(), rev: 0, snapshot: Set(), term: 100, ver: 1 }
  pure val v62: MarkRec = { endAt: 0, ended: false, g: 1, has: true, kind: "", n: 1, priorEnds: Set(), rev: 0, snapshot: Set(), term: 100, ver: 1, writeId: 0 }
  pure val v63: Work = { copy: v61, copyRev: 1, has: true, key: "", mg: 0, mn: 0, msg: true, op: "create", rec: v62, recRev: 0, s: "S", step: "wb", wb: v11 }
  pure val v64: FanOut = { listed: true, okRev: 2, pendv: Map("S" -> v7, "T" -> v7), recon: "", settled: Set(), term: 100, up: true, work: v63 }
  pure val v65: World = { contexts: Set(v0, v1), en: v36, endWrites: Set(), flights: Set(), flow: v46, fn: v60, fo: v64, heads: Map("S" -> v17, "T" -> v17), ids: 1, lane: Set(), mk: v32, mkFull: true, moved: Set(), nextAns: 1, ow: Map("S" -> v54, "T" -> v23), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v25, stream: List(v26) }
  pure val v66: Act = { n: 1, name: "fanRefusedFull", s: "S", why: "create" }
  pure val v67: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v11, "T" -> v11), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set(), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 5, paths: Set(), priorDropped: false, realEnded: Map("S" -> Set(), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val v68: Flow = { checkpoint: 0, copy: 0, elapsed: 0, outcome: "", source: 1, takeover: 0 }
  pure val v69: Work = { copy: v61, copyRev: 1, has: true, key: "", mg: 0, mn: 0, msg: true, op: "create", rec: v62, recRev: 0, s: "S", step: "rec", wb: v11 }
  pure val v70: FanOut = { listed: true, okRev: 2, pendv: Map("S" -> v7, "T" -> v7), recon: "", settled: Set(), term: 100, up: true, work: v69 }
  pure val v71: World = { contexts: Set(v0, v1), en: v36, endWrites: Set(), flights: Set(), flow: v68, fn: v60, fo: v70, heads: Map("S" -> v17, "T" -> v17), ids: 1, lane: Set(), mk: v32, mkFull: true, moved: Set(), nextAns: 1, ow: Map("S" -> v54, "T" -> v23), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v25, stream: List(v26) }
  pure val v72: Act = { n: 0, name: "marksBucketFull", s: "", why: "" }
  pure val v73: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v11, "T" -> v11), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set(), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 4, paths: Set(), priorDropped: false, realEnded: Map("S" -> Set(), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val v74: Work = { copy: v61, copyRev: 0, has: true, key: "", mg: 0, mn: 0, msg: true, op: "create", rec: v62, recRev: 0, s: "S", step: "copy", wb: v11 }
  pure val v75: FanOut = { listed: true, okRev: 0, pendv: Map("S" -> v7, "T" -> v7), recon: "", settled: Set(), term: 100, up: true, work: v74 }
  pure val v76: World = { contexts: Set(v0, v1), en: v36, endWrites: Set(), flights: Set(), flow: v68, fn: v31, fo: v75, heads: Map("S" -> v17, "T" -> v17), ids: 1, lane: Set(), mk: v32, mkFull: false, moved: Set(), nextAns: 1, ow: Map("S" -> v54, "T" -> v23), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v25, stream: List(v26) }
  pure val v77: Act = { n: 1, name: "fanCreates", s: "S", why: "" }
  pure val v78: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v11, "T" -> v11), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set(), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 2, paths: Set(), priorDropped: false, realEnded: Map("S" -> Set(), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val start_fanout_alone_writes_raise_forward = { w: v28, bk: v30, qp: v33, now: 0, act: v34, gh: v35 }
  pure val start_reconcile_leaves_record_without_copy = { w: v43, bk: v44, qp: v33, now: 0, act: v34, gh: v45 }
  pure val start_core_leaves_record_without_copy = { w: v55, bk: v56, qp: v33, now: 0, act: v57, gh: v58 }
  pure val start_copy_waits_on_refused_write = { w: v65, bk: v56, qp: v33, now: 0, act: v66, gh: v67 }
  pure val start_checkpoint_held_after_refusal = { w: v71, bk: v56, qp: v33, now: 0, act: v72, gh: v73 }
  pure val start_takeover_waits_on_mark_write = { w: v76, bk: v56, qp: v33, now: 0, act: v77, gh: v78 }
}

module mark_protocol_i5 {
  import mark_copy as M from "./mark_copy"
  import mark_starts_i5 as S
  action init = any {
    M::init,
    M::loadState(S::start_fanout_alone_writes_raise_forward.w, S::start_fanout_alone_writes_raise_forward.bk, S::start_fanout_alone_writes_raise_forward.qp, S::start_fanout_alone_writes_raise_forward.now, S::start_fanout_alone_writes_raise_forward.act, S::start_fanout_alone_writes_raise_forward.gh, M::PLANTED_FAULT),
    M::loadState(S::start_reconcile_leaves_record_without_copy.w, S::start_reconcile_leaves_record_without_copy.bk, S::start_reconcile_leaves_record_without_copy.qp, S::start_reconcile_leaves_record_without_copy.now, S::start_reconcile_leaves_record_without_copy.act, S::start_reconcile_leaves_record_without_copy.gh, M::PLANTED_FAULT),
    M::loadState(S::start_core_leaves_record_without_copy.w, S::start_core_leaves_record_without_copy.bk, S::start_core_leaves_record_without_copy.qp, S::start_core_leaves_record_without_copy.now, S::start_core_leaves_record_without_copy.act, S::start_core_leaves_record_without_copy.gh, M::PLANTED_FAULT),
    M::loadState(S::start_copy_waits_on_refused_write.w, S::start_copy_waits_on_refused_write.bk, S::start_copy_waits_on_refused_write.qp, S::start_copy_waits_on_refused_write.now, S::start_copy_waits_on_refused_write.act, S::start_copy_waits_on_refused_write.gh, M::PLANTED_FAULT),
    M::loadState(S::start_checkpoint_held_after_refusal.w, S::start_checkpoint_held_after_refusal.bk, S::start_checkpoint_held_after_refusal.qp, S::start_checkpoint_held_after_refusal.now, S::start_checkpoint_held_after_refusal.act, S::start_checkpoint_held_after_refusal.gh, M::PLANTED_FAULT),
    M::loadState(S::start_takeover_waits_on_mark_write.w, S::start_takeover_waits_on_mark_write.bk, S::start_takeover_waits_on_mark_write.qp, S::start_takeover_waits_on_mark_write.now, S::start_takeover_waits_on_mark_write.act, S::start_takeover_waits_on_mark_write.gh, M::PLANTED_FAULT)
  }
  action step = M::step
  val settledAgree = M::settledAgree
  val refusedNotForward = M::refusedNotForward
  val coreCopyRewritten = M::coreCopyRewritten
  val copyNeverWaits = M::copyNeverWaits
  val checkpointReleased = M::checkpointReleased
}

module mark_faults_i5 {
  import mark_copy as M from "./mark_copy"
  import mark_starts_i5 as S
  action init = any {
    M::loadState(S::start_fanout_alone_writes_raise_forward.w, S::start_fanout_alone_writes_raise_forward.bk, S::start_fanout_alone_writes_raise_forward.qp, S::start_fanout_alone_writes_raise_forward.now, S::start_fanout_alone_writes_raise_forward.act, S::start_fanout_alone_writes_raise_forward.gh, "fanout-alone-writes-raise-forward"),
    M::loadState(S::start_reconcile_leaves_record_without_copy.w, S::start_reconcile_leaves_record_without_copy.bk, S::start_reconcile_leaves_record_without_copy.qp, S::start_reconcile_leaves_record_without_copy.now, S::start_reconcile_leaves_record_without_copy.act, S::start_reconcile_leaves_record_without_copy.gh, "reconcile-leaves-record-without-copy"),
    M::loadState(S::start_core_leaves_record_without_copy.w, S::start_core_leaves_record_without_copy.bk, S::start_core_leaves_record_without_copy.qp, S::start_core_leaves_record_without_copy.now, S::start_core_leaves_record_without_copy.act, S::start_core_leaves_record_without_copy.gh, "core-leaves-record-without-copy"),
    M::loadState(S::start_copy_waits_on_refused_write.w, S::start_copy_waits_on_refused_write.bk, S::start_copy_waits_on_refused_write.qp, S::start_copy_waits_on_refused_write.now, S::start_copy_waits_on_refused_write.act, S::start_copy_waits_on_refused_write.gh, "copy-waits-on-refused-write"),
    M::loadState(S::start_checkpoint_held_after_refusal.w, S::start_checkpoint_held_after_refusal.bk, S::start_checkpoint_held_after_refusal.qp, S::start_checkpoint_held_after_refusal.now, S::start_checkpoint_held_after_refusal.act, S::start_checkpoint_held_after_refusal.gh, "checkpoint-held-after-refusal"),
    M::loadState(S::start_takeover_waits_on_mark_write.w, S::start_takeover_waits_on_mark_write.bk, S::start_takeover_waits_on_mark_write.qp, S::start_takeover_waits_on_mark_write.now, S::start_takeover_waits_on_mark_write.act, S::start_takeover_waits_on_mark_write.gh, "takeover-waits-on-mark-write")
  }
  action step = any { M::step }
  val caught_fanout_alone_writes_raise_forward = M::faultIs("fanout-alone-writes-raise-forward") and not(M::refusedNotForward)
  val caught_reconcile_leaves_record_without_copy = M::faultIs("reconcile-leaves-record-without-copy") and not(M::settledAgree)
  val caught_core_leaves_record_without_copy = M::faultIs("core-leaves-record-without-copy") and not(M::coreCopyRewritten)
  val caught_copy_waits_on_refused_write = M::faultIs("copy-waits-on-refused-write") and not(M::copyNeverWaits)
  val caught_checkpoint_held_after_refusal = M::faultIs("checkpoint-held-after-refusal") and not(M::checkpointReleased)
  val caught_takeover_waits_on_mark_write = M::faultIs("takeover-waits-on-mark-write") and not(M::copyNeverWaits)
}

