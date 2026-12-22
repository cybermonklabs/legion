// The handed-save case of scripts/e2e/guest-power-loss.sh (scripts/e2e/docs/guest-power-loss.md):
// the Claude Code plugin's save of a turn record moved from reserved to handed, run inside the
// guest kernel on the device whose power the script cuts. The script compiles this file with
// `bun build --compile`, so the guest runs the plugin's own save under the pinned Bun.
import { closeSync, fsyncSync, mkdirSync, openSync, writeFileSync, writeSync } from "node:fs";
import { dirname, join, relative, sep } from "node:path";
import {
  readUserTurnState,
  type UserTurnStateFile,
  userTurnState,
  userTurnStateFile,
} from "../../../packages/claude-envoy/src/user-turn-state";

const CASE = "handed-save";
const KEY = "33333333-3333-4333-8333-333333333333#1";

function fail(message: string): never {
  writeSync(2, `${message}\n`);
  process.exit(1);
}

async function requireHanded(when: string): Promise<void> {
  const saved = await readUserTurnState(file);
  const state = saved.attempts?.find((attempt) => attempt.key === KEY)?.state ?? "with no record";
  if (state !== "handed") fail(`${when} the turn file holds ${KEY} ${state}, not handed`);
}

function syncPath(path: string): void {
  const descriptor = openSync(path, "r");
  try {
    fsyncSync(descriptor);
  } finally {
    closeSync(descriptor);
  }
}

const phase = process.env.LEGION_GUEST_POWER_LOSS;
const disk = process.env.LEGION_GUEST_DISK;
if (disk === undefined || disk === "") {
  fail("LEGION_GUEST_DISK names no directory on the device the loss cuts");
}
const file = userTurnStateFile(join(disk, "plugin-data"), "ses_guest");

if (phase === `${CASE} write`) {
  // The state directory and the reserved record are made durable by the driver's own fsyncs, as a
  // session's are long before it hands a Send over, so the case holds the save's own syncs alone.
  let directory = disk;
  for (const part of relative(disk, dirname(file)).split(sep)) {
    directory = join(directory, part);
    mkdirSync(directory, { mode: 0o700 });
    syncPath(directory);
    syncPath(dirname(directory));
  }
  const reserved: UserTurnStateFile = {
    handled: [KEY],
    commands: [],
    rows: [],
    attempts: [{ key: KEY, state: "reserved" }],
  };
  const descriptor = openSync(file, "wx", 0o600);
  try {
    writeFileSync(descriptor, `${JSON.stringify(reserved)}\n`);
    fsyncSync(descriptor);
  } finally {
    closeSync(descriptor);
  }
  syncPath(dirname(file));
  await userTurnState(file, await readUserTurnState(file)).handOver(KEY);
  await requireHanded("before the loss");
  // Straight to the descriptor: the script reads this line from a file while the process sleeps.
  writeSync(1, `GUEST-POWER-LOSS READY ${CASE}\n`);
  await Bun.sleep(24 * 60 * 60 * 1000);
  fail("the script never killed the write phase");
} else if (phase === `${CASE} check`) {
  await requireHanded("after the loss");
  writeSync(1, `after the loss the turn file holds ${KEY} handed\n`);
} else {
  fail(`LEGION_GUEST_POWER_LOSS=${phase ?? ""} names no phase of ${CASE}`);
}
