for tree in ('n2/head','n1/base'):
    p=f'/legion/scratch/tmp/reviewer/{tree}/packages/claude-envoy/tests/'
    s=open(p+'harness-two-processes.test.ts').read()
    s+='''
for (const order of ["asked before the follow", "asked after the new start"] as const)
  test(`ZZCLOCK ${order}`, async () => {
    const world = await twoProcesses()
    const { scheduler, start, kill, open, first, second } = world
    kill(second)
    await scheduler.settle()
    kill(first)
    await scheduler.settle()
    const ahead = start("ahead", { offset: 30 * 60_000 })
    const one = await open(ahead, new FakeNotifier())
    await scheduler.advance(60_000)
    const before = ahead.process.now()
    await scheduler.advance(5 * 60_000)
    await acted(scheduler, ahead, "follow", () => one.follow([ISSUE]))
    await pass2(world, ahead)
    await scheduler.advance(60_000)
    kill(ahead)
    await scheduler.settle()
    const third = start("right", { offset: 0 })
    const notifier = new FakeNotifier()
    const three = await open(third, notifier)
    const atStart = three.topics().includes(ISSUE)
    await scheduler.advance(5 * 60_000)
    const askedAt = order === "asked before the follow" ? before : third.process.now()
    dispatchRemoval(third, SESSION, "clock", askedAt, [ISSUE], 9)
    await takeFrame(scheduler, third)
    await scheduler.settle()
    console.log("ZZ", process.env["ZZ"], "|", order, "| at start", atStart, "| after the request", three.topics().includes(ISSUE) ? "stays" : "ends")
  })
const pass2 = async (world: Awaited<ReturnType<typeof twoProcesses>>, claude: ClaudeProcess) => {
  await world.pass(HEARTBEAT_MS, claude)
}
'''
    open(p+'zz-clock2.test.ts','w').write(s)
