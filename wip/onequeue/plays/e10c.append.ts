
describe("ENTRYTENC", () => {
  test.each(["only in Dispatch's list", "also as a message"] as const)(
    "Claude Code, native: a request %s",
    async (how) => {
      const { machine, ...first } = await startNative()
      const run = { ...first, machine } as NativeRun
      await tool(run, "envoy_subscribe", { topics: [ISSUE_TOPIC] })
      const list = (envoy: StandInEnvoy, listSeq: bigint, topics: readonly string[]) => {
        const answered = envoy.library.changes.splice(0).map(({ id }) => id)
        return envoy.library.save({
          answered,
          list: { topics, leavesOut: [], at: { logId: "log-a", listSeq, write: "write-a" } },
        })
      }
      await list(run.envoy, 1n, issueTopicsOf(run))
      await run.process.kill()
      const before = (await machine.texts()).length
      const askedAt = Date.now() + 60_000
      const { open, reports } = unsubscribeRequests(machine)
      open.push({ event_id: REMOVAL, topics: [ISSUE_TOPIC], requested_at: new Date(askedAt).toISOString() })
      const next = await startNative({ machine })
      await until("the request", () => reports.length + next.envoy.library.changes.length > 0)
      if (how === "also as a message") await next.envoy.library.give("m-1", removalNotice([ISSUE_TOPIC], askedAt))
      await list(next.envoy, 2n, [])
      await until("the report", () => reports.length > 0)
      await tool(next, "envoy_subscribe", { topics: [OTHER_TEAM_TOPIC] })
      console.log("PLAY e10c", how, JSON.stringify({
        follows: issueTopicsOf(next),
        texts: (await machine.texts()).slice(before).map((text) => text.slice(0, 400)),
      }))
    },
  )
})
