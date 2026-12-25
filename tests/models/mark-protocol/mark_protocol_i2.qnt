module mark_starts_i2 {
  import mark_copy.* from "./mark_copy"
  pure val v0: Context = { g: 1, s: "S", seq: 1 }
  pure val v1: Context = { g: 1, s: "T", seq: 1 }
  pure val v2: EndKey = { ans: -1, at: 0, g: 0, has: false, kind: "", n: 0 }
  pure val v3: Ends = { id: 1, op: Map("S" -> v2, "T" -> v2), own: Map("S" -> v2, "T" -> v2) }
  pure val v4: Flow = { checkpoint: 1, copy: 0, elapsed: 0, outcome: "refused", source: 1, takeover: 0 }
  pure val v5: Held = { endAt: 0, g: 0, has: false, kind: "", n: 0, snapshot: Set(), ver: 0 }
  pure val v6: Pend = { g: 0, has: false, n: 0, op: "" }
  pure val v7: Prior = { delAt: 0, g: 0, n: 0, term: 0, tomb: false, ver: 0 }
  pure val v8: Copy = { delAt: 0, endAt: 0, ended: false, g: 1, hasPrior: true, heldEnd: v5, key: "live", kind: "", n: 1, pend: v6, prior: v7, priorEnds: Set(), rev: 1, snapshot: Set(), term: 100, ver: 1 }
  pure val v9: Copy = { delAt: 0, endAt: 0, ended: false, g: 0, hasPrior: false, heldEnd: v5, key: "none", kind: "", n: 0, pend: v6, prior: v7, priorEnds: Set(), rev: 0, snapshot: Set(), term: 0, ver: 0 }
  pure val v10: Fan = { copies: Map("S" -> v8, "T" -> v9), cp: 0, ctr: 0, endsSeen: 1, id: 1, midSeen: 1, okRev: 2, prev: Map("S" -> v9, "T" -> v9), recFid: 1, recMid: 1, seq: 2 }
  pure val v11: Copy = { delAt: 0, endAt: 0, ended: false, g: 1, hasPrior: true, heldEnd: v5, key: "live", kind: "", n: 1, pend: v6, prior: v7, priorEnds: Set(), rev: 0, snapshot: Set(), term: 100, ver: 1 }
  pure val v12: MarkRec = { endAt: 0, ended: false, g: 1, has: true, kind: "", n: 1, priorEnds: Set(), rev: 0, snapshot: Set(), term: 100, ver: 1, writeId: 0 }
  pure val v13: Work = { copy: v11, copyRev: 1, has: true, key: "", mg: 0, mn: 0, msg: true, op: "create", rec: v12, recRev: 0, s: "S", step: "wb", wb: v9 }
  pure val v14: FanOut = { listed: true, okRev: 2, pendv: Map("S" -> v6, "T" -> v6), recon: "", settled: Set(), term: 100, up: true, work: v13 }
  pure val v15: Head = { g: 1, live: true }
  pure val v16: MarkRec = { endAt: 0, ended: false, g: 0, has: false, kind: "", n: 0, priorEnds: Set(), rev: 0, snapshot: Set(), term: 0, ver: 0, writeId: 0 }
  pure val v17: Marks = { fidMid: 1, fidSeen: 1, id: 1, prev: Map("S" -> v16, "T" -> v16), recs: Map("S" -> v16, "T" -> v16), seq: 0 }
  pure val v18: Own = { endKind: "", g: 1, held: true, intent: "mark", n: 1, phase: "suspending", wake: false }
  pure val v19: Own = { endKind: "", g: 1, held: false, intent: "", n: 0, phase: "run", wake: false }
  pure val v20: Claim = { g: 0, has: false, n: 0 }
  pure val v21: RS = { claims: Map("S" -> v20, "T" -> v20), seenEnd: Map("S" -> v20, "T" -> v20) }
  pure val v22: Msg = { at: 0, g: 1, n: 1, s: "S" }
  pure val v23: World = { contexts: Set(v0, v1), en: v3, endWrites: Set(), flights: Set(), flow: v4, fn: v10, fo: v14, heads: Map("S" -> v15, "T" -> v15), ids: 1, lane: Set(), mk: v17, mkFull: true, moved: Set(), nextAns: 1, ow: Map("S" -> v18, "T" -> v19), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v21, stream: List(v22) }
  pure val v24: Fan = { copies: Map("S" -> v9, "T" -> v9), cp: 0, ctr: 0, endsSeen: 1, id: 1, midSeen: 1, okRev: 0, prev: Map("S" -> v9, "T" -> v9), recFid: 1, recMid: 1, seq: 0 }
  pure val v25: Backup = { at: 0, en: v3, fn: v24, has: false, mk: v17, order: 0 }
  pure val v26: QP = { fn: v24, hasFn: false, hasMk: false, mk: v17 }
  pure val v27: Act = { n: 1, name: "fanRefusedFull", s: "S", why: "create" }
  pure val v28: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v9, "T" -> v9), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set(), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 5, paths: Set(), priorDropped: false, realEnded: Map("S" -> Set(), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val v29: Context = { g: 2, s: "S", seq: 2 }
  pure val v30: EndKey = { ans: 0, at: 0, g: 1, has: true, kind: "a", n: 1 }
  pure val v31: Ends = { id: 1, op: Map("S" -> v2, "T" -> v2), own: Map("S" -> v30, "T" -> v2) }
  pure val v32: Flow = { checkpoint: 2, copy: 0, elapsed: 0, outcome: "stored", source: 2, takeover: 0 }
  pure val v33: EndSnapshot = { g: 1, kind: "a", n: 1, s: "S", snapshot: Set(v0) }
  pure val v34: Copy = { delAt: 0, endAt: 0, ended: false, g: 2, hasPrior: false, heldEnd: v5, key: "live", kind: "", n: 1, pend: v6, prior: v7, priorEnds: Set(v33), rev: 5, snapshot: Set(), term: 100, ver: 3 }
  pure val v35: Copy = { delAt: 0, endAt: 0, ended: true, g: 1, hasPrior: false, heldEnd: v5, key: "live", kind: "a", n: 1, pend: v6, prior: v7, priorEnds: Set(), rev: 3, snapshot: Set(v0), term: 100, ver: 2 }
  pure val v36: Fan = { copies: Map("S" -> v34, "T" -> v9), cp: 2, ctr: 0, endsSeen: 1, id: 1, midSeen: 1, okRev: 6, prev: Map("S" -> v35, "T" -> v9), recFid: 1, recMid: 1, seq: 6 }
  pure val v37: Work = { copy: v9, copyRev: 0, has: false, key: "", mg: 0, mn: 0, msg: false, op: "", rec: v16, recRev: 0, s: "", step: "", wb: v9 }
  pure val v38: FanOut = { listed: true, okRev: 6, pendv: Map("S" -> v6, "T" -> v6), recon: "", settled: Set(), term: 100, up: true, work: v37 }
  pure val v39: Head = { g: 2, live: true }
  pure val v40: MarkRec = { endAt: 0, ended: true, g: 1, has: true, kind: "a", n: 1, priorEnds: Set(), rev: 2, snapshot: Set(v0), term: 100, ver: 2, writeId: 22 }
  pure val v41: MarkRec = { endAt: 0, ended: false, g: 2, has: true, kind: "", n: 1, priorEnds: Set(v33), rev: 3, snapshot: Set(), term: 100, ver: 3, writeId: 42 }
  pure val v42: Marks = { fidMid: 1, fidSeen: 1, id: 1, prev: Map("S" -> v40, "T" -> v16), recs: Map("S" -> v41, "T" -> v16), seq: 3 }
  pure val v43: Own = { endKind: "", g: 2, held: false, intent: "mark", n: 1, phase: "suspended", wake: false }
  pure val v44: Claim = { g: 2, has: true, n: 0 }
  pure val v45: Claim = { g: 1, has: true, n: 1 }
  pure val v46: RS = { claims: Map("S" -> v44, "T" -> v20), seenEnd: Map("S" -> v45, "T" -> v20) }
  pure val v47: Msg = { at: 0, g: 2, n: 1, s: "S" }
  pure val v48: World = { contexts: Set(v0, v1, v29), en: v31, endWrites: Set(), flights: Set(), flow: v32, fn: v36, fo: v38, heads: Map("S" -> v39, "T" -> v15), ids: 1, lane: Set(), mk: v42, mkFull: false, moved: Set(), nextAns: 4, ow: Map("S" -> v43, "T" -> v19), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v46, stream: List(v22, v47) }
  pure val v49: Act = { n: 1, name: "ownerHears", s: "S", why: "applied" }
  pure val v50: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v9, "T" -> v9), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set(), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 23, paths: Set("claimsReleased", "endApplied"), priorDropped: false, realEnded: Map("S" -> Set((1, 1)), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val v51: EndKey = { ans: 0, at: 0, g: 1, has: true, kind: "b", n: 1 }
  pure val v52: Ends = { id: 1, op: Map("S" -> v2, "T" -> v2), own: Map("S" -> v51, "T" -> v2) }
  pure val v53: EndSnapshot = { g: 1, kind: "b", n: 1, s: "S", snapshot: Set(v0) }
  pure val v54: Copy = { delAt: 0, endAt: 0, ended: false, g: 2, hasPrior: false, heldEnd: v5, key: "live", kind: "", n: 1, pend: v6, prior: v7, priorEnds: Set(v53), rev: 5, snapshot: Set(), term: 100, ver: 3 }
  pure val v55: Copy = { delAt: 0, endAt: 0, ended: true, g: 1, hasPrior: false, heldEnd: v5, key: "live", kind: "b", n: 1, pend: v6, prior: v7, priorEnds: Set(), rev: 3, snapshot: Set(v0), term: 100, ver: 2 }
  pure val v56: Fan = { copies: Map("S" -> v54, "T" -> v9), cp: 2, ctr: 0, endsSeen: 1, id: 1, midSeen: 1, okRev: 6, prev: Map("S" -> v55, "T" -> v9), recFid: 1, recMid: 1, seq: 6 }
  pure val v57: MarkRec = { endAt: 0, ended: true, g: 1, has: true, kind: "b", n: 1, priorEnds: Set(), rev: 2, snapshot: Set(v0), term: 100, ver: 2, writeId: 20 }
  pure val v58: MarkRec = { endAt: 0, ended: false, g: 2, has: true, kind: "", n: 1, priorEnds: Set(v53), rev: 3, snapshot: Set(), term: 100, ver: 3, writeId: 34 }
  pure val v59: Marks = { fidMid: 1, fidSeen: 1, id: 1, prev: Map("S" -> v57, "T" -> v16), recs: Map("S" -> v58, "T" -> v16), seq: 3 }
  pure val v60: World = { contexts: Set(v0, v1, v29), en: v52, endWrites: Set(), flights: Set(), flow: v32, fn: v56, fo: v38, heads: Map("S" -> v39, "T" -> v15), ids: 1, lane: Set(), mk: v59, mkFull: false, moved: Set(), nextAns: 4, ow: Map("S" -> v43, "T" -> v19), retireAtArrival: Set(), retireDone: Set(), retiredContexts: Set(), retiring: Set(), rs: v21, stream: List(v22, v47) }
  pure val v61: Ghost = { acrossRestore: Set(), allowedCopy: Map("S" -> v9, "T" -> v9), allowedId: Map("S" -> 0, "T" -> 0), allowedRetire: Map("S" -> 0, "T" -> 0), appliedAfterAbandon: false, appliedNoHead: false, conflictWriteBack: false, copyBlocked: false, copyLost: Set(), deleted: Map("S" -> Set(), "T" -> Set()), deposedCopy: false, endedUntrue: false, fault: "none", mEndWithHead: false, order: 19, paths: Set("endApplied"), priorDropped: false, realEnded: Map("S" -> Set((1, 1)), "T" -> Set()), recordBeforeKey: false, refused: Set(), refusedExempt: Set(), refusedForward: false, releasedWhileStanding: false, replayChanged: false, replayRetiredNew: false, retireOrder: Map("S" -> 0, "T" -> 0), retryRewrote: false, takeoverBlocked: false, versionLowered: false }
  pure val start_writeback_tombstone_of_refused_create = { w: v23, bk: v25, qp: v26, now: 0, act: v27, gh: v28 }
  pure val start_claims_end_by_n_alone = { w: v48, bk: v25, qp: v26, now: 0, act: v49, gh: v50 }
  pure val start_replay_retires_new_binding = { w: v60, bk: v25, qp: v26, now: 0, act: v49, gh: v61 }
  pure val start_replay_rewrites_record = { w: v60, bk: v25, qp: v26, now: 0, act: v49, gh: v61 }
}

