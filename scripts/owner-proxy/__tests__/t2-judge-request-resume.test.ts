import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { ResumeProbeResult } from "./fixtures/judge-request-resume.ts";
import { runInPrivateJudgeWorker } from "./fixtures/private-judge-environment.ts";

const runner = new URL("./fixtures/judge-request-resume.ts", import.meta.url).href;

async function resume(kind: "questions" | "approvals", scenario: string) {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-request-resume-"));
  try {
    return await runInPrivateJudgeWorker<ResumeProbeResult>(
      `import { runResumeProbe } from ${JSON.stringify(runner)};
const spawn = Bun.spawn;
const defaults = { cwd: workerData.directory, env: process.env };
Bun.spawn = (command, options) =>
  Array.isArray(command) ? spawn(command, { ...defaults, ...options }) : spawn({ ...defaults, ...command });
parentPort.postMessage(await runResumeProbe(workerData.kind, workerData.scenario, workerData.directory));`,
      {
        HOME: directory,
        PATH: `${directory}:${process.env.PATH}`,
        DISPATCH_URL: "http://fixture.invalid",
        TMPDIR: directory,
        XDG_STATE_HOME: directory,
        OWNER_PROXY_OMP: join(directory, "omp"),
      },
      { directory, kind, scenario }
    );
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
    const { entries, oldSession, completion } = await resume(kind, "changed");
    expect(completion?.exitCode).toBe(0);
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
    const { entries, oldSession, completion } = await resume(kind, "same");
    expect(completion?.exitCode).toBe(0);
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

const askPath = "/api/v2/asks/01222222-1111-4222-8333-444444444444";
const issuePath = "/api/v2/issues/LAB-42";

test.each([
  ["404", `Dispatch answered 404 for ${askPath}`],
  ["410", `Dispatch answered 410 for ${askPath}`],
  ["missing-cutoff", `Dispatch did not confirm the evidence cutoff for ${issuePath}`],
  ["missing-fact", `Dispatch returned no readable issue facts at ${issuePath}`],
  ["different-item", `Dispatch returned an ask other than the requested item at ${askPath}`],
  ["provider-gone", `Dispatch answered 410 for ${askPath}`],
  ["fallback-moved", "The Dispatch item revision moved before judgement"],
] as const)("packet read outcome %s ends only its exact resumed request", async (fault, reason) => {
  const result = await resume("questions", `packet:${fault}`);
  expect(result.completion?.exitCode).toBe(0);
  expect(result.modelStarted).toBe(false);
  expect(result.transcriptIntact).toBe(true);
  expect(result.entries.map(({ type }) => type)).toEqual(["verdict_before", "verdict"]);
  const [first, final] = result.entries;
  expect(final).toMatchObject({
    type: "verdict",
    state: "final",
    kind: "questions",
    item: "dispatch://LAB-42/ask/01222222-1111-4222-8333-444444444444",
    project: "LAB",
    revision: null,
    revision_arrived: "2026-01-02T00:00:00.000Z",
    judge_session: result.oldSession,
    verdict_before_hash: first?.verdict_before_hash,
    verdict: "cannot_judge",
    cannot_judge_reason: reason,
    evidence: [],
  });
  if (fault === "404") {
    expect(result.unrelatedVerdict).toMatchObject({
      item: "dispatch://LAB-42/ask/01222222-1111-4222-8333-999999999999",
      type: "verdict",
      state: "final",
      verdict: "hold",
      hold_reason: "owner-only-setting",
    });
  }
});

test.each([
  ["401", `Dispatch answered 401 for ${askPath}`],
  ["503", `Dispatch answered 503 for ${askPath}`],
  ["missing-grant", "The fixture read credential has no live grant"],
] as const)(
  "packet read outcome %s leaves the resumed request retryable",
  async (fault, detail) => {
    const result = await resume("questions", `packet:${fault}`);
    expect(result.launchedSession).toBeUndefined();
    expect(result.modelStarted).toBe(false);
    expect(result.entries.map(({ type }) => type)).toEqual(["verdict_before", "retry"]);
    expect(result.entries.at(-1)).toMatchObject({
      type: "retry",
      state: "retry",
      judge_session: result.oldSession,
      verdict_before_hash: result.entries[0]?.verdict_before_hash,
      reason: expect.stringContaining(detail),
    });
  }
);
