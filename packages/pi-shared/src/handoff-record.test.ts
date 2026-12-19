import { afterEach, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { lstat, mkdir, realpath, rm, symlink, utimes, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { LEGION_ROLES, type LegionRole } from "@legion/contracts";
import { forgetHeldSecrets } from "@legion/contracts/held-secrets";
import {
  LEGION_PHASES,
  type LegionIssue,
  LegionIssueRecordResponse,
  type LegionPhase,
} from "@legion/contracts/legion-api";
import { forgetBrokerClients } from "@legion/envoy-client/broker-credential";
import { DispatchServiceError } from "@legion/envoy-client/dispatch-http";
import { fakeLatestHandoff } from "@legion/envoy-client/test/fake-dispatch";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  versionControlEnvironment,
  versionControlIdentity,
  versionControlNames,
} from "@legion/test-fixtures/version-control-environment";
import { gitBinary, jjBinary, runTool } from "@legion/test-fixtures/version-control-tools";
import { until } from "@legion/test-fixtures/wait";
import {
  findHandoffReport,
  findPushedBranchHead,
  type HandoffReport,
  type JjRunner,
  type LatestOwnHandoff,
  paneLatestOwnHandoff,
  pathJj,
  stepCopy,
} from "./handoff-record";

const ISSUE = "LEGION-208";
const STANDING = "c0de0000000000000000000000000000000000ff";
const TIP = "210d53a9d1b109df97fbb5dd5041d659dbab1323";
/** The head a handoff record names, the commit its phase's work was done against. It is not the
 * branch's tip `TIP`, so a report carrying it carries what the record says and not what jj
 * answered. */
const HEAD = "9f2c81d4e6b70a35c9d8e1f4a2b6038d5c7e9a14";
const REMOTE = 'remote_bookmarks(exact:"legion/LEGION-208", exact:"origin")';
/** A handoff body as a file-backed role writes it: its stamps and the head its work was done
 * against, which `head` may be left out of or given any shape. */
const body = (head?: unknown) =>
  JSON.stringify({ schemaVersion: 1, issue: ISSUE, ...(head === undefined ? {} : { head }) });
const RECORD = { id: "5b1f0c2e-9d7a-4c3b-8e61-2f4a9d0c7b13", version: 3, body: body(HEAD) };

const env = { LEGION_WORKSPACE: "/workspaces/LEGION-208", LEGION_ISSUE: ISSUE };

/** A response the daemon's own golden test wrote (`packages/daemon/internal/api`). */
function daemonFixture(name: string): Record<string, unknown> {
  return JSON.parse(
    readFileSync(path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name), "utf8")
  );
}

/** A jj that answers the report's commands — the commit the workspace stands on, `STANDING`, and
 * the branch's tip at origin, `TIP`, when the branch carries `STANDING`, which it does unless
 * `pushed` is false — and records each call's args. `branch` is what the read of
 * `legion/LEGION-208@origin` alone answers: the commit the branch stands at, or `""` where the
 * branch is not on origin at all; a jj given none is asked no such read. */
function fakeJj(pushed = true, branch?: string): { jj: JjRunner; calls: string[][] } {
  const calls: string[][] = [];
  const jj: JjRunner = async (args, cwd) => {
    expect(cwd).toBe(env.LEGION_WORKSPACE);
    calls.push([...args]);
    const revision = args[args.indexOf("-r") + 1];
    if (revision === "@-") return STANDING;
    if (revision === `${REMOTE} & ${STANDING}::`) return pushed ? TIP : "";
    if (revision === REMOTE && branch !== undefined) return branch;
    throw new Error(`unexpected jj ${args.join(" ")}`);
  };
  return { jj, calls };
}

/** The pane's jj reads: what the workspace stands on, whether `legion/LEGION-208@origin` carries
 * that commit, and the branch at origin alone, which takes no snapshot of the working copy. */
const READ_STANDING = ["log", "-r", "@-", "--no-graph", "-T", "commit_id"];
const READ_CARRIED = ["log", "-r", `${REMOTE} & ${STANDING}::`, "--no-graph", "-T", "commit_id"];
const READ_BRANCH = ["log", "--ignore-working-copy", "-r", REMOTE, "--no-graph", "-T", "commit_id"];

/** The refusal of an implementer's round whose `@-`, `STANDING`, the branch at origin does not
 * carry, beside a record naming `named`. */
const pushRefusal = (named: string) =>
  new Error(
    `the commit this workspace stands on, ${STANDING}, is not on legion/LEGION-208@origin: push it with \`jj bookmark set legion/LEGION-208 -r @- && jj git push --bookmark legion/LEGION-208\`; the handoff's \`head\` must name that pushed commit, and the newest implement handoff of LEGION-208 (version 3) names ${named}, so when that is another commit, write the handoff again with \`head\` set to ${STANDING} (\`dispatch handoff-write --issue LEGION-208 --phase implement --body-file <file>\`); then complete again`
  );

/** A Dispatch whose every phase answers `record`, recording each read. */
const recordingDispatch = (record: typeof RECORD = RECORD) => fakeLatestHandoff(async () => record);

/** The implementer's record as a round that pushed its work writes it: its head is the commit the
 * workspace stands on. */
const PUSHED_RECORD = { ...RECORD, body: body(STANDING) };

/** The implementer's round as the daemon's record of the issue names it for the claim: the issue
 * in implementing, and the claim's run, the one the record names, of implementing. */
const IMPLEMENTING = {
  phase: "implementing",
  completionPhase: "implementing",
  role: "implementer",
} as const;

test("R1 local report work propagates stop into jj and prevents the next child read", async () => {
  const stop = new AbortController();
  const entered = Promise.withResolvers<void>();
  const child = Promise.withResolvers<string>();
  const reason = new Error("host stopped");
  let reads = 0;
  const pending = findHandoffReport({
    ...IMPLEMENTING,
    env,
    signal: stop.signal,
    latestHandoff: async () => PUSHED_RECORD,
    jj: async (_args, _cwd, options) => {
      reads++;
      options?.signal?.addEventListener("abort", () => child.reject(options.signal?.reason), {
        once: true,
      });
      entered.resolve();
      return child.promise;
    },
  }).catch((error: unknown) => error);
  await entered.promise;
  stop.abort(reason);
  expect(await pending).toBe(reason);
  expect(reads).toBe(1);
});

test("R1 local report work fences an abort-insensitive Dispatch answer before jj", async () => {
  const stop = new AbortController();
  const record = Promise.withResolvers<typeof PUSHED_RECORD>();
  let readSignal: AbortSignal | undefined;
  let children = 0;
  const pending = findHandoffReport({
    ...IMPLEMENTING,
    env,
    signal: stop.signal,
    latestHandoff: async (_issue, _word, options) => {
      readSignal = options?.signal;
      return record.promise;
    },
    jj: async () => {
      children++;
      return STANDING;
    },
  }).catch((error: unknown) => error);
  const reason = new Error("host stopped");
  stop.abort(reason);
  record.resolve(PUSHED_RECORD);
  expect(await pending).toBe(reason);
  expect(readSignal).toBe(stop.signal);
  expect(children).toBe(0);
});

test("the implementer's round reports the newest implement record and the pushed @- it names", async () => {
  const { jj, calls } = fakeJj();
  const { latestHandoff, reads } = recordingDispatch(PUSHED_RECORD);
  await expect(
    findHandoffReport({
      phase: "implementing",
      completionPhase: "implementing",
      role: "implementer",
      env,
      jj,
      latestHandoff,
    })
  ).resolves.toEqual({ commit: STANDING, handoffId: RECORD.id, handoffVersion: RECORD.version });
  expect(reads).toEqual(["LEGION-208 implement"]);
  // The commit reported is the head the record names, which is the commit the workspace stands
  // on, behind the tip the branch stands at. jj is asked what the workspace stands on and whether
  // the branch carries it, and never about the record's head.
  expect(calls).toEqual([READ_STANDING, READ_CARRIED]);
});

test("the step's working copy agrees with the daemon fixture", () => {
  const { cases } = daemonFixture("task-dirs.json") as {
    cases: { name: string; workspace: string; branch: string; dir?: string; refused?: boolean }[];
  };
  for (const [agent, phase] of [
    ["worker", "implementing"],
    ["reviewer", "reviewing"],
  ] as const) {
    for (const row of cases) {
      const copy = () =>
        stepCopy(
          { LEGION_WORKSPACE: row.workspace, LEGION_ISSUE: "WIDGETS-42" },
          {
            phase: "implementing",
            tasks: [
              {
                agent,
                claim: `legion-widgets-widgets-42-${agent}`,
                state: "running",
                phase,
                ...(row.branch === "" ? {} : { branch: row.branch }),
              },
            ],
          },
          `legion-widgets-widgets-42-${agent}`
        );
      if (row.refused) {
        expect(copy, row.name).toThrow();
      } else {
        if (row.dir === undefined) throw new Error(`${row.name} has no expected directory`);
        const step = copy();
        expect(step.workspace, row.name).toBe(row.dir);
        expect(step.bookmark, row.name).toBe(row.branch || "legion/WIDGETS-42");
        expect(step.phase, row.name).toBe(phase);
      }
    }
  }
});

test("a resumed agent reads its delivered step and skips another task that waits for it", () => {
  const workspace = "/state/workspaces/acme/widgets/legion-208";
  const record = {
    phase: "implementing" as const,
    tasks: [
      {
        agent: "k",
        claim: "legion-legion-legion-208-k",
        state: "running",
        wait: "agent",
        phase: "implementing",
        branch: "legion/LEGION-208.c",
      },
      {
        agent: "k",
        claim: "legion-legion-legion-208-k",
        state: "running",
        phase: "reviewing",
        branch: "legion/LEGION-208.d",
      },
    ],
  };
  const pane = { LEGION_ISSUE: ISSUE, LEGION_WORKSPACE: workspace };
  const resumedClaim = "legion-legion-legion-208-k";
  expect(stepCopy(pane, record, resumedClaim)).toEqual({
    workspace: `${workspace}.d`,
    bookmark: "legion/LEGION-208.d",
    phase: "reviewing",
  });
  // An older plugin is served no tasks; this is also the fallback for a daemon with no plan rows.
  expect(stepCopy(pane, { phase: record.phase }, resumedClaim)).toEqual({
    workspace,
    bookmark: "legion/LEGION-208",
    phase: "implementing",
  });
  expect(
    stepCopy(
      pane,
      {
        phase: "implementing",
        tasks: [
          {
            agent: "k",
            claim: "legion-legion-legion-208-k",
            state: "running",
            phase: "implementing",
            branch: "legion/LEGION-208",
          },
        ],
      },
      resumedClaim
    )
  ).toEqual({ workspace, bookmark: "legion/LEGION-208", phase: "implementing" });
});

