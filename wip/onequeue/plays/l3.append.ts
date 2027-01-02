
describe("ENTRYL3", () => {
  const list = (envoy: StandInEnvoy, listSeq: bigint, ...topics: readonly string[]) => {
    const answered = envoy.library.changes.splice(0).map(({ id }) => id)
    return envoy.library.save({
      answered,
      list: { topics, leavesOut: [], at: { logId: "log-a", listSeq, write: "write-a" } },
    })
  }
  test.each(["signs in", "on the relay", "on the native path"] as const)(
    "a topic that one process leaves, and a second one that is %s is asked for before Envoy answers",
    async (how) => {
      const first = await startNative()
      await tool(first, "envoy_subscribe", { topics: [TEAM_TOPIC] })
      await list(first.envoy, 1n, TEAM_TOPIC)
      const signing = signingIn()
      const relay = new StandInEnvoy("legacy")
      const second = await startSession({
        envoy: how === "signs in" ? signing.envoy : how === "on the relay" ? relay : new StandInEnvoy(),
        machine: first.machine,
      })
      if (how === "on the relay") await relayOpens(relay)
      const left = await tool(first, "envoy_unsubscribe", { topics: [TEAM_TOPIC] })
      const waiting = asksOf(first)
      const answer = await tool(second, "envoy_subscribe", { topics: [TEAM_TOPIC] }).catch((error: unknown) => String(error))
      await list(first.envoy, 2n)
      await settled()
      const asked = asksOf(first)
      if (how === "signs in") await signing.signIn()
      await tool(second, "envoy_subscribe", { topics: [OTHER_TEAM_TOPIC] }).catch(() => undefined)
      await tool(first, "envoy_subscribe", { topics: [ISSUE_MESSAGE_TOPIC] })
      console.log("PLAY l3", how, JSON.stringify({
        left, waiting, answer, asked,
        laterAskedByFirst: asksOf(first),
        laterAskedBySecond: how === "on the relay" ? [] : asksOf(second),
        follows: [first, second].map(({ process }) => process.session.topics().includes(TEAM_TOPIC)),
        toldToFirst: (await first.machine.texts()).filter((text) => text.includes(TEAM_TOPIC)).map((text) => text.slice(0, 300)),
      }))
    },
  )
})
