import { parseArgs } from "node:util";

import { record } from "./driver/bus";
import { setOptions } from "./driver/options";
import { check, failures } from "./driver/report";
import { browserLive, browserLoud, browserSeed } from "./scenarios/browser-writes";
import { core } from "./scenarios/core";
import { scopeJudge, scopeWrite } from "./scenarios/listener-scope";
import { rollNew, rollOld, rollSeed } from "./scenarios/roll";
import { awaitHolder, rbBoth, rbOld, rbSeed, rbWindow } from "./scenarios/rollback";
import { txn } from "./scenarios/txn";

const { positionals, values } = parseArgs({
  allowPositionals: true,
  options: {
    bus: { type: "string" },
    dispatch: { type: "string" },
    nats: { type: "string" },
    not: { type: "string" },
    project: { type: "string" },
    "scope-out": { type: "string" },
    state: { type: "string" },
  },
});
const mode = positionals[0] ?? "";
setOptions(values);

const modes: Record<string, () => Promise<void>> = {
  "await-holder": awaitHolder,
  "browser-live": browserLive,
  "browser-loud": browserLoud,
  "browser-seed": browserSeed,
  core,
  "rb-both": rbBoth,
  "rb-old": rbOld,
  "rb-seed": rbSeed,
  "rb-window": rbWindow,
  record,
  "roll-new": rollNew,
  "roll-old": rollOld,
  "roll-seed": rollSeed,
  "scope-judge": scopeJudge,
  "scope-write": scopeWrite,
  txn,
};
try {
  const run = modes[mode];
  if (!run)
    throw new Error(
      `unknown mode ${JSON.stringify(mode)}; modes: ${Object.keys(modes).join(", ")}`
    );
  await run();
} catch (error) {
  check(
    `${mode} ran to its end`,
    false,
    String(error instanceof Error ? (error.stack ?? error.message) : error)
  );
}
if (mode !== "record")
  console.log(failures() === 0 ? `PASS ${mode}` : `FAIL ${mode} (${failures()} failed)`);
process.exit(failures() === 0 ? 0 : 1);
