// The safety properties of the role lease, each a pure definition over a state that its caller passes:
// every lease variable as one value, and beside it what a formula reads of today's claims. It imports
// only the modules of the state, so a model that composes other steps checks the same properties.
module lease_safety {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"

  pure val RECEIPT_ACTIONS = Set("receipt", "staleReceipt", "completeAttempt", "cancelReceipt", "scanPage")
  pure val GAP_KINDS = Set("expired", "lost")
  pure val LOST_MARKERS = Set("bound", "loss")
  pure val NOTICE_KINDS = Set("expired", "lost", "refused")

  pure def stateOf(at: Now, p: str): Project = at.lease.projects.get(p)
  pure def owedOn(at: Now, pub: int): bool = at.bucket.records.keys().contains(pub) and at.bucket.records.get(pub).owed
  pure def attemptsOn(at: Now, pub: int): Set[Attempt] = at.world.attempts.keys().map(x => at.world.attempts.get(x)).filter(a => a.pub == pub)

  // The epoch pairs the lease grants rise strictly, after a lossy recovery too, and while a
  // replica serves, the Active lease carries the latest of them.
  pure def leaseEpochNeverRepeatsOrFalls(at: Now): bool = {
    val ps = at.ledger.pairs
    all {
      ps.indices().forall(i => i == 0 or pairBelow(ps[i - 1], ps[i])),
      (at.replicas.serving and at.lease.state == "active" and ps.length() > 0) implies at.lease.pair == ps[ps.length() - 1],
    }
  }

  // The Active lease's pair is above every legacy epoch of the role.
  pure def firstLeaseExceedsLegacy(at: Now, legacyEpochs: str -> List[int]): bool = at.lease.state == "active" implies pairBelow(legacyPair(lastGiven(legacyEpochs.get(LEASE_ROLE))), at.lease.pair)

  // The listener's legacy path and the lease never both serve the role.
  pure def oneServingSide(at: Now): bool = not(at.lease.state == "active" and at.world.listener == "open")

  // Only the current holder at the current pair moves a handled position.
  pure def formerHolderNeverMovesProgress(at: Now): bool =
    (RECEIPT_ACTIONS.contains(at.outcome.name) and at.outcome.after > at.outcome.before) implies (at.outcome.who == at.outcome.holder and at.outcome.pair == at.outcome.leasePair)

  // A receipt moves only a position of a project that the holder's token sees.
  pure def progressOnlyForSeenProjects(at: Now): bool =
    (RECEIPT_ACTIONS.contains(at.outcome.name) and at.outcome.after > at.outcome.before) implies (SEES.keys().contains(at.outcome.who) and SEES.get(at.outcome.who).contains(at.outcome.project))

  // Each publication gets one decision: a handled receipt, a cancellation, an expiry, a loss or a
  // refusal.
  pure def oneDecisionPerMessage(at: Now): bool = liveDecisions(at.ledger).forall(d => liveDecisions(at.ledger).forall(e => e.pub != d.pub or e == d))

  // Each expiry, loss and refusal reaches its sender: its notice is stored, its slot still holds
  // it, or its admission record owes it.
  pure def everyDecisionReachesSender(at: Now): bool = liveDecisions(at.ledger).forall(d => NOTICE_KINDS.contains(d.kind) implies (
    at.mailbox.notices.exists(n => n.pub == d.pub and n.nonce == d.nonce)
      or PROJECTS.exists(p => stateOf(at, p).slot.pub == d.pub and stateOf(at, p).slot.nonce == d.nonce)
      or owedOn(at, d.pub)
  ))

  // A send whose decision reached its sender is never decided again another way, and gets no second
  // notice, also after a recovery that lost the decision from the lease bucket.
  pure def toldDecisionNeverMadeAgain(at: Now): bool = at.bucket.records.keys().forall(pub => {
    val told = noticesOf(at.mailbox, pub, at.bucket.records.get(pub).original)
    told.size() <= 1 and liveDecisions(at.ledger).forall(d => d.pub != pub or told.forall(n => n.reason == d.kind))
  })

  // Every write answered to its caller is in the generation whose serving stamp a replica serves
  // under.
  pure def answeredWritesSurvive(at: Now): bool = at.replicas.serving implies at.ledger.answered.forall(w => keysOf(at.bucket, at.bucket.stamp.gen).writes.contains(w))

  // A write applied to the current generation's lease key comes from an attempt of that generation.
  pure def staleWritesMissCurrentGeneration(at: Now): bool =
    (at.outcome.name == "attemptWrite" and at.outcome.result == "current") implies at.outcome.generation == at.world.object.generation

  // A replica serves only under the serving stamp of a generation whose complete key the bucket
  // holds, and whose lease key it holds while an older generation still holds one.
  pure def servesOnlyACompleteGeneration(at: Now): bool = at.replicas.serving implies {
    val g = at.bucket.stamp.gen
    all {
      at.bucket.stamp.kind == "serving",
      keysOf(at.bucket, g).complete,
      keysOf(at.bucket, g).lease or not(keyGenerations(at.bucket).exists(k => k < g and at.bucket.generations.get(k).lease)),
    }
  }

