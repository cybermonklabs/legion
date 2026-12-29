import { expect, test } from "bun:test"
import { mkdirSync } from "node:fs"
import { join } from "node:path"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { readdirSync } from "node:fs"
import { type CodexDelivery, createCodexDelivery } from "../src/codex/codex-delivery"
import { codexInboxDirectory } from "../src/codex/codex-inbox"

const root = temporaryDirectory("zz-r2-order")
let count = 0
const waitingLines = (d: string): number => { try { return readdirSync(join(d, "waiting")).length } catch { return 0 } }

// A came during a turn and waits. The turn has ended, and nobody has noticed. B comes.
for (const seen of ["B's own look at the transcript", "the turn's own end, before B"] as const) {
  test(`${seen === "B's own look at the transcript" ? "" : "CONTROL "}A shows before B when ${seen} finds the end`, async () => {
    for (let round = 0; round < 20; round++) {
      const directory = codexInboxDirectory(join(root, String(count++)), "session/1")
      mkdirSync(directory, { recursive: true })
      const queued: string[] = []
      let ended = false
      let delivery: CodexDelivery | undefined
      delivery = createCodexDelivery({
        sessionId: () => "session/1",
        inboxDirectory: () => directory,
        synchronize: async () => {
          if (ended) { ended = false; void delivery?.turnEnded() }
          return () => true
        },
        queue: async (item) => { queued.push(item.content) },
        warn: () => undefined,
        pollMs: 60_000,
      } as Parameters<typeof createCodexDelivery>[0])
      delivery.turnStarted()
      const a = delivery.deliver({ content: "A" })
      await until("A to wait in the inbox", () => waitingLines(directory) === 1)
      ended = true
      if (seen !== "B's own look at the transcript") { ended = false; await delivery.turnEnded() }
      const b = delivery.deliver({ content: "B" })
      await Promise.all([a, b])
      await delivery.stop()
      expect(queued).toEqual(["A", "B"])
    }
  })
}
