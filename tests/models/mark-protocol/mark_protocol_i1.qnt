module mark_starts_i1 {
  import mark_copy.* from "./mark_copy"
  pure val v0: Context = { g: 1, s: "S", seq: 1 }
  pure val v1: Context = { g: 1, s: "T", seq: 1 }
  pure val v2: EndKey = { ans: -1, at: 0, g: 0, has: false, kind: "", n: 0 }
  pure val v3: Ends = { id: 1, op: Map("S" -> v2, "T" -> v2), own: Map("S" -> v2, "T" -> v2) }
  pure val v4: Held = { endAt: 0, g: 0, has: false, kind: "", n: 0, snapshot: Set(), ver: 0 }
  pure val v5: Pend = { g: 0, has: false, n: 0, op: "" }
  pure val v6: Prior = { delAt: 0, g: 0, n: 0, term: 0, tomb: false, ver: 0 }
  pure val v7: Copy = { delAt: 0, endAt: 0, ended: false, g: 1, hasPrior: true, heldEnd: v4, key: "live", kind: "", n: 1, pend: v5, prior: v6, priorEnds: Set(), rev: 0, snapshot: Set(), term: 100, ver: 1 }
  pure val v8: MarkRec = { endAt: 0, ended: false, g: 1, has: true, kind: "", n: 1, priorEnds: Set(), rev: 0, snapshot: Set(), term: 100, ver: 1, writeId: 0 }
  pure val v9: Flight = { copy: v7, expRev: 0, kind: "copy", okRev: 0, rec: v8, s: "S", storeId: 1 }
  pure val v10: Flow = { checkpoint: 0, copy: 0, elapsed: 0, outcome: "", source: 1, takeover: 0 }
  pure val v11: Copy = { delAt: 0, endAt: 0, ended: false, g: 0, hasPrior: false, heldEnd: v4, key: "none", kind: "", n: 0, pend: v5, prior: v6, priorEnds: Set(), rev: 0, snapshot: Set(), term: 0, ver: 0 }
  pure val v12: Fan = { copies: Map("S" -> v11, "T" -> v11), cp: 0, ctr: 1, endsSeen: 1, id: 1, midSeen: 1, okRev: 1, prev: Map("S" -> v11, "T" -> v11), recFid: 1, recMid: 1, seq: 1 }
  pure val v13: MarkRec = { endAt: 0, ended: false, g: 0, has: false, kind: "", n: 0, priorEnds: Set(), rev: 0, snapshot: Set(), term: 0, ver: 0, writeId: 0 }
  pure val v14: Work = { copy: v11, copyRev: 0, has: false, key: "", mg: 0, mn: 0, msg: false, op: "", rec: v13, recRev: 0, s: "", step: "", wb: v11 }
  pure val v15: FanOut = { listed: false, okRev: 1, pendv: Map("S" -> v5, "T" -> v5), recon: "plain", settled: Set(), term: 101, up: true, work: v14 }
  pure val v16: Head = { g: 1, live: true }
  pure val v17: Marks = { fidMid: 1, fidSeen: 1, id: 1, prev: Map("S" -> v13, "T" -> v13), recs: Map("S" -> v13, "T" -> v13), seq: 0 }
  pure val v18: Own = { endKind: "", g: 1, held: true, intent: "mark", n: 1, phase: "suspending", wake: false }
  pure val v19: Own = { endKind: "", g: 1, held: false, intent: "", n: 0, phase: "run", wake: false }
  pure val v20: Claim = { g: 0, has: false, n: 0 }
  pure val v21: RS = { claims: Map("S" -> v20, "T" -> v20), seenEnd: Map("S" -> v20, "T" -> v20) }
  pure val v22: Msg = { at: 0, g: 1, n: 1, s: "S" }
  pure val v23: World = { contexts: Set(v0, v1), en: v3, endWrites: Set(), flights: Set(v9), flow: v10, fn: v12, fo: v15, heads: Map("S" -> v16, "T" -> v16), ids: 1, lane: Set(), mk: v17, mkFull: false, moved: Set(), nextAns: 1, ow: Map("S" -> v18, "T" -> v19), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v21, stream: List(v22) }
  pure val v24: Fan = { copies: Map("S" -> v11, "T" -> v11), cp: 0, ctr: 0, endsSeen: 1, id: 1, midSeen: 1, okRev: 0, prev: Map("S" -> v11, "T" -> v11), recFid: 1, recMid: 1, seq: 0 }
  pure val v25: Backup = { at: 0, en: v3, fn: v24, has: false, mk: v17, order: 0 }
  pure val v26: QP = { fn: v24, hasFn: false, hasMk: false, mk: v17 }
  pure val v27: Act = { n: 1, name: "takeover", s: "", why: "" }
  pure val v28: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v11, "T" -> v11), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set(), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 3, paths: Set(), priorDropped: false, realEnded: Map("S" -> Set(), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val v29: Flight = { copy: v11, expRev: 0, kind: "rec", okRev: 0, rec: v8, s: "S", storeId: 1 }
  pure val v30: Copy = { delAt: 0, endAt: 0, ended: false, g: 1, hasPrior: true, heldEnd: v4, key: "live", kind: "", n: 1, pend: v5, prior: v6, priorEnds: Set(), rev: 6, snapshot: Set(), term: 101, ver: 1 }
  pure val v31: Pend = { g: 1, has: true, n: 1, op: "create" }
  pure val v32: Copy = { delAt: 0, endAt: 0, ended: false, g: 0, hasPrior: false, heldEnd: v4, key: "pend", kind: "", n: 0, pend: v31, prior: v6, priorEnds: Set(), rev: 4, snapshot: Set(), term: 0, ver: 0 }
  pure val v33: Fan = { copies: Map("S" -> v30, "T" -> v11), cp: 0, ctr: 1, endsSeen: 1, id: 1, midSeen: 1, okRev: 7, prev: Map("S" -> v32, "T" -> v11), recFid: 1, recMid: 1, seq: 7 }
  pure val v34: FanOut = { listed: true, okRev: 7, pendv: Map("S" -> v5, "T" -> v5), recon: "", settled: Set("S", "T"), term: 101, up: true, work: v14 }
  pure val v35: MarkRec = { endAt: 0, ended: false, g: 1, has: true, kind: "", n: 1, priorEnds: Set(), rev: 1, snapshot: Set(), term: 101, ver: 1, writeId: 22 }
  pure val v36: Marks = { fidMid: 1, fidSeen: 1, id: 1, prev: Map("S" -> v13, "T" -> v13), recs: Map("S" -> v35, "T" -> v13), seq: 1 }
  pure val v37: World = { contexts: Set(v0, v1), en: v3, endWrites: Set(), flights: Set(v29), flow: v10, fn: v33, fo: v34, heads: Map("S" -> v16, "T" -> v16), ids: 1, lane: Set(), mk: v36, mkFull: false, moved: Set(), nextAns: 1, ow: Map("S" -> v18, "T" -> v19), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v21, stream: List(v22) }
  pure val v38: Act = { n: 1, name: "fanFenceLands", s: "S", why: "" }
  pure val v39: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v11, "T" -> v11), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set(), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 12, paths: Set("createWrittenBack", "fencedApplyLanded"), priorDropped: false, realEnded: Map("S" -> Set(), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val v40: Copy = { delAt: 0, endAt: 0, ended: false, g: 1, hasPrior: true, heldEnd: v4, key: "live", kind: "", n: 1, pend: v5, prior: v6, priorEnds: Set(), rev: 0, snapshot: Set(), term: 201, ver: 1 }
  pure val v41: MarkRec = { endAt: 0, ended: false, g: 1, has: true, kind: "", n: 1, priorEnds: Set(), rev: 0, snapshot: Set(), term: 201, ver: 1, writeId: 0 }
  pure val v42: Flight = { copy: v40, expRev: 0, kind: "copy", okRev: 1, rec: v41, s: "T", storeId: 2 }
  pure val v43: Fan = { copies: Map("S" -> v11, "T" -> v11), cp: 0, ctr: 2, endsSeen: 1, id: 2, midSeen: 1, okRev: 2, prev: Map("S" -> v11, "T" -> v11), recFid: 2, recMid: 1, seq: 2 }
  pure val v44: FanOut = { listed: false, okRev: 2, pendv: Map("S" -> v5, "T" -> v5), recon: "plain", settled: Set(), term: 202, up: true, work: v14 }
  pure val v45: Marks = { fidMid: 1, fidSeen: 2, id: 1, prev: Map("S" -> v13, "T" -> v13), recs: Map("S" -> v13, "T" -> v13), seq: 0 }
  pure val v46: Msg = { at: 0, g: 1, n: 1, s: "T" }
  pure val v47: World = { contexts: Set(v0, v1), en: v3, endWrites: Set(), flights: Set(v42), flow: v10, fn: v43, fo: v44, heads: Map("S" -> v16, "T" -> v16), ids: 2, lane: Set(), mk: v45, mkFull: false, moved: Set(), nextAns: 1, ow: Map("S" -> v19, "T" -> v18), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v21, stream: List(v46) }
  pure val v48: Backup = { at: 0, en: v3, fn: v24, has: true, mk: v17, order: 1 }
  pure val v49: Act = { n: 2, name: "takeover", s: "", why: "" }
  pure val v50: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v11, "T" -> v11), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set(), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 15, paths: Set("fanoutRepaired"), priorDropped: false, realEnded: Map("S" -> Set(), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val v51: Flow = { checkpoint: 1, copy: 0, elapsed: 0, outcome: "stored", source: 1, takeover: 0 }
  pure val v52: Copy = { delAt: 0, endAt: 0, ended: false, g: 1, hasPrior: true, heldEnd: v4, key: "live", kind: "", n: 1, pend: v5, prior: v6, priorEnds: Set(), rev: 1, snapshot: Set(), term: 100, ver: 1 }
  pure val v53: Fan = { copies: Map("S" -> v52, "T" -> v11), cp: 1, ctr: 0, endsSeen: 1, id: 1, midSeen: 1, okRev: 2, prev: Map("S" -> v11, "T" -> v11), recFid: 1, recMid: 1, seq: 2 }
  pure val v54: FanOut = { listed: true, okRev: 2, pendv: Map("S" -> v5, "T" -> v5), recon: "", settled: Set(), term: 100, up: true, work: v14 }
  pure val v55: Ans = { g: 1, id: 1, n: 1, res: "applied", s: "S", what: "mark" }
  pure val v56: MarkRec = { endAt: 0, ended: false, g: 1, has: true, kind: "", n: 1, priorEnds: Set(), rev: 1, snapshot: Set(), term: 100, ver: 1, writeId: 8 }
  pure val v57: Marks = { fidMid: 1, fidSeen: 1, id: 1, prev: Map("S" -> v13, "T" -> v13), recs: Map("S" -> v56, "T" -> v13), seq: 1 }
  pure val v58: World = { contexts: Set(v0, v1), en: v3, endWrites: Set(), flights: Set(), flow: v51, fn: v53, fo: v54, heads: Map("S" -> v16, "T" -> v16), ids: 1, lane: Set(v55), mk: v57, mkFull: false, moved: Set(), nextAns: 2, ow: Map("S" -> v18, "T" -> v19), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v21, stream: List(v22, v22) }
  pure val v59: Act = { n: 1, name: "ownerRetry", s: "S", why: "" }
  pure val v60: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v11, "T" -> v11), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set(), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 6, paths: Set(), priorDropped: false, realEnded: Map("S" -> Set(), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val v61: Copy = { delAt: 0, endAt: 0, ended: false, g: 1, hasPrior: true, heldEnd: v4, key: "live", kind: "", n: 1, pend: v5, prior: v6, priorEnds: Set(), rev: 4, snapshot: Set(), term: 101, ver: 2 }
  pure val v62: Fan = { copies: Map("S" -> v61, "T" -> v11), cp: 0, ctr: 1, endsSeen: 1, id: 1, midSeen: 1, okRev: 5, prev: Map("S" -> v52, "T" -> v11), recFid: 1, recMid: 1, seq: 5 }
  pure val v63: Copy = { delAt: 0, endAt: 0, ended: false, g: 1, hasPrior: true, heldEnd: v4, key: "live", kind: "", n: 1, pend: v5, prior: v6, priorEnds: Set(), rev: 0, snapshot: Set(), term: 101, ver: 2 }
  pure val v64: MarkRec = { endAt: 0, ended: false, g: 1, has: true, kind: "", n: 1, priorEnds: Set(), rev: 0, snapshot: Set(), term: 101, ver: 2, writeId: 0 }
  pure val v65: Work = { copy: v63, copyRev: 4, has: true, key: "", mg: 0, mn: 0, msg: true, op: "create", rec: v64, recRev: 0, s: "S", step: "rec", wb: v11 }
  pure val v66: FanOut = { listed: false, okRev: 5, pendv: Map("S" -> v5, "T" -> v5), recon: "plain", settled: Set(), term: 101, up: true, work: v65 }
  pure val v67: MarkRec = { endAt: 0, ended: false, g: 1, has: true, kind: "", n: 1, priorEnds: Set(), rev: 1, snapshot: Set(), term: 100, ver: 1, writeId: 14 }
  pure val v68: Marks = { fidMid: 1, fidSeen: 1, id: 1, prev: Map("S" -> v13, "T" -> v13), recs: Map("S" -> v67, "T" -> v13), seq: 1 }
  pure val v69: World = { contexts: Set(v0, v1), en: v3, endWrites: Set(), flights: Set(), flow: v10, fn: v62, fo: v66, heads: Map("S" -> v16, "T" -> v16), ids: 1, lane: Set(), mk: v68, mkFull: false, moved: Set(), nextAns: 1, ow: Map("S" -> v18, "T" -> v19), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v21, stream: List(v22) }
  pure val v70: Act = { n: 1, name: "deposedRecordLands", s: "S", why: "" }
  pure val v71: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v11, "T" -> v11), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set(), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 7, paths: Set("deposedLanded"), priorDropped: false, realEnded: Map("S" -> Set(), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val start_copy_batch_without_owner_key = { w: v23, bk: v25, qp: v26, now: 0, act: v27, gh: v28 }
  pure val start_record_put_without_cas = { w: v37, bk: v25, qp: v26, now: 0, act: v38, gh: v39 }
  pure val start_copy_batch_without_owner_key_after_restore = { w: v47, bk: v48, qp: v26, now: 0, act: v49, gh: v50 }
  pure val start_retry_writes_second_record = { w: v58, bk: v25, qp: v26, now: 0, act: v59, gh: v60 }
  pure val start_conflict_writes_back_and_refuses = { w: v69, bk: v25, qp: v26, now: 0, act: v70, gh: v71 }
}

