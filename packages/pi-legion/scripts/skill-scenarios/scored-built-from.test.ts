import { expect, setDefaultTimeout, test } from "bun:test";
import { mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { fileRowLimit, SCRIPT_RUN } from "./test-limit";

// A scored scenario's run (scored-scenarios.ts SCORED_SCENARIOS) is held to its label's model line. rig.sh
// keeps the label's built-from, which names the label's checkout, out of the run's directory, at
// <work>/maps/built-from/<run> (rig.sh's header, "the map"), so that no path the run's agent sees
// names its label; the run's directory is <work>/runs/<hex>, which the map's link
// <work>/maps/runs/<run> names. `score.ts runs <work>/maps/runs` scores the runs of that layout.

setDefaultTimeout(fileRowLimit({ ...SCRIPT_RUN, part: "score.ts runs" }));

const run = "owner-walk-root-A-gpt-head-1";
const works = {
  held: temporaryDirectory("scored-built-from-held", { real: true }),
  other: temporaryDirectory("scored-built-from-other", { real: true }),
  none: temporaryDirectory("scored-built-from-none", { real: true }),
};
const noBuiltFrom = "it has no built-from, so its label's model line cannot be read";

/** Lays out one run as rig.sh leaves it, its transcript on the model gpt-6.2-sol, with its label's
 * built-from in the map naming `model` (none: no built-from at all), scores it with
 * `score.ts runs`, and returns its row. */
function scored(work: string, model: string | undefined) {
  const dir = path.join(work, "runs", "0123456789abcdef");
  mkdirSync(path.join(dir, "sessions"), { recursive: true });
  mkdirSync(path.join(work, "maps", "runs"), { recursive: true });
  mkdirSync(path.join(work, "maps", "built-from"), { recursive: true });
  symlinkSync(
    path.join("..", "..", "runs", "0123456789abcdef"),
    path.join(work, "maps", "runs", run)
  );
  writeFileSync(
    path.join(dir, "dispatch.json"),
    `${JSON.stringify({ postgres: "postgres://rig@127.0.0.1:1/rig", database: "run_0123456789abcdef", port: 1, url: "http://127.0.0.1:1" })}\n`
  );
  writeFileSync(path.join(dir, "out.txt"), "exit=0\n");
  writeFileSync(path.join(dir, "calls.jsonl"), "");
  writeFileSync(
    path.join(dir, "sessions", "session.jsonl"),
    [
      { type: "model_change", model: "openai/gpt-6.2-sol" },
      {
        type: "message",
        message: {
          role: "assistant",
          provider: "openai",
          model: "gpt-6.2-sol",
          content: [{ type: "text", text: "the plan" }],
        },
      },
    ]
      .map((entry) => JSON.stringify(entry))
      .join("\n")
      .concat("\n")
  );
  if (model !== undefined)
    writeFileSync(
      path.join(work, "maps", "built-from", run),
      `checkout /rig/label-trees/head/tree\ncommit ${"a".repeat(40)}\nmodel ${model}\n`
    );
  const result = spawnWithin(
    { ...SCRIPT_RUN, part: "score.ts runs" },
    [
      "bun",
      path.join(import.meta.dir, "score.ts"),
      "runs",
      path.join(work, "maps", "runs"),
      "--run",
      run,
    ],
    { env: process.env }
  );
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toMatchObject({ code: 0 });
  return JSON.parse(readFileSync(path.join(dir, "row.json"), "utf8")) as {
    outcome: string;
    error?: string;
  };
}

// Catches: a scorer that looks for the built-from in the run's own directory, where rig.sh no
// longer writes it, so every run of a scored scenario is a rig error and each cell is UNKNOWN.
test("a run whose label's built-from is in the map is held to that built-from's model line", () => {
  const row = scored(works.held, "openai/gpt-6.2-sol");
  expect(row.error ?? "").not.toBe(noBuiltFrom);
  expect(row.error ?? "").not.toContain("model");
});

// Catches: a scorer that stops reading the label's model line at all: a transcript on another
// model than the map's built-from names is still a rig error, named by both models.
test("a run whose transcript names another model than its label's built-from in the map is a rig error that names both", () => {
  const row = scored(works.other, "anthropic/claude-opus-5-5");
  expect(row).toMatchObject({
    outcome: "rig-error",
    error:
      "its transcript names the model openai/gpt-6.2-sol, and its label's built-from names anthropic/claude-opus-5-5",
  });
});

// The control: a run whose label has no built-from at all is a rig error for that.
test("a run whose label has no built-from in the map is a rig error that says so", () => {
  expect(scored(works.none, undefined)).toMatchObject({ outcome: "rig-error", error: noBuiltFrom });
});
