import { expect, test } from "bun:test";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { renderDailyReport } from "../../../skills/owner-proxy/scripts/lib/daily-report.ts";
import {
  hashVerdict,
  newEntry,
  type ProxyEntry,
} from "../../../skills/owner-proxy/scripts/lib/entry.ts";

const owner = { email: "owner@example.test", github: "example-owner" };
const from = new Date("2026-11-05T03:00:00Z");
const to = new Date("2026-11-06T03:00:00Z");
const originalAt = "2026-11-05T13:00:00Z";
const undoAt = "2026-11-05T14:00:00Z";
const recordedAt = "2026-11-05T14:01:00Z";
const githubRun = "https://github.com/example/service/actions/runs/41#environment-8";
const pull = "https://github.com/example/service/pull/19";
const reviewLink = `${pull}#pullrequestreview-581`;
const ask = "dispatch://FIX-10/ask/4dbcfc25-3f8a-4a4f-98d6-bafa8941e2fd";
const browserOrigin = "https://dispatch.example.test";

function row(type: string, values: Record<string, unknown> = {}) {
  return newEntry({
    type,
    kind: "proxy",
    at: recordedAt,
    actor: "agent:fixture",
    session: "fixture",
    ...values,
  });
}

function itemRow(type: string, values: Record<string, unknown> = {}) {
  return row(type, { kind: "questions", item: ask, revision: null, mode: "decide", ...values });
}

function report(
  records: readonly ProxyEntry[],
  overrides: Partial<Parameters<typeof renderDailyReport>[0]> = {}
) {
  return renderDailyReport({
    records,
    config: { owner } as ProxyConfig,
    from,
    to,
    reviewWritten: true,
    dispatchOrigin: browserOrigin,
    ...overrides,
  });
}

function deployment(
  undo: Record<string, unknown> | undefined,
  values: Record<string, unknown> = {}
) {
  return itemRow("stale_caught", {
    kind: "deployments",
    item: githubRun,
    revision: { run_id: 41, run_attempt: 1, environment_id: 8 },
    acted_at: originalAt,
    action: "approve",
    intent_id: "deployment-intent",
    source_id: "641",
    source_id_kind: "native",
    link: githubRun,
    state: "retry",
    undo_state: "reversed",
    read_back: { review: { id: 641, state: "approved", submitted_at: originalAt } },
    undo_read_back: undo,
    ...values,
  });
}

const rejectionLink = "https://github.com/example/service/actions/runs/41/attempts/1#environment-8";
const rejectedReview = {
  id: 642,
  state: "rejected",
  created_at: undoAt,
  comment: "The owner's proxy rejects this superseded deployment.",
  environments: [{ id: 8, name: "stage" }],
  user: { login: owner.github },
  html_url: rejectionLink,
};
const rejection = { review: rejectedReview, run: { id: 41, attempt: 1 }, judged_attempt: 1 };

function confirmed() {
  return itemRow("confirmed", {
    source_event_id: 701,
    intent_id: "answer-intent",
    acted_at: originalAt,
    read_back: { answer: { selected: ["Hold"], at: originalAt } },
    link: ask,
  });
}

function priorReport(day: string, actKeys?: string[], state = "local") {
  return row("daily_report", {
    day,
    at: `${day}T03:01:00Z`,
    state,
    acts: actKeys?.length ?? 1,
    act_keys: actKeys,
  });
}

test("buyer control: a verified deployment reversal is a second act with its own source time and verdict", async () => {
  const pending = deployment(undefined, {
    at: "2026-11-05T13:01:00Z",
    state: "undo_pending",
    undo_state: "pending",
  });
  const reversed = deployment(rejection);
  const retry = deployment(rejection, { at: "2026-11-05T15:00:00Z" });
  const result = await report([retry, pending, reversed]);
  expect(result.acts).toBe(2);
  expect(new Set(result.actKeys).size).toBe(2);
  const linkedRun = `[https://github.com/example/service/actions/runs/41\\#environment-8](${githubRun})`;
  const originalLine = `Proxy act at ${originalAt} on ${linkedRun}. Verdict: approve. [Act receipt](${githubRun})`;
  const undoLine = `Reversal at ${undoAt} on ${linkedRun}. Verdict: rejected. [Reversal receipt](${rejectionLink})`;
  expect(result.body).toContain(originalLine);
  expect(result.body).toContain(undoLine);
  expect(result.body.indexOf(originalLine)).toBeLessThan(result.body.indexOf(undoLine));
});

