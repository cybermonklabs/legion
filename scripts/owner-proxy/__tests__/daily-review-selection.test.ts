import { expect, test } from "bun:test";
import { mkdtemp } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { registerKind } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import "../../../skills/owner-proxy/scripts/lib/daily-review-repair.ts";
import { renderDailyReport } from "../../../skills/owner-proxy/scripts/lib/daily-report.ts";
import {
  renderDailyReview,
  selectDailyReview,
} from "../../../skills/owner-proxy/scripts/lib/daily-review-selection.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  FIRST_PROMPT,
  parseVerdict,
} from "../../../skills/owner-proxy/scripts/lib/judge-verdict.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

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

test("the judge proposes a verdict that applied an owner correction for review", () => {
  expect(FIRST_PROMPT).toMatch(/when (?:this|the) verdict applies (?:an earlier|a) correction/i);
});

test("the daily review samples a verdict that applied an owner correction among its four reasons", () => {
  const own = entry(90, {
    type: "owner_answer",
    actor: `person:${owner}`,
    answer: "Use the same setting",
    at: "2026-11-03T03:00:00Z",
  });
  const matching = entry(90, {
    act_text: "Use the same setting",
    review: evidence("scope", 5, own.id),
  });
  const corrected = entry(10, {
    act_text: "Enable the setting for fixtures in this project only.",
    review: {
      ...evidence("lesson", 1),
      owner_words: [
        {
          quote: "Limit that setting to this project's fixtures.",
          link: "dispatch://TEST-1/ask/correction",
        },
      ],
      uncertainty: "Whether the imported fixtures count as fixtures in this project",
    },
  });
  const items = [
    entry(1, { review: evidence("scope", 5) }),
    entry(2, { review: evidence("scope", 4) }),
    entry(3, { review: evidence("scope", 3) }),
    entry(4, { review: evidence("scope", 2) }),
    entry(5, { review: evidence("scope", 2) }),
    entry(6, { review: evidence("scope", 2) }),
    entry(7, { review: evidence("scope", 2) }),
    entry(8, { review: evidence("scope", 1) }),
    entry(9, { review: evidence("scope", 1) }),
    corrected,
    entry(11, { review: evidence("close_call", 1) }),
    entry(12, { review: evidence("owner_call", 1) }),
  ];
  const selection = selectDailyReview([own, ...items, matching], from, to, owner);
  const { sections, omitted } = selection;
  const kept = new Set(sections.map((section) => section.id));
  expect(kept.size).toBe(7);
  for (const item of [items[0], items[9], items[10], items[11]])
    expect(kept.has(item.id)).toBe(true);
  expect(kept.has(matching.id)).toBe(false);
  expect(omitted).toHaveLength(6);
  expect(omitted.find((row) => row.id === matching.id)?.why).toContain("earlier decision");
  expect(selectDailyReview([own], from, to, owner).sections).toHaveLength(0);

  const correctionSection = renderDailyReview(selection, from, to, {})
    .split(`\n## Review ${corrected.id}\n`)[1]
    ?.split("\n## Review ")[0];
  expect(correctionSection).toContain("Verdict applying an owner correction");
  expect(correctionSection).toContain("> Limit that setting to this project's fixtures.");
  expect(correctionSection).toContain("[Owner's earlier words](dispatch://TEST-1/ask/correction)");
  expect(correctionSection).toContain(
    "Would have acted: Enable the setting for fixtures in this project only."
  );
  expect(correctionSection).toContain(
    "Point of uncertainty: Whether the imported fixtures count as fixtures in this project"
  );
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
  const matchesOwner = entry(30, {
    act_text: "Keep this setting",
    review: evidence("scope", 5, source.id),
  });
  const matchesDelegated = entry(31, {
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

test.each(["", "\n\nThe owner's proxy wrote this."])(
  "the daily review finds an earlier personal answer for a parsed verdict (model attribution: %p)",
  (modelAttribution) => {
    const parsed = parseVerdict(
      {
        verdict: "act",
        action: "answer",
        evidence: [
          { link: "dispatch://TEST-7/ask/earlier-answer", quote: "Use the existing setting" },
        ],
        act_text: `Use the existing setting${modelAttribution}`,
      },
      []
    );
    if (parsed.verdict !== "act") throw new Error("The fixture verdict did not produce an act");
    const answer = entry(70, {
      type: "owner_answer",
      revision: { edited_at: "2026-11-02T12:00:00Z", sequence: 2 },
      actor: `person:${owner}`,
      answer: "Use the existing setting",
      at: "2026-11-03T03:00:00Z",
      link: "dispatch://TEST-7/ask/earlier-answer",
    });
    const verdict = entry(70, {
      revision: { sequence: 2, edited_at: "2026-11-02T12:00:00Z" },
      act_text: parsed.act_text,
      review: evidence("scope", 5),
    });
    const { sections, omitted } = selectDailyReview([answer, verdict], from, to, owner);
    expect(sections).toEqual([]);
    expect(omitted).toEqual([
      {
        id: verdict.id,
        item: "dispatch://TEST-7/ask/item-70",
        why: "Matches the owner's earlier decision dispatch://TEST-7/ask/earlier-answer.",
      },
    ]);
  }
);

test("the daily review recognizes a matching decision in a legacy proxy act", () => {
  const answer = entry(70, {
    type: "owner_answer",
    actor: `person:${owner}`,
    answer: "Use the existing setting",
    at: "2026-11-03T03:00:00Z",
    link: "dispatch://TEST-7/ask/earlier-answer",
  });
  const verdict = entry(70, {
    act_text:
      "Use the existing setting\n\nThe owner's proxy wrote this.\n\n" +
      "Owner proxy act 01M6QXYA00AP9M5X6KEBVH1M4X (judge fixture-worker).\n\n" +
      "Written by the owner's proxy, an agent that acts for the owner.",
    review: evidence("scope", 5),
  });
  const { sections, omitted } = selectDailyReview([answer, verdict], from, to, owner);
  expect(sections).toEqual([]);
  expect(omitted.map(({ id }) => id)).toEqual([verdict.id]);
});

test.each([
  ["another item", { item: "dispatch://TEST-7/ask/other-item" }],
  ["another revision", { revision: 1 }],
  ["another kind", { kind: "approvals" }],
  [
    "a delegated answer",
    {
      owner_answer: { user: owner, text: "Use the existing setting", act: { session: "delegate" } },
    },
  ],
  ["a later answer", { answered_at: "2026-11-05T15:00:00Z" }],
] as const)("the daily review keeps a verdict when the hint identifies %s", (_, answerFields) => {
  const answer = entry(70, {
    type: "owner_answer",
    revision: 2,
    actor: `person:${owner}`,
    answer: "Use the existing setting",
    at: "2026-11-05T13:00:00Z",
    ...answerFields,
  });
  const verdict = entry(70, {
    revision: 2,
    act_text: "Use the existing setting",
    review: evidence("scope", 5, answer.id),
  });
  const { sections, omitted } = selectDailyReview([answer, verdict], from, to, owner);
  expect(sections.map(({ id }) => id)).toEqual([verdict.id]);
  expect(omitted).toEqual([]);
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

test("an act confirmed after the report is counted on the next day only", async () => {
  const timely = entry(40, {
    type: "confirmed",
    mode: "decide",
    intent_id: "first-intent",
    receipt: { link: "dispatch://TEST-7/ask/first-act" },
    at: "2026-11-06T02:55:00Z",
  });
  const late = entry(41, {
    type: "confirmed",
    mode: "decide",
    intent_id: "late-intent",
    receipt: { link: "dispatch://TEST-7/ask/late-act" },
    acted_at: "2026-11-06T02:58:00Z",
    at: "2026-11-06T03:02:00Z",
  });
  const config = { owner: { email: owner, github: "example-owner" } } as ProxyConfig;
  const first = await renderDailyReport({
    records: [timely],
    config,
    from,
    to,
    reviewWritten: false,
  });
  expect(first.acts).toBe(1);
  const sent = (day: string, report: { acts: number; actKeys?: readonly string[] }) =>
    newEntry({
      type: "daily_report",
      kind: "proxy",
      day,
      at: `${day}T03:01:00Z`,
      state: "sent",
      acts: report.acts,
      act_keys: report.actKeys,
      actor: "agent:wake",
      session: "wake",
    });
  const records = [timely, sent("2026-11-06", first), late, { ...late, id: entry(42, {}).id }];
  const secondBoundary = new Date("2026-11-07T03:00:00Z");
  const second = await renderDailyReport({
    records,
    config,
    from: to,
    to: secondBoundary,
    reviewWritten: false,
  });
  expect(second.acts).toBe(1);
  expect(second.body).toContain("2026-11-06T02:58:00Z");
  expect(second.body).toContain("/ask/late-act");
  expect(second.body).not.toContain("/ask/first-act");
  const third = await renderDailyReport({
    records: [...records, sent("2026-11-07", second)],
    config,
    from: secondBoundary,
    to: new Date("2026-11-08T03:00:00Z"),
    reviewWritten: false,
  });
  expect(third.acts).toBe(0);
});

test("a session-authored follow-up on a merged pull request is not an owner act", async () => {
  const item = "https://github.com/example/app/pull/20";
  const repair = {
    type: "review_repair_attempt",
    kind: "code_owner_reviews",
    item,
    mode: "decide",
    repair_of: "reviewed-act",
    correction_id: "owner-correction",
  };
  const link = `${item}#issuecomment-234`;
  const reply = await renderDailyReport({
    records: [
      entry(20, { ...repair, stage: "repair", write_request: { authority: "session" } }),
      entry(20, { ...repair, stage: "repaired", receipt: { id: "234", link, at } }),
    ],
    config: { owner: { email: owner, github: "example-owner" } } as ProxyConfig,
    from,
    to,
    reviewWritten: true,
  });
  expect(reply.acts).toBe(0);
  expect(reply.body).not.toContain(link);
});

test("the daily report compares a saved manual cover act with the proxy verdict", async () => {
  const directory = await mkdtemp(join(tmpdir(), "test-owner-proxy-cover-"));
  const path = join(directory, "ledger.md");
  const ledger = openLedger(path);
  const verdict = entry(20, { act_text: "Keep the existing policy" });
  await ledger.append(verdict);
  await ledger.append(
    entry(20, {
      type: "cover_act",
      actor: "manual_cover",
      session: "cover-session",
      answer: "Change the policy",
      link: "dispatch://TEST-7/ask/manual-cover-act",
    })
  );
  const report = await renderDailyReport({
    records: await openLedger(path).readDays(),
    config: { owner: { email: owner, github: "example-owner" } } as ProxyConfig,
    from,
    to,
    reviewWritten: true,
  });
  expect(report.acts).toBe(0);
  expect(report.body).toContain(
    "Manual cover on [dispatch://TEST-7/ask/item-20](dispatch://TEST-7/ask/manual-cover-act): Change the policy. Proxy verdict: Keep the existing policy."
  );
  expect(report.body).not.toContain("no attributable manual cover acts");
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
    newEntry({
      type: "daily_report",
      kind: "proxy",
      day: "2026-11-04",
      at: "2026-11-04T03:01:00Z",
      state: "sent",
      acts: 1,
      act_keys: [JSON.stringify(["questions", original.item, original.id])],
      actor: "agent:judge",
      session: "judge",
    }),
    correction,
    entry(20, { ...repair, stage: "repair", write_request: { authority: "owner" } }),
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

test("the report links both Dispatch answer events and shows the choices that were written", async () => {
  const item = "dispatch://TEST-7/ask/01930000-0000-7000-8000-000000000018";
  const original = entry(20, {
    type: "confirmed",
    item,
    mode: "decide",
    action: "answer",
    source_event_id: 701,
    link: item,
    read_back: { answer: { selected: ["Hold"], text: "" } },
  });
  const repair = {
    type: "review_repair_attempt",
    item,
    repair_of: original.id,
    correction_id: "correction-fixture",
    mode: "decide",
  };
  const reportInput = {
    records: [
      original,
      entry(20, { ...repair, stage: "repair", write_request: { authority: "owner" } }),
      entry(20, {
        ...repair,
        stage: "repaired",
        receipt: { id: "replacement", link: item, at, source_event_id: 702, decision: "Defer" },
      }),
    ],
    config: { owner: { email: owner, github: "example-owner" } } as ProxyConfig,
    from,
    to,
    reviewWritten: true,
    dispatchOrigin: "https://dispatch.example.test",
  };
  const { body, acts } = await renderDailyReport(reportInput);
  expect(acts).toBe(2);
  const first = "https://dispatch.example.test/api/v1/issues/TEST-7/events?ids=701";
  const second = "https://dispatch.example.test/api/v1/issues/TEST-7/events?ids=702";
  expect(body).toContain(`Verdict: Hold. [Act receipt](${first})`);
  expect(body).toContain(`Verdict: Defer. [Repair receipt](${second})`);
  expect(body).toContain(`[Original act](${first})`);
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
