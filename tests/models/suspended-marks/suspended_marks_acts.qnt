// -*- mode: Bluespec; -*-
/// The acts from which the scripted orders of events are made.
module suspended_marks_acts {
  import suspended_marks.* from "./suspended_marks"

  action from(x: World): bool = w' = x
  // The act that thread t is in goes on by n steps, or to its end.
  pure def forward(x: World, t: str, n: int): World = range(0, n).foldl(x, (y, _) => advance(y, t))
  action steps(t: str, n: int): bool = do(forward(w, t, n))
  action whole(x: World, t: str): bool = do(through(x, t))

  // One owner process p sets its mark on session a, hears both answers and freezes the agent.
  action marks(p: str): bool = do(suspend(w, p)).then(whole(mark(w, p), p))
  action looks(f: str): bool = whole(look(compare(ask(w, f, false), f), f, "a"), f)
  action answers(f: str): bool = looks(f).then(whole(judge(compareRoles(w), "a"), "judge"))
  action hearsAll(p: str): bool = whole(readAll(w, p), p)
  action gives(p: str): bool = do(giveUp(w, p))
  action ends(p: str): bool = whole(endMark(w, p), p)
  action freezes(p: str): bool = marks(p).then(answers("F")).then(hearsAll(p)).then(whole(freeze(w, p), p))
  action mails = do(publish(w, "a")).then(do(copy(w, "F")))
  // Another session claims a role of a's agent, which sends no heartbeat.
  action claims = do(goSilent(w, "a")).then(whole(claim(w, "a"), "claim"))
  action loses(store: str): bool = do(lose(w, Set(store)))
  action rests = do(restsWell(w))
}