test.each([
  ["missing readback", undefined, "reversed"],
  [
    "unrelated readback",
    { review: { id: 642, state: "approved", created_at: undoAt } },
    "reversed",
  ],
  [
    "failed verification with a matching-looking review",
    rejection,
    "The reversal could not be confirmed",
  ],
] as const)("a stale deployment with %s only reports the original", async (_name, proof, state) => {
  const result = await report([deployment(proof, { undo_state: state })]);
  expect(result.acts).toBe(1);
  expect(result.body).not.toContain("Reversal receipt");
});

test("a deployment reversal stays reportable when GitHub exposes only the gate and no decision timestamp", async () => {
  const proof = {
    ...rejection,
    review: {
      state: "rejected",
      comment: rejectedReview.comment,
      environments: rejectedReview.environments,
      user: rejectedReview.user,
    },
  };
  const result = await report([deployment(proof)]);
  expect(result.acts).toBe(2);
  expect(result.body).toContain(`Verdict: rejected. [Reversal receipt](${githubRun})`);
  expect(result.body).toContain(`Source time unavailable. Recorded at ${recordedAt}.`);
});

test("a verified dismissal uses the timeline event ID and time, separately from the submitted review", async () => {
  const original = { id: 581, state: "APPROVED", submitted_at: originalAt, html_url: reviewLink };
  const dismissal = {
    id: 761,
    event: "review_dismissed",
    created_at: undoAt,
    actor: { login: owner.github },
    dismissed_review: {
      review_id: 581,
      dismissal_message: "The owner's proxy withdrew its stale review.",
    },
  };
  const reversed = itemRow("stale_caught", {
    kind: "code_owner_reviews",
    item: pull,
    link: reviewLink,
    source_id: "581",
    action: "approve",
    intent_id: "review-intent",
    acted_at: originalAt,
    read_back: { review: original },
    undo_state: "reversed",
    undo_read_back: { review: { ...original, state: "DISMISSED" }, dismissal },
  });
  const result = await report([reversed]);
  expect(result.acts).toBe(2);
  expect(result.body).toContain(`Verdict: approve. [Act receipt](${reviewLink})`);
  expect(result.body).toContain(
    `Reversal at ${undoAt} on [${pull}](${pull}). Verdict: dismissed. [Reversal receipt](${pull}#event-761)`
  );
});

test("an original and its undo fall in separate report windows, even with unordered retries and keyless history", async () => {
  const boundary = to.toISOString();
  const undo = { ...rejection, review: { ...rejectedReview, created_at: boundary } };
  const pending = deployment(undefined, { undo_state: "pending", at: originalAt });
  const reversed = deployment(undo, { at: "2026-11-06T08:00:00Z" });
  const alreadyCovered = confirmed();
  const legacy = priorReport("2026-11-06");
  const first = await report([reversed, pending]);
  expect(first.acts).toBe(1);
  expect(first.body).not.toContain("Reversal receipt");
  const laterWindow = { from: to, to: new Date("2026-11-07T03:00:00Z") };
  const history = [reversed, alreadyCovered, legacy, pending];
  const later = await report(history, laterWindow);
  expect(later.acts).toBe(2);
  expect(later.body).not.toContain("ids=701");
  expect(later.body).toContain(`Reversal at ${boundary}`);
  const manifest = priorReport("2026-11-07", later.actKeys, "sent");
  expect((await report([reversed, pending, manifest])).acts).toBe(0);
  const next = await report([...history, manifest], {
    from: laterWindow.to,
    to: new Date("2026-11-08T03:00:00Z"),
  });
  expect(next.acts).toBe(0);
});

test("buyer control: the report names DISPATCH_PUBLIC_URL when a mapped IPv6 literal cannot open receipts", async () => {
  const result = await report([confirmed()], { dispatchOrigin: "https://[::ffff:127.0.0.1]:8766" });
  expect(result.acts).toBe(1);
  expect(result.body).toContain("DISPATCH_PUBLIC_URL");
  expect(result.body).toContain("Exact act receipt unavailable");
  expect(result.body).not.toContain("events?ids=701");
});