test("a step run on another role's claim reads the working copy of the task that claim runs", () => {
  // Task c's tester step is worked by the agent the plan names implementer, on the tester's own
  // claim; task r's reviewer step by the agent it names tester, on the reviewer's own claim. The
  // plan's names point the tester's token at task r, and the claims the daemon serves at task c.
  const workspace = "/state/workspaces/acme/widgets/legion-208";
  const pane = { LEGION_ISSUE: ISSUE, LEGION_WORKSPACE: workspace };
  const record = {
    phase: "implementing" as const,
    tasks: [
      {
        agent: "implementer",
        role: "tester",
        claim: "legion-legion-legion-208-tester",
        state: "running",
        phase: "testing",
        branch: "legion/LEGION-208.c",
      },
      {
        agent: "tester",
        role: "reviewer",
        claim: "legion-legion-legion-208-reviewer",
        state: "running",
        phase: "reviewing",
        branch: "legion/LEGION-208.r",
      },
    ],
  };
  expect(stepCopy(pane, record, "legion-legion-legion-208-tester")).toEqual({
    workspace: `${workspace}.c`,
    bookmark: "legion/LEGION-208.c",
    phase: "testing",
  });
});

test("every file-backed role reports the head its phase's record names", async () => {
  for (const [phase, role, word] of [
    ["planning", "planner", "plan"],
    ["testing", "tester", "test"],
    ["reviewing", "reviewer", "review"],
  ] as const) {
    const { jj, calls } = fakeJj();
    const { latestHandoff, reads } = recordingDispatch();
    // The daemon names the phase each role's run is of, the phase the issue stands in.
    await expect(
      findHandoffReport({ phase, completionPhase: phase, role, env, jj, latestHandoff })
    ).resolves.toEqual({
      commit: HEAD,
      handoffId: RECORD.id,
      handoffVersion: RECORD.version,
    });
    expect(reads).toEqual([`LEGION-208 ${word}`]);
    // The head comes from the record: these three ask the workspace nothing, since a sibling's
    // push moves the branch under a worker whose evidence is older.
    expect(calls).toEqual([]);
  }
});

test("a record naming no head, or one of another shape, leaves those three without a commit", async () => {
  // The record is the worker's own text, so a body this cannot read is no exception: the
  // completion goes without a commit, and the daemon refuses a behind-entry one of theirs.
  const unreadable = [
    body(),
    body(HEAD.slice(0, 39)),
    body(HEAD.toUpperCase()),
    body(`${HEAD} `),
    body(42),
    body(null),
    '["head"]',
    `"${HEAD}"`,
    "not json at all",
    "",
  ];
  for (const text of unreadable) {
    for (const [phase, role] of [
      ["planning", "planner"],
      ["testing", "tester"],
      ["reviewing", "reviewer"],
    ] as const) {
      const { jj, calls } = fakeJj();
      const { latestHandoff } = recordingDispatch({ ...RECORD, body: text });
      await expect(
        findHandoffReport({ phase, completionPhase: phase, role, env, jj, latestHandoff })
      ).resolves.toEqual({
        handoffId: RECORD.id,
        handoffVersion: RECORD.version,
      });
      expect(calls).toEqual([]);
    }
  }
});

test("every other completion reports the commit the workspace stands on, and reads no record", async () => {
  // Retro and the merger's READY write no record, and neither does the architect's admitted or
  // accepting. The daemon names each claim's phase: the phase of its run, the implementer's retro,
  // the merger's merge and the architect's acceptance, and for the architect, which runs no run at
  // admitted, the phase its task stands in.
  for (const [phase, role] of [
    ["retro", "implementer"],
    ["merging", "merger"],
    ["admitted", "architect"],
    ["accepting", "architect"],
  ] as const) {
    const { jj, calls } = fakeJj();
    const { latestHandoff, reads } = recordingDispatch();
    await expect(
      findHandoffReport({ phase, completionPhase: phase, role, env, jj, latestHandoff })
    ).resolves.toEqual({
      commit: STANDING,
    });
    expect(calls).toEqual([READ_STANDING]);
    expect(reads).toEqual([]);
  }
});

// A role of the deployment completes the step it works, `step`, which ends with no handoff record,
// so it reports the commit its workspace stands on wherever its issue stands.
test("a role of the deployment reports the commit the workspace stands on, and reads no record", async () => {
  for (const [phase, role] of [
    ["step", "checker"],
    ["step", "code-checker"],
    ["testing", "checker"],
  ] as const) {
    const { jj, calls } = fakeJj();
    const { latestHandoff, reads } = recordingDispatch();
    await expect(
      findHandoffReport({ phase, completionPhase: "step", role, env, jj, latestHandoff })
    ).resolves.toEqual({ commit: STANDING });
    expect(calls).toEqual([["log", "-r", "@-", "--no-graph", "-T", "commit_id"]]);
    expect(reads).toEqual([]);
  }
});

test("a reviewer whose review moved its issue on reports its own newest review record and the head it names", async () => {
  // A request for changes moves the issue to implementing at once, an approval to its task's next
  // step once the pull request is mergeable (accepting, in the default steps, which this test
  // reads), and the reviewer completes after it: the daemon names reviewing, the phase of the
  // reviewer's run, which it records that completion on, and reads its review record back.
  for (const phase of ["implementing", "accepting"] as const) {
    const { jj, calls } = fakeJj();
    const { latestHandoff, reads } = recordingDispatch();
    await expect(
      findHandoffReport({
        phase,
        completionPhase: "reviewing",
        role: "reviewer",
        env,
        jj,
        latestHandoff,
      })
    ).resolves.toEqual({ commit: HEAD, handoffId: RECORD.id, handoffVersion: RECORD.version });
    expect(reads).toEqual(["LEGION-208 review"]);
    expect(calls).toEqual([]);
  }
});

test("a reviewer whose step runs beside the tester's, while its issue stands in testing, reports its own newest review record", async () => {
  // The steps a plan joins with `+` run together and the issue stands in the phase of the first
  // of them: on a stored plan that joins `tester+reviewer`, the issue stands in testing while the
  // reviewer reviews.
  // Its completion is of reviewing, the phase its own role runs as, and the daemon takes it there
  // as the completion of a running step (the daemon's `Engine.handoff`), naming the review record.
  const { jj, calls } = fakeJj();
  const { latestHandoff, reads } = recordingDispatch();
  await expect(
    findHandoffReport({
      phase: "testing",
      completionPhase: "reviewing",
      role: "reviewer",
      env,
      jj,
      latestHandoff,
    })
  ).resolves.toEqual({ commit: HEAD, handoffId: RECORD.id, handoffVersion: RECORD.version });
  expect(reads).toEqual(["LEGION-208 review"]);
  expect(calls).toEqual([]);
});

test("a tester whose issue moved on to reviewing reports its own newest test record", async () => {
  const { jj, calls } = fakeJj();
  const { latestHandoff, reads } = recordingDispatch();
  await expect(
    findHandoffReport({
      phase: "reviewing",
      completionPhase: "testing",
      role: "tester",
      env,
      jj,
      latestHandoff,
    })
  ).resolves.toEqual({ commit: HEAD, handoffId: RECORD.id, handoffVersion: RECORD.version });
  expect(reads).toEqual(["LEGION-208 test"]);
  expect(calls).toEqual([]);
});

/** The commit the issue's one shared workspace stands on once the issue has moved on: a sibling
 * role's (the tester commits there), which `legion/LEGION-208@origin` does not carry and no
 * record of another role names. */
const SIBLING = "c0de".repeat(10);

type HandoffWord = "plan" | "implement" | "test" | "review";

/** The newest record of every file-backed phase's word, each naming a head that is not `SIBLING`. */
const RECORDS: Readonly<Record<HandoffWord, { id: string; version: number; head: string }>> = {
  plan: { id: "plan-record", version: 1, head: "a1".repeat(20) },
  implement: { id: "implement-record", version: 4, head: "b2".repeat(20) },
  test: { id: "test-record", version: 2, head: "c3".repeat(20) },
  review: { id: "review-record", version: 3, head: "d4".repeat(20) },
};

/** What the daemon answers a completion, documented beside a row that sends it (LEFT_WITHOUT_HEAD's
 * doc comment). */
type DaemonAnswer = "409 HANDOFF_NOT_CURRENT_PHASE" | "409 HANDOFF_RECORD_REQUIRED";

/** The part of the push refusal the implementer's round meets in implementing, where its workspace
 * stands on a commit `legion/LEGION-208@origin` does not carry. */
const PUSH_IT = "is not on legion/LEGION-208@origin: push it";

/** The shared workspace once the issue has moved on: it stands on `SIBLING`, which
 * `legion/LEGION-208@origin` does not carry. `asked` names each read, `@-` or `origin`. */
function siblingWorkspace(): { jj: JjRunner; asked: string[] } {
  const asked: string[] = [];
  const jj: JjRunner = async (args, cwd) => {
    expect(cwd).toBe(env.LEGION_WORKSPACE);
    if (args[2] === "@-") {
      asked.push("@-");
      return SIBLING;
    }
    if (args[2] === `${REMOTE} & ${SIBLING}::`) {
      asked.push("origin");
      return "";
    }
    throw new Error(`unexpected jj ${args.join(" ")}`);
  };
  return { jj, asked };
}

/** A Dispatch holding `RECORDS`, recording each read. */
function everyRecord(): { latestHandoff: LatestOwnHandoff; reads: string[] } {
  const reads: string[] = [];
  const latestHandoff: LatestOwnHandoff = async (issue, word) => {
    reads.push(`${issue} ${word}`);
    const { id, version, head } = RECORDS[word as HandoffWord];
    return { id, version, body: body(head) };
  };
  return { latestHandoff, reads };
}

/** A report as one line: the record it names and its commit, or the commit alone. */
function sentLine(report: HandoffReport): string {
  return report.handoffId === undefined
    ? `commit ${report.commit}`
    : `record ${report.handoffId} version ${report.handoffVersion}, commit ${report.commit}`;
}

/** Whether `report` sends the workspace's `@-`, `SIBLING`, beside a record: what the module doc's
 * left-phase rule says no completion of a phase its role left does. */
function standingBesideRecord(report: HandoffReport | Error): boolean {
  return !(report instanceof Error) && report.handoffId !== undefined && report.commit === SIBLING;
}

/** Every phase a daemon can name as the phase a completion is of (`completionPhase`, the
 * contract's fourteen stored phases): the phase of a run's place on its task's line, and, for an
 * architect's claim that runs no run, any phase its task can stand in. */
const COMPLETION_PHASES: readonly NonNullable<LegionIssue["completionPhase"]>[] = [
  "admitted",
  "awaiting_person",
  "awaiting_children",
  "planning",
  "implementing",
  "testing",
  "reviewing",
  "step",
  "accepting",
  "retro",
  "merging",
  "verifying",
  "done",
  "held",
];

/** The word and the writer of each file-backed phase's record, as the daemon's `phase.Handoff`
 * names them. */
