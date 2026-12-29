import { readFileSync } from "node:fs";
import { parseArgs } from "node:util";
import {
  ALL_NEW_RULES,
  type AllRules,
  BUDGET_ALL,
  describeViolation,
  explore,
  FULL_UNIVERSE,
  FULL_UNIVERSE_SCOPE,
  mergedStateCount,
  PLAN150_RULES,
  peakMemory,
  recordRuleSearches,
  type Root,
  type Scope,
  type SearchResult,
  SMALL_UNIVERSE,
  sampleMemory,
  scenarioRoots,
  scopeOf,
  smallRoots,
  TESTER_UNIVERSE,
  TODAY_RULES,
  walk,
} from "../test/role-authority-explorer";

interface Universe {
  readonly searches: (rules: AllRules) => readonly { readonly root: Root; readonly scope: Scope }[];
  readonly depth: number;
}

const UNIVERSES: Readonly<Record<string, Universe>> = {
  small: {
    searches: (rules) => smallRoots(rules).map((root) => ({ root, scope: SMALL_UNIVERSE })),
    depth: 10,
  },
  tester: {
    searches: (rules) => scenarioRoots(rules).map((root) => ({ root, scope: TESTER_UNIVERSE })),
    depth: 8,
  },
  full: {
    searches: (rules) => scenarioRoots(rules).map((root) => ({ root, scope: FULL_UNIVERSE })),
    depth: 4,
  },
  record: { searches: recordRuleSearches, depth: 6 },
};

const RULE_SETS: Readonly<Record<string, { readonly rules: AllRules; readonly name: string }>> = {
  new: { rules: ALL_NEW_RULES, name: "the new rules" },
  today: { rules: TODAY_RULES, name: "today's rules" },
  plan150: { rules: PLAN150_RULES, name: "the Plan150 rules" },
};

const CONTROLS: Readonly<Record<string, Readonly<Record<string, string>>>> = {
  today: { "withheld beta (excluding)": "I2", "finding C setup": "I4" },
  plan150: { "open beta covering owed T": "I1" },
};

function refuse(message: string): never {
  console.error(message);
  process.exit(2);
}

const { values } = (() => {
  try {
    return parseArgs({
      options: {
        universe: { type: "string" },
        root: { type: "string" },
        rules: { type: "string" },
        depth: { type: "string" },
        "verify-split": { type: "string" },
        seeds: { type: "string" },
      },
      strict: true,
    });
  } catch (error) {
    return refuse(String(error));
  }
})();

if (values.seeds !== undefined) {
  const seeds = values.seeds.split(",").map(Number);
  if (seeds.length === 0 || seeds.some((seed) => !Number.isSafeInteger(seed) || seed < 0))
    refuse("--seeds takes comma-separated nonnegative safe integers");
  const scope = scopeOf(
    Object.fromEntries(Object.keys(BUDGET_ALL).map((key) => [key, 3])),
    FULL_UNIVERSE_SCOPE
  );
  let holds = true;
  for (const root of scenarioRoots(ALL_NEW_RULES))
    for (const seed of seeds) {
      const found = walk(root, ALL_NEW_RULES, scope, seed, 40);
      console.log(`${root.name} seed ${seed}: ${found === undefined ? "none" : describeViolation(found)}`);
      holds &&= found === undefined;
    }
  console.log(holds ? "PASS" : "FAIL");
  process.exit(holds ? 0 : 1);
}

const universe = UNIVERSES[values.universe ?? ""];
if (universe === undefined) refuse(`--universe takes ${Object.keys(UNIVERSES).join(", ")}`);
const ruleSet = RULE_SETS[values.rules ?? ""];
if (ruleSet === undefined) refuse(`--rules takes ${Object.keys(RULE_SETS).join(", ")}`);
const searches = universe.searches(ruleSet.rules);
const selected = searches.find((candidate) => candidate.root.name === values.root);
if (selected === undefined)
  refuse(`--root takes one of: ${searches.map(({ root }) => JSON.stringify(root.name)).join(", ")}`);
const { root, scope } = selected;
const target = values.rules === "new" ? undefined : CONTROLS[values.rules ?? ""]?.[root.name];
if (values.rules !== "new" && target === undefined)
  refuse(`${ruleSet.name} run only as a control, and ${JSON.stringify(root.name)} has none`);
const depth = values.depth === undefined ? universe.depth : Number(values.depth);
if (!Number.isInteger(depth) || depth < 1 || depth > 255)
  refuse(`--depth takes an integer from 1 through 255, not ${values.depth}`);
const split = values["verify-split"] === undefined ? undefined : Number(values["verify-split"]);
if (split !== undefined && (!Number.isInteger(split) || split < 2))
  refuse("--verify-split takes an integer of at least 2");
if (split !== undefined && target !== undefined)
  refuse("--verify-split requires --rules new");

const search = {
  rules: ruleSet.rules,
  roots: [root],
  scope,
  depth,
  ...(target === undefined ? {} : { target }),
};
const result = explore({ ...search, collectKeys: split !== undefined });
sampleMemory();
const line = readFileSync("/proc/self/status", "utf8")
  .split("\n")
  .find((entry) => entry.startsWith("VmHWM:"));
const kib = line === undefined ? undefined : Number.parseInt(line.slice("VmHWM:".length), 10);
const peak = kib === undefined || Number.isNaN(kib)
  ? `${Math.round(peakMemory() / 1048576)} MiB (sampled RSS; no VmHWM here)`
  : `${Math.round(kib / 1024)} MiB (VmHWM)`;
const found = result.violations[0];
console.log(
  `${values.universe} universe, root ${JSON.stringify(root.name)}, ${ruleSet.name}${target === undefined ? "" : `, control ${target}`}: depth ${result.depth}, states ${result.states}, transitions ${result.transitions}, ${(result.ms / 1000).toFixed(1)} s, violation ${found === undefined ? "none" : found.invariant}, peak RSS ${peak}`
);
if (found !== undefined) console.log(describeViolation(found));
let holds = target === undefined ? found === undefined : found?.invariant === target;
if (split !== undefined) {
  const parts: SearchResult[] = [];
  for (let index = 0; index < split; index += 1) {
    const part = explore({ ...search, partition: { index, count: split }, collectKeys: true });
    parts.push(part);
    console.log(`part ${index + 1}/${split}: depth ${part.depth}, states ${part.states}, transitions ${part.transitions}, ${part.ms} ms`);
    for (const violation of part.violations) console.log(describeViolation(violation));
    holds &&= part.violations.length === 0;
  }
  const merged = mergedStateCount(parts);
  console.log(`merged distinct states ${merged}; whole distinct states ${result.states}`);
  holds &&= merged === result.states;
}
console.log(holds ? "PASS" : "FAIL");
process.exit(holds ? 0 : 1);
