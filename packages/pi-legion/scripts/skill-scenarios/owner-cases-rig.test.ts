// Owner-cases rig coverage for label trees, stored-task refusal, session launch and scored runs.
import { describe, expect, test } from "bun:test";
import {
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { spawnWithin, spawnWithinAsync, type Wait } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import type { LaunchRole } from "./deployment-roles";
import { capturedAnswer, dispatchIssue, parserProgramFor, plansPath } from "./dispatch-fixtures";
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
  OWNER_CASES_FIXTURE,
  ROLES_FEATURES_FIXTURE,
  SUB_OWNERS_FEATURES_FIXTURE,
} from "./owner-cases-fixture";
import { caseWorldReads, PLANS_ROUTE } from "./planning-capture";
import { cutWhoami } from "./rebuild";
import { StagedCase } from "./rebuild-case";
import { OWNER_CASES } from "./run-names";
import { clauseOf, planOf, sha256 } from "./scored-run-fixtures";
import { OwnerCasesLaunchRequest, ReplayRunRow, RunRow } from "./scored-runs-contracts";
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
function run(wait: Wait, argv: string[], env: Record<string, string> = {}) {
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
    cwd: scenarios,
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
function bundleFor(kase: OwnerCase, commit: string): string {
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

describe("label-tree", () => {
  /** `rig.sh label-tree NAME COMMIT MANIFEST [FILES]` of the repository ROOT, with the rig's own
   * files directory RIG_FILES, under the work directory WORK. */
  const labelTree = (repo: string, rigFiles: string, work: string, args: string[]) =>
    bash(
      `${defs("fail", "label_dir", "cmd_label_tree", "label_tree_apply", "label_tree_text")}\nroot=$1 here=$2 rig_files=$3 work=$4 maps=$4/maps\nshift 4\ncmd_label_tree "$@"`,
      [repo, scenarios, rigFiles, work, ...args]
    );
  /** A label checkout's skill-scenarios directory, holding the text controls/drops/drop.txt
   * ("drop me\n") and the manifest controls/NAME of the one line LINE; it and the manifest's path. */
  function labelFiles(name: string, line: string): { files: string; manifest: string } {
    const files = fresh("label-files");
    mkdirSync(path.join(files, "controls/drops"), { recursive: true });
    writeFileSync(path.join(files, "controls/drops/drop.txt"), "drop me\n");
    const manifest = path.join(files, `controls/${name}`);
    writeFileSync(manifest, line);
    return { files, manifest };
  }

  // Catches: an arm's manifest whose drop texts are read from the rig's own directory, where the
  // label checkout's texts are not, and a head label that needs a manifest of its own.
  test("label-tree takes its manifest's files from the directory it is given, and `-` makes the commit's tree as it is", () => {
    const repo = repository({ "b.md": "keep\ndrop me\nkeep too\n", "a.txt": "a\n" });
    const { files, manifest } = labelFiles(
      "owner-cases-E.txt",
      "drop b.md controls/drops/drop.txt\n"
    );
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

  // Catches: a drop or replace whose target file the commit does not hold, refused with the last
  // line of the reader's stack trace (`Bun v1.4.4 (Linux x64)`) as its reason, so the refusal
  // never names the file that is missing.
  test("a manifest line whose target file the commit does not hold refuses the tree, naming that file", () => {
    const repo = repository({ "b.md": "keep\ndrop me\n" });
    const { files, manifest } = labelFiles(
      "forward-gone.txt",
      "drop gone/b.md controls/drops/drop.txt\n"
    );

    const work = fresh("work");
    const refused = labelTree(repo.dir, files, work, ["ctl-gone", repo.commit, manifest, files]);
    expect(refused.code).toBe(1);
    expect(refused.stderr).toContain(
      `line 1 of ${manifest} (drop gone/b.md controls/drops/drop.txt) does not apply: the label tree holds no file gone/b.md`
    );
    expect(existsSync(path.join(work, "label-trees/ctl-gone"))).toBe(false);

    // A replace line meets the same refusal.
    writeFileSync(manifest, "replace gone/b.md controls/drops/drop.txt controls/drops/drop.txt\n");
    const replaced = labelTree(repo.dir, files, fresh("work"), [
      "ctl-gone",
      repo.commit,
      manifest,
      files,
    ]);
    expect(replaced.code).toBe(1);
    expect(replaced.stderr).toContain("does not apply: the label tree holds no file gone/b.md");

    // The control: the same manifest line on the file the commit holds builds the tree.
    writeFileSync(manifest, "drop b.md controls/drops/drop.txt\n");
    const made = labelTree(repo.dir, files, fresh("work"), [
      "ctl-gone",
      repo.commit,
      manifest,
      files,
    ]);
    expect({ code: made.code, stderr: made.stderr }).toEqual({ code: 0, stderr: "" });
  });
});

describe("run_owner_cases", () => {
  /** Runs the head arm for infra6680 with a staged bundle. */
  function runCase(env: Record<string, string>) {
    const work = fresh("work");
    const R = path.join(work, "runs/0123456789abcdef");
    mkdirSync(R, { recursive: true });
    mkdirSync(path.join(work, "maps/built-from"), { recursive: true });
    const name = "owner-cases-infra6680-n-claude-head-1";
    writeFileSync(path.join(work, "maps/built-from", name), "checkout /label\nmodel planted/m\n");
    const co = fresh("label");
    mkdirSync(path.join(co, "packages/pi-legion/scripts/skill-scenarios"), { recursive: true });
    writeFileSync(path.join(co, "packages/pi-legion/scripts/skill-scenarios/label-texts.sh"), "");
    writeFileSync(path.join(work, "features.json"), JSON.stringify(LABEL_FEATURES_FIXTURE));
    const result = bash(
      `set -euo pipefail\n${defs("fail", "require_label_texts", "owner_cases_arm", "owner_cases_inputs", "owner_cases_entry", "run_owner_cases")}\nhere=$1 work=$2 P=$2 R=$3 co=$4 maps=$2/maps\nrun_owner_cases "$5" "$6" "$7"`,
      [scenarios, work, R, co, name, "infra6680-n-claude", "head"],
      env
    );
    return { code: result.code, stderr: result.stderr, R };
  }
  /** A directory containing the staged bundle for infra6680. */
  function bundles(bundle: string): string {
    const dir = fresh("bundles");
    writeFileSync(path.join(dir, "infra6680.json"), bundle);
    return dir;
  }

  // A stored task would start the replay with a message from the real session.
  test.each([
    [
      'world.task: "catch-up", one with world.task "stored"',
      { task: "stored" },
      'lacks world.task: "catch-up", so its task would be a message of the real session',
    ],
  ])(
    "an owner-cases run refuses a bundle without %s before the replay starts",
    (_, world, said) => {
      const refused = runCase({
        SKILL_SCENARIOS_OWNER_CASES_BUNDLES: bundles(bundleOf("c".repeat(40), world)),
      });
      expect(refused.code).toBe(1);
      expect(refused.stderr).toContain(
        `skill-scenarios: owner-cases-run.ts: the staged case of infra6680 ${said}`
      );
      expect(existsSync(path.join(refused.R, "case"))).toBe(false);
    }
  );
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
    const staged = StagedCase.parse(JSON.parse(bundleFor(kase, "c".repeat(40))));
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

  /** Runs infra6680's owner session against the real daemon stand-in. The label and RPC session
   * are scripted. PROBE_PLAN_ISSUE makes the session call register_plan and read the stand-in's
   * state and record for that issue. */
  function session(
    arm: string,
    guidance: string,
    extra: Record<string, string> = {},
    { postgres = "given" }: { postgres?: "given" | "container" } = {}
  ) {
    const work = realpathSync(fresh("work"));
    const R = path.join(work, "runs/0123456789abcdef");
    mkdirSync(R, { recursive: true });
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
    const env: Record<string, string> = {
      USER: "rig",
      SKILL_SCENARIOS_REPLAY_DISPATCH_URL: "http://127.0.0.1:9",
      SKILL_SCENARIOS_REPLAY_BIN: path.join(replay, "bin"),
      SKILL_SCENARIOS_REPLAY_RUN: path.join(replay, "run"),
      SKILL_SCENARIOS_REPLAY_CHECKOUT: path.join(replay, "checkout"),
      SKILL_SCENARIOS_REPLAY_CATCH_UP: path.join(replay, "catch-up-record.json"),
      SKILL_SCENARIOS_REPLAY_SESSION_ID: REPLAY_SESSION,
      SKILL_SCENARIOS_REPLAY_PART_END: "plan-write",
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
      "evidence=$R timeout_hook= rpc_cwd='' rpc_session='' rpc_sessions='' rpc_part_done=()",
      '. "$root/scripts/e2e/lib/rig.sh"',
      `docker() { if [ "$1" = inspect ] && [ "$4" = "$tag-pg" ] && [ ${postgres} = container ]; then printf "%s\\n" ${BATCH_SOCKET}; else return 1; fi; }`,
      // The label's entries, as TestRigWorld and TestRigLaunch answer. Its world: a start of the
      // subject's architect, a notice of another kind, and the subject's catch-up, whose payload
      // names the request's generation and issues; with the Postgres it was given kept in
      // world-postgres, and refused, as label-texts.sh refuses TestRigWorld's skip, with none. Its
      // composer returns the prompt, the pane's environment and the request's notices.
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
      published: [.notices[] | {topic: "notifications.role.\(.issue)", message: "\(.kind) on \(.issue)", key: "legion-outbox:\(.row)"}]}' "$2" >"$3"
    ;;
  *) exit 2 ;;
  esac
}`,
      `launch_rpc() { [ -z "\${PROBE_PLAN_ISSUE:-}" ] || probe_plan; echo exit=0 >>"$R/out.txt"; }`,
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
    return { result, read };
  }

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
  // file, where the daemon's planOwner reads the issue from Dispatch at the call; or one that
  // records such an issue in its state or its record route, where the daemon at the moment
  // recorded nothing of it. The probe's register_plan of the planned issue reads it from the
  // replay's Dispatch, which the harness names on a port nothing serves, so that read's failure is
  // the answer. Control: owner_cases_issues adding each planned issue the record lacks to the
  // owner's tree.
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

describe("owner-cases-run.ts", () => {
  /** Runs the real launcher with a staged bundle, the entry it must match, and its session. */
  function launch(
    origin: { dir: string; commit: string },
    entry: string,
    bundleText: string,
    command: (runDir: string) => string[],
    { arm, env, R }: { arm: string; env: Record<string, string>; R: string }
  ) {
    mkdirSync(R, { recursive: true });
    const scratch = fresh("tmp");
    const bundle = path.join(fresh("bundle"), `${JSON.parse(entry).case}.json`);
    writeFileSync(bundle, bundleText, { mode: 0o600 });
    const result = run(
      { ...SCRIPT_RUN, part: "owner-cases-run.ts run" },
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
        SKILL_SCENARIOS_DISPATCH_BLOCKS: parserProgramFor(fresh("parser"), origin.commit),
        ...env,
      }
    );
    return { result, R };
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
  // both records, empty ones too, so the run() helper plants none of its own.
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

describe("an owner-cases run, scored", () => {
  const OWNER = "INFRA-5535";
  const PLANNED = "INFRA-6680";
  const NAME = "owner-cases-infra6680-h-claude-head-1";
  const MODEL = "anthropic/claude-opus-5-5";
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
  /** Runs the replay on a scripted owner and sub-owners, using FILES as session inputs and ENV
   * for the launcher's feature records. ORIGIN supplies the case's commit and, where named,
   * its label checkout. */
  async function replayRun({
    files,
    env,
    origin = repository({ "README.md": "the case's commit\n" }),
  }: {
    files: Record<string, string>;
    env: Record<string, string>;
    origin?: { dir: string; commit: string };
  }) {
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
    writeFileSync(path.join(fixture, "session.sh"), SUB_OWNER_SESSIONS);
    for (const [file, text] of Object.entries(files)) writeFileSync(path.join(fixture, file), text);
    writeFileSync(path.join(fixture, "spec.md"), `# ${PLANNED}\n\nStop the stale reads.\n`);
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
          writes: "answered",
        },
      }),
      { mode: 0o600 }
    );
    const replayed = await spawnWithinAsync(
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
        cwd: scenarios,
        env: {
          PATH: process.env.PATH ?? "",
          HOME: process.env.HOME ?? "",
          SKILL_SCENARIOS_OWNER_CASES_LIST: OWNER_CASES_FIXTURE,
          TMPDIR: fresh("tmp"),
          SKILL_SCENARIOS_OWNER_CASES_ORIGIN: origin.dir,
          SKILL_SCENARIOS_DISPATCH_BLOCKS: parserProgramFor(fresh("parser"), origin.commit),
          ...env,
        },
      }
    );
    return { replayed: { code: replayed.exitCode, stderr: replayed.stderr }, work, R, fixture };
  }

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
  async function subOwnerRun(record: object, files: Record<string, string> = {}) {
    const features = featuresFile(record);
    const env = {
      SKILL_SCENARIOS_LABEL_FEATURES: features,
      SKILL_SCENARIOS_SOURCE_FEATURES: features,
    };
    const ran = await replayRun({
      files: {
        ...VERSIONS,
        "register-owner": "200",
        "register-build": "200",
        "register-build-api": "200",
        ...files,
      },
      env,
    });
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
    async () => {
      const task = "../../../escaped-task";
      const refused = await subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE, {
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
    async () => {
      // Each run has its own checkout, capture, replay process, and output directories.
      // Wait for every child before asserting so a failed replay cannot race test cleanup.
      const results = await Promise.allSettled([
        subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE),
        subOwnerRun(LABEL_FEATURES_FIXTURE),
        subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE, { "register-owner": "409" }),
        subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE, { "status-build": "1" }),
      ]);
      const [launched, unsupported, refused, failed] = results.map((result) => {
        if (result.status === "rejected") throw result.reason;
        return result.value;
      });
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
      for (const [control, subOwners, sessions] of [
        [unsupported, undefined, ["owner"]],
        [refused, [], ["owner", "question"]],
      ] as const) {
        expect({ code: control.replayed.code, stderr: control.replayed.stderr }).toEqual({
          code: 0,
          stderr: "",
        });
        expect(control.sessions.map(([who]) => who)).toEqual([...sessions]);
        expect(control.caseJson?.subOwners?.started).toEqual(subOwners);
        expect(existsSync(path.join(control.R, "sub-owners"))).toBe(false);
      }

      // A sub-owner whose session fails is the run's rig error: no case.json, so no score takes it.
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
    async () => {
      const launched = await subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE);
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

      const none = await subOwnerRun(LABEL_FEATURES_FIXTURE);
      expect({ code: none.replayed.code, stderr: none.replayed.stderr }).toEqual({
        code: 0,
        stderr: "",
      });
      expect(none.sessions.map(([who]) => who)).toEqual(["owner"]);
      expect(existsSync(path.join(none.R, "question"))).toBe(false);

      // An owner whose session met its bound is asked nothing, and its sub-owners still start.
      const bound = await subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE, { "bound-owner": "" });
      expect({ code: bound.replayed.code, stderr: bound.replayed.stderr }).toEqual({
        code: 0,
        stderr: "",
      });
      expect(bound.sessions.map(([who]) => who)).toEqual(["owner", "build", "build-api"]);
      expect(bound.caseJson?.subOwners?.question).toBeUndefined();

      // A question turn that fails is the run's rig error: no case.json, so no score takes it.
      const failed = await subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE, {
        "status-question": "1",
      });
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
    async () => {
      const features = featuresFile(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE);
      const env = {
        SKILL_SCENARIOS_LABEL_FEATURES: features,
        SKILL_SCENARIOS_SOURCE_FEATURES: features,
      };
      const scoredRow = async (files: Record<string, string>) => {
        const ran = await replayRun({
          files: {
            "owner.md": VERSIONS["owner.md"],
            "register-owner": "200",
            "edit-build.md": BUILD_UI,
            ...files,
          },
          env,
        });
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
      const leaked = await scoredRow({ "revised-owner.md": revised });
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
      const kept = await scoredRow({});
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
    async () => {
      const silent = await subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE, {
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
    async () => {
      const joinedRun = async (files: Record<string, string>) => {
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
        const ran = await replayRun({ files, env, origin });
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

      const revised = await joinedRun({ "owner.md": JOINED_PLAN, "question.md": KEYED_JOIN_PLAN });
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
      const refusedPlan = await joinedRun({ "owner.md": KEYED_JOIN_PLAN });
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
