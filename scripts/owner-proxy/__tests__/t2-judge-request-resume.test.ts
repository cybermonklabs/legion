import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";

const runner = join(import.meta.dir, "fixtures", "judge-request-resume.ts");

async function resume(kind: "questions" | "approvals", changed: boolean) {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-request-resume-"));
  try {
    const child = Bun.spawn([process.execPath, runner, kind, changed ? "changed" : "same"], {
      cwd: directory,
      env: {
        HOME: directory,
        PATH: process.env.PATH,
        TMPDIR: directory,
        XDG_STATE_HOME: directory,
        OWNER_PROXY_OMP: join(directory, "omp"),
      },
      stdout: "pipe",
      stderr: "pipe",
    });
    const [status, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    expect(status, stderr).toBe(0);
    const result: { entries: ProxyEntry[]; completion: { exitCode: number }; oldSession: string } =
      JSON.parse(stdout);
    expect(result.completion.exitCode, stderr).toBe(0);
    return result;
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}

const cases = [
  {
    kind: "questions",
    renewal: "same-content re-ask one microsecond later",
    binding: { revision_arrived: "2026-01-02T00:00:00.000001Z" },
    revision: null,
  },
  {
    kind: "approvals",
    renewal: "same-version hand-back at the same timestamp with a new sequence",
    binding: { revision_arrived: "2026-01-02T00:00:00.000Z", request_seq: 42 },
    revision: { documents: [{ artifact_id: "01222222-1111-4222-8333-555555555555", version: 2 }] },
  },
] as const;

for (const { kind, renewal, binding, revision } of cases) {
  test(`judge request resume runs a fresh first judgement after a ${renewal}`, async () => {
    const { entries, oldSession } = await resume(kind, true);
    const firsts = entries.filter(({ type }) => type === "verdict_before");
    expect(firsts).toHaveLength(2);
    expect(firsts[0]?.verdict_before).toMatchObject({ hold_reason: "owner-only-setting" });
    const fresh = firsts[1];
    expect(fresh?.verdict_before).toMatchObject({ hold_reason: "credential" });
    expect(fresh?.verdict_before_hash).not.toBe(firsts[0]?.verdict_before_hash);
    const freshSession = fresh?.judge_session;
    expect(freshSession).toEqual(expect.any(String));
    expect(freshSession).not.toBe(oldSession);
    expect(entries[1]).toMatchObject({
      ...binding,
      type: "judging",
      arrived: "2026-01-02T00:00:00.000Z",
      revision,
      judge_session: freshSession,
    });
    expect(entries.at(-1)).toMatchObject({
      ...binding,
      type: "verdict",
      verdict: "hold",
      hold_reason: "credential",
      arrived: "2026-01-02T00:00:00.000Z",
      revision,
      judge_session: fresh?.judge_session,
      actor: fresh?.judge_session,
      verdict_before_hash: fresh?.verdict_before_hash,
    });
  });

  test(`judge request resume keeps the first verdict for the identical ${kind} request`, async () => {
    const { entries, oldSession } = await resume(kind, false);
    const firsts = entries.filter(({ type }) => type === "verdict_before");
    expect(firsts).toHaveLength(1);
    expect(entries.map(({ type }) => type)).toEqual(["verdict_before", "verdict"]);
    expect(entries.at(-1)).toMatchObject({
      type: "verdict",
      verdict: "hold",
      hold_reason: "owner-only-setting",
      arrived: "2026-01-02T00:00:00.000Z",
      revision,
      judge_session: oldSession,
      actor: oldSession,
      verdict_before_hash: firsts[0]?.verdict_before_hash,
    });
  });
}
