import { expect, test } from "bun:test";
import type { ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { coverHadStopped } from "../../../skills/owner-proxy/scripts/lib/learning-github-answer.ts";
import task6Rows from "./fixtures/t7-task6-captured-rows.json";

const module = new URL(
  "../../../skills/owner-proxy/scripts/lib/learning-github-answer.ts",
  import.meta.url
).href;
const repo = "sjawhar/legion-smoke";
const pull = `https://github.com/${repo}/pull/7`;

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
  expect(coverHadStopped([], other)).toBe(false);
  expect(coverHadStopped([ownerCutoff], { ...other, project: "github:example/unmapped" })).toBe(
    false
  );
  expect(coverHadStopped([ownerCutoff], { ...other, kind: "deployments" })).toBe(false);
});

test("replayed cover cutoffs keep the earliest receipt per scope in time and ID order", () => {
  const later = {
    ...retainedCutoff,
    id: "01KDX2C4000000000000000004",
    at: "2026-01-04T11:00:00.000Z",
  };
  const after = { ...decision, at: "2026-01-03T11:00:00.001Z" };
  expect(coverHadStopped([later, ownerCutoff, retainedCutoff], after)).toBe(true);

  const sameTime = { ...ownerCutoff, id: later.id, retained_projects: [] };
  expect(coverHadStopped([sameTime, retainedCutoff, ownerCutoff], decision)).toBe(false);
  expect(
    coverHadStopped([sameTime, ownerCutoff, retainedCutoff], { ...decision, project: "OTHER" })
  ).toBe(true);
});

test("GitHub learning gets its cover handoff from the configured ledger", () => {
  const item = pull;
  const program = `
    import { recordGitHubLearning } from ${JSON.stringify(module)};
    const cutoff = ${JSON.stringify(ownerCutoff)};
    const config = {
      path: process.execPath,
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

function observeReviews(probe: string) {
  const program = `
    import { observeGitHubLearning } from ${JSON.stringify(module)};
    const config = {
      path: process.execPath,
      owner: { github: "test-owner", email: "owner@example.test" },
      projects: {},
      kinds: { code_owner_reviews: "shadow" },
    };
    const revision = "1111111111111111111111111111111111111111";
    const at = "2026-01-02T11:00:00.000Z";
    const repo = ${JSON.stringify(repo)};
    const responses = new Map();
    const reads = [];
    const observation = (id, body, number = 7, project = "SMOKE") => {
      const kind = "code_owner_reviews";
      const item = "https://github.com/" + repo + "/pull/" + number;
      const receipt = item + "#pullrequestreview-" + id;
      responses.set("repos/" + repo + "/pulls/" + number + "/reviews/" + id, body === null ? null : {
        id, body, html_url: receipt, commit_id: revision, submitted_at: at,
        user: { login: config.owner.github }, state: "APPROVED",
      });
      return { id: "source-" + id, type: "decision_observed", kind, item, project, revision,
        decision: { kind, item, project, revision, outcome: "approved", receipt, at } };
    };
    Bun.spawn = ({ cmd }) => {
      const path = cmd.at(-1);
      if (cmd.slice(0, -1).join(" ") !== "gh api --hostname github.com --include --method GET" ||
          !responses.has(path)) throw new Error("Unexpected local command: " + cmd.join(" "));
      reads.push(path);
      const review = responses.get(path);
      const body = JSON.stringify(review ?? { message: "Resource not accessible by integration" });
      return {
        stdout: new Response("HTTP/2 " + (review ? 200 : 403) + "\\r\\nContent-Type: application/json\\r\\n\\r\\n" + body).body,
        stderr: new Response(review ? "" : "gh: Resource not accessible by integration (HTTP 403)\\n").body,
        exited: Promise.resolve(review ? 0 : 1),
      };
    };
    const observe = async (rows, onError) => {
      const records = [${JSON.stringify(ownerCutoff)}, ...rows];
      const writes = [];
      const ledger = {
        async readDays() { return records; },
        async append(entry) { writes.push(entry); return entry; },
      };
      await observeGitHubLearning(config, ledger, records, onError);
      return writes;
    };
    console.log(JSON.stringify(await (async () => { ${probe} })()));
  `;
  const result = Bun.spawnSync([process.execPath, "-e", program], {
    env: { ...process.env, OMP_SESSION_ID: "review-observer" },
  });
  if (result.exitCode !== 0) throw new Error(result.stderr.toString());
  return JSON.parse(result.stdout.toString());
}

test("review learning separates owner prose from proxy disclosure and native act receipts", () => {
  const prose = "I disagree with the owner's proxy. Keep the restore check.";
  const writes = observeReviews(`
    const body = "Proceed.\\n\\nThe owner's proxy wrote this.\\n\\nOwner proxy act 01KD9J2GFY9H0C8E9RX35QBGR8 (judge SMOKE-297).";
    const confirmed = observation(19, "Proceed.");
    const receipt = {
      ...confirmed, type: "confirmed", at: "2026-01-02T11:01:00.000Z", acted_at: at,
      source_id_kind: "native", source_id: "19", link: confirmed.decision.receipt,
      read_back: { review: { id: 19, html_url: confirmed.decision.receipt, body, commit_id: revision,
        submitted_at: at, user: { login: config.owner.github }, state: "APPROVED" } },
    };
    return observe([receipt, observation(17, ${JSON.stringify(prose)}), observation(18, body), confirmed]);
  `);
  expect(writes).toHaveLength(1);
  expect(writes[0]).toMatchObject({
    type: "owner_answer",
    trigger: "direct",
    answer: prose,
    link: `${pull}#pullrequestreview-17`,
  });
});

