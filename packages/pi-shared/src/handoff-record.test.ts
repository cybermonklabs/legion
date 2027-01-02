import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { lstat, mkdir, realpath, rm, symlink, utimes, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { LEGION_ROLES, type LegionRole } from "@legion/contracts";
import {
  LEGION_PHASES,
  type LegionIssue,
  LegionIssueRecordResponse,
  type LegionPhase,
} from "@legion/contracts/legion-api";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  versionControlEnvironment,
  versionControlIdentity,
  versionControlNames,
} from "@legion/test-fixtures/version-control-environment";
import { gitBinary, jjBinary, runTool } from "@legion/test-fixtures/version-control-tools";
import { settled } from "@legion/test-fixtures/wait";
import {
  findHandoffReport,
  findPushedBranchHead,
  type HandoffReport,
  type JjRunner,
  jjWithin,
  pathJj,
  type StepCopy,
  stepCopy,
  taskReportStepCopy,
} from "./handoff-record";

const ISSUE = "LEGION-208";
const STANDING = "c0de0000000000000000000000000000000000ff";
const TIP = "210d53a9d1b109df97fbb5dd5041d659dbab1323";
const HEAD = "9f2c81d4e6b70a35c9d8e1f4a2b6038d5c7e9a14";
const SHA256_STANDING = `4e3aaa1c${"5".repeat(52)}f560`;
const SHA256_TIP = `210d${"3".repeat(56)}1323`;
const SHA256_HEAD = `9f2c${"8".repeat(56)}9a14`;
const REMOTE = 'remote_bookmarks(exact:"legion/LEGION-208", exact:"origin")';
const body = (head?: unknown) =>
  JSON.stringify({ schemaVersion: 1, issue: ISSUE, ...(head === undefined ? {} : { head }) });
const REPORT = body(HEAD);

const env = { LEGION_WORKSPACE: "/workspaces/LEGION-208", LEGION_ISSUE: ISSUE };

const standinJjDir = temporaryDirectories("legion-handoff-standin-jj");

test("a jj that does not end is stopped at its limit, and the error names it", async () => {
  const bin = standinJjDir();
  await writeFile(path.join(bin, "jj"), "#!/bin/sh\nexec sleep 600\n", { mode: 0o700 });
  process.env.PATH = `${bin}${path.delimiter}${process.env.PATH ?? ""}`;
  await expect(settled("the stopped jj", jjWithin(200)(["log", "-r", "@-"], bin))).rejects.toThrow(
    `jj log -r @- in ${bin} did not end within 0.2 seconds and was stopped.`
  );
});

test("a jj that fails without a word is reported with how it ended", async () => {
  const bin = standinJjDir();
  process.env.PATH = `${bin}${path.delimiter}${process.env.PATH ?? ""}`;
  for (const [script, ended] of [
    ["exit 3", "(exit code 3)"],
    ["kill -9 $$", "(SIGKILL)"],
  ]) {
    await writeFile(path.join(bin, "jj"), `#!/bin/sh\n${script}\n`, { mode: 0o700 });
    await expect(jjWithin(10_000)(["log", "-r", "@-"], bin)).rejects.toThrow(
      `jj log -r @- failed: Command failed: jj -R ${bin} log -r @- ${ended}`
    );
  }
});

test("a report whose task's working copy was never made names it and the command that makes it", async () => {
  const workspace = path.join(standinJjDir(), "legion-208.a");
  await expect(
    findHandoffReport({
      ...IMPLEMENTING,
      step: { workspace, bookmark: "legion/LEGION-208.a", phase: "implementing" },
      env,
      jj: jjWithin(10_000),
      report: PUSHED,
    })
  ).rejects.toThrow(
    `jj log -r @- --no-graph -T commit_id failed: the directory ${workspace} does not exist. It is the working copy of your task's branch, legion/LEGION-208.a: run the \`legion working-copy --branch legion/LEGION-208.a\` command of your brief, which makes it and prints its path, commit and push your work there, then send this call again`
  );
});

function daemonFixture(name: string): Record<string, unknown> {
  return JSON.parse(
    readFileSync(path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name), "utf8")
  );
}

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

const READ_STANDING = ["log", "-r", "@-", "--no-graph", "-T", "commit_id"];
const READ_CARRIED = ["log", "-r", `${REMOTE} & ${STANDING}::`, "--no-graph", "-T", "commit_id"];
const READ_BRANCH = ["log", "--ignore-working-copy", "-r", REMOTE, "--no-graph", "-T", "commit_id"];

const pushRefusal = (named: string) =>
  new Error(
    `the commit this workspace stands on, ${STANDING}, is not on legion/LEGION-208@origin: push it with \`jj bookmark set legion/LEGION-208 -r @- && jj git push --bookmark legion/LEGION-208\`; the report's \`head\` must name that pushed commit, and your implement report names ${named}, so when that is another commit, set its \`head\` to ${STANDING}; then complete again`
  );

const PUSHED = body(STANDING);

const IMPLEMENTING = {
  phase: "implementing",
  completionPhase: "implementing",
  role: "implementer",
} as const;

