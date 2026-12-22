// The driver of run.sh beside it: it drives a real envoy-dispatch over HTTP as two people (alice
// and bob) and the Legion daemon of the run's project, reads Dispatch's events log, its database
// and every message the run's NATS carried under notifications.dispatch.> (bus.jsonl, which the
// `record` mode writes), and prints one `ok` or `FAIL` line per check. Each check states what the
// build under test must do once Dispatch publishes the daemon's step and plan writes as records:
// rows of the events log that no issue owns, on notifications.dispatch.record.<PROJECT>.<KEY>.<type>,
// which never move the issue's last_seq. scripts/e2e/docs/dispatch-record-events.md says what each
// mode proves and which build fails it.
//
//   bun acc.ts <mode> --dispatch <url> --nats <url> --bus <bus.jsonl> --state <state.json>
//     [--project <KEY>[,<KEY>]] [--scope-out <scope.jsonl>] [--not <holder>]
//
// Each mode but `record` is one phase of a run.sh mode. This file parses the command line, holds
// the table of modes and sets the exit status. driver/ holds what the modes share: options.ts
// (the parsed command line and the environment), report.ts (the check and note lines and the
// count of failed checks), http.ts, db.ts, bus.ts (the recorder, and the reads of bus.jsonl and of
// the stream), state.ts (state.json and the signed-in sessions), reads.ts and writes.ts.
// scenarios/ holds the modes, one module per run.sh mode: core.ts, txn.ts, listener-scope.ts
// (scope), roll.ts, rollback.ts and browser-writes.ts (browser, whose phases browser.ts runs).
//
// The agent token is ACC_AGENT_TOKEN. The server's database is ACC_DATABASE_URL, the caller's
// postgres:// URL, with ACC_DATABASE_NAME, the run's own database on that server (driver/db.ts).
// All three are read from the environment so none is on a command line. The run exits 1 when a
// check failed.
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
