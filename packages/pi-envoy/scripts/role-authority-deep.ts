/**
 * One deep search of the role-authority model, as recorded evidence too large for a permanent test case.
 *
 * Usage, from `packages/pi-envoy`:
 *   bun scripts/role-authority-deep.ts --universe small|tester --root <name> --rules new|today|plan150 [--depth <n>]
 *
 * The depth defaults to 10 in the small universe of A, C and R1 and to 8 in the tester's universe.
 * Under the new rules the search must find no violation. Today's rules and the Plan150 rules run
 * only as the controls that must fire: today's rules find A (I2) from "withheld beta (excluding)"
 * and C (I4) from "finding C setup", and the Plan150 rules find R1 (I1) from "open beta covering
 * owed T". The run prints one result line, and the counterexample's trace when it finds one. Exit
 * code 0: the run holds; 1: it does not; 2: the arguments are wrong.
 */
import { readFileSync } from "node:fs";
import { parseArgs } from "node:util";
import { NEW_RULES, type Rules } from "../src/role-authority";
import {
  describeViolation,
  explore,
  PLAN150_RULES,
  peakMemory,
  type Root,
  type Scope,
  SMALL_UNIVERSE,
  sampleMemory,
  scenarioRoots,
  smallRoots,
  TESTER_UNIVERSE,
  TODAY_RULES,
  type Violation,
} from "../test/role-authority-explorer";

interface Universe {
  readonly scope: Scope;
  readonly roots: (rules: Rules) => readonly Root[];
  readonly depth: number;
}

const UNIVERSES: Readonly<Record<string, Universe>> = {
  small: { scope: SMALL_UNIVERSE, roots: smallRoots, depth: 10 },
  tester: { scope: TESTER_UNIVERSE, roots: scenarioRoots, depth: 8 },
};

const RULE_SETS: Readonly<Record<string, { readonly rules: Rules; readonly name: string }>> = {
  new: { rules: NEW_RULES, name: "the new rules" },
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
      },
      strict: true,
    });
  } catch (error) {
    return refuse(String(error));
  }
})();

const universe = UNIVERSES[values.universe ?? ""];
if (universe === undefined) refuse(`--universe takes ${Object.keys(UNIVERSES).join(" or ")}`);
const ruleSet = RULE_SETS[values.rules ?? ""];
if (ruleSet === undefined) refuse(`--rules takes ${Object.keys(RULE_SETS).join(", ")}`);
const roots = universe.roots(ruleSet.rules);
const root = roots.find((candidate) => candidate.name === values.root);
if (root === undefined)
  refuse(
    `--root takes one of the ${values.universe} universe's roots: ${roots.map((candidate) => `"${candidate.name}"`).join(", ")}`
  );
const target = values.rules === "new" ? undefined : CONTROLS[values.rules ?? ""]?.[root.name];
if (values.rules !== "new" && target === undefined)
  refuse(`${ruleSet.name} run only as a control, and "${root.name}" has none for them`);
const depth = values.depth === undefined ? universe.depth : Number(values.depth);
if (!Number.isInteger(depth) || depth < 1)
  refuse(`--depth takes a positive integer, not ${values.depth}`);

const result = explore({
  rules: ruleSet.rules,
  roots: [root],
  scope: universe.scope,
  depth,
  ...(target === undefined ? {} : { target }),
});
sampleMemory();

const peak = (): string => {
  const line = readFileSync("/proc/self/status", "utf8")
    .split("\n")
    .find((entry) => entry.startsWith("VmHWM:"));
  const kib = line === undefined ? undefined : Number.parseInt(line.slice("VmHWM:".length), 10);
  return kib === undefined || Number.isNaN(kib)
    ? `${Math.round(peakMemory() / 1048576)} MiB (sampled RSS; no VmHWM here)`
    : `${Math.round(kib / 1024)} MiB (VmHWM)`;
};

const found: Violation | undefined = result.violations[0];
console.log(
  `${values.universe} universe, root "${root.name}", ${ruleSet.name}${target === undefined ? "" : `, control ${target}`}: depth ${result.depth}, states ${result.states}, transitions ${result.transitions}, ${(result.ms / 1000).toFixed(1)} s, violation ${found === undefined ? "none" : found.invariant}, peak RSS ${peak()}`
);
if (found !== undefined) console.log(describeViolation(found));
const holds = target === undefined ? found === undefined : found?.invariant === target;
console.log(holds ? "PASS" : "FAIL");
process.exit(holds ? 0 : 1);
