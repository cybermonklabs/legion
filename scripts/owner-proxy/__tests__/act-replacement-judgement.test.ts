import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { ReplacementObservation } from "./fixtures/act-replacement-judgement.ts";

const fixture = new URL("./fixtures/act-replacement-judgement.ts", import.meta.url).pathname;

test("a cancelled stale act queues a judge that reads the replacement instructions", async () => {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-replacement-judgement-"));
  try {
    const child = Bun.spawn(["timeout", "--kill-after=1s", "20s", process.execPath, fixture, dir], {
      cwd: dir,
      env: {
        HOME: dir,
        TMPDIR: dir,
        XDG_STATE_HOME: dir,
        PATH: `${dir}:/usr/bin:/bin`,
      },
      stdout: "pipe",
      stderr: "pipe",
    });
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    expect(code, stderr).toBe(0);
    const result = JSON.parse(stdout) as ReplacementObservation;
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
      reason: "The verdict’s instruction revision changed before sending.",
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
    const firstPrompt =
      "Call owner_proxy_facts, dispatch_decision_support, then owner_proxy_instructions.";
    expect(result.original.model).toMatchObject({
      session: result.original.session,
      message: expect.stringContaining(firstPrompt),
      principle: "Approve the synthetic fixture change.",
    });
    expect(result.replacement?.model).toMatchObject({
      session: result.replacement?.session,
      message: expect.stringContaining(firstPrompt),
      principle: "Hold the synthetic fixture change for the owner.",
    });
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}, 25_000);
