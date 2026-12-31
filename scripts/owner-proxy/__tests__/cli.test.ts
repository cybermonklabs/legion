import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { appendVerdict } from "../../../skills/owner-proxy/scripts/lib/record.ts";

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
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-record-"));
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
  async function record(entry: typeof verdict) {
    const child = Bun.spawn(
      [process.execPath, cli, "record", "--ledger", path, "--entry-json", "-"],
      {
        stdin: new Blob([JSON.stringify(entry)]),
        stdout: "pipe",
        stderr: "ignore",
      }
    );
    const [status, out] = await Promise.all([child.exited, new Response(child.stdout).text()]);
    return { status, out };
  }
  try {
    const empty = await ledger.readDays();
    expect(() => appendVerdict(ledger, verdict, empty)).toThrow(
      "The final verdict needs its persisted first verdict and hash"
    );
    expect(await ledger.readDays()).toEqual([]);
    const fixed = newEntry({ ...fields, type: "verdict_before", at: "2026-01-01T00:00:00Z" });
    await expect(ledger.append({ ...fixed, verdict_before_hash: "a".repeat(64) })).rejects.toThrow(
      "entry.verdict_before_hash must match the first verdict"
    );
    expect(await ledger.append(fixed)).toEqual(fixed);
    const records = await ledger.readDays();
    expect(() => appendVerdict(ledger, { ...verdict, mode: "decide" }, records)).toThrow(
      "A deciding verdict requires its instruction revision"
    );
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
    const refused = await record(final);
    expect(refused.status).toBe(1);
    expect(JSON.parse(refused.out)).toEqual({
      error: "The final verdict needs its persisted first verdict and hash",
    });
    expect(await ledger.readDays()).toEqual([fixed, claim]);
    const nextFirst = newEntry({
      ...next,
      type: "verdict_before",
      at: "2026-01-01T00:00:03Z",
    });
    expect(await ledger.append(nextFirst)).toEqual(nextFirst);
    const { status } = await record(final);
    expect(status).toBe(0);
    expect(await ledger.readDays()).toEqual([fixed, claim, nextFirst, final]);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
