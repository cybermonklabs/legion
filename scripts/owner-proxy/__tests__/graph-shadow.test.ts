import { beforeEach, expect, test } from "bun:test";
import { existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { refusalOf } from "../../owner-proxy-audit/backtest-judge.ts";
import { graphAskPath } from "../graph/ask-marker.ts";
import type { GraphEntry } from "../graph/entry.ts";
import { sha256Hex } from "../graph/frontmatter.ts";
import { main, RUNNER_CTX_SESSION } from "../graph/shadow.ts";
import {
  A,
  ASK,
  B,
  byItem,
  CLOSE,
  CONFIG,
  fenced,
  harness,
  openItem,
  RUNNER_SESSION_ID,
  readEntries,
  readWakes,
  recordText,
} from "./fixtures/shadow-harness.ts";

const scratch = temporaryDirectories("graph-shadow");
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

test("every ctx call of the runner carries the runner's own ctx session, so a graph commit by it is named", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(h.sessions.length).toBeGreaterThan(0);
  expect(new Set(h.sessions)).toEqual(new Set([RUNNER_CTX_SESSION]));
});

test("a shadow wake judges at most two items, oldest first, and logs the verdict each would take", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(ASK) })] },
  });
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  expect([...h.judged].sort()).toEqual([A, B]);
  const finals = byItem(entries().filter((e) => e.state === "final"));
  expect(finals.map((e) => [e.item, e.verdict, e.mode])).toEqual([
    [A, "close", "shadow"],
    [B, "ask", "shadow"],
  ]);
  expect(finals[0]).toMatchObject({
    revision: sha256Hex(recordText(A)),
    roles: ["owner", "waiting_on"],
    sha_after: null,
  });
  expect(finals[0]?.session).toMatch(/^judge-\d$/);
  expect(byItem(entries().filter((e) => e.state === "in_progress")).map((e) => e.item)).toEqual([
    A,
    B,
  ]);
  expect(wakes()).toEqual([
    expect.objectContaining({
      at: "2026-12-10T12:00:00.000Z",
      source: "graph_items",
      ok: true,
      owner: [A],
      waiting_on: [A, B, "questions/c.md"],
      items: 3,
      listed: [A, B],
      running: 0,
      waiting: 1,
      dispatch_actor: { kind: "session", id: RUNNER_SESSION_ID },
    }),
  ]);
  expect(
    existsSync(join(state, "judge-home", "packets", finals[0]?.id as string, "record.md"))
  ).toBe(true);
});

test("an ask verdict's question carries the marker line, and the ask is the records project's", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(ASK) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  const ask = entries().find((e) => e.verdict === "ask");
  expect(ask?.act).toMatchObject({ type: "ask", project: "REC", ask_id: null, reused: false });
  expect(ask?.act?.type === "ask" && ask.act.question.split("\n")).toContain(
    `Owner proxy graph item: ${A}`
  );
});