test("the implementer's round sends its report and the pushed @- it names", async () => {
  const { jj, calls } = fakeJj();
  await expect(
    findHandoffReport({
      phase: "implementing",
      completionPhase: "implementing",
      role: "implementer",
      env,
      jj,
      report: PUSHED,
    })
  ).resolves.toEqual({ commit: STANDING, report: PUSHED });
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

test("every file-backed role sends its report and the head it names", async () => {
  for (const [phase, role] of [
    ["planning", "planner"],
    ["testing", "tester"],
    ["reviewing", "reviewer"],
  ] as const) {
    const { jj, calls } = fakeJj();
    await expect(
      findHandoffReport({ phase, completionPhase: phase, role, env, jj, report: REPORT })
    ).resolves.toEqual({ commit: HEAD, report: REPORT });
    expect(calls).toEqual([]);
  }
});

test("an implementation role assigned a check reports its exact revision without pushing", async () => {
  const { jj, calls } = fakeJj();
  const phase = "reviewing";
  await expect(
    findHandoffReport({
      phase,
      completionPhase: phase,
      role: "implementer",
      env,
      step: taskReportStepCopy(env, phase, undefined, undefined),
      jj,
      report: REPORT,
    })
  ).resolves.toEqual({ commit: HEAD, report: REPORT });
  expect(calls).toEqual([]);
});

test("a report naming no head, or one of another shape, leaves those three without a commit", async () => {
  const unreadable = [
    body(),
    body(HEAD.slice(0, 39)),
    body(HEAD.toUpperCase()),
    body(`${HEAD} `),
    body(SHA256_HEAD.slice(0, 63)),
    body(`${SHA256_HEAD}0`),
    body(SHA256_HEAD.toUpperCase()),
    body(42),
    body(null),
  ];
  for (const report of unreadable) {
    for (const [phase, role] of [
      ["planning", "planner"],
      ["testing", "tester"],
      ["reviewing", "reviewer"],
    ] as const) {
      const { jj, calls } = fakeJj();
      await expect(
        findHandoffReport({ phase, completionPhase: phase, role, env, jj, report })
      ).resolves.toEqual({ report });
      expect(calls).toEqual([]);
    }
  }
});

test("every file-backed role sends the 64-digit head of a SHA-256 repository its report names", async () => {
  const report = body(SHA256_HEAD);
  for (const [phase, role] of [
    ["planning", "planner"],
    ["testing", "tester"],
    ["reviewing", "reviewer"],
  ] as const) {
    const { jj, calls } = fakeJj();
    await expect(
      findHandoffReport({ phase, completionPhase: phase, role, env, jj, report })
    ).resolves.toEqual({ commit: SHA256_HEAD, report });
    expect(calls).toEqual([]);
  }
});

test("the implementer of a SHA-256 repository sends its report and the pushed 64-digit @- it names", async () => {
  const carried = `${REMOTE} & ${SHA256_STANDING}::`;
  const calls: string[][] = [];
  const jj: JjRunner = async (args, cwd) => {
    expect(cwd).toBe(env.LEGION_WORKSPACE);
    calls.push([...args]);
    const revision = args[args.indexOf("-r") + 1];
    if (revision === "@-") return SHA256_STANDING;
    if (revision === carried) return SHA256_TIP;
    throw new Error(`unexpected jj ${args.join(" ")}`);
  };
  const report = body(SHA256_STANDING);
  await expect(findHandoffReport({ ...IMPLEMENTING, env, jj, report })).resolves.toEqual({
    commit: SHA256_STANDING,
    report,
  });
  expect(calls).toEqual([READ_STANDING, ["log", "-r", carried, "--no-graph", "-T", "commit_id"]]);
});

test("the implementer of a SHA-256 repository whose branch went after its pull request merged sends the 64-digit merged head", async () => {
  const calls: string[][] = [];
  const jj: JjRunner = async (args, cwd) => {
    expect(cwd).toBe(env.LEGION_WORKSPACE);
    calls.push([...args]);
    const revision = args[args.indexOf("-r") + 1];
    if (revision === "@-") return SHA256_STANDING;
    if (revision === REMOTE || revision === `${REMOTE} & ${SHA256_STANDING}::`) return "";
    throw new Error(`unexpected jj ${args.join(" ")}`);
  };
  const report = body(SHA256_STANDING);
  await expect(
    findHandoffReport({
      ...IMPLEMENTING,
      env,
      jj,
      report,
      step: {
        workspace: env.LEGION_WORKSPACE,
        bookmark: "legion/LEGION-208",
        phase: "implementing",
        pullRequest: { ...MERGED, head: SHA256_STANDING },
      },
    })
  ).resolves.toEqual({ commit: SHA256_STANDING, report });
  expect(calls).toHaveLength(3);
});

test("every other completion sends the commit the workspace stands on, and any report it is given for the daemon to judge", async () => {
  for (const [phase, role] of [
    ["retro", "implementer"],
    ["merging", "merger"],
    ["admitted", "architect"],
    ["accepting", "architect"],
  ] as const) {
    const { jj, calls } = fakeJj();
    await expect(
      findHandoffReport({ phase, completionPhase: phase, role, env, jj })
    ).resolves.toEqual({ commit: STANDING });
    expect(calls).toEqual([READ_STANDING]);
    await expect(
      findHandoffReport({ phase, completionPhase: phase, role, env, jj, report: REPORT })
    ).resolves.toEqual({ commit: STANDING, report: REPORT });
  }
});

test("a role of the issue's plan sends the commit the workspace stands on", async () => {
  for (const [phase, role] of [
    ["step", "checker"],
    ["step", "code-checker"],
    ["testing", "checker"],
  ] as const) {
    const { jj, calls } = fakeJj();
    await expect(
      findHandoffReport({ phase, completionPhase: "step", role, env, jj })
    ).resolves.toEqual({ commit: STANDING });
    expect(calls).toEqual([["log", "-r", "@-", "--no-graph", "-T", "commit_id"]]);
  }
});

test("a reviewer whose review moved its issue on sends its review report and the head it names", async () => {
  for (const phase of ["implementing", "accepting"] as const) {
    const { jj, calls } = fakeJj();
    await expect(
      findHandoffReport({
        phase,
        completionPhase: "reviewing",
        role: "reviewer",
        env,
        jj,
        report: REPORT,
      })
    ).resolves.toEqual({ commit: HEAD, report: REPORT });
    expect(calls).toEqual([]);
  }
});

test("a reviewer whose step runs beside the tester's, while its issue stands in testing, sends its review report and the head it names", async () => {
  const { jj, calls } = fakeJj();
  await expect(
    findHandoffReport({
      phase: "testing",
      completionPhase: "reviewing",
      role: "reviewer",
      env,
      jj,
      report: REPORT,
    })
  ).resolves.toEqual({ commit: HEAD, report: REPORT });
  expect(calls).toEqual([]);
});

test("a tester whose issue moved on to reviewing sends its test report", async () => {
  const { jj, calls } = fakeJj();
  await expect(
    findHandoffReport({
      phase: "reviewing",
      completionPhase: "testing",
      role: "tester",
      env,
      jj,
      report: REPORT,
    })
  ).resolves.toEqual({ commit: HEAD, report: REPORT });
  expect(calls).toEqual([]);
});

const SIBLING = "c0de".repeat(10);

type HandoffWord = "plan" | "implement" | "test" | "review";

const HEADS: Readonly<Record<HandoffWord, string>> = {
  plan: "a1".repeat(20),
  implement: "b2".repeat(20),
  test: "c3".repeat(20),
  review: "d4".repeat(20),
};

const PUSH_IT = "is not on legion/LEGION-208@origin: push it";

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

function sentLine(sent: HandoffReport): string {
  return sent.report === undefined
    ? `commit ${sent.commit}`
    : `report ${sent.report}, commit ${sent.commit}`;
}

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

const WRITTEN: Readonly<Partial<Record<LegionPhase, { word: HandoffWord; role: LegionRole }>>> = {
  planning: { word: "plan", role: "planner" },
  implementing: { word: "implement", role: "implementer" },
  testing: { word: "test", role: "tester" },
  reviewing: { word: "review", role: "reviewer" },
};

// If this test fails because it is brittle, delete it.
test("every completion phase the daemon names, wherever the issue stands: a phase the issue has left runs no workspace check, and reads its head from its report", async () => {
  const wrong: string[] = [];
  let rows = 0;
  for (const role of [...LEGION_ROLES, "checker"]) {
    for (const completionPhase of COMPLETION_PHASES) {
      for (const phase of LEGION_PHASES) {
        rows += 1;
        const at = `the ${role} completing ${completionPhase} at ${phase}`;
        const { jj, asked } = siblingWorkspace();
        const written = WRITTEN[completionPhase];
        const given = written?.role === role ? body(HEADS[written.word]) : undefined;
        const sent = await findHandoffReport({
          phase,
          completionPhase,
          role,
          env,
          jj,
          ...(given === undefined ? {} : { report: given }),
        }).catch((error: Error) => error);
        const line = sent instanceof Error ? `nothing: ${sent.message}` : sentLine(sent);
        const reads = asked.length === 0 ? "nothing" : asked.join(" and ");
        if (
          completionPhase !== phase &&
          (reads === "@- and origin" ||
            (!(sent instanceof Error) && sent.report !== undefined && sent.commit === SIBLING))
        ) {
          wrong.push(`${at} breaks the left-phase rule: it sent ${line}, reading ${reads}`);
        }
        let wanted = sentLine({ commit: SIBLING });
        let wantedReads = "@-";
        if (written !== undefined && given !== undefined) {
          if (completionPhase === phase && role === "implementer") {
            wanted = `nothing: …${PUSH_IT}…`;
            wantedReads = "@- and origin";
          } else {
            wanted = sentLine({ commit: HEADS[written.word], report: given });
            wantedReads = "nothing";
          }
        }
        const right =
          sent instanceof Error
            ? wanted.startsWith("nothing: ") && line.includes(PUSH_IT)
            : line === wanted;
        if (!right || reads !== wantedReads) {
          wrong.push(
            `${at} sent ${line}, reading ${reads} of the workspace; want ${wanted}, reading ${wantedReads}`
          );
        }
      }
    }
  }
  expect(rows).toBe((LEGION_ROLES.length + 1) * COMPLETION_PHASES.length * LEGION_PHASES.length);
  expect(wrong).toEqual([]);
});

test("the pane sends for the phase the daemon names for the claim, not one the role and the issue's phase give", async () => {
  const implementing = siblingWorkspace();
  const report = body(HEADS.implement);
  await expect(
    findHandoffReport({
      phase: "merging",
      completionPhase: "implementing",
      role: "implementer",
      env,
      jj: implementing.jj,
      report,
    })
  ).resolves.toEqual({ commit: HEADS.implement, report });
  expect(implementing.asked).toEqual([]);

  const retro = siblingWorkspace();
  await expect(
    findHandoffReport({
      phase: "testing",
      completionPhase: "retro",
      role: "implementer",
      env,
      jj: retro.jj,
    })
  ).resolves.toEqual({ commit: SIBLING });
  expect(retro.asked).toEqual(["@-"]);
});

test("a record that names no completion phase is refused before the workspace is read, wherever the issue stands", async () => {
  for (const [phase, role] of [
    ["testing", "tester"],
    ["retro", "implementer"],
    ["step", "checker"],
    ["reviewing", "tester"],
    ["done", "merger"],
  ] as const) {
    const { jj, calls } = fakeJj();
    await expect(
      findHandoffReport({ phase, role, env, jj, report: REPORT })
    ).rejects.toBeInstanceOf(Error);
    expect(calls).toEqual([]);
  }
});

test("an implementer whose report names no readable head is refused naming what to write, wherever its phase stands", async () => {
  for (const phase of ["implementing", "planning", "testing"] as const) {
    for (const report of [body(), body("the tip")]) {
      const { jj, calls } = fakeJj();
      await expect(findHandoffReport({ ...IMPLEMENTING, phase, env, jj, report })).rejects.toThrow(
        new Error(
          'your implement report names no head: complete again with the report\'s `head` set to the commit you pushed as `@-`, its whole id of 40 lowercase hex characters, or 64 for a SHA-256 repository, as `jj -R "$LEGION_WORKSPACE" log -r @- --no-graph -T commit_id` prints it once the push succeeded'
        )
      );
      expect(calls).toEqual([]);
    }
  }
});

test("a phase the role works with no report is refused naming the report", async () => {
  const { jj, calls } = fakeJj();
  await expect(
    findHandoffReport({ phase: "testing", completionPhase: "testing", role: "tester", env, jj })
  ).rejects.toThrow(
    new Error(
      "the tester's completion of testing carries its test report: call handoff_complete again with `report`, the text of one JSON object holding `head`, the commit the work it reports was done against, its whole id of 40 lowercase hex characters, or 64 for a SHA-256 repository, and the fields your role's instructions give"
    )
  );
  expect(calls).toEqual([]);
});

test("a phase the role left, completed with no report, sends @- alone for the daemon to answer", async () => {
  for (const [phase, completionPhase, role] of [
    ["held", "testing", "tester"],
    ["admitted", "planning", "planner"],
    ["testing", "implementing", "implementer"],
    ["implementing", "reviewing", "reviewer"],
  ] as const) {
    const { jj, calls } = fakeJj(false);
    await expect(findHandoffReport({ phase, completionPhase, role, env, jj })).resolves.toEqual({
      commit: STANDING,
    });
    expect(calls).toEqual([READ_STANDING]);
  }
});

test("an implementer whose @- is not on its branch at origin is refused naming the push and the report", async () => {
  for (const named of [TIP, STANDING]) {
    const { jj, calls } = fakeJj(false);
    await expect(
      findHandoffReport({ ...IMPLEMENTING, env, jj, report: body(named) })
    ).rejects.toThrow(pushRefusal(named));
    expect(calls).toEqual([READ_STANDING, READ_CARRIED]);
  }
});

test("an implementer whose pushed @- its report does not name is refused naming the head to set", async () => {
  for (const named of [TIP, HEAD]) {
    const { jj, calls } = fakeJj();
    await expect(
      findHandoffReport({ ...IMPLEMENTING, env, jj, report: body(named) })
    ).rejects.toThrow(
      new Error(
        `your implement report names ${named} as its head, not the commit this workspace stands on, ${STANDING}, which legion/LEGION-208@origin carries: complete again with the report's \`head\` set to ${STANDING}`
      )
    );
    expect(calls).toEqual([READ_STANDING, READ_CARRIED]);
  }
});

const MERGED: NonNullable<StepCopy["pullRequest"]> = {
  repo: "acme/widgets",
  number: 1247,
  head: STANDING,
  state: "merged",
};

const taskStep = (pullRequest: StepCopy["pullRequest"]): StepCopy =>
  taskReportStepCopy(env, "implementing", undefined, pullRequest);

test("a task's deleted branch uses its own merged pull request, not the issue's or another task's", async () => {
  const workspace = "/state/workspaces/acme/widgets/legion-208";
  const pane = { LEGION_ISSUE: ISSUE, LEGION_WORKSPACE: workspace };
  const branch = `legion/${ISSUE}.b`;
  const remote = `remote_bookmarks(exact:${JSON.stringify(branch)}, exact:"origin")`;
  const claim = "legion-legion-legion-208-implementer-2";
  const record = {
    phase: "planning" as const,
    pullRequest: { ...MERGED, head: TIP },
    tasks: [
      {
        agent: "implementer",
        claim: "other",
        state: "running",
        phase: "implementing",
        branch: `legion/${ISSUE}`,
        pullRequest: { ...MERGED, head: HEAD },
      },
      { agent: "implementer-2", claim, state: "running", phase: "implementing", branch },
    ],
  };
  const legacy = stepCopy(pane, record, claim);
  expect(legacy).toEqual({ workspace: `${workspace}.b`, bookmark: branch, phase: "implementing" });
  for (const pullRequest of [MERGED, undefined]) {
    const step = taskReportStepCopy(pane, legacy.phase, legacy.bookmark, pullRequest);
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
    const report = findHandoffReport({
      phase: "planning",
      completionPhase: "implementing",
      role: "implementer",
      env: pane,
      step,
      report: PUSHED,
      jj,
    });
    if (pullRequest === undefined) {
      await expect(report).rejects.toThrow(
        `is not on ${branch}@origin: push it with \`jj -R '${workspace}.b' bookmark set ${branch}`
      );
      expect(calls).toHaveLength(2);
    } else {
      await expect(report).resolves.toEqual({ commit: STANDING, report: PUSHED });
      expect(calls).toHaveLength(3);
    }
  }
});

test.each([
  ["legion/LEGION-208.sdk", "/legion/workspaces/acme/widgets/legion-208.sdk"],
  ["legion/LEGION-208", "/vws/workspaces/acme/widgets/legion-208"],
] as const)("a virtual issue's handoff for %s reads %s", (branch, directory) => {
  const claim = "legion-legion-legion-208-implementer-2";
  const env = {
    LEGION_ISSUE: ISSUE,
    LEGION_WORKSPACE: "/vws/workspaces/acme/widgets/legion-208",
  };
  const step = stepCopy(
    env,
    {
      phase: "implementing",
      tasks: [{ agent: "implementer-2", claim, state: "running", phase: "implementing", branch }],
    },
    claim
  );
  expect(step.workspace).toBe(directory);
});

test("a task beyond its deleted branch's merged head records the assigned copy and newer head", async () => {
  const workspace = "/state/workspaces/acme/widgets/legion-208";
  const pane = { LEGION_ISSUE: ISSUE, LEGION_WORKSPACE: workspace };
  const branch = `legion/${ISSUE}.b`;
  const step = taskReportStepCopy(pane, "implementing", branch, { ...MERGED, head: TIP });
  const jj: JjRunner = async (args, cwd) => {
    expect(cwd).toBe(`${workspace}.b`);
    return args[2] === "@-" ? STANDING : "";
  };
  const error = await findHandoffReport({
    phase: "planning",
    completionPhase: "implementing",
    role: "implementer",
    env: pane,
    step,
    jj,
    report: PUSHED,
  }).then(
    () => undefined,
    (error: Error) => error
  );
  expect(error).toBeInstanceOf(Error);
  const message = error?.message ?? "";
  expect(message).toContain(`the pull request on ${branch} merged at ${TIP}`);
  expect(message).toContain(
    `Record checkout "${workspace}.b", branch ${branch}, and commit ${STANDING}`
  );
  expect(message).toContain("Ask the architect for the assignment that covers that work.");
  expect(message).not.toContain("new pull request");
  expect(message).not.toContain('"$LEGION_WORKSPACE"');
});

test("an implementer standing on the merged head of the branch GitHub deleted sends it as its report names it", async () => {
  const { jj, calls } = fakeJj(false, "");
  await expect(
    findHandoffReport({
      ...IMPLEMENTING,
      env,
      jj,
      report: PUSHED,
      step: taskStep(MERGED),
    })
  ).resolves.toEqual({ commit: STANDING, report: PUSHED });
  expect(calls).toEqual([READ_STANDING, READ_CARRIED, READ_BRANCH]);
});

test("an implementer standing on another commit than the merged head of its deleted branch is refused naming that head", async () => {
  for (const named of [STANDING, TIP]) {
    const { jj, calls } = fakeJj(false, "");
    await expect(
      findHandoffReport({
        ...IMPLEMENTING,
        env,
        jj,
        report: body(named),
        step: taskStep({ ...MERGED, head: TIP }),
      })
    ).rejects.toThrow(
      `Record checkout "${env.LEGION_WORKSPACE}", branch legion/LEGION-208, and commit ${STANDING}`
    );
    expect(calls).toEqual([READ_STANDING, READ_CARRIED, READ_BRANCH]);
  }
});

test("an implementer whose branch is not on origin and whose pull request has no merged head is refused naming the push", async () => {
  const cases: readonly StepCopy["pullRequest"][] = [
    undefined,
    { ...MERGED, state: "open" },
    { ...MERGED, state: "closed" },
    { repo: MERGED.repo, number: MERGED.number, state: "merged" },
    { ...MERGED, head: STANDING.toUpperCase() },
    { ...MERGED, head: "HEAD; true" },
  ];
  for (const pullRequest of cases) {
    const { jj, calls } = fakeJj(false, "");
    await expect(
      findHandoffReport({
        ...IMPLEMENTING,
        env,
        jj,
        report: PUSHED,
        step: taskStep(pullRequest),
      })
    ).rejects.toThrow(pushRefusal(STANDING));
    expect(calls).toEqual([READ_STANDING, READ_CARRIED]);
  }
});

test("an unpushed legacy implementer branch gets the push command with a Dispatch reader", async () => {
  const { jj, calls } = fakeJj(false, "");
  const lookups: [string, string][] = [];
  await expect(
    findHandoffReport({
      ...IMPLEMENTING,
      env,
      jj,
      report: PUSHED,
      mergedPullForBranch: async (branch, head) => {
        lookups.push([branch, head]);
        return undefined;
      },
    })
  ).rejects.toThrow(pushRefusal(STANDING));
  expect(calls).toEqual([READ_STANDING, READ_CARRIED, READ_BRANCH]);
  expect(lookups).toEqual([["legion/LEGION-208", STANDING]]);
});

test("a bound implementer defers only a missing origin bookmark to the daemon", async () => {
  const base = { ...IMPLEMENTING, env, deferMissingBookmark: true };
  const missingBranch = fakeJj(false, "");
  await expect(
    findHandoffReport({ ...base, jj: missingBranch.jj, report: PUSHED })
  ).resolves.toEqual({ commit: STANDING, report: PUSHED });
  expect(missingBranch.calls).toEqual([READ_STANDING, READ_CARRIED, READ_BRANCH]);
  await expect(
    findHandoffReport({ ...base, jj: missingBranch.jj, report: body(TIP) })
  ).rejects.toThrow(`not the commit this workspace stands on, ${STANDING}`);
  await expect(
    findHandoffReport({ ...base, jj: fakeJj(false, TIP).jj, report: PUSHED })
  ).rejects.toThrow(pushRefusal(STANDING));
});

test("an implementer at the merged head of its deleted branch whose report names another head is refused naming the head to set, with no push", async () => {
  const { jj, calls } = fakeJj(false, "");
  await expect(
    findHandoffReport({
      ...IMPLEMENTING,
      env,
      jj,
      report: body(TIP),
      step: taskStep(MERGED),
    })
  ).rejects.toThrow(
    new Error(
      `your implement report names ${TIP} as its head, not the merged head this workspace stands on, ${STANDING}, at which the pull request on legion/LEGION-208 merged, as this task's pull request names it: complete again with the report's \`head\` set to ${STANDING}`
    )
  );
  expect(calls).toEqual([READ_STANDING, READ_CARRIED, READ_BRANCH]);
});

test("an implementer at the merged head whose branch is still on origin without @- is refused naming the push", async () => {
  const { jj, calls } = fakeJj(false, TIP);
  await expect(
    findHandoffReport({
      ...IMPLEMENTING,
      env,
      jj,
      report: PUSHED,
      step: taskStep(MERGED),
    })
  ).rejects.toThrow(pushRefusal(STANDING));
  expect(calls).toEqual([READ_STANDING, READ_CARRIED, READ_BRANCH]);
});

test("the workspace and a well-formed issue key are required before jj is asked", async () => {
  const { jj, calls } = fakeJj();
  await expect(
    findHandoffReport({
      phase: "retro",
      completionPhase: "retro",
      role: "implementer",
      env: { ...env, LEGION_WORKSPACE: undefined },
      jj,
    })
  ).rejects.toThrow("LEGION_WORKSPACE is not set");
  await expect(
    findHandoffReport({
      ...IMPLEMENTING,
      env: { ...env, LEGION_ISSUE: "LEGION-208#x" },
      jj,
      report: PUSHED,
    })
  ).rejects.toThrow('LEGION_ISSUE "LEGION-208#x" is not a Dispatch issue key like LEGION-1');
  expect(calls).toEqual([]);
});

test("a failing jj surfaces its command and stderr", async () => {
  const jj: JjRunner = async (args) => {
    throw new Error(`jj ${args.join(" ")} failed: Error: There is no jj repo in "."`);
  };
  await expect(
    findHandoffReport({
      phase: "retro",
      completionPhase: "retro",
      role: "implementer",
      env,
      jj,
    })
  ).rejects.toThrow(
    'jj log -r @- --no-graph -T commit_id failed: Error: There is no jj repo in "."'
  );
});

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
  await expect(answer("")).resolves.toBe("");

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
const withoutJj = skipWithout("jj");

restoreEnvironment([...versionControlNames, "PATH"]);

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

const jjScratchRoot = memoryRoot();
const jjScratchDir = temporaryDirectories("legion-handoff-jj", { root: jjScratchRoot });

const jj = (cwd: string, env: Record<string, string>, ...args: string[]) =>
  run("jj", cwd, env, ...args);

const git = (cwd: string, env: Record<string, string>, ...args: string[]) =>
  run("git", cwd, env, ...args);

// If this test fails because it is brittle, delete it.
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
    const taskReport = body(taskHead);
    const pushed = await findPushedBranchHead({ env: pane, step });
    const [report] = await Promise.allSettled([
      findHandoffReport({
        phase: record.phase,
        completionPhase: record.completionPhase,
        role: "implementer",
        env: pane,
        step,
        report: taskReport,
      }),
    ]);
    expect({ pushed, report }).toEqual({
      pushed: taskHead,
      report: { status: "fulfilled", value: { commit: taskHead, report: taskReport } },
    });

    const legacy = stepCopy(
      pane,
      LegionIssueRecordResponse.omit({ tasks: true }).parse(record),
      "legion-legion-legion-208-implementer-2"
    );
    expect(legacy).toEqual({ workspace, bookmark: own, phase: "implementing" });
    const earlier = body(issueHead);
    await expect(
      findHandoffReport({
        phase: legacy.phase,
        completionPhase: record.completionPhase,
        role: "implementer",
        env: pane,
        step: legacy,
        report: earlier,
      })
    ).resolves.toEqual({ commit: issueHead, report: earlier });
    await expect(findPushedBranchHead({ env: pane, step: legacy })).resolves.toBe(issueHead);
  },
  60_000
);

