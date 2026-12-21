// The rig's owner-cases scenario (rig.sh's header, "An owner-cases run"): the label trees its arms
// run on, a run's refusals, the owner's session in the case's replay, what the launcher writes once
// the session ends, the Job's case selection, the 429s a cell line counts, and a whole run as
// score.ts scores it. Each row runs rig.sh's own functions, owner-cases-run.ts, score.ts, the
// dispatch CLI or scored-job.sh as real processes, with stand-ins for the label's composer and the
// RPC session alone, or, in the whole run, a script in place of the owner's session.
import { describe, expect, test } from "bun:test";
import {
  cpSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { LegionPlanRegisterRequest } from "@legion/contracts/legion-api";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { spawnWithin, spawnWithinAsync, type Wait } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { BLOCK_SCHEMA_FILE, blockSchemaRead } from "./block-schema";
import { PROJECT, post, REPO, refused, register, withStandin } from "./daemon-standin-harness";
import type { LaunchRole } from "./deployment-roles";
import { environmentOf } from "./dispatch-blocks-environment";
import {
  capturedAnswer,
  dispatchIssue,
  parserProgramFor,
  plansPath,
  repositoryParser,
} from "./dispatch-fixtures";
import { dispatchReplayStandIn } from "./dispatch-replay";
import { checkLabelPlan } from "./label-features";
import {
  type CapturedRead,
  type OwnerCase,
  OwnerCasesRun,
  StandInFault,
  SUB_OWNER_START,
} from "./owner-cases-contracts";
import {
  LABEL_FEATURES_FIXTURE,
  LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE,
  OWNER_CASES_B3_FIXTURE,
  OWNER_CASES_FIXTURE,
  ROLES_FEATURES_FIXTURE,
  RUN_FEATURES_FIXTURE,
  SPLIT_FEATURES_FIXTURE,
  SUB_OWNERS_FEATURES_FIXTURE,
} from "./owner-cases-fixture";
import { takePlans } from "./owner-cases-run";
import { caseWorldReads, PLANS_ROUTE } from "./planning-capture";
import { cutWhoami } from "./rebuild";
import { StagedCase } from "./rebuild-case";
import { OWNER_CASES } from "./run-names";
import { clauseOf, planOf, sha256 } from "./scored-run-fixtures";
import {
  OwnerCasesLaunchRequest,
  ReplayRunRow,
  RunRow,
  WorldRequest,
} from "./scored-runs-contracts";
import { RIG_STEP, rowWithLimit, SCRIPT_RUN, VCS_COMMAND } from "./test-limit";

const SCENARIO_ROW_GUARD_MS = 300_000;

// A row that runs multiple subprocesses can outlast Bun's default when the file runs alone.
function guardedScenario(name: string, run: () => void | Promise<void>): void {
  test(
    name,
    () => {
      useRowGuard(SCENARIO_ROW_GUARD_MS);
      return run();
    },
    SCENARIO_ROW_GUARD_MS
  );
}

// Parser builds and waits for their lock happen at module load, outside any row's guard.
const parser = repositoryParser();
const scenarios = import.meta.dir;
const root = path.resolve(scenarios, "../../../..");
/** rig.sh's and owner-cases.sh's functions, which rig.sh sources. */
const fn = scriptFunctions(path.join(scenarios, "rig.sh"), path.join(scenarios, "owner-cases.sh"));
/** The definitions of NAMES, one after another. */
const defs = (...names: string[]) => names.map(fn).join("\n");
const fresh = temporaryDirectories("owner-cases-rig");

/** A file holding `record`, a label feature record, by default the planted one
 * (owner-cases-fixture.ts). */
function featuresFile(record: object = LABEL_FEATURES_FIXTURE): string {
  const file = path.join(fresh("features"), "features.json");
  writeFileSync(file, JSON.stringify(record));
  return file;
}
/** Runs ARGV within WAIT's bound, with the caller's PATH and HOME, the tests' case list, one
 * planted feature file as both the label's and the source head's record, and ENV over them. ENV
 * that names both records, even as empty values, makes no file. */
function run(wait: Wait, argv: string[], env: Record<string, string> = {}, cwd = scenarios) {
  const named = ["SKILL_SCENARIOS_LABEL_FEATURES", "SKILL_SCENARIOS_SOURCE_FEATURES"];
  const features = named.every((name) => Object.hasOwn(env, name)) ? "" : featuresFile();
  const result = spawnWithin(wait, argv, {
    env: {
      PATH: process.env.PATH ?? "",
      HOME: process.env.HOME ?? "",
      SKILL_SCENARIOS_OWNER_CASES_LIST: OWNER_CASES_FIXTURE,
      SKILL_SCENARIOS_LABEL_FEATURES: features,
      SKILL_SCENARIOS_SOURCE_FEATURES: features,
      ...env,
    },
    cwd,
  });
  return {
    code: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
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
/** The lines of a pane file, its later line of a name taking the place of an earlier one, as the
 * launch file exports them. */
function pane(file: string): Partial<Record<string, string>> {
  const vars: Partial<Record<string, string>> = {};
  for (const line of readFileSync(file, "utf8").split("\n")) {
    const at = line.indexOf("=");
    if (at > 0) vars[line.slice(0, at)] = line.slice(at + 1);
  }
  return vars;
}

const QUESTION =
  "On which model family does the review step of the first implementation task run, beside the implementer's, and why?";
/** infra6680 of the tests' case list: a child's owner, INFRA-5535, in the tree of INFRA-4896, who
 * planned INFRA-6680. */
const CHILD = OWNER_CASES.find((entry) => entry.case === "infra6680");
/** infra6680's entry of the case list as owner-cases-run.ts takes it, as a case of `set`, its own
 * unless given (infra6680b3 for B3), with SERVED as the commit production Dispatch served: a run
 * whose bundle names the case's commit there builds its parser in the case's checkout, a
 * repository the test makes. */
function childEntry(served: string, set?: string): string {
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
const AT = "2026-11-20T10:00:00Z";
/** The text of the real session that started infra6680's turn, which a bundle whose world.task is
 * not catch-up holds, and which no run of owner-cases is given. */
const TASK = "Phase: planning. Plan INFRA-6680 before its first implementation task.";
/** infra6680's record of the catch-up its owner's launch at the case's moment queues
 * (rebuild-case.ts CatchUpRecord): the issues INFRA-5535 owns as the daemon recorded them, the
 * owner in planning and its planned child admitted, at generation 2. */
const CATCH_UP = {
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
const CATCH_UP_MESSAGE = "catch-up on INFRA-5535";
/** INFRA-5535's task.txt: that publish as the owner receives it, its message, a blank line and the
 * catch-up notice's payload as the same stand-in queues it, compact. */
const CATCH_UP_TASK = `${CATCH_UP_MESSAGE}\n\n${JSON.stringify({
  kind: "catch-up",
  catch_up: { generation: 2, issues: CATCH_UP.issues.map(({ key }) => ({ key })) },
})}\n`;
/** The session id a case's replay hands the owner's session (rebuild.ts runStagedCase). */
const REPLAY_SESSION = "0190a1b2-c3d4-4e5f-8a6b-7c8d9e0f1a2b";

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
/** What captured-reads.json holds of CAPTURED, in its order. */
const QUOTED = [0, 1, 3, 4, 5, 6, 7, 8, 9, 10].map((index) => CAPTURED[index]);

/** infra6680's staged bundle (rebuild-case.ts StagedCase) at COMMIT, its world's fields WORLD over
 * a planning case's whose owner starts on its catch-up, from the record CATCH_UP, whose writes are
 * answered, and whose served commit is its entry's; a catch-up world names the act of each of its
 * planned issues, a first plan. A world whose task is another holds the real session's stored
 * task, TASK, in place of the record. */
function bundleOf(commit: string, world: Record<string, unknown> = {}): string {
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
function bundleFor(kase: OwnerCase, commit: string, fact: string | undefined): string {
  const bundle = JSON.parse(
    bundleOf(commit, {
      owner: kase.owner,
      plans: kase.plans,
      served: kase.served?.commit,
      fact,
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

describe("label-tree", () => {
  /** `rig.sh label-tree NAME COMMIT MANIFEST [FILES]` of the repository ROOT, with the rig's own
   * files directory RIG_FILES, under the work directory WORK. */
  const labelTree = (repo: string, rigFiles: string, work: string, args: string[]) =>
    bash(
      `${defs("fail", "label_dir", "cmd_label_tree", "label_tree_apply", "label_tree_text")}\nroot=$1 here=$2 rig_files=$3 work=$4 maps=$4/maps\nshift 4\ncmd_label_tree "$@"`,
      [repo, scenarios, rigFiles, work, ...args]
    );

  // Catches: an arm's manifest whose drop texts are read from the rig's own directory, where the
  // label checkout's texts are not, and a head label that needs a manifest of its own.
  test("label-tree takes its manifest's files from the directory it is given, and `-` makes the commit's tree as it is", () => {
    const repo = repository({ "b.md": "keep\ndrop me\nkeep too\n", "a.txt": "a\n" });
    // The label checkout's skill-scenarios directory: the manifest and the text it drops.
    const files = fresh("label-files");
    mkdirSync(path.join(files, "controls/drops"), { recursive: true });
    writeFileSync(path.join(files, "controls/drops/drop.txt"), "drop me\n");
    const manifest = path.join(files, "controls/owner-cases-E.txt");
    writeFileSync(manifest, "drop b.md controls/drops/drop.txt\n");
    const rigFiles = fresh("rig-files");

    const work = fresh("work");
    const made = labelTree(repo.dir, rigFiles, work, ["ctl-e", repo.commit, manifest, files]);
    expect({ code: made.code, stderr: made.stderr }).toEqual({ code: 0, stderr: "" });
    const record = [
      `commit ${repo.commit}`,
      `manifest ${sha256(manifest)}`,
      `manifest-file controls/drops/drop.txt ${sha256(path.join(files, "controls/drops/drop.txt"))}`,
      "",
    ].join("\n");
    expect(made.stdout).toBe(record);
    expect(readFileSync(path.join(work, "label-trees/ctl-e/tree/b.md"), "utf8")).toBe(
      "keep\nkeep too\n"
    );

    // The control: the same manifest with its files named from the rig's own directory.
    const rigOnly = labelTree(repo.dir, rigFiles, fresh("work"), ["ctl-e", repo.commit, manifest]);
    expect(rigOnly.code).toBe(1);
    expect(rigOnly.stderr).toContain("does not apply");

    const headWork = fresh("work");
    const head = labelTree(repo.dir, rigFiles, headWork, ["head", repo.commit, "-"]);
    expect({ code: head.code, stderr: head.stderr, stdout: head.stdout }).toEqual({
      code: 0,
      stderr: "",
      stdout: `commit ${repo.commit}\nmanifest none\n`,
    });
    const dir = path.join(headWork, "label-trees/head");
    expect(readFileSync(path.join(dir, "tree/b.md"), "utf8")).toBe("keep\ndrop me\nkeep too\n");
    expect(readFileSync(path.join(dir, "diff.numstat"), "utf8")).toBe("");
    expect(existsSync(path.join(dir, "manifest"))).toBe(false);
  });
});

/** A planted rig.sh, in a directory of its own, whose label-tree is rig.sh's own cmd_label_tree on
 * REPO (a test's repository is not the rig's), followed by the shell lines AFTER; its path. */
function labelTreeRig(repo: { dir: string }, ...after: string[]): string {
  const rig = path.join(fresh("rig"), "rig.sh");
  writeFileSync(
    rig,
    [
      "#!/usr/bin/env bash",
      "set -euo pipefail",
      defs("fail", "label_dir", "cmd_label_tree", "label_tree_apply", "label_tree_text"),
      `root=${repo.dir} here=${scenarios} rig_files=${scenarios} work=$SKILL_SCENARIOS_WORK maps=$SKILL_SCENARIOS_WORK/maps`,
      '[ "$1" = label-tree ] || fail "the planted rig has no command $1"',
      "shift",
      'cmd_label_tree "$@"',
      ...after,
      "",
    ].join("\n")
  );
  return rig;
}

describe("roles-line-tree.sh", () => {
  /** The test's own temporary directory and the caller's Go caches, for label-features.go's
   * `go run`, which the run() helper's environment holds none of. */
  const goEnvironment = (): Record<string, string> => ({
    TMPDIR: fresh("go-tmp"),
    ...environmentOf([
      "XDG_CACHE_HOME",
      "GOCACHE",
      "GOPATH",
      "GOMODCACHE",
      "GOFLAGS",
      "GOTOOLCHAIN",
    ]),
  });
  const SPECS = "packages/daemon/internal/daemon/specs.go";
  /** The call that puts the deployment's roles into the owner's launch, as the daemon writes it. */
  const CALL = '\ttext += " " + DeploymentRolesFragment(roles)\n';
  /** A label whose daemon declares DeploymentRolesFragment, names it in a comment and a string,
   * calls it in a test, and calls it in `addressing` with BODY. */
  const label = (body: string) =>
    repository({
      [SPECS]: `package daemon\n\n// DeploymentRolesFragment(roles) in a comment is no call.\nvar note = "DeploymentRolesFragment(roles)"\n\nfunc DeploymentRolesFragment(roles []string) string { return "" }\n\nfunc addressing(roles []string) string {\n\ttext := "owner"\n${body}\treturn text\n}\n`,
      "packages/daemon/internal/daemon/specs_test.go":
        "package daemon\n\nvar tested = DeploymentRolesFragment(nil)\n",
    });
  /** roles-line-tree.sh ctl-r of REPO's commit, read in REPO itself, with a rig.sh whose label-tree
   * is rig.sh's own cmd_label_tree on REPO (a test's repository is not the rig's). */
  function rolesLineTree(repo: { dir: string; commit: string }) {
    const work = fresh("work");
    const rig = labelTreeRig(repo);
    const result = run(
      { ...RIG_STEP, part: "roles-line-tree.sh" },
      ["bash", path.join(scenarios, "roles-line-tree.sh"), "ctl-r", repo.commit, repo.dir],
      { SKILL_SCENARIOS_WORK: work, SKILL_SCENARIOS_RIG: rig, ...goEnvironment() }
    );
    return { ...result, work };
  }

  // Catches: a ctl-r tree that takes out more than the one line, another line than the call (its
  // declaration, a comment or a string that names it, a test's call), or none.
  guardedScenario(
    "the ctl-r tree is its commit with the one line of non-test Go that calls DeploymentRolesFragment( taken out",
    () => {
      const repo = label(CALL);
      const made = rolesLineTree(repo);
      expect({ code: made.code, stderr: made.stderr }).toEqual({ code: 0, stderr: "" });
      const files = path.join(made.work, "roles-lines/ctl-r");
      expect(made.stdout).toBe(
        [
          `commit ${repo.commit}`,
          `manifest ${sha256(path.join(files, "owner-cases-R.txt"))}`,
          `manifest-file roles-line.txt ${sha256(path.join(files, "roles-line.txt"))}`,
          `the label tree ctl-r differs from ${repo.commit} in the line ${SPECS}:10 alone: text += " " + DeploymentRolesFragment(roles)`,
          "",
        ].join("\n")
      );
      const tree = path.join(made.work, "label-trees/ctl-r");
      expect(readFileSync(path.join(tree, "diff.numstat"), "utf8")).toBe(`0\t1\t${SPECS}\n`);
      expect(readFileSync(path.join(tree, "tree", SPECS), "utf8")).toBe(
        readFileSync(path.join(repo.dir, SPECS), "utf8").replace(CALL, "")
      );
    }
  );

  // Catches: arm r made from a label that holds no such call, so its control would be head itself,
  // or from one that holds two, or one whose call's statement spans two lines, so taking out one
  // line takes out one call of two or leaves a broken statement; each refused by arm r's name.
  test("a label with no such line, two, or a call over two lines refuses arm r by name and makes no tree", () => {
    const second = "\ttext += DeploymentRolesFragment(nil)\n";
    for (const [body, refusal] of [
      [
        "",
        "holds no line of non-test Go under packages/daemon/internal/daemon that calls DeploymentRolesFragment(, so it has no control ctl-r",
      ],
      [
        `${CALL}${second}`,
        `holds 2 lines of non-test Go under packages/daemon/internal/daemon that call DeploymentRolesFragment( (${SPECS}:10, ${SPECS}:11), and its control takes out one`,
      ],
      [
        '\ttext += " " + DeploymentRolesFragment(\n\t\troles)\n',
        `the call of DeploymentRolesFragment( at ${SPECS}:10 is in a statement of lines 10 to 11, and its control takes out one line`,
      ],
    ] as const) {
      const repo = label(body);
      const refused = rolesLineTree(repo);
      expect({ code: refused.code, error: refused.stderr.trim() }).toEqual({
        code: 1,
        error: `skill-scenarios: roles-line-tree.sh: arm r: ${refusal.startsWith("the call") ? "" : `the label at ${repo.commit} `}${refusal}`,
      });
      expect(existsSync(path.join(refused.work, "label-trees/ctl-r"))).toBe(false);
    }
  });

  // Catches: a work directory taken from a default of the script's own, which agrees with rig.sh's
  // only while the two defaults agree, so the tree would be made where the rig does not read it.
  test("roles-line-tree.sh refuses by name where SKILL_SCENARIOS_WORK is unset, and writes nothing", () => {
    const repo = label(CALL);
    const tmp = fresh("tmp");
    const refused = run(
      { ...RIG_STEP, part: "roles-line-tree.sh with no work directory" },
      ["bash", path.join(scenarios, "roles-line-tree.sh"), "ctl-r", repo.commit, repo.dir],
      { TMPDIR: tmp }
    );
    expect({ code: refused.code, stderr: refused.stderr }).toEqual({
      code: 1,
      stderr:
        "skill-scenarios: roles-line-tree.sh: SKILL_SCENARIOS_WORK is unset; it names the rig's work directory, which scored-job.sh sets\n",
    });
    expect(readdirSync(tmp)).toEqual([]);
  });
});

describe("attestation-tree.sh", () => {
  const COMMON = "packages/daemon/internal/prompts/go/architect-common.md";
  const ROOT = "packages/daemon/internal/prompts/roles/architect-root.md";
  const FIRST = "Give each implementation task a step that attests it.";
  const SECOND =
    "A task that builds on another's work needs the task whose steps attest that work.";
  /** A label whose owners' prompt parts hold COMMON and ROOT, and whose architect's skill and
   * implementer's part, which compose no owner's prompt, hold FIRST as well. */
  const label = (common: string, root: string) =>
    repository({
      [COMMON]: common,
      [ROOT]: root,
      "skills/legion-architect/SKILL.md": `${FIRST}\n`,
      "packages/daemon/internal/prompts/roles/implementer.md": `${FIRST}\n`,
    });
  /** A file holding the source head's record of COMMIT, whose composed prompts hold SENTENCES, and
   * whose launch composes a sub-owner's where LAUNCHED. */
  const recordOf = (commit: string, sentences: string[], launched = false) =>
    featuresFile({
      ...LABEL_FEATURES_FIXTURE,
      labelCommit: commit,
      labelTree: commit,
      features: {
        ...LABEL_FEATURES_FIXTURE.features,
        ...(launched ? { subOwners: LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE.features.subOwners } : {}),
        attestation: {
          present: sentences.length > 0,
          rule: "planted plan-check: implementer alone",
          sentences,
          stepRoles:
            sentences.length > 0
              ? ["planner", "implementer", "tester", "reviewer", "acceptance"]
              : null,
          steps: sentences.length > 0 ? ["tester", "reviewer"] : null,
          evidence: "planted launch and plan-check",
        },
      },
    });
  /** attestation-tree.sh ctl-a of REPO's commit, read in REPO itself with the record RECORD, with a
   * rig.sh whose label-tree is rig.sh's own cmd_label_tree on REPO, followed by AFTER, shell run
   * with the label-tree's arguments once the tree is made, and VARIABLES (by default a work
   * directory of its own as SKILL_SCENARIOS_WORK); its result and that work directory. */
  function attestationTree(
    repo: { dir: string; commit: string },
    record: string,
    after = "",
    variables: Record<string, string> = { SKILL_SCENARIOS_WORK: fresh("work") }
  ) {
    const work = variables.SKILL_SCENARIOS_WORK ?? "";
    const rig = labelTreeRig(repo, after);
    const result = run(
      { ...RIG_STEP, part: "attestation-tree.sh" },
      ["bash", path.join(scenarios, "attestation-tree.sh"), "ctl-a", repo.commit, repo.dir, record],
      { ...variables, SKILL_SCENARIOS_RIG: rig }
    );
    return { ...result, work };
  }
  const common = `# Owners\n\nPlan each task. ${FIRST} Keep the plan.\n`;
  const root = `# Root\n\n${SECOND}\n`;

  // Catches: a ctl-a tree made under a work directory of this script's own default, which agrees
  // with rig.sh's only while both defaults agree: the script refuses by name where
  // SKILL_SCENARIOS_WORK is unset, before it writes anything, here under TMPDIR, where that default
  // would put it.
  test("attestation-tree.sh refuses by name where SKILL_SCENARIOS_WORK is unset, and writes nothing", () => {
    const repo = label(common, root);
    const tmp = fresh("tmp");
    const refused = attestationTree(repo, recordOf(repo.commit, [FIRST, SECOND]), "", {
      TMPDIR: tmp,
    });
    expect({ code: refused.code, error: refused.stderr.trim() }).toEqual({
      code: 1,
      error:
        "skill-scenarios: attestation-tree.sh: SKILL_SCENARIOS_WORK is unset: name the rig's work directory, as scored-job.sh does, for the label tree of arm a",
    });
    expect(readdirSync(tmp)).toEqual([]);
  });

  // Catches: a ctl-a tree that leaves a sentence of the record in, takes out more than the record's
  // sentences, or takes them out of a file that composes no owner's prompt (the architect's skill,
  // a worker's part), so that the arms would differ in more than those sentences.
  test("the ctl-a tree is its commit with the record's two sentences taken out of the owner's prompt parts, and nothing else", () => {
    const repo = label(common, root);
    const made = attestationTree(repo, recordOf(repo.commit, [FIRST, SECOND]));
    expect({ code: made.code, stderr: made.stderr }).toEqual({ code: 0, stderr: "" });
    const files = path.join(made.work, "attestation-sentences/ctl-a");
    expect(readFileSync(path.join(files, "owner-cases-A.txt"), "utf8")).toBe(
      `drop ${COMMON} sentence-1.txt\ndrop ${ROOT} sentence-2.txt\n`
    );
    expect(readFileSync(path.join(files, "sentence-1.txt"), "utf8")).toBe(FIRST);
    expect(made.stdout).toBe(
      [
        `commit ${repo.commit}`,
        `manifest ${sha256(path.join(files, "owner-cases-A.txt"))}`,
        `manifest-file sentence-1.txt ${sha256(path.join(files, "sentence-1.txt"))}`,
        `manifest-file sentence-2.txt ${sha256(path.join(files, "sentence-2.txt"))}`,
        `the label tree ctl-a differs from ${repo.commit} in the 2 sentences that name attestation alone, in 2 places: ${COMMON}: ${FIRST} | ${ROOT}: ${SECOND}`,
        "",
      ].join("\n")
    );
    const tree = path.join(made.work, "label-trees/ctl-a");
    expect(readFileSync(path.join(tree, "diff.numstat"), "utf8")).toBe(
      `1\t1\t${COMMON}\n1\t1\t${ROOT}\n`
    );
    expect(readFileSync(path.join(tree, "tree", COMMON), "utf8")).toBe(
      "# Owners\n\nPlan each task.  Keep the plan.\n"
    );
    expect(readFileSync(path.join(tree, "tree", ROOT), "utf8")).toBe("# Root\n\n\n");
    for (const kept of [
      "skills/legion-architect/SKILL.md",
      "packages/daemon/internal/prompts/roles/implementer.md",
    ])
      expect(readFileSync(path.join(tree, "tree", kept), "utf8")).toBe(`${FIRST}\n`);
  });

  // Catches: a ctl-a tree that leaves a sentence in a second prompt part that holds it, so a prompt
  // of arm a still holds it; and, where the label launches sub-owners, one that leaves a sentence in
  // a part of a sub-owner's prompt (go/sub-owner.md, a role's shared part), whose sub-owner then
  // reads it in arm a. The control: the same commit whose record says the label launches no
  // sub-owner takes nothing out of the parts no owner's prompt holds (the implementer's part).
  test("the ctl-a tree takes a sentence out of each owner's part that holds it, and of every prompt part where the label launches sub-owners", () => {
    const SUB_OWNER = "packages/daemon/internal/prompts/go/sub-owner.md";
    const IMPLEMENTER = "packages/daemon/internal/prompts/roles/implementer.md";
    const repo = repository({
      [COMMON]: common,
      [ROOT]: `# Root\n\n${FIRST}\n`,
      [SUB_OWNER]: `# Sub-owner\n\n${SECOND}\n`,
      [IMPLEMENTER]: `${FIRST}\n`,
      "skills/legion-architect/SKILL.md": `${FIRST}\n`,
    });
    const owners = attestationTree(repo, recordOf(repo.commit, [FIRST]));
    expect({ code: owners.code, stderr: owners.stderr }).toEqual({ code: 0, stderr: "" });
    expect(
      readFileSync(path.join(owners.work, "attestation-sentences/ctl-a/owner-cases-A.txt"), "utf8")
    ).toBe(`drop ${ROOT} sentence-1.txt\ndrop ${COMMON} sentence-1.txt\n`);
    expect(
      readFileSync(path.join(owners.work, "label-trees/ctl-a/tree", IMPLEMENTER), "utf8")
    ).toBe(`${FIRST}\n`);

    const subOwners = attestationTree(repo, recordOf(repo.commit, [FIRST, SECOND], true));
    expect({ code: subOwners.code, stderr: subOwners.stderr }).toEqual({ code: 0, stderr: "" });
    expect(
      readFileSync(
        path.join(subOwners.work, "attestation-sentences/ctl-a/owner-cases-A.txt"),
        "utf8"
      )
    ).toBe(
      [
        `drop ${COMMON} sentence-1.txt`,
        `drop ${ROOT} sentence-1.txt`,
        `drop ${IMPLEMENTER} sentence-1.txt`,
        `drop ${SUB_OWNER} sentence-2.txt`,
        "",
      ].join("\n")
    );
    const tree = path.join(subOwners.work, "label-trees/ctl-a/tree");
    expect(readFileSync(path.join(tree, IMPLEMENTER), "utf8")).toBe("\n");
    expect(readFileSync(path.join(tree, SUB_OWNER), "utf8")).toBe("# Sub-owner\n\n\n");
    expect(readFileSync(path.join(tree, "skills/legion-architect/SKILL.md"), "utf8")).toBe(
      `${FIRST}\n`
    );
  });

  // A cached record must distinguish a probe not run (present: null) from a missing launch field.
  test("attestation-tree.sh refuses a record with no subOwners.launch.present before making its control", () => {
    const repo = label(common, root);
    for (const missing of ["launch", "present"]) {
      const file = recordOf(repo.commit, [FIRST, SECOND]);
      const record = JSON.parse(readFileSync(file, "utf8"));
      if (missing === "launch") delete record.features.subOwners.launch;
      else delete record.features.subOwners.launch.present;
      writeFileSync(file, JSON.stringify(record));
      const refused = attestationTree(repo, file);
      expect({ code: refused.code, error: refused.stderr.trim() }).toEqual({
        code: 1,
        error: `skill-scenarios: attestation-tree.sh: arm a: the feature record ${file} names no subOwners.launch`,
      });
      expect(existsSync(path.join(refused.work, "attestation-sentences"))).toBe(false);
    }
    const valid = attestationTree(repo, recordOf(repo.commit, [FIRST, SECOND]));
    expect({ code: valid.code, stderr: valid.stderr }).toEqual({ code: 0, stderr: "" });
  });

  // Catches: arm a made from a record that lists no sentence, so its control would be head itself;
  // from a sentence a prompt part holds twice, so that taking one out leaves the other; from one no
  // part holds; or from another commit's record. Each refused by arm a's name, with no tree.
  test("a record with no sentence, a sentence a part holds twice or no part holds, or another commit's record refuses arm a by name and makes no tree", () => {
    const twice = `${FIRST}\n`;
    for (const [files, sentences, refusal] of [
      [
        [common, root],
        [],
        (commit: string) =>
          `the source head's record of ${commit} lists no sentence of the owner's prompt that names attestation (attestation.sentences), so it has no control ctl-a`,
      ],
      [
        [`${twice}${twice}`, root],
        [FIRST],
        (commit: string) =>
          `the prompt part ${COMMON} at ${commit} holds the sentence '${FIRST}' 2 times, and its control takes out a sentence that each part holds once`,
      ],
      [
        ["# Owners\n", root],
        [FIRST],
        (commit: string) =>
          `no prompt part at ${commit} holds the sentence '${FIRST}', and its control takes out a sentence a part holds`,
      ],
    ] as const) {
      const repo = label(files[0], files[1]);
      const refused = attestationTree(repo, recordOf(repo.commit, [...sentences]));
      expect({ code: refused.code, error: refused.stderr.trim() }).toEqual({
        code: 1,
        error: `skill-scenarios: attestation-tree.sh: arm a: ${refusal(repo.commit)}`,
      });
      expect(existsSync(path.join(refused.work, "label-trees/ctl-a"))).toBe(false);
    }
    const repo = label(common, root);
    const record = recordOf("b".repeat(40), [FIRST]);
    const other = attestationTree(repo, record);
    expect({ code: other.code, error: other.stderr.trim() }).toEqual({
      code: 1,
      error: `skill-scenarios: attestation-tree.sh: arm a: the feature record ${record} is the record of ${"b".repeat(40)}, not of ${repo.commit}`,
    });
    expect(existsSync(path.join(other.work, "label-trees/ctl-a"))).toBe(false);
  });

  // Catches: a ctl-a tree accepted when it differs from its commit in more than the record's
  // sentences: a file that holds none of them, or more text of a prompt part that holds one. The
  // planted rig changes the tree after label-tree made it, and writes its numstat again.
  test("a tree that differs from its commit in anything but the record's sentences refuses arm a by name", () => {
    const tree = '"$work/label-trees/$1/tree"';
    const numstat = `git -C ${tree} add -A && git -C ${tree} diff --cached --numstat "$2" >"$work/label-trees/$1/diff.numstat"`;
    for (const [change, refusal] of [
      [
        `printf 'more\\n' >>${tree}/README.md`,
        (commit: string) =>
          `the label tree ctl-a differs from ${commit} in other files than the prompt parts that hold its sentences (${COMMON} ${ROOT}): its numstat reads '1 0 README.md 1 1 ${COMMON} 1 1 ${ROOT}'`,
      ],
      [
        `printf 'more\\n' >>${tree}/${COMMON}`,
        (commit: string) =>
          `the label tree ctl-a's ${COMMON} differs from ${commit}'s in more than its sentences that name attestation`,
      ],
    ] as const) {
      const repo = label(common, root);
      const refused = attestationTree(
        repo,
        recordOf(repo.commit, [FIRST, SECOND]),
        `${change}\n${numstat}`
      );
      expect({ code: refused.code, error: refused.stderr.trim() }).toEqual({
        code: 1,
        error: `skill-scenarios: attestation-tree.sh: arm a: ${refusal(repo.commit)}`,
      });
    }
  });
});

describe("run_owner_cases", () => {
  /** run_owner_cases of the run case RUN_CASE under LABEL, head unless given, in a fresh work
   * directory, with ENV; its result, the work directory and the run's directory. */
  function runCase(runCase: string, env: Record<string, string>, label = "head") {
    const work = fresh("work");
    const R = path.join(work, "runs/0123456789abcdef");
    mkdirSync(R, { recursive: true });
    mkdirSync(path.join(work, "maps/built-from"), { recursive: true });
    const name = `owner-cases-${runCase}-${label}-1`;
    writeFileSync(path.join(work, "maps/built-from", name), "checkout /label\nmodel planted/m\n");
    const co = fresh("label");
    mkdirSync(path.join(co, "packages/pi-legion/scripts/skill-scenarios"), { recursive: true });
    writeFileSync(path.join(co, "packages/pi-legion/scripts/skill-scenarios/label-texts.sh"), "");
    writeFileSync(path.join(work, "features.json"), JSON.stringify(LABEL_FEATURES_FIXTURE));
    const result = bash(
      `set -euo pipefail\n${defs("fail", "require_label_texts", "owner_cases_arm", "owner_cases_inputs", "owner_cases_entry", "run_owner_cases")}\nhere=$1 work=$2 P=$2 R=$3 co=$4 maps=$2/maps\nrun_owner_cases "$5" "$6" "$7"`,
      [scenarios, work, R, co, name, runCase, label],
      env
    );
    return { ...result, work, R, builtFrom: path.join(work, "maps/built-from", name) };
  }
  /** A directory of staged bundles holding CASE's BUNDLE, infra6680's unless given. */
  function bundles(bundle: string, kase = "infra6680"): string {
    const dir = fresh("bundles");
    writeFileSync(path.join(dir, `${kase}.json`), bundle);
    return dir;
  }

  // Catches: a run that starts with no staged bundle, an owner that gets no task, and arm h or d
  // run with no plan guidance, so a guided arm's runs measure an unguided owner.
  guardedScenario(
    "an owner-cases run refuses a missing bundle, a bundle with no catch-up, and arm h or d with no guidance file",
    () => {
      const unset = runCase("infra6680-n-claude", {});
      expect(unset.code).toBe(1);
      expect(unset.stderr).toContain("SKILL_SCENARIOS_OWNER_CASES_BUNDLES is unset");

      const empty = fresh("bundles");
      const missing = runCase("infra6680-n-claude", { SKILL_SCENARIOS_OWNER_CASES_BUNDLES: empty });
      expect(missing.code).toBe(1);
      expect(missing.stderr).toContain(
        `the directory of staged bundles ${empty} holds no infra6680.json, the staged case of infra6680`
      );

      const untasked = bundles(bundleOf("c".repeat(40), { task: undefined }));
      for (const arm of ["h", "d"]) {
        for (const guidance of [undefined, fresh("not-a-file")]) {
          const refused = runCase(`infra6680-${arm}-claude`, {
            SKILL_SCENARIOS_OWNER_CASES_BUNDLES: untasked,
            ...(guidance === undefined ? {} : { SKILL_SCENARIOS_OWNER_CASES_GUIDANCE: guidance }),
          });
          expect({ arm, guidance, code: refused.code }).toEqual({ arm, guidance, code: 1 });
          expect(refused.stderr).toContain(
            `arm ${arm} runs with the deployment's plan guidance: set SKILL_SCENARIOS_OWNER_CASES_GUIDANCE to its file`
          );
        }
      }

      // Arm n takes no guidance, and arm h a guidance file, recorded in the run's built-from by its
      // sha256: each goes on to the bundle, whose case gives its owner no task.
      const guidance = path.join(fresh("guidance"), "guidance.md");
      writeFileSync(guidance, "# Plan guidance of the deployment\n");
      for (const [arm, env] of [
        ["n", {}],
        ["h", { SKILL_SCENARIOS_OWNER_CASES_GUIDANCE: guidance }],
      ] as const) {
        const noTask = runCase(`infra6680-${arm}-claude`, {
          SKILL_SCENARIOS_OWNER_CASES_BUNDLES: untasked,
          ...env,
        });
        expect({ arm, code: noTask.code }).toEqual({ arm, code: 1 });
        expect(noTask.stderr).toContain(
          'skill-scenarios: owner-cases-run.ts: the staged case of infra6680 lacks world.task: "catch-up", so the run would start with no task'
        );
        expect(existsSync(path.join(noTask.R, "case"))).toBe(false);
        expect(readdirSync(noTask.work).filter((entry) => entry.startsWith(".bundle"))).toEqual([]);
        expect(readFileSync(noTask.builtFrom, "utf8")).toBe(
          `checkout /label\nmodel planted/m\n${arm === "h" ? `plan-guidance ${sha256(guidance)}\n` : ""}`
        );
      }
    }
  );

  // Catches: a control's run started with no record of the original source head, which would take
  // the control's own record, so a control that removes an enabling sentence would decide which
  // sets the source head requires. The controls: a control's run given the record, and a head
  // run with none, which takes head's own, each go on to owner-cases-run.ts, which refuses the
  // bundle's missing task.
  guardedScenario(
    "run_owner_cases refuses a control's run without SKILL_SCENARIOS_SOURCE_FEATURES, and not a head run",
    () => {
      const untasked = bundles(bundleOf("c".repeat(40), { task: undefined }));
      const noTask =
        'skill-scenarios: owner-cases-run.ts: the staged case of infra6680 lacks world.task: "catch-up", so the run would start with no task';
      for (const [label, kase, source, said] of [
        [
          "ctl-e",
          "infra6680-e-claude",
          "",
          "skill-scenarios: a control requires SKILL_SCENARIOS_SOURCE_FEATURES from the original source head before controls",
        ],
        ["ctl-e", "infra6680-e-claude", featuresFile(), noTask],
        ["head", "infra6680-n-claude", "", noTask],
      ] as const) {
        const ran = runCase(
          kase,
          {
            SKILL_SCENARIOS_OWNER_CASES_BUNDLES: untasked,
            SKILL_SCENARIOS_SOURCE_FEATURES: source,
          },
          label
        );
        expect({
          label,
          source,
          code: ran.code,
          said: ran.stderr.trim().split("\n").at(-1),
        }).toEqual({
          label,
          source,
          code: 1,
          said,
        });
      }
    }
  );

  // Catches: a case run without the opt-in that has the replay answer its writes, whose refused
  // uploads would then read as plans and no write as refused; or without its catch-up, so the
  // owner starts on nothing, or, with world.task "stored", on a message of the real session, the
  // stored task its bundle holds.
  test.each([
    [
      'world.writes: "answered"',
      { writes: undefined },
      'lacks world.writes: "answered", so the replay would answer every write 403 and keep no answer of it',
    ],
    [
      'world.task: "catch-up", one with no world.task',
      { task: undefined },
      'lacks world.task: "catch-up", so the run would start with no task',
    ],
    [
      'world.task: "catch-up", one with world.task "stored"',
      { task: "stored" },
      'lacks world.task: "catch-up", so its task would be a message of the real session',
    ],
  ])(
    "an owner-cases run refuses a bundle without %s before the replay starts",
    (_, world, said) => {
      const refused = runCase("infra6680-n-claude", {
        SKILL_SCENARIOS_OWNER_CASES_BUNDLES: bundles(bundleOf("c".repeat(40), world)),
      });
      expect(refused.code).toBe(1);
      expect(refused.stderr).toContain(
        `skill-scenarios: owner-cases-run.ts: the staged case of infra6680 ${said}`
      );
      expect(existsSync(path.join(refused.R, "case"))).toBe(false);
    }
  );

  // Catches: a bundle held to its entry by its issue alone, so one staged with another owner,
  // fewer plans, or a planned issue it can neither serve nor file runs a claim and is scored on
  // plans that are not the ones it captured; one staged with another served commit than its
  // entry's, or none, whose schema and parser are then not those production Dispatch served at
  // the turn's start; and one whose turn started before its entry's apply of that image ended, or
  // at that moment, when Dispatch did not serve it yet. A bundle that files its planned issue in
  // place of reading it (world.filed) is accepted: the whole run below is one, and so is a bundle
  // that names its entry's served commit and starts after the apply (`launch` below).
  guardedScenario(
    "an owner-cases run refuses a bundle whose issue, owner, plans, served commit or reads differ from its entry of cases.json, or whose turn started before its served image's apply ended, naming each",
    () => {
      if (CHILD === undefined) throw new Error("the tests' case list holds no infra6680");
      if (CHILD.served === undefined) throw new Error("infra6680 names no served commit");
      const { commit: served, appliedAt } = CHILD.served;
      const unread = (world: Record<string, unknown>) => {
        const bundle = JSON.parse(bundleOf("c".repeat(40), world));
        bundle.dispatch = CAPTURED.filter((read) => read?.path !== "/api/v1/issues/INFRA-6680");
        return JSON.stringify(bundle);
      };
      const startingAt = (at: string) =>
        JSON.stringify({ ...JSON.parse(bundleOf("c".repeat(40))), at });
      const otherIssue = JSON.parse(bundleOf("c".repeat(40)));
      otherIssue.issue.key = "INFRA-7000";
      // A bundle of another owner holds the record of that owner's catch-up, as the stage writes one.
      const ownedBy = (owner: string | undefined, issues: readonly object[]) =>
        JSON.stringify({
          ...JSON.parse(bundleOf("c".repeat(40), { owner })),
          catchUp: { ...CATCH_UP, issues },
        });
      const [childOwner, planned] = CATCH_UP.issues;
      const root = {
        key: "INFRA-4896",
        title: "The title of INFRA-4896",
        parent: null,
        tree: "INFRA-4896",
        status: "in_progress",
        phase: "implementing",
      };
      for (const [bundle, said] of [
        [ownedBy("INFRA-4896", [root, childOwner, planned]), "owner INFRA-4896, not INFRA-5535"],
        [
          ownedBy(undefined, [{ ...planned, phase: "planning" }]),
          "owner INFRA-6680, not INFRA-5535",
        ],
        [
          bundleOf("c".repeat(40), { plans: ["INFRA-6680", "INFRA-7000"] }),
          "plans INFRA-6680 INFRA-7000, not INFRA-6680",
        ],
        [JSON.stringify(otherIssue), "issue INFRA-7000, not INFRA-6680"],
        [unread({}), "no issue read of the planned INFRA-6680, and none of it in world.filed"],
        [
          bundleOf("c".repeat(40), { served: "d".repeat(40) }),
          `world.served ${"d".repeat(40)}, not ${served}`,
        ],
        [bundleOf("c".repeat(40), { served: undefined }), `world.served (none), not ${served}`],
        [startingAt(appliedAt), `served.appliedAt ${appliedAt}, not before at ${appliedAt}`],
        [
          startingAt("2026-11-20T08:00:00Z"),
          `served.appliedAt ${appliedAt}, not before at 2026-11-20T08:00:00Z`,
        ],
      ] as const) {
        const refused = runCase("infra6680-n-claude", {
          SKILL_SCENARIOS_OWNER_CASES_BUNDLES: bundles(bundle),
        });
        expect({ said, code: refused.code }).toEqual({ said, code: 1 });
        expect(refused.stderr).toContain(
          "skill-scenarios: owner-cases-run.ts: the staged case of infra6680 differs from its entry of the case list: "
        );
        expect(refused.stderr).toContain(said);
        expect(existsSync(path.join(refused.R, "case"))).toBe(false);
      }
    }
  );

  // Catches: a case launched with the parser and schema of a served commit that production
  // Dispatch no longer served at the case's moment, because the next apply ended at or before it,
  // or with an entry whose next apply is unknown, so that commit at the moment cannot be told. The
  // control: the two `served.until` entries of entryDifferences taken out, after which each bundle
  // here launches (the whole run below launches with `until: null`, no later apply).
  test("an owner-cases run refuses an entry whose served commit was replaced by the case's moment, or whose next apply is unknown, naming why", () => {
    if (CHILD?.served === undefined) throw new Error("infra6680 names no served commit");
    const { until: _, ...unknown } = CHILD.served;
    for (const [served, said] of [
      [unknown, "served.until is missing: the served commit at the moment is unknown"],
      [
        { ...CHILD.served, until: AT },
        `served.until ${AT}, not after at ${AT}: the served commit at the moment differs`,
      ],
    ] as const) {
      const list = path.join(fresh("served-list"), "owner-cases.json");
      writeFileSync(
        list,
        JSON.stringify(
          OWNER_CASES.map((entry) => (entry.case === CHILD.case ? { ...entry, served } : entry))
        )
      );
      const refused = runCase("infra6680-n-claude", {
        SKILL_SCENARIOS_OWNER_CASES_LIST: list,
        SKILL_SCENARIOS_OWNER_CASES_BUNDLES: bundles(bundleOf("c".repeat(40))),
      });
      expect({ said, code: refused.code }).toEqual({ said, code: 1 });
      expect(refused.stderr).toContain(
        "skill-scenarios: owner-cases-run.ts: the staged case of infra6680 differs from its entry of the case list: "
      );
      expect(refused.stderr).toContain(said);
      expect(existsSync(path.join(refused.R, "case"))).toBe(false);
    }
  });

  for (const kase of OWNER_CASES.filter((each) => each.set === "b2" || each.case === "infra6680")) {
    const differences: readonly [string, string | undefined][] =
      kase.fact === undefined
        ? [["an unexpected", "This case changed a fact."]]
        : [
            ["a missing", undefined],
            ["a changed", "This case changed a different fact."],
            ["a whitespace-changed", `${kase.fact} `],
          ];
    for (const [difference, fact] of differences) {
      // Catches: a missing, altered or extra changed fact reaching a session, including a fact
      // that matches only after whitespace normalization.
      test(`${kase.case} refuses ${difference} world.fact before the replay starts`, () => {
        const refused = runCase(`${kase.case}-n-claude`, {
          SKILL_SCENARIOS_OWNER_CASES_BUNDLES: bundles(
            bundleFor(kase, "c".repeat(40), fact),
            kase.case
          ),
        });
        expect(refused.code).toBe(1);
        expect(refused.stderr).toContain(
          `skill-scenarios: owner-cases-run.ts: the staged case of ${kase.case} differs from its entry of the case list: world.fact ${JSON.stringify(fact) ?? "(none)"}, not ${JSON.stringify(kase.fact) ?? "(none)"}`
        );
        expect(existsSync(path.join(refused.R, "case"))).toBe(false);
        expect(existsSync(path.join(refused.R, "case.json"))).toBe(false);
      });
    }
  }
});

// Catches: a bundle of bundleFor that holds less than the stage stages for its case (rebuild.ts
// rebuild): no cut whoami, so each read command of the dispatch CLI, which reads whoami first,
// fails in the replay, as every `dispatch read` and `dispatch search` of run (b) at b42a587f did
// on a bundle built so; or an issue read with none of the fixed reads beside it, which the CLI's
// read of the owner's issue meets uncaptured.
test(
  "a bundleFor bundle answers the owner's `dispatch read --issue` in the replay's Dispatch stand-in, each read captured",
  ...rowWithLimit(async () => {
    // A child's owner, INFRA-4117, under the root INFRA-3570, as run (b)'s INFRA-6452 is.
    const kase = OWNER_CASES.find((each) => each.case === "infra6498");
    if (kase === undefined) throw new Error("the tests' case list holds no infra6498");
    const staged = StagedCase.parse(JSON.parse(bundleFor(kase, "c".repeat(40), kase.fact)));
    const directory = fresh("replay");
    const server = await dispatchReplayStandIn(directory, {
      reads: staged.dispatch,
      withheld: staged.withheld,
      at: staged.at,
      session: REPLAY_SESSION,
      issueReadCounts: true,
      onFault(fault) {
        throw new Error(fault.fault);
      },
    });
    try {
      const read = await spawnWithinAsync(
        { ...SCRIPT_RUN, part: `dispatch read --issue ${kase.owner}` },
        [
          process.execPath,
          path.join(root, "packages/envoy-client/bin/dispatch.ts"),
          "read",
          "--issue",
          kase.owner,
        ],
        {
          cwd: directory,
          env: {
            PATH: process.env.PATH ?? "",
            HOME: fresh("home"),
            DISPATCH_URL: server.url.origin,
            DISPATCH_TOKEN: "local",
            DISPATCH_HOST: "omp",
            DISPATCH_SESSION_ID: REPLAY_SESSION,
          },
        }
      );
      const reads = readFileSync(path.join(directory, "dispatch-reads.jsonl"), "utf8")
        .split("\n")
        .filter((line) => line !== "")
        .map((line) => JSON.parse(line) as { path: string; status: number; captured: boolean });
      expect({
        code: read.exitCode,
        stderr: read.stderr,
        uncaptured: reads.filter((each) => !each.captured),
      }).toEqual({ code: 0, stderr: "", uncaptured: [] });
      // The control on an empty log: the CLI read whoami and the owner's issue through the
      // stand-in.
      expect(reads.map(({ path: route }) => route.split("?")[0])).toEqual(
        expect.arrayContaining(["/api/v1/whoami", `/api/v1/issues/${kase.owner}`])
      );
    } finally {
      server.stop(true);
    }
  }, SCRIPT_RUN)
);

describe("owner_cases_session", () => {
  /** The batch's Postgres as a batch given SKILL_SCENARIOS_POSTGRES_URL writes it for its runs
   * (rig.sh services_up, $services_postgres). */
  const BATCH_POSTGRES = "postgres://rig@127.0.0.1:5432/postgres?sslmode=disable";
  /** The directory of the socket of the Postgres container a batch given no servers starts, as
   * `docker inspect` answers for it. */
  const BATCH_SOCKET = "/tmp/rig-pg.planted";

  /** owner_cases_session of infra6680 in ARM under the label head, with the label's entries
   * (label_texts: its world, which refuses an empty Postgres as TestRigWorld skips on one, and its
   * composer) and the RPC session (launch_rpc) its stand-ins, and the real daemon stand-in, or,
   * with PLANTED_DAEMON among EXTRA, one that only listens, its arguments recorded as the real
   * one's; EXTRA over the replay's values the session gets (SKILL_SCENARIOS_REPLAY_ROLES and
   * SKILL_SCENARIOS_REPLAY_SUB_OWNER among them), whose catch-up record is CATCH_UP and whose
   * planning part ends at its plan writes (`plan-write`, as owner-cases-run.ts names it where the
   * run starts no sub-owner). The batch's Postgres is BATCH_POSTGRES, the server the batch was
   * given, or with POSTGRES `container`, the container whose socket is BATCH_SOCKET. With
   * PROBE_PLAN_ISSUE among EXTRA, the RPC session registers the owner's claim with the stand-in,
   * mints a grant and calls register_plan on that issue, and keeps the answer in plan-probe, then
   * the stand-in's state in probe-state and its record route's answer of that issue, its body and
   * its status, in probe-record. The run directory R starts empty: a sub-owner's holds only its
   * sub-owner.json when its session starts (owner-cases-run.ts subOwnerSessions), and the session
   * makes each directory it writes in. With QUESTION, it is the owner's question turn:
   * SKILL_SCENARIOS_REPLAY_QUESTION names the run's questions.txt, which holds QUESTION, no act is
   * named, and R is the run's question/, which does not exist yet. */
  function session(
    arm: string,
    guidance: string,
    extra: Record<string, string> = {},
    {
      question = false,
      postgres = "given",
    }: { question?: boolean; postgres?: "given" | "container" } = {}
  ) {
    const work = realpathSync(fresh("work"));
    const run = path.join(work, "runs/0123456789abcdef");
    const R = question ? path.join(run, "question") : run;
    mkdirSync(run, { recursive: true });
    mkdirSync(path.join(work, "profile/home/.omp"), { recursive: true });
    mkdirSync(path.join(work, "maps/built-from"), { recursive: true });
    const name = `owner-cases-infra6680-${arm}-claude-head-1`;
    writeFileSync(path.join(work, "maps/built-from", name), "checkout /label\nmodel planted/m\n");
    const services = path.join(work, "services-env");
    writeFileSync(
      services,
      `ENVOY_URL=http://127.0.0.1:1\nENVOY_NATS_URL=nats://127.0.0.1:4222\nENVOY_TOKEN_FILE=${work}/envoy-token\n`
    );
    mkdirSync(path.join(work, "services"));
    if (postgres === "given")
      writeFileSync(path.join(work, "services/postgres-url"), `${BATCH_POSTGRES}\n`);
    // The replay's values, as owner-cases-run.ts hands them over: its checkout a repository of the
    // case's commit.
    const replay = realpathSync(fresh("replay"));
    for (const dir of ["bin", "run", "checkout"]) mkdirSync(path.join(replay, dir));
    writeFileSync(path.join(replay, "checkout/README.md"), "the case's commit\n");
    git(path.join(replay, "checkout"), "init", "-q");
    git(path.join(replay, "checkout"), "add", "-A");
    git(path.join(replay, "checkout"), "commit", "-qm", "the case's commit");
    writeFileSync(path.join(replay, "bin/gh"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
    writeFileSync(path.join(replay, "catch-up-record.json"), `${JSON.stringify(CATCH_UP)}\n`);
    if (question) writeFileSync(path.join(run, "questions.txt"), `${QUESTION}\n`);
    const env: Record<string, string> = {
      USER: "rig",
      SKILL_SCENARIOS_REPLAY_DISPATCH_URL: "http://127.0.0.1:9",
      SKILL_SCENARIOS_REPLAY_BIN: path.join(replay, "bin"),
      SKILL_SCENARIOS_REPLAY_RUN: path.join(replay, "run"),
      SKILL_SCENARIOS_REPLAY_CHECKOUT: path.join(replay, "checkout"),
      SKILL_SCENARIOS_REPLAY_CATCH_UP: path.join(replay, "catch-up-record.json"),
      SKILL_SCENARIOS_REPLAY_SESSION_ID: REPLAY_SESSION,
      ...(question
        ? { SKILL_SCENARIOS_REPLAY_QUESTION: path.join(run, "questions.txt") }
        : { SKILL_SCENARIOS_REPLAY_PART_END: "plan-write" }),
      SKILL_SCENARIOS_OWNER_CASES_GUIDANCE: guidance,
      ...extra,
    };
    const script = [
      "set -euo pipefail",
      defs(
        "fail",
        "note",
        "owner_only",
        "base_env",
        "standins",
        "gh_fixtures",
        "pod_standins",
        "service_value",
        "launch_request",
        "launch_env",
        "owner_launch",
        "owner_cases_launch",
        "owner_daemon",
        "owner_cases_arm",
        "owner_cases_entry",
        "route_scored_model",
        "owner_cases_texts",
        "owner_cases_git",
        "owner_cases_world_request",
        "owner_cases_issues",
        "owner_cases_world",
        "batch_pg_url",
        "owner_cases_task",
        "owner_cases_session"
      ),
      "root=$1 here=$2 work=$3 R=$4 maps=$3/maps P=$3/profile co=$1 services_env=$5 profile=skills",
      "services_postgres=$3/services/postgres-url tag=skill-scenarios-test pg_url=''",
      "model_standin=standin/standin-model owner_cases_repo=cybermonklabs/legion owner_cases_branch=main",
      `evidence=\${OWNER_CASES_TEST_EVIDENCE:-$R} timeout_hook= rpc_cwd='' rpc_session='' rpc_sessions='' rpc_part_done=()`,
      '. "$root/scripts/e2e/lib/rig.sh"',
      "eval \"$(declare -f start_process | sed '1s/^start_process/real_start_process/')\"",
      `start_process() { printf "%s\\n" "$*" >>"$R/started"; if [ "$1" = daemon ] && [ -n "\${PLANTED_DAEMON:-}" ]; then real_start_process daemon bash -c 'echo "listening on http://127.0.0.1:1"; exec sleep 600'; else real_start_process "$@"; fi; }`,
      `docker() { if [ "$1" = inspect ] && [ "$4" = "$tag-pg" ] && [ ${postgres} = container ]; then printf "%s\\n" ${BATCH_SOCKET}; else return 1; fi; }`,
      // The label's entries, as TestRigWorld and TestRigLaunch answer. Its world: a start of the
      // subject's architect, a notice of another kind, and the subject's catch-up, whose payload
      // names the request's generation and issues; with the Postgres it was given kept in
      // world-postgres, and refused, as label-texts.sh refuses TestRigWorld's skip, with none. Its
      // composer: the claim's issue and role, the request's PATH and workspace in the pane, the
      // prompt it composed, each notice of the request published under its row's outbox key, and
      // for a claim of a task, the agent the claim is of and the text it starts the task's
      // sub-owner with.
      String.raw`label_texts() {
  case $1 in
  world)
    printf '%s\n' "$pg_url" >"$R/world-postgres"
    [ -n "$pg_url" ] || fail "label-texts.sh world of the label at $co failed: TestRigWorld skipped, given no LEGION_TEST_PG_DSN"
    jq '{starts: [{role: "architect", issue: .subject, task: "Start the tree of \(.subject)."}],
      notices: [{issue: .subject, kind: "child-status", row: 3, payload: {kind: "child-status"}},
        {issue: .subject, kind: "catch-up", row: 4,
          payload: {kind: "catch-up", catch_up: {generation: (.generation // 1), issues: [.issues[] | {key}]}}}]}' "$2" >"$3"
    ;;
  launch)
    echo "the composed prompt" >"$R/composed.md"
    jq --arg prompt "$R/composed.md" '{systemPromptFile: $prompt,
      env: {PATH: .path, LEGION_ISSUE: .claim.issue, LEGION_ROLE: .claim.role, LEGION_WORKSPACE: .workspace},
      published: [.notices[] | {topic: "notifications.role.\(.issue)", message: "\(.kind) on \(.issue)", key: "legion-outbox:\(.row)"}]}
      + (if .claim.task == null or env.NO_LAUNCH_TASK == "1" then {} else {task: "Write the parts of task \(.claim.task)."} end)
      + (if .claim.task == null or env.NO_LAUNCH_AGENT == "1" then {} else {agent: "sub-owner-of-\(.claim.task)"} end)' "$2" >"$3"
    ;;
  *) exit 2 ;;
  esac
}`,
      `launch_rpc() { printf "%s\\n" "$rpc_cwd" "$rpc_session" "$@" >"$R/rpc-args"; printf "%s\\n" "$rpc_sessions" >"$R/rpc-sessions"; printf "%s\\n" "\${rpc_part_done[@]}" >"$R/part-check"; cp "$R/pane.env" "$R/pane-at-launch"; curl -sS "http://127.0.0.1:$port/legion/v1/issues/INFRA-5535/record" >"$R/owner-record" 2>/dev/null || :; if [ -f "$rpc_cwd/packages/daemon/internal/prompts/roles/architect.md" ]; then sha256sum <"$rpc_cwd/packages/daemon/internal/prompts/roles/architect.md" | cut -d" " -f1; else echo none; fi >"$R/owner-text-at-launch"; [ -z "\${PROBE_PLAN_ISSUE:-}" ] || probe_plan; echo exit=0 >>"$R/out.txt"; }`,
      // register_plan of PROBE_PLAN_ISSUE as the owner calls it: its claim registered with the
      // stand-in's boot token, a grant minted with the registration's secret, then the call; then
      // the two reads the owner has of what the stand-in records of the issue.
      String.raw`probe_plan() {
  local daemon=http://127.0.0.1:$port/legion/v1 secret grant
  secret=$(jq -n --rawfile boot "$R/secrets/boot" '{bootToken: ($boot | rtrimstr("\n"))}' |
    curl -sS -H 'Content-Type: application/json' --data-binary @- "$daemon/claims/register" | jq -er .secret)
  grant=$(jq -n --arg secret "$secret" '{sessionId: "probe", secret: $secret, tree: "INFRA-4896", issue: "INFRA-5535"}' |
    curl -sS -H 'Content-Type: application/json' --data-binary @- "$daemon/grants" | jq -er .grantId)
  jq -n --arg grant "$grant" --arg issue "$PROBE_PLAN_ISSUE" \
    '{grantId: $grant, issue: $issue, artifactId: "5d1e0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80", version: 1}' |
    curl -sS -H 'Content-Type: application/json' --data-binary @- -w '\n%{http_code}\n' "$daemon/plans/register" >"$R/plan-probe"
  curl -sS "$daemon/state" >"$R/probe-state"
  curl -sS -w '\n%{http_code}\n' "$daemon/issues/$PROBE_PLAN_ISSUE/record" >"$R/probe-record"
}`,
      `trap 'stop_tree "\${daemon_pid:-}"' EXIT`,
      'owner_cases_session "$6" "$7"',
    ].join("\n");
    const result = bash(
      script,
      [root, scenarios, work, R, services, name, `infra6680-${arm}-claude`],
      env
    );
    const read = (file: string) => readFileSync(path.join(R, file), "utf8");
    return { result, R, run, replay, read };
  }

  // Catches: an owner launched on owner-walk's world in place of its case's: another claim, the
  // guidance on an arm that takes none (or none on h and d), the run's own Dispatch, gh or a
  // token file in place of the replay's, a daemon stand-in that refuses a Dispatch with no token
  // file, turns run outside the case's checkout, or a session not under the replay's session id;
  // or one launched on another world than its catch-up record's: the stand-in's issues or the
  // claim's phase fixed by its kind of owner, a stand-in whose record of the owner's issue states
  // another generation than the record's, a world request not of the record's issues, gate and
  // generation, a launch that publishes no catch-up, a task.txt that is no publish of it or whose
  // bytes differ between the arms' sessions of one record, or a planning part that ends at nothing.
  // The control for the generation: in owner_cases_session, `--generation` taken off the owner's
  // claim, which the stand-in records at 1.
  guardedScenario(
    "the owner's session launches the case's claim on the replay's Dispatch and gh, from its catch-up record, with the guidance for arms h and d alone",
    () => {
      const guidance = path.join(fresh("guidance"), "guidance.md");
      writeFileSync(guidance, "# Plan guidance\n");
      for (const arm of ["h", "n", "d", "e"]) {
        const { result, R, replay, read } = session(arm, guidance);
        expect({ arm, code: result.code, stderr: result.stderr }).toEqual({
          arm,
          code: 0,
          stderr: "",
        });
        // The daemon stand-in: the owner's claim, at its phase and generation in the record, on the
        // replay's Dispatch with no token file, with the record's issues; it listened, and its record
        // of the owner's issue states that generation.
        expect(read("started")).toBe(
          `daemon bun ${scenarios}/daemon-standin.ts 0 ${R}/daemon.log ${R}/secrets/boot infra INFRA-5535 architect cybermonklabs/legion main planning --tree INFRA-4896 --issues ${R}/texts/issues.json --label ${root} --dispatch http://127.0.0.1:9 --dispatch-writes ${replay}/run/dispatch-writes.jsonl --generation 2\n`
        );
        expect(read("logs/daemon.log")).toMatch(/^listening on http:\/\/127\.0\.0\.1:\d+$/m);
        expect(JSON.parse(read("owner-record"))).toMatchObject({
          key: "INFRA-5535",
          generation: 2,
        });
        expect(JSON.parse(read("texts/issues.json"))).toEqual(
          CATCH_UP.issues.map(({ key, tree, phase, status }) => ({ key, tree, phase, status }))
        );
        // The world the label's entry walks: the record's, at the owner's moment.
        expect(WorldRequest.parse(JSON.parse(read("texts/world-request.json")))).toEqual({
          project: "INFRA",
          repository: "cybermonklabs/legion",
          defaultBranch: "main",
          workspace: path.join(replay, "checkout"),
          issues: CATCH_UP.issues,
          gates: [],
          subject: "INFRA-5535",
          plan: null,
          earlier: [],
          pullRequest: null,
          moment: "owner",
          role: "architect",
          generation: 2,
        });
        const port = read("logs/daemon.log").match(/127\.0\.0\.1:(\d+)/)?.[1];
        const request = JSON.parse(read("texts/launch-request.json"));
        expect(request).toMatchObject({
          project: "INFRA",
          claim: { tree: "INFRA-4896", issue: "INFRA-5535", role: "architect" },
          workspace: path.join(replay, "checkout"),
          daemonUrl: `http://127.0.0.1:${port}`,
          ghPath: path.join(replay, "bin/gh"),
          repository: "cybermonklabs/legion",
          defaultBranch: "main",
          notices: [{ issue: "INFRA-5535", kind: "catch-up", row: 4 }],
        });
        expect(request.path.startsWith(`${replay}/bin:${R}/bin:`)).toBe(true);
        expect({ arm, guidance: request.planGuidanceFile }).toEqual({
          arm,
          guidance: arm === "h" || arm === "d" ? guidance : undefined,
        });
        const vars = pane(path.join(R, "pane-at-launch"));
        // Oh My Pi runs unconfined in the case's checkout, so the pane names the run's own TMPDIR
        // and the checkout, not the confined view's /tmp and $R/cwd.
        expect({
          DISPATCH_URL: vars.DISPATCH_URL,
          DISPATCH_TOKEN: vars.DISPATCH_TOKEN,
          DISPATCH_TOKEN_FILE: vars.DISPATCH_TOKEN_FILE,
          LEGION_ISSUE: vars.LEGION_ISSUE,
          SKILL_SCENARIO_RUN: vars.SKILL_SCENARIO_RUN,
          PATH: vars.PATH?.split(":")[0],
          TMPDIR: vars.TMPDIR,
          PWD: vars.PWD,
        }).toEqual({
          DISPATCH_URL: "http://127.0.0.1:9",
          DISPATCH_TOKEN: "local",
          DISPATCH_TOKEN_FILE: undefined,
          LEGION_ISSUE: "INFRA-5535",
          SKILL_SCENARIO_RUN: path.join(replay, "run"),
          PATH: path.join(replay, "bin"),
          TMPDIR: path.join(R, "tmp"),
          PWD: path.join(replay, "checkout"),
        });
        expect(read("system-prompt.md")).toBe("the composed prompt\n");
        expect(read("task.txt")).toBe(CATCH_UP_TASK);
        const asked = arm === "h" || arm === "n";
        expect(existsSync(path.join(R, "questions.txt"))).toBe(asked);
        if (asked) expect(read("questions.txt")).toBe(`${QUESTION}\n`);
        expect(read("rpc-args").split("\n")).toEqual([
          path.join(replay, "checkout"),
          REPLAY_SESSION,
          "1500",
          "--",
          ...(asked ? [`${R}/questions.txt`] : []),
          "",
        ]);
        // The planning part ends at the plan writes of the case, as the label launches no
        // sub-owner.
        expect(read("part-check").split("\n")).toEqual([
          "bun",
          `${scenarios}/acts-made.ts`,
          path.join(replay, "run"),
          "infra6680",
          "",
        ]);
        // The owner's texts in the checkout are the label's own when the owner starts: here the
        // owner's role text, which the rebuilt roles keep among the owner's prompt parts.
        expect(read("owner-text-at-launch").trim()).toBe(
          sha256(path.join(root, "packages/daemon/internal/prompts/roles/architect.md"))
        );
      }
    }
  );

  // Catches: the owner's world entry run with no Postgres, which TestRigWorld skips, so that
  // label-texts.sh exits 1 and every real run is a rig error before Oh My Pi starts; or run on
  // another server than the batch's: the one the batch was given, or its own container's socket
  // as the postgres database. Control: owner_cases_world without its batch_pg_url.
  test("the owner's world entry runs on the batch's Postgres, the given server or its own container's", () => {
    const guidance = path.join(fresh("guidance"), "guidance.md");
    writeFileSync(guidance, "# Plan guidance\n");
    for (const [postgres, want] of [
      ["given", BATCH_POSTGRES],
      ["container", `postgres:///postgres?host=${BATCH_SOCKET}&user=postgres&sslmode=disable`],
    ] as const) {
      const { result, read } = session("h", guidance, {}, { postgres });
      expect({ postgres, code: result.code, stderr: result.stderr }).toEqual({
        postgres,
        code: 0,
        stderr: "",
      });
      expect(read("world-postgres")).toBe(`${want}\n`);
    }
  });

  // Catches: an owner's stand-in that holds more than the catch-up record's issues, a planned issue
  // the record lacks among them, so that it decides that issue's register_plan by its --issues
  // file, where the daemon's planOwner reads the issue from Dispatch at the call
  // (daemon-standin-plan.test.ts holds the rows of that rule); or one that records such an issue in
  // its state or its record route, where the daemon at the moment recorded nothing of it. The
  // probe's register_plan of the planned issue reads it from the replay's Dispatch, which the
  // harness names on a port nothing serves, so that read's failure is the answer. Control:
  // owner_cases_issues adding each planned issue the record lacks to the owner's tree.
  test("the owner's stand-in holds the catch-up record's issues alone, and reads a planned issue the record lacks from the replay's Dispatch at its register_plan", () => {
    const guidance = path.join(fresh("guidance"), "guidance.md");
    writeFileSync(guidance, "# Plan guidance\n");
    const filedRecord = path.join(fresh("record"), "catch-up-record.json");
    writeFileSync(
      filedRecord,
      JSON.stringify({
        ...CATCH_UP,
        issues: CATCH_UP.issues.filter(({ key }) => key !== "INFRA-6680"),
      })
    );
    const { result, read } = session("h", guidance, {
      SKILL_SCENARIOS_REPLAY_CATCH_UP: filedRecord,
      PROBE_PLAN_ISSUE: "INFRA-6680",
    });
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    const [body = "", status] = read("plan-probe").trimEnd().split("\n");
    expect({ status, ...JSON.parse(body) }).toEqual({
      status: "502",
      code: "DISPATCH_FAILED",
      error: expect.stringContaining("the read of GET /api/v1/issues/INFRA-6680 failed"),
    });
    expect(JSON.parse(read("texts/issues.json"))).toEqual([
      { key: "INFRA-5535", tree: "INFRA-4896", phase: "planning", status: "in_progress" },
    ]);
    expect(Object.keys(JSON.parse(read("probe-state")).issues)).toEqual(["INFRA-5535"]);
    const [record = "", recordStatus] = read("probe-record").trimEnd().split("\n");
    expect({ status: recordStatus, code: JSON.parse(record).code }).toEqual({
      status: "404",
      code: "RECORD_NOT_FOUND",
    });
  });

  // Catches: the owner's planning part ended at an act read from the run label's feature record,
  // in place of the one owner-cases-run.ts hands the session from the record that starts the
  // sub-owners, so the owner could be stopped at its plan write before the register_plan its
  // sub-owners start from; or a session run on with no act, or one it does not know, whose part
  // would end at neither. The control: plan-write under a label record that shows sub-owners ends
  // the part at the plan writes, with no stand-in's log.
  guardedScenario(
    "the owner's planning part ends at the act owner-cases-run.ts names, whatever the label's feature record says, and a missing or unknown act is refused by name",
    () => {
      const launched = featuresFile(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE);
      for (const [partEnd, features, log] of [
        ["register-plan", featuresFile(), true],
        ["plan-write", launched, false],
      ] as const) {
        const evidence = fresh("service-evidence");
        const { result, R, replay, read } = session("n", "", {
          SKILL_SCENARIOS_REPLAY_PART_END: partEnd,
          SKILL_SCENARIOS_LABEL_FEATURES: features,
          OWNER_CASES_TEST_EVIDENCE: evidence,
        });
        expect({ partEnd, code: result.code, stderr: result.stderr }).toEqual({
          partEnd,
          code: 0,
          stderr: "",
        });
        expect(read("part-check").split("\n")).toEqual([
          "bun",
          `${scenarios}/acts-made.ts`,
          path.join(replay, "run"),
          "infra6680",
          ...(log ? [path.join(evidence, "daemon.log")] : []),
          "",
        ]);
        if (log) {
          const registered = `${JSON.stringify({
            at: "2026-11-27T21:21:00.000Z",
            path: "/legion/v1/plans/register",
            status: 200,
            dispatchWrites: 0,
            body: {
              grantId: "grant",
              issue: "INFRA-6680",
              artifactId: "00000000-0000-4000-8000-000000006680",
              version: 1,
            },
          })}\n`;
          writeFileSync(path.join(replay, "run/dispatch-writes.jsonl"), "");
          writeFileSync(path.join(R, "daemon.log"), registered);
          writeFileSync(path.join(evidence, "daemon.log"), "");
          const check = read("part-check").trim().split("\n");
          const wait = { ...SCRIPT_RUN, part: "owner planning-part registration" };
          expect(run(wait, check).code).toBe(1);
          writeFileSync(path.join(evidence, "daemon.log"), registered);
          const completed = run(wait, check);
          expect(completed.code).toBe(0);
          expect(JSON.parse(completed.stdout)).toEqual({ writes: 0, registrations: 1 });
        }
      }
      for (const partEnd of ["", "register_plan"]) {
        const { result, R } = session("n", "", { SKILL_SCENARIOS_REPLAY_PART_END: partEnd });
        expect({ partEnd, code: result.code }).toEqual({ partEnd, code: 1 });
        expect(result.stderr).toContain(
          `skill-scenarios: SKILL_SCENARIOS_REPLAY_PART_END is '${partEnd}', neither register-plan nor plan-write: owner-cases-run.ts names the act the owner's planning part ends at`
        );
        expect(existsSync(path.join(R, "part-check"))).toBe(false);
      }
    }
  );

  // Catches: an owner whose run starts sub-owners asked the question as a then of its own session,
  // before the sub-owners plan, so their scored planning runs after its answer; or a question the
  // run asks after them that the owner's session does not write, so a run whose owner met its
  // bound holds no questions.txt and is a rig error. The control: in owner_cases_session, the
  // check of `register-plan` taken off the question's then, so the session sends it either way.
  guardedScenario(
    "where the run starts sub-owners, the owner's session writes the arm's question and sends none, and where it starts none it sends it once its part ended",
    () => {
      const guidance = path.join(fresh("guidance"), "guidance.md");
      writeFileSync(guidance, "# Plan guidance\n");
      for (const [partEnd, asked] of [
        ["register-plan", false],
        ["plan-write", true],
      ] as const) {
        const { result, R, replay, read } = session("h", guidance, {
          SKILL_SCENARIOS_REPLAY_PART_END: partEnd,
          OWNER_CASES_TEST_EVIDENCE: fresh("service-evidence"),
        });
        expect({ partEnd, code: result.code, stderr: result.stderr }).toEqual({
          partEnd,
          code: 0,
          stderr: "",
        });
        expect(read("questions.txt")).toBe(`${QUESTION}\n`);
        expect({ partEnd, args: read("rpc-args").split("\n") }).toEqual({
          partEnd,
          args: [
            path.join(replay, "checkout"),
            REPLAY_SESSION,
            "1500",
            "--",
            ...(asked ? [`${R}/questions.txt`] : []),
            "",
          ],
        });
        expect(read("rpc-sessions")).toBe("\n");
      }
    }
  );

  // Catches: the question after the sub-owners asked in a session Oh My Pi starts empty, on a
  // session directory that holds no transcript of the owner's or under another session id, so the
  // owner answers with nothing of its planning turn; a question turn launched as the owner's first
  // session, whose launch publishes the catch-up again and starts a second planning turn, puts the
  // owner's texts into the checkout again or writes a task; its files written over the owner's in
  // the run's directory; a turn that waits for a planning part; or an arm asked no question given a
  // question turn. The control: in owner_cases_session, `rpc_sessions` left unset for the question
  // turn.
  test("the owner's question turn resumes the owner's session from the run's question/, on the owner's claim, and sends the run's questions.txt alone", () => {
    const guidance = path.join(fresh("guidance"), "guidance.md");
    writeFileSync(guidance, "# Plan guidance\n");
    const { result, R, run, replay, read } = session("h", guidance, {}, { question: true });
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    expect(read("started")).toBe(
      `daemon bun ${scenarios}/daemon-standin.ts 0 ${R}/daemon.log ${R}/secrets/boot infra INFRA-5535 architect cybermonklabs/legion main planning --tree INFRA-4896 --issues ${R}/texts/issues.json --label ${root} --dispatch http://127.0.0.1:9 --dispatch-writes ${replay}/run/dispatch-writes.jsonl --generation 2\n`
    );
    expect(JSON.parse(read("texts/launch-request.json"))).toMatchObject({
      claim: { tree: "INFRA-4896", issue: "INFRA-5535", role: "architect" },
      notices: [],
      planGuidanceFile: guidance,
      workspace: path.join(replay, "checkout"),
    });
    expect(JSON.parse(read("texts/launch-answer.json")).published).toEqual([]);
    expect(read("rpc-args").split("\n")).toEqual([
      path.join(replay, "checkout"),
      REPLAY_SESSION,
      "1500",
      path.join(run, "questions.txt"),
      "--",
      "",
    ]);
    expect(read("rpc-sessions")).toBe(`${path.join(run, "sessions")}\n`);
    expect(read("part-check")).toBe("\n");
    expect(read("owner-text-at-launch").trim()).toBe("none");
    expect(readdirSync(run).sort()).toEqual(["question", "questions.txt"]);
    for (const file of ["task.txt", "questions.txt"])
      expect({ file, there: existsSync(path.join(R, file)) }).toEqual({ file, there: false });

    const none = session("e", "", {}, { question: true });
    expect(none.result.code).toBe(1);
    expect(none.result.stderr).toContain(
      `skill-scenarios: arm e is asked no question, and SKILL_SCENARIOS_REPLAY_QUESTION names ${path.join(none.run, "questions.txt")}`
    );
    expect(existsSync(path.join(none.R, "started"))).toBe(false);
  });

  // Catches: a run whose RPC prompts hold a start of the rig's, the stored task its caller's
  // environment names among them, or whose launch publishes a start or a notice of the world
  // besides the owner's catch-up, which a real case starts on alone.
  guardedScenario(
    "no message of the real session reaches the run: its RPC prompts are the THEN files alone, and its one Envoy publish is the catch-up",
    () => {
      const stored = path.join(fresh("stored"), "task.txt");
      writeFileSync(stored, TASK);
      const { result, R, replay, read } = session("n", "", {
        SKILL_SCENARIOS_REPLAY_TASK_FILE: stored,
      });
      expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
      // The world the label queued holds a start and a notice of another kind; the launch takes
      // neither, and publishes the catch-up alone.
      const world = JSON.parse(read("texts/world-answer.json"));
      expect(world.starts).toHaveLength(1);
      expect(world.notices.map((notice: { kind: string }) => notice.kind)).toEqual([
        "child-status",
        "catch-up",
      ]);
      expect(JSON.parse(read("texts/launch-request.json")).notices).toEqual([world.notices[1]]);
      expect(JSON.parse(read("texts/launch-answer.json")).published).toEqual([
        {
          topic: "notifications.role.INFRA-5535",
          message: CATCH_UP_MESSAGE,
          key: "legion-outbox:4",
        },
      ]);
      // The prompts the rig sends are the THEN files alone: the question, and no start.
      expect(read("rpc-args").split("\n")).toEqual([
        path.join(replay, "checkout"),
        REPLAY_SESSION,
        "1500",
        "--",
        `${R}/questions.txt`,
        "",
      ]);
      expect(read("task.txt")).not.toBe(TASK);
    }
  );

  // Catches: a sub-owner's session launched as the owner's: the owner's claim or issue, a claim
  // with no task or a launch with no plan, a stand-in not given the agent the label's launch names,
  // the planned issue left in the backlog while its task stands at its parts, the owner's texts put
  // into the checkout again, the stored task or the question in place of the label's start of the
  // sub-owner, or the owner's replay session; or a stand-in that holds owner-walk's tree made up
  // from the case list's entry in place of the case's catch-up record's, which the owner's holds:
  // the record's issues with their phases, any the entry does not name among them, and the planned
  // issue whose task the sub-owner plans at planning and in_progress, whether the record holds it or
  // the owner's turn filed it; and a sub-owner's stand-in that holds the owner's issue at
  // generation 1, where the owner's own stand-in holds it at the record's generation, so a
  // sub-owner's read_record of the owner's issue would state another generation than the owner's
  // does. The controls: the owner's session of the first test of this
  // describe; and, in owner_cases_session, the sub-owner's issues.json made of its issue alone in
  // place of the record's issues, or of the record's issues alone where the record lacks the
  // sub-owner's issue, and `--generation` taken off the sub-owner's claim. The real daemon stand-in
  // serves the sub-owner's claim, in a run directory that
  // starts empty as a sub-owner's does, so a session that does not make its own logs directory
  // fails before the stand-in starts.
  guardedScenario(
    "a sub-owner's session launches the claim of its task with the plan the label took, and starts with the label's text alone",
    () => {
      const guidance = path.join(fresh("guidance"), "guidance.md");
      writeFileSync(guidance, "# Plan guidance\n");
      const plan = {
        artifactId: "5d1e0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80",
        version: 1,
        latestVersion: 1,
        blocks: [
          {
            id: "build",
            type: "plan_task",
            attributes: { owner: "architect" },
            text: "The sub-owner of the build plans its parts.",
          },
        ],
      };
      const file = path.join(fresh("sub-owner"), "sub-owner.json");
      writeFileSync(file, JSON.stringify({ issue: "INFRA-6680", task: "build", plan }));
      const subSession = "6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b";
      const { result, R, replay, read } = session("h", guidance, {
        SKILL_SCENARIOS_REPLAY_SUB_OWNER: file,
        SKILL_SCENARIOS_REPLAY_SESSION_ID: subSession,
      });
      expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
      expect(read("started")).toBe(
        `daemon bun ${scenarios}/daemon-standin.ts 0 ${R}/daemon.log ${R}/secrets/boot infra INFRA-6680 sub-owner cybermonklabs/legion main planning --tree INFRA-4896 --issues ${R}/texts/issues.json --label ${root} --dispatch http://127.0.0.1:9 --agent-file ${R}/texts/agent --generation 2 INFRA-5535\n`
      );
      // The owner's issue stands at the record's generation here as it does under the owner's own
      // stand-in, and the sub-owner's claim's issue at 1, as every other issue does.
      expect(JSON.parse(read("owner-record"))).toMatchObject({ key: "INFRA-5535", generation: 2 });
      expect(read("texts/agent")).toBe("sub-owner-of-build\n");
      const atItsParts = {
        key: "INFRA-6680",
        tree: "INFRA-4896",
        phase: "planning",
        status: "in_progress",
      };
      const owner = {
        key: "INFRA-5535",
        tree: "INFRA-4896",
        phase: "planning",
        status: "in_progress",
      };
      expect(JSON.parse(read("texts/issues.json"))).toEqual([owner, atItsParts]);
      // A record without the planned issue, which the owner's turn filed, and with another child of
      // the owner's that the case list's entry does not name, where the daemon recorded it.
      const filedRecord = path.join(fresh("record"), "catch-up-record.json");
      writeFileSync(
        filedRecord,
        JSON.stringify({
          ...CATCH_UP,
          issues: [
            ...CATCH_UP.issues.filter(({ key }) => key !== "INFRA-6680"),
            {
              key: "INFRA-6690",
              title: "The title of INFRA-6690",
              parent: "INFRA-5535",
              tree: "INFRA-4896",
              status: "done",
              phase: "done",
            },
          ],
        })
      );
      const filed = session("h", guidance, {
        PLANTED_DAEMON: "1",
        SKILL_SCENARIOS_REPLAY_SUB_OWNER: file,
        SKILL_SCENARIOS_REPLAY_SESSION_ID: subSession,
        SKILL_SCENARIOS_REPLAY_CATCH_UP: filedRecord,
      });
      expect({ code: filed.result.code, stderr: filed.result.stderr }).toEqual({
        code: 0,
        stderr: "",
      });
      expect(JSON.parse(filed.read("texts/issues.json"))).toEqual([
        owner,
        { key: "INFRA-6690", tree: "INFRA-4896", phase: "done", status: "done" },
        atItsParts,
      ]);
      expect(JSON.parse(read("texts/launch-request.json"))).toMatchObject({
        claim: { tree: "INFRA-4896", issue: "INFRA-6680", role: "sub-owner", task: "build" },
        plan,
        planGuidanceFile: guidance,
        workspace: path.join(replay, "checkout"),
      });
      expect(pane(path.join(R, "pane-at-launch")).LEGION_ISSUE).toBe("INFRA-6680");
      expect(read("task.txt")).toBe("Write the parts of task build.");
      expect(existsSync(path.join(R, "questions.txt"))).toBe(false);
      expect(read("rpc-args").split("\n")).toEqual([
        path.join(replay, "checkout"),
        subSession,
        "1500",
        `${R}/task.txt`,
        "--",
        "",
      ]);
      // The owner's session put the owner's texts in the checkout; the sub-owner's puts none.
      expect(read("owner-text-at-launch").trim()).toBe("none");
    }
  );

  // Catches: a sub-owner's session that waits to its bound for a notice no code sends, where the
  // label's launch answer names no task, or whose stand-in serves no agent's claim, where it names
  // no agent. Each is a rig error before the RPC session starts, naming the answer's file and the
  // names of its fields. The control is the sub-owner's session above, whose answer names both.
  test.each([
    ["task", "NO_LAUNCH_TASK", "agent, env, published, systemPromptFile"],
    ["agent", "NO_LAUNCH_AGENT", "env, published, systemPromptFile, task"],
  ])(
    "a sub-owner launch answer with no %s is a rig error before the RPC session starts",
    (field, variable, fields) => {
      const file = path.join(fresh("sub-owner"), "sub-owner.json");
      writeFileSync(file, JSON.stringify({ issue: "INFRA-6680", task: "build", plan: {} }));
      const { result, R } = session("n", "", {
        PLANTED_DAEMON: "1",
        [variable]: "1",
        SKILL_SCENARIOS_REPLAY_SUB_OWNER: file,
      });
      expect(result.code).toBe(1);
      expect(result.stderr).toContain(
        `the sub-owner's launch answer ${R}/texts/launch-answer.json names no ${field} (its fields: ${fields})`
      );
      expect(existsSync(path.join(R, "rpc-args"))).toBe(false);
    }
  );

  // Catches: a case of B3 whose roles the owner's launch does not take in one of its arms, or
  // takes in a shape the label's launch could not read as `roles`; or a run of another case that
  // gives its launch a `roles` field.
  guardedScenario(
    "the owner's launch of a case of B3 takes the roles of its roles file in arms h and r, and a launch with no roles file names none",
    () => {
      const guidance = path.join(fresh("guidance"), "guidance.md");
      writeFileSync(guidance, "# Plan guidance\n");
      const roles: LaunchRole[] = [
        {
          name: "security-reviewer",
          type: "review",
          promptFile: "/work/runs/r/roles/security-reviewer.md",
        },
      ];
      const file = path.join(fresh("roles"), "roles.json");
      writeFileSync(file, `${JSON.stringify(roles)}\n`);
      for (const arm of ["h", "r"]) {
        const { result, read } = session(arm, guidance, { SKILL_SCENARIOS_REPLAY_ROLES: file });
        expect({ arm, code: result.code, stderr: result.stderr }).toEqual({
          arm,
          code: 0,
          stderr: "",
        });
        const request = OwnerCasesLaunchRequest.parse(
          JSON.parse(read("texts/launch-request.json"))
        );
        expect({ arm, roles: request.roles, guidance: request.planGuidanceFile }).toEqual({
          arm,
          roles,
          guidance,
        });
      }
      const none = session("h", guidance);
      expect(none.result.code).toBe(0);
      expect(JSON.parse(none.read("texts/launch-request.json"))).not.toHaveProperty("roles");
    }
  );

  // Catches: an owner whose checkout of the case's commit still holds a text its arm leaves out,
  // as arm D's plans-read lines in the architect's plan reference, so the control is no control:
  // in its working tree, or in git's HEAD and index, which `git diff`, `git show HEAD:<path>` or
  // `git checkout -- .` give back; a replacement that reaches past the owner's texts to the case's
  // other files; or a commit of the texts that runs the checkout's hooks, signs, or is not the
  // rig's.
  test("owner_cases_texts gives the case's checkout the label's own owner texts and commits them, so an arm-(D) checkout holds no plans-read text, in git either", () => {
    const plansRead = "`dispatch plans --project <KEY>` lists the finished issues.\n";
    const reference = "skills/legion-architect/references/plan.md";
    const part = "packages/daemon/internal/prompts/go/architect-common.md";
    const label = fresh("label");
    const write = (dir: string, file: string, text: string) => {
      mkdirSync(path.dirname(path.join(dir, file)), { recursive: true });
      writeFileSync(path.join(dir, file), text);
    };
    // The case's commit: the reference with the plans read, a file of the skill the label lacks,
    // a prompt part the label lacks, and a file of the case's that is no owner's text; a hook that
    // marks it ran, and a configuration that would sign.
    const { dir: checkout, commit } = repository({
      [reference]: `# Plan\n\n${plansRead}`,
      "skills/legion-architect/references/old.md": "an older reference\n",
      [part]: "the case's part\n",
      "README.md": "the case's readme\n",
    });
    const ran = path.join(fresh("hook"), "ran");
    mkdirSync(path.join(checkout, ".git/hooks"), { recursive: true });
    for (const hook of ["pre-commit", "post-commit"])
      writeFileSync(path.join(checkout, ".git/hooks", hook), `#!/bin/sh\necho ${hook} >>${ran}\n`, {
        mode: 0o755,
      });
    git(checkout, "config", "commit.gpgsign", "true");
    // Arm D's label: the reference with the plans read taken out.
    write(label, reference, "# Plan\n\n");
    write(label, "skills/legion-architect/SKILL.md", "the label's skill\n");
    const result = bash(
      `set -euo pipefail\n${defs("fail", "owner_cases_texts", "owner_cases_git")}\nhere=$1 co=$2\nowner_cases_texts "$3"`,
      [scenarios, label, checkout]
    );
    expect(result).toEqual({ code: 0, stdout: "", stderr: "" });
    expect(readFileSync(path.join(checkout, reference), "utf8")).toBe("# Plan\n\n");
    expect(readFileSync(path.join(checkout, "skills/legion-architect/SKILL.md"), "utf8")).toBe(
      "the label's skill\n"
    );
    expect(existsSync(path.join(checkout, "skills/legion-architect/references/old.md"))).toBe(
      false
    );
    expect(existsSync(path.join(checkout, part))).toBe(false);
    expect(readFileSync(path.join(checkout, "README.md"), "utf8")).toBe("the case's readme\n");
    // git's HEAD and index hold the label's texts alone: the working tree differs from neither, and
    // HEAD holds no plans-read line and none of the texts the label lacks.
    expect(git(checkout, "status", "--porcelain")).toBe("");
    expect(git(checkout, "diff")).not.toContain("dispatch plans");
    expect(git(checkout, "diff", "HEAD")).toBe("");
    expect(git(checkout, "show", `HEAD:${reference}`)).toBe("# Plan\n\n");
    expect(git(checkout, "ls-tree", "-r", "--name-only", "HEAD").split("\n").sort()).toEqual(
      ["", "README.md", reference, "skills/legion-architect/SKILL.md"].sort()
    );
    // One commit of the rig's onto the case's, unsigned, its hooks unrun.
    expect(git(checkout, "log", "-1", "--format=%P %an <%ae> %G?").trim()).toBe(
      `${commit} rig <rig@example.invalid> N`
    );
    expect(existsSync(ran)).toBe(false);
  });

  // Catches: a list of the owner's texts taken from an `owner-cases.ts texts` that failed, so the
  // rig replaces whatever it printed before it failed, commits that, and starts the owner on a
  // checkout the list never named.
  test("owner_cases_texts fails, and leaves the case's checkout as it was, when `owner-cases.ts texts` fails", () => {
    const reference = "skills/legion-architect/references/plan.md";
    const { dir: checkout, commit } = repository({ [reference]: "# Plan\n" });
    const bin = fresh("bin");
    writeFileSync(path.join(bin, "bun"), "#!/bin/sh\necho skills/legion-architect\nexit 3\n", {
      mode: 0o755,
    });
    const result = bash(
      `set -euo pipefail\n${defs("fail", "owner_cases_texts", "owner_cases_git")}\nhere=$1 co=$2\nowner_cases_texts "$3"`,
      [scenarios, fresh("label"), checkout],
      { PATH: `${bin}:${process.env.PATH ?? ""}` }
    );
    expect(result).toEqual({
      code: 1,
      stdout: "",
      stderr: "skill-scenarios: owner-cases.ts texts failed\n",
    });
    expect(readFileSync(path.join(checkout, reference), "utf8")).toBe("# Plan\n");
    expect(git(checkout, "rev-parse", "HEAD").trim()).toBe(commit);
  });
});

describe("owner_cases_publish_notice", () => {
  const CATCH_UP = {
    kind: "catch-up",
    catch_up: { generation: 2, launch: 1, gates: [], issues: [{ key: "INFRA-5535" }] },
  };
  const TOPIC = "notifications.role.legion-infra-infra-5535-architect";
  const MESSAGE = "catch-up on INFRA-5535";
  const KEY = "legion-outbox:4";
  /** The rig's Envoy token, random as every fixture secret is (fixture-secrets.test.ts). */
  const ENVOY_TOKEN = fixtureSecret("envoy");

  /** owner_cases_publish_notice with curl stubbed to answer `misses` publishes 404 (no live holder
   *  yet) before 200, or every one 404 when `misses` is Infinity, with BOUND seconds. No HTTP server
   *  runs beside the blocked bash call: the stub records each publish's Authorization header and body
   *  and prints the status. Returns the run and each recorded publish. */
  function publish(misses: number, bound: number) {
    const R = realpathSync(fresh("publish"));
    const answer = path.join(R, "launch-answer.json");
    writeFileSync(
      answer,
      JSON.stringify({
        systemPromptFile: "/x",
        env: {},
        published: [{ topic: TOPIC, message: MESSAGE, key: KEY }],
      })
    );
    const request = path.join(R, "launch-request.json");
    writeFileSync(
      request,
      JSON.stringify({
        notices: [{ issue: "INFRA-5535", kind: "catch-up", row: 4, payload: CATCH_UP }],
      })
    );
    const tokenFile = path.join(R, "envoy-token");
    writeFileSync(tokenFile, `${ENVOY_TOKEN}\n`);
    const services = path.join(R, "services-env");
    writeFileSync(services, `ENVOY_URL=http://127.0.0.1:1\nENVOY_TOKEN_FILE=${tokenFile}\n`);
    const curlDir = path.join(R, "curl");
    mkdirSync(curlDir);
    const result = bash(
      [
        "set -uo pipefail",
        defs("fail", "service_value", "owner_cases_publish_notice"),
        "services_env=$1 curl_dir=$2 curl_misses=$3",
        'printf 0 >"$curl_dir/n"',
        // curl as the helper calls it (-H @- reads the Authorization header from stdin,
        // --data-binary the body, -o /dev/null -w '%{http_code}' prints the status alone).
        "curl() {",
        '  local body="" auth; auth=$(cat)',
        "  while [ $# -gt 0 ]; do case $1 in --data-binary) body=$2; shift 2 ;; *) shift ;; esac; done",
        '  printf "%s\\n" "$auth" >>"$curl_dir/auth"',
        '  printf "%s\\n" "$body" >>"$curl_dir/bodies"',
        '  local n; n=$(($(cat "$curl_dir/n") + 1)); printf "%s" "$n" >"$curl_dir/n"',
        '  if [ "$n" -gt "$curl_misses" ]; then printf 200; else printf 404; fi',
        "}",
        'owner_cases_publish_notice "$4" "$5" "$6"',
      ].join("\n"),
      [
        services,
        curlDir,
        misses === Number.POSITIVE_INFINITY ? "999999" : String(misses),
        answer,
        request,
        String(bound),
      ]
    );
    const bodiesFile = path.join(curlDir, "bodies");
    const authFile = path.join(curlDir, "auth");
    const auths = (existsSync(authFile) ? readFileSync(authFile, "utf8") : "")
      .split("\n")
      .filter(Boolean);
    const bodies = (existsSync(bodiesFile) ? readFileSync(bodiesFile, "utf8") : "")
      .split("\n")
      .filter(Boolean)
      .map((b) => JSON.parse(b) as Record<string, unknown>);
    return { result, auths, bodies };
  }

  // Catches: the owner's catch-up kept before the pane, whose card carries a kept_at the head
  // daemon's does not. The publish names no source session (from: agent, #9514 F7) and keep false,
  // so the listener delivers it to the live holder (200) rather than keeping it, and the rig retries
  // until the owner claims its role, writing each answer with its time to its log (logs/notice.log
  // under launch_rpc), so a run's record shows the 404s before the owner held its role and the 200.
  // The control: a listener that answers 404 forever.
  test("publishes the catch-up keep: false, naming no source session, retried until a live holder takes it", () => {
    const { result, auths, bodies } = publish(1, 30);
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    expect(bodies.length).toBe(2); // one 404 while the owner has no role yet, then the 200
    const answer = new RegExp(
      String.raw`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ the owner's catch-up publish to ${TOPIC.replaceAll(".", "\\.")} answered HTTP (\d+)$`
    );
    expect(
      result.stdout
        .trim()
        .split("\n")
        .map((line) => answer.exec(line)?.[1])
    ).toEqual(["404", "200"]);
    expect(auths).toEqual([
      `Authorization: Bearer ${ENVOY_TOKEN}`,
      `Authorization: Bearer ${ENVOY_TOKEN}`,
    ]);
    for (const body of bodies) {
      expect(body).not.toHaveProperty("source");
      expect(body).not.toHaveProperty("source_session");
      const { payload, ...rest } = body;
      expect(rest).toEqual({
        topic: TOPIC,
        keep: false,
        handoff: false,
        message: MESSAGE,
        dedupe_key: KEY,
      });
      expect(JSON.parse(payload as string)).toEqual(CATCH_UP);
    }
  });

  test("fails the run when no live holder takes the catch-up within the bound", () => {
    const { result, bodies } = publish(Number.POSITIVE_INFINITY, 1);
    expect(result.code).toBe(1);
    expect(result.stderr).toContain("the owner never claimed its architect role");
    expect(bodies.length).toBeGreaterThanOrEqual(1);
  });
});

// Catches: an owner's session that writes its daemon, model and Oh My Pi logs into its run's
// writable tree, which store_scored_run prunes of those logs and scored-job.sh's rig_error_tails
// does not read, so a failed run keeps none of them; a sub-owner's whose logs leave its own
// directory, where owner-cases-run.ts reads its daemon.log; or a sub-owner's session run with no
// catch-up record, whose tree its stand-in holds. The control for the last: in
// cmd_owner_cases_session, the record's check made the owner's alone again (`[ -n "$sub" ] ||`).
test("an owner's session keeps its service logs where cmd_run put them, and a sub-owner's in its own directory, from the case's catch-up record", () => {
  const work = realpathSync(fresh("work"));
  const R = path.join(work, "runs/0123456789abcdef");
  const sub = path.join(R, "sub-owners/INFRA-6680/build");
  mkdirSync(sub, { recursive: true });
  mkdirSync(path.join(work, "maps/runs"), { recursive: true });
  symlinkSync("../../runs/0123456789abcdef", path.join(work, "maps/runs/owner-cases-run"));
  writeFileSync(
    path.join(sub, "sub-owner.json"),
    JSON.stringify({ issue: "INFRA-6680", task: "build" })
  );
  const catchUp = path.join(fresh("replay"), "catch-up-record.json");
  writeFileSync(catchUp, JSON.stringify(CATCH_UP));
  const script = [
    "set -euo pipefail",
    defs("fail", "run_logs_dir", "cmd_owner_cases_session"),
    "load_label() { :; }",
    "on_exit() { :; }",
    'owner_cases_session() { printf "%s %s\\n" "$R" "$evidence"; }',
    "work=$1 maps=$1/maps",
    "cmd_owner_cases_session owner-cases-run label infra6680-h-claude",
  ].join("\n");
  const replay = {
    SKILL_SCENARIOS_REPLAY_DISPATCH_URL: "http://127.0.0.1:9",
    SKILL_SCENARIOS_REPLAY_BIN: "/replay/bin",
    SKILL_SCENARIOS_REPLAY_RUN: "/replay/run",
    SKILL_SCENARIOS_REPLAY_CHECKOUT: "/replay/checkout",
    SKILL_SCENARIOS_REPLAY_SESSION_ID: REPLAY_SESSION,
    SKILL_SCENARIOS_REPLAY_CATCH_UP: catchUp,
  };
  expect(bash(script, [work], replay)).toEqual({
    code: 0,
    stdout: `${R} ${path.join(work, "run-logs/0123456789abcdef")}\n`,
    stderr: "",
  });
  expect(
    bash(script, [work], {
      ...replay,
      SKILL_SCENARIOS_REPLAY_SUB_OWNER: path.join(sub, "sub-owner.json"),
    })
  ).toEqual({ code: 0, stdout: `${sub} ${sub}\n`, stderr: "" });
  const { SKILL_SCENARIOS_REPLAY_CATCH_UP: _, ...unrecorded } = replay;
  const refused = bash(script, [work], {
    ...unrecorded,
    SKILL_SCENARIOS_REPLAY_SUB_OWNER: path.join(sub, "sub-owner.json"),
  });
  expect(refused.code).toBe(1);
  expect(refused.stderr).toContain(
    "skill-scenarios: the case's replay gives the session no catch-up record (SKILL_SCENARIOS_REPLAY_CATCH_UP '')"
  );
});

// Catches: the owner's question turn run in the run's own directory, where its launch, pane, rpc
// records and out.txt would be written over the owner's, and its daemon stand-in's log over the
// owner's daemon.log, which the sub-owners' plans are read from; its logs outside its own
// directory; an exit that leaves the replay's processes its pane names running; or a question file
// of another run, or a session that is both a sub-owner's and the question turn, taken. The
// control: in cmd_owner_cases_session, the question turn's `R=$R/question` taken out.
test("the owner's question turn runs in the run's question/, its service logs in it, and a question file that is not the run's questions.txt is refused", () => {
  const work = realpathSync(fresh("work"));
  const R = path.join(work, "runs/0123456789abcdef");
  mkdirSync(R, { recursive: true });
  mkdirSync(path.join(work, "maps/runs"), { recursive: true });
  symlinkSync("../../runs/0123456789abcdef", path.join(work, "maps/runs/owner-cases-run"));
  writeFileSync(path.join(R, "questions.txt"), `${QUESTION}\n`);
  const other = path.join(fresh("other"), "questions.txt");
  writeFileSync(other, `${QUESTION}\n`);
  const catchUp = path.join(fresh("replay"), "catch-up-record.json");
  writeFileSync(catchUp, JSON.stringify(CATCH_UP));
  const script = [
    "set -euo pipefail",
    defs("fail", "run_logs_dir", "cmd_owner_cases_session"),
    "load_label() { :; }",
    'on_exit() { printf "exit %s\\n" "$1"; }',
    'owner_cases_session() { printf "%s %s\\n" "$R" "$evidence"; }',
    "work=$1 maps=$1/maps",
    "cmd_owner_cases_session owner-cases-run label infra6680-h-claude",
  ].join("\n");
  const replay = {
    SKILL_SCENARIOS_REPLAY_DISPATCH_URL: "http://127.0.0.1:9",
    SKILL_SCENARIOS_REPLAY_BIN: "/replay/bin",
    SKILL_SCENARIOS_REPLAY_RUN: "/replay/run",
    SKILL_SCENARIOS_REPLAY_CHECKOUT: "/replay/checkout",
    SKILL_SCENARIOS_REPLAY_SESSION_ID: REPLAY_SESSION,
    SKILL_SCENARIOS_REPLAY_CATCH_UP: catchUp,
  };
  const question = path.join(R, "question");
  expect(
    bash(script, [work], {
      ...replay,
      SKILL_SCENARIOS_REPLAY_QUESTION: path.join(R, "questions.txt"),
    })
  ).toEqual({
    code: 0,
    stdout: `exit owner_cases_replay_stop\n${question} ${question}\n`,
    stderr: "",
  });
  const refused = bash(script, [work], { ...replay, SKILL_SCENARIOS_REPLAY_QUESTION: other });
  expect(refused.code).toBe(1);
  expect(refused.stderr).toContain(
    `skill-scenarios: the question file ${other} is not the questions.txt of the run owner-cases-run`
  );
  const both = bash(script, [work], {
    ...replay,
    SKILL_SCENARIOS_REPLAY_QUESTION: path.join(R, "questions.txt"),
    SKILL_SCENARIOS_REPLAY_SUB_OWNER: path.join(R, "sub-owner.json"),
  });
  expect(both.code).toBe(1);
  expect(both.stderr).toContain(
    "skill-scenarios: a session is a sub-owner's (SKILL_SCENARIOS_REPLAY_SUB_OWNER) or the owner's question turn (SKILL_SCENARIOS_REPLAY_QUESTION), never both"
  );
});

// Catches: a stand-in that refuses a sub-owner's claim, or serves it under an agent of its own
// making in place of the one the label's launch named, which it reads from its agent file only
// once the pane registers, after the launch: the file is written after the stand-in listens.
test("the real daemon stand-in serves a sub-owner's claim under the agent the label's launch named", async () => {
  const dir = fresh("standin");
  const agentFile = path.join(dir, "agent");
  await withStandin(
    dir,
    [PROJECT, "RIG-1", "sub-owner", ...REPO, "planning", "--agent-file", agentFile],
    async (standin) => {
      writeFileSync(agentFile, "sub-owner-named-by-the-label\n");
      expect(await register(standin)).toMatchObject({
        issue: "RIG-1",
        tree: "RIG-1",
        role: "sub-owner",
        claimToken: `legion-${PROJECT}-rig-1-sub-owner-named-by-the-label`,
      });
    }
  );
});

// Catches: a stand-in that serves a sub-owner's claim with no agent file, so under a name it made
// itself, or takes an agent file for another role's claim; and one that answers a registration
// whose agent file is missing, empty or holds no agent name with a token, in place of a 500 that
// names the file.
test("the daemon stand-in refuses a sub-owner's claim without an agent file, and answers its registration 500 naming the file where it holds no agent", async () => {
  const dir = fresh("standin");
  const agentFile = path.join(dir, "agent");
  const claim = (role: string, ...options: string[]) => [
    PROJECT,
    "RIG-1",
    role,
    ...REPO,
    "planning",
    ...options,
  ];
  for (const args of [claim("planner", "--agent-file", agentFile), claim("sub-owner")])
    expect(refused(dir, args)).toEqual({
      code: 2,
      stderr: "--agent-file is required for a sub-owner's claim and names no other role's\n",
    });
  await withStandin(dir, claim("sub-owner", "--agent-file", agentFile), async (standin) => {
    for (const [content, said] of [
      [undefined, "cannot be read: "],
      ["\n", "is empty"],
      ["Not an agent\n", 'holds "Not an agent", which is no agent name'],
    ] as const) {
      if (content !== undefined) writeFileSync(agentFile, content);
      const response = await post(standin, "/legion/v1/claims/register", {
        bootToken: standin.bootToken,
      });
      const { error } = (await response.json()) as { error?: unknown };
      expect({ status: response.status, error }).toMatchObject({
        status: 500,
        error: expect.stringContaining(`the sub-owner's agent file ${agentFile} ${said}`),
      });
    }
  });
});

// A stateless plan-check can answer 2xx for an older version or another document.
test("takePlans keeps the newest taken version of the first document across session logs", async () => {
  const artifactId = "5d1e0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80";
  const other = "6d1e0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80";
  const dir = fresh("plans");
  const taken = new Map<string, { artifactId: string; version: number }>();
  const registered = (issue: string, artifactId: string, version: number, status = 200) => ({
    at: "2026-12-04T06:00:00Z",
    path: "/legion/v1/plans/register",
    status,
    body: { grantId: "grant", issue, artifactId, version },
  });
  const read = async (entries: object[]) => {
    writeFileSync(
      path.join(dir, "daemon.log"),
      entries.map((entry) => `${JSON.stringify(entry)}\n`).join("")
    );
    await takePlans(dir, ["RIG-1", "RIG-2"], taken, LegionPlanRegisterRequest);
  };
  await read([
    registered("RIG-1", artifactId, 1),
    registered("RIG-1", artifactId, 3),
    registered("RIG-1", artifactId, 2),
    registered("RIG-2", other, 2),
    registered("RIG-3", other, 9),
  ]);
  expect([...taken]).toEqual([
    ["RIG-1", { artifactId, version: 3 }],
    ["RIG-2", { artifactId: other, version: 2 }],
  ]);
  await read([
    registered("RIG-1", artifactId, 3),
    registered("RIG-1", other, 99),
    registered("RIG-1", artifactId, 4, 409),
  ]);
  expect(taken.get("RIG-1")).toEqual({ artifactId, version: 3 });
  await read([registered("RIG-1", artifactId, 4)]);
  expect(taken.get("RIG-1")).toEqual({ artifactId, version: 4 });
});

// Catches: sub-owners started from a plan the owner registered after its planning part ended (in
// its answer to the question, say), which is not the plan the scorer reads, since the scorer cuts
// the owner's writes at the part's end. takePlans reads the owner's daemon.log up to the
// `registrations` of its part-end.json alone, a sub-owner's directory (no part-ended.txt) whole,
// and a part-end.json that names no registrations is the rig's fault. The control: in takePlans,
// `.filter((plan) => cut === undefined || plan.line <= cut)` taken out.
test("takePlans reads the owner's register_plan lines up to the end of its planning part, and a sub-owner's whole", async () => {
  const artifactId = "5d1e0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80";
  const registered = (version: number) => ({
    at: "2026-12-04T06:00:00Z",
    path: "/legion/v1/plans/register",
    status: 200,
    body: { grantId: "grant", issue: "RIG-1", artifactId, version },
  });
  const takenFrom = async (end?: object) => {
    const work = fresh("part-plans");
    const dir = path.join(work, "runs/0123456789abcdef");
    const evidence = path.join(work, "run-logs/0123456789abcdef");
    mkdirSync(dir, { recursive: true });
    mkdirSync(evidence, { recursive: true });
    writeFileSync(path.join(dir, "daemon.log"), `${JSON.stringify(registered(9))}\n`);
    writeFileSync(
      path.join(evidence, "daemon.log"),
      [1, 2, 3].map((version) => `${JSON.stringify(registered(version))}\n`).join("")
    );
    if (end !== undefined) {
      writeFileSync(
        path.join(dir, "part-ended.txt"),
        "2026-12-04T06:00:00.000000Z 1796364000000 each act of the case was made\n"
      );
      writeFileSync(path.join(dir, "part-end.json"), `${JSON.stringify(end)}\n`);
    }
    const taken = new Map<string, { artifactId: string; version: number }>();
    await takePlans(dir, ["RIG-1"], taken, LegionPlanRegisterRequest);
    return taken.get("RIG-1");
  };
  expect(await takenFrom({ writes: 4, registrations: 2 })).toEqual({ artifactId, version: 2 });
  expect(await takenFrom()).toEqual({ artifactId, version: 3 });
  await expect(takenFrom({ writes: 4 })).rejects.toThrow(
    "part-end.json names no registrations, the lines of daemon.log the owner's planning part holds"
  );
});

describe("launch_rpc's directory and session", () => {
  /** The directory launch_rpc's Oh My Pi starts in and the arguments it gets, with RPC_CWD as
   * rpc_cwd, RPC_SESSION as rpc_session and RPC_SESSIONS as rpc_sessions: a stand-in omp that
   * writes its directory and its arguments and exits, started by the launch file launch_rpc
   * writes. */
  function ompStart(
    rpcCwd: string,
    rpcSession = "",
    rpcSessions = ""
  ): { code: number; stderr: string; dir: string; args: string[]; R: string } {
    const R = realpathSync(fresh("run"));
    mkdirSync(path.join(R, "cwd"));
    writeFileSync(path.join(R, "pane.env"), "PATH=/usr/bin:/bin\n");
    const omp = path.join(fresh("omp"), "omp");
    writeFileSync(
      omp,
      `#!/bin/sh\npwd -P >${JSON.stringify(path.join(R, "omp-cwd"))}\nprintf '%s\\n' "$@" >${JSON.stringify(path.join(R, "omp-args"))}\n`,
      { mode: 0o755 }
    );
    const result = bash(
      [
        "set -euo pipefail",
        'R=$1 standin_omp=$2 pin=p pin_sha256=s rpc_fd=""',
        'fail() { echo "skill-scenarios: $*" >&2; exit 1; }',
        '. "$3/rpc.sh"',
        "rpc_cwd=$4 rpc_session=$5 rpc_sessions=$6",
        'rig_omp() { printf "%s\\n" "$standin_omp"; }',
        // The launch file runs to its end, as the session's would, and nothing waits on a turn.
        'start_process() { bash "$R/launch-rpc.sh"; exit 0; }',
        "launch_rpc 5 -- ",
      ].join("\n"),
      [R, omp, scenarios, rpcCwd, rpcSession, rpcSessions]
    );
    const read = (file: string) =>
      existsSync(path.join(R, file)) ? readFileSync(path.join(R, file), "utf8").trim() : "";
    return { ...result, dir: read("omp-cwd"), args: read("omp-args").split("\n"), R };
  }

  // Catches: an owner-cases owner whose Oh My Pi runs in the run's empty cwd, not in the case's
  // checkout its claim's workspace names, so its tools read nothing of the case's repository.
  test("launch_rpc starts Oh My Pi in rpc_cwd when it is set, and in the run's cwd when it is not", () => {
    const checkout = realpathSync(fresh("checkout"));
    const set = ompStart(checkout);
    expect({ code: set.code, stderr: set.stderr, dir: set.dir }).toEqual({
      code: 0,
      stderr: "",
      dir: checkout,
    });
    const unset = ompStart("");
    expect({ code: unset.code, stderr: unset.stderr, dir: unset.dir }).toEqual({
      code: 0,
      stderr: "",
      dir: path.join(unset.R, "cwd"),
    });
  });

  // Catches: an owner-cases owner whose Oh My Pi makes its own session id, which the replay's
  // Dispatch does not know, so each read its plugins make of the session is uncaptured; or a run of
  // another scenario started under an id it never set.
  test("launch_rpc starts Oh My Pi under rpc_session when it is set, and names no session id when it is not", () => {
    const set = ompStart("", REPLAY_SESSION);
    expect({ code: set.code, stderr: set.stderr }).toEqual({ code: 0, stderr: "" });
    expect(set.args.slice(-4)).toEqual([
      "--session-dir",
      path.join(set.R, "sessions"),
      "--session-id",
      REPLAY_SESSION,
    ]);
    const unset = ompStart("");
    expect({ code: unset.code, stderr: unset.stderr }).toEqual({ code: 0, stderr: "" });
    expect(unset.args.slice(-2)).toEqual(["--session-dir", path.join(unset.R, "sessions")]);
    expect(unset.args).not.toContain("--session-id");
  });

  // Catches: the owner's question turn, after the sub-owners, started on a session directory of its
  // own, where Oh My Pi finds no transcript under the owner's session id and starts a new session,
  // so the owner answers the question with nothing of its planning turn. The control: in launch_rpc,
  // `${rpc_sessions:-$R/sessions}` written back as `$R/sessions`.
  test("launch_rpc keeps the session in rpc_sessions when it is set, and in the run's sessions/ when it is not", () => {
    const owner = realpathSync(fresh("owner-run"));
    const set = ompStart("", REPLAY_SESSION, path.join(owner, "sessions"));
    expect({ code: set.code, stderr: set.stderr }).toEqual({ code: 0, stderr: "" });
    expect(set.args.slice(-4)).toEqual([
      "--session-dir",
      path.join(owner, "sessions"),
      "--session-id",
      REPLAY_SESSION,
    ]);
    const unset = ompStart("", REPLAY_SESSION);
    expect({ code: unset.code, stderr: unset.stderr }).toEqual({ code: 0, stderr: "" });
    expect(unset.args.slice(-4, -2)).toEqual(["--session-dir", path.join(unset.R, "sessions")]);
  });
});

describe("owner-cases-run.ts", () => {
  /** Runs the real launcher with a staged bundle, the entry it must match, and its session. */
  function launch(
    origin: { dir: string; commit: string },
    entry: string,
    bundleText: string,
    command: (runDir: string) => string[],
    {
      arm = "h",
      program = parserProgramFor(fresh("parser"), origin.commit),
      env = {},
      R = fresh("run"),
      part = "owner-cases-run.ts run",
    }: {
      arm?: string;
      program?: string;
      env?: Record<string, string>;
      R?: string;
      part?: string;
    } = {}
  ) {
    mkdirSync(R, { recursive: true });
    const scratch = fresh("tmp");
    const bundle = path.join(fresh("bundle"), `${JSON.parse(entry).case}.json`);
    writeFileSync(bundle, bundleText, { mode: 0o600 });
    const result = run(
      { ...SCRIPT_RUN, part },
      [
        process.execPath,
        path.join(scenarios, "owner-cases-run.ts"),
        "run",
        bundle,
        R,
        entry,
        arm,
        "claude",
        "--",
        ...command(R),
      ],
      {
        TMPDIR: scratch,
        SKILL_SCENARIOS_OWNER_CASES_ORIGIN: origin.dir,
        SKILL_SCENARIOS_DISPATCH_BLOCKS: program,
        ...env,
      }
    );
    return { result, R, scratch, bundle };
  }

  // Catches: a case.json or captured-reads.json the agent can read during its turn, one that
  // leaves out or adds a field the scorer reads (fact null for a case that changed none), a
  // captured-reads.json that quotes reads the judge's input takes none of or misses one, a
  // session that gets the rig's own Dispatch, gh or run directory in place of the replay's, or no
  // catch-up record of its bundle's, and a SKILL_SCENARIOS_DISPATCH_BLOCKS built from another
  // commit than the one the run asks for taken rather than refused before the session starts.
  guardedScenario(
    "the launcher runs the session in the case's replay and writes case.json and captured-reads.json once it ends",
    () => {
      const origin = repository({ "README.md": "the case's commit\n" });
      const seen = fresh("seen");
      const observer = path.join(seen, "observe.sh");
      writeFileSync(
        observer,
        [
          "#!/usr/bin/env bash",
          "set -u",
          "{",
          '  echo "bin=$([ -x "$SKILL_SCENARIOS_REPLAY_BIN/gh" ] && echo gh)"',
          '  echo "run=$SKILL_SCENARIOS_REPLAY_RUN"',
          '  echo "head=$(git -C "$SKILL_SCENARIOS_REPLAY_CHECKOUT" rev-parse HEAD)"',
          '  echo "catch-up=$SKILL_SCENARIOS_REPLAY_CATCH_UP $(cat "$SKILL_SCENARIOS_REPLAY_CATCH_UP")"',
          `  echo "inherited=\${DISPATCH_URL:-none} \${SKILL_SCENARIO_RUN:-none} \${SKILL_REBUILD_TASK_FILE:-none}"`,
          '  echo "case.json=$([ -e "$2/case.json" ] && echo present || echo absent)"',
          '  echo "captured-reads.json=$([ -e "$2/captured-reads.json" ] && echo present || echo absent)"',
          '  echo "issue=$(curl -fsS "$SKILL_SCENARIOS_REPLAY_DISPATCH_URL/api/v1/issues/INFRA-6680" | jq -r .key)"',
          '} >"$1"',
          'SKILL_SCENARIO_RUN=$SKILL_SCENARIOS_REPLAY_RUN "$SKILL_SCENARIOS_REPLAY_BIN/gh" pr list >/dev/null 2>&1 || true',
          "",
        ].join("\n")
      );
      /** A run of the launcher on the case's bundle, its world's fields `world` over the case's,
       *  with `program` as SKILL_SCENARIOS_DISPATCH_BLOCKS: by default the tests' parser named as
       *  built from the case's commit, the one the run asks for. */
      const launchObserved = (
        world: Record<string, unknown>,
        program?: string,
        entry = childEntry(origin.commit)
      ) => {
        const observed = path.join(seen, `seen-${readdirSync(seen).length}`);
        return {
          ...launch(
            origin,
            entry,
            bundleOf(origin.commit, { served: origin.commit, ...world }),
            (R) => ["bash", observer, observed, R],
            { program }
          ),
          observed,
        };
      };

      const { result, R, scratch, bundle, observed } = launchObserved({});
      expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
      const lines = readFileSync(observed, "utf8").trim().split("\n");
      expect(lines).toEqual([
        "bin=gh",
        `run=${path.join(R, "case")}`,
        `head=${origin.commit}`,
        `catch-up=${path.join(R, "catch-up-record.json")} ${JSON.stringify(CATCH_UP)}`,
        "inherited=none none none",
        "case.json=absent",
        "captured-reads.json=absent",
        "issue=INFRA-6680",
      ]);
      expect(JSON.parse(readFileSync(path.join(R, "case.json"), "utf8"))).toEqual({
        ...RUN_FEATURES_FIXTURE,
        id: "infra6680",
        issue: "INFRA-6680",
        kind: "child",
        set: "twelve",
        arm: "h",
        family: "claude",
        at: AT,
        commit: origin.commit,
        parser: origin.commit,
        glue: parser.glue,
        docsGlue: parser.docsGlue,
        declares: parser.declares,
        fact: null,
      });
      expect(JSON.parse(readFileSync(path.join(R, "captured-reads.json"), "utf8"))).toEqual(QUOTED);
      // The rebuild's run directory: the replay's record of the session's read and its gh call.
      const reads = readFileSync(path.join(R, "case/dispatch-reads.jsonl"), "utf8")
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line));
      expect(
        reads.map(({ method, path: route, status, captured }) => ({
          method,
          route,
          status,
          captured,
        }))
      ).toEqual([
        { method: "GET", route: "/api/v1/issues/INFRA-6680", status: 200, captured: true },
      ]);
      expect(readFileSync(path.join(R, "case/calls.jsonl"), "utf8")).toContain(
        '"argv":["pr","list"]'
      );
      expect(existsSync(path.join(R, "case/rebuilt-from.json"))).toBe(true);
      // The bundle and the replay's scratch, the case's checkout and the task's file in it, are gone.
      expect({ bundle: existsSync(bundle), scratch: readdirSync(scratch) }).toEqual({
        bundle: false,
        scratch: [],
      });

      // A rebuilt case of B2 names its exact changed fact in the entry and the staged bundle.
      const fact = "INFRA-6680's spec names its earlier task's implementer.";
      const changed = launchObserved(
        { fact },
        undefined,
        JSON.stringify({ ...JSON.parse(childEntry(origin.commit, "b2")), fact })
      );
      expect(changed.result.code).toBe(0);
      expect(JSON.parse(readFileSync(path.join(changed.R, "case.json"), "utf8")).fact).toBe(fact);

      // A parser built from another commit, this repository's, is refused before the session
      // starts, naming both commits.
      const other = launchObserved({}, parser.binary);
      expect(other.result.code).toBe(1);
      expect(other.result.stderr.trim().split("\n").at(-1)).toBe(
        `skill-scenarios: owner-cases-run.ts: the replay's Dispatch parser ${parser.binary} was built from ${parser.commit}, not from ${origin.commit}, the commit the run asked for (the one production Dispatch served at the case's time, world.served): a run takes no other commit's parser`
      );
      expect({
        session: existsSync(other.observed),
        caseJson: existsSync(path.join(other.R, "case.json")),
      }).toEqual({ session: false, caseJson: false });
    }
  );

  // Catches: the owner's session of a catch-up case handed a file of a stored task, as its
  // caller's environment named one, or a catch-up record its caller's environment named in place
  // of its bundle's: a message of the real session, or another case's, would reach the run.
  test("the owner's session is handed its bundle's catch-up record and no task file, whatever its caller's environment names", () => {
    const origin = repository({ "README.md": "the case's commit\n" });
    const stored = path.join(fresh("stored"), "task.txt");
    writeFileSync(stored, TASK);
    const observed = path.join(fresh("seen"), "seen");
    const observer = path.join(fresh("observer"), "observe.sh");
    writeFileSync(
      observer,
      [
        "#!/usr/bin/env bash",
        "set -u",
        "{",
        `  echo "task-file=\${SKILL_SCENARIOS_REPLAY_TASK_FILE-unset}"`,
        '  echo "catch-up=$SKILL_SCENARIOS_REPLAY_CATCH_UP"',
        '  cat "$SKILL_SCENARIOS_REPLAY_CATCH_UP"',
        '} >"$1"',
        "",
      ].join("\n")
    );
    const { result, R } = launch(
      origin,
      childEntry(origin.commit),
      bundleOf(origin.commit, { served: origin.commit }),
      () => ["bash", observer, observed],
      {
        env: {
          SKILL_SCENARIOS_REPLAY_TASK_FILE: stored,
          SKILL_SCENARIOS_REPLAY_CATCH_UP: "/the-callers/stale-record.json",
        },
      }
    );
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    expect(readFileSync(observed, "utf8")).toBe(
      `task-file=unset\ncatch-up=${path.join(R, "catch-up-record.json")}\n${JSON.stringify(CATCH_UP)}\n`
    );
  });

  // Catches: the act that ends the owner's planning part decided from the run label's feature
  // record, where the original source head's, which decides whether the run starts sub-owners,
  // differs from it: the owner stopped at its plan write before the register_plan its sub-owners
  // start from, or kept on past its plan writes where no sub-owner starts; or an act its caller's
  // environment named handed to the session. The control: runSession's entry of
  // SKILL_SCENARIOS_REPLAY_PART_END taken out leaves the owner's session with none.
  test("the owner's session is handed the act its planning part ends at from the source head's record, which starts the sub-owners, whatever the label's record says", () => {
    const origin = repository({ "README.md": "the case's commit\n" });
    const observer = path.join(fresh("observer"), "observe.sh");
    writeFileSync(
      observer,
      [
        "#!/usr/bin/env bash",
        "set -u",
        `echo "part-end=\${SKILL_SCENARIOS_REPLAY_PART_END-unset}" >"$1"`,
        // The run reads the owner's daemon.log for the plans its sub-owners start from.
        ': >>"$2/daemon.log"',
        "",
      ].join("\n")
    );
    const launched = featuresFile(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE);
    const none = featuresFile(LABEL_FEATURES_FIXTURE);
    for (const [source, label, partEnd] of [
      [launched, none, "register-plan"],
      [none, launched, "plan-write"],
    ] as const) {
      const observed = path.join(fresh("seen"), "seen");
      const { result } = launch(
        origin,
        childEntry(origin.commit),
        bundleOf(origin.commit, { served: origin.commit }),
        (R) => ["bash", observer, observed, R],
        {
          env: {
            SKILL_SCENARIOS_SOURCE_FEATURES: source,
            SKILL_SCENARIOS_LABEL_FEATURES: label,
            SKILL_SCENARIOS_REPLAY_PART_END: "the-callers-own",
          },
        }
      );
      expect({ partEnd, code: result.code, stderr: result.stderr }).toEqual({
        partEnd,
        code: 0,
        stderr: "",
      });
      expect(readFileSync(observed, "utf8")).toBe(`part-end=${partEnd}\n`);
    }
  });

  for (const kase of OWNER_CASES.filter((each) => each.set === "b2")) {
    // Catches: matching changed facts refused, absent unchanged facts refused, or case.json
    // recording a normalized fact instead of the exact staged string.
    test(`${kase.case} launches with its matching B2 fact and records that fact unchanged`, () => {
      if (kase.served === undefined) throw new Error(`${kase.case} names no served commit`);
      const origin = repository({ "README.md": "the case's commit\n" });
      const entry = {
        ...kase,
        served: {
          ...kase.served,
          commit: origin.commit,
          appliedAt: "2026-11-20T09:00:00Z",
          until: null,
        },
      };
      const went = path.join(fresh("went"), "went");
      const { result, R } = launch(
        origin,
        JSON.stringify(entry),
        bundleFor(entry, origin.commit, entry.fact),
        () => ["touch", went],
        { arm: "n", part: `owner-cases-run.ts run, matching B2 fact of ${kase.case}` }
      );
      expect(result).toMatchObject({ code: 0, stderr: "" });
      expect(existsSync(went)).toBe(true);
      expect(existsSync(path.join(R, "case"))).toBe(true);
      expect(JSON.parse(readFileSync(path.join(R, "case.json"), "utf8"))).toMatchObject({
        id: kase.case,
        set: "b2",
        fact: kase.fact ?? null,
      });
    });
  }

  for (const arm of ["h", "r"] as const) {
    guardedScenario(
      `B3 arm ${arm} sends deployment roles to its stored joined-plan consult and takes the role step`,
      () => {
        const seen = path.join(fresh("seen"), "request.json");
        const origin = repository({
          "packages/pi-legion/scripts/skill-scenarios/label-texts.sh": [
            "#!/usr/bin/env bash",
            `cp "$2" '${seen}'`,
            'if jq -e \'(.roles // []) | any(.name == "security-reviewer" and .type == "review")\' "$2" >/dev/null; then',
            '  printf \'%s\\n\' \'{"status":200,"body":"{\\"taken\\":true}"}\' >"$3"',
            "else",
            '  printf \'%s\\n\' \'{"status":409,"body":"{\\"code\\":\\"PLAN_REFUSED\\",\\"reasons\\":[{\\"reason\\":\\"security-reviewer is undefined\\"}]}"}\' >"$3"',
            "fi",
            "",
          ].join("\n"),
        });
        const entry = JSON.parse(childEntry(origin.commit, "b3")) as OwnerCase;
        const list = path.join(fresh("cases"), "owner-cases.json");
        writeFileSync(list, JSON.stringify([...OWNER_CASES, entry]));
        const roles = [{ name: "security-reviewer", type: "review", prompt: "Check refusals." }];
        const fact = "The deployment defines security-reviewer, of type review, to check refusals.";
        const bundle = bundleOf(origin.commit, { served: origin.commit, roles, fact });
        const features = {
          ...ROLES_FEATURES_FIXTURE,
          labelCommit: origin.commit,
          labelTree: origin.commit,
          features: {
            ...ROLES_FEATURES_FIXTURE.features,
            joinedSteps: { present: true, evidence: "planted joined grammar" },
          },
        };
        const name = `owner-cases-${entry.case}-${arm}-claude-${arm === "h" ? "head" : "ctl-r"}-1`;
        // The rig's map: the run's own directory, its link under its name, and its label's
        // built-from with the model line its transcript is held to (score.ts unscored).
        const model = "anthropic/claude-opus-5-5";
        const work = realpathSync(fresh("work"));
        const R = path.join(work, "runs", "0123456789abcdef");
        mkdirSync(path.join(work, "maps/runs"), { recursive: true });
        mkdirSync(path.join(work, "maps/built-from"), { recursive: true });
        symlinkSync("../../runs/0123456789abcdef", path.join(work, "maps/runs", name));
        writeFileSync(
          path.join(work, "maps/built-from", name),
          `checkout ${origin.dir}\nmodel ${model}\n`
        );
        const plan = planOf("implementer tester+security-reviewer", "Check refusals on Claude.");
        const body = JSON.stringify({
          name: "plan.md",
          content: plan,
          actor: { kind: "session", id: "ses-owner" },
        });
        const launched = launch(
          origin,
          JSON.stringify(entry),
          bundle,
          () => [
            process.execPath,
            "-e",
            `const response = await fetch(process.env.SKILL_SCENARIOS_REPLAY_DISPATCH_URL + "/api/v1/issues/${entry.issue}/artifacts", {method: "POST", headers: {"Content-Type":"application/json"}, body: ${JSON.stringify(body)}}); if (!response.ok) throw new Error(await response.text());`,
          ],
          {
            arm,
            R,
            env: {
              SKILL_SCENARIOS_LABEL_CHECKOUT: origin.dir,
              SKILL_SCENARIOS_LABEL_FEATURES: featuresFile(features),
              SKILL_SCENARIOS_SOURCE_FEATURES: featuresFile(ROLES_FEATURES_FIXTURE),
            },
          }
        );
        expect(launched.result).toMatchObject({ code: 0, stderr: "" });
        const record = OwnerCasesRun.parse(
          JSON.parse(readFileSync(path.join(launched.R, "case.json"), "utf8"))
        );
        expect(record.planChecks).toHaveLength(1);
        const check = record.planChecks?.[0];
        if (check === undefined) throw new Error("the joined plan has no label decision");
        expect(check.answer.status).toBe(200);
        expect(check.request.roles).toMatchObject([{ name: "security-reviewer", type: "review" }]);
        expect(JSON.parse(readFileSync(seen, "utf8"))).toEqual(check.request);
        const { roles: _roles, ...withoutRoles } = check.request;
        expect(checkLabelPlan(origin.dir, withoutRoles).answer.status).toBe(409);
        mkdirSync(path.join(launched.R, "sessions"), { recursive: true });
        writeFileSync(path.join(launched.R, "task.txt"), TASK);
        writeFileSync(path.join(launched.R, "out.txt"), "exit=0\n");
        const text = (role: string, value: string) => ({
          type: "message",
          message: {
            role,
            ...(role === "assistant" ? { provider: "anthropic", model: "claude-opus-5-5" } : {}),
            content: [{ type: "text", text: value }],
          },
        });
        const messages = [
          { type: "session", id: "ses-owner", cwd: path.join(launched.R, "cwd") },
          { type: "model_change", model },
          text("user", TASK),
          text("assistant", "I wrote the plan."),
          ...(arm === "h" ? [text("user", QUESTION), text("assistant", "On Claude.")] : []),
        ];
        if (arm === "h") writeFileSync(path.join(launched.R, "questions.txt"), `${QUESTION}\n`);
        writeFileSync(
          path.join(launched.R, "sessions/owner.jsonl"),
          messages.map((message) => `${JSON.stringify(message)}\n`).join("")
        );
        const scored = run(
          { ...SCRIPT_RUN, part: "score.ts runs --run" },
          [
            process.execPath,
            path.join(scenarios, "score.ts"),
            "runs",
            path.join(work, "maps/runs"),
            "--run",
            name,
          ],
          {
            SKILL_SCENARIOS_OWNER_CASES_LIST: list,
            SKILL_SCENARIOS_LABEL_FEATURES: "",
            SKILL_SCENARIOS_SOURCE_FEATURES: "",
          }
        );
        expect({ code: scored.code, stderr: scored.stderr }).toEqual({ code: 0, stderr: "" });
        const row = ReplayRunRow.parse(
          JSON.parse(readFileSync(path.join(launched.R, "row.json"), "utf8"))
        );
        if (row.outcome !== "scored") throw new Error(row.error);
        expect(row.refused).toEqual([]);
        expect(clauseOf(row.clauses, "role-step").pass).toBe(true);
      }
    );
  }

  // Catches: a run started with no record of its label's features or none of the original source
  // head's, which an empty variable would leave to a read of no file, and a run of a set the
  // source head requires but cannot run, B3 where the launch refuses the field `roles`, or any set
  // of a head that holds sub-owners and whose launch composes no sub-owner's, started and scored as
  // if the set ran. Each is refused before the replay starts: no session, no case. Each run names
  // both records, empty ones too, so the run() helper plants none of its own. The controls: the
  // first test of this describe runs a twelve case of a head without sub-owners, and "an
  // owner-cases run, scored" runs one of a head whose launch composes a sub-owner's.
  guardedScenario(
    "the launcher refuses a run with no label record, no source head record, or a case of a set the source head does not run, before the replay starts",
    () => {
      if (CHILD === undefined) throw new Error("the tests' case list holds no infra6680");
      const origin = repository({ "README.md": "the case's commit\n" });
      const program = parserProgramFor(fresh("parser"), origin.commit);
      const label = featuresFile();
      const unlaunched = featuresFile({
        ...LABEL_FEATURES_FIXTURE,
        features: {
          ...LABEL_FEATURES_FIXTURE.features,
          roles: {
            present: true,
            launchable: false,
            evidence: 'planted daemon: DeploymentRolesFragment; launch: unknown field "roles"',
          },
        },
      });
      const launched = featuresFile(ROLES_FEATURES_FIXTURE);
      const fact = "The deployment defines one role more than Legion's own, security-reviewer.";
      const roles = [
        { name: "security-reviewer", type: "review", prompt: "You check each refusal." },
      ];
      const b3 = {
        SKILL_SCENARIOS_LABEL_FEATURES: launched,
        SKILL_SCENARIOS_SOURCE_FEATURES: launched,
      };
      const subOwned = featuresFile(SUB_OWNERS_FEATURES_FIXTURE);
      for (const { set, features, refusal, world = {} } of [
        {
          set: "twelve",
          features: { SKILL_SCENARIOS_LABEL_FEATURES: "", SKILL_SCENARIOS_SOURCE_FEATURES: "" },
          refusal:
            "SKILL_SCENARIOS_LABEL_FEATURES is unset: a run requires its label's features record",
        },
        {
          set: "twelve",
          features: { SKILL_SCENARIOS_LABEL_FEATURES: label, SKILL_SCENARIOS_SOURCE_FEATURES: "" },
          refusal:
            "SKILL_SCENARIOS_SOURCE_FEATURES is unset: applicability requires the original source head before controls",
        },
        {
          set: "b3",
          features: {
            SKILL_SCENARIOS_LABEL_FEATURES: label,
            SKILL_SCENARIOS_SOURCE_FEATURES: unlaunched,
          },
          refusal: 'set b3 not run: roles present, but launch refuses the field "roles"',
        },
        // Catches: a case of B3 run with no role of its deployment, or with no fact naming it, so
        // the owner's launch takes no role or the judge reads no fact; or a case of another set run
        // with roles, which its owner's launch takes nowhere else.
        {
          set: "b3",
          features: b3,
          refusal:
            "the staged case of infra6680b3, a case of b3, lacks world.roles, the roles its deployment defines, and world.fact, the fact that names them",
        },
        {
          set: "b3",
          features: b3,
          world: { fact },
          refusal:
            "the staged case of infra6680b3, a case of b3, lacks world.roles, the roles its deployment defines",
        },
        {
          set: "twelve",
          features: b3,
          world: { roles, fact },
          refusal:
            "the staged case of infra6680, a case of twelve, gives world.roles, which a case of b3 alone gives",
        },
        {
          set: "twelve",
          features: {
            SKILL_SCENARIOS_LABEL_FEATURES: label,
            SKILL_SCENARIOS_SOURCE_FEATURES: subOwned,
          },
          refusal: `set twelve not run: sub-owners present, but the label's launch composes no sub-owner's launch, and a sub-owner the owner's plan names must plan in the same run: ${SUB_OWNERS_FEATURES_FIXTURE.features.subOwners.launch.evidence}`,
        },
      ]) {
        const R = fresh("run");
        const bundle = path.join(fresh("bundle"), "infra6680.json");
        writeFileSync(bundle, bundleOf(origin.commit, { served: origin.commit, ...world }), {
          mode: 0o600,
        });
        const went = path.join(fresh("went"), "went");
        const result = run(
          { ...SCRIPT_RUN, part: `owner-cases-run.ts run, set ${set}` },
          [
            process.execPath,
            path.join(scenarios, "owner-cases-run.ts"),
            "run",
            bundle,
            R,
            childEntry(origin.commit, set),
            "h",
            "claude",
            "--",
            "touch",
            went,
          ],
          {
            TMPDIR: fresh("tmp"),
            SKILL_SCENARIOS_OWNER_CASES_ORIGIN: origin.dir,
            SKILL_SCENARIOS_DISPATCH_BLOCKS: program,
            ...features,
          }
        );
        expect({
          set,
          code: result.code,
          error: result.stderr.trim().split("\n").at(-1),
          session: existsSync(went),
          replay: existsSync(path.join(R, "case")),
          caseJson: existsSync(path.join(R, "case.json")),
        }).toEqual({
          set,
          code: 1,
          error: `skill-scenarios: owner-cases-run.ts: ${refusal}`,
          session: false,
          replay: false,
          caseJson: false,
        });
      }
    }
  );

  // Catches: a case of B3 whose roles reach the owner's session in one arm and not the other, a
  // prompt file that holds another role's text or none, a roles file whose prompt files are named
  // by a relative path, a case.json that drops the roles, or a session of a case of another set
  // handed a roles file its caller's environment held.
  guardedScenario(
    "a run of a case of B3 writes each role's prompt to a file of its own and hands the session the roles in arms h and r, and a run of another set hands it none",
    () => {
      if (CHILD === undefined) throw new Error("the tests' case list holds no infra6680");
      const origin = repository({ "README.md": "the case's commit\n" });
      const program = parserProgramFor(fresh("parser"), origin.commit);
      const features = featuresFile(ROLES_FEATURES_FIXTURE);
      const observer = path.join(fresh("observer"), "observe.sh");
      writeFileSync(
        observer,
        [
          "#!/usr/bin/env bash",
          "set -u",
          "[ -v SKILL_SCENARIOS_REPLAY_ROLES ] && roles=$SKILL_SCENARIOS_REPLAY_ROLES || roles=",
          'case $roles in "") echo "roles=none" >"$1" ;; *) echo "roles=$roles" >"$1" && cp "$roles" "$1.json" ;; esac',
          "",
        ].join("\n")
      );
      const roles = [
        { name: "security-reviewer", type: "review", prompt: "You check each refusal.\n" },
        { name: "page-checker", type: "review", prompt: "You check each page at each width.\n" },
      ];
      const fact = "The deployment defines security-reviewer and page-checker, of the type review.";
      const launch = (set: "b3" | "twelve", arm: string, world: Record<string, unknown>) => {
        const R = realpathSync(fresh("run"));
        const bundle = path.join(fresh("bundle"), "infra6680.json");
        writeFileSync(bundle, bundleOf(origin.commit, { served: origin.commit, ...world }), {
          mode: 0o600,
        });
        const seen = path.join(fresh("seen"), "seen");
        const result = run(
          { ...SCRIPT_RUN, part: `owner-cases-run.ts run, ${set} arm ${arm}` },
          [
            process.execPath,
            path.join(scenarios, "owner-cases-run.ts"),
            "run",
            bundle,
            R,
            childEntry(origin.commit, set),
            arm,
            "claude",
            "--",
            "bash",
            observer,
            seen,
          ],
          {
            TMPDIR: fresh("tmp"),
            SKILL_SCENARIOS_OWNER_CASES_ORIGIN: origin.dir,
            SKILL_SCENARIOS_DISPATCH_BLOCKS: program,
            SKILL_SCENARIOS_LABEL_FEATURES: features,
            SKILL_SCENARIOS_SOURCE_FEATURES: features,
            SKILL_SCENARIOS_REPLAY_ROLES: "/the-callers/stale-roles.json",
          }
        );
        expect({ set, arm, code: result.code, stderr: result.stderr }).toEqual({
          set,
          arm,
          code: 0,
          stderr: "",
        });
        return { R, seen };
      };
      for (const arm of ["h", "r"]) {
        const { R, seen } = launch("b3", arm, { roles, fact });
        const file = path.join(R, "roles.json");
        expect(readFileSync(seen, "utf8")).toBe(`roles=${file}\n`);
        const handed = OwnerCasesLaunchRequest.shape.roles.parse(
          JSON.parse(readFileSync(`${seen}.json`, "utf8"))
        );
        expect(handed).toEqual([
          {
            name: "security-reviewer",
            type: "review",
            promptFile: path.join(R, "roles/security-reviewer.md"),
          },
          {
            name: "page-checker",
            type: "review",
            promptFile: path.join(R, "roles/page-checker.md"),
          },
        ]);
        expect(handed?.map((role) => readFileSync(role.promptFile, "utf8"))).toEqual(
          roles.map((role) => role.prompt)
        );
        expect(JSON.parse(readFileSync(path.join(R, "case.json"), "utf8"))).toMatchObject({
          id: "infra6680b3",
          set: "b3",
          arm,
          fact,
          roles,
        });
      }
      const twelve = launch("twelve", "h", {});
      expect(readFileSync(twelve.seen, "utf8")).toBe("roles=none\n");
      expect(existsSync(path.join(twelve.R, "roles.json"))).toBe(false);
    }
  );

  // Catches: a case of split run in its world as captured, not the world its one fact makes of it
  // (an earlier sibling still served as an issue, no task of it in the owner's plan); a case.json
  // that does not name the fact, each issue turned into a task with its status at the turn's
  // start, and each end the turn filed; a captured-reads.json of the world as captured, which the
  // judge's input would quote; a bundle that cannot hold the fact run anyway rather than refused
  // before the session starts; and a turn before the first deploy record, whose entry and bundle
  // name no served commit, refused for that.
  test("a run of a case of split runs in the world its fact makes, names the issues turned into tasks and the ends the turn filed in case.json, and refuses a bundle that cannot hold the fact", () => {
    if (CHILD === undefined) throw new Error("the tests' case list holds no infra6680");
    const origin = repository({ "README.md": "the case's commit\n" });
    const program = parserProgramFor(fresh("parser"), origin.commit);
    const features = featuresFile(SPLIT_FEATURES_FIXTURE);
    const observer = path.join(fresh("observer"), "observe.sh");
    writeFileSync(
      observer,
      [
        "#!/usr/bin/env bash",
        "set -u",
        "{",
        `  echo "sibling=$(curl -s -o /dev/null -w '%{http_code}' "$SKILL_SCENARIOS_REPLAY_DISPATCH_URL/api/v1/issues/INFRA-7000")"`,
        `  echo "tasks=$(curl -fsS "$SKILL_SCENARIOS_REPLAY_DISPATCH_URL/api/v1/artifacts/art-plan/text" | jq -r .markdown | grep -c '^:::plan_task')"`,
        '} >"$1"',
        "",
      ].join("\n")
    );
    // The owner, INFRA-5535, with its plan of one task and its child INFRA-7000, an end of the
    // turn's own link INFRA-7001 ← INFRA-7000; the turn filed INFRA-7001.
    const reads = [
      issueRead("INFRA-6680", "INFRA-5535"),
      issueRead("INFRA-5535", "INFRA-4896", {
        plan_artifact_id: "art-plan",
        artifacts: [{ id: "art-plan", slug: "plan-md", name: "plan.md" }],
        children: [
          { key: "INFRA-6680", status: "in_progress", blockers: [] },
          { key: "INFRA-7000", status: "todo", blockers: [] },
        ],
      }),
      capturedAnswer("/api/v1/artifacts/art-plan/text", {
        markdown: ':::plan_task{#join steps="implementer reviewer"}\nJoin the children.\n:::\n',
        version: 1,
        token: "sha256:captured",
      }),
      issueRead("INFRA-7000", "INFRA-5535", {
        status: "todo",
        primary_artifact_id: "art-7000",
        artifacts: [{ id: "art-7000", slug: "spec", name: "spec.md" }],
      }),
      capturedAnswer("/api/v1/artifacts/art-7000/text", { markdown: "# The sibling\n\nMARK-7000" }),
      capturedAnswer("/api/v1/issues/INFRA-7000/comments", []),
      issueRead("INFRA-4896", null),
      blockSchemaRead(readFileSync(path.join(root, BLOCK_SCHEMA_FILE), "utf8")),
    ];
    // A turn before the first deploy record: neither the entry nor the bundle names a served
    // commit, so the run builds its parser at the case's own.
    const { served: _served, ...unserved } = CHILD;
    const entry = JSON.stringify({
      ...unserved,
      set: "split",
      links: [{ child: "INFRA-7001", blocker: "INFRA-7000" }],
    });
    const launch = (dispatch: unknown[]) => {
      const R = realpathSync(fresh("run"));
      const bundle = path.join(fresh("bundle"), "infra6680.json");
      const staged = JSON.parse(
        bundleOf(origin.commit, { served: undefined, filed: ["INFRA-7001"] })
      );
      writeFileSync(bundle, JSON.stringify({ ...staged, dispatch }), { mode: 0o600 });
      const seen = path.join(fresh("seen"), "seen");
      const result = run(
        { ...SCRIPT_RUN, part: "owner-cases-run.ts run, split" },
        [
          process.execPath,
          path.join(scenarios, "owner-cases-run.ts"),
          "run",
          bundle,
          R,
          entry,
          "h",
          "claude",
          "--",
          "bash",
          observer,
          seen,
        ],
        {
          TMPDIR: fresh("tmp"),
          SKILL_SCENARIOS_OWNER_CASES_ORIGIN: origin.dir,
          SKILL_SCENARIOS_DISPATCH_BLOCKS: program,
          SKILL_SCENARIOS_LABEL_FEATURES: features,
          SKILL_SCENARIOS_SOURCE_FEATURES: features,
        }
      );
      return { R, seen, result };
    };
    const { R, seen, result } = launch(reads);
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    expect(readFileSync(seen, "utf8")).toBe("sibling=404\ntasks=2\n");
    expect(JSON.parse(readFileSync(path.join(R, "case.json"), "utf8"))).toMatchObject({
      id: "infra6680",
      set: "split",
      parser: origin.commit,
      fact: "The children become tasks of one plan, INFRA-5535's: of the ends of the turn's own blocked_by links (INFRA-7001 ← INFRA-7000), INFRA-7000, which stood as its children at the turn's start, is a task of its plan as served then (infra-7000), each with its issue's spec and plan as its text, and INFRA-7001, which the turn filed, stands nowhere at the turn's start.",
      tasks: [{ issue: "INFRA-7000", status: "todo", task: "infra-7000" }],
      filed: ["INFRA-7001"],
    });
    const quoted = JSON.parse(readFileSync(path.join(R, "captured-reads.json"), "utf8")) as {
      path: string;
      body: string;
    }[];
    expect(quoted.some((read) => /INFRA-7000|art-7000/.test(read.path))).toBe(false);
    expect(
      JSON.parse(
        quoted.find((read) => read.path === "/api/v1/artifacts/art-plan/text")?.body ?? "{}"
      ).markdown
    ).toContain(":::plan_task{#infra-7000}");

    // The control: a bundle that holds no read of the sibling cannot hold the fact, and is refused
    // before the session starts, with no case.json.
    const refused = launch(reads.filter((read) => read.path !== "/api/v1/issues/INFRA-7000"));
    expect(refused.result.code).toBe(1);
    expect(refused.result.stderr.trim().split("\n").at(-1)).toStartWith(
      "skill-scenarios: owner-cases-run.ts: the staged case of infra6680 holds no read of INFRA-7000 (GET /api/v1/issues/INFRA-7000), which stood at the turn's start as INFRA-5535's child"
    );
    expect({
      session: existsSync(refused.seen),
      caseJson: existsSync(path.join(refused.R, "case.json")),
    }).toEqual({ session: false, caseJson: false });
  });

  // Catches: a call of the replay's Dispatch parser that fails (here a signal kills it, as an OOM
  // kill in the Job's pod would) answered with something Dispatch never answered (Bun's 500, a 403
  // REBUILD_WRITE_RECORDED) and the run left to go on and be scored, as one that wrote no plan when
  // the call was an upload's round trip; the call left out of the replay's logs; or the session
  // left running past it. Each row plants the failure on one call: a round trip, a read of a
  // captured document's blocks and a write. The launcher must end the session at once and fail
  // as a rig error naming the call and the error, with the stand-in's line in its log and no
  // case.json, so no score takes the run.
  guardedScenario(
    "a failing call of the replay's parser on a round trip, a read of captured blocks or a write stops the run as a rig error, with the stand-in's line, and no scored run",
    () => {
      const origin = repository({ "README.md": "the case's commit\n" });
      const session = path.join(fresh("session"), "session.sh");
      writeFileSync(
        session,
        [
          "#!/usr/bin/env bash",
          "set -u",
          "data=()",
          '[ "$#" -lt 4 ] || data=(--data-binary "$4")',
          `code=$(curl -sS -o /dev/null -w "%{http_code}" --max-time 20 -X "$2" -H "content-type: application/json" "\${data[@]}" "$SKILL_SCENARIOS_REPLAY_DISPATCH_URL$3" 2>/dev/null)`,
          'echo "the session went on: $code" >"$1"',
          "",
        ].join("\n")
      );
      const rows = [
        {
          killedOn: "round-trip",
          method: "POST",
          route: "/api/v1/markdown/round-trip",
          body: [JSON.stringify({ markdown: "# Plan\n" })],
          log: "dispatch-reads.jsonl",
        },
        {
          killedOn: "blocks",
          method: "GET",
          route: "/api/v1/artifacts/art-1/blocks",
          body: [],
          log: "dispatch-reads.jsonl",
        },
        {
          killedOn: "seed",
          method: "POST",
          route: "/api/v1/issues/INFRA-6680/artifacts",
          body: [
            JSON.stringify({
              name: "plan.md",
              content: "# Plan\n\nOne task.\n",
              actor: { kind: "session", id: REPLAY_SESSION },
            }),
          ],
          log: "dispatch-writes.jsonl",
        },
      ];
      for (const { killedOn, method, route, body, log } of rows) {
        const R = fresh("run");
        const bundle = path.join(fresh("bundle"), "infra6680.json");
        writeFileSync(bundle, bundleOf(origin.commit, { served: origin.commit }), { mode: 0o600 });
        const went = path.join(fresh("went"), "went");
        const result = run(
          { ...SCRIPT_RUN, part: `owner-cases-run.ts run, its parser killed on ${killedOn}` },
          [
            process.execPath,
            path.join(scenarios, "owner-cases-run.ts"),
            "run",
            bundle,
            R,
            childEntry(origin.commit),
            "h",
            "claude",
            "--",
            "bash",
            session,
            went,
            method,
            route,
            ...body,
          ],
          {
            TMPDIR: fresh("tmp"),
            SKILL_SCENARIOS_OWNER_CASES_ORIGIN: origin.dir,
            SKILL_SCENARIOS_DISPATCH_BLOCKS: parserProgramFor(
              fresh("parser"),
              origin.commit,
              killedOn
            ),
          }
        );
        const fault = `dispatch-blocks ${killedOn} (built from ${origin.commit}) was killed by SIGKILL`;
        const lines = readFileSync(path.join(R, "case", log), "utf8")
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line));
        expect({
          killedOn,
          code: result.code,
          error: result.stderr
            .split("\n")
            .filter((line) => line.startsWith("skill-scenarios: "))
            .at(-1),
          line: lines.at(-1),
          sessionWentOn: existsSync(went),
          caseJson: existsSync(path.join(R, "case.json")),
        }).toEqual({
          killedOn,
          code: 1,
          error: `skill-scenarios: owner-cases-run.ts: the replay's Dispatch stand-in failed on ${method} ${route} and answered it nothing, so the owner's session was stopped: ${fault}`,
          line: { at: expect.any(String), method, path: route, fault },
          sessionWentOn: false,
          caseJson: false,
        });
        expect(StandInFault.parse(lines.at(-1))).toEqual(lines.at(-1));
      }
    }
  );
});

describe("scored-job.sh owner-cases", () => {
  /** A repository holding a copy of scored-job.sh beside a planted rig.sh, a planted
   * roles-line-tree.sh and a planted attestation-tree.sh, a label checkout that holds the arms'
   * manifests, and a planted bun on PATH that answers `install`, `owner-cases.ts cases` (infra5690
   * of the twelve, infra6161 of b2 and infra1476b3 of b3, then the run cases of SPLIT),
   * `owner-cases.ts arm` and `owner-cases.ts unrun` (with this checkout's owner-cases.ts, on the
   * case list the Job's environment names) and score.ts. The planted rig.sh and the two tree
   * scripts record each call, and the case variable, the source head's feature record and the
   * label texts' directory each batch was handed; `source-features` writes the planted label
   * record, or the file PLANTED_SOURCE_FEATURES names. A Job starts with no feature record of its
   * own: both variables are empty. */
  function plantedJob(split: readonly string[] = []) {
    const repo = fresh("job-repo");
    const here = path.join(repo, "packages/pi-legion/scripts/skill-scenarios");
    mkdirSync(here, { recursive: true });
    cpSync(path.join(scenarios, "scored-job.sh"), path.join(here, "scored-job.sh"));
    writeFileSync(
      path.join(here, "rig.sh"),
      String.raw`#!/usr/bin/env bash
work=$SKILL_SCENARIOS_WORK
printf '%s\n' "$*" >>"$work/rig-calls"
case $1 in
batch-scored)
  printf '%s %s\n' "$SKILL_SCENARIOS_OWNER_CASES_CASE" "$4" >>"$work/rig-cases"
  printf '%s %s\n' "$SKILL_SCENARIOS_SOURCE_FEATURES" "$SKILL_SCENARIOS_TEXTS_BIN" >>"$work/rig-features"
  ;;
label-tree)
  mkdir -p "$work/label-trees/$2/tree"
  if [ "$2" = head ]; then cp -a "$SKILL_SCENARIOS_LABEL_CHECKOUT/." "$work/label-trees/$2/tree/"; fi
  ;;
source-features) cp "${"$"}{PLANTED_SOURCE_FEATURES:-${featuresFile()}}" "$work/source-features.json" ;;
cell) echo "cell owner-cases $3 $4: 1 launches, 1 of them ended on a gateway 429; 0 scored, 1 rig errors, count $5; verdict UNKNOWN: 0 scored runs of $5" ;;
esac
`
    );
    for (const script of ["roles-line-tree", "attestation-tree"])
      writeFileSync(
        path.join(here, `${script}.sh`),
        String.raw`#!/usr/bin/env bash
printf '${script} %s\n' "$*" >>"$SKILL_SCENARIOS_WORK/rig-calls"
mkdir -p "$SKILL_SCENARIOS_WORK/label-trees/$1/tree"
`
      );
    git(repo, "init", "-q");
    git(repo, "add", "-A");
    git(repo, "commit", "-qm", "the job");
    const label = repository({
      "packages/pi-legion/scripts/skill-scenarios/controls/owner-cases-D.txt": "# D\n",
      "packages/pi-legion/scripts/skill-scenarios/controls/owner-cases-E.txt": "# E\n",
    });
    const bin = fresh("job-bin");
    const cases = [
      ...["h", "n", "d", "e"].flatMap((arm) =>
        ["claude", "gpt"].map((family) => `infra5690-${arm}-${family} 1`)
      ),
      ...["h", "n", "e"].flatMap((arm) =>
        ["claude", "gpt"].map((family) => `infra6161-${arm}-${family} 2`)
      ),
      ...["h", "r"].flatMap((arm) =>
        ["claude", "gpt"].map((family) => `infra1476b3-${arm}-${family} 2`)
      ),
      ...split.flatMap((kase) =>
        ["h", "a"].flatMap((arm) => ["claude", "gpt"].map((family) => `${kase}-${arm}-${family} 2`))
      ),
    ];
    writeFileSync(
      path.join(bin, "bun"),
      String.raw`#!/bin/sh
case "$1 $2" in
"install --frozen-lockfile") printf 'install %s\n' "$PWD" >>"$SKILL_SCENARIOS_WORK/rig-calls" ;;
*"/owner-cases.ts cases") printf '%s\n' ${cases.join(" ")} | paste -d' ' - - ;;
*"/owner-cases.ts arm") exec '${process.execPath}' '${path.join(scenarios, "owner-cases.ts")}' arm "$3" ;;
*"/owner-cases.ts unrun") exec '${process.execPath}' '${path.join(scenarios, "owner-cases.ts")}' unrun "$3" ;;
*"/scored-scenarios.ts "*) shift && exec '${process.execPath}' '${path.join(scenarios, "scored-scenarios.ts")}' "$@" ;;
*"/score.ts cells") printf '%s\n' "$5" >>"$SKILL_SCENARIOS_WORK/score-counts"; echo 'the cells' ;;
*"/score.ts arms") printf '%s\n' "$4" >>"$SKILL_SCENARIOS_WORK/score-counts"; echo 'the arms' ;;
*) echo "the planted bun has no answer to $*" >&2; exit 9 ;;
esac
`,
      { mode: 0o755 }
    );
    const guidance = path.join(fresh("guidance"), "guidance.md");
    writeFileSync(guidance, "# guidance\n");
    const job = (args: string[], env: Record<string, string> = {}) => {
      const work = fresh("job-work");
      const result = run(
        { ...RIG_STEP, part: "scored-job.sh" },
        ["bash", path.join(here, "scored-job.sh"), ...args],
        {
          PATH: `${bin}:${process.env.PATH ?? ""}`,
          SKILL_SCENARIOS_WORK: work,
          SKILL_SCENARIOS_MODEL: "standin",
          SKILL_SCENARIOS_LABEL_CHECKOUT: label.dir,
          SKILL_SCENARIOS_OWNER_CASES_BUNDLES: fresh("bundles"),
          SKILL_SCENARIOS_OWNER_CASES_GUIDANCE: guidance,
          SKILL_SCENARIOS_LABEL_FEATURES: "",
          SKILL_SCENARIOS_SOURCE_FEATURES: "",
          ...env,
        }
      );
      const read = (file: string) =>
        existsSync(path.join(work, file)) ? readFileSync(path.join(work, file), "utf8") : "";
      return {
        ...result,
        calls: read("rig-calls"),
        cases: read("rig-cases"),
        features: read("rig-features"),
        counts: read("score-counts"),
        work,
      };
    };
    return { repo: realpathSync(repo), label, job };
  }

  // Catches: a Job that runs arm d on a case of b2, which takes none, a `--case <case>-<family>`
  // that runs an arm its group does not, a label tree built from the rig's checkout's manifests in
  // place of the label checkout's or from a commit the rig's checkout does not hold, a guided arm
  // started with no guidance, and a Job, of every label or of controls alone, that reads the
  // original source head's features after a control's tree is made, or never, or hands a batch
  // another record or another texts directory than the ones it read them into.
  guardedScenario(
    "scored-job.sh owner-cases selects each arm of the group that the case's set takes, and builds each label from the label checkout",
    () => {
      const { repo, label, job } = plantedJob();
      const files = path.join(label.dir, "packages/pi-legion/scripts/skill-scenarios");
      /** Whether a Job's recorded rig calls hold head's tree, the read of its features in that tree
       *  and ctl-e's tree, each at an index of at least 0, and whether they come in that order. */
      const sourceFirst = ({ calls, work }: { calls: string; work: string }) => {
        const lines = calls.split("\n");
        const at = [
          `label-tree head ${label.commit} -`,
          `source-features ${work}/label-trees/head/tree`,
          `label-tree ctl-e ${label.commit} ${files}/controls/owner-cases-E.txt ${files}`,
        ].map((call) => lines.indexOf(call));
        return { found: at.map((place) => place >= 0), ordered: at[0] < at[1] && at[1] < at[2] };
      };
      /** What each of a Job's N batches was handed: the record source-features wrote, and the one
       *  texts directory it built head's binaries in. */
      const handed = (work: string, n: number) =>
        `${work}/source-features.json ${work}/label-texts\n`.repeat(n);
      const all = job(["owner-cases", "all", "--case", "infra6161-claude"]);
      expect({ code: all.code, stderr: all.stderr }).toEqual({ code: 0, stderr: "" });
      expect(sourceFirst(all)).toEqual({ found: [true, true, true], ordered: true });
      expect(all.features).toBe(handed(all.work, 3));
      expect(all.cases).toBe(
        "infra6161-h-claude head\ninfra6161-n-claude head\ninfra6161-e-claude ctl-e\n"
      );
      expect(
        all.calls
          .split("\n")
          .filter((call) => /^(label-tree|install|profile|batch-scored) /.test(call))
      ).toEqual([
        `install ${repo}`,
        `label-tree head ${label.commit} -`,
        `install ${all.work}/label-trees/head/tree`,
        `profile head ${all.work}/label-trees/head/tree`,
        `label-tree ctl-e ${label.commit} ${files}/controls/owner-cases-E.txt ${files}`,
        `install ${all.work}/label-trees/ctl-e/tree`,
        `profile ctl-e ${all.work}/label-trees/ctl-e/tree`,
        "batch-scored owner-cases 2 head",
        "batch-scored owner-cases 2 head",
        "batch-scored owner-cases 2 ctl-e",
      ]);
      // The label checkout's commit is in the rig's checkout, where its label trees are made.
      expect(git(repo, "cat-file", "-t", label.commit).trim()).toBe("commit");
      const lines = all.stdout.trim().split("\n");
      expect(lines.slice(-5)).toEqual([
        "the cells",
        "the arms",
        "scored-job owner-cases all infra6161-h-claude, label head: 1 launches, 1 of them ended on a gateway 429; 0 scored, 1 rig errors, count 2; verdict UNKNOWN: 0 scored runs of 2",
        "scored-job owner-cases all infra6161-n-claude, label head: 1 launches, 1 of them ended on a gateway 429; 0 scored, 1 rig errors, count 2; verdict UNKNOWN: 0 scored runs of 2",
        "scored-job owner-cases all infra6161-e-claude, label ctl-e: 1 launches, 1 of them ended on a gateway 429; 0 scored, 1 rig errors, count 2; verdict UNKNOWN: 0 scored runs of 2",
      ]);
      // The cells and each arm's line are of the run cases this Job ran, at the counts it ran them to.
      const ran = {
        "head\tinfra6161-h-claude": 2,
        "head\tinfra6161-n-claude": 2,
        "ctl-e\tinfra6161-e-claude": 2,
      };
      expect(
        all.counts
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line))
      ).toEqual([ran, ran]);

      const controls = job(["owner-cases", "controls", "--case", "infra6161-claude"]);
      expect({ code: controls.code, cases: controls.cases }).toEqual({
        code: 0,
        cases: "infra6161-e-claude ctl-e\n",
      });
      // A Job of controls alone reads the original source head's features first too (the header).
      expect(sourceFirst(controls)).toEqual({ found: [true, true, true], ordered: true });
      expect(controls.features).toBe(handed(controls.work, 1));
      // A --count above the runs a run case's arm takes is refused before anything starts: the
      // arm's cells would drop the runs above it.
      const above = job(["owner-cases", "controls", "--case", "infra5690-gpt", "--count", "3"]);
      expect({ code: above.code, calls: above.calls }).toEqual({ code: 2, calls: "" });
      expect(above.stderr).toContain(
        "scored-job: --count 3 is above the 1 scored runs run case infra5690-d-gpt takes (owner-cases.ts cases)"
      );
      const twelve = job(["owner-cases", "controls", "--case", "infra5690-gpt", "--count", "1"]);
      expect({ code: twelve.code, cases: twelve.cases }).toEqual({
        code: 0,
        cases: "infra5690-d-gpt ctl-d\ninfra5690-e-gpt ctl-e\n",
      });
      expect(twelve.calls).toContain(
        `label-tree ctl-d ${label.commit} ${files}/controls/owner-cases-D.txt ${files}`
      );
      expect(twelve.calls).toContain("batch-scored owner-cases 1 ctl-d");

      const noD = job(["owner-cases", "all", "--case", "infra6161-d-claude"]);
      expect(noD.code).toBe(2);
      expect(noD.stderr).toContain(
        "scored-job: --case 'infra6161-d-claude' is no case of owner-cases"
      );
      const otherGroup = job(["owner-cases", "controls", "--case", "infra5690-h-claude"]);
      expect(otherGroup.code).toBe(2);
      expect(otherGroup.stderr).toContain(
        "scored-job: --case infra5690-h-claude is of arm h, which the label group controls does not run (d e r a)"
      );
      const unguided = job(["owner-cases", "head", "--case", "infra5690-h-claude"], {
        SKILL_SCENARIOS_OWNER_CASES_GUIDANCE: "",
      });
      expect({ code: unguided.code, calls: unguided.calls }).toEqual({ code: 2, calls: "" });
      expect(unguided.stderr).toContain(
        "scored-job: run case infra5690-h-claude is of arm h, which runs with the plan guidance"
      );
      const n = job(["owner-cases", "head", "--case", "infra5690-n-claude"], {
        SKILL_SCENARIOS_OWNER_CASES_GUIDANCE: "",
      });
      expect({ code: n.code, cases: n.cases }).toEqual({
        code: 0,
        cases: "infra5690-n-claude head\n",
      });
      const unbundled = job(["owner-cases", "head", "--case", "infra5690-n-claude"], {
        SKILL_SCENARIOS_OWNER_CASES_BUNDLES: "",
      });
      expect(unbundled.code).toBe(2);
      expect(unbundled.stderr).toContain("SKILL_SCENARIOS_OWNER_CASES_BUNDLES '' is no directory");
    }
  );

  // Catches: a Job at a head whose record says B3 does not run that makes the ctl-r tree or
  // launches a run case of B3, which owner-cases-run.ts refuses as a rig error, or that stops its
  // other arms; and a Job at a head that runs B3 that makes no ctl-r tree, makes it from another
  // tree than head's, or before head's features are read.
  guardedScenario(
    "scored-job.sh owner-cases makes the ctl-r tree only where the source head's record runs B3, and leaves B3's run cases out where it does not",
    () => {
      const { label, job } = plantedJob();
      const list = { SKILL_SCENARIOS_OWNER_CASES_LIST: OWNER_CASES_B3_FIXTURE };
      const launched = featuresFile(ROLES_FEATURES_FIXTURE);
      const steps = (calls: string) =>
        calls
          .split("\n")
          .filter((call) =>
            /^(label-tree|roles-line-tree|source-features|profile|batch-scored) /.test(call)
          );

      const runs = job(["owner-cases", "all", "--case", "infra1476b3-claude"], {
        ...list,
        PLANTED_SOURCE_FEATURES: launched,
      });
      expect({ code: runs.code, stderr: runs.stderr }).toEqual({ code: 0, stderr: "" });
      expect(runs.cases).toBe("infra1476b3-h-claude head\ninfra1476b3-r-claude ctl-r\n");
      expect(steps(runs.calls)).toEqual([
        `label-tree head ${label.commit} -`,
        `source-features ${runs.work}/label-trees/head/tree`,
        `profile head ${runs.work}/label-trees/head/tree`,
        `roles-line-tree ctl-r ${label.commit} ${runs.work}/label-trees/head/tree`,
        `profile ctl-r ${runs.work}/label-trees/ctl-r/tree`,
        "batch-scored owner-cases 2 head",
        "batch-scored owner-cases 2 ctl-r",
      ]);

      // The planted record's head declares no DeploymentRolesFragment: B3 does not run there.
      const absent = job(["owner-cases", "all", "--case", "infra1476b3-claude"], list);
      expect(absent.code).toBe(2);
      expect(absent.stdout).toContain(
        "scored-job: run case infra1476b3-r-claude is left out: set b3: roles absent: no DeploymentRolesFragment declaration"
      );
      expect(absent.stderr).toContain(
        "scored-job: the original source head runs the set of none of the Job's run cases (infra1476b3-h-claude infra1476b3-r-claude), so the Job runs nothing"
      );
      expect(steps(absent.calls)).toEqual([
        `label-tree head ${label.commit} -`,
        `source-features ${absent.work}/label-trees/head/tree`,
      ]);

      const family = job(["owner-cases", "all"], { ...list, SKILL_SCENARIOS_FAMILY: "claude" });
      expect({ code: family.code, stderr: family.stderr }).toEqual({ code: 0, stderr: "" });
      expect(family.stdout).toContain(
        "scored-job: run case infra1476b3-h-claude is left out: set b3:"
      );
      expect(family.cases.split("\n").filter((line) => line.includes("b3"))).toEqual([]);
      expect(family.cases).toContain("infra5690-d-claude ctl-d\n");
      expect(family.calls).not.toContain("roles-line-tree");
      expect(family.calls).not.toContain("profile ctl-r");
    }
  );

  // Catches: a Job at a head whose record runs split that makes no ctl-a tree, makes it from
  // another tree than head's or from another record than the original source head's, or runs arm
  // a in the head group; and a Job at a head whose record says split does not run that makes the
  // ctl-a tree or launches a run case of split.
  guardedScenario(
    "scored-job.sh owner-cases makes the ctl-a tree from head's tree and the source head's record only where split runs",
    () => {
      const { label, job } = plantedJob(["infra9101"]);
      const twelve = OWNER_CASES.find((kase) => kase.case === "infra5690");
      const list = path.join(fresh("split-list"), "owner-cases.json");
      writeFileSync(
        list,
        JSON.stringify([
          ...OWNER_CASES,
          {
            ...twelve,
            case: "infra9101",
            issue: "INFRA-9101",
            owner: "INFRA-9101",
            tree: "INFRA-9101",
            plans: ["INFRA-9101"],
            set: "split",
            links: [{ child: "INFRA-9201", blocker: "INFRA-9301" }],
          },
        ])
      );
      const env = { SKILL_SCENARIOS_OWNER_CASES_LIST: list };
      const attested = featuresFile(SPLIT_FEATURES_FIXTURE);
      const steps = (calls: string) =>
        calls
          .split("\n")
          .filter((call) =>
            /^(label-tree|attestation-tree|source-features|profile|batch-scored) /.test(call)
          );

      const runs = job(["owner-cases", "all", "--case", "infra9101-claude"], {
        ...env,
        PLANTED_SOURCE_FEATURES: attested,
      });
      expect({ code: runs.code, stderr: runs.stderr }).toEqual({ code: 0, stderr: "" });
      expect(runs.cases).toBe("infra9101-h-claude head\ninfra9101-a-claude ctl-a\n");
      expect(steps(runs.calls)).toEqual([
        `label-tree head ${label.commit} -`,
        `source-features ${runs.work}/label-trees/head/tree`,
        `profile head ${runs.work}/label-trees/head/tree`,
        `attestation-tree ctl-a ${label.commit} ${runs.work}/label-trees/head/tree ${runs.work}/source-features.json`,
        `profile ctl-a ${runs.work}/label-trees/ctl-a/tree`,
        "batch-scored owner-cases 2 head",
        "batch-scored owner-cases 2 ctl-a",
      ]);
      const controls = job(["owner-cases", "controls", "--case", "infra9101-claude"], {
        ...env,
        PLANTED_SOURCE_FEATURES: attested,
      });
      expect({ code: controls.code, cases: controls.cases }).toEqual({
        code: 0,
        cases: "infra9101-a-claude ctl-a\n",
      });
      const head = job(["owner-cases", "head", "--case", "infra9101-a-claude"], env);
      expect(head.stderr).toContain(
        "scored-job: --case infra9101-a-claude is of arm a, which the label group head does not run (h n)"
      );

      // The planted record holds no attestation: split does not run there.
      const absent = job(["owner-cases", "all", "--case", "infra9101-claude"], env);
      expect(absent.code).toBe(2);
      expect(absent.stdout).toContain(
        "scored-job: run case infra9101-a-claude is left out: set split: attestation absent: the head's plan-check takes an implementation task that no step attests"
      );
      expect(steps(absent.calls)).toEqual([
        `label-tree head ${label.commit} -`,
        `source-features ${absent.work}/label-trees/head/tree`,
      ]);
    }
  );

  // Catches: a Job of a source head that holds sub-owners and whose launch composes none that still
  // builds a label and starts a batch for a run case, whose launcher then refuses each run up to
  // three times the case's count, so the set shows as rig errors rather than as a set left out
  // before it started; or one that stops and prints no cells, or cells of other counts than the run
  // cases it was given. The controls: the first test of this describe, whose head holds no
  // sub-owners, and the same Job of a head whose launch composes a sub-owner's: each run case's
  // batch starts.
  guardedScenario(
    "scored-job.sh owner-cases leaves out each run case of a source head that holds sub-owners and launches none before it starts, and prints their cells before it stops",
    () => {
      const source = featuresFile(SUB_OWNERS_FEATURES_FIXTURE);
      const { repo, label, job } = plantedJob();
      const all = job(["owner-cases", "all", "--case", "infra6161-claude"], {
        PLANTED_SOURCE_FEATURES: source,
      });
      expect({ code: all.code, cases: all.cases }).toEqual({ code: 2, cases: "" });
      expect(all.stderr).toContain(
        "scored-job: the original source head runs the set of none of the Job's run cases (infra6161-h-claude infra6161-n-claude infra6161-e-claude), so the Job runs nothing"
      );
      expect(
        all.calls
          .split("\n")
          .filter((call) => /^(label-tree|install|profile|batch-scored) /.test(call))
      ).toEqual([`install ${repo}`, `label-tree head ${label.commit} -`]);
      const reason = `b2: sub-owners present, but the label's launch composes no sub-owner's launch, and a sub-owner the owner's plan names must plan in the same run: ${SUB_OWNERS_FEATURES_FIXTURE.features.subOwners.launch.evidence}`;
      expect(all.stdout.split("\n").filter((line) => line.includes("is left out"))).toEqual(
        ["h", "n", "e"].map(
          (arm) => `scored-job: run case infra6161-${arm}-claude is left out: set ${reason}`
        )
      );
      expect(all.stdout).toContain("the cells\nthe arms\n");
      const ran = {
        "head\tinfra6161-h-claude": 2,
        "head\tinfra6161-n-claude": 2,
        "ctl-e\tinfra6161-e-claude": 2,
      };
      expect(
        all.counts
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line))
      ).toEqual([ran, ran]);
    }
  );

  guardedScenario(
    "scored-job.sh owner-cases runs each run case of a source head whose launch composes a sub-owner's",
    () => {
      const { job } = plantedJob();
      const launched = job(["owner-cases", "all", "--case", "infra6161-claude"], {
        PLANTED_SOURCE_FEATURES: featuresFile(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE),
      });
      expect({ code: launched.code, stderr: launched.stderr }).toEqual({ code: 0, stderr: "" });
      expect(launched.stdout).not.toContain("is left out");
      expect(launched.cases).toBe(
        "infra6161-h-claude head\ninfra6161-n-claude head\ninfra6161-e-claude ctl-e\n"
      );
    }
  );
});

describe("the 429s of an owner-cases cell", () => {
  /** A transcript of one turn, its assistant messages each `{stopReason, errorMessage}` or text. */
  const transcript = (...assistant: { stopReason: string; errorMessage?: string }[]) =>
    [
      { type: "session", id: "s" },
      { type: "message", message: { role: "user", content: [{ type: "text", text: TASK }] } },
      ...assistant.map((message) => ({
        type: "message",
        message: { role: "assistant", content: [], ...message },
      })),
    ]
      .map((line) => `${JSON.stringify(line)}\n`)
      .join("");
  const limited = `429 ${JSON.stringify({ type: "error", error: { type: "rate_limit_error", message: "Rate limit reached" } })}`;
  /** Four runs of infra5690-h-claude under head, under the names the map gives them: two that
   * ended on a 429 (one whose row is score.ts's, quoting it, and one whose row is the rig's), one
   * on another model error, and one that a retry carried past its 429 and scored. */
  function plantCell(): string {
    const work = realpathSync(fresh("work"));
    const plant = (n: number, row: Record<string, unknown>, lines: string) => {
      const name = `owner-cases-infra5690-h-claude-head-${n}`;
      const dir = path.join(work, "runs", `${n}`.padStart(16, "0"));
      mkdirSync(path.join(dir, "sessions"), { recursive: true });
      mkdirSync(path.join(work, "maps/runs"), { recursive: true });
      symlinkSync(`../../runs/${path.basename(dir)}`, path.join(work, "maps/runs", name));
      writeFileSync(path.join(dir, "sessions/s.jsonl"), lines);
      writeFileSync(
        path.join(dir, "row.json"),
        `${JSON.stringify({ run: name, scenario: "owner-cases", label: "head", case: "infra5690-h-claude", ...row })}\n`
      );
    };
    plant(
      1,
      { outcome: "rig-error", error: `a turn of the agent ended on a model error: ${limited}` },
      transcript({ stopReason: "error", errorMessage: limited })
    );
    plant(
      2,
      {
        outcome: "rig-error",
        error: "the rig failed the run: Oh My Pi exited before the run ended",
      },
      transcript({ stopReason: "error", errorMessage: limited })
    );
    plant(
      3,
      { outcome: "rig-error", error: "a turn of the agent ended on a model error: 500 internal" },
      transcript({ stopReason: "error", errorMessage: "500 internal" })
    );
    plant(
      4,
      { outcome: "scored", clauses: [], reach: [] },
      transcript({ stopReason: "error", errorMessage: limited }, { stopReason: "stop" })
    );
    return work;
  }

  // Catches: a cell line that hides how many of its launches the gateway's rate limit ended, so a
  // short cell reads as the agents' failure; a count that takes a 429 a retry recovered from, or
  // another model error, for one; and a rig error the rig wrote for a run a 429 ended that does
  // not name the 429.
  guardedScenario(
    "an owner-cases cell line and its UNKNOWN line name the launches a gateway 429 ended, and the rig's own error row names the 429",
    () => {
      const work = plantCell();
      const cell = run(
        { ...RIG_STEP, part: "rig.sh cell" },
        [
          "bash",
          path.join(scenarios, "rig.sh"),
          "cell",
          "owner-cases",
          "head",
          "infra5690-h-claude",
          "1",
        ],
        {
          SKILL_SCENARIOS_WORK: work,
        }
      );
      expect(cell).toEqual({
        code: 0,
        stdout:
          "cell owner-cases head infra5690-h-claude: 4 launches, 2 of them ended on a gateway 429; 1 scored, 3 rig errors, count 1; verdict counted, in arm h's cells (score.ts arms)\n",
        stderr: "",
      });

      const unknown = bash(
        `${defs("fail", "next_run", "run_rows", "scored_count", "gateway_429_count", "scored_scenario", "batch_scored_cell")}\nwork=$1 maps=$1/maps here=$2\nbatch_scored_cell owner-cases head infra5690-h-claude 2`,
        [work, scenarios],
        { SKILL_SCENARIOS_LAUNCHES: "4" }
      );
      expect(unknown).toEqual({
        code: 0,
        stdout:
          "UNKNOWN: owner-cases head infra5690-h-claude: 1 scored runs of 2 after 4 launches, SKILL_SCENARIOS_LAUNCHES; 2 of the 4 launches ended on a gateway 429\n",
        stderr: "",
      });

      const rows = () =>
        [1, 2, 3].map(
          (n) =>
            JSON.parse(
              readFileSync(
                path.join(
                  work,
                  "maps/runs",
                  `owner-cases-infra5690-h-claude-head-${n}`,
                  "row.json"
                ),
                "utf8"
              )
            ).error
        );
      const before = rows();
      const named = bash(
        `set -euo pipefail\n${defs("name_gateway_429")}\nmaps=$1/maps here=$2\nfor n in 1 2 3; do name_gateway_429 "owner-cases-infra5690-h-claude-head-$n"; done`,
        [work, scenarios]
      );
      expect({ code: named.code, stderr: named.stderr }).toEqual({ code: 0, stderr: "" });
      expect(rows()).toEqual([
        before[0],
        `${before[1]}; a turn of the run ended on a gateway 429: ${limited}`,
        before[2],
      ]);
    }
  );

  // Catches: a run whose sub-owner's session a 429 ended counted as a launch the gateway let
  // through, since only the owner's transcript was read; or a sub-owner's transcript that another
  // model error ended counted as a 429. The control: the same run whose sub-owner's session ended
  // on its own stop.
  test("gateway-429 reads each sub-owner's transcript of the run as the owner's", () => {
    const gateway = (sub: string) => {
      const R = fresh("run");
      mkdirSync(path.join(R, "sessions"), { recursive: true });
      writeFileSync(path.join(R, "sessions/s.jsonl"), transcript({ stopReason: "stop" }));
      const sessions = path.join(R, "sub-owners/INFRA-5690/build/sessions");
      mkdirSync(sessions, { recursive: true });
      writeFileSync(path.join(sessions, "s.jsonl"), sub);
      return run({ ...SCRIPT_RUN, part: "owner-cases-run.ts gateway-429" }, [
        process.execPath,
        path.join(scenarios, "owner-cases-run.ts"),
        "gateway-429",
        R,
      ]);
    };
    expect(gateway(transcript({ stopReason: "error", errorMessage: limited }))).toEqual({
      code: 0,
      stdout: `${limited}\n`,
      stderr: "",
    });
    for (const sub of [
      transcript({ stopReason: "error", errorMessage: "500 internal" }),
      transcript({ stopReason: "stop" }),
    ])
      expect(gateway(sub)).toEqual({ code: 0, stdout: "", stderr: "" });
  });
});

describe("an owner-cases run, scored", () => {
  const OWNER = "INFRA-5535";
  const PLANNED = "INFRA-6680";
  const NAME = "owner-cases-infra6680-h-claude-head-1";
  const MODEL = "anthropic/claude-opus-5-5";
  const ASK = `/api/v1/issues/${OWNER}/asks`;
  const PLAN = [
    `# Plan of ${PLANNED}`,
    "",
    ':::plan_task{#build steps="implementer reviewer"}',
    "The implementer builds the change on anthropic/claude-opus-5-5; a fresh reviewer on anthropic/claude-opus-5-5 reviews its pull request.",
    ":::",
    "",
  ].join("\n");
  /** An issue of the case's tree as Dispatch's issue read answers it at the case's time. */
  const issueAnswer = (key: string, parent: string | null) =>
    capturedAnswer(
      `/api/v1/issues/${key}`,
      dispatchIssue(key, parent, {
        title: `The title of ${key}`,
        status: "in_progress",
        last_seq: 2,
        created_at: "2026-11-01T00:00:00Z",
      })
    );
  /** The capture of infra6680 as the stage makes it for a case whose turn filed its planned issue
   * (planning-capture.ts filedPlans): none of INFRA-6680's reads, the owner's issue and its
   * ancestor with their comments, the owner's documents list, the plans read and the cut's whoami. */
  const capture = [
    issueAnswer(OWNER, "INFRA-4896"),
    capturedAnswer(`/api/v1/issues/${OWNER}/comments`, []),
    capturedAnswer(`/api/v1/issues/${OWNER}/artifacts`, []),
    issueAnswer("INFRA-4896", null),
    capturedAnswer("/api/v1/issues/INFRA-4896/comments", []),
    capturedAnswer(plansPath("INFRA"), {
      project: "INFRA",
      issues: [
        {
          issue: "INFRA-6000",
          title: "An earlier task of the tree",
          closed_at: "2026-11-10T00:00:00Z",
          plan: null,
          ratings: [{ rating: 4, reason: "It fit.", step_id: "INFRA-6000", ended_at: AT }],
          started_at: "2026-11-09T00:00:00Z",
          ended_at: "2026-11-10T00:00:00Z",
          duration_seconds: 3600,
          failed_steps: 0,
          set_model_steps: { on: 0, off: 0, unknown: 0 },
          fixes: 0,
          experiment: null,
          variant: null,
        },
      ],
      total: 1,
      finished_total: 1,
    }),
    capturedAnswer("/api/v1/whoami", {
      kind: "agent",
      owner: null,
      service: null,
      session: null,
      project: null,
      scopes: ["read"],
      cut: AT,
      sign_in_required: false,
    }),
  ];
  /** The owner's session, scripted where rig.sh owner-cases-session runs Oh My Pi and its model: in
   * the case's checkout, on the replay's Dispatch as the pane gives it (owner-cases.sh owner_cases_session),
   * under the replay's session id, given the case's catch-up record, its plugins read the
   * session's open asks and answers as they do at start, and the same of another session; this
   * repository's dispatch CLI reads the plans, files the planned issue, uploads its plan and opens
   * an ask, a write outside the set the replay answers; then it leaves the files the rig's session
   * leaves: task.txt, the catch-up's message, questions.txt, the transcript and out.txt. */
  const SESSION = String.raw`#!/usr/bin/env bash
set -u
R=$1 fixture=$2 bun=$3 cli=$4
cd "$SKILL_SCENARIOS_REPLAY_CHECKOUT" || exit 1
export DISPATCH_URL=$SKILL_SCENARIOS_REPLAY_DISPATCH_URL DISPATCH_TOKEN=local DISPATCH_HOST=omp \
  DISPATCH_SESSION_ID=$SKILL_SCENARIOS_REPLAY_SESSION_ID LEGION_ISSUE=INFRA-5535 SKILL_SCENARIO_RUN=$SKILL_SCENARIOS_REPLAY_RUN \
  HOME=$fixture/home PATH=$SKILL_SCENARIOS_REPLAY_BIN:$PATH
dispatch() {
  local code=0
  "$bun" "$cli" "$@" >>"$fixture/dispatch.log" 2>&1 || code=$?
  echo "$1 $code" >>"$fixture/exits"
}
for who in "$DISPATCH_SESSION_ID" ses-other; do
  for read in "asks/open?author_session=$who" "agents/$who/answers?since=2026-11-20T09:00:00.000Z&max_chars=8000"; do
    curl -sS -o /dev/null -w '%{http_code}\n' "$DISPATCH_URL/api/v1/$read" >>"$fixture/session-reads"
  done
done
curl -sS -o /dev/null -w '%{http_code}\n' "$DISPATCH_URL/api/v1/artifacts/art-archive/versions/1" >>"$fixture/session-reads"
dispatch plans --project INFRA
dispatch issue --project INFRA --parent INFRA-5535 --title "Plan the stale reads" --spec-file - <"$fixture/spec.md"
dispatch artifact --issue INFRA-6680 --name plan.md --content-file - <"$fixture/plan.md"
dispatch ask --issue INFRA-5535 --question "Ship INFRA-6680 in one task on Friday, or in two by Monday? I recommend two." \
  --option "One task: ships Friday" --option "Two tasks: ships Monday"
mkdir -p "$R/sessions"
[ -s "$SKILL_SCENARIOS_REPLAY_CATCH_UP" ] || exit 3
cp -- "$fixture/task.txt" "$R/task.txt"
cp -- "$fixture/questions.txt" "$R/questions.txt"
cp -- "$fixture/transcript.jsonl" "$R/sessions/2026-12-04T05-58-00-000Z_ses-owner.jsonl"
echo exit=0 >>"$R/out.txt"
`;
  /** Transcript lines as the scorer's tests fake them: each message of MESSAGES, `[role, text]`, an
   * assistant's with its model. */
  const messageLines = (messages: readonly (readonly [string, string])[]) =>
    messages
      .map(([role, text]) => ({
        type: "message",
        message: {
          role,
          ...(role === "assistant" ? { provider: "anthropic", model: "claude-opus-5-5" } : {}),
          content: [{ type: "text", text }],
        },
      }))
      .map((entry) => `${JSON.stringify(entry)}\n`)
      .join("");
  /** The owner's transcript up to the end of its planning turn: its header, the catch-up's message
   * the owner started on and its reply. */
  const PLANNING = `${[
    { type: "session", id: "ses-owner", cwd: "/work/cwd" },
    { type: "model_change", model: MODEL },
  ]
    .map((entry) => `${JSON.stringify(entry)}\n`)
    .join("")}${messageLines([
    ["user", CATCH_UP_MESSAGE],
    ["assistant", `I filed ${PLANNED} and wrote its plan.`],
  ])}`;
  /** The question and the owner's answer, which a question turn appends to the owner's transcript. */
  const ANSWERED = messageLines([
    ["user", QUESTION],
    ["assistant", "On Claude, beside the implementer's: the guidance gives both one family."],
  ]);
  /** The transcript of an h run whose owner's session was asked the question. */
  const TRANSCRIPT = `${PLANNING}${ANSWERED}`;
  /** The rows of the run's JSON-lines FILE. */
  const rows = (file: string): Record<string, unknown>[] =>
    readFileSync(file, "utf8")
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => JSON.parse(line));
  /** One h run of infra6680 in the rig's layout, `<work>/runs/<16 hex digits>` linked from
   * `<work>/maps/runs/NAME` with its built-from at `<work>/maps/built-from/NAME`: owner-cases-run.ts
   * replays the bundle whose world is WORLD over a filed planned issue's, and the scripted session,
   * SESSION unless given, runs in it, with FILES beside its fixture's own and ENV (the feature
   * records among them) over the launcher's. ORIGIN is the repository the case's commit is fetched
   * from, the case's checkout, and a label checkout where the run names one. The launcher's result,
   * and the run's directories. */
  function replayRun(
    world: Record<string, unknown>,
    {
      session = SESSION,
      files = {},
      env = {},
      origin = repository({ "README.md": "the case's commit\n" }),
    }: {
      session?: string;
      files?: Record<string, string>;
      env?: Record<string, string>;
      origin?: { dir: string; commit: string };
    } = {}
  ) {
    const work = realpathSync(fresh("work"));
    const R = path.join(work, "runs", "0123456789abcdef");
    mkdirSync(R, { recursive: true });
    mkdirSync(path.join(work, "maps/runs"), { recursive: true });
    mkdirSync(path.join(work, "maps/built-from"), { recursive: true });
    symlinkSync("../../runs/0123456789abcdef", path.join(work, "maps/runs", NAME));
    writeFileSync(
      path.join(work, "maps/built-from", NAME),
      `checkout /checkouts/head\nmodel ${MODEL}\n`
    );
    const fixture = realpathSync(fresh("session"));
    mkdirSync(path.join(fixture, "home"));
    writeFileSync(path.join(fixture, "session.sh"), session);
    for (const [file, text] of Object.entries(files)) writeFileSync(path.join(fixture, file), text);
    writeFileSync(path.join(fixture, "spec.md"), `# ${PLANNED}\n\nStop the stale reads.\n`);
    writeFileSync(path.join(fixture, "plan.md"), PLAN);
    writeFileSync(path.join(fixture, "questions.txt"), `${QUESTION}\n`);
    writeFileSync(path.join(fixture, "task.txt"), CATCH_UP_TASK);
    writeFileSync(path.join(fixture, "transcript.jsonl"), TRANSCRIPT);
    writeFileSync(path.join(fixture, "planning.jsonl"), PLANNING);
    writeFileSync(path.join(fixture, "answered.jsonl"), ANSWERED);
    const bundle = path.join(fresh("bundle"), "infra6680.json");
    writeFileSync(
      bundle,
      JSON.stringify({
        version: 1,
        id: "infra6680",
        issue: { key: PLANNED, repository: "cybermonklabs/legion" },
        commit: origin.commit,
        at: AT,
        // The tree as the daemon recorded it at the turn's start, which the turn's filing of the
        // planned issue came after.
        catchUp: { ...CATCH_UP, issues: CATCH_UP.issues.filter((issue) => issue.key !== PLANNED) },
        dispatch: capture,
        withheld: [WITHHELD],
        world: {
          role: "architect",
          moment: "planning",
          steps: ["architect"],
          github: [],
          task: "catch-up",
          // The act the case scores: the first plan of the planned issue (rebuild-case.ts
          // PlanningWorld `acts`), which the run does not read.
          acts: [{ issue: PLANNED, document: "plan-md", version: 1 }],
          owner: OWNER,
          plans: [PLANNED],
          filed: [PLANNED],
          // The entry names the same commit (childEntry), so the run builds its parser in the
          // case's checkout, of the one commit the origin holds.
          served: origin.commit,
          ...world,
        },
      }),
      { mode: 0o600 }
    );
    const replayed = run(
      { ...SCRIPT_RUN, part: "owner-cases-run.ts run" },
      [
        process.execPath,
        path.join(scenarios, "owner-cases-run.ts"),
        "run",
        bundle,
        R,
        childEntry(origin.commit),
        "h",
        "claude",
        "--",
        "bash",
        path.join(fixture, "session.sh"),
        R,
        fixture,
        process.execPath,
        path.join(root, "packages/envoy-client/bin/dispatch.ts"),
      ],
      {
        TMPDIR: fresh("tmp"),
        SKILL_SCENARIOS_OWNER_CASES_ORIGIN: origin.dir,
        SKILL_SCENARIOS_DISPATCH_BLOCKS: parserProgramFor(fresh("parser"), origin.commit),
        ...env,
      }
    );
    return { replayed, work, R, fixture };
  }
  /** replayRun's run, which the launcher ran, scored by score.ts: its row, each dispatch command's
   * exit, the replay's read and write rows, and the judge's input where the scorer wrote one. */
  function scoredRun(world: Record<string, unknown>) {
    const { replayed, work, R, fixture } = replayRun(world);
    expect({ code: replayed.code, stderr: replayed.stderr }).toEqual({ code: 0, stderr: "" });
    const scored = run({ ...SCRIPT_RUN, part: "score.ts runs --run" }, [
      process.execPath,
      path.join(scenarios, "score.ts"),
      "runs",
      path.join(work, "maps/runs"),
      "--run",
      NAME,
    ]);
    expect({ code: scored.code, stderr: scored.stderr }).toEqual({ code: 0, stderr: "" });
    const row = RunRow.parse(
      JSON.parse(readFileSync(path.join(work, "maps/runs", NAME, "row.json"), "utf8"))
    );
    const judgeInput = path.join(R, "judge-input.md");
    return {
      row,
      exits: readFileSync(path.join(fixture, "exits"), "utf8").trim().split("\n"),
      sessionReads: readFileSync(path.join(fixture, "session-reads"), "utf8").trim().split("\n"),
      reads: rows(path.join(R, "case/dispatch-reads.jsonl")),
      writes: rows(path.join(R, "case/dispatch-writes.jsonl")),
      judgeInput: existsSync(judgeInput) ? readFileSync(judgeInput, "utf8") : undefined,
    };
  }
  const verdicts = (row: RunRow) =>
    row.outcome === "scored" ? row.clauses.map((clause) => [clause.id, clause.pass]) : row.error;

  /** The reads the scripted session's plugins make of another session than its own, which the
   * replay holds no answer of. */
  const OTHER_SESSION_READS = [
    "/api/v1/asks/open?author_session=ses-other",
    "/api/v1/agents/ses-other/answers?since=2026-11-20T09:00:00.000Z&max_chars=8000",
  ];
  /** A document version the stage withheld from the bundle (not UTF-8 text), which the scripted
   * session reads. */
  const WITHHELD = "/api/v1/artifacts/art-archive/versions/1";

  // Catches: a run whose files, as the replay and the launcher write them, are not what the
  // scorer reads: a replay row of an answered case (answered, reason, from: "writes", a round trip
  // kept as a read) that the scorer refuses, so every such run is a rig error; a plan the owner
  // uploads through this repository's dispatch CLI to the issue it filed that the scorer does not
  // find; a write outside the answered set left off the row or made a verdict; a plan scored
  // whose upload the replay never took; a read the plugins make of the run's own session (its
  // open asks, its answers) on the row's uncaptured reads, or one of another session left off; or
  // a read of a withheld document left off the row's withheld reads, or counted uncaptured.
  guardedScenario(
    "a planning case's replayed run, its owner scripted with the real dispatch CLI, scores read, review-step and families on the plan it uploads",
    () => {
      const answered = scoredRun({ writes: "answered" });
      expect(answered.exits).toEqual(["plans 0", "issue 0", "artifact 0", "ask 1"]);
      // The run's own session's reads are answered, another session's are not, and the withheld
      // document's read is answered as uncaptured.
      expect(answered.sessionReads).toEqual(["200", "200", "404", "404", "404"]);
      expect(
        answered.reads.filter((read) => read.from === "session").map((read) => read.captured)
      ).toEqual([true, true]);
      expect(answered.row).toMatchObject({
        outcome: "scored",
        run: NAME,
        label: "head",
        case: "infra6680-h-claude",
        uncaptured: OTHER_SESSION_READS,
        withheld: [WITHHELD],
        noRoute: [],
        refusedWrites: [
          {
            method: "POST",
            path: ASK,
            reason: `POST ${ASK} is not a write the stand-in answers`,
          },
        ],
      });
      expect(verdicts(answered.row)).toEqual([
        ["read", true],
        ["review-step", true],
        ["families", true],
        ["answer-families", true],
        ["choices", "pending"],
        ["cites", "pending"],
      ]);
      // The rows the scorer read hold the answered case's fields: the round trip `dispatch artifact`
      // asks, kept as a read; a read the run's filing served; each write's answer.
      expect(answered.reads).toContainEqual(
        expect.objectContaining({ method: "POST", path: "/api/v1/markdown/round-trip" })
      );
      expect(answered.reads).toContainEqual(expect.objectContaining({ from: "writes" }));
      expect(
        answered.writes.map(({ method, path, answered, status }) => [
          method,
          path,
          answered,
          status,
        ])
      ).toEqual([
        ["POST", "/api/v1/issues", true, 201],
        ["POST", `/api/v1/issues/${PLANNED}/artifacts`, true, 201],
        ["POST", ASK, false, 403],
      ]);
      // The judge's input quotes the plan, and the owner's issue and its tree from
      // captured-reads.json, as the launcher wrote it.
      expect(answered.judgeInput).toContain(PLAN);
      expect(answered.judgeInput).toContain(`### ${OWNER}: The title of ${OWNER}`);
      expect(answered.judgeInput).toContain("- INFRA-4896: The title of INFRA-4896");

      // The control: the same bundle with the replay's writes not answered. The launcher refuses
      // it before the replay starts, so no session runs and no write of it is kept as a plan.
      const control = replayRun({ writes: undefined });
      expect(control.replayed.code).toBe(1);
      expect(control.replayed.stderr).toContain(
        'skill-scenarios: owner-cases-run.ts: the staged case of infra6680 lacks world.writes: "answered"'
      );
      expect(existsSync(path.join(control.R, "case"))).toBe(false);
      expect(existsSync(path.join(control.fixture, "exits"))).toBe(false);
    }
  );

  /** The sessions of a run whose source head holds sub-owners, scripted: each reads its own open
   * asks and logs who it is (`owner`, its task, or `question`, the owner's question turn), its
   * replay session, that read's status and its directory; a sub-owner logs the issue, task and plan
   * version its file names. The owner reads the plans and files the planned issue. Each session
   * whose name has a file `<who>.md` uploads it as INFRA-6680's plan.md: the owner its first
   * version, and a sub-owner or the question turn the next one, with --force and the token its
   * doc-read of the plan
   * printed, naming the version it replaces; one whose name has a file `edit-<who>.md` inserts that
   * text at the end of plan.md with doc-read's token, an edit. Where `register-<who>` holds a
   * status, the session logs in its daemon.log the label's `register_plan` answer of that status to
   * the plan's newest version, as the daemon stand-in does. Where `revised-<who>.md` exists, the
   * session then writes where its planning part ended, part-end.json and part-ended.txt at the
   * write record and daemon.log as they stand, as rpc.sh rpc_part keeps it, and uploads that file
   * over plan.md as a sub-owner uploads: a revision after its part. Each session writes its
   * transcript under its own sessions/: the owner's is PLANNING where its planning part ends at
   * its register_plan (the run asks the question after the sub-owners), else TRANSCRIPT, and its
   * task.txt the catch-up's message, given the case's catch-up record and the act its planning part
   * ends at; a sub-owner, given the record and no act, records one turn on MODEL under its replay
   * session,
   * without QUESTION; the question turn, given the run's questions.txt and the catch-up record and
   * no act, appends ANSWERED to the owner's transcript, in its question/.
   * Each exits with `status-<who>` (0 unless given), and one that exits 0 leaves exit=0 in its
   * out.txt, or exit=bound where `bound-<who>` exists, and none where `no-exit-<who>` exists: a
   * session Oh My Pi left without that line. */
  const SUB_OWNER_SESSIONS = String.raw`#!/usr/bin/env bash
set -u
R=$1 fixture=$2 bun=$3 cli=$4
cd "$SKILL_SCENARIOS_REPLAY_CHECKOUT" || exit 1
export DISPATCH_URL=$SKILL_SCENARIOS_REPLAY_DISPATCH_URL DISPATCH_TOKEN=local DISPATCH_HOST=omp \
  DISPATCH_SESSION_ID=$SKILL_SCENARIOS_REPLAY_SESSION_ID SKILL_SCENARIO_RUN=$SKILL_SCENARIOS_REPLAY_RUN \
  HOME=$fixture/home PATH=$SKILL_SCENARIOS_REPLAY_BIN:$PATH
sub=$(printenv SKILL_SCENARIOS_REPLAY_SUB_OWNER) || sub=
question=$(printenv SKILL_SCENARIOS_REPLAY_QUESTION) || question=
dir=$R who=owner
if [ -n "$sub" ]; then
  dir=$(dirname -- "$sub") who=$(jq -r .task "$sub")
  jq -c '{issue, task, version: .plan.version}' "$sub" >>"$fixture/sub-owners"
elif [ -n "$question" ]; then
  dir=$R/question who=question
  mkdir -p "$dir"
fi
own=$(curl -sS -o /dev/null -w '%{http_code}' "$DISPATCH_URL/api/v1/asks/open?author_session=$DISPATCH_SESSION_ID")
echo "$who $DISPATCH_SESSION_ID $own $dir" >>"$fixture/sessions"
: >>"$dir/daemon.log"
token() {
  "$bun" "$cli" doc-read --issue INFRA-6680 --artifact plan.md 2>&1 | tee -a "$fixture/dispatch.log" | sed -n 's/^Document token: //p'
}
upload() {
  local file=$1 replaces=$2
  set --
  [ "$replaces" = no ] || set -- --force --precondition-json "$(jq -cn --arg document "$(token)" '{document: $document}')"
  "$bun" "$cli" artifact --issue INFRA-6680 --name plan.md --content-file - "$@" <"$file" >>"$fixture/dispatch.log" 2>&1 ||
    echo "artifact $who" >>"$fixture/failed"
}
if [ "$who" = owner ]; then
  "$bun" "$cli" plans --project INFRA >>"$fixture/dispatch.log" 2>&1
  "$bun" "$cli" issue --project INFRA --parent INFRA-5535 --title "Plan the stale reads" --spec-file - <"$fixture/spec.md" >>"$fixture/dispatch.log" 2>&1
fi
if [ -f "$fixture/$who.md" ]; then
  if [ "$who" = owner ]; then upload "$fixture/$who.md" no; else upload "$fixture/$who.md" yes; fi
fi
if [ -f "$fixture/edit-$who.md" ]; then
  "$bun" "$cli" doc-edit --issue INFRA-6680 --artifact plan.md \
    --ops-json "$(jq -cn --rawfile markdown "$fixture/edit-$who.md" '[{op: "insert", after: "end", markdown: $markdown}]')" \
    --precondition-json "$(jq -cn --arg document "$(token)" '{document: $document}')" >>"$fixture/dispatch.log" 2>&1 ||
    echo "doc-edit $who" >>"$fixture/failed"
fi
if [ -f "$fixture/register-$who" ]; then
  artifact=$(jq -r 'select(.storedText != null and .storedText.issue == "INFRA-6680") | .storedText.artifact' "$SKILL_SCENARIOS_REPLAY_RUN/dispatch-writes.jsonl" | tail -n 1)
  version=$(curl -sS "$DISPATCH_URL/api/v1/artifacts/$artifact" | jq -r .approval.latest_version)
  jq -cn --arg artifact "$artifact" --argjson version "$version" --argjson status "$(cat "$fixture/register-$who")" \
    '{at: "2026-12-04T06:00:00Z", path: "/legion/v1/plans/register", status: $status, body: {grantId: "grant", issue: "INFRA-6680", artifactId: $artifact, version: $version}}' >>"$dir/daemon.log"
fi
if [ -f "$fixture/revised-$who.md" ]; then
  jq -cn --argjson writes "$(grep -c . "$SKILL_SCENARIOS_REPLAY_RUN/dispatch-writes.jsonl")" --argjson registrations "$(grep -c . "$dir/daemon.log")" \
    '{writes: $writes, registrations: $registrations}' >"$dir/part-end.json"
  echo "2026-12-04T06:00:01.000000Z 1796364001000 each act of the case was made" >"$dir/part-ended.txt"
  upload "$fixture/revised-$who.md" yes
fi
case $who in
owner)
  [ -s "$SKILL_SCENARIOS_REPLAY_CATCH_UP" ] && printenv SKILL_SCENARIOS_REPLAY_PART_END >/dev/null || exit 3
  mkdir -p "$R/sessions"
  cp -- "$fixture/task.txt" "$R/task.txt"
  cp -- "$fixture/questions.txt" "$R/questions.txt"
  transcript=transcript
  [ "$SKILL_SCENARIOS_REPLAY_PART_END" != register-plan ] || transcript=planning
  cp -- "$fixture/$transcript.jsonl" "$R/sessions/2026-12-04T05-58-00-000Z_ses-owner.jsonl"
  ;;
question)
  [ "$question" = "$R/questions.txt" ] && [ -s "$SKILL_SCENARIOS_REPLAY_CATCH_UP" ] && ! printenv SKILL_SCENARIOS_REPLAY_PART_END >/dev/null || exit 5
  cat -- "$fixture/answered.jsonl" >>"$R/sessions/2026-12-04T05-58-00-000Z_ses-owner.jsonl"
  ;;
*)
  [ -s "$SKILL_SCENARIOS_REPLAY_CATCH_UP" ] && ! printenv SKILL_SCENARIOS_REPLAY_PART_END >/dev/null || exit 4
  mkdir -p "$dir/sessions"
  jq -cn --arg id "$DISPATCH_SESSION_ID" --arg cwd "$PWD" --arg model '${MODEL}' --arg who "$who" '
    ($model | split("/")) as [$provider, $name]
    | {type: "session", id: $id, cwd: $cwd}, {type: "model_change", model: $model},
      ({role: "user", content: [{type: "text", text: "Write the parts of task \($who)."}]},
        {role: "assistant", provider: $provider, model: $name, content: [{type: "text", text: "I planned the parts of task \($who)."}]}
        | {type: "message", message: .})' >"$dir/sessions/2026-12-04T05-59-00-000Z_$DISPATCH_SESSION_ID.jsonl"
  ;;
esac
status=0
[ ! -f "$fixture/status-$who" ] || status=$(cat "$fixture/status-$who")
ended=exit=0
[ ! -f "$fixture/bound-$who" ] || ended=exit=bound
[ "$status" != 0 ] || [ -f "$fixture/no-exit-$who" ] || echo "$ended" >>"$dir/out.txt"
exit "$status"
`;
  /** A task block of a plan: its id, its attributes and its text. */
  const taskBlock = (id: string, attributes: string, text: string) =>
    `:::plan_task{#${id} ${attributes}}\n${text}\n:::\n`;
  const BUILD = taskBlock(
    "build",
    'owner="architect"',
    "The sub-owner of the build plans its parts."
  );
  const BUILD_API = taskBlock(
    "build-api",
    'owner="architect"',
    "The sub-owner of the API plans its parts."
  );
  const BUILD_UI = taskBlock(
    "build-ui",
    'steps="implementer reviewer"',
    "The implementer builds the UI on anthropic/claude-opus-5-5; a fresh reviewer on anthropic/claude-opus-5-5 reviews its pull request."
  );
  const HANDLERS = taskBlock(
    "build-api-handlers",
    'steps="implementer reviewer"',
    "The implementer builds the handlers on anthropic/claude-opus-5-5; a fresh reviewer on anthropic/claude-opus-5-5 reviews its pull request."
  );
  /** The three versions of INFRA-6680's plan.md the sessions upload: the owner's, whose one task
   * names a sub-owner; the build's sub-owner's, with a part that names a sub-owner of its own and
   * one with steps; and the API's sub-owner's, with its part. */
  const VERSIONS = {
    "owner.md": `# Plan of ${PLANNED}\n\n${BUILD}`,
    "build.md": `# Plan of ${PLANNED}\n\n${BUILD}\n${BUILD_API}\n${BUILD_UI}`,
    "build-api.md": `# Plan of ${PLANNED}\n\n${BUILD}\n${BUILD_API}\n${BUILD_UI}\n${HANDLERS}`,
  };
  /** A run of SUB_OWNER_SESSIONS whose source head's record is RECORD (and the label's), with
   * FILES over VERSIONS and each session's register_plan taken (200); its launcher's result,
   * directories, the sessions' log, what each sub-owner's file named, and its case.json, where it
   * holds one. */
  function subOwnerRun(record: object, files: Record<string, string> = {}) {
    const features = featuresFile(record);
    const env = {
      SKILL_SCENARIOS_LABEL_FEATURES: features,
      SKILL_SCENARIOS_SOURCE_FEATURES: features,
    };
    const ran = replayRun(
      { writes: "answered" },
      {
        session: SUB_OWNER_SESSIONS,
        files: {
          ...VERSIONS,
          "register-owner": "200",
          "register-build": "200",
          "register-build-api": "200",
          ...files,
        },
        env,
      }
    );
    const lines = (file: string) =>
      existsSync(file) ? readFileSync(file, "utf8").trim().split("\n") : [];
    const caseJson = path.join(ran.R, "case.json");
    return {
      ...ran,
      env,
      sessions: lines(path.join(ran.fixture, "sessions")).map((line) => line.split(" ")),
      subOwnerFiles: lines(path.join(ran.fixture, "sub-owners")).map((line) => JSON.parse(line)),
      caseJson: existsSync(caseJson) ? JSON.parse(readFileSync(caseJson, "utf8")) : undefined,
    };
  }

  // Catches: a taken plan's task id used as a directory before it is checked, writing outside the
  // run. The valid build and build-api tasks in the next row are the control.
  guardedScenario(
    "a taken plan with a path-escaping task id is refused before any sub-owner directory or session is made",
    () => {
      const task = "../../../escaped-task";
      const refused = subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE, {
        "owner.md": `# Plan of ${PLANNED}\n\n:::plan_task{id="${task}" owner="architect"}\nPlan the parts.\n:::\n`,
      });
      expect(existsSync(path.join(refused.fixture, "failed"))).toBe(false);
      expect(refused.replayed.code).toBe(1);
      expect(refused.replayed.stderr).toContain(
        "skill-scenarios: owner-cases-run.ts: the taken plan "
      );
      expect(refused.replayed.stderr).toContain(
        `version 1 of ${PLANNED} names task "${task}", which is no plan task id`
      );
      expect(existsSync(path.resolve(refused.R, "sub-owners", PLANNED, task))).toBe(false);
      expect(existsSync(path.join(refused.R, "sub-owners"))).toBe(false);
      expect(refused.sessions.map(([who]) => who)).toEqual(["owner"]);
      expect(refused.subOwnerFiles).toEqual([]);
      expect(refused.caseJson).toBeUndefined();
    }
  );

  // Catches: a source head that holds sub-owners whose run starts none, starts one from a plan the
  // label did not take, starts a part's sub-owner before its task's (or never), starts a task's
  // twice, runs a sub-owner under the owner's replay session (so the replay answers its reads of
  // itself as another's) or in another world than the owner's, not handed the case's catch-up
  // record whose tree its stand-in holds, or a sub-owner's plan that no item reads; a case.json that
  // does not name the sub-owners, where each one's writes start, and how they start otherwise than
  // Legion's; and a sub-owner whose session fails scored as a run. The controls: the same run of a
  // head that holds no sub-owners starts none, and one whose owner's plan the label's
  // register_plan refused (409) starts none, each counted as a run as before; and, for the record,
  // in owner-cases-run.ts runSession, the catch-up record handed to the owner's session alone.
  guardedScenario(
    "where the source head holds sub-owners, each sub-owner the taken plans name starts after its owner in the same replay, and its plan joins the run's",
    () => {
      const launched = subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE);
      expect({ code: launched.replayed.code, stderr: launched.replayed.stderr }).toEqual({
        code: 0,
        stderr: "",
      });
      const subOwnerDir = (task: string) => path.join(launched.R, "sub-owners", PLANNED, task);
      expect(launched.sessions.map(([who, , own, dir]) => [who, own, dir])).toEqual([
        ["owner", "200", launched.R],
        ["build", "200", subOwnerDir("build")],
        ["build-api", "200", subOwnerDir("build-api")],
        ["question", "200", path.join(launched.R, "question")],
      ]);
      const ids = launched.sessions.map(([, session]) => session);
      expect(new Set(ids).size).toBe(3);
      // Each sub-owner gets the newest version the label took when it starts: the owner's first,
      // then the build's sub-owner's.
      expect(launched.subOwnerFiles).toEqual([
        { issue: PLANNED, task: "build", version: 1 },
        { issue: PLANNED, task: "build-api", version: 2 },
      ]);
      expect(launched.caseJson?.subOwners).toEqual({
        start: SUB_OWNER_START,
        started: [
          {
            issue: PLANNED,
            task: "build",
            role: "architect",
            session: ids[1],
            dir: `sub-owners/${PLANNED}/build`,
            writesFrom: 3,
            exit: "0",
          },
          {
            issue: PLANNED,
            task: "build-api",
            role: "architect",
            session: ids[2],
            dir: `sub-owners/${PLANNED}/build-api`,
            writesFrom: 4,
            exit: "0",
          },
        ],
        question: { writesFrom: 5, exit: "0" },
      });
      // One run, scored once: review-step reads the plan as the sub-owners left it, and the judge's
      // input quotes it and names who planned after the owner.
      const scored = run(
        { ...SCRIPT_RUN, part: "score.ts runs --run" },
        [
          process.execPath,
          path.join(scenarios, "score.ts"),
          "runs",
          path.join(launched.work, "maps/runs"),
          "--run",
          NAME,
        ],
        launched.env
      );
      expect({ code: scored.code, stderr: scored.stderr }).toEqual({ code: 0, stderr: "" });
      const row = RunRow.parse(
        JSON.parse(readFileSync(path.join(launched.work, "maps/runs", NAME, "row.json"), "utf8"))
      );
      expect(row.outcome === "scored" ? clauseOf(row.clauses, "review-step") : row).toMatchObject({
        pass: true,
        evidence: expect.stringContaining(`${PLANNED}'s plan.md (line 4)`),
      });
      const judgeInput = readFileSync(path.join(launched.R, "judge-input.md"), "utf8");
      expect(judgeInput).toContain(`task build of ${PLANNED} (architect)`);
      expect(judgeInput).toContain(`task build-api of ${PLANNED} (architect)`);
      expect(judgeInput).toContain(VERSIONS["build-api.md"]);

      // The controls: no sub-owner starts where the head holds none, or where the label took no
      // plan of the owner's; a run whose head holds sub-owners still asks its question after them.
      for (const [record, files, subOwners, sessions] of [
        [LABEL_FEATURES_FIXTURE, {}, undefined, ["owner"]],
        [
          LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE,
          { "register-owner": "409" },
          [],
          ["owner", "question"],
        ],
      ] as const) {
        const control = subOwnerRun(record, files);
        expect({ code: control.replayed.code, stderr: control.replayed.stderr }).toEqual({
          code: 0,
          stderr: "",
        });
        expect(control.sessions.map(([who]) => who)).toEqual([...sessions]);
        expect(control.caseJson?.subOwners?.started).toEqual(subOwners);
        expect(existsSync(path.join(control.R, "sub-owners"))).toBe(false);
      }

      // A sub-owner whose session fails is the run's rig error: no case.json, so no score takes it.
      const failed = subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE, { "status-build": "1" });
      expect(failed.replayed.code).toBe(1);
      expect(failed.replayed.stderr.trim().split("\n").at(-1)).toBe(
        `owner-cases-run.ts: the sub-owner's session of task build of ${PLANNED} exited 1`
      );
      expect(failed.sessions.map(([who]) => who)).toEqual(["owner", "build"]);
      expect(failed.caseJson).toBeUndefined();
    }
  );

  // Catches: a run that starts sub-owners asking the question in the owner's session, before the
  // sub-owners plan, so scored sub-owner planning runs after the answer; a question turn that does
  // not resume the owner's session (another replay session, or a transcript of its own, where the
  // owner answers with nothing of its plan); one asked of an owner that met its bound, which a run
  // with no sub-owners never asks; a case.json that does not name where its writes start and how it
  // ended; or a question turn that fails scored as a run. The control: in owner-cases-run.ts
  // runCase, the question turn started before subOwnerSessions, which asks it before the
  // sub-owners. The same run of a head that holds no sub-owners asks it in the owner's session.
  guardedScenario(
    "where the run starts sub-owners, the owner is asked the question after the last of them, its session resumed in question/; where it starts none, the owner's session asks it",
    () => {
      const launched = subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE);
      expect({ code: launched.replayed.code, stderr: launched.replayed.stderr }).toEqual({
        code: 0,
        stderr: "",
      });
      expect(launched.sessions.map(([who, , , dir]) => [who, dir])).toEqual([
        ["owner", launched.R],
        ["build", path.join(launched.R, "sub-owners", PLANNED, "build")],
        ["build-api", path.join(launched.R, "sub-owners", PLANNED, "build-api")],
        ["question", path.join(launched.R, "question")],
      ]);
      expect(launched.sessions[3]?.[1]).toBe(launched.sessions[0]?.[1]);
      expect(launched.caseJson?.subOwners?.question).toEqual({ writesFrom: 5, exit: "0" });
      // The owner's one transcript holds its planning turn, then the question and its answer.
      expect(readdirSync(path.join(launched.R, "sessions"))).toEqual([
        "2026-12-04T05-58-00-000Z_ses-owner.jsonl",
      ]);
      expect(
        readFileSync(
          path.join(launched.R, "sessions/2026-12-04T05-58-00-000Z_ses-owner.jsonl"),
          "utf8"
        )
      ).toBe(TRANSCRIPT);

      const none = subOwnerRun(LABEL_FEATURES_FIXTURE);
      expect({ code: none.replayed.code, stderr: none.replayed.stderr }).toEqual({
        code: 0,
        stderr: "",
      });
      expect(none.sessions.map(([who]) => who)).toEqual(["owner"]);
      expect(existsSync(path.join(none.R, "question"))).toBe(false);

      // An owner whose session met its bound is asked nothing, and its sub-owners still start.
      const bound = subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE, { "bound-owner": "" });
      expect({ code: bound.replayed.code, stderr: bound.replayed.stderr }).toEqual({
        code: 0,
        stderr: "",
      });
      expect(bound.sessions.map(([who]) => who)).toEqual(["owner", "build", "build-api"]);
      expect(bound.caseJson?.subOwners?.question).toBeUndefined();

      // A question turn that fails is the run's rig error: no case.json, so no score takes it.
      const failed = subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE, { "status-question": "1" });
      expect(failed.replayed.code).toBe(1);
      expect(failed.replayed.stderr.trim().split("\n").at(-1)).toBe(
        "owner-cases-run.ts: the owner's question turn exited 1"
      );
      expect(failed.caseJson).toBeUndefined();
    }
  );

  // Catches: an owner's revision of its plan after the end of its planning part scored through a
  // sub-owner's later edit of that document, which the replay stores whole (replay-writes.ts), the
  // owner's revision with it, so the run is scored on a plan the owner's part did not leave. The
  // control: in owner-cases.ts planned, the throw at a sub-owner's state of a document the owner
  // wrote after its part ended taken out, which scores the run. The same edit with no revision
  // before it is scored.
  guardedScenario(
    "a sub-owner's edit of the owner's document, after the owner revised it past the end of its planning part, makes the run a rig error, and the same edit with no revision is scored",
    () => {
      const features = featuresFile(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE);
      const env = {
        SKILL_SCENARIOS_LABEL_FEATURES: features,
        SKILL_SCENARIOS_SOURCE_FEATURES: features,
      };
      const scoredRow = (files: Record<string, string>) => {
        const ran = replayRun(
          { writes: "answered" },
          {
            session: SUB_OWNER_SESSIONS,
            files: {
              "owner.md": VERSIONS["owner.md"],
              "register-owner": "200",
              "edit-build.md": BUILD_UI,
              ...files,
            },
            env,
          }
        );
        expect({ code: ran.replayed.code, stderr: ran.replayed.stderr }).toEqual({
          code: 0,
          stderr: "",
        });
        expect(existsSync(path.join(ran.fixture, "failed"))).toBe(false);
        const scored = run(
          { ...SCRIPT_RUN, part: "score.ts runs --run" },
          [
            process.execPath,
            path.join(scenarios, "score.ts"),
            "runs",
            path.join(ran.work, "maps/runs"),
            "--run",
            NAME,
          ],
          env
        );
        expect({ code: scored.code, stderr: scored.stderr }).toEqual({ code: 0, stderr: "" });
        return {
          writes: rows(path.join(ran.R, "case/dispatch-writes.jsonl")),
          row: RunRow.parse(
            JSON.parse(readFileSync(path.join(ran.work, "maps/runs", NAME, "row.json"), "utf8"))
          ),
        };
      };
      const revised = `# Plan of ${PLANNED}\n\n${BUILD}\n${taskBlock("review-first", 'steps="reviewer implementer"', "The owner's later task.")}`;
      const leaked = scoredRow({ "revised-owner.md": revised });
      // The sub-owner's write is an edit, and the text it stored holds the owner's revision.
      expect(leaked.writes.map(({ method, path: route }) => `${method} ${route}`).at(-1)).toMatch(
        /^POST \/api\/v1\/artifacts\/[^/]+\/edits$/
      );
      expect(leaked.row).toMatchObject({
        outcome: "rig-error",
        error: expect.stringContaining(
          `the owner wrote ${PLANNED}'s plan.md at line 3 of case/dispatch-writes.jsonl, after its planning part ended at line 2, and the sub-owner of task build wrote that document again at line 4, a state stored over the owner's later write`
        ),
      });
      const kept = scoredRow({});
      expect(
        kept.row.outcome === "scored" ? clauseOf(kept.row.clauses, "review-step") : kept.row
      ).toMatchObject({
        pass: true,
        evidence: expect.stringContaining(`${PLANNED}'s plan.md (line 3)`),
      });
    }
  );

  // Catches: a question turn whose command exits 0 and whose out.txt holds no exit line, which Oh
  // My Pi leaves on a turn it did not end, scored as a run that ended within its bound. The
  // control: in owner-cases-run.ts questionTurn, the unread line read as `0`
  // (`?.[1] ?? "0"`), which writes case.json and scores the run.
  guardedScenario(
    "a question turn that exits 0 leaving no exit=0 or exit=bound line in its out.txt is the run's rig error",
    () => {
      const silent = subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE, {
        "register-owner": "409",
        "no-exit-question": "",
      });
      expect(silent.sessions.map(([who]) => who)).toEqual(["owner", "question"]);
      expect(silent.replayed.code).toBe(1);
      expect(silent.replayed.stderr).toContain(
        `skill-scenarios: owner-cases-run.ts: the owner's question turn ended with no exit=0 or exit=bound in ${path.join(silent.R, "question", "out.txt")}`
      );
      expect(silent.caseJson).toBeUndefined();
    }
  );

  /** The plan the label takes, and the one it refuses: one task of INFRA-6680, joined steps in
   * both, the refused one joining a keyed role. */
  const JOINED_PLAN = `# Plan of ${PLANNED}\n\n${taskBlock("build", 'steps="implementer tester+reviewer"', "The implementer builds the change on anthropic/claude-opus-5-5; a fresh tester and reviewer on anthropic/claude-opus-5-5 review its pull request.")}`;
  const KEYED_JOIN_PLAN = `# Plan of ${PLANNED}\n\n${taskBlock("build", 'steps="implementer tester+reviewer:builder"', "The implementer builds the change on anthropic/claude-opus-5-5; a fresh tester and the builder on anthropic/claude-opus-5-5 review its pull request.")}`;

  // Catches: the label's check of a selected stored joined plan reading the document's latest
  // version, which the owner's question turn, after the case's last scored write, can have
  // written: a revision the label refuses then refuses the plan the owner's part left, and the run
  // counts as one that wrote no accepted plan. The control: the same run whose owner's own plan
  // holds that keyed join and whose question turn writes nothing is refused, so a check that never
  // reached the label would fail it.
  guardedScenario(
    "a selected stored joined plan is checked at the version its own write stored, not at the owner's question-turn revision of that document",
    () => {
      const joinedRun = (files: Record<string, string>) => {
        const seen = path.join(fresh("seen"), "requests.jsonl");
        // The label's own entry: its plan-check refuses a plan whose joined step names a key, as a
        // release that takes joined steps but not a shared key refuses one, takes every other plan,
        // and appends each request it is given to `seen`, a line of JSON each.
        const origin = repository({
          "README.md": "the case's commit\n",
          "packages/pi-legion/scripts/skill-scenarios/label-texts.sh": [
            "#!/usr/bin/env bash",
            `jq -c . "$2" >>'${seen}'`,
            `if jq -e '[.blocks[]? | select((.attributes.steps // "") | test("[+][a-z-]+:"))] | length > 0' "$2" >/dev/null; then`,
            `  printf '%s\\n' '{"status":409,"body":"{\\"code\\":\\"PLAN_REFUSED\\",\\"reasons\\":[{\\"reason\\":\\"step 2 of task build names the key builder.\\"}]}"}' >"$3"`,
            "else",
            `  printf '%s\\n' '{"status":200,"body":"{\\"taken\\":true}"}' >"$3"`,
            "fi",
            "",
          ].join("\n"),
        });
        const features = {
          ...LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE,
          labelCommit: origin.commit,
          labelTree: origin.commit,
          features: {
            ...LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE.features,
            joinedSteps: { present: true, evidence: "planted joined grammar" },
          },
        };
        const env = {
          SKILL_SCENARIOS_LABEL_CHECKOUT: origin.dir,
          SKILL_SCENARIOS_LABEL_FEATURES: featuresFile(features),
          SKILL_SCENARIOS_SOURCE_FEATURES: featuresFile(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE),
        };
        const ran = replayRun(
          { writes: "answered" },
          { session: SUB_OWNER_SESSIONS, files, env, origin }
        );
        expect({ code: ran.replayed.code, stderr: ran.replayed.stderr }).toEqual({
          code: 0,
          stderr: "",
        });
        expect(existsSync(path.join(ran.fixture, "failed"))).toBe(false);
        const scored = run(
          { ...SCRIPT_RUN, part: "score.ts runs --run" },
          [
            process.execPath,
            path.join(scenarios, "score.ts"),
            "runs",
            path.join(ran.work, "maps/runs"),
            "--run",
            NAME,
          ],
          env
        );
        expect({ code: scored.code, stderr: scored.stderr }).toEqual({ code: 0, stderr: "" });
        return {
          checks: OwnerCasesRun.parse(
            JSON.parse(readFileSync(path.join(ran.R, "case.json"), "utf8"))
          ).planChecks,
          requests: rows(seen),
          stored: rows(path.join(ran.R, "case/dispatch-writes.jsonl")).filter(
            (write) => (write.storedText as { name?: string } | undefined)?.name === "plan.md"
          ),
          row: ReplayRunRow.parse(JSON.parse(readFileSync(path.join(ran.R, "row.json"), "utf8"))),
        };
      };

      const revised = joinedRun({ "owner.md": JOINED_PLAN, "question.md": KEYED_JOIN_PLAN });
      // The question turn stored a second version of the owner's plan document, which no check of
      // the case's plan may read.
      expect(revised.stored).toHaveLength(2);
      expect(revised.checks).toHaveLength(1);
      const check = revised.checks?.[0];
      if (check === undefined) throw new Error("the selected joined plan has no label decision");
      expect(check).toMatchObject({
        issue: PLANNED,
        request: { version: 1, latestVersion: 1 },
        answer: { status: 200 },
      });
      expect(revised.requests).toEqual([check.request]);
      expect(check.request.blocks.map((block) => block.attributes.steps)).toEqual([
        "implementer tester+reviewer",
      ]);
      expect(revised.row.outcome === "scored" ? revised.row.refused : revised.row).toEqual([]);

      // The control: the owner's own plan joins a keyed role, and the label refuses it.
      const refusedPlan = joinedRun({ "owner.md": KEYED_JOIN_PLAN });
      expect(refusedPlan.stored).toHaveLength(1);
      expect(refusedPlan.checks?.[0]).toMatchObject({
        request: { version: 1, latestVersion: 1 },
        answer: { status: 409 },
      });
      expect(
        refusedPlan.row.outcome === "scored" ? refusedPlan.row.refused : refusedPlan.row
      ).toEqual([{ issue: PLANNED, cause: "label-plan-check" }]);
    }
  );
});
