/**
 * Counts the states where no work can happen, with the reductions R1 and R2 and without them.
 *
 *   MODELS_JAVA=1 bun tests/models/plan-workflow/gen/deadends.ts [--budget SECONDS]
 *
 * R1 (a CI pass that no CI failure can follow lands at the task's last step) and R2 (the
 * witness-only flags behind `WITNESS_FLAGS`) are sound only if they keep every state where no work
 * can happen: each property that the model checks fails at such a state or carries into one
 * (README.md, "Reductions"). A run with R1 and R2 on is a run of the model with both off, so its
 * states where no work can happen are a subset of that model's; equal counts mean equal sets. For
 * INFRA-1232 normal and for the plans of `plans/ci_shape_1232_sample.qnt`, each text, with one
 * failed report for each step and every other bound 0, TLC counts the distinct states of a module
 * whose step, where no work can happen, moves to one marked copy of the state (forgetting the CI
 * result of each task that is not running, at its last step or merging, and the witness-only
 * flags), and of the same module without that move. The difference is the count of such states.
 * Prints one line for each count and exits 1 when a count with the reductions differs from the
 * count without them or a TLC run gives no count. TLC runs only with MODELS_JAVA=1, in CI or in a
 * build Job. It reads the tools from the environment and runs TLC as gen/report.ts does.
 *
 * gen/deadends.test.ts checks the modules that the script writes.
 */
import { rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { MODEL_DIR } from "./faults";
import {
  type Args,
  type Command,
  missingTools,
  moduleName,
  planEntry,
  Runner,
  readTools,
  runCommand,
  TEXTS,
  type TlcRun,
  toolsRefusal,
  wholeSeconds,
  workflowImport,
} from "./report";

/** The import of each set of plans, and the plans that `workflow` runs. */
export const CONFIGS: Record<string, [string, string]> = {
  "INFRA-1232-normal": [
    'import corpus_INFRA_1232_normal as C from "./corpus/INFRA-1232-normal"',
    "[C::PLAN]",
  ],
  ci_shape_1232_sample: [
    'import plans_ci_shape_1232_sample as F from "./plans/ci_shape_1232_sample"',
    "F::PLANS",
  ],
};
/** DROP and WITNESS_FLAGS: "reduction-r1" turns R1 off, true turns R2 off. */
export const MODES: Record<string, [string, string]> = {
  "R1 and R2 on": ["", "false"],
  "R1 and R2 off": ["reduction-r1", "true"],
};

/** The name of the module of one set of plans, one text and one mode, with the move or without. */
export function deadendsModuleName(
  config: string,
  text: string,
  mode: string,
  marked: boolean
): string {
  return `deadends_${moduleName(config)}_${text}_${moduleName(mode)}_${marked ? 1 : 0}`;
}

/**
 * The module `name` of one set of plans, one text and one mode: its step moves, where no work can
 * happen, to one marked copy of the state when `marked`, and is `workflow`'s step when not.
 */
export function deadendsModule(
  name: string,
  config: string,
  text: string,
  mode: string,
  marked: boolean
): string {
  const [imp, plans] = CONFIGS[config];
  const [drop, flags] = MODES[mode];
  const lines = [
    `module ${name} {`,
    `  ${imp}`,
    ...workflowImport(plans, text, drop, flags),
    "  var marked: bool",
    "  action init = all { wf::init, marked' = false }",
  ];
  if (marked) {
    lines.push(
      "  action step = if (wf::workEnabled(wf::state)) all { wf::step, marked' = false }",
      "    else all { wf::state' = {",
      '      val forgot = wf::state.with("ci", wf::state.info.tasks.mapBy(t =>',
      '        if (wf::started(wf::state, t)) wf::state.ci.get(t) else "none"))',
      '        .with("tookHead", false).with("joinedReturn", false).with("nextChanged", false)',
      '      forgot.with("measured", wf::measure(forgot)) },',
      "      wf::viol' = wf::viol, marked' = true }"
    );
  } else {
    lines.push("  action step = all { wf::step, marked' = false }");
  }
  return [...lines, "}", ""].join("\n");
}

/** The command line of deadends.ts. */
export const DEADENDS_COMMAND: Command = {
  prog: "deadends.ts",
  usage: "deadends.ts [-h] [--budget BUDGET]",
  description:
    "Counts the states where no work can happen, with the reductions R1 and R2 and without them.",
  required: [],
  rest: false,
  options: { budget: 1800 },
};

async function deadends({ values }: Args): Promise<number> {
  if (process.env.MODELS_JAVA !== "1") {
    console.log(
      "deadends.ts runs TLC: set MODELS_JAVA=1 only in CI or in a build Job (tests/models/README.md)"
    );
    return 3;
  }
  const entry = await planEntry();
  const missing = missingTools(process.env);
  if (missing.length > 0) {
    console.error(toolsRefusal("deadends.ts", missing));
    return 3;
  }
  const runner = await Runner.create(entry, readTools(process.env), values.budget);
  let differ = false;
  try {
    for (const config of Object.keys(CONFIGS)) {
      for (const text of TEXTS) {
        const counts: (number | null)[] = [];
        for (const mode of Object.keys(MODES)) {
          const sizes: (number | null)[] = [];
          for (const marked of [true, false]) {
            const name = deadendsModuleName(config, text, mode, marked);
            const path = join(MODEL_DIR, `${name}.qnt`);
            let run: TlcRun;
            try {
              await writeFile(path, deadendsModule(name, config, text, mode, marked));
              run = await runner.tlc(name, ["--no-invariant"]);
            } finally {
              await rm(path, { force: true });
            }
            const { verdict, secs, states } = run;
            sizes.push(verdict === "holds" && states ? Number(states.replaceAll(",", "")) : null);
            console.log(
              `${config} ${text} ${mode} marked=${marked ? "True" : "False"}: ${verdict}, ` +
                `${states} distinct states, ${wholeSeconds(secs)} s`
            );
          }
          const [withMove, without] = sizes;
          const count = withMove !== null && without !== null ? withMove - without : null;
          counts.push(count);
          console.log(
            `${config} ${text} ${mode}: ${count ?? "None"} states where no work can happen`
          );
        }
        const [on, off] = counts;
        const same = on !== null && on === off;
        differ = differ || !same;
        console.log(`${config} ${text}: ${same ? "equal" : "NOT EQUAL"}`);
      }
    }
  } finally {
    await runner.close();
  }
  return differ ? 1 : 0;
}

if (import.meta.main)
  process.exitCode = await runCommand(DEADENDS_COMMAND, process.argv.slice(2), deadends);
