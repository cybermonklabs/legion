import { expect, test } from "bun:test";
import { mkdirSync, symlinkSync } from "node:fs";
import { join } from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptAssignments, scriptFunctions } from "./script-functions";

const jq = hostTool("jq");
const scratch = temporaryDirectories("tmux-proof-tree-close");
const proof = join(import.meta.dir, "tmux-proof.sh");
const functions = scriptFunctions(proof);
const assignments = scriptAssignments(proof);

const root = "MT98814081-1";
const daemon = "legion-daemon:MT98814081";
const doneAt = "2027-01-01T15:32:09.285683Z";

type Issue = {
  status: string;
  phase: string;
  tree: string;
  treeRuns?: boolean;
  lingerUntil: string | null;
};
type Change = { seq: number; at: string; status: string; actor: { kind: string; id: string } };
type Recorded = {
  state: { issues: Record<string, Issue>; admission: { trees: string[] } };
  changes: Change[];
};

// The daemon's state and P's status changes as run 20270101T140545Z-527b59ed9a21-4069 read them:
// P's done at 15:32:09.285683Z, and its linger of the default 72 hours from the daemon's read of
// that done 3.15 s later.
function recorded(): Recorded {
  return {
    state: {
      issues: {
        [root]: {
          status: "done",
          phase: "done",
          tree: root,
          treeRuns: false,
          lingerUntil: "2027-01-04T15:32:12.438527Z",
        },
        "MT98814081-4": {
          status: "in_progress",
          phase: "admitted",
          tree: "MT98814081-4",
          lingerUntil: null,
        },
      },
      admission: { trees: ["MT98814081-4"] },
    },
    changes: [
      {
        seq: 4,
        at: "2027-01-01T14:14:04.899266Z",
        status: "todo",
        actor: { kind: "user", id: "smoke" },
      },
      {
        seq: 6,
        at: "2027-01-01T14:14:06.484269Z",
        status: "in_progress",
        actor: { kind: "session", id: daemon },
      },
      { seq: 48, at: doneAt, status: "done", actor: { kind: "session", id: daemon } },
    ],
  };
}

function rootIssue(r: Recorded): Issue {
  const issue = r.state.issues[root];
  if (issue === undefined) throw new Error(`the fixture holds no record of ${root}`);
  return issue;
}

function judge(state: unknown, changes: unknown, hours = 72) {
  if (jq === null) throw new Error("tree_close_judge needs jq");
  const bin = join(scratch(), "bin");
  mkdirSync(bin);
  symlinkSync(jq, join(bin, "jq"));
  const run = Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -euo pipefail
${assignments("jq_time")}
${functions("tree_close_judge")}
tree_close_judge "$@"`,
      "tmux-proof-tree-close",
      JSON.stringify(state),
      JSON.stringify(changes),
      root,
      daemon,
      String(hours),
    ],
    { env: { PATH: `${bin}:${process.env.PATH}` } }
  );
  return { out: run.stdout.toString(), err: run.stderr.toString(), status: run.exitCode };
}

test("a root whose tree stopped at its done and lingers linger_hours from that done passes", () => {
  const r = recorded();
  expect(judge(r.state, r.changes)).toEqual({ out: "", err: "", status: 0 });
});

test("a linger that starts up to 300 s after the done passes, since the daemon starts it when it reads its own done back", () => {
  const r = recorded();
  rootIssue(r).lingerUntil = "2027-01-04T15:37:09.285683Z";
  expect(judge(r.state, r.changes)).toEqual({ out: "", err: "", status: 0 });
});

const refusals: Record<string, [(r: Recorded) => void, string]> = {
  "a root with no linger": [
    (r) => {
      rootIssue(r).lingerUntil = null;
    },
    `the daemon's record of ${root} holds no lingerUntil, though a closed root's tree lingers for linger_hours (72) from its done at ${doneAt}`,
  ],
  "a linger of another length": [
    (r) => {
      rootIssue(r).lingerUntil = "2027-01-03T15:32:12.438527Z";
    },
    `${root}'s tree lingers until 2027-01-03T15:32:12.438527Z, which is not 72 hours (linger_hours) from its done at ${doneAt}, up to 300 s later`,
  ],
  "a linger that starts before the done": [
    (r) => {
      rootIssue(r).lingerUntil = "2027-01-04T15:32:08.285683Z";
    },
    `${root}'s tree lingers until 2027-01-04T15:32:08.285683Z, which is not 72 hours (linger_hours) from its done at ${doneAt}, up to 300 s later`,
  ],
  "a linger that starts more than 300 s after the done": [
    (r) => {
      rootIssue(r).lingerUntil = "2027-01-04T15:37:10.285683Z";
    },
    `${root}'s tree lingers until 2027-01-04T15:37:10.285683Z, which is not 72 hours (linger_hours) from its done at ${doneAt}, up to 300 s later`,
  ],
  "a tree that still runs": [
    (r) => {
      rootIssue(r).treeRuns = true;
    },
    `${root}'s tree still runs after its done: treeRuns true, admission trees ["MT98814081-4"]`,
  ],
  "a root still in admission's trees": [
    (r) => {
      r.state.admission.trees.push(root);
    },
    `${root}'s tree still runs after its done: treeRuns false, admission trees ["MT98814081-4","${root}"]`,
  ],
  "a done the daemon did not write": [
    (r) => {
      const done = r.changes[2];
      if (done !== undefined) done.actor = { kind: "user", id: "smoke" };
    },
    `${root}'s status changes hold no done that the daemon (${daemon}) wrote`,
  ],
  "no record of the root": [
    (r) => {
      delete r.state.issues[root];
    },
    `the daemon's state holds no record of ${root}`,
  ],
};

for (const [name, [change, why]] of Object.entries(refusals)) {
  test(`${name} fails, and the judge says why`, () => {
    const r = recorded();
    change(r);
    expect(judge(r.state, r.changes)).toEqual({ out: `${why}\n`, err: "", status: 0 });
  });
}

test("the linger is judged against the hours the rig gives", () => {
  const r = recorded();
  expect(judge(r.state, r.changes, 48).out).toBe(
    `${root}'s tree lingers until 2027-01-04T15:32:12.438527Z, which is not 48 hours (linger_hours) from its done at ${doneAt}, up to 300 s later\n`
  );
});
