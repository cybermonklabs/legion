import { beforeEach, expect, test } from "bun:test";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { Findings } from "../../owner-proxy-audit/findings.ts";
import { checkJudgeRuns } from "../../owner-proxy-audit/state-dir.ts";
import { judgeGraphItem } from "../../../skills/owner-proxy/scripts/kinds/graph-items/judging.ts";
import { A, CLOSE, fenced, LINK, NOW, work } from "./fixtures/graph-kind.ts";
import { judging } from "./fixtures/judging-harness.ts";

const scratch = temporaryDirectories("graph-judging-rounds");
let state: string;
beforeEach(() => {
  state = scratch();
});

const NEEDS = { verdict: null, act: null, evidence: [], reason: "Is it tracked?" };

test("a first-round need is served and the judge chooses in its second round", async () => {
  const j = judging(state, {
    [A]: [
      () => ({
        text: fenced({ ...NEEDS, needs: { search: ["renew contract"], issues: ["ACME-3"] } }),
      }),
      (dir) => {
        expect(readFileSync(join(dir, "search-1.md"), "utf8")).toContain("ACME-3");
        expect(existsSync(join(dir, "dispatch-ACME-3.md"))).toBe(true);
        return { text: fenced(LINK) };
      },
    ],
  });
  expect(await judgeGraphItem(work(A), j.deps)).toBeNull();
  expect(j.calls).toContain("dispatch search renew contract");
  expect(j.prompts).toHaveLength(2);
  expect(j.prompts[0]).not.toContain("### search-1.md");
  expect(j.prompts[1]).toContain("### search-1.md");
  expect(j.recorded.map((e) => [e.state, e.verdict, e.session])).toEqual([
    ["in_progress", null, "parent-session"],
    ["final", "link", "judge-2"],
  ]);
});

test("needs past the search limit are a retry, and no search is sent", async () => {
  const search = ["renew contract", "contract tracking", "renewal issue", "contract owner"];
  const j = judging(state, { [A]: [() => ({ text: fenced({ ...NEEDS, needs: { search } }) })] });
  await judgeGraphItem(work(A), j.deps);
  expect(j.calls.filter((c) => c.startsWith("dispatch search"))).toEqual([]);
  expect(j.recorded.at(-1)).toMatchObject({ state: "retry", reason: expect.stringContaining("3") });
});

test("a verdict beside needs in round two is a retry", async () => {
  const j = judging(state, {
    [A]: [
      () => ({ text: fenced({ ...NEEDS, needs: { search: ["renew contract"] } }) }),
      () => ({ text: fenced({ ...CLOSE, needs: { issues: ["ACME-7"] } }) }),
    ],
  });
  await judgeGraphItem(work(A), j.deps);
  expect(j.recorded.at(-1)).toMatchObject({
    state: "retry",
    reason: expect.stringContaining("needs"),
  });
});

test("needs again in round two are a retry: no round is left to serve them", async () => {
  const needs = () => ({ text: fenced({ ...NEEDS, needs: { search: ["renew contract"] } }) });
  const j = judging(state, { [A]: [needs, needs] });
  await judgeGraphItem(work(A), j.deps);
  expect(j.calls.filter((c) => c.startsWith("dispatch search"))).toHaveLength(1);
  expect(j.calls.filter((c) => c.startsWith("judge"))).toHaveLength(2);
  expect(j.recorded.at(-1)).toMatchObject({
    state: "retry",
    reason: expect.stringContaining("after round one"),
  });
});

test("each round's run is kept under judgements/, named by its entry, for the audit's check", async () => {
  const j = judging(state, {
    [A]: [
      () => ({ text: fenced({ ...NEEDS, needs: { search: ["renew contract"] } }) }),
      () => ({ text: fenced(CLOSE) }),
    ],
  });
  const item = work(A);
  await judgeGraphItem(item, j.deps);
  const names = readdirSync(join(state, "judgements")).sort();
  expect(names).toEqual([`${item.entry_id}-round-1.json`, `${item.entry_id}-round-2.json`]);
  expect(
    JSON.parse(readFileSync(join(state, "judgements", names[1] as string), "utf8"))
  ).toMatchObject({
    item: A,
    entry: item.entry_id,
    mode: "shadow",
    round: 2,
    at: NOW.toISOString(),
    session: "judge-2",
    cost: 0.1,
  });
  const final = j.recorded.filter((e) => e.state === "final");
  const log = {
    source: "test",
    entries: final,
    bad: [],
    whole: new Set<string>(),
    found: 1,
    complete: true,
  };
  const day = { since: new Date(NOW.getTime() - 60_000), until: new Date(NOW.getTime() + 60_000) };
  const findings = new Findings();
  await checkJudgeRuns(state, log, day.since, day.until, findings);
  expect(findings.unknown).toEqual([]);
  expect(findings.lines).toContain("judge runs read: 2; failed before any model call: 0");
  const blind = new Findings();
  await checkJudgeRuns(scratch(), log, day.since, day.until, blind);
  expect(blind.unknown).toEqual([
    expect.stringContaining(`no judge run of entry ${item.entry_id}`),
  ]);
});
