import { expect, mock, test } from "bun:test";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry, renderEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { insertInDay } from "../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import { startJudge } from "../../../skills/owner-proxy/scripts/lib/judge-runtime.ts";
import { LedgerConflictError, openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const runner = new URL("../../../skills/owner-proxy/scripts/lib/judge-run.ts", import.meta.url);
const fixture = new URL("./fixtures/shared-producer-ledger.md", import.meta.url);

async function runJudge(
  ledgerHistory: string,
  useLedger: "configured" | "moved" | "override" = "configured"
) {
  const scratch = await mkdtemp(join(tmpdir(), "owner-proxy-mixed-ledger-"));
  try {
    const session = crypto.randomUUID();
    const job = join(scratch, "legion", "owner-proxy", "judges", session);
    const ledger = join(scratch, "ledger.md");
    const configPath = join(scratch, "config.yaml");
    const activeLedger = useLedger === "configured" ? ledger : join(scratch, "active.md");
    await writeFile(
      configPath,
      JSON.stringify({
        owner: { email: "owner@example.org", github: "example-owner" },
        model: "fixture/model",
        ledger: activeLedger,
        report_to: "dispatch://EXAMPLE-43",
        kinds: {
          approvals: "off",
          questions: "shadow",
          code_owner_reviews: "off",
          deployments: "off",
        },
      })
    );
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
    const original = insertInDay(withClaim, day, "proxy", renderEntry(stop));
    await writeFile(ledger, original);
    await mkdir(job, { recursive: true });
    await writeFile(
      join(job, "job.json"),
      JSON.stringify({
        configPath,
        ledger,
        session,
        work,
        started: at,
        ...(useLedger === "override"
          ? { standalone: true, standaloneLedgerBase: activeLedger }
          : {}),
      })
    );

    const { exitCode, stderr } = Bun.spawnSync([process.execPath, runner.pathname, session], {
      env: { ...process.env, XDG_STATE_HOME: scratch },
      stderr: "pipe",
    });
    return {
      exitCode,
      stderr: stderr.toString(),
      original,
      persisted: await Bun.file(ledger).text(),
    };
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

test("a saved judge process cannot write to the previous ledger after config moves", async () => {
  const history = await Bun.file(fixture).text();
  const result = await runJudge(history, "moved");
  expect(result.persisted).toBe(result.original);
});

test("an explicitly configured standalone ledger remains the worker's destination", async () => {
  const result = await runJudge(await Bun.file(fixture).text(), "override");
  expect(result.exitCode, result.stderr).toBe(0);
  expect(result.persisted).toContain('"type":"cancelled"');
});

test.each([
  {
    name: "a newer request time",
    newerBinding: { revision_arrived: "2026-04-01T01:00:00.000003Z" },
  },
  { name: "a newer request sequence", newerBinding: { request_seq: 43 } },
])("queued approval with $name", async ({ newerBinding }) => {
  const scratch = await mkdtemp(join(tmpdir(), "owner-proxy-queued-approval-"));
  try {
    const configPath = join(scratch, "config.json");
    const ledgerPath = join(scratch, "ledger.md");
    await writeFile(
      configPath,
      JSON.stringify({
        owner: { email: "owner@example.org", github: "example-owner" },
        model: "fixture/model",
        ledger: ledgerPath,
        report_to: "file:./notice.log",
        kinds: {
          approvals: "shadow",
          questions: "off",
          code_owner_reviews: "off",
          deployments: "off",
        },
      })
    );
    const bound = {
      kind: "approvals",
      project: "EXAMPLE",
      item: "dispatch://EXAMPLE-12/ask/843b4aec-2804-42a5-9459-c60603000001",
      arrived: "2026-04-01T01:00:00.000001Z",
      revision_arrived: "2026-04-01T01:00:00.000002Z",
      request_seq: 42,
      revision: {
        documents: [{ artifact_id: "843b4aec-2804-42a5-9459-c60603000003", version: 2 }],
      },
      mode: "shadow",
    };
    const ledger = openLedger(ledgerPath);
    const found = await ledger.append(
      newEntry({ ...bound, type: "found", state: "open", session: "fixture", actor: "fixture" })
    );
    const work = { ...bound, ...newerBinding, entry_id: found.id, free_at: null };
    const prepare = mock(() => Promise.reject(new Error("Unexpected judge packet preparation")));
    const result = await startJudge(work, loadConfig(configPath), prepare).catch(
      (error: unknown) => error
    );

    expect(result).toBeInstanceOf(LedgerConflictError);
    expect(result).toHaveProperty("message", `The work item is no longer current: ${work.item}`);
    expect(prepare).not.toHaveBeenCalled();
    expect(await ledger.readDays()).toEqual([found]);
  } finally {
    await rm(scratch, { recursive: true });
  }
});
