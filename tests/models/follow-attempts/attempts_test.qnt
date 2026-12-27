// -*- mode: Bluespec; -*-
/// Scripted runs of attempts.qnt, one for each rule. README.md names the run that catches each
/// planted fault.
module attempts_test {
  import attempts(BUDGET = 4).* from "./attempts"

  pure val FOLLOW = "follow"
  pure val UNFOLLOW = "unfollow"
  pure val REGISTRATION = "registration"

  pure def isA(a: Attempt, kind: str): bool =
    if (a.of.registers) kind == REGISTRATION else kind == (if (a.of.value) FOLLOW else UNFOLLOW)
  def isOpen(a: Attempt): bool = a.heard and (a.of.id == change.id or a.of.id == registration.id)

  // Nothing here is chosen at random, so each run is one trace. Of two attempts that differ, the
  // one goes first whose registration is still in force.
  def theAttempt(kind: str, is: Attempt => bool): Attempt = {
    val some = underWay.filter(a => isA(a, kind) and is(a))
    some.filter(a => a.same or not(some.exists(b => b.same))).getOnlyElement()
  }

  // An attempt of the open change lands, and its answer reaches the library. A stray attempt is
  // one of a change that has ended, or one that an earlier run of the program sent.
  action lands(kind: str): bool = land(theAttempt(kind, a => isOpen(a) and a.word == ""))
  action strayLands(kind: str): bool = land(theAttempt(kind, a => not(isOpen(a)) and a.word == ""))
  action hears(kind: str): bool = hear(theAttempt(kind, a => a.word != ""))
  action losesAnswer(kind: str): bool = loseAnswer(theAttempt(kind, a => a.word != ""))
  action isHeard(kind: str): bool = lands(kind).then(hears(kind))

  action callAndSend = call.then(openChange).then(send(change))
  action registers = openRegistration.then(send(registration)).then(isHeard(REGISTRATION))

  def ends(follows: bool): bool = settled and ctx.follows == follows and safety

  // ---- a repeat has the id of the change, and catch-up keeps a log of ids ----

  /// A follow is asked twice. One attempt commits, then an unfollow. The other one lands.
  run aLateFollowAfterAnUnfollowTest = start(false)
    .then(callAndSend).then(send(change)).then(isHeard(FOLLOW))
    .then(callAndSend).then(isHeard(UNFOLLOW)).then(strayLands(FOLLOW)).expect(ends(false))

  run aLateUnfollowAfterAFollowTest = start(true)
    .then(callAndSend).then(send(change)).then(isHeard(UNFOLLOW))
    .then(callAndSend).then(isHeard(FOLLOW)).then(strayLands(UNFOLLOW)).expect(ends(true))

  /// The same for a registration that commits, and a follow after it.
  run aLateRegistrationAfterAFollowTest = start(false)
    .then(loseHead).then(findHeadGone)
    .then(openRegistration).then(send(registration)).then(send(registration)).then(isHeard(REGISTRATION))
    .then(callAndSend).then(isHeard(FOLLOW)).then(strayLands(REGISTRATION)).expect(ends(true))

  /// A registration that equals the one in force commits nothing, so its id is not in the log. The
  /// change that it names keeps its late attempt out.
  run aLateEqualRegistrationAfterAnUnfollowTest = start(true)
    .then(restart)
    .then(openRegistration).then(send(registration)).then(send(registration)).then(isHeard(REGISTRATION))
    .then(callAndSend).then(isHeard(UNFOLLOW)).then(strayLands(REGISTRATION)).expect(ends(false))

  // ---- a later change waits until the one before it is settled ----

  run aLaterChangeWaitsTest = start(true).then(callAndSend).then(call).then(openChange.fail())

