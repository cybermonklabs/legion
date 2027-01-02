for tree in ('n2/head','n1/base'):
    p=f'/legion/scratch/tmp/reviewer/{tree}/packages/claude-envoy/tests/'
    s=open(p+'harness-two-processes.test.ts').read()
    s+='''
test("ZZTWO a stop between the lines that bring topics back", async () => {
  const A = TEAM
  const B = OTHER_TEAM
  const has = (batch: readonly { readonly kind: string; readonly payload: unknown }[], what: RegExp) =>
    batch.some(({ kind, payload }) => kind === "follow-change" && what.test(JSON.stringify(payload)))
  const world = await twoProcesses()
  const { scheduler, start, kill, open, first, one, second, two, begin, pass, holdWrites, saved } = world
  await acted(scheduler, first, "follow-1", () => one.follow([A, B]))
  await pass(HEARTBEAT_MS, first, second)
  await pass(HEARTBEAT_MS, first, second)
  const landed = Promise.withResolvers<void>()
  const never = new Promise<void>(() => undefined)
  const lines: string[] = []
  let isBack = false
  holdWrites((process, batch) => {
    if (process === "p1" && has(batch as never, /"unfollowed"|"removed":\\{"topics"/)) return landed.promise
    if (process !== "p2" || !isBack || !has(batch as never, /"added":\\{"topics"/)) return undefined
    lines.push(JSON.stringify(batch.map(({ payload }) => payload)))
    return lines.length === Number(process_env.at) ? never : undefined
  })
  const left = await begin(first, "unfollow", () => one.unfollow([A, B]))
  await scheduler.advance(5_000)
  await acted(scheduler, second, "follow-a", () => two.follow([A]))
  await scheduler.advance(5_000)
  await acted(scheduler, second, "follow-b", () => two.follow([B]))
  await scheduler.advance(5_000)
  isBack = true
  landed.resolve()
  await left()
  await scheduler.settle()
  for (let beat = 0; beat < 2; beat += 1) {
    await pass(HEARTBEAT_MS, second)
    for (let next = scheduler.choices().find(choicesOf("p2", "write")); next !== undefined; next = scheduler.choices().find(choicesOf("p2", "write"))) {
      await scheduler.take(next.id)
      await scheduler.settle()
    }
  }
  const savedThen = saved(SESSION).state?.topics
  await scheduler.settle()
  kill(second)
  await scheduler.settle()
  if (process_env.both) { kill(first); await scheduler.settle() }
  const third = start("p3", { offset: 2_000 })
  const three = await open(third, new FakeNotifier())
  await pass(HEARTBEAT_MS, third)
  await pass(HEARTBEAT_MS, third)
  console.log("ZZ", process_env.name, process_env.both ? "both end" : "p2 ends", "stop at line", process_env.at, "| lines", lines.length, lines.join(" ; "), "| saved at stop", savedThen?.join(), "| after restart", three.topics().join(), "| row", [A, B].map((t) => world.isOnRow(t)).join())
})
'''
    s=s.replace('\ntest("ZZTWO a stop','\nconst process_env = { at: process.env["ZZAT"] ?? "0", name: process.env["ZZ"], both: process.env["ZZBOTH"] === "yes" }\ntest("ZZTWO a stop')
    open(p+'zz-two.test.ts','w').write(s)