// If this test fails because it is brittle, delete it.
test.skipIf(withoutJj)(
  "against a real jj workspace, the implementer's report refuses an @- the branch does not carry and a report naming another commit, and names @- once it is pushed and named",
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
    let head = change;
    const report = () =>
      findHandoffReport({
        ...IMPLEMENTING,
        env: paneEnv,
        jj: pathJj,
        report: body(head),
      });

    await expect(report()).rejects.toThrow(
      `the commit this workspace stands on, ${change}, is not on legion/${ISSUE}@origin`
    );
    await expect(findPushedBranchHead({ env: paneEnv })).resolves.toBe("");

    await jj(workspace, childEnv, "bookmark", "set", `legion/${ISSUE}`, "-r", "@-");
    await jj(workspace, childEnv, "git", "push", "--bookmark", `legion/${ISSUE}`);
    await expect(report()).resolves.toEqual({ commit: change, report: body(change) });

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

    head = "0123456789abcdef0123456789abcdef01234567";
    await expect(report()).rejects.toThrow(
      `your implement report names ${head} as its head, not the commit this workspace stands on, ${change}, which legion/${ISSUE}@origin carries`
    );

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
      `names ${change}, so when that is another commit, set its \`head\` to ${fix}`
    );
    await jj(workspace, childEnv, "bookmark", "set", `legion/${ISSUE}`, "-r", "@-");
    await jj(workspace, childEnv, "git", "push", "--bookmark", `legion/${ISSUE}`);
    await expect(report()).rejects.toThrow(
      `your implement report names ${change} as its head, not the commit this workspace stands on, ${fix}, which legion/${ISSUE}@origin carries`
    );
    head = fix;
    await expect(report()).resolves.toEqual({ commit: fix, report: body(fix) });

    await expect(
      findHandoffReport({
        phase: "retro",
        completionPhase: "retro",
        role: "implementer",
        env: paneEnv,
        jj: pathJj,
      })
    ).resolves.toEqual({ commit: fix });
  },
  60_000
);

