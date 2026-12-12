// External-only driver. Each child deliberately fails a semantic assertion; this driver succeeds
// only when all five fail for their specified reason, not during import, setup or compilation.
import { mkdir, readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { writtenLines } from "@legion/test-fixtures/transcript-lines";
import { z } from "zod";
import {
  RESUME_PROOF_ROOT,
  type ResumeHostEvent,
  withHostHistoryCounts,
} from "./resume-host-contract";
import { storedCoverage } from "./resume-host-stored-coverage";

const output = process.env.LEGION_RESUME_PROOF_OUTPUT;
if (!output || !path.resolve(output).startsWith(`${RESUME_PROOF_ROOT}/`)) {
  throw new Error(
    "LEGION_RESUME_PROOF_OUTPUT must name an owned directory under /legion/scratch/tmp"
  );
}
await mkdir(output, { recursive: true });
const packageRoot = path.resolve(import.meta.dir, "..");
/** The host's trace events in `file`, each with its exact history counters. */
async function hostTrace(file: string): Promise<ResumeHostEvent[]> {
  return writtenLines(await readFile(file, "utf8"), "gone").map((line) => {
    const event: ResumeHostEvent = JSON.parse(line);
    return withHostHistoryCounts(event, `${file} ${event.event} event`);
  });
}
const controls = [
  {
    name: "path-file",
    file: "test/resume-host-negative-controls.test.ts",
    marker: "CONTROL_PATH_FILE",
    test: "file-scoped card times",
  },
  {
    name: "handled-fence",
    file: "test/resume-host-negative-controls.test.ts",
    marker: "CONTROL_HANDLED_FENCE",
    test: "suppressing an old handled-attempt fence",
  },
  {
    name: "four-answers",
    file: "test/resume-host-negative-controls.test.ts",
    marker: "CONTROL_FOUR_ANSWERS",
    test: "four-answer truncation",
  },
  {
    name: "omission",
    file: "test/resume-real-host-omp.test.ts",
    marker: "normal startup must not complete older history",
    test: "omitting the live producer reducer fails normal partial startup",
  },
  {
    name: "late-admission",
    file: "test/resume-host-late-admission.test.ts",
    marker: "FULL_HISTORY_BEFORE_FIRST_HOOK",
    test: "prefix admission must finish before the first real session_start hook",
  },
] as const;
const ControlInput = z.object({
  file: z.string(),
  bytes: z.number().int().positive(),
  sha256: z.string().length(64),
});
const results: { control: string; command: string[]; exit: number; semanticFailure: boolean }[] =
  [];
for (const control of controls) {
  const env: Record<string, string | undefined> = {
    ...process.env,
    LEGION_RESUME_PROOF: "1",
    LEGION_RESUME_BACKEND: "file",
    LEGION_RESUME_NEGATIVE_CONTROL: control.name,
  };
  // Clear inherited store selectors by name; never open or copy the live store they may name.
  for (const name of Object.keys(env)) {
    if (name.startsWith("OMP_SESSION_") || name === "PI_CODING_AGENT_SESSION_DIR") delete env[name];
  }
  delete env.LEGION_RESUME_CELL;
  const command = [
    process.execPath,
    "test",
    "--preload",
    "@legion/test-fixtures/row-deadline",
    "--timeout",
    "360000",
    control.file,
    "-t",
    control.test,
  ];
  const child = Bun.spawn(command, {
    cwd: packageRoot,
    env,
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, exit] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  const transcript = `${stdout}\n${stderr}`;
  await writeFile(path.join(output, `control-${control.name}.log`), transcript);
  const setupFailure =
    /Cannot find module|ModuleNotFound|SyntaxError|ReferenceError|Failed to resolve|error:.*(?:import|parse)|TypeError:/i.test(
      transcript
    );
  let semanticFailure = exit === 1 && transcript.includes(control.marker) && !setupFailure;
  if (control.name === "omission" && semanticFailure) {
    const trace = await hostTrace(path.join(output, "omission-control/host.jsonl"));
    const lastAdmission = trace.findLastIndex((event) => event.event === "admission");
    // A changed module digest that simply invalidated the record is not this control. Its record
    // must first be admitted under the same omitted declarations, then the actual reader fences.
    semanticFailure =
      lastAdmission >= 0 &&
      trace[lastAdmission]!.loaded === false &&
      trace
        .slice(lastAdmission + 1)
        .some((event) => event.event === "load.begin" && event.fences > 0);
  }
  if (control.name === "late-admission" && semanticFailure) {
    const directory = path.join(output, "late-admission-control");
    const input = ControlInput.parse(
      JSON.parse(await readFile(path.join(directory, "late-admission-input.json"), "utf8"))
    );
    const trace = await hostTrace(path.join(directory, "host.jsonl"));
    const end = trace.findLastIndex((event) => event.event === "load.end");
    const suffix = trace.findLastIndex(
      (event, index) =>
        index < end &&
        event.event === "read.end" &&
        event.operation === "suffix" &&
        event.file === input.file
    );
    const hook = trace.findIndex(
      (event, index) =>
        index > suffix &&
        index < end &&
        event.event === "hook.begin" &&
        event.hook === "session_start" &&
        event.extension?.endsWith("resume-host-admission-probe.ts")
    );
    const completed = trace[end];
    semanticFailure =
      suffix >= 0 &&
      hook > suffix &&
      end > hook &&
      completed?.loaded === true &&
      completed.loads.partial === 1 &&
      completed.loads.full === 0 &&
      completed.loads.history === 1 &&
      completed.loads.recovery === 0;
    const coverage = storedCoverage(trace.slice(suffix, end + 1), input.file, input.bytes);
    semanticFailure &&=
      Number.isSafeInteger(input.bytes) &&
      coverage.gap === undefined &&
      coverage.covered === input.bytes;
  }
  results.push({ control: control.name, command, exit, semanticFailure });
  console.log(JSON.stringify(results.at(-1)));
}
await writeFile(path.join(output, "negative-controls.json"), JSON.stringify(results, null, 2));
if (results.some((result) => !result.semanticFailure)) {
  throw new Error(
    "a negative control did not fail its intended semantic assertion; inspect its retained log"
  );
}
