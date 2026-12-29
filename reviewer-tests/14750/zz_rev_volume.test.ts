import { expect, test } from "bun:test"
import { mkdir, readdir, rm, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { claudeRecordReplay, takeOverClaudeRecords } from "../src/claude-record-takeover"
import { replayStateFile } from "../src/replay-state"

const temp = temporaryDirectories("zz-volume-")
const sessionId = "33333333-3333-4333-8333-333333333333"
const binding = { sessionId, journalId: sessionId }
const topics = ["notifications.team.deploys"]
async function started() {
  const configDir = temp()
  const stateDirectory = temp()
  const transcriptPath = join(configDir, `${sessionId}.jsonl`)
  await writeFile(transcriptPath, "")
  await mkdir(join(stateDirectory, "turns"), { recursive: true })
  const recordsFile = join(configDir, `envoy-host-records-${sessionId}.jsonl`)
  await writeFile(replayStateFile(stateDirectory, sessionId), JSON.stringify({ ledger: [], state: { topics } }))
  const open = () => ({ recordsFile, stateDirectory, binding, records: createClaudeHostRecords({ binding, configDir, transcriptPath }) })
  expect((await takeOverClaudeRecords({ ...open(), now: () => 100 })).kind).toBe("found")
  return { open, recordsFile, configDir }
}
test("control: the record file is gone, and the host rebuilds it", async () => {
  const f = await started()
  await rm(f.recordsFile)
  const again = await takeOverClaudeRecords({ ...f.open(), now: () => 102 })
  expect(again.kind === "found" ? claudeRecordReplay(again.value).state?.topics : again).toEqual(topics)
})
test("the record is gone from the volume and the database, and the launcher put its blank row back", async () => {
  const f = await started()
  await rm(f.recordsFile)
  await writeFile(f.recordsFile, "\n")
  const files = (await readdir(f.configDir)).filter((name) => name.includes("host-records"))
  const kinds: unknown[] = []
  for (const at of [102, 103, 104]) {
    const again = await takeOverClaudeRecords({ ...f.open(), now: () => at })
    kinds.push(again.kind === "unavailable" ? again.reason : again.kind)
  }
  expect({ files: files.length > 1, kinds }).toEqual({ files: true, kinds: ["found", "found", "found"] })
})
