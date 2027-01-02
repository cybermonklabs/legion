import sys
b='/legion/scratch/tmp/impl/roleend/wt/packages/claude-envoy/tests/'
p=b+'claude-native-mail.test.ts'
s=open(p).read()
a='''  test("ends what the agent had followed before it, where an earlier save was late", async () => {
'''
assert s.count(a)==1
s=s.replace(a,'''  test.each([
    ["zz older", -MINUTE, true],
    ["zz 1s", 1000, true],
    ["zz minute", MINUTE, true],
    ["zz older", -MINUTE, false],
    ["zz 1s", 1000, false],
    ["zz minute", MINUTE, false],
  ])("%s %i unconfirmed=%p", async (_name, offset, unconfirmed) => {
    const first = await startNative()
    await tool(first, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
    await listed(first.envoy, issueTopicsOf(first))
    if (unconfirmed) {
      const earlier = laterRemoval([ISSUE_TOPIC], Date.now() + 10_000)
      expect(await first.envoy.library.give("m-0", earlier)).toBe("handled")
      await listed(first.envoy, [])
    }
    setSystemTime(new Date(Date.now() + 5 * MINUTE))
    const askedAt = Date.now() + offset
    await tool(first, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
    await settled()
    const topics = issueTopicsOf(first)
    await listed(first.envoy, topics)
    const states = (await savedLines(first)).flatMap((line) => line.match(/"state":"(taken-out|refused|committed|reported)"/)?.[1] ?? [])
    const run = await restarted(first, "as a message", askedAt)
    console.log("claude native", _name, unconfirmed, "states", states.join(), "before", topics.length, "after", issueTopicsOf(run).length)
  })

'''+a)
open(p,'w').write(s)
p=b+'envoy-channel-follows.test.ts'
s=open(p).read()
a='''test("a list of follows that waited behind the save of an unsubscribe brings the topic back at no start before the next save", async () => {
'''
assert s.count(a)==1
s=s.replace(a,'''test.each([
  ["zz older", -60_000, true],
  ["zz 1s", 1000, true],
  ["zz minute", 60_000, true],
  ["zz older", -60_000, false],
  ["zz 1s", 1000, false],
  ["zz minute", 60_000, false],
])("%s %i unconfirmed=%p", async (name, offset, unconfirmed) => {
  const { registry, open, isSavedAs } = unsubscribing(async () => [])
  registry.releasable(false)
  const now = Date.now()
  const nats = new FakeNats()
  const session = await open(nats)
  const followedAt = now + 5 * 60_000
  try {
    await session.follow(REQUEST.topics)
    if (unconfirmed) {
      nats.emitRelay(SESSION, removalMail("dispatch-6", 1, REQUEST.topics, now + 10_000))
      await waitFor(async () => registry.releases.length > 0, "the unsubscribe at the listener")
    }
    setSystemTime(new Date(followedAt))
    await session.follow(REQUEST.topics)
  } finally {
    await session.shutdown()
  }
  const reported = await isSavedAs("reported")
  const open2 = await isSavedAs("taken-out")
  setSystemTime(new Date(now + 15 * 60_000))
  registry.releasable(true)
  const nats2 = new FakeNats()
  const next = await open(nats2)
  try {
    await settled()
    const before = issueTopics(registry.holds(SESSION)).length
    const released = registry.releases.length
    nats2.emitRelay(SESSION, removalMail("dispatch-7", 2, REQUEST.topics, followedAt + offset))
    await nats2.settled("_INBOX.dispatch-7")
    for (let i = 0; i < 20; i += 1) await settled()
    console.log("claude relay", name, unconfirmed, "taken-out", open2, "reported", reported, "before", before, "after", issueTopics(registry.holds(SESSION)).length, "releases", registry.releases.length - released)
  } finally {
    await next.shutdown()
    setSystemTime()
  }
})

'''+a)
open(p,'w').write(s)
