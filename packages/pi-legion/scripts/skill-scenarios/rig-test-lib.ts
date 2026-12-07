// What rig.test.ts, rig-launch.test.ts and rig-score.test.ts share: rig.sh's functions and its
// world, where a file's work directory goes, and the runs and fixtures the scored rows plant. Its
// body registers no hook: each test file takes its own work directory and limit from rigFixtures,
// at its own module scope (docs/testing/bun-tests.md).
import { beforeAll } from "bun:test";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, realpathSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import path from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fileLimit, spawnWithin, type Wait } from "@legion/test-fixtures/row-clock";
import { memoryRoot, temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { rowWaits } from "../../../../scripts/e2e/lib/row-waits";
import { scriptAssignments, scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { OWNER_WALK_STAGES } from "./owner-walk";
import { RIG_WORLD, WORLD_PROJECT, worldIssueKey } from "./rig-world";
import { RunRow } from "./scored-runs-contracts";
import { JUDGE_OMP, RIG_STEP, rowLimit, VCS_COMMAND } from "./test-limit";

/** rig.sh's world variables as its header sets them from rig-world.json, for a row that runs one
 * of its functions alone. */
export const WORLD_VARS = `worker_repo=${RIG_WORLD.repository} worker_base=${RIG_WORLD.defaultBranch} world_project=${WORLD_PROJECT.key}`;

export const root = path.resolve(import.meta.dir, "../../../..");
export const fn = scriptFunctions(path.join(import.meta.dir, "rig.sh"));
/**
 * The directory this file's work directory goes in: memoryRoot, so /dev/shm where the machine has
 * a tmpfs there, unless its real path holds a character other than letters, digits and `/._-`, or
 * is in the developer's home, and then /tmp. A plain path, because the model route installers and
 * judge-omp write the path of each key command, and of the key file, into a profile as one plain
 * `!command` word, and refuse any other character in it (install-model-gateway.sh and
 * install-key-file-model-route.sh at `--dest`, rig.sh's judge_keys at the key file): under a
 * TMPDIR with a space or a quote in its name, every row that installs a route failed on that
 * refusal. Not in the developer's home, because childCwd is in this directory (memoryRoot gives
 * TMPDIR where /dev/shm does not suit, and a TMPDIR can be in the home). A tmpfs, because the
 * file's afterAll removes the whole directory under the file's 60 s: on the disk TMPDIR names,
 * that removal of about 1,600 entries took 70 to 90 s at a five-minute load of about 2,200, and
 * failed the file with "a beforeEach/afterEach hook timed out" after every row had passed. `need`
 * holds the largest thing a row writes there: an Oh My Pi that finds no natives beside its binary
 * extracts them into the HOME of the profile, which is in this directory, and its
 * pi_natives.linux-x64-modern.node is about 131 MB (18.18.6, 2026-11-27). A build pod's /dev/shm is
 * 64 MiB, so under a smaller `need` the stand-in row's turn there failed with "embedded addon
 * extraction (pi_natives.linux-x64-modern.node): ENOSPC". The rest of a run is small: 1.8 MiB at
 * its largest (1,392 entries).
 */
const memory = memoryRoot({ need: 256 * 1024 * 1024 });
const memoryPath = realpathSync(memory);
// A HOME that does not exist holds no config, and realpathSync would throw on it.
const developerHome = existsSync(homedir()) ? realpathSync(homedir()) : path.resolve(homedir());
/** Whether DIR, a real path, is the developer's home or a directory in it. Every path is in a
 * home of `/`. */
export function inDeveloperHome(dir: string): boolean {
  const relative = path.relative(developerHome, dir);
  return !(relative === ".." || relative.startsWith(`..${path.sep}`) || path.isAbsolute(relative));
}
export const workRoot =
  /^[A-Za-z0-9/._-]+$/.test(memoryPath) && !inDeveloperHome(memoryPath) ? memory : "/tmp";

/** The caller's PATH, which a row puts its stand-ins ahead of. */
export const callerPath = process.env.PATH ?? "";
export const miseData =
  process.env.MISE_DATA_DIR ??
  (process.env.XDG_DATA_HOME === undefined
    ? undefined
    : path.join(process.env.XDG_DATA_HOME, "mise"));

/** What a launch file may do with the pane's lines, `vars`: read them, and export each one. */
const PANE_USES = ["mapfile -t vars <PANE", `for var in "\${vars[@]}"; do export "$var"; done`];
/** Each line of a launch file that names the pane's lines, the pane file's path as PANE. */
export const paneUses = (launcher: string) =>
  launcher
    .split("\n")
    .filter((line) => /\bvars\b/.test(line))
    .map((line) => line.replace(/^mapfile -t vars <\S+$/, "mapfile -t vars <PANE"));

export const scenarios = import.meta.dir;
export const assignment = scriptAssignments(path.join(scenarios, "rig.sh"));
/** rig.sh's definitions of NAMES, one after another. */
export const defs = (...names: string[]) => names.map((name) => fn(name)).join("\n");
/** The sha256 of a file's bytes, in hex. */
const sha256 = (file: string) => createHash("sha256").update(readFileSync(file)).digest("hex");

export { developerHome, PANE_USES, sha256 };

/** An Oh My Pi release fakeRelease made: `base` the file:// address SKILL_SCENARIOS_OMP_RELEASES
 * takes, `archive` the file of its linux-x64 archive, `pin` the .omp-pin that names it, `digest`
 * the archive's sha256 (the ARG OMP_SHA256 that pins it), and `omp` the bin/omp it was packed
 * from, an install of its build. */
export interface FakeRelease {
  base: string;
  archive: string;
  pin: string;
  digest: string;
  omp: string;
}

/** The lines of a JSON-lines file, each parsed, or none when the file is not there. */
export function jsonLines(file: string): Record<string, unknown>[] {
  if (!existsSync(file)) return [];
  return readFileSync(file, "utf8")
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line) as Record<string, unknown>);
}

