// -*- mode: Bluespec; -*-
// What the scripted runs of module wayA share. Each run passes on the form, and each fault's run fails on its fault's
// copy.
module wayARuns {
  import wayA.* from "./way_a"

  action pushAny = all { wire.exists(w => w.stage == "client"), nondet w = wire.filter(x => x.stage == "client").oneOf() push(w) }
  action storeAny = all { wire.exists(w => w.stage != "client"), nondet w = wire.filter(x => x.stage != "client").oneOf() storeApply(w, true, false, false) }
  action takeAny = all { wire.exists(w => w.stage == "hub"), nondet w = wire.filter(x => x.stage == "hub").oneOf() take(w) }
  action sendAny = all { rd.answers != Set(), nondet x = rd.answers.oneOf() qSend(x) }
  // Fan-out's write of its state after a round: in mode "batch" the batch; in the modes "single" and "single-own" each
  // session's row that is to be written, then m, then the place, single writes in that order. Each one with nothing to
  // write is left out.
  action unchangedAll = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest }
  def owns(r: str): bool = nodes.get(r).role == "owner"
  action rowOr(r: str, s: str): bool = if (owns(r) and nodes.get(r).dirty.contains(s)) writeRow(r, s) else unchangedAll
  action mOr(r: str): bool = if (owns(r) and mPos(nodes.get(r)) > bkt.m) writeM(r) else unchangedAll
  action placeOr(r: str): bool =
    if (owns(r) and (placePos(nodes.get(r)) != bkt.pseq or bkt.plog != log.id)) writePlace(r) else unchangedAll
  action wk(r: str): bool =
    if (MODE == "batch") writeKeys(r) else rowOr(r, "s1").then(rowOr(r, "s2")).then(mOr(r)).then(placeOr(r))
  pure def deliverable(x: Text): bool = (x.src == "read" and x.stage == "first") or (x.src == "live" and x.stage == "queue")
  action deliverAny = all { rd.texts.exists(deliverable), nondet x = rd.texts.filter(deliverable).oneOf() qDeliver(x) }
  action forwardAny = all {
    rd.texts.exists(x => x.src == "live" and x.stage != "queue"),
    nondet x = rd.texts.filter(x => x.src == "live" and x.stage != "queue").oneOf() qForward(x),
  }
  // r1 judges u3, a message of P, for s2 while P is public: s1's record, s2's record, then the message.
  action s2GetsU3 =
    publish("A").then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
  // r1's connection has ended: it opens the next one and reads the identities and the owner key.
  action r1Again = reconnect("r1").then(readIds("r1"))
  // From a closing at r1's first connection, the whole wait, with r1 on a new connection at its end.
  action waitOut = tick(FULL_WAIT).then(r1Again)
  // One more refusal of r2's write for s1, or of r1's, and the read that decides it.
  action again(r: str, s: str): bool = resend(r, s).then(pushAny).then(storeAny).then(check(r, s))

  // The store applies the one write of replica r that a hub server holds or a stream took.
  action storeFrom(r: str): bool = all {
    wire.exists(w => w.rep == r and w.stage != "client"),
    nondet w = wire.filter(x => x.rep == r and x.stage != "client").oneOf() storeApply(w, true, false, false),
  }

  // The latest late copy on fan-out's path: P closes at c = c0; at minute 10 r1 signs in on a hub server whose clock
  // stepped back and reads the list from a leader without a quorum (P public while 120 - c0 < LEADER). It judges u3
  // for s2, pauses, and sends the copy at the last moment of the closing connection; the hub server holds it 395 s.
  action latestCopyAt(c0: int): bool =
    initProfile("lateCopy")
      .then(publish("A"))
      .then(tick(c0)).then(close).then(tick(LIFE - c0))
      .then(reconnectAt("r1", CLOCK)).then(readIds("r1")).then(readList("r1", true))
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pause("r1"))
      .then(tick(LIFE)).then(tick(MIN)).then(tick(CLOSING))
      .then(resume("r1")).then(pushAny)
      .then(tick(1)).then(r1Again)
      .then(tick(STALL)).then(tick(MIN)).then(tick(MIN)).then(tick(6))
  // The same on the read service's send path.
  action latestTextAt(c0: int): bool =
    initProfile("readPause")
      .then(s2GetsU3).then(pushAny).then(storeAny)
      .then(tick(c0)).then(close).then(tick(LIFE - c0))
      .then(qConnectAt(false, CLOCK)).then(qRead(true)).then(qJudge("s2", 1)).then(qPause)
      .then(tick(LIFE)).then(tick(MIN)).then(tick(CLOSING))
      .then(qResume).then(sendAny)
      .then(tick(1)).then(r1Again)
      .then(tick(STALL)).then(tick(MIN)).then(tick(MIN)).then(tick(6))
  // The stale read at c + 15 s, the last 5 s step before 20 s.
  action latestCopy = latestCopyAt(117)
  action latestText = latestTextAt(117)

  // The live push of the copy just stored, held at each hop to its limit: 395 s at the stream's leader, 395 s at the
  // session's server, then QUEUE in its queue for a session that reads slowly; r1 is on a new connection by then.
  action pushHeldToTheEnd = tick(HOLD).then(forwardAny).then(tick(HOLD)).then(forwardAny).then(r1Again).then(tick(QUEUE))

  // s1's and s2's only copies end by age with their message; u6 comes, and r1's write of u6 for s1 is refused naming 0,
  // below r1's number 1.
  action agedOutU6 =
    initProfile("agedOut")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pushAny).then(storeAny)
      .then(rewrite("s1")).then(rewrite("s2"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(wk("r1"))
      .then(expire).then(expire).then(expire).then(expireCopy).then(expireCopy)
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(pushAny).then(storeAny)

  // r1 stores u3 for s1 and pauses before its keys; r2 takes over.
  action copyBeforeKeys =
    initProfile("twoOwners")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny)
      .then(pause("r1")).then(takeover("r2"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))

  // T5: s2 is away; its last list (at 2) ends by its age once the stored place (4) has passed it, while u4 (at 5),
  // which s2 followed when the log stored it, has no copy for s2 yet. r1 pauses, and r2 takes over at place 4: no list
  // of s2 counted there.
  action listEnded =
    initProfile("listEnds")
      .then(publish("B")).then(rewrite("s1")).then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false))
      .then(wk("r1"))
      .then(expire).then(expire)
      .then(pause("r1")).then(takeover("r2"))
      .then(handle("r2", "s2", false)).then(handle("r2", "s1", false))
      .then(wk("r2"))

  // r1 sends u3 for s1 and pauses; r2 takes over and sends u3 for s1 too. r1's late copy lands first, and r2's write is
  // refused naming it. The mailbox stream's leader then changes to a server that has not applied that copy yet.
  action refusedThenLag =
    initProfile("leaderLag")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(pause("r1")).then(takeover("r2"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(pushAny)
      .then(storeFrom("r1")).then(storeFrom("r2"))
      .then(leaderLag)

  // r1 stores u3 for s1 at 1 and pauses before its keys; u4 comes, and s1's copies up to 1 lie in a block whose index
  // cannot be loaded. Upstream NATS refuses r1's write of u4 naming 0; the hub's build refuses it with an error.
  action indexLostU4 =
    initProfile("unloadable")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny)
      .then(loseIndex("s1"))
      .then(publish("B")).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)

  // LiveSecrecy and LateCopySecrecy belong to the privacy part that module wayAWritten replaced.
  val allHold: bool = AtLeastOnce and Order and NoRepeat and NumberCurrent and
    ChainIntact and MailGoesOn and BatchWithoutHole and WalkBackComplete and NoGapForStoredMessage and GapEntryFirst
    and ServiceGapFirst and RecordKeepsGap and GapOnce and GapNotForLoss

  // The reader's order (A4): r1 stores u3 for s1, its answer is lost, and it pauses; r2 takes over (its tail read finds
  // copy 1) and stores u4 at 2, naming 1. Then s1's copies lie in a block whose index cannot be loaded. r1 resumes; its
  // header read cannot load copies 1 and 2, so it sends u3 again on condition 0.
  action resendOverLostIndex =
    initProfile("unloadable")
      .then(publish("B")).then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(all { wire.exists(w => w.stage == "hub"), nondet w = wire.filter(x => x.stage == "hub").oneOf() storeApply(w, false, false, false) })
      .then(pause("r1")).then(takeover("r2"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
      .then(pushAny).then(storeAny)
      .then(loseIndex("s1"))
      .then(resume("r1")).then(resolve("r1", "s1"))
      .then(resend("r1", "s1")).then(pushAny).then(storeAny)

  // T2: r1 copies u3 for both sessions and writes its keys; the mailbox stream then comes back after a lost quorum from
  // a server that has none of those copies, the bucket with it. r1 signs in again and reads the identities.
  action quorumReturn =
    initProfile("mboxRestore")
      .then(takeBackup).then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(pushAny).then(storeAny)
      .then(wk("r1"))
      .then(mboxRestore).then(reconnect("r1")).then(readIds("r1"))

  // u3 cannot be read for a while. r1 stops at it for both sessions; once it can read it, it copies it.
  action badU3 =
    initProfile("badEntry").then(publish("B")).then(unreadable(3))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false))

  // The modes "single" and "single-own" (single writes in both stores): the copy, then the session's row, then m within
  // its three bounds (`mPos`), then the place, each its own write, and a stop between any two. The next owner must find
  // and handle each such state: no copy lost, none stored twice, no place past a copy or a row that is not stored. The
  // runs with "Single" in their names need one of those modes.
  action finish(r: str): bool = rowOr(r, "s1").then(rowOr(r, "s2")).then(mOr(r)).then(placeOr(r))
  // Long enough for the new owner's tail follower to stop, on a new connection: then NumberCurrent applies.
  action settle(r: str): bool = tick(LIFE).then(tick(LIFE)).then(reconnect(r)).then(readIds(r))
  val allDone: bool = allHold and not(takeoverUnderWay) and copiesOf("s1").size() == 1 and copiesOf("s2").size() == 1
    and bkt.pseq == 3 and bkt.keys.get("s1").num == 1 and bkt.keys.get("s2").num == 2
  // r1 has stored u3 for s1 (number 1) and for s2 (number 2), and nothing of its state in envoy_fanout.
  action copiedIn(p: str): bool =
    initProfile(p)
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pushAny).then(storeAny)
  action copied: bool = copiedIn("twoOwners")
  // After a restore of the log the next owner copies again what the restored log holds (the repeat allowed under a
  // new log identity), so runs with a restore check every property but NoRepeat.
  val allButRepeat: bool = AtLeastOnce and Order and NumberCurrent and ChainIntact and MailGoesOn and BatchWithoutHole
    and WalkBackComplete
  action storeLost = all {
    wire.exists(w => w.stage != "client"),
    nondet w = wire.filter(x => x.stage != "client").oneOf() storeApply(w, false, false, false),
  }
  action r2Takes: bool = pause("r1").then(takeover("r2"))
  // r2 skips u3 for s by the copy's message, which its key names.
  action r2Skips(s: str): bool = handle("r2", s, false).then(handle("r2", s, false)).then(handle("r2", s, false))
  // r2 copies u3 for s again under the restored log's identity.
  action r2Copies(s: str): bool =
    handle("r2", s, false).then(handle("r2", s, false)).then(handle("r2", s, false)).then(pushAny).then(storeAny)
  // The same order to the missing-row gap, which names s2's copy (2) as the copy before it. Fault "gap-names-none":
  // it names none, though that copy stands, and ChainIntact breaks.
  action besideCopy: bool =
    copiedIn("singleCases").then(writeRow("r1", "s1")).then(writeM("r1")).then(logRestore(3)).then(reconnect("r2"))
      .then(readIds("r2")).then(takeover("r2")).then(r2Copies("s1"))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(missingRowGap("r2", "s2"))
  // Fault SW4 with a restore of the log (a trace of the simulation): m covers both copies, the log comes back under a
  // new identity, and r2 takes over. Its follower ends with both numbers behind their copies, which name the old
  // identity.
  action restoredAfterM: bool =
    copiedIn("singleCases").then(writeM("r1")).then(logRestore(3)).then(reconnect("r2")).then(readIds("r2"))
      .then(takeover("r2"))
  // r2 copies u4 for s1 (number 3), its follower reads that copy, and r2 writes its state; r1's late row for s1
  // (number 1) comes after it.
  action lateRowAfter: bool =
    copied.then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(publish("B")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(followTail("r2"))
      .then(finish("r2")).then(resume("r1")).then(writeRow("r1", "s1"))
  // r1's copy of u3 for s1 is stored and its answer lost; r1 then copies u3 for s2 (number 2), hears that answer and
  // writes s2's row.
  action unansweredFirstIn(p: str): bool =
    initProfile(p).then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeLost)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pushAny).then(storeAny).then(writeRow("r1", "s2"))
  action unansweredFirst: bool = unansweredFirstIn("singleCases")

  // r1's write of u3 for s1 is at a hub server when r2 takes over (its tail read finds nothing), and lands as a late
  // copy (number 1). r2 copies u3 for s2 (number 2), hears that answer and writes s2's row; its follower has not read
  // the late copy yet.
  action lateCopyAfterTakeoverIn(p: str): bool =
    initProfile(p).then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(r2Takes).then(storeAny)
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(pushAny).then(storeAny).then(writeRow("r2", "s2"))
  action lateCopyAfterTakeover: bool = lateCopyAfterTakeoverIn("singleCases")
  // Fault SW6: m passes the follower's read (2), then a second takeover by r1 after a restore of the log: r1's tail
  // read starts at 3, and s1's number stays behind the late copy, which names the old identity.
  action secondTakeover: bool =
    pause("r2").then(resume("r1")).then(tick(LIFE)).then(reconnect("r1")).then(readIds("r1")).then(takeover("r1"))

  // The ended session: after u3's copies and rows, r1 stores u4 for s1 (number 3), s1 ends and its row is deleted, r1
  // stores u4 for s2 (number 4) and its row; m stays below s1's waiting copy.
  action endedBetween: bool =
    copiedIn("singleCases").then(finish("r1"))
      .then(publish("B")).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(sessionEnds("s1"))
      .then(handle("r1", "s2", false)).then(pushAny).then(storeAny).then(writeRow("r1", "s2")).then(mOr("r1"))
  // r2 skips u4, now number 3, for both sessions by the copies' message, which names number 3, and writes its state.
  action cutSkipped(r: str): bool =
    publish("B").then(skips(r, "s1")).then(skips(r, "s2")).then(wk(r))
  action skips(r: str, s: str): bool = handle(r, s, false).then(handle(r, s, false)).then(handle(r, s, false))
  // r knows no copy for s: its write of u4 is refused, and the copy that the refusal names is u3's, at number 3.
  action finds(r: str, s: str): bool = skips(r, s).then(pushAny).then(storeAny).then(check(r, s))
  // One session ahead of the other (every mode): r1 has stored u3 for s1 alone and written its state, so m (1) covers
  // that copy while the place stays below number 3, since s2 has not had u3. After the loss r2's tail read from 2
  // finds nothing; m's record names u3 at number 3, where the log has no entry, and r2 raises the sign.
  action oneCopiedState: bool =
    initProfile("cutCases").then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny).then(wk("r1")).then(logCut(2)).then(r2Takes)
  // A later copy (every mode): r1 has stored u3 for both sessions and its state, then u4 (number 4) for s1 alone and
  // its state again: m (3) covers u4's copy, the place stays at 3, and m's record moves from u3 to u4. The log loses
  // u4. r2's tail read from 4 finds nothing; the record names number 4, the log ends at 3, and r2 raises the sign.
  action laterCopyState: bool =
    copiedIn("cutCases").then(wk("r1"))
      .then(publish("B")).then(handle("r1", "s1", false)).then(pushAny).then(storeAny).then(wk("r1"))
      .then(logCut(3)).then(r2Takes)
  // The number reused before the takeover (every mode): r1 has stored u3 (number 3) for s1 alone and its state, so m
  // (1) covers that copy, its record names u3 at number 3, and the place stays at 0. The log loses u3, u4 takes number
  // 3, and r1, still the owner, copies u4 for s2 (copy 2) before r2 takes over. r2's tail read from 2 finds that copy,
  // whose message stands at number 3; the record names number 3 with u3's stored time, which is not the time of the
  // message there, and r2 raises the sign.
  action reusedCopyState: bool =
    initProfile("cutCases").then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny).then(wk("r1")).then(logCut(2)).then(publish("B"))
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pushAny).then(storeAny).then(r2Takes)
  // Age (every mode): r1 has stored u3 for both sessions and its state, so m's record names u3 at number 3 and the
  // place has passed it; both lists are written again (4 and 5). The slice stays quiet for 72 hours; the log removes
  // its first three entries by age (first number 4). r2 connects and takes over: the look finds number 3 below the
  // first number, and u3 72 hours old, so no sign may stand.
  action agedState: bool =
    copiedIn("cutCases").then(wk("r1")).then(rewrite("s1")).then(rewrite("s2")).then(tick(MAXAGE))
      .then(ageLog).then(ageLog).then(ageLog)
      .then(reconnect("r2")).then(readIds("r2")).then(takeover("r2"))
  // Two messages at one number (point 2; every mode): r1 stores u3 for s1 (copy 1, number 3) and writes nothing of its
  // state; the log loses u3, u4 takes number 3, and r1 stores u4 for s2 (copy 2). Its next write of m would pass two
  // copies with one number and two stored times: the sign is raised at once, and m stays at 0.
  action twoCopiesState: bool =
    initProfile("cutCases").then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny).then(logCut(2)).then(publish("B"))
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pushAny).then(storeAny)
  // Up to the write of m: the batch, or the rows and then m.
  action toM(r: str): bool =
    if (MODE == "batch") writeKeys(r) else rowOr(r, "s1").then(rowOr(r, "s2")).then(mOr(r))
  // A restore of the log (every mode): r1 has stored u3 for both sessions and its state, so m's record names u3 at
  // number 3 of log 1. The log is restored to number 2 under identity 2. r2 takes over: the record and the copies name
  // the earlier identity, so they count for nothing, and no sign stands.
  action restoredState: bool =
    copiedIn("cutCases").then(wk("r1")).then(logRestore(2)).then(reconnect("r2")).then(readIds("r2"))
      .then(takeover("r2"))

  // Messages that ended by age before the slice read them, with profile "gapCases". These runs start with "gap"; those
  // with "Single" in their names need one of the single modes. r1 reads both sessions' lists (numbers 1 and 2) and
  // writes its place (2).
  action gapStart: bool =
    initProfile("gapCases")
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(wk("r1"))
  action gapMsgs: bool = publish("B").then(publish("B"))
  // The slice cannot write while u3 and u4 come (numbers 3 and 4); 10 minutes later both sessions' lists are written
  // again (5 and 6); 72 hours on, the log removes 1 to 4 by their age (first number 5), and r1 opens a new connection.
  action gapDays: bool =
    tick(LIFE).then(rewrite("s1")).then(rewrite("s2")).then(tick(MAXAGE - 1))
      .then(ageLog).then(ageLog).then(ageLog).then(ageLog).then(r1Again)
  action gapState: bool = gapStart.then(gapMsgs).then(gapDays)
  action pushFrom(r: str): bool = all {
    wire.exists(w => w.rep == r and w.stage == "client"),
    nondet w = wire.filter(x => x.rep == r and x.stage == "client").oneOf() push(w),
  }
  // r handles s's place once, with a write that is stored and answered.
  action written(r: str, s: str): bool = handle(r, s, false).then(pushFrom(r)).then(storeFrom(r))
  // r passes s's lists (5 and 6) and copies u7 (number 7).
  action gapOn(r: str, s: str): bool = handle(r, s, false).then(handle(r, s, false)).then(written(r, s))
  action r2After: bool = pause("r1").then(reconnect("r2")).then(readIds("r2")).then(takeover("r2"))
  // The gap entries for the log's lost numbers (`gapLog` > 0) and the missing-row gaps (`row_lost`, `gapLog` = 0),
  // counted apart. After a stop of more than 71 hours each row's list is that old too, so R2 (2) owes each session a
  // `row_lost` before a new owner's first write of its row, also a session served past the lost numbers: a decided,
  // sometimes needless notice, beside the log's gap.
  def logGapsOf(s: str): Set[Copy] = copiesOf(s).filter(c => c.gapTo > 0 and c.gapLog > 0)
  def rowLostOf(s: str): Set[Copy] = copiesOf(s).filter(c => c.gapTo > 0 and c.gapLog == 0)
  val oneEntryEach: bool = SESSIONS.forall(s => logGapsOf(s).size() == 1)
  val rowLostOnce: bool = SESSIONS.forall(s => rowLostOf(s).size() <= 1)
  // r2, the new owner, writes each session's missing-row gap first.
  action r2RowsLost: bool = missingRowGap("r2", "s1").then(missingRowGap("r2", "s2"))
  // A takeover right after the gap: r1 has stored both entries and nothing of its state, and stops. r2's look takes
  // the tail read's copies, the two entries, which name no log number: no sign. r2 writes each session's missing-row
  // gap; its tail read raises each session's mark to 4, so r2 passes the gap for both without a second entry, then
  // copies u7.
  action gapTakenState: bool = gapState.then(written("r1", "s1")).then(written("r1", "s2")).then(r2After)
  // A server that lost its files leads: r1's place is at 2, whose entry is a few seconds old; the log's first number
  // rises to 5 with no time, and u5 comes at number 5. At s1's turn r1 looks at the entry at its place, below the first
  // number and less than 71 hours old, and raises the sign.
  action lostStartState: bool = gapStart.then(gapMsgs).then(loseStart).then(publish("B")).then(handle("r1", "s1", false))
  // A session served past the gap: r1 has copied u3 and u4 for s1 and written its state (s1's row names 4), but has
  // not got to s2, so its place stays at 2. After the 72 hours r1 stops. r2 starts at 3 for both and writes each
  // session's missing-row gap: s1's row has reached 4, so s1 gets no entry for the log's gap; s2 gets one.
  action gapServedState: bool =
    gapStart.then(gapMsgs).then(written("r1", "s1")).then(written("r1", "s1")).then(wk("r1")).then(gapDays)
      .then(r2After)
  // An answer lost: r1's entry for s2 is stored, but its answer is lost. r1's place stays at 2 until r1 reads the
  // stream's headers, which find the entry and raise s2's mark to 4; only then does its place pass the gap.
  action gapLostState: bool =
    gapState.then(written("r1", "s1")).then(handle("r1", "s2", false)).then(pushFrom("r1")).then(storeLost)
      .then(wk("r1"))

  // ---------------- A row that falls back ----------------
  pure val K1: Key = { num: 1, mlog: 1, mseq: 2, e: 1 }
  // The log's first entries and copies 1 and 2 end by age (list 1 goes, as list 5 stands).
  action endedUnread: bool = ageLog.then(ageLog).then(ageLog).then(expireCopy).then(expireCopy)
  // From `initRowLoss`: s1's row is gone, r2 takes over before r1 writes again, and copies 1 and 2 end unread before
  // r2's first write, whose comparison with the mailbox's newest number finds nothing standing.
  action goneTakeover: bool =
    initRowLoss("rowLossZero").then(rowBack("s1", ZERO)).then(takeover("r2")).then(endedUnread)
  // Rule A: the row falls back to 1 while r1 runs, after s1's program has read copy 1. r1 copies 4 (copy 3), and its
  // row write is refused; it reads the older row and keeps its own number (3). The 72 hours pass, the log's entries and
  // copies 1 to 3 end, a message comes at 6, and r1's copy of it is refused (nothing stands): r1 reads its own copy 3,
  // which has ended, and writes again naming 3 as the copy before, so s1's program hears of the loss.
  action runningRefused: bool = initRowLoss("rowLoss").then(sessRead("s1")).then(rowBack("s1", K1))
    .then(handle("r1", "s1", false)).then(pushAny).then(storeAny).then(writeRow("r1", "s1"))
  action laterCopy: bool = tick(MAXAGE).then(reconnect("r1")).then(readIds("r1"))
    .then(ageLog).then(ageLog).then(ageLog).then(ageLog).then(expireCopy).then(expireCopy).then(expireCopy)
    .then(publish("B")).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
    .then(check("r1", "s1")).then(resend("r1", "s1")).then(pushAny).then(storeAny).then(sessRead("s1"))
  // A running owner finds its row gone: s1's row is deleted while r1 runs; r1 copies 4 (copy 3, number 3) and its row
  // write is refused by the delete. r1 keeps its number, writes no missing-row gap, and writes its row again on the
  // revision that it read.
  action runningGone: bool = initRowLoss("rowLoss").then(rowBack("s1", ZERO))
    .then(handle("r1", "s1", false)).then(pushAny).then(storeAny).then(writeRow("r1", "s1"))
  // tinyRow's trace to depth 6: s1's row is deleted before r1 has written it, and r1 passes list 1, so its key holds
  // number 0 and list 1. Its row write is refused by the delete; the stored row is at r1's number but names no list
  // entry, so the row stays to be written, and r1 writes it again with list 1 before its place passes that list.
  action runningZero: bool = initProfile("tinyRow").then(rowBack("s1", ZERO)).then(handle("r1", "s1", false))
    .then(writeRow("r1", "s1"))
  // The branch with an earlier value: the row falls back to 1, naming list 1, after s1's program has read copy 1; r2
  // takes over before r1 writes again, and the log's first entries and copies 1 and 2 end before r2's first write. List
  // 1 no longer stands, so r2 writes the missing-row gap first (3), and its copy of 4 names it (4): s1's program reads
  // the gap.
  action olderRowGone: bool = initRowLoss("rowLoss").then(sessRead("s1")).then(rowBack("s1", K1)).then(takeover("r2"))
    .then(endedUnread)
  // Rule B at a renewal: from "rowRenew", s1's program reads copy 1 and the row falls back to 1 (list 1, an hour old);
  // r2 takes over and passes list 5, written again after copy 2, so its first write is the row's renewal: it compares
  // first and writes the row at 3 with list 5. The 72 hours pass, the log's first entries and copies 1 to 3 end, and a
  // message comes at 6: r2's copy of it is refused, r2 reads its own copy 3, which has ended, and writes again naming
  // 3, so s1's program hears of the loss.
  action renewedRow: bool = initRowLoss("rowRenew").then(sessRead("s1")).then(rowBack("s1", K1)).then(takeover("r2"))
    .then(handle("r2", "s1", false)).then(writeRow("r2", "s1"))
  action renewedLater: bool = tick(MAXAGE).then(reconnect("r2")).then(readIds("r2"))
    .then(ageLog).then(ageLog).then(ageLog).then(ageLog).then(expireCopy).then(expireCopy).then(expireCopy)
    .then(publish("B")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .then(check("r2", "s1")).then(resend("r2", "s1")).then(pushAny).then(storeAny).then(sessRead("s1"))
  // tinyRow's trace at depth 10: r1 passes list 1 and sends its copy of A (at 2) on 0; r2 takes over before that copy
  // lands, so its tail read finds nothing, and passes list 1; then r1's copy lands at 1.
  action copyLandsAfterTakeover: bool = initProfile("tinyRow").then(publish("A")).then(handle("r1", "s1", false))
    .then(handle("r1", "s1", false)).then(takeover("r2")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
  // "rowFirstLost": r1 copies A and B (copies 1 and 2), and the bucket comes back empty before any row or place. r2
  // starts below list 1, and its tail read raises s1's number to 2 with B's mark. Copies stand, so s1 is not new: r2
  // passes A and B, and its copy of C (the third message, of topic B) names 2.
  action firstLostTakeover: bool = initProfile("rowFirstLost").then(publish("A")).then(publish("B"))
    .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
    .then(handle("r1", "s1", false)).then(pushAny).then(storeAny).then(bucketLoss).then(takeover("r2"))
    .then(handle("r2", "s1", false))
  // Where a first row on 0 does harm: r2 writes s1's first row (2) while copies 1 and 2 stand; then the 72 hours pass,
  // and both copies end unread. r2 passes A and B by its mark, and its copy of C on 2 is refused (nothing stands);
  // r2's own copy 2 has ended, so it writes again on 0 naming 2, and s1's program hears of the loss.
  action firstLostEnded: bool = firstLostTakeover.then(writeRow("r2", "s1")).then(tick(MAXAGE)).then(reconnect("r2"))
    .then(readIds("r2")).then(expireCopy).then(expireCopy).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
    .then(publish("B")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
  // Rule A from the aged start with one message to come ("rowAgedPub"): r1's row write is refused, and r1 keeps its
  // own number (3); its copy of 6 is refused (nothing stands), r1 reads its own copy 3, which has ended, and writes
  // again naming 3, so s1's program hears of the loss.
  action agedPubCopy: bool = initRowLoss("rowAgedPub").then(writeRow("r1", "s1")).then(publish("B"))
    .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
    .then(check("r1", "s1")).then(resend("r1", "s1")).then(pushAny).then(storeAny).then(sessRead("s1"))
  // The missing-row gap and the copy below it: the former owner's copy of A is in flight when r2 takes over, and lands
  // after r2's tail read. "Gone": r1 has written s1's row (list 1) and, once s2 has passed list 1 too, its place past
  // list 1, and the row is deleted before the takeover, so the row was lost (R2 (1)). "Aged": s1's row names list 1, 71
  // hours old or more (R2 (2)). In both, r2 writes the gap first and raises its mark to the message of the newest copy,
  // so it passes A.
  action goneWhileSent: bool = initProfile("tinyRow").then(publish("A")).then(handle("r1", "s1", false))
    .then(writeRow("r1", "s1")).then(handle("r1", "s2", false)).then(writePlace("r1"))
    .then(rowBack("s1", ZERO)).then(handle("r1", "s1", false))
    .then(pushAny).then(takeover("r2")).then(storeAny).then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false))
  action agedWhileSent: bool = initRowLoss("rowLoss").then(handle("r1", "s1", false)).then(pushAny).then(takeover("r2"))
    .then(storeAny).then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false))
  // tinyLost's trace to depth 10: r1 passes list 1 and sends its copy of A; r2 takes over, the bucket comes back
  // empty (no owner, no row, no `began`), r2 passes list 1, and r1's copy lands at 1. r2's rule decides by what it
  // read at its takeover: no list of s1 was passed (place 0) since `began` (1, 0), so no gap is owed, and rule B
  // raises r2's number and mark over A. Its row write is then refused, and with no owner in the bucket r2 stops.
  action lostAfterTakeover: bool = initProfile("tinyLost").then(publish("A")).then(handle("r1", "s1", false))
    .then(handle("r1", "s1", false)).then(takeover("r2")).then(bucketLoss).then(pushAny)
    .then(handle("r2", "s1", false)).then(storeAny)
  // A step of scripts alone, in no step set and no profile: one takeover more than the profile allows, for the order
  // below, which needs two (tinyRow's search has one).
  action addTakeover: bool = all {
    env' = { ...env, budget: env.budget.set("takeover", env.budget.get("takeover") + 1) },
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  // A gap entry with no number at the next owner's tail read: from `goneWhileSent`, r1's copy of A stands at 1 and r2's
  // missing-row gap at 2, and r2 stops before its row. r1 comes back on a new connection and takes over again; its tail
  // read finds the gap as the newest entry, which names no log number, and takes the mark from the copy below it. r1
  // owes the row's gap too (the row is still gone), writes it (3), and passes A. The refusal (`check`) takes the mark
  // by the same rule, with no scripted case here; the design's fault gap-loses-copy-floor tests it live.
  action gapHidesState: bool = goneWhileSent.then(tick(LIFE)).then(reconnect("r1")).then(readIds("r1"))
    .then(readList("r1", false)).then(addTakeover).then(takeover("r1")).then(missingRowGap("r1", "s1"))
    .then(handle("r1", "s1", false))
}