// If this test fails because it is brittle, delete it.
test.skipIf(withoutJj)(
  "against a real jj workspace, a joiner whose working copy is the merge of its inputs reports that merge, and is told to push it, not its inputs",
  async () => {
    const root = jjScratchDir("join");
    const workspace = path.join(root, "workspace");
    const childEnv = await isolatedHome(root);
    const paneEnv = { ...versionControlIdentity, LEGION_WORKSPACE: workspace, LEGION_ISSUE: ISSUE };
    const bookmark = `legion/${ISSUE}`;
    await git(root, childEnv, "init", "--bare", "--quiet", path.join(root, "origin.git"));
    await jj(root, childEnv, "git", "init", workspace);
    await jj(workspace, childEnv, "git", "remote", "add", "origin", path.join(root, "origin.git"));
    const commit = (revision: string) =>
      jj(workspace, childEnv, "log", "-r", revision, "--no-graph", "-T", "commit_id");
    async function input(name: string, parent: string) {
      await jj(workspace, childEnv, "new", parent);
      await writeFile(path.join(workspace, `${name}.txt`), `${name}\n`);
      await jj(workspace, childEnv, "describe", "-m", `implement: ${name}`);
      return commit("@");
    }
    await writeFile(path.join(workspace, "README.md"), "base\n");
    await jj(workspace, childEnv, "describe", "-m", "the base");
    const base = await commit("@");
    const left = await input("left", base);
    const right = await input("right", base);
    await jj(workspace, childEnv, "new", left, right, "-m", "join: left and right");
    const merge = await commit("@");
    expect(new Set([base, left, right, merge]).size).toBe(4);
    const report = () =>
      findHandoffReport({ ...IMPLEMENTING, env: paneEnv, jj: pathJj, report: body(merge) });

    await expect(report()).rejects.toThrow(
      `the commit this workspace stands on, ${merge}, is not on ${bookmark}@origin: push it with \`jj bookmark set ${bookmark} -r @ && jj git push --bookmark ${bookmark}\``
    );
    await jj(workspace, childEnv, "bookmark", "set", bookmark, "-r", "@");
    await jj(workspace, childEnv, "git", "push", "--bookmark", bookmark);
    expect(await commit("@")).toBe(merge);
    await expect(report()).resolves.toEqual({ commit: merge, report: body(merge) });
    await expect(
      findHandoffReport({
        phase: "retro",
        completionPhase: "retro",
        role: "implementer",
        env: paneEnv,
        jj: pathJj,
      })
    ).resolves.toEqual({ commit: merge });

    await jj(workspace, childEnv, "new");
    await expect(report()).resolves.toEqual({ commit: merge, report: body(merge) });
  },
  60_000
);