test("review learning recognizes the exact final proxy attribution and the legacy footer", () => {
  const current = "Proceed.\n\nWritten by the owner's proxy, an agent that acts for the owner.";
  const legacy =
    "Proceed.\n\nThe owner's proxy wrote this.\n\nOwner proxy act 01KD9J2GFY9H0C8E9RX35QBGR8 (judge SMOKE-297).";
  const nearMiss = "Proceed.\n\nWritten by the owner's proxy, an agent that acts for the owner!";
  const nonfinal = `${current}\n\nKeep the restore check.`;
  const { reads, writes } = observeReviews(`
    const writes = await observe([
      observation(17, ${JSON.stringify(current)}),
      observation(18, ${JSON.stringify(legacy)}),
      observation(19, ${JSON.stringify(nearMiss)}),
      observation(20, ${JSON.stringify(nonfinal)}),
    ]);
    return { reads, writes };
  `);
  expect(reads).toEqual([17, 18, 19, 20].map((id) => `repos/${repo}/pulls/7/reviews/${id}`));
  expect(writes).toEqual([
    expect.objectContaining({
      type: "owner_answer",
      answer: nearMiss,
      link: `${pull}#pullrequestreview-19`,
    }),
    expect.objectContaining({
      type: "owner_answer",
      answer: nonfinal,
      link: `${pull}#pullrequestreview-20`,
    }),
  ]);
});

test("an unreadable review is reported and the next project's review is still learned", () => {
  const { errors, writes } = observeReviews(`
    const errors = [];
    const writes = await observe([observation(17, null, 8, "OPXOFF"), observation(18, "Keep the restore check.")],
      (entry, error) => errors.push({ item: entry.item, error: error.message }));
    return { errors, writes };
  `);
  expect(errors).toEqual([
    {
      item: `https://github.com/${repo}/pull/8`,
      error: `GitHub GET repos/${repo}/pulls/8/reviews/17 returned 403`,
    },
  ]);
  expect(writes).toMatchObject([{ type: "owner_answer", link: `${pull}#pullrequestreview-18` }]);
});

test("captured Task 6 receipts teach from the later personal review on the same head", () => {
  const { before, writes, replay, reads } = observeReviews(`
    config.owner = { github: "reviewer", email: "reviewer@example.test" };
    const rows = ${JSON.stringify(task6Rows)};
    const personal = rows.find((row) => row.decision?.outcome === "changes_requested");
    const proxy = rows.find((row) => row.decision?.outcome === "approved");
    if (!personal || !proxy || personal.revision !== proxy.revision) throw new Error("Missing same-head receipts");
    responses.set("repos/" + repo + "/pulls/23/reviews/305", {
      id: 305, state: "CHANGES_REQUESTED", user: { login: "reviewer" },
      body: "Please update the patch.", commit_id: personal.revision,
      html_url: personal.decision.receipt, submitted_at: personal.decision.at,
    });
    const before = await observe(rows.filter((row) => row !== personal));
    const writes = await observe(rows);
    const replay = await observe([...rows, ...writes]);
    return { before, writes, replay, reads };
  `);
  expect(before).toEqual([]);
  expect(writes).toMatchObject([
    {
      type: "owner_answer",
      trigger: "correction",
      answer: "Please update the patch.",
      link: `https://github.com/${repo}/pull/23#pullrequestreview-305`,
      corrects: task6Rows.find((row) => row.type === "confirmed")?.id,
    },
  ]);
  expect(replay).toEqual([]);
  expect(reads).toEqual([`repos/${repo}/pulls/23/reviews/305`]);
});
