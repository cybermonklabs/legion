// The intake processor's handling of a delivery and of a verify request (R22 of
// dispatch://INFRA-8421). README.md says what the model covers and what it leaves out.
module processor {
  // The deliveries GitHub sends, each named by its sender's id (X-GitHub-Delivery).
  const DELIVERIES: Set[str]
  // How often the processor may be killed, and how many settlement episodes the listener may ask
  // a read of the head in.
  const MAX_CRASHES: int
  const MAX_EPISODES: int

  // Each delivery maps to two envelopes of the GitHub lane, which the processor publishes in
  // order, and to one publication of the CI lane.
  pure val ENVELOPES = 2

  // Where the handling of a delivery the processor holds is: not in hand; its first envelope
  // stored and its second next; its envelopes done, each stored or one refused for good, and its
  // CI-lane publication next; its CI-lane publication published, copied or counted, any held
  // record written, and its acknowledgement next.
  pure val IDLE = 0
  pure val SECOND = 1
  pure val LANE = 2
  pure val ACK = 3

  type Delivery = {
    // "none", "unanswered" (a receiver killed after the delivery stream's acknowledgement stored
    // it and gave no answer) or "answered" (a 2xx).
    receipt: str,
    // The delivery stream holds it, unacknowledged: its durable gives it to the processor.
    stored: bool,
    stage: int,
    // The handling in hand met an envelope NATS refused for good.
    refused: bool,
    // How many of its envelopes ENVOY_NOTIFICATIONS holds. Each is published under the
    // publication id of its sender's id and its topic, so the stream holds each once within its
    // 72-hour duplicate window, however often the delivery is processed.
    notified: int,
    // ENVOY_CI_EVENTS holds its CI-lane publication.
    ci: bool,
    // The held bucket holds its record (R7), which keeps its envelopes owed.
    held: bool,
    // The CI lane counted its publication as a gap and logged it with its sender's id (R20).
    gap: bool,
    // The processor acknowledged it while a copy of it was in ENVOY_INTAKE_CI_PENDING.
    ackedOnCopy: bool,
  }

  // The verify request of one head, as the processor's reads answer it (R10): its status
  // ("none", "pending", "answered" or "retired": deleted without an answer), the settlement
  // episode the listener asked it in, which is its fence (the claim it names), its pull request
  // ("openAtHead", "openAtOther" or "closed"), the check suite GitHub runs on the head
  // ("running" or "completed"), and the episode under which an authoritative read of its pull
  // request found it closed or open at another commit (-1 for none).
  type Request = { status: str, episode: int, pull: str, suite: str, evidence: int }

  var deliveries: str -> Delivery
  // The copies ENVOY_INTAKE_CI_PENDING holds, oldest first, each naming its delivery.
  var pending: List[str]
  // The CI lane: "working", "failed" (the pending durable probes at its pace) or "draining" (a
  // probe published, and the copies publish one after another).
  var lane: str
  var crashes: int
  var request: Request

  def inPending(d: str): bool = pending.indices().exists(i => pending[i] == d)

