import { beforeEach, expect, test } from "bun:test";
import { linkSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  modelCostLine,
  readKeptRuns,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/daily-cost.ts";
import { judgeGraphItem } from "../../../skills/owner-proxy/scripts/kinds/graph-items/judging.ts";
import { A, CLOSE, fenced, judgeRun, NOW, work } from "./fixtures/graph-kind.ts";
import { judging } from "./fixtures/judging-harness.ts";

const scratch = temporaryDirectories("graph-daily-cost");
let state: string;
beforeEach(() => {
  state = scratch();
});

const DAY = "2026-12-10";

function keep(name: string, over: Record<string, unknown>): void {
  mkdirSync(join(state, "judgements"), { recursive: true });
  const run = {
    item: A,
    entry: "e1",
    mode: "shadow",
    round: 1,
    at: NOW.toISOString(),
    ...judgeRun(),
    ...over,
  };
  writeFileSync(join(state, "judgements", name), JSON.stringify(run));
}

test("the model cost counts every round the parent kept, a retried judgement's too", async () => {
  const j = judging(state, {
    [A]: [() => ({ text: "not JSON" }), () => ({ text: fenced(CLOSE) })],
  });
  await judgeGraphItem(work(A), j.deps);
  await judgeGraphItem(work(A, { reason: "resume" }), j.deps);
  expect(modelCostLine(await readKeptRuns(state), "shadow", DAY)).toBe(
    `graph_items shadow model cost, ${DAY}: $0.20 over 2 judge runs`
  );
});

test("a kept run replaces its file whole, so a killed write never leaves a cut file", async () => {
  keep("entry-questions-a-md-round-1.json", { cost: 9 });
  const before = join(state, "before.json");
  linkSync(join(state, "judgements", "entry-questions-a-md-round-1.json"), before);
  const j = judging(state, { [A]: [() => ({ text: fenced(CLOSE) })] });
  await judgeGraphItem(work(A), j.deps);
  expect(JSON.parse(readFileSync(before, "utf8")).cost).toBe(9);
  expect(readdirSync(join(state, "judgements"))).toEqual(["entry-questions-a-md-round-1.json"]);
  expect(modelCostLine(await readKeptRuns(state), "shadow", DAY)).toContain(
    "$0.10 over 1 judge runs"
  );
});

test("the model cost counts only its own mode's runs of its own day", async () => {
  keep("a-round-1.json", { cost: 0.5 });
  keep("b-round-1.json", { cost: 2, mode: "decide" });
  keep("c-round-1.json", { cost: 4, at: "2026-12-09T23:59:59.000Z" });
  const kept = await readKeptRuns(state);
  expect(modelCostLine(kept, "shadow", DAY)).toBe(
    `graph_items shadow model cost, ${DAY}: $0.50 over 1 judge runs`
  );
  expect(modelCostLine(kept, "decide", DAY)).toBe(
    `graph_items decide model cost, ${DAY}: $2.00 over 1 judge runs`
  );
  expect(modelCostLine(kept, "shadow", "2026-12-09")).toBe(
    "graph_items shadow model cost, 2026-12-09: $4.00 over 1 judge runs"
  );
});

test("the model cost is a floor when a model call carried no price or an advisor ran", async () => {
  keep("a-round-1.json", { unpriced: 1 });
  expect(modelCostLine(await readKeptRuns(state), "shadow", DAY)).toBe(
    `graph_items shadow model cost, ${DAY}: $0.10 over 1 judge runs; 1 model calls carried no price, so the cost is a floor`
  );
  keep("b-round-1.json", { advisor: 2 });
  expect(modelCostLine(await readKeptRuns(state), "shadow", DAY)).toBe(
    `graph_items shadow model cost, ${DAY}: $0.20 over 2 judge runs; 1 model calls carried no price and an advisor ran (2 events) and its calls carry no price, so the cost is a floor`
  );
});

test("a kept run that cannot be counted makes the cost UNKNOWN, never a smaller figure", async () => {
  keep("a-round-1.json", {});
  writeFileSync(join(state, "judgements", "b-round-1.json"), JSON.stringify({ item: A, round: 1 }));
  keep("c-round-1.json", { at: undefined });
  const line = modelCostLine(await readKeptRuns(state), "shadow", DAY);
  expect(line).toBe(
    `graph_items shadow model cost, ${DAY}: UNKNOWN (${join(state, "judgements", "b-round-1.json")} holds no time, mode, cost and tool counts; 1 more)`
  );
});

test("a state directory with no judgements has no cost", async () => {
  expect(modelCostLine(await readKeptRuns(state), "shadow", DAY)).toBe(
    `graph_items shadow model cost, ${DAY}: $0.00 over 0 judge runs`
  );
});
