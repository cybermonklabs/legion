import { expect, test } from "bun:test";
import type { ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { coverHadStopped } from "../../../skills/owner-proxy/scripts/lib/learning-github-answer.ts";

const ownerCutoff: ProxyEntry = {
  type: "cover_cutoff",
  kind: "code_owner_reviews",
  id: "01KDX2C4000000000000000002",
  at: "2026-01-01T11:00:00.000Z",
  actor: "manual_cover",
  session: "cover-1",
  retained_projects: ["RETAINED"],
};
const retainedCutoff: ProxyEntry = {
  type: "cover_cutoff",
  kind: "code_owner_reviews",
  id: "01KDX2C4000000000000000003",
  at: "2026-01-03T11:00:00.000Z",
  actor: "manual_cover",
  session: "cover-1",
  project: "RETAINED",
};
const decision = {
  kind: "code_owner_reviews",
  project: "RETAINED",
  at: "2026-01-02T11:00:00.000Z",
} as const;

test("the shared login remains ambiguous until the specific project's cover actually stops", () => {
  const cutoffs = [ownerCutoff, retainedCutoff];
  expect(coverHadStopped(cutoffs, decision)).toBe(false);
  expect(coverHadStopped(cutoffs, { ...decision, at: "2026-01-03T11:00:00.000Z" })).toBe(false);
  expect(coverHadStopped(cutoffs, { ...decision, at: "2026-01-03T11:00:00.001Z" })).toBe(true);
});

test("an owner-wide cutoff applies to a known project it did not retain, and bad evidence teaches nothing", () => {
  const other = { ...decision, project: "OTHER" };
  expect(coverHadStopped([ownerCutoff], other)).toBe(true);
  expect(coverHadStopped([{ ...ownerCutoff, at: "yesterday" }], other)).toBe(false);
  expect(coverHadStopped([{ ...ownerCutoff, actor: "arbitrary-agent" }], other)).toBe(false);
  expect(coverHadStopped([ownerCutoff, ownerCutoff], other)).toBe(false);
  expect(coverHadStopped([], other)).toBe(false);
  expect(coverHadStopped([ownerCutoff], { ...other, project: "github:example/unmapped" })).toBe(
    false
  );
  expect(coverHadStopped([ownerCutoff], { ...other, kind: "deployments" })).toBe(false);
});

test("GitHub learning gets its cover handoff from the configured ledger", () => {
  const module = new URL(
    "../../../skills/owner-proxy/scripts/lib/learning-github-answer.ts",
    import.meta.url
  ).pathname;
  const item = "https://github.com/example/service/pull/7";
  const program = `
    import { recordGitHubLearning } from ${JSON.stringify(module)};
    const cutoff = ${JSON.stringify(ownerCutoff)};
    const config = {
      owner: { github: "test-owner", email: "owner@example.test" },
      projects: {},
      kinds: { code_owner_reviews: "shadow" },
    };
    const decision = {
      kind: "code_owner_reviews", item: ${JSON.stringify(item)}, project: "OTHER",
      revision: "a47d2", login: "test-owner", action: "APPROVED",
      link: ${JSON.stringify(`${item}#pullrequestreview-17`)},
      at: "2026-01-02T11:00:00.000Z", body: "Keep the restore check.", proxyAct: false,
    };
    const records = [cutoff];
    const ledger = {
      async readDays() { return records; },
      async append(entry) { return entry; },
    };
    const ownerReview = await recordGitHubLearning(config, ledger, decision);
    records.push({ type: "principle_update", destination: "github", link: decision.item });
    const learningReview = await recordGitHubLearning(config, ledger, decision);
    console.log(JSON.stringify({ ownerReview, learningReview: learningReview ?? null }));`;
  const result = Bun.spawnSync([process.execPath, "-e", program], {
    env: { ...process.env, OWNER_COVER_CUTOFFS: undefined, OMP_SESSION_ID: "review-observer" },
  });
  expect(result.exitCode).toBe(0);
  const { ownerReview, learningReview } = JSON.parse(result.stdout.toString());
  expect(ownerReview).toMatchObject({
    type: "owner_answer",
    trigger: "direct",
    actor: "person:owner@example.test",
    link: `${item}#pullrequestreview-17`,
  });
  expect(learningReview).toBeNull();
});