  action deliveryInit = all {
    deliveries' = DELIVERIES.mapBy(_ => {
      receipt: "none", stored: false, stage: IDLE, refused: false, notified: 0,
      ci: false, held: false, gap: false, ackedOnCopy: false,
    }),
    pending' = [],
    lane' = "working",
    crashes' = 0,
  }

  action verifyInit = request' = { status: "none", episode: 0, pull: "openAtHead", suite: "running", evidence: -1 }

  action init = all { deliveryInit, verifyInit }

  // GitHub sends d. The receiver stores it and answers 2xx, or is killed before the delivery
  // stream's acknowledgement or after it, answering nothing. A delivery sent again within the
  // intake stream's duplicate window is answered as a duplicate and stored no second time.
  action receive(d: str): bool = {
    val h = deliveries.get(d)
    all {
      h.receipt != "answered",
      nondet receiveOutcome = Set("answered", "killedBeforeStore", "killedAfterStore").oneOf()
      val storedNow = h.receipt == "none" and receiveOutcome != "killedBeforeStore"
      all {
        receiveOutcome == "answered" or h.receipt == "none",
        deliveries' = deliveries.set(d, h
          .with("receipt", if (receiveOutcome == "answered") "answered" else if (storedNow) "unanswered" else h.receipt)
          .with("stored", h.stored or storedNow)),
        pending' = pending,
        lane' = lane,
        crashes' = crashes,
        request' = request,
      },
    }
  }

  // The processor publishes the next envelope of d, taking d from its durable for the first:
  // ENVOY_NOTIFICATIONS stores it under its publication id, or NATS refuses it for good, which
  // ends the envelopes of this handling.
  action publish(d: str): bool = {
    val h = deliveries.get(d)
    all {
      h.stored,
      h.stage == IDLE or h.stage == SECOND,
      nondet publishOutcome = Set("stored", "refused").oneOf()
      val k = if (h.stage == IDLE) 1 else 2
      val handled = if (publishOutcome == "stored")
          h.with("notified", if (h.notified >= k) h.notified else k).with("stage", if (k < ENVELOPES) SECOND else LANE)
        else h.with("refused", true).with("stage", LANE)
      all {
        deliveries' = deliveries.set(d, handled),
        pending' = pending,
        lane' = lane,
        crashes' = crashes,
        request' = request,
      },
    }
  }

  // d's handling after its CI-lane publication is done: a handling that met a refusal writes the
  // held record before its acknowledgement.
  def laneDone(h: Delivery): Delivery = h.with("stage", ACK).with("held", h.held or h.refused)

  // The CI lane, working, publishes d's CI-lane publication to ENVOY_CI_EVENTS, or fails and
  // copies d into ENVOY_INTAKE_CI_PENDING (R20).
  action laneTry(d: str): bool = {
    val h = deliveries.get(d)
    all {
      h.stage == LANE,
      lane == "working",
      nondet laneOutcome = Set("published", "copied").oneOf()
      all {
        deliveries' = deliveries.set(d, laneDone(h).with("ci", h.ci or laneOutcome == "published")),
        pending' = if (laneOutcome == "copied") pending.append(d) else pending,
        lane' = if (laneOutcome == "copied") "failed" else lane,
        crashes' = crashes,
        request' = request,
      },
    }
  }

  // While the lane fails or drains, the processor copies d into ENVOY_INTAKE_CI_PENDING with no
  // try of the lane.
  action copy(d: str): bool = {
    val h = deliveries.get(d)
    all {
      h.stage == LANE,
      lane != "working",
      deliveries' = deliveries.set(d, laneDone(h)),
      pending' = pending.append(d),
      lane' = lane,
      crashes' = crashes,
      request' = request,
    }
  }

  // The CI lane counts d's CI-lane publication as a gap and logs it with d's sender's id, which
  // ends that publication's obligation: NATS refused the publication for good, or the lane
  // failed, or fails at this try, and the pending stores refused or did not store the copy.
  action countGap(d: str): bool = {
    val h = deliveries.get(d)
    all {
      h.stage == LANE,
      nondet laneFailsNow = Bool.oneOf()
      all {
        deliveries' = deliveries.set(d, laneDone(h).with("gap", true)),
        pending' = pending,
        lane' = if (lane == "working" and laneFailsNow) "failed" else lane,
        crashes' = crashes,
        request' = request,
      },
    }
  }

  // The processor acknowledges d, whose handling is done, and its durable lets it go.
  action ack(d: str): bool = {
    val h = deliveries.get(d)
    all {
      h.stage == ACK,
      deliveries' = deliveries.set(d, h
        .with("stored", false).with("stage", IDLE).with("refused", false)
        .with("ackedOnCopy", h.ackedOnCopy or inPending(d))),
      pending' = pending,
      lane' = lane,
      crashes' = crashes,
      request' = request,
    }
  }

  // The pending durable tries its oldest copy (R20), at the probe's pace where the lane fails:
  // ENVOY_CI_EVENTS stores its publication, and the durable lets the copy go, or the try fails.
  // A published probe drains the copies, and once none is left the lane works again.
  action drain: bool = all {
    pending.length() > 0,
    nondet drainOutcome = Set("published", "failed").oneOf()
    val d = pending.head()
    val rest = pending.tail()
    all {
      deliveries' = if (drainOutcome == "published") deliveries.set(d, deliveries.get(d).with("ci", true)) else deliveries,
      pending' = if (drainOutcome == "published") rest else pending,
      lane' = if (drainOutcome == "failed") "failed"
        else if (rest.length() == 0) "working"
        else if (lane == "failed") "draining"
        else lane,
      crashes' = crashes,
      request' = request,
    }
  }

  // Where every copy of a failed lane was a gap, the lane works again once the probe's pace has
  // passed.
  action restoreLane: bool = all {
    lane == "failed",
    pending.length() == 0,
    deliveries' = deliveries,
    pending' = pending,
    lane' = "working",
    crashes' = crashes,
    request' = request,
  }

  // The processor is killed wherever its handlings are, between the store and the answer, a
  // publish and the acknowledgement, and another starts: each delivery it did not acknowledge
  // comes back from its durable, each copy stays in the pending stream, and the new process's
  // lane works.
  action crash: bool = all {
    crashes < MAX_CRASHES,
    deliveries' = DELIVERIES.mapBy(d => deliveries.get(d).with("stage", IDLE).with("refused", false)),
    pending' = pending,
    lane' = "working",
    crashes' = crashes + 1,
    request' = request,
  }

  action deliveriesUnchanged = all {
    deliveries' = deliveries,
    pending' = pending,
    lane' = lane,
    crashes' = crashes,
  }

  // The listener asks a read of the head in a new settlement episode, under a claim of its own,
  // which is the request's fence.
  action ask: bool = all {
    request.episode < MAX_EPISODES,
    request' = request.with("status", "pending").with("episode", request.episode + 1),
    deliveriesUnchanged,
  }

  // While a request waits, the head's pull request is closed, moves to another commit, or comes
  // back to the head.
  action prMoves: bool = all {
    request.status == "pending",
    nondet pullState = Set("openAtHead", "openAtOther", "closed").oneOf()
    all {
      pullState != request.pull,
      request' = request.with("pull", pullState),
      deliveriesUnchanged,
    },
  }

  // While a request waits, GitHub finishes the check suite it runs on the head.
  action suiteEnds: bool = all {
    request.status == "pending",
    request.suite == "running",
    request' = request.with("suite", "completed"),
    deliveriesUnchanged,
  }

  // A pass of the processor's reads over the pending request: it reads the head whole and
  // answers the request, unless GitHub still runs a check suite of the head. Then it reads the
  // request's own pull request by its number: a read is authoritative only where it is conclusive,
  // a 200 with a matching number, a state and a head. Only where such a read finds the pull
  // request closed or open at another commit, under the request's own fence, does it retire the
  // episode and delete the request unanswered.
  action readVerify: bool = all {
    request.status == "pending",
    nondet conclusive = Bool.oneOf()
    val evidenced = if (conclusive and request.pull != "openAtHead") request.with("evidence", request.episode) else request
    all {
      request' = if (request.suite == "completed") request.with("status", "answered")
        else if (evidenced.evidence == request.episode) evidenced.with("status", "retired")
        else evidenced,
      deliveriesUnchanged,
    },
  }

  action deliveryStep = nondet d = DELIVERIES.oneOf() any {
    receive(d),
    publish(d),
    laneTry(d),
    copy(d),
    countGap(d),
    ack(d),
  }

  action processStep = any { drain, restoreLane, crash }

  action verifyStep = any { ask, prMoves, suiteEnds, readVerify }

  action step = any { deliveryStep, processStep, verifyStep }

  // A publication of d is stored or owed: each envelope is stored or kept owed by the held
  // record (R7), and the CI-lane publication is stored, kept owed by a pending copy (R20), or
  // ended by a counted gap.
  def processed(d: str, h: Delivery): bool = and {
    h.notified == ENVELOPES or h.held,
    h.ci or inPending(d) or h.gap,
  }

  // Each delivery the receiver answered with a 2xx stays in the delivery stream until the
  // processor has stored or kept owed each of its publications, wherever a crash falls: the
  // processor acknowledges it only after each envelope is stored or held, and after its CI-lane
  // publication is stored, copied or counted as a gap. No envelope is stored twice.
  val processedToItsEnd = DELIVERIES.forall(d => {
    val h = deliveries.get(d)
    and {
      h.receipt == "answered" implies (h.stored or processed(d, h)),
      h.notified <= ENVELOPES,
    }
  })

  // No verify request is retired unless an authoritative read found its pull request closed or
  // open at another commit under the request's own fence.
  val retiredOnlyWithEvidence = request.status == "retired" implies request.evidence == request.episode

  val retiredWithEvidence = request.status == "retired" and request.evidence == request.episode

  // Each pending verify request is later answered, or retired only with an authoritative read's
  // evidence.
  temporal answeredOrRetiredLater =
    always(request.status == "pending" implies eventually(request.status == "answered" or retiredWithEvidence))

  // Under the reads' passes and GitHub's suites ending (weak fairness of both), each pending
  // verify request is answered, or retired only with an authoritative read's evidence.
  temporal answeredOrRetired = (weakFair(readVerify, request) and weakFair(suiteEnds, request)) implies answeredOrRetiredLater

  // The processor acknowledged a delivery after a pending copy of it was stored, and the
  // delivery is then processed to its end: each envelope stored, and its copy published.
  val ackAfterPendingCopy = DELIVERIES.exists(d => {
    val h = deliveries.get(d)
    and {
      h.ackedOnCopy,
      not(h.stored),
      h.notified == ENVELOPES,
      h.ci,
      not(inPending(d)),
    }
  })
}