const WRITTEN: Readonly<Partial<Record<LegionPhase, { word: HandoffWord; role: LegionRole }>>> = {
  planning: { word: "plan", role: "planner" },
  implementing: { word: "implement", role: "implementer" },
  testing: { word: "test", role: "tester" },
  reviewing: { word: "review", role: "reviewer" },
};

// Every role, a role of the deployment among them, completing each phase a daemon can name for its
// claim while the issue stands in each phase it can stand in, with the shared workspace standing
// on `SIBLING` and Dispatch holding a record of every file-backed word. The phase the daemon names
// decides what is sent, and the issue's phase only whether that is the issue's own phase: a phase
// whose record the role does not write sends `@-` and reads no record; the role's own record of a
// phase the issue has left is sent as it stands, with the head it names and no workspace read (the
// module doc's left-phase rule); and of the issue's own phase only the implementer's round in
// implementing runs the workspace check, which `SIBLING` fails.
test("every completion phase the daemon names, wherever the issue stands: a phase the issue has left runs no workspace check, and reads its head from its record", async () => {
  const wrong: string[] = [];
  let rows = 0;
  for (const role of [...LEGION_ROLES, "checker"]) {
    for (const completionPhase of COMPLETION_PHASES) {
      for (const phase of LEGION_PHASES) {
        rows += 1;
        const at = `the ${role} completing ${completionPhase} at ${phase}`;
        const { jj, asked } = siblingWorkspace();
        const dispatch = everyRecord();
        const report = await findHandoffReport({
          phase,
          completionPhase,
          role,
          env,
          jj,
          latestHandoff: dispatch.latestHandoff,
        }).catch((error: Error) => error);
        const sent = report instanceof Error ? `nothing: ${report.message}` : sentLine(report);
        const reads = asked.length === 0 ? "nothing" : asked.join(" and ");
        if (
          completionPhase !== phase &&
          (reads === "@- and origin" || standingBesideRecord(report))
        ) {
          wrong.push(`${at} breaks the left-phase rule: it sent ${sent}, reading ${reads}`);
        }
        const written = WRITTEN[completionPhase];
        let wanted = sentLine({ commit: SIBLING });
        let wantedReads = "@-";
        let wantedDispatch = "";
        if (written !== undefined && written.role === role) {
          wantedDispatch = `LEGION-208 ${written.word}`;
          if (completionPhase === phase && role === "implementer") {
            wanted = `nothing: …${PUSH_IT}…`;
            wantedReads = "@- and origin";
          } else {
            const { id, version, head } = RECORDS[written.word];
            wanted = sentLine({ commit: head, handoffId: id, handoffVersion: version });
            wantedReads = "nothing";
          }
        }
        const right =
          report instanceof Error
            ? wanted.startsWith("nothing: ") && sent.includes(PUSH_IT)
            : sent === wanted;
        if (!right || reads !== wantedReads || dispatch.reads.join() !== wantedDispatch) {
          wrong.push(
            `${at} sent ${sent}, reading ${reads} of the workspace and [${dispatch.reads.join(", ")}] of Dispatch; want ${wanted}, reading ${wantedReads} and [${wantedDispatch}]`
          );
        }
      }
    }
  }
  expect(rows).toBe((LEGION_ROLES.length + 1) * COMPLETION_PHASES.length * LEGION_PHASES.length);
  expect(wrong).toEqual([]);
});

// The daemon names the phase of the run the claim runs or last ran, which neither the role nor the
// issue's phase decides. An implementer whose last run is another task's implementing step, while
// the issue stands in merging for the task that merges, reports that implement record, where the
// role and merging alone gave its retro and `@-`; and one whose run is the retro of the task that
// merges, while the issue stands in testing for another task, reports `@-` and reads no record,
// where the role and testing alone gave its implement record.
test("the pane reports the record of the phase the daemon names for the claim, not one the role and the issue's phase give", async () => {
  const implementing = siblingWorkspace();
  const records = everyRecord();
  await expect(
    findHandoffReport({
      phase: "merging",
      completionPhase: "implementing",
      role: "implementer",
      env,
      jj: implementing.jj,
      latestHandoff: records.latestHandoff,
    })
  ).resolves.toEqual({
    commit: RECORDS.implement.head,
    handoffId: RECORDS.implement.id,
    handoffVersion: RECORDS.implement.version,
  });
  expect(records.reads).toEqual(["LEGION-208 implement"]);
  expect(implementing.asked).toEqual([]);

  const retro = siblingWorkspace();
  const none = everyRecord();
  await expect(
    findHandoffReport({
      phase: "testing",
      completionPhase: "retro",
      role: "implementer",
      env,
      jj: retro.jj,
      latestHandoff: none.latestHandoff,
    })
  ).resolves.toEqual({ commit: SIBLING });
  expect(none.reads).toEqual([]);
  expect(retro.asked).toEqual(["@-"]);
});

// A record that names no completionPhase gets no phase from the role or the issue's phase: a
// daemon before the completion-phase entry names none, and a daemon from it names none for a claim,
// other than an architect's, that has no run of a known phase at the issue's generation, or one of
// no task of the plan. Every such completion is refused before Dispatch or the workspace is read,
// where the role works the issue's phase as much as where it does not: the tester in testing, the
// implementer in retro, a role of the deployment at its own step, the tester once the issue moved
// on to reviewing, and the merger on a done issue.
test("a record that names no completion phase is refused before Dispatch or the workspace is read, wherever the issue stands", async () => {
  for (const [phase, role] of [
    ["testing", "tester"],
    ["retro", "implementer"],
    ["step", "checker"],
    ["reviewing", "tester"],
    ["done", "merger"],
  ] as const) {
    const { jj, calls } = fakeJj();
    const { latestHandoff, reads } = recordingDispatch();
    await expect(findHandoffReport({ phase, role, env, jj, latestHandoff })).rejects.toBeInstanceOf(
      Error
    );
    expect(reads).toEqual([]);
    expect(calls).toEqual([]);
  }
});

/** What Dispatch holds of the implement phase the implementer left, in the two shapes the
 * left-phase rule sends `@-` alone for (the module doc): no record at all, or a newest record
 * whose body names no readable head. */
type LeftImplementRecord = "no record" | { readonly body: string };

interface LeftWithoutHeadRow {
  readonly record: LeftImplementRecord;
  /** Where the issue stands when the implementer completes. */
  readonly phase: LegionPhase;
  /** Whether the implementer's completion of implementing was taken: true for one whose
   * completion moved the issue on to testing, false for one that left implementing before it
   * completed (it asked to move the issue back to planning). */
  readonly completed: boolean;
  readonly daemon: DaemonAnswer;
}

/**
 * The implementer's completion of the implement phase it left, the phase the daemon names for its
 * claim (`completionPhase`), in each shape the left-phase rule sends `@-` alone for, with the
 * shared workspace standing on `SIBLING`. The grid of every completion phase holds one Dispatch for
 * every cell (a record naming a head for every word), so it cannot hold these. Each shape has a row
 * for an implementer that left implementing before it completed and one whose completion of
 * implementing was taken; a record naming no head is one written before records carried `head`,
 * or one that is not JSON at all. Every row sends `@-` and no record, reading `@-` alone of the
 * workspace. `daemon` documents the contract and is not asserted here: the workflow records a left
 * phase's completion only for a role whose row holds no completion of it (`leftItsPhase`), so it
 * refuses the unfinished implementer's, which it would record and which names no record,
 * `409 HANDOFF_RECORD_REQUIRED`, and answers the finished one's `409 HANDOFF_NOT_CURRENT_PHASE`;
 * neither is recorded. internal/api's handoff_test.go holds the route to both
 * (TestHandoffCompleteRefusesAnImplementersLeftCompletionNamingNoRecord).
 */
const LEFT_WITHOUT_HEAD: readonly LeftWithoutHeadRow[] = [
  {
    record: "no record",
    phase: "planning",
    completed: false,
    daemon: "409 HANDOFF_RECORD_REQUIRED",
  },
  {
    record: "no record",
    phase: "testing",
    completed: true,
    daemon: "409 HANDOFF_NOT_CURRENT_PHASE",
  },
  {
    record: { body: body() },
    phase: "planning",
    completed: false,
    daemon: "409 HANDOFF_RECORD_REQUIRED",
  },
  {
    record: { body: body() },
    phase: "testing",
    completed: true,
    daemon: "409 HANDOFF_NOT_CURRENT_PHASE",
  },
  {
    record: { body: "not json at all" },
    phase: "planning",
    completed: false,
    daemon: "409 HANDOFF_RECORD_REQUIRED",
  },
  {
    record: { body: "not json at all" },
    phase: "testing",
    completed: true,
    daemon: "409 HANDOFF_NOT_CURRENT_PHASE",
  },
];

test("an implementer whose left implement phase has no record, or a record naming no head, sends @- alone", async () => {
  const wrong: string[] = [];
  for (const { record, phase, completed } of LEFT_WITHOUT_HEAD) {
    const holds =
      record === "no record" ? "no implement record" : `an implement record of body ${record.body}`;
    const at = `the implementer at ${phase} ${completed ? "after its completion was taken" : "before it completed"}, with ${holds}`;
    const { jj, asked } = siblingWorkspace();
    const dispatch = fakeLatestHandoff(async () => {
      if (record === "no record") return undefined;
      const { id, version } = RECORDS.implement;
      return { id, version, body: record.body };
    });
    const report = await findHandoffReport({
      phase,
      completionPhase: "implementing",
      role: "implementer",
      env,
      jj,
      latestHandoff: dispatch.latestHandoff,
    }).catch((error: Error) => error);
    const sent = report instanceof Error ? `nothing: ${report.message}` : sentLine(report);
    if (standingBesideRecord(report)) {
      wrong.push(`${at} sends the workspace's @- beside its record: ${sent}`);
    }
    const reads = asked.length === 0 ? "nothing" : asked.join(" and ");
    const wanted = sentLine({ commit: SIBLING });
    if (sent !== wanted || reads !== "@-" || dispatch.reads.join() !== "LEGION-208 implement") {
      wrong.push(
        `${at} sent ${sent}, reading ${reads} of the workspace and [${dispatch.reads.join(", ")}] of Dispatch; want ${wanted}, reading @-`
      );
    }
  }
  expect(wrong).toEqual([]);
});

