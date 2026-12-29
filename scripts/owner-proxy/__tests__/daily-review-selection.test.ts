import { expect, test } from "bun:test";
import { registerKind } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import "../../../skills/owner-proxy/scripts/lib/daily-review-repair.ts";
import { renderDailyReport } from "../../../skills/owner-proxy/scripts/lib/daily-report.ts";
import { selectDailyReview } from "../../../skills/owner-proxy/scripts/lib/daily-review-selection.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";

const owner = "owner@example.test";
const from = new Date("2026-11-05T03:00:00Z");
const to = new Date("2026-11-06T03:00:00Z");
const at = "2026-11-05T14:00:00Z";

function entry(index: number, fields: Record<string, unknown>) {
  return newEntry({
    type: "verdict",
    kind: "questions",
    mode: "shadow",
    verdict: "act",
    revision: null,
    item: `dispatch://TEST-7/ask/item-${index}`,
    project: "TEST",
    at,
    actor: "agent:judge",
    session: "judge",
    act_text: `Answer ${index}`,
    cost: 0.12,
    ...fields,
  });
}

function evidence(reason: string, impact: number, matching?: string) {
  return {
    reason,
    impact,
    confidence: 0.5,
    situation: "The test suite needs a runtime setting.",
    asker: "The test author",
    uncertainty: "Whether the setting applies to imported jobs",
    owner_words: [{ quote: "Keep fixture scopes local", link: "dispatch://TEST-1/ask/words" }],
    ...(matching && { matching_owner_answer_id: matching }),
  };
}

test("the daily review covers four reasons in seven of twelve eligible cases and excludes the owner's match", () => {
  const own = entry(99, {
    type: "owner_answer",
    actor: `person:${owner}`,
    answer: "Use the same setting",
    at: "2026-11-03T03:00:00Z",
  });
  const matching = entry(90, {
    act_text: "Use the same setting",
    review: evidence("scope", 5, own.id),
  });
  const items = [
    entry(1, { review: evidence("scope", 5) }),
    entry(2, { review: evidence("scope", 4) }),
    entry(3, { review: evidence("scope", 3) }),
    entry(4, { review: evidence("scope", 2) }),
    entry(5, { review: evidence("scope", 1) }),
    entry(6, { review: evidence("scope", 2) }),
    entry(7, { review: evidence("scope", 1) }),
    entry(8, { review: evidence("scope", 1) }),
    entry(9, { review: evidence("scope", 1) }),
    entry(10, { review: evidence("lesson", 2) }),
    entry(11, { review: evidence("close_call", 1) }),
    entry(12, { review: evidence("owner_call", 1) }),
  ];
  const { sections, omitted } = selectDailyReview([own, ...items, matching], from, to, owner);
  const kept = new Set(sections.map((section) => section.id));
  expect(kept.size).toBe(7);
  for (const item of [items[0], items[9], items[10], items[11]])
    expect(kept.has(item.id)).toBe(true);
  expect(kept.has(matching.id)).toBe(false);
  expect(omitted).toHaveLength(6);
  expect(omitted.find((row) => row.id === matching.id)?.why).toContain("earlier decision");
  expect(selectDailyReview([own], from, to, owner).sections).toHaveLength(0);
});

