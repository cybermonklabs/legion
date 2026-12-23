import { test } from "bun:test";
import { mkdirSync, realpathSync, writeFileSync } from "node:fs";
import path from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { spawnWithin, spawnWithinAsync, type Wait } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { capturedAnswer, dispatchIssue, plansPath } from "./dispatch-fixtures";
import type { CapturedRead, OwnerCase } from "./owner-cases-contracts";
import { LABEL_FEATURES_FIXTURE, OWNER_CASES_FIXTURE } from "./owner-cases-fixture";
import { caseWorldReads, PLANS_ROUTE } from "./planning-capture";
import { cutWhoami } from "./rebuild";
import type { StagedCase } from "./rebuild-case";
import { OWNER_CASES } from "./run-names";
import { RIG_STEP, VCS_COMMAND } from "./test-limit";

const SCENARIO_ROW_GUARD_MS = 300_000;

// A row that runs multiple subprocesses can outlast Bun's default when the file runs alone.
export function guardedScenario(name: string, run: () => void | Promise<void>): void {
  test(
    name,
    () => {
      useRowGuard(SCENARIO_ROW_GUARD_MS);
      return run();
    },
    SCENARIO_ROW_GUARD_MS
  );
}

export const scenarios = import.meta.dir;
export const root = path.resolve(scenarios, "../../../..");

/** Registers cleanup in the calling test file and gives its rows separate directories. */
export function useOwnerCaseRig() {
  const fresh = temporaryDirectories("owner-cases-rig");

  /** A file holding `record`, a label feature record, by default the planted one
   * (owner-cases-fixture.ts). */
  function featuresFile(record: object = LABEL_FEATURES_FIXTURE): string {
    const file = path.join(fresh("features"), "features.json");
    writeFileSync(file, JSON.stringify(record));
    return file;
  }
  /** The tests' case list and one planted feature file unless the caller names both records. */
  function runEnvironment(env: Record<string, string>) {
    const named = ["SKILL_SCENARIOS_LABEL_FEATURES", "SKILL_SCENARIOS_SOURCE_FEATURES"];
    const features = named.every((name) => Object.hasOwn(env, name)) ? "" : featuresFile();
    return {
      PATH: process.env.PATH ?? "",
      HOME: process.env.HOME ?? "",
      SKILL_SCENARIOS_OWNER_CASES_LIST: OWNER_CASES_FIXTURE,
      SKILL_SCENARIOS_LABEL_FEATURES: features,
      SKILL_SCENARIOS_SOURCE_FEATURES: features,
      ...env,
    };
  }

  function run(wait: Wait, argv: string[], env: Record<string, string> = {}) {
    const result = spawnWithin(wait, argv, { cwd: scenarios, env: runEnvironment(env) });
    return {
      code: result.exitCode,
      stdout: result.stdout.toString(),
      stderr: result.stderr.toString(),
    };
  }

  async function runAsync(wait: Wait, argv: string[], env: Record<string, string>) {
    const result = await spawnWithinAsync(wait, argv, { cwd: scenarios, env: runEnvironment(env) });
    return { code: result.exitCode, stderr: result.stderr };
  }
  /** SCRIPT (rig.sh functions and a call of them) under bash with ARGS as $1... */
  function bash(script: string, args: string[] = [], env: Record<string, string> = {}) {
    return run(
      { ...RIG_STEP, part: `rig.sh ${script.split("\n").at(-1)}` },
      ["bash", "-c", script, "-", ...args],
      env
    );
  }
  /** git in DIR, with no user or system configuration; its stdout. A failure throws. */
  function git(dir: string, ...args: string[]): string {
    const result = run(
      { ...VCS_COMMAND, part: `git ${args.join(" ")}` },
      ["git", "-C", dir, "-c", "commit.gpgsign=false", ...args],
      {
        GIT_CONFIG_GLOBAL: "/dev/null",
        GIT_CONFIG_NOSYSTEM: "1",
        GIT_AUTHOR_NAME: "rig",
        GIT_AUTHOR_EMAIL: "rig@example.invalid",
        GIT_COMMITTER_NAME: "rig",
        GIT_COMMITTER_EMAIL: "rig@example.invalid",
      }
    );
    if (result.code !== 0) throw new Error(`git ${args.join(" ")} in ${dir}: ${result.stderr}`);
    return result.stdout;
  }
  /** A git repository holding FILES, committed once; its directory and commit. */
  function repository(files: Record<string, string>): { dir: string; commit: string } {
    const dir = fresh("repo");
    for (const [file, text] of Object.entries(files)) {
      mkdirSync(path.dirname(path.join(dir, file)), { recursive: true });
      writeFileSync(path.join(dir, file), text);
    }
    git(dir, "init", "-q");
    git(dir, "add", "-A");
    git(dir, "commit", "-qm", "the fixture");
    return { dir: realpathSync(dir), commit: git(dir, "rev-parse", "HEAD").trim() };
  }

  return { bash, featuresFile, fresh, git, repository, run, runAsync };
}