test("no record of the phase the role works, or a Dispatch that does not answer, is refused naming what to do", async () => {
  const refusals: ReadonlyArray<readonly [() => Promise<undefined>, string]> = [
    [
      async () => undefined,
      "LEGION-208 has no test handoff in Dispatch that this session wrote: write it with `dispatch handoff-write --issue LEGION-208 --phase test --body-file <file>`, then complete again",
    ],
    [
      async () => {
        throw new DispatchServiceError("UNAUTHORIZED", 401, "invalid token");
      },
      "handoff_complete could not read LEGION-208's newest test handoff from Dispatch: 401 UNAUTHORIZED: invalid token; complete again once Dispatch answers",
    ],
    [
      async () => {
        throw new TypeError("Unable to connect. Is the computer able to access the url?");
      },
      "handoff_complete could not read LEGION-208's newest test handoff from Dispatch: Unable to connect. Is the computer able to access the url?; complete again once Dispatch answers",
    ],
  ];
  for (const [answer, message] of refusals) {
    const { jj } = fakeJj();
    const { latestHandoff } = fakeLatestHandoff(answer);
    await expect(
      findHandoffReport({
        phase: "testing",
        completionPhase: "testing",
        role: "tester",
        env,
        jj,
        latestHandoff,
      })
    ).rejects.toThrow(new Error(message));
  }
  // A phase the claim's run left is refused if Dispatch does not answer. A phase with no
  // record written by this session is left for the daemon to judge.
  for (const [answer, message] of refusals.slice(1)) {
    const { jj, calls } = fakeJj();
    const { latestHandoff } = fakeLatestHandoff(answer);
    await expect(
      findHandoffReport({
        phase: "held",
        completionPhase: "testing",
        role: "tester",
        env,
        jj,
        latestHandoff,
      })
    ).rejects.toThrow(new Error(message));
    expect(calls).toEqual([]);
  }
});

test("a phase the role left with no record reports @- and no record, for the daemon to answer", async () => {
  // A role on a held or an admitted issue can meet one: the daemon answers such a completion
  // HANDOFF_NOT_CURRENT_PHASE, or HANDOFF_RECORD_REQUIRED where it would record it, so the tool
  // does not tell the worker to write a record first. Only `@-` is read, and never the branch. The
  // daemon names the phase each claim's run has left.
  for (const [phase, completionPhase, role, word] of [
    ["held", "testing", "tester", "test"],
    ["admitted", "planning", "planner", "plan"],
    ["testing", "implementing", "implementer", "implement"],
    ["implementing", "reviewing", "reviewer", "review"],
  ] as const) {
    const { jj, calls } = fakeJj(false);
    const { latestHandoff, reads } = fakeLatestHandoff(async () => undefined);
    await expect(
      findHandoffReport({ phase, completionPhase, role, env, jj, latestHandoff })
    ).resolves.toEqual({
      commit: STANDING,
    });
    expect(reads).toEqual([`LEGION-208 ${word}`]);
    expect(calls).toEqual([READ_STANDING]);
  }
});

test("an implementer whose @- is not on its branch at origin is refused naming the push and the record", async () => {
  // A round that forgot its push: its record names the branch's tip at origin, which the branch
  // carries, and its own commits are under `@-` alone; once it pushes `@-`, that record names a
  // commit the round's work is not. A round whose record already names its unpushed `@-` is
  // refused the same way, and the record it is shown is the one it wrote.
  for (const named of [TIP, STANDING]) {
    const { jj, calls } = fakeJj(false);
    const { latestHandoff } = recordingDispatch({ ...RECORD, body: body(named) });
    await expect(findHandoffReport({ ...IMPLEMENTING, env, jj, latestHandoff })).rejects.toThrow(
      pushRefusal(named)
    );
    expect(calls).toEqual([READ_STANDING, READ_CARRIED]);
  }
});

test("an implementer whose pushed @- its record does not name is refused naming the rewrite", async () => {
  // The forgotten push's next completion: `@-` is pushed now and the record still names the
  // branch's older tip, a head the branch carries and the round's work was not done against. A
  // head the branch does not carry at all is no better.
  for (const named of [TIP, HEAD]) {
    const { jj, calls } = fakeJj();
    const { latestHandoff } = recordingDispatch({ ...RECORD, body: body(named) });
    await expect(findHandoffReport({ ...IMPLEMENTING, env, jj, latestHandoff })).rejects.toThrow(
      new Error(
        `the newest implement handoff of LEGION-208 (version 3) names ${named} as its head, not the commit this workspace stands on, ${STANDING}, which legion/LEGION-208@origin carries: write the handoff again with \`head\` set to ${STANDING} (\`dispatch handoff-write --issue LEGION-208 --phase implement --body-file <file>\`), then complete again`
      )
    );
    expect(calls).toEqual([READ_STANDING, READ_CARRIED]);
  }
});

test("an implementer whose record names no readable head is refused naming what to write", async () => {
  for (const text of [body(), body("the tip"), "not json at all"]) {
    const { jj, calls } = fakeJj();
    const { latestHandoff } = recordingDispatch({ ...RECORD, body: text });
    await expect(findHandoffReport({ ...IMPLEMENTING, env, jj, latestHandoff })).rejects.toThrow(
      new Error(
        'the newest implement handoff of LEGION-208 (version 3) names no head: write the handoff again with `head` set to the 40-character lower-case commit you pushed as `@-`, as `jj -R "$LEGION_WORKSPACE" log -r @- --no-graph -T commit_id` prints it once the push succeeded (`dispatch handoff-write --issue LEGION-208 --phase implement --body-file <file>`), then complete again'
      )
    );
    // Nothing of the workspace is read: the record is what has to change.
    expect(calls).toEqual([]);
  }
});

/** The issue's pull request as the daemon's record holds it once it merged at the commit the
 * workspace stands on. */
const MERGED: NonNullable<LegionIssue["pullRequest"]> = {
  repo: "acme/widgets",
  number: 1247,
  head: STANDING,
  state: "merged",
};

test("a task's deleted branch uses its own merged pull request, not the issue's or another task's", async () => {
  const workspace = "/state/workspaces/acme/widgets/legion-208";
  const pane = { LEGION_ISSUE: ISSUE, LEGION_WORKSPACE: workspace };
  const branch = `legion/${ISSUE}.b`;
  const remote = `remote_bookmarks(exact:${JSON.stringify(branch)}, exact:"origin")`;
  const claim = "legion-legion-legion-208-implementer-2";
  for (const pullRequest of [MERGED, undefined]) {
    const record = {
      phase: "planning" as const,
      pullRequest: { ...MERGED, head: TIP },
      tasks: [
        {
          agent: "implementer",
          claim: "legion-legion-legion-208-implementer",
          state: "running",
          phase: "implementing",
          branch: `legion/${ISSUE}`,
          pullRequest: { ...MERGED, head: HEAD },
        },
        {
          agent: "implementer-2",
          claim,
          state: "running",
          phase: "implementing",
          branch,
          pullRequest,
        },
      ],
    };
    const step = stepCopy(pane, record, claim);
    expect(step.pullRequest).toEqual(pullRequest);
    const calls: string[][] = [];
    const jj: JjRunner = async (args, cwd) => {
      expect(cwd).toBe(`${workspace}.b`);
      calls.push([...args]);
      const revision = args[args.indexOf("-r") + 1];
      if (revision === "@-") return STANDING;
      if (revision === remote || revision === `${remote} & ${STANDING}::`) return "";
      throw new Error(`unexpected jj ${args.join(" ")}`);
    };
    const { latestHandoff } = recordingDispatch(PUSHED_RECORD);
    const report = findHandoffReport({
      phase: record.phase,
      completionPhase: "implementing",
      role: "implementer",
      env: pane,
      step,
      pullRequest: record.pullRequest,
      latestHandoff,
      jj,
    });
    if (pullRequest === undefined) {
      await expect(report).rejects.toThrow(
        `is not on ${branch}@origin: push it with \`jj -R '${workspace}.b' bookmark set ${branch}`
      );
      expect(calls).toHaveLength(2);
    } else {
      await expect(report).resolves.toEqual({
        commit: STANDING,
        handoffId: RECORD.id,
        handoffVersion: RECORD.version,
      });
      expect(calls).toHaveLength(3);
    }
  }
  const legacy = stepCopy(pane, { phase: "implementing", pullRequest: MERGED }, claim);
  expect(legacy.pullRequest).toEqual(MERGED);
  expect(legacy.bookmark).toBe(`legion/${ISSUE}`);
});

test("a task beyond its deleted branch's merged head is told to preserve and move its own working copy", async () => {
  const workspace = "/state/workspaces/acme/widgets/legion-208";
  const pane = { LEGION_ISSUE: ISSUE, LEGION_WORKSPACE: workspace };
  const branch = `legion/${ISSUE}.b`;
  const step = stepCopy(
    pane,
    {
      phase: "planning",
      pullRequest: MERGED,
      tasks: [
        {
          agent: "implementer-2",
          claim: "legion-legion-legion-208-implementer-2",
          state: "running",
          phase: "implementing",
          branch,
          pullRequest: { ...MERGED, head: TIP },
        },
      ],
    },
    "legion-legion-legion-208-implementer-2"
  );
  const jj: JjRunner = async (args, cwd) => {
    expect(cwd).toBe(`${workspace}.b`);
    return args[2] === "@-" ? STANDING : "";
  };
  const { latestHandoff } = recordingDispatch(PUSHED_RECORD);
  const error = await findHandoffReport({
    phase: "planning",
    completionPhase: "implementing",
    role: "implementer",
    env: pane,
    step,
    jj,
    latestHandoff,
  }).then(
    () => undefined,
    (error: Error) => error
  );
  expect(error).toBeInstanceOf(Error);
  const message = error?.message ?? "";
  expect(message).toContain(`the pull request on ${branch} merged at ${TIP}`);
  expect(message).toContain(`jj -R '${workspace}.b' bookmark create <name> -r @`);
  expect(message).toContain(
    `git -C '${workspace}.b' fetch origin +${TIP}:refs/tags/legion-merged/${ISSUE}.b`
  );
  expect(message).toContain(`jj -R '${workspace}.b' new ${TIP}`);
  expect(message).not.toContain('"$LEGION_WORKSPACE"');
});

// GitHub deletes `legion/<issue>` once the issue's pull request merged, so the branch is not on
// origin at all and carries no commit, the merged head among them. The daemon applies an
// implementing completion with no open pull request when its record holds that pull request
// merged, so the pane does not refuse a round at that head for the push.
test("an implementer standing on the merged head of the branch GitHub deleted reports it as its record names it", async () => {
  const { jj, calls } = fakeJj(false, "");
  const { latestHandoff } = recordingDispatch(PUSHED_RECORD);
  await expect(
    findHandoffReport({
      ...IMPLEMENTING,
      env,
      jj,
      latestHandoff,
      pullRequest: MERGED,
    })
  ).resolves.toEqual({ commit: STANDING, handoffId: RECORD.id, handoffVersion: RECORD.version });
  expect(calls).toEqual([READ_STANDING, READ_CARRIED, READ_BRANCH]);
});

