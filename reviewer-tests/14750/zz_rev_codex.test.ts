import { afterEach, expect, setSystemTime, test } from "bun:test"
import { mkdirSync, writeFileSync } from "node:fs"
import { createHash } from "node:crypto"
import { join } from "node:path"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import type { HostRead } from "@legion/envoy-client/host/records"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import {
  type CodexHostRecords,
  codexHostRecordsFile,
  createCodexHostRecords,
} from "../src/codex/codex-host-records"
import { codexInboxDirectory, inboxContext, legacyQueueRuns } from "../src/codex/codex-inbox"
import { hostFileSteps, withHostFileLock } from "../src/host-file-records"
import { prepareManagedCodexHandoff, readManagedCodexHandoffOfEvent } from "../src/legion/codex-phase-news"
import { hookContextRow, inputRows, writeRollout } from "./codex-record-fixture"
import { sourceIn } from "./codex-lifecycle-fixture"

const scratch = temporaryDirectories("zz-codex")
const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const PERSON = { sessionId: THREAD, journalId: THREAD }
const stores: CodexHostRecords[] = []
afterEach(async () => {
  setSystemTime()
  for (const records of stores.splice(0)) await records.close()
})
function homes() {
  const root = scratch()
  const home = join(root, "codex-home")
  const state = join(root, "plugin-data")
  for (const directory of [home, state]) mkdirSync(directory)
  const open = (): CodexHostRecords => {
    const records = createCodexHostRecords({ binding: PERSON, codexHome: home, stateDirectory: state, steps: hostFileSteps(), now: () => 3 })
    stores.push(records)
    return records
  }
  return { home, state, open }
}
function found<T>(read: HostRead<T>): T {
  if (read.kind !== "found") throw new Error(JSON.stringify(read))
  return read.value
}
const post = (id: string, attempt = 1): HandledIdentity => ({
  sessionId: THREAD,
  source: "dispatch",
  person: { resource: "message", id, target: `session:${THREAD}`, mode: "steer", attempt },
})
async function accept(records: CodexHostRecords, identity: HandledIdentity): Promise<void> {
  const saved = await records.append(PERSON, [
    { format: 1, required: true, ...PERSON, id: crypto.randomUUID(), recordedAt: 0, kind: "acceptance-attempt", payload: { identity, acceptedAt: 0 } },
  ])
  expect(saved.kind).toBe("committed")
}

test("X3 a message that quotes another message's label is not that message", async () => {
  const { home, open } = homes()
  const records = open()
  await accept(records, post("message-b"))
  const quoted = "Look at this:\n\nA person wrote to you from Dispatch (message message-b, attempt 1):\nShip it."
  writeRollout(home, { thread: THREAD, made: 1 }).append(hookContextRow(inboxContext([{ content: quoted, dispatchMessageId: "message-a", dispatchAttempt: 1 }])))
  expect((await records.findRow(PERSON, post("message-b"))).kind).toBe("absent")
})

test("X4 the takeover reads a managed queue run as today's release wrote it", async () => {
  const { state } = homes()
  const directory = codexInboxDirectory(state, THREAD)
  mkdirSync(join(directory, "sent"), { recursive: true })
  const digest = createHash("sha256").update("Ship it.").digest("hex")
  writeFileSync(join(directory, "sent", `${digest}.json`), JSON.stringify({ sent: [{ at: 1, clientId: Bun.randomUUIDv7(), eventId: "evt-1", dispatchMessageId: "message-a" }] }))
  expect(await legacyQueueRuns(directory)).toHaveLength(1)
})

for (const waited of [0, 31_000]) {
  test(`X6 a queued message is found when saving its run took ${waited} ms`, async () => {
    const { home, state, open } = homes()
    const records = open()
    await accept(records, post("message-a"))
    const start = Date.now()
    const release = Promise.withResolvers<void>()
    const held = Promise.withResolvers<void>()
    const lock = withHostFileLock(codexHostRecordsFile(state, THREAD), async () => {
      held.resolve()
      await release.promise
    })
    await held.promise
    const saving = records.recordRun(post("message-a"), "Ship it.")
    await Bun.sleep(50)
    setSystemTime(new Date(start + waited))
    release.resolve()
    await lock
    expect((await saving).kind).toBe("found")
    writeRollout(home, { thread: THREAD, made: 1 }).append(...inputRows("Ship it.", Bun.randomUUIDv7("hex", start + waited + 100), start + waited + 100))
    expect((await records.findRow(PERSON, post("message-a"))).kind).toBe("found")
  })
}

for (const event of ["evt-1", "evt-2"]) {
  test(`X2 a kept handoff of one attempt is found by a copy under ${event}`, async () => {
    const home = scratch()
    const source = sourceIn(home)
    const messageId = crypto.randomUUID()
    const kept = await prepareManagedCodexHandoff(source, codexInboxDirectory(home, THREAD), "kept.json", { dispatchMessageId: messageId, dispatchAttempt: 1, eventId: "evt-1", content: "Ship it." })
    expect(await readManagedCodexHandoffOfEvent(source, messageId, event)).toEqual(kept)
  })
}