// If this test fails because it is brittle, delete it.
test.skipIf(withoutJj)(
  "against a real jj workspace that is a git worktree, the implementer's report answers a commit made with git commit and pushed with git push",
  async () => {
    const root = jjScratchDir("worktree");
    const origin = path.join(root, "origin.git");
    const seed = path.join(root, "seed");
    const clone = path.join(root, "clone");
    const workspace = path.join(root, "workspace");
    const childEnv = await isolatedHome(root);
    const gitEnv = {
      ...childEnv,
      GIT_AUTHOR_NAME: versionControlIdentity.JJ_USER,
      GIT_AUTHOR_EMAIL: versionControlIdentity.JJ_EMAIL,
      GIT_COMMITTER_NAME: versionControlIdentity.JJ_USER,
      GIT_COMMITTER_EMAIL: versionControlIdentity.JJ_EMAIL,
    };
    const paneEnv = { ...versionControlIdentity, LEGION_WORKSPACE: workspace, LEGION_ISSUE: ISSUE };

    await git(root, gitEnv, "init", "--bare", "--quiet", "--initial-branch=main", origin);
    await git(root, gitEnv, "init", "--quiet", "--initial-branch=main", seed);
    await writeFile(path.join(seed, "README.md"), "seed\n");
    await git(seed, gitEnv, "add", "README.md");
    await git(seed, gitEnv, "commit", "--quiet", "-m", "the base");
    await git(seed, gitEnv, "push", "--quiet", origin, "main");
    await git(root, gitEnv, "clone", "--quiet", origin, clone);
    await jj(root, childEnv, "git", "init", "--colocate", clone);
    await jj(root, childEnv, "workspace", "add", workspace, "-R", clone);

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

    expect(await standing()).toBe(before);

    await expect(
      findHandoffReport({
        ...IMPLEMENTING,
        env: paneEnv,
        jj: pathJj,
        report: body(commit),
      })
    ).resolves.toEqual({ commit, report: body(commit) });
  },
  60_000
);