module mark_protocol_i2 {
  import mark_copy as M from "./mark_copy"
  import mark_starts_i2 as S
  action init = any {
    M::init,
    M::loadState(S::start_writeback_tombstone_of_refused_create.w, S::start_writeback_tombstone_of_refused_create.bk, S::start_writeback_tombstone_of_refused_create.qp, S::start_writeback_tombstone_of_refused_create.now, S::start_writeback_tombstone_of_refused_create.act, S::start_writeback_tombstone_of_refused_create.gh, M::PLANTED_FAULT),
    M::loadState(S::start_claims_end_by_n_alone.w, S::start_claims_end_by_n_alone.bk, S::start_claims_end_by_n_alone.qp, S::start_claims_end_by_n_alone.now, S::start_claims_end_by_n_alone.act, S::start_claims_end_by_n_alone.gh, M::PLANTED_FAULT),
    M::loadState(S::start_replay_retires_new_binding.w, S::start_replay_retires_new_binding.bk, S::start_replay_retires_new_binding.qp, S::start_replay_retires_new_binding.now, S::start_replay_retires_new_binding.act, S::start_replay_retires_new_binding.gh, M::PLANTED_FAULT),
    M::loadState(S::start_replay_rewrites_record.w, S::start_replay_rewrites_record.bk, S::start_replay_rewrites_record.qp, S::start_replay_rewrites_record.now, S::start_replay_rewrites_record.act, S::start_replay_rewrites_record.gh, M::PLANTED_FAULT)
  }
  action step = M::step
  val endedIsTrue = M::endedIsTrue
  val clearedEndHolds = M::clearedEndHolds
  val claimsKeptWhileStanding = M::claimsKeptWhileStanding
  val recordAfterKey = M::recordAfterKey
  val endReplayIsIdempotent = M::endReplayIsIdempotent
}