// No push to the deleted branch reaches the merged pull request, so the merged head is the
// round's commit, whatever the record names: a workspace standing on another commit is told to
// stand on that head.
test("an implementer standing on another commit than the merged head of its deleted branch is refused naming that head", async () => {
  for (const named of [STANDING, TIP]) {
    const { jj, calls } = fakeJj(false, "");
    const { latestHandoff } = recordingDispatch({ ...RECORD, body: body(named) });
    await expect(
      findHandoffReport({
        ...IMPLEMENTING,
        env,
        jj,
        latestHandoff,
        pullRequest: { ...MERGED, head: TIP },
      })
    ).rejects.toThrow(
      new Error(
        `the pull request on legion/LEGION-208 merged at ${TIP}, as the daemon's record of LEGION-208 holds it, and legion/LEGION-208 is not on origin, so this round's commit is ${TIP}, not the commit this workspace stands on, ${STANDING}. Work beyond ${TIP} does not reach the default branch through this pull request: first keep every change of this workspace on a bookmark of its own with \`jj -R "$LEGION_WORKSPACE" bookmark create <name> -r @\`, which holds the working copy and every commit under it, and carry any work of yours there in a new pull request from the default branch. Then stand on ${TIP} with no push of legion/LEGION-208: fetch it into a local tag with \`git -C "$LEGION_WORKSPACE" fetch origin +${TIP}:refs/tags/legion-merged/LEGION-208\` and run \`jj -R "$LEGION_WORKSPACE" new ${TIP}\`; write the handoff again with \`head\` set to ${TIP} where it names another commit (\`dispatch handoff-write --issue LEGION-208 --phase implement --body-file <file>\`), then complete again`
      )
    );
    expect(calls).toEqual([READ_STANDING, READ_CARRIED, READ_BRANCH]);
  }
});

test("an implementer whose branch is not on origin and whose pull request has no merged head is refused naming the push", async () => {
  // No pull request, an open one and one closed without a merge, each at `@-`, and merged ones
  // whose record holds no head or a head that is no commit's 40 lower-case hexadecimal
  // characters: a branch not on origin is a push the round forgot, and the branch is not read
  // again.
  const cases: readonly LegionIssue["pullRequest"][] = [
    undefined,
    { ...MERGED, state: "open" },
    { ...MERGED, state: "closed" },
    { repo: MERGED.repo, number: MERGED.number, state: "merged" },
    { ...MERGED, head: STANDING.toUpperCase() },
    { ...MERGED, head: "HEAD; true" },
  ];
  for (const pullRequest of cases) {
    const { jj, calls } = fakeJj(false, "");
    const { latestHandoff } = recordingDispatch(PUSHED_RECORD);
    await expect(
      findHandoffReport({
        ...IMPLEMENTING,
        env,
        jj,
        latestHandoff,
        pullRequest,
      })
    ).rejects.toThrow(pushRefusal(STANDING));
    expect(calls).toEqual([READ_STANDING, READ_CARRIED]);
  }
});

// A push would make again the branch GitHub deleted, so a round at the merged head whose record
// names another head is told to write the record again, and nothing of a push.
test("an implementer at the merged head of its deleted branch whose record names another head is refused naming the rewrite, with no push", async () => {
  const { jj, calls } = fakeJj(false, "");
  const { latestHandoff } = recordingDispatch({ ...RECORD, body: body(TIP) });
  await expect(
    findHandoffReport({
      ...IMPLEMENTING,
      env,
      jj,
      latestHandoff,
      pullRequest: MERGED,
    })
  ).rejects.toThrow(
    new Error(
      `the newest implement handoff of LEGION-208 (version 3) names ${TIP} as its head, not the merged head this workspace stands on, ${STANDING}, at which the pull request on legion/LEGION-208 merged, as the daemon's record of LEGION-208 holds it: write the handoff again with \`head\` set to ${STANDING} (\`dispatch handoff-write --issue LEGION-208 --phase implement --body-file <file>\`), then complete again`
    )
  );
  expect(calls).toEqual([READ_STANDING, READ_CARRIED, READ_BRANCH]);
});

test("an implementer at the merged head whose branch is still on origin without @- is refused naming the push", async () => {
  // A branch on origin was not deleted: at a commit that does not carry `@-` it is a push the
  // round forgot, whatever the pull request's state.
  const { jj, calls } = fakeJj(false, TIP);
  const { latestHandoff } = recordingDispatch(PUSHED_RECORD);
  await expect(
    findHandoffReport({
      ...IMPLEMENTING,
      env,
      jj,
      latestHandoff,
      pullRequest: MERGED,
    })
  ).rejects.toThrow(pushRefusal(STANDING));
  expect(calls).toEqual([READ_STANDING, READ_CARRIED, READ_BRANCH]);
});

test("an implementer whose pull request merged and whose record names no readable head is refused naming what to write, before the workspace is read", async () => {
  const { jj, calls } = fakeJj(false, "");
  const { latestHandoff } = recordingDispatch({ ...RECORD, body: body() });
  await expect(
    findHandoffReport({
      ...IMPLEMENTING,
      env,
      jj,
      latestHandoff,
      pullRequest: MERGED,
    })
  ).rejects.toThrow("the newest implement handoff of LEGION-208 (version 3) names no head");
  expect(calls).toEqual([]);
});

test("the workspace and a well-formed issue key are required before jj or Dispatch is asked", async () => {
  const { jj, calls } = fakeJj();
  const { latestHandoff, reads } = recordingDispatch();
  await expect(
    findHandoffReport({
      phase: "retro",
      completionPhase: "retro",
      role: "implementer",
      env: { ...env, LEGION_WORKSPACE: undefined },
      jj,
      latestHandoff,
    })
  ).rejects.toThrow("LEGION_WORKSPACE is not set");
  await expect(
    findHandoffReport({
      ...IMPLEMENTING,
      env: { ...env, LEGION_ISSUE: "LEGION-208#x" },
      jj,
      latestHandoff,
    })
  ).rejects.toThrow('LEGION_ISSUE "LEGION-208#x" is not a Dispatch issue key like LEGION-1');
  expect(calls).toEqual([]);
  expect(reads).toEqual([]);
});

test("a failing jj surfaces its command and stderr", async () => {
  const jj: JjRunner = async (args) => {
    throw new Error(`jj ${args.join(" ")} failed: Error: There is no jj repo in "."`);
  };
  const { latestHandoff } = recordingDispatch();
  await expect(
    findHandoffReport({
      phase: "retro",
      completionPhase: "retro",
      role: "implementer",
      env,
      jj,
      latestHandoff,
    })
  ).rejects.toThrow(
    'jj log -r @- --no-graph -T commit_id failed: Error: There is no jj repo in "."'
  );
});

// The head `ready_for_update` reports: the issue branch at the remote, read with the pane's jj.
test("the branch head is the issue bookmark at origin, and empty when the remote has no such branch", async () => {
  const calls: string[][] = [];
  const answer = async (head: string) => {
    const jj: JjRunner = async (args, cwd) => {
      expect(cwd).toBe(env.LEGION_WORKSPACE);
      calls.push([...args]);
      return head;
    };
    return findPushedBranchHead({ env, jj });
  };
  await expect(answer(TIP)).resolves.toBe(TIP);
  expect(calls).toEqual([READ_BRANCH]);
  // A planner step that runs before the branch's first push: no branch at the remote, and no error.
  await expect(answer("")).resolves.toBe("");

  // The issue key names the branch, and a worker sets its own environment.
  await expect(
    findPushedBranchHead({ env: { ...env, LEGION_ISSUE: "../x" }, jj: async () => TIP })
  ).rejects.toThrow(new Error('LEGION_ISSUE "../x" is not a Dispatch issue key like LEGION-1'));
  await expect(
    findPushedBranchHead({ env: { ...env, LEGION_WORKSPACE: "" }, jj: async () => TIP })
  ).rejects.toThrow(
    new Error(
      "LEGION_WORKSPACE is not set, so ready_for_update cannot find the branch head to report"
    )
  );
});

const scratchDir = temporaryDirectories("legion-handoff");
afterEach(forgetBrokerClients);
afterEach(forgetHeldSecrets);

test("R1 local report work aborts the pane Dispatch request without losing its user agent", async () => {
  const root = scratchDir("dispatch-stop");
  const stop = new AbortController();
  const entered = Promise.withResolvers<void>();
  const response = Promise.withResolvers<Response>();
  let requestSignal: AbortSignal | undefined;
  const captured: { userAgent: string | null } = { userAgent: null };
  const fetchImpl = (async (_input, init) => {
    requestSignal = init?.signal ?? undefined;
    captured.userAgent = new Headers(init?.headers).get("user-agent");
    requestSignal?.addEventListener("abort", () => response.reject(requestSignal?.reason), {
      once: true,
    });
    entered.resolve();
    return response.promise;
  }) as typeof fetch;
  const latest = paneLatestOwnHandoff(
    { path: path.join(root, "envoy.json"), error: null },
    { ...env, DISPATCH_URL: "http://dispatch.test", DISPATCH_TOKEN: fixtureSecret("dsp") },
    root,
    "pane-session",
    "example-plugin/1.2.3",
    fetchImpl
  );
  const pending = latest(ISSUE, "implement", { signal: stop.signal }).catch(
    (error: unknown) => error
  );
  try {
    await entered.promise;
    stop.abort(new Error("host stopped"));
    expect(await pending).toBeInstanceOf(Error);
    expect(requestSignal?.aborted).toBe(true);
    expect(captured.userAgent).toBe("example-plugin/1.2.3");
  } finally {
    stop.abort();
    response.reject(new Error("test finished"));
    await pending;
  }
});

test("R1 local report work stops the actual jj child", async () => {
  const root = scratchDir("jj-stop");
  const program = path.join(root, "jj");
  await writeFile(
    program,
    `#!${process.execPath}
import { writeFileSync } from "node:fs";
const root = process.argv[3];
process.on("SIGTERM", () => {
  writeFileSync(root + "/child-stopped", "stopped");
  process.exit(0);
});
writeFileSync(root + "/child-started", "started");
setInterval(() => {}, 1000);
`,
    { mode: 0o755 }
  );
  Object.assign(process.env, versionControlEnvironment(path.join(root, "home")), {
    PATH: `${root}:${process.env.PATH ?? ""}`,
  });
  const stop = new AbortController();
  const pending = pathJj(["log"], root, { signal: stop.signal }).catch((error: unknown) => error);
  try {
    await until("the jj child started", () => Bun.file(path.join(root, "child-started")).exists());
    const reason = new Error("host stopped");
    stop.abort(reason);
    expect(await pending).toBe(reason);
    await until("the jj child stopped", () => Bun.file(path.join(root, "child-stopped")).exists());
  } finally {
    stop.abort();
    await pending;
  }
});

/** A handoff of the test's issue as Dispatch lists it, without its body. */
interface ListedHandoff {
  readonly id: string;
  readonly issue_key: string;
  readonly phase: string;
  readonly version: number;
  readonly author: { readonly kind: string; readonly id: string };
  readonly created_at: string;
}

/** A handoff of the test's issue as Dispatch lists it: its phase `word` at `version`, written by the
 * session `author`. */
function listed(word: string, version: number, author: string): ListedHandoff {
  return {
    id: `${author}-${word}-${version}`,
    issue_key: ISSUE,
    phase: word,
    version,
    author: { kind: "session", id: author },
    created_at: "2026-10-26T09:00:00Z",
  };
}

/** A pane's Dispatch holding `handoffs` of the test's issue, newest first, each with a body naming
 * `heads[id]`: the issue's handoffs route lists them without bodies and the handoff route answers
 * one by its id. Each request is recorded with its credential and its user agent. */