const follow = {
  step: "deployment_success",
  since: originalAt,
  decision: { at: originalAt },
};
const verdict = { verdict: "act", act_text: "Wait for review" };
const principle = row("principle_line", { destination: "report", line: "Ask before deploying" });
const mustRetire = row("principle_line", { destination: "report", line: "Retire this principle" });
const original = confirmed();
const correction = itemRow("owner_answer", {
  actor: `person:${owner.email}`,
  source: "daily_review",
  trigger: "correction",
  answered_at: originalAt,
  answer: "Record this edit",
  cost: 0.07,
});
const repair = { repair_of: original.id, correction_id: correction.id };
const attempt = itemRow("review_repair_attempt", {
  ...repair,
  stage: "repair",
  write_request: {
    source: "dispatch",
    authority: "owner",
    path: "/api/v1/asks/4dbcfc25-3f8a-4a4f-98d6-bafa8941e2fd/answer",
  },
});
const checkpoint = itemRow("review_repair_attempt", {
  ...repair,
  stage: "repaired",
  attempt_id: attempt.id,
  receipt: { id: "answered-again", at: undoAt, link: ask, decision: "Defer", source_event_id: 702 },
});

interface ReportCase {
  name: string;
  records: ProxyEntry[];
  acts?: number;
  includes?: string[];
  excludes?: string[];
}

const cases: ReportCase[] = [
  {
    name: "confirmed, including legacy receipt and verdict",
    records: [
      itemRow("verdict", verdict),
      itemRow("confirmed", {
        receipt: { id: "older-answer", link: "dispatch://FIX-10/answer/older-answer" },
      }),
    ],
    acts: 1,
    includes: ["Verdict: Wait for review. [Act receipt](dispatch://FIX-10/answer/older-answer)"],
  },
  {
    name: "stale without an accepted write",
    records: [
      itemRow("stale_caught", { undo_state: "unavailable", reason: "The ask was already closed" }),
    ],
    excludes: [ask],
  },
  {
    name: "verified owner repair checkpoint before notice or terminal row",
    records: [
      checkpoint,
      correction,
      attempt,
      original,
      itemRow("review_repair_attempt", { ...checkpoint, id: undefined }),
    ],
    acts: 2,
    includes: ["Verdict: Hold.", `Corrected act at ${undoAt}`, "Verdict: Defer.", "events?ids=702"],
  },
  {
    name: "unverified or session-authority repair and notice stages",
    records: [
      itemRow("review_repair_attempt", {
        ...repair,
        stage: "repair",
        write_request: { source: "github", authority: "session" },
      }),
      checkpoint,
      itemRow("review_repair_attempt", { ...repair, stage: "notice" }),
      itemRow("review_repair_attempt", { ...repair, stage: "done", repair: checkpoint.receipt }),
      row("review_repaired", {
        kind: "questions",
        entry_id: original.id,
        repair: checkpoint.receipt,
      }),
    ],
    excludes: [ask, "Corrected act"],
  },
  {
    name: "native owner answer and its derived correction label",
    records: [
      itemRow("verdict", verdict),
      itemRow("owner_answer", {
        event_id: 703,
        owner_answer: { user: owner.email, at: undoAt, selected: ["Go"] },
      }),
      itemRow("owner_answer", {
        actor: `person:${owner.email}`,
        source: "dispatch",
        trigger: "correction",
        answer_event_id: "703",
        answer: "duplicate answer",
      }),
    ],
    includes: ["Go. Proxy verdict: Wait for review."],
    excludes: ["duplicate answer"],
  },
  {
    name: "legacy personal answer and manual cover act",
    records: [
      itemRow("owner_answer", { actor: `person:${owner.email}`, answer: "Personal choice" }),
      itemRow("cover_act", {
        actor: "manual_cover",
        answer: "Cover choice",
        link: "dispatch://FIX-10/answer/manual",
      }),
      itemRow("owner_answer", { source: "manual_cover", answer: "Legacy cover choice" }),
    ],
    includes: ["Personal choice", "Manual cover on", "Cover choice", "Legacy cover choice"],
    excludes: ["no attributable manual cover acts"],
  },
  {
    name: "proxy-written native answer excluded from personal comparison",
    records: [
      itemRow("owner_answer", {
        event_id: 704,
        owner_answer: {
          user: owner.email,
          selected: ["Proxy wrote this"],
          act: { session: "fixture" },
        },
      }),
    ],
    excludes: ["Proxy wrote this", ask],
  },
  {
    name: "follow completion and second stall",
    records: [
      itemRow("followed", {
        kind: "deployments",
        item: githubRun,
        follow,
        completed_at: undoAt,
        duration_ms: 3_600_000,
        evidence: "https://github.com/example/service/actions/runs/41/job/822",
      }),
      itemRow("followed", {
        kind: "deployments",
        item: githubRun,
        follow,
        stalls: 2,
        cause: { reason: "waiting_for_job", evidence: githubRun },
      }),
    ],
    includes: ["Stalled twice:", "waiting for job", "reached deployment success after 60 minutes"],
  },
  {
    name: "legacy prose principles are absent even when the report includes a confirmed act",
    records: [
      principle,
      original,
      mustRetire,
      row("principle_retired", { line_id: mustRetire.id }),
      row("principle_line", { destination: "instructions", line: "A private instruction" }),
      row("principle_line", {
        destination: "report",
        line: "Future policy",
        replaces: principle.id,
        at: to.toISOString(),
      }),
    ],
    acts: 1,
    includes: ["events?ids=701"],
    excludes: [
      "Ask before deploying",
      "Retire this principle",
      "A private instruction",
      "Future policy",
    ],
  },
  {
    name: "draft report manifest, verdict, retry and owner correction cost",
    records: [
      itemRow("verdict_before", {
        verdict_before: verdict,
        verdict_before_hash: hashVerdict(verdict),
      }),
      itemRow("verdict", { ...verdict, cost: 0.25 }),
      itemRow("retry", { cost: 0.18 }),
      correction,
      priorReport(
        "2026-11-05",
        ['["questions","dispatch://FIX-10/ask/4dbcfc25-3f8a-4a4f-98d6-bafa8941e2fd","701"]'],
        "posting"
      ),
      original,
    ],
    acts: 1,
    includes: ["Model cost: $0.5000.", "events?ids=701"],
    excludes: ["Record this edit"],
  },
];