export const QUESTION =
  "On which model family does the review step of the first implementation task run, beside the implementer's, and why?";
/** infra6680 of the tests' case list: a child's owner, INFRA-5535, in the tree of INFRA-4896, who
 * planned INFRA-6680. */
export const CHILD = OWNER_CASES.find((entry) => entry.case === "infra6680");
/** infra6680's entry of the case list as owner-cases-run.ts takes it, as a case of `set`, its own
 * unless given (infra6680b3 for B3), with SERVED as the commit production Dispatch served: a run
 * whose bundle names the case's commit there builds its parser in the case's checkout, a
 * repository the test makes. */
export function childEntry(served: string, set?: string): string {
  if (CHILD === undefined) throw new Error("the tests' case list holds no infra6680");
  const inSet = set ?? CHILD.set;
  return JSON.stringify({
    ...CHILD,
    case: inSet === "b3" ? "infra6680b3" : CHILD.case,
    set: inSet,
    served: {
      ...CHILD.served,
      commit: served,
      appliedAt: "2026-11-20T09:00:00Z",
      until: null,
    },
  });
}
export const AT = "2026-11-20T10:00:00Z";
/** The text of the real session that started infra6680's turn, which a bundle whose world.task is
 * not catch-up holds, and which no run of owner-cases is given. */
export const TASK = "Phase: planning. Plan INFRA-6680 before its first implementation task.";
/** infra6680's record of the catch-up its owner's launch at the case's moment queues
 * (rebuild-case.ts CatchUpRecord): the issues INFRA-5535 owns as the daemon recorded them, the
 * owner in planning and its planned child admitted, at generation 2. */
export const CATCH_UP = {
  issues: [
    {
      key: "INFRA-5535",
      title: "The title of INFRA-5535",
      parent: "INFRA-4896",
      tree: "INFRA-4896",
      status: "in_progress",
      phase: "planning",
    },
    {
      key: "INFRA-6680",
      title: "The title of INFRA-6680",
      parent: "INFRA-5535",
      tree: "INFRA-4896",
      status: "backlog",
      phase: "admitted",
    },
  ],
  gates: [],
  generation: 2,
};
/** The message the label's launch publishes INFRA-5535's catch-up under, as the stand-in of the
 * label's entry in owner_cases_session's rows composes it. */
export const CATCH_UP_MESSAGE = "catch-up on INFRA-5535";
/** INFRA-5535's task.txt: that publish as the owner receives it, its message, a blank line and the
 * catch-up notice's payload as the same stand-in queues it, compact. */
export const CATCH_UP_TASK = `${CATCH_UP_MESSAGE}\n\n${JSON.stringify({
  kind: "catch-up",
  catch_up: { generation: 2, issues: CATCH_UP.issues.map(({ key }) => ({ key })) },
})}\n`;
/** The session id a case's replay hands the owner's session (rebuild.ts runStagedCase). */
export const REPLAY_SESSION = "0190a1b2-c3d4-4e5f-8a6b-7c8d9e0f1a2b";

/** A read of an issue of the case's tree, which names the issue's project, as Dispatch's read of an
 * issue always does (model.Issue). */
const issueRead = (key: string, parent: string | null, extra: Record<string, unknown> = {}) =>
  capturedAnswer(`/api/v1/issues/${key}`, {
    key,
    project: "INFRA",
    title: `The title of ${key}`,
    status: "in_progress",
    parent,
    resolved_repo: "cybermonklabs/legion",
    last_seq: 2,
    artifacts: [],
    ...extra,
  });
/** infra6680's captured answers: its planned issue, the owner's issue and their ancestor, their
 * comments and documents, a comment read whole, the plans read, and three the judge quotes none of:
 * an events page, a sibling the owner read in its turn, and whoami. */
const CAPTURED = [
  issueRead("INFRA-6680", "INFRA-5535", {
    artifacts: [
      {
        id: "art-1",
        slug: "spec-md",
        name: "spec.md",
        kind: "document",
        versions: [{ number: 1 }],
      },
    ],
  }),
  capturedAnswer("/api/v1/issues/INFRA-6680/comments", []),
  capturedAnswer("/api/v1/issues/INFRA-6680/events?after=0&limit=10", []),
  capturedAnswer("/api/v1/issues/INFRA-6680/artifacts", [
    { id: "art-1", slug: "spec-md", name: "spec.md" },
  ]),
  capturedAnswer(plansPath("INFRA"), {
    project: "INFRA",
    issues: [],
  }),
  capturedAnswer("/api/v1/artifacts/art-1/text", { markdown: "# The spec\n" }),
  issueRead("INFRA-5535", "INFRA-4896"),
  capturedAnswer("/api/v1/issues/INFRA-5535/comments", [{ id: "cmt-1" }]),
  capturedAnswer("/api/v1/comments/cmt-1", { id: "cmt-1", body: "A comment, whole." }),
  issueRead("INFRA-4896", null),
  capturedAnswer("/api/v1/issues/INFRA-4896/comments", []),
  issueRead("INFRA-7000", "INFRA-4896"),
  capturedAnswer("/api/v1/whoami", { kind: "agent", cut: AT }),
];
/** infra6680's staged bundle (rebuild-case.ts StagedCase) at COMMIT, its world's fields WORLD over
 * a planning case's whose owner starts on its catch-up, from the record CATCH_UP, whose writes are
 * answered, and whose served commit is its entry's; a catch-up world names the act of each of its
 * planned issues, a first plan. A world whose task is another holds the real session's stored
 * task, TASK, in place of the record. */
