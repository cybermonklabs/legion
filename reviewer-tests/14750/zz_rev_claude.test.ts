import { expect, test } from "bun:test"
import { appendFile, mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { decideDelivery, type HandledIdentity } from "@legion/envoy-client/host/identity"
import { renderInbound } from "@legion/envoy-client/delivery"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { createMessageWriter, type WriterHost } from "../hooks/mod-writer"
import { claudeHostRecordsFile, createClaudeHostRecords } from "../src/claude-host-records"
import { createClaudeRecordRuntime } from "../src/claude-record-delivery"
import {
  claudeRecordReplay,
  claudeRecordStateWriter,
  personIdentity,
  takeOverClaudeRecords,
} from "../src/claude-record-takeover"

import { MOD_PLUGIN_NAME } from "../hooks/mod-protocol"

const temp = temporaryDirectories("zz-rev-")
const sessionId = "33333333-3333-4333-8333-333333333333"
const binding = { sessionId, journalId: sessionId }
const message = "44444444-4444-4444-8444-444444444444"
const hour = 3_600_000
const T0 = Date.parse("2026-12-24T00:00:00Z")
async function setup(now?: () => number) {
  const configDir = temp()
  const stateDirectory = temp()
  const transcriptPath = join(configDir, "projects", "w", `${sessionId}.jsonl`)
  await mkdir(join(configDir, "projects", "w"), { recursive: true })
  await mkdir(join(stateDirectory, "turns"), { recursive: true })
  await writeFile(transcriptPath, "")
  const open = (clock = now) =>
    createClaudeHostRecords({ binding, configDir, transcriptPath, ...(clock ? { now: clock } : {}) })
  const row = (uuid: string, content: string, at: number, extra: object = {}) =>
    appendFile(
      transcriptPath,
      `${JSON.stringify({ type: "user", sessionId, uuid, timestamp: new Date(at).toISOString(), message: { role: "user", content }, ...extra })}\n`,
    )
  return { configDir, stateDirectory, transcriptPath, open, row, recordsFile: claudeHostRecordsFile(configDir, sessionId) }
}

test("F1 terminal: two senders' cards under one event id both enter the conversation", async () => {
  let appends = 0
  const engine: WriterHost = {
    async append({ message: m }) { appends++; return { uuid: `row-${appends}`, message: m } },
    async submit({ text }) { return { text } },
    async storeGet() { return undefined },
  }
  const writer = createMessageWriter({
    engine: () => engine, send: () => undefined, sleep: async () => new Promise(() => undefined),
    sessionId: () => "session", attribute: async () => ({ saved: true }),
  })
  writer.turnStarted("busy")
  for (const text of ["words of session A", "words of Dispatch"])
    await writer.writeOnce(engine, "E", { content: [{ type: "text", text }], message: { kind: "card", text } })
  expect(appends).toBe(2)
})

test("F4 a durable line whose record is missing hides the same event by its other route", async () => {
  const f = await setup()
  const records = f.open()
  const first: HandledIdentity = { sessionId, source: "dispatch", eventId: "E", dedupeKey: "issue.CORE-1.c1" }
  const again: HandledIdentity = { sessionId, source: "dispatch", eventId: "E", dedupeKey: `agent.${sessionId}.c1` }
  const card = await records.prepareCard(first, "envoy:\n  from: x\n  id: E\n  dispatch: {type: issue}\n  summary: s")
  if (card.kind !== "found") throw new Error(JSON.stringify(card))
  await f.row("row-1", card.value, Date.now() + 1000)
  const restarted = f.open()
  expect({ same: (await restarted.findRow(binding, first)).kind, other: (await restarted.findRow(binding, again)).kind }).toEqual({ same: "found", other: "found" })
})

test("F5 a Retry 73 hours after the line was shown is new, also when the record came at 48 hours", async () => {
  const f = await setup(() => T0)
  const identity = personIdentity(binding, message, 1, "steer")
  const saved = await f.open().recordPersonAttribution(identity, "uuid-1", "the words")
  if (saved.kind !== "committed") throw new Error(JSON.stringify(saved))
  await f.row("uuid-1", "the words", T0)
  const late = () => T0 + 48 * hour
  const runtime = createClaudeRecordRuntime({ binding, records: f.open(late), storeRetryMs: 1, rowPollMs: 1, now: late })
  let shown = 0
  await runtime.deliver({ identity, effect: () => { shown++; throw new Error("shown again") } }).effect
  const at = (h: number) => runtime.read().then((v) => decideDelivery(v, personIdentity(binding, message, 2, "steer"), undefined, T0 + h * hour).kind)
  const got = { shown, r71: await at(71), r73: await at(73), r119: await at(119) }
  await runtime.close()
  expect(got).toEqual({ shown: 0, r71: "handled", r73: "unseen", r119: "unseen" })
})

test("F9 a kill in the first write of the journal file leaves records that a restart can read", async () => {
  const f = await setup()
  await writeFile(`${f.recordsFile}.journal`, "")
  const first = f.open()
  const card = await first.prepareCard({ sessionId, source: "github", eventId: "E" }, "envoy:\n  from: github\n  id: E\n  summary: s")
  const second = await f.open().prepareCard({ sessionId, source: "github", eventId: "E" }, "envoy:\n  from: github\n  id: E\n  summary: s")
  const taken = await takeOverClaudeRecords({ ...f, records: f.open(), binding, now: () => T0 })
  const out = [card, second, taken].map((r) => (r.kind === "unavailable" ? `unavailable: ${r.reason}` : r.kind))
  console.log("F9", out)
  expect(taken.kind).toBe("found")
})

const typed = { origin: { kind: "human" }, promptSource: "typed", entrypoint: "cli", version: "2.1.311" }
const plugin = { origin: { kind: "plugin", name: MOD_PLUGIN_NAME }, promptSource: "system", entrypoint: "cli", version: "2.1.311" }
const github = { source: "github", topic: "notifications.github.acme.widgets.pr.1.merged", event_id: "E-gh", payload_summary: "a pull request merged" }
const named = { source: "agent", source_session: "github", topic: `notifications.agent.${sessionId}`, event_id: "E-gh", payload_summary: "hello" }
const card = (envelope: object) => {
  const shown = renderInbound(JSON.stringify(envelope), sessionId, (envelope as { topic: string }).topic)
  if (shown.skip) throw new Error("the card is not shown")
  return shown.content
}
async function githubEventAfter(content: string, extra: object) {
  const f = await setup()
  await f.row("row", content, T0, extra)
  const taken = await takeOverClaudeRecords({ ...f, records: f.open(), binding, now: () => T0 + 1 })
  if (taken.kind !== "found") throw new Error(JSON.stringify(taken))
  return decideDelivery(taken.value, { sessionId, source: "github", eventId: "E-gh" }, undefined, T0 + 2).kind
}

test("F3 words a person typed do not count as a GitHub event at the upgrade", async () => {
  expect(await githubEventAfter(card(github), typed)).toBe("unseen")
})

test("F3 control: the plugin's own card of the event counts", async () => {
  expect(await githubEventAfter(card(github), plugin)).not.toBe("unseen")
})

for (const [form, extra] of [["reply_with", {}], ["expects_reply: false", { expects_reply: false }]] as const) {
  test(`F3b a session that calls itself github does not take a GitHub event's place at the upgrade: ${form}`, async () => {
    const content = card({ ...named, ...extra })
    expect(content).toContain("from: github")
    expect(content).toContain(form)
    expect(await githubEventAfter(content, plugin)).toBe("unseen")
  })
}

test("F8 a follow that another process of the session saved survives the next save", async () => {
  const f = await setup()
  const one = createClaudeRecordRuntime({ binding, records: f.open(), storeRetryMs: 1, rowPollMs: 1 })
  const two = createClaudeRecordRuntime({ binding, records: f.open(), storeRetryMs: 1, rowPollMs: 1 })
  const empty = { ledger: [], consumer: { follows: {} } }
  await claudeRecordStateWriter(one, empty).ledger({ ledger: [], state: { topics: ["notifications.team.x"] } })
  await claudeRecordStateWriter(two, empty).ledger({ ledger: [], state: { topics: ["notifications.team.y"] } })
  const topics = claudeRecordReplay(await two.read()).state?.topics
  await Promise.all([one.close(), two.close()])
  expect([...(topics ?? [])].sort()).toEqual(["notifications.team.x", "notifications.team.y"])
})
