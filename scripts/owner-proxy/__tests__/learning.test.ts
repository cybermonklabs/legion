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

test("an agreeing sample never falls through to the direct-answer trigger", () => {
  const sample = { ...prior, type: "verdict", verdict: "act", sample: true, selected: ["Keep"] };
  expect(dispatchLesson(event, "questions", owner, [sample])).toBeUndefined();
  const different = dispatchLesson(event, "questions", owner, [
    { ...sample, selected: ["Revert"] },
  ]);
  expect(different).toMatchObject({ trigger: "sampled_disagreement", corrects: sample.id });
});

test("a native answer that overturns a confirmed act links the overtaken decision", () => {
  const verdict = {
    ...prior,
    type: "verdict",
    verdict: "act",
    sample: false,
    selected: ["Revert"],
  };
  const confirmed = { ...prior, type: "confirmed", id: "01KDX2C4000000000000000001" };
  expect(dispatchLesson(event, "questions", owner, [verdict, confirmed])).toMatchObject({
    trigger: "correction",
    corrects: confirmed.id,
  });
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
