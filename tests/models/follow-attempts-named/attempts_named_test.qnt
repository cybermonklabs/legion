// -*- mode: Bluespec; -*-
/// Scripted runs of attempts_named.qnt. README.md names the run that catches each planted fault.
module attempts_named_test {
  import attempts_named(ONE = 3, TWO = 3).* from "./attempts_named"

  pure val JUST_A = Set("A")
  pure val BOTH = Set("A", "B")

  // Nothing here is chosen at random, so each run is one trace.
  def theChange(p: str, follows: bool, is: Change => bool): Change =
    changes.filter(c => c.by == p and c.value == follows and is(c)).getOnlyElement()

  // An attempt of p's follow (or unfollow) lands, and its answer reaches the library. A stray
  // attempt is one whose answer nobody waits for: another attempt settled the change, or the run
  // that sent it is gone.
  action lands(p: str, follows: bool): bool = land(theChange(p, follows, c => c.open), true)
  action strayLands(p: str, follows: bool): bool = land(theChange(p, follows, c => not(c.open)), true)
  action hears(p: str, follows: bool): bool = hear(theChange(p, follows, c => c.answer != ""))
  action losesAnswer(p: str, follows: bool): bool = loseAnswer(theChange(p, follows, c => c.answer != ""))
  action isHeard(p: str, follows: bool): bool = lands(p, follows).then(hears(p, follows))

  def ends(follows: bool): bool = settled and ctx.follows == follows and safety

  // ---- one program ----

  /// A follow is asked twice. The second attempt commits, then an unfollow. The first one lands.
  run aLateFollowAfterAnUnfollowTest = start(JUST_A, false)
    .then(call("A")).then(send("A")).then(send("A")).then(isHeard("A", true))
    .then(call("A")).then(send("A")).then(isHeard("A", false))
    .then(strayLands("A", true)).expect(ends(false))

  /// The agent takes an unfollow back while it has no answer. The follow goes out at once. It
  /// changes nothing, but it commits, so the unfollow is refused. The topic stays followed.
  run anUnfollowTakenBackTest = start(JUST_A, true)
    .then(call("A")).then(send("A")).then(call("A")).then(send("A"))
    .then(isHeard("A", true)).expect(ends(true))
    .then(strayLands("A", false)).expect(ends(true))

  /// The same after a loss, where attempts.qnt has a moment without the topic. Here is none.
  run anUnfollowTakenBackAfterALossTest = start(JUST_A, true)
    .then(call("A")).then(send("A")).then(send("A")).then(loseHead).then(isHeard("A", false))
    .then(call("A")).then(send("A")).then(isHeard("A", true)).expect(ends(true))
    .then(strayLands("A", false)).expect(ends(true))

  /// The answer of a follow is lost. Its repeat is found by the id, or, in P2, refused since the
  /// registration of the follow no longer resolves. The follow stands either way.
  run aRepeatOfACommittedFollowTest = start(JUST_A, false)
    .then(call("A")).then(send("A")).then(send("A")).then(lands("A", true)).then(losesAnswer("A", true))
    .then(isHeard("A", true)).expect(ends(true))
  run aRepeatThatNoLongerResolvesTest = start(JUST_A, false)
    .then(call("A")).then(send("A")).then(send("A")).then(lands("A", true)).then(losesAnswer("A", true))
    .then(land(theChange("A", true, c => c.open), false)).then(hears("A", true)).expect(ends(true))

  /// A restore puts back a head whose newest change an attempt under way still names. The head is
  /// lost, so the attempt is refused until a registration, and after it too.
  run aRestoreTest = start(JUST_A, true)
    .then(call("A")).then(send("A")).then(send("A")).then(call("A")).then(send("A")).then(isHeard("A", true))
    .then(loseHead).then(strayLands("A", false)).expect(not(ctx.up))
    .then(read("A")).then(send("A")).then(isHeard("A", true))
    .then(strayLands("A", false)).expect(ends(true))

  // ---- a start: no registration over a head that is up, and no record of what was sent ----

  /// Nothing differs, so the new run sends a follow that changes nothing. The unfollow of the
  /// earlier run then names an older change.
  run aStartWithNothingToChangeTest = start(JUST_A, true)
    .then(call("A")).then(send("A")).then(call("A")).then(restart("A"))
    .then(send("A")).then(isHeard("A", true)).expect(ends(true))
    .then(strayLands("A", false)).expect(ends(true))

  /// The same for a program that follows nothing: it sends an unfollow.
  run aStartThatFollowsNothingTest = start(JUST_A, false)
    .then(call("A")).then(send("A")).then(call("A")).then(restart("A"))
    .then(send("A")).then(isHeard("A", false)).expect(ends(false))
    .then(strayLands("A", true)).expect(ends(false) and not(hosts.get("A").dropped))

  /// The earlier run's unfollow lands first, so the follow of the new run is refused. The library
  /// reads again, and the follow goes out as a new change.
  run aStartAfterAStrayTest = start(JUST_A, true)
    .then(call("A")).then(send("A")).then(call("A")).then(restart("A"))
    .then(send("A")).then(strayLands("A", false)).then(isHeard("A", true)).expect(not(settled))
    .then(send("A")).then(isHeard("A", true)).expect(ends(true))

  // ---- two programs of one session ----

  /// B follows and unfollows between A's read and A's follow. A's follow is refused and goes again.
  run aRefusedFollowGoesAgainTest = start(BOTH, false)
    .then(call("A")).then(send("A"))
    .then(call("B")).then(send("B")).then(isHeard("B", true))
    .then(call("B")).then(send("B")).then(isHeard("B", false))
    .then(isHeard("A", true)).expect(not(settled))
    .then(send("A")).then(isHeard("A", true)).expect(ends(true))

  /// They refuse each other by turns, B after a restart. Each refusal is a commit of the other one,
  /// and each stops once catch-up has what it wants.
  run refusalsByTurnsTest = start(BOTH, true)
    .then(call("A")).then(send("A")).then(restart("B")).then(send("B"))
    .then(isHeard("B", true)).then(isHeard("A", false)).expect(not(settled))
    .then(call("B")).then(send("B")).then(send("A"))
    .then(isHeard("A", false)).then(isHeard("B", false)).expect(ends(false))

  /// A drop ends with its commit. B's list brings the topic back, and A takes it into its list, so
  /// A does not end it again.
  run aDropEndsWithItsCommitTest = start(BOTH, true)
    .then(call("A")).then(send("A")).then(isHeard("A", false))
    .then(read("B")).then(send("B")).then(isHeard("B", true))
    .then(read("A")).expect(ends(true) and hosts.get("A") == { list: true, dropped: false })

  /// B follows again before A hears that its unfollow committed. A must hear it before it reads, or
  /// it takes the unfollow for refused, and the two undo each other for ever.
  run aReadWaitsForTheAnswerTest = start(BOTH, true)
    .then(call("A")).then(send("A")).then(lands("A", false))
    .then(read("B")).then(send("B")).then(isHeard("B", true)).then(read("A").fail())
  run theAnswerEndsTheDropTest = start(BOTH, true)
    .then(call("A")).then(send("A")).then(lands("A", false))
    .then(read("B")).then(send("B")).then(isHeard("B", true))
    .then(hears("A", false)).then(read("A")).expect(ends(true) and not(hosts.get("A").dropped))
}
