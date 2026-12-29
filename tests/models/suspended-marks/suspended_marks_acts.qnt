// -*- mode: Bluespec; -*-
/// The acts from which the scripted orders of events are made.
module suspended_marks_acts {
  import suspended_marks.* from "./suspended_marks"

  action from(x: World): bool = w' = x
  // The act that thread t is in goes on by n steps, or to its end.
  pure def forward(x: World, t: str, n: int): World = range(0, n).foldl(x, (y, _) => advance(y, t))
  action steps(t: str, n: int): bool = do(forward(w, t, n))
  action whole(x: World, t: str): bool = do(through(x, t))

  // One owner process p sets its mark on session a, and the second "nothing waits" that it hears freezes the agent.
  action asks(p: str, key: str): bool = whole(ownerLook(w, p, key), p)
  action marks(p: str): bool = do(suspend(w, p)).then(asks(p, "mark"))
  action looks(f: str): bool = whole(look(compare(ask(w, f), f), f, "a"), f)
  action answers(f: str): bool = looks(f).then(whole(judge(compareRoles(w), "a"), "judge"))
  action hearsBoth(p: str): bool = asks(p, "mail").then(asks(p, "roles"))
  action gives(p: str): bool = do(giveUp(w, p))
  action freezes(p: str): bool = marks(p).then(answers("F")).then(hearsBoth(p))
  // After a loss of the store of marks, a process learns which one there is, writes its mark anew, and then `complete`.
  action learns(p: str): bool = do(askStore(w, p))
  action closes(p: str): bool = whole(completes(w, p), p)
  action recovers(p: str): bool = learns(p).then(asks(p, "mark")).then(closes(p))
  action mails = do(publish(w, "a")).then(do(copy(w, "F")))
  // Another session claims a role of a's agent, which sends no heartbeat.
  action claims = do(goSilent(w, "a")).then(whole(claim(w, "a"), "claim"))
  action loses(store: str): bool = do(lose(w, Set(store)))
  action rests = do(restsWell(w))
  // The agent, which runs, sends the report for which the record waits, and p hears of it.
  action reportsTo(p: str): bool = do(report(w, "a")).then(do(seeAgent(w, p)))
  // The agent of p has room, starts, signs in and reports back. Then its owner ends the mark.
  action resumes(p: str): bool = do(startAgent(w, p)).then(whole(signIn(w, "a"), "sign")).then(do(seeAgent(w, p))).then(asks(p, "mark"))
  // The owner starts the agent, which sleeps, and then the same.
  action resumesFrom(p: str): bool = do(wake(w, "a")).then(resumes(p))
  // Both processes of the owner stop, and nobody starts them again.
  action goesDown = do(stop(stop(w, "P"), "Q"))
  pure def loseTwice(x: World): World = loseQuietly(loseQuietly(x, "a"), "a")
  // Fan-out and the role service have read the end of the last mark, and p has seen that their answers are gone.
  action clears(p: str): bool = answers("F").then(settles(p))
  // The record of p asks for two looks at the answers, and those find none.
  action settles(p: str): bool = asks(p, "mark").then(asks(p, "mark"))
  // A server that is behind shows p an answer from before.
  pure def answerBehind(x: World, key: str): Answer =
    (if (key == "mail") x.oldMail else x.oldRoles).get("a").filter(a => a.st == "none").fold(NO_ANSWER, (_, a) => a)
  action hearsBehind(p: str, key: str): bool = whole(lookAtAnswer(w, p, key, answerBehind(w, key)), p)
  // P is about to end A. Q has ended it, and the agent sleeps under C. The servers lose both entries of Q, so A stands
  // again, and P's end of it lands.
  action sleepsBesideALateEnd = from(late).then(steps("P", 1)).then(asks("Q", "mark")).then(settles("Q")).then(freezes("Q")).then(do(loseTwice(w)))
  // An answer to the mark with id lands that its service had sent long before.
  pure def answerLate(x: World, id: int): World =
    putMail(x, { ...IDLE, s: "a", mark: { ...NO_MARK, st: "stands", id: id }, newest: x.newest.get("a"), id: storesOf(x) }, "waits")
  // The record comes back from before the suspend, and the agent runs again.
  pure def forgotten(x: World): World = { ...x, sleeping: x.sleeping.exclude(Set("a")), records: x.records.set("a", ready.records.get("a")) }
}