// If this test fails because it is brittle, delete it.
test.skipIf(withoutJj)(
  "against a real jj workspace whose branch was deleted at origin, the implementer's report names the merged head it stands on, refuses the push without a merge, and names the merged head from a later commit",
  async () => {
    const root = jjScratchDir("merged");
    const origin = path.join(root, "origin.git");
    const workspace = path.join(root, "workspace");
    const childEnv = await isolatedHome(root);
    const paneEnv = { ...versionControlIdentity, LEGION_WORKSPACE: workspace, LEGION_ISSUE: ISSUE };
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

    await git(root, childEnv, "--git-dir", origin, "update-ref", "refs/pull/1/head", change);
    await git(root, childEnv, "--git-dir", origin, "branch", "--quiet", "-D", `legion/${ISSUE}`);
    await jj(workspace, childEnv, "git", "fetch");
    expect(
      await jj(workspace, childEnv, "log", "-r", REMOTE, "--no-graph", "-T", "commit_id")
    ).toBe("");
    const tag = `refs/tags/legion-merged/${ISSUE}`;
    await git(root, childEnv, "-C", workspace, "fetch", "--quiet", "origin", `main:${tag}`);
    await expect(
      git(root, childEnv, "-C", workspace, "fetch", "origin", `${change}:${tag}`)
    ).rejects.toThrow("would clobber existing tag");
    await git(root, childEnv, "-C", workspace, "fetch", "--quiet", "origin", `+${change}:${tag}`);
    expect(await git(root, childEnv, "-C", workspace, "rev-parse", tag)).toBe(change);
    await jj(workspace, childEnv, "new", change);
    expect(await standing()).toBe(change);

    let head = change;
    const merged = { state: "merged", head: change } as const;
    const report = (pullRequest: StepCopy["pullRequest"]) =>
      findHandoffReport({
        ...IMPLEMENTING,
        env: paneEnv,
        jj: pathJj,
        report: body(head),
        step: taskReportStepCopy(paneEnv, "implementing", undefined, pullRequest),
      });
    await expect(report(merged)).resolves.toEqual({ commit: change, report: body(change) });
    await expect(report(undefined)).rejects.toThrow(
      `the commit this workspace stands on, ${change}, is not on legion/${ISSUE}@origin: push it`
    );

    await writeFile(path.join(workspace, "main.py"), 'print("bye")\n');
    await jj(workspace, childEnv, "describe", "-m", "implement: beyond the merge");
    await jj(workspace, childEnv, "new");
    const later = await standing();
    head = later;
    await expect(report(merged)).rejects.toThrow(
      `Record checkout "${workspace}", branch legion/${ISSUE}, and commit ${later}`
    );
  },
  60_000
);

// If this test fails because it is brittle, delete it.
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
    await expect(failure).rejects.toThrow(
      /Could not acquire lock for index file|The lockfile at "[^"]+\/\.git\/index\.lock" might need manual deletion/
    );
    await expect(failure).rejects.toThrow(
      new RegExp(
        `git lock ${lock.replaceAll(/[.*+?^${}()|[\]\\]/g, "\\$&")} was last written 31m\\d+s ago and blocks this command\\. The launcher of the issue's pod removes a git lock .* Under the tmux runtime nothing removes it: .* Run the command again in about 16 minutes\\. If the lock is still there after that time, tell the issue's architect\\.`
      )
    );
    expect((await lstat(lock)).isFile()).toBe(true);
  },
  60_000
);