  // Every copy at or below its project's handled position is decided.
  pure def noCreditPastUndecidedCopy(at: Now): bool = PROJECTS.forall(p => dataOf(at.mailbox, p).forall(s =>
    s <= stateOf(at, p).handled implies decidedPub(at.ledger, at.mailbox.entries.get(s).pub)
  ))

  // Every copy at or below its project's expiry floor is decided.
  pure def noExpiryPastUndecidedCopy(at: Now): bool = PROJECTS.forall(p => dataOf(at.mailbox, p).forall(s =>
    s <= stateOf(at, p).floor implies decidedPub(at.ledger, at.mailbox.entries.get(s).pub)
  ))

  // Only receipts and a refusal's second compare-and-set raise a handled position.
  pure def handledRisesOnlyByReceipt(at: Now): bool =
    at.outcome.after > at.outcome.before implies RECEIPT_ACTIONS.union(Set("refusalMove")).contains(at.outcome.name)

  // A settled expiry or loss above its project's handled position, whose decision owes nothing,
  // keeps durable recipient evidence: a stored marker or the descriptor that covers it. A settled loss
  // whose record names no marker needs one too.
  pure def gapsKeepDurableEvidence(at: Now): bool = at.replicas.recovering or liveDecisions(at.ledger).forall(d => not(GAP_KINDS.contains(d.kind)) or {
    val held = at.mailbox.entries.keys().filter(s => at.mailbox.entries.get(s).pub == d.pub and at.mailbox.entries.get(s).project == d.project)
    val pr = stateOf(at, d.project)
    val unplaced = d.kind == "lost" and at.bucket.records.keys().contains(d.pub) and at.bucket.records.get(d.pub).seq == 0
    val needed = pr.slot.pub != d.pub and not(owedOn(at, d.pub)) and (unplaced or held.exists(s => s > pr.handled))
    needed implies held.exists(s => (at.mailbox.entries.get(s).present and at.mailbox.entries.get(s).kind != "data") or covers(pr.range, s))
  })

  // Every copy above its project's handled position and outside its descriptor stays stored.
  pure def protectedOriginalsKept(at: Now): bool = PROJECTS.forall(p => dataOf(at.mailbox, p).forall(s =>
    (s > stateOf(at, p).handled and not(covers(stateOf(at, p).range, s))) implies at.mailbox.entries.get(s).present
  ))

  // A loss marker's GapDigest uses its own sequence in the current history.
  pure def lossMarkersUseCurrentCoordinates(at: Now): bool = at.mailbox.entries.keys().forall(s => LOST_MARKERS.contains(at.mailbox.entries.get(s).kind) implies at.mailbox.entries.get(s).gapSeq == s)

  // An expiry or loss whose copy the current history lacks, and whose marker no handled progress
  // passed, has that marker stored before any mail the history stored after its recovered tail. Only a
  // loss that the old-record rule decided in this history is told behind later mail, since its marker
  // waits for its project's slot.
  pure def gapBeforeLaterMail(at: Now): bool = liveDecisions(at.ledger).forall(d => not(GAP_KINDS.contains(d.kind)) or seqOf(at.mailbox, d.pub) > 0 or
    (at.bucket.records.keys().contains(d.pub) and at.bucket.records.get(d.pub).origin == "old_record" and not(at.ledger.older.contains(d))) or
    (at.bucket.records.keys().contains(d.pub) and at.bucket.records.get(d.pub).seq > 0 and at.bucket.records.get(d.pub).seq <= stateOf(at, d.project).handled) or
    at.mailbox.entries.keys().forall(s => not(isData(at.mailbox, s)) or at.mailbox.entries.get(s).project != d.project or s <= at.mailbox.base or
      at.mailbox.entries.keys().exists(t => t < s and at.mailbox.entries.get(t).kind != "data" and at.mailbox.entries.get(t).pub == d.pub)))

  // A decided copy never reaches the holder as data.
  pure def decidedCopyNeverData(at: Now): bool = not(at.outcome.name == "deliver" and at.outcome.result == "data" and at.outcome.decided)

  // Outside reconciliation, every retained copy has its admission record or its decision.
  pure def everyRetainedCopyHasRecord(at: Now): bool = at.replicas.recovering or at.mailbox.entries.keys().forall(s =>
    not(isData(at.mailbox, s)) or not(at.mailbox.entries.get(s).present) or at.bucket.records.keys().contains(at.mailbox.entries.get(s).pub)
      or decidedPub(at.ledger, at.mailbox.entries.get(s).pub)
  )

  // A host that accepted a descriptor's range identity has received every sequence it covers.
  pure def hostSeesWidenedCoverage(at: Now): bool = PROJECTS.forall(p => {
    val desc = stateOf(at, p).range
    not(desc.through > 0 and at.world.host.ranges.contains(desc.identity)) or
      1.to(MAX_SEQ).forall(s => not(covers(desc, s)) or at.world.host.ranges.exists(r => r.from < s and s <= r.through))
  })

