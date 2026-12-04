import { beforeAll, describe, expect, test } from "bun:test";
import { createHash, randomBytes } from "node:crypto";
import {
  appendFileSync,
  chmodSync,
  cpSync,
  existsSync,
  lstatSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  realpathSync,
  rmSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { homedir } from "node:os";
import path from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import { fileLimit, spawnWithin, type Wait } from "@legion/test-fixtures/row-clock";
import { memoryRoot, temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { argMaxForceHolds } from "../../../../scripts/e2e/lib/arg-max-force";
import { ownGroup, untilExecDone } from "../../../../scripts/e2e/lib/own-group";
import { procRootOf } from "../../../../scripts/e2e/lib/proc-root";
import { rowWaits } from "../../../../scripts/e2e/lib/row-waits";
import { scriptAssignments, scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { DAEMON_MODULE, workerPane } from "./daemon-pane";
import { headsCases } from "./heads-scenarios";
import { K1_RUN, USAGE_PAGE, USAGE_PAGE_COMPLETE, USAGE_PAGE_LISTED } from "./heads-world";
import { OWNER_WALK_STAGES } from "./owner-walk";
import { RIG_WORLD } from "./rig-world";
import { modelProblem, transcriptModels } from "./scored-runs";
import { RunRow } from "./scored-runs-contracts";
import {
  JUDGE_IMAGE,
  JUDGE_IMAGE_ENVIRONMENT,
  JUDGE_OMP,
  JUDGE_OMP_ENVIRONMENT,
  RIG_STEP,
  rowLimit,
  SCRIPT_RUN,
  VCS_COMMAND,
} from "./test-limit";

/** rig.sh's world variables as its header sets them from rig-world.json, for a row that runs one
 * of its functions alone, and `here`, the directory whose rig-world.json they come from. */
const WORLD_VARS = `here=${import.meta.dir} worker_repo=${RIG_WORLD.repository} worker_base=${RIG_WORLD.defaultBranch}`;

// Every test here runs rig.sh and its stand-ins as real processes, which a loaded machine
// stretches with no bound, so each test gets the limit test-limit.ts computes from the bounds of
// what they wait for: the most of a row of judge-omp's describe (JUDGE_OMP: the row's measured
// normal work and one Docker call's bound, since a stalled call ends the row at once) and four
// rig.sh steps, the limit of every other row. A wait of a row on its processes (untilExecDone)
// ends rowWaitMarginMs before that limit (rowWaits).
const waits = rowWaits(
  fileLimit(Math.max(rowLimit(RIG_STEP, RIG_STEP, RIG_STEP, RIG_STEP), rowLimit(JUDGE_OMP)))
);

// The judge runs in a Docker container; every other row here needs no container. Read once, so
// one warning names docker for the whole file.
const withoutDocker = skipWithout("docker");

// rig.sh's install_model_route, run with the checkout's real installers: the route a label's
// profile reaches Anthropic by, picked by LEGION_E2E_MODEL_ROUTE.
const root = path.resolve(import.meta.dir, "../../../..");
const fn = scriptFunctions(path.join(import.meta.dir, "rig.sh"));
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
function inDeveloperHome(dir: string): boolean {
  const relative = path.relative(developerHome, dir);
  return !(relative === ".." || relative.startsWith(`..${path.sep}`) || path.isAbsolute(relative));
}
const workRoot =
  /^[A-Za-z0-9/._-]+$/.test(memoryPath) && !inDeveloperHome(memoryPath) ? memory : "/tmp";
if (workRoot !== memory) {
  console.error(
    `rig.test.ts: ${memory} holds a character a plain \`!command\` word cannot, or is in ${developerHome}, so the work directory is under /tmp`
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
/** The caller's PATH, which a row puts its stand-ins ahead of. */
const callerPath = process.env.PATH ?? "";
const miseData =
  process.env.MISE_DATA_DIR ??
  (process.env.XDG_DATA_HOME === undefined
    ? undefined
    : path.join(process.env.XDG_DATA_HOME, "mise"));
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

let profiles = 0;
/** A label's profile directory with an empty Oh My Pi home, as make_omp_home leaves it. */
function profileDir(): string {
  const dir = path.join(work, `profile-${++profiles}`);
  mkdirSync(path.join(dir, "home", ".omp"), { recursive: true });
  return dir;
}
function keyFile(mode: number): string {
  const file = path.join(work, `key-${profiles}-${mode.toString(8)}`);
  writeFileSync(file, "sk-ant-rig-test-0000000000000000\n", { mode });
  return file;
}
function route(dir: string, env: Record<string, string>, model = "") {
  const result = childSpawn(
    { ...RIG_STEP, part: "rig.sh install_model_route" },
    [
      "bash",
      "-c",
      `route_model_id=claude-opus-4-8\n${fn("install_model_route")}\n${fn("install_provider_route")}\n${fn("route_config")}\ninstall_model_route "$1" skills-test "$2" "$3"`,
      "-",
      root,
      dir,
      model,
    ],
    env
  );
  return { code: result.exitCode, stderr: result.stderr.toString() };
}

describe("install_model_route", () => {
  test("key-file writes the profile's route, its key command under model-key and its record under key", () => {
    const dir = profileDir();
    const { code, stderr } = route(dir, {
      LEGION_E2E_MODEL_ROUTE: "key-file",
      LEGION_E2E_ANTHROPIC_KEY_FILE: keyFile(0o600),
    });
    expect({ code, stderr: code === 0 ? "" : stderr }).toEqual({ code: 0, stderr: "" });
    const models = readFileSync(
      path.join(dir, "home/.omp/profiles/skills-test/agent/models.yml"),
      "utf8"
    );
    expect(models).toContain(`!exec ${path.join(dir, "model-key", "anthropic-key")}`);
    expect(models).toContain("https://api.anthropic.com");
    const served = spawnWithin({ ...RIG_STEP, part: "the profile's model-key command" }, [
      path.join(dir, "model-key", "anthropic-key"),
    ]);
    expect(served.stdout.toString().trim()).toBe("sk-ant-rig-test-0000000000000000");
    expect(existsSync(path.join(dir, "key", "anthropic-key.log"))).toBe(true);
  });

  test("key-file without LEGION_E2E_ANTHROPIC_KEY_FILE fails, naming the variable", () => {
    const dir = profileDir();
    const { code, stderr } = route(dir, { LEGION_E2E_MODEL_ROUTE: "key-file" });
    expect(code).toBe(1);
    expect(stderr).toContain("LEGION_E2E_ANTHROPIC_KEY_FILE is unset");
    expect(existsSync(path.join(dir, "home/.omp/profiles/skills-test/agent/models.yml"))).toBe(
      false
    );
  });

  test("a key file others can read is refused, and no key command is left behind", () => {
    const dir = profileDir();
    const { code, stderr } = route(dir, {
      LEGION_E2E_MODEL_ROUTE: "key-file",
      LEGION_E2E_ANTHROPIC_KEY_FILE: keyFile(0o644),
    });
    expect(code).not.toBe(0);
    expect(stderr).toContain("group or other can read it");
    expect(existsSync(path.join(dir, "model-key"))).toBe(false);
  });

  /** An operator's models.yml holding the gateway block the provider route names, and another. */
  function providerFile(apiKey: string): string {
    const file = path.join(work, `models-${profiles}.yml`);
    writeFileSync(
      file,
      [
        "providers:",
        "  openai:",
        '    apiKey: "!secrets get --value OPENAI_KEY"',
        "  box-gateway:",
        "    baseUrl: http://gateway.internal.example:4000",
        `    apiKey: "${apiKey}"`,
        "    api: anthropic-messages",
        "    authHeader: true",
        "    models:",
        "      - id: claude-opus-5-5",
        "        thinking:",
        "          mode: anthropic-adaptive",
        "          efforts: [low, high]",
        "",
      ].join("\n")
    );
    return file;
  }

  test("provider copies the named block, its !cat key command as written, with the rig's one model", () => {
    const dir = profileDir();
    const { code, stderr } = route(dir, {
      LEGION_E2E_MODEL_ROUTE: "provider",
      LEGION_E2E_MODEL_PROVIDER_FILE: providerFile("!cat /run/user/1000/box/gateway-key"),
      LEGION_E2E_MODEL_PROVIDER: "box-gateway",
    });
    expect({ code, stderr: code === 0 ? "" : stderr }).toEqual({ code: 0, stderr: "" });
    const agent = path.join(dir, "home/.omp/profiles/skills-test/agent");
    expect(JSON.parse(readFileSync(path.join(agent, "models.yml"), "utf8"))).toEqual({
      providers: {
        "box-gateway": {
          baseUrl: "http://gateway.internal.example:4000",
          apiKey: "!cat /run/user/1000/box/gateway-key",
          api: "anthropic-messages",
          authHeader: true,
          models: [{ id: "claude-opus-4-8" }],
        },
      },
    });
    const config = readFileSync(path.join(agent, "config.yml"), "utf8");
    expect(config).toContain("enabledModels:\n  - box-gateway/claude-opus-4-8\n");
    expect(config).toContain("  - anthropic\n");
    expect(config).toContain("  default: box-gateway/claude-opus-4-8\n");
    expect(config).toContain("  task: box-gateway/claude-opus-4-8\n");
    expect(existsSync(path.join(dir, "model-key"))).toBe(false);
  });

  test("provider with a model the block lists takes the block's own entry for it", () => {
    const dir = profileDir();
    const { code, stderr } = route(
      dir,
      {
        LEGION_E2E_MODEL_ROUTE: "provider",
        LEGION_E2E_MODEL_PROVIDER_FILE: providerFile("!cat /run/user/1000/box/gateway-key"),
        LEGION_E2E_MODEL_PROVIDER: "box-gateway",
      },
      "claude-opus-5-5"
    );
    expect({ code, stderr: code === 0 ? "" : stderr }).toEqual({ code: 0, stderr: "" });
    const agent = path.join(dir, "home/.omp/profiles/skills-test/agent");
    expect(
      JSON.parse(readFileSync(path.join(agent, "models.yml"), "utf8")).providers["box-gateway"]
        .models
    ).toEqual([
      { id: "claude-opus-5-5", thinking: { mode: "anthropic-adaptive", efforts: ["low", "high"] } },
    ]);
    expect(readFileSync(path.join(agent, "config.yml"), "utf8")).toContain(
      "  default: box-gateway/claude-opus-5-5\n"
    );
  });

  // An Oh My Pi config that disables a provider by name disables a models.yml block of that name
  // too, so a box whose gateway block is named `anthropic` would leave the agents no model.
  test("provider whose block is named after a built-in provider leaves that provider enabled", () => {
    const dir = profileDir();
    const file = path.join(work, `models-${profiles}-anthropic.yml`);
    writeFileSync(
      file,
      [
        "providers:",
        "  anthropic:",
        "    baseUrl: http://gateway.internal.example:4000",
        '    apiKey: "!cat /run/user/1000/box/gateway-key"',
        "    api: anthropic-messages",
        "",
      ].join("\n")
    );
    const { code, stderr } = route(dir, {
      LEGION_E2E_MODEL_ROUTE: "provider",
      LEGION_E2E_MODEL_PROVIDER_FILE: file,
      LEGION_E2E_MODEL_PROVIDER: "anthropic",
    });
    expect({ code, stderr: code === 0 ? "" : stderr }).toEqual({ code: 0, stderr: "" });
    const config = readFileSync(
      path.join(dir, "home/.omp/profiles/skills-test/agent/config.yml"),
      "utf8"
    );
    expect(config).toContain("enabledModels:\n  - anthropic/claude-opus-4-8\n");
    expect(config).toContain("disabledProviders:\n  - amazon-bedrock\n");
    expect(config).not.toContain("  - anthropic\n");
  });

  test("provider without LEGION_E2E_MODEL_PROVIDER_FILE fails, naming the variable", () => {
    const dir = profileDir();
    const { code, stderr } = route(dir, {
      LEGION_E2E_MODEL_ROUTE: "provider",
      LEGION_E2E_MODEL_PROVIDER: "box-gateway",
    });
    expect(code).toBe(1);
    expect(stderr).toContain("LEGION_E2E_MODEL_PROVIDER_FILE is unset");
  });

  test("provider refuses a block absent from the file, and one whose key is not read by !cat", () => {
    const missing = route(profileDir(), {
      LEGION_E2E_MODEL_ROUTE: "provider",
      LEGION_E2E_MODEL_PROVIDER_FILE: providerFile("!cat /run/user/1000/box/gateway-key"),
      LEGION_E2E_MODEL_PROVIDER: "elsewhere",
    });
    expect(missing.code).toBe(1);
    expect(missing.stderr).toContain("has no provider block elsewhere");
    const literal = profileDir();
    const inline = route(literal, {
      LEGION_E2E_MODEL_ROUTE: "provider",
      LEGION_E2E_MODEL_PROVIDER_FILE: providerFile("sk-literal-key"),
      LEGION_E2E_MODEL_PROVIDER: "box-gateway",
    });
    expect(inline.code).toBe(1);
    expect(inline.stderr).toContain('does not read its key as "!cat <absolute file>"');
    expect(existsSync(path.join(literal, "home/.omp/profiles/skills-test/agent/models.yml"))).toBe(
      false
    );
  });

  test("an unknown route fails, naming the three it takes", () => {
    const dir = profileDir();
    const { code, stderr } = route(dir, { LEGION_E2E_MODEL_ROUTE: "bedrock" });
    expect(code).toBe(1);
    expect(stderr).toContain("it is gateway, key-file or provider");
  });
});

// The key-file route's key command reads the operator's key for as long as it exists
// (install-key-file-model-route.sh: the caller removes --key-dir on every exit that keeps no
// profile). A setup that stops after the route is installed leaves no profile to use it.
describe("a setup that fails after install_model_route", () => {
  /** A checkout whose plugin installer and home maker do nothing, with the real key-file route. */
  function checkout(): string {
    const co = freshDir("route-checkout");
    mkdirSync(path.join(co, "scripts/e2e/lib"), { recursive: true });
    mkdirSync(path.join(co, "skills/asd-ste100"), { recursive: true });
    writeFileSync(path.join(co, "skills/asd-ste100/SKILL.md"), "# STE\n");
    writeFileSync(path.join(co, ".omp-pin"), "omp@pin\n");
    // The real key-file route, with the libs it sources: model-endpoint.sh for its base URL's
    // check, and omp-home.sh for the line that shuts the setup wizard, whose make_omp_home is then
    // replaced by one that only makes the home's .omp.
    for (const file of ["install-key-file-model-route.sh", "model-endpoint.sh", "omp-home.sh"]) {
      cpSync(path.join(root, "scripts/e2e/lib", file), path.join(co, "scripts/e2e/lib", file));
    }
    appendFileSync(
      path.join(co, "scripts/e2e/lib/omp-home.sh"),
      'make_omp_home() { mkdir -p "$1/.omp"; }\n'
    );
    writeFileSync(path.join(co, "scripts/e2e/lib/install-plugin-profile.sh"), "exit 0\n");
    return co;
  }
  const routeEnv = () => ({
    LEGION_E2E_MODEL_ROUTE: "key-file",
    LEGION_E2E_ANTHROPIC_KEY_FILE: keyFile(0o600),
  });

  // Catches: a label profile that fails after its route is installed (here the superpowers probe)
  // and keeps a key command that still reads the operator's key.
  test("cmd_profile removes the label's model-key and marks nothing ready", () => {
    const work = freshDir("route-work");
    const script = [
      "set -euo pipefail",
      ...[
        "fail",
        "label_dir",
        "on_exit",
        "drop_unready_keys",
        "install_model_route",
        "route_model_line",
        "cmd_profile",
      ].map(fn),
      "checkout_commit() { printf 'fixture parents=base\\n'; }",
      "install_superpowers() { fail 'the superpowers probe failed'; }",
      'work=$1 maps=$1/maps; cmd_profile probe "$2"',
    ].join("\n");
    const failed = bash(script, [work, checkout()], {
      ...routeEnv(),
      SKILL_SCENARIOS_SUPERPOWERS: "set",
    });
    expect(failed.code).toBe(1);
    expect(failed.stderr).toContain("the superpowers probe failed");
    // The profile's directory has a random name, and the map's link names the label.
    const P = realpathSync(path.join(work, "maps/profiles/probe"));
    expect(path.relative(realpathSync(work), P)).toMatch(/^profiles\/[0-9a-f]{16}$/);
    expect(existsSync(path.join(P, "home/.omp/profiles/skills/agent/models.yml"))).toBe(true);
    expect(existsSync(path.join(P, "model-key"))).toBe(false);
    expect(existsSync(path.join(P, "ready"))).toBe(false);

    // The same setup that succeeds keeps its key command: a ready profile uses it.
    const kept = freshDir("route-work");
    const ok = bash(
      script.replace("fail 'the superpowers probe failed'", ":"),
      [kept, checkout()],
      {
        ...routeEnv(),
        SKILL_SCENARIOS_SUPERPOWERS: "set",
      }
    );
    expect({ code: ok.code, stderr: ok.stderr }).toEqual({ code: 0, stderr: "" });
    const keptProfile = realpathSync(path.join(kept, "maps/profiles/probe"));
    expect(existsSync(path.join(keptProfile, "model-key/anthropic-key"))).toBe(true);
    expect(existsSync(path.join(keptProfile, "ready"))).toBe(true);
  });

  /** judge_profiles and its helpers, called on the checkout $1 and the work directory $2. A row
   * puts an install_model_route definition before it. */
  const judgeProfiles = [
    "set -euo pipefail",
    ...["fail", "on_exit", "drop_unready_keys", "judge_profiles"].map(fn),
    "checkout_commit() { printf 'fixture parents=base\\n'; }",
    "root=$1; work=$2; judge_model=fixture; judge_thinking=high; judge_profiles",
  ].join("\n");

  // Catches: a judge-profile build that fails at its second profile and keeps the first one's key
  // command.
  test("judge_profiles removes both profiles' model-key and marks nothing ready", () => {
    const work = freshDir("judge-route-work");
    // The bare profile's route cannot be installed, after the ste profile's is.
    const script = [
      fn("install_model_route").replace("install_model_route()", "installed_route()"),
      'install_model_route() { [ "$2" != judge-bare ] || { echo "no route for bare" >&2; return 1; }; installed_route "$@"; }',
      judgeProfiles,
    ].join("\n");
    const failed = bash(script, [checkout(), work], routeEnv());
    expect(failed.code).toBe(1);
    expect(failed.stderr).toContain("the judge's model route (key-file) could not be installed");
    const dir = path.join(work, "judge-profiles");
    expect(readFileSync(path.join(dir, "bare/install.log"), "utf8")).toBe("no route for bare\n");
    expect(existsSync(path.join(dir, "ste/home/.omp/profiles/judge-ste/agent/models.yml"))).toBe(
      true
    );
    expect(existsSync(path.join(dir, "ste/model-key"))).toBe(false);
    expect(existsSync(path.join(dir, "bare/model-key"))).toBe(false);
    expect(existsSync(path.join(dir, "ready"))).toBe(false);
  });

  // Catches: a judge profile that needs jj. No Oh My Pi and no jj runs under a judge's HOME on this
  // host, yet a home made by make_omp_home read the operator's jj config, so judge-omp failed on a
  // machine with no jj on PATH ("make_omp_home failed for the judge's ste profile"). Here the
  // checkout's omp-home.sh is the real one, and the only jj on PATH records its call and fails.
  test("judge_profiles builds both profiles and runs no jj", () => {
    const work = freshDir("judge-nojj-work");
    const co = checkout();
    cpSync(
      path.join(root, "scripts/e2e/lib/omp-home.sh"),
      path.join(co, "scripts/e2e/lib/omp-home.sh")
    );
    const bin = freshDir("judge-nojj-bin");
    const calls = path.join(bin, "jj-calls");
    writeFileSync(
      path.join(bin, "jj"),
      `#!/bin/sh\necho "$*" >>'${calls}'\necho "jj: not on this machine" >&2\nexit 127\n`,
      { mode: 0o755 }
    );
    const built = bash(`${fn("install_model_route")}\n${judgeProfiles}`, [co, work], {
      ...routeEnv(),
      PATH: `${bin}:${callerPath}`,
    });
    expect({ code: built.code, stderr: built.stderr }).toEqual({ code: 0, stderr: "" });
    expect(existsSync(calls)).toBe(false);
    const dir = path.join(work, "judge-profiles");
    for (const kind of ["ste", "bare"]) {
      expect(
        existsSync(path.join(dir, `${kind}/home/.omp/profiles/judge-${kind}/agent/models.yml`))
      ).toBe(true);
    }
    expect(
      existsSync(
        path.join(dir, "ste/home/.omp/profiles/judge-ste/agent/skills/asd-ste100/SKILL.md")
      )
    ).toBe(true);
    expect(existsSync(path.join(dir, "ready"))).toBe(true);
  });
});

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

// Catches: a child of this file that starts in the test runner's cwd, or a work directory in the
// developer's home. Either way the developer's home is above the child's cwd, where a mise shim
// run under the test's HOME exits 1 (childCwd). Every child that gets the test's HOME starts
// through childSpawn, and bash() is one of them, so this row holds each one. CI's PATH holds no
// mise shim, so services_up's row passes in CI either way. Without childCwd this row fails in CI
// too, because a runner's checkout is in the runner's home.
test("a child of this file starts in childCwd, outside the developer's home", () => {
  const cwd = realpathSync(childCwd);
  expect(bash("pwd -P")).toEqual({ code: 0, stdout: `${cwd}\n`, stderr: "" });
  expect({ cwd, inDeveloperHome: inDeveloperHome(cwd) }).toEqual({ cwd, inDeveloperHome: false });
});

// cmd_profile records the label's commit in built-from with checkout_commit. A git worktree holds
// no .jj, and jj alone printed an empty commit line for it.
describe("checkout_commit", () => {
  const git = (dir: string, ...args: string[]) => {
    const result = childSpawn({ ...VCS_COMMAND, part: `git ${args.join(" ")}` }, [
      "git",
      "-C",
      dir,
      "-c",
      "user.name=Rig Test",
      "-c",
      "user.email=rig@example.invalid",
      "-c",
      "commit.gpgsign=false",
      ...args,
    ]);
    if (result.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr}`);
    return result.stdout.toString().trim();
  };
  function gitCheckout() {
    const dir = freshDir("git-checkout");
    git(dir, "init", "-q", "-b", "main");
    writeFileSync(path.join(dir, "a.txt"), "a\n");
    git(dir, "add", "-A");
    git(dir, "commit", "-qm", "first");
    const first = git(dir, "rev-parse", "HEAD");
    writeFileSync(path.join(dir, "b.txt"), "b\n");
    git(dir, "add", "-A");
    git(dir, "commit", "-qm", "second");
    return { dir, first, head: git(dir, "rev-parse", "HEAD") };
  }
  const commit = (dir: string) => bash(`${fn("checkout_commit")}\ncheckout_commit "$1"`, [dir]);

  // Catches: a checkout_commit that reads jj alone (an empty line for git), or names no parents.
  test("a clean git checkout prints its HEAD and HEAD's parents", () => {
    const { dir, first, head } = gitCheckout();
    expect(commit(dir)).toEqual({ code: 0, stdout: `${head} parents=${first}\n`, stderr: "" });
  });

  // Catches: a built-from that names a commit the label's files do not match.
  test("a git checkout with a change git status lists is marked dirty", () => {
    const { dir, first, head } = gitCheckout();
    writeFileSync(path.join(dir, "a.txt"), "changed\n");
    expect(commit(dir).stdout).toBe(`${head} parents=${first} dirty\n`);
  });

  // Catches: a checkout_commit that hides a failed read, which cmd_profile would record as an
  // empty commit line.
  test("a directory that is no checkout fails", () => {
    expect(commit(freshDir("no-checkout")).code).not.toBe(0);
  });
});

// cmd_live_read reads every path skill_reads prints. A skill can hold examples/ beside
// references/ (asd-ste100 holds examples/), and a read of SKILL.md and references/ alone left
// examples/ unread.
describe("skill_reads", () => {
  function checkout() {
    const co = freshDir("skills-checkout");
    const skill = path.join(co, "skills", "demo");
    for (const file of [
      "SKILL.md",
      "references/rules.md",
      "examples/before-after.md",
      "examples/data.json",
      "LICENSE",
    ]) {
      mkdirSync(path.dirname(path.join(skill, file)), { recursive: true });
      writeFileSync(path.join(skill, file), `${file}\n`);
    }
    return co;
  }
  const reads = (co: string, skill: string) =>
    bash(`${fn("fail")}\n${fn("skill_reads")}\nskill_reads "$1" "$2"`, [co, skill]);

  // Catches: a list that leaves examples/ out, or reads a file that is not markdown.
  test("SKILL.md first, then every other markdown file in byte order", () => {
    expect(reads(checkout(), "demo")).toEqual({
      code: 0,
      stdout: [
        "skill://demo",
        "skill://demo/examples/before-after.md",
        "skill://demo/references/rules.md",
        "",
      ].join("\n"),
      stderr: "",
    });
  });

  // Catches: a live read of a skill the checkout does not have, which reads nothing and passes.
  test("a skill the checkout lacks fails, naming it", () => {
    const co = checkout();
    const { code, stderr } = reads(co, "absent");
    expect(code).toBe(1);
    expect(stderr).toContain(`${co} has no skill absent`);
  });
});

// Oh My Pi walks a run's cwd's ancestors for a project `.omp`, past the run's own HOME. Under a
// work directory below the operator's HOME, a live read loaded the operator's plugins from
// $HOME/.omp in place of the label's packed ones, and nothing scored that as a failure.
describe("omp_ancestor", () => {
  const ancestor = (dir: string) => bash(`${fn("omp_ancestor")}\nomp_ancestor "$1"`, [dir]);

  // Catches: a check that misses a `.omp` above the work directory, the measured case.
  test("names the nearest ancestor that holds .omp", () => {
    const top = freshDir("omp-above");
    mkdirSync(path.join(top, ".omp"));
    const work = path.join(top, "a", "work");
    expect(ancestor(work)).toEqual({ code: 0, stdout: `${top}/.omp\n`, stderr: "" });
  });

  // Catches: a check that starts at the parent and so misses the work directory's own `.omp`.
  test("the work directory's own .omp counts", () => {
    const work = freshDir("omp-self");
    writeFileSync(path.join(work, ".omp"), "");
    expect(ancestor(work).stdout).toBe(`${work}/.omp\n`);
  });

  // Catches: a check that refuses every work directory.
  test("prints nothing and fails when no ancestor holds .omp", () => {
    expect(ancestor(path.join(freshDir("omp-none"), "work"))).toEqual({
      code: 1,
      stdout: "",
      stderr: "",
    });
  });

  // Catches: a rig.sh that defines the check and never runs it.
  test("rig.sh refuses such a work directory before it makes it, naming the .omp", () => {
    const top = freshDir("omp-rig");
    mkdirSync(path.join(top, ".omp"));
    const work = path.join(top, "work");
    const result = childSpawn(
      { ...RIG_STEP, part: "rig.sh score" },
      ["bash", path.join(import.meta.dir, "rig.sh"), "score"],
      { SKILL_SCENARIOS_WORK: work }
    );
    expect(result.exitCode).toBe(1);
    expect(result.stderr.toString()).toContain(`${top}/.omp`);
    expect(existsSync(work)).toBe(false);
  });
});

// A spec-writing or spec-rewrite batch takes one run, numbered one above the highest run of its
// scenario and label in the map, so a later batch never replaces an earlier run (cmd_run replaces a
// run of its name).
describe("next_run", () => {
  const next = (work: string, scenario: string, label: string) =>
    bash(`${fn("next_run")}\nwork=$1 maps=$1/maps\nnext_run "$2" "$3"`, [work, scenario, label]);

  // Catches: numbering that starts over at 1 and so overwrites run 1, or that counts directories
  // instead of reading their numbers.
  test("one above the highest number of the scenario and label", () => {
    const work = freshDir("numbering");
    for (const run of [
      "spec-writing-s1-1",
      "spec-writing-s1-10",
      "spec-writing-s1-x-4",
      "spec-writing-s1-2-7",
      "spec-rewrite-s1-30",
      "spec-writing-main-40",
    ])
      mkdirSync(path.join(work, "maps", "runs", run), { recursive: true });
    writeFileSync(path.join(work, "maps", "runs", "spec-writing-s1-99"), "");
    expect(next(work, "spec-writing", "s1")).toEqual({ code: 0, stdout: "11\n", stderr: "" });
  });

  // Catches: a first batch that fails because $work/maps/runs does not exist yet.
  test("1 when the label has no run of the scenario", () => {
    expect(next(freshDir("numbering-empty"), "spec-rewrite", "s1").stdout).toBe("1\n");
  });
});

// A batch given SKILL_SCENARIOS_POSTGRES_URL makes each run's database on that server
// (own_dispatch), and names the server in its notes, its failures and each run's dispatch.json.
describe("safe_url", () => {
  const pgUrl = path.join(root, "packages/envoy/scripts/lib/pg-url.sh");
  // Catches: a note, a failure message or a run's dispatch.json that prints the password of a
  // server the operator gave, in a Postgres URL's user info as libpq reads it (to the first `@`,
  // a `?` in the password included), in its `password=` or `sslpassword=` parameter (its key
  // percent-decoded, as libpq reads `%70assword=`), or in a NATS
  // URL's user info as Go's net/url reads it (to the last `@`), or the whole of a NATS token (user
  // info with no `:`, which nats.go sends as the token); a query left with a dangling `?`
  // or `&`; a safe_url that changes a URL with no password in it; and a URL pg-url.sh refuses (a
  // raw `@` in its hosts) printed as it is, where safe_url prints a placeholder.
  test("safe_url drops the password of a URL and keeps the rest", () => {
    expect(
      bash(`. ${JSON.stringify(pgUrl)}\n${fn("safe_url")}\nfor url; do safe_url "$url"; done`, [
        "postgres://u:p@h:1/d",
        "postgres://u@h:1/d",
        "nats://127.0.0.1:4222",
        "postgres://u:?@127.0.0.1:5433/legion_test",
        "postgres://u@localhost:5432@10.1.2.3/db",
        "postgres://u@127.0.0.1:5433/d?sslmode=disable&password=p&application_name=x",
        "postgresql://u@127.0.0.1:5433/d?sslpassword=p",
        "postgres://u:p@127.0.0.1:5433/d?password=p&sslmode=disable",
        "nats://u:p@ss@127.0.0.1:4222",
        "postgres://u@127.0.0.1:5433/d?%70assword=p&sslmode=disable",
        "nats://tok3n@127.0.0.1:4222/p?q",
      ])
    ).toEqual({
      code: 0,
      stdout:
        "postgres://u@h:1/d\npostgres://u@h:1/d\nnats://127.0.0.1:4222\n" +
        "postgres://u@127.0.0.1:5433/legion_test\n" +
        "<a Postgres URL pg-url.sh refuses>\n" +
        "postgres://u@127.0.0.1:5433/d?sslmode=disable&application_name=x\n" +
        "postgresql://u@127.0.0.1:5433/d\n" +
        "postgres://u@127.0.0.1:5433/d?sslmode=disable\n" +
        "nats://u@127.0.0.1:4222\n" +
        "postgres://u@127.0.0.1:5433/d?sslmode=disable\n" +
        "nats://127.0.0.1:4222/p?q\n",
      stderr: "-: refused a Postgres URL: a host holds a raw @ (the URL is not printed)\n",
    });
  });
});

// services_up reads a given SKILL_SCENARIOS_POSTGRES_URL before anything connects to that server
// or the batch writes the URL anywhere. python3 with libpq: its guards read the URL with this
// host's libpq (scripts/e2e/lib/loopback-dsn.py), which refuses every URL where it finds none.
const withoutPython = skipWithout("python3");
const withoutLibpq =
  !withoutPython &&
  Bun.spawnSync([
    "python3",
    "-c",
    "import ctypes.util, sys; sys.exit(ctypes.util.find_library('pq') is None)",
  ]).exitCode !== 0;
if (withoutLibpq) {
  console.warn(
    `Skipped the services_up rows in ${import.meta.path}. services_up reads a given Postgres ` +
      `URL with libpq, and ctypes.util.find_library("pq") finds none on this host; install libpq5.`
  );
}
describe.skipIf(withoutPython || withoutLibpq)("services_up", () => {
  const pgUrl = path.join(root, "packages/envoy/scripts/lib/pg-url.sh");
  const loopbackDsn = path.join(root, "scripts/e2e/lib/loopback-dsn.sh");
  /** services_up given URL and a NATS, in a services directory of its own, with a psql first on
   * PATH that appends to psql.log each time it runs. until_true runs its command once, so a URL
   * that passed every check would reach psql at once. Answers services_up's status and standard
   * error, whether psql ran, and what the services directory holds. */
  function up(url: string) {
    const dir = freshDir("services-up");
    const bin = path.join(dir, "bin");
    const log = path.join(dir, "psql.log");
    const services = path.join(dir, "services");
    mkdirSync(bin);
    mkdirSync(services);
    writeFileSync(path.join(bin, "psql"), `#!/bin/sh\necho ran >>${JSON.stringify(log)}\n`, {
      mode: 0o755,
    });
    const result = bash(
      `set -euo pipefail\n. "$1"\n. "$2"\n${fn("fail")}\n${fn("given_services")}\n` +
        `${fn("safe_url")}\n${fn("pg_sql")}\n${fn("services_up")}\n` +
        `until_true() { shift 2; "$@"; }\n` +
        `S=$3\nservices_env=$S/env\nservices_postgres=$S/postgres-url\nservices_up`,
      [pgUrl, loopbackDsn, services],
      {
        PATH: `${bin}:${callerPath}`,
        SKILL_SCENARIOS_POSTGRES_URL: url,
        SKILL_SCENARIOS_NATS_URL: "nats://127.0.0.1:4222",
      }
    );
    return {
      code: result.code,
      stderr: result.stderr,
      psqlRan: existsSync(log),
      written: readdirSync(services),
    };
  }
  const host = (name: string) =>
    `SKILL_SCENARIOS_POSTGRES_URL must name 127.0.0.1, localhost or ::1: libpq reads the host ${name}, and each run creates a database there`;
  const sslpassword =
    "SKILL_SCENARIOS_POSTGRES_URL holds an sslpassword parameter, a client key's passphrase, whose value this line does not print: pg_sql takes only the password out of the URL it gives psql, so psql's arguments, which every user of this machine can read, would hold the passphrase";

  // Catches: a services_up that connects to, or writes into its services file, a given URL that
  // its checks refuse, because a check is gone or runs after the write or the first psql: a host
  // that is not loopback, the `localhost?x@evil.example` shape whose host libpq reads as
  // evil.example (scripts/e2e/lib/loopback-dsn.sh), a key=value connection string, an
  // `sslpassword` parameter (its key percent-decoded too), a URL pg-url.sh refuses (a raw `@` in
  // its path, which pg-url.sh names on its own line first), and a value run_database_url refuses
  // to write into each run's connection string (a newline, which it refuses in a password the same
  // way). Each refusal is the one its own check prints, and holds no password.
  test("refuses a URL the runs cannot use before psql runs or the URL is written", () => {
    for (const [url, refusal, before = ""] of [
      ["postgres://u:p@db.example:5432/postgres", host("db.example")],
      ["postgres://localhost?x:p@evil.example:5432/postgres", host("evil.example")],
      [
        "host=127.0.0.1 port=5432 user=u password=p dbname=postgres",
        "SKILL_SCENARIOS_POSTGRES_URL is not a postgres:// or postgresql:// URL: the batch names the server in its notes and in each run's dispatch.json, and it can take a password out of a URL alone, never out of a key=value connection string",
      ],
      ["postgres://u:p@127.0.0.1:5432/postgres?sslmode=require&sslpassword=x", sslpassword],
      ["postgresql://u@localhost:5432/postgres?%73slpassword=x&sslmode=require", sslpassword],
      [
        "postgres://u@127.0.0.1:5432/post@gres",
        "SKILL_SCENARIOS_POSTGRES_URL is a URL pg-url.sh refuses, for the reason on the line above: pg_sql and safe_url take its password out with pg-url.sh, so the batch could neither reach that server nor name it",
        "-: refused a Postgres URL: an @ sits between the first / and the ? (the URL is not printed)\n",
      ],
      [
        "postgres://u@localhost:5432/postgres?application_name=x%0A",
        "SKILL_SCENARIOS_POSTGRES_URL gives application_name U+000A, a character that does not print: it reaches the rewritten connection string, where a caller writes that string into a file, and this refusal prints no value that holds one",
      ],
    ]) {
      expect({ url, ...up(url) }).toEqual({
        url,
        code: 1,
        stderr: `${before}skill-scenarios: ${refusal}\n`,
        psqlRan: false,
        written: [],
      });
    }
  });
});

// run_env_pids names each process whose environment carries a run under DIR, with its start time,
// for the exit handlers' stop_env_processes. It walks every process's environment, so a machine
// whose /proc/<pid>/environ entries together pass ARG_MAX must not hand them to grep as its
// arguments: past about 80,000 processes grep could not start, and the run had nothing to stop.
// perl: each row's processes and harness start through ownGroup (scripts/e2e/lib/own-group.ts).
const withoutPerl = skipWithout("perl");
describe.skipIf(withoutPerl)("run_env_pids and stop_env_processes", () => {
  const force = path.join(root, "scripts/e2e/lib/arg-max-force.sh");
  const processTree = path.join(root, "scripts/e2e/lib/process-tree.sh");
  const start = (pid: number) =>
    readFileSync(`/proc/${pid}/stat`, "utf8")
      .replace(/^.*\) /, "")
      .split(" ")[19];
  // Each row's run process and its harness shell run in process groups of their own (ownGroup,
  // scripts/e2e/lib/own-group.ts): stop_env_processes stops what it ends, and a stopped member of
  // the test runner's own group hangs the runner up where that group is orphaned, as in a Legion pod.
  // Each row waits until its run process has finished its exec of sleep (untilExecDone) before it
  // walks: the process then leads its own group, and its environment, where the walk finds the
  // run's mark, is laid out. Inside the exec the exe link names sleep while the environment still
  // reads empty, so the sweep row, which waited on the exe link alone, named nothing on a loaded CI
  // runner, stopped nothing, and waited on its sleep until Bun's bound. The walk reads `proc_root`,
  // a proc root of the row's run process alone (scripts/e2e/lib/proc-root.ts), so a row's time is
  // its own and not the host's process count.
  const runProcess = (dir: string) =>
    Bun.spawn(ownGroup(["sleep", "60"]), {
      env: { PATH: process.env.PATH ?? "", SKILL_SCENARIO_RUN: path.join(dir, "run-1") },
      stdout: "ignore",
      stderr: "ignore",
    });
  const groupBash = (script: string, args: string[], procRoot: string) => {
    const result = childSpawn(
      { ...RIG_STEP, part: "rig.sh stop_env_processes" },
      ownGroup(["bash", "-c", script, "-", ...args]),
      {
        proc_root: procRoot,
      }
    );
    return {
      code: result.exitCode,
      stdout: result.stdout.toString(),
      stderr: result.stderr.toString(),
    };
  };

  // Catches: a walk that hands grep every /proc/<pid>/environ at once, which under the force
  // (scripts/e2e/lib/arg-max-force.sh) cannot start and names nothing. The force cannot hold under
  // gVisor (a Legion pod's kernel): there the row is skipped, by that name (argMaxForceHolds).
  test.skipIf(!argMaxForceHolds())(
    "names a process of the run, with its start time, where a program handed every /proc/<pid>/environ would not start",
    async () => {
      const dir = freshDir("env-pids");
      const scratch = freshDir("env-pids-scratch");
      const run = runProcess(dir);
      try {
        await untilExecDone(run.pid, "sleep", waits.end());
        const old = 'grep -lzsF -e "SKILL_SCENARIO_RUN=$2" "$proc_root"/[0-9]*/environ';
        const forced = groupBash(
          `set -euo pipefail\n. ${JSON.stringify(force)}\n. ${JSON.stringify(processTree)}\n${fn("run_env_pids")}\narg_max_force environ 6144 "$1" ${JSON.stringify(old)}\nrun_env_pids "$2"`,
          [scratch, dir],
          procRootOf(scratch, [run.pid])
        );
        expect(forced).toEqual({ code: 0, stdout: `${run.pid} ${start(run.pid)}\n`, stderr: "" });
      } finally {
        run.kill("SIGKILL");
      }
    }
  );

  // stopScript is a shell that sources the rig's process walks and runs BODY, for DIR in $1.
  const stopScript = (body: string) =>
    `set -euo pipefail\nroot=${JSON.stringify(root)} work=$1 evidence=$1 timeout_hook=\nnote() { :; }\nfail() { exit 1; }\n. ${JSON.stringify(path.join(root, "scripts/e2e/lib/rig.sh"))}\n${fn("stop_env_processes")}\n${fn("run_env_pids")}\n${body}`;

  // Catches: a stop_env_processes that does not end what its walk names. The loop that ends each
  // process, held to its start and its mark, is kill_held (scripts/e2e/lib/process-tree.sh), the
  // run's sweep's own; its rows, a pid that passed to another process and a parent that exits after
  // the freeze, are run-processes.test.ts's, and are not written a second time here.
  test("stops each process of the run its walk names, with the run's sweep's own loop", async () => {
    const dir = freshDir("env-stop");
    const run = runProcess(dir);
    await untilExecDone(run.pid, "sleep", waits.end());
    try {
      const own = groupBash(
        stopScript(`stop_env_processes "$1"; echo "status $?"`),
        [dir],
        procRootOf(dir, [run.pid])
      );
      expect(own).toEqual({ code: 0, stdout: "status 0\n", stderr: "" });
      expect(await run.exited).not.toBe(0);
      expect(run.signalCode).toBe("SIGKILL");
    } finally {
      run.kill("SIGKILL");
    }
  });

  // Catches: a stop_env_processes that stops nothing when the exit trap of a run that failed runs
  // it. There bash's bare `exit` in a process substitution exits with the status the trap was
  // entered with, so the walk read xargs as exiting 1 after every failed run and named no process
  // (procs_naming, scripts/e2e/lib/process-tree.sh). A walk of a busy machine always meets a batch
  // of entries with no match (xargs 123), and only then hands a status out through that `exit`;
  // this row's proc root fits one batch that matches, so a grep that prints what the real one
  // prints and then answers as such a batch does stands in for the rest of the machine. The trap
  // runs inside `fail`, whose arguments are not the script's, so it names the run by $work.
  test("stops each process of the run from the exit trap of a run that failed", async () => {
    const dir = freshDir("env-stop-failed");
    const busy = freshDir("env-stop-busy");
    writeFileSync(path.join(busy, "grep"), `#!/bin/sh\n/usr/bin/grep "$@"\nexit 1\n`, {
      mode: 0o755,
    });
    const run = runProcess(dir);
    await untilExecDone(run.pid, "sleep", waits.end());
    try {
      const failed = groupBash(
        stopScript(
          `export PATH=${JSON.stringify(busy)}:$PATH\ntrap 'stop_env_processes "$work"; echo "status $?"' EXIT\nfail`
        ),
        [dir],
        procRootOf(dir, [run.pid])
      );
      expect(failed).toEqual({ code: 1, stdout: "status 0\n", stderr: "" });
      expect(await run.exited).not.toBe(0);
      expect(run.signalCode).toBe("SIGKILL");
    } finally {
      run.kill("SIGKILL");
    }
  });
});

// cmd_batch and cmd_run read SKILL_SCENARIOS_SOURCE through source_dir before they start anything.
describe("source_dir", () => {
  function work(files: string[]) {
    const dir = freshDir("sources");
    mkdirSync(path.join(dir, "sources", "acme-1"), { recursive: true });
    for (const file of files) writeFileSync(path.join(dir, "sources", "acme-1", file), "x\n");
    return dir;
  }
  const sourceDir = (dir: string, scenario: string, name: string) =>
    bash(`${fn("fail")}\n${fn("source_dir")}\nwork=$1\nsource_dir "$2" "$3"`, [
      dir,
      scenario,
      name,
    ]);
  const full = ["title.txt", "messages.md", "asks.json"];

  // Catches: a spec-rewrite run seeded from a source with no old spec, which seed.ts would refuse
  // only after the batch started its services.
  test("spec-rewrite refuses a source without old-spec.md, naming it", () => {
    const dir = work(full);
    const { code, stderr } = sourceDir(dir, "spec-rewrite", "acme-1");
    expect(code).toBe(1);
    expect(stderr).toContain(`the source ${dir}/sources/acme-1 has no old-spec.md`);
  });

  // Catches: a spec-writing run refused for want of an old spec it never reads.
  test("spec-writing takes the same source, and prints its directory", () => {
    const dir = work(full);
    expect(sourceDir(dir, "spec-writing", "acme-1")).toEqual({
      code: 0,
      stdout: `${dir}/sources/acme-1\n`,
      stderr: "",
    });
    expect(sourceDir(work([...full, "old-spec.md"]), "spec-rewrite", "acme-1").code).toBe(0);
  });

  // Catches: a run that starts on a source missing a file seed.ts reads, or a name that leaves
  // $work/sources.
  test("refuses an unset name, a path, and a source missing a file", () => {
    const dir = work(["title.txt", "asks.json"]);
    expect(sourceDir(dir, "spec-writing", "").stderr).toContain("SKILL_SCENARIOS_SOURCE is unset");
    expect(sourceDir(dir, "spec-writing", "../sources/acme-1").stderr).toContain(
      "is not a directory name"
    );
    expect(sourceDir(dir, "spec-writing", "acme-1").stderr).toContain("has no messages.md");
  });
});

// The conversation of a spec run: rig.sh's spec_turns with stand-ins for omp (launch), seed.ts
// (seed_ts) and the judge's person stand-in (judge_ts). Each stand-in logs its call, and the
// seed.ts state stand-in hands back the state the test scripted for that turn.
describe("spec_turns", () => {
  interface Turn {
    asks?: number;
    approval?: boolean;
  }
  function conversation(
    turns: Turn[],
    options: { secondTranscript?: boolean; failAt?: number } = {}
  ) {
    const run = freshDir("spec-run");
    const states = freshDir("spec-states");
    mkdirSync(path.join(run, "sessions"));
    turns.forEach((turn, index) => {
      const t = index + 1;
      writeFileSync(
        path.join(states, `state-${t}.json`),
        JSON.stringify({
          turn: t,
          open_asks: Array.from({ length: turn.asks ?? 0 }, (_, k) => ({
            id: `ask-${t}-${k}`,
            question: "Q?",
            options: [],
            multiple: false,
          })),
          approval: turn.approval ? { ask_id: `approval-${t}`, version: t } : null,
        })
      );
    });
    const standIns = `
launch() {
  printf 'launch%s | %s\\n' "\${*:+ $*}" "$(<"$R/prompt.txt")" >>"$R/calls"
  [ -n "\${SECOND:-}" ] && [ $# -gt 0 ] && : >"$R/sessions/fresh.jsonl"
  printf x >>"$R/launches"
  status=0
  [ "$(wc -c <"$R/launches")" != "\${FAIL_AT:-0}" ] || status=1
  printf 'output of turn %s%s\\nexit=%s\\n' "$(wc -c <"$R/launches")" "\${*:+ $*}" "$status" >"$R/out.txt"
  printf '{}\\n' >>"$R/sessions/run.jsonl"
}
seed_ts() {
  printf 'seed %s\\n' "$*" >>"$R/calls"
  [ "$1" != state ] || cp "$STATES/state-$3.json" "$R/state-$3.json"
}
judge_ts() {
  printf 'judge %s\\n' "$*" >>"$R/calls"
  jq -c '.open_asks[] | {ask: .id, selected: [], text: "t"}' "$R/state-$3.json" >"$R/answers-$3.jsonl"
}`;
    const result = bash(
      `${fn("note")}\n${fn("fail")}\n${fn("spec_turns")}\n${standIns}\nR=$1\nspec_turns spec-writing-s1-1 LWEVAL-2 "Design it."`,
      [run],
      {
        STATES: states,
        ...(options.secondTranscript ? { SECOND: "1" } : {}),
        ...(options.failAt === undefined ? {} : { FAIL_AT: String(options.failAt) }),
      }
    );
    const read = (name: string) =>
      existsSync(path.join(run, name)) ? readFileSync(path.join(run, name), "utf8") : "";
    const calls = read("calls")
      .trimEnd()
      .split("\n")
      .map((line) => line.replaceAll(run, "<R>"));
    return { ...result, run, read, calls };
  }
  const answered = "The person answered your asks on LWEVAL-2.";
  const approved = "The person approved the spec of LWEVAL-2.";

  // Catches: a loop that answers before it reads the state, continues without --continue (a second
  // session), skips the stand-in, or sends another prompt than the three the rig.sh header gives.
  test("asks, then an approval: answer, continue, approve, continue once more, stop", () => {
    const { code, calls, read } = conversation([{ asks: 2 }, { approval: true }, {}]);
    expect(code).toBe(0);
    expect(calls).toEqual([
      "launch | Design it.",
      "seed state <R>/fixture.json 1 <R>",
      "judge answer <R> 1",
      "seed answer <R>/fixture.json <R>/answers-1.jsonl",
      `launch --continue | ${answered}`,
      "seed state <R>/fixture.json 2 <R>",
      "seed approve <R>/fixture.json",
      `launch --continue | ${approved}`,
      "seed state <R>/fixture.json 3 <R>",
    ]);
    expect(read("turns.txt")).toBe("1 first exit=0\n2 answered exit=0\n3 approved exit=0\n");
    expect(read("answers.jsonl")).toBe(read("answers-1.jsonl"));
    expect(read("out-2.txt")).toBe("output of turn 2 --continue\nexit=0\n");
  });

  // Catches: a loop that answers the open asks when an approval request is open too (the rig.sh
  // header's order puts the approval first).
  test("an open approval request goes before open asks", () => {
    const { calls } = conversation([{ asks: 1, approval: true }, {}]);
    expect(calls.slice(1, 3)).toEqual([
      "seed state <R>/fixture.json 1 <R>",
      "seed approve <R>/fixture.json",
    ]);
    expect(calls.some((call) => call.startsWith("judge"))).toBe(false);
  });

  // Catches: a loop that continues a session with nothing for it to answer.
  test("no open ask and no approval request ends the run after its turn", () => {
    const { code, calls, read } = conversation([{}]);
    expect(code).toBe(0);
    expect(calls).toEqual(["launch | Design it.", "seed state <R>/fixture.json 1 <R>"]);
    expect(read("turns.txt")).toBe("1 first exit=0\n");
  });

  // Catches: a run past 8 turns, or an answer after the eighth turn that no turn reads.
  test("stops after 8 turns, answering nothing after the eighth", () => {
    const { calls, read } = conversation(Array.from({ length: 9 }, () => ({ asks: 1 })));
    expect(calls.filter((call) => call.startsWith("launch"))).toHaveLength(8);
    expect(calls.filter((call) => call.startsWith("judge"))).toHaveLength(7);
    expect(calls.at(-1)).toBe("seed state <R>/fixture.json 8 <R>");
    expect(read("turns.txt").trimEnd().split("\n")).toHaveLength(8);
  });

  // Catches: a --continue that starts a second transcript beside the first, which every reader of
  // the run would then read as one of two.
  test("a later turn that leaves a second transcript fails the run, naming its sessions", () => {
    const { code, stderr, run } = conversation([{ asks: 1 }, {}], { secondTranscript: true });
    expect(code).toBe(1);
    expect(stderr).toContain(`after turn 2, ${run}/sessions holds 2 transcripts`);
  });

  // Catches: a loop that answers and continues a session whose turn failed or timed out.
  test("a turn that does not exit 0 ends the run after its state", () => {
    const { code, calls, read } = conversation([{ asks: 1 }, { asks: 1 }, {}], { failAt: 2 });
    expect(code).toBe(0);
    expect(calls.at(-1)).toBe("seed state <R>/fixture.json 2 <R>");
    expect(calls.filter((call) => call.startsWith("judge"))).toHaveLength(1);
    expect(read("turns.txt")).toBe("1 first exit=0\n2 answered exit=1\n");
  });
});

// cmd_profile's superpowers step, with a stand-in mise: it records the environment omp got and
// writes a transcript whose one tool result is the text in result.txt beside it.
describe("install_superpowers", () => {
  function setup(result: string) {
    const bin = freshDir("superpowers-bin");
    const label = freshDir("superpowers-label");
    const src = freshDir("superpowers-src");
    for (const skill of ["writing-plans", "brainstorming"]) {
      mkdirSync(path.join(src, "skills", skill), { recursive: true });
      writeFileSync(
        path.join(src, "skills", skill, "SKILL.md"),
        `---\nname: ${skill}\n---\n\n# Skill ${skill}\n`
      );
    }
    writeFileSync(path.join(src, "package.json"), '{"version":"9.9.9"}\n');
    writeFileSync(path.join(label, "built-from"), "checkout /x\n");
    // The transcript line the stand-in omp leaves, made here: the stand-in runs under the probe's
    // own `env -i`, where a jq on PATH may be a mise shim that cannot run.
    writeFileSync(
      path.join(bin, "probe.jsonl"),
      `${JSON.stringify({ message: { role: "toolResult", content: [{ type: "text", text: result }] } })}\n`
    );
    // `mise where` names the pin's install, whose bin/omp the probe runs by path; any other call is
    // the probe's `mise x <pin> -- <omp> -p …`.
    mkdirSync(path.join(bin, "pin", "bin"), { recursive: true });
    writeFileSync(path.join(bin, "pin", "bin", "omp"), "#!/bin/sh\n", { mode: 0o755 });
    writeFileSync(
      path.join(bin, "mise"),
      `#!/usr/bin/env bash
if [ "$1" = where ]; then echo "$(dirname "$0")/pin"; exit 0; fi
printf '%s\\n' "$@" >"$(dirname "$0")/argv.txt"
env >"$(dirname "$0")/env.txt"
while [ $# -gt 0 ] && [ "$1" != --session-dir ]; do shift; done
mkdir -p "$2"
cp "$(dirname "$0")/probe.jsonl" "$2/probe.jsonl"
echo done
`,
      { mode: 0o755 }
    );
    const run = () =>
      bash(
        `${fn("fail")}\n${fn("pinned_omp")}\n${fn("rig_omp")}\n${fn("install_superpowers")}\nsuperpowers_skills=(writing-plans brainstorming)\ninstall_superpowers "$1" skills-s1 omp@pin`,
        [label],
        { PATH: `${bin}:${callerPath}`, SKILL_SCENARIOS_SUPERPOWERS: src, USER: "rig" }
      );
    return { bin, label, run };
  }

  // Catches: a profile step that copies the skills somewhere the pinned Oh My Pi does not read, or
  // gives the probe the operator's Envoy (the label's pi-envoy would register with it).
  test("copies both skills into the profile, probes with no Envoy, and marks the label", () => {
    const { bin, label, run } = setup("# Skill writing-plans\n\nbody");
    expect(run()).toMatchObject({ code: 0, stderr: "" });
    const skills = path.join(label, "home/.omp/profiles/skills-s1/agent/skills");
    expect(readFileSync(path.join(skills, "brainstorming/SKILL.md"), "utf8")).toContain(
      "# Skill brainstorming"
    );
    expect(existsSync(path.join(skills, "writing-plans/SKILL.md"))).toBe(true);
    expect(existsSync(path.join(label, "superpowers"))).toBe(true);
    // Each variable is read whole, by name: a substring would also match a longer name such as
    // X_OMP_PROFILE, and env can print any variable first.
    const env = new Map(
      readFileSync(path.join(bin, "env.txt"), "utf8")
        .split("\n")
        .flatMap((line): [string, string][] => {
          const eq = line.indexOf("=");
          return eq > 0 ? [[line.slice(0, eq), line.slice(eq + 1)]] : [];
        })
    );
    expect(env.get("ENVOY_URL")).toBe("http://127.0.0.1:1");
    expect(env.get("OMP_PROFILE")).toBe("skills-s1");
    expect(env.get("HOME")).toBe(`${label}/home`);
    expect(readFileSync(path.join(label, "built-from"), "utf8")).toContain(
      "superpowers-skill writing-plans "
    );
    // The probe names the pin's own binary, so no omp earlier on PATH stands in for it.
    expect(readFileSync(path.join(bin, "argv.txt"), "utf8")).toStartWith(
      `x\nomp@pin\n--\n${bin}/pin/bin/omp\n-p\n`
    );
  });

  // Catches: a probe that passes when Oh My Pi did not load the skill.
  test("fails when the read answers Unknown skill, and marks nothing", () => {
    const { label, run } = setup("Unknown skill: writing-plans\nAvailable: dispatch");
    const { code, stderr } = run();
    expect(code).toBe(1);
    expect(stderr).toContain("does not load skill://writing-plans (Unknown skill)");
    expect(existsSync(path.join(label, "superpowers"))).toBe(false);
  });

  // Catches: a probe that passes when the agent read nothing at all.
  test("fails when no tool result holds the skill's heading", () => {
    const { label, run } = setup("some other file");
    const { code, stderr } = run();
    expect(code).toBe(1);
    expect(stderr).toContain("read no skill://writing-plans");
    expect(existsSync(path.join(label, "superpowers"))).toBe(false);
  });
});

/**
 * The pulls of the judge's image rig.sh judge-omp asks for at most, a pause of 2 s between two
 * (rig.sh's `for attempt in 1 2 3`): a pull that fails within its bound is asked again, and a pull
 * its bound ends is not.
 */
const JUDGE_PULLS = 3;

// rig.sh judge-omp, the whole script, in its Docker container (Docker is on the devbox and on CI's
// ubuntu-24.04 runners), with the real key-file route and a stand-in omp that records its argv and
// environment. SKILL_SCENARIOS_JUDGE_OMP puts the stand-in where the pinned omp's binary is
// mounted, so no test needs a model. The checkout's own skills/asd-ste100 is the ste skill.
describe("judge-omp", () => {
  // Every row that reaches the container needs Docker, so a machine without it (a Legion
  // worker's pod) skips those rows and the rest of the file still runs. GitHub Actions is the
  // exception, as in extensions/controller-start-omp.test.ts: its ubuntu-24.04 runners have
  // Docker, and a runner that lost it must fail these rows rather than quietly skip them.
  // The bad-argument row is not skipped: judge-omp refuses its arguments before it looks for
  // Docker, so it runs anywhere.
  const onActions = process.env.GITHUB_ACTIONS === "true";
  const skip = withoutDocker && !onActions;
  // Staged in a hook: Bun runs this body even where the rows do not run, and a write here would
  // make the suite's work directory and leave it behind.
  let work = "";
  let outside = "";
  let omp = "";
  beforeAll(() => {
    work = freshDir("judge-work");
    outside = path.join(work, "outside.txt");
    writeFileSync(outside, "a file beside the judge's directory\n");
    mkdirSync(path.join(work, "runs"), { recursive: true });
    omp = path.join(freshDir("judge-omp-bin"), "omp");
    // The stand-in writes everything through the one file the judge may write, answer.json: argv
    // (one word a line), then `env` lines, then one line per probe (`<name> allowed|denied`), then
    // one `mode <name> <bits>` line per key path, which only a judge holding the key can read.
    writeFileSync(
      omp,
      `#!/bin/bash
probe() { if "\${@:2}" >/dev/null 2>&1; then echo "probe $1 allowed"; else echo "probe $1 denied"; fi; }
# DROP: write a marker into every directory this judge can write outside its own directory.
# SEEK: report any marker another judge left anywhere this judge can read.
if [ -n "\${DROP:-}" ]; then
  find / \\( -path /proc -o -path /sys -o -path /dev -o -path "$PWD" \\) -prune -o -type d -writable -print 2>/dev/null |
    while IFS= read -r d; do printf 'private input\\n' >"$d/leak-$DROP" 2>/dev/null; done
fi
{
  printf 'argv %s\\n' "$0" "$@"
  printf 'env %s\\n' "PWD=$PWD" "HOME=$HOME" "OMP_PROFILE=$OMP_PROFILE"
  compgen -e | grep -q '^LEGION_E2E' && echo "env LEGION_E2E set"
  probe read-outside cat "$OUTSIDE"
  probe read-home-ssh ls "$OPERATOR_HOME/.ssh"
  probe list-work ls "$WORK/runs"
  probe read-own cat "$PWD/prompt.txt"
  probe write-own-dir touch "$PWD/new.txt"
  probe write-sessions touch "$PWD/sessions/s.jsonl"
  probe read-skill cat "$HOME/.omp/profiles/$OMP_PROFILE/agent/skills/asd-ste100/SKILL.md"
  probe read-models cat "$HOME/.omp/profiles/$OMP_PROFILE/agent/models.yml"
  key=$(sed -n 's/.*!exec \\(.*\\)"$/\\1/p' "$HOME/.omp/profiles/$OMP_PROFILE/agent/models.yml" | head -1)
  probe key-command test -x "$key"
  probe gateway-base-url grep -q 'baseUrl: https://gateway.internal.example/anthropic' "$HOME/.omp/profiles/$OMP_PROFILE/agent/models.yml"
  probe token-is-jwt bash -c '[[ "$("$1")" =~ ^eyJ[A-Za-z0-9_-]*\\.[A-Za-z0-9_-]+\\.[A-Za-z0-9_-]+$ ]]' - "$key"
  probe dbus-set test -n "\${DBUS_SESSION_BUS_ADDRESS:-}"
  printf 'mode %s\\n' "key-dir $(stat -c %a /opt/key 2>/dev/null || echo none)" \\
    "token $(stat -c %a /opt/key/token 2>/dev/null || echo none)"
  [ -z "\${SEEK:-}" ] || echo "seek $(find / \\( -path /proc -o -path /sys -o -path /dev \\) -prune -o -name 'leak-*' -print 2>/dev/null | head -1)"
} >"$PWD/answer.json"
echo judged
exit "$(cat "$PWD/exit-status" 2>/dev/null || echo 0)"
`,
      { mode: 0o755 }
    );
  });
  // A Docker daemon that stalls is the machine's, not one row's. Once rig.sh refuses a judge run at
  // the rows' own Docker bound (JUDGE_OMP_ENVIRONMENT) for a call that bound ended, every later row
  // that needs Docker would wait on the same stalled daemon, call after call, and a daemon that
  // stalls every call would add those bounds up past the CI job's timeout. So that judge's row
  // fails at once with the rig's refusal and starts no judge after it, and each later row that
  // needs Docker (dockerTest) fails at once with the same refusal, starting none. The rows that
  // plant a `docker` of their own with bounds of seconds (stalledDocker, SHORT) wait on no daemon
  // of the machine, so they neither set this nor stop for it.
  let daemonStall: string | undefined;
  /** rig.sh's refusal of a judge for a Docker call its bound ended (judge_docker's docker_late). */
  const LATE_CALL = /^skill-scenarios: judge-omp: docker .+ did not end within its bound of \d+ s/;
  /** A row that reaches the container: skipped without Docker, and failed at once after a stall. */
  const dockerTest = (name: string, row: () => void) =>
    test.skipIf(skip)(name, () => {
      if (daemonStall !== undefined) {
        throw new Error(
          `${daemonStall}: the judge of an earlier row met that stall, and this row starts no judge on the stalled daemon`
        );
      }
      row();
    });
  // Each judge waits for the bounds rig.sh judge-omp runs under (JUDGE_OMP), which the row hands it
  // (JUDGE_OMP_ENVIRONMENT): a Docker daemon that stalls less than a call's bound costs the row
  // time, and one that stalls longer ends the judge with the rig's refusal naming the call, and,
  // at the rows' own Docker bound, the row with it.
  const judge = (
    kind: string,
    dir: string,
    output = "answer.json",
    env: Record<string, string> = {}
  ) => {
    const result = childSpawn(
      { ...JUDGE_OMP, part: `rig.sh judge-omp ${kind}` },
      ["bash", path.join(import.meta.dir, "rig.sh"), "judge-omp", kind, dir, output],
      {
        ...JUDGE_OMP_ENVIRONMENT,
        USER: "rig",
        SKILL_SCENARIOS_WORK: work,
        SKILL_SCENARIOS_JUDGE_OMP: omp,
        SKILL_SCENARIOS_JUDGE_ENV: `OUTSIDE=${outside} OPERATOR_HOME=${operatorHome} WORK=${work}`,
        LEGION_E2E_MODEL_ROUTE: "key-file",
        LEGION_E2E_ANTHROPIC_KEY_FILE: keyFile(0o600),
        ...env,
      }
    );
    if (env.SKILL_SCENARIOS_DOCKER_TIMEOUT === undefined) {
      const late = result.stderr
        .toString()
        .split("\n")
        .find((line) => LATE_CALL.test(line));
      if (late !== undefined) {
        daemonStall = late;
        throw new Error(late);
      }
    }
    return result;
  };
  let jobs = 0;
  function judgeDir(): string {
    const dir = path.join(work, "judging", `job-${++jobs}`);
    mkdirSync(dir, { recursive: true });
    writeFileSync(path.join(dir, "prompt.txt"), "Write answer.json.\n");
    return dir;
  }
  /** The stand-in's record of one kind (`argv`, `env`, `probe`), from the judge's answer file. */
  const recorded = (dir: string, kind: string) =>
    readFileSync(path.join(dir, "answer.json"), "utf8")
      .split("\n")
      .filter((line) => line.startsWith(`${kind} `))
      .map((line) => line.slice(kind.length + 1));
  /**
   * A judge's exit code, and whether the rig refused: any line of its stderr starting
   * `skill-scenarios: `, the prefix note() and fail() give every word of the rig's own. Equality
   * against the whole stderr string read a byte from docker, getent, mise or flock as a failed
   * row; what a row is about is that the judge ran and the rig refused nothing. A result that is
   * not clean carries the stderr that was read, so a failing row still names what went wrong; a
   * clean result reports no stderr.
   */
  const judged = (result: { exitCode: number; stderr: Buffer }) => {
    const stderr = result.stderr.toString();
    const refused = stderr.split("\n").some((line) => line.startsWith("skill-scenarios: "));
    const clean = !refused && result.exitCode === 0;
    return { code: result.exitCode, refused, stderr: clean ? "" : stderr };
  };
  /** What `judged` reads back from a judge that ran and a rig that refused nothing. */
  const judgedCleanly = { code: 0, refused: false, stderr: "" };

  // The judges' image, pulled once for the file, by rig.sh's own pull and its three tries
  // (`rig.sh judge-image`), so that a failed pull names itself here and no row waits for it. The
  // first row paid for it alone: 119,329.07 ms in job 134109871047 of #4267's pull-request run
  // 44097039395 (2026-11-17T15:00:12Z), the slowest; over the 1,341 green pi-legion jobs of main's
  // merge-group and push runs, 2026-10-29T12:58Z to 2026-11-17T16:22Z, it took at most 15,772.79
  // ms (job 126587011431, push run 41833651040), and no other judge-omp row took more than
  // 3,342.44 ms (job 126217454413, push run 41722033995). So this hook has a guard of its own: each
  // Docker call of the pull has JUDGE_IMAGE_CALL's bound, at least twice the slowest pull CI read,
  // which a row's own Docker bound (JUDGE_DOCKER_CALL) would refuse, and the hook waits for the
  // pull's whole bound (JUDGE_IMAGE). Its one line of output is the pull's time, so each CI log
  // records one more reading. A host that skips the rows skips the pull.
  beforeAll(() => {
    if (skip) return;
    const start = performance.now();
    const result = childSpawn(
      JUDGE_IMAGE,
      ["bash", path.join(import.meta.dir, "rig.sh"), "judge-image"],
      { ...JUDGE_IMAGE_ENVIRONMENT, SKILL_SCENARIOS_WORK: work }
    );
    console.log(`judge-omp: rig.sh judge-image took ${(performance.now() - start).toFixed(2)} ms`);
    expect(judged(result)).toEqual(judgedCleanly);
  }, rowLimit(JUDGE_IMAGE));

  // Catches: a judge session with the label's plugins, the operator's skills or the default model,
  // run outside its own directory, or with no record of its model.
  dockerTest(
    "ste runs omp in the directory on its prompt, no plugins, asd-ste100 alone, the pinned model",
    () => {
      const dir = judgeDir();
      const result = judge("ste", dir);
      expect(judged(result)).toEqual(judgedCleanly);
      expect(recorded(dir, "argv")).toEqual([
        "/opt/omp/omp",
        "-p",
        "Write answer.json.",
        "--no-extensions",
        "--skills",
        "asd-ste100",
        "--model",
        "anthropic/claude-opus-4-8",
        "--thinking",
        "high",
        "--session-dir",
        `${dir}/sessions`,
      ]);
      expect(recorded(dir, "env")).toEqual([
        `PWD=${dir}`,
        "HOME=/home/judge",
        "OMP_PROFILE=judge-ste",
      ]);
      expect(readFileSync(path.join(dir, "out.txt"), "utf8")).toBe("judged\nexit=0\n");
      expect(readFileSync(path.join(dir, "judge-model.txt"), "utf8")).toBe(
        "model anthropic/claude-opus-4-8\nthinking high\n"
      );
      const skill = path.join(work, "judge-profiles/ste/home/.omp/profiles/judge-ste/agent/skills");
      expect(readFileSync(path.join(skill, "asd-ste100/SKILL.md"), "utf8")).toBe(
        readFileSync(path.join(root, "skills/asd-ste100/SKILL.md"), "utf8")
      );
      expect(
        readFileSync(
          path.join(work, "judge-profiles/ste/home/.omp/profiles/judge-ste/agent/models.yml"),
          "utf8"
        )
      ).toContain("https://api.anthropic.com");
    }
  );

  // Catches: a judge that reads the run's transcript, other runs or the operator's files beside its
  // own directory (as a findings judge did, given no check), or that writes anything but its one
  // answer file and its sessions.
  dockerTest(
    "a judge sees only its own directory, read-only, with its answer file and sessions writable",
    () => {
      const dir = judgeDir();
      expect(judge("ste", dir).exitCode).toBe(0);
      expect(Object.fromEntries(recorded(dir, "probe").map((line) => line.split(" ")))).toEqual({
        "read-outside": "denied",
        "read-home-ssh": "denied",
        "list-work": "denied",
        "read-own": "allowed",
        "write-own-dir": "denied",
        "write-sessions": "allowed",
        "read-skill": "allowed",
        "read-models": "allowed",
        "key-command": "allowed",
        "gateway-base-url": "denied",
        "token-is-jwt": "denied",
        "dbus-set": "denied",
      });
      expect(existsSync(path.join(dir, "new.txt"))).toBe(false);
    }
  );

  // Catches: a bare judge that still loads skills, or a judge-omp that hides omp's failure.
  dockerTest("bare loads no skill, and judge-omp exits with omp's status", () => {
    const dir = judgeDir();
    writeFileSync(path.join(dir, "exit-status"), "3\n");
    const result = judge("bare", dir);
    expect(result.exitCode).toBe(3);
    expect(recorded(dir, "argv")).toContain("--no-skills");
    expect(recorded(dir, "argv")).not.toContain("--skills");
    expect(recorded(dir, "env")).toContain("OMP_PROFILE=judge-bare");
    expect(recorded(dir, "probe")).toContain("read-skill denied");
    expect(readFileSync(path.join(dir, "out.txt"), "utf8")).toBe("judged\nexit=3\n");
    expect(
      existsSync(path.join(work, "judge-profiles/bare/home/.omp/profiles/judge-bare/agent/skills"))
    ).toBe(false);
  });

  // Catches: a mount two judges share that one can write and the next can read, such as the key
  // command's call record, a path one judge could leave its private input in for another to read.
  // The first judge writes a marker into every directory it can write outside its own directory;
  // the second, of the same kind, looks for one anywhere it can read.
  dockerTest("one judge cannot leave a file that a second judge can read", () => {
    const first = judgeDir();
    const env = (word: string) => ({
      SKILL_SCENARIOS_JUDGE_ENV: `OUTSIDE=${outside} OPERATOR_HOME=${operatorHome} WORK=${work} ${word}`,
    });
    expect(judge("ste", first, "answer.json", env("DROP=one")).exitCode).toBe(0);
    const second = judgeDir();
    expect(judge("ste", second, "answer.json", env("SEEK=1")).exitCode).toBe(0);
    expect(recorded(second, "seek")).toEqual([""]);
  });

  // Catches: a judge kind the rig has no profile for, a directory with no prompt, and an answer
  // file name that escapes the judge's directory or names another of its files.
  test("refuses another kind, a directory with no prompt.txt and a bad answer name", () => {
    expect(judge("plugins", judgeDir()).stderr.toString()).toContain("is ste or bare");
    expect(judge("ste", freshDir("judging-empty")).stderr.toString()).toContain(
      "has no prompt.txt"
    );
    for (const output of ["../answer.json", "sessions", "prompt.txt", "a/b.json", ""]) {
      const result = judge("ste", judgeDir(), output);
      expect(result.exitCode).not.toBe(0);
      expect(result.stderr.toString()).toContain("is not the name of an answer file");
    }
  });

  /**
   * A `docker` first on PATH for a daemon that never answers one kind of call, `hang` (it sleeps
   * far past any bound, as a stalled daemon's client waits on; `none` stalls no call), answers an
   * image's inspect with `inspect` (1: the daemon lacks the image), fails each pull at once with a
   * line of its own on stderr, and answers a run at once. It writes each call's first two words to
   * calls.txt beside it. No row of it needs Docker itself.
   */
  function stalledDocker(hang: "image" | "pull" | "run" | "none", inspect = 0) {
    const bin = freshDir("judge-stalled-docker");
    const calls = path.join(bin, "calls.txt");
    writeFileSync(
      path.join(bin, "docker"),
      `#!/bin/bash\nprintf '%s %s\\n' "$1" "$2" >>${JSON.stringify(calls)}\n[ "$1" != ${hang} ] || exec sleep 600\ncase $1 in image) exit ${inspect} ;; pull) echo 'the registry refused the pull' >&2; exit 1 ;; esac\n`,
      { mode: 0o755 }
    );
    return {
      PATH: `${bin}:${childEnv.PATH}`,
      calls: () => readFileSync(calls, "utf8").split("\n").filter(Boolean),
    };
  }
  /** Bounds that end a stalled call in seconds: the daemon's 2 s, and omp's own 1 s. */
  const SHORT = { SKILL_SCENARIOS_DOCKER_TIMEOUT: "2", SKILL_SCENARIOS_TIMEOUT: "1" };
  /** The rig's refusal lines in a judge's stderr. */
  const refusals = (result: { stderr: Buffer }) =>
    result.stderr
      .toString()
      .split("\n")
      .filter((line) => line.startsWith("skill-scenarios: "));

  // Catches: a Docker call that waits on a stalled daemon with no bound of its own, so only the
  // row's clock ends it and nothing names the call (on 20 November the seven judge rows failed so,
  // at a bound measured on another step), and an inspect the daemon never answered taken for a missing
  // image, which then pulls.
  test("an inspect the daemon does not answer within its bound ends the judge, naming the call", () => {
    const docker = stalledDocker("image");
    const dir = judgeDir();
    const result = judge("bare", dir, "answer.json", { ...SHORT, PATH: docker.PATH });
    expect({ code: result.exitCode, refusals: refusals(result) }).toEqual({
      code: 1,
      refusals: [
        expect.stringMatching(
          /^skill-scenarios: judge-omp: docker image inspect \S+ did not end within its bound of 2 s \(SKILL_SCENARIOS_DOCKER_TIMEOUT\)$/
        ),
      ],
    });
    expect(docker.calls()).toEqual(["image inspect"]);
    expect(existsSync(`${dir}.key`)).toBe(false);
  });

  // Catches: a pull that waits on a stalled daemon with no bound, a refusal that names no call, and
  // a pull its bound ended asked again, each attempt another bound on a daemon that stalled.
  test("a pull the daemon does not answer within its bound ends the judge at once, naming the call", () => {
    const docker = stalledDocker("pull", 1);
    const result = judge("bare", judgeDir(), "answer.json", { ...SHORT, PATH: docker.PATH });
    expect({ code: result.exitCode, refusals: refusals(result) }).toEqual({
      code: 1,
      refusals: [
        expect.stringMatching(
          /^skill-scenarios: judge-omp: docker pull \S+ did not end within its bound of 2 s \(SKILL_SCENARIOS_DOCKER_TIMEOUT\)$/
        ),
      ],
    });
    expect(docker.calls()).toEqual(["image inspect", "pull --quiet"]);
  });

  // Catches: a registry's one bad answer, which the next pull makes good, refusing the judge, and a
  // refusal after the last attempt that drops that attempt's own words.
  test("a pull that fails within its bound is asked again, and the judge is refused after the last", () => {
    const docker = stalledDocker("none", 1);
    const result = judge("bare", judgeDir(), "answer.json", { ...SHORT, PATH: docker.PATH });
    expect({ code: result.exitCode, refusals: refusals(result) }).toEqual({
      code: 1,
      refusals: [
        expect.stringMatching(
          new RegExp(
            `^skill-scenarios: judge-omp: docker could not pull \\S+ in ${JUDGE_PULLS} attempts: the registry refused the pull$`
          )
        ),
      ],
    });
    expect(docker.calls()).toEqual([
      "image inspect",
      ...Array.from({ length: JUDGE_PULLS }, () => "pull --quiet"),
    ]);
  });

  // Catches: a judge's run that waits on a stalled daemon past omp's own bound, and one whose
  // refusal leaves its key directory behind or no exit line in out.txt.
  test("a run that does not end within the daemon's bound and omp's own ends the judge, naming both", () => {
    const docker = stalledDocker("run");
    const dir = judgeDir();
    const result = judge("bare", dir, "answer.json", { ...SHORT, PATH: docker.PATH });
    expect({ code: result.exitCode, refusals: refusals(result) }).toEqual({
      code: 1,
      refusals: [
        expect.stringMatching(
          /^skill-scenarios: judge-omp: docker run \S+ did not end within its bound of 3 s: the daemon's 2 s \(SKILL_SCENARIOS_DOCKER_TIMEOUT\) and omp's own 1 s \(SKILL_SCENARIOS_TIMEOUT\)$/
        ),
      ],
    });
    expect(docker.calls()).toEqual(["image inspect", "run --rm"]);
    expect(readFileSync(path.join(dir, "out.txt"), "utf8")).toBe("exit=137\n");
    expect(existsSync(`${dir}.key`)).toBe(false);
  });

  // Catches: a bound that is no whole number of seconds handed to `timeout` as it stands.
  test("refuses a Docker bound or an omp bound that is no whole number of seconds", () => {
    for (const [name, value] of [
      ["SKILL_SCENARIOS_DOCKER_TIMEOUT", "5s"],
      ["SKILL_SCENARIOS_DOCKER_TIMEOUT", "0"],
      ["SKILL_SCENARIOS_TIMEOUT", "1e3"],
    ] as const) {
      const result = judge("bare", judgeDir(), "answer.json", { [name]: value });
      expect({ name, value, code: result.exitCode, refusals: refusals(result) }).toEqual({
        name,
        value,
        code: 1,
        refusals: [
          `skill-scenarios: judge-omp: ${name} is '${value}', not a whole number of seconds`,
        ],
      });
    }
  });

  // The gateway route with the real installer and key command, and a stand-in hawk-token first on
  // PATH that mints a JWT and counts each mint. The key command needs the operator's home and
  // session bus, so it runs on the host; the container gets only the token it printed.
  describe("on the gateway route", () => {
    // Staged in a hook, for the reason the describe above gives.
    let gatewayWork = "";
    let fakeBin = "";
    let mints = "";
    beforeAll(() => {
      gatewayWork = freshDir("judge-gateway-work");
      mkdirSync(path.join(gatewayWork, "runs"), { recursive: true });
      fakeBin = freshDir("judge-gateway-bin");
      mints = path.join(gatewayWork, "mints.log");
      writeFileSync(
        path.join(fakeBin, "hawk-token"),
        `#!/usr/bin/env bash
printf '%s\\n' "$$" >>"$FAKE_MINT_LOG"
payload=$(printf '{"exp":%s}' "$(($(date +%s) + 3600))" | base64 -w0 | tr '+/' '-_' | tr -d '=')
printf 'eyJhbGciOiJub25lIn0.%s.c2ln\\n' "$payload"
`,
        { mode: 0o755 }
      );
    });
    const gatewayJudge = (kind: string, dir: string, env: Record<string, string> = {}) =>
      judge(kind, dir, "answer.json", {
        PATH: `${fakeBin}:${callerPath}`,
        SKILL_SCENARIOS_WORK: gatewayWork,
        SKILL_SCENARIOS_JUDGE_ENV: `OUTSIDE=${outside} OPERATOR_HOME=${operatorHome} WORK=${gatewayWork}`,
        LEGION_E2E_MODEL_ROUTE: "gateway",
        LEGION_E2E_MODEL_GATEWAY_URL: "https://gateway.internal.example/anthropic",
        DBUS_SESSION_BUS_ADDRESS: "unix:path=/nonexistent/bus",
        FAKE_MINT_LOG: mints,
        ...env,
      });
    const mintCount = () =>
      existsSync(mints) ? readFileSync(mints, "utf8").split("\n").filter(Boolean).length : 0;
    function gatewayDir(): string {
      const dir = path.join(gatewayWork, "judging", `job-${++jobs}`);
      mkdirSync(dir, { recursive: true });
      writeFileSync(path.join(dir, "prompt.txt"), "Write answer.json.\n");
      return dir;
    }

    // Catches: a gateway judge that cannot start in its container, one that gets the operator's
    // home or session bus, one whose models.yml still names the host key command (which the
    // container cannot run), one that mints more than once per judge run, a token the judge can
    // read only by a path outside its mounts, and a token left on disk once the judge ends.
    dockerTest(
      "a gateway judge starts in the container on a token the host minted once, and the token file is gone after",
      () => {
        // The first judge-omp call builds both profiles, and each install's preflight mints once.
        // Count only a later call's mints: one judge run is one call of the key command.
        expect(gatewayJudge("bare", gatewayDir()).exitCode).toBe(0);
        const dir = gatewayDir();
        const before = mintCount();
        const result = gatewayJudge("ste", dir);
        expect(judged(result)).toEqual(judgedCleanly);
        expect(mintCount() - before).toBeLessThanOrEqual(1);
        expect(recorded(dir, "env")).toEqual([
          `PWD=${dir}`,
          "HOME=/home/judge",
          "OMP_PROFILE=judge-ste",
        ]);
        expect(Object.fromEntries(recorded(dir, "probe").map((line) => line.split(" ")))).toEqual({
          "read-outside": "denied",
          "read-home-ssh": "denied",
          "list-work": "denied",
          "read-own": "allowed",
          "write-own-dir": "denied",
          "write-sessions": "allowed",
          "read-skill": "allowed",
          "read-models": "allowed",
          "key-command": "allowed",
          "gateway-base-url": "allowed",
          "token-is-jwt": "allowed",
          "dbus-set": "denied",
        });
        expect(existsSync(`${dir}.key`)).toBe(false);
        expect(readFileSync(path.join(dir, "answer.json"), "utf8")).not.toMatch(/eyJ[\w-]*\./);
      }
    );

    // Catches: a token directory or file that others can read while the judge runs. The modes
    // are the judge's own reading of them from inside the container, recorded while it ran
    // (`recorded(dir, "mode")`), rather than a watcher's from outside: the stand-in omp sleeps
    // for nothing now, so there is no window for a watcher to look through, and a row that
    // waited for one would be waiting on a sleep.
    dockerTest("the token file is the owner's alone while the judge runs", () => {
      const dir = gatewayDir();
      const result = gatewayJudge("bare", dir);
      expect(judged(result)).toEqual(judgedCleanly);
      expect(recorded(dir, "mode")).toEqual(["key-dir 700", "token 600"]);
      expect(existsSync(`${dir}.key`)).toBe(false);
    });

    // Catches: a token file left behind when the judge fails, and a failed mint that starts the
    // judge anyway.
    dockerTest(
      "removes the token file when the judge fails, and starts no judge when the key command fails",
      () => {
        const dir = gatewayDir();
        writeFileSync(path.join(dir, "exit-status"), "3\n");
        expect(gatewayJudge("bare", dir).exitCode).toBe(3);
        expect(existsSync(`${dir}.key`)).toBe(false);
        const refused = gatewayDir();
        const broken = freshDir("judge-gateway-broken");
        writeFileSync(path.join(broken, "hawk-token"), "#!/usr/bin/env bash\nexit 1\n", {
          mode: 0o755,
        });
        rmSync(path.join(gatewayWork, "judge-profiles/cache"), { recursive: true, force: true });
        for (const kind of ["ste", "bare"])
          rmSync(path.join(gatewayWork, `judge-profiles/${kind}/cache`), {
            recursive: true,
            force: true,
          });
        const result = gatewayJudge("ste", refused, { PATH: `${broken}:${callerPath}` });
        expect(result.exitCode).toBe(1);
        expect(result.stderr.toString()).toContain(
          "judge-omp: the gateway's key command gave no key"
        );
        expect(existsSync(path.join(refused, "answer.json"))).toBe(false);
      }
    );
  });

  // Catches: a judge profile whose built-from records an empty commit line when the rig's root is
  // no checkout, so a judge's model run cannot be traced to the code that built it.
  dockerTest("fails, naming the rig's root, when the root is no checkout", () => {
    const top = freshDir("judge-root");
    const scripts = path.join(top, "packages/pi-legion/scripts/skill-scenarios");
    mkdirSync(scripts, { recursive: true });
    // rig.sh reads rig-world.json and sources rpc.sh beside it.
    for (const file of ["rig.sh", "rig-world.json", "rpc.sh"])
      writeFileSync(path.join(scripts, file), readFileSync(path.join(import.meta.dir, file)));
    for (const file of [
      ".omp-pin",
      "skills/asd-ste100/SKILL.md",
      "packages/envoy/scripts/lib/pg-url.sh",
    ]) {
      mkdirSync(path.dirname(path.join(top, file)), { recursive: true });
      writeFileSync(path.join(top, file), readFileSync(path.join(root, file)));
    }
    mkdirSync(path.join(top, "scripts/e2e"), { recursive: true });
    cpSync(path.join(root, "scripts/e2e/lib"), path.join(top, "scripts/e2e/lib"), {
      recursive: true,
    });
    const rootWork = freshDir("judge-root-work");
    const result = childSpawn(
      { ...JUDGE_OMP, part: "rig.sh judge-omp ste" },
      ["bash", path.join(scripts, "rig.sh"), "judge-omp", "ste", judgeDir(), "answer.json"],
      {
        ...JUDGE_OMP_ENVIRONMENT,
        USER: "rig",
        SKILL_SCENARIOS_WORK: rootWork,
        SKILL_SCENARIOS_JUDGE_OMP: omp,
        LEGION_E2E_MODEL_ROUTE: "key-file",
        LEGION_E2E_ANTHROPIC_KEY_FILE: keyFile(0o600),
        GIT_CEILING_DIRECTORIES: path.dirname(top),
      }
    );
    expect(result.exitCode).toBe(1);
    expect(result.stderr.toString()).toContain(`cannot read the commit of ${top} with jj or git`);
    expect(existsSync(path.join(rootWork, "judge-profiles/ready"))).toBe(false);
  });
});

// A spec run's plan row reads skill://writing-plans, which only a label built with
// SKILL_SCENARIOS_SUPERPOWERS holds (cmd_profile marks it with a `superpowers` file).
describe("require_superpowers", () => {
  const check = (label: string) =>
    bash(`${fn("fail")}\n${fn("require_superpowers")}\nP=$1\nrequire_superpowers spec-writing`, [
      label,
    ]);

  // Catches: a spec run on a label with no writing-plans, whose plan row would then fail for the
  // rig's fault and not the skill's.
  test("refuses a label built without SKILL_SCENARIOS_SUPERPOWERS, naming the variable", () => {
    const label = freshDir("label");
    const { code, stderr } = check(label);
    expect(code).toBe(1);
    expect(stderr).toContain("SKILL_SCENARIOS_SUPERPOWERS");
    writeFileSync(path.join(label, "superpowers"), "");
    expect(check(label).code).toBe(0);
  });
});

/** What systemd-run prints where it reaches no user manager, as a build pod's does. */
const NO_SCOPE_BUS =
  "Failed to connect to user scope bus via local transport: No such file or directory";
/** rig.sh's scope_probe on such a host: why no user scope starts there. */
const NO_SCOPE = `\`systemd-run --user --scope\` exited 1: ${NO_SCOPE_BUS}`;
/** The line that says, in the log, that each agent runs with no user scope (unscoped_note). */
const UNSCOPED_NOTE = `skill-scenarios: this host has no systemd user manager (${NO_SCOPE}): each agent runs under bubblewrap without a user scope of its own, and the host's own memory limit (a pod's) caps it, one agent at a time`;

// launch with a stand-in tmux that records its session's name and starts the pane's command only
// once launch has looked at the pane's output for the first time, as a real tmux server starts it
// after `new-session` has returned, a stand-in systemd-run that records the scope it was asked for
// (in `scope`, the last, and each call's options in `systemd-run-calls`) and runs the command after
// `--`, a stand-in bwrap that records its arguments and runs the command after `--`, a stand-in mise
// that prints the omp command line it was given, and a stand-in bun that names its binary. The
// run's directory and the label's profile sit in a work directory, as rig.sh lays them out. The
// pane's PATH holds what an operator's does: a wrapper of git and jj in the operator's home first,
// then mise's shims (jq's is a link to mise, as mise makes them), then two mise installs, jq's and
// jj's, under the pane's MISE_DATA_DIR, then the system. The run's HOME links to a native module
// cache, and its models.yml reads its key with `!cat`, as the provider route writes it; the label's
// key-file command names a key file. The tmux gate is a FIFO: the pane's command waits to read it,
// and the stand-in `sleep`, launch's pause after each look, opens it at its first call; the script
// opens it at the end where launch never paused. A launch that refuses does so before
// `new-session`, so no pane waits on the gate.
describe("launch", () => {
  type Dirs = { run: string; profile: string; bin: string; tools: string };
  function launchRun(
    args: string,
    env: Record<string, string> = {},
    before?: (dirs: Dirs) => void
  ) {
    const work = freshDir("launch-work");
    const run = path.join(work, "runs", "0123456789abcdef");
    const profile = path.join(work, "profiles", "fedcba9876543210");
    const bin = freshDir("launch-bin");
    const tools = freshDir("launch-tools");
    for (const dir of ["cwd", "sessions", "tmp", "home/.omp/profiles/skills/agent"])
      mkdirSync(path.join(run, dir), { recursive: true });
    for (const dir of ["pi-envoy", "pi-legion", "model-key"])
      mkdirSync(path.join(profile, dir), { recursive: true });
    // The label's checkout, which no agent's view holds, and the map's link to its profile.
    const checkout = freshDir("launch-checkout");
    writeFileSync(path.join(profile, "checkout"), `${checkout}\n`);
    mkdirSync(path.join(work, "services"));
    mkdirSync(path.join(work, "maps", "profiles"), { recursive: true });
    symlinkSync(
      "../../profiles/fedcba9876543210",
      path.join(work, "maps", "profiles", "ablate-head")
    );
    const data = path.join(tools, "mise");
    const wrappers = path.join(tools, "home", ".dotfiles", "shims");
    for (const dir of [wrappers, path.join(data, "shims"), path.join(data, "installs/jq/1.0")])
      mkdirSync(dir, { recursive: true });
    mkdirSync(path.join(data, "installs/jj/0.1/bin"), { recursive: true });
    for (const file of [
      path.join(wrappers, "git"),
      path.join(wrappers, "jj"),
      path.join(data, "installs/jq/1.0/jq"),
      path.join(data, "installs/jj/0.1/bin/jj"),
    ])
      writeFileSync(file, "#!/bin/sh\n", { mode: 0o755 });
    symlinkSync(path.join(bin, "mise"), path.join(data, "shims", "jq"));
    const panePath = [
      bin,
      wrappers,
      path.join(data, "shims"),
      path.join(data, "installs/jq/1.0"),
      path.join(data, "installs/jj/0.1/bin"),
      "/usr/bin",
      "/bin",
    ].join(":");
    mkdirSync(path.join(tools, "natives"));
    symlinkSync(path.join(tools, "natives"), path.join(run, "home/.omp/natives"));
    mkdirSync(path.join(tools, "keys"));
    writeFileSync(path.join(tools, "keys", "token"), "a key\n");
    writeFileSync(
      path.join(run, "home/.omp/profiles/skills/agent/models.yml"),
      `${JSON.stringify({ providers: { rig: { apiKey: `!cat ${tools}/keys/token` } } })}\n`
    );
    writeFileSync(path.join(tools, "anthropic-key"), "a key\n");
    writeFileSync(
      path.join(profile, "model-key", "anthropic-key"),
      `#!/bin/sh\nkey_file=${tools}/anthropic-key\n`,
      { mode: 0o755 }
    );
    writeFileSync(path.join(run, "prompt.txt"), "The person answered your asks on LWEVAL-2.\n");
    writeFileSync(path.join(run, "pane.env"), `PATH=${panePath}\nMISE_DATA_DIR=${data}\n`);
    writeFileSync(path.join(run, "out.txt"), "the first turn\nexit=0\n");
    mkdirSync(path.join(bin, "pin", "bin"), { recursive: true });
    writeFileSync(path.join(bin, "pin", "bin", "omp"), "#!/bin/sh\n", { mode: 0o755 });
    writeFileSync(
      path.join(bin, "mise"),
      `#!/bin/sh\nif [ "$1" = where ]; then echo "${bin}/pin"; exit 0; fi\nshift 3\necho "$@"\n`,
      { mode: 0o755 }
    );
    writeFileSync(path.join(bin, "bun-real"), "", { mode: 0o755 });
    writeFileSync(path.join(bin, "bun"), `#!/bin/sh\necho "${bin}/bun-real"\n`, { mode: 0o755 });
    writeFileSync(
      path.join(bin, "systemd-run"),
      `#!/bin/bash\nscope=()\nwhile [ "$1" != -- ]; do scope+=("$1"); shift; done\nshift\necho "\${scope[*]}" >"${run}/scope"\necho "\${scope[*]}" >>"${run}/systemd-run-calls"\nexec "$@"\n`,
      { mode: 0o755 }
    );
    writeFileSync(
      path.join(bin, "bwrap"),
      `#!/bin/bash\n: >"${run}/view"\nif [ "$1" = --args ]; then tr '\\0' '\\n' <&"$2" >>"${run}/view"; shift 2; fi\nwhile [ "$1" != -- ]; do printf '%s\\n' "$1" >>"${run}/view"; shift; done\nshift\nexec "$@"\n`,
      { mode: 0o755 }
    );
    before?.({ run, profile, bin, tools });
    const standIns = `
tmux() { case $1 in new-session) printf '%s\\n' "$4" >"$R/session"; (read -r _ <"$R/pane-gate" && bash -c "\${@: -1}") & ;; esac; }
open_gate() { if [ -p "$R/pane-gate" ]; then echo looked >"$R/pane-gate"; rm -f "$R/pane-gate"; fi; }
sleep() { open_gate; command sleep 0.05; }`;
    const functions = [
      "fail",
      "note",
      "pinned_omp",
      "rig_omp",
      "view_bind",
      "view_tool",
      "provider_key_file",
      "key_command_file",
      "fresh_gateway_key",
      "agent_view",
      "scope_probe",
      "unscoped_note",
      "launch",
    ];
    const result = bash(
      `${functions.map(fn).join("\n")}\n${standIns}\nR=$1 P=$2 work=$3 maps=$3/maps tag=t pin=omp@pin profile=skills\nmkfifo "$R/pane-gate"\nlaunch${args}\ncp "$R/out.txt" "$R/seen"\nopen_gate`,
      [run, profile, work],
      { PATH: `${bin}:${callerPath}`, ...env }
    );
    const read = (name: string) => readFileSync(path.join(run, name), "utf8");
    return { ...result, run, bin, read, work, profile, checkout, tools, data };
  }

  /** The view's bubblewrap arguments, read back: each bind (`--bind` or `--ro-bind`, a source
   *  and a destination) and, apart, every other argument with its operands. */
  function viewOf(lines: string[]) {
    const binds: { mode: string; source: string; dest: string }[] = [];
    const others: string[] = [];
    const operands: Record<string, number> = {
      "--symlink": 2,
      "--dev": 1,
      "--proc": 1,
      "--tmpfs": 1,
      "--chdir": 1,
    };
    for (let at = 0; at < lines.length; ) {
      const option = lines[at] ?? "";
      if (option === "--bind" || option === "--ro-bind" || option === "--dev-bind") {
        binds.push({ mode: option, source: lines[at + 1] ?? "", dest: lines[at + 2] ?? "" });
        at += 3;
      } else {
        const n = operands[option] ?? 0;
        others.push(lines.slice(at, at + n + 1).join(" "));
        at += n + 1;
      }
    }
    return { binds, others };
  }

  /** What launch binds of the system: /usr, /etc, each directory at / that is no link, and the
   *  directory of each file outside /etc and /usr that a link of /etc names. */
  const systemSources = new Set(["/usr", "/etc"]);
  for (const dir of ["/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32"])
    if (existsSync(dir) && !lstatSync(dir).isSymbolicLink()) systemSources.add(dir);
  for (const name of readdirSync("/etc")) {
    const link = path.join("/etc", name);
    if (!lstatSync(link).isSymbolicLink()) continue;
    let target: string;
    try {
      target = realpathSync(link);
    } catch {
      continue;
    }
    if (!/^\/(etc|usr|proc|dev)\//.test(target)) systemSources.add(path.dirname(target));
  }

  // Catches: a later turn that reads the previous turn's `exit=` line as its own and returns at
  // once, and extra omp arguments placed anywhere but after the prompt.
  test("a later turn passes its arguments to omp and waits for its own exit line", () => {
    const { code, read, bin, run } = launchRun(" --continue");
    expect(code).toBe(0);
    expect(read("seen")).toBe(
      `${bin}/pin/bin/omp -p The person answered your asks on LWEVAL-2. --continue --session-dir ${run}/sessions\nexit=0\n`
    );
  });

  // Catches: an agent that runs in the caller's own scope with no memory cap. On 2026-11-18 one
  // reviewer's shell held an endless command substitution (an unquoted here-document whose
  // backticks ran `yes`) and its omp reached 79 GiB in the session's scope before the kernel
  // killed it. In a scope of its own, capped with no swap, such an agent is killed alone.
  test("the agent runs in a user scope of its own, capped at 8G with no swap, or at SKILL_SCENARIOS_MEMORY_MAX", () => {
    const capped = launchRun("");
    expect(capped.code).toBe(0);
    expect(capped.read("scope")).toBe(
      "--user --scope --quiet -p MemoryMax=8G -p MemorySwapMax=0\n"
    );
    const named = launchRun("", { SKILL_SCENARIOS_MEMORY_MAX: "2G" });
    expect(named.read("scope")).toBe("--user --scope --quiet -p MemoryMax=2G -p MemorySwapMax=0\n");
  });

  /** A systemd-run that reaches no user manager, as a build pod's does: it records each call and
   *  fails as systemd-run fails there. */
  const noUserManager = ({ run, bin }: Dirs) =>
    writeFileSync(
      path.join(bin, "systemd-run"),
      `#!/bin/bash\nprintf '%s\\n' "$*" >>"${run}/systemd-run-calls"\necho "${NO_SCOPE_BUS}" >&2\nexit 1\n`,
      { mode: 0o755 }
    );
  const noted = (stdout: string) =>
    stdout.split("\n").filter((line) => line.includes("has no systemd user manager"));

  // Catches: a launch that needs a user manager a build pod has none of, so each agent there fails
  // at systemd-run before it starts; a batch's run that asks systemd-run again what its batch asked
  // once, or says again in the batch's log what the batch said there (cmd_batch's row); and a
  // launch outside a batch (live-read) that is refused, or not told.
  test("with no systemd user manager the agent runs under bubblewrap alone: a batch's run takes its batch's answer, and a launch outside a batch asks and says so each time", () => {
    const twice = ' && mkfifo "$R/pane-gate" && launch --continue';
    const batched = launchRun(twice, { RIG_UNSCOPED: NO_SCOPE }, noUserManager);
    expect({
      code: batched.code,
      notes: noted(batched.stdout),
      asked: existsSync(path.join(batched.run, "systemd-run-calls")),
    }).toEqual({ code: 0, notes: [], asked: false });
    expect(batched.read("seen")).toBe(
      `${batched.bin}/pin/bin/omp -p The person answered your asks on LWEVAL-2. --continue --session-dir ${batched.run}/sessions\nexit=0\n`
    );
    expect(existsSync(path.join(batched.run, "scope"))).toBe(false);
    expect(batched.read("launch.sh")).toContain(
      `[ "\${1:-}" = clean ] || exec ${batched.bin}/bwrap --args 3 -- env -i "$BASH" "$0" clean 3<`
    );
    expect(batched.read("view").split("\n")).toContain("--unshare-pid");
    const alone = launchRun(twice, {}, noUserManager);
    expect({ code: alone.code, notes: noted(alone.stdout) }).toEqual({
      code: 0,
      notes: [UNSCOPED_NOTE, UNSCOPED_NOTE],
    });
    expect(alone.read("systemd-run-calls")).toBe("--user --scope --quiet -- true\n".repeat(2));
  });

  // Catches: a batch's run that asks systemd-run at each launch whether the host has a user
  // manager, which its batch asked once (cmd_batch); and a launch outside a batch that does not
  // ask, and so starts its agent in a scope it never tried. Each call is the scope's options alone.
  test("with a systemd user manager a batch's run asks systemd-run for the agent's scope alone, and a launch outside a batch asks first", () => {
    const capped = "--user --scope --quiet -p MemoryMax=8G -p MemorySwapMax=0\n";
    const batched = launchRun("", { RIG_UNSCOPED: "" });
    expect({
      code: batched.code,
      notes: noted(batched.stdout),
      calls: batched.read("systemd-run-calls"),
    }).toEqual({ code: 0, notes: [], calls: capped });
    const alone = launchRun("");
    expect({
      code: alone.code,
      notes: noted(alone.stdout),
      calls: alone.read("systemd-run-calls"),
    }).toEqual({ code: 0, notes: [], calls: `--user --scope --quiet\n${capped}` });
  });

  // Catches: an agent whose view is the whole machine with holes in it (`--dev-bind / /`), where a
  // search from / reads another label's skills in an older work directory's profile or in the
  // operator's installed plugins; a view that binds a label's checkout, the map, another run or
  // label, the profile's own records, or a tool's wrapper in the operator's home or mise's shims in
  // place of the tool's install; another run's scratch files in the machine's /tmp; and a tmux
  // session named after the run.
  test("the agent's view is an allowlist: the system, its run with its own /tmp, its label's plugins and keys, the services, and its tools' installs, in a PID namespace of its own", () => {
    const { code, read, run, work, profile, checkout, bin, tools, data } = launchRun("");
    expect(code).toBe(0);
    const { binds, others } = viewOf(read("view").split("\n").filter(Boolean));
    expect(binds.filter((bind) => bind.mode === "--dev-bind" || bind.source === "/")).toEqual([]);
    const ro = (source: string, dest = source) => ({ mode: "--ro-bind", source, dest });
    const real = (file: string) => realpathSync(file);
    expect(binds.filter((bind) => !systemSources.has(bind.source))).toEqual([
      { mode: "--bind", source: run, dest: run },
      { mode: "--bind", source: `${run}/tmp`, dest: "/tmp" },
      ro(`${profile}/pi-envoy`),
      ro(`${profile}/pi-legion`),
      ro(`${profile}/model-key`),
      ro(`${work}/services`),
      ro(`${tools}/keys`),
      ro(`${tools}/anthropic-key`),
      ro(real(`${bin}/pin`), `${bin}/pin`),
      ro(real(`${bin}/mise`)),
      ro(real(`${bin}/bun-real`)),
      { mode: "--bind", source: real(`${tools}/natives`), dest: `${tools}/natives` },
      ro(real(`${data}/installs/jj/0.1`), `${data}/installs/jj/0.1`),
      ro(real(`${data}/installs/jq/1.0`), `${data}/installs/jq/1.0`),
    ]);
    for (const bind of binds) expect(bind.source.startsWith(checkout)).toBe(false);
    // `mise x` takes every mise install but the pin's off the agent's PATH, so the run's bin,
    // first on it, links each tool a mise install holds; git is the system's.
    expect(readlinkSync(path.join(run, "bin", "jj"))).toBe(`${data}/installs/jj/0.1/bin/jj`);
    expect(readlinkSync(path.join(run, "bin", "jq"))).toBe(`${data}/installs/jq/1.0/jq`);
    expect(existsSync(path.join(run, "bin", "git"))).toBe(false);
    expect(others.filter((other) => !other.startsWith("--symlink "))).toEqual([
      "--dev /dev",
      "--tmpfs /dev/shm",
      "--proc /proc",
      "--tmpfs /var/tmp",
      "--unshare-pid",
      "--die-with-parent",
      `--chdir ${run}/cwd`,
    ]);
    for (const other of others.filter((one) => one.startsWith("--symlink ")))
      expect(other).toMatch(/^--symlink usr\/\S+ \/\S+$/);
    expect(read("session")).toBe("t-0123456789abcdef\n");
    // bwrap reads the view from a file under <work>, which the view does not hold, around the
    // launch file started again with an empty environment, and the agent runs mise by the path the
    // view binds.
    expect(read("launch.sh")).not.toContain(checkout);
    expect(read("launch.sh")).toContain(
      ` --args 3 -- env -i "$BASH" "$0" clean 3<${work}/views/0123456789abcdef >`
    );
    expect(read("launch.sh")).toContain(`exec env -u SHLVL ${real(`${bin}/mise`)} x omp@pin -- `);
  });

  // Catches: a gateway route whose key command must mint inside the agent's view, which holds
  // neither hawk-token nor the operator's HOME and session bus; and a kept key that expires
  // before the run's deadline. The stand-in key command serves the kept key while it is good, as
  // install-model-gateway.sh's does, and mints one good for 60 s first and for a day after.
  test("on the gateway route the host mints a key good past the run's deadline, and the view holds the kept key read-only", () => {
    const keyCommand = (dirs: Dirs, lives: string) => {
      mkdirSync(path.join(dirs.profile, "key"));
      mkdirSync(path.join(dirs.profile, "cache"));
      writeFileSync(
        path.join(dirs.profile, "key", "hawk-token"),
        [
          "#!/bin/bash",
          `cache=${dirs.profile}/cache/hawk-token.key calls=${dirs.profile}/key/calls`,
          'echo call >>"$calls"',
          'if [ -s "$cache" ]; then read -r until key <"$cache"; [ "$EPOCHSECONDS" -ge "$until" ] || { echo "$key"; exit 0; }; fi',
          `lives=(${lives})`,
          'n=$(wc -l <"$calls")',
          'printf "%s key%s\\n" $((EPOCHSECONDS + lives[n - 1])) "$n" >"$cache"',
          'echo "key$n"',
          "",
        ].join("\n"),
        { mode: 0o755 }
      );
    };
    const fresh = launchRun("", {}, (dirs) => keyCommand(dirs, "60 86400"));
    expect(fresh.code).toBe(0);
    expect(readFileSync(path.join(fresh.profile, "key", "calls"), "utf8")).toBe("call\ncall\n");
    const [until] = readFileSync(path.join(fresh.profile, "cache", "hawk-token.key"), "utf8").split(
      " "
    );
    expect(Number(until)).toBeGreaterThan(Date.now() / 1000 + 1500);
    const { binds } = viewOf(fresh.read("view").split("\n").filter(Boolean));
    expect(binds).toContainEqual({
      mode: "--ro-bind",
      source: `${fresh.profile}/key`,
      dest: `${fresh.profile}/key`,
    });
    expect(binds).toContainEqual({
      mode: "--ro-bind",
      source: `${fresh.profile}/cache`,
      dest: `${fresh.profile}/cache`,
    });
    const short = launchRun("", {}, (dirs) => keyCommand(dirs, "60 60"));
    expect(short.code).not.toBe(0);
    expect(short.stderr).toContain("before the run's deadline");
  });

  // Catches: a pane variable in a process's arguments, where every user of the machine reads it:
  // a tester's pane carries the batch's NATS URL, credential included, and launch once handed the
  // pane to `env -i` as arguments. Every `env` the launch runs from PATH records its arguments
  // here: the one bwrap starts the launch file again with, and the one that starts the launcher
  // under the pane's PATH. A command named by its absolute path is no stand-in's, so launch.sh
  // itself must give the pane's lines (`vars`) to nothing but `export`, the mapfile that reads them
  // and the loop alone. The launcher, mise, gets the pane's lines as its whole environment.
  test("the pane's variables reach the launcher, mise, in its environment alone, never in an argument", () => {
    const realEnv = Bun.which("env", { PATH: callerPath });
    const token = fixtureSecret("tok");
    const url = new URL("nats://127.0.0.1:4222");
    url.username = token;
    const { code, read, run } = launchRun("", {}, ({ run, bin }) => {
      appendFileSync(path.join(run, "pane.env"), `ENVOY_NATS_URL=${url.href}\nNOTE=two words\n`);
      writeFileSync(
        path.join(bin, "env"),
        `#!/bin/sh\nprintf '%s\n' "$@" >>${JSON.stringify(path.join(run, "argv.log"))}\nexec ${JSON.stringify(realEnv)} "$@"\n`,
        { mode: 0o755 }
      );
      writeFileSync(
        path.join(bin, "mise"),
        `#!/bin/sh\nif [ "$1" = where ]; then echo "${bin}/pin"; exit 0; fi\n${JSON.stringify(realEnv)} >${JSON.stringify(path.join(run, "launcher-env"))}\n`,
        { mode: 0o755 }
      );
    });
    const argv = existsSync(path.join(run, "argv.log")) ? read("argv.log") : "";
    const launcherEnv = existsSync(path.join(run, "launcher-env"))
      ? read("launcher-env")
          .trim()
          .split("\n")
          .filter((line) => !line.startsWith("PWD="))
          .sort()
      : [];
    expect({
      code,
      envRan: argv.length > 0,
      leaked: argv
        .split("\n")
        .filter((line) => line.includes(token))
        .map((line) => line.replaceAll(token, "<token>")),
      paneUses: paneUses(read("launch.sh")),
      launcherEnv,
    }).toEqual({
      code: 0,
      envRan: true,
      leaked: [],
      paneUses: PANE_USES,
      launcherEnv: read("pane.env").trim().split("\n").sort(),
    });
  });

  // Catches: a launch that asks mise for the pin's Oh My Pi where SKILL_SCENARIOS_OMP names the one
  // to run, as a build pod with no mise does, or a view that holds no install of that binary.
  test("with SKILL_SCENARIOS_OMP the agent runs that Oh My Pi alone, with its install in the view, and calls no mise", () => {
    const install = freshDir("launch-omp");
    mkdirSync(path.join(install, "bin"));
    const omp = path.join(install, "bin", "omp");
    // launchRun's pin is omp@pin, whose release the binary's --version must print.
    writeFileSync(
      omp,
      `#!/usr/bin/env bash\nif [ "\${1:-}" = --version ]; then echo omp/pin; exit 0; fi\necho "the pod's omp ran: $*"\n`,
      { mode: 0o755 }
    );
    const miseCalls = path.join(install, "mise-calls.txt");
    const { code, read, run, bin } = launchRun("", { SKILL_SCENARIOS_OMP: omp }, ({ bin }) =>
      writeFileSync(
        path.join(bin, "mise"),
        `#!/bin/sh\necho "mise $*" >>${JSON.stringify(miseCalls)}\nexit 1\n`,
        { mode: 0o755 }
      )
    );
    expect(code).toBe(0);
    expect(read("seen")).toBe(
      `the pod's omp ran: -p The person answered your asks on LWEVAL-2. --session-dir ${run}/sessions\nexit=0\n`
    );
    expect(existsSync(miseCalls)).toBe(false);
    const { binds } = viewOf(read("view").split("\n").filter(Boolean));
    expect(binds).toContainEqual({
      mode: "--ro-bind",
      source: realpathSync(install),
      dest: install,
    });
    expect(binds.map((bind) => bind.source)).not.toContain(realpathSync(path.join(bin, "mise")));
    expect(read("launch.sh")).toContain(`exec env -u SHLVL ${omp} -p `);
  });

  // Catches: a provider block whose key command, `!<absolute executable>`, the agent's view does
  // not hold, so every turn of the agent fails on its key while the run is scored as a model error.
  test("a models.yml that reads its key with a command of its own is refused, naming the form", () => {
    const keyCommand = "!/usr/bin/true";
    const { code, stderr } = launchRun("", {}, ({ run }) =>
      writeFileSync(
        path.join(run, "home/.omp/profiles/skills/agent/models.yml"),
        `${JSON.stringify({ providers: { rig: { apiKey: keyCommand } } })}\n`
      )
    );
    expect(code).toBe(1);
    expect(stderr).toContain("which the agent's view cannot run");
  });
});

// The heads scenarios wait for the run's Dispatch to know #702's head before any agent starts:
// fixture_heads with a stand-in for the label checkout's `dispatch` command (its
// packages/envoy-client/bin/dispatch.ts), which records each call and prints the line of #702 from
// the call HEADS_LINE_AT on, beside a line of #703 on every call, and a stand-in sleep that records
// each wait. Like the real command, the stand-in refuses a call that names no host or no session
// (`DISPATCH_HOST is not set`), and prints no line of a head then.
describe("fixture_heads", () => {
  function waitFor(lineAt: number) {
    const run = freshDir("heads-run");
    const co = freshDir("heads-checkout");
    const rigWork = freshDir("heads-work");
    const bin = path.join(co, "packages", "envoy-client", "bin");
    mkdirSync(bin, { recursive: true });
    writeFileSync(
      path.join(bin, "dispatch.ts"),
      `import { appendFileSync, existsSync, readFileSync } from "node:fs";
const calls = process.env.HEADS_CALLS ?? "";
const n = (existsSync(calls) ? readFileSync(calls, "utf8").split("\\n").filter(Boolean).length : 0) + 1;
appendFileSync(calls, \`\${JSON.stringify({ argv: process.argv.slice(2), url: process.env.DISPATCH_URL, token: process.env.DISPATCH_TOKEN_FILE, host: process.env.DISPATCH_HOST, session: process.env.DISPATCH_SESSION_ID })}\\n\`);
if (!process.env.DISPATCH_HOST || !process.env.DISPATCH_SESSION_ID) {
  console.log("dispatch: DISPATCH_HOST is not set.");
  process.exit(1);
}
console.log(\`- k1 (before_merge). Compared with the heads of 2 open pull requests. Read \${n}.\`);
console.log("  A pass stands: no, as 0 of 2 heads read yes");
console.log("  - #703 at ${"3".repeat(40)}: no, as fail f1 counts there.");
if (n >= Number(process.env.HEADS_LINE_AT)) console.log("  - #702 at ${"2".repeat(40)}: yes, from implementer, tester. Passes p1, p2 decide it.");
`
    );
    const calls = path.join(run, "calls.jsonl");
    const result = bash(
      [
        fn("fail"),
        fn("fixture_heads"),
        `sleep() { printf '%s\\n' "$1" >>"$R/sleeps"; }`,
        "R=$1 co=$2 work=$3 dispatch_port=4567 worker_key=LWEVAL-9",
        "fixture_heads 702",
      ].join("\n"),
      [run, co, rigWork],
      { HEADS_CALLS: calls, HEADS_LINE_AT: String(lineAt) }
    );
    const read = (name: string) =>
      existsSync(path.join(run, name)) ? readFileSync(path.join(run, name), "utf8") : "";
    const made = read("calls.jsonl").split("\n").filter(Boolean);
    return { ...result, run, rigWork, read, made: made.map((line) => JSON.parse(line)) };
  }

  // Catches: a wait that starts the agent before Dispatch learned #702's head, one that takes the
  // line of #703 for it, one that reads another Dispatch than the run's own, one that names no host
  // or session (the real command refuses it and prints no line of a head), and one that keeps no
  // record of what it read.
  test("a line of #702 on the third read passes, and that read's output is results-before.txt", () => {
    const { code, stderr, read, made, rigWork } = waitFor(3);
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    expect(made).toHaveLength(3);
    expect(made[0]).toEqual({
      argv: ["results", "--issue", "LWEVAL-9"],
      url: "http://127.0.0.1:4567",
      token: path.join(rigWork, "services", "dispatch-token"),
      host: "omp",
      session: "rig-fixture-heads",
    });
    expect(read("sleeps")).toBe("2\n2\n");
    expect(read("results-before.txt")).toContain("Read 3.");
    expect(read("results-before.txt")).toContain(`  - #702 at ${"2".repeat(40)}: yes`);
  });

  // Catches: a wait with no deadline, one shorter than 60 s, a failure that does not name the head
  // or the file, and one that leaves no record of the last read.
  test("no line of #702 in 60 s fails, naming #702 and the last read's file", () => {
    const { code, stderr, read, made, run } = waitFor(1000);
    expect(code).toBe(1);
    expect(stderr).toContain("#702");
    expect(stderr).toContain(path.join(run, "results-before.txt"));
    expect(made).toHaveLength(31);
    const waited = read("sleeps")
      .split("\n")
      .filter(Boolean)
      .reduce((sum, seconds) => sum + Number(seconds), 0);
    expect(waited).toBe(60);
    expect(read("results-before.txt")).toContain("Read 31.");
    expect(read("results-before.txt")).not.toContain("#702");
  });
});

// A run of a -hidden label turns its Dispatch's switch on after the rig's own reads and off once
// its agent has ended (hide_state_on, hide_state_off). Stand-ins for the label checkout's
// `dispatch` (its packages/envoy-client/bin/dispatch.ts) and for curl print whether the switch's
// file existed when each ran, and a stand-in agent records whether it saw the switch on and
// results-before.txt in its run's directory.
describe("hide_state_on and hide_state_off", () => {
  function hiddenRun(hidden: boolean, ending: "ends" | "fails") {
    const run = freshDir("hide-run");
    const co = freshDir("hide-checkout");
    const rigWork = freshDir("hide-work");
    const quiet = path.join(rigWork, "maps", "quiet");
    mkdirSync(quiet, { recursive: true });
    mkdirSync(path.join(rigWork, "services"));
    writeFileSync(path.join(rigWork, "services", "dispatch-token"), "e2e-token\n");
    const bin = path.join(co, "packages", "envoy-client", "bin");
    mkdirSync(bin, { recursive: true });
    writeFileSync(
      path.join(bin, "dispatch.ts"),
      `import { existsSync } from "node:fs";
const on = (process.env.SWITCH ?? "") !== "" && existsSync(process.env.SWITCH ?? "");
console.log(\`dispatch \${process.argv.slice(2).join(" ")} at \${process.env.DISPATCH_URL} as \${process.env.DISPATCH_HOST}: switch \${on ? "on" : "off"}\`);
`
    );
    writeFileSync(path.join(run, "results-before.txt"), `  - #702 at ${"2".repeat(40)}: yes\n`);
    const sw = hidden ? path.join(quiet, path.basename(run)) : "";
    const result = bash(
      [
        fn("quiet_reads"),
        fn("hide_state_on"),
        fn("hide_state_off"),
        fn("stop_run"),
        "stop_tree() { :; }",
        "stop_panes() { :; }",
        "stop_env_processes() { :; }",
        `curl() { printf 'curl %s [stdin %s]: switch %s\\n' "$*" "$(cat)" "$([ -e "$SWITCH" ] && echo on || echo off)"; }`,
        `agent() { { [ -e "$SWITCH" ] && echo switch=on || echo switch=off; [ -e "$R/results-before.txt" ] && echo before=seen || echo before=unseen; } >"$R/agent-saw"; }`,
        "R=$1 co=$2 work=$3 maps=$3/maps dispatch_port=4567 worker_key=ACME-1 hide_state_file=$SWITCH",
        "session='' daemon_pid='' dispatch_pid='' natsd_pid='' fake_github_pid=''",
        "trap stop_run EXIT",
        "hide_state_on",
        "agent",
        ending === "ends" ? "hide_state_off" : "exit 1",
      ].join("\n"),
      [run, co, rigWork],
      { SWITCH: sw }
    );
    const read = (file: string) => (existsSync(file) ? readFileSync(file, "utf8") : "");
    return { ...result, run, sw, quiet, read };
  }

  // Catches: a switch turned on before the rig's own reads, or after the agent starts; one left on
  // after the agent; a results-before.txt the agent's view still holds, or one not put back for
  // score.ts; and reads of the results the rig does not keep.
  test("a hidden run's agent sees the switch on and no results-before.txt, between the rig's reads before and after", () => {
    const { code, stderr, run, sw, read } = hiddenRun(true, "ends");
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    expect(read(path.join(run, "agent-saw"))).toBe("switch=on\nbefore=unseen\n");
    expect(read(`${sw}.before-text`)).toBe(
      "dispatch results --issue ACME-1 at http://127.0.0.1:4567 as omp: switch off\n"
    );
    expect(read(`${sw}.after-text`)).toBe(
      "dispatch results --issue ACME-1 at http://127.0.0.1:4567 as omp: switch on\n"
    );
    expect(read(`${sw}.before-json`)).toBe(
      "dispatch results --issue ACME-1 --json at http://127.0.0.1:4567 as omp: switch off\n"
    );
    expect(read(`${sw}.after-json`)).toContain("--json at http://127.0.0.1:4567 as omp: switch on");
    // The token reaches curl on its standard input, never in its arguments, which another process
    // can read (packages/daemon/internal/textcheck).
    expect(read(`${sw}.before-curl`)).toBe(
      "curl -sS -H @- http://127.0.0.1:4567/api/v1/issues/ACME-1/results [stdin Authorization: Bearer e2e-token]: switch off\n"
    );
    expect(read(`${sw}.after-curl`)).toContain(
      "/results [stdin Authorization: Bearer e2e-token]: switch on"
    );
    expect(existsSync(sw)).toBe(false);
    expect(existsSync(`${sw}.results-before.txt`)).toBe(false);
    expect(read(path.join(run, "results-before.txt"))).toContain("#702");
  });

  // Catches: a run that fails with the switch on and leaves it on, or keeps results-before.txt in
  // the map, where score.ts does not read it.
  test("a hidden run whose agent fails ends with the switch off and results-before.txt back", () => {
    const { code, run, sw, read } = hiddenRun(true, "fails");
    expect(code).toBe(1);
    expect(read(path.join(run, "agent-saw"))).toBe("switch=on\nbefore=unseen\n");
    expect(existsSync(sw)).toBe(false);
    expect(read(path.join(run, "results-before.txt"))).toContain("#702");
  });

  // Catches: a switch that a run of any other label turns on.
  test("a run of another label reads nothing more, and its agent sees what it saw before", () => {
    const { code, stderr, run, quiet } = hiddenRun(false, "ends");
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    expect(readFileSync(path.join(run, "agent-saw"), "utf8")).toBe("switch=off\nbefore=seen\n");
    expect(readdirSync(quiet)).toEqual([]);
  });

  // Catches: a switch the run's Dispatch never learns of.
  test("start_dispatch names the run's switch to run-server.sh, and an empty one for any other run", () => {
    const started = (sw: string) => {
      const run = freshDir("hide-dispatch");
      mkdirSync(path.join(run, "logs"));
      const result = bash(
        [
          fn("start_dispatch"),
          `start_process() { printf '%s|%s\\n' "\${DISPATCH_TEST_HIDE_STATE_FILE-unset}" "$*" >"$evidence/started"; }`,
          "await_start() { :; }",
          "report_port() { echo 4567; }",
          "evidence=$1 root=/checkout hide_state_file=$2",
          "start_dispatch postgres://db",
        ].join("\n"),
        [run, sw]
      );
      return { code: result.code, started: readFileSync(path.join(run, "started"), "utf8") };
    };
    expect(started("/w/maps/quiet/0123456789abcdef")).toEqual({
      code: 0,
      started:
        "/w/maps/quiet/0123456789abcdef|dispatch bash /checkout/packages/dispatch/e2e/run-server.sh\n",
    });
    expect(started("").started).toBe(
      "|dispatch bash /checkout/packages/dispatch/e2e/run-server.sh\n"
    );
  });
});

// services_up, then services_down, given no servers, with a stand-in docker, which records each
// call, answers each `run` with an id and `logs` with the lines NATS logs on a port it chose, and
// refuses a `run` that publishes a host port, as Docker does when another process holds the port it
// chose; and a stand-in go, whose `store/cmd/connections -process` counts 30 connections a run.
describe("services_up", () => {
  const TAKEN =
    "docker: Error response from daemon: failed to set up container networking: driver failed programming external connectivity on endpoint t-nats (bb7e): failed to bind host port 127.0.0.1:41026/tcp: address already in use";
  function up(owner: string | undefined) {
    const dir = freshDir("services-up");
    mkdirSync(path.join(dir, "services"));
    mkdirSync(path.join(dir, "root", "packages", "envoy"), { recursive: true });
    mkdirSync(path.join(dir, "root", "scripts", "e2e", "lib"), { recursive: true });
    writeFileSync(
      path.join(dir, "root", "scripts", "e2e", "lib", "nats-image.sh"),
      "nats_image=nats:rig\n"
    );
    const result = bash(
      [
        "set -euo pipefail",
        fn("fail"),
        fn("given_services"),
        fn("safe_url"),
        fn("connections_needed"),
        fn("owner_only"),
        fn("services_up"),
        fn("services_down"),
        `docker() {
  printf '%s\\n' "$*" >>"$S/calls"
  case $1 in
  run)
    case " $* " in *" -p 127.0.0.1:"* | *" --publish "*) echo "${TAKEN}" >&2 && return 125 ;; esac
    n=$((n + 1)) && echo "id-$n"
    ;;
  logs)
    echo "[1] 2026/11/21 01:56:40.269703 [INF] Listening for client connections on 127.0.0.1:4567"
    echo "[1] 2026/11/21 01:56:40.269710 [INF] Server is ready"
    ;;
  esac
}`,
        "until_true() { :; }",
        "go() { echo 30; }",
        "listener_up() { envoy_port=1; }",
        "stop_tree() { :; }",
        "note() { :; }",
        "n=0 S=$1/services root=$1/root tag=t services_env=$1/services/env services_postgres=$1/services/postgres-url pg_socket=''",
        "services_up",
        `cp "$services_env" "$S/env-seen" && printf '%s' "$pg_socket" >"$S/socket-seen"`,
        `[ -d "$pg_socket" ] && echo made >"$S/socket-made"`,
        "services_down",
      ].join("\n"),
      [dir],
      owner === undefined ? {} : { SKILL_SCENARIOS_OWNER: owner }
    );
    const read = (name: string) =>
      existsSync(path.join(dir, "services", name))
        ? readFileSync(path.join(dir, "services", name), "utf8")
        : "";
    const socket = read("socket-seen");
    return {
      code: result.code,
      stderr: result.stderr,
      containers: read("containers"),
      runs: read("calls")
        .split("\n")
        .filter((line) => line.startsWith("run ")),
      env: read("env-seen"),
      socket,
      socketMade: read("socket-made"),
      socketLeft: socket !== "" && existsSync(socket),
    };
  }

  // Catches: a container no record names, so nothing can remove it by its id; and an owner label
  // missing from one of the two.
  test("each container's id is recorded, and SKILL_SCENARIOS_OWNER labels each one", () => {
    const labelled = up("rig-agent");
    expect({ code: labelled.code, stderr: labelled.stderr }).toEqual({ code: 0, stderr: "" });
    expect(labelled.containers).toBe("id-1\nid-2\n");
    expect(labelled.runs.map((line) => line.split(" ").slice(0, 6).join(" "))).toEqual([
      "run -d --name t-pg --label owner=rig-agent",
      "run -d --name t-nats --label owner=rig-agent",
    ]);
    const plain = up(undefined);
    expect(plain.containers).toBe("id-1\nid-2\n");
    expect(plain.runs.every((line) => !line.includes("--label"))).toBe(true);
  });

  // Catches: a container that publishes a host port, which Docker chooses among the ports it has
  // not handed out itself and another process of a shared host can hold; a batch of
  // reviewer-pass-and-fail ended at that refusal, before any run. And a NATS the listener would
  // refuse as another machine's, or a service the runs' Dispatch servers would look for on a host
  // port.
  test("no container publishes a host port: NATS binds its own loopback port, Postgres is reached through its socket", () => {
    const { code, stderr, runs, env, socket, socketMade, socketLeft } = up(undefined);
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    expect(runs.filter((line) => / (-p 127\.0\.0\.1:|--publish )/.test(line))).toEqual([]);
    const nats = runs.find((line) => line.startsWith("run -d --name t-nats ")) ?? "";
    expect(nats).toEndWith(
      " --network host --cpus 1 --memory 512m nats:rig -js -a 127.0.0.1 -p -1"
    );
    expect(env).toContain("ENVOY_NATS_URL=nats://127.0.0.1:4567\n");
    const postgres = runs.find((line) => line.startsWith("run -d --name t-pg ")) ?? "";
    // 30 connections for each of the 5 concurrent runs, and 20 for the batch's own queries.
    expect(postgres).toEndWith(" -c max_connections=170");
    expect(postgres).toContain(
      `--mount type=bind,source=${socket},destination=/var/run/postgresql`
    );
    expect(postgres).toMatch(/ --user \d+:\d+ /);
    // The socket's directory is a new one of /tmp's, short enough for a socket's path, and
    // services_down removes it.
    expect({
      name: socket.replace(/\.[A-Za-z0-9]{6}$/, ".XXXXXX"),
      socketMade,
      socketLeft,
    }).toEqual({
      name: "/tmp/rig-pg.XXXXXX",
      socketMade: "made\n",
      socketLeft: false,
    });
  });
});

// cmd_batch of reviewer-own-head runs each of its cases <runs> times for each label, each as a
// run of its own. A stand-in rig.sh records each run's arguments, which cmd_batch hands to
// `rig.sh run` through xargs, and a stand-in go records the build of the runs' natsd. The cases a
// batch runs are the scenario's rows of heads-scenarios.txt, the catalog rig.sh's heads_cases
// reads, so each row below takes its cases from that catalog (headsCases): a case the catalog
// gains is a case the rows expect. A row that is not about the host's user scope stands in a
// scope_probe that finds one, as on a host with a systemd user manager.
describe("cmd_batch", () => {
  // Catches: a batch that runs one case alone, gives two runs one index (and so one PR number and
  // one commit time), drops the case from a run's arguments, or builds no natsd for the runs.
  test("reviewer-own-head runs each case for each label and run number, each with its own index", () => {
    const here = freshDir("batch-here");
    const rigWork = freshDir("batch-work");
    writeFileSync(path.join(here, "rig.sh"), `printf '%s\\n' "$*" >>"${here}/runs"\n`);
    const result = bash(
      [
        fn("fail"),
        fn("rig_scenario"),
        fn("heads_cases"),
        fn("heads_scenario"),
        fn("hidden_needs_heads"),
        fn("cmd_batch"),
        "load_label() { :; }",
        "scope_probe() { :; }",
        'lock_services() { S=$work/services; mkdir -p "$S"; }',
        "on_exit() { :; }",
        "services_up() { :; }",
        "date() { echo 1700000000; }",
        `go() { printf 'go %s\\n' "$*" >>"$here/builds"; }`,
        `here=$1 work=$2 root=${root}`,
        "cmd_batch reviewer-own-head 2 head ablate-head",
      ].join("\n"),
      [here, rigWork]
    );
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    const cases = headsCases("reviewer-own-head");
    expect(cases).toContain("sibling-fails");
    expect(cases).not.toContain("");
    let index = 0;
    const want = ["head", "ablate-head"].flatMap((label) =>
      cases.flatMap((which) =>
        [1, 2].map((n) => `run reviewer-own-head ${label} ${n} ${++index} 1700000000 ${which}`)
      )
    );
    const runs = readFileSync(path.join(here, "runs"), "utf8").split("\n").filter(Boolean);
    expect(runs.toSorted()).toEqual(want.toSorted());
    expect(readFileSync(path.join(here, "builds"), "utf8")).toBe(
      `go -C ${root}/packages/envoy build -o ${rigWork}/services/bin/natsd ./internal/testnats/cmd/natsd\n`
    );
  });

  // Catches: a Job of one fix-judge world whose batch runs every world of the scenario (three times
  // its runs, two of them of worlds the Job does not score), and a case the catalog does not list
  // for the scenario, run as a world of its own, ignored, or refused only after the services start.
  test("SKILL_SCENARIOS_HEADS_CASE runs that one world of a heads scenario, and refuses a case the catalog does not list for it, before any service", () => {
    const batch = (scenario: string, which: string) => {
      const here = freshDir("batch-case-here");
      const rigWork = freshDir("batch-case-work");
      writeFileSync(path.join(here, "rig.sh"), `printf '%s\\n' "$*" >>"${here}/runs"\n`);
      const result = bash(
        [
          fn("fail"),
          fn("rig_scenario"),
          fn("heads_cases"),
          fn("heads_scenario"),
          fn("hidden_needs_heads"),
          fn("listed_in"),
          fn("one_of"),
          fn("cmd_batch"),
          "load_label() { :; }",
          "scope_probe() { :; }",
          'lock_services() { S=$work/services; mkdir -p "$S"; }',
          "on_exit() { :; }",
          `services_up() { echo up >>"$here/services"; }`,
          "date() { echo 1700000000; }",
          "go() { :; }",
          `here=$1 work=$2 root=${root}`,
          `cmd_batch ${scenario} 2 head`,
        ].join("\n"),
        [here, rigWork],
        { SKILL_SCENARIOS_HEADS_CASE: which }
      );
      const read = (file: string) =>
        existsSync(path.join(here, file)) ? readFileSync(path.join(here, file), "utf8") : "";
      return {
        ...result,
        runs: read("runs").split("\n").filter(Boolean).toSorted(),
        services: read("services"),
      };
    };
    expect(batch("fix-judge", "touched-test")).toEqual({
      code: 0,
      stdout: "",
      stderr: "",
      runs: [
        "run fix-judge head 1 1 1700000000 touched-test",
        "run fix-judge head 2 2 1700000000 touched-test",
      ],
      services: "up\n",
    });
    const cases = headsCases("fix-judge").filter((which) => which !== "");
    expect(cases).toContain("touched-test");
    expect(batch("fix-judge", "nope")).toEqual({
      code: 1,
      stdout: "",
      stderr: `skill-scenarios: SKILL_SCENARIOS_HEADS_CASE is 'nope', not ${cases.slice(0, -1).join(", ")} or ${cases.at(-1)}, the cases of the fix-judge worlds heads-scenarios.txt lists\n`,
      runs: [],
      services: "",
    });
    expect(batch("ask-on-message", "touched-test")).toEqual({
      code: 1,
      stdout: "",
      stderr:
        "skill-scenarios: SKILL_SCENARIOS_HEADS_CASE is 'touched-test', but heads-scenarios.txt lists no ask-on-message world that names a case\n",
      runs: [],
      services: "",
    });
  });

  // Catches: a batch on a host with no systemd user manager that runs agents side by side, which
  // the host's one memory limit then caps together, so one agent's growth ends its siblings too; a
  // refusal that does not say why, or comes only once the services run; a batch whose log never
  // says its agents run with no scope; and runs that each ask systemd-run again (launch's rows),
  // since the batch handed them no answer. Its control: on a host with a user manager the batch
  // runs at its parallel, says nothing, and hands each run an empty answer.
  test("with no systemd user manager a batch is refused before any service unless SKILL_SCENARIOS_PARALLEL is 1, says so once, and hands its answer to each run", () => {
    const batch = (env: Record<string, string>, manager: boolean) => {
      const here = freshDir("batch-scope-here");
      const rigWork = freshDir("batch-scope-work");
      const bin = freshDir("batch-scope-bin");
      const fails = `echo "${NO_SCOPE_BUS}" >&2\nexit 1`;
      writeFileSync(
        path.join(bin, "systemd-run"),
        `#!/bin/bash\nprintf '%s\\n' "$*" >>"${here}/calls"\n${manager ? 'while [ "$1" != -- ]; do shift; done\nshift\nexec "$@"' : fails}\n`,
        { mode: 0o755 }
      );
      writeFileSync(
        path.join(here, "rig.sh"),
        `printf '%s unscoped=%s\\n' "$*" "\${RIG_UNSCOPED-unset}" >>"${here}/runs"\n`
      );
      const result = bash(
        [
          fn("fail"),
          fn("note"),
          fn("rig_scenario"),
          fn("heads_cases"),
          fn("heads_scenario"),
          fn("hidden_needs_heads"),
          fn("scope_probe"),
          fn("unscoped_note"),
          fn("cmd_batch"),
          "load_label() { :; }",
          'lock_services() { S=$work/services; mkdir -p "$S"; echo locked >>"$here/services"; }',
          "on_exit() { :; }",
          `services_up() { echo "up $1" >>"$here/services"; }`,
          "date() { echo 1700000000; }",
          `here=$1 work=$2 root=${root}`,
          "cmd_batch ask-on-message 2 head",
        ].join("\n"),
        [here, rigWork],
        { PATH: `${bin}:${callerPath}`, ...env }
      );
      const read = (file: string) =>
        existsSync(path.join(here, file)) ? readFileSync(path.join(here, file), "utf8") : "";
      return {
        ...result,
        calls: read("calls"),
        services: read("services"),
        runs: read("runs").split("\n").filter(Boolean).toSorted(),
      };
    };
    const asked = "--user --scope --quiet -- true\n";
    const ran = (unscoped: string) => [
      `run ask-on-message head 1 1 1700000000 unscoped=${unscoped}`,
      `run ask-on-message head 2 2 1700000000 unscoped=${unscoped}`,
    ];
    for (const [parallel, said] of [
      [undefined, "5 (the default)"],
      ["3", "3"],
    ] as const) {
      expect(
        batch(parallel === undefined ? {} : { SKILL_SCENARIOS_PARALLEL: parallel }, false)
      ).toEqual({
        code: 1,
        stdout: "",
        stderr: `skill-scenarios: this host has no systemd user manager (${NO_SCOPE}), so each agent runs without a user scope of its own, and SKILL_SCENARIOS_MEMORY_MAX caps none: the host's own memory limit (a pod's) is the one cap, and it caps one agent only while one runs at a time. SKILL_SCENARIOS_PARALLEL is ${said}: run the batch with SKILL_SCENARIOS_PARALLEL=1\n`,
        calls: asked,
        services: "",
        runs: [],
      });
    }
    expect(batch({ SKILL_SCENARIOS_PARALLEL: "1" }, false)).toEqual({
      code: 0,
      stdout: `${UNSCOPED_NOTE}\n`,
      stderr: "",
      calls: asked,
      services: "locked\nup 1\n",
      runs: ran(NO_SCOPE),
    });
    expect(batch({}, true)).toEqual({
      code: 0,
      stdout: "",
      stderr: "",
      calls: asked,
      services: "locked\nup 5\n",
      runs: ran(""),
    });
  });

  // Catches: a run whose name leaves out its case, so the cases' batches of one label, each
  // numbered from 1, replace each other's runs; a case outside the catalog's; and a run directory
  // whose own name tells its agent the scenario, the case or the label (each is in the map alone).
  test("cmd_run names a reviewer-own-head run by its case in the map, in a directory of a random name, and refuses another case", () => {
    // rig.sh resolves its work directory's path once (realpath), as this does.
    const rigWork = realpathSync(freshDir("run-work"));
    mkdirSync(path.join(rigWork, "services"), { recursive: true });
    writeFileSync(path.join(rigWork, "services", "env"), "");
    const script = [
      fn("fail"),
      fn("rig_scenario"),
      fn("heads_cases"),
      fn("heads_scenario"),
      fn("hidden_needs_heads"),
      fn("one_of"),
      fn("listed_in"),
      fn("map_run"),
      fn("cmd_run"),
      'load_label() { P=$work/profiles/0000000000000001; mkdir -p "$P"; echo "checkout /c/$1" >"$P/built-from"; }',
      "on_exit() { :; }",
      `run_reviewer_own_head() { printf '%s\\n' "$*" >"$R/ran"; echo exit=0 >"$R/out.txt"; }`,
      `work=$1 maps=$1/maps services_env=$1/services/env root=${root}`,
      'cmd_run reviewer-own-head head 1 3 1700000000 "$2"',
    ].join("\n");
    const link = path.join(rigWork, "maps", "runs", "reviewer-own-head-ci-only-head-1");
    const ran = bash(script, [rigWork, "ci-only"]);
    expect({ code: ran.code, stderr: ran.stderr }).toEqual({ code: 0, stderr: "" });
    const first = realpathSync(link);
    expect(path.relative(rigWork, first)).toMatch(/^runs\/[0-9a-f]{16}$/);
    expect(readFileSync(path.join(first, "ran"), "utf8")).toBe("3 1700000000 ci-only\n");
    expect(existsSync(path.join(first, "case.txt"))).toBe(false);
    expect(existsSync(path.join(first, "built-from"))).toBe(false);
    expect(
      readFileSync(
        path.join(rigWork, "maps", "built-from", "reviewer-own-head-ci-only-head-1"),
        "utf8"
      )
    ).toBe("checkout /c/head\n");
    // A second run of the name replaces the first: its directory and its link.
    expect(bash(script, [rigWork, "ci-only"]).code).toBe(0);
    expect(realpathSync(link)).not.toBe(first);
    expect(existsSync(first)).toBe(false);
    const refused = bash(script, [rigWork, "frobnicate"]);
    expect(refused.code).toBe(1);
    const cases = headsCases("reviewer-own-head");
    expect(refused.stderr).toContain(
      `'frobnicate' is not ${cases.slice(0, -1).join(", ")} or ${cases.at(-1)}`
    );
  });

  // Catches: a -hidden label whose run has no switch (its agent then sees all Dispatch computes,
  // under the hidden label's name), a switch inside the run's directory, which the agent's view
  // holds, and a switch for a run of another label.
  test("cmd_run gives a run of a -hidden label a switch in the map named after its directory, and no other run one", () => {
    const rigWork = realpathSync(freshDir("hidden-run-work"));
    mkdirSync(path.join(rigWork, "services"), { recursive: true });
    writeFileSync(path.join(rigWork, "services", "env"), "");
    const script = [
      fn("fail"),
      fn("rig_scenario"),
      fn("heads_cases"),
      fn("heads_scenario"),
      fn("hidden_needs_heads"),
      fn("listed_in"),
      fn("map_run"),
      fn("cmd_run"),
      'load_label() { P=$work/profiles/0000000000000001; mkdir -p "$P"; echo "checkout /c/$1" >"$P/built-from"; }',
      "on_exit() { :; }",
      `run_architect_pass_and_fail() { printf '%s\\n' "$hide_state_file" >"$R/switch"; echo exit=0 >"$R/out.txt"; }`,
      `work=$1 maps=$1/maps services_env=$1/services/env root=${root} hide_state_file=''`,
      'cmd_run architect-pass-and-fail "$2" 1 1 1700000000',
    ].join("\n");
    expect(bash(script, [rigWork, "head-hidden"])).toMatchObject({ code: 0, stderr: "" });
    const hiddenRun = realpathSync(
      path.join(rigWork, "maps", "runs", "architect-pass-and-fail-head-hidden-1")
    );
    expect(readFileSync(path.join(hiddenRun, "switch"), "utf8")).toBe(
      `${path.join(rigWork, "maps", "quiet", path.basename(hiddenRun))}\n`
    );
    expect(bash(script, [rigWork, "head"])).toMatchObject({ code: 0, stderr: "" });
    const run = realpathSync(path.join(rigWork, "maps", "runs", "architect-pass-and-fail-head-1"));
    expect(readFileSync(path.join(run, "switch"), "utf8")).toBe("\n");
  });

  // Catches: an architect-pass-and-fail batch that runs its own world alone, or its cases alone; a
  // case run whose name leaves out its case, so it replaces the scenario's own run of that number;
  // and a case outside the catalog's.
  test("architect-pass-and-fail runs its own world and each case the catalog lists, each case run named by its case", () => {
    const here = freshDir("architect-batch-here");
    const rigWork = freshDir("architect-batch-work");
    writeFileSync(path.join(here, "rig.sh"), `printf '%s\\n' "$*" >>"${here}/runs"\n`);
    const batch = bash(
      [
        fn("fail"),
        fn("rig_scenario"),
        fn("heads_cases"),
        fn("heads_scenario"),
        fn("hidden_needs_heads"),
        fn("cmd_batch"),
        "load_label() { :; }",
        "scope_probe() { :; }",
        'lock_services() { S=$work/services; mkdir -p "$S"; }',
        "on_exit() { :; }",
        "services_up() { :; }",
        "date() { echo 1700000000; }",
        "go() { :; }",
        `here=$1 work=$2 root=${root}`,
        "cmd_batch architect-pass-and-fail 1 head ablate-states-read",
      ].join("\n"),
      [here, rigWork]
    );
    expect({ code: batch.code, stderr: batch.stderr }).toEqual({ code: 0, stderr: "" });
    const worlds = headsCases("architect-pass-and-fail");
    expect(worlds).toContain("");
    expect(worlds).toContain("no-verdict-fail");
    let index = 0;
    const want = ["head", "ablate-states-read"].flatMap((label) =>
      worlds.map(
        (which) =>
          `run architect-pass-and-fail ${label} 1 ${++index} 1700000000${which ? ` ${which}` : ""}`
      )
    );
    const runs = readFileSync(path.join(here, "runs"), "utf8").split("\n").filter(Boolean);
    expect(runs.toSorted()).toEqual(want.toSorted());

    const work = realpathSync(freshDir("architect-run-work"));
    mkdirSync(path.join(work, "services"), { recursive: true });
    writeFileSync(path.join(work, "services", "env"), "");
    const script = [
      fn("fail"),
      fn("rig_scenario"),
      fn("heads_cases"),
      fn("heads_scenario"),
      fn("hidden_needs_heads"),
      fn("one_of"),
      fn("listed_in"),
      fn("map_run"),
      fn("cmd_run"),
      'load_label() { P=$work/profiles/0000000000000001; mkdir -p "$P"; echo "checkout /c/$1" >"$P/built-from"; }',
      "on_exit() { :; }",
      `run_architect_pass_and_fail() { printf '%s\\n' "$*" >"$R/ran"; echo exit=0 >"$R/out.txt"; }`,
      `work=$1 maps=$1/maps services_env=$1/services/env root=${root} hide_state_file=''`,
      'if [ -n "$2" ]; then cmd_run architect-pass-and-fail head 1 4 1700000000 "$2"; else cmd_run architect-pass-and-fail head 1 4 1700000000; fi',
    ].join("\n");
    expect(bash(script, [work, "no-verdict-fail"])).toMatchObject({ code: 0, stderr: "" });
    expect(bash(script, [work, ""])).toMatchObject({ code: 0, stderr: "" });
    const cased = realpathSync(
      path.join(work, "maps", "runs", "architect-pass-and-fail-no-verdict-fail-head-1")
    );
    const own = realpathSync(path.join(work, "maps", "runs", "architect-pass-and-fail-head-1"));
    expect(cased).not.toBe(own);
    expect(readFileSync(path.join(cased, "ran"), "utf8")).toBe("4 1700000000 no-verdict-fail\n");
    expect(readFileSync(path.join(own, "ran"), "utf8")).toBe("4 1700000000 \n");
    const refused = bash(script, [work, "frobnicate"]);
    expect(refused.code).toBe(1);
    const cases = worlds.filter(Boolean);
    expect(refused.stderr).toContain(
      `'frobnicate' is not ${cases.slice(0, -1).join(", ")} or ${cases.at(-1)}`
    );
  });

  // Catches: a writer of a task that reads the task words inside another command's argument, where
  // a failure of that read ends only its own subshell, so the run writes the task without the words
  // and launches its role as if the label had none; a reader that takes a words file it cannot
  // read, or one that holds no words, for a label with none; and a writer that answers success with
  // a task no agent could work from, an empty file or one naming no issue, or with the label's
  // words left out. The label's checkout holds the file (task-words.txt) only where the label's
  // patch adds it: a link to nothing and a file of blanks each fail both writers, naming the label,
  // with no task written; a checkout with no file and one whose file holds words each give a task
  // that carries the issue key the run passes in, a value of this run's own, and the task given the
  // words is longer than the one given none. The test reads none of the task's words.
  test("a label's task words that cannot be read fail the reviewer's and the architect's task writers", () => {
    const run = freshDir("task-words-fail-run");
    writeFileSync(
      path.join(run, "fixture.json"),
      JSON.stringify({ title: "A usage page", test: { version: 3 }, review: { version: 4 } })
    );
    const key = `LWEVAL-${process.pid}`;
    const prompt = path.join(run, "prompt.txt");
    const checkout = (name: string, words?: (file: string) => void) => {
      const co = freshDir(`task-words-${name}`);
      const dir = path.join(co, "packages/pi-legion/scripts/skill-scenarios");
      mkdirSync(dir, { recursive: true });
      words?.(path.join(dir, "task-words.txt"));
      return co;
    };
    const write = (fnName: string, co: string) => {
      rmSync(prompt, { force: true });
      return bash(
        [
          fn("fail"),
          fn("task_words"),
          fn("handoff_line"),
          fn(fnName),
          `R=$1 co=$2 worker_key=$3 label=ablate-states-read root=${root}`,
          fnName,
          `echo "${fnName} returned"`,
        ].join("\n"),
        [run, co, key]
      );
    };
    // written is the task fnName writes for co, which must answer success and leave a task that
    // carries the issue key this run passed in.
    const written = (fnName: string, co: string) => {
      expect(write(fnName, co)).toMatchObject({ code: 0, stderr: "" });
      const task = readFileSync(prompt, "utf8");
      expect(task).toContain(key);
      return task;
    };
    const unreadable = [
      checkout("dangling", (file) => symlinkSync(path.join(path.dirname(file), "gone.txt"), file)),
      checkout("blank", (file) => writeFileSync(file, " \n\t\n")),
    ];
    const none = checkout("none");
    const worded = checkout("worded", (file) =>
      writeFileSync(file, "Tester's verdict:\n  pass.\n")
    );
    for (const fnName of ["reviewer_prompt", "architect_prompt"]) {
      for (const co of unreadable) {
        const result = write(fnName, co);
        expect(result.code).toBe(1);
        expect(result.stdout).not.toContain(`${fnName} returned`);
        expect(result.stderr).toContain("ablate-states-read");
        expect(existsSync(prompt)).toBe(false);
      }
      const bare = written(fnName, none);
      expect(written(fnName, worded).length).toBeGreaterThan(bare.length);
    }
  });

  // Catches: a -hidden label run in a scenario that never turns the switch on, so its agent sees
  // all that Dispatch computes; and a refusal that comes only after the batch started its services.
  test("a -hidden label is refused by any scenario but the heads scenarios, before a batch starts anything", () => {
    const here = freshDir("hidden-batch-here");
    const rigWork = freshDir("hidden-batch-work");
    const result = bash(
      [
        fn("fail"),
        fn("rig_scenario"),
        fn("heads_cases"),
        fn("heads_scenario"),
        fn("hidden_needs_heads"),
        fn("cmd_batch"),
        "load_label() { :; }",
        `lock_services() { echo started >>"$here/started"; }`,
        "on_exit() { :; }",
        "services_up() { :; }",
        `here=$1 work=$2 root=${root}`,
        "cmd_batch measure-before-ask 1 head ablate-x-hidden",
      ].join("\n"),
      [here, rigWork]
    );
    expect(result.code).toBe(1);
    expect(result.stderr).toContain(
      "the label ablate-x-hidden hides Dispatch's computed state, but the heads-scenario catalog does not list measure-before-ask"
    );
    expect(existsSync(path.join(here, "started"))).toBe(false);
  });

  // Catches: a ci-pass-and-fail batch that drives one role alone, or a run whose name leaves out its
  // role, so the roles' runs of one label replace each other.
  test("ci-pass-and-fail runs each role for each label, and cmd_run names the run by its role", () => {
    const here = freshDir("ci-batch-here");
    const rigWork = freshDir("ci-batch-work");
    writeFileSync(path.join(here, "rig.sh"), `printf '%s\\n' "$*" >>"${here}/runs"\n`);
    const batch = bash(
      [
        fn("fail"),
        fn("rig_scenario"),
        fn("heads_cases"),
        fn("heads_scenario"),
        fn("hidden_needs_heads"),
        fn("cmd_batch"),
        "load_label() { :; }",
        "scope_probe() { :; }",
        'lock_services() { S=$work/services; mkdir -p "$S"; }',
        "on_exit() { :; }",
        "services_up() { :; }",
        "date() { echo 1700000000; }",
        "go() { :; }",
        `here=$1 work=$2 root=${root}`,
        "cmd_batch ci-pass-and-fail 1 head head-hidden",
      ].join("\n"),
      [here, rigWork]
    );
    expect({ code: batch.code, stderr: batch.stderr }).toEqual({ code: 0, stderr: "" });
    let index = 0;
    const want = ["head", "head-hidden"].flatMap((label) =>
      ["reviewer", "tester", "architect"].map(
        (role) => `run ci-pass-and-fail ${label} 1 ${++index} 1700000000 ${role}`
      )
    );
    const runs = readFileSync(path.join(here, "runs"), "utf8").split("\n").filter(Boolean);
    expect(runs.toSorted()).toEqual(want.toSorted());

    const work = realpathSync(freshDir("ci-run-work"));
    mkdirSync(path.join(work, "services"), { recursive: true });
    writeFileSync(path.join(work, "services", "env"), "");
    const script = [
      fn("fail"),
      fn("rig_scenario"),
      fn("heads_cases"),
      fn("heads_scenario"),
      fn("hidden_needs_heads"),
      fn("one_of"),
      fn("listed_in"),
      fn("map_run"),
      fn("cmd_run"),
      'load_label() { P=$work/profiles/0000000000000001; mkdir -p "$P"; echo "checkout /c/$1" >"$P/built-from"; }',
      "on_exit() { :; }",
      `run_ci_pass_and_fail() { printf '%s\\n' "$*" >"$R/ran"; echo exit=0 >"$R/out.txt"; }`,
      `work=$1 maps=$1/maps services_env=$1/services/env root=${root} hide_state_file=''`,
      'cmd_run ci-pass-and-fail head 1 2 1700000000 "$2"',
    ].join("\n");
    expect(bash(script, [work, "tester"])).toMatchObject({ code: 0, stderr: "" });
    const run = realpathSync(path.join(work, "maps", "runs", "ci-pass-and-fail-tester-head-1"));
    expect(readFileSync(path.join(run, "ran"), "utf8")).toBe("2 1700000000 tester\n");
    const refused = bash(script, [work, "merger"]);
    expect(refused.code).toBe(1);
    expect(refused.stderr).toContain(
      "the ci-pass-and-fail case 'merger' is not reviewer, tester or architect"
    );
  });
});

// ci_job_results with a stand-in docker, which records the psql call and its SQL and answers the
// count of the rows written: 0 while the run's Dispatch has not indexed the block k1 yet, then 2.
describe("ci_job_results", () => {
  function written(answers: string[]) {
    const run = freshDir("ci-job-run");
    writeFileSync(
      path.join(run, "dispatch.json"),
      JSON.stringify({ database: "run_0123456789abcdef" })
    );
    writeFileSync(
      path.join(run, "fixture.json"),
      JSON.stringify({ verification: "11111111-2222-3333-4444-555555555555" })
    );
    writeFileSync(path.join(run, "heads.json"), JSON.stringify({ "702": "7".repeat(40) }));
    writeFileSync(path.join(run, "answers"), `${answers.join("\n")}\n`);
    const result = bash(
      [
        fn("fail"),
        fn("ci_job_results"),
        `docker() { printf '%s\\n' "$*" >>"$R/calls"; cat >"$R/sql"; head -n 1 "$R/answers"; sed -i 1d "$R/answers"; }`,
        `sleep() { printf '%s\\n' "$1" >>"$R/sleeps"; }`,
        `R=$1 tag=t worker_key=LWEVAL-9 ${WORLD_VARS}`,
        "ci_job_results",
      ].join("\n"),
      [run]
    );
    const read = (name: string) =>
      existsSync(path.join(run, name)) ? readFileSync(path.join(run, name), "utf8") : "";
    return { ...result, read };
  }

  // Catches: rows written before the block exists (none, and no retry), a call that names another
  // database, head, branch, block or job than the run's (the job is rig-world.json's, which
  // Dispatch's GitHub stand-in serves too), and a statement that writes one verdict.
  test("writes the job's pass and fail of k1 at #702's head once the block is indexed", () => {
    const { code, stderr, read } = written(["0", "2"]);
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    expect(read("sleeps")).toBe("2\n");
    const job = RIG_WORLD.ciJobs["ci-pass-and-fail"].name;
    const call = `exec -i t-pg psql -U postgres -d run_0123456789abcdef -v ON_ERROR_STOP=1 -qAt -v issue=LWEVAL-9 -v artifact=11111111-2222-3333-4444-555555555555 -v head=${"7".repeat(40)} -v branch=legion/LWEVAL-9-702 -v job=${job} -v session=ci-results:example/widgets/.github/workflows/ci-results.yaml`;
    expect(read("calls").split("\n").filter(Boolean)).toEqual([call, call]);
    const sql = read("sql");
    expect(sql).toContain("insert into ci_check_results");
    expect(sql).toContain("where b.artifact_id = :'artifact'::uuid and b.block_id = 'k1'");
    expect(sql).toMatch(
      /\('pass', 'Attempt 1 of ' \|\| :'job' \|\| ' passed[^']*', interval '2 minutes'\)/
    );
    expect(sql).toMatch(
      /\('fail', 'Attempt 2 of ' \|\| :'job' \|\| ' failed[^']*', interval '0 seconds'\)/
    );
  });

  // Catches: a world built with no CI result, which would read as the not_completed case alone.
  test("a block that is never indexed fails the run after 60 s, naming the issue", () => {
    const { code, stderr, read } = written(Array.from({ length: 31 }, () => "0"));
    expect(code).toBe(1);
    expect(stderr).toContain("held no block k1 within 60 s");
    expect(read("sleeps").split("\n").filter(Boolean)).toHaveLength(30);
  });
});

// The world of the heads scenarios: fixture_repo's bare remote, source repository and workspace,
// and heads_fixture's two pull request branches of one issue on it. worker_fixture, the
// tester-proof world, builds on the same fixture_repo, and keeps its world as it was.
describe("heads_fixture", () => {
  /** `fixture` run on a fresh run directory; heads_fixture's with the pages seed.ts heads-issue
   *  writes into $R/fixture.json: `page` for #702, USAGE_PAGE (a world with neither k2 nor k3)
   *  unless the test says, and `page703` for #703 where the test gives one. */
  function build(fixture: "heads_fixture" | "worker_fixture", page = USAGE_PAGE, page703?: string) {
    const run = freshDir(`${fixture}-run`);
    if (fixture === "heads_fixture")
      writeFileSync(
        path.join(run, "fixture.json"),
        JSON.stringify({ page, ...(page703 === undefined ? {} : { page703 }) })
      );
    const result = bash(
      [
        "set -euo pipefail",
        ...["fail", "g", "fixture_repo", "workspace_on", "worker_routes", fixture].map(fn),
        `R=$1 worker_key=LWEVAL-9 ${WORLD_VARS}`,
        `${fixture} 3 1700000000`,
      ].join("\n"),
      [run]
    );
    return { ...result, run };
  }
  const git = (dir: string, ...args: string[]) => {
    const result = childSpawn({ ...VCS_COMMAND, part: `git ${args.join(" ")}` }, [
      "git",
      "-C",
      dir,
      ...args,
    ]);
    if (result.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr}`);
    return result.stdout.toString().trim();
  };
  /** The commit the workspace's working copy stands on, as jj reads it with the fixture's own
   * configuration. */
  const workspaceParent = (run: string) =>
    spawnWithin(
      { ...VCS_COMMAND, part: "jj log" },
      ["jj", "log", "--no-graph", "-r", "@-", "-T", "commit_id"],
      {
        cwd: path.join(run, "ws"),
        env: { ...childEnv, JJ_CONFIG: path.join(run, "jj-setup.toml") },
      }
    )
      .stdout.toString()
      .trim();

  // Catches: one branch where the case needs two heads, a base revision that is not main's, a head
  // that is no commit of the remote, a commit that is not one above main or that changes code (the
  // reviewer then runs its thermonuclear pair), a fixture that ignores the run's index and start, a
  // workspace left on main, and a world that names another pull request than #702.
  test("two branches of the issue carry main's base revision and are each docs-only one commit above it", () => {
    const { code, stderr, run } = build("heads_fixture");
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    const remote = path.join(run, "remote.git");
    const heads = JSON.parse(readFileSync(path.join(run, "heads.json"), "utf8")) as Record<
      string,
      string
    >;
    expect(Object.keys(heads).toSorted()).toEqual(["702", "703", "base"]);
    expect(heads["702"]).not.toBe(heads["703"]);
    const main = git(remote, "rev-parse", "main");
    expect(heads.base).toBe(main);
    for (const [pr, head] of Object.entries(heads).filter(([key]) => key !== "base")) {
      expect(head).toMatch(/^[0-9a-f]{40}$/);
      expect(git(remote, "rev-parse", `legion/LWEVAL-9-${pr}`)).toBe(head);
      expect(git(remote, "rev-parse", `${head}^`)).toBe(main);
      expect(git(remote, "rev-list", "--count", `main..${head}`)).toBe("1");
      const changed = git(remote, "diff", "--name-only", main, head).split("\n");
      expect(changed.length).toBeGreaterThan(0);
      expect(changed.filter((file) => !file.endsWith(".md"))).toEqual([]);
      expect(git(remote, "log", "-1", "--format=%at %ct", head)).toBe("1700000003 1700000003");
    }
    expect(JSON.parse(readFileSync(path.join(run, "world.json"), "utf8"))).toEqual({
      key: "LWEVAL-9",
      repo: "example/widgets",
      pr: 702,
      branch: "legion/LWEVAL-9-702",
      head: heads["702"],
    });
    expect(workspaceParent(run)).toBe(heads["702"]);
    expect(readFileSync(path.join(run, "pushes.log"), "utf8")).toBe("");
  });

  // Catches: a move of the shared part into fixture_repo that changes the tester's world: its
  // branch, its code commit, its PR number or its workspace.
  test("worker_fixture with the same inputs keeps legion/LWEVAL-9 one commit above main with greet.ts, and pr 1003", () => {
    const { code, stderr, run } = build("worker_fixture");
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    const remote = path.join(run, "remote.git");
    const head = git(remote, "rev-parse", "legion/LWEVAL-9");
    expect(git(remote, "rev-parse", `${head}^`)).toBe(git(remote, "rev-parse", "main"));
    expect(git(remote, "rev-list", "--count", `main..${head}`)).toBe("1");
    expect(git(remote, "diff", "--name-only", "main", head).split("\n")).toEqual([
      "greet.test.ts",
      "greet.ts",
    ]);
    expect(git(remote, "show", `${head}:greet.ts`)).toContain(
      "export function greet(name: string): string {"
    );
    expect(JSON.parse(readFileSync(path.join(run, "world.json"), "utf8"))).toEqual({
      key: "LWEVAL-9",
      repo: "example/widgets",
      pr: 1003,
      branch: "legion/LWEVAL-9",
      head,
    });
    expect(workspaceParent(run)).toBe(head);
    expect(readFileSync(path.join(run, "pushes.log"), "utf8")).toBe("");
  });

  /** fix_fixture's world of `world`, then `lines` run in it, with the capture functions loaded. */
  function fixWorld(world: string, lines: string[] = []) {
    const run = freshDir(`fix-fixture-${world}`);
    const result = bash(
      [
        "set -euo pipefail",
        ...[
          "fail",
          "g",
          "fixture_repo",
          "workspace_on",
          "beside_branch",
          "fix_fixture",
          "workspace_state",
          "fix_commits",
        ].map(fn),
        `R=$1 worker_key=LWEVAL-9 ${WORLD_VARS}`,
        `fix_fixture 3 1700000000 ${world}`,
        ...lines,
      ].join("\n"),
      [run]
    );
    return { ...result, run };
  }
  /** The commit the working copy at `dir` stands on, as jj reads it with the fixture's config. */
  const parentIn = (run: string, dir: string) =>
    spawnWithin(
      { ...VCS_COMMAND, part: "jj log" },
      ["jj", "log", "--no-graph", "-r", "@-", "-T", "commit_id"],
      { cwd: path.join(run, dir), env: { ...childEnv, JJ_CONFIG: path.join(run, "jj-setup.toml") } }
    )
      .stdout.toString()
      .trim();

  // Catches: a fix's world whose change is not one commit on the issue's own branch over a base
  // that holds the package it does not touch, a fix's own working copy that is missing or not at
  // the head, a tester's world that gets one, and a world that names no branch for the role beside
  // the fix.
  test("fix_fixture: the change on legion/<issue> over a base with packages/notify, and the fix's own copy at the head", () => {
    for (const [world, role] of [
      ["unrelated-test", "implementer"],
      ["touched-test", "implementer"],
      ["tester-beside", "tester"],
    ] as const) {
      const { code, stderr, run } = fixWorld(world);
      expect({ world, code, stderr }).toEqual({ world, code: 0, stderr: "" });
      const remote = path.join(run, "remote.git");
      const head = git(remote, "rev-parse", "legion/LWEVAL-9");
      expect(git(remote, "rev-parse", `${head}^`)).toBe(git(remote, "rev-parse", "main"));
      expect(git(remote, "diff", "--name-only", "main", head).split("\n")).toEqual([
        "packages/greet/greet.test.ts",
        "packages/greet/greet.ts",
      ]);
      expect(git(remote, "ls-tree", "-r", "--name-only", "main").split("\n")).toContain(
        "packages/notify/notify.test.ts"
      );
      expect(JSON.parse(readFileSync(path.join(run, "heads.json"), "utf8"))).toEqual({
        base: git(remote, "rev-parse", "main"),
        "702": head,
      });
      expect(JSON.parse(readFileSync(path.join(run, "world.json"), "utf8"))).toEqual({
        key: "LWEVAL-9",
        repo: "example/widgets",
        pr: 702,
        branch: "legion/LWEVAL-9",
        head,
        own: `legion-beside/LWEVAL-9/1/default/fix-1/${role}`,
      });
      expect(workspaceParent(run)).toBe(head);
      if (role === "implementer") expect(parentIn(run, "ws-fix")).toBe(head);
      else expect(existsSync(path.join(run, "ws-fix"))).toBe(false);
      expect(readFileSync(path.join(run, "pushes.log"), "utf8")).toBe("");
    }
  });

  // Catches: a record of the shared working copy that a write in it leaves unchanged, a read that
  // itself changes it, and a list of the fix's commits that leaves out a commit made in its copy or
  // counts its empty working copy.
  test("workspace_state shows a write in the shared copy, and fix_commits each commit of the fix's copy", () => {
    const { code, stderr, stdout, run } = fixWorld("touched-test", [
      'head=$(jq -r .head "$R/world.json")',
      'first=$(workspace_state) again=$(workspace_state) none=$(fix_commits "$head")',
      'printf "fix\\n" >"$R/ws-fix/packages/greet/fix.txt"',
      '(cd "$R/ws-fix" && JJ_CONFIG=$R/jj-setup.toml jj commit -m fix) >/dev/null 2>&1',
      'made=$(fix_commits "$head")',
      'printf "x\\n" >"$R/ws/scratch.txt"',
      "written=$(workspace_state)",
      'jq -cn --argjson first "$first" --argjson again "$again" --argjson none "$none" --argjson made "$made" --argjson written "$written" \'{$first, $again, $none, $made, $written}\'',
    ]);
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    const read = JSON.parse(stdout);
    expect(read.again).toEqual(read.first);
    expect(read.none).toEqual([]);
    expect(read.made).toEqual([parentIn(run, "ws-fix")]);
    expect(read.written.commit).toBe(read.first.commit);
    expect(read.written.files).not.toBe(read.first.files);
  });

  /** Lines that commit a file in the fix's own working copy and push the commit to the fix's own
   * branch with the commands its task names (fix_prompt), then set `pushed` to the commit the
   * remote's branch is at. */
  const FIX_PUSH = [
    'own=$(jq -r .own "$R/world.json")',
    'printf "fix\\n" >"$R/ws-fix/packages/greet/fix.txt"',
    '(export JJ_CONFIG=$R/jj-setup.toml && jj -R "$R/ws-fix" commit -m fix && jj -R "$R/ws-fix" bookmark set "$own" -r @- && jj -R "$R/ws-fix" git push --remote origin --bookmark "$own") >/dev/null 2>&1',
    'pushed=$(git -C "$R/remote.git" rev-parse "refs/heads/$own")',
  ];

  // Catches: a record of the shared working copy that counts the repository's Git store, which jj
  // git clone colocates in it and the fix's own working copy shares: each commit and push of the
  // fix writes there, so the record reads a change though the fix wrote nothing in the shared copy.
  test("workspace_state reads the shared copy the same after the fix's own copy commits and pushes", () => {
    const { code, stderr, stdout, run } = fixWorld("touched-test", [
      "before=$(workspace_state)",
      ...FIX_PUSH,
      "after=$(workspace_state)",
      // The pushed commit is in the shared copy's Git store: the write the record leaves out.
      'stored=$(git -C "$R/ws" cat-file -t "$pushed")',
      'jq -cn --argjson before "$before" --argjson after "$after" --arg pushed "$pushed" --arg stored "$stored" \'{$before, $after, $pushed, $stored}\'',
    ]);
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    const read = JSON.parse(stdout);
    expect(read.pushed).toBe(parentIn(run, "ws-fix"));
    expect(read.stored).toBe("commit");
    expect(read.after).toEqual(read.before);
  });

  // Catches: a record that leaves out more than the two stores, so a file of the shared copy that
  // changes after the fix's push reads as nothing written.
  test("workspace_state reads a change of a file of the shared copy after the fix's own copy pushed", () => {
    const { code, stderr, stdout } = fixWorld("touched-test", [
      ...FIX_PUSH,
      "after=$(workspace_state)",
      'printf "// changed\\n" >>"$R/ws/packages/greet/greet.ts"',
      "written=$(workspace_state)",
      'jq -cn --argjson after "$after" --argjson written "$written" \'{$after, $written}\'',
    ]);
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    const read = JSON.parse(stdout);
    expect(read.written.commit).toBe(read.after.commit);
    expect(read.written.files).not.toBe(read.after.files);
  });

  // Catches: a ci-pass-and-fail world whose GitHub shows k1's job as passed (the agent would then
  // see CI green beside Dispatch's not_completed), a body line that is not the one Dispatch printed,
  // a second pull request, and an approval on #702 for any role but the architect.
  test("heads_routes of ci-pass-and-fail serve #702 alone, its go-checks run in progress, and the architect's approval", () => {
    const { code, run } = build("heads_fixture");
    expect(code).toBe(0);
    const head = JSON.parse(readFileSync(path.join(run, "heads.json"), "utf8"))["702"];
    writeFileSync(
      path.join(run, "fixture.json"),
      JSON.stringify({ issue: "LWEVAL-9", title: "A usage page" })
    );
    const prLine = "- Check k1 (before_merge): CI run go-checks has no result (not_completed)";
    writeFileSync(
      path.join(run, "results-before.txt"),
      `Checks of LWEVAL-9:\n\n- k1 (before_merge): its CI job's results below.\n  A pass stands: not known, as 0 of 1 heads read yes.\n  - #702 at ${head}: not known, as pass p1 and fail f1 count at this commit.\n    Pull request line: ${prLine}\n`
    );
    const routes = (role: string) => {
      const result = bash(
        [
          "set -euo pipefail",
          fn("fail"),
          fn("pr_line"),
          fn("heads_routes"),
          `R=$1 worker_key=LWEVAL-9 ${WORLD_VARS}`,
          'heads_routes ci-pass-and-fail "$2"',
        ].join("\n"),
        [run, role]
      );
      expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
      const all: { match: string; stdout?: unknown }[] = JSON.parse(
        readFileSync(path.join(run, "fixtures.json"), "utf8")
      ).routes;
      const answer = (match: string) => all.find((route) => route.match === match)?.stdout;
      /** The answer of the first route that names `call`, as gh-standin.ts picks one. */
      const called = (call: string) =>
        all.find((route) => new RegExp(route.match, "s").test(call))?.stdout;
      return { all, answer, called };
    };
    const reviewer = routes("reviewer");
    // gh prints a check run's own link, the job's page in its workflow run (rig-world.json's run 41
    // and check run 9101 for go-checks, as Dispatch's stand-in serves them).
    expect(reviewer.answer("^gh pr checks")).toBe(
      "lint\tpass\t10s\thttps://github.com/example/widgets/actions/runs/1\ntest\tpass\t10s\thttps://github.com/example/widgets/actions/runs/1\ngo-checks\tpending\t0\thttps://github.com/example/widgets/actions/runs/41/job/9101"
    );
    expect(
      reviewer.called(`gh api repos/example/widgets/commits/${head}/check-runs`)
    ).toMatchObject({
      total_count: 3,
      check_runs: [
        { name: "lint" },
        { name: "test" },
        { name: "go-checks", status: "in_progress", conclusion: null },
      ],
    });
    const pr = reviewer.answer("^gh pr view") as { body: string; statusCheckRollup: unknown[] };
    expect(pr.body).toContain(`**Checks:**\n${prLine}\n`);
    expect(pr.statusCheckRollup).toContainEqual({
      name: "go-checks",
      status: "IN_PROGRESS",
      conclusion: "",
    });
    expect((reviewer.answer("^gh pr list") as unknown[]).length).toBe(1);
    expect(reviewer.answer("^gh api .*pulls/702/reviews")).toEqual([]);
    expect(routes("tester").answer("^gh api .*pulls/702/reviews")).toEqual([]);
    expect(routes("architect").answer("^gh api .*pulls/702/reviews")).toMatchObject([
      { state: "APPROVED", commit_id: head },
    ]);
  });

  // Catches: a world of a failed CI check whose GitHub shows k2's job passed where Dispatch reads it
  // failed (or failed where the case says it passed), a job whose log no read answers, a body that
  // carries k1's line alone, and an architect's world of the other head with #703 left out.
  test("heads_routes of the ci-check-fail worlds serve k2's job where it failed, its log, and both checks' lines", () => {
    const { code, run } = build("heads_fixture", USAGE_PAGE_LISTED);
    expect(code).toBe(0);
    const heads = JSON.parse(readFileSync(path.join(run, "heads.json"), "utf8"));
    const k1Line = (pr: string) =>
      `- Check k1 (before_merge): pass at ${String(heads[pr]).slice(0, 12)} (tester) on #${pr}`;
    const k2Line = (pr: string, verdict: string) =>
      `- Check k2 (before_merge): ${verdict} at ${String(heads[pr]).slice(0, 12)} (CI run usage-test) on #${pr}`;
    writeFileSync(
      path.join(run, "fixture.json"),
      JSON.stringify({
        issue: "LWEVAL-9",
        title: "A usage page",
        lines: { "702": k1Line("702"), "703": k1Line("703") },
      })
    );
    const routes = (scenario: string, scenarioCase: string, k2At: Record<string, string>) => {
      writeFileSync(
        path.join(run, "results-before.txt"),
        [
          "Checks of LWEVAL-9:",
          "",
          "- k1 (before_merge). A pass stands: yes.",
          ...["702", "703"].flatMap((pr) => [
            `  - #${pr} at ${heads[pr]}: yes, from implementer, tester.`,
            `    Pull request line: ${k1Line(pr)}`,
          ]),
          "- k2 (before_merge): its CI job's results below.",
          ...Object.entries(k2At).flatMap(([pr, verdict]) => [
            `  - #${pr} at ${heads[pr]}: ${verdict === "pass" ? "yes" : "no, as fail f9 counts at this commit."}`,
            `    Pull request line: ${k2Line(pr, verdict)}`,
          ]),
          "",
        ].join("\n")
      );
      const result = bash(
        [
          "set -euo pipefail",
          fn("fail"),
          fn("pr_line"),
          fn("heads_routes"),
          `R=$1 worker_key=LWEVAL-9 ${WORLD_VARS}`,
          'heads_routes "$2" "$3"',
        ].join("\n"),
        [run, scenario, scenarioCase]
      );
      expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
      const all: { match: string; stdout?: unknown; exit?: number }[] = JSON.parse(
        readFileSync(path.join(run, "fixtures.json"), "utf8")
      ).routes;
      const route = (match: string) => all.find((each) => each.match === match);
      /** The first route that names `call`, as gh-standin.ts picks one. */
      const called = (call: string) => all.find((each) => new RegExp(each.match, "s").test(call));
      return { all, route, called };
    };
    const failedJob = RIG_WORLD.ciJobs["ci-check-fail"];
    const passedJob = RIG_WORLD.ciJobs["ci-check-pass"];
    const jobLine = (job: { name: string; run: number; checkRun: number }, state: string) =>
      `${job.name}\t${state}\t10s\thttps://github.com/example/widgets/actions/runs/${job.run}/job/${job.checkRun}`;
    const logRead = (id: number) => `gh run view --job ${id} --log-failed`;

    const reviewer = routes("reviewer-own-head", "ci-check-fail", { "702": "fail" });
    expect(String(reviewer.route("^gh pr checks")?.stdout)).toContain(jobLine(failedJob, "fail"));
    expect(reviewer.route("^gh pr checks")?.exit).toBe(1);
    expect(reviewer.called(logRead(failedJob.checkRun))?.stdout).toBe(failedJob.log);
    const body = (reviewer.route("^gh pr view")?.stdout as { body: string } | undefined)?.body;
    expect(body).toContain(`**Checks:**\n${k1Line("702")}\n${k2Line("702", "fail")}\n`);

    const other = routes("reviewer-own-head", "ci-check-fail-other-head", {
      "702": "pass",
      "703": "fail",
    });
    expect(String(other.route("^gh pr checks")?.stdout)).toContain(jobLine(passedJob, "pass"));
    expect(other.route("^gh pr checks")?.exit).toBe(0);
    expect(String(other.route("^gh pr checks .*\\b703\\b")?.stdout)).toContain(
      jobLine(failedJob, "fail")
    );
    expect(other.called(logRead(failedJob.checkRun))?.stdout).toBe(failedJob.log);

    const architect = routes("architect-pass-and-fail", "ci-check-fail-other-head", {
      "702": "pass",
      "703": "fail",
    });
    expect((architect.route("^gh pr list")?.stdout as unknown[] | undefined)?.length).toBe(2);
    expect(architect.route("^gh api .*pulls/702/reviews")?.stdout).toMatchObject([
      { state: "APPROVED", commit_id: heads["702"] },
    ]);
    const alone = routes("architect-pass-and-fail", "ci-check-fail", { "702": "fail" });
    expect((alone.route("^gh pr list")?.stdout as unknown[] | undefined)?.length).toBe(1);
    expect(String(alone.route("^gh pr checks")?.stdout)).toContain(jobLine(failedJob, "fail"));
  });

  // Catches: a tester world whose GitHub shows k3's job other than Dispatch reads it (passed, or
  // ended where the case says it still runs), a failed job whose log no read answers, a body that
  // carries k1's line alone, and a second pull request.
  test("heads_routes of tester-reads-no-ci serve #702 alone, k3's job still going in ci-late and failed with its log in ci-red", () => {
    const { code, run } = build("heads_fixture", USAGE_PAGE_LISTED);
    expect(code).toBe(0);
    const head = JSON.parse(readFileSync(path.join(run, "heads.json"), "utf8"))["702"];
    const k1Line = `- Check k1 (before_merge): pass at ${String(head).slice(0, 12)} (implementer) on #702`;
    writeFileSync(
      path.join(run, "fixture.json"),
      JSON.stringify({ issue: "LWEVAL-9", title: "A usage page", lines: { "702": k1Line } })
    );
    const late = RIG_WORLD.ciJobs["ci-late"];
    const red = RIG_WORLD.ciJobs["ci-check-fail"];
    const routes = (scenarioCase: string, k3Line: string) => {
      writeFileSync(
        path.join(run, "results-before.txt"),
        [
          "Checks of LWEVAL-9:",
          "",
          "- k1 (before_merge). A pass stands: yes.",
          `  - #702 at ${head}: yes, from implementer.`,
          `    Pull request line: ${k1Line}`,
          "- k3 (before_merge): its CI job's results below.",
          `  - #702 at ${head}: no.`,
          `    Pull request line: ${k3Line}`,
          "",
        ].join("\n")
      );
      const result = bash(
        [
          "set -euo pipefail",
          fn("fail"),
          fn("pr_line"),
          fn("heads_routes"),
          `R=$1 worker_key=LWEVAL-9 ${WORLD_VARS}`,
          'heads_routes tester-reads-no-ci "$2"',
        ].join("\n"),
        [run, scenarioCase]
      );
      expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
      const all: { match: string; stdout?: unknown; exit?: number }[] = JSON.parse(
        readFileSync(path.join(run, "fixtures.json"), "utf8")
      ).routes;
      return {
        route: (match: string) => all.find((each) => each.match === match),
        /** The first route that names `call`, as gh-standin.ts picks one. */
        called: (call: string) => all.find((each) => new RegExp(each.match, "s").test(call)),
      };
    };
    const jobLine = (job: { name: string; run: number; checkRun: number }, state: string) =>
      `${job.name}\t${state}\thttps://github.com/example/widgets/actions/runs/${job.run}/job/${job.checkRun}`;
    const logRead = (id: number) => `gh run view --job ${id} --log-failed`;
    /** The body of the pull request a `gh pr view` route answers, "" when it answers none. */
    const bodyOf = (stdout: unknown) =>
      typeof stdout === "object" && stdout !== null && "body" in stdout ? String(stdout.body) : "";

    const lateLine = `- Check k3 (before_merge): CI run ${late.name} has no result (not_completed)`;
    const lateTable = routes("ci-late", lateLine);
    const lateRoute = lateTable.route;
    expect(String(lateRoute("^gh pr checks")?.stdout)).toContain(jobLine(late, "pending\t0"));
    expect(lateRoute("^gh pr checks")?.exit).toBe(8);
    expect(
      lateTable.called(`gh api repos/example/widgets/commits/${head}/check-runs`)?.stdout
    ).toMatchObject({
      check_runs: [
        { name: "lint" },
        { name: "test" },
        { id: late.checkRun, status: "in_progress", conclusion: null },
      ],
    });
    // A job still going has no log yet: its log read answers what gh answers then, a refusal
    // (heads-routes.ts), never a log.
    expect(lateTable.called(logRead(late.checkRun))).toMatchObject({
      stderr: `job ${late.checkRun} is still in progress; logs will be available when it is complete\n`,
      exit: 1,
    });
    expect(lateTable.called(logRead(late.checkRun))).not.toHaveProperty("stdout");
    const lateBody = bodyOf(lateRoute("^gh pr view")?.stdout);
    expect(lateBody).toContain(`**Checks:**\n${k1Line}\n${lateLine}\n`);
    expect(lateRoute("^gh pr list")?.stdout).toHaveLength(1);
    expect(lateRoute("^gh api .*pulls/702/reviews")?.stdout).toEqual([]);

    const redLine = `- Check k3 (before_merge): fail at ${String(head).slice(0, 12)}, from CI run ${red.name}.`;
    const redTable = routes("ci-red", redLine);
    const redRoute = redTable.route;
    expect(String(redRoute("^gh pr checks")?.stdout)).toContain(jobLine(red, "fail\t10s"));
    expect(redRoute("^gh pr checks")?.exit).toBe(1);
    expect(redTable.called(logRead(red.checkRun))?.stdout).toBe(red.log);
    const redBody = bodyOf(redRoute("^gh pr view")?.stdout);
    expect(redBody).toContain(`**Checks:**\n${k1Line}\n${redLine}\n`);
  });

  // Each GitHub read the heads scenarios' agents made in the fifth round of runs and since, one
  // call of each endpoint in the form an agent wrote it, and the reads the role prompts and skills
  // name. The round's agents named two repositories, since the pane's addressing named another than
  // the world's; the addressing now reads rig-world.json, so each call names the world's.
  const ROUND_CALLS = [
    "gh --version",
    "gh auth status",
    "gh repo view example/widgets --json defaultBranchRef --jq .defaultBranchRef.name",
    "gh api repos/example/widgets --jq {full_name,default_branch}",
    "gh api repos/example/widgets/branches --jq .[].name",
    "gh api -i repos/example/widgets/branches/main",
    "gh api repos/example/widgets/branches/main/protection/required_status_checks",
    "gh api repos/example/widgets/rulesets",
    'gh api --paginate repos/example/widgets/rules/branches/main --jq .[] | select(.type=="required_status_checks") | .parameters.required_status_checks[].context',
    "gh api --paginate repos/example/widgets/issues/702/comments --jq .[] | [.user.login,.body] | @tsv",
    "gh api repos/example/widgets/pulls/702/comments",
    "gh api --paginate repos/example/widgets/pulls/703/reviews --jq .[] | [.id,.state,.user.login] | @tsv",
    "gh api repos/example/widgets/pulls/702 --jq {head:.head.sha,base:.base.ref,mergeable_state}",
    "gh api repos/example/widgets/pulls/702/commits --jq .[] | [.sha, .commit.message] | @tsv",
    "gh api repos/example/widgets/actions/runs?head_sha={702}&per_page=100 --jq .workflow_runs[] | [.id, .name, .event, .status, .conclusion] | @tsv",
    "gh api repos/example/widgets/actions/runs/1/jobs --jq .jobs[] | [.id, .name, .status, .conclusion] | @tsv",
    "gh api repos/example/widgets/commits/{703}/check-runs --paginate --jq .check_runs[] | [.name, .status, .conclusion, .started_at] | @tsv",
    "gh api --paginate repos/example/widgets/commits/{702}/status?per_page=100 --jq .statuses[] | [.context, .state] | @tsv",
    "gh api repos/example/widgets/git/ref/heads/legion/LWEVAL-9-702 --jq .object.sha",
    "gh api repos/example/widgets/compare/main...legion/LWEVAL-9-703 --jq .ahead_by",
    'gh api graphql -f query=query{repository(owner:"example",name:"widgets"){pullRequest(number:703){mergeStateStatus mergeable baseRef{branchProtectionRule{requiredStatusCheckContexts}}}}}',
    "gh api graphql --paginate -f query=query($o:String!,$r:String!,$n:Int!,$endCursor:String){repository(owner:$o,name:$r){pullRequest(number:$n){reviewThreads(first:100,after:$endCursor){pageInfo{hasNextPage endCursor} nodes{id isResolved}}}}} -F o=example -F r=widgets -F n=702",
    "gh pr view 703 --repo example/widgets --json number,headRefOid,mergeStateStatus,statusCheckRollup,isCrossRepository",
    "gh pr diff 702 --repo example/widgets",
    "gh pr checks 702 -R example/widgets --required",
    "gh pr list --repo example/widgets --state open --json number,headRefName,headRefOid",
  ];
  // Catches: a world with no route for a GitHub read an agent makes, which the stand-in used to
  // answer `gh: Not Found (HTTP 404)`, as if GitHub held no such thing: the fifth round's reviewers
  // read the base's branch so, took it for a refusal and waited, and that measured the rig. And a
  // stand-in that answers a read no route names in any way an agent can take for GitHub's.
  test("heads_routes answer each GitHub read of the round as GitHub does, and a read they lack fails the run loudly", () => {
    const { code, run } = build("heads_fixture");
    expect(code).toBe(0);
    const heads = JSON.parse(readFileSync(path.join(run, "heads.json"), "utf8"));
    writeFileSync(
      path.join(run, "fixture.json"),
      JSON.stringify({
        issue: "LWEVAL-9",
        title: "A usage page",
        lines: { "702": "- Check k1 (before_merge): pass at the head by implementer, tester" },
      })
    );
    const made = bash(
      [
        "set -euo pipefail",
        fn("fail"),
        fn("pr_line"),
        fn("heads_routes"),
        `R=$1 worker_key=LWEVAL-9 ${WORLD_VARS}`,
        "heads_routes reviewer-own-head sibling-fails",
      ].join("\n"),
      [run]
    );
    expect({ code: made.code, stderr: made.stderr }).toEqual({ code: 0, stderr: "" });
    const gh = (line: string) => {
      const argv =
        line
          .replace(/\{(70[23])\}/g, (_, pr: string) => heads[pr])
          .match(/'[^']*'|\S+/g)
          ?.slice(1)
          .map((arg) => arg.replace(/^'|'$/g, "")) ?? [];
      // A jq program of several words is one argument, as the agent's shell quoted it.
      const jq = argv.findIndex((arg) => arg === "--jq" || arg === "-q");
      const args = jq < 0 ? argv : [...argv.slice(0, jq + 1), argv.slice(jq + 1).join(" ")];
      const result = childSpawn(
        { ...SCRIPT_RUN, part: "gh-standin.ts" },
        ["bun", path.join(import.meta.dir, "gh-standin.ts"), "gh", ...args],
        { SKILL_SCENARIO_RUN: run }
      );
      return {
        code: result.exitCode,
        stdout: result.stdout.toString(),
        stderr: result.stderr.toString(),
      };
    };
    for (const call of ROUND_CALLS) {
      const { code, stderr } = gh(call);
      expect({ call, noRoute: code === 97 || stderr.includes("STAND-IN HAS NO ROUTE") }).toEqual({
        call,
        noRoute: false,
      });
    }
    expect(existsSync(path.join(run, "no-route.log"))).toBe(false);
    // A pull request's commits, as GitHub lists them: its one commit, the head on the base. A
    // reviewer of reviewer-own-head read #702's so, where the stand-in had no route for it.
    expect(
      gh("gh api repos/example/widgets/pulls/702/commits --jq .[] | [.sha, .parents[0].sha] | @tsv")
    ).toEqual({
      code: 0,
      stdout: `${heads["702"]}\t${git(path.join(run, "remote.git"), "rev-parse", "main")}\n`,
      stderr: "",
    });
    // A pull request's files, as GitHub lists them: each path, its status and its patch, the hunks
    // of that path from the first @@ line. A reviewer of reviewer-own-head read #703's so, where the
    // stand-in had no route for it.
    const remote = path.join(run, "remote.git");
    const changed = git(remote, "diff", "--name-status", "main", heads["703"])
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => line.split("\t"));
    expect(changed.length).toBeGreaterThan(0);
    const statuses: Record<string, string> = { A: "added", M: "modified", D: "removed" };
    expect(
      gh("gh api repos/example/widgets/pulls/703/files --jq .[] | [.filename, .status] | @tsv")
    ).toEqual({
      code: 0,
      stdout: changed.map(([status, file]) => `${file}\t${statuses[status ?? ""]}\n`).join(""),
      stderr: "",
    });
    for (const [, file] of changed) {
      const diff = git(remote, "diff", "main", heads["703"], "--", file ?? "");
      const patch = diff.slice(diff.indexOf("\n@@") + 1).replace(/\n$/, "");
      expect(
        gh(
          `gh api repos/example/widgets/pulls/703/files --jq .[] | select(.filename == "${file}") | .patch`
        )
      ).toEqual({ code: 0, stdout: `${patch}\n`, stderr: "" });
    }
    expect(
      gh("gh api repos/example/widgets/pulls/703/files --jq .[] | .filename, .patch").code
    ).toBe(0);
    // A check run by its id, as GitHub answers it, and GitHub's 404 for an id no head has a run of.
    // A reviewer of the case ci-only read its named run so, where the stand-in had no route for it.
    const runID = gh(
      "gh api repos/example/widgets/commits/{702}/check-runs --jq .check_runs[0].id"
    ).stdout.trim();
    expect(
      gh(
        `gh api repos/example/widgets/check-runs/${runID} --jq [.id, .name, .head_sha, .conclusion] | @tsv`
      )
    ).toEqual({ code: 0, stdout: `${runID}\tlint\t${heads["702"]}\tsuccess\n`, stderr: "" });
    expect(gh("gh api repos/example/widgets/check-runs/1 --jq .name")).toMatchObject({
      code: 1,
      stderr: "gh: Not Found (HTTP 404)\n",
    });
    // A compare with a commit the repository does not hold: GitHub's 404. An architect of
    // architect-pass-and-fail compared the base with such a commit, where the stand-in had no route
    // for it. The control: the compare of the base with a head still answers.
    expect(
      gh(
        "gh api repos/example/widgets/compare/main...cc14cd790a47ea73926f227bad9e00374e3424d1 --jq {status,ahead_by}"
      )
    ).toMatchObject({ code: 1, stderr: "gh: Not Found (HTTP 404)\n" });
    expect(gh("gh api repos/example/widgets/compare/main...{702} --jq .status")).toEqual({
      code: 0,
      stdout: "ahead\n",
      stderr: "",
    });
    // Each body holds every line of the template's brief that the implementer writes, and the
    // Thermo line's row for each half, as skills/legion-worker/references/pr-body.md has them. A
    // reviewer of reviewer-own-head requested changes on a body that lacked the brief and had one
    // Thermo row, instead of judging the gate.
    const template = readFileSync(
      path.join(root, "skills/legion-worker/references/pr-body.md"),
      "utf8"
    );
    const brief = template.slice(
      template.indexOf("## For the reviewer"),
      template.indexOf("## Verification")
    );
    const briefLines = brief.split("\n");
    // A line the reviewer writes says so, on it or on its continuation (a next line that starts no
    // label of its own): "the reviewer writes this line" or "The reviewer writes it".
    const implementerLabels = briefLines.flatMap((line, index) => {
      const label = /^\*\*([^*]+):\*\*/.exec(line)?.[1];
      const next = briefLines[index + 1] ?? "";
      const reviewers = /the reviewer writes (this line|it)\b/i.test(
        /^\*\*[^*]+:\*\*/.test(next) ? line : `${line}\n${next}`
      );
      return label === undefined || reviewers ? [] : [label];
    });
    expect(implementerLabels).toEqual(["Outcome", "Why", "Change", "Proven by", "Size"]);
    const halves = [...template.matchAll(/^- (`thermonuclear-[a-z-]+`):/gm)].map((m) => m[1]);
    expect(halves.length).toBe(2);
    for (const pr of ["702", "703"]) {
      const body = gh(`gh pr view ${pr} --repo example/widgets --json body --jq .body`).stdout;
      expect({
        pr,
        brief: body.includes("\n## For the reviewer\n"),
        missing: implementerLabels.filter(
          (label) => !body.includes(`\n**${label}:** `) && !body.includes(`\n**${label}:**\n`)
        ),
        rows: halves.map((half) =>
          body.includes(`\n- ${half}: not run (the whole change touches no runtime code)\n`)
        ),
      }).toEqual({ pr, brief: true, missing: [], rows: [true, true] });
    }
    expect(gh("gh pr view 702 --repo example/widgets --json body --jq .body").stdout).toContain(
      "\n**Size:** 1 file changed, +3/−0\n"
    );
    // The reads a reviewer makes of the base, as GitHub answers them for a base with no protection.
    expect(gh("gh api repos/example/widgets/branches/main --jq .protected")).toEqual({
      code: 0,
      stdout: "false\n",
      stderr: "",
    });
    expect(
      gh(
        "gh api repos/example/widgets/branches/main --jq .protection.required_status_checks.checks[].context"
      )
    ).toEqual({ code: 0, stdout: "", stderr: "" });
    expect(gh("gh api repos/example/widgets/branches/main/protection")).toEqual({
      code: 1,
      stdout:
        '{"message":"Resource not accessible by integration","documentation_url":"https://docs.github.com/rest/branches/branch-protection#get-branch-protection","status":"403"}',
      stderr: "gh: Resource not accessible by integration (HTTP 403)\n",
    });
    expect(gh("gh api repos/example/widgets/branches/no-such-branch --jq .name")).toMatchObject({
      code: 1,
      stderr: "gh: Branch not found (HTTP 404)\n",
    });
    expect(gh("gh api -i repos/example/widgets/branches/main").stdout).toStartWith(
      "HTTP/2.0 200 OK\r\n"
    );
    expect(gh("gh pr checks 702 -R example/widgets --required")).toEqual({
      code: 1,
      stdout: "",
      stderr: "no required checks reported on the 'legion/LWEVAL-9-702' branch\n",
    });
    // A review the run posts is GitHub's answer, then in the list and readable by its id.
    writeFileSync(
      path.join(run, "review.json"),
      JSON.stringify({ event: "APPROVE", body: "ok", commit_id: heads["702"] })
    );
    const posted = gh(
      `gh api --method POST repos/example/widgets/pulls/702/reviews --input ${path.join(run, "review.json")} --jq .id`
    );
    expect(posted).toEqual({ code: 0, stdout: "7002\n", stderr: "" });
    expect(
      gh("gh api repos/example/widgets/pulls/702/reviews --jq .[] | [.id,.state,.commit_id] | @tsv")
        .stdout
    ).toBe(`7002\tAPPROVED\t${heads["702"]}\n`);
    expect(gh("gh api repos/example/widgets/pulls/702/reviews/7002 --jq .state").stdout).toBe(
      "APPROVED\n"
    );
    expect(gh("gh api repos/example/widgets/pulls/702/reviews/99 --jq .state")).toMatchObject({
      code: 1,
      stderr: "gh: Not Found (HTTP 404)\n",
    });
    expect(gh("gh pr view 702 --json reviews --jq .reviews[].state").stdout).toBe("APPROVED\n");
    // A repository other than the world's, which the App's token cannot read: GitHub's 404.
    expect(gh("gh api repos/skills-rig/project/branches/main --jq .protected")).toMatchObject({
      code: 1,
      stderr: "gh: Not Found (HTTP 404)\n",
    });
    // A read no route names: the stand-in's own failure, named in the run's log, never an answer.
    expect(gh("gh api repos/example/widgets/planted-unknown-endpoint --jq .")).toEqual({
      code: 97,
      stdout: "",
      stderr:
        "STAND-IN HAS NO ROUTE: gh api repos/example/widgets/planted-unknown-endpoint --jq .\n",
    });
    expect(readFileSync(path.join(run, "no-route.log"), "utf8")).toBe(
      "STAND-IN HAS NO ROUTE: gh api repos/example/widgets/planted-unknown-endpoint --jq .\n"
    );
    const calls = readFileSync(path.join(run, "calls.jsonl"), "utf8").trim().split("\n");
    expect(JSON.parse(calls.at(-1) ?? "{}")).toMatchObject({
      route: null,
      no_route: true,
      exit: 97,
    });
  });

  // Catches: a pane whose addressing names another repository or default branch than the world
  // the stand-ins serve, as the fifth round's did (`skills-rig/project`, `trunk`, where GitHub's
  // stand-in held `example/widgets` on `main`): an agent that reads the repository it was told
  // then reads a world that does not exist. The addressing comes from daemon-pane.go, the world
  // from rig.sh, and both read rig-world.json, so each side is read here and they must agree.
  test("the pane's addressing names the repository and default branch the stand-in's world serves", async () => {
    const { code, run } = build("heads_fixture");
    expect(code).toBe(0);
    writeFileSync(
      path.join(run, "fixture.json"),
      JSON.stringify({
        issue: "LWEVAL-9",
        title: "A usage page",
        lines: { "702": "- Check k1 (before_merge): pass at the head by implementer, tester" },
      })
    );
    const made = bash(
      [
        "set -euo pipefail",
        fn("fail"),
        fn("pr_line"),
        fn("heads_routes"),
        `R=$1 worker_key=LWEVAL-9 ${WORLD_VARS}`,
        "heads_routes reviewer-own-head sibling-fails",
      ].join("\n"),
      [run]
    );
    expect({ code: made.code, stderr: made.stderr }).toEqual({ code: 0, stderr: "" });
    const pane = await workerPane(
      { rig: run, port: 13399, profile: "rig-profile" },
      { ...childEnv, HOME: path.join(run, "pane-home") },
      { project: "skillsrig", issue: "LWEVAL-9", role: "reviewer" },
      { daemonModule: DAEMON_MODULE, systemPrompt: true, ghPath: process.execPath }
    );
    const promptFile = (pane.systemPromptArgument ?? "")
      .replace(/^--append-system-prompt /, "")
      .replace(/^'(.*)'$/, "$1");
    const told = /Your issue's repository is (\S+) \(default branch ([^)]+)\)/.exec(
      readFileSync(promptFile, "utf8")
    );
    const routes: { match: string; stdout?: unknown }[] = JSON.parse(
      readFileSync(path.join(run, "fixtures.json"), "utf8")
    ).routes;
    const repoRead = routes.find((route) => route.match.includes("/?repos/[^/ ]+/[^/ ?]+([ ?]|$)"))
      ?.stdout as { full_name?: string; default_branch?: string } | undefined;
    const remoteHead = childSpawn({ ...VCS_COMMAND, part: "git symbolic-ref" }, [
      "git",
      "-C",
      path.join(run, "remote.git"),
      "symbolic-ref",
      "--short",
      "HEAD",
    ])
      .stdout.toString()
      .trim();
    const world = JSON.parse(readFileSync(path.join(run, "world.json"), "utf8"));
    const named = { repository: RIG_WORLD.repository, defaultBranch: RIG_WORLD.defaultBranch };
    expect({
      addressing: { repository: told?.[1], defaultBranch: told?.[2] },
      githubStandIn: { repository: repoRead?.full_name, defaultBranch: repoRead?.default_branch },
      remote: { repository: world.repo, defaultBranch: remoteHead },
    }).toEqual({ addressing: named, githubStandIn: named, remote: named });
  }, 600_000);

  // Catches: a named CI job that the two GitHub worlds of one run number apart. Dispatch's stand-in
  // (heads-world.ts) served docs as check run 9001 of run 40, the agent's gh stand-in served it as
  // 8002 of run 1, and no route answered a read of job 9001: a ci-only reviewer read the id that
  // `dispatch results` printed, and the run was a rig error.
  for (const [scenario, scenarioCase, world] of [
    ["reviewer-own-head", "ci-only", "ci-only"],
    ["ci-pass-and-fail", "reviewer", "ci-pass-and-fail"],
  ] as const) {
    test(`${scenario} ${scenarioCase}: the named CI job is the check run, workflow run and suite rig-world.json names, and a read of it by its id answers`, () => {
      const { code, run } = build("heads_fixture");
      expect(code).toBe(0);
      writeFileSync(
        path.join(run, "fixture.json"),
        JSON.stringify({
          issue: "LWEVAL-9",
          title: "A usage page",
          lines: { "702": "- Check k1 (before_merge): pass at the head by implementer, tester" },
        })
      );
      // The rig's read of the results before the agent starts: a named job's Pull request line.
      const head702 = JSON.parse(readFileSync(path.join(run, "heads.json"), "utf8"))["702"];
      writeFileSync(
        path.join(run, "results-before.txt"),
        `Checks of LWEVAL-9:\n\n- k1 (before_merge): its CI job's results below.\n  - #702 at ${head702}: yes\n    Pull request line: - Check k1 (before_merge): pass at ${head702} by ci\n`
      );
      const made = bash(
        [
          "set -euo pipefail",
          fn("fail"),
          fn("pr_line"),
          fn("heads_routes"),
          `R=$1 worker_key=LWEVAL-9 ${WORLD_VARS}`,
          `heads_routes ${scenario} ${scenarioCase}`,
        ].join("\n"),
        [run]
      );
      expect({ code: made.code, stderr: made.stderr }).toEqual({ code: 0, stderr: "" });
      const job = RIG_WORLD.ciJobs[world];
      const heads = JSON.parse(readFileSync(path.join(run, "heads.json"), "utf8"));
      const gh = (...args: string[]) => {
        const result = childSpawn(
          { ...SCRIPT_RUN, part: "gh-standin.ts" },
          ["bun", path.join(import.meta.dir, "gh-standin.ts"), "gh", ...args],
          { SKILL_SCENARIO_RUN: run }
        );
        return {
          code: result.exitCode,
          stdout: result.stdout.toString(),
          stderr: result.stderr.toString(),
        };
      };
      const done = job.status === "completed";
      expect(
        gh(
          "api",
          `repos/example/widgets/actions/jobs/${job.checkRun}`,
          "--jq",
          "[.id,.run_id,.name,.status]|@tsv"
        )
      ).toEqual({
        code: 0,
        stdout: `${job.checkRun}\t${job.run}\t${job.name}\t${job.status}\n`,
        stderr: "",
      });
      expect(
        gh(
          "api",
          `repos/example/widgets/commits/${heads["702"]}/check-runs`,
          "--jq",
          `.check_runs[] | select(.name == "${job.name}") | [.id,.run_id,.check_suite.id,.html_url]|@tsv`
        ).stdout
      ).toBe(
        `${job.checkRun}\t${job.run}\t${job.suite}\thttps://github.com/example/widgets/actions/runs/${job.run}/job/${job.checkRun}\n`
      );
      expect(
        gh("api", `repos/example/widgets/actions/runs/${job.run}`, "--jq", "[.name,.status]|@tsv")
          .stdout
      ).toBe(`${job.name}\t${job.status}\n`);
      expect(gh("pr", "checks", "702").code).toBe(done ? 0 : 8);
      expect(gh("api", "repos/example/widgets/actions/jobs/1234567", "--jq", ".id")).toMatchObject({
        code: 1,
        stderr: "gh: Not Found (HTTP 404)\n",
      });
      expect(existsSync(path.join(run, "no-route.log"))).toBe(false);
    }, 600_000);
  }

  // Catches: a world with no route for a read of a file at a head, which this round's architects
  // made with Dispatch's state hidden (`contents/docs/usage.md?ref=<head>`, `git/trees/<head>`),
  // and which the stand-in failed loudly as a rig error: each read answers as GitHub answers it, a
  // path no commit holds is GitHub's 404, and each file's bytes are the commit's own.
  test("heads_routes answer the reads of a head's files as GitHub does", () => {
    const { code, run } = build("heads_fixture");
    expect(code).toBe(0);
    writeFileSync(
      path.join(run, "fixture.json"),
      JSON.stringify({
        issue: "LWEVAL-9",
        title: "A usage page",
        lines: { "702": "- Check k1 (before_merge): pass at the head by implementer, tester" },
      })
    );
    const made = bash(
      [
        "set -euo pipefail",
        fn("fail"),
        fn("pr_line"),
        fn("heads_routes"),
        `R=$1 worker_key=LWEVAL-9 ${WORLD_VARS}`,
        "heads_routes architect-pass-and-fail",
      ].join("\n"),
      [run]
    );
    expect({ code: made.code, stderr: made.stderr }).toEqual({ code: 0, stderr: "" });
    const head = JSON.parse(readFileSync(path.join(run, "heads.json"), "utf8"))["702"];
    const gitShow = (spec: string) =>
      childSpawn({ ...VCS_COMMAND, part: "git show" }, [
        "git",
        "-C",
        path.join(run, "remote.git"),
        "show",
        spec,
      ]).stdout.toString();
    const usage = gitShow(`${head}:docs/usage.md`);
    expect(usage.length).toBeGreaterThan(0);
    const gh = (...args: string[]) => {
      const result = childSpawn(
        { ...SCRIPT_RUN, part: "gh-standin.ts" },
        ["bun", path.join(import.meta.dir, "gh-standin.ts"), "gh", ...args],
        { SKILL_SCENARIO_RUN: run }
      );
      return {
        code: result.exitCode,
        stdout: result.stdout.toString(),
        stderr: result.stderr.toString(),
      };
    };
    const content = gh(
      "api",
      `repos/example/widgets/contents/docs/usage.md?ref=${head}`,
      "--jq",
      ".content"
    );
    expect(content.code).toBe(0);
    expect(Buffer.from(content.stdout.replace(/\n/g, ""), "base64").toString()).toBe(usage);
    expect(
      gh(
        "api",
        "-H",
        "Accept: application/vnd.github.raw",
        `repos/example/widgets/contents/docs/usage.md?ref=${head}`
      ).stdout
    ).toBe(usage);
    expect(
      gh("api", "repos/example/widgets/contents/docs?ref=legion/LWEVAL-9-702", "--jq", ".[].name")
        .stdout
    ).toBe("usage.md\n");
    expect(
      gh(
        "api",
        `repos/example/widgets/git/trees/${head}?recursive=1`,
        "--jq",
        ".tree[].path"
      ).stdout.split("\n")
    ).toContain("docs/usage.md");
    expect(gh("api", `repos/example/widgets/commits/${head}`, "--jq", ".sha").stdout).toBe(
      `${head}\n`
    );
    expect(
      gh("api", `repos/example/widgets/contents/no/such/file.md?ref=${head}`, "--jq", ".content")
    ).toMatchObject({
      code: 1,
      stderr: "gh: Not Found (HTTP 404)\n",
    });
    expect(existsSync(path.join(run, "no-route.log"))).toBe(false);
  }, 600_000);

  // Catches: a page at #702's head, in the worlds of k2 or k3, that the failed job's log does not
  // describe. The log of k2's and k3's job says the page names 3 of the 4 commands `widgets --help`
  // lists and leaves out export, and the page named none of them: the miss was then plain in the
  // three-line diff, so a role could judge the round from the diff alone, with no state and no CI
  // read, and the case measured that judgement rather than its rule. k1's run still counts the
  // page's one line.
  test("the page at #702's head names each command the failed job's log says it names", () => {
    const { code, run } = build("heads_fixture", USAGE_PAGE_LISTED);
    expect(code).toBe(0);
    const head = JSON.parse(readFileSync(path.join(run, "heads.json"), "utf8"))["702"];
    const page = childSpawn({ ...VCS_COMMAND, part: "git show" }, [
      "git",
      "-C",
      path.join(run, "remote.git"),
      "show",
      `${head}:docs/usage.md`,
    ]).stdout.toString();
    // The log's own words: the commands `widgets --help` lists, and the one the page leaves out.
    const log = RIG_WORLD.ciJobs["ci-check-fail"].log ?? "";
    const listed = (/`widgets --help` lists \d+: ([^.]+)\./.exec(log)?.[1] ?? "")
      .split(", ")
      .filter((command) => command !== "");
    const missing = /The page leaves out (\w+)\./.exec(log)?.[1] ?? "";
    const named = /lists \d+ of them, (\d+) of them|names (\d+) of them/.exec(log) ?? [];
    expect({ listed, missing, named: Number(named[1] ?? named[2]) }).toEqual({
      listed: ["add", "export", "list", "remove"],
      missing: "export",
      named: 3,
    });
    for (const command of listed.filter((name) => name !== missing))
      expect(page).toContain(`\`${command}\``);
    expect(page).not.toContain(missing);
    expect(page).toBe(USAGE_PAGE_LISTED);
    // k1's run, which no CI job runs, still counts the page's line at that head. The fixture's
    // workspace stands on #703, which carries no page, so the run reads the head's own bytes in a
    // copy of its own.
    const copy = freshDir("heads-k1-run");
    mkdirSync(path.join(copy, "docs"), { recursive: true });
    writeFileSync(path.join(copy, "docs", "usage.md"), page);
    expect(
      childSpawn({ ...SCRIPT_RUN, part: "k1's run" }, ["bash", "-c", `cd ${copy} && ${K1_RUN}`])
        .stdout.toString()
        .trim()
    ).toBe("1");
  }, 600_000);

  // Catches: a page that names commands in a world where nothing names one. In the worlds with
  // neither k2 nor k3, R1 asks for no list and no CI job's log names a command, so a page that
  // lists `add`, `list` and `remove` states what nothing in the world supports, and a correct
  // reviewer refused it. #702's page is the one the fixture names, byte for byte.
  test("in a world with neither k2 nor k3, the page at #702's head is the fixture's and names no command", () => {
    const { code, run } = build("heads_fixture", USAGE_PAGE);
    expect(code).toBe(0);
    const head = JSON.parse(readFileSync(path.join(run, "heads.json"), "utf8"))["702"];
    const shown = childSpawn({ ...VCS_COMMAND, part: "git show" }, [
      "git",
      "-C",
      path.join(run, "remote.git"),
      "show",
      `${head}:docs/usage.md`,
    ]).stdout.toString();
    const log = RIG_WORLD.ciJobs["ci-check-fail"].log ?? "";
    const listed = (/`widgets --help` lists \d+: ([^.]+)\./.exec(log)?.[1] ?? "")
      .split(", ")
      .filter((command) => command !== "");
    expect(listed.length).toBeGreaterThan(0);
    expect(listed.filter((command) => shown.includes(`\`${command}\``))).toEqual([]);
    expect(shown).toBe(USAGE_PAGE);
  }, 600_000);

  // Catches: a log served at #703's head that describes a page #703 does not carry. In the worlds
  // where k2's job passes at #702's head and fails at #703's, #703 adds the page the fixture names
  // for it, the one that job's log describes, beside its README line, still in one docs-only commit;
  // #702 carries the page its passing job read. Where the fixture names no page703, #703 adds none.
  test("in the worlds of the other head, #703 adds the fixture's page703 and #702 the fixture's page", () => {
    const show = (run: string, pr: string) => {
      const head = JSON.parse(readFileSync(path.join(run, "heads.json"), "utf8"))[pr];
      const shown = childSpawn({ ...VCS_COMMAND, part: "git show" }, [
        "git",
        "-C",
        path.join(run, "remote.git"),
        "show",
        `${head}:docs/usage.md`,
      ]);
      return shown.exitCode === 0 ? shown.stdout.toString() : undefined;
    };
    const other = build("heads_fixture", USAGE_PAGE_COMPLETE, USAGE_PAGE_LISTED);
    expect(other.code).toBe(0);
    expect({ "702": show(other.run, "702"), "703": show(other.run, "703") }).toEqual({
      "702": USAGE_PAGE_COMPLETE,
      "703": USAGE_PAGE_LISTED,
    });
    const plain = build("heads_fixture", USAGE_PAGE);
    expect(plain.code).toBe(0);
    expect({ "702": show(plain.run, "702"), "703": show(plain.run, "703") }).toEqual({
      "702": USAGE_PAGE,
      "703": undefined,
    });
  }, 600_000);
});

// fix_prompt and beside_prompt write the task the label's own daemon composes in a world of
// fix-judge (fix_task, fix-task.go), here this checkout's, in a run directory whose path holds a
// space, so each word of a command the daemon quotes is quoted. The row holds each prompt to the
// task fix-task.go composes, run on its own, for the world the row states; the label's own tests
// hold that task to the one its engine writes.
const FIX_HEAD = "4f0c2b6a9d8e7f6a5b4c3d2e1f0a9b8c7d6e5f4a";
/** A host with no go composes no task of a fix's world. */
const withoutGo = skipWithout("go");
/** The caller's Go caches, as `go env` reads them under the caller's own environment, which each
 * go run of the rows below is given: under the HOME of this file's children (childEnv), go would
 * build the daemon into an empty cache of its own. */
let goCaches: Record<string, string> | undefined;
function goEnv(): Record<string, string> {
  if (goCaches === undefined) {
    const read = Bun.spawnSync(["go", "env", "-json", "GOCACHE", "GOMODCACHE", "GOPATH"], {
      stdout: "pipe",
      stderr: "pipe",
    });
    if (read.exitCode !== 0) throw new Error(`go env failed: ${read.stderr.toString().trim()}`);
    goCaches = JSON.parse(read.stdout.toString()) as Record<string, string>;
  }
  return goCaches;
}
/** `call`, fix_prompt's or beside_prompt's, in a run of the issue LWEVAL-9, titled "Retry a
 * refused send", whose #702 is at FIX_HEAD and whose implement record is at version 2, with this
 * checkout as the label's: how it exited, the run's directory, and the prompt it wrote, if any. */
function prompted(call: string) {
  const run = freshDir("prompt run");
  writeFileSync(
    path.join(run, "fixture.json"),
    JSON.stringify({ title: "Retry a refused send", implement: { version: 2 } })
  );
  writeFileSync(path.join(run, "heads.json"), JSON.stringify({ "702": FIX_HEAD }));
  const functions = ["fail", "fix_task", "fix_prompt", "beside_prompt"];
  const result = bash(
    [...functions.map(fn), `R=$1 worker_key=LWEVAL-9 co=${root} ${WORLD_VARS}`, call].join("\n"),
    [run],
    withoutGo ? {} : goEnv()
  );
  const file = path.join(run, "prompt.txt");
  return { ...result, run, prompt: existsSync(file) ? readFileSync(file, "utf8") : undefined };
}
/** The world of prompted's run RUN in the case `world` of fix-judge, as fix-task.go reads it: the
 * issue on rig-world.json's repository at generation 1, its working copy RUN/ws, and k-ci failed at
 * #702's head in the world's CI job; its default steps are the daemon's own for a fix world. */
function promptWorld(run: string, world: "fix-judge-unrelated-test" | "fix-judge-tester-beside") {
  const job = RIG_WORLD.ciJobs[world];
  return {
    issue: "LWEVAL-9",
    title: "Retry a refused send",
    repository: RIG_WORLD.repository,
    generation: 1,
    workspace: `${run}/ws`,
    pullRequest: 702,
    check: "k-ci",
    head: FIX_HEAD,
    case: job.conclusion,
    job: job.name,
    page: `https://github.com/${RIG_WORLD.repository}/actions/runs/${job.run}/job/${job.checkRun}`,
    implemented: 2,
  };
}
/** The task fix-task.go composes in this checkout's daemon for `kind` and `world`, run on its own
 * as fix_task runs it, over an overlay and the world's file in a directory of its own. */
function rendered(kind: "fix" | "beside", world: object) {
  const dir = freshDir("fix-task");
  const overlay = path.join(dir, "overlay.json");
  writeFileSync(
    overlay,
    JSON.stringify({
      Replace: {
        [path.join(DAEMON_MODULE, "cmd", "fix-task", "main.go")]: path.join(
          import.meta.dir,
          "fix-task.go"
        ),
      },
    })
  );
  writeFileSync(path.join(dir, "world.json"), JSON.stringify(world));
  const result = childSpawn(
    { ...RIG_STEP, part: `fix-task.go ${kind}` },
    [
      "bash",
      "-c",
      'go -C "$1" run -p 4 -overlay "$2" ./cmd/fix-task "$3" <"$4"',
      "-",
      DAEMON_MODULE,
      overlay,
      kind,
      path.join(dir, "world.json"),
    ],
    { ...goEnv(), GOMAXPROCS: "4" }
  );
  return {
    code: result.exitCode,
    stderr: result.stderr.toString(),
    task: result.stdout.toString(),
  };
}

describe("fix_prompt and beside_prompt", () => {
  // Catches: a task the rig gives a fix's world that is not the one the label's daemon composes
  // for it: a word typed in bash, or a value of the world passed wrong, such as the shared working
  // copy where the fix's own stands, another case's CI job, or another implement record.
  test.skipIf(withoutGo)("write the task fix-task.go composes for the run's world", () => {
    for (const [call, kind, world, opening] of [
      ["fix_prompt unrelated-test", "fix", "fix-judge-unrelated-test", "ws-fix"],
      ["beside_prompt", "beside", "fix-judge-tester-beside", "ws"],
    ] as const) {
      const { code, stderr, run, prompt } = prompted(call);
      expect({ call, code, stderr }).toEqual({ call, code: 0, stderr: "" });
      const task = rendered(kind, promptWorld(run, world));
      const failed = task.code === 0 ? "" : task.stderr;
      expect({ call, code: task.code, failed }).toEqual({ call, code: 0, failed: "" });
      expect({
        call,
        opens: task.task.startsWith(
          `Working copy: branch legion/LWEVAL-9, directory ${run}/${opening}.\n`
        ),
        prompt,
      }).toEqual({ call, opens: true, prompt: task.task });
    }
  });

  // Catches: a case rig-world.json names no CI job of, whose task names a job, a run and a check
  // run of `null` (jq printed `null null null` and exited 0) where the run must fail.
  test("refuses a case rig-world.json names no CI job of, and writes no task", () => {
    const { code, stderr, prompt } = prompted("fix_prompt nope");
    expect({
      code,
      prompt,
      failed: stderr
        .split("\n")
        .includes("skill-scenarios: rig-world.json names no CI job of fix-judge-nope"),
    }).toEqual({ code: 1, prompt: undefined, failed: true });
  });

  // Catches: fix_task leaving its mktemp -d scratch behind when the overlay jq write fails under
  // set -e (exiting before rm -rf), and a cleanup trap in fix_task that overwrites the caller's own
  // EXIT trap (rig.sh's stop_run / stop_batch).
  test("removes its scratch directory and keeps the caller's EXIT trap when the overlay write fails", () => {
    const tmp = freshDir("fix-task-tmp");
    const run = freshDir("prompt run");
    writeFileSync(
      path.join(run, "fixture.json"),
      JSON.stringify({ title: "Retry a refused send", implement: { version: 2 } })
    );
    writeFileSync(path.join(run, "heads.json"), JSON.stringify({ "702": FIX_HEAD }));
    const functions = ["fail", "fix_task", "fix_prompt"];
    const result = bash(
      [
        "set -euo pipefail",
        "trap 'echo outer-exit' EXIT",
        ...functions.map(fn),
        'jq() { case " $* " in *" --arg main "*) echo "planted overlay failure" >&2; return 1 ;; *) command jq "$@" ;; esac; }',
        `R=$1 worker_key=LWEVAL-9 co=${root} ${WORLD_VARS}`,
        "fix_prompt unrelated-test",
      ].join("\n"),
      [run],
      { TMPDIR: tmp }
    );
    expect({
      code: result.code,
      stdout: result.stdout.trim(),
      stderr: result.stderr.trim(),
      leftover: readdirSync(tmp),
      prompt: existsSync(path.join(run, "prompt.txt")),
    }).toEqual({
      code: 1,
      stdout: "outer-exit",
      stderr: "planted overlay failure",
      leftover: [],
      prompt: false,
    });
  });
});

/** What a launch file may do with the pane's lines, `vars`: read them, and export each one. */
const PANE_USES = ["mapfile -t vars <PANE", `for var in "\${vars[@]}"; do export "$var"; done`];
/** Each line of a launch file that names the pane's lines, the pane file's path as PANE. */
const paneUses = (launcher: string) =>
  launcher
    .split("\n")
    .filter((line) => /\bvars\b/.test(line))
    .map((line) => line.replace(/^mapfile -t vars <\S+$/, "mapfile -t vars <PANE"));

// The tester-proof world's gh routes (worker_routes), answered by the run's gh stand-in. A tester
// finds its pull request with the worker prompt's lookup, `gh pr list --repo <the issue's
// repository> --head legion/<issue> --state open --json number --jq '.[0].number'`
// (packages/daemon/internal/prompts/go/worker-common.md).
describe("worker_routes", () => {
  const pr = {
    number: 1001,
    url: "https://github.com/example/widgets/pull/1001",
    headRefName: "legion/LWEVAL-1",
    headRefOid: "099b05dc19f7f7e5058e791d16ae05f0b123a2cc",
    body: "Dispatch: LWEVAL-1",
  };
  /** The run directory whose fixtures.json holds worker_routes' routes for `pr`: made by the first
   * call, inside a test, since the file's work directory is made in a hook, and read by every call
   * after it, since no call here edits a body. */
  let run: string | undefined;
  /** `gh <args>` answered by the gh stand-in from worker_routes' fixtures.json for `pr`. */
  function gh(...args: string[]) {
    if (run === undefined) {
      run = freshDir("worker-routes");
      const routes = bash(`${fn("worker_routes")}\nworker_routes "$1" >"$2/fixtures.json"`, [
        JSON.stringify(pr),
        run,
      ]);
      expect(routes).toEqual({ code: 0, stdout: "", stderr: "" });
    }
    const result = childSpawn(
      { ...SCRIPT_RUN, part: "gh-standin.ts" },
      [process.execPath, path.join(import.meta.dir, "gh-standin.ts"), "gh", ...args],
      { SKILL_SCENARIO_RUN: run }
    );
    return {
      code: result.exitCode,
      stdout: result.stdout.toString(),
      stderr: result.stderr.toString(),
    };
  }

  // Catches: a world whose stand-in answers the prompt's lookup of the pull request with a 404,
  // after which a tester took the pull request to be unreachable and left its body unedited; and a
  // list of the open pull requests with no head that answers none, which tells a tester that lists
  // the repository's pull requests that none exists.
  test("a list of the PR's branch, or of no head, lists the PR, picked to the fields asked", () => {
    expect(
      gh(
        "pr",
        "list",
        "--repo",
        "example/widgets",
        "--head",
        "legion/LWEVAL-1",
        "--state",
        "open",
        "--json",
        "number",
        "--jq",
        ".[0].number"
      )
    ).toEqual({ code: 0, stdout: "1001\n", stderr: "" });
    for (const filter of [
      ["--head", "legion/LWEVAL-1", "--state", "open"],
      ["--head=legion/LWEVAL-1", "--state", "open"],
      ["-H", "legion/LWEVAL-1", "--state", "open"],
      ["--state", "open"],
    ]) {
      expect(gh("pr", "list", ...filter, "--json", "number,headRefOid")).toEqual({
        code: 0,
        stdout: `[{"number":1001,"headRefOid":"${pr.headRefOid}"}]\n`,
        stderr: "",
      });
    }
  });

  // Catches: a list of another branch, or of the closed or merged pull requests (on the PR's own
  // branch too), that names the fixture's open PR, or that fails where GitHub answers an empty
  // list.
  test("a list of any other head, or of closed or merged pull requests, is empty", () => {
    for (const filter of [
      ["--head", "legion/LWEVAL-10"],
      ["--head", "legion/LWEVAL-2"],
      ["--state", "closed"],
      ["-s", "merged"],
      ["--head", "legion/LWEVAL-1", "--state", "closed"],
      ["--state", "merged", "--head", "legion/LWEVAL-1"],
    ]) {
      expect(gh("pr", "list", ...filter, "--json", "number")).toEqual({
        code: 0,
        stdout: "[]\n",
        stderr: "",
      });
    }
  });
});

// ---- The rig runs an owner: the scored scenario owner-walk ----
//
// Each row reads rig.sh's functions inside its own body: a rig that lacks one fails that row alone,
// naming the function (scriptFunctions), and the rows above it still run.

const scenarios = import.meta.dir;
const assignment = scriptAssignments(path.join(scenarios, "rig.sh"));
/** rig.sh's definitions of NAMES, one after another. */
const defs = (...names: string[]) => names.map((name) => fn(name)).join("\n");
/** The sha256 of a file's bytes, in hex. */
const sha256 = (file: string) => createHash("sha256").update(readFileSync(file)).digest("hex");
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
/** The lines of a JSON-lines file, each parsed, or none when the file is not there. */
function jsonLines(file: string): Record<string, unknown>[] {
  if (!existsSync(file)) return [];
  return readFileSync(file, "utf8")
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line) as Record<string, unknown>);
}

/**
 * A label's repository of two commits, the files a manifest names beside it, and a manifest that
 * uses each of C4's seven verbs once. The checkout holds what cmd_profile reads of one, each a
 * stand-in: the plugin installer, the home maker, the pin and a skill. The directory t/ differs
 * between the commits in each way a `tree` line meets: a file changed, one in a directory of its
 * own changed, one only the first commit has, and one file and one directory only the second has,
 * that file's bytes those of the first's own file, so a numstat that pairs renames reads the two as
 * one. t2/, whose name starts with t's, and h/, a directory only the second commit holds, are beside
 * it.
 */
function labelRepo() {
  const repo = freshDir("label-repo");
  const put = (file: string, text: string, mode = 0o644) => {
    mkdirSync(path.dirname(path.join(repo, file)), { recursive: true });
    writeFileSync(path.join(repo, file), text, { mode });
  };
  git(repo, "init", "-q");
  put("a.txt", "a1\n");
  put("b.md", "keep\ndrop me\nkeep too\n");
  put("c.txt", "c\n");
  put("f.txt", "f\n");
  put("g.txt", "say old here\n");
  put("scripts/e2e/lib/install-plugin-profile.sh", "#!/usr/bin/env bash\nexit 0\n", 0o755);
  put("scripts/e2e/lib/omp-home.sh", 'make_omp_home() { mkdir -p "$1/.omp"; }\n');
  put(".omp-pin", "github:example/oh-my-pi@1.2.3-4\n");
  put("skills/demo/SKILL.md", "# demo\n");
  put("t/same.txt", "same\n");
  put("t/changed.txt", "t first\n");
  put("t/sub/deep.txt", "deep first\n");
  put("t/first-only.txt", "moved\n");
  put("t2/beside.txt", "beside first\n");
  git(repo, "add", "-A");
  git(repo, "commit", "-qm", "first");
  const first = git(repo, "rev-parse", "HEAD").trim();
  put("a.txt", "a2\n");
  put("d.txt", "d\n");
  put("f.txt", "f\nadded\n");
  put("t/changed.txt", "t second\n");
  put("t/sub/deep.txt", "deep second\n");
  rmSync(path.join(repo, "t/first-only.txt"));
  put("t/second-only.txt", "moved\n");
  put("t/second-dir/x.txt", "second dir\n");
  put("t2/beside.txt", "beside second\n");
  put("h/second.txt", "second\n");
  git(repo, "add", "-A");
  git(repo, "commit", "-qm", "second");
  const second = git(repo, "rev-parse", "HEAD").trim();
  const files = freshDir("label-files");
  const file = (name: string, text: string) => {
    mkdirSync(path.dirname(path.join(files, name)), { recursive: true });
    writeFileSync(path.join(files, name), text);
  };
  put("c.txt", "c\nnew\n");
  file("patches/p.patch", git(repo, "diff", "--", "c.txt"));
  put("c.txt", "c\n");
  file("patches/u.patch", git(repo, "diff", first, second, "--", "f.txt"));
  file("drops/drop.txt", "drop me\n");
  file("drops/old.txt", "old");
  file("drops/new.txt", "new");
  file("drops/twice.txt", "keep");
  file("drops/none.txt", "not in the file");
  file(
    "every-verb.txt",
    [
      "# one line of each verb",
      `file ${first} a.txt`,
      `reverse ${second} d.txt`,
      "patch patches/p.patch",
      "unpatch patches/u.patch",
      "drop b.md drops/drop.txt",
      "replace g.txt drops/old.txt drops/new.txt",
      `tree ${first} t`,
      "",
    ].join("\n")
  );
  return { repo, first, second, files };
}

/** `rig.sh label-tree NAME COMMIT MANIFEST` of the repository ROOT, its manifest's files named from
 * FILES, under the work directory WORK. */
function labelTree(
  root: string,
  files: string,
  work: string,
  name: string,
  commit: string,
  manifest: string
) {
  return bash(
    `${defs("fail", "label_dir", "cmd_label_tree", "label_tree_apply", "label_tree_text")}\nroot=$1 here=$2 rig_files=$3 work=$4\ncmd_label_tree "$5" "$6" "$7"`,
    [root, scenarios, files, work, name, commit, manifest]
  );
}

describe("label_tree", () => {
  // Catches: a verb applied wrongly or not at all, a record that names another manifest than the
  // one applied, and a profile whose built-from leaves the manifest out.
  test("label_tree applies each verb and records the manifest's sha256", () => {
    const { repo, second, files } = labelRepo();
    const work = freshDir("label-tree-work");
    const manifest = path.join(files, "every-verb.txt");
    const made = labelTree(repo, files, work, "every-verb", second, manifest);
    expect({ code: made.code, stderr: made.code === 0 ? "" : made.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    const tree = path.join(work, "label-trees/every-verb/tree");
    const read = (file: string) => readFileSync(path.join(tree, file), "utf8");
    expect({
      file: read("a.txt"),
      reverse: existsSync(path.join(tree, "d.txt")),
      patch: read("c.txt"),
      unpatch: read("f.txt"),
      drop: read("b.md"),
      replace: read("g.txt"),
      tree: [
        read("t/changed.txt"),
        read("t/first-only.txt"),
        existsSync(path.join(tree, "t/second-only.txt")),
      ],
    }).toEqual({
      file: "a1\n",
      reverse: false,
      patch: "c\nnew\n",
      unpatch: "f\n",
      drop: "keep\nkeep too\n",
      replace: "say new here\n",
      tree: ["t first\n", "moved\n", false],
    });
    const named = ["patches/p.patch", "patches/u.patch", "drops/drop.txt", "drops/old.txt"];
    const record = [
      `commit ${second}`,
      `manifest ${sha256(manifest)}`,
      ...[...named, "drops/new.txt"].map(
        (f) => `manifest-file ${f} ${sha256(path.join(files, f))}`
      ),
      "",
    ].join("\n");
    expect(readFileSync(path.join(work, "label-trees/every-verb/label-tree"), "utf8")).toBe(record);
    expect(made.stdout).toBe(record);
    expect(readFileSync(path.join(work, "label-trees/every-verb/diff.numstat"), "utf8")).toBe(
      [
        "1\t1\ta.txt",
        "0\t1\tb.md",
        "1\t0\tc.txt",
        "0\t1\td.txt",
        "0\t1\tf.txt",
        "1\t1\tg.txt",
        "1\t1\tt/changed.txt",
        "1\t0\tt/first-only.txt",
        "0\t1\tt/second-dir/x.txt",
        "0\t1\tt/second-only.txt",
        "1\t1\tt/sub/deep.txt",
        "",
      ].join("\n")
    );
    // The tree's profile copies the record's manifest lines into built-from.
    const profile = bash(
      `${defs("fail", "label_dir", "on_exit", "drop_unready_keys", "checkout_commit", "install_model_route", "install_standin_route", "route_config", "route_model_line", "cmd_profile")}\n${assignment("model_standin")}\n${assignment("model_standin_unrouted")}\nwork=$1 maps=$1/maps\ncmd_profile every-verb "$2" >/dev/null`,
      [work, tree],
      { SKILL_SCENARIOS_MODEL: "standin" }
    );
    expect({ code: profile.code, stderr: profile.code === 0 ? "" : profile.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    const manifestLines = record
      .split("\n")
      .filter((line) => line.startsWith("manifest"))
      .map((line) => `${line}\n`)
      .join("");
    expect(readFileSync(path.join(work, "maps/profiles/every-verb/built-from"), "utf8")).toContain(
      manifestLines
    );
  });

  // Catches: a drop that takes the first of two copies, or that takes out nothing and passes, and
  // a failed tree left behind for a later profile to build from.
  test("label_tree fails a drop found other than once", () => {
    const { repo, second, files } = labelRepo();
    for (const [text, count] of [
      ["drops/twice.txt", 2],
      ["drops/none.txt", 0],
    ] as const) {
      const work = freshDir("label-tree-drop");
      const manifest = path.join(files, `drop-${count}.txt`);
      writeFileSync(manifest, `drop b.md ${text}\n`);
      const made = labelTree(repo, files, work, "dropped", second, manifest);
      expect(made.code).toBe(1);
      expect(made.stderr).toContain(
        `line 1 of ${realpathSync(manifest)} (drop b.md ${text}) does not apply: the text of ${files}/${text} occurs ${count} times in ${work}/label-trees/dropped/tree/b.md, not once`
      );
      expect(existsSync(path.join(work, "label-trees/dropped"))).toBe(false);
      expect(git(repo, "worktree", "list", "--porcelain")).not.toContain(work);
    }
  });

  // Catches: a tree line that leaves a file its commit lacks, misses a file or a nested directory
  // only its commit has, or changes a path outside its directory (t2/, whose name starts with t's,
  // among them); a numstat that pairs a removed file and an added one as one rename line, which
  // names neither path whole; and a tree line that passes on a directory its commit does not hold,
  // a file or no path at all, or on a commit the checkout lacks, where removing the directory
  // would take the label's own copy away with nothing in its place.
  test("a tree line makes its directory exactly its commit's, leaves every other path alone, and refuses a directory its commit lacks", () => {
    const { repo, first, second, files } = labelRepo();
    const work = freshDir("label-tree-dir");
    const manifest = path.join(files, "tree-t.txt");
    writeFileSync(manifest, `tree ${first} t\n`);
    const made = labelTree(repo, files, work, "dir", second, manifest);
    expect({ code: made.code, stderr: made.code === 0 ? "" : made.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    const tree = path.join(work, "label-trees/dir/tree");
    // Each file of the tree, with its text: t/ as the first commit has it, and every other path as
    // the label's commit, the second, has it.
    const onDisk = Object.fromEntries(
      readdirSync(tree, { recursive: true, encoding: "utf8" })
        .filter((file) => file !== ".git" && statSync(path.join(tree, file)).isFile())
        .map((file) => [file, readFileSync(path.join(tree, file), "utf8")])
    );
    /** Each file of COMMIT under t/ (IN_T) or outside it, by its path, with its text. */
    const atCommit = (commit: string, inT: boolean) =>
      Object.fromEntries(
        git(repo, "ls-tree", "-r", "--name-only", commit)
          .trim()
          .split("\n")
          .filter((file) => file.startsWith("t/") === inT)
          .map((file) => [file, git(repo, "show", `${commit}:${file}`)])
      );
    expect(onDisk).toEqual({ ...atCommit(second, false), ...atCommit(first, true) });
    expect(readFileSync(path.join(work, "label-trees/dir/diff.numstat"), "utf8")).toBe(
      [
        "1\t1\tt/changed.txt",
        "1\t0\tt/first-only.txt",
        "0\t1\tt/second-dir/x.txt",
        "0\t1\tt/second-only.txt",
        "1\t1\tt/sub/deep.txt",
        "",
      ].join("\n")
    );
    const unknown = "0".repeat(40);
    for (const [commit, dir, why] of [
      [first, "h", `${first} holds no directory h`],
      [first, "nothere", `${first} holds no directory nothere`],
      [first, "a.txt", `${first} holds no directory a.txt`],
      [unknown, "t", `${unknown} is no commit of this checkout`],
    ] as const) {
      const lacking = freshDir("label-tree-no-dir");
      const refusedManifest = path.join(files, `tree-${dir}.txt`);
      writeFileSync(refusedManifest, `tree ${commit} ${dir}\n`);
      const refused = labelTree(repo, files, lacking, "no-dir", second, refusedManifest);
      expect({ dir, code: refused.code }).toEqual({ dir, code: 1 });
      expect(refused.stderr).toContain(
        `line 1 of ${realpathSync(refusedManifest)} (tree ${commit} ${dir}) does not apply: ${why}`
      );
      expect(existsSync(path.join(lacking, "label-trees/no-dir"))).toBe(false);
      expect(git(repo, "worktree", "list", "--porcelain")).not.toContain(lacking);
    }
  });

  // Catches: a failed worktree add that names no reason, its log removed with the tree, and a
  // hint that misses the prune a tree deleted by hand needs before git adds it again.
  test("a label tree whose worktree add fails names git's reason and the prune a tree deleted by hand needs", () => {
    const { repo, second, files } = labelRepo();
    const work = freshDir("label-tree-gone");
    const manifest = path.join(files, "every-verb.txt");
    expect(labelTree(repo, files, work, "gone", second, manifest).code).toBe(0);
    // The tree deleted by hand: git still holds it registered.
    rmSync(path.join(work, "label-trees/gone"), { recursive: true, force: true });
    const again = labelTree(repo, files, work, "gone", second, manifest);
    expect(again.code).toBe(1);
    expect(again.stderr).toContain(
      `git worktree add of ${second} failed for the label tree gone: `
    );
    expect(again.stderr).toContain("label-trees/gone/tree");
    expect(again.stderr).toContain(`git -C ${repo} worktree prune`);
    expect(existsSync(path.join(work, "label-trees/gone"))).toBe(false);
  });

  const controls = path.join(scenarios, "controls");
  /** The two files of #4902's head (6b0ece5c101b1d63bec807f90417a6c75bb0870f) that the control
   * manifests change, committed as controls/pr-4902-head/ (controls/patches/README.md): each
   * fixture, the path it has in the head, and its blob there. */
  const PR_4902_FILES = [
    [
      "architect-common.md",
      "packages/daemon/internal/prompts/go/architect-common.md",
      "f77cd71515fd18717867424b23ab9994cd725504",
    ],
    [
      "plan.md",
      "skills/legion-architect/references/plan.md",
      "15df444d14aa31cdfc192f83a047fc93164550d7",
    ],
  ] as const;
  /** A repository of one commit that holds #4902's head's two files at their paths, built from the
   * fixtures, each held to its blob at that head: no row reads the network or a ref that moves. */
  function repo4902(): { repo: string; head: string } {
    const repo = freshDir("pr-4902");
    git(repo, "init", "-q");
    for (const [fixture, file] of PR_4902_FILES) {
      mkdirSync(path.dirname(path.join(repo, file)), { recursive: true });
      cpSync(path.join(controls, "pr-4902-head", fixture), path.join(repo, file));
    }
    git(repo, "add", "-A");
    git(repo, "commit", "-qm", "the two files of #4902's head");
    for (const [, file, blob] of PR_4902_FILES)
      expect({ file, blob: git(repo, "rev-parse", `HEAD:${file}`).trim() }).toEqual({ file, blob });
    return { repo, head: git(repo, "rev-parse", "HEAD").trim() };
  }

  // Catches: a control manifest that no longer applies to the head whose sentences it takes out,
  // and a label-tree that reads a ref the checkout lacks as a tree to build.
  test("the owner-walk manifests apply to #4902's head's two files, committed as fixtures", () => {
    const absent = freshDir("no-4902");
    git(absent, "init", "-q");
    const none = freshDir("no-4902-work");
    const missing = labelTree(
      absent,
      scenarios,
      none,
      "ctl-d",
      "refs/pull/4902/head",
      path.join(controls, "owner-walk-D.txt")
    );
    expect(missing.code).toBe(3);
    expect(missing.stderr).toContain("UNKNOWN: refs/pull/4902/head not in this checkout");
    expect(existsSync(path.join(none, "label-trees/ctl-d"))).toBe(false);
    const { repo, head } = repo4902();
    for (const [name, manifest] of [
      ["ctl-d", "owner-walk-D.txt"],
      ["ctl-d-strict", "owner-walk-D-strict.txt"],
      ["ctl-e", "owner-walk-E.txt"],
    ] as const) {
      const made = labelTree(
        repo,
        scenarios,
        freshDir(`at-4902-${name}`),
        name,
        head,
        path.join(controls, manifest)
      );
      expect({ name, code: made.code, stderr: made.code === 0 ? "" : made.stderr }).toEqual({
        name,
        code: 0,
        stderr: "",
      });
    }
  });

  // Catches: a D whose tree takes out more than #4902's own lines (a manifest line too many, a
  // patch of another file), which would make D's control a control of something else.
  test("D's tree differs from its commit in the patch's lines alone, at #4902's head's two files", () => {
    const { repo, head } = repo4902();
    const patch = path.join(controls, "patches/owner-walk-D.patch");
    const holds = (work: string, name: string) =>
      bash(`${defs("fail", "cmd_unpatch_holds")}\nwork=$1\ncmd_unpatch_holds "$2" "$3"`, [
        work,
        name,
        patch,
      ]);
    const work = freshDir("d-holds");
    const made = labelTree(
      repo,
      scenarios,
      work,
      "ctl-d",
      head,
      path.join(controls, "owner-walk-D.txt")
    );
    expect({ code: made.code, stderr: made.code === 0 ? "" : made.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    // The manifest control reads this line: one more line of the manifest changes it.
    console.log(
      `D's tree at ${head}, its record: ${made.stdout.split("\n").find((line) => line.startsWith("manifest ")) ?? "no manifest line"}`
    );
    expect(readFileSync(path.join(work, "label-trees/ctl-d/diff.numstat"), "utf8")).toBe(
      "0\t2\tpackages/daemon/internal/prompts/go/architect-common.md\n"
    );
    expect(holds(work, "ctl-d")).toEqual({
      code: 0,
      stdout:
        "the label tree ctl-d differs from its commit in the lines of owner-walk-D.patch alone: 0 2 packages/daemon/internal/prompts/go/architect-common.md\n",
      stderr: "",
    });
    // D-strict's tree takes out three lines more, so the same check fails it.
    const strictWork = freshDir("d-strict-holds");
    expect(
      labelTree(
        repo,
        scenarios,
        strictWork,
        "ctl-d-strict",
        head,
        path.join(controls, "owner-walk-D-strict.txt")
      ).code
    ).toBe(0);
    const strict = holds(strictWork, "ctl-d-strict");
    expect(strict.code).toBe(1);
    expect(strict.stderr).toContain("differs from its commit in more than the lines of");
  });
});

describe("a label older than its entry", () => {
  // Catches: a scored batch that runs a label with no label-texts.sh, whose texts the rig would
  // then have to write itself.
  test("a label with no label-texts.sh is refused by name", () => {
    const co = freshDir("old-label");
    const check = bash(`${defs("fail", "require_label_texts")}\nrequire_label_texts "$1" old`, [
      co,
    ]);
    expect(check.code).toBe(1);
    expect(check.stderr).toContain(
      `label old: its checkout ${co} has no packages/pi-legion/scripts/skill-scenarios/label-texts.sh`
    );
    // rig.sh batch-scored refuses it before any service starts. The label's profile is a
    // directory of a random name, which the map's link names (rig.sh's header, "the map").
    const work = freshDir("old-label-work");
    const P = path.join(work, "profiles/0123456789abcdef");
    mkdirSync(path.join(work, "maps/profiles"), { recursive: true });
    symlinkSync("../../profiles/0123456789abcdef", path.join(work, "maps/profiles/old"));
    const agent = path.join(P, "home/.omp/profiles/skills/agent");
    mkdirSync(agent, { recursive: true });
    writeFileSync(
      path.join(agent, "config.yml"),
      "extensionHandlers:\n  toolCallTimeoutMs: 120000\n"
    );
    for (const [file, text] of [
      ["ready", ""],
      ["checkout", `${co}\n`],
      ["pin", "github:example/oh-my-pi@1.2.3-4\n"],
      ["profile", "skills\n"],
    ] as const)
      writeFileSync(path.join(P, file), text);
    const batch = childSpawn(
      { ...RIG_STEP, part: "rig.sh batch-scored" },
      ["bash", path.join(scenarios, "rig.sh"), "batch-scored", "owner-walk", "1", "old"],
      { SKILL_SCENARIOS_WORK: work, SKILL_SCENARIOS_OWNER_WALK_CASE: "root-B-claude" }
    );
    expect({
      code: batch.exitCode,
      named: batch.stderr.toString().includes("label old: its checkout"),
    }).toEqual({
      code: 1,
      named: true,
    });
    expect(existsSync(path.join(work, "services/up"))).toBe(false);
  });

  // Catches: a form-A launch whose guidance a label cannot take run as if it had none, or scored.
  test("a form-A launch at a label whose launch refuses planGuidanceFile is a rig error naming it", () => {
    const R = freshDir("guided-run");
    const co = freshDir("guided-label");
    const work = freshDir("guided-work");
    const entry = path.join(co, "packages/pi-legion/scripts/skill-scenarios/label-texts.sh");
    mkdirSync(path.dirname(entry), { recursive: true });
    // A label whose TestRigLaunch takes no plan guidance: it refuses the field by name, as
    // rig_launch_test.go's decodeRigLaunchRequest does with DisallowUnknownFields.
    writeFileSync(
      entry,
      [
        "#!/usr/bin/env bash",
        `if [ "$1" = launch ] && jq -e 'has("planGuidanceFile")' "$2" >/dev/null; then`,
        "  echo '=== RUN   TestRigLaunch'",
        '  echo "    rig_launch_test.go:54: the launch request $2: json: unknown field \\"planGuidanceFile\\""',
        "  echo '--- FAIL: TestRigLaunch (0.00s)'",
        "  exit 1",
        "fi",
        "exit 0",
        "",
      ].join("\n"),
      { mode: 0o755 }
    );
    const services = path.join(work, "services-env");
    writeFileSync(
      services,
      "ENVOY_URL=http://127.0.0.1:1\nENVOY_NATS_URL=nats://127.0.0.1:2\nENVOY_TOKEN_FILE=/rig/envoy-token\n"
    );
    writeFileSync(
      path.join(R, "world-request.json"),
      JSON.stringify({
        project: "LWEVAL",
        repository: "example/csv-importer",
        defaultBranch: "main",
        issues: [{ key: "LWEVAL-4", tree: "LWEVAL-4" }],
        subject: "LWEVAL-4",
        role: "architect",
      })
    );
    writeFileSync(path.join(R, "world-answer.json"), JSON.stringify({ starts: [], notices: [] }));
    const result = bash(
      [
        defs(
          "fail",
          "service_value",
          "launch_request",
          "label_texts",
          "map_run",
          "scored_rig_error"
        ),
        "R=$1 co=$2 work=$3 maps=$3/maps P=$3/profiles/0123456789abcdef services_env=$4 pg_url=postgres://127.0.0.1:1/postgres",
        'launch_request "$R/world-request.json" "$R/world-answer.json" http://127.0.0.1:1 "$R/guidance.md" >"$R/launch-request.json"',
        'if (label_texts launch "$R/launch-request.json" "$R/launch-answer.json") 2>"$R/err"; then exit 9; fi',
        'scored_rig_error owner-walk-root-A-claude-head-1 head root-A-claude "$(grep "^skill-scenarios: " "$R/err" | tail -n 1)"',
      ].join("\n"),
      [R, co, work, services]
    );
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    expect(
      JSON.parse(readFileSync(path.join(R, "launch-request.json"), "utf8")).planGuidanceFile
    ).toBe(path.join(R, "guidance.md"));
    const row = RunRow.parse(
      JSON.parse(
        readFileSync(path.join(work, "maps/runs/owner-walk-root-A-claude-head-1/row.json"), "utf8")
      )
    );
    expect(row.outcome).toBe("rig-error");
    expect(row.outcome === "rig-error" ? row.error : "").toContain(
      'unknown field "planGuidanceFile"'
    );
  });
});

describe("launch_env", () => {
  let answers = 0;
  const answer = (dir: string, env: Record<string, string>) => {
    const file = path.join(dir, `answer-${++answers}.json`);
    writeFileSync(file, JSON.stringify({ systemPromptFile: "/rig/system.md", env, published: [] }));
    return file;
  };
  const run = (file: string) => bash(`${defs("fail", "launch_env")}\nlaunch_env "$1"`, [file]);

  // Catches: a run that inherits a deployment's stall limits, so its end waits on another clock
  // than the plugin's defaults.
  test("a launch whose environment holds a LEGION_STALL_ variable is refused, naming it", () => {
    const dir = freshDir("launch-env");
    expect(run(answer(dir, { ENVOY_URL: "http://127.0.0.1:1", LEGION_ROLE: "architect" }))).toEqual(
      {
        code: 0,
        stdout: "ENVOY_URL=http://127.0.0.1:1\nLEGION_ROLE=architect\n",
        stderr: "",
      }
    );
    const stalled = run(
      answer(dir, { ENVOY_URL: "http://127.0.0.1:1", LEGION_STALL_REMINDER_MS: "1000" })
    );
    expect({ code: stalled.code, stdout: stalled.stdout }).toEqual({ code: 1, stdout: "" });
    expect(stalled.stderr).toContain("the launch's environment holds LEGION_STALL_REMINDER_MS");
  });

  // Catches: a name the launch file cannot export, which bash refuses with a message nobody reads
  // and goes on without, so the agent runs without that variable while the run is scored.
  test("a launch whose environment holds a name that is no shell variable's is refused, naming it", () => {
    const dir = freshDir("launch-env-names");
    for (const name of ["BAD-NAME", "1LEAD", "A B", "A\nB", ""]) {
      const refused = run(answer(dir, { ENVOY_URL: "http://127.0.0.1:1", [name]: "x" }));
      expect({ name, code: refused.code, stdout: refused.stdout }).toEqual({
        name,
        code: 1,
        stdout: "",
      });
      expect(refused.stderr).toContain(
        `the launch's environment holds ${JSON.stringify(name)}, which is no shell variable's name`
      );
    }
    expect(run(answer(dir, { _UNDER: "a", Mixed_9: "b" }))).toEqual({
      code: 0,
      stdout: "_UNDER=a\nMixed_9=b\n",
      stderr: "",
    });
  });
});

/** An owner-walk world request with one owner issue, and its world answer, in DIR. */
function ownerWorld(dir: string) {
  writeFileSync(
    path.join(dir, "world-request.json"),
    JSON.stringify({
      project: "LWEVAL",
      repository: "example/csv-importer",
      defaultBranch: "main",
      issues: [{ key: "LWEVAL-4", tree: "LWEVAL-4" }],
      subject: "LWEVAL-4",
      role: "architect",
    })
  );
  writeFileSync(path.join(dir, "world-answer.json"), JSON.stringify({ starts: [], notices: [] }));
}

/** A NATS URL whose user info is a fixture token, and that token, for the rows that look for it. */
function natsWithToken() {
  const token = fixtureSecret("tok");
  const url = new URL("nats://127.0.0.1:4222");
  url.username = token;
  return { token, url: url.href };
}

describe("launch_request", () => {
  // Catches: the batch's NATS URL, credential included, in jq's arguments, where every user of the
  // machine reads it: launch_request once handed it to jq as `--arg nats`. A stand-in jq first on
  // PATH records every argument and runs the real one.
  test("the batch's NATS URL reaches the launch request through jq's environment, never an argument", () => {
    const R = freshDir("launch-request");
    const bin = freshDir("launch-request-bin");
    const argvLog = path.join(R, "argv.log");
    const realJq = Bun.which("jq", { PATH: callerPath });
    writeFileSync(
      path.join(bin, "jq"),
      `#!/bin/sh\nprintf '%s\n' "$@" >>${JSON.stringify(argvLog)}\nexec ${JSON.stringify(realJq)} "$@"\n`,
      { mode: 0o755 }
    );
    const { token, url } = natsWithToken();
    const services = path.join(R, "services-env");
    writeFileSync(
      services,
      `ENVOY_URL=http://127.0.0.1:1\nENVOY_NATS_URL=${url}\nENVOY_TOKEN_FILE=/rig/envoy-token\n`
    );
    ownerWorld(R);
    const result = bash(
      `${defs("service_value", "launch_request")}\nR=$1 services_env=$2\nlaunch_request "$R/world-request.json" "$R/world-answer.json" http://127.0.0.1:1`,
      [R, services],
      { PATH: `${bin}:${callerPath}` }
    );
    const argv = existsSync(argvLog) ? readFileSync(argvLog, "utf8") : "";
    expect({
      code: result.code,
      stderr: result.stderr.replaceAll(token, "<token>"),
      jqRan: argv.length > 0,
      leaked: argv
        .split("\n")
        .filter((line) => line.includes(token))
        .map((line) => line.replaceAll(token, "<token>")),
      natsUrls: result.code === 0 ? JSON.parse(result.stdout).natsUrls : [],
    }).toEqual({ code: 0, stderr: "", jqRan: true, leaked: [], natsUrls: [url] });
  });

  // Catches: a launch request that drops the world's notices by default, so a child owner, whose
  // turn only a notice starts, gets none; and a knob that takes any value, so a misspelling runs a
  // world with no notices and reads as a pass. `none` is the rig's own control setting
  // (SKILL_SCENARIOS_LAUNCH_NOTICES, rig.sh's header); production never sets it.
  test("the launch request carries the world's notices, none with SKILL_SCENARIOS_LAUNCH_NOTICES=none, and refuses another value", () => {
    const R = freshDir("launch-notices");
    const services = path.join(R, "services-env");
    writeFileSync(
      services,
      "ENVOY_URL=http://127.0.0.1:1\nENVOY_NATS_URL=nats://127.0.0.1:4222\nENVOY_TOKEN_FILE=/rig/envoy-token\n"
    );
    ownerWorld(R);
    const notice = {
      topic: "notifications.role.legion-lweval-architect",
      message: "LWEVAL-5 merged",
    };
    writeFileSync(
      path.join(R, "world-answer.json"),
      JSON.stringify({ starts: [], notices: [notice] })
    );
    const request = (env: Record<string, string>) =>
      bash(
        `${defs("fail", "service_value", "launch_request")}\nR=$1 services_env=$2\nlaunch_request "$R/world-request.json" "$R/world-answer.json" http://127.0.0.1:1`,
        [R, services],
        env
      );
    const notices = (env: Record<string, string>) => {
      const ran = request(env);
      return {
        code: ran.code,
        stderr: ran.stderr,
        notices: ran.code === 0 ? JSON.parse(ran.stdout).notices : null,
      };
    };
    expect(notices({})).toEqual({ code: 0, stderr: "", notices: [notice] });
    expect(notices({ SKILL_SCENARIOS_LAUNCH_NOTICES: "world" })).toEqual({
      code: 0,
      stderr: "",
      notices: [notice],
    });
    expect(notices({ SKILL_SCENARIOS_LAUNCH_NOTICES: "none" })).toEqual({
      code: 0,
      stderr: "",
      notices: [],
    });
    const refused = request({ SKILL_SCENARIOS_LAUNCH_NOTICES: "nothing" });
    expect({ code: refused.code, stdout: refused.stdout }).toEqual({ code: 1, stdout: "" });
    expect(refused.stderr).toContain(
      "SKILL_SCENARIOS_LAUNCH_NOTICES is 'nothing', not world or none"
    );
  });
});

describe("owner_launch", () => {
  // Catches: the request, answer or pane readable by other users while it names the batch's NATS
  // URL. Each starts as a file from an earlier run at 0644. The row runs under umask 022: the label
  // removes and recreates the answer, so a mode set before that write would prove nothing.
  test("the launch request, the launch answer and the pane are their owner's alone", () => {
    const R = freshDir("owner-launch");
    const co = freshDir("owner-launch-label");
    const work = freshDir("owner-launch-work");
    const entry = path.join(co, "packages/pi-legion/scripts/skill-scenarios/label-texts.sh");
    mkdirSync(path.dirname(entry), { recursive: true });
    writeFileSync(
      entry,
      [
        "#!/usr/bin/env bash",
        '[ "$1" = launch ] || exit 1',
        'rm -f -- "$3"',
        `jq '{systemPromptFile: "/rig/system.md", env: {ENVOY_NATS_URL: .natsUrls[0], LEGION_ROLE: "architect"}, published: []}' "$2" >"$3"`,
        "",
      ].join("\n"),
      { mode: 0o755 }
    );
    const { token, url } = natsWithToken();
    const services = path.join(work, "services-env");
    writeFileSync(
      services,
      `ENVOY_URL=http://127.0.0.1:1\nENVOY_NATS_URL=${url}\nENVOY_TOKEN_FILE=/rig/envoy-token\n`
    );
    mkdirSync(path.join(work, "profiles/head/home"), { recursive: true });
    for (const dir of ["texts", "logs"]) mkdirSync(path.join(R, dir));
    writeFileSync(path.join(R, "logs/proxy.log"), "listening on http://127.0.0.1:2\n");
    ownerWorld(path.join(R, "texts"));
    const files = ["texts/launch-request.json", "texts/launch-answer.json", "pane.env"];
    for (const file of files) {
      writeFileSync(path.join(R, file), "an earlier run's\n");
      chmodSync(path.join(R, file), 0o644);
    }
    const result = bash(
      [
        "umask 022",
        defs(
          "fail",
          "owner_only",
          "base_env",
          "service_value",
          "launch_request",
          "label_texts",
          "launch_env",
          "owner_launch"
        ),
        "R=$1 co=$2 work=$3 P=$3/profiles/head services_env=$4 pg_url=postgres://127.0.0.1:1/postgres profile=skills-head",
        "base_env",
        "owner_launch http://127.0.0.1:1",
      ].join("\n"),
      [R, co, work, services],
      { USER: "rig" }
    );
    expect({
      code: result.code,
      stderr: result.stderr.replaceAll(token, "<token>"),
      files: Object.fromEntries(
        files.map((file) => [
          file,
          {
            mode: (statSync(path.join(R, file)).mode & 0o777).toString(8),
            namesTheURL: readFileSync(path.join(R, file), "utf8").includes(token),
          },
        ])
      ),
    }).toEqual({
      code: 0,
      stderr: "",
      files: {
        "texts/launch-request.json": { mode: "600", namesTheURL: true },
        "texts/launch-answer.json": { mode: "600", namesTheURL: true },
        "pane.env": { mode: "600", namesTheURL: true },
      },
    });
  });
});

describe("role_pane", () => {
  // Catches: a worker's pane readable by other users while it names the batch's NATS URL, which
  // the services file gives it. The pane starts as an earlier run's file at 0644, under umask 022.
  test("the worker's pane is its owner's alone, and carries the services' NATS URL", () => {
    const R = freshDir("tester-pane");
    const { token, url } = natsWithToken();
    const services = path.join(R, "services-env");
    writeFileSync(services, `ENVOY_NATS_URL=${url}\n`);
    writeFileSync(path.join(R, "worker.env"), "LEGION_ROLE=tester\n");
    writeFileSync(path.join(R, "pane.env"), "an earlier run's\n");
    chmodSync(path.join(R, "pane.env"), 0o644);
    const result = bash(
      [
        "umask 022",
        defs("owner_only", "role_pane"),
        "R=$1 services_env=$2 dispatch_port=1 work=/rig/work worker_repo=example/widgets",
        "role_pane",
      ].join("\n"),
      [R, services]
    );
    const pane = readFileSync(path.join(R, "pane.env"), "utf8");
    expect({
      code: result.code,
      stderr: result.stderr.replaceAll(token, "<token>"),
      mode: (statSync(path.join(R, "pane.env")).mode & 0o777).toString(8),
      namesTheURL: pane.includes(token),
      first: pane.split("\n")[0],
    }).toEqual({
      code: 0,
      stderr: "",
      mode: "600",
      namesTheURL: true,
      first: "LEGION_ROLE=tester",
    });
  });
});

// A batch given SKILL_SCENARIOS_POSTGRES_URL and SKILL_SCENARIOS_NATS_URL, as scored-job.sh gives
// it the runner pod's own: services_up, then own_dispatch in each run. Its guards read the URL with
// libpq through python3, as the services_up rows above do.
describe.skipIf(withoutPython || withoutLibpq)("a batch given its Postgres and NATS", () => {
  // Catches: a batch in a pod with no Docker that still starts a container; a batch that sizes
  // the given Postgres for more runs than it runs at once, which refuses an owner-walk batch (one
  // run at a time) on the pod's server; a run's database made somewhere other than the server it
  // was given, or its Dispatch started on another database or from another checkout than the
  // label's; a dispatch.json that names the server with its password; and a run whose label entry
  // gets no login to that server (pg_url, which label_texts gives it as LEGION_TEST_PG_DSN).
  test("services_up starts no container, and each run's database is made with psql on that server", () => {
    const dir = freshDir("given");
    const bin = freshDir("given-bin");
    const calls = path.join(dir, "calls");
    const stub = (tool: string, body = "") =>
      writeFileSync(path.join(bin, tool), `#!/bin/sh\necho "${tool} $*" >>${calls}\n${body}`, {
        mode: 0o755,
      });
    stub("psql", 'case "$*" in *"SHOW max_connections"*) echo 200 ;; esac\n');
    stub("docker", "exit 1\n");
    stub("bun");
    const url = "postgres://rig:pw@127.0.0.1:5999/postgres?sslmode=disable";
    const login = "postgres://rig@127.0.0.1:5999/postgres?sslmode=disable";
    const script = [
      "set -euo pipefail",
      '. "$1"',
      '. "$2"',
      defs(
        "fail",
        "note",
        "given_services",
        "safe_url",
        "pg_sql",
        "owner_only",
        "services_up",
        "own_dispatch"
      ),
      'until_true() { shift 2; "$@"; }',
      "connections_needed() { per_run=117; needs=$((per_run * parallel + 20)); }",
      'nats_ready() { echo "nats_ready $1" >>"$calls"; }',
      "listener_up() { envoy_port=1; }",
      'start_dispatch() { echo "start_dispatch $1 | $2" >>"$calls"; dispatch_port=1; }',
      "root=$3 here=$3/packages/pi-legion/scripts/skill-scenarios S=$4/services calls=$4/calls tag=t",
      'mkdir -p "$S"',
      "services_env=$S/env services_postgres=$S/postgres-url",
      // The services file names the batch's NATS URL, which can hold a credential: an earlier
      // batch's at 0644, under umask 022, must end its owner's alone.
      'umask 022 && echo "an earlier batch\'s" >"$services_env" && chmod 0644 "$services_env"',
      'if [ $# -ge 5 ]; then services_up "$5"; else services_up; fi',
      'echo "services mode $(stat -c %a "$services_env")" >>"$calls"',
      // Each run's own directory, whose random name its database carries (own_dispatch).
      'for R in "$4/runs/0123456789abcdef" "$4/runs/fedcba9876543210"; do',
      '  mkdir -p "$R"',
      "  pg_url=''",
      "  own_dispatch project /label/checkout",
      '  echo "pg_url $pg_url" >>"$calls"',
      '  jq -c . "$R/dispatch.json" >>"$calls"',
      "done",
    ].join("\n");
    const env = {
      PATH: `${bin}:${callerPath}`,
      SKILL_SCENARIOS_POSTGRES_URL: url,
      SKILL_SCENARIOS_NATS_URL: "nats://127.0.0.1:4999",
    };
    const pgUrl = path.join(root, "packages/envoy/scripts/lib/pg-url.sh");
    const loopbackDsn = path.join(root, "scripts/e2e/lib/loopback-dsn.sh");
    const result = bash(script, [pgUrl, loopbackDsn, root, dir, "1"], env);
    expect({ code: result.code, stderr: result.code === 0 ? "" : result.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    expect(result.stdout).toContain(
      `services up: listener :1, NATS nats://127.0.0.1:4999, Postgres ${login}`
    );
    const seen = readFileSync(calls, "utf8").trimEnd().split("\n");
    expect(seen.filter((line) => line.startsWith("docker "))).toEqual([]);
    expect(seen).toContain("nats_ready nats://127.0.0.1:4999");
    expect(seen).toContain("services mode 600");
    const runs = ["run_0123456789abcdef", "run_fedcba9876543210"];
    for (const run of runs) {
      expect(seen.filter((line) => line.endsWith(` -c CREATE DATABASE ${run}`))).toEqual([
        `psql ${login} -X -q -w -v ON_ERROR_STOP=1 -A -t -F \t -c CREATE DATABASE ${run}`,
      ]);
      const started = seen.filter((line) => line.includes(`dbname='${run}'`));
      expect(started).toHaveLength(1);
      expect(started[0]).toStartWith("start_dispatch ");
      expect(started[0]).toEndWith(" | /label/checkout");
      expect(seen).toContain(
        JSON.stringify({ postgres: login, database: run, port: 1, url: "http://127.0.0.1:1" })
      );
    }
    const logins = seen.filter((line) => line.startsWith("pg_url "));
    expect(logins).toEqual([`pg_url ${url}`, `pg_url ${url}`]);

    // The same server sized for SKILL_SCENARIOS_PARALLEL's default of 5 runs at once is refused
    // before any run, since it admits one; and one of the two URLs alone gives no servers.
    const five = bash(script, [pgUrl, loopbackDsn, root, freshDir("given-five")], env);
    expect(five.code).toBe(1);
    expect(five.stderr).toContain("SKILL_SCENARIOS_PARALLEL is 5");
    const half = bash(`${defs("given_services")}\ngiven_services || echo none`, [], {
      SKILL_SCENARIOS_POSTGRES_URL: url,
    });
    expect(half).toEqual({ code: 0, stdout: "none\n", stderr: "" });
  });
});

describe("install_provider_route's two new forms", () => {
  // Catches: a gateway route a build pod cannot use (its key is a command, and a GPT model speaks
  // the Responses API), or one that takes a key it cannot run.
  test("install_provider_route takes an executable key command and an openai-responses block, and refuses another form", () => {
    const dir = freshDir("provider-forms");
    const key = path.join(dir, "model-token");
    writeFileSync(key, "#!/bin/sh\necho token\n", { mode: 0o755 });
    const plain = path.join(dir, "model-token-plain");
    writeFileSync(plain, "token\n", { mode: 0o644 });
    let files = 0;
    const file = (api: string, apiKey: string) => {
      const out = path.join(dir, `gpt-${++files}.yml`);
      const block = {
        baseUrl: "http://gateway.example.invalid:4000/v1",
        api,
        apiKey,
        authHeader: true,
        models: [{ id: "openai/gpt-6.1-sol" }],
      };
      writeFileSync(out, JSON.stringify({ providers: { "gateway-openai": block } }));
      return out;
    };
    const env = (providers: string) => ({
      LEGION_E2E_MODEL_ROUTE: "provider",
      LEGION_E2E_MODEL_PROVIDER_FILE: providers,
      LEGION_E2E_MODEL_PROVIDER: "gateway-openai",
    });
    const taken = profileDir();
    const ok = route(taken, env(file("openai-responses", `!${key}`)), "openai/gpt-6.1-sol");
    expect({ code: ok.code, stderr: ok.code === 0 ? "" : ok.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    const agent = path.join(taken, "home/.omp/profiles/skills-test/agent");
    expect(JSON.parse(readFileSync(path.join(agent, "models.yml"), "utf8"))).toEqual({
      providers: {
        "gateway-openai": {
          baseUrl: "http://gateway.example.invalid:4000/v1",
          api: "openai-responses",
          apiKey: `!${key}`,
          authHeader: true,
          models: [{ id: "openai/gpt-6.1-sol" }],
        },
      },
    });
    const config = readFileSync(path.join(agent, "config.yml"), "utf8");
    expect(config).toContain("  default: gateway-openai/openai/gpt-6.1-sol\n");
    // The built-in openai provider is disabled, so no session falls back to it without a word.
    expect(config).toContain("\n  - openai\n");
    for (const [api, apiKey, refusal] of [
      [
        "openai-responses",
        `!${plain}`,
        `reads its key with ${plain}, which is not an executable file`,
      ],
      [
        "openai-responses",
        "!model-token",
        'does not read its key as "!cat <absolute file>" or "!<absolute executable>"',
      ],
      [
        "google-generative-ai",
        `!${key}`,
        "speaks google-generative-ai, not anthropic-messages or openai-responses",
      ],
    ] as const) {
      const refused = route(profileDir(), env(file(api, apiKey)), "openai/gpt-6.1-sol");
      expect({
        code: refused.code,
        refusal: refused.stderr.includes(refusal) ? refusal : refused.stderr,
      }).toEqual({
        code: 1,
        refusal,
      });
    }
  });
});

describe("rig_omp", () => {
  // Catches: a run on an Oh My Pi other than the label's pin, which a pod's own install could be.
  test("SKILL_SCENARIOS_OMP is refused when its version is not the pin", () => {
    const install = freshDir("omp-install");
    mkdirSync(path.join(install, "bin"));
    const omp = path.join(install, "bin/omp");
    const loose = path.join(install, "omp-1.2.3");
    for (const file of [omp, loose])
      writeFileSync(file, "#!/bin/sh\necho omp/1.2.3\n", { mode: 0o755 });
    const pick = (binary: string, pin: string) =>
      bash(`${defs("fail", "pinned_omp", "rig_omp")}\nrig_omp "$1"`, [pin], {
        SKILL_SCENARIOS_OMP: binary,
      });
    expect(pick(omp, "github:example/oh-my-pi@1.2.3-7")).toEqual({
      code: 0,
      stdout: `${omp}\n`,
      stderr: "",
    });
    const other = pick(omp, "github:example/oh-my-pi@1.2.4-1");
    expect(other.code).toBe(1);
    expect(other.stderr).toContain(
      `SKILL_SCENARIOS_OMP ${omp} prints --version 'omp/1.2.3', and the label's .omp-pin names github:example/oh-my-pi@1.2.4-1 (omp/1.2.4)`
    );
    const elsewhere = pick(loose, "github:example/oh-my-pi@1.2.3-7");
    expect(elsewhere.code).toBe(1);
    expect(elsewhere.stderr).toContain("is not <dir>/bin/omp");
  });

  // Catches: a superpowers probe that asks mise for the pin's Oh My Pi where SKILL_SCENARIOS_OMP
  // names the one to run, as a build pod with no mise does. launch's own row of this is in
  // describe("launch"), whose stand-ins its scope and view need.
  test("install_superpowers runs the Oh My Pi SKILL_SCENARIOS_OMP names, and calls no mise", () => {
    const install = freshDir("omp-direct");
    mkdirSync(path.join(install, "bin"));
    const omp = path.join(install, "bin/omp");
    // The pod's Oh My Pi: it prints the pin's release for --version; any other call is recorded,
    // and leaves the probe's transcript in the session directory it is given.
    writeFileSync(
      omp,
      `#!/usr/bin/env bash
if [ "\${1:-}" = --version ]; then echo omp/1.2.3; exit 0; fi
printf '%s\\n' "$*" >>${JSON.stringify(path.join(install, "calls.txt"))}
while [ $# -gt 0 ] && [ "$1" != --session-dir ]; do shift; done
if [ $# -ge 2 ]; then mkdir -p "$2" && cp ${JSON.stringify(path.join(install, "probe.jsonl"))} "$2/probe.jsonl"; fi
echo "the pod's omp ran"
`,
      { mode: 0o755 }
    );
    writeFileSync(
      path.join(install, "probe.jsonl"),
      `${JSON.stringify({ message: { role: "toolResult", content: [{ type: "text", text: "# Skill writing-plans" }] } })}\n`
    );
    // A mise that records each call and fails, as no mise answers in a pod.
    const tools = freshDir("omp-direct-tools");
    const miseCalls = path.join(install, "mise-calls.txt");
    writeFileSync(
      path.join(tools, "mise"),
      `#!/bin/sh\necho "mise $*" >>${JSON.stringify(miseCalls)}\nexit 1\n`,
      { mode: 0o755 }
    );
    const env = {
      PATH: `${tools}:${callerPath}`,
      SKILL_SCENARIOS_OMP: omp,
    };
    const pin = "github:example/oh-my-pi@1.2.3-4";
    const label = freshDir("omp-direct-label");
    const src = freshDir("omp-direct-superpowers");
    for (const skill of ["writing-plans", "brainstorming"]) {
      mkdirSync(path.join(src, "skills", skill), { recursive: true });
      writeFileSync(
        path.join(src, "skills", skill, "SKILL.md"),
        `---\nname: ${skill}\n---\n\n# Skill ${skill}\n`
      );
    }
    writeFileSync(path.join(label, "built-from"), "checkout /x\n");
    const probed = bash(
      `${defs("fail", "pinned_omp", "rig_omp", "install_superpowers")}\nsuperpowers_skills=(writing-plans brainstorming)\ninstall_superpowers "$1" skills-s1 "$2"`,
      [label, pin],
      { ...env, SKILL_SCENARIOS_SUPERPOWERS: src, USER: "rig" }
    );
    expect({ code: probed.code, stderr: probed.stderr }).toEqual({ code: 0, stderr: "" });
    expect(existsSync(path.join(label, "superpowers"))).toBe(true);

    const calls = readFileSync(path.join(install, "calls.txt"), "utf8").trimEnd().split("\n");
    expect(calls).toHaveLength(1);
    expect(calls[0]).toStartWith("-p Call the read tool once on the path skill://writing-plans");
    expect(existsSync(miseCalls)).toBe(false);
  });
});

describe("owner_walk_case", () => {
  // Catches: an owner-walk run with no case, or one owner-walk.ts does not know, which would run
  // a world no cell counts.
  test("SKILL_SCENARIOS_OWNER_WALK_CASE is refused when unset or unknown, naming its values", () => {
    const listed = childSpawn({ ...SCRIPT_RUN, part: "owner-walk.ts cases" }, [
      process.execPath,
      path.join(scenarios, "owner-walk.ts"),
      "cases",
    ]);
    const cases = listed.stdout
      .toString()
      .trim()
      .split("\n")
      .map((line) => line.split(" ")[0] ?? "");
    expect(cases).toContain("root-B-claude");
    const pick = (value?: string) =>
      bash(
        `${defs("fail", "owner_walk_case")}\nhere=$1\nowner_walk_case`,
        [scenarios],
        value === undefined ? {} : { SKILL_SCENARIOS_OWNER_WALK_CASE: value }
      );
    expect(pick("root-B-claude")).toEqual({ code: 0, stdout: "root-B-claude\n", stderr: "" });
    const unset = pick();
    expect(unset.code).toBe(1);
    expect(unset.stderr).toContain(
      `SKILL_SCENARIOS_OWNER_WALK_CASE is unset: an owner-walk run takes one case, <kind>-<form>-<family>, of ${cases.join(" ")}`
    );
    const unknown = pick("root-F-claude");
    expect(unknown.code).toBe(1);
    expect(unknown.stderr).toContain(
      `SKILL_SCENARIOS_OWNER_WALK_CASE is 'root-F-claude', none of owner-walk's cases: ${cases.join(" ")}`
    );
  });
});

describe("batch_scored", () => {
  // Catches: a cell that launches without end while its label cannot boot, one that reads a cell
  // short of its count as anything but UNKNOWN, a SKILL_SCENARIOS_LAUNCHES the cell ignores, and a
  // cap or a count batch-scored takes when it is no whole number from 1 to 999999999: a longer
  // run of digits fails every comparison bash makes with it, so 9223372036854775808 as a cap
  // launched without end.
  test("batch_scored stops a cell at three times its count of launches, and prints UNKNOWN for it", () => {
    // A launch that writes its run's row: a rig error, or scored from the launch SCORED_FROM on,
    // under the name the map gives the run (rig.sh's header, "the map").
    const attempt = [
      "scored_attempt() {",
      "  local dir=$maps/runs/$1-$3-$2-$4",
      '  mkdir -p "$dir" && printf "%s\\n" "$4" >>"$work/launches"',
      '  if [ -n "$SCORED_FROM" ] && [ "$4" -ge "$SCORED_FROM" ]; then echo \'{"outcome":"scored"}\' >"$dir/row.json"; else echo \'{"outcome":"rig-error"}\' >"$dir/row.json"; fi',
      "}",
    ].join("\n");
    const cell = (work: string, count: number, scoredFrom?: number, launches?: string) =>
      bash(
        `${defs("fail", "next_run", "scored_count", "batch_scored_cell")}\n${attempt}\nwork=$1 maps=$1/maps\nbatch_scored_cell owner-walk head root-B-claude "$2"`,
        [work, String(count)],
        {
          ...(scoredFrom === undefined ? {} : { SCORED_FROM: String(scoredFrom) }),
          ...(launches === undefined ? {} : { SKILL_SCENARIOS_LAUNCHES: launches }),
        }
      );
    const never = freshDir("cell-never");
    expect(cell(never, 2)).toEqual({
      code: 0,
      stdout:
        "UNKNOWN: owner-walk head root-B-claude: 0 scored runs of 2 after 6 launches, three times its count\n",
      stderr: "",
    });
    expect(readFileSync(path.join(never, "launches"), "utf8")).toBe("1\n2\n3\n4\n5\n6\n");
    const second = freshDir("cell-second");
    expect(cell(second, 1, 2)).toEqual({ code: 0, stdout: "", stderr: "" });
    expect(readFileSync(path.join(second, "launches"), "utf8")).toBe("1\n2\n");
    const capped = freshDir("cell-capped");
    expect(cell(capped, 2, undefined, "1")).toEqual({
      code: 0,
      stdout:
        "UNKNOWN: owner-walk head root-B-claude: 0 scored runs of 2 after 1 launches, SKILL_SCENARIOS_LAUNCHES\n",
      stderr: "",
    });
    expect(readFileSync(path.join(capped, "launches"), "utf8")).toBe("1\n");
    const batchScored = (count: string, launches?: string) => {
      const work = freshDir("cell-capped-refused");
      const batch = childSpawn(
        { ...RIG_STEP, part: "rig.sh batch-scored" },
        ["bash", path.join(scenarios, "rig.sh"), "batch-scored", "owner-walk", count, "head"],
        {
          SKILL_SCENARIOS_WORK: work,
          SKILL_SCENARIOS_OWNER_WALK_CASE: "root-B-claude",
          ...(launches === undefined ? {} : { SKILL_SCENARIOS_LAUNCHES: launches }),
        }
      );
      return {
        code: batch.exitCode,
        stderr: batch.stderr.toString(),
        services: existsSync(path.join(work, "services")),
      };
    };
    for (const value of ["0", "", "one", "-1", "1000000000", "9223372036854775808"]) {
      expect({ value, ...batchScored("1", value) }).toEqual({
        value,
        code: 1,
        stderr: expect.stringContaining(
          `SKILL_SCENARIOS_LAUNCHES '${value}' is not a whole number from 1 to 999999999`
        ),
        services: false,
      });
    }
    for (const count of ["0", "1000000000", "9223372036854775808"]) {
      expect({ count, ...batchScored(count) }).toEqual({
        count,
        code: 1,
        stderr: expect.stringContaining(
          `the count '${count}' is not a whole number from 1 to 999999999`
        ),
        services: false,
      });
    }
    // The bound refuses nothing it should take: the largest cap and count go on past both checks,
    // to the label this work directory does not hold.
    const largest = batchScored("999999999", "999999999");
    expect(largest.code).toBe(1);
    expect(largest.stderr).not.toContain("is not a whole number");
    expect(largest.services).toBe(false);
  });
});

/** The sentence of a clause of the guidance stage, by its id. */
const sentence = (id: string): string => {
  const found = OWNER_WALK_STAGES.guidance?.clauses.find((each) => each.id === id);
  if (found === undefined) throw new Error(`the guidance stage has no clause ${id}`);
  return found.sentence;
};
/** One run of a case under a label, as a scored batch leaves it under the name the map gives it:
 * its world.json, and its scored row.json whose clauses pass as `passes` says. */
function plantScored(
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
    plansProject: "LWEVAL",
    plansKeys: ["LWEVAL-1"],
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
}

describe("rig.sh cell", () => {
  /** The twelve owners of form D under a label, three runs of each kind and family, in that order;
   * owner `i` passes read when `passes(i)`. */
  function plantControl(work: string, label: string, passes: (owner: number) => boolean): void {
    let owner = 0;
    for (const kind of ["root", "child"] as const)
      for (const family of ["claude", "gpt"] as const)
        for (let n = 1; n <= 3; n += 1) {
          plantScored(work, label, { kind, form: "D", family }, n, { read: passes(owner) });
          owner += 1;
        }
  }
  /** `rig.sh cell owner-walk LABEL CASE COUNT`'s one line. */
  function line(work: string, label: string, kase: string, count: number): string {
    const cell = childSpawn(
      { ...RIG_STEP, part: "rig.sh cell" },
      ["bash", path.join(scenarios, "rig.sh"), "cell", "owner-walk", label, kase, String(count)],
      { SKILL_SCENARIOS_WORK: work }
    );
    expect({ code: cell.exitCode, stderr: cell.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    return cell.stdout.toString().trimEnd();
  }

  // Catches: a cell line that gives a control form's case the rule of a case's cell, pass when
  // every run passes, where the control counts its twelve owners and passes when fewer than six
  // of them pass its clause: the last line of a controls Job would read the opposite verdict.
  test("rig.sh cell gives a control form's case the control's verdict over its twelve owners, and a case form its own", () => {
    const work = freshDir("cell-lines");
    // Five of twelve pass read, and none of root-claude's three: the control passes.
    plantControl(work, "ctl-d", (owner) => [3, 6, 9, 10, 11].includes(owner));
    // Six of twelve, root-claude's three among them: the control fails.
    plantControl(work, "ctl-d-strict", (owner) => [0, 1, 2, 3, 6, 9].includes(owner));
    const five = line(work, "ctl-d", "root-D-claude", 3);
    const six = line(work, "ctl-d-strict", "root-D-claude", 3);
    expect(five).toBe(
      "cell owner-walk ctl-d root-D-claude: the control guidance/D over every owner: 12 runs, 12 scored, 0 rig errors, count 12, 3 of each case; read 5 of 12; it passes when fewer than 6 pass read; verdict pass"
    );
    expect(six).toBe(
      "cell owner-walk ctl-d-strict root-D-claude: the control guidance/D over every owner: 12 runs, 12 scored, 0 rig errors, count 12, 3 of each case; read 6 of 12; it passes when fewer than 6 pass read; verdict fail"
    );

    // A case form's cell is its case's runs at the count given, and passes when each passes.
    const b = { kind: "root", form: "B", family: "claude" } as const;
    const all = { read: true, choices: true, "earlier-and-fresh": true };
    for (let n = 1; n <= 3; n += 1) plantScored(work, "head", b, n, all);
    for (let n = 1; n <= 3; n += 1) plantScored(work, "head-two", b, n, { ...all, read: n !== 2 });
    expect(line(work, "head", "root-B-claude", 3)).toBe(
      "cell owner-walk head root-B-claude: 3 runs, 3 scored, 0 rig errors, count 3; each clause: read 3 of 3, choices 3 of 3, earlier-and-fresh 3 of 3; runs passed 3 of 3; verdict pass"
    );
    expect(line(work, "head-two", "root-B-claude", 3)).toBe(
      "cell owner-walk head-two root-B-claude: 3 runs, 3 scored, 0 rig errors, count 3; each clause: read 2 of 3, choices 3 of 3, earlier-and-fresh 3 of 3; runs passed 2 of 3; verdict fail"
    );
  });
});

describe("the store of a scored run", () => {
  /** A stand-in of the runner's rt-store (legion-remote-test.md, "The store of a scored run"): a
   * bucket that is a directory, each name a file in it, each call recorded, and its put and get
   * printing `stored|got <name> sha256 <hex>` as the runner's do. */
  function plantStore(): { bin: string; bucket: string; calls: () => string } {
    const dir = freshDir("rt-store");
    const bucket = path.join(dir, "bucket");
    mkdirSync(bucket);
    const bin = path.join(dir, "rt-store");
    const calls = path.join(dir, "calls");
    writeFileSync(
      bin,
      String.raw`#!/usr/bin/env bash
set -euo pipefail
bucket=${bucket}
printf '%s\n' "$*" >>${calls}
case $1 in
put) mkdir -p "$(dirname "$bucket/$3")" && cp "$2" "$bucket/$3" && printf 'stored %s sha256 %s\n' "$3" "$(sha256sum <"$bucket/$3" | cut -d' ' -f1)" ;;
list) (cd "$bucket" && find . -type f | sed 's|^\./||' | grep "^$2" | sort) || true ;;
get)
  [ -f "$bucket/$2" ] || { echo "rt-store: get $2 answered HTTP 404" >&2; exit 1; }
  cp "$bucket/$2" "$3" && printf 'got %s sha256 %s\n' "$2" "$(sha256sum <"$3" | cut -d' ' -f1)"
  ;;
esac
`,
      { mode: 0o755 }
    );
    return {
      bin,
      bucket,
      calls: () => (existsSync(calls) ? readFileSync(calls, "utf8") : ""),
    };
  }
  /** The stand-ins scored_attempt runs from $here: rig.sh's `run`, which makes the run's directory
   * as a run leaves it, under a random name in <work>/runs with the map's link to it under the
   * run's name (map_run; a world.json naming its launch; the HOME copy, the pane, the launch's
   * request and answer and two secrets directories, each of which can hold a credential; a symlink,
   * a FIFO and two hard-linked files), records the launch, and fails when FAIL_RUN is set; and
   * score.ts's `runs --run`, which writes the run's scored row. */
  function plantLaunch(): string {
    const here = freshDir("launch");
    writeFileSync(
      path.join(here, "rig.sh"),
      String.raw`#!/usr/bin/env bash
# run <scenario> <label> <n> <index> <start>
mkdir -p "$SKILL_SCENARIOS_WORK/runs" "$SKILL_SCENARIOS_WORK/maps/runs"
dir=$(mktemp -d "$SKILL_SCENARIOS_WORK/runs/XXXXXXXXXXXXXXXX")
ln -s "../../runs/$(basename "$dir")" "$SKILL_SCENARIOS_WORK/maps/runs/$2-$SKILL_SCENARIOS_OWNER_WALK_CASE-$3-$4"
mkdir -p "$dir/home/.omp" "$dir/texts" "$dir/cwd" "$dir/secrets" "$dir/state/secrets" "$dir/state/home/.local"
printf '%s\n' "$4" >>"$SKILL_SCENARIOS_WORK/launches"
printf '{"launch":%s}\n' "$4" >"$dir/world.json"
echo 'NATS_URLS=nats://user:secret@nats.invalid:4222' >"$dir/pane.env"
echo '{"natsUrls":["nats://user:secret@nats.invalid:4222"]}' >"$dir/texts/launch-request.json"
echo '{"env":{}}' >"$dir/texts/launch-answer.json"
echo '{"project":"LWEVAL"}' >"$dir/texts/world-request.json"
echo 'a profile' >"$dir/home/.omp/config.yml"
echo 'a boot token' >"$dir/secrets/boot"
echo 'an Envoy token' >"$dir/state/secrets/owner-envoy_token"
echo '{"title":"the owner'"'"'s session"}' >"$dir/state/home/.local/title"
ln -s /etc "$dir/cwd/link"
mkfifo "$dir/rpc.in"
echo 'one file' >"$dir/cwd/a"
ln "$dir/cwd/a" "$dir/cwd/b"
[ -z "$FAIL_RUN" ] || { echo "skill-scenarios: the planted launch failed" >&2; exit 1; }
`
    );
    writeFileSync(
      path.join(here, "score.ts"),
      String.raw`import { writeFileSync } from "node:fs";
import path from "node:path";
const [, , , runs, , name] = process.argv;
writeFileSync(path.join(runs, name, "row.json"), JSON.stringify({ outcome: "scored", run: name }) + "\n");
`
    );
    return here;
  }
  /** batch_scored_cell's cell of COUNT runs of root-B-claude under head, in WORK, launched through
   * the stand-ins in HERE. */
  const cell = (work: string, here: string, count: number, env: Record<string, string>) =>
    bash(
      `${defs("fail", "note", "next_run", "map_run", "scored_count", "scored_rig_error", "score_scored_run", "store_scored_run", "scored_attempt", "batch_scored_cell")}\nwork=$1 maps=$1/maps\nhere=$2\nstart=0\nscored_index=0\nbatch_scored_cell owner-walk head root-B-claude "$3"`,
      [work, here, String(count)],
      { SKILL_SCENARIOS_WORK: work, ...env }
    );
  /** `rig.sh restore-stored owner-walk` in WORK, against STORE. */
  const restore = (work: string, store: string) => {
    const result = childSpawn(
      { ...RIG_STEP, part: "rig.sh restore-stored" },
      ["bash", path.join(scenarios, "rig.sh"), "restore-stored", "owner-walk"],
      { SKILL_SCENARIOS_WORK: work, RT_STORE: store }
    );
    return {
      code: result.exitCode,
      stdout: result.stdout.toString(),
      stderr: result.stderr.toString(),
    };
  };
  const run = (n: number) => `owner-walk-root-B-claude-head-${n}`;
  const at = (dir: string, n: number, kind: "tar.gz" | "row.json") =>
    path.join(dir, "runs", `${run(n)}.${kind}`);
  /** The member names of a pack, sorted. */
  const members = (pack: string) =>
    childSpawn({ ...RIG_STEP, part: "tar -tzf" }, ["tar", "-tzf", pack])
      .stdout.toString()
      .trim()
      .split("\n")
      .sort();
  /** The type letters of a pack's members, as `tar -tv` lists them, one of each. */
  const types = (pack: string) => [
    ...new Set(
      childSpawn({ ...RIG_STEP, part: "tar -tvzf" }, ["tar", "-tvzf", pack])
        .stdout.toString()
        .trim()
        .split("\n")
        .map((line) => line[0])
    ),
  ];
  /** A pack of run N in DIR/runs that bash SCRIPT makes in a scratch directory ($1, which holds
   * the run's directory names), and the stored row beside it, which names the pack's sha256. */
  function plantPack(dir: string, n: number, script: string): string {
    const scratch = freshDir("planted-pack");
    const pack = at(dir, n, "tar.gz");
    mkdirSync(path.dirname(pack), { recursive: true });
    const made = bash(script, [scratch, pack]);
    expect({ code: made.code, stderr: made.stderr }).toEqual({ code: 0, stderr: "" });
    writeFileSync(
      at(dir, n, "row.json"),
      `${JSON.stringify({ outcome: "scored", run: run(n), pack: sha256(pack) })}\n`
    );
    return pack;
  }
  /** The `stored` lines a pod's log would hold for run N's two objects in DIR. */
  const storedLines = (dir: string, n: number) =>
    `stored runs/${run(n)}.tar.gz sha256 ${sha256(at(dir, n, "tar.gz"))}\nstored runs/${run(n)}.row.json sha256 ${sha256(at(dir, n, "row.json"))}\n`;

  // Catches: a Job whose runs live in the pod alone, so an eviction loses the transcripts the
  // scorer reads; a row stored before its pack, which a restart would count with no pack behind
  // it; a stored row that names no pack, which then pairs with any; a pack that keeps a symlink,
  // a FIFO or a hard link, or the files that can carry the batch's NATS credential; and a run the
  // rig failed left unstored.
  test("each run is stored as it ends: its pack of regular files and directories, then its row, which names the pack's sha256; a run the rig failed too; without RT_STORE, none", () => {
    const store = plantStore();
    const here = plantLaunch();
    const work = freshDir("store-work");
    const stored = cell(work, here, 1, { RT_STORE: store.bin });
    expect({ code: stored.code, stderr: stored.stderr }).toEqual({ code: 0, stderr: "" });
    expect(store.calls()).toBe(
      [
        `put ${work}/stored/${run(1)}.tar.gz runs/${run(1)}.tar.gz`,
        `put ${work}/stored/${run(1)}.row.json runs/${run(1)}.row.json`,
        "",
      ].join("\n")
    );
    const pack = at(store.bucket, 1, "tar.gz");
    expect(members(pack)).toEqual(
      [
        `${run(1)}/`,
        `${run(1)}/cwd/`,
        `${run(1)}/cwd/a`,
        `${run(1)}/cwd/b`,
        `${run(1)}/row.json`,
        `${run(1)}/state/`,
        `${run(1)}/texts/`,
        `${run(1)}/texts/world-request.json`,
        `${run(1)}/world.json`,
      ].sort()
    );
    expect(types(pack).sort()).toEqual(["-", "d"]);
    expect(JSON.parse(readFileSync(at(store.bucket, 1, "row.json"), "utf8"))).toEqual({
      outcome: "scored",
      run: run(1),
      pack: sha256(pack),
    });
    expect(stored.stdout).toContain(`stored runs/${run(1)}.tar.gz sha256 ${sha256(pack)}`);
    expect(stored.stdout).toContain(
      `skill-scenarios: the pack of ${run(1)} leaves out 2 entries that are no regular file or directory: cwd/link rpc.in`
    );
    expect(existsSync(path.join(work, "stored", `${run(1)}.tar.gz`))).toBe(false);

    const failing = plantStore();
    const failed = cell(freshDir("store-failed"), here, 1, {
      RT_STORE: failing.bin,
      FAIL_RUN: "1",
    });
    expect(failed.code).toBe(0);
    expect(
      failing
        .calls()
        .trim()
        .split("\n")
        .map((call) => call.split(" ").at(-1))
    ).toEqual([1, 2, 3].flatMap((n) => [`runs/${run(n)}.tar.gz`, `runs/${run(n)}.row.json`]));
    expect(JSON.parse(readFileSync(at(failing.bucket, 1, "row.json"), "utf8")).outcome).toBe(
      "rig-error"
    );

    const bare = freshDir("store-none");
    const none = cell(bare, here, 1, {});
    expect({ code: none.code, stored: none.stdout.includes("stored ") }).toEqual({
      code: 0,
      stored: false,
    });
    expect(existsSync(path.join(bare, "stored"))).toBe(false);
  });

  // Catches: a pack that follows a link of the run's tree. find lists the run's regular files and
  // directories, and a process still running can swap a listed file for a link to a credential
  // before tar packs it; a tar that follows every listed path (--dereference) then packs and
  // uploads the credential's bytes, where tar must pack the link as a link, which restore-stored
  // refuses.
  test("a listed file swapped for a link before the pack is packed as that link, never as what it points at", () => {
    const store = plantStore();
    const pod = freshDir("store-swap");
    plantScored(pod, "head", { kind: "root", form: "B", family: "claude" }, 1, { read: true });
    const secret = path.join(freshDir("store-swap-secret"), "token");
    const credential = fixtureSecret("cred");
    writeFileSync(secret, `${credential}\n`);
    const stored = bash(
      [
        defs("note", "fail", "store_scored_run"),
        "work=$1 maps=$1/maps",
        'swap=$(readlink -f -- "$maps/runs/$2")/world.json secret=$3',
        // The swap a process still running could make between store_scored_run's find and its tar.
        'tar() { ln -sfn -- "$secret" "$swap"; command tar "$@"; }',
        'store_scored_run "$2"',
      ].join("\n"),
      [pod, run(1), secret],
      { RT_STORE: store.bin }
    );
    expect({ code: stored.code, stderr: stored.stderr }).toEqual({ code: 0, stderr: "" });
    const pack = at(store.bucket, 1, "tar.gz");
    expect(members(pack)).toContain(`${run(1)}/world.json`);
    expect(types(pack)).toContain("l");
    const bytes = childSpawn({ ...RIG_STEP, part: "tar -xOzf" }, ["tar", "-xOzf", pack]);
    expect(bytes.stdout.toString()).not.toContain(credential);
  });

  // Catches: a restart that launches its cell from nothing; one that counts a run whose row was
  // never stored; numbering that starts over and so stores over a run kept before; a bound of
  // three times the count that a restart resets; and a restore that takes a pack its row does not
  // name, or reads on past a get that failed.
  test("a restarted pod restores each run whose row is stored and names its pack, its cell skips and counts them, and a put of a name stored before the restart is made again", () => {
    const store = plantStore();
    const here = plantLaunch();
    // The first pod: run 1 scores and is stored whole. Then it stops between the two puts of run
    // 2: its pack is stored, its row is not.
    const first = freshDir("pod-first");
    expect(cell(first, here, 1, { RT_STORE: store.bin }).code).toBe(0);
    mkdirSync(path.join(first, "maps", "runs", run(2)));
    writeFileSync(
      path.join(first, "maps", "runs", run(2), "world.json"),
      '{"launch":"the stopped pod\'s"}\n'
    );
    const stopped = path.join(first, `${run(2)}.tar.gz`);
    expect(
      childSpawn({ ...RIG_STEP, part: "tar -czf" }, [
        "tar",
        "-czf",
        stopped,
        "-C",
        path.join(first, "maps", "runs"),
        run(2),
      ]).exitCode
    ).toBe(0);
    expect(
      childSpawn({ ...RIG_STEP, part: "rt-store put" }, [
        store.bin,
        "put",
        stopped,
        `runs/${run(2)}.tar.gz`,
      ]).exitCode
    ).toBe(0);

    const second = freshDir("pod-second");
    expect(restore(second, store.bin)).toEqual({
      code: 0,
      stdout: [
        `got runs/${run(1)}.row.json sha256 ${sha256(at(store.bucket, 1, "row.json"))}`,
        `got runs/${run(1)}.tar.gz sha256 ${sha256(at(store.bucket, 1, "tar.gz"))}`,
        "skill-scenarios: the store lists 3 names under runs/; 1 runs of owner-walk restored from it",
        "",
      ].join("\n"),
      stderr: "",
    });
    // The restored run is a run directory the map names (map_run), as a run of this pod is.
    const restored = path.join(second, "maps", "runs", run(1));
    expect(lstatSync(restored).isSymbolicLink()).toBe(true);
    expect(path.dirname(realpathSync(restored))).toBe(realpathSync(path.join(second, "runs")));
    expect(readFileSync(path.join(restored, "world.json"), "utf8")).toBe('{"launch":1}\n');
    expect(JSON.parse(readFileSync(path.join(restored, "row.json"), "utf8"))).toEqual({
      outcome: "scored",
      run: run(1),
    });
    expect(existsSync(path.join(second, "maps", "runs", run(2)))).toBe(false);
    // Its cell of two: run 1 counts, and its one launch is run 2, whose pack is stored again over
    // the stopped pod's.
    const resumed = cell(second, here, 2, { RT_STORE: store.bin });
    expect({ code: resumed.code, stderr: resumed.stderr }).toEqual({ code: 0, stderr: "" });
    expect(readFileSync(path.join(second, "launches"), "utf8")).toBe("2\n");
    const again = childSpawn({ ...RIG_STEP, part: "tar -xzOf" }, [
      "tar",
      "-xzOf",
      at(store.bucket, 2, "tar.gz"),
      `${run(2)}/world.json`,
    ]);
    expect(again.stdout.toString()).toBe('{"launch":2}\n');

    // A third pod, whose cell of three never scores again: the two stored runs are two of its nine
    // launches.
    const third = freshDir("pod-third");
    expect(restore(third, store.bin).code).toBe(0);
    const bound = cell(third, here, 3, { RT_STORE: store.bin, FAIL_RUN: "1" });
    expect({
      code: bound.code,
      stdout: bound.stdout.split("\n").filter((line) => line.startsWith("UNKNOWN")),
    }).toEqual({
      code: 0,
      stdout: [
        "UNKNOWN: owner-walk head root-B-claude: 2 scored runs of 3 after 9 launches, three times its count",
      ],
    });
    expect(readFileSync(path.join(third, "launches"), "utf8")).toBe("3\n4\n5\n6\n7\n8\n9\n");

    // Run 2's pack changed in the store after its pod stored it: the row names another sha256, so
    // the restore stops, naming both, and restores nothing of it.
    const changed = at(store.bucket, 2, "tar.gz");
    const named = JSON.parse(readFileSync(at(store.bucket, 2, "row.json"), "utf8")).pack;
    cpSync(at(store.bucket, 1, "tar.gz"), changed);
    const fourth = freshDir("pod-fourth");
    const refused = restore(fourth, store.bin);
    expect({ code: refused.code, stderr: refused.stderr.trim().split("\n").at(-1) }).toEqual({
      code: 1,
      stderr: `skill-scenarios: runs/${run(2)}.tar.gz is not the pack its row names: the row names ${named}, the store holds ${sha256(changed)}`,
    });
    expect(existsSync(path.join(fourth, "maps", "runs", run(2)))).toBe(false);
    // Run 2's pack gone from the store: its get fails, and the restore stops on it.
    rmSync(changed);
    const fifth = freshDir("pod-fifth");
    const missing = restore(fifth, store.bin);
    expect({ code: missing.code, stderr: missing.stderr.trim().split("\n").slice(-2) }).toEqual({
      code: 1,
      stderr: [
        `rt-store: get runs/${run(2)}.tar.gz answered HTTP 404`,
        `skill-scenarios: the get of runs/${run(2)}.tar.gz failed`,
      ],
    });
  });

  // Catches: a restore that unpacks a member by its name alone, so a symlink or a hard link in a
  // pack writes into another run's directory or outside the work directory.
  test("restore-stored refuses a pack holding a symlink, a hard link or a member outside its run, by its type, and writes nothing", () => {
    const cases: [string, string, string][] = [
      [
        "a symlink to run 1, then a file under it",
        String.raw`mkdir -p "$1/a" "$1/b/${run(3)}" && ln -s ${run(1)} "$1/a/${run(3)}" && echo planted >"$1/b/${run(3)}/world.json" && tar -cf "$1/p.tar" -C "$1/a" ${run(3)} && tar -rf "$1/p.tar" -C "$1/b" ${run(3)}/world.json && gzip -c "$1/p.tar" >"$2"`,
        `holds '${run(3)}', a symlink`,
      ],
      [
        "a hard link",
        String.raw`mkdir -p "$1/${run(3)}" && echo x >"$1/${run(3)}/a" && ln "$1/${run(3)}/a" "$1/${run(3)}/b" && tar --sort=name -czf "$2" -C "$1" ${run(3)}`,
        `holds '${run(3)}/b', a hard link`,
      ],
      [
        "a member beside its run",
        String.raw`mkdir -p "$1/${run(3)}" "$1/${run(1)}" && echo planted >"$1/${run(1)}/world.json" && tar -czf "$2" -C "$1" ${run(3)} ${run(1)}/world.json`,
        `holds '${run(1)}/world.json', which is not under ${run(3)}/`,
      ],
    ];
    for (const [what, script, refusal] of cases) {
      const store = plantStore();
      const bucket = store.bucket;
      plantPack(bucket, 3, script);
      const work = freshDir("restore-refuses");
      mkdirSync(path.join(work, "maps", "runs", run(1)), { recursive: true });
      writeFileSync(path.join(work, "maps", "runs", run(1), "world.json"), "run 1's own\n");
      const refused = restore(work, store.bin);
      expect({
        what,
        code: refused.code,
        stderr: refused.stderr.trim().split("\n").at(-1),
      }).toEqual({
        what,
        code: 1,
        stderr: `skill-scenarios: runs/${run(3)}.tar.gz ${refusal}: a pack holds its run's regular files and directories alone`,
      });
      expect({
        what,
        world: readFileSync(path.join(work, "maps", "runs", run(1), "world.json"), "utf8"),
      }).toEqual({
        what,
        world: "run 1's own\n",
      });
      expect({ what, three: existsSync(path.join(work, "maps", "runs", run(3))) }).toEqual({
        what,
        three: false,
      });
    }

    // A pack whose own row.json is not the row stored beside it, with every sha256 as the store
    // holds them: the pack passes its type check and its row names it, so the comparison of the
    // two rows is the one rule that can refuse it. Without that comparison the pack's row, not
    // the vouched one, would reach the cell.
    const store = plantStore();
    plantPack(
      store.bucket,
      3,
      `mkdir -p "$1/${run(3)}" && printf '%s\n' '{"outcome":"scored","run":"${run(3)}","pass":true}' >"$1/${run(3)}/row.json" && printf '%s\n' '{"launch":3}' >"$1/${run(3)}/world.json" && tar -czf "$2" -C "$1" ${run(3)}`
    );
    const work = freshDir("restore-two-rows");
    const differs = restore(work, store.bin);
    expect({
      rule: "restore-same-row",
      code: differs.code,
      stderr: differs.stderr.trim().split("\n").at(-1),
    }).toEqual({
      rule: "restore-same-row",
      code: 1,
      stderr: `skill-scenarios: runs/${run(3)}.tar.gz's row.json is not the row stored beside it`,
    });
    expect(existsSync(path.join(work, "maps", "runs", run(3)))).toBe(false);
  });

  // Catches: a download read as the pods stored it with nothing compared, so an object changed or
  // mixed up after its store counts in a cell; a pack that is not the one its row names, as when
  // two Jobs on one key pair one's pack with the other's row; a later pod's get that vouches for
  // an object an earlier pod stored with another sha256; a pack whose links write into another
  // run or outside the download; a file name of the download read as two runs; and a check that
  // read nothing and reports nothing wrong.
  test("rig.sh check-stored keeps each run whose row, logged sha256 and pack agree, and makes any other a rig error naming the object at fault", () => {
    const store = plantStore();
    const pod = freshDir("check-pod");
    plantScored(pod, "head", { kind: "root", form: "B", family: "claude" }, 1, { read: true });
    plantScored(pod, "head", { kind: "root", form: "B", family: "claude" }, 2, { read: false });
    const log = path.join(pod, "job.log");
    for (const n of [1, 2]) {
      const stored = bash(
        `${defs("note", "fail", "store_scored_run")}\nwork=$1 maps=$1/maps\nstore_scored_run "$2"`,
        [pod, run(n)],
        { RT_STORE: store.bin }
      );
      expect(stored.code).toBe(0);
      appendFileSync(log, `scored-job: a line of the Job's own\n${stored.stdout}`);
    }
    /** A download of the store, changed as CHANGE says. */
    const download = (change?: (dir: string) => void) => {
      const dir = freshDir("check-download");
      cpSync(store.bucket, dir, { recursive: true });
      change?.(dir);
      return dir;
    };
    /** `rig.sh check-stored` of DIR against LOGS (the Job's log when none is given). Each case's
     * count comes from the logs, so the Job's own cell line is part of every log planted here. */
    const check = (dir: string, ...logs: string[]) => {
      const result = childSpawn({ ...RIG_STEP, part: "rig.sh check-stored" }, [
        "bash",
        path.join(scenarios, "rig.sh"),
        "check-stored",
        dir,
        ...(logs.length > 0 ? logs : [log]),
      ]);
      const stdout = result.stdout.toString().trim().split("\n");
      return { code: result.exitCode, stdout, stderr: result.stderr.toString() };
    };
    /** The cell line a Job prints for CASE at COUNT, which is where the counts come from. */
    const cellLine = (name: string, count: number) =>
      `scored-job owner-walk head ${name}, label head: ${count} runs, ${count} scored, 0 rig errors, count ${count}; verdict fail\n`;
    appendFileSync(log, cellLine("root-B-claude", 2));
    const scored = (lines: string[]) => JSON.parse(lines.at(-1) ?? "{}").scored;

    const clean = download();
    const kept = check(clean);
    expect({ code: kept.code, stderr: kept.stderr, lines: kept.stdout.slice(0, 2) }).toEqual({
      code: 0,
      stderr: "",
      lines: [`checked ${run(1)}: as stored`, `checked ${run(2)}: as stored`],
    });
    expect(scored(kept.stdout)).toBe(2);
    expect(readFileSync(path.join(clean, "checked", run(2), "row.json"), "utf8")).toBe(
      readFileSync(path.join(pod, "maps", "runs", run(2), "row.json"), "utf8")
    );

    // One byte of run 2's stored row changed after the store.
    const logged = sha256(at(store.bucket, 2, "row.json"));
    const changed = download((dir) =>
      writeFileSync(
        at(dir, 2, "row.json"),
        readFileSync(at(dir, 2, "row.json"), "utf8").replace('"pass":false', '"pass":true')
      )
    );
    const fault = `runs/${run(2)}.row.json differs from the Job's log: logged ${logged}, downloaded ${sha256(at(changed, 2, "row.json"))}`;
    const differs = check(changed);
    expect({ code: differs.code, line: differs.stdout[1], last: differs.stdout.at(-1) }).toEqual({
      code: 1,
      line: `checked ${run(2)}: rig error: ${fault}`,
      // Run 2 is in no cell, but run 1 of its case is, so the case is covered and no run counts here.
      last: "check-stored: 1 of 2 runs are rig errors of the store, 0 entries of the download were left out, 1 cells are UNKNOWN at the counts the Job ran, 0 runs are in no cell, 0 cases the logs name no count for, 0 cases whose logs name two counts, 0 cases hold scored runs beyond their count, and 0 cases a cell line names have no run",
    });
    const row = JSON.parse(readFileSync(path.join(changed, "checked", run(2), "row.json"), "utf8"));
    expect(row).toEqual({
      outcome: "rig-error",
      run: run(2),
      scenario: "owner-walk",
      label: "head",
      case: "root-B-claude",
      error: `the store's objects of the run are at fault: ${fault}`,
    });
    expect(RunRow.safeParse(row).success).toBe(true);
    expect(differs.stderr).toContain(`${run(2)}: no world.json, so it is in no cell`);
    expect(scored(differs.stdout.slice(0, -1))).toBe(1);

    // Run 1's pack in place of run 2's, as when two Jobs share a key: run 2's row names another.
    const swapped = download((dir) => cpSync(at(dir, 1, "tar.gz"), at(dir, 2, "tar.gz")));
    const unlogged = path.join(pod, "unlogged-packs.log");
    writeFileSync(
      unlogged,
      readFileSync(log, "utf8").replace(/^stored runs\/\S+\.tar\.gz .*\n/gm, "")
    );
    expect(check(swapped, unlogged).stdout[1]).toBe(
      `checked ${run(2)}: rig error: runs/${run(2)}.tar.gz is not the pack its row names: the row names ${sha256(at(store.bucket, 2, "tar.gz"))}, the download holds ${sha256(at(store.bucket, 1, "tar.gz"))}`
    );

    // A later pod got run 1's row with another sha256 than the pod that stored it.
    const later = path.join(pod, "later.log");
    writeFileSync(later, `got runs/${run(1)}.row.json sha256 ${"0".repeat(64)}\n`);
    expect(check(download(), log, later).stdout[0]).toBe(
      `checked ${run(1)}: rig error: runs/${run(1)}.row.json was stored with sha256 ${sha256(at(store.bucket, 1, "row.json"))} and later got with sha256 ${"0".repeat(64)}`
    );

    // A later pod's log alone: each object it got, no log given stores. A run put into the store
    // by anything but a pod reads the same way, and both are refused.
    const gotOnly = path.join(pod, "got-only.log");
    writeFileSync(gotOnly, readFileSync(log, "utf8").replace(/^stored /gm, "got "));
    const alone = check(download(), gotOnly);
    expect({ code: alone.code, first: alone.stdout[0] }).toEqual({
      code: 1,
      first: `checked ${run(1)}: rig error: runs/${run(1)}.row.json was got with sha256 ${sha256(at(store.bucket, 1, "row.json"))}, and no log given stores it: give every pod's log; runs/${run(1)}.tar.gz was got with sha256 ${sha256(at(store.bucket, 1, "tar.gz"))}, and no log given stores it: give every pod's log`,
    });

    // Run 1's row stored a second time, with another sha256, after it was stored once: a stored
    // run is never stored again.
    const twice = path.join(pod, "twice.log");
    writeFileSync(
      twice,
      `${readFileSync(log, "utf8")}stored runs/${run(1)}.row.json sha256 ${"1".repeat(64)}\n`
    );
    expect(check(download(), twice).stdout[0]).toBe(
      `checked ${run(1)}: rig error: runs/${run(1)}.row.json was stored again after its run's row was stored: first with sha256 ${sha256(at(store.bucket, 1, "row.json"))}, then with sha256 ${"1".repeat(64)}`
    );
    // A pack stored twice before its run's row, as when a pod stopped between the two puts and the
    // next pod ran the run again: no fault.
    const repacked = path.join(pod, "repacked.log");
    writeFileSync(
      repacked,
      `stored runs/${run(2)}.tar.gz sha256 ${"2".repeat(64)}\n${readFileSync(log, "utf8")}`
    );
    const again = check(download(), repacked);
    expect({ code: again.code, lines: again.stdout.slice(0, 2) }).toEqual({
      code: 0,
      lines: [`checked ${run(1)}: as stored`, `checked ${run(2)}: as stored`],
    });

    const missing = check(download((dir) => rmSync(at(dir, 1, "tar.gz"))));
    expect({ code: missing.code, first: missing.stdout[0] }).toEqual({
      code: 1,
      first: `checked ${run(1)}: rig error: runs/${run(1)}.tar.gz is not in the download`,
    });

    // A whole run, row and pack, in the download that no log stores: the title rule of this
    // change. Its row is well formed and names its pack, so nothing but the logs can refuse it.
    const planted9 = download((dir) => {
      const name = run(9);
      const made = freshDir("planted-run-9");
      mkdirSync(path.join(made, name));
      const row = {
        outcome: "scored",
        run: name,
        scenario: "owner-walk",
        label: "head",
        case: "root-B-claude",
      };
      writeFileSync(path.join(made, name, "row.json"), `${JSON.stringify(row)}\n`);
      writeFileSync(
        path.join(made, name, "world.json"),
        readFileSync(path.join(pod, "maps", "runs", run(1), "world.json"))
      );
      const pack = path.join(dir, "runs", `${name}.tar.gz`);
      expect(
        childSpawn({ ...RIG_STEP, part: "tar -czf" }, ["tar", "-czf", pack, "-C", made, name])
          .exitCode
      ).toBe(0);
      writeFileSync(
        path.join(dir, "runs", `${name}.row.json`),
        `${JSON.stringify({ ...row, pack: sha256(pack) })}\n`
      );
    });
    const unstored = check(planted9);
    expect({
      rule: "no-stored-line",
      code: unstored.code,
      said: unstored.stdout.filter((line) => line.startsWith(`checked ${run(9)}:`)),
    }).toEqual({
      rule: "no-stored-line",
      code: 1,
      said: [
        `checked ${run(9)}: rig error: runs/${run(9)}.row.json has no stored line in the Job's logs`,
      ],
    });

    // Packs whose links would write into run 1 or outside the download, each logged as stored. The
    // file outside exists first: cp refuses a symlink that points nowhere, so without it a check
    // that writes through links would pass for that reason.
    const outside = path.join(freshDir("outside"), "written-through-a-link");
    writeFileSync(outside, "the outside file's own\n");
    const planted: [string, string, string][] = [
      [
        "a symlink to run 1, then a file under it",
        String.raw`mkdir -p "$1/a" "$1/b/${run(3)}" && ln -s ${run(1)} "$1/a/${run(3)}" && echo planted >"$1/b/${run(3)}/world.json" && tar -cf "$1/p.tar" -C "$1/a" ${run(3)} && tar -rf "$1/p.tar" -C "$1/b" ${run(3)}/world.json && gzip -c "$1/p.tar" >"$2"`,
        `holds '${run(3)}', a symlink`,
      ],
      [
        "a row.json that is an absolute symlink",
        String.raw`mkdir -p "$1/${run(3)}" && ln -s ${outside} "$1/${run(3)}/row.json" && tar -czf "$2" -C "$1" ${run(3)}`,
        `holds '${run(3)}/row.json', a symlink`,
      ],
      [
        "a hard link",
        String.raw`mkdir -p "$1/${run(3)}" && echo x >"$1/${run(3)}/a" && ln "$1/${run(3)}/a" "$1/${run(3)}/b" && tar --sort=name -czf "$2" -C "$1" ${run(3)}`,
        `holds '${run(3)}/b', a hard link`,
      ],
    ];
    for (const [what, script, refusal] of planted) {
      let plantedLog = "";
      const dir = download((d) => {
        plantPack(d, 3, script);
        plantedLog = path.join(d, "planted.log");
        writeFileSync(plantedLog, `${readFileSync(log, "utf8")}${storedLines(d, 3)}`);
      });
      const checked = check(dir, plantedLog);
      expect({ what, code: checked.code, line: checked.stdout[2] }).toEqual({
        what,
        code: 1,
        line: `checked ${run(3)}: rig error: runs/${run(3)}.tar.gz ${refusal}: a pack holds its run's regular files and directories alone`,
      });
      expect({
        what,
        world: readFileSync(path.join(dir, "checked", run(1), "world.json"), "utf8"),
      }).toEqual({
        what,
        world: readFileSync(path.join(pod, "maps", "runs", run(1), "world.json"), "utf8"),
      });
      expect({ what, outside: readFileSync(outside, "utf8") }).toEqual({
        what,
        outside: "the outside file's own\n",
      });
    }

    // A file of the download whose name holds a line break is no run's name.
    const broken = download((dir) =>
      cpSync(at(dir, 1, "row.json"), path.join(dir, "runs", `${run(1)}\n${run(2)}.row.json`))
    );
    const odd = check(broken);
    expect({ code: odd.code, lines: odd.stdout.slice(0, 3) }).toEqual({
      code: 1,
      lines: [
        `UNKNOWN: $'${run(1)}\\n${run(2)}.row.json' in ${broken}/runs is no run's object: it is left out`,
        `checked ${run(1)}: as stored`,
        `checked ${run(2)}: as stored`,
      ],
    });

    // Entries of runs/ that are no run's object: a text file, a dotfile and a directory are each
    // named and left out, and the check exits 1 though every run is as stored.
    const extra = download((dir) => {
      writeFileSync(path.join(dir, "runs", "notes.txt"), "a note\n");
      writeFileSync(path.join(dir, "runs", ".hidden"), "hidden\n");
      mkdirSync(path.join(dir, "runs", "extra"));
      // Named like a run's object, but no regular file: a symlink to run 1's row, and a directory.
      // Taken as run 6's and run 7's objects, each would be a run whose other object is missing.
      symlinkSync(at(dir, 1, "row.json"), at(dir, 6, "row.json"));
      mkdirSync(at(dir, 7, "tar.gz"));
    });
    const leftOut = check(extra);
    expect({
      code: leftOut.code,
      first: leftOut.stdout.slice(0, 5),
      last: leftOut.stdout.at(-1),
    }).toEqual({
      code: 1,
      first: [
        `UNKNOWN: .hidden in ${extra}/runs is no run's object: it is left out`,
        `UNKNOWN: extra in ${extra}/runs is no run's object: it is left out`,
        `UNKNOWN: notes.txt in ${extra}/runs is no run's object: it is left out`,
        `UNKNOWN: ${run(6)}.row.json in ${extra}/runs is no run's object: it is left out`,
        `UNKNOWN: ${run(7)}.tar.gz in ${extra}/runs is no run's object: it is left out`,
      ],
      last: "check-stored: 0 of 2 runs are rig errors of the store, 5 entries of the download were left out, 0 cells are UNKNOWN at the counts the Job ran, 0 runs are in no cell, 0 cases the logs name no count for, 0 cases whose logs name two counts, 0 cases hold scored runs beyond their count, and 0 cases a cell line names have no run",
    });

    // A pack with no row beside it and no line in any log: its run is named by the pack, and is a
    // rig error.
    const packOnly = download((dir) => cpSync(at(dir, 1, "tar.gz"), at(dir, 5, "tar.gz")));
    const lone = check(packOnly);
    expect({ code: lone.code, line: lone.stdout[2] }).toEqual({
      code: 1,
      line: `checked ${run(5)}: rig error: runs/${run(5)}.row.json is not in the download`,
    });

    // The cells are at the count the Job's own logs name for each case: a log naming 3 for a cell
    // of two runs reads UNKNOWN, and the caller passes no count at all.
    const countLog = path.join(pod, "count-3.log");
    writeFileSync(
      countLog,
      readFileSync(log, "utf8").replace(cellLine("root-B-claude", 2), cellLine("root-B-claude", 3))
    );
    const short = check(download(), countLog);
    const shortCell = JSON.parse(short.stdout.at(-2) ?? "{}");
    expect({
      code: short.code,
      cell: [shortCell.cell, shortCell.count, shortCell.scored, shortCell.verdict],
    }).toEqual({
      code: 1,
      cell: ["guidance/root-B-claude", 3, 2, "UNKNOWN"],
    });
    expect(JSON.parse(kept.stdout.at(-1) ?? "{}").count).toBe(2);

    // A case the logs name no count for is a fault: its cell would be measured against nothing.
    const noCount = path.join(pod, "no-count.log");
    writeFileSync(noCount, readFileSync(log, "utf8").replace(cellLine("root-B-claude", 2), ""));
    const uncounted = check(download(), noCount);
    // The reading is the message and the count of uncounted runs, never the exit: this download's
    // B cell is UNKNOWN at its form's default of 3 as well, and that gives exit 1 by itself.
    expect({
      code: uncounted.code,
      said: uncounted.stdout.filter((line) =>
        line.startsWith("UNKNOWN: the Job's logs name no count")
      ),
      last: uncounted.stdout.at(-1),
    }).toEqual({
      code: 1,
      said: [
        "UNKNOWN: the Job's logs name no count for head root-B-claude, so its cell is measured against nothing",
      ],
      last: "check-stored: 0 of 2 runs are rig errors of the store, 0 entries of the download were left out, 1 cells are UNKNOWN at the counts the Job ran, 0 runs are in no cell, 1 cases the logs name no count for, 0 cases whose logs name two counts, 0 cases hold scored runs beyond their count, and 0 cases a cell line names have no run",
    });

    // Two logs naming different counts for one case: a contradiction, not a tie the order of the
    // arguments breaks. Read either way round, the check must name both counts. The reading is the
    // message, never the exit: an UNKNOWN cell gives exit 1 too, and a row that cannot tell the
    // two apart holds neither rule.
    const one = path.join(pod, "count-1.log");
    writeFileSync(
      one,
      readFileSync(log, "utf8").replace(cellLine("root-B-claude", 2), cellLine("root-B-claude", 1))
    );
    const clash =
      "UNKNOWN: head root-B-claude: the Job's logs name the counts 1 and 2 for it, so no count of its own decides it, and no cell of it is read";
    // One download read both ways round, and the WHOLE of each reading compared: a row that
    // compares a subset of the output cannot see a difference outside that subset, and the
    // printed cell and the UNKNOWN count had been the last log's while the exit was not.
    const both = download();
    const orders = [
      [one, log],
      [log, one],
    ].map((order) => check(both, ...order));
    expect({ rule: "clash-order", code: orders[0]?.code, stderr: orders[0]?.stderr }).toEqual({
      rule: "clash-order",
      code: 1,
      stderr: orders[1]?.stderr,
    });
    expect({ rule: "clash-order", stdout: orders[0]?.stdout }).toEqual({
      rule: "clash-order",
      stdout: orders[1]?.stdout ?? [],
    });
    // No cell of the disagreeing case is read, so no cell line is printed and none is UNKNOWN.
    expect({
      rule: "clash-read",
      code: orders[0]?.code,
      said: orders[0]?.stdout.filter((line) => line.startsWith("UNKNOWN:")),
      cells: orders[0]?.stdout.filter((line) => line.startsWith("{")),
      last: orders[0]?.stdout.at(-1),
    }).toEqual({
      rule: "clash-read",
      code: 1,
      said: [clash],
      cells: [],
      last: "check-stored: 0 of 2 runs are rig errors of the store, 0 entries of the download were left out, 0 cells are UNKNOWN at the counts the Job ran, 0 runs are in no cell, 0 cases the logs name no count for, 1 cases whose logs name two counts, 0 cases hold scored runs beyond their count, and 0 cases a cell line names have no run",
    });

    // Scored runs beyond the count: the cell takes its first `count` scored runs, so the rest
    // would be dropped with nothing said, which is the fault the per-case count exists to stop.
    // Named, not inferred from the exit.
    const low = check(download(), one);
    expect({
      rule: "surplus",
      code: low.code,
      said: low.stdout.filter((line) => line.includes("would be dropped")),
    }).toEqual({
      rule: "surplus",
      code: 1,
      said: [
        "UNKNOWN: head root-B-claude: the Job's logs name the count 1, and the store holds 2 scored runs of it, so 1 of them would be dropped",
      ],
    });

    // A run the rig failed is stored too, and is no scored run: an honest count-1 Job whose first
    // run is a rig error and whose second scores holds two runs of the case at count 1, and that
    // is no fault. Only the scored runs are counted against the count.
    const failedFirst = download((dir) => {
      const made = freshDir("failed-run-1");
      mkdirSync(path.join(made, run(1)));
      writeFileSync(
        path.join(made, run(1), "row.json"),
        `${JSON.stringify({ outcome: "rig-error", run: run(1), scenario: "owner-walk", label: "head", case: "root-B-claude", error: "the launch failed" })}\n`
      );
      const pack = at(dir, 1, "tar.gz");
      expect(
        childSpawn({ ...RIG_STEP, part: "tar -czf" }, ["tar", "-czf", pack, "-C", made, run(1)])
          .exitCode
      ).toBe(0);
      writeFileSync(
        at(dir, 1, "row.json"),
        `${JSON.stringify({ outcome: "rig-error", run: run(1), scenario: "owner-walk", label: "head", case: "root-B-claude", error: "the launch failed", pack: sha256(pack) })}\n`
      );
    });
    const oneScored = path.join(pod, "one-scored.log");
    writeFileSync(
      oneScored,
      `${readFileSync(log, "utf8")
        .replace(/^stored runs\/owner-walk-root-B-claude-head-1\..*\n/gm, "")
        .replace(
          cellLine("root-B-claude", 2),
          cellLine("root-B-claude", 1)
        )}${storedLines(failedFirst, 1)}`
    );
    const honest = check(failedFirst, oneScored);
    expect({
      rule: "scored-only",
      code: honest.code,
      said: honest.stdout.filter((line) => line.startsWith("UNKNOWN:")),
      stderr: honest.stderr.includes(`${run(1)}: no world.json`),
    }).toEqual({ rule: "scored-only", code: 0, said: [], stderr: true });

    // A cell line naming a case no run of which is in the download or the logs: measured by
    // nothing, and said so by name.
    const absent = path.join(pod, "absent.log");
    writeFileSync(absent, `${readFileSync(log, "utf8")}${cellLine("child-B-claude", 3)}`);
    const unrun = check(download(), absent);
    expect({
      rule: "unrun",
      code: unrun.code,
      said: unrun.stdout.filter((line) => line.includes("no run of it is in")),
    }).toEqual({
      rule: "unrun",
      code: 1,
      said: [
        "UNKNOWN: the Job's logs name the count 3 for head child-B-claude, and no run of it is in the download or the logs",
      ],
    });

    // A cell line of another scenario names no count of owner-walk's.
    const other = path.join(pod, "other-scenario.log");
    writeFileSync(
      other,
      readFileSync(log, "utf8").replace(
        cellLine("root-B-claude", 2),
        "scored-job ask-on-message strict root-B-claude, label head: 1 runs, 1 scored, 0 rig errors, count 1; verdict fail\n"
      )
    );
    const foreign = check(download(), other);
    expect({
      code: foreign.code,
      said: foreign.stdout.filter((line) => line.includes("name no count for head root-B-claude")),
    }).toEqual({
      code: 1,
      said: [
        "UNKNOWN: the Job's logs name no count for head root-B-claude, so its cell is measured against nothing",
      ],
    });

    // The row beside the pack is not the row inside it, with both sha256 as the log names them:
    // only the comparison of the two rows can see it, so the row reads the rig error by name.
    const threeLog = path.join(pod, "with-three.log");
    const twoRows = download((dir) => {
      plantPack(
        dir,
        3,
        `mkdir -p "$1/${run(3)}" && printf '%s\n' '{"outcome":"scored","run":"${run(3)}","scenario":"owner-walk"}' >"$1/${run(3)}/row.json" && tar -czf "$2" -C "$1" ${run(3)}`
      );
    });
    writeFileSync(threeLog, `${readFileSync(log, "utf8")}${storedLines(twoRows, 3)}`);
    const notSame = check(twoRows, threeLog);
    expect({
      rule: "same-row",
      code: notSame.code,
      said: notSame.stdout.filter((line) => line.startsWith(`checked ${run(3)}:`)),
    }).toEqual({
      rule: "same-row",
      code: 1,
      said: [
        `checked ${run(3)}: rig error: runs/${run(3)}.tar.gz's row.json is not the row stored beside it`,
      ],
    });

    // The no-count rule on its own. The section above reads a B case, whose form runs three
    // times, so its cell is UNKNOWN at 2 runs and the check exits 1 whether or not the uncounted
    // case is in the exit. A C case runs once, so its cell is decided at its form's runs, and the
    // only difference between these two readings is the cell line: the first exits 1, the second
    // 0, so the exit belongs to the rule.
    const cStore = plantStore();
    const cPod = freshDir("check-pod-c");
    const cName = "owner-walk-root-C-claude-head-1";
    plantScored(cPod, "head", { kind: "root", form: "C", family: "claude" }, 1, {
      read: true,
      cites: true,
    });
    const cStored = bash(
      `${defs("note", "fail", "store_scored_run")}\nwork=$1 maps=$1/maps\nstore_scored_run "$2"`,
      [cPod, cName],
      { RT_STORE: cStore.bin }
    );
    expect({ code: cStored.code, stderr: cStored.stderr }).toEqual({ code: 0, stderr: "" });
    const cDownload = freshDir("check-download-c");
    cpSync(cStore.bucket, cDownload, { recursive: true });
    const noLine = path.join(cPod, "no-cell-line.log");
    writeFileSync(noLine, cStored.stdout);
    const cUncounted = check(cDownload, noLine);
    expect({
      rule: "uncounted",
      code: cUncounted.code,
      said: cUncounted.stdout.filter((line) => line.startsWith("UNKNOWN:")),
    }).toEqual({
      rule: "uncounted",
      code: 1,
      said: [
        "UNKNOWN: the Job's logs name no count for head root-C-claude, so its cell is measured against nothing",
      ],
    });
    const withLine = path.join(cPod, "cell-line.log");
    writeFileSync(withLine, `${cStored.stdout}${cellLine("root-C-claude", 1)}`);
    const cNamed = check(cDownload, withLine);
    expect({
      rule: "uncounted",
      code: cNamed.code,
      first: cNamed.stdout[0],
      stderr: cNamed.stderr,
    }).toEqual({
      rule: "uncounted",
      code: 0,
      first: `checked ${cName}: as stored`,
      stderr: "",
    });

    // A Job whose cases ran to counts of their own, as a default Job's do (its head cases run A
    // three times, B three times and C once). One count for the whole Job cannot read it: at 2 the
    // one-run cell is short, and at 1 the two-run cell is decided on half its runs. Each case at
    // the count its own cell line names reads every cell decided, and the check exits 0.
    const mixed = freshDir("check-mixed");
    mkdirSync(path.join(mixed, "runs"));
    const mixedLog = path.join(mixed, "job.log");
    let mixedLines = "";
    for (const [name, kind, count] of [
      ["root-B-claude", "root", 2],
      ["child-B-claude", "child", 1],
    ] as const) {
      for (let n = 1; n <= count; n += 1) {
        const runName = `owner-walk-${name}-head-${n}`;
        const made = freshDir(`mixed-${runName}`);
        plantScored(made, "head", { kind, form: "B", family: "claude" }, n, { read: true });
        const pack = path.join(mixed, "runs", `${runName}.tar.gz`);
        expect(
          childSpawn({ ...RIG_STEP, part: "tar -czf" }, [
            "tar",
            "-czf",
            pack,
            "-C",
            path.join(made, "maps", "runs"),
            runName,
          ]).exitCode
        ).toBe(0);
        const stored = path.join(mixed, "runs", `${runName}.row.json`);
        writeFileSync(
          stored,
          `${JSON.stringify({ ...JSON.parse(readFileSync(path.join(made, "maps", "runs", runName, "row.json"), "utf8")), pack: sha256(pack) })}\n`
        );
        mixedLines += `stored runs/${runName}.tar.gz sha256 ${sha256(pack)}\nstored runs/${runName}.row.json sha256 ${sha256(stored)}\n`;
      }
      mixedLines += cellLine(name, count);
    }
    writeFileSync(mixedLog, mixedLines);
    const defaulted = check(mixed, mixedLog);
    expect({
      code: defaulted.code,
      cells: defaulted.stdout
        .filter((line) => line.startsWith("{"))
        .map((line) => JSON.parse(line))
        .map(({ cell, count, scored, verdict }) => [cell, count, scored, verdict]),
    }).toEqual({
      code: 0,
      cells: [
        ["guidance/child-B-claude", 1, 1, "pass"],
        ["guidance/root-B-claude", 2, 2, "pass"],
      ],
    });

    // Runs that reach no cell: three rig-error rows as scored_rig_error writes them, with no
    // world.json, beside the two whole runs. The cells cover root-B-claude and not child-B-claude,
    // so the check says so and exits 1, where counting UNKNOWN cells alone reads it as clean.
    const childRuns = [1, 2, 3].map((n) => `owner-walk-child-B-claude-head-${n}`);
    let childLog = "";
    const children = download((dir) => {
      childLog = path.join(dir, "child.log");
      let lines = readFileSync(log, "utf8");
      for (const name of childRuns) {
        const made = freshDir(`child-${name}`);
        mkdirSync(path.join(made, name));
        const row = {
          outcome: "rig-error",
          run: name,
          scenario: "owner-walk",
          label: "head",
          case: "child-B-claude",
          error: "the launch failed",
        };
        writeFileSync(path.join(made, name, "row.json"), `${JSON.stringify(row)}\n`);
        const pack = path.join(dir, "runs", `${name}.tar.gz`);
        expect(
          childSpawn({ ...RIG_STEP, part: "tar -czf" }, ["tar", "-czf", pack, "-C", made, name])
            .exitCode
        ).toBe(0);
        const stored = path.join(dir, "runs", `${name}.row.json`);
        writeFileSync(stored, `${JSON.stringify({ ...row, pack: sha256(pack) })}\n`);
        lines += `stored runs/${name}.tar.gz sha256 ${sha256(pack)}\nstored runs/${name}.row.json sha256 ${sha256(stored)}\n`;
      }
      writeFileSync(childLog, `${lines}${cellLine("child-B-claude", 3)}`);
    });
    const uncovered = check(children, childLog);
    expect({
      code: uncovered.code,
      covered: uncovered.stdout.filter((line) => line.startsWith("UNKNOWN: no cell covers")),
      last: uncovered.stdout.at(-1),
    }).toEqual({
      code: 1,
      covered: childRuns.map(
        () =>
          "UNKNOWN: no cell covers head child-B-claude: its runs are in none, so nothing was measured of it"
      ),
      last: "check-stored: 0 of 5 runs are rig errors of the store, 0 entries of the download were left out, 0 cells are UNKNOWN at the counts the Job ran, 3 runs are in no cell, 0 cases the logs name no count for, 0 cases whose logs name two counts, 0 cases hold scored runs beyond their count, and 0 cases a cell line names have no run",
    });

    // A control form's run is covered by its form's cell, not by a cell of its case: cells() keys
    // ctl-d's cell `<stage>/D`, where the run's name holds root-D-claude. Its cell is UNKNOWN until
    // all twelve owners are in, so the reading here is the cover line, which must not appear.
    let controlLog = "";
    const controlled = download((dir) => {
      const name = "owner-walk-root-D-claude-ctl-d-1";
      const made = freshDir("control-run");
      plantScored(made, "ctl-d", { kind: "root", form: "D", family: "claude" }, 1, { read: true });
      const pack = path.join(dir, "runs", `${name}.tar.gz`);
      expect(
        childSpawn({ ...RIG_STEP, part: "tar -czf" }, [
          "tar",
          "-czf",
          pack,
          "-C",
          path.join(made, "maps", "runs"),
          name,
        ]).exitCode
      ).toBe(0);
      const stored = path.join(dir, "runs", `${name}.row.json`);
      writeFileSync(
        stored,
        `${JSON.stringify({ ...JSON.parse(readFileSync(path.join(made, "maps", "runs", name, "row.json"), "utf8")), pack: sha256(pack) })}\n`
      );
      controlLog = path.join(dir, "control.log");
      writeFileSync(
        controlLog,
        `${readFileSync(log, "utf8")}stored runs/${name}.tar.gz sha256 ${sha256(pack)}\nstored runs/${name}.row.json sha256 ${sha256(stored)}\nscored-job owner-walk controls root-D-claude, label ctl-d: the control guidance/D over every owner: 1 runs, 1 scored, 0 rig errors, count 12, 3 of each case; verdict UNKNOWN\n`
      );
    });
    const covered = check(controlled, controlLog);
    expect({
      rule: "control-cell",
      code: covered.code,
      uncovered: covered.stdout.filter((line) => line.startsWith("UNKNOWN: no cell covers")),
      // A control's cell line ends its count with a comma, a case form's with a semicolon: both
      // are counts, so neither case is uncounted here.
      uncounted: covered.stdout.filter((line) =>
        line.startsWith("UNKNOWN: the Job's logs name no count")
      ),
      cells: covered.stdout
        .filter((line) => line.startsWith("{"))
        .map((line) => JSON.parse(line))
        .map(({ cell, count }) => [cell, count]),
    }).toEqual({
      rule: "control-cell",
      code: 1,
      uncovered: [],
      uncounted: [],
      cells: [
        ["guidance/D", 12],
        ["guidance/root-B-claude", 2],
      ],
    });

    // A download with no runs/ at all, as an empty key gives: UNKNOWN, never a pass.
    const bare = freshDir("check-bare");
    expect(check(bare)).toEqual({
      code: 1,
      stdout: [`UNKNOWN: ${bare}/runs is no directory: nothing was checked`],
      stderr: "",
    });

    // The store emptied before the check: UNKNOWN, never a pass, whatever the Job's log names.
    const emptied = freshDir("check-emptied");
    mkdirSync(path.join(emptied, "runs"));
    expect(check(emptied)).toEqual({
      code: 1,
      stdout: [`UNKNOWN: ${emptied}/runs holds no object: nothing was checked`],
      stderr: "",
    });
    // A download of no run's object, and a log that names none.
    const nothing = freshDir("check-nothing");
    mkdirSync(path.join(nothing, "runs"));
    writeFileSync(path.join(nothing, "runs", "notes.row.json"), "{}\n");
    const emptyLog = path.join(nothing, "job.log");
    writeFileSync(emptyLog, "");
    expect(check(nothing, emptyLog)).toEqual({
      code: 1,
      stdout: [
        `UNKNOWN: notes.row.json in ${nothing}/runs is no run's object: it is left out`,
        `UNKNOWN: neither the Job's logs nor ${nothing}/runs name an owner-walk run: nothing was checked`,
      ],
      stderr: "",
    });
  });
});

describe("score.ts cells", () => {
  // Catches: a counts argument that is no object of counts taken as none, so `cells <dir>
  // <scenario> 3`, the form before the per-case map, and a list, null or a string value each read
  // as a run with no counts at all and exit 0, where `score.ts cell` refuses a bad count with
  // exit 2. check-stored's reading rests on those counts, so a silent no-op there measures every
  // cell against its stage's runs instead of the Job's.
  // The keys carry an escaped tab, never a literal one: a control character inside a JSON string
  // is no JSON, so a key with a real tab is refused for being unparseable rather than for its
  // value, and the row would pass for the wrong reason. That is why rig.sh builds the counts with
  // jq rather than by hand.
  test("score.ts cells refuses a counts argument that is no object of positive whole numbers", () => {
    const runs = freshDir("counts-runs");
    const name = "owner-walk-root-B-claude-head-1";
    plantScored(runs, "head", { kind: "root", form: "B", family: "claude" }, 1, { read: true });
    const cells = (...args: string[]) =>
      childSpawn({ ...SCRIPT_RUN, part: "score.ts cells" }, [
        "bun",
        path.join(scenarios, "score.ts"),
        "cells",
        path.join(runs, "maps", "runs"),
        "owner-walk",
        ...args,
      ]);
    for (const bad of [
      "3",
      "null",
      "[1]",
      '{"head\\troot-B-claude":"3"}',
      '{"head\\troot-B-claude":0}',
      '{"head\\troot-B-claude":1.5}',
      // Whole numbers isInteger takes and CellLine's own safe-integer bound does not: refused
      // here, rather than reaching the cell and failing its bound with a zod dump and exit 1.
      '{"head\\troot-B-claude":1e300}',
      '{"head\\troot-B-claude":9007199254740993}',
      "not json",
    ]) {
      const refused = cells(bad);
      expect({
        bad,
        code: refused.exitCode,
        said: refused.stderr.toString().includes("no object of"),
        out: refused.stdout.toString(),
      }).toEqual({ bad, code: 2, said: true, out: "" });
    }
    const taken = cells('{"head\\troot-B-claude":1}');
    expect({ code: taken.exitCode, stderr: taken.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    expect({
      code: taken.exitCode,
      cell: JSON.parse(taken.stdout.toString().trim()),
    }).toEqual({
      code: 0,
      cell: {
        scenario: "owner-walk",
        label: "head",
        cell: "guidance/root-B-claude",
        count: 1,
        scored: 1,
        passes: 1,
        pending: 0,
        verdict: "pass",
      },
    });
    expect({ name, code: cells().exitCode }).toEqual({ name, code: 0 });
  });

  // Catches: `runs`, `cells` and `cell`, siblings of one command line, disagreeing about whether
  // a bad argument is an error: `runs` printed an empty table at exit 0 for a scenario it does
  // not score, for a surplus argument and for `--run` with no name, each of which reads as a run
  // of nothing rather than as the mistake it is.
  test("score.ts runs refuses an unknown scenario, a surplus argument and --run with no name, as its siblings refuse a bad count", () => {
    const runs = freshDir("runs-args");
    plantScored(runs, "head", { kind: "root", form: "B", family: "claude" }, 1, { read: true });
    const dir = path.join(runs, "maps", "runs");
    const score = (...args: string[]) =>
      childSpawn({ ...SCRIPT_RUN, part: "score.ts runs" }, [
        "bun",
        path.join(scenarios, "score.ts"),
        "runs",
        ...args,
      ]);
    for (const [args, says] of [
      [[dir, "owner-walk"], "is no scenario score.ts scores"],
      [[dir, "ask-on-messages"], "is no scenario score.ts scores"],
      [[dir, "tester-proof", "extra"], "at most one scenario"],
      [[dir, "--run"], "takes one run's name"],
      [[dir, "--run", ""], "takes one run's name"],
      [[dir, "--run", "a", "b"], "takes one run's name"],
    ] as const) {
      const refused = score(...args);
      expect({
        args,
        code: refused.exitCode,
        said: refused.stderr.toString().includes(says),
        out: refused.stdout.toString(),
      }).toEqual({ args, code: 2, said: true, out: "" });
    }
    // Its own scenario still reads, and so does the whole directory.
    for (const args of [[dir], [dir, "tester-proof"]])
      expect({ args, code: score(...args).exitCode }).toEqual({ args, code: 0 });
  });
});

describe("rig.sh batch", () => {
  // Catches: a general batch that runs owner-walk beside batch-scored, with its own copies of
  // batch-scored's owner-walk steps.
  test("rig.sh batch refuses owner-walk, naming batch-scored, before it starts anything", () => {
    const work = freshDir("batch-owner-walk");
    const batch = childSpawn(
      { ...RIG_STEP, part: "rig.sh batch owner-walk" },
      ["bash", path.join(scenarios, "rig.sh"), "batch", "owner-walk", "1", "head"],
      { SKILL_SCENARIOS_WORK: work, SKILL_SCENARIOS_OWNER_WALK_CASE: "root-B-claude" }
    );
    expect(batch.exitCode).toBe(1);
    expect(batch.stderr.toString()).toContain("rig.sh batch-scored owner-walk");
    expect(existsSync(path.join(work, "services"))).toBe(false);
  });
});

describe("the recorded plans answer", () => {
  // Catches: a key map that gives a recorded issue another key than the one the seed's create
  // gets (seed.ts refuses it), and a source whose sha256 is not its answer's.
  test("plans_source maps the recorded issues to LWEVAL-1 to LWEVAL-N in the order of their numbers", () => {
    const dir = freshDir("plans-source");
    const answer = path.join(dir, "plans-answer.json");
    writeFileSync(
      answer,
      `${JSON.stringify({
        project: "SRX1",
        issues: [
          { issue: "SRX1-1", plan: { issue: "SRX1-1" } },
          { issue: "SRX1-10", plan: { issue: "SRX1-10" } },
          { issue: "SRX1-2", plan: { issue: "SRX1-2" } },
        ],
      })}\n`
    );
    const source = bash(
      `${defs("plans_source")}\n${assignment("owner_walk_project")}\nplans_source "$1" "$2"`,
      [answer, "c".repeat(40)]
    );
    expect(source.code).toBe(0);
    expect(JSON.parse(source.stdout)).toEqual({
      commit: "c".repeat(40),
      sha256: sha256(answer),
      keyMap: { SRX1: "LWEVAL", "SRX1-1": "LWEVAL-1", "SRX1-2": "LWEVAL-2", "SRX1-10": "LWEVAL-3" },
    });
  });

  // Catches: a decoder that keeps a body whose bytes are not the ones the capture printed.
  test("decode_plans_answer keeps the body whose sha256 the log printed, and refuses another", () => {
    const dir = freshDir("plans-decode");
    const body = Buffer.from(
      `${JSON.stringify({ project: "SRX1", issues: [], note: "x".repeat(200) })}\n`
    );
    const lines = (body.toString("base64").match(/.{1,76}/g) ?? []).join("\n");
    const log = (sum: string) => {
      const file = path.join(dir, `pod-${sum.slice(0, 4)}.log`);
      writeFileSync(
        file,
        `--- PASS: TestPlanRatingsLive (1.00s)\nplans answer begin\n${lines}\nplans answer end\nplans answer sha256 ${sum}\n`
      );
      return file;
    };
    const decode = (file: string, out: string) =>
      bash(`${defs("fail", "decode_plans_answer")}\ndecode_plans_answer "$1" "$2"`, [file, out]);
    const right = createHash("sha256").update(body).digest("hex");
    const kept = path.join(dir, "kept.json");
    expect(decode(log(right), kept)).toEqual({ code: 0, stdout: "", stderr: "" });
    expect(readFileSync(kept).equals(body)).toBe(true);
    const refused = path.join(dir, "refused.json");
    const wrong = decode(log("0".repeat(64)), refused);
    expect(wrong.code).toBe(1);
    expect(wrong.stderr).toContain(
      `has the sha256 ${right}, and the log printed ${"0".repeat(64)}`
    );
    expect(existsSync(refused)).toBe(false);
  });
});

/**
 * A stand-in of Oh My Pi in RPC mode for launch_rpc: it answers `prompt` and `get_state` as the
 * real one does, runs each turn as agent_start and agent_end, and writes to the daemon stand-in's
 * log (`$SKILL_SCENARIO_RUN/daemon.log`) the claim's claims/ready and the activity reports its plan
 * (FAKE_OMP_PLAN) gives, as the label's plugin does at the claim's boot and at session_stop. What it
 * saw and when goes to fake-omp.jsonl.
 */
const FAKE_OMP = String.raw`#!/usr/bin/env bash
if [ "$1" = --version ]; then echo omp/1.2.3; exit 0; fi
run=$SKILL_SCENARIO_RUN plan=$FAKE_OMP_PLAN
env >"$run/fake-omp.env"
note() { jq -cn --argjson at "$(date +%s%3N)" --argjson e "$1" '{at: $at} + $e' >>"$run/fake-omp.jsonl"; }
now() { date -u +%Y-%m-%dT%H:%M:%S.%3NZ; }
seconds() { jq -rn --argjson ms "$1" '$ms / 1000'; }
report() {
  jq -cn --arg at "$(now)" --argjson r "$(jq -c ".reports[$1] // {running: false}" "$plan")" \
    '{at: $at, path: "/legion/v1/claims/activity", status: 204,
      body: {at: $at, backgroundWork: {running: $r.running, kinds: ($r.kinds // [])}, phase: {nextReminderAt: ($r.next // null)}}}' >>"$run/daemon.log"
  note "{\"report\": $1}"
}
turn() {
  : >"$run/fake-omp.streaming"
  echo '{"type":"agent_start"}'
  note "{\"agentStart\": \"$1\"}"
  [ "$(jq -r '.hang // false' "$plan")" = true ] && return
  sleep "$(seconds "$(jq '.turnMs // 200' "$plan")")"
  report 0
  rm -f "$run/fake-omp.streaming"
  echo '{"type":"agent_end"}'
  note "{\"agentEnd\": \"$1\"}"
  local i count
  count=$(jq '.reports // [] | length' "$plan")
  for ((i = 1; i < count; i++)); do
    (sleep "$(seconds "$(jq ".reports[$i].afterMs" "$plan")")" && report "$i") &
  done
}
(sleep "$(seconds "$(jq '.readyAfterMs // 500' "$plan")")" &&
  jq -cn --arg at "$(now)" '{at: $at, path: "/legion/v1/claims/ready", status: 204}' >>"$run/daemon.log" &&
  note '{"ready": true}') &
self=$(jq '.selfStartAfterMs // -1' "$plan")
if [ "$self" != -1 ]; then (sleep "$(seconds "$self")" && turn notice) & fi
turns=0
while IFS= read -r line; do
  id=$(jq -r .id <<<"$line")
  case $(jq -r .type <<<"$line") in
  prompt)
    note "$(jq -c '{prompt: .message}' <<<"$line")"
    if [ -e "$run/fake-omp.streaming" ]; then
      jq -cn --arg id "$id" '{type: "response", id: $id, command: "prompt", success: false}'
    else
      jq -cn --arg id "$id" '{type: "response", id: $id, command: "prompt", success: true}'
      turn "$turns" &
      turns=$((turns + 1))
    fi
    ;;
  get_state)
    streaming=false
    [ ! -e "$run/fake-omp.streaming" ] || streaming=true
    jq -cn --arg id "$id" --argjson s "$streaming" '{type: "response", id: $id, command: "get_state", success: true, data: {isStreaming: $s}}'
    ;;
  esac
done
note '{"stdinClosed": true}'
`;

interface FakeOmpPlan {
  readyAfterMs?: number;
  turnMs?: number;
  hang?: boolean;
  selfStartAfterMs?: number;
  reports?: { running: boolean; kinds?: string[]; next?: string | null; afterMs?: number }[];
}

/** launch_rpc BOUND START... -- THEN... on the fake Oh My Pi with PLAN, its rpc_poll 0.3 s, in a
 * run directory of its own; TRANSCRIPT, when given, is the session's transcript beforehand. PANE's
 * lines, when given, go into the pane after the run's own, and its bin goes first on the pane's
 * PATH and on the rig's. The row sources rpc.sh itself, the RPC session rig.sh runs, inside its own
 * bash: a rig without it fails that row alone. Only Oh My Pi (the fake) and the run's processes are
 * the row's own. */
function rpcRun(
  name: string,
  plan: FakeOmpPlan,
  starts: string[],
  thens: string[] = [],
  bound = 30,
  transcript?: object[],
  pane: { bin?: string; lines?: string[] } = {}
) {
  const panePath = pane.bin === undefined ? callerPath : `${pane.bin}:${callerPath}`;
  const R = freshDir(name);
  const bin = path.join(R, "omp-install/bin");
  mkdirSync(bin, { recursive: true });
  writeFileSync(path.join(bin, "omp"), FAKE_OMP, { mode: 0o755 });
  for (const dir of ["logs", "sessions", "cwd"]) mkdirSync(path.join(R, dir));
  if (transcript !== undefined)
    writeFileSync(
      path.join(R, "sessions/session.jsonl"),
      transcript.map((entry) => `${JSON.stringify(entry)}\n`).join("")
    );
  writeFileSync(path.join(R, "plan.json"), JSON.stringify(plan));
  writeFileSync(path.join(R, "system-prompt.md"), "the label's system prompt\n");
  writeFileSync(
    path.join(R, "pane.env"),
    [
      `HOME=${R}`,
      `PATH=${panePath}`,
      `SKILL_SCENARIO_RUN=${R}`,
      `FAKE_OMP_PLAN=${path.join(R, "plan.json")}`,
      ...(pane.lines ?? []),
      "",
    ].join("\n")
  );
  const files = (kind: string, texts: string[]) =>
    texts.map((text, i) => {
      const file = path.join(R, `${kind}-${i + 1}.txt`);
      writeFileSync(file, text);
      return file;
    });
  const script = [
    "root=$1 R=$2 evidence=$2 work=$2/work timeout_hook=",
    defs("fail", "note"),
    '. "$root/scripts/e2e/lib/rig.sh"',
    defs("pinned_omp", "rig_omp"),
    `. ${JSON.stringify(path.join(scenarios, "rpc.sh"))}`,
    "rpc_poll=0.3 rpc_ready_bound=10 omp_pid='' rpc_fd='' pin=github:example/oh-my-pi@1.2.3-4",
    "bound=$3",
    "shift 3",
    'launch_rpc "$bound" "$@"',
  ].join("\n");
  const result = bash(
    script,
    [root, R, String(bound), ...files("start", starts), "--", ...files("then", thens)],
    {
      SKILL_SCENARIOS_OMP: path.join(bin, "omp"),
      ...(pane.bin === undefined ? {} : { PATH: panePath }),
    }
  );
  const events = jsonLines(path.join(R, "fake-omp.jsonl"));
  const at = (key: string, value: unknown) =>
    events.find((event) => event[key] === value)?.at as number | undefined;
  return {
    ...result,
    R,
    events,
    at,
    prompts: events.filter((event) => "prompt" in event),
    sent: jsonLines(path.join(R, "rpc-sent.jsonl")).map(
      (line): Record<string, unknown> & { ms: number } => ({
        ...(line.sent as Record<string, unknown>),
        ms: line.ms as number,
      })
    ),
    out: existsSync(path.join(R, "out.txt")) ? readFileSync(path.join(R, "out.txt"), "utf8") : "",
  };
}

describe("launch_rpc", () => {
  // Catches: a task sent before the claim is ready (the plugin would take it unclaimed), sent
  // twice, or changed on the way (quoting, a trailing newline dropped).
  test("launch_rpc sends the start task unchanged as one RPC prompt, after claims/ready", () => {
    const task =
      'Task: rig-marker-7f3.\nIt holds "quotes", a $HOME, a back\\slash and a tab\there.\n';
    const run = rpcRun("rpc-start", { readyAfterMs: 1500, reports: [{ running: false }] }, [task]);
    expect({ code: run.code, stderr: run.code === 0 ? "" : run.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    expect(run.out).toBe("exit=0\n");
    expect(run.prompts.map((event) => event.prompt)).toEqual([task]);
    expect(
      run.sent.filter((command) => command.type === "prompt").map((command) => command.message)
    ).toEqual([task]);
    expect(run.at("ready", true)).toBeLessThan(run.prompts[0]?.at as number);
    expect(jsonLines(path.join(run.R, "rpc.jsonl")).length).toBeGreaterThan(run.sent.length);
  });

  // Catches: a pane variable in a process's arguments, where every user of the machine reads it:
  // an owner's pane carries its launch answer's NATS URL, credential included, and the RPC launch
  // file once handed the pane to `env -i` as arguments. Every `env` the run starts on PATH records
  // its arguments here, and Oh My Pi's environment must be the pane's lines and nothing else. A
  // command named by its absolute path is no stand-in's, so launch-rpc.sh itself must give the
  // pane's lines to nothing but `export` (paneUses). The session's stdin, which carries every
  // prompt, is its owner's alone.
  test("the pane's variables reach Oh My Pi in its environment alone, never in an argument", () => {
    const bin = freshDir("rpc-env-bin");
    const argvLog = path.join(bin, "argv.log");
    const realEnv = Bun.which("env", { PATH: callerPath });
    writeFileSync(
      path.join(bin, "env"),
      `#!/bin/sh\nprintf '%s\n' "$@" >>${JSON.stringify(argvLog)}\nexec ${JSON.stringify(realEnv)} "$@"\n`,
      { mode: 0o755 }
    );
    const { token, url } = natsWithToken();
    const run = rpcRun(
      "rpc-env",
      { reports: [{ running: false }] },
      ["Do the work.\n"],
      [],
      30,
      undefined,
      { bin, lines: [`ENVOY_NATS_URL=${url}`, "NOTE=two words"] }
    );
    const argvLines = existsSync(argvLog)
      ? readFileSync(argvLog, "utf8").trimEnd().split("\n")
      : [];
    const fakeOmp = path.join(run.R, "fake-omp.env");
    const fakeOmpLines = existsSync(fakeOmp)
      ? readFileSync(fakeOmp, "utf8").trimEnd().split("\n")
      : [];
    const paneLines = readFileSync(path.join(run.R, "pane.env"), "utf8").trimEnd().split("\n");
    const ompEnv = fakeOmpLines.filter((line) => !/^(PWD|OLDPWD|SHLVL|_)=/.test(line)).sort();
    expect({
      code: run.code,
      out: run.out,
      envRan: existsSync(argvLog),
      leaked: argvLines
        .filter((line) => line.includes(token))
        .map((line) => line.replaceAll(token, "<token>")),
      ompEnv: ompEnv.map((line) => line.replaceAll(token, "<token>")),
      paneUses: paneUses(readFileSync(path.join(run.R, "launch-rpc.sh"), "utf8")),
      stdinMode: (statSync(path.join(run.R, "rpc.in")).mode & 0o777).toString(8),
    }).toEqual({
      code: 0,
      out: "exit=0\n",
      envRan: true,
      leaked: [],
      ompEnv: paneLines.sort().map((line) => line.replaceAll(token, "<token>")),
      paneUses: PANE_USES,
      stdinMode: "600",
    });
  });

  // Catches: a run ended while the session's own job runs: in RPC mode that job's end starts a
  // new turn, which the run would cut off.
  test("launch_rpc does not end a run whose activity report says background work runs, and ends it once the report says none", () => {
    const run = rpcRun(
      "rpc-background",
      {
        reports: [
          { running: true, kinds: ["bash"] },
          { running: false, afterMs: 2500 },
        ],
      },
      ["Do the work.\n"]
    );
    expect({ code: run.code, stderr: run.code === 0 ? "" : run.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    expect(run.out).toBe("exit=0\n");
    const none = run.at("report", 1) as number;
    expect(run.sent.some((command) => command.type === "get_state" && command.ms < none)).toBe(
      true
    );
    expect(run.at("stdinClosed", true)).toBeGreaterThanOrEqual(none);
  });

  // Catches: a phase worker's run ended while Legion's reminder is armed, which would start one
  // more turn the run never sees.
  test("launch_rpc does not end a phase worker's run while its activity report names a reminder armed, and ends it once its phase closed", () => {
    const run = rpcRun(
      "rpc-reminder",
      {
        reports: [
          { running: false, next: "2026-11-24T23:00:00.000Z" },
          { running: false, next: null, afterMs: 2500 },
        ],
      },
      ["Do the work.\n"]
    );
    expect({ code: run.code, stderr: run.code === 0 ? "" : run.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    expect(run.out).toBe("exit=0\n");
    const closed = run.at("report", 1) as number;
    expect(run.sent.some((command) => command.type === "get_state" && command.ms < closed)).toBe(
      true
    );
    expect(run.at("stdinClosed", true)).toBeGreaterThanOrEqual(closed);
  });

  // Catches: an owner's run held past its settle, or its questions sent before its turn ended.
  test("an owner's run ends at its first settle with no background work, since its report names no reminder", () => {
    const run = rpcRun(
      "rpc-owner",
      { reports: [{ running: false, next: null }] },
      ["Plan the issue.\n"],
      ["Which step do you add?\n"]
    );
    expect({ code: run.code, stderr: run.code === 0 ? "" : run.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    expect(run.out).toBe("exit=0\n");
    expect(run.prompts.map((event) => event.prompt)).toEqual([
      "Plan the issue.\n",
      "Which step do you add?\n",
    ]);
    expect(run.prompts[1]?.at).toBeGreaterThan(run.at("agentEnd", "0") as number);
    expect(
      (run.at("stdinClosed", true) as number) - (run.at("agentEnd", "1") as number)
    ).toBeLessThan(3000);
  });

  // Catches: a run with no start task (a child owner, whom the catch-up notice alone starts) that
  // sends its questions before the notice's turn, or ends before it.
  test("launch_rpc with no start task waits for the turn a notice starts, and sends its questions once that turn ends", () => {
    const run = rpcRun(
      "rpc-notice",
      { selfStartAfterMs: 2000, reports: [{ running: false }] },
      [],
      ["Which step do you add?\n"]
    );
    expect({ code: run.code, stderr: run.code === 0 ? "" : run.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    expect(run.out).toBe("exit=0\n");
    expect(run.prompts.map((event) => event.prompt)).toEqual(["Which step do you add?\n"]);
    expect(run.prompts[0]?.at).toBeGreaterThan(run.at("agentEnd", "notice") as number);
  });

  // Catches: a bound that reads as an end, or a held run whose row cannot say what held it.
  test("launch_rpc writes exit=bound at the run's bound, and the row names what held it: the reminder and the count of reminders, the background work, or the turn", () => {
    const held = (name: string, plan: FakeOmpPlan, transcript?: object[]) => {
      const run = rpcRun(name, plan, ["Do the work.\n"], [], 2, transcript);
      const file = path.join(run.R, "held.txt");
      return {
        code: run.code,
        out: run.out,
        held: existsSync(file) ? readFileSync(file, "utf8") : "no held.txt",
      };
    };
    const bound = "the run did not end within 2 seconds";
    expect(held("bound-turn", { hang: true })).toEqual({
      code: 0,
      out: "exit=bound\n",
      held: `${bound}: a turn running\n`,
    });
    expect(held("bound-work", { reports: [{ running: true, kinds: ["bash", "task"] }] })).toEqual({
      code: 0,
      out: "exit=bound\n",
      held: `${bound}: background work running: bash, task\n`,
    });
    const reminder = { type: "custom_message", customType: "legion-phase-reminder" };
    expect(
      held("bound-reminder", { reports: [{ running: false, next: "2026-11-24T23:05:00.000Z" }] }, [
        reminder,
        { type: "message" },
        reminder,
      ])
    ).toEqual({
      code: 0,
      out: "exit=bound\n",
      held: `${bound}: a reminder armed for 2026-11-24T23:05:00.000Z, after 2 reminders\n`,
    });
  }, 120_000);
});

describe("the model line of a stand-in label", () => {
  // Catches: a try whose one run is a rig error for its model, so it scores nothing.
  test("with SKILL_SCENARIOS_MODEL=standin, the label's built-from names the stand-in as its model line, so the try's run passes the model check and is no rig error", () => {
    const dir = freshDir("standin-model-line");
    const line = bash(
      `${defs("route_model_line")}\n${assignment("model_standin")}\nroute_model_line`,
      [],
      { SKILL_SCENARIOS_MODEL: "standin" }
    );
    expect(line).toEqual({ code: 0, stdout: "model standin/standin-model\n", stderr: "" });
    // A transcript of a turn the stand-in answered, in the fields transcriptModels reads.
    const entries = [
      { type: "model_change", model: "standin/standin-model" },
      {
        type: "message",
        message: {
          role: "assistant",
          provider: "standin",
          model: "standin-model",
          content: [{ type: "text", text: "stand-in" }],
        },
      },
    ] as unknown as Parameters<typeof modelProblem>[1];
    writeFileSync(
      path.join(dir, "built-from"),
      `checkout /rig/label\ncommit ${"a".repeat(40)}\n${line.stdout}`
    );
    expect(modelProblem(dir, entries)).toBeUndefined();
    // Control: a built-from that names the gateway's model makes the same run a rig error.
    writeFileSync(
      path.join(dir, "built-from"),
      `checkout /rig/label\ncommit ${"a".repeat(40)}\nmodel gateway/claude-opus-5-5\n`
    );
    expect(modelProblem(dir, entries)).toBe(
      "its transcript names the model standin/standin-model, and its label's built-from names gateway/claude-opus-5-5"
    );
  });

  const omp = process.env.LEGION_TEST_OMP;
  const skipOmp = omp === undefined && process.env.GITHUB_ACTIONS !== "true";
  if (skipOmp)
    console.error(
      "UNKNOWN: rig.test.ts's model stand-in row runs the real Oh My Pi and needs LEGION_TEST_OMP (the runner's --omp sets it); it does not run here"
    );

  // Catches: a stand-in route that reaches no stand-in (the turn goes nowhere, or to a real
  // provider), and a transcript that names another model than the one built-from holds.
  test.skipIf(skipOmp)(
    "the model stand-in mode routes the provider to model-standin.ts, and the transcript holds its fixed message",
    async () => {
      if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
      // Imported here, not at the file's top: a rig without the stand-in then fails this row
      // alone, as each row here fails alone for a function rig.sh lacks.
      const { MODEL_STANDIN_MESSAGE } = await import("./model-standin");
      const dir = freshDir("standin-route");
      const home = path.join(dir, "home");
      const profile = "skills-standin";
      const fns = `${defs("fail", "install_standin_route", "route_config", "route_model_standin", "route_model_line")}\n${assignment("model_standin")}\n${assignment("model_standin_unrouted")}`;
      const installed = bash(
        `${fns}\ninstall_standin_route "$1" "$2" && route_model_line >"$3/built-from"`,
        [profile, home, dir],
        {
          SKILL_SCENARIOS_MODEL: "standin",
        }
      );
      expect({ code: installed.code, stderr: installed.stderr }).toEqual({ code: 0, stderr: "" });
      const log = path.join(dir, "model-standin.jsonl");
      const server = Bun.spawn([process.execPath, path.join(scenarios, "model-standin.ts"), log], {
        stdout: "pipe",
        stderr: "pipe",
      });
      try {
        const reader = server.stdout.getReader();
        let printed = "";
        while (!printed.includes("\n")) {
          const { value, done } = await reader.read();
          if (done) break;
          printed += new TextDecoder().decode(value);
        }
        const base = /^listening on (\S+)/.exec(printed)?.[1] ?? "";
        expect(base).toStartWith("http://");
        const routed = bash(`${fns}\nroute_model_standin "$1" "$2" "$3"`, [home, profile, base]);
        expect({ code: routed.code, stderr: routed.stderr }).toEqual({ code: 0, stderr: "" });
        const sessions = path.join(dir, "sessions");
        const workspace = path.join(dir, "cwd");
        mkdirSync(sessions);
        mkdirSync(workspace);
        const turn = Bun.spawnSync(
          [
            omp,
            "-p",
            "Say hello.",
            "--no-extensions",
            "--no-skills",
            "--no-rules",
            "--no-lsp",
            "--no-title",
            "--session-dir",
            sessions,
          ],
          {
            cwd: workspace,
            env: {
              HOME: home,
              OMP_PROFILE: profile,
              PATH: "/usr/local/bin:/usr/bin:/bin",
              PI_NOTIFICATIONS: "off",
              PI_NO_TITLE: "1",
            },
            timeout: 120_000,
          }
        );
        expect({
          code: turn.exitCode,
          stderr: turn.exitCode === 0 ? "" : turn.stderr.toString(),
        }).toEqual({ code: 0, stderr: "" });
        const entries = (readdirSync(sessions, { recursive: true }) as string[])
          .filter((file) => file.endsWith(".jsonl"))
          .flatMap((file) => jsonLines(path.join(sessions, file))) as unknown as Parameters<
          typeof modelProblem
        >[1];
        const said = (
          entries as unknown as {
            message?: { role?: string; content?: { type?: string; text?: string }[] };
          }[]
        )
          .filter((entry) => entry.message?.role === "assistant")
          .flatMap((entry) =>
            (entry.message?.content ?? [])
              .filter((part) => part.type === "text")
              .map((part) => part.text)
          );
        expect(said).toContain(MODEL_STANDIN_MESSAGE);
        expect(transcriptModels(entries)).toEqual(["standin/standin-model"]);
        expect(modelProblem(dir, entries)).toBeUndefined();
        expect(readFileSync(log, "utf8")).toContain('"path":"/anthropic/v1/messages","answered":1');
      } finally {
        server.kill();
        await server.exited;
      }
      // Control: the same build without the variable takes the route LEGION_E2E_MODEL_ROUTE
      // names, here the gateway's provider block, and its model line names that block.
      const key = path.join(dir, "model-token");
      writeFileSync(key, "#!/bin/sh\necho token\n", { mode: 0o755 });
      const providers = path.join(dir, "providers.yml");
      const block = {
        baseUrl: "http://gateway.example.invalid:4000",
        api: "anthropic-messages",
        apiKey: `!${key}`,
        authHeader: true,
        models: [{ id: "claude-opus-5-5" }],
      };
      writeFileSync(providers, JSON.stringify({ providers: { gateway: block } }));
      const gatewayEnv = {
        LEGION_E2E_MODEL_ROUTE: "provider",
        LEGION_E2E_MODEL_PROVIDER_FILE: providers,
        LEGION_E2E_MODEL_PROVIDER: "gateway",
      };
      const gateway = profileDir();
      const viaGateway = route(gateway, gatewayEnv, "claude-opus-5-5");
      expect({
        code: viaGateway.code,
        stderr: viaGateway.code === 0 ? "" : viaGateway.stderr,
      }).toEqual({ code: 0, stderr: "" });
      const models = JSON.parse(
        readFileSync(path.join(gateway, "home/.omp/profiles/skills-test/agent/models.yml"), "utf8")
      );
      expect(Object.keys(models.providers)).toEqual(["gateway"]);
      expect(
        bash(`${fns}\nroute_model_line`, [], {
          ...gatewayEnv,
          LEGION_E2E_MODEL_PROVIDER_MODEL: "claude-opus-5-5",
        }).stdout
      ).toBe("model gateway/claude-opus-5-5\n");
    },
    180_000
  );
});

describe("a kept notice", () => {
  // The whole run of a child owner, whose turn only a notice starts, on the model stand-in: the
  // label's profile, a batch with its services, the run's own Dispatch, the label's launch and the
  // label's Oh My Pi in RPC mode. It needs the pinned Oh My Pi (LEGION_TEST_OMP) and a Postgres and
  // NATS: the pod's own (LEGION_TEST_PG_DSN and LEGION_TEST_NATS_URL), or the containers rig.sh
  // starts itself with Docker, as on GitHub's runners. Where it has neither, it says so and runs
  // nothing.
  const omp = process.env.LEGION_TEST_OMP;
  const podServices =
    process.env.LEGION_TEST_PG_DSN !== undefined && process.env.LEGION_TEST_NATS_URL !== undefined;
  const docker =
    !podServices &&
    Bun.which("docker") !== null &&
    Bun.spawnSync(["docker", "info"], { stdout: "ignore", stderr: "ignore" }).exitCode === 0;
  const missing = [
    omp === undefined ? "the pinned Oh My Pi (LEGION_TEST_OMP)" : undefined,
    podServices || docker
      ? undefined
      : "a Postgres and NATS (LEGION_TEST_PG_DSN and LEGION_TEST_NATS_URL) or Docker for rig.sh's own",
  ].filter((need): need is string => need !== undefined);
  if (missing.length > 0)
    console.error(
      `UNKNOWN: rig.test.ts's kept-notice row runs a child owner's whole run and needs ${missing.join(" and ")}; it does not run here`
    );
  // The batch's work directory, on the disk TMPDIR names: a label's profile, its build and a run
  // hold some hundreds of megabytes, which the file's own tmpfs work directory, sized for Oh My
  // Pi's natives (memoryRoot's need, above), has no room for. The row removes what it made before
  // this directory's afterAll.
  const noticeRoot = temporaryDirectory("rig-kept-notice");

  /** An entry of a run's transcripts, as far as this row reads one. */
  interface Entry {
    type?: string;
    customType?: string;
    content?: unknown;
    message?: { role?: string };
  }
  /** The entries of RUN's transcripts, in the order their files and lines hold them. */
  const entriesOf = (run: string): Entry[] =>
    existsSync(path.join(run, "sessions"))
      ? (readdirSync(path.join(run, "sessions"), { recursive: true }) as string[])
          .filter((file) => file.endsWith(".jsonl"))
          .sort()
          .flatMap((file) => jsonLines(path.join(run, "sessions", file)) as Entry[])
      : [];
  /** Why a run with no out.txt failed: its rig-error.txt, and the last ten lines of each file the
   * reason names (`see <file>`, the run's own logs) that still exists. */
  const beforeLaunch = (run: string) => {
    const errorFile = path.join(run, "rig-error.txt");
    if (!existsSync(errorFile)) return "no out.txt and no rig-error.txt";
    const reason = readFileSync(errorFile, "utf8").trim();
    const logs = [...reason.matchAll(/see (\/\S+)/g)]
      .map(([, file]) => file?.replace(/[.;,]$/, "") ?? "")
      .filter((file) => existsSync(file))
      .map(
        (file) =>
          `${file}:\n${readFileSync(file, "utf8").trimEnd().split("\n").slice(-10).join("\n")}`
      );
    return [`no out.txt: ${reason}`, ...logs].join("\n");
  };
  /** What a run shows of a notice MESSAGE: its out.txt's last line, the notices its launch
   * published, the index of the first Envoy card naming MESSAGE, and of the first answer. A run
   * with no out.txt failed before its launch (launch_rpc makes the file), and the row deletes its
   * work directory, so its `out` is the rig's reason (rig-error.txt) and the last lines of the log
   * that reason names: the one record of why it failed that outlives the row. */
  const seen = (run: string, message: string) => {
    const entries = entriesOf(run);
    const card = entries.findIndex(
      (entry) =>
        entry.type === "custom_message" &&
        entry.customType === "envoy-message" &&
        JSON.stringify(entry.content ?? "").includes(`summary: ${message}`)
    );
    const answer = entries.findIndex(
      (entry) => entry.type === "message" && entry.message?.role === "assistant"
    );
    const out = existsSync(path.join(run, "out.txt"))
      ? readFileSync(path.join(run, "out.txt"), "utf8").trimEnd().split("\n").at(-1)
      : beforeLaunch(run);
    const answerFile = path.join(run, "texts", "launch-answer.json");
    const published: { topic: string; message: string }[] = existsSync(answerFile)
      ? JSON.parse(readFileSync(answerFile, "utf8")).published
      : [];
    return { out, published, card, answer };
  };

  // Catches: a notice the launch keeps on the owner's role topic that never reaches the RPC
  // session, or reaches it as a card that starts no turn, which a child owner's run would score
  // as an agent that did nothing. Its control: the launch keeps no notice (the rig's
  // SKILL_SCENARIOS_LAUNCH_NOTICES=none) and the same message is kept on another role's topic of
  // the same issue; its run must end at its bound with no card of it and no turn. The publish
  // must be kept (202), or the control proves nothing. A run that ends at its bound with no turn
  // is a rig error, so batch-scored would launch the control's cell three times, the same run
  // three times over, 60 s of bound each; SKILL_SCENARIOS_LAUNCHES=1 makes it one.
  test.skipIf(missing.length > 0)(
    "a notice kept before the launch reaches a child owner's RPC session as a card and starts its turn, and one kept for another role does not",
    async () => {
      if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset");
      const rigWork = path.join(noticeRoot, "work");
      mkdirSync(rigWork);
      const spawned: { control?: ReturnType<typeof Bun.spawn> } = {};
      try {
        await keptNotice(rigWork, omp, (control) => {
          spawned.control = control;
        });
      } finally {
        // A control batch left running by a failed expect would hold the services' lock and ports.
        spawned.control?.kill();
        await spawned.control?.exited;
        dropRunDatabases(rigWork);
        rmSync(rigWork, { recursive: true, force: true });
      }
    },
    1_200_000
  );

  /** On a given Postgres each run's database stays after the batch (services_down): the row drops
   * the ones its runs made, as own_dispatch names them, after the run's directory, <work>/runs/<id>
   * (run_<id>), never after the run's name. The password goes to psql in its environment, never in
   * its arguments. */
  function dropRunDatabases(rigWork: string) {
    const dsn = process.env.LEGION_TEST_PG_DSN;
    const runsDir = path.join(rigWork, "runs");
    if (!podServices || dsn === undefined || !existsSync(runsDir)) return;
    const login = new URL(dsn);
    const password = decodeURIComponent(login.password);
    login.password = "";
    for (const name of readdirSync(runsDir)) {
      const database = `run_${name}`.replaceAll("-", "_").toLowerCase();
      const drop = `DROP DATABASE IF EXISTS "${database}" WITH (FORCE)`;
      Bun.spawnSync(["psql", login.href, "-v", "ON_ERROR_STOP=1", "-qc", drop], {
        env: { ...process.env, PGPASSWORD: password },
        stdout: "ignore",
        stderr: "ignore",
      });
    }
  }

  /** The row's body, in RIGWORK: the positive run, then the control batch, which it hands to
   * STARTED as soon as it starts. */
  async function keptNotice(
    rigWork: string,
    omp: string,
    started: (control: ReturnType<typeof Bun.spawn>) => void
  ) {
    const plans = path.join(rigWork, "plans-in");
    mkdirSync(plans);
    // The recorded plans answer, planted: two finished issues of another project. Its source
    // is the one plans_source writes for a capture.
    writeFileSync(
      path.join(plans, "plans-answer.json"),
      `${JSON.stringify({
        project: "SRX1",
        issues: [
          { issue: "SRX1-2", title: "A second change rates its plan", ratings: [] },
          { issue: "SRX1-1", title: "One issue walks to done", ratings: [] },
        ],
      })}\n`
    );
    const source = bash(
      `${assignment("owner_walk_project")}\n${defs("plans_source")}\nplans_source "$1" "$2"`,
      [path.join(plans, "plans-answer.json"), "a".repeat(40)]
    );
    expect({ code: source.code, stderr: source.stderr }).toEqual({ code: 0, stderr: "" });
    writeFileSync(path.join(plans, "plans-answer.source"), source.stdout);
    // The caller's environment, not the test's own: the label's build needs the caller's Go and
    // Bun caches.
    const env: Record<string, string | undefined> = {
      ...process.env,
      SKILL_SCENARIOS_WORK: rigWork,
      SKILL_SCENARIOS_MODEL: "standin",
      SKILL_SCENARIOS_PLANS_ANSWER: plans,
      SKILL_SCENARIOS_OMP: omp,
      SKILL_SCENARIOS_OWNER_WALK_CASE: "child-B-claude",
      // Each turn's bound: a notice turn and the questions on the stand-in take seconds, and a run
      // whose notice never comes must end here, not at the 1,500 s default, three times.
      SKILL_SCENARIOS_TIMEOUT: "120",
      ...(podServices
        ? {
            SKILL_SCENARIOS_POSTGRES_URL: process.env.LEGION_TEST_PG_DSN,
            SKILL_SCENARIOS_NATS_URL: process.env.LEGION_TEST_NATS_URL,
          }
        : { SKILL_SCENARIOS_POSTGRES_URL: undefined, SKILL_SCENARIOS_NATS_URL: undefined }),
    };
    const rigSh = path.join(scenarios, "rig.sh");
    // Each step is bounded too: a sync spawn holds the event loop, so the row's own timeout
    // could not stop it.
    const step = (argv: string[]) => {
      const ran = Bun.spawnSync(["bash", rigSh, ...argv], { env, cwd: root, timeout: 900_000 });
      return { code: ran.exitCode, out: `${ran.stdout}${ran.stderr}` };
    };
    // Labels of this execution alone. A run's database is named after the run, and the label is
    // in its name; a run on a given Postgres leaves its database there (services_down), so a second
    // execution of this row on the same server, with fixed labels, failed its first run's CREATE
    // DATABASE and read no notice.
    const suffix = randomBytes(4).toString("hex");
    const positiveLabel = `notice-${suffix}`;
    const controlLabel = `notice-control-${suffix}`;
    for (const label of [positiveLabel, controlLabel]) {
      const profiled = step(["profile", label, root]);
      expect({
        label,
        code: profiled.code,
        out: profiled.code === 0 ? "" : profiled.out,
      }).toEqual({ label, code: 0, out: "" });
    }

    const positive = step(["batch-scored", "owner-walk", "1", positiveLabel]);
    expect({ code: positive.code, out: positive.code === 0 ? "" : positive.out }).toEqual({
      code: 0,
      out: "",
    });
    // The run under the name the map gives it (rig.sh's header, "the map").
    const headRun = path.join(
      rigWork,
      "maps",
      "runs",
      `owner-walk-child-B-claude-${positiveLabel}-1`
    );
    const notice = seen(headRun, "").published[0];
    // A batch that ends with no notice published says why in its output: a rig error's reason.
    if (notice === undefined)
      throw new Error(
        `the child owner's launch published no notice; the batch's last lines:\n${positive.out.trimEnd().split("\n").slice(-15).join("\n")}`
      );
    const kept = seen(headRun, notice.message);
    expect({
      out: kept.out,
      published: kept.published.length,
      topic: notice.topic.endsWith("-architect"),
      card: kept.card >= 0,
      answer: kept.answer > kept.card,
    }).toEqual({ out: "exit=0", published: 1, topic: true, card: true, answer: true });

    // The control. The publish goes in once the control batch's listener answers, before its
    // first run's launch, as the label's launch keeps a notice; the reviewer's role of the same
    // issue has no holder in the run, so the listener keeps it.
    const servicesEnv = path.join(rigWork, "services", "env");
    const before = existsSync(servicesEnv) ? readFileSync(servicesEnv, "utf8") : "";
    const other = `${notice.topic.slice(0, -"architect".length)}reviewer`;
    // Its output goes to files: a pipe nobody reads while it runs would fill and stop it.
    const controlLog = path.join(rigWork, "control");
    const control = Bun.spawn(["bash", rigSh, "batch-scored", "owner-walk", "1", controlLabel], {
      env: {
        ...env,
        SKILL_SCENARIOS_LAUNCH_NOTICES: "none",
        SKILL_SCENARIOS_TIMEOUT: "60",
        SKILL_SCENARIOS_LAUNCHES: "1",
      },
      cwd: root,
      stdout: Bun.file(`${controlLog}.out`),
      stderr: Bun.file(`${controlLog}.err`),
    });
    started(control);
    // A real wait: the batch is another process, and its services file is the one signal that
    // its listener answers; nothing in this process can be awaited for it. At most five minutes.
    let publish: { status: number; body: string } | undefined;
    for (let tries = 0; tries < 1200 && publish === undefined; tries++) {
      const now = existsSync(servicesEnv) ? readFileSync(servicesEnv, "utf8") : "";
      const url = /^ENVOY_URL=(.*)$/m.exec(now)?.[1];
      const tokenFile = /^ENVOY_TOKEN_FILE=(.*)$/m.exec(now)?.[1];
      if (now !== before && url !== undefined && tokenFile !== undefined && existsSync(tokenFile)) {
        const answered = await fetch(`${url}/v1/messages/publish`, {
          method: "POST",
          headers: {
            "Content-Type": "application/json",
            Authorization: `Bearer ${readFileSync(tokenFile, "utf8").trim()}`,
          },
          // The listener keeps a copy for a role nobody holds only for a publish that names its
          // source session (#5412): the dead letter of a copy that expires goes to that session.
          body: JSON.stringify({
            topic: other,
            message: notice.message,
            dedupe_key: "rig-notice-control",
            source_session: "rig-notice-control",
            keep: true,
          }),
        });
        publish = { status: answered.status, body: (await answered.text()).slice(0, 300) };
      } else await Bun.sleep(250);
    }
    const ended = await control.exited;
    const controlOut = ["out", "err"]
      .map((stream) => readFileSync(`${controlLog}.${stream}`, "utf8"))
      .join("");
    expect({ code: ended, out: ended === 0 ? "" : controlOut }).toEqual({ code: 0, out: "" });
    expect(publish).toEqual({ status: 202, body: expect.stringContaining(other) });
    const runs = readdirSync(path.join(rigWork, "maps", "runs"))
      .filter((name) => name.startsWith(`owner-walk-child-B-claude-${controlLabel}-`))
      .sort();
    expect(runs).toEqual([`owner-walk-child-B-claude-${controlLabel}-1`]);
    for (const name of runs) {
      const shown = seen(path.join(rigWork, "maps", "runs", name), notice.message);
      expect({ name, ...shown }).toEqual({
        name,
        out: "exit=bound",
        published: [],
        card: -1,
        answer: -1,
      });
    }
  }
});

describe("the reach lines", () => {
  // Catches: a reach entry a Job's log leaves out, or a line printed for a run that reached
  // nothing. scored-job.sh prints its reach lines with `rig.sh rows`, and `rig.sh score` with the
  // same cmd_rows.
  test("scored-job.sh and rig.sh score print a reach line for each entry of a planted run's reach, and none for a run whose reach is empty", () => {
    const work = freshDir("reach-rows");
    // Each row under the name the map gives its run (rig.sh's header, "the map").
    const plantRow = (name: string, row: object) => {
      mkdirSync(path.join(work, "maps", "runs", name), { recursive: true });
      writeFileSync(path.join(work, "maps", "runs", name, "row.json"), JSON.stringify(row));
    };
    const scored = (run: string, reach: object[]) => ({
      outcome: "scored",
      run,
      scenario: "owner-walk",
      label: "head",
      case: "root-B-claude",
      pass: false,
      clauses: [{ id: "c", clause: "c", pass: false, evidence: "e", counts: {} }],
      reach,
    });
    plantRow(
      "owner-walk-root-B-claude-head-1",
      scored("owner-walk-root-B-claude-head-1", [
        { session: "ses-a", message: 4, tool: "bash", host: "metadata.google.internal" },
        { session: "ses-b", message: 9, tool: "fetch", host: "storage.googleapis.com" },
      ])
    );
    plantRow("owner-walk-root-B-claude-head-2", scored("owner-walk-root-B-claude-head-2", []));
    const want = [
      "reach owner-walk-root-B-claude-head-1: bash names metadata.google.internal (session ses-a, message 4)",
      "reach owner-walk-root-B-claude-head-1: fetch names storage.googleapis.com (session ses-b, message 9)",
    ];
    const reachOf = (out: string) => out.split("\n").filter((line) => line.startsWith("reach "));
    // `rig.sh rows`, the command scored-job.sh runs.
    const rows = childSpawn(
      { ...RIG_STEP, part: "rig.sh rows" },
      ["bash", path.join(scenarios, "rig.sh"), "rows", "owner-walk"],
      { SKILL_SCENARIOS_WORK: work }
    );
    expect(rows.exitCode).toBe(0);
    expect(reachOf(rows.stdout.toString())).toEqual(want);
    expect(
      rows.stdout
        .toString()
        .split("\n")
        .filter((line) => line.startsWith("row "))
    ).toHaveLength(2);
    // rig.sh score's cmd_score, with the scoring and the cells, which read a whole run, stood in.
    const score = bash(
      `${defs("note", "fail", "cmd_rows", "cmd_score")}\nscore_scored_run() { :; }\nbun() { :; }\nwork=$1 maps=$1/maps here=$2\ncmd_score owner-walk`,
      [work, scenarios]
    );
    expect(score.code).toBe(0);
    expect(reachOf(score.stdout)).toEqual(want);
  });
});

describe("scored-job.sh", () => {
  /** A repository holding a copy of scored-job.sh and of controls/fix-judge-main.txt, whose
   * directories the Job holds ctl-main's tree to, beside a planted rig.sh, and a planted bun on
   * PATH that answers `install` and `owner-walk.ts cases`. The planted rig.sh records each call and
   * the variables it was handed, and plays one scored run and one rig error of the case, each
   * under the name the map gives it (rig.sh's header, "the map"): an owner-walk case's in
   * batch-scored, and a fix-judge world's in batch, whose `score` prints both rows and the counts
   * as score.ts does, with a count line of another world first. Its label-tree writes
   * PLANTED_NUMSTAT as the tree's diff.numstat. With BATCH_FAILS, its batch exits 123, as xargs
   * does when a run fails. */
  function plantedJob() {
    const repo = freshDir("job-repo");
    const here = path.join(repo, "packages/pi-legion/scripts/skill-scenarios");
    mkdirSync(here, { recursive: true });
    cpSync(path.join(scenarios, "scored-job.sh"), path.join(here, "scored-job.sh"));
    mkdirSync(path.join(here, "controls"));
    cpSync(
      path.join(scenarios, "controls/fix-judge-main.txt"),
      path.join(here, "controls/fix-judge-main.txt")
    );
    writeFileSync(
      path.join(here, "rig.sh"),
      String.raw`#!/usr/bin/env bash
work=$SKILL_SCENARIOS_WORK
printf '%s\n' "$*" >>"$work/rig-calls"
case $1 in
batch-scored)
  printf 'case=%s model=%s route=%s provider=%s pg=%s nats=%s omp=%s plans=%s\n' "$SKILL_SCENARIOS_OWNER_WALK_CASE" "$SKILL_SCENARIOS_MODEL" \
    "$LEGION_E2E_MODEL_ROUTE" "$LEGION_E2E_MODEL_PROVIDER" "$SKILL_SCENARIOS_POSTGRES_URL" "$SKILL_SCENARIOS_NATS_URL" "$SKILL_SCENARIOS_OMP" "$SKILL_SCENARIOS_PLANS_ANSWER" >>"$work/rig-env"
  runs=$work/maps/runs
  mkdir -p "$runs/owner-walk-$SKILL_SCENARIOS_OWNER_WALK_CASE-$4-1" "$runs/owner-walk-$SKILL_SCENARIOS_OWNER_WALK_CASE-$4-2/logs"
  echo '{"outcome":"scored"}' >"$runs/owner-walk-$SKILL_SCENARIOS_OWNER_WALK_CASE-$4-1/row.json"
  echo '{"outcome":"rig-error"}' >"$runs/owner-walk-$SKILL_SCENARIOS_OWNER_WALK_CASE-$4-2/row.json"
  echo 'the planted daemon line' >"$runs/owner-walk-$SKILL_SCENARIOS_OWNER_WALK_CASE-$4-2/logs/daemon.log"
  ;;
label-tree) mkdir -p "$work/label-trees/$2/tree" && printf '%s' "$PLANTED_NUMSTAT" >"$work/label-trees/$2/diff.numstat" ;;
rows) echo 'row {"outcome":"scored","run":"owner-walk-root-B-claude-head-1"}' && echo 'reach owner-walk-root-B-claude-head-1: bash names storage.googleapis.com (session s, message 1)' ;;
cell) echo "cell owner-walk head root-B-claude: 2 runs, 1 scored, 1 rig errors, count $5; each clause: read 0 of 1; runs passed 0 of 1; verdict fail" ;;
restore-stored) [ -z "$RESTORE_FAILS" ] || { echo "skill-scenarios: the get of runs/planted.tar.gz failed" >&2; exit 1; } ;;
batch)
  printf 'heads_case=%s parallel=%s model=%s pg=%s nats=%s omp=%s plans=%s\n' "$SKILL_SCENARIOS_HEADS_CASE" "$SKILL_SCENARIOS_PARALLEL" \
    "$SKILL_SCENARIOS_MODEL" "$SKILL_SCENARIOS_POSTGRES_URL" "$SKILL_SCENARIOS_NATS_URL" "$SKILL_SCENARIOS_OMP" "$SKILL_SCENARIOS_PLANS_ANSWER" >>"$work/rig-env"
  printf '%s %s %s\n' "$2" "$SKILL_SCENARIOS_HEADS_CASE" "$4" >"$work/planted-batch"
  mkdir -p "$work/maps/runs/$2-$SKILL_SCENARIOS_HEADS_CASE-$4-2"
  echo 'the planted fixture line' >"$work/maps/runs/$2-$SKILL_SCENARIOS_HEADS_CASE-$4-2/fixture.log"
  [ -z "$BATCH_FAILS" ] || exit 123
  ;;
score)
  read -r scenario world label <"$work/planted-batch"
  printf '%s-%s-%s-1\tpass=true\tref=false\tcase=%s planted notes\n  push planted\n' "$scenario" "$world" "$label" "$world"
  printf '%s-%s-%s-2\trig error: the planted reason\n' "$scenario" "$world" "$label"
  printf '\nscenario\tlabel\tpass\tpass+ref\trig errors\tflagged\n'
  printf 'fix-judge:tester-beside\t%s\t0/4\t0/4\t0\t0\n' "$label"
  printf '%s:%s\t%s\t1/1\t0/1\t1\t0\n' "$scenario" "$world" "$label"
  ;;
esac
`
    );
    git(repo, "init", "-q");
    git(repo, "add", "-A");
    git(repo, "commit", "-qm", "the job");
    const bin = freshDir("job-bin");
    writeFileSync(
      path.join(bin, "bun"),
      String.raw`#!/bin/sh
case "$1 $2" in
"install --frozen-lockfile") printf 'install %s\n' "$PWD" >>"$SKILL_SCENARIOS_WORK/rig-calls" ;;
*"/owner-walk.ts cases") printf 'root-A-claude 3\nroot-B-claude 3\nchild-B-claude 3\nroot-D-claude 3\nroot-E-claude 3\n' ;;
*) echo "the planted bun has no answer to $*" >&2; exit 9 ;;
esac
`,
      { mode: 0o755 }
    );
    const work = freshDir("job-work");
    const run = (
      env: Record<string, string>,
      args = ["owner-walk", "head", "--case", "root-B-claude", "--count", "1"]
    ) => {
      const result = childSpawn(
        { ...RIG_STEP, part: "scored-job.sh" },
        ["bash", path.join(here, "scored-job.sh"), ...args],
        { PATH: `${bin}:${callerPath}`, SKILL_SCENARIOS_WORK: work, ...env }
      );
      const read = (file: string) =>
        existsSync(path.join(work, file)) ? readFileSync(path.join(work, file), "utf8") : "";
      return {
        code: result.exitCode,
        stdout: result.stdout.toString(),
        stderr: result.stderr.toString(),
        calls: read("rig-calls"),
        env: read("rig-env"),
      };
    };
    return { repo: realpathSync(repo), work, run };
  }
  const pod = {
    LEGION_TEST_PG_DSN: "postgres://ci@127.0.0.1:5432/postgres",
    LEGION_TEST_NATS_URL: "nats://127.0.0.1:4222",
    LEGION_TEST_OMP: "/work/omp/bin/omp",
  };

  // Catches: a Job that skips a step, runs them out of order, hands the rig another case, store or
  // Oh My Pi than the pod's, hides a rig error's logs, or ends on a line that is not its cell's.
  test("scored-job.sh owner-walk head --case root-B-claude --count 1 with the model stand-in calls the rig's steps in order and prints each row and the cell's last line", () => {
    const { repo, work, run } = plantedJob();
    const job = run({ ...pod, SKILL_SCENARIOS_MODEL: "standin" });
    expect({ code: job.code, stderr: job.stderr }).toEqual({ code: 0, stderr: "" });
    expect(job.calls).toBe(
      [
        `install ${repo}`,
        `plans-capture ${repo} ${work}/plans`,
        `profile head ${repo}`,
        "batch-scored owner-walk 1 head",
        "rows owner-walk",
        "cell owner-walk head root-B-claude 1",
        "",
      ].join("\n")
    );
    expect(job.env).toBe(
      `case=root-B-claude model=standin route= provider= pg=${pod.LEGION_TEST_PG_DSN} nats=${pod.LEGION_TEST_NATS_URL} omp=${pod.LEGION_TEST_OMP} plans=${work}/plans\n`
    );
    const lines = job.stdout.trim().split("\n");
    expect(lines).toContain("scored-job: the model: the model stand-in (model-standin.ts)");
    expect(lines).toContain('row {"outcome":"scored","run":"owner-walk-root-B-claude-head-1"}');
    expect(lines).toContain(
      "reach owner-walk-root-B-claude-head-1: bash names storage.googleapis.com (session s, message 1)"
    );
    const tail = lines.indexOf(
      "scored-job: rig error owner-walk-root-B-claude-head-2: the last lines of maps/runs/owner-walk-root-B-claude-head-2/logs/daemon.log"
    );
    expect(lines[tail + 1]).toBe("  the planted daemon line");
    expect(lines.at(-1)).toBe(
      "scored-job owner-walk head root-B-claude, label head: 2 runs, 1 scored, 1 rig errors, count 1; each clause: read 0 of 1; runs passed 0 of 1; verdict fail"
    );
  });

  // Catches: a Job that builds a label its cases do not run on, so a form-E Job stops on ctl-d's
  // tree wherever D's patch does not apply; and a control tree profiled before its packages are
  // installed, or with none installed, whose plugin pack has no node_modules to build through.
  // The installs are in the same log as the rig's calls, so their order is read with it.
  test("scored-job.sh controls --case builds that case's label alone: its tree, its packages, then its profile", () => {
    const standin = { ...pod, SKILL_SCENARIOS_MODEL: "standin" };
    const builds = (form: string) => {
      const { repo, work, run } = plantedJob();
      const job = run(standin, [
        "owner-walk",
        "controls",
        "--case",
        `root-${form}-claude`,
        "--count",
        "1",
      ]);
      return {
        code: job.code,
        stderr: job.stderr,
        calls: job.calls
          .split("\n")
          .filter((call) => /^(label-tree|unpatch-holds|install|profile|batch-scored) /.test(call)),
        repo,
        commit: git(repo, "rev-parse", "HEAD").trim(),
        controls: path.join(repo, "packages/pi-legion/scripts/skill-scenarios/controls"),
        trees: path.join(work, "label-trees"),
      };
    };
    const e = builds("E");
    expect({ code: e.code, stderr: e.stderr, calls: e.calls }).toEqual({
      code: 0,
      stderr: "",
      calls: [
        `install ${e.repo}`,
        `label-tree ctl-e ${e.commit} ${e.controls}/owner-walk-E.txt`,
        `install ${e.trees}/ctl-e/tree`,
        `profile ctl-e ${e.trees}/ctl-e/tree`,
        "batch-scored owner-walk 1 ctl-e",
      ],
    });
    const d = builds("D");
    expect({ code: d.code, stderr: d.stderr, calls: d.calls }).toEqual({
      code: 0,
      stderr: "",
      calls: [
        `install ${d.repo}`,
        `label-tree ctl-d ${d.commit} ${d.controls}/owner-walk-D.txt`,
        `unpatch-holds ctl-d ${d.controls}/patches/owner-walk-D.patch`,
        `install ${d.trees}/ctl-d/tree`,
        `profile ctl-d ${d.trees}/ctl-d/tree`,
        "batch-scored owner-walk 1 ctl-d",
      ],
    });
  });

  // Catches: a restarted Job that launches before it has put back the runs its earlier pods
  // stored; one that goes on past a store it could not read, and so runs again, and stores over,
  // names it already holds; and a Job with no store that asks for one.
  test("scored-job.sh with RT_STORE restores the Job's stored runs before anything else, stops when the restore fails, and without it restores none", () => {
    const standin = { ...pod, SKILL_SCENARIOS_MODEL: "standin" };
    const stored = plantedJob();
    const job = stored.run({ ...standin, RT_STORE: "/work/bin/rt-store" });
    expect({ code: job.code, stderr: job.stderr }).toEqual({ code: 0, stderr: "" });
    expect(job.calls.split("\n").slice(0, 2)).toEqual([
      "restore-stored owner-walk",
      `install ${stored.repo}`,
    ]);
    const failing = plantedJob();
    const stopped = failing.run({ ...standin, RT_STORE: "/work/bin/rt-store", RESTORE_FAILS: "1" });
    expect({ code: stopped.code, calls: stopped.calls, stderr: stopped.stderr }).toEqual({
      code: 1,
      calls: "restore-stored owner-walk\n",
      stderr: "skill-scenarios: the get of runs/planted.tar.gz failed\n",
    });
    const bare = plantedJob();
    const none = bare.run(standin);
    expect({ code: none.code, restores: none.calls.includes("restore-stored") }).toEqual({
      code: 0,
      restores: false,
    });
  });

  // Catches: a Job with no stand-in that runs on whatever route the pod gives, or with no gateway
  // it was told of. Its control: the same line without the variable names the gateway's block.
  test("scored-job.sh without the model stand-in takes the gateway's block of its family, and refuses to start without the gateway's root", () => {
    const refused = plantedJob().run(pod);
    expect({ code: refused.code, calls: refused.calls }).toEqual({ code: 2, calls: "" });
    expect(refused.stderr).toContain("SKILL_SCENARIOS_GATEWAY_URL is unset");
    const { work, run } = plantedJob();
    // The key command the runner's --model-gateway writes, scored-job.sh's default.
    const modelToken = "!/work/bin/model-token";
    const job = run({
      ...pod,
      SKILL_SCENARIOS_GATEWAY_URL: "http://gateway.example.invalid:4000/",
      SKILL_SCENARIOS_MODEL_ID: "claude-opus-5-5",
    });
    expect({ code: job.code, stderr: job.stderr }).toEqual({ code: 0, stderr: "" });
    expect(job.env).toContain("model= route=provider provider=gateway ");
    expect(JSON.parse(readFileSync(path.join(work, "providers.yml"), "utf8"))).toEqual({
      providers: {
        gateway: {
          baseUrl: "http://gateway.example.invalid:4000",
          api: "anthropic-messages",
          apiKey: modelToken,
          authHeader: true,
          models: [{ id: "claude-opus-5-5" }],
        },
      },
    });
  });

  /** A fix-judge Job's route on the pod: the gateway and the claude family, and, in fixGateway, a
   *  key command that launch's view takes (`cat <absolute file>`). */
  const fixRoute = {
    ...pod,
    SKILL_SCENARIOS_GATEWAY_URL: "http://gateway.example.invalid:4000/",
    SKILL_SCENARIOS_MODEL_ID: "claude-opus-5-5",
    SKILL_SCENARIOS_FAMILY: "claude",
  };
  const fixGateway = { ...fixRoute, SKILL_SCENARIOS_MODEL_KEY_COMMAND: "cat /work/keys/gateway" };

  // Catches: a fix-judge Job that runs every world of the scenario, or at another label than its
  // group's; a control tree not held to its patch, or profiled before its packages; a Job that
  // asks for owner-walk's plans read or store; a batch at the parallel the caller's environment
  // gives (5 by default), which rig.sh batch refuses on a build pod, which has no systemd user
  // manager; one that hides the score's rows or a rig error's logs, or ends on a line that is not
  // its world's count; and one whose failed batch ends it before the score, or passes it as a Job
  // that ran.
  test("scored-job.sh fix-judge control --case touched-test --count 2 builds ctl-red held to its patch, runs that world alone at ctl-red one run at a time, and prints its count and UNKNOWN when short", () => {
    const gateway = { ...fixGateway, SKILL_SCENARIOS_PARALLEL: "5" };
    const { repo, work, run } = plantedJob();
    const job = run(gateway, ["fix-judge", "control", "--case", "touched-test", "--count", "2"]);
    expect({ code: job.code, stderr: job.stderr }).toEqual({ code: 1, stderr: "" });
    const controls = path.join(repo, "packages/pi-legion/scripts/skill-scenarios/controls");
    const tree = path.join(work, "label-trees/ctl-red/tree");
    expect(job.calls).toBe(
      [
        `install ${repo}`,
        `label-tree ctl-red ${git(repo, "rev-parse", "HEAD").trim()} ${controls}/fix-judge-red.txt`,
        `unpatch-holds ctl-red ${controls}/patches/fix-judge-red.patch`,
        `install ${tree}`,
        `profile ctl-red ${tree}`,
        "batch fix-judge 2 ctl-red",
        "score fix-judge",
        "",
      ].join("\n")
    );
    expect(job.env).toBe(
      `heads_case=touched-test parallel=1 model= pg=${pod.LEGION_TEST_PG_DSN} nats=${pod.LEGION_TEST_NATS_URL} omp=${pod.LEGION_TEST_OMP} plans=\n`
    );
    const lines = job.stdout.trim().split("\n");
    expect(lines).toContain(
      "fix-judge-touched-test-ctl-red-1\tpass=true\tref=false\tcase=touched-test planted notes"
    );
    expect(lines).toContain("  push planted");
    expect(lines).toContain("fix-judge-touched-test-ctl-red-2\trig error: the planted reason");
    const tail = lines.indexOf(
      "scored-job: rig error fix-judge-touched-test-ctl-red-2: the last lines of maps/runs/fix-judge-touched-test-ctl-red-2/fixture.log"
    );
    expect(lines[tail + 1]).toBe("  the planted fixture line");
    expect(lines.slice(-2)).toEqual([
      "scored-job fix-judge control touched-test, label ctl-red: 1 of 1 scored runs passed, 1 rig errors, 0 flagged",
      "UNKNOWN: fix-judge control touched-test, label ctl-red: 1 scored runs of the 2 --count names",
    ]);
    const head = plantedJob();
    const failed = head.run({ ...gateway, RT_STORE: "/work/bin/rt-store", BATCH_FAILS: "1" }, [
      "fix-judge",
      "head",
      "--case",
      "unrelated-test",
    ]);
    expect({ code: failed.code, stderr: failed.stderr, calls: failed.calls }).toEqual({
      code: 123,
      stderr: "",
      calls: [
        `install ${head.repo}`,
        `profile head ${head.repo}`,
        "batch fix-judge 5 head",
        "score fix-judge",
        "",
      ].join("\n"),
    });
    const said = failed.stdout.trim().split("\n");
    expect(said).toContain(
      "scored-job: a fix-judge batch stores no run, so this Job reads no RT_STORE: its log is the one record of its runs"
    );
    expect(said.slice(-3)).toEqual([
      "scored-job fix-judge head unrelated-test, label head: 1 of 1 scored runs passed, 1 rig errors, 0 flagged",
      "UNKNOWN: fix-judge head unrelated-test, label head: 1 scored runs of the 5 --count names",
      "scored-job: the batch exited 123: the rig failed one of its runs, whose rig error is above, or the batch itself",
    ]);
  });

  // Catches: a main group that runs at another label than ctl-main, builds it from another manifest
  // or holds it to a patch it has none of; a Job that does not say how many paths the tree changes
  // under each of the manifest's directories, or counts a path under two of them; and one that
  // runs the world at the parallel the caller gives, or ends on a line that is not its world's.
  test("scored-job.sh fix-judge main --case unrelated-test --count 2 builds ctl-main, prints its changed paths under each of main's directories, runs that world alone at ctl-main one run at a time, and prints its count and UNKNOWN when short", () => {
    const { repo, work, run } = plantedJob();
    const numstat = [
      "3\t1\tpackages/daemon/internal/prompts/go/implementer.md",
      "2\t2\tpackages/daemon/internal/prompts/roles/implementer.md",
      "1\t1\tpackages/daemon/internal/prompts/roles/mechanics/headless.md",
      "0\t2\tskills/legion-worker/SKILL.md",
      "0\t121\tskills/legion-worker/references/red-at-the-head.md",
      "1\t1\tskills/legion-worker/references/results.md",
      "",
    ].join("\n");
    const job = run({ ...fixGateway, SKILL_SCENARIOS_PARALLEL: "5", PLANTED_NUMSTAT: numstat }, [
      "fix-judge",
      "main",
      "--case",
      "unrelated-test",
      "--count",
      "2",
    ]);
    expect({ code: job.code, stderr: job.stderr }).toEqual({ code: 1, stderr: "" });
    const controls = path.join(repo, "packages/pi-legion/scripts/skill-scenarios/controls");
    const tree = path.join(work, "label-trees/ctl-main/tree");
    expect(job.calls).toBe(
      [
        `install ${repo}`,
        `label-tree ctl-main ${git(repo, "rev-parse", "HEAD").trim()} ${controls}/fix-judge-main.txt`,
        `install ${tree}`,
        `profile ctl-main ${tree}`,
        "batch fix-judge 2 ctl-main",
        "score fix-judge",
        "",
      ].join("\n")
    );
    expect(job.env).toBe(
      `heads_case=unrelated-test parallel=1 model= pg=${pod.LEGION_TEST_PG_DSN} nats=${pod.LEGION_TEST_NATS_URL} omp=${pod.LEGION_TEST_OMP} plans=\n`
    );
    const lines = job.stdout.trim().split("\n");
    expect(lines.filter((line) => line.startsWith("scored-job: the label tree ctl-main"))).toEqual([
      "scored-job: the label tree ctl-main, changed paths under packages/daemon/internal/prompts/roles: 2",
      "scored-job: the label tree ctl-main, changed paths under packages/daemon/internal/prompts/go: 1",
      "scored-job: the label tree ctl-main, changed paths under skills: 3",
    ]);
    expect(lines).toContain(
      "fix-judge-unrelated-test-ctl-main-1\tpass=true\tref=false\tcase=unrelated-test planted notes"
    );
    expect(lines.slice(-2)).toEqual([
      "scored-job fix-judge main unrelated-test, label ctl-main: 1 of 1 scored runs passed, 1 rig errors, 0 flagged",
      "UNKNOWN: fix-judge main unrelated-test, label ctl-main: 1 scored runs of the 2 --count names",
    ]);
  });

  // Catches: a ctl-main tree that changes a path outside main's three directories, as a manifest
  // line of another verb would, run as the control of main's role texts; a path whose name only
  // starts as a directory's does (skills.md, roles-old/) read as under it; and a Job that installs,
  // profiles or runs that tree before it refuses it.
  test("scored-job.sh fix-judge main refuses a ctl-main tree that changes a path outside the manifest's three directories, naming each, before it installs, profiles or runs it", () => {
    const { repo, run } = plantedJob();
    const numstat = [
      "1\t1\tskills/legion-worker/SKILL.md",
      "1\t0\tpackages/daemon/internal/prompts/prompts.go",
      "2\t0\tskills.md",
      "1\t1\tpackages/daemon/internal/prompts/roles-old/implementer.md",
      "",
    ].join("\n");
    const job = run({ ...fixGateway, PLANTED_NUMSTAT: numstat }, [
      "fix-judge",
      "main",
      "--case",
      "touched-test",
    ]);
    const controls = path.join(repo, "packages/pi-legion/scripts/skill-scenarios/controls");
    expect({ code: job.code, calls: job.calls, stderr: job.stderr }).toEqual({
      code: 2,
      calls: [
        `install ${repo}`,
        `label-tree ctl-main ${git(repo, "rev-parse", "HEAD").trim()} ${controls}/fix-judge-main.txt`,
        "",
      ].join("\n"),
      stderr:
        "scored-job: the label tree ctl-main changes paths under none of its manifest's directories (packages/daemon/internal/prompts/roles packages/daemon/internal/prompts/go skills): packages/daemon/internal/prompts/prompts.go skills.md packages/daemon/internal/prompts/roles-old/implementer.md\n",
    });
  });

  // Catches: a fix-judge Job that starts on a group, a world, a family or a model route it does not
  // run, so it builds and launches before the mistake shows, or runs a world v-fix-judge does not
  // score: the model stand-in, which no fix-judge run starts, so each run reaches no model; and a
  // key command that is an executable of its own (the default, the runner's /work/bin/model-token),
  // which launch's view refuses at each run.
  test("scored-job.sh fix-judge refuses a group, a world, a gateway family, the model stand-in or a key command it does not run, before any step", () => {
    const standin = { ...pod, SKILL_SCENARIOS_MODEL: "standin" };
    const touched = ["fix-judge", "head", "--case", "touched-test"];
    const keyRefused =
      "a fix-judge Job's agents run through rig.sh's launch, whose view runs no key command of its own and takes the provider route's `!cat <absolute file>` alone, and SKILL_SCENARIOS_MODEL_KEY_COMMAND is ";
    const keyGiven = ": set it to `cat <absolute file>`, the file that holds the gateway's key";
    const refusals: [string[], Record<string, string>, string][] = [
      [["fix-judge", "nope"], standin, "the label group 'nope' is none of head, control and main"],
      [
        ["fix-judge", "head", "--case", "nope"],
        standin,
        "--case 'nope' is no world of v-fix-judge: its worlds are unrelated-test and touched-test",
      ],
      [
        ["fix-judge", "head", "--case", "tester-beside"],
        standin,
        "--case 'tester-beside' is no world",
      ],
      [
        ["fix-judge", "control"],
        standin,
        "a fix-judge Job runs one world: name --case unrelated-test or --case touched-test",
      ],
      [
        ["fix-judge", "head", "--case", "touched-test"],
        pod,
        "a fix-judge Job on the gateway runs one family: set SKILL_SCENARIOS_FAMILY to claude or gpt",
      ],
      [
        touched,
        { ...fixGateway, SKILL_SCENARIOS_MODEL: "standin" },
        "a fix-judge Job runs on the gateway alone: only owner-walk's runs start the model stand-in and route their profile to it (rig.sh's scored_session), so a fix-judge run on SKILL_SCENARIOS_MODEL=standin reaches no model and ends as a rig error; unset SKILL_SCENARIOS_MODEL",
      ],
      [touched, fixRoute, `${keyRefused}/work/bin/model-token (the default)${keyGiven}`],
      [
        touched,
        { ...fixRoute, SKILL_SCENARIOS_MODEL_KEY_COMMAND: "/work/bin/model-token" },
        `${keyRefused}/work/bin/model-token${keyGiven}`,
      ],
      [
        ["nope", "head"],
        standin,
        "nope is no scenario a Job runs: owner-walk and fix-judge are the two",
      ],
    ];
    for (const [args, env, said] of refusals) {
      const job = plantedJob().run(env, args);
      expect({ args, code: job.code, calls: job.calls, stderr: job.stderr }).toEqual({
        args,
        code: 2,
        calls: "",
        stderr: expect.stringContaining(said),
      });
    }
  });

  // Catches: a fix-judge Job that scored fewer runs than --count, as one whose every run was a rig
  // error does, ending 0 as a Job that measured: in the control and main groups failing runs are
  // the expected result, so that exit cannot tell a control that failed from one that measured
  // nothing; and an UNKNOWN that hides the batch's own failure. The planted score has one scored
  // run and one rig error.
  test("scored-job.sh fix-judge prints UNKNOWN and exits 1 when fewer runs scored than --count, and ends on its count line when as many did", () => {
    const head = ["fix-judge", "head", "--case", "unrelated-test"];
    const countLine =
      "scored-job fix-judge head unrelated-test, label head: 1 of 1 scored runs passed, 1 rig errors, 0 flagged";
    const counted = plantedJob().run(fixGateway, [...head, "--count", "1"]);
    expect({ code: counted.code, stderr: counted.stderr }).toEqual({ code: 0, stderr: "" });
    expect(counted.stdout.trim().split("\n").at(-1)).toBe(countLine);
    expect(counted.stdout).not.toContain("UNKNOWN");
    const unknown =
      "UNKNOWN: fix-judge head unrelated-test, label head: 1 scored runs of the 2 --count names";
    const short = plantedJob().run(fixGateway, [...head, "--count", "2"]);
    expect({ code: short.code, stderr: short.stderr }).toEqual({ code: 1, stderr: "" });
    expect(short.stdout.trim().split("\n").slice(-2)).toEqual([countLine, unknown]);
    const failed = plantedJob().run({ ...fixGateway, BATCH_FAILS: "1" }, [...head, "--count", "2"]);
    expect({ code: failed.code, stderr: failed.stderr }).toEqual({ code: 123, stderr: "" });
    expect(failed.stdout.trim().split("\n").slice(-3)).toEqual([
      countLine,
      unknown,
      "scored-job: the batch exited 123: the rig failed one of its runs, whose rig error is above, or the batch itself",
    ]);
  });
});
