import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdtemp, rm } from "node:fs/promises";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const cli = join(import.meta.dir, "../../../skills/owner-proxy/scripts/owner-proxy.ts");

async function run(...args: string[]) {
  const child = Bun.spawn([process.execPath, cli, ...args], { stdout: "pipe", stderr: "pipe" });
  const [status, out, err] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  return { status, out, err };
}

test("an unknown command exits unsuccessfully with a JSON error on stdout", async () => {
  const result = await run("missing-command");
  expect(result.status).toBe(1);
  expect(JSON.parse(result.out)).toEqual({ error: expect.stringContaining("missing-command") });
  expect(result.err).toBe("");
});

test("record requires entry JSON on stdin before attempting to load the config", async () => {
  const result = await run("record", "--config", "/nowhere/config.yaml", "--entry-json", "file");
  expect(result.status).toBe(1);
  expect(JSON.parse(result.out)).toEqual({ error: expect.stringContaining("--entry-json -") });
});

test("two config paths are rejected before dispatch", async () => {
  const result = await run("--config", "one.yaml", "record", "--config", "two.yaml");
  expect(result.status).toBe(1);
  expect(JSON.parse(result.out)).toEqual({ error: expect.stringContaining("--config") });
});

test("record only appends a final verdict against a persisted first verdict", async () => {
  const directory = await mkdtemp(join(memoryRoot(), "owner-proxy-record-"));
  const path = join(directory, "ledger.md");
  const ledger = openLedger(path);
  const first = { verdict: "hold", hold_reason: "credential", evidence: [] };
  const fields = {
    kind: "questions",
    item: "dispatch://TEST-42/ask/example",
    revision: null,
    mode: "shadow",
    actor: "judge",
    session: "judge",
    verdict_before: first,
    verdict_before_hash: createHash("sha256").update(JSON.stringify(first)).digest("hex"),
    verdict_before_at: "2026-01-01T00:00:00Z",
  };
  const verdict = newEntry({
    ...fields,
    type: "verdict",
    verdict: "hold",
    at: "2026-01-01T00:00:01Z",
  });
  async function record(entry = verdict) {
    const child = Bun.spawn(
      [process.execPath, cli, "record", "--ledger", path, "--entry-json", "-"],
      {
        env: { ...process.env, BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0", TMPDIR: directory },
        stdin: new Blob([JSON.stringify(entry)]),
        stdout: "ignore",
        stderr: "ignore",
      }
    );
    return child.exited;
  }
  try {
    expect(await record()).toBe(1);
    expect(await ledger.readDays()).toEqual([]);
    const fixed = newEntry({ ...fields, type: "verdict_before", at: "2026-01-01T00:00:00Z" });
    expect(await record({ ...fixed, verdict_before_hash: "a".repeat(64) })).toBe(1);
    expect(await record(fixed)).toBe(0);
    expect(await record({ ...verdict, mode: "decide" })).toBe(1);
    expect(await ledger.readDays()).toEqual([fixed]);
    const next = {
      ...fields,
      actor: "other-judge",
      session: "other-judge",
      judge_session: "other-judge",
    };
    const claim = newEntry({ ...next, type: "judging", at: "2026-01-01T00:00:02Z" });
    await ledger.append(claim);
    const final = newEntry({
      ...next,
      type: "verdict",
      verdict: "hold",
      at: "2026-01-01T00:00:04Z",
    });
    expect(await record(final)).toBe(1);
    const nextFirst = newEntry({
      ...next,
      type: "verdict_before",
      at: "2026-01-01T00:00:03Z",
    });
    expect(await record(nextFirst)).toBe(0);
    expect(await record(final)).toBe(0);
    expect(await ledger.readDays()).toEqual([fixed, claim, nextFirst, final]);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