module mark_faults_i2 {
  import mark_copy as M from "./mark_copy"
  import mark_starts_i2 as S
  action init = any {
    M::loadState(S::start_writeback_tombstone_of_refused_create.w, S::start_writeback_tombstone_of_refused_create.bk, S::start_writeback_tombstone_of_refused_create.qp, S::start_writeback_tombstone_of_refused_create.now, S::start_writeback_tombstone_of_refused_create.act, S::start_writeback_tombstone_of_refused_create.gh, "writeback-tombstone-of-refused-create"),
    M::loadState(S::start_claims_end_by_n_alone.w, S::start_claims_end_by_n_alone.bk, S::start_claims_end_by_n_alone.qp, S::start_claims_end_by_n_alone.now, S::start_claims_end_by_n_alone.act, S::start_claims_end_by_n_alone.gh, "claims-end-by-n-alone"),
    M::loadState(S::start_replay_retires_new_binding.w, S::start_replay_retires_new_binding.bk, S::start_replay_retires_new_binding.qp, S::start_replay_retires_new_binding.now, S::start_replay_retires_new_binding.act, S::start_replay_retires_new_binding.gh, "replay-retires-new-binding"),
    M::loadState(S::start_replay_rewrites_record.w, S::start_replay_rewrites_record.bk, S::start_replay_rewrites_record.qp, S::start_replay_rewrites_record.now, S::start_replay_rewrites_record.act, S::start_replay_rewrites_record.gh, "replay-rewrites-record")
  }
  action step = any { M::step }
  val caught_writeback_tombstone_of_refused_create = M::faultIs("writeback-tombstone-of-refused-create") and not(M::endedIsTrue)
  val caught_claims_end_by_n_alone = M::faultIs("claims-end-by-n-alone") and not(M::claimsKeptWhileStanding)
  val caught_replay_retires_new_binding = M::faultIs("replay-retires-new-binding") and not(M::endReplayIsIdempotent)
  val caught_replay_rewrites_record = M::faultIs("replay-rewrites-record") and not(M::endReplayIsIdempotent)
}