module mark_protocol_i1 {
  import mark_copy as M from "./mark_copy"
  import mark_starts_i1 as S
  action init = any {
    M::init,
    M::loadState(S::start_copy_batch_without_owner_key.w, S::start_copy_batch_without_owner_key.bk, S::start_copy_batch_without_owner_key.qp, S::start_copy_batch_without_owner_key.now, S::start_copy_batch_without_owner_key.act, S::start_copy_batch_without_owner_key.gh, M::PLANTED_FAULT),
    M::loadState(S::start_record_put_without_cas.w, S::start_record_put_without_cas.bk, S::start_record_put_without_cas.qp, S::start_record_put_without_cas.now, S::start_record_put_without_cas.act, S::start_record_put_without_cas.gh, M::PLANTED_FAULT),
    M::loadState(S::start_copy_batch_without_owner_key_after_restore.w, S::start_copy_batch_without_owner_key_after_restore.bk, S::start_copy_batch_without_owner_key_after_restore.qp, S::start_copy_batch_without_owner_key_after_restore.now, S::start_copy_batch_without_owner_key_after_restore.act, S::start_copy_batch_without_owner_key_after_restore.gh, M::PLANTED_FAULT),
    M::loadState(S::start_retry_writes_second_record.w, S::start_retry_writes_second_record.bk, S::start_retry_writes_second_record.qp, S::start_retry_writes_second_record.now, S::start_retry_writes_second_record.act, S::start_retry_writes_second_record.gh, M::PLANTED_FAULT),
    M::loadState(S::start_conflict_writes_back_and_refuses.w, S::start_conflict_writes_back_and_refuses.bk, S::start_conflict_writes_back_and_refuses.qp, S::start_conflict_writes_back_and_refuses.now, S::start_conflict_writes_back_and_refuses.act, S::start_conflict_writes_back_and_refuses.gh, M::PLANTED_FAULT)
  }
  action step = M::step
  val versionRises = M::versionRises
  val noDeposedCopy = M::noDeposedCopy
  val retryAppliesOnce = M::retryAppliesOnce
  val conflictIsReread = M::conflictIsReread
}