function handoffsDispatch(
  handoffs: readonly ListedHandoff[],
  heads: Readonly<Record<string, string>>
) {
  const requests: Array<{ url: string; authorization: string | null; userAgent: string | null }> =
    [];
  const fetchImpl = (async (input, init) => {
    const headers = new Headers(init?.headers);
    const url = input.toString();
    requests.push({
      url,
      authorization: headers.get("authorization"),
      userAgent: headers.get("user-agent"),
    });
    const { pathname } = new URL(url);
    if (pathname === `/api/v1/issues/${ISSUE}/handoffs`) return Response.json(handoffs);
    const one = handoffs.find((handoff) => pathname === `/api/v1/handoffs/${handoff.id}`);
    return one === undefined
      ? Response.json({ error: "unexpected" }, { status: 500 })
      : Response.json({ ...one, body: body(heads[one.id]) });
  }) as typeof fetch;
  return { fetchImpl, requests };
}

test("the pane's Dispatch reads the newest record of the phase this session wrote, as the session's config names it", async () => {
  const root = scratchDir("record");
  const file = { path: path.join(root, "envoy.json"), error: null } as const;
  const paneDispatchToken = fixtureSecret("dsp");
  const paneEnv = {
    ...env,
    DISPATCH_URL: "http://dispatch.test",
    DISPATCH_TOKEN: paneDispatchToken,
  };
  const own = listed("review", 3, "pane-session");
  const { fetchImpl, requests } = handoffsDispatch([own], { [own.id]: HEAD });
  // The plugin that reads names itself.
  const pane = (dispatch: typeof fetch) =>
    paneLatestOwnHandoff(file, paneEnv, root, "pane-session", "example-plugin/1.2.3", dispatch);
  const report = (latestHandoff: LatestOwnHandoff) =>
    findHandoffReport({
      phase: "reviewing",
      completionPhase: "reviewing",
      role: "reviewer",
      env: paneEnv,
      latestHandoff,
    });

  // The head travels in the record's body, from Dispatch's own answer to the completion.
  await expect(report(pane(fetchImpl))).resolves.toEqual({
    commit: HEAD,
    handoffId: own.id,
    handoffVersion: own.version,
  });
  const read = { authorization: `Bearer ${paneDispatchToken}`, userAgent: "example-plugin/1.2.3" };
  expect(requests).toEqual([
    { url: "http://dispatch.test/api/v1/issues/LEGION-208/handoffs", ...read },
    { url: `http://dispatch.test/api/v1/handoffs/${own.id}`, ...read },
  ]);

  // A phase this session wrote no record of is the missing-record refusal, though another
  // session wrote one, and this session one of another phase; no record is read by its id.
  const none = handoffsDispatch(
    [listed("review", 4, "other-session"), listed("test", 2, "pane-session")],
    {}
  );
  await expect(report(pane(none.fetchImpl))).rejects.toThrow(
    "LEGION-208 has no review handoff in Dispatch that this session wrote: write it with `dispatch handoff-write --issue LEGION-208 --phase review --body-file <file>`, then complete again"
  );
  expect(none.requests.map(({ url }) => url)).toEqual([
    "http://dispatch.test/api/v1/issues/LEGION-208/handoffs",
  ]);

  // A pane whose Dispatch is off says so, and asks nothing.
  const off = paneLatestOwnHandoff(
    file,
    env,
    root,
    "pane-session",
    "example-plugin/1.2.3",
    fetchImpl
  );
  await expect(
    findHandoffReport({
      phase: "reviewing",
      completionPhase: "reviewing",
      role: "reviewer",
      env,
      latestHandoff: off,
    })
  ).rejects.toThrow(
    /^handoff_complete could not read LEGION-208's newest review handoff from Dispatch: Dispatch is off for this pane: .*Dispatch is off; complete again once Dispatch answers$/
  );
  expect(requests).toHaveLength(2);
});

// Two agents of one role work two tasks of the issue at one time, each in its own session, and
// both write the issue's one handoff of the phase: the newest record of the phase can be the other
// session's, which the daemon refuses as this claim's (HANDOFF_SESSION_MISMATCH) and whose head is
// another task's. Each role's completion names the newest record this session wrote. The control is
// the newest record of the phase whoever wrote it: the tester and the reviewer then name the other
// session's record and its head, and the implementer is refused that head as not its `@-`.
test("a completion names the newest record of its phase that its own session wrote, though another session's is newer", async () => {
  const root = scratchDir("own");
  const file = { path: path.join(root, "envoy.json"), error: null } as const;
  const paneEnv = {
    ...env,
    DISPATCH_URL: "http://dispatch.test",
    DISPATCH_TOKEN: fixtureSecret("dsp"),
  };
  for (const [phase, role, word, head] of [
    ["implementing", "implementer", "implement", STANDING],
    ["testing", "tester", "test", HEAD],
    ["reviewing", "reviewer", "review", HEAD],
  ] as const) {
    const other = listed(word, 5, "other-session");
    const own = listed(word, 4, "pane-session");
    const { fetchImpl, requests } = handoffsDispatch(
      [other, own, listed(word, 3, "other-session"), listed(word, 2, "pane-session")],
      { [other.id]: TIP, [own.id]: head }
    );
    const latestHandoff = paneLatestOwnHandoff(
      file,
      paneEnv,
      root,
      "pane-session",
      "example-plugin/1.2.3",
      fetchImpl
    );
    const { jj } = fakeJj();
    await expect(
      findHandoffReport({ phase, completionPhase: phase, role, env: paneEnv, jj, latestHandoff }),
      role
    ).resolves.toEqual({ commit: head, handoffId: own.id, handoffVersion: own.version });
    expect(requests.map(({ url }) => url)).toEqual([
      "http://dispatch.test/api/v1/issues/LEGION-208/handoffs",
      `http://dispatch.test/api/v1/handoffs/${own.id}`,
    ]);
  }
});

// The route the reviewer's `handoff_complete` failure came from: a pane whose Dispatch has no
// bearer at all and trades its own identity at the secrets broker. There is one credential field,
// so this pane presents the DPoP token the trade minted rather than an empty bearer.
test("a pane whose Dispatch is the broker's reads the record under its own session's token", async () => {
  const root = scratchDir("broker");
  const file = { path: path.join(root, "envoy.json"), error: null } as const;
  const trades: URLSearchParams[] = [];
  const brokerToken = fixtureSecret("broker");
  const broker = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      trades.push(new URLSearchParams(await request.text()));
      return Response.json({
        access_token: brokerToken,
        issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
        token_type: "DPoP",
        expires_in: 3600,
      });
    },
  });
  const identityFile = path.join(root, "projected-token");
  await Bun.write(identityFile, `${fixtureSecret("proj")}\n`);
  const asked: Array<{ authorization: string | null; proof: string | null }> = [];
  const own = listed("review", 3, "pane-session");
  const dispatch = (async (input, init) => {
    const headers = new Headers(init?.headers);
    asked.push({
      authorization: headers.get("authorization"),
      proof: headers.get("dpop"),
    });
    const listing = new URL(input.toString()).pathname.endsWith("/handoffs");
    return Response.json(listing ? [own] : { ...own, body: RECORD.body });
  }) as typeof fetch;
  const paneEnv = {
    ...env,
    DISPATCH_URL: "http://dispatch.test",
    AGENT_SECRETS_URL: `http://127.0.0.1:${broker.port}`,
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: identityFile,
  };
  try {
    const latest = paneLatestOwnHandoff(
      file,
      paneEnv,
      root,
      "pane-session",
      "example-plugin/1.2.3",
      dispatch
    );
    await expect(latest("LEGION-208", "review")).resolves.toMatchObject({ id: own.id });
  } finally {
    broker.stop(true);
  }

  expect(trades.map((form) => form.get("session"))).toEqual(["pane-session"]);
  // The list and the record are each read under the trade's token, with a proof of its own.
  expect(asked.map((one) => one.authorization)).toEqual([
    `DPoP ${brokerToken}`,
    `DPoP ${brokerToken}`,
  ]);
  expect(asked.map((one) => typeof one.proof)).toEqual(["string", "string"]);
});

// The revsets are jj's, so a fake cannot prove them: one real repository with a bare origin, the
// round's change committed and the branch pushed, run through PATH's jj, as a pane is. A host
// with no jj runs none of the rows and says so, once for the file. The jj and git the rows run,
// and the PATH's jj the code under test (`pathJj`) starts, are the binaries this host's `jj` and
// `git` run (`jjBinary`, `gitBinary`), linked into a directory first on PATH: a wrapper on the
// host's PATH finds its jj from the HOME and PATH it is given, which here are the test's, and may
// change what jj or git does.
const withoutJj = skipWithout("jj");

// `isolatedHome` puts these on the test process as well, so the jj that the code under test
// (`pathJj`) starts is the test's and reads the test's home rather than the developer's.
restoreEnvironment([...versionControlNames, "PATH"]);

/**
 * The environment this file's real jj and git run in, and the one it puts on the test process: the
 * shared isolation fixture over a home under `root`, so neither the developer's
 * `~/.jjconfig.toml`, nor their `~/.gitconfig`, nor the system gitconfig decides a result, and a
 * PATH whose first directory holds the jj and git binaries themselves. It reaches the test process
 * too, because `pathJj` — the code under test — starts jj with the process's own environment.
 * A push of the rows below runs that git, so no wrapper's leak guard stands in front of it.
 */
async function isolatedHome(root: string): Promise<Record<string, string>> {
  const bin = path.join(root, "bin");
  await mkdir(bin);
  await symlink(await jjBinary(root), path.join(bin, "jj"));
  await symlink(await gitBinary(root), path.join(bin, "git"));
  const isolated = {
    ...versionControlEnvironment(path.join(root, "home")),
    PATH: `${bin}:${process.env.PATH ?? ""}`,
  };
  Object.assign(process.env, isolated);
  return isolated;
}

/** Runs `program` — `jj` or `git` as `env`'s PATH finds it — in `cwd` with the test's own
 * environment, failing on a non-zero exit (`runTool`). */
async function run(
  program: "jj" | "git",
  cwd: string,
  env: Record<string, string>,
  ...args: string[]
): Promise<string> {
  const found = Bun.which(program, { PATH: env.PATH ?? "" });
  if (found === null) throw new Error(`no ${program} on ${env.PATH}`);
  return await runTool(found, cwd, env, args);
}

/** Where the rows below make their repositories: the memory root (`memoryRoot`). Their jj and git
 * leave about 90 to 210 entries a row, which the afterEach above removes under Bun's 5 s for a
 * hook; with the scratch on a dev box's shared disk at a load near 1,500 that removal timed out. */
const jjScratchRoot = memoryRoot();
const jjScratchDir = temporaryDirectories("legion-handoff-jj", { root: jjScratchRoot });

