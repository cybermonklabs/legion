import { afterAll, beforeAll, expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import type { ReplacementObservation } from "./fixtures/act-replacement-judgement.ts";
import { actsProgram, bundleActsPrograms } from "./fixtures/acts-programs.ts";

const fixture = fileURLToPath(new URL("./fixtures/act-replacement-judgement.ts", import.meta.url));
const root = memoryRoot();
let programs: string;

beforeAll(async () => {
  programs = await mkdtemp(join(root, "owner-proxy-replacement-programs-"));
  await bundleActsPrograms(programs, [
    fixture,
    actsProgram("judge-run.ts"),
    actsProgram("act-send.ts"),
  ]);
});

afterAll(async () => {
  if (programs) await rm(programs, { recursive: true, force: true });
});

test("a cancelled stale act queues a judge that reads the replacement instructions", async () => {
  const dir = await mkdtemp(join(root, "owner-proxy-replacement-judgement-"));
  try {
    const coordinator = join(programs, "act-replacement-judgement.ts");
    const child = Bun.spawn([process.execPath, coordinator, dir], {
      stdout: "pipe",
      stderr: "pipe",
    });
    const [exitCode, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    expect(exitCode, stderr || stdout).toBe(0);
    const result: ReplacementObservation = JSON.parse(stdout);
    expect(result.editedDuringSend, JSON.stringify(result)).toBe(true);
    expect(result.posts, "stale judge sent a POST").toEqual([]);
    expect(result.work, "wake did not queue the cancelled act for replacement").toEqual([
      expect.objectContaining({
        entry_id: result.cancelled?.id,
        item: result.original.verdict?.item,
        revision: result.original.verdict?.revision,
        reason: "changed",
        mode: "decide",
      }),
    ]);
    expect(result.original.verdict).toMatchObject({
      verdict: "act",
      mode: "decide",
      instructions_revision: result.oldRevision,
    });
    expect(result.cancelled).toMatchObject({
      judge_session: result.original.session,
      verdict_id: result.original.verdict?.id,
      authority_cause: "instructions_changed",
      state: "retry",
    });
    expect(result.original.types).toEqual([
      "judging",
      "verdict_before",
      "verdict",
      "intent",
      "cancelled",
    ]);
    expect(result.replacement?.session).not.toBe(result.original.session);
    expect(result.replacement?.first).toMatchObject({
      judge_session: result.replacement?.session,
      instructions_revision: result.newRevision,
      verdict_before: { verdict: "hold" },
    });
    expect(result.replacement?.verdict).toMatchObject({
      judge_session: result.replacement?.session,
      instructions_revision: result.newRevision,
      verdict: "hold",
      mode: "decide",
    });
    expect(result.newRevision).not.toBe(result.oldRevision);
    expect(result.original.model).toMatchObject({
      session: result.original.session,
      principle: "Approve the synthetic fixture change.",
    });
    expect(result.replacement?.model).toMatchObject({
      session: result.replacement?.session,
      principle: "Hold the synthetic fixture change for the owner.",
    });
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});