module mark_faults_i1 {
  import mark_copy as M from "./mark_copy"
  import mark_starts_i1 as S
  action init = any {
    M::loadState(S::start_copy_batch_without_owner_key.w, S::start_copy_batch_without_owner_key.bk, S::start_copy_batch_without_owner_key.qp, S::start_copy_batch_without_owner_key.now, S::start_copy_batch_without_owner_key.act, S::start_copy_batch_without_owner_key.gh, "copy-batch-without-owner-key"),
    M::loadState(S::start_record_put_without_cas.w, S::start_record_put_without_cas.bk, S::start_record_put_without_cas.qp, S::start_record_put_without_cas.now, S::start_record_put_without_cas.act, S::start_record_put_without_cas.gh, "record-put-without-cas"),
    M::loadState(S::start_copy_batch_without_owner_key_after_restore.w, S::start_copy_batch_without_owner_key_after_restore.bk, S::start_copy_batch_without_owner_key_after_restore.qp, S::start_copy_batch_without_owner_key_after_restore.now, S::start_copy_batch_without_owner_key_after_restore.act, S::start_copy_batch_without_owner_key_after_restore.gh, "copy-batch-without-owner-key-after-restore"),
    M::loadState(S::start_retry_writes_second_record.w, S::start_retry_writes_second_record.bk, S::start_retry_writes_second_record.qp, S::start_retry_writes_second_record.now, S::start_retry_writes_second_record.act, S::start_retry_writes_second_record.gh, "retry-writes-second-record"),
    M::loadState(S::start_conflict_writes_back_and_refuses.w, S::start_conflict_writes_back_and_refuses.bk, S::start_conflict_writes_back_and_refuses.qp, S::start_conflict_writes_back_and_refuses.now, S::start_conflict_writes_back_and_refuses.act, S::start_conflict_writes_back_and_refuses.gh, "conflict-writes-back-and-refuses")
  }
  action step = any { M::step }
  val caught_copy_batch_without_owner_key = M::faultIs("copy-batch-without-owner-key") and not(M::noDeposedCopy)
  val caught_record_put_without_cas = M::faultIs("record-put-without-cas") and not(M::versionRises)
  val caught_copy_batch_without_owner_key_after_restore = M::faultIs("copy-batch-without-owner-key-after-restore") and not(M::noDeposedCopy)
  val caught_retry_writes_second_record = M::faultIs("retry-writes-second-record") and not(M::retryAppliesOnce)
  val caught_conflict_writes_back_and_refuses = M::faultIs("conflict-writes-back-and-refuses") and not(M::conflictIsReread)
}

