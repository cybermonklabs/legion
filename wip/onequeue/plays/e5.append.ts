
describe("ENTRY5", () => {
  test.each(["before-apply", "after-apply"] as const)("an unsubscribe that is %s while the other process is asked for the topic", async (phase) => {
    const world = await twoProcesses({ isFollowedFirst: true })
    const { scheduler, listener, first, one, second, two, pass, isOnRow } = world
    await pass(HEARTBEAT_MS, first, second)
    await scheduler.advance(5_000)
    const held = listener.holdNext(
      ({ op, topics }) => op === "unsubscribe" && topics.includes(TEAM),
      phase,
    )
    const { pending } = await act(scheduler, first, "unfollow", () => one.unfollow([TEAM]))
    await scheduler.settled("p1's unsubscribe", held.reached)
    await scheduler.advance(2_000)
    const answer = await acted(scheduler, second, "follow", () => two.follow([TEAM]))
    const before = isOnRow(TEAM)
    held.release()
    const left = await scheduler.settled("p1's answer", pending)
    await scheduler.settle()
    const after = isOnRow(TEAM)
    let gap = 0
    for (; isOnRow(TEAM) !== true && gap < 200; gap += 1) await pass(1_000, first, second)
    console.log("PLAY e5", phase, JSON.stringify({ answer, left, before, after, gap, followed: [one.topics(), two.topics()] }))
  })
})
