// The rig's owner-cases scenario (rig.sh's header, "An owner-cases run"): the label trees its arms
// run on, a run's refusals, the owner's session in the case's replay, what the launcher writes once
// the session ends, the Job's case selection, and the 429s a cell line counts. Each row runs rig.sh's
// own functions, owner-cases-run.ts or scored-job.sh as real processes, with stand-ins for the
// label's composer and the RPC session alone.
import { describe, expect, setDefaultTimeout, test } from "bun:test";
import { createHash } from "node:crypto";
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
import { spawnWithin, type Wait } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import { scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { fileRowLimit, RIG_STEP, SCRIPT_RUN, VCS_COMMAND } from "./test-limit";

setDefaultTimeout(fileRowLimit(RIG_STEP, RIG_STEP, RIG_STEP, RIG_STEP));

const scenarios = import.meta.dir;
const root = path.resolve(scenarios, "../../../..");
const fn = scriptFunctions(path.join(scenarios, "rig.sh"));
/** rig.sh's definitions of NAMES, one after another. */
const defs = (...names: string[]) => names.map((name) => fn(name)).join("\n");
const fresh = temporaryDirectories("owner-cases-rig");
const sha256 = (file: string) => createHash("sha256").update(readFileSync(file)).digest("hex");

/** Runs ARGV within WAIT's bound, with the caller's PATH and HOME and ENV over them. */
function run(wait: Wait, argv: string[], env: Record<string, string> = {}, cwd = scenarios) {
  const result = spawnWithin(wait, argv, {
    env: { PATH: process.env.PATH ?? "", HOME: process.env.HOME ?? "", ...env },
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
/** infra6680 of worlds/owner-cases/cases.json: a child's owner, INFRA-5535, in the tree of
 * INFRA-4896, who planned INFRA-6680. */
const CHILD = z
  .array(z.looseObject({ case: z.string() }))
  .parse(JSON.parse(readFileSync(path.join(scenarios, "worlds/owner-cases/cases.json"), "utf8")))
  .find((entry) => entry.case === "infra6680");
const AT = "2026-11-20T10:00:00Z";
const TASK = "Phase: planning. Plan INFRA-6680 before its first implementation task.";

/** One captured answer of a staged case (rebuild.ts RecordedRead). */
const answer = (route: string, body: unknown) => ({
  path: route,
  status: 200,
  contentType: "application/json",
  body: JSON.stringify(body),
});
const issueRead = (key: string, parent: string | null, extra: Record<string, unknown> = {}) =>
  answer(`/api/v1/issues/${key}`, {
    key,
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
    artifacts: [{ id: "art-1", name: "spec.md", kind: "document", versions: [{ number: 1 }] }],
  }),
  answer("/api/v1/issues/INFRA-6680/comments", []),
  answer("/api/v1/issues/INFRA-6680/events?after=0&limit=10", []),
  answer("/api/v1/issues/INFRA-6680/artifacts", [{ id: "art-1", name: "spec.md" }]),
  answer("/api/v1/projects/INFRA/plans?planned_or_rated=true&limit=20", {
    project: "INFRA",
    issues: [],
  }),
  answer("/api/v1/artifacts/art-1/text", { markdown: "# The spec\n" }),
  issueRead("INFRA-5535", "INFRA-4896"),
  answer("/api/v1/issues/INFRA-5535/comments", [{ id: "cmt-1" }]),
  answer("/api/v1/comments/cmt-1", { id: "cmt-1", body: "A comment, whole." }),
  issueRead("INFRA-4896", null),
  answer("/api/v1/issues/INFRA-4896/comments", []),
  issueRead("INFRA-7000", "INFRA-4896"),
  answer("/api/v1/whoami", { kind: "agent", cut: AT }),
];
/** What captured-reads.json holds of CAPTURED, in its order. */
const QUOTED = [0, 1, 3, 4, 5, 6, 7, 8, 9, 10].map((index) => CAPTURED[index]);

/** infra6680's staged bundle (rebuild.ts StagedCase) at COMMIT, its world's fields WORLD over a
 * planning case's whose owner gets the stored task. */
function bundleOf(commit: string, world: Record<string, unknown> = {}): string {
  return JSON.stringify({
    version: 1,
    id: "infra6680",
    issue: { key: "INFRA-6680", repository: "cybermonklabs/legion" },
    commit,
    at: AT,
    task: TASK,
    dispatch: CAPTURED,
    world: {
      role: "architect",
      moment: "planning",
      steps: ["architect"],
      github: [],
      task: "stored",
      owner: "INFRA-5535",
      plans: ["INFRA-6680"],
      ...world,
    },
  });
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

describe("run_owner_cases", () => {
  /** run_owner_cases of the run case RUN_CASE under the label head, in a fresh work directory,
   * with ENV; its result, the work directory and the run's directory. */
  function runCase(runCase: string, env: Record<string, string>) {
    const work = fresh("work");
    const R = path.join(work, "runs/0123456789abcdef");
    mkdirSync(R, { recursive: true });
    mkdirSync(path.join(work, "maps/built-from"), { recursive: true });
    const name = `owner-cases-${runCase}-head-1`;
    writeFileSync(path.join(work, "maps/built-from", name), "checkout /label\nmodel planted/m\n");
    const co = fresh("label");
    mkdirSync(path.join(co, "packages/pi-legion/scripts/skill-scenarios"), { recursive: true });
    writeFileSync(path.join(co, "packages/pi-legion/scripts/skill-scenarios/label-texts.sh"), "");
    const result = bash(
      `set -euo pipefail\n${defs("fail", "require_label_texts", "owner_cases_inputs", "owner_cases_entry", "run_owner_cases")}\nhere=$1 work=$2 R=$3 co=$4 maps=$2/maps\nrun_owner_cases "$5" "$6" head`,
      [scenarios, work, R, co, name, runCase],
      env
    );
    return { ...result, work, R, builtFrom: path.join(work, "maps/built-from", name) };
  }
  /** A directory of staged bundles holding infra6680's, BUNDLE. */
  function bundles(bundle: string): string {
    const dir = fresh("bundles");
    writeFileSync(path.join(dir, "infra6680.json"), bundle);
    return dir;
  }

  // Catches: a run that starts with no staged bundle, an owner that gets no task, and arm h or d
  // run with no plan guidance, so a guided arm's runs measure an unguided owner.
  test("an owner-cases run refuses a missing bundle, a bundle with no stored task, and arm h or d with no guidance file", () => {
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
    const guidance = path.join(fresh("guidance"), "infra.md");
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
        'skill-scenarios: owner-cases-run.ts: the staged case of infra6680 holds no stored task for its owner (its world.task is not "stored")'
      );
      expect(existsSync(path.join(noTask.R, "case"))).toBe(false);
      expect(readdirSync(noTask.work).filter((entry) => entry.startsWith(".bundle"))).toEqual([]);
      expect(readFileSync(noTask.builtFrom, "utf8")).toBe(
        `checkout /label\nmodel planted/m\n${arm === "h" ? `plan-guidance ${sha256(guidance)}\n` : ""}`
      );
    }
  });
});

describe("owner_cases_session", () => {
  /** owner_cases_session of infra6680 in ARM under the label head, with the label's composer
   * (label_texts) and the RPC session (launch_rpc) its stand-ins, and the real daemon stand-in. */
  function session(arm: string, guidance: string) {
    const work = realpathSync(fresh("work"));
    const R = path.join(work, "runs/0123456789abcdef");
    for (const dir of ["logs", "bin", "sessions", "cwd"])
      mkdirSync(path.join(R, dir), { recursive: true });
    mkdirSync(path.join(work, "profile/home/.omp"), { recursive: true });
    mkdirSync(path.join(work, "maps/built-from"), { recursive: true });
    const name = `owner-cases-infra6680-${arm}-claude-head-1`;
    writeFileSync(path.join(work, "maps/built-from", name), "checkout /label\nmodel planted/m\n");
    const services = path.join(work, "services-env");
    writeFileSync(
      services,
      `ENVOY_URL=http://127.0.0.1:1\nENVOY_NATS_URL=nats://127.0.0.1:4222\nENVOY_TOKEN_FILE=${work}/envoy-token\n`
    );
    // The replay's values, as owner-cases-run.ts hands them over.
    const replay = realpathSync(fresh("replay"));
    for (const dir of ["bin", "run", "checkout"]) mkdirSync(path.join(replay, dir));
    writeFileSync(path.join(replay, "bin/gh"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
    writeFileSync(path.join(replay, "task.txt"), TASK);
    const env = {
      USER: "rig",
      SKILL_SCENARIOS_REPLAY_DISPATCH_URL: "http://127.0.0.1:9",
      SKILL_SCENARIOS_REPLAY_BIN: path.join(replay, "bin"),
      SKILL_SCENARIOS_REPLAY_RUN: path.join(replay, "run"),
      SKILL_SCENARIOS_REPLAY_CHECKOUT: path.join(replay, "checkout"),
      SKILL_SCENARIOS_REPLAY_TASK_FILE: path.join(replay, "task.txt"),
      SKILL_SCENARIOS_OWNER_CASES_GUIDANCE: guidance,
    };
    const script = [
      "set -euo pipefail",
      defs(
        "fail",
        "note",
        "owner_only",
        "base_env",
        "standins",
        "pod_standins",
        "service_value",
        "launch_request",
        "launch_env",
        "owner_cases_entry",
        "route_run_model",
        "owner_cases_session"
      ),
      "root=$1 here=$2 work=$3 R=$4 maps=$3/maps P=$3/profile co=$1 services_env=$5 profile=skills",
      "model_standin=standin/standin-model owner_cases_repo=cybermonklabs/legion owner_cases_branch=main",
      "evidence=$R timeout_hook= rpc_cwd=''",
      '. "$root/scripts/e2e/lib/rig.sh"',
      "eval \"$(declare -f start_process | sed '1s/^start_process/real_start_process/')\"",
      'start_process() { printf "%s\\n" "$*" >>"$R/started"; real_start_process "$@"; }',
      // The label's composer, as TestRigLaunch answers: the claim's issue and role, the request's
      // PATH and workspace in the pane, and the prompt it composed.
      'label_texts() { echo "the composed prompt" >"$R/composed.md"; jq --arg prompt "$R/composed.md" \'{systemPromptFile: $prompt, env: {PATH: .path, LEGION_ISSUE: .claim.issue, LEGION_ROLE: .claim.role, LEGION_WORKSPACE: .workspace}, published: []}\' "$2" >"$3"; }',
      'launch_rpc() { printf "%s\\n" "$rpc_cwd" "$@" >"$R/rpc-args"; cp "$R/pane.env" "$R/pane-at-launch"; echo exit=0 >>"$R/out.txt"; }',
      `trap 'stop_tree "\${daemon_pid:-}"' EXIT`,
      'owner_cases_session "$6" "$7"',
    ].join("\n");
    const result = bash(
      script,
      [root, scenarios, work, R, services, name, `infra6680-${arm}-claude`],
      env
    );
    const read = (file: string) => readFileSync(path.join(R, file), "utf8");
    return { result, R, replay, read };
  }

  // Catches: an owner launched on owner-walk's world in place of its case's: another claim, the
  // guidance on an arm that takes none (or none on h and d), the run's own Dispatch, gh or a
  // token file in place of the replay's, a daemon stand-in that refuses a Dispatch with no token
  // file, or turns run outside the case's checkout.
  test("the owner's session launches the case's claim on the replay's Dispatch and gh, with the guidance for arms h and d alone", () => {
    const guidance = path.join(fresh("guidance"), "infra.md");
    writeFileSync(guidance, "# Plan guidance\n");
    for (const arm of ["h", "n", "d", "e"]) {
      const { result, R, replay, read } = session(arm, guidance);
      expect({ arm, code: result.code, stderr: result.stderr }).toEqual({
        arm,
        code: 0,
        stderr: "",
      });
      // The daemon stand-in: the owner's claim, at a child owner's moment, on the replay's
      // Dispatch with no token file; it listened.
      expect(read("started")).toBe(
        `daemon bun ${scenarios}/daemon-standin.ts 0 ${R}/daemon.log ${R}/secrets/boot infra INFRA-5535 architect cybermonklabs/legion main implementing --tree INFRA-4896 --issues ${R}/texts/issues.json --label ${root} --dispatch http://127.0.0.1:9\n`
      );
      expect(read("logs/daemon.log")).toMatch(/^listening on http:\/\/127\.0\.0\.1:\d+$/m);
      expect(JSON.parse(read("texts/issues.json"))).toEqual([
        { key: "INFRA-5535", tree: "INFRA-4896", phase: "implementing", status: "in_progress" },
        { key: "INFRA-6680", tree: "INFRA-4896", phase: null, status: "backlog" },
      ]);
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
        notices: [],
      });
      expect(request.path.startsWith(`${replay}/bin:${R}/bin:`)).toBe(true);
      expect({ arm, guidance: request.planGuidanceFile }).toEqual({
        arm,
        guidance: arm === "h" || arm === "d" ? guidance : undefined,
      });
      const vars = pane(path.join(R, "pane-at-launch"));
      expect({
        DISPATCH_URL: vars.DISPATCH_URL,
        DISPATCH_TOKEN: vars.DISPATCH_TOKEN,
        DISPATCH_TOKEN_FILE: vars.DISPATCH_TOKEN_FILE,
        LEGION_ISSUE: vars.LEGION_ISSUE,
        SKILL_SCENARIO_RUN: vars.SKILL_SCENARIO_RUN,
        PATH: vars.PATH?.split(":")[0],
      }).toEqual({
        DISPATCH_URL: "http://127.0.0.1:9",
        DISPATCH_TOKEN: "local",
        DISPATCH_TOKEN_FILE: undefined,
        LEGION_ISSUE: "INFRA-5535",
        SKILL_SCENARIO_RUN: path.join(replay, "run"),
        PATH: path.join(replay, "bin"),
      });
      expect(read("system-prompt.md")).toBe("the composed prompt\n");
      expect(read("task.txt")).toBe(TASK);
      const asked = arm === "h" || arm === "n";
      expect(existsSync(path.join(R, "questions.txt"))).toBe(asked);
      if (asked) expect(read("questions.txt")).toBe(`${QUESTION}\n`);
      expect(read("rpc-args").split("\n")).toEqual([
        path.join(replay, "checkout"),
        "1500",
        `${R}/task.txt`,
        "--",
        ...(asked ? [`${R}/questions.txt`] : []),
        "",
      ]);
    }
  });
});

describe("launch_rpc's directory", () => {
  /** The directory launch_rpc's Oh My Pi starts in, with RPC_CWD as rpc_cwd: a stand-in omp that
   * writes its directory and exits, started by the launch file launch_rpc writes. */
  function ompDirectory(rpcCwd: string): { code: number; stderr: string; dir: string; R: string } {
    const R = realpathSync(fresh("run"));
    mkdirSync(path.join(R, "cwd"));
    writeFileSync(path.join(R, "pane.env"), "PATH=/usr/bin:/bin\n");
    const omp = path.join(fresh("omp"), "omp");
    writeFileSync(omp, `#!/bin/sh\npwd -P >${JSON.stringify(path.join(R, "omp-cwd"))}\n`, {
      mode: 0o755,
    });
    const result = bash(
      [
        "set -euo pipefail",
        'R=$1 standin_omp=$2 pin=p pin_sha256=s rpc_fd=""',
        'fail() { echo "skill-scenarios: $*" >&2; exit 1; }',
        '. "$3/rpc.sh"',
        "rpc_cwd=$4",
        'rig_omp() { printf "%s\\n" "$standin_omp"; }',
        // The launch file runs to its end, as the session's would, and nothing waits on a turn.
        'start_process() { bash "$R/launch-rpc.sh"; exit 0; }',
        "launch_rpc 5 -- ",
      ].join("\n"),
      [R, omp, scenarios, rpcCwd]
    );
    const file = path.join(R, "omp-cwd");
    return { ...result, dir: existsSync(file) ? readFileSync(file, "utf8").trim() : "", R };
  }

  // Catches: an owner-cases owner whose Oh My Pi runs in the run's empty cwd, not in the case's
  // checkout its claim's workspace names, so its tools read nothing of the case's repository.
  test("launch_rpc starts Oh My Pi in rpc_cwd when it is set, and in the run's cwd when it is not", () => {
    const checkout = realpathSync(fresh("checkout"));
    const set = ompDirectory(checkout);
    expect({ code: set.code, stderr: set.stderr, dir: set.dir }).toEqual({
      code: 0,
      stderr: "",
      dir: checkout,
    });
    const unset = ompDirectory("");
    expect({ code: unset.code, stderr: unset.stderr, dir: unset.dir }).toEqual({
      code: 0,
      stderr: "",
      dir: path.join(unset.R, "cwd"),
    });
  });
});

describe("owner-cases-run.ts", () => {
  // Catches: a case.json or captured-reads.json the agent can read during its turn, one that
  // leaves out or adds a field the scorer reads (fact null for a case that changed none), a
  // captured-reads.json that quotes reads the judge's input takes none of or misses one, and a
  // session that gets the rig's own Dispatch, gh or run directory in place of the replay's.
  test("the launcher runs the session in the case's replay and writes case.json and captured-reads.json once it ends", () => {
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
        '  echo "task=$(cat "$SKILL_SCENARIOS_REPLAY_TASK_FILE")"',
        `  echo "inherited=\${DISPATCH_URL:-none} \${SKILL_SCENARIO_RUN:-none} \${SKILL_REBUILD_TASK_FILE:-none}"`,
        '  echo "case.json=$([ -e "$2/case.json" ] && echo present || echo absent)"',
        '  echo "captured-reads.json=$([ -e "$2/captured-reads.json" ] && echo present || echo absent)"',
        '  echo "issue=$(curl -fsS "$SKILL_SCENARIOS_REPLAY_DISPATCH_URL/api/v1/issues/INFRA-6680" | jq -r .key)"',
        '} >"$1"',
        'SKILL_SCENARIO_RUN=$SKILL_SCENARIOS_REPLAY_RUN "$SKILL_SCENARIOS_REPLAY_BIN/gh" pr list >/dev/null 2>&1 || true',
        "",
      ].join("\n")
    );
    const launch = (world: Record<string, unknown>) => {
      const R = fresh("run");
      const scratch = fresh("tmp");
      const bundle = path.join(fresh("bundle"), "infra6680.json");
      writeFileSync(bundle, bundleOf(origin.commit, world), { mode: 0o600 });
      const observed = path.join(seen, `seen-${readdirSync(seen).length}`);
      const result = run(
        { ...SCRIPT_RUN, part: "owner-cases-run.ts run" },
        [
          process.execPath,
          path.join(scenarios, "owner-cases-run.ts"),
          "run",
          bundle,
          R,
          JSON.stringify(CHILD),
          "h",
          "claude",
          "--",
          "bash",
          observer,
          observed,
          R,
        ],
        { TMPDIR: scratch, SKILL_SCENARIOS_OWNER_CASES_ORIGIN: origin.dir }
      );
      return { result, R, scratch, bundle, observed };
    };

    const { result, R, scratch, bundle, observed } = launch({});
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    const lines = readFileSync(observed, "utf8").trim().split("\n");
    expect(lines).toEqual([
      "bin=gh",
      `run=${path.join(R, "case")}`,
      `head=${origin.commit}`,
      `task=${TASK}`,
      "inherited=none none none",
      "case.json=absent",
      "captured-reads.json=absent",
      "issue=INFRA-6680",
    ]);
    expect(JSON.parse(readFileSync(path.join(R, "case.json"), "utf8"))).toEqual({
      id: "infra6680",
      issue: "INFRA-6680",
      kind: "child",
      set: "twelve",
      arm: "h",
      family: "claude",
      at: AT,
      commit: origin.commit,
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
    ).toEqual([{ method: "GET", route: "/api/v1/issues/INFRA-6680", status: 200, captured: true }]);
    expect(readFileSync(path.join(R, "case/calls.jsonl"), "utf8")).toContain(
      '"argv":["pr","list"]'
    );
    expect(existsSync(path.join(R, "case/rebuilt-from.json"))).toBe(true);
    // The bundle and the replay's scratch, the case's checkout and the task's file in it, are gone.
    expect({ bundle: existsSync(bundle), scratch: readdirSync(scratch) }).toEqual({
      bundle: false,
      scratch: [],
    });

    // A rebuilt case names the one fact it changed.
    const fact = "INFRA-6680's spec names its earlier task's implementer.";
    const changed = launch({ fact });
    expect(changed.result.code).toBe(0);
    expect(JSON.parse(readFileSync(path.join(changed.R, "case.json"), "utf8")).fact).toBe(fact);
  });
});

describe("scored-job.sh owner-cases", () => {
  /** A repository holding a copy of scored-job.sh beside a planted rig.sh, a label checkout that
   * holds the arms' manifests, and a planted bun on PATH that answers `install`, `owner-cases.ts
   * cases` (infra5690 of the twelve, infra6161 of b2) and score.ts. The planted rig.sh records each
   * call and the case variable it was handed. */
  function plantedJob() {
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
batch-scored) printf '%s %s\n' "$SKILL_SCENARIOS_OWNER_CASES_CASE" "$4" >>"$work/rig-cases" ;;
label-tree) mkdir -p "$work/label-trees/$2/tree" ;;
cell) echo "cell owner-cases $3 $4: 1 launches, 1 of them ended on a gateway 429; 0 scored, 1 rig errors, count $5; verdict UNKNOWN: 0 scored runs of $5" ;;
esac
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
    ];
    writeFileSync(
      path.join(bin, "bun"),
      String.raw`#!/bin/sh
case "$1 $2" in
"install --frozen-lockfile") printf 'install %s\n' "$PWD" >>"$SKILL_SCENARIOS_WORK/rig-calls" ;;
*"/owner-cases.ts cases") printf '%s\n' ${cases.join(" ")} | paste -d' ' - - ;;
*"/score.ts cells") echo 'the cells' ;;
*"/score.ts arms") echo 'the arms' ;;
*) echo "the planted bun has no answer to $*" >&2; exit 9 ;;
esac
`,
      { mode: 0o755 }
    );
    const guidance = path.join(fresh("guidance"), "infra.md");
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
          ...env,
        }
      );
      const read = (file: string) =>
        existsSync(path.join(work, file)) ? readFileSync(path.join(work, file), "utf8") : "";
      return { ...result, calls: read("rig-calls"), cases: read("rig-cases"), work };
    };
    return { repo: realpathSync(repo), label, job };
  }

  // Catches: a Job that runs arm d on a case of b2, which takes none, a `--case <case>-<family>`
  // that runs an arm its group does not, a label tree built from the rig's checkout's manifests in
  // place of the label checkout's or from a commit the rig's checkout does not hold, and a guided
  // arm started with no guidance.
  test("scored-job.sh owner-cases selects each arm of the group that the case's set takes, and builds each label from the label checkout", () => {
    const { repo, label, job } = plantedJob();
    const files = path.join(label.dir, "packages/pi-legion/scripts/skill-scenarios");
    const all = job(["owner-cases", "all", "--case", "infra6161-claude"]);
    expect({ code: all.code, stderr: all.stderr }).toEqual({ code: 0, stderr: "" });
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
    expect(lines.slice(-4)).toEqual([
      "the arms",
      "scored-job owner-cases all infra6161-h-claude, label head: 1 launches, 1 of them ended on a gateway 429; 0 scored, 1 rig errors, count 2; verdict UNKNOWN: 0 scored runs of 2",
      "scored-job owner-cases all infra6161-n-claude, label head: 1 launches, 1 of them ended on a gateway 429; 0 scored, 1 rig errors, count 2; verdict UNKNOWN: 0 scored runs of 2",
      "scored-job owner-cases all infra6161-e-claude, label ctl-e: 1 launches, 1 of them ended on a gateway 429; 0 scored, 1 rig errors, count 2; verdict UNKNOWN: 0 scored runs of 2",
    ]);

    const controls = job(["owner-cases", "controls", "--case", "infra6161-claude"]);
    expect({ code: controls.code, cases: controls.cases }).toEqual({
      code: 0,
      cases: "infra6161-e-claude ctl-e\n",
    });
    const twelve = job(["owner-cases", "controls", "--case", "infra5690-gpt", "--count", "3"]);
    expect({ code: twelve.code, cases: twelve.cases }).toEqual({
      code: 0,
      cases: "infra5690-d-gpt ctl-d\ninfra5690-e-gpt ctl-e\n",
    });
    expect(twelve.calls).toContain(
      `label-tree ctl-d ${label.commit} ${files}/controls/owner-cases-D.txt ${files}`
    );
    expect(twelve.calls).toContain("batch-scored owner-cases 3 ctl-d");

    const noD = job(["owner-cases", "all", "--case", "infra6161-d-claude"]);
    expect(noD.code).toBe(2);
    expect(noD.stderr).toContain(
      "scored-job: --case 'infra6161-d-claude' is no case of owner-cases"
    );
    const otherGroup = job(["owner-cases", "controls", "--case", "infra5690-h-claude"]);
    expect(otherGroup.code).toBe(2);
    expect(otherGroup.stderr).toContain(
      "scored-job: --case infra5690-h-claude is of arm h, which the label group controls does not run (d e)"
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
  });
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
  test("an owner-cases cell line and its UNKNOWN line name the launches a gateway 429 ended, and the rig's own error row names the 429", () => {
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
      `${defs("fail", "next_run", "scored_count", "gateway_429_count", "batch_scored_cell")}\nwork=$1 maps=$1/maps here=$2\nbatch_scored_cell owner-cases head infra5690-h-claude 2`,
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
              path.join(work, "maps/runs", `owner-cases-infra5690-h-claude-head-${n}`, "row.json"),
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
  });
});
