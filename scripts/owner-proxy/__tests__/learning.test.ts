import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { SourceEvent } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  dispatchLesson,
  reportablePrinciples,
} from "../../../skills/owner-proxy/scripts/lib/learning-records.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const owner = "owner@example.test";
const item = "dispatch://TEST-39/ask/891c55f0-a8ad-4da7-a7de-e42f4af12594";
const at = "2026-01-02T13:30:00.000Z";
const revision = "2026-01-02T12:00:00.000Z";
const event: SourceEvent = {
  id: 103,
  at,
  state: "closed",
  item: { item, project: "TEST", revision, arrived: revision },
  ownerAnswer: { user: owner, selected: ["Keep"], text: "Use the reversible option.", at },
};
const prior = {
  ...event.item,
  id: "01KDX2C4000000000000000000",
  at: revision,
  kind: "questions",
};

test("an attributable native answer provides the exact answer link and can teach before the proxy acts", () => {
  const lesson = dispatchLesson(event, "questions", owner, []);
  expect(lesson).toMatchObject({
    trigger: "direct",
    link: item,
    answer: "Use the reversible option.",
    actor: `person:${owner}`,
  });
  expect(
    dispatchLesson(
      { ...event, ownerAnswer: { ...(event.ownerAnswer as object), act: { session: "cover" } } },
      "questions",
      owner,
      []
    )
  ).toBeUndefined();
});

test("an answer to a learning review uses the same ask ID in a slug or UUID reference", () => {
  const id = "e1bac3ee-2220-40cc-baff-058ae2ea24cc";
  const observed = {
    ...event,
    item: {
      ...event.item,
      item: `dispatch://TEST/artifact/0359ad00-6e4d-4ed9-933e-84bf404de406/ask/${id}`,
    },
  };
  const publication = {
    ...prior,
    type: "principle_update",
    destination: "document",
    review_ask: `dispatch://TEST/artifact/principles-md/ask/${id}`,
  };
  expect(dispatchLesson(observed, "questions", owner, [])).toMatchObject({ trigger: "direct" });
  expect(dispatchLesson(observed, "questions", owner, [publication])).toBeUndefined();
  expect(dispatchLesson(event, "questions", owner, [publication])).toMatchObject({
    trigger: "direct",
  });
});

test("an agreeing sample never falls through to the direct-answer trigger", () => {
  const sample = { ...prior, type: "verdict", verdict: "act", sample: true, selected: ["Keep"] };
  expect(dispatchLesson(event, "questions", owner, [sample])).toBeUndefined();
  const different = dispatchLesson(event, "questions", owner, [
    { ...sample, selected: ["Revert"] },
  ]);
  expect(different).toMatchObject({ trigger: "sampled_disagreement", corrects: sample.id });
});

test("an approval teaches when the owner disagrees with a sampled request for changes", () => {
  const sample = {
    ...prior,
    kind: "approvals",
    type: "verdict",
    verdict: "act",
    sample: true,
    action: "request_changes",
  };
  const deciding = { ...event, ownerAnswer: { user: owner, selected: ["Approve"], at } };
  expect(dispatchLesson(deciding, "approvals", owner, [sample])).toMatchObject({
    trigger: "sampled_disagreement",
    corrects: sample.id,
  });
  const agreeing = { ...deciding, ownerAnswer: { user: owner, selected: ["Request changes"], at } };
  expect(dispatchLesson(agreeing, "approvals", owner, [sample])).toBeUndefined();
});

const earlierAct = {
  ...prior,
  type: "confirmed",
  id: "01KDX2C4000000000000000001",
  judge_session: "judge-that-answered",
};
const earlierVerdict = {
  ...prior,
  type: "verdict",
  verdict: "act",
  sample: false,
  selected: ["Revert"],
};
const earlierAnswer = {
  id: "b54ba03c-8497-4ff5-959e-c7cc67f25411",
  user: owner,
  selected: ["Revert"],
};

test("a native correction links the exact confirmed source answer it superseded", () => {
  const confirmed = { ...earlierAct, receipt: { answer: earlierAnswer } };
  const changed = { ...event, previousAnswer: earlierAnswer };
  expect(dispatchLesson(changed, "questions", owner, [earlierVerdict, confirmed])).toMatchObject({
    trigger: "correction",
    corrects: confirmed.id,
    previous_answer: earlierAnswer,
  });
});

test("an intervening answer on a reopened ask cannot teach as a correction of the proxy", () => {
  const confirmed = { ...earlierAct, receipt: { answer: earlierAnswer } };
  const reopened = {
    ...event,
    previousAnswer: { ...earlierAnswer, id: "fcacbcef-9d9e-415c-9a1d-881e5737613c" },
  };
  expect(dispatchLesson(reopened, "questions", owner, [earlierVerdict, confirmed])).toBeUndefined();
  expect(dispatchLesson(event, "questions", owner, [earlierVerdict, confirmed])).toBeUndefined();
});

test("a replaced answer without an ID must carry the confirmed judge's proven session", () => {
  const previous = { user: owner, selected: ["Revert"] };
  const proved = {
    ...event,
    previousAnswer: {
      ...previous,
      act: { session: earlierAct.judge_session, session_proven: true },
    },
  };
  const merelyNamed = {
    ...event,
    previousAnswer: { ...previous, act: { session: earlierAct.judge_session } },
  };
  expect(dispatchLesson(proved, "questions", owner, [earlierVerdict, earlierAct])).toMatchObject({
    trigger: "correction",
    corrects: earlierAct.id,
  });
  expect(
    dispatchLesson(merelyNamed, "questions", owner, [earlierVerdict, earlierAct])
  ).toBeUndefined();
});

test("matching the actual confirmed answer teaches nothing even if the earlier verdict differs", () => {
  const applied = { ...earlierAnswer, selected: ["Keep"], text: "Use the reversible option." };
  const confirmed = { ...earlierAct, receipt: { answer: applied } };
  const agreeing = { ...event, previousAnswer: applied };
  expect(dispatchLesson(agreeing, "questions", owner, [earlierVerdict, confirmed])).toBeUndefined();
});

test("report-only learning survives rollover and stops once the original entry is retired", async () => {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-learning-"));
  try {
    const ledger = openLedger(join(dir, "ledger.md"));
    const fields = { kind: "proxy", project: "TEST", session: "session", actor: "agent:session" };
    const line = await ledger.append(
      newEntry({
        ...fields,
        type: "principle_line",
        at,
        answer_id: prior.id,
        answer_link: item,
        line: "Use the reversible option.",
        destination: "report",
      })
    );
    const newer = "2026-01-04T13:30:00.000Z";
    await ledger.append(newEntry({ ...fields, type: "wake", at: newer }));
    expect(
      reportablePrinciples(await ledger.readDays(undefined, newer.slice(0, 10))).map(
        (entry) => entry.line
      )
    ).toEqual([line.line]);
    await ledger.append(
      newEntry({
        ...fields,
        type: "principle_retired",
        at: newer,
        principle_id: line.id,
        reason: "replaced",
      })
    );
    expect(reportablePrinciples(await ledger.readDays())).toEqual([]);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});