/** Runs jj in `cwd` with the test's own environment, failing on a non-zero exit. */
const jj = (cwd: string, env: Record<string, string>, ...args: string[]) =>
  run("jj", cwd, env, ...args);

/** Runs PATH's git, the one a pane's `git commit` and `git push` run, as {@link jj} runs jj: the
 * linked git binary isolatedHome puts first on that PATH. */
const git = (cwd: string, env: Record<string, string>, ...args: string[]) =>
  run("git", cwd, env, ...args);

test.skipIf(withoutJj)(
  "the implementer of a second task completes on its own branch",
  async () => {
    const root = jjScratchDir("task");
    const childEnv = await isolatedHome(root);
    const workspaces = path.join(root, "workspaces", "acme", "widgets");
    await mkdir(workspaces, { recursive: true });
    const origin = path.join(root, "origin.git");
    const clone = path.join(root, "clone");
    const workspace = path.join(workspaces, "legion-208");
    const taskWorkspace = `${workspace}.b`;
    const own = `legion/${ISSUE}`;
    const branch = `${own}.b`;
    await git(root, childEnv, "init", "--bare", "--quiet", origin);
    await jj(root, childEnv, "git", "init", clone);
    await jj(clone, childEnv, "git", "remote", "add", "origin", origin);
    await jj(clone, childEnv, "workspace", "add", workspace);
    await jj(clone, childEnv, "workspace", "add", taskWorkspace);

    async function publish(copy: string, bookmark: string, text: string) {
      await writeFile(path.join(copy, "change.txt"), text);
      await jj(copy, childEnv, "describe", "-m", text);
      await jj(copy, childEnv, "new");
      const head = await jj(copy, childEnv, "log", "-r", "@-", "--no-graph", "-T", "commit_id");
      await jj(copy, childEnv, "bookmark", "set", bookmark, "-r", "@-");
      await jj(copy, childEnv, "git", "push", "--bookmark", bookmark);
      return head;
    }

    const issueHead = await publish(workspace, own, "first task");
    const taskHead = await publish(taskWorkspace, branch, "second task");
    expect(taskHead).not.toBe(issueHead);
    const pane = { LEGION_ISSUE: ISSUE, LEGION_WORKSPACE: workspace };
    const record = LegionIssueRecordResponse.parse({
      ...daemonFixture("issue-task-record.json"),
      phase: "implementing",
      completionPhase: "implementing",
      tasks: [
        {
          state: "running",
          phase: "implementing",
          branch: own,
          agent: "implementer",
          claim: "legion-legion-legion-208-implementer",
        },
        {
          state: "running",
          phase: "implementing",
          branch,
          agent: "implementer-2",
          claim: "legion-legion-legion-208-implementer-2",
        },
      ],
    });
    const step = stepCopy(pane, record, "legion-legion-legion-208-implementer-2");
    const { latestHandoff } = recordingDispatch({ ...RECORD, body: body(taskHead) });
    const pushed = await findPushedBranchHead({ env: pane, step });
    const [report] = await Promise.allSettled([
      findHandoffReport({
        phase: record.phase,
        completionPhase: record.completionPhase,
        role: "implementer",
        env: pane,
        step,
        latestHandoff,
      }),
    ]);
    expect({ pushed, report }).toEqual({
      pushed: taskHead,
      report: {
        status: "fulfilled",
        value: { commit: taskHead, handoffId: RECORD.id, handoffVersion: RECORD.version },
      },
    });

    // A record without `tasks` still names the claim's completion phase; its copy and branch
    // (`stepCopy`) are the issue's own, even when the token names the second agent.
    const legacy = stepCopy(
      pane,
      LegionIssueRecordResponse.omit({ tasks: true }).parse(record),
      "legion-legion-legion-208-implementer-2"
    );
    expect(legacy).toEqual({
      workspace,
      bookmark: own,
      phase: "implementing",
      pullRequest: record.pullRequest,
    });
    const earlier = recordingDispatch({ ...RECORD, body: body(issueHead) });
    await expect(
      findHandoffReport({
        phase: legacy.phase,
        completionPhase: record.completionPhase,
        role: "implementer",
        env: pane,
        step: legacy,
        latestHandoff: earlier.latestHandoff,
      })
    ).resolves.toEqual({ commit: issueHead, handoffId: RECORD.id, handoffVersion: RECORD.version });
    await expect(findPushedBranchHead({ env: pane, step: legacy })).resolves.toBe(issueHead);
  },
  60_000
);

test.skipIf(withoutJj)(
  "against a real jj workspace, the implementer's report refuses an @- the branch does not carry and a record naming another commit, and names @- once it is pushed and recorded",
  async () => {
    const root = jjScratchDir("jj");
    const workspace = path.join(root, "workspace");
    const childEnv = await isolatedHome(root);
    const paneEnv = { ...versionControlIdentity, LEGION_WORKSPACE: workspace, LEGION_ISSUE: ISSUE };
    await run("git", root, childEnv, "init", "--bare", "--quiet", path.join(root, "origin.git"));
    await jj(root, childEnv, "git", "init", workspace);
    await jj(workspace, childEnv, "git", "remote", "add", "origin", path.join(root, "origin.git"));
    await writeFile(path.join(workspace, "main.py"), 'print("hi")\n');
    await jj(workspace, childEnv, "describe", "-m", "implement: the change");
    await jj(workspace, childEnv, "new");
    const change = await jj(
      workspace,
      childEnv,
      "log",
      "-r",
      "@-",
      "--no-graph",
      "-T",
      "commit_id"
    );
    expect(change).toMatch(/^[0-9a-f]{40}$/);
    // The head the implementer's record names, as that round wrote it.
    let head = change;
    const { latestHandoff } = fakeLatestHandoff(async () => ({ ...RECORD, body: body(head) }));
    const report = () =>
      findHandoffReport({
        ...IMPLEMENTING,
        env: paneEnv,
        jj: pathJj,
        latestHandoff,
      });

    // Committed but not pushed: the branch does not exist at origin yet, so it does not carry the
    // commit the workspace stands on.
    await expect(report()).rejects.toThrow(
      `the commit this workspace stands on, ${change}, is not on legion/${ISSUE}@origin`
    );
    await expect(findPushedBranchHead({ env: paneEnv })).resolves.toBe("");

    // Pushed: the head the record names, the commit the workspace stands on, is reported with the
    // record.
    await jj(workspace, childEnv, "bookmark", "set", `legion/${ISSUE}`, "-r", "@-");
    await jj(workspace, childEnv, "git", "push", "--bookmark", `legion/${ISSUE}`);
    await expect(report()).resolves.toEqual({
      commit: change,
      handoffId: RECORD.id,
      handoffVersion: RECORD.version,
    });

    // Reading the remote head must not snapshot another role's unsaved work.
    const workspaceHead = () =>
      jj(
        workspace,
        childEnv,
        "log",
        "--ignore-working-copy",
        "-r",
        "@",
        "--no-graph",
        "-T",
        "commit_id"
      );
    const before = await workspaceHead();
    const pendingEdit = path.join(workspace, "pending-edit.txt");
    await writeFile(pendingEdit, "an unsnapshotted change\n");
    await expect(findPushedBranchHead({ env: paneEnv })).resolves.toBe(change);
    expect(await workspaceHead()).toBe(before);
    await rm(pendingEdit);

    // A head this repository has never seen is the rewrite's refusal, not a jj error about a
    // revision: jj is asked about the commit the workspace stands on, never about the record's
    // head.
    head = "0123456789abcdef0123456789abcdef01234567";
    await expect(report()).rejects.toThrow(
      `the newest implement handoff of ${ISSUE} (version ${RECORD.version}) names ${head} as its head, not the commit this workspace stands on, ${change}, which legion/${ISSUE}@origin carries`
    );

    // A later commit not pushed yet is refused naming the push, whether the record names that
    // commit or, as a round that forgot the push writes it, the branch's tip at origin; the
    // refusal shows the head the record names. Once the push lands, the record still naming that
    // older tip is refused naming the rewrite: the branch carries its head, and the round's work
    // was done against the pushed commit. A push that moves the branch ahead of a worker's
    // evidence decides nothing for the three roles that read no workspace; the implementer's
    // round is the commit its workspace stands on, so its record is held to that commit, and a
    // record naming it is reported.
    await writeFile(path.join(workspace, "main.py"), 'print("bye")\n');
    await jj(workspace, childEnv, "describe", "-m", "implement: the fix");
    await jj(workspace, childEnv, "new");
    const fix = await jj(workspace, childEnv, "log", "-r", "@-", "--no-graph", "-T", "commit_id");
    head = fix;
    await expect(report()).rejects.toThrow(
      `the commit this workspace stands on, ${fix}, is not on legion/${ISSUE}@origin`
    );
    head = change;
    const forgotten = report();
    await expect(forgotten).rejects.toThrow(
      `the commit this workspace stands on, ${fix}, is not on legion/${ISSUE}@origin`
    );
    await expect(forgotten).rejects.toThrow(
      `names ${change}, so when that is another commit, write the handoff again with \`head\` set to ${fix}`
    );
    await jj(workspace, childEnv, "bookmark", "set", `legion/${ISSUE}`, "-r", "@-");
    await jj(workspace, childEnv, "git", "push", "--bookmark", `legion/${ISSUE}`);
    await expect(report()).rejects.toThrow(
      `the newest implement handoff of ${ISSUE} (version ${RECORD.version}) names ${change} as its head, not the commit this workspace stands on, ${fix}, which legion/${ISSUE}@origin carries`
    );
    head = fix;
    await expect(report()).resolves.toEqual({
      commit: fix,
      handoffId: RECORD.id,
      handoffVersion: RECORD.version,
    });

    // Retro reports the commit the workspace stands on, whatever the record names: here the older
    // change.
    head = change;
    await expect(
      findHandoffReport({
        phase: "retro",
        completionPhase: "retro",
        role: "implementer",
        env: paneEnv,
        jj: pathJj,
        latestHandoff,
      })
    ).resolves.toEqual({ commit: fix });
  },
  60_000
);