test.each(cases)(
  "report row matrix: $name",
  async ({ records, acts = 0, includes = [], excludes = [] }) => {
    const result = await report(records);
    expect(result.acts).toBe(acts);
    expect(result.actKeys).toHaveLength(acts);
    for (const text of includes) expect(result.body).toContain(text);
    for (const text of excludes) expect(result.body).not.toContain(text);
  }
);

test.each([
  "found",
  "slot_free",
  "judging",
  "owner_wait",
  "intent",
  "sending",
  "sent",
  "unknown",
  "cancelled",
  "next_due",
  "decision_observed",
  "deployment_pending",
  "follow_claim",
  "start",
  "stop",
  "ledger_switch",
  "cursor",
  "wake",
  "report",
  "grant_status",
  "grant_request",
  "principle_target",
  "principle_update",
  "learning_skipped",
  "learning_attribution",
  "mode_hold",
  "mode_hold_cleared",
  "round",
  "shadow_report",
  "handled",
  "event_wait",
  "source_read",
  "daily_review",
  "review_comment",
  "review_comment_done",
  "review_unreviewed",
  "review_withdrawn",
  "mode_hold_ask",
  "mode_hold_notice",
])(
  "bookkeeping row %s never becomes an act even when it carries an item and copied receipt",
  async (type) => {
    const result = await report([itemRow(type, { ...original, id: undefined, type })]);
    expect(result.acts).toBe(0);
    expect(result.body).not.toContain(ask);
  }
);

test("manual cover cutoff is bookkeeping", async () => {
  const result = await report([row("cover_cutoff", { kind: "questions", actor: "manual_cover" })]);
  expect(result.acts).toBe(0);
  expect(result.body).toContain("no attributable manual cover acts");
});
