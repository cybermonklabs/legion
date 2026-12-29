import { expect, test } from "bun:test";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry, renderEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { insertInDay } from "../../../skills/owner-proxy/scripts/lib/entry-format.ts";

const runner = new URL("../../../skills/owner-proxy/scripts/lib/judge-run.ts", import.meta.url);
const fixture = new URL("./fixtures/shared-producer-ledger.md", import.meta.url);

async function runJudge(ledgerHistory: string) {
  const scratch = await mkdtemp(join(tmpdir(), "owner-proxy-mixed-ledger-"));
  try {
    const session = crypto.randomUUID();
    const job = join(scratch, "legion", "owner-proxy", "judges", session);
    const ledger = join(scratch, "ledger.md");
    const at = new Date().toISOString();
    const work = {
      kind: "questions",
      item: "dispatch://EXAMPLE-43/ask/a7d0960f-f18b-4124-b16d-be7b886dd402",
      entry_id: null,
      project: "EXAMPLE",
      revision: null,
      mode: "shadow",
      arrived: at,
      free_at: null,
    };
    const claim = newEntry({
      ...work,
      type: "judging",
      state: "judging",
      judge_session: session,
      session,
      actor: session,
      at,
    });
    const stop = newEntry({ type: "stop", kind: "proxy", session, actor: session, at });
    const day = at.slice(0, 10);
    const withClaim = insertInDay(ledgerHistory, day, "questions", renderEntry(claim));
    await writeFile(ledger, insertInDay(withClaim, day, "proxy", renderEntry(stop)));
    await mkdir(job, { recursive: true });
    await writeFile(join(job, "job.json"), JSON.stringify({ ledger, session, work, started: at }));

    const { exitCode, stderr } = Bun.spawnSync([process.execPath, runner.pathname, session], {
      env: { ...process.env, XDG_STATE_HOME: scratch },
      stderr: "pipe",
    });
    return { exitCode, stderr: stderr.toString(), persisted: await Bun.file(ledger).text() };
  } finally {
    await rm(scratch, { recursive: true });
  }
}

test("a fresh judge reads producer records before cancelling its stopped claim", async () => {
  const history = await Bun.file(fixture).text();
  const result = await runJudge(history);
  expect(result.exitCode, result.stderr).toBe(0);
  expect(result.persisted).toContain('"type":"cancelled"');
});

test("the fresh judge rejects an unknown record type in the same ledger", async () => {
  const history = await Bun.file(fixture).text();
  const badHistory = history.replace('"type":"principle_update"', '"type":"unregistered_receipt"');
  expect(badHistory).not.toBe(history);
  const result = await runJudge(badHistory);
  expect(result.exitCode).toBe(1);
  expect(result.stderr).toContain("Unknown entry type: unregistered_receipt");
  expect(result.persisted).not.toContain('"type":"cancelled"');
});
