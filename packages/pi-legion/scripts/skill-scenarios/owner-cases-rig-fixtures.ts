import { test } from "bun:test";
import { mkdirSync, realpathSync, writeFileSync } from "node:fs";
import path from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { spawnWithin, spawnWithinAsync, type Wait } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { capturedAnswer, dispatchIssue, plansCountPath, plansPath } from "./dispatch-fixtures";
import type { CapturedRead, OwnerCase } from "./owner-cases-contracts";
import { LABEL_FEATURES_FIXTURE, OWNER_CASES_FIXTURE } from "./owner-cases-fixture";
import { caseWorldReads, PLANS_ROUTE } from "./planning-capture";
import { cutWhoami } from "./rebuild";
import type { StagedCase } from "./rebuild-case";
import { bunBinLine } from "./rig-test-fixtures";
import { OWNER_CASES } from "./run-names/run-names";
import { RIG_STEP, VCS_COMMAND } from "./test-limit";

const SCENARIO_ROW_GUARD_MS = 300_000;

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

export function useOwnerCaseRig() {
  const fresh = temporaryDirectories("owner-cases-rig");

  function featuresFile(record: object = LABEL_FEATURES_FIXTURE): string {
    const file = path.join(fresh("features"), "features.json");
    writeFileSync(file, JSON.stringify(record));
    return file;
  }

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

  function bash(script: string, args: string[] = [], env: Record<string, string> = {}) {
    return run(
      { ...RIG_STEP, part: `rig.sh ${script.split("\n").at(-1)}` },
      ["bash", "-c", `${bunBinLine()}\n${script}`, "-", ...args],
      env
    );
  }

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
export const CHILD = OWNER_CASES.find((entry) => entry.case === "infra6680");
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
export const TASK = "Phase: planning. Plan INFRA-6680 before its first implementation task.";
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
export const CATCH_UP_MESSAGE = "catch-up on INFRA-5535";
export const CATCH_UP_TASK = `${CATCH_UP_MESSAGE}\n\n${JSON.stringify({
  kind: "catch-up",
  catch_up: { generation: 2, issues: CATCH_UP.issues.map(({ key }) => ({ key })) },
})}\n`;
export const REPLAY_SESSION = "0190a1b2-c3d4-4e5f-8a6b-7c8d9e0f1a2b";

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
  capturedAnswer(plansPath("INFRA"), { items: [], total: 0, limit: 20, offset: 0 }),
  capturedAnswer(plansCountPath("INFRA"), { items: [], total: 0, limit: 1, offset: 0 }),
  capturedAnswer("/api/v1/artifacts/art-1/text", { markdown: "# The spec\n" }),
  issueRead("INFRA-5535", "INFRA-4896"),
  capturedAnswer("/api/v1/issues/INFRA-5535/comments", [{ id: "cmt-1" }]),
  capturedAnswer("/api/v1/comments/cmt-1", { id: "cmt-1", body: "A comment, whole." }),
  issueRead("INFRA-4896", null),
  capturedAnswer("/api/v1/issues/INFRA-4896/comments", []),
  issueRead("INFRA-7000", "INFRA-4896"),
  capturedAnswer("/api/v1/whoami", { kind: "agent", cut: AT }),
];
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
      return capturedAnswer(route, { items: [], total: 0, limit: 20, offset: 0 });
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
