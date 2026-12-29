import { expect, test } from "bun:test"
import { appendFile, mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { createClaudeRecordDelivery, createClaudeRecordRuntime } from "../src/claude-record-delivery"
import { SessionIdentity } from "../src/session-identity"
import { openDelivery } from "./channel-session-harness"

const temp = temporaryDirectories("zz-quiet-")
const sessionId = "33333333-3333-4333-8333-333333333333"
const binding = { sessionId, journalId: sessionId }
const own = `notifications.agent.${sessionId}`
const issue = "notifications.dispatch.issue.CORE.CORE-1.message.created"
const event = (topic: string) => ({
  subject: topic,
  raw: JSON.stringify({
    event_id: "dispatch-7", source: "dispatch", source_event_id: "7", topic, dedupe_key: "dispatch-7",
    issued_at: 1_760_000_000_000, payload_summary: "CORE-1 message", trace_id: "t",
    payload: JSON.stringify({
      id: 7, seq: 7, issue_key: "CORE-1", type: "message.created", actor: { kind: "user", id: "alice" },
      notify: false, quiet: true, created_at: "2026-11-02T00:00:00Z",
      payload: { id: "44444444-4444-4444-8444-444444444444", issue_key: "CORE-1", author: { kind: "user", id: "alice" }, body: "the words", created_at: "2026-11-02T00:00:00Z" },
    }),
  }),
})
async function shownFor(topics: readonly string[]) {
  const configDir = temp()
  const transcriptPath = join(configDir, "projects", "w", `${sessionId}.jsonl`)
  await mkdir(join(configDir, "projects", "w"), { recursive: true })
  await writeFile(transcriptPath, "")
  const records = createClaudeHostRecords({ binding, configDir, transcriptPath })
  const runtime = createClaudeRecordRuntime({ binding, records, storeRetryMs: 1, rowPollMs: 1 })
  const shown: string[] = []
  const errors: string[] = []
  const delivery = createClaudeRecordDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"),
    runtime: () => runtime,
    notifier: {
      async notification({ content }) {
        shown.push(content)
        await appendFile(transcriptPath, `${JSON.stringify({ type: "user", sessionId, uuid: `row-${shown.length}`, message: { role: "user", content } })}\n`)
        runtime.rowsChanged()
      },
    },
    router: () => undefined,
    reply: async () => undefined,
    stderr: (line: string) => void errors.push(line),
  })
  for (const topic of topics) await delivery.enqueue(event(topic), openDelivery)
  await runtime.close()
  return { shown: shown.length, errors }
}
test("control: the session's own copy alone shows", async () => {
  expect(await shownFor([own])).toEqual({ shown: 1, errors: [] })
})
test("control: the quiet issue copy alone shows to nobody", async () => {
  expect(await shownFor([issue])).toEqual({ shown: 0, errors: [] })
})
test("the session's own copy shows after the quiet issue copy", async () => {
  expect(await shownFor([issue, own])).toEqual({ shown: 1, errors: [] })
})
