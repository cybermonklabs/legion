import { beforeEach, expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { GraphEntry } from "../graph/entry.ts";
import type { JudgeRun } from "../graph/judge.ts";
import { main } from "../graph/shadow.ts";
import {
  A,
  B,
  CLOSE,
  CONFIG,
  fenced,
  harness,
  openItem,
  readEntries,
  readWakes,
} from "./fixtures/shadow-harness.ts";

const scratch = temporaryDirectories("graph-shadow-isolation");
let state: string;
beforeEach(() => {
  state = scratch();
});

function entries(): GraphEntry[] {
  return readEntries(state);
}

function wakes(): Record<string, unknown>[] {
  return readWakes(state);
}

test.each([
  [
    "a judge that asked for a local file outside its packet",
    { tools: ["read"] },
    "the judge called read; a judge has no tools, so its answer is not used",
  ],
  [
    "a judge that fetched a URL",
    { tools: ["fetch"] },
    "the judge called fetch; a judge has no tools, so its answer is not used",
  ],
  [
    "a judge that was offered a tool",
    { declared: ["read", "write"] },
    "the judge was offered read, write; a judge has no tools, so its answer is not used",
  ],
  [
    "a judge whose stream shows no tool list",
    { declared: null },
    "the judge's stream shows no tool list, so its tools are unknown",
  ],
  [
    "a judge with an advisor beside it",
    { advisor: 1 },
    "an advisor ran beside the judge, so its answer is not used",
  ],
] as [string, Partial<JudgeRun>, string][])("%s is not believed", async (_name, run, reason) => {
  const h = harness({
    answers: {
      [A]: [() => ({ text: fenced(CLOSE), ...run })],
      [B]: [() => ({ text: fenced(CLOSE) })],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(entries().find((e) => e.item === A && e.state !== "in_progress")).toMatchObject({
    state: "retry",
    reason,
  });
  // Control: the same answer from a judge with no tool, no offered tool and no advisor is final.
  expect(entries().find((e) => e.item === B && e.state !== "in_progress")).toMatchObject({
    state: "final",
    verdict: "close",
  });
});

test("a judge run that failed is a retry naming the failure, even with a clean stream and a final answer", async () => {
  const failure = "the judge exited 1: the model refused the request";
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [openItem(B, "2026-11-02")],
    answers: {
      // An empty offered list, no tool, no advisor and every call priced: only `failure` is wrong.
      [A]: [() => ({ text: fenced(CLOSE), declared: [], tools: [], advisor: 0, failure })],
      [B]: [() => ({ text: fenced(CLOSE) })],
    },
  });
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  const ofA = entries().filter((e) => e.item === A);
  expect(ofA.map((e) => e.state)).toEqual(["in_progress", "retry"]);
  expect(ofA.at(-1)?.reason).toBe(failure);
  // Control: the same answer from a run that did not fail is final.
  expect(entries().find((e) => e.item === B && e.state !== "in_progress")).toMatchObject({
    state: "final",
    verdict: "close",
  });
});

test("a judge whose effective settings are not isolated stops the wake before any judge runs", async () => {
  const h = harness({ isolation: "the judge's advisor.enabled is true, not false" });
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(1);
  expect(h.judged).toEqual([]);
  expect(wakes()).toEqual([
    expect.objectContaining({
      ok: false,
      reason: "the judge is not isolated: the judge's advisor.enabled is true, not false",
    }),
  ]);
});

test("the judge's message holds the whole packet, each file under its name", async () => {
  const prompts: string[] = [];
  const h = harness({
    answers: {
      [A]: [
        (_dir, prompt) => {
          prompts.push(prompt);
          return { text: fenced(CLOSE) };
        },
      ],
      [B]: [() => ({ text: fenced(CLOSE) })],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(prompts[0]).toContain("### work-item.json");
  expect(prompts[0]).toContain("### record.md");
  expect(prompts[0]).toContain("Body of questions/a.md.");
  expect(prompts[0]).toContain("Please decide.");
});

test("the config's model goes to the judge", async () => {
  const models: string[] = [];
  const h = harness({
    config: { ...CONFIG, model: "acme/judge-model" },
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
  const judge = h.deps.judge;
  h.deps.judge = async (request) => {
    models.push(request.model);
    return judge(request);
  };
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(models).toEqual(["acme/judge-model", "acme/judge-model"]);
});

test("the judge's settings are read in the directory its packets live in, under the judge's own home", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(h.judgeDirs).toEqual([join(state, "judge-home", "packets")]);
});
