for tree in ('n2/head','n1/base'):
    p=f'/legion/scratch/tmp/reviewer/{tree}/packages/claude-envoy/tests/'
    s=open(p+'harness-two-processes.test.ts').read()
    s+='''
test("ZZTWO a request that ends both spellings", async () => {
  const S = ISSUE
  const F = "notifications.dispatch.issue.INFRA.INFRA-13.>"
  const world = await twoProcesses()
  const { scheduler, start, kill, open, first, one, second, two, pass } = world
  await acted(scheduler, first, "follow-1", () => one.follow([S]))
  await pass(HEARTBEAT_MS, first, second)
  await scheduler.advance(5_000)
  const removedAt = second.process.now()
  await scheduler.advance(10_000)
  await acted(scheduler, second, "follow-2", () => two.follow([F]))
  await scheduler.advance(5_000)
  const storedAt = second.process.now()
  await scheduler.advance(10_000)
  if (process.env["ZZMORE"] !== "no")
    await acted(scheduler, second, "follow-3", () => two.follow(["notifications.dispatch.issue.INFRA-13"]))
  kill(second)
  await scheduler.settle()
  const third = start("p3", { offset: 2_000 })
  const notifier = new FakeNotifier()
  const three = await open(third, notifier)
  const mine = () => three.topics().filter((t) => t.includes("INFRA-13")).length
  const atStart = mine()
  dispatchRemoval(first, SESSION, "late-removal", removedAt, [S], 9)
  await takeFrame(scheduler, first)
  await scheduler.settle()
  const saved = world.saved(SESSION).state?.topics.length
  await pass(HEARTBEAT_MS, third)
  const now = mine()
  await scheduler.inject("p3:mail", () =>
    mail(third, SESSION, MAIL, 1, storedAt, "notifications.dispatch.issue.INFRA-13.message"),
  )
  await takeFrame(scheduler, third)
  await scheduler.settle()
  console.log("ZZ", process.env["ZZ"], "more", process.env["ZZMORE"] ?? "yes", "| at start", atStart, "| saved after request", saved, "| now", now, "| shown", shownBy(notifier), "| answers", world.answers(third).join())
})
'''
    open(p+'zz-two.test.ts','w').write(s)