  // No eligible evidence outlives the compaction lag uncompacted.
  pure def retentionStaysBounded(at: Now): bool = at.mailbox.entries.keys().forall(s => {
    val e = at.mailbox.entries.get(s)
    e.age < 3 or not(e.present) or covers(stateOf(at, e.project).range, s)
  })

  // A prefix continuation with no own-project or stream-identity change completes within the
  // pages its prefix spans: one that is still open has a page left.
  pure def continuationCompletesWithinItsPages(at: Now): bool = if (at.replicas.scan.target > 0) at.ledger.pages < at.ledger.span else at.ledger.pages <= at.ledger.span

  // A send answered stored has its copy in the current stream history under the current
  // generation, or the publication's current-history lost marker that stands in for that copy, or a
  // decision, after which its copy may be removed.
  pure def sendAnswerIsStored(at: Now): bool = (Set("publish", "publishDuplicate", "writeIndex", "retrySend").contains(at.outcome.name) and at.outcome.result == "stored") implies all {
    decidedPub(at.ledger, at.outcome.pub) or (hasEntry(at.mailbox, at.outcome.seq) and at.mailbox.entries.get(at.outcome.seq).kind != "marker" and at.mailbox.entries.get(at.outcome.seq).pub == at.outcome.pub),
    at.outcome.generation == at.lease.pair.generation,
  }

  // A refused copy's position passes it only after its dead-letter record is stored.
  pure def refusalPassesOnlyAfterDeadLetter(at: Now): bool = liveDecisions(at.ledger).forall(d => d.kind != "refused" or seqOf(at.mailbox, d.pub) == 0
    or seqOf(at.mailbox, d.pub) > stateOf(at, d.project).handled or at.mailbox.deadLetters.exists(x => x.pub == d.pub))

  // A refused copy earns no delivery credit.
  pure def refusalEarnsNoCredit(at: Now): bool = liveDecisions(at.ledger).forall(d => d.kind != "refused" or not(liveDecisions(at.ledger).exists(e => e.pub == d.pub and e.kind == "handled")))

  // No input claim is authorized for a sequence that committed expiry covers.
  pure def noAuthorityAfterExpiry(at: Now): bool = (Set("inputClaim", "replayClaim").contains(at.outcome.name) and at.outcome.result == "authorized") implies not(at.outcome.covered)

  // A notice that claims known unread names a copy that no native attempt may have admitted and
  // no legacy path showed.
  pure def knownUnreadIsTrue(at: Now): bool = liveDecisions(at.ledger).forall(d => d.readState != "unread" or (
    attemptsOn(at, d.pub).forall(a => a.state == "ended") and not(at.world.exposed.contains(seqOf(at.mailbox, d.pub)))
  ))

  // The handled position, K or a recovery's unknown mark covers every native attempt that may
  // still commit or committed; E covers only the current O's attempt.
  pure def exposureCoversLiveAttempts(at: Now): bool = at.world.attempts.keys().forall(x => {
    val a = at.world.attempts.get(x)
    val pr = stateOf(at, a.project)
    val bound = if (pr.owner.attempt == x) max2(pr.exposed, pr.uncertain) else pr.uncertain
    a.state == "ended" or a.seq <= pr.handled or a.seq <= bound or recordUncertain(at.bucket, a.pub)
  })

  // An authorized cancellation passes a copy only when every attempt on it cannot commit.
  pure def cancellationProvesNoAttempt(at: Now): bool = liveDecisions(at.ledger).forall(d => d.kind != "cancelled" or attemptsOn(at, d.pub).forall(a => a.state == "ended"))

  // No cancelled input is admitted.
  pure def cancelledNeverAdmitted(at: Now): bool = liveDecisions(at.ledger).forall(d => d.kind != "cancelled" or attemptsOn(at, d.pub).forall(a => a.state != "admitted"))

  // An otherwise-valid input claim is authorized, also while an earlier call is paused.
  pure def validClaimAuthorized(at: Now): bool = (at.outcome.name == "inputClaim" and at.outcome.valid) implies at.outcome.result == "authorized"

  // A stored notice carries exactly the classification its decision froze.
  pure def noticeKeepsFrozenReadState(at: Now): bool = at.mailbox.notices.forall(n => at.ledger.decisions.exists(d => d.pub == n.pub and d.nonce == n.nonce and d.readState == n.readState))

  // An absent or Activating lease grants no holder and no epoch.
  pure def activationGrantsNothingUntilCommit(at: Now): bool = at.lease.state != "active" implies (at.lease.holder == "" and at.lease.pair == NO_PAIR)

  // The forward record counts each legacy-form forward that is still open, once, and its barrier is
  // the last reading at which another writer's copy that settled one was seen. A prefixed forward
  // changes neither.
  pure def forwardRecordIsExact(at: Now): bool = all {
    at.forward.count == at.forward.sends.keys().filter(pub => at.forward.sends.get(pub).form == "legacy" and at.forward.sends.get(pub).state == "accepting").size(),
    at.forward.barrier == maxOf(at.forward.observed.filter(o => at.forward.sends.get(o.pub).form == "legacy" and at.forward.sends.get(o.pub).state == "stored").map(o => o.at)),
  }
}