test("a marker line naming another record is dropped, so the ask names only its own record", async () => {
  const question = `${ASK.act.question}\n\nOwner proxy graph item: questions/other.md`;
  const h = harness({
    answers: {
      [A]: [() => ({ text: fenced({ ...ASK, act: { ...ASK.act, question } }) })],
      [B]: [() => ({ text: fenced(CLOSE) })],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  const ask = entries().find((e) => e.item === A && e.verdict === "ask");
  const text = ask?.act?.type === "ask" ? ask.act.question : "";
  expect(graphAskPath(text)).toBe(A);
  expect(text.split("\n").filter((l) => l.startsWith("Owner proxy graph item:"))).toEqual([
    `Owner proxy graph item: ${A}`,
  ]);
});

test("an answer with no verdict is a retry entry, which the next wake resumes under the same id", async () => {
  const h = harness({
    answers: {
      [A]: [
        () => ({
          text: fenced({
            verdict: null,
            act: null,
            evidence: [],
            reason: "The thread is cut off.",
          }),
        }),
        () => ({ text: fenced(CLOSE) }),
      ],
      [B]: [() => ({ text: fenced(CLOSE) })],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  const retry = entries().find((e) => e.state === "retry");
  expect(retry).toMatchObject({ item: A, reason: "The thread is cut off." });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect([...h.judged].sort()).toEqual([A, A, B, "questions/c.md"]);
  const latestA = entries()
    .filter((e) => e.item === A)
    .at(-1);
  expect(latestA).toMatchObject({ state: "final", id: retry?.id });
});

test("an act the entry refuses is a retry entry with the refusal", async () => {
  const h = harness({
    answers: {
      [A]: [
        () => ({ text: fenced({ ...CLOSE, act: { type: "link", urls: [] }, verdict: "link" }) }),
      ],
      [B]: [() => ({ text: fenced(CLOSE) })],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(entries().find((e) => e.item === A && e.state === "retry")?.reason).toBe(
    "the judge's answer is refused: a link act needs at least one URL"
  );
});

test("an unreadable graph read is logged and judges nothing", async () => {
  const h = harness({ owner: { code: 1, stdout: "", stderr: "", timedOut: false } });
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(1);
  expect(h.judged).toEqual([]);
  expect(wakes()).toEqual([
    expect.objectContaining({ ok: false, reason: "ctx open --owner exited 1" }),
  ]);
});

test("decide is refused, and a config without the kind reads as off", async () => {
  const decide = harness({ config: { ...CONFIG, kinds: { graph_items: "decide" } } });
  expect(await main(["wake", "--config", "c.yaml", "--state", state], decide.deps)).toBe(2);
  expect(decide.output.join("\n")).toContain("judges in shadow only");
  const off = harness({ config: { ...CONFIG, kinds: {} } });
  expect(await main(["wake", "--config", "c.yaml", "--state", state], off.deps)).toBe(0);
  expect(off.output).toEqual(["graph_items: off (not in config)"]);
});

test.each([
  ["no question", ""],
  ["a question that is only the marker line", `Owner proxy graph item: ${A}`],
  ["the marker line with blank lines", `\n\nOwner proxy graph item: ${A}\n`],
])("an ask with %s is refused, never an ask of the marker line alone", async (_name, question) => {
  const h = harness({
    answers: {
      [A]: [() => ({ text: fenced({ ...ASK, act: { ...ASK.act, question } }) })],
      [B]: [() => ({ text: fenced(CLOSE) })],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(entries().find((e) => e.item === A && e.state !== "in_progress")).toMatchObject({
    state: "retry",
    reason: "the judge's answer is refused: act.question must not be empty",
  });
});

test("github orgs that are not a list refuse the config, never read as no organization", async () => {
  const h = harness({ config: { ...CONFIG, github: { orgs: "acme", teams: [] } } });
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(2);
  expect(h.output).toEqual([
    "graph_items: the config is refused: github.orgs, github.teams and always_ask must be lists of text, and model text",
  ]);
});

test("a judge crash records retry and lets the other judge finish before the wake returns", async () => {
  const h = harness({
    answers: {
      [A]: [
        () => {
          throw new Error("judge unavailable");
        },
      ],
      [B]: [() => ({ text: fenced(CLOSE) })],
    },
  });
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  expect(entries().find((e) => e.item === A && e.state === "retry")?.reason).toContain(
    "judge unavailable"
  );
  expect(entries().find((e) => e.item === B && e.state === "final")?.verdict).toBe("close");
});

test("resumed judgements preserve every run and packet and count all costs", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [() => ({ text: "not JSON" }), () => ({ text: fenced(CLOSE) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  const id = entries()[0]?.id as string;
  const packet = join(state, "judge-home", "packets", id);
  const original = readdirSync(packet);
  writeFileSync(join(packet, "first-attempt.txt"), "first attempt evidence");
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(readFileSync(join(packet, "first-attempt.txt"), "utf8")).toBe("first attempt evidence");
  expect(readdirSync(join(state, "judgements")).length).toBe(2);
  expect(original).toContain("record.md");
  h.output.length = 0;
  await main(["report", "--state", state], h.deps);
  expect(h.output.join("\n")).toContain("Judge cost: $0.20 over 2 judge runs");
});

test("malformed project rows make the wake unreadable instead of hiding known issue keys", async () => {
  const h = harness();
  const get = h.deps.dispatchGet;
  h.deps.dispatchGet = async (path) =>
    path === "/api/v1/projects" ? { status: 200, body: [null] } : get(path);
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(1);
  expect(h.judged).toEqual([]);
  expect(wakes().at(-1)?.ok).toBe(false);
});

test("a project row with no default_repo key is a project with no repository, never unreadable", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
  const get = h.deps.dispatchGet;
  h.deps.dispatchGet = async (path) =>
    path === "/api/v1/projects"
      ? { status: 200, body: [{ key: "REC" }, { key: "ACME", default_repo: "acme/app" }] }
      : get(path);
  expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  expect(wakes().at(-1)?.ok).toBe(true);
});

test.each([
  { ...CLOSE, act: null },
  { ...CLOSE, act: { type: "link", urls: ["https://dispatch.example/issues/ACME-3"] } },
  { ...CLOSE, act: { ...CLOSE.act, evidence: "not an evidence object" } },
  { ...CLOSE, verdict: "link", act: { type: "link", urls: [""] } },
])("a malformed judge act is retried rather than recorded as a final verdict", async (answer) => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [() => ({ text: fenced(answer) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(entries().at(-1)).toMatchObject({
    state: "retry",
    reason: expect.stringContaining("the judge's answer is refused"),
  });
});

test.each([
  ["no JSON answer", "I cannot tell."],
  ["needs that are no object", fenced({ verdict: null, needs: "everything" })],
  ["needs past the limit", fenced({ verdict: null, needs: { search: ["a", "b", "c", "d"] } })],
  ["needs beside a verdict", fenced({ ...CLOSE, needs: { issues: ["ACME-7"] } })],
  [
    "a link act with no URL",
    fenced({ ...CLOSE, verdict: "link", act: { type: "link", urls: [] } }),
  ],
  ["an act of another type than the verdict", fenced({ ...CLOSE, verdict: "link" })],
  ["an ask with no question", fenced({ ...ASK, act: { ...ASK.act, question: "" } })],
  [
    "an act whose entry passes 16 KiB in 3-byte characters, its reason under 2,000 characters",
    fenced({ ...CLOSE, reason: "\u2603".repeat(1_999), evidence: ["\u2603".repeat(2_000)] }),
  ],
])("the runner and the backtest refuse the same answer: %s", async (_name, text) => {
  const backtest = refusalOf({ verdict: null, text, excluded: null, models: [] }, A, "REC");
  expect(backtest).not.toBeNull();
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [() => ({ text })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(entries().at(-1)).toMatchObject({ state: "retry", reason: backtest });
});