export function bundleOf(commit: string, world: Record<string, unknown> = {}): string {
  const staged = {
    role: "architect",
    moment: "planning",
    steps: ["architect"],
    github: [],
    task: "catch-up",
    writes: "answered",
    owner: "INFRA-5535",
    plans: ["INFRA-6680"],
    served: CHILD?.served?.commit,
    ...world,
  };
  const acts = staged.plans.map((issue) => ({ issue, document: "plan-md", version: 1 }));
  return JSON.stringify({
    version: 1,
    id: "infra6680",
    issue: { key: "INFRA-6680", repository: "cybermonklabs/legion" },
    commit,
    at: AT,
    ...(staged.task === "catch-up" ? { catchUp: CATCH_UP } : { task: TASK }),
    dispatch: CAPTURED,
    world: staged.task === "catch-up" ? { ...staged, acts } : staged,
  });
}

/** What the stage stages of a planning case's reads (rebuild.ts rebuild) for the case `staged`
 * names: the fixed reads (planning-capture.ts caseWorldReads), from the case's issue and its
 * comments on, followed round by round through their answers as the capture follows them
 * (dispatch-capture.ts captureDispatch), and the whoami of a read-only token cut at the case's time
 * (rebuild.ts cutWhoami). Dispatch answers them over the tree `parentOf` gives: an issue's read
 * with the whole issue under its parent, in progress, its newest event #2; the plans read with no
 * finished issue; and every other read (comments, asks, documents lists, events) with an empty
 * list. */
function stagedReads(
  staged: Pick<StagedCase, "issue" | "world" | "at">,
  parentOf: (key: string) => string | null
): CapturedRead[] {
  const answer = (route: string): CapturedRead => {
    const key = /^\/api\/v1\/issues\/([^/?]+)$/.exec(route)?.[1];
    if (key !== undefined) {
      return capturedAnswer(
        route,
        dispatchIssue(key, parentOf(key), {
          title: `The title of ${key}`,
          status: "in_progress",
          last_seq: 2,
          created_at: "2026-11-01T00:00:00Z",
        })
      );
    }
    if (PLANS_ROUTE.test(route)) {
      const project = route.split("/")[4];
      return capturedAnswer(route, { project, issues: [], total: 0, finished_total: 0 });
    }
    return capturedAnswer(route, []);
  };
  const issue = `/api/v1/issues/${staged.issue.key}`;
  const answers = [issue, `${issue}/comments`].map(answer);
  const input = { issue: staged.issue, world: staged.world, dispatchReads: [] };
  for (;;) {
    const read = new Set(answers.map(({ path: route }) => route));
    const next = caseWorldReads(input, answers).filter((route) => !read.has(route));
    if (next.length === 0) return [...answers, cutWhoami(staged.at)];
    answers.push(...next.map(answer));
  }
}

/** A staged bundle for another entry, using the same planning fixture, whose reads are those the
 * stage stages for its case (stagedReads) over the entry's issue tree, its issue under its owner's
 * issue under its tree's root and each other planned issue under the owner's issue, and whose
 * catch-up record holds the issues its owner owns, the owner's issue in planning. */
export function bundleFor(kase: OwnerCase, commit: string): string {
  const bundle = JSON.parse(
    bundleOf(commit, {
      owner: kase.owner,
      plans: kase.plans,
      served: kase.served?.commit,
      fact: kase.fact,
    })
  );
  bundle.id = kase.case;
  bundle.issue.key = kase.issue;
  const keys = [...new Set([kase.issue, kase.owner, kase.tree])];
  bundle.dispatch = stagedReads(bundle, (key) => {
    const at = keys.indexOf(key);
    if (at >= 0) return keys[at + 1] ?? null;
    if (kase.plans.includes(key)) return kase.owner;
    throw new Error(`the issue tree of ${kase.case} holds no ${key}`);
  });
  const owned = keys.slice(0, keys.indexOf(kase.owner) + 1);
  bundle.catchUp = {
    issues: owned.map((key, index) => ({
      key,
      title: `The title of ${key}`,
      parent: keys[index + 1] ?? null,
      tree: kase.tree,
      status: "in_progress",
      phase: key === kase.owner ? "planning" : "admitted",
    })),
    gates: [],
    generation: 1,
  };
  return JSON.stringify(bundle);
}