// R4 of dispatch://INFRA-4036, in the pod's layout, which the row above does not build: the
// workspace is a jj workspace of a colocated clone, and so a git worktree of it, and the round's
// commit is made with `git commit` and pushed with `git push`, so jj has not seen it. The report's
// read of `@-` (`STANDING`) snapshots the workspace, which imports git's HEAD, and that snapshot is
// what filled a large workspace's pod; whatever makes it cheaper must leave it answering the
// commit git made. The control shows jj still standing on the older commit before that read, so
// the answer is the snapshot's import and not something jj already knew. A host whose jj makes no
// git worktree fails the row saying so, rather than passing it on another layout.
test.skipIf(withoutJj)(
  "against a real jj workspace that is a git worktree, the implementer's report answers a commit made with git commit and pushed with git push",
  async () => {
    const root = jjScratchDir("worktree");
    const origin = path.join(root, "origin.git");
    const seed = path.join(root, "seed");
    const clone = path.join(root, "clone");
    const workspace = path.join(root, "workspace");
    const childEnv = await isolatedHome(root);
    // The fixture's environment writes no git identity, and `git commit` reads none of jj's.
    const gitEnv = {
      ...childEnv,
      GIT_AUTHOR_NAME: versionControlIdentity.JJ_USER,
      GIT_AUTHOR_EMAIL: versionControlIdentity.JJ_EMAIL,
      GIT_COMMITTER_NAME: versionControlIdentity.JJ_USER,
      GIT_COMMITTER_EMAIL: versionControlIdentity.JJ_EMAIL,
    };
    const paneEnv = { ...versionControlIdentity, LEGION_WORKSPACE: workspace, LEGION_ISSUE: ISSUE };

    // A bare origin with one commit on `main`, its clone made colocated, and a jj workspace of
    // that clone, as a pod's shared clone and its issue's workspace are.
    await git(root, gitEnv, "init", "--bare", "--quiet", "--initial-branch=main", origin);
    await git(root, gitEnv, "init", "--quiet", "--initial-branch=main", seed);
    await writeFile(path.join(seed, "README.md"), "seed\n");
    await git(seed, gitEnv, "add", "README.md");
    await git(seed, gitEnv, "commit", "--quiet", "-m", "the base");
    await git(seed, gitEnv, "push", "--quiet", origin, "main");
    await git(root, gitEnv, "clone", "--quiet", origin, clone);
    await jj(root, childEnv, "git", "init", "--colocate", clone);
    await jj(root, childEnv, "workspace", "add", workspace, "-R", clone);

    // git's own answer, not the `.git` file's text, which a newer git writes relative.
    const cloneGit = await realpath(path.join(clone, ".git"));
    const common = await git(workspace, gitEnv, "rev-parse", "--git-common-dir").then(
      (answer) => realpath(path.resolve(workspace, answer)),
      (error: unknown) => `no repository (${error instanceof Error ? error.message : error})`
    );
    if (common !== cloneGit) {
      throw new Error(
        `this host's jj made ${workspace} no git worktree of ${clone}, so the row cannot build the pod's layout: git there answers ${common} as its common directory, not ${cloneGit}`
      );
    }

    /** The commit the workspace stands on, read without a snapshot. */
    const standing = () =>
      jj(
        root,
        childEnv,
        "--ignore-working-copy",
        "-R",
        workspace,
        "log",
        "-r",
        "@-",
        "--no-graph",
        "-T",
        "commit_id"
      );
    const before = await standing();
    expect(before).toMatch(/^[0-9a-f]{40}$/);

    await writeFile(path.join(workspace, "main.py"), 'print("hi")\n');
    await git(workspace, gitEnv, "add", "main.py");
    await git(workspace, gitEnv, "commit", "--quiet", "-m", "implement: the change");
    await git(workspace, gitEnv, "push", "--quiet", "origin", `HEAD:refs/heads/legion/${ISSUE}`);
    const commit = await git(workspace, gitEnv, "rev-parse", "HEAD");

    // The control: jj has not snapshotted since `git commit`, so it still stands on `before`.
    expect(await standing()).toBe(before);

    // The record names the commit git made, as the round writes it once the push succeeded.
    const { latestHandoff } = fakeLatestHandoff(async () => ({ ...RECORD, body: body(commit) }));
    await expect(
      findHandoffReport({
        ...IMPLEMENTING,
        env: paneEnv,
        jj: pathJj,
        latestHandoff,
      })
    ).resolves.toEqual({ commit, handoffId: RECORD.id, handoffVersion: RECORD.version });
  },
  60_000
);

// GitHub deletes `legion/<issue>` once the issue's pull request merged, and keeps the pull
// request's own head ref; the pane's next fetch takes `legion/<issue>@origin` away, so the branch
// carries no commit at all. The revsets are jj's, so the row deletes the branch in a real bare
// origin, as GitHub does, and fetches it as the pane does. Under jj's default
// `git.abandon-unreachable-commits`, which the row's repository keeps while Legion's clones set it
// false, that fetch abandons the pushed commit and moves the workspace off it, so the row stands on
// the merged head again as the merged-head refusal tells a round to: it fetches the head into a
// local tag with git, in a colocated workspace as the pod's workspace is a git worktree, and runs
// `jj new` on it.
test.skipIf(withoutJj)(
  "against a real jj workspace whose branch was deleted at origin, the implementer's report names the merged head it stands on, refuses the push without a merge, and names the merged head from a later commit",
  async () => {
    const root = jjScratchDir("merged");
    const origin = path.join(root, "origin.git");
    const workspace = path.join(root, "workspace");
    const childEnv = await isolatedHome(root);
    const paneEnv = { ...versionControlIdentity, LEGION_WORKSPACE: workspace, LEGION_ISSUE: ISSUE };
    /** The commit the workspace stands on. */
    const standing = () =>
      jj(workspace, childEnv, "log", "-r", "@-", "--no-graph", "-T", "commit_id");
    await git(root, childEnv, "init", "--bare", "--quiet", origin);
    await jj(root, childEnv, "git", "init", "--colocate", workspace);
    await jj(workspace, childEnv, "git", "remote", "add", "origin", origin);
    await writeFile(path.join(workspace, "README.md"), "base\n");
    await jj(workspace, childEnv, "describe", "-m", "the base");
    await jj(workspace, childEnv, "new");
    await jj(workspace, childEnv, "bookmark", "set", "main", "-r", "@-");
    await jj(workspace, childEnv, "git", "push", "--bookmark", "main");
    await writeFile(path.join(workspace, "main.py"), 'print("hi")\n');
    await jj(workspace, childEnv, "describe", "-m", "implement: the change");
    await jj(workspace, childEnv, "new");
    const change = await standing();
    await jj(workspace, childEnv, "bookmark", "set", `legion/${ISSUE}`, "-r", "@-");
    await jj(workspace, childEnv, "git", "push", "--bookmark", `legion/${ISSUE}`);

    // GitHub's merge keeps the pull request's head ref and deletes the branch, at origin and not
    // by the pane; then the pane's fetch. The control: jj no longer knows the branch at origin.
    await git(root, childEnv, "--git-dir", origin, "update-ref", "refs/pull/1/head", change);
    await git(root, childEnv, "--git-dir", origin, "branch", "--quiet", "-D", `legion/${ISSUE}`);
    await jj(workspace, childEnv, "git", "fetch");
    expect(
      await jj(workspace, childEnv, "log", "-r", REMOTE, "--no-graph", "-T", "commit_id")
    ).toBe("");
    // The refusal's remedy: the merged head fetched into a local tag, and a new change on it. The
    // clone holds that tag at an earlier commit, as at an earlier merged head, which an unforced
    // fetch refuses to move and the forced refspec moves.
    const tag = `refs/tags/legion-merged/${ISSUE}`;
    await git(root, childEnv, "-C", workspace, "fetch", "--quiet", "origin", `main:${tag}`);
    await expect(
      git(root, childEnv, "-C", workspace, "fetch", "origin", `${change}:${tag}`)
    ).rejects.toThrow("would clobber existing tag");
    await git(root, childEnv, "-C", workspace, "fetch", "--quiet", "origin", `+${change}:${tag}`);
    expect(await git(root, childEnv, "-C", workspace, "rev-parse", tag)).toBe(change);
    await jj(workspace, childEnv, "new", change);
    expect(await standing()).toBe(change);

    // The head the implementer's record names, as that round wrote it.
    let head = change;
    const { latestHandoff } = fakeLatestHandoff(async () => ({ ...RECORD, body: body(head) }));
    const merged = { state: "merged", head: change } as const;
    const report = (pullRequest: LegionIssue["pullRequest"]) =>
      findHandoffReport({
        ...IMPLEMENTING,
        env: paneEnv,
        jj: pathJj,
        latestHandoff,
        pullRequest,
      });
    await expect(report(merged)).resolves.toEqual({
      commit: change,
      handoffId: RECORD.id,
      handoffVersion: RECORD.version,
    });
    await expect(report(undefined)).rejects.toThrow(
      `the commit this workspace stands on, ${change}, is not on legion/${ISSUE}@origin: push it`
    );

    // Work beyond the merged head, recorded at its own commit: no push to the deleted branch
    // reaches the pull request, so the round is told to stand on the merged head.
    await writeFile(path.join(workspace, "main.py"), 'print("bye")\n');
    await jj(workspace, childEnv, "describe", "-m", "implement: beyond the merge");
    await jj(workspace, childEnv, "new");
    const later = await standing();
    head = later;
    await expect(report(merged)).rejects.toThrow(
      `the pull request on legion/${ISSUE} merged at ${change}, as the daemon's record of ${ISSUE} holds it, and legion/${ISSUE} is not on origin, so this round's commit is ${change}, not the commit this workspace stands on, ${later}. Work beyond ${change} does not reach the default branch through this pull request: first keep every change of this workspace on a bookmark of its own with \`jj -R "$LEGION_WORKSPACE" bookmark create <name> -r @\`, which holds the working copy and every commit under it, and carry any work of yours there in a new pull request from the default branch. Then stand on ${change} with no push of legion/${ISSUE}: fetch it into a local tag with \`git -C "$LEGION_WORKSPACE" fetch origin +${change}:refs/tags/legion-merged/${ISSUE}\` and run \`jj -R "$LEGION_WORKSPACE" new ${change}\``
    );
  },
  60_000
);

// A git lock an interrupted git or jj left in the workspace fails every jj that snapshots a change
// into the working copy (jj rewrites the git index then). In a pod the roles container's launcher
// sweeps such a lock once it is more than 15 minutes old and no process of the container holds it
// open, so the note tells the role to run the command again; this test removes nothing either.
// The failure names the lock and its age, and the lock stays.
test.skipIf(withoutJj)(
  "a jj that fails on a stale git lock names it, its age, and when it goes",
  async () => {
    const root = jjScratchDir("lock");
    const workspace = path.join(root, "workspace");
    const childEnv = await isolatedHome(root);
    await jj(root, childEnv, "git", "init", "--colocate", workspace);
    await writeFile(path.join(workspace, "main.py"), 'print("hi")\n');
    const lock = path.join(workspace, ".git", "index.lock");
    await writeFile(lock, "");
    const written = new Date(Date.now() - 31 * 60 * 1000);
    await utimes(lock, written, written);

    const failure = pathJj(["diff", "-r", "@", "--name-only"], workspace);
    await expect(failure).rejects.toThrow("Could not acquire lock for index file");
    await expect(failure).rejects.toThrow(
      new RegExp(
        `git lock ${lock.replaceAll(/[.*+?^${}()|[\]\\]/g, "\\$&")} was last written 31m\\d+s ago and blocks this command\\. The launcher of the issue's pod removes a git lock .* Under the tmux runtime nothing removes it: .* Run the command again in about 16 minutes\\. If the lock is still there after that time, tell the issue's architect\\.`
      )
    );
    expect((await lstat(lock)).isFile()).toBe(true);
  },
  60_000
);