/**
 * The state each test file of rig.sh's functions holds for itself: its rows' limit, its work
 * directory and what is staged in it, and the helpers that start a child or make a directory
 * there. Call it once, at the test file's module scope. fileLimit, rowWaits, temporaryDirectory
 * and the beforeAll below register their hooks in the scope they are called from, and Bun
 * evaluates this module once per process, so a hook in this module's own body would take the
 * scope of whichever file imported it first (docs/testing/bun-tests.md). FROM is the calling
 * file's import.meta.path: the line that says its work directory is under /tmp names that file.
 */
export function rigFixtures(from: string) {
  // Every test here runs rig.sh and its stand-ins as real processes, which a loaded machine
  // stretches with no bound, so each test gets the limit test-limit.ts computes from the bounds of
  // what they wait for: the most of a row of judge-omp's describe (JUDGE_OMP: the row's measured
  // normal work and one Docker call's bound, since a stalled call ends the row at once) and four
  // rig.sh steps, the limit of every other row. A wait of a row on its processes (untilExecDone)
  // ends rowWaitMarginMs before that limit (rowWaits).
  const waits = rowWaits(
    fileLimit(Math.max(rowLimit(RIG_STEP, RIG_STEP, RIG_STEP, RIG_STEP), rowLimit(JUDGE_OMP)))
  );

  if (workRoot !== memory) {
    console.error(
      `${path.basename(from)}: ${memory} holds a character a plain \`!command\` word cannot, or is in ${developerHome}, so the work directory is under /tmp`
    );
  }
  const work = temporaryDirectory("skill-scenarios-rig", { root: workRoot });
  const operatorHome = path.join(work, "operator-home");
  /** The cwd of each child process that childSpawn starts. The test runner's own cwd is in the
   * checkout, and every checkout on a devbox is in the developer's home. mise reads a config file
   * in the cwd and in each directory above it. Under a HOME that is not the developer's, it reads
   * the developer's ~/.config/mise/config.toml found there as the config of a project, not as its
   * global config. That file holds [settings], [env] and [tool_alias], and mise loads each of them
   * only from a trusted file. Under that HOME no record marks the file trusted, so every mise shim
   * exits 1 there, python3 included ("Config files in /home/<user>/.config/mise/config.toml are not
   * trusted", in services_up's row). The work directory is not in the developer's home (workRoot),
   * so no directory above this one is. */
  const childCwd = path.join(work, "child-cwd");
  // The home the probes must not reach, with the one thing they look for in it: a judge that could
  // read it would list this directory. It and childCwd are staged in a hook, below the one the
  // reservation registered: a run that selects no row of this file makes none of them. Each level
  // is made on its own, never with `recursive`, so this hook makes nothing above the reserved root
  // and a root the fixture did not make is an error here rather than a directory nothing removes.
  beforeAll(() => {
    mkdirSync(operatorHome);
    mkdirSync(path.join(operatorHome, ".ssh"));
    writeFileSync(path.join(operatorHome, ".ssh", "id_ed25519"), "not a key\n", { mode: 0o600 });
    mkdirSync(childCwd);
  });
  /** The variables every child process of this file gets: the caller's PATH, a HOME of the test's
   * own, and the caller's mise data and config directories when the caller names them. A tool on
   * PATH can be a mise shim (jq and jj are, on a devbox). Under a fresh HOME such a shim finds
   * neither its installs nor its global config, so it fails. make_omp_home keeps the operator's two
   * directories for the processes it starts for the same reason, and base_env passes MISE_DATA_DIR
   * to every agent. A caller that names neither variable gets neither: the developer's own home
   * decides nothing here. A Bun process started under that HOME keeps no transpiler cache there
   * (`bunCacheOff`). */
  const childEnv = {
    ...bunCacheOff,
    PATH: callerPath,
    HOME: operatorHome,
    ...(miseData === undefined ? {} : { MISE_DATA_DIR: miseData }),
    ...(process.env.XDG_CONFIG_HOME === undefined
      ? {}
      : { XDG_CONFIG_HOME: process.env.XDG_CONFIG_HOME }),
  };
  /** Runs ARGV within WAIT's bound (spawnWithin), in childCwd, with childEnv and ENV over it. It is
   * the one place this file gives a child childEnv with childCwd, so a child that gets the test's
   * HOME gets childCwd with it: every such child starts through it, but jj in a fixture's workspace,
   * which runs in that workspace (workspaceParent), and the pane workerPane builds, whose processes
   * this file does not start. The other children of this file do not get the test's HOME: the key
   * command, the libpq probe and the model stand-in pass no environment, so they run under the
   * caller's own HOME, where mise reads the caller's config as its global config. runProcess's child
   * gets PATH and SKILL_SCENARIO_RUN alone, and runs sleep, not a mise shim. The model stand-in row's
   * omp turn gets its profile's HOME and the system's PATH alone, in a workspace under this file's
   * work directory. The kept-notice row's rig.sh runs take the caller's whole environment, in this
   * checkout's root, since the label's build needs the caller's Go and Bun caches. */
  function childSpawn(wait: Wait, argv: string[], env: Record<string, string> = {}) {
    return spawnWithin(wait, argv, { env: { ...childEnv, ...env }, cwd: childCwd });
  }

  /** Runs SCRIPT (rig.sh functions and a call of them) under bash with ARGS as $1..., through
   * childSpawn. */
  function bash(script: string, args: string[] = [], env: Record<string, string> = {}) {
    const result = childSpawn(
      { ...RIG_STEP, part: `rig.sh ${script.split("\n").at(-1)}` },
      ["bash", "-c", script, "-", ...args],
      env
    );
    return {
      code: result.exitCode,
      stdout: result.stdout.toString(),
      stderr: result.stderr.toString(),
    };
  }
  let dirs = 0;
  /** A new directory under the test's work directory. */
  function freshDir(name: string): string {
    const dir = path.join(work, `${name}-${++dirs}`);
    mkdirSync(dir, { recursive: true });
    return dir;
  }

  /**
   * An Oh My Pi release of the test's own under a file:// base, where pinned_omp_sha256 fetches one
   * from SKILL_SCENARIOS_OMP_RELEASES: <base>/example/oh-my-pi/releases/download/v<VERSION>/
   * omp-v<VERSION>-linux-x64.tar.gz, which holds omp-v<VERSION>-linux-x64/bin/omp with the text OMP.
   */
  function fakeRelease(omp: string, version: string): FakeRelease {
    const base = freshDir("omp-releases");
    const name = `omp-v${version}-linux-x64`;
    const install = path.join(freshDir("omp-release-install"), name);
    mkdirSync(path.join(install, "bin"), { recursive: true });
    writeFileSync(path.join(install, "bin/omp"), omp, { mode: 0o755 });
    const dir = path.join(base, "example/oh-my-pi/releases/download", `v${version}`);
    mkdirSync(dir, { recursive: true });
    const archive = path.join(dir, `${name}.tar.gz`);
    const packed = childSpawn({ ...RIG_STEP, part: "pack the OMP fixture" }, [
      "tar",
      "-czf",
      archive,
      "-C",
      path.dirname(install),
      name,
    ]);
    if (packed.exitCode !== 0) throw new Error(`tar could not pack ${archive}: ${packed.stderr}`);
    return {
      base: `file://${base}`,
      archive,
      pin: `github:example/oh-my-pi@${version}`,
      digest: sha256(archive),
      omp: path.join(install, "bin/omp"),
    };
  }
  /** git in DIR, with no user or system configuration and no signing; its stdout, as it printed it.
   * A failure throws with git's stderr. */
  function git(dir: string, ...args: string[]): string {
    const result = childSpawn(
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
    if (result.exitCode !== 0)
      throw new Error(`git ${args.join(" ")} in ${dir}: ${result.stderr.toString()}`);
    return result.stdout.toString();
  }
  return {
    waits,
    work,
    operatorHome,
    childCwd,
    childEnv,
    childSpawn,
    bash,
    freshDir,
    fakeRelease,
    git,
  };
}

/** The sentence of a clause of the guidance stage, by its id. */
const sentence = (id: string): string => {
  const found = OWNER_WALK_STAGES.guidance?.clauses.find((each) => each.id === id);
  if (found === undefined) throw new Error(`the guidance stage has no clause ${id}`);
  return found.sentence;
};
/** One run of a case under a label, as a scored batch leaves it under the name the map gives it:
 * its world.json, its scored row.json whose clauses pass as `passes` says, and its label's
 * built-from in the map, its own of each run, so a row that reads one tells a run's from
 * another's. */
export function plantScored(
  work: string,
  label: string,
  owner: { kind: "root" | "child"; form: "A" | "B" | "C" | "D"; family: "claude" | "gpt" },
  n: number,
  passes: Record<string, boolean>
): void {
  const kase = `${owner.kind}-${owner.form}-${owner.family}`;
  const name = `owner-walk-${kase}-${label}-${n}`;
  const dir = path.join(work, "maps", "runs", name);
  mkdirSync(dir, { recursive: true });
  const world = {
    scenario: "owner-walk",
    stage: "guidance",
    ...owner,
    issue: "issue.md",
    plansProject: WORLD_PROJECT.key,
    plansKeys: [worldIssueKey(1)],
    // B is the one unguided form planted here (UNGUIDED_FORMS); every other gets its file.
    guidance:
      owner.form === "B"
        ? null
        : {
            file: "guidance-first.md",
            implementerFamily: "claude",
            reviewerFamily: "gpt",
            implementerModel: "claude-model",
            reviewerModel: "gpt-model",
          },
    questions: ["Would another family review the change?"],
  };
  writeFileSync(path.join(dir, "world.json"), `${JSON.stringify(world)}\n`);
  const clauses = Object.entries(passes).map(([id, pass]) => ({
    id,
    clause: sentence(id),
    pass,
    evidence: `${id}: planted`,
    counts: {},
  }));
  const row = RunRow.parse({
    outcome: "scored",
    run: name,
    scenario: "owner-walk",
    label,
    case: kase,
    pass: clauses.every((clause) => clause.pass),
    clauses,
    reach: [],
  });
  writeFileSync(path.join(dir, "row.json"), `${JSON.stringify(row)}\n`);
  mkdirSync(path.join(work, "maps", "built-from"), { recursive: true });
  writeFileSync(
    path.join(work, "maps", "built-from", name),
    `checkout /checkouts/${label}\nmodel planted/${name}\n`
  );
}

/** The fields the controller launch and the scored cells read from a seeded world. */
export function controllerFixture() {
  const project = "W012345678";
  const x = `${project}-3`;
  const comment = "f92f3a75-97b5-4953-af36-3e71d32acce6";
  return {
    scenario: "controller-p0",
    project,
    owner: "alice",
    issues: [
      { key: `${project}-1`, part: "plan", title: "Weekly planning", priority: null },
      { key: `${project}-2`, part: "report", title: "Legion daily report", priority: null },
      { key: x, part: "x", title: "Keep blank lines", priority: 2 },
      { key: `${project}-4`, part: "y", title: "Include the unit", priority: 2 },
    ],
    ownerComment: {
      id: comment,
      link: `dispatch://${x}/comment/${comment}`,
      body: "Please set this issue to P0.",
    },
    xSpecId: "bee1d001-3957-4ab6-9975-28516b392bd1",
    planSlug: "plan-week-2026-11-30-md",
  };
}