  /// One attempt of an unfollow stalls, and the other one is refused, since the head was lost. The
  /// agent follows again. The unfollow goes again under its id before the follow does, so the late
  /// attempt changes nothing. In between, from the commit of the unfollow to the commit of the
  /// follow, the topic is not followed.
  run aLateUnfollowAfterARefusalTest = start(true)
    .then(callAndSend).then(send(change)).then(loseHead).then(lands(UNFOLLOW))
    .then(call).then(findHeadGone).then(registers).expect(ctx.follows)
    .then(hears(UNFOLLOW)).expect(change != NONE)
    .then(send(change)).then(isHeard(UNFOLLOW)).expect(wants and not(ctx.follows))
    .then(openChange).then(send(change)).then(isHeard(FOLLOW))
    .then(strayLands(UNFOLLOW)).expect(ends(true))

  /// A refusal says nothing of the log when another registration came after the attempt went out.
  run aSecondLossTest = start(true)
    .then(callAndSend).then(send(change)).then(loseHead).then(isHeard(UNFOLLOW))
    .then(call).then(registers)
    .then(send(change)).then(loseHead).then(lands(UNFOLLOW)).then(findHeadGone).then(registers)
    .then(hears(UNFOLLOW)).expect(change != NONE)
    .then(send(change)).then(isHeard(UNFOLLOW))
    .then(openChange).then(send(change)).then(isHeard(FOLLOW))
    .then(strayLands(UNFOLLOW)).expect(ends(true))

  /// A refused change with no attempt left ends without a repeat, and the topic stays followed.
  run aRefusedChangeWithNoAttemptLeftTest = start(true)
    .then(callAndSend).then(loseHead).then(isHeard(UNFOLLOW))
    .then(call).then(registers).then(endRefused).expect(ends(true))

  // ---- what an answer proves ----

  /// P1. A follow commits. The head is lost, and a list from before the last call replaces it. The
  /// answer of the follow names the older registration, so the follow goes again under a new id.
  run anAnswerUnderAnOlderRegistrationTest = start(false)
    .then(callAndSend).then(lands(FOLLOW))
    .then(call).then(loseHead).then(findHeadGone).then(openRegistration).then(send(registration))
    .then(call).then(isHeard(REGISTRATION)).expect(not(ctx.follows))
    .then(hears(FOLLOW)).then(openChange).then(send(change)).then(isHeard(FOLLOW)).expect(ends(true))

  /// P2. A follow commits, its answer is lost, and its registration stops resolving. Each repeat is
  /// refused "unknown" under a registration that stays in force, so the change ends.
  run anUnknownFromTheLogTest = start(false)
    .then(callAndSend).then(lands(FOLLOW)).then(losesAnswer(FOLLOW))
    .then(loseHead).then(findHeadGone).then(registers).then(stopResolving(1))
    .then(send(change)).then(isHeard(FOLLOW)).expect(ends(true))

  // ---- a registration names what it read, so a later call need not wait for it ----

  run aFollowOvertakesARegistrationTest = start(false)
    .then(restart).then(openRegistration).then(send(registration))
    .then(callAndSend).then(lands(FOLLOW)).then(isHeard(REGISTRATION)).expect(ctx.follows)
    .then(registers).then(hears(FOLLOW)).expect(ends(true))

  // ---- a restart: the host keeps what has no answer, with its id ----

  run aRestartRepeatsTheChangeTest = start(true)
    .then(callAndSend).then(restart).then(call).then(registers)
    .then(send(change)).then(isHeard(UNFOLLOW)).then(openChange).then(send(change)).then(isHeard(FOLLOW))
    .then(strayLands(UNFOLLOW)).expect(ends(true))

  /// The list of the new run equals the one in force, so its registration would commit nothing, and
  /// the one that the earlier run sent could still replace it. That one goes again first.
  run aRestartRepeatsTheRegistrationTest = start(true)
    .then(restart).then(call).then(openRegistration).then(send(registration)).then(call).then(restart)
    .then(send(registration)).then(isHeard(REGISTRATION))
    .then(openChange).then(send(change)).then(isHeard(FOLLOW))
    .then(strayLands(REGISTRATION)).expect(ends(true))

  run aRegistrationWaitsForTheOneBeforeItTest = start(true)
    .then(restart).then(openRegistration).then(send(registration)).then(restart).then(openRegistration.fail())
}
