import { expect, test } from "bun:test";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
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