test("the review and report recognize the native owner's decision without trusting a delegated one", async () => {
  const source = entry(30, {
    type: "owner_answer",
    at: "2026-11-05T13:00:00Z",
    actor: "agent:parent",
    owner_answer: { user: owner, text: "Keep this setting", at: "2026-11-05T13:00:00Z" },
  });
  const delegated = entry(31, {
    type: "owner_answer",
    at: "2026-11-05T13:00:00Z",
    actor: "agent:parent",
    owner_answer: {
      user: owner,
      text: "Use the delegated setting",
      act: { session: "someone-else" },
    },
  });
  const matchesOwner = entry(32, {
    act_text: "Keep this setting",
    review: evidence("scope", 5, source.id),
  });
  const matchesDelegated = entry(33, {
    act_text: "Use the delegated setting",
    review: evidence("scope", 5, delegated.id),
  });
  const records = [source, delegated, matchesOwner, matchesDelegated];
  const mixedCase = "Owner@Example.test";
  expect(selectDailyReview(records, from, to, mixedCase).sections.map(({ id }) => id)).toEqual([
    matchesDelegated.id,
  ]);
  const { body } = await renderDailyReport({
    records,
    config: { owner: { email: mixedCase, github: "example-owner" } } as ProxyConfig,
    from,
    to,
    reviewWritten: true,
  });
  expect(body).toContain("Keep this setting");
  expect(body).not.toContain("Use the delegated setting");
});

test("the report includes each confirmed act by act time even if the item arrived on an earlier day", async () => {
  const earlierArrival = entry(20, {
    type: "confirmed",
    mode: "decide",
    action: "answer",
    arrived: "2026-11-02T01:10:00Z",
    at: "2026-11-06T03:00:05Z",
    receipt: {
      link: "dispatch://TEST-7/ask/first-receipt",
      answer: { at: "2026-11-06T02:59:59Z" },
    },
  });
  const sameItem = entry(20, {
    type: "confirmed",
    mode: "decide",
    action: "answer",
    acted_at: "2026-11-05T16:00:00Z",
    receipt: { link: "dispatch://TEST-7/ask/second-receipt" },
  });
  const excluded = entry(21, { type: "confirmed", mode: "decide", acted_at: to.toISOString() });
  const config = { owner: { email: owner, github: "example-owner" } } as ProxyConfig;
  const { body, acts } = await renderDailyReport({
    records: [entry(22, {}), earlierArrival, sameItem, excluded],
    config,
    from,
    to,
    reviewWritten: false,
  });
  expect(acts).toBe(2);
  expect(body).toContain("dispatch://TEST-7/ask/first-receipt");
  expect(body).toContain("dispatch://TEST-7/ask/second-receipt");
  expect(body).not.toContain("item-21");
  expect(body).not.toContain("item-22");
  expect(body).toMatch(/no daily review was written/i);
  expect(body).toContain("$0.1200");
});

test("the daily report lists a read-back correction by source time and excludes an advisory", async () => {
  const original = entry(20, { type: "confirmed", at: "2026-11-04T02:00:00Z", mode: "decide" });
  const correction = entry(20, {
    type: "owner_answer",
    actor: `person:${owner}`,
    answer: "Choose green.",
    owner_answer: { replacement: { kind: "question", text: "Choose green." } },
  });
  const repair = {
    type: "review_repair_attempt",
    repair_of: original.id,
    correction_id: correction.id,
    mode: "decide",
  };
  const receipt = {
    id: "replacement",
    link: "dispatch://TEST-7/answer/replacement",
    at: "2026-11-06T02:59:59.567891Z",
  };
  const untouchedRun = "https://github.com/example/app/actions/runs/539";
  const records = [
    original,
    correction,
    entry(20, { ...repair, stage: "repair" }),
    entry(20, { ...repair, stage: "repaired", receipt, at: "2026-11-06T03:04:00Z" }),
    entry(20, { ...repair, stage: "done", repair: receipt }),
    entry(21, {
      ...repair,
      repair_of: "unconfirmed-act",
      correction_id: "unconfirmed-correction",
      stage: "repair",
    }),
    entry(22, {
      ...repair,
      stage: "repaired",
      kind: "deployments",
      item: untouchedRun,
      repair_of: "released-run",
      correction_id: "notify-only",
      receipt: { id: "539", link: untouchedRun, at },
    }),
  ];
  const { body, acts } = await renderDailyReport({
    records,
    config: { owner: { email: owner, github: "example-owner" } } as ProxyConfig,
    from,
    to,
    reviewWritten: true,
  });
  expect(acts).toBe(1);
  expect(body).toContain(`Corrected act at ${receipt.at}`);
  expect(body).toContain("Choose green.");
  expect(body).toContain(receipt.link);
  expect(body).not.toContain("item-21");
  expect(body).not.toContain(untouchedRun);
});

