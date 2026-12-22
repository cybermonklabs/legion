// capture-main-live.ts - how the live editor of MAIN (task-form-live.ts) reads each fixture of the
// task form, into testdata/task-form-live-main.json, which gen.ts reads.
//
//   bun run gen/capture-main-live.ts --main <checkout>
//
// Run it from pmdoc, in a checkout of this repository with its dependencies installed (`bun
// install`). <checkout> is a checkout of MAIN, its HEAD that very commit, with its own dependencies
// installed (`bun install --frozen-lockfile` in it).
//
// The fixtures are this checkout's: each corpus file whose name opens with `task-` and each file of
// the near set (testdata/task-form-near/). The editor is <checkout>'s: this checkout's
// packages/proof-editor/tests/live-paste.ts, which MAIN does not have, is copied into
// <checkout>'s packages/proof-editor/tests for the run, so that it builds that checkout's own
// editor over that checkout's block schema (pmdoc's schema/blocks.json), and it is removed again
// however the run ends. Each reading is written beside the SHA-256 of the text it read, so that
// gen.ts takes it only while the fixture's text is the same.
import { constants, copyFileSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import type * as LivePaste from "../../../../../proof-editor/tests/live-paste.ts";
import { parseScriptArgs } from "./args.ts";
import {
  MAIN,
  MAIN_FILE_SCHEMA,
  type MainReadings,
  mainReading,
  taskFormInputs,
} from "./task-form-live.ts";

const usage = "usage: bun run gen/capture-main-live.ts --main <checkout>";
const { values } = parseScriptArgs(usage, {
  options: { main: { type: "string" } },
  allowPositionals: false,
});
if (values.main === undefined) {
  console.error(usage);
  process.exit(2);
}
const checkout = resolve(values.main);

const head = Bun.spawnSync(["git", "-C", checkout, "rev-parse", "HEAD"], { stderr: "pipe" });
const commit = head.stdout.toString().trim();
if (head.exitCode !== 0 || commit !== MAIN) {
  const why = head.exitCode === 0 ? `its HEAD is ${commit}` : head.stderr.toString().trim();
  console.error(`${checkout} is no checkout of ${MAIN}: ${why}`);
  process.exit(2);
}

const testdata = join(import.meta.dir, "..", "testdata");
const out = join(testdata, "task-form-live-main.json");
const inputs = taskFormInputs(testdata);
const own = join(import.meta.dir, "../../../../../proof-editor/tests/live-paste.ts");
const copy = join(checkout, "packages/proof-editor/tests/live-paste.ts");
const blocks = join(checkout, "packages/envoy/internal/dispatch/pmdoc/schema/blocks.json");

let copied = false;
const cleanUp = () => {
  if (copied) {
    copied = false;
    rmSync(copy, { force: true });
    console.error(`removed ${copy}`);
  }
};
// A signal ends the process without running `finally`, so an interrupted run cleans up here.
const interrupted = () => {
  cleanUp();
  process.exit(130);
};
process.once("SIGINT", interrupted).once("SIGTERM", interrupted);
let refused = 0;
try {
  // The copy is exclusive, so a file that is there already, however it came, is refused and
  // left as it is: only the file this run made is removed.
  try {
    copyFileSync(own, copy, constants.COPYFILE_EXCL);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "EEXIST") throw error;
    console.error(`${copy} is there already, and ${MAIN} holds no such file: remove it first`);
    process.exit(2);
  }
  copied = true;
  console.error(`copied ${own} to ${copy} for this run`);
  // The copy's path is the checkout's, known only at run time, and importing it from there is what
  // makes it read that checkout's editor rather than this one's.
  const { withLiveReader }: typeof LivePaste = await import(copy);
  const blockSchema = JSON.parse(readFileSync(blocks, "utf8"));
  const fixtures = await withLiveReader(blockSchema, (read) =>
    inputs.map((input) => mainReading(input, read(input.markdown)))
  );
  refused = fixtures.filter((fixture) => fixture.live_err !== undefined).length;
  const readings: MainReadings = {
    schema: MAIN_FILE_SCHEMA,
    main: MAIN,
    soft_breaks: "inline",
    fixtures,
  };
  writeFileSync(out, `${JSON.stringify(readings, null, 2)}\n`);
} finally {
  process.off("SIGINT", interrupted).off("SIGTERM", interrupted);
  cleanUp();
}
console.log(`wrote ${out}: ${inputs.length} readings, ${refused} of them refusals`);
// The editors are gone, but a timer of theirs may still hold the event loop open.
process.exit(0);
