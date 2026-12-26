module mark_starts_i4 {
  import mark_copy.* from "./mark_copy"
  pure val v0: Context = { g: 1, s: "S", seq: 1 }
  pure val v1: Context = { g: 1, s: "T", seq: 1 }
  pure val v2: EndKey = { ans: -1, at: 0, g: 0, has: false, kind: "", n: 0 }
  pure val v3: Ends = { id: 1, op: Map("S" -> v2, "T" -> v2), own: Map("S" -> v2, "T" -> v2) }
  pure val v4: Held = { endAt: 0, g: 0, has: false, kind: "", n: 0, snapshot: Set(), ver: 0 }
  pure val v5: Pend = { g: 0, has: false, n: 0, op: "" }
  pure val v6: Prior = { delAt: 0, g: 0, n: 0, term: 0, tomb: false, ver: 0 }
  pure val v7: Copy = { delAt: 0, endAt: 0, ended: false, g: 0, hasPrior: false, heldEnd: v4, key: "none", kind: "", n: 0, pend: v5, prior: v6, priorEnds: Set(), rev: 0, snapshot: Set(), term: 0, ver: 0 }
  pure val v8: MarkRec = { endAt: 0, ended: false, g: 1, has: true, kind: "", n: 1, priorEnds: Set(), rev: 0, snapshot: Set(), term: 100, ver: 1, writeId: 0 }
  pure val v9: Flight = { copy: v7, expRev: 0, kind: "rec", okRev: 0, rec: v8, s: "S", storeId: 1 }
  pure val v10: Flow = { checkpoint: 0, copy: 0, elapsed: 0, outcome: "", source: 1, takeover: 0 }
  pure val v11: Pend = { g: 1, has: true, n: 1, op: "create" }
  pure val v12: Copy = { delAt: 0, endAt: 0, ended: false, g: 0, hasPrior: false, heldEnd: v4, key: "pend", kind: "", n: 0, pend: v11, prior: v6, priorEnds: Set(), rev: 4, snapshot: Set(), term: 0, ver: 0 }
  pure val v13: Copy = { delAt: 0, endAt: 0, ended: false, g: 1, hasPrior: true, heldEnd: v4, key: "live", kind: "", n: 1, pend: v5, prior: v6, priorEnds: Set(), rev: 1, snapshot: Set(), term: 100, ver: 1 }
  pure val v14: Fan = { copies: Map("S" -> v12, "T" -> v7), cp: 0, ctr: 1, endsSeen: 1, id: 1, midSeen: 1, okRev: 5, prev: Map("S" -> v13, "T" -> v7), recFid: 1, recMid: 1, seq: 5 }
  pure val v15: MarkRec = { endAt: 0, ended: false, g: 0, has: false, kind: "", n: 0, priorEnds: Set(), rev: 0, snapshot: Set(), term: 0, ver: 0, writeId: 0 }
  pure val v16: Work = { copy: v7, copyRev: 0, has: false, key: "", mg: 0, mn: 0, msg: false, op: "", rec: v15, recRev: 0, s: "", step: "", wb: v7 }
  pure val v17: FanOut = { listed: true, okRev: 5, pendv: Map("S" -> v11, "T" -> v5), recon: "", settled: Set("S", "T"), term: 101, up: true, work: v16 }
  pure val v18: Head = { g: 1, live: true }
  pure val v19: Marks = { fidMid: 1, fidSeen: 1, id: 1, prev: Map("S" -> v15, "T" -> v15), recs: Map("S" -> v15, "T" -> v15), seq: 0 }
  pure val v20: Own = { endKind: "", g: 1, held: true, intent: "mark", n: 1, phase: "suspending", wake: false }
  pure val v21: Own = { endKind: "", g: 1, held: false, intent: "", n: 0, phase: "run", wake: false }
  pure val v22: Claim = { g: 0, has: false, n: 0 }
  pure val v23: RS = { claims: Map("S" -> v22, "T" -> v22), seenEnd: Map("S" -> v22, "T" -> v22) }
  pure val v24: Msg = { at: 0, g: 1, n: 1, s: "S" }
  pure val v25: World = { contexts: Set(v0, v1), en: v3, endWrites: Set(), flights: Set(v9), flow: v10, fn: v14, fo: v17, heads: Map("S" -> v18, "T" -> v18), ids: 1, lane: Set(), mk: v19, mkFull: false, moved: Set(), nextAns: 1, ow: Map("S" -> v20, "T" -> v21), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v23, stream: List(v24) }
  pure val v26: Fan = { copies: Map("S" -> v7, "T" -> v7), cp: 0, ctr: 0, endsSeen: 1, id: 1, midSeen: 1, okRev: 0, prev: Map("S" -> v7, "T" -> v7), recFid: 1, recMid: 1, seq: 0 }
  pure val v27: Backup = { at: 0, en: v3, fn: v26, has: false, mk: v19, order: 0 }
  pure val v28: QP = { fn: v26, hasFn: false, hasMk: false, mk: v19 }
  pure val v29: Act = { n: 0, name: "reconPlainDone", s: "", why: "" }
  pure val v30: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v7, "T" -> v7), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set(), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 8, paths: Set("createWrittenBack"), priorDropped: false, realEnded: Map("S" -> Set(), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val v31: Head = { g: 1, live: false }
  pure val v32: World = { contexts: Set(v0, v1), en: v3, endWrites: Set(), flights: Set(v9), flow: v10, fn: v14, fo: v17, heads: Map("S" -> v31, "T" -> v18), ids: 1, lane: Set(), mk: v19, mkFull: false, moved: Set(), nextAns: 1, ow: Map("S" -> v20, "T" -> v21), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v23, stream: List(v24) }
  pure val v33: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v7, "T" -> v7), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set(), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 9, paths: Set("createWrittenBack"), priorDropped: false, realEnded: Map("S" -> Set(), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val v34: Flow = { checkpoint: 0, copy: 0, elapsed: 0, outcome: "", source: 0, takeover: 0 }
  pure val v35: FanOut = { listed: true, okRev: 0, pendv: Map("S" -> v5, "T" -> v5), recon: "", settled: Set(), term: 100, up: true, work: v16 }
  pure val v36: World = { contexts: Set(v0, v1), en: v3, endWrites: Set(), flights: Set(), flow: v34, fn: v26, fo: v35, heads: Map("S" -> v31, "T" -> v18), ids: 1, lane: Set(), mk: v19, mkFull: false, moved: Set("S"), nextAns: 1, ow: Map("S" -> v20, "T" -> v21), retireAtArrival: Set(), retireDone: Set("S"), retiredContexts: Set(), retiring: Set(), rs: v23, stream: List(v24) }
  pure val v37: Act = { n: 0, name: "retireAnswersDone", s: "S", why: "" }
  pure val v38: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v7, "T" -> v7), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set(), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 3, paths: Set(), priorDropped: false, realEnded: Map("S" -> Set(), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 3, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val v39: Fan = { copies: Map("S" -> v13, "T" -> v7), cp: 0, ctr: 0, endsSeen: 1, id: 1, midSeen: 1, okRev: 2, prev: Map("S" -> v7, "T" -> v7), recFid: 1, recMid: 1, seq: 2 }
  pure val v40: Copy = { delAt: 0, endAt: 0, ended: false, g: 1, hasPrior: true, heldEnd: v4, key: "live", kind: "", n: 1, pend: v5, prior: v6, priorEnds: Set(), rev: 0, snapshot: Set(), term: 100, ver: 1 }
  pure val v41: Work = { copy: v40, copyRev: 1, has: true, key: "", mg: 0, mn: 0, msg: true, op: "create", rec: v8, recRev: 0, s: "S", step: "rec", wb: v7 }
  pure val v42: FanOut = { listed: true, okRev: 2, pendv: Map("S" -> v5, "T" -> v5), recon: "", settled: Set(), term: 100, up: true, work: v41 }
  pure val v43: World = { contexts: Set(v0, v1), en: v3, endWrites: Set(), flights: Set(), flow: v10, fn: v39, fo: v42, heads: Map("S" -> v31, "T" -> v18), ids: 1, lane: Set(), mk: v19, mkFull: false, moved: Set("S"), nextAns: 1, ow: Map("S" -> v20, "T" -> v21), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v23, stream: List(v24) }
  pure val v44: Act = { n: 0, name: "moveBack", s: "S", why: "" }
  pure val v45: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v7, "T" -> v7), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set(), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 4, paths: Set(), priorDropped: false, realEnded: Map("S" -> Set(), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val v46: World = { contexts: Set(v0, v1), en: v3, endWrites: Set(), flights: Set(v9), flow: v10, fn: v14, fo: v17, heads: Map("S" -> v31, "T" -> v18), ids: 1, lane: Set(), mk: v19, mkFull: false, moved: Set("S"), nextAns: 1, ow: Map("S" -> v20, "T" -> v21), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v23, stream: List(v24) }
  pure val v47: World = { contexts: Set(v0, v1), en: v3, endWrites: Set(), flights: Set(), flow: v34, fn: v26, fo: v35, heads: Map("S" -> v18, "T" -> v18), ids: 1, lane: Set(), mk: v19, mkFull: false, moved: Set(), nextAns: 1, ow: Map("S" -> v20, "T" -> v21), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v23, stream: List(v24) }
  pure val v48: Act = { n: 1, name: "ownerSuspend", s: "S", why: "" }
  pure val v49: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v7, "T" -> v7), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set(), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 1, paths: Set(), priorDropped: false, realEnded: Map("S" -> Set(), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val v50: Ends = { id: 4, op: Map("S" -> v2, "T" -> v2), own: Map("S" -> v2, "T" -> v2) }
  pure val v51: Flow = { checkpoint: 1, copy: 0, elapsed: 0, outcome: "stored", source: 1, takeover: 0 }
  pure val v52: Fan = { copies: Map("S" -> v13, "T" -> v7), cp: 1, ctr: 1, endsSeen: 1, id: 3, midSeen: 2, okRev: 3, prev: Map("S" -> v7, "T" -> v7), recFid: 3, recMid: 2, seq: 3 }
  pure val v53: FanOut = { listed: true, okRev: 3, pendv: Map("S" -> v5, "T" -> v5), recon: "", settled: Set(), term: 301, up: true, work: v16 }
  pure val v54: MarkRec = { endAt: 0, ended: false, g: 1, has: true, kind: "", n: 1, priorEnds: Set(), rev: 1, snapshot: Set(), term: 100, ver: 1, writeId: 30 }
  pure val v55: Marks = { fidMid: 2, fidSeen: 3, id: 2, prev: Map("S" -> v15, "T" -> v15), recs: Map("S" -> v54, "T" -> v15), seq: 1 }
  pure val v56: Own = { endKind: "", g: 1, held: false, intent: "mark", n: 1, phase: "suspended", wake: true }
  pure val v57: Own = { endKind: "", g: 1, held: false, intent: "", n: 0, phase: "run", wake: true }
  pure val v58: World = { contexts: Set(v0, v1), en: v50, endWrites: Set(), flights: Set(), flow: v51, fn: v52, fo: v53, heads: Map("S" -> v31, "T" -> v18), ids: 4, lane: Set(), mk: v55, mkFull: false, moved: Set("S"), nextAns: 2, ow: Map("S" -> v56, "T" -> v57), retireAtArrival: Set(), retireDone: Set("S"), retiredContexts: Set(), retiring: Set(), rs: v23, stream: List(v24) }
  pure val v59: Fan = { copies: Map("S" -> v13, "T" -> v7), cp: 1, ctr: 0, endsSeen: 1, id: 1, midSeen: 1, okRev: 2, prev: Map("S" -> v7, "T" -> v7), recFid: 1, recMid: 1, seq: 2 }
  pure val v60: MarkRec = { endAt: 0, ended: false, g: 1, has: true, kind: "", n: 1, priorEnds: Set(), rev: 1, snapshot: Set(), term: 100, ver: 1, writeId: 8 }
  pure val v61: Marks = { fidMid: 1, fidSeen: 1, id: 1, prev: Map("S" -> v15, "T" -> v15), recs: Map("S" -> v60, "T" -> v15), seq: 1 }
  pure val v62: Backup = { at: 0, en: v3, fn: v59, has: true, mk: v61, order: 7 }
  pure val v63: Act = { n: 23, name: "reconWritesMarksReconciled", s: "", why: "" }
  pure val v64: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v7, "T" -> v7), allowedId: Map("S" -> 30, "T" -> 0), allowedRetire: Map("S" -> 14, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set("S", "T"), deleted: Map("S" -> Set(), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 22, paths: Set("endApplied", "restoreWakeStored"), priorDropped: false, realEnded: Map("S" -> Set((1, 1)), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 14, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val start_fence_ends_with_live_head = { w: v25, bk: v27, qp: v28, now: 0, act: v29, gh: v30 }
  pure val start_fence_applies_without_head = { w: v32, bk: v27, qp: v28, now: 0, act: v29, gh: v33 }
  pure val start_mark_applies_after_retire = { w: v36, bk: v27, qp: v28, now: 0, act: v37, gh: v38 }
  pure val start_retire_ignores_current_put = { w: v43, bk: v27, qp: v28, now: 0, act: v44, gh: v45 }
  pure val start_retire_ignores_deposed_put = { w: v46, bk: v27, qp: v28, now: 0, act: v44, gh: v33 }
  pure val start_retire_decides_at_arrival = { w: v47, bk: v27, qp: v28, now: 0, act: v48, gh: v49 }
  pure val start_restore_same_n_overwrite = { w: v58, bk: v62, qp: v28, now: 0, act: v63, gh: v64 }
}

module mark_protocol_i4 {
  import mark_copy as M from "./mark_copy"
  import mark_starts_i4 as S
  action init = any {
    M::init,
    M::loadState(S::start_fence_ends_with_live_head.w, S::start_fence_ends_with_live_head.bk, S::start_fence_ends_with_live_head.qp, S::start_fence_ends_with_live_head.now, S::start_fence_ends_with_live_head.act, S::start_fence_ends_with_live_head.gh, M::PLANTED_FAULT),
    M::loadState(S::start_fence_applies_without_head.w, S::start_fence_applies_without_head.bk, S::start_fence_applies_without_head.qp, S::start_fence_applies_without_head.now, S::start_fence_applies_without_head.act, S::start_fence_applies_without_head.gh, M::PLANTED_FAULT),
    M::loadState(S::start_mark_applies_after_retire.w, S::start_mark_applies_after_retire.bk, S::start_mark_applies_after_retire.qp, S::start_mark_applies_after_retire.now, S::start_mark_applies_after_retire.act, S::start_mark_applies_after_retire.gh, M::PLANTED_FAULT),
    M::loadState(S::start_retire_ignores_current_put.w, S::start_retire_ignores_current_put.bk, S::start_retire_ignores_current_put.qp, S::start_retire_ignores_current_put.now, S::start_retire_ignores_current_put.act, S::start_retire_ignores_current_put.gh, M::PLANTED_FAULT),
    M::loadState(S::start_retire_ignores_deposed_put.w, S::start_retire_ignores_deposed_put.bk, S::start_retire_ignores_deposed_put.qp, S::start_retire_ignores_deposed_put.now, S::start_retire_ignores_deposed_put.act, S::start_retire_ignores_deposed_put.gh, M::PLANTED_FAULT),
    M::loadState(S::start_retire_decides_at_arrival.w, S::start_retire_decides_at_arrival.bk, S::start_retire_decides_at_arrival.qp, S::start_retire_decides_at_arrival.now, S::start_retire_decides_at_arrival.act, S::start_retire_decides_at_arrival.gh, M::PLANTED_FAULT),
    M::loadState(S::start_restore_same_n_overwrite.w, S::start_restore_same_n_overwrite.bk, S::start_restore_same_n_overwrite.qp, S::start_restore_same_n_overwrite.now, S::start_restore_same_n_overwrite.act, S::start_restore_same_n_overwrite.gh, M::PLANTED_FAULT)
  }
  action step = M::step
  val appliedOnlyLive = M::appliedOnlyLive
  val caseMOnlyWithoutHead = M::caseMOnlyWithoutHead
  val refusedNeverStands = M::refusedNeverStands
  val retiredHasNoMark = M::retiredHasNoMark
}

module mark_faults_i4 {
  import mark_copy as M from "./mark_copy"
  import mark_starts_i4 as S
  action init = any {
    M::loadState(S::start_fence_ends_with_live_head.w, S::start_fence_ends_with_live_head.bk, S::start_fence_ends_with_live_head.qp, S::start_fence_ends_with_live_head.now, S::start_fence_ends_with_live_head.act, S::start_fence_ends_with_live_head.gh, "fence-ends-with-live-head"),
    M::loadState(S::start_fence_applies_without_head.w, S::start_fence_applies_without_head.bk, S::start_fence_applies_without_head.qp, S::start_fence_applies_without_head.now, S::start_fence_applies_without_head.act, S::start_fence_applies_without_head.gh, "fence-applies-without-head"),
    M::loadState(S::start_mark_applies_after_retire.w, S::start_mark_applies_after_retire.bk, S::start_mark_applies_after_retire.qp, S::start_mark_applies_after_retire.now, S::start_mark_applies_after_retire.act, S::start_mark_applies_after_retire.gh, "mark-applies-after-retire"),
    M::loadState(S::start_retire_ignores_current_put.w, S::start_retire_ignores_current_put.bk, S::start_retire_ignores_current_put.qp, S::start_retire_ignores_current_put.now, S::start_retire_ignores_current_put.act, S::start_retire_ignores_current_put.gh, "retire-ignores-current-put"),
    M::loadState(S::start_retire_ignores_deposed_put.w, S::start_retire_ignores_deposed_put.bk, S::start_retire_ignores_deposed_put.qp, S::start_retire_ignores_deposed_put.now, S::start_retire_ignores_deposed_put.act, S::start_retire_ignores_deposed_put.gh, "retire-ignores-deposed-put"),
    M::loadState(S::start_retire_decides_at_arrival.w, S::start_retire_decides_at_arrival.bk, S::start_retire_decides_at_arrival.qp, S::start_retire_decides_at_arrival.now, S::start_retire_decides_at_arrival.act, S::start_retire_decides_at_arrival.gh, "retire-decides-at-arrival"),
    M::loadState(S::start_restore_same_n_overwrite.w, S::start_restore_same_n_overwrite.bk, S::start_restore_same_n_overwrite.qp, S::start_restore_same_n_overwrite.now, S::start_restore_same_n_overwrite.act, S::start_restore_same_n_overwrite.gh, "restore-same-n-overwrite")
  }
  action step = any { M::step, all { M::faultIs("retire-ignores-deposed-put"), any { M::retireAnswersDone("S"), all { M::w.flights != Set(), nondet fl = M::w.flights.oneOf() M::flightLands(fl) } } } }
  val caught_fence_ends_with_live_head = M::faultIs("fence-ends-with-live-head") and not(M::caseMOnlyWithoutHead)
  val caught_fence_applies_without_head = M::faultIs("fence-applies-without-head") and not(M::appliedOnlyLive)
  val caught_mark_applies_after_retire = M::faultIs("mark-applies-after-retire") and not(M::retiredHasNoMark)
  val caught_retire_ignores_current_put = M::faultIs("retire-ignores-current-put") and not(M::retiredHasNoMark)
  val caught_retire_ignores_deposed_put = M::faultIs("retire-ignores-deposed-put") and not(M::retiredHasNoMark)
  val caught_retire_decides_at_arrival = M::faultIs("retire-decides-at-arrival") and not(M::retiredHasNoMark)
  val caught_restore_same_n_overwrite = M::faultIs("restore-same-n-overwrite") and not(M::retiredHasNoMark)
}