test("an empty kind section receives the day covered by the report", async () => {
  registerKind({
    kind: "historical_kind",
    source: {
      async readWaiting() {
        return { ok: true, count: 0, items: [] };
      },
      async readFull() {
        return { ok: true, count: 0, items: [] };
      },
    },
    async judge() {
      throw new Error("A daily report must not judge a record");
    },
    reportSection(entries, _config, day?: string) {
      return `Historical rows for ${day}: ${entries.length}`;
    },
  });
  const { body } = await renderDailyReport({
    records: [],
    config: { owner: { email: owner, github: "example-owner" } } as ProxyConfig,
    from,
    to,
    reviewWritten: false,
  });
  expect(body).toContain("Historical rows for 2026-11-06: 0");
});

test("the report uses the principle visible at its historical cutoff", async () => {
  const first = entry(40, {
    type: "principle_line",
    line: "Earlier principle",
    destination: "report",
  });
  const current = entry(41, {
    type: "principle_line",
    line: "Visible replacement",
    destination: "report",
    at: "2026-11-05T16:00:00Z",
    replaces: first.id,
  });
  const future = entry(42, {
    type: "principle_line",
    line: "Later replacement",
    destination: "report",
    at: "2026-11-06T04:00:00Z",
    replaces: current.id,
  });
  const { body } = await renderDailyReport({
    records: [first, current, future],
    config: { owner: { email: owner, github: "example-owner" } } as ProxyConfig,
    from,
    to,
    reviewWritten: true,
  });
  expect(body).toContain("Visible replacement");
  expect(body).not.toContain("Earlier principle");
  expect(body).not.toContain("Later replacement");
});

test("the report honors legacy principle retirements only before its cutoff", async () => {
  const retired = entry(43, {
    type: "principle_line",
    destination: "report",
    line: "Retired before the report",
  });
  const visible = entry(44, {
    type: "principle_line",
    destination: "report",
    line: "Still active in the report",
  });
  const { body } = await renderDailyReport({
    records: [
      retired,
      visible,
      entry(45, {
        type: "principle_retired",
        line_id: retired.id,
        reason: "owner_rejected",
        at: "2026-11-05T16:00:00Z",
      }),
      entry(46, {
        type: "principle_retired",
        principle_id: visible.id,
        reason: "owner_rejected",
        at: to.toISOString(),
      }),
    ],
    config: { owner: { email: owner, github: "example-owner" } } as ProxyConfig,
    from,
    to,
    reviewWritten: true,
  });
  expect(body).not.toContain("Retired before the report");
  expect(body).toContain("Still active in the report");
});

test("follow-through elapsed time reports the observed decision range", async () => {
  const run = "https://github.com/example/app/actions/runs/414";
  const pending = "2026-11-05T05:00:00Z";
  const reviewed = "2026-11-05T05:10:00Z";
  const finished = "2026-11-05T05:30:00Z";
  const followed = entry(50, {
    type: "followed",
    kind: "deployments",
    item: run,
    completed_at: finished,
    duration_ms: 1_800_000,
    evidence: `${run}/job/733`,
    follow: {
      step: "deployment_success",
      since: pending,
      decision: { at: pending, interval: { lower: pending, upper: reviewed } },
    },
  });
  const { body } = await renderDailyReport({
    records: [followed],
    config: { owner: { email: owner, github: "example-owner" } } as ProxyConfig,
    from,
    to,
    reviewWritten: false,
  });
  expect(body).toContain("20–30 minutes");
  expect(body).toContain(`${run}/job/733`);
});