// The model the simulation samples and the Go replay replays: two deliveries, whose handlings
// interleave as the processor's do, beside the head's verify requests.
module intake_processor {
  import processor(DELIVERIES = Set("d1", "d2"), MAX_CRASHES = 2, MAX_EPISODES = 2) as P

  action init = P::init
  action step = P::step

  val processedToItsEnd = P::processedToItsEnd
  val retiredOnlyWithEvidence = P::retiredOnlyWithEvidence
  val ackAfterPendingCopy = P::ackAfterPendingCopy
  temporal answeredOrRetired = P::answeredOrRetired
}

// The model TLC checks: one delivery, and each part alone, chosen at the start. The deliveries
// and the verify requests share no variable, so the states each part reaches alone are the
// states it reaches beside the other, and TLC need not walk their product.
module intake_processor_tlc {
  import processor(DELIVERIES = Set("d1"), MAX_CRASHES = 2, MAX_EPISODES = 2) as P

  var part: str

  action init = all {
    P::init,
    nondet chosen = Set("deliveries", "verify").oneOf()
    part' = chosen,
  }

  action step = all {
    part' = part,
    if (part == "deliveries") any { P::deliveryStep, P::processStep } else P::verifyStep,
  }

  // The reads' pass and the suite's end as steps of this module, which keep its part.
  action readVerify = all { part' = part, P::readVerify }
  action suiteEnds = all { part' = part, P::suiteEnds }

  val processedToItsEnd = P::processedToItsEnd
  val retiredOnlyWithEvidence = P::retiredOnlyWithEvidence
  val ackAfterPendingCopy = P::ackAfterPendingCopy
  temporal answeredOrRetired = (weakFair(readVerify, P::request) and weakFair(suiteEnds, P::request)) implies P::answeredOrRetiredLater
}
