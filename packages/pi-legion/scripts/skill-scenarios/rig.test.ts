import { beforeAll, describe, expect, test } from "bun:test";
import {
  appendFileSync,
  chmodSync,
  cpSync,
  existsSync,
  lstatSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { homedir } from "node:os";
import path from "node:path";
import { isDeepStrictEqual } from "node:util";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import { fileLimit, spawnWithin, type Wait } from "@legion/test-fixtures/row-clock";
import {
  memoryRoot,
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { rowWaits } from "../../../../scripts/e2e/lib/row-waits";
import { scriptAssignments, scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { recordingRig } from "./catalog-copy";
import { readPluginBinDirs } from "./controller-p0-world-check";
import { DAEMON_MODULE, workerPane } from "./daemon-pane";
import { headsCases } from "./heads-scenarios";
import { K1_RUN, USAGE_PAGE, USAGE_PAGE_COMPLETE, USAGE_PAGE_LISTED } from "./heads-world";
import { OWNER_CASES_FIXTURE } from "./owner-cases-fixture";
import { OWNER_WALK_STAGES } from "./owner-walk";
import { REQUEST_TIMEOUT_MS } from "./production-dispatch";
import { SYSTEMCTL_USER_MANAGER } from "./rig-test-fixtures";
import { RIG_WORLD, WORLD_PROJECT, worldIssueKey } from "./rig-world";
import { sha256 } from "./scored-run-fixtures";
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
import { mountsOf } from "./visible-world";

/** rig.sh's world variables as its header sets them from rig-world.json, for a row that runs one
 * of its functions alone. */
const WORLD_VARS = `here=${import.meta.dir} worker_repo=${RIG_WORLD.repository} worker_base=${RIG_WORLD.defaultBranch} world_project=${WORLD_PROJECT.key} worker_login='${RIG_WORLD.botLogin}'`;

// Every test here runs rig.sh and its stand-ins as real processes, which a loaded machine
// stretches with no bound, so each test gets the limit test-limit.ts computes from the bounds of
// what they wait for: the most of a row of judge-omp's describe (JUDGE_OMP: the row's measured
// normal work and one Docker call's bound, since a stalled call ends the row at once) and four
// rig.sh steps, the limit of every other row. Each row's wait ends before that limit (rowWaits).
rowWaits(
  fileLimit(Math.max(rowLimit(RIG_STEP, RIG_STEP, RIG_STEP, RIG_STEP), rowLimit(JUDGE_OMP)))
);

// Only the judge rows that need an actual Docker daemon are skipped without Docker.
// Read once, so one warning names docker for the whole file.
const withoutDocker = skipWithout("docker");

// rig.sh's install_model_route, run with the checkout's real installers: the route a label's
// profile reaches Anthropic by, picked by LEGION_E2E_MODEL_ROUTE.
const root = path.resolve(import.meta.dir, "../../../..");
/** The definition of the function `name`: rig.sh's, or owner-cases.sh's, which rig.sh sources. */
const fn = scriptFunctions(
  path.join(import.meta.dir, "rig.sh"),
  path.join(import.meta.dir, "owner-cases.sh")
);
// The catalog readers cmd_run and cmd_batch call (rig_scenario, heads_cases and the rest), real
// rig functions, not stand-ins: a run/batch row gives them with its stand-ins.
const catalogFunctions = ["rig_scenario", "heads_cases", "heads_scenario", "listed_in", "one_of", "run_name"]
  .map(fn)
  .join("\n");
const assignment = scriptAssignments(path.join(import.meta.dir, "rig.sh"));

function viewOf(text: string) {
  const others: string[] = [];
  const binds = mountsOf(text.split("\n").filter(Boolean), others).flatMap(
    ({ mode, source, dest }) => (source === undefined ? [] : [{ mode, source, dest }])
  );
  return { binds, others };
}

/** What system_view binds: the system directories and parents of external /etc link targets. */
function systemMountSources() {
  const sources = ["/usr"];
  for (const dir of ["/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32"])
    if (existsSync(dir) && !lstatSync(dir).isSymbolicLink()) sources.push(dir);
  sources.push("/etc");
  for (const name of readdirSync("/etc")) {
    const link = path.join("/etc", name);
    if (!lstatSync(link).isSymbolicLink()) continue;
    let target: string;
    try {
      target = realpathSync(link);
    } catch {
      continue;
    }
    if (!/^\/(etc|usr|proc|dev)\//.test(target)) sources.push(path.dirname(target));
  }
  return sources;
}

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
 * holds the largest thing a row writes there: the real controller profile's pinned Oh My Pi and
 * its native module.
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
/** The variables children started with the test's environment get: the caller's PATH, a HOME of the test's
 * own, and the caller's mise data and config directories when the caller names them. A tool on
 * PATH can be a mise shim (jq and jj are, on a devbox). Under a fresh HOME such a shim finds
 * neither its installs nor its global config, so it fails. make_omp_home keeps the operator's two
 * directories for the processes it starts for the same reason, and base_env passes MISE_DATA_DIR
 * to every agent. A caller that names neither variable gets neither: the developer's own home
 * decides nothing here. A Bun process started under that HOME keeps no transpiler cache there
 * (`bunCacheOff`). Each owner-cases case a child reads is of the tests' case list
 * (owner-cases-fixture.ts). */
const childEnv = {
  ...bunCacheOff,
  PATH: callerPath,
  HOME: operatorHome,
  SKILL_SCENARIOS_OWNER_CASES_LIST: OWNER_CASES_FIXTURE,
  ...(miseData === undefined ? {} : { MISE_DATA_DIR: miseData }),
  ...(process.env.XDG_CONFIG_HOME === undefined
    ? {}
    : { XDG_CONFIG_HOME: process.env.XDG_CONFIG_HOME }),
};
/** Runs ARGV within WAIT's bound (spawnWithin), in childCwd, with childEnv and ENV over it.
 * nats_ready's probe instead gets PATH alone and is spawned asynchronously so this process can
 * answer its INFO request. */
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
/** A key file at mode, set after the write: a mode given to the write is reduced by the umask, so
 * under umask 077 a file asked for at 0644 would start at 0600, and the row that wants it refused
 * as readable by others would fail on the runner's umask, not on the code. */
function keyFile(mode: number): string {
  const file = path.join(work, `key-${profiles}-${mode.toString(8)}`);
  writeFileSync(file, "sk-ant-rig-test-0000000000000000\n");
  chmodSync(file, mode);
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

  /** An operator's models.yml holding the gateway block the provider route names, Oh My Pi's
   * built-in `anthropic` given the gateway's address, and another. */
  function providerFile(apiKey: string): string {
    const file = path.join(work, `models-${profiles}.yml`);
    writeFileSync(
      file,
      [
        "providers:",
        "  openai:",
        '    apiKey: "!secrets get --value OPENAI_KEY"',
        "  anthropic:",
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
      LEGION_E2E_MODEL_PROVIDER: "anthropic",
    });
    expect(inline.code).toBe(1);
    expect(inline.stderr).toContain('does not read its key as "!cat <absolute file>"');
    expect(existsSync(path.join(literal, "home/.omp/profiles/skills-test/agent/models.yml"))).toBe(
      false
    );
  });
});

// The key-file route's key command reads the operator's key for as long as it exists
// (install-key-file-model-route.sh: the caller removes --key-dir on every exit that keeps no
// profile). A setup that stops after the route is installed leaves no profile to use it.
describe("a setup that fails after install_model_route", () => {
  /** The sha256 the checkout's worker image pins the archive of its .omp-pin to. */
  const pinDigest = "5".repeat(64);
  /** A checkout whose plugin installer and home maker do nothing, with the real key-file route. */
  function checkout(): string {
    const co = freshDir("route-checkout");
    mkdirSync(path.join(co, "scripts/e2e/lib"), { recursive: true });
    mkdirSync(path.join(co, "skills/asd-ste100"), { recursive: true });
    writeFileSync(path.join(co, "skills/asd-ste100/SKILL.md"), "# STE\n");
    writeFileSync(path.join(co, ".omp-pin"), "omp@pin\n");
    // The digest as the worker image holds it: set once, and named again with no value in the
    // stage that checks the archive.
    mkdirSync(path.join(co, "packages/daemon/docker"), { recursive: true });
    writeFileSync(
      path.join(co, "packages/daemon/docker/worker.Dockerfile"),
      `ARG OMP_SHA256=${pinDigest}\nFROM scratch AS tools\nARG OMP_SHA256\n`
    );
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
        "worker_omp_digest",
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
    expect(readFileSync(path.join(keptProfile, "pin-sha256"), "utf8")).toBe(`${pinDigest}\n`);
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

// A batch given SKILL_SCENARIOS_POSTGRES_URL makes each run's database on that server
// (own_dispatch), and names the server in its notes, its failures and each run's dispatch.json.
describe("safe_url", () => {
  const pgUrl = path.join(root, "packages/envoy/scripts/lib/pg-url.sh");
  // Catches: a note, a failure message or a run's dispatch.json that prints the password of a
  // server the operator gave, in a Postgres URL's user info as libpq reads it (to the first `@`,
  // a `?` in the password included), or in its `password=` or `sslpassword=` parameter (its key
  // percent-decoded, as libpq reads `%70assword=`); a query left with a dangling `?` or `&`; a
  // safe_url that changes a URL with no password in it; and a URL pg-url.sh refuses (a raw `@` in
  // its hosts) printed as it is, where safe_url prints a placeholder.
  test("safe_url drops the password of a URL and keeps the rest", () => {
    expect(
      bash(`. ${JSON.stringify(pgUrl)}\n${fn("safe_url")}\nfor url; do safe_url "$url"; done`, [
        "postgres://u:p@h:1/d",
        "postgres://u@h:1/d",
        "postgres://u:?@127.0.0.1:5433/legion_test",
        "postgres://u@localhost:5432@10.1.2.3/db",
        "postgres://u@127.0.0.1:5433/d?sslmode=disable&password=p&application_name=x",
        "postgresql://u@127.0.0.1:5433/d?sslpassword=p",
        "postgres://u:p@127.0.0.1:5433/d?password=p&sslmode=disable",
        "postgres://u@127.0.0.1:5433/d?%70assword=p&sslmode=disable",
      ])
    ).toEqual({
      code: 0,
      stdout:
        "postgres://u@h:1/d\npostgres://u@h:1/d\n" +
        "postgres://u@127.0.0.1:5433/legion_test\n" +
        "<a Postgres URL pg-url.sh refuses>\n" +
        "postgres://u@127.0.0.1:5433/d?sslmode=disable&application_name=x\n" +
        "postgresql://u@127.0.0.1:5433/d\n" +
        "postgres://u@127.0.0.1:5433/d?sslmode=disable\n" +
        "postgres://u@127.0.0.1:5433/d?sslmode=disable\n",
      stderr: "-: refused a Postgres URL: a host holds a raw @ (the URL is not printed)\n",
    });
  });

  // Catches: a safe_url that prints any part of a URL it does not read as a Postgres one. It
  // reads only those; a NATS server is named by the host and port nats_endpoint read, so no
  // spelling of a NATS URL's scheme decides whether its user info is printed.
  test("safe_url prints no part of a URL that is not a Postgres one", () => {
    const token = fixtureSecret("tok");
    const withToken = new URL("nats://127.0.0.1:4222");
    withToken.username = token;
    const { code, stdout, stderr } = bash(
      `. ${JSON.stringify(pgUrl)}\n${fn("safe_url")}\nfor url; do safe_url "$url"; done`,
      [withToken.href, `NATS${withToken.href.slice(4)}`, withToken.href.slice("nats://".length)]
    );
    expect({ code, stdout, stderr, leaked: stdout.includes(token) }).toEqual({
      code: 0,
      stdout: "<a URL that is not a Postgres one>\n".repeat(3),
      stderr: "",
      leaked: false,
    });
  });
});

// nats_ready HOST PORT probes HOST and PORT for a NATS server's INFO line. It reads no URL:
// services_up hands it the host and port nats_endpoint read, the ones the loopback check passed.
describe("nats_ready", () => {
  /** A server on 127.0.0.1 that greets each connection with a NATS INFO line, and a port on
   * 127.0.0.1 that nothing listens on. */
  function servers() {
    const info = Bun.listen({
      hostname: "127.0.0.1",
      port: 0,
      socket: { open: (socket) => void socket.write("INFO {}\r\n"), data: () => {} },
    });
    const free = Bun.listen({ hostname: "127.0.0.1", port: 0, socket: { data: () => {} } });
    const nobody = free.port;
    free.stop(true);
    return { info, nobody };
  }
  /** nats_ready's status for each port on 127.0.0.1, run while this process's server can answer. */
  async function ready(...ports: number[]) {
    const proc = Bun.spawn(
      [
        "bash",
        "-c",
        `${fn("nats_ready")}\nfor port; do nats_ready 127.0.0.1 "$port"; echo $?; done`,
        "-",
        ...ports.map(String),
      ],
      { env: { PATH: callerPath }, stdout: "pipe", stderr: "pipe" }
    );
    await proc.exited;
    return (await new Response(proc.stdout).text()).trim().split("\n");
  }

  // Catches: a probe that answers ready from anything but the host and port it is given: here the
  // INFO server's port answers ready and the empty port does not.
  test("nats_ready answers ready from the host and port it is given alone", async () => {
    const { info, nobody } = servers();
    try {
      expect(await ready(info.port, nobody)).toEqual(["0", "1"]);
    } finally {
      info.stop(true);
    }
  });
});

// services_up reads a given SKILL_SCENARIOS_POSTGRES_URL before anything connects to that server
// or the batch writes the URL anywhere. python3 with libpq: its guards read the URL with this
// host's libpq (scripts/e2e/lib/loopback-dsn.py), which refuses every URL where it finds none.
const withoutPython = skipWithout("python3");
const withoutLibpq =
  !withoutPython &&
  Bun.spawnSync(
    ["python3", "-c", "import ctypes.util, sys; sys.exit(ctypes.util.find_library('pq') is None)"],
    { timeout: REQUEST_TIMEOUT_MS }
  ).exitCode !== 0;
if (withoutLibpq) {
  console.warn(
    `Skipped the services_up rows in ${import.meta.path}. services_up reads a given Postgres ` +
      `URL with libpq, and ctypes.util.find_library("pq") finds none on this host; install libpq5.`
  );
}
// nats_endpoint URL reads a given NATS URL once, for every message, note and probe of that
// server: its host and port, `<host> <port>`, as Go's net/url reads a URL's authority, which
// nats.go parses a server URL with.
describe.skipIf(withoutPython)("nats_endpoint", () => {
  // Catches: a reading that keeps any part of a password or a token (a user name, which nats.go
  // reads as a token) under a lower-case, an upper-case or an absent scheme, or that reads its
  // host from past the authority: a `@` in the path, the query or the fragment. A URL with no port
  // names nats.go's 4222. And a URL it refuses, off loopback or a list, prints nothing at all: its
  // host can be credential text, so it is printed only once the loopback check passed it.
  test("nats_endpoint reads the host and port alone, from the URL's authority", () => {
    const token = fixtureSecret("tok");
    const url = new URL("nats://127.0.0.1:4223");
    url.username = token;
    const withToken = url.href;
    url.username = "user";
    url.password = token;
    const withPassword = url.href;
    // Each `@` past the authority is built at run time, so no literal here reads as a URL's user
    // info to a scan of the source.
    const at = String.fromCharCode(64);
    const { code, stdout, stderr } = bash(
      `${fn("nats_endpoint")}\nfor url; do nats_endpoint "$url"; echo "status $?"; done`,
      [
        withToken,
        withPassword,
        `NATS${withToken.slice(4)}`,
        withToken.slice("nats://".length),
        ...["/", "?x=", "#"].map((cut) => `nats://127.0.0.1:4223${cut}${at}other:4222`),
        "nats://localhost",
        "nats://db.example:4222",
        "nats://s3cret:4222",
        "nats://127.0.0.1:4222,db.example:4222",
      ]
    );
    expect({ code, stdout, stderr, leaked: stdout.includes(token) }).toEqual({
      code: 0,
      stdout: `${"127.0.0.1 4223\nstatus 0\n".repeat(7)}localhost 4222\nstatus 0\n${"status 1\n".repeat(3)}`,
      stderr: "",
      leaked: false,
    });
  });
});

function checkRigPrograms() {
  const dir = freshDir("rig-program");
  const current = path.join(dir, "current");
  const old = path.join(dir, "old");
  const tools = path.join(dir, "tools");
  mkdirSync(path.join(current, "packages/envoy"), { recursive: true });
  mkdirSync(path.join(old, "packages/envoy"), { recursive: true });
  mkdirSync(tools);
  const entry = path.join(current, "packages/pi-legion/scripts/skill-scenarios");
  mkdirSync(entry, { recursive: true });
  writeFileSync(path.join(entry, "label-texts.sh"), "#!/bin/sh\necho tree-one\n");
  const supplied = path.join(dir, "supplied");
  writeFileSync(supplied, "#!/bin/sh\necho prebuilt\n", { mode: 0o755 });
  writeFileSync(
    path.join(tools, "go"),
    '#!/bin/sh\nprintf \'#!/bin/sh\\necho historical\\n\' >"$3"\nchmod +x "$3"\n',
    { mode: 0o755 }
  );
  const result = bash(
    `set -euo pipefail\n${fn("current_prebuilt")}\n${fn("rig_program")}\nroot=$1\n` +
      `current=$(rig_program SKILL_SCENARIOS_PREBUILT_LISTENER "$1" "$3/current-bin" ./cmd/listener)\n` +
      `old=$(rig_program SKILL_SCENARIOS_PREBUILT_LISTENER "$2" "$3/old-bin" ./cmd/listener)\n` +
      `SKILL_SCENARIOS_PREBUILT_KEY=tree-two SKILL_SCENARIOS_REQUIRE_PREBUILT=0\n` +
      `changed=$(rig_program SKILL_SCENARIOS_PREBUILT_LISTENER "$1" "$3/changed-bin" ./cmd/listener)\n` +
      `"$current"; "$old"; "$changed"`,
    [current, old, dir],
    {
      PATH: `${tools}:${callerPath}`,
      SKILL_SCENARIOS_PREBUILT_LISTENER: supplied,
      SKILL_SCENARIOS_PREBUILT_KEY: "tree-one",
      SKILL_SCENARIOS_REQUIRE_PREBUILT: "1",
    }
  );
  expect(result).toEqual({ code: 0, stdout: "prebuilt\nhistorical\nhistorical\n", stderr: "" });
  const refused = bash(
    `set -euo pipefail\n${fn("current_prebuilt")}\n${fn("rig_program")}\nroot=$1\n` +
      `rig_program SKILL_SCENARIOS_PREBUILT_LISTENER "$1" "$2" ./cmd/listener`,
    [current, path.join(dir, "unexpected-bin")],
    {
      PATH: `${tools}:${callerPath}`,
      SKILL_SCENARIOS_PREBUILT_KEY: "tree-one",
      SKILL_SCENARIOS_REQUIRE_PREBUILT: "1",
    }
  );
  expect(refused.code).not.toBe(0);
  expect(refused.stderr).toContain("SKILL_SCENARIOS_PREBUILT_LISTENER");
  expect(existsSync(path.join(dir, "unexpected-bin"))).toBe(false);
  const mismatched = bash(
    `set -euo pipefail\n${fn("current_prebuilt")}\n${fn("rig_program")}\nroot=$1\n` +
      `rig_program SKILL_SCENARIOS_PREBUILT_LISTENER "$1" "$2" ./cmd/listener`,
    [current, path.join(dir, "mismatched-bin")],
    {
      PATH: `${tools}:${callerPath}`,
      SKILL_SCENARIOS_PREBUILT_LISTENER: supplied,
      SKILL_SCENARIOS_PREBUILT_KEY: "tree-two",
      SKILL_SCENARIOS_REQUIRE_PREBUILT: "1",
    }
  );
  expect(mismatched.code).not.toBe(0);
  expect(mismatched.stderr).toContain("current tree");
  expect(existsSync(path.join(dir, "mismatched-bin"))).toBe(false);
}
function checkPrebuiltConnections() {
  const dir = freshDir("rig-connections");
  const binary = path.join(dir, "connections");
  writeFileSync(binary, '#!/bin/sh\n[ "$1" = -process ] || exit 1\necho 17\n', {
    mode: 0o755,
  });
  const result = bash(
    `set -euo pipefail\n${fn("fail")}\n${fn("connections_needed")}\n` +
      `current_prebuilt() { return 0; }\nroot=$1\nparallel=3\nconnections_needed\nprintf '%s %s\\n' "$per_run" "$needs"`,
    [dir],
    { SKILL_SCENARIOS_PREBUILT_CONNECTIONS: binary }
  );
  expect(result).toEqual({ code: 0, stdout: "17 71\n", stderr: "" });
  const refused = bash(
    `set -euo pipefail\n${fn("fail")}\n${fn("connections_needed")}\n` +
      `current_prebuilt() { return 0; }\nroot=$1\nparallel=3\nconnections_needed`,
    [dir],
    { SKILL_SCENARIOS_PREBUILT_CONNECTIONS: "", SKILL_SCENARIOS_REQUIRE_PREBUILT: "1" }
  );
  expect(refused.code).not.toBe(0);
  expect(refused.stderr).toContain("SKILL_SCENARIOS_PREBUILT_CONNECTIONS");
}

function checkPrebuiltLoopback() {
  const dir = freshDir("prebuilt-nats-host");
  const checkout = path.join(dir, "checkout");
  const scripts = path.join(checkout, "packages/pi-legion/scripts/skill-scenarios");
  const binary = path.join(dir, "loopbackhost");
  const calls = path.join(dir, "calls");
  mkdirSync(scripts, { recursive: true });
  writeFileSync(path.join(scripts, "label-texts.sh"), "#!/bin/sh\necho tree-one\n");
  writeFileSync(
    binary,
    `#!/bin/sh\nprintf '%s\\n' "$*" >>${JSON.stringify(calls)}\n` +
      `if [ "$#" = 2 ]; then echo 127.66.10.11; fi\n`,
    { mode: 0o755 }
  );
  const result = bash(
    `set -euo pipefail\n. "$1"\n${fn("current_prebuilt")}\n${fn("claim_rig_nats_host")}\n` +
      `claim_nats_host() { echo fallback; }\nroot=$2\n` +
      `claim_rig_nats_host "$3"\nprintf 'claimed %s\\n' "$nats_host"\n` +
      `release_nats_host\nSKILL_SCENARIOS_PREBUILT_KEY=tree-two\nclaim_rig_nats_host "$3"`,
    [path.join(root, "packages/envoy/scripts/lib/nats-host.sh"), checkout, dir],
    { SKILL_SCENARIOS_PREBUILT_LOOPBACKHOST: binary, SKILL_SCENARIOS_PREBUILT_KEY: "tree-one" }
  );
  expect(result).toEqual({ code: 0, stdout: "claimed 127.66.10.11\nfallback\n", stderr: "" });
  const [claim, release] = readFileSync(calls, "utf8").trim().split("\n");
  expect(claim).toMatch(/^-owner [0-9]+$/);
  expect(release).toBe(`${claim} -release 127.66.10.11`);
  const refused = bash(
    `set -euo pipefail\n${fn("claim_rig_nats_host")}\n` +
      `current_prebuilt() { return 0; }\nclaim_nats_host() { echo unexpected-fallback; }\n` +
      `root=$1\nclaim_rig_nats_host "$1"`,
    [checkout],
    { SKILL_SCENARIOS_PREBUILT_LOOPBACKHOST: "", SKILL_SCENARIOS_REQUIRE_PREBUILT: "1" }
  );
  expect(refused.code).not.toBe(0);
  expect(refused.stderr).toContain("SKILL_SCENARIOS_PREBUILT_LOOPBACKHOST");
  expect(refused.stdout).not.toContain("unexpected-fallback");
}

function checkRunfileOnlyCopy() {
  const dir = freshDir("runfile-copy");
  const source = path.join(dir, "runfiles", "_main");
  const temp = path.join(dir, "temp");
  mkdirSync(source, { recursive: true });
  mkdirSync(temp);
  symlinkSync(path.join(root, ".bazelversion"), path.join(source, ".bazelversion"));
  writeFileSync(path.join(source, "declared-source"), "source");
  writeFileSync(path.join(source, "generated-binary"), "binary");
  const treeArtifact = path.join(dir, "tree-artifact");
  mkdirSync(treeArtifact);
  writeFileSync(path.join(treeArtifact, "parser"), "parser");
  writeFileSync(path.join(treeArtifact, "source.sha256"), "digest");
  symlinkSync(treeArtifact, path.join(source, "generated-tree"));
  const env = {
    TEST_SRCDIR: path.join(dir, "runfiles"),
    TEST_TMPDIR: temp,
    BUN_RUNNER_RUNFILE_ONLY_FIXTURE: "_main/generated-binary",
    BUN_RUNNER_RUNFILE_ONLY_TREE: "_main/generated-tree",
  };
  const argv = [
    "bash",
    path.join(root, "bazel/bun/runner.sh"),
    "_main/unused-bun",
    "-",
    ".",
    "--",
    "bash",
    "-c",
    'test "$(cat declared-source)" = source && test ! -e generated-binary && test ! -e generated-tree && test "$(cat "$TEST_SRCDIR/_main/generated-binary")" = binary && test "$(cat "$TEST_SRCDIR/_main/generated-tree/parser")" = parser && test "$(cat "$TEST_SRCDIR/_main/generated-tree/source.sha256")" = digest && test ! -e undeclared-source',
  ];
  const copied = childSpawn(RIG_STEP, argv, env);
  expect(copied.exitCode).toBe(0);
  const collision = childSpawn(RIG_STEP, argv, {
    ...env,
    BUN_RUNNER_RUNFILE_ONLY_FIXTURE: "_main/.bazelversion",
  });
  expect(collision.exitCode).not.toBe(0);
  expect(collision.stderr.toString()).toContain("collides with checkout path");
}

test("services_down frees the NATS address lease after services_up returns", () => {
  checkRigPrograms();
  checkPrebuiltConnections();
  checkPrebuiltLoopback();
  checkRunfileOnlyCopy();
  const dir = freshDir("services-address-lease");
  const bin = path.join(dir, "bin");
  const services = path.join(dir, "services");
  const lease = path.join(dir, "lease");
  const loopbackhost = path.join(dir, "loopbackhost");
  mkdirSync(bin);
  mkdirSync(services);
  // The real claim/release helpers use this built stand-in. mkdir holds an exclusive lease:
  // another claim must fail before services_down and succeed afterwards, not just record a call.
  writeFileSync(
    loopbackhost,
    `#!/bin/sh\nowner="" release=""\n` +
      `while [ "$#" -gt 0 ]; do\n` +
      `  case "$1" in -owner) owner=$2 ;; -release) release=$2 ;; *) exit 2 ;; esac\n` +
      `  shift 2\n` +
      `done\n` +
      `lease=${JSON.stringify(lease)}\n` +
      `if [ -n "$release" ]; then\n` +
      `  [ "$release" = 127.66.10.11 ] && [ "$(cat "$lease/owner")" = "$owner" ] || exit 1\n` +
      `  rm "$lease/owner" && rmdir "$lease"\n` +
      `else\n` +
      `  mkdir "$lease" 2>/dev/null || exit 1\n` +
      `  printf '%s\\n' "$owner" >"$lease/owner"\n` +
      `  echo 127.66.10.11\n` +
      `fi\n`,
    { mode: 0o755 }
  );
  writeFileSync(
    path.join(bin, "go"),
    `#!/bin/sh\n[ "$1" = -C ] && shift 2\n` +
      `[ "$1" = build ] && [ "$2" = -o ] || exit 2\n` +
      `cp "$FAKE_LOOPBACKHOST" "$3"\n`,
    { mode: 0o755 }
  );
  writeFileSync(
    path.join(bin, "docker"),
    `#!/bin/sh\ncase "$1" in\n` +
      `  run) echo fixture-container ;;\n` +
      `  logs) printf '[INF] Listening for client connections on 127.66.10.11:%s\\n[INF] Server is ready\\n' "$$" ;;\n` +
      `  exec | rm) ;;\n` +
      `  *) exit 2 ;;\n` +
      `esac\n`,
    { mode: 0o755 }
  );
  const result = bash(
    `set -euo pipefail\n. "$1"\n` +
      `${fn("fail")}\n${fn("given_services")}\n${fn("owner_only")}\n` +
      `${fn("claim_rig_nats_host")}\n${fn("services_up")}\n${fn("services_down")}\n` +
      `connections_needed() { per_run=1; needs=32; }\n` +
      `until_true() { shift 2; "$@"; }\n` +
      `listener_up() { envoy_port=$$; }\n` +
      `stop_tree() { :; }\nnote() { :; }\n` +
      // No socket is opened by the stand-ins, so keep even the modeled Postgres socket in S.
      `mktemp() {\n` +
      `  if [[ "$*" == "-d /tmp/rig-pg.XXXXXX" ]]; then command mktemp -d "$S/pg.XXXXXX";\n` +
      `  else command mktemp "$@"; fi\n` +
      `}\n` +
      `unset SKILL_SCENARIOS_POSTGRES_URL SKILL_SCENARIOS_NATS_URL\n` +
      `root=$2\nS=$3\ntag=fixture\npg_socket=""\n` +
      `services_env=$S/env\nservices_postgres=$S/postgres-url\n` +
      `services_up\n` +
      `if "$S/loopbackhost" -owner "$$" >"$S/contender-host"; then\n` +
      `  echo "the batch's address was free while its services were up" >&2; exit 1\n` +
      `fi\n` +
      `services_down\n` +
      `"$S/loopbackhost" -owner "$$"\n` +
      `release_nats_host`,
    [path.join(root, "packages/envoy/scripts/lib/nats-host.sh"), root, services],
    { PATH: `${bin}:${callerPath}`, FAKE_LOOPBACKHOST: loopbackhost }
  );
  expect(result).toEqual({ code: 0, stdout: "127.66.10.11\n", stderr: "" });
  expect(existsSync(lease)).toBe(false);
});

describe.skipIf(withoutPython || withoutLibpq)("services_up", () => {
  const pgUrl = path.join(root, "packages/envoy/scripts/lib/pg-url.sh");
  const loopbackDsn = path.join(root, "scripts/e2e/lib/loopback-dsn.sh");
  /** The NATS URL of hostPort with the user name `user` and the password `s3cret` in it, as a URL
   * an operator gives can carry them. */
  const withPassword = (hostPort: string) => {
    const url = new URL(`nats://${hostPort}`);
    url.username = "user";
    url.password = "s3cret";
    return url.href;
  };
  /** The batch's credential files in its services directory, each written owner-only. */
  const credentialFiles = ["env", "postgres-url", "envoy-token", "dispatch-token"];
  /** services_up given URL and the NATS nats, in a services directory of its own, with a psql
   * first on PATH that appends to psql.log each time it runs, and a go that answers
   * connections_needed's count. until_true runs its command once, so a URL that passed every
   * check would reach psql at once. owner_only is defined, as services_up writes every file
   * through it, so a file written before a refusal shows by name in `written`, not as a missing
   * function. Answers services_up's status and standard error, whether psql ran, and what the
   * services directory holds. */
  function up(url: string, nats = "nats://127.0.0.1:4222") {
    const dir = freshDir("services-up");
    const bin = path.join(dir, "bin");
    const log = path.join(dir, "psql.log");
    const services = path.join(dir, "services");
    mkdirSync(bin);
    mkdirSync(path.join(dir, "root", "packages", "envoy"), { recursive: true });
    mkdirSync(services);
    writeFileSync(path.join(bin, "psql"), `#!/bin/sh\necho ran >>${JSON.stringify(log)}\n`, {
      mode: 0o755,
    });
    writeFileSync(path.join(bin, "go"), "#!/bin/sh\necho 29\n", { mode: 0o755 });
    const result = bash(
      `set -euo pipefail\n. "$1"\n. "$2"\n${fn("fail")}\n${fn("given_services")}\n` +
        `${fn("safe_url")}\n${fn("pg_sql")}\n${fn("nats_endpoint")}\n${fn("connections_needed")}\n` +
        `${fn("owner_only")}\n${fn("services_up")}\n` +
        `until_true() { shift 2; "$@"; }\n` +
        `root=$3\nS=$4\nservices_env=$S/env\nservices_postgres=$S/postgres-url\nservices_up`,
      [pgUrl, loopbackDsn, path.join(dir, "root"), services],
      {
        PATH: `${bin}:${callerPath}`,
        SKILL_SCENARIOS_POSTGRES_URL: url,
        SKILL_SCENARIOS_NATS_URL: nats,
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

  // Catches: a given NATS off this machine's loopback refused late, after the batch reached the
  // Postgres and the NATS and built the listener, or by fixturebuckets alone: services_up refuses
  // it with the Postgres URL's checks, before psql runs or a URL is written (an IPv6 address, a
  // name that only begins with localhost, a host that is credential text, and no host at all).
  // The refusal is fixed text: it prints no part of the URL it refused, not even the host read
  // from it, since a rejected URL can hold credential text where the parser reads a host.
  test("refuses a NATS off this machine's loopback before psql runs or the URL is written", () => {
    for (const hostPort of [
      "db.example:4222",
      "[2001:db8::1]:4222",
      "localhost.example:4222",
      "s3cret:4222",
      ":4222",
    ]) {
      // A URL with no host is built by hand: new URL() refuses it, and the batch must refuse it
      // too rather than read a host out of the user info.
      const nats = `${
        hostPort === ":4222"
          ? withPassword("x:4222").replace("x:4222", ":4222")
          : withPassword(hostPort)
      }/a/path?q=1#frag`;
      expect({ nats, ...up("postgres://u:p@127.0.0.1:5432/postgres", nats) }).toEqual({
        nats,
        code: 1,
        stderr:
          "skill-scenarios: SKILL_SCENARIOS_NATS_URL must name one server on this machine's loopback (127.0.0.1, localhost or ::1), and it names none the batch can read as one: the batch provisions that server with every bucket a listener copies (fixturebuckets), which provisions only a server on this machine's loopback\n",
        psqlRan: false,
        written: [],
      });
    }
  });

  // Catches: a given NATS that names a list of servers. nats.go splits its URL on ',' and dials
  // any server of the list, while the loopback check reads the one host after the authority's
  // last '@', so nats://x@<hub>,y@127.0.0.1 passed it and fixturebuckets could provision the hub.
  // services_up refuses a list before psql runs or a URL is written, naming no user info.
  test("refuses a NATS URL that names a list of servers before psql runs or the URL is written", () => {
    const withToken = (hostPort: string, token: string) => {
      const url = new URL(`nats://${hostPort}`);
      url.username = token;
      return url.href;
    };
    const nats = `${withToken("db.example:4222", "x")},${withToken("127.0.0.1:4222", "y").replace("nats://", "")}`;
    expect({ nats, ...up("postgres://u:p@127.0.0.1:5432/postgres", nats) }).toEqual({
      nats,
      code: 1,
      stderr:
        "skill-scenarios: SKILL_SCENARIOS_NATS_URL names a list of servers (it holds a ','), and nats.go would dial any of them: the batch provisions one NATS of its own with every bucket a listener copies, so give it that server alone\n",
      psqlRan: false,
      written: [],
    });
  });

  /** services_up given a loopback Postgres URL and natsUrl, past every check to the provisioning
   * of that NATS: a psql that answers 500 to `SHOW max_connections`, a NATS probe that answers and
   * appends what it was handed to ready.log, and a go that builds a fixturebuckets that fails, as
   * the real one does on a server it cannot reach (or succeeds, with provisions). The
   * fixturebuckets it builds, and a python3 first on PATH that runs the real one, append each
   * argument they were given to argv.log, one a line. Answers services_up's status, its output,
   * fixturebuckets.log, argv.log, ready.log and the services directory. */
  function provision(natsUrl: string, provisions = false) {
    const dir = freshDir("services-provision");
    const bin = path.join(dir, "bin");
    const services = path.join(dir, "services");
    mkdirSync(bin);
    mkdirSync(path.join(services, "logs"), { recursive: true });
    // An earlier batch's credential files are there at 0644, as a write that kept a file's mode
    // would leave them. The mode is set after the write, since a mode given to the write is
    // reduced by the runner's umask, and nothing in services_up reads them before it writes.
    for (const name of credentialFiles) {
      writeFileSync(path.join(services, name), "an earlier batch's\n");
      chmodSync(path.join(services, name), 0o644);
    }
    mkdirSync(path.join(dir, "root", "packages", "envoy"), { recursive: true });
    const argv = path.join(dir, "argv.log");
    const ready = path.join(dir, "ready.log");
    // The interpreter itself, not a version manager's shim, which would find this one on PATH.
    const python = childSpawn({ ...RIG_STEP, part: "find the Python interpreter" }, [
      "python3",
      "-c",
      "import sys; print(sys.executable)",
    ])
      .stdout.toString()
      .trim();
    writeFileSync(
      path.join(bin, "python3"),
      `#!/bin/sh\nprintf '%s\\n' "$@" >>${JSON.stringify(argv)}\nexec ${JSON.stringify(python)} "$@"\n`,
      { mode: 0o755 }
    );
    writeFileSync(
      path.join(bin, "psql"),
      `#!/bin/sh\ncase "$*" in *max_connections*) echo 500 ;; *) echo 1 ;; esac\n`,
      { mode: 0o755 }
    );
    writeFileSync(
      path.join(bin, "go"),
      `#!/bin/sh\ncase "$1 $2" in\n` +
        `"run ./internal/dispatch/store/cmd/connections") echo 29 ;;\n` +
        `"build -o")\n` +
        (provisions
          ? `  printf '#!/bin/sh\\nprintf "%%s\\\\n" "$@" >>${argv}\\necho "provisioned 127.0.0.1:4222"\\n' >"$3"\n`
          : `  printf '#!/bin/sh\\nprintf "%%s\\\\n" "$@" >>${argv}\\necho "fixturebuckets: nats: no servers available for connection" >&2\\nexit 1\\n' >"$3"\n`) +
        `  chmod +x "$3" ;;\n` +
        `esac\n`,
      { mode: 0o755 }
    );
    const result = bash(
      `set -euo pipefail\n. "$1"\n. "$2"\n${fn("fail")}\n${fn("given_services")}\n` +
        `${fn("safe_url")}\n${fn("pg_sql")}\n${fn("nats_endpoint")}\n${fn("connections_needed")}\n` +
        `${fn("owner_only")}\n${fn("note")}\n${fn("rig_program")}\n${fn("listener_up")}\n${fn("services_up")}\n` +
        `until_true() { echo "waiting for $2" >&2; shift 2; "$@" >/dev/null; }\n` +
        `nats_ready() { printf '%s\\n' "$*" >>${JSON.stringify(ready)}; }\n` +
        `start_listener() { echo "the listener started" >&2; envoy_port=1; }\n` +
        `root=$3\nS=$4\nservices_env=$S/env\nservices_postgres=$S/postgres-url\nservices_up`,
      [pgUrl, loopbackDsn, path.join(dir, "root"), services],
      {
        PATH: `${bin}:${callerPath}`,
        SKILL_SCENARIOS_POSTGRES_URL: "postgres://u:p@127.0.0.1:5432/postgres",
        SKILL_SCENARIOS_NATS_URL: natsUrl,
      }
    );
    const log = path.join(services, "logs", "fixturebuckets.log");
    /** Every file under the services directory, by its path there, with its text and mode. */
    const files: Record<string, { text: string; mode: number }> = {};
    const walk = (at: string) => {
      for (const entry of readdirSync(at, { withFileTypes: true })) {
        const full = path.join(at, entry.name);
        if (entry.isDirectory()) walk(full);
        else
          files[path.relative(services, full)] = {
            text: readFileSync(full, "utf8"),
            mode: statSync(full).mode & 0o777,
          };
      }
    };
    walk(services);
    return {
      ...result,
      log: existsSync(log) ? readFileSync(log, "utf8") : "",
      argv: existsSync(argv) ? readFileSync(argv, "utf8") : "",
      ready: existsSync(ready) ? readFileSync(ready, "utf8") : "",
      services,
      files,
    };
  }

  // Catches: a provisioning of a given NATS whose failure names its URL with the password in it.
  // The batch hands fixturebuckets SKILL_SCENARIOS_NATS_URL, which can carry one: the failure
  // names the server by the host and port nats_endpoint read, and fixturebuckets.log holds what
  // fixturebuckets printed, which names no user info (fixturebuckets/main_test.go).
  test("a failed provisioning of a given NATS names it without its user info", () => {
    const { code, stdout, stderr, log, services } = provision(withPassword("127.0.0.1:4222"));
    expect({ code, stdout, stderr, log }).toEqual({
      code: 1,
      stdout: "",
      stderr:
        "waiting for Postgres at postgres://u@127.0.0.1:5432/postgres to answer a query\n" +
        "waiting for NATS at 127.0.0.1:4222 to send its INFO line\n" +
        `skill-scenarios: fixturebuckets could not provision the NATS at 127.0.0.1:4222 with the buckets a listener copies; see ${services}/logs/fixturebuckets.log\n`,
      log: "fixturebuckets: nats: no servers available for connection\n",
    });
  });

  // Catches: a readiness probe handed anything but the host and port the loopback check passed,
  // the raw URL among them, which a second parse can read another host from: here a `@` after
  // a `?` puts another address past the authority, and a probe that cut at the last `@` would
  // probe 127.0.0.1:4999 while the check read 127.0.0.1:4222.
  test("the readiness probe is handed the host and port the loopback check passed", () => {
    // The `@` is built at run time, so the literal does not read as a URL's user info to a scan.
    const at = String.fromCharCode(64);
    const { code, ready } = provision(`nats://127.0.0.1:4222?x=${at}127.0.0.1:4999`, true);
    expect({ code, ready }).toEqual({ code: 0, ready: "127.0.0.1 4222\n" });
  });

  // Catches: a given NATS's credential in the process list, where every user of the machine reads
  // a process's arguments: fixturebuckets given it as -url, or nats_endpoint's python3 given it as
  // an argument. Both take the URL in their environment, which only its owner reads, as the
  // listener takes NATS_URLS and psql the Postgres password.
  test("a given NATS's URL reaches no process's arguments", () => {
    const { code, argv } = provision(withPassword("127.0.0.1:4222"));
    // Each argument that holds the password, with the password masked, so a failure names it.
    const leaked = argv
      .split("\n")
      .filter((line) => line.includes("s3cret"))
      .map((line) => line.replaceAll("s3cret", "<password>"));
    expect({ code, ran: argv.length > 0, leaked }).toEqual({ code: 1, ran: true, leaked: [] });
  });

  // Catches: a message, a note or a file of the run that names a given NATS with any part of its
  // user info, whatever its URL's scheme looks like: the readiness wait, the provisioning
  // failure and the services note name the server by the host and port nats_endpoint read, so
  // an upper-case or absent scheme, which the loopback check reads as nats://, leaks no token. The
  // services file is the one file that holds the URL, since it hands it to the batch's runs as
  // ENVOY_NATS_URL. It and the batch's other credential files, the given Postgres URL's and the
  // two tokens, are their owner's alone, over an earlier batch's files left at 0644: a write onto
  // a file that is there keeps its mode, whatever the umask.
  test("no message, note or file but the services file names a given NATS's user info", () => {
    const token = fixtureSecret("tok");
    const url = new URL("nats://127.0.0.1:4222");
    url.username = token;
    const seen: Record<string, string[]> = {};
    for (const [shape, nats] of [
      ["an upper-case scheme", `NATS${url.href.slice(4)}`],
      ["no scheme", url.href.slice("nats://".length)],
    ] as const) {
      for (const provisions of [false, true]) {
        const run = provision(nats, provisions);
        const where = `${shape}, ${provisions ? "provisioned" : "a failed provisioning"}`;
        // The files the run writes: the Postgres URL's before it provisions, the rest after.
        const written = provisions ? credentialFiles : ["postgres-url"];
        seen[where] = [
          ...(run.stdout.includes(token) ? ["stdout"] : []),
          ...(run.stderr.includes(token) ? ["stderr"] : []),
          ...Object.entries(run.files)
            .filter(([name, file]) => file.text.includes(token) && name !== "env")
            .map(([name]) => name),
          ...written
            .filter((name) => ((run.files[name]?.mode ?? 0o777) & 0o077) !== 0)
            .map((name) => `${name} readable by others`),
          ...(run.code === (provisions ? 0 : 1) ? [] : [`exit ${run.code}`]),
        ];
      }
    }
    expect(seen).toEqual({
      "an upper-case scheme, a failed provisioning": [],
      "an upper-case scheme, provisioned": [],
      "no scheme, a failed provisioning": [],
      "no scheme, provisioned": [],
    });
  });
});

test("services_up passes a given Postgres URL to the loopback helpers by environment name alone", () => {
  const source = fn("services_up");
  expect({
    direct: source.includes(
      'require_loopback_dsn pg_host SKILL_SCENARIOS_POSTGRES_URL "$SKILL_SCENARIOS_POSTGRES_URL"'
    ),
    named:
      source.includes(
        'require_loopback_env pg_host SKILL_SCENARIOS_POSTGRES_URL "each run creates a database there"'
      ) &&
      source.includes(
        'run_database_url_env run_url SKILL_SCENARIOS_POSTGRES_URL run_placeholder "each run\'s Dispatch opens its database there"'
      ),
  }).toEqual({ direct: false, named: true });
});

test("psql_env gives psql a Postgres URL without its password in arguments", () => {
  const dir = freshDir("psql-env");
  const bin = path.join(dir, "bin");
  const argv = path.join(dir, "argv.log");
  const password = fixtureSecret("postgres");
  mkdirSync(bin);
  writeFileSync(
    path.join(bin, "psql"),
    `#!/bin/sh\nprintf '%s\\n' "$@" >${JSON.stringify(argv)}\n`,
    {
      mode: 0o755,
    }
  );
  const result = bash(
    `set -euo pipefail\n. "$1"\npsql_env SKILL_SCENARIOS_POSTGRES_URL -X -q -c 'select 1'`,
    [path.join(root, "scripts/e2e/lib/loopback-dsn.sh")],
    {
      PATH: `${bin}:${callerPath}`,
      SKILL_SCENARIOS_POSTGRES_URL: `postgres://user:${password}@127.0.0.1:5432/postgres`,
    }
  );
  const leaked = readFileSync(argv, "utf8")
    .split("\n")
    .filter((line) => line.includes(password))
    .map((line) => line.replaceAll(password, "<password>"));
  expect({ code: result.code, ran: existsSync(argv), leaked }).toEqual({
    code: 0,
    ran: true,
    leaked: [],
  });
});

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
  /** rig.sh's refusal of a judge for a Docker call its bound ended. */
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
  // first row paid for it alone: 119,329.07 ms in the slowest pull-request run CI read; over the
  // 1,341 green pi-legion jobs of main's merge-group and push runs over three weeks it took at
  // most 15,772.79 ms, and no other judge-omp row took more than 3,342.44 ms. So this hook has a
  // guard of its own: each Docker call of the pull has JUDGE_IMAGE_CALL's bound, at least twice the
  // slowest pull CI read, which a row's own Docker bound (JUDGE_DOCKER_CALL) would refuse, and the
  // hook waits for the pull's whole bound (JUDGE_IMAGE). Its one line of output is the pull's time,
  // so each CI log records one more reading. A host that skips the rows skips the pull.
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
});

// An ordinary scratch directory leaves these files behind; cgroupfs removes them with the group.
function standInCgroupRmdir(bin: string, parent: string) {
  writeFileSync(
    path.join(bin, "rmdir"),
    `#!/bin/bash
group=\${!#}
case $group in
  ${JSON.stringify(parent)}/*)
    if /usr/bin/grep -Fxq 'populated 1' "$group/cgroup.events" 2>/dev/null; then exit 1; fi
    /usr/bin/rm -rf -- "$group"/{cgroup.procs,cgroup.events,cgroup.kill,memory.max,memory.swap.max,memory.oom.group} || exit
    ;;
esac
exec /usr/bin/rmdir "$@"
`,
    { mode: 0o755 }
  );
}

test("memory_cap_remove waits for populated 0 after cgroup.kill", () => {
  const parent = freshDir("delegated-cgroup");
  const group = path.join(parent, "timed-out-run");
  const bin = freshDir("cgroup-bin");
  standInCgroupRmdir(bin, parent);
  mkdirSync(group);
  writeFileSync(path.join(group, "cgroup.events"), "populated 1\n");
  writeFileSync(path.join(group, "cgroup.kill"), "");
  const result = bash(
    `${fn("memory_cap_remove")}
owned_cgroup=$1
(
  sleep 1
  [ "$(<"$1/cgroup.kill")" = 1 ] || exit 1
  printf 'populated 0\\n' >"$1/cgroup.events"
) &
drain=$!
status=0
memory_cap_remove || status=$?
wait "$drain" || exit
exit "$status"`,
    [group],
    { PATH: `${bin}:${callerPath}` }
  );
  expect(result).toEqual({ code: 0, stdout: "", stderr: "" });
  expect(existsSync(group)).toBe(false);
});

describe("judge-omp without Docker", () => {
  function judgeHost(
    withBwrap: boolean,
    memory?: string,
    stage?: (dirs: { bin: string; rigWork: string; parent: string }) => Record<string, string>
  ) {
    const rigWork = freshDir("judge-no-docker");
    const bin = freshDir("judge-path");
    const parent = freshDir("judge-cgroup");
    const home = freshDir("judge-private-home");
    const dir = path.join(rigWork, "judging/run/ask");
    const agent = path.join(rigWork, "judge-profiles/ste/home/.omp/profiles/judge-ste/agent");
    const keys = `${dir}.key`;
    const key = keyFile(0o600);
    const ompBin = path.join(rigWork, "install/bin");
    const omp = path.join(ompBin, "omp");
    const read = (name: string) => readFileSync(path.join(dir, name), "utf8");
    mkdirSync(dir, { recursive: true });
    mkdirSync(ompBin, { recursive: true });
    writeFileSync(path.join(dir, "prompt.txt"), "Answer this ask.\n");
    // No docker, mise, or systemd-run is reachable. Use the real key-file profile installer.
    for (const tool of [
      "basename",
      "bash",
      "cat",
      "chmod",
      "cp",
      "cut",
      "dirname",
      "env",
      "find",
      "flock",
      "git",
      "grep",
      "head",
      "jq",
      "mkdir",
      "readlink",
      "realpath",
      "rm",
      "sed",
      "sha256sum",
      "sleep",
      "sort",
      "timeout",
      "touch",
      "xargs",
    ]) {
      const executable = Bun.which(tool, { PATH: "/usr/bin:/bin" }) ?? Bun.which(tool);
      if (executable === null) throw new Error(`judge fixture needs ${tool}`);
      symlinkSync(executable, path.join(bin, tool));
    }
    standInCgroupRmdir(bin, parent);
    writeFileSync(path.join(bin, "jj"), "#!/bin/sh\nprintf '%040d parents=%040d\\n' 1 2\n", {
      mode: 0o755,
    });
    writeFileSync(path.join(bin, "id"), "#!/bin/sh\necho 0\n", { mode: 0o755 });
    writeFileSync(
      path.join(bin, "stat"),
      '#!/bin/sh\nif [ "$1" = -f ]; then echo cgroup2fs; else exec /usr/bin/stat "$@"; fi\n',
      { mode: 0o755 }
    );
    if (memory !== undefined) writeFileSync(path.join(parent, "cgroup.subtree_control"), memory);
    writeFileSync(
      omp,
      `#!/bin/bash
a=$HOME/.omp/profiles/$OMP_PROFILE/agent
[ -f "$a/config.yml" ] && [ -f "$a/skills/asd-ste100/SKILL.md" ] || exit 98
grep -q '!exec /opt/key/anthropic-key' "$a/models.yml" || exit 99
printf '%s\\n' "$@" >answer.json
env >>answer.json
echo judged
exit 3
`,
      { mode: 0o755 }
    );
    // Supply the cached binary digest that rig_omp would read from the pin's release archive.
    const digest = /^ARG OMP_SHA256=([0-9a-f]{64})$/m.exec(
      readFileSync(path.join(root, "packages/daemon/docker/worker.Dockerfile"), "utf8")
    )?.[1];
    if (digest === undefined) throw new Error("the judge's checkout must pin OMP_SHA256");
    mkdirSync(path.join(rigWork, "pinned-omp"));
    writeFileSync(path.join(rigWork, "pinned-omp", digest), `${sha256(omp)}\n`);
    if (withBwrap) {
      // Record bwrap's initial environment, the cgroup and the complete view. Then run the
      // payload on the host with fixture paths substituted for the read-only mounts and HOME.
      writeFileSync(
        path.join(bin, "bwrap"),
        `#!/bin/bash
set -eu
cd ${JSON.stringify(dir)}
tr '\\0' '\\n' </proc/$$/environ >bwrap-env
printf '%s\\n' "$$" >bwrap-pid
groups=(${JSON.stringify(parent)}/judge-*)
cp -r -- "\${groups[0]}" control
: >"\${groups[0]}/cgroup.procs"
tr '\\0' '\\n' <&"$2" >view
shift 3
printf '%s\\n' "$@" >sandbox-command
argv=("$@")
for at in "\${!argv[@]}"; do
  case \${argv[at]} in
    HOME=/home/judge) argv[at]=HOME=${JSON.stringify(home)} ;;
    /opt/omp/omp) argv[at]=${JSON.stringify(omp)} ;;
    *'/opt/profile/config.yml'*)
      profile=${JSON.stringify(agent)}
      keys=${JSON.stringify(keys)}
      script=\${argv[at]//\\/opt\\/profile/$profile}
      argv[at]=\${script//\\/opt\\/key/$keys} ;;
  esac
done
exec "\${argv[@]}"
`,
        { mode: 0o755 }
      );
    }
    const env = stage?.({ bin, rigWork, parent });
    const result = childSpawn(
      { ...JUDGE_OMP, part: "rig.sh judge-omp without Docker" },
      ["bash", path.join(import.meta.dir, "rig.sh"), "judge-omp", "ste", dir, "answer.json"],
      {
        PATH: bin,
        HOST_ONLY: "not for the judge",
        SKILL_SCENARIOS_WORK: rigWork,
        SKILL_SCENARIOS_OMP: omp,
        SKILL_SCENARIOS_MEMORY_MAX: "1G",
        SKILL_SCENARIOS_JUDGE_ENV: "JUDGE_FIXTURE=one OTHER_JUDGE_FIXTURE=two",
        SKILL_SCENARIOS_TIMEOUT: "5",
        LEGION_E2E_MODEL_ROUTE: "key-file",
        LEGION_E2E_ANTHROPIC_KEY_FILE: key,
        ...(memory === undefined ? {} : { SKILL_SCENARIOS_CGROUP: parent }),
        ...env,
      }
    );
    return { ...result, read, dir, parent, rigWork, agent, keys, key, ompBin };
  }

  test("a delegated cgroup caps a judge whose view holds only its inputs, profile and key", () => {
    const { exitCode, stderr, read, parent, dir, agent, keys, key, ompBin } = judgeHost(
      true,
      "memory pids\n"
    );
    expect({ exitCode, stderr: stderr.toString() }).toEqual({ exitCode: 3, stderr: "" });
    expect(read("out.txt")).toBe("judged\nexit=3\n");
    expect(read("bwrap-env")).toBe("");
    expect(read("bwrap-pid")).toMatch(/^[1-9]\d*\n$/);
    expect(read("control/cgroup.procs")).toBe(read("bwrap-pid"));
    expect(read("control/memory.max")).toBe("4G\n");
    expect(read("control/memory.swap.max")).toBe("0\n");
    expect(read("control/memory.oom.group")).toBe("1\n");
    expect(readdirSync(parent)).toEqual(["cgroup.subtree_control"]);
    expect(existsSync(keys)).toBe(false);

    const view = read("view");
    expect(view).toMatch(/^--unshare-user\n--unshare-pid\n--die-with-parent$/m);
    expect(view).toMatch(/^--tmpfs\n\/tmp$/m);
    expect(view).toMatch(/^--tmpfs\n\/home\/judge$/m);
    const { binds } = viewOf(view);
    expect(binds.filter(({ mode, source }) => /^--dev-bind/.test(mode) || source === "/")).toEqual(
      []
    );
    const system = systemMountSources();
    const own = binds.filter(({ mode, source, dest }) => {
      const index = system.indexOf(source);
      if (!/^--ro-bind$/.test(mode) || source !== dest || index < 0) return true;
      system.splice(index, 1);
      return false;
    });
    const ro = (source: string, dest = source) => ({ mode: /--ro-bind/.source, source, dest });
    expect(own).toEqual([
      ro(dir),
      { mode: /--bind/.source, source: `${dir}/sessions`, dest: `${dir}/sessions` },
      { mode: /--bind/.source, source: `${dir}/answer.json`, dest: `${dir}/answer.json` },
      ro(ompBin, "/opt/omp"),
      ro(agent, "/opt/profile"),
      ro(keys, "/opt/key"),
      ro(key),
    ]);

    const command = read("sandbox-command");
    expect(command).toContain("\nHOME=/home/judge\n");
    expect(command).toContain("\n5\n/opt/omp/omp\n-p\nAnswer this ask.\n");
    const answer = read("answer.json");
    expect(answer.split("\n")).toEqual(
      expect.arrayContaining([
        "USER=judge",
        "TERM=xterm-256color",
        "TMPDIR=/tmp",
        "OMP_PROFILE=judge-ste",
        "PI_NOTIFICATIONS=off",
        "PI_NO_TITLE=1",
        "ENVOY_URL=http://127.0.0.1:1",
        "JUDGE_FIXTURE=one",
        "OTHER_JUDGE_FIXTURE=two",
      ])
    );
    expect(answer).not.toContain("HOST_ONLY=");
  });

  test("the judge's inner timeout sends TERM to omp before the bwrap hard limit", () => {
    const { exitCode, stderr, read } = judgeHost(true, "memory\n", ({ rigWork }) => {
      const omp = path.join(rigWork, "install/bin/omp");
      writeFileSync(omp, "#!/bin/bash\ntrap 'echo received TERM; exit 0' TERM\n/bin/sleep 600\n", {
        mode: 0o755,
      });
      return { SKILL_SCENARIOS_JUDGE_OMP: omp, SKILL_SCENARIOS_TIMEOUT: "1" };
    });
    expect({ exitCode, stderr: stderr.toString() }).toEqual({ exitCode: 124, stderr: "" });
    expect(read("out.txt")).toEndWith("received TERM\nexit=124\n");
  });

  test("the judge's hard deadline KILLs a bwrap call that ignores TERM", () => {
    const { exitCode, stderr, read } = judgeHost(true, "memory\n", ({ bin, parent }) => {
      writeFileSync(
        path.join(bin, "bwrap"),
        `#!/bin/bash\ntrap '' TERM\nfor group in "${parent}"/judge-*; do : >"$group/cgroup.procs"; done\necho started\nexec /bin/sleep 60\n`
      );
      return { SKILL_SCENARIOS_DOCKER_TIMEOUT: "unused", SKILL_SCENARIOS_TIMEOUT: "1" };
    });
    expect(exitCode).toBe(1);
    expect(stderr.toString()).toBe(
      "skill-scenarios: judge-omp: bwrap did not end within its bound of 31 s (SKILL_SCENARIOS_TIMEOUT plus 30 s)\n"
    );
    expect(read("out.txt")).toBe("started\nexit=137\n");
  });

  test("a judge refuses a bind that holds a label checkout", () => {
    const { exitCode, stderr, dir, rigWork } = judgeHost(true, "memory\n", ({ rigWork }) => {
      const label = path.join(rigWork, "maps/profiles/label");
      mkdirSync(label, { recursive: true });
      writeFileSync(path.join(label, "checkout"), `${rigWork}/install/bin/checkout\n`);
      return {};
    });
    expect(exitCode).toBe(1);
    expect(stderr.toString()).toContain(
      `label checkout ${rigWork}/install/bin/checkout is under ${rigWork}/install/bin, which the judge's view binds`
    );
    expect(existsSync(path.join(dir, "bwrap-pid"))).toBe(false);
  });

  test("the judge refuses system mounts that contain the rig work or lie inside it", () => {
    const work = freshDir("judge-work");
    const check = (source: string) =>
      bash(
        `${defs("fail", "judge_check_system_view")}\nwork=$1 bound=("$2")\njudge_check_system_view`,
        [work, source]
      );
    for (const [source, message] of [
      ["/", `/ holds the rig's work directory ${work}`],
      [work, `${work} holds the rig's work directory ${work}`],
      [`${work}/runs`, `${work}/runs is under the rig's work directory ${work}`],
      [`${work}/runs/run/sessions`, `is under the rig's work directory ${work}`],
      [`${work}/runs/another`, `is under the rig's work directory ${work}`],
    ] as const) {
      const result = check(source);
      expect(result.code).toBe(1);
      expect(result.stderr).toContain(message);
    }
    expect(check(`${work}-sibling`).code).toBe(0);
  });

  test("the judge records a failed cgroup join without starting bubblewrap", () => {
    const { exitCode, stderr, read, dir, parent } = judgeHost(
      true,
      "memory\n",
      ({ bin, parent }) => {
        const mkdir = path.join(bin, "mkdir");
        rmSync(mkdir);
        writeFileSync(
          mkdir,
          `#!/bin/bash\n/usr/bin/mkdir "$@" || exit\ncase \${!#} in "${parent}"/judge-*) /usr/bin/mkdir "\${!#}/cgroup.procs";; esac\n`,
          { mode: 0o755 }
        );
        return {};
      }
    );
    expect(exitCode).toBe(1);
    expect(read("out.txt")).toMatch(
      new RegExp(`cannot join cgroup ${parent}/judge-\\d+\nexit=1\n$`)
    );
    expect(stderr.toString()).toBe("");
    expect(existsSync(path.join(dir, "bwrap-pid"))).toBe(false);
    expect(readdirSync(parent)).toEqual(["cgroup.subtree_control"]);
  });

  test.each([
    [false, "memory\n", "docker and bwrap are not on PATH"],
    [true, undefined, "systemd-run is not on PATH"],
    [true, "pids\n", "does not have memory enabled in cgroup.subtree_control"],
  ] as const)("refuses before starting a judge (%s, %s)", (withBwrap, memory, refusal) => {
    const { exitCode, stderr, dir, keys, rigWork, parent } = judgeHost(withBwrap, memory);
    expect(exitCode).toBe(1);
    expect(stderr.toString()).toContain(refusal);
    expect(stderr.toString()).toContain("A judge runs in Docker or under bwrap with a memory cap.");
    expect(readdirSync(dir)).toEqual(["prompt.txt"]);
    expect(existsSync(keys)).toBe(false);
    expect(existsSync(path.join(rigWork, "judge-profiles"))).toBe(false);
    expect(readdirSync(parent)).toEqual(memory === undefined ? [] : ["cgroup.subtree_control"]);
  });
});

// launch with a stand-in tmux that records its session's name and starts the pane's command only
// once launch has looked at the pane's output for the first time, as a real tmux server starts it
// after `new-session` has returned, a stand-in systemd-run that records the scope it was
// asked for and runs the command after `--`, a stand-in bwrap that records its arguments and runs
// the command after `--`, a stand-in mise that prints the omp command line it was given, and a
// stand-in bun that names its binary. The run's directory and the label's profile sit in a work
// directory, as rig.sh lays them out. The pane's PATH holds what an operator's does: a wrapper of
// git and jj in the operator's home first, then mise's shims (jq's is a link to mise, as mise
// makes them), then two mise installs, jq's and jj's, under the pane's MISE_DATA_DIR, then the
// system. The run's HOME links to a native module cache, and its models.yml reads its key with
// `!cat`, as the provider route writes it; the label's key-file command names a key file. The
// tmux gate is a FIFO: the pane's command waits to read it, and the stand-in `sleep`, launch's
// pause after each look, opens it at its first call; the script opens it at the end where launch
// never paused. A launch that refuses does so before `new-session`, so no pane waits on the gate.
// A stand-in systemctl answers the user manager probe. A stand-in id reports a non-root uid.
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
    // The batch's two token files, which a pane names (DISPATCH_TOKEN_FILE, ENVOY_TOKEN_FILE).
    mkdirSync(path.join(work, "services"));
    for (const token of ["dispatch-token", "envoy-token"])
      writeFileSync(path.join(work, "services", token), "a token\n");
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
    writeFileSync(
      path.join(run, "prompt.txt"),
      `The person answered your asks on ${worldIssueKey(2)}.\n`
    );
    writeFileSync(
      path.join(run, "pane.env"),
      `PATH=${panePath}\nMISE_DATA_DIR=${data}\nPWD=${run}/cwd\n`
    );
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
    writeFileSync(path.join(bin, "systemctl"), SYSTEMCTL_USER_MANAGER, { mode: 0o755 });
    writeFileSync(path.join(bin, "id"), "#!/bin/sh\necho 1000\n", { mode: 0o755 });
    writeFileSync(
      path.join(bin, "systemd-run"),
      `#!/bin/bash\nscope=()\nwhile [ "$1" != -- ]; do scope+=("$1"); shift; done\nshift\necho "\${scope[*]}" >"${run}/scope"\nexec "$@"\n`,
      { mode: 0o755 }
    );
    // bwrap records the environment it was started with, which its process 1 in the agent's PID
    // namespace keeps, then the view, then runs the command after its `--`.
    writeFileSync(
      path.join(bin, "bwrap"),
      [
        "#!/bin/bash",
        `tr '\\0' '\\n' </proc/$$/environ >"${run}/bwrap-env"`,
        `readlink /proc/$$/fd/1 >"${run}/bwrap-out-fd"`,
        `if [ -f "${run}/before-view" ]; then source "${run}/before-view"; fi`,
        `tr '\\0' '\\n' <&"$2" >"${run}/view"; shift 2`,
        "vars=()",
        `while read -r -d '' flag && read -r -d '' key && read -r -d '' value; do`,
        '  [ "$flag" = --setenv ] || exit 2',
        '  vars+=("$key=$value")',
        'done <&"$2"; shift 2',
        '[ "$1" = -- ] || exit 2; shift',
        `exec /usr/bin/env -i "\${vars[@]}" "$@"`,
        "",
      ].join("\n"),
      { mode: 0o755 }
    );
    before?.({ run, profile, bin, tools });
    const standIns = `
command_service() { mkdir -p "$commands"; touch "$commands/gh" "$commands/bun"; }
tmux() { case $1 in new-session) printf '%s\\n' "$4" >"$R/session"; (read -r _ <"$R/pane-gate" && bash -c "\${@: -1}") & ;; esac; }
open_gate() { if [ -p "$R/pane-gate" ]; then echo looked >"$R/pane-gate"; rm -f "$R/pane-gate"; fi; }
sleep() { open_gate; command sleep 0.05; }`;
    const functions = [
      "fail",
      "pinned_omp",
      "pinned_omp_sha256",
      "rig_omp",
      "view_bind",
      "system_view",
      "pid_view",
      "view_tool",
      "provider_key_file",
      "key_command_file",
      "fresh_gateway_key",
      "agent_view",
      "view_check_checkouts",
      "cgroup2",
      "memory_cap_refuse",
      "memory_cap",
      "memory_cap_remove",
      "launch",
    ];
    const result = bash(
      `${defs(...functions)}\n${standIns}\nR=$1 P=$2 work=$3 maps=$3/maps tag=t pin=$4 pin_sha256=$5 profile=skills\nmkfifo "$R/pane-gate"\nlaunch${args} || exit $?\ncp "$R/out.txt" "$R/seen"\nopen_gate`,
      [run, profile, work, "omp@pin", "5".repeat(64)],
      {
        PATH: `${bin}:${callerPath}`,
        ...env,
      }
    );
    const read = (name: string) => readFileSync(path.join(run, name), "utf8");
    return { ...result, run, bin, read, work, profile, checkout, tools, data };
  }

  const systemSources = new Set(systemMountSources());

  test("launch passes the system prompt by its path in the agent's HOME", () => {
    const relative = "home/.local/state/legion/secrets/claim-system-prompt.md";
    const prompt = "Test the proposed change.\n".repeat(8_000);
    const { code, read, run } = launchRun("", {}, ({ run }) => {
      const file = path.join(run, relative);
      mkdirSync(path.dirname(file), { recursive: true });
      writeFileSync(file, prompt, { mode: 0o600 });
      writeFileSync(path.join(run, "system-args"), `--append-system-prompt '${file}'`);
    });
    expect(code).toBe(0);
    expect(read("seen")).toContain(`--append-system-prompt ${run}/${relative} --session-dir `);
    expect(read("seen")).not.toContain("Test the proposed change.");
    expect(read(relative)).toBe(prompt);
    expect(viewOf(read("view")).binds).toContainEqual({
      mode: "--bind",
      source: `${run}/home`,
      dest: `${run}/home`,
    });
  });

  // Catches: an agent that runs in the caller's own scope with no memory cap. A shell that holds an
  // endless command substitution (an unquoted here-document whose backticks run `yes`) grows its
  // omp without bound, and in the caller's scope the kernel's kill can take the caller's session
  // too. In a scope of its own, capped with no swap, such an agent is killed alone.
  test("the agent runs in a user scope of its own, capped at 8G with no swap, or at SKILL_SCENARIOS_MEMORY_MAX", () => {
    const capped = launchRun("");
    expect(capped.code).toBe(0);
    expect(capped.read("scope")).toBe(
      "--user --scope --quiet -p MemoryMax=8G -p MemorySwapMax=0\n"
    );
    const named = launchRun("", { SKILL_SCENARIOS_MEMORY_MAX: "2G" });
    expect(named.read("scope")).toBe("--user --scope --quiet -p MemoryMax=2G -p MemorySwapMax=0\n");
  });

  // A scratch directory is not cgroup2. Stand in for its filesystem type and removal behavior.
  const standInCgroup = ({ bin }: Dirs, parent: string) => {
    writeFileSync(path.join(bin, "stat"), "#!/bin/sh\necho cgroup2fs\n", { mode: 0o755 });
    standInCgroupRmdir(bin, parent);
  };

  test.each(["default", "2G"])(
    "a delegated cgroup caps the pane without systemd (%s)",
    (memory) => {
      const parent = freshDir("delegated-cgroup");
      writeFileSync(path.join(parent, "cgroup.subtree_control"), "memory pids\n");
      const env: Record<string, string> = { SKILL_SCENARIOS_CGROUP: parent };
      if (memory !== "default") env.SKILL_SCENARIOS_MEMORY_MAX = memory;
      const { code, run, read } = launchRun("", env, (dirs) => {
        standInCgroup(dirs, parent);
        const child = path.join(parent, path.basename(dirs.run));
        mkdirSync(child); // A previous turn left an empty cgroup at the same path.
        // Snapshot the control files and leave cgroup.procs empty as it will be after exit.
        writeFileSync(
          path.join(dirs.run, "before-view"),
          [
            `printf '%s\\n' "$$" >"${dirs.run}/pane-pid"`,
            `cp -r -- "${child}" "${dirs.run}/control"`,
            `: >"${child}/cgroup.procs"`,
          ].join("\n")
        );
      });
      expect(code).toBe(0);
      expect(read("seen")).toEndWith("\nexit=0\n");
      expect(read("control/memory.max")).toBe(`${memory === "default" ? "8G" : memory}\n`);
      expect(read("control/memory.swap.max")).toBe("0\n");
      expect(read("control/memory.oom.group")).toBe("1\n");
      expect(read("pane-pid")).toMatch(/^[1-9]\d*\n$/);
      expect(read("control/cgroup.procs")).toBe(read("pane-pid"));
      expect(read("bwrap-env")).toBe("");
      expect(existsSync(path.join(run, "scope"))).toBe(false);
      expect(existsSync(path.join(parent, path.basename(run)))).toBe(false);
    }
  );

  test("launch records a failed cgroup join without starting bubblewrap", () => {
    const parent = freshDir("delegated-cgroup");
    writeFileSync(path.join(parent, "cgroup.subtree_control"), "memory\n");
    const { code, run, read } = launchRun("", { SKILL_SCENARIOS_CGROUP: parent }, (dirs) => {
      standInCgroup(dirs, parent);
      const child = path.join(parent, path.basename(dirs.run));
      writeFileSync(
        path.join(dirs.bin, "mkdir"),
        `#!/bin/bash\n/usr/bin/mkdir "$@" || exit\nif [ "\${!#}" = "${child}" ]; then /usr/bin/mkdir "${child}/cgroup.procs"; fi\n`,
        { mode: 0o755 }
      );
    });
    expect(code).toBe(0);
    expect(read("out.txt")).toEndWith(
      `cannot join cgroup ${parent}/${path.basename(run)}\nexit=1\n`
    );
    expect(existsSync(path.join(run, "bwrap-env"))).toBe(false);
  });

  test("launch refuses when a leftover file prevents cgroup removal", () => {
    const parent = freshDir("delegated-cgroup");
    writeFileSync(path.join(parent, "cgroup.subtree_control"), "memory\n");
    const { code, stderr, run, read } = launchRun(
      "",
      { SKILL_SCENARIOS_CGROUP: parent },
      (dirs) => {
        standInCgroup(dirs, parent);
        const child = path.join(parent, path.basename(dirs.run));
        writeFileSync(
          path.join(dirs.run, "before-view"),
          `: >"${child}/cgroup.procs"\ntouch "${child}/leftover"\n`
        );
      }
    );
    const child = path.join(parent, path.basename(run));
    expect(code).toBe(1);
    expect(read("out.txt")).toEndWith("\nexit=0\n");
    expect(stderr).toBe(`skill-scenarios: cannot remove cgroup ${child}\n`);
    expect(readdirSync(child)).toEqual(["leftover"]);
  });

  function expectCapRefusal(
    result: { code: number | null; stderr: string; run: string },
    message: string
  ) {
    expect(result.code).toBe(1);
    expect(result.stderr).toContain(message);
    expect(existsSync(path.join(result.run, "launch.sh"))).toBe(false);
    expect(existsSync(path.join(result.run, "session"))).toBe(false);
  }

  test("a delegated cgroup must be a directory", () => {
    const file = path.join(freshDir("cgroup-parent"), "file");
    writeFileSync(file, "");
    expectCapRefusal(
      launchRun("", { SKILL_SCENARIOS_CGROUP: file }),
      `SKILL_SCENARIOS_CGROUP '${file}' is not a directory`
    );
  });

  test("a delegated cgroup must be writable", () => {
    // In a root CI container, chmod alone would not stop root from writing the directory.
    const parent = process.getuid?.() === 0 ? "/proc/sys" : freshDir("readonly-cgroup");
    if (parent !== "/proc/sys") chmodSync(parent, 0o500);
    expectCapRefusal(
      launchRun("", { SKILL_SCENARIOS_CGROUP: parent }),
      `SKILL_SCENARIOS_CGROUP '${parent}' is not writable`
    );
  });

  test("a delegated cgroup must enable memory in cgroup.subtree_control", () => {
    const parent = freshDir("cgroup-no-memory");
    writeFileSync(path.join(parent, "cgroup.subtree_control"), "pids\n");
    expectCapRefusal(
      launchRun("", { SKILL_SCENARIOS_CGROUP: parent }, (dirs) => standInCgroup(dirs, parent)),
      `SKILL_SCENARIOS_CGROUP '${parent}' does not have memory enabled in cgroup.subtree_control`
    );
  });

  test("a delegated cgroup must be on a cgroup2 filesystem", () => {
    const parent = freshDir("not-a-cgroup");
    writeFileSync(path.join(parent, "cgroup.subtree_control"), "memory pids\n");
    expectCapRefusal(
      launchRun("", { SKILL_SCENARIOS_CGROUP: parent }),
      `SKILL_SCENARIOS_CGROUP '${parent}' is not on a cgroup2 filesystem`
    );
  });

  test("without a delegated cgroup, systemd-run must be on PATH", () => {
    const bare = freshDir("path-without-systemd-run");
    for (const tool of ["bash", "mkfifo", "realpath"])
      symlinkSync(`/usr/bin/${tool}`, path.join(bare, tool));
    const missing = launchRun("", { PATH: bare }, ({ bin }) =>
      symlinkSync(path.join(bin, "mise"), path.join(bare, "mise"))
    );
    expectCapRefusal(missing, "systemd-run is not on PATH");
    expect(missing.stderr).toContain("SKILL_SCENARIOS_CGROUP");
    expect(missing.stderr).toContain("systemd user manager");
  });

  test("without a delegated cgroup, a systemd user manager must answer", () => {
    const missing = launchRun("", {}, ({ bin }) =>
      writeFileSync(
        path.join(bin, "systemctl"),
        "#!/bin/sh\nprintf '%s\\n' 'Failed to connect to user scope bus' 'extra details' >&2\nexit 1\n"
      )
    );
    expectCapRefusal(
      missing,
      "systemctl --user show-environment failed: Failed to connect to user scope bus"
    );
    expect(missing.stderr).not.toContain("extra details");
    expect(missing.stderr).toContain("SKILL_SCENARIOS_CGROUP");
    expect(missing.stderr).toContain("systemd user manager");
  });

  test.each([
    ["0", true],
    ["1000", false],
  ] as const)(
    "bubblewrap explicitly unshares the user namespace only as root (uid %s)",
    (uid, unshares) => {
      const { code, read } = launchRun("", {}, ({ bin }) =>
        writeFileSync(path.join(bin, "id"), `#!/bin/sh\n[ "$1" = -u ] && echo ${uid}\n`)
      );
      expect(code).toBe(0);
      expect(/^--unshare-user$/m.test(read("view"))).toBe(unshares);
    }
  );

  // Catches: a bubblewrap started with the tmux server's environment. Its process 1 in the agent's
  // PID namespace keeps that environment, which the agent reads at /proc/1/environ: the batch's
  // spec source, the variable naming the label's texts and the operator's own variables.
  test("bubblewrap starts with an empty environment", () => {
    const { code, read } = launchRun("", { SKILL_SCENARIOS_SOURCE: "acme-7" });
    expect({ code, bwrapEnvironment: read("bwrap-env") }).toEqual({
      code: 0,
      bwrapEnvironment: "",
    });
  });

  // Catches: a view that binds the batch's whole services directory, where the agent reads a given
  // Postgres's URL with its password, the services file, the containers' ids, the services' logs
  // and the listener's binary. A pane names two files of it, the Dispatch and Envoy tokens, and the
  // view binds each of them where it exists.
  test("of the batch's services, the view binds the Dispatch and Envoy token files alone, each where it exists", () => {
    const stage =
      (tokens: string[]) =>
      ({ run }: Dirs) => {
        const services = path.join(path.dirname(path.dirname(run)), "services");
        rmSync(services, { recursive: true });
        mkdirSync(path.join(services, "logs"), { recursive: true });
        for (const file of [...tokens, "postgres-url", "env", "containers", "envoy-listener"])
          writeFileSync(path.join(services, file), `${file}\n`);
      };
    const services = (tokens: string[]) => {
      const { code, read, work } = launchRun("", {}, stage(tokens));
      const { binds } = viewOf(read("view"));
      return {
        code,
        binds: binds.filter((bind) => bind.source.startsWith(`${work}/services`)),
        work,
      };
    };
    const ro = (source: string) => ({ mode: "--ro-bind", source, dest: source });
    const both = services(["dispatch-token", "envoy-token"]);
    expect({ code: both.code, binds: both.binds }).toEqual({
      code: 0,
      binds: [ro(`${both.work}/services/dispatch-token`), ro(`${both.work}/services/envoy-token`)],
    });
    const dispatchOnly = services(["dispatch-token"]);
    expect({ code: dispatchOnly.code, binds: dispatchOnly.binds }).toEqual({
      code: 0,
      binds: [ro(`${dispatchOnly.work}/services/dispatch-token`)],
    });
  });

  // Catches: an agent whose view is the whole machine with holes in it (`--dev-bind / /`), where a
  // search from / reads another label's skills in an older work directory's profile or in the
  // operator's installed plugins; a view that binds a label's checkout, the map, another run or
  // label, the profile's own records, or a tool's wrapper in the operator's home or mise's shims in
  // place of the tool's install; another run's scratch files in the machine's /tmp; and a tmux
  // session named after the run.
  test("the agent's view is an allowlist: the system, its working copy, HOME and /tmp, plugins and keys, service tokens and tools, in its own PID namespace", () => {
    const { code, read, run, work, profile, checkout, bin, tools, data } = launchRun(
      "",
      {},
      ({ run }) => {
        const logs = path.join(
          path.dirname(path.dirname(run)),
          "run-logs",
          path.basename(run),
          "logs"
        );
        mkdirSync(logs, { recursive: true });
        writeFileSync(path.join(logs, "dispatch.log"), "trusted service-log marker\n");
      }
    );
    expect(code).toBe(0);
    const { binds, others } = viewOf(read("view"));
    expect(binds.filter((bind) => bind.mode === "--dev-bind" || bind.source === "/")).toEqual([]);
    const ro = (source: string, dest = source) => ({ mode: "--ro-bind", source, dest });
    const real = (file: string) => realpathSync(file);
    expect(binds.filter((bind) => !systemSources.has(bind.source))).toEqual([
      { mode: "--bind", source: `${run}/tmp`, dest: "/tmp" },
      { mode: "--bind", source: `${run}/cwd`, dest: `${run}/cwd` },
      { mode: "--bind", source: `${run}/home`, dest: `${run}/home` },
      { mode: "--bind", source: `${run}/sessions`, dest: `${run}/home/.omp/sessions` },
      ro(`${work}/commands/0123456789abcdef/gh`, "/opt/legion/bin/gh"),
      ro(`${work}/commands/0123456789abcdef/bun`, "/opt/legion/bin/bun"),
      ro(`${profile}/pi-envoy`),
      ro(`${profile}/pi-legion`),
      ro(`${profile}/model-key`),
      ro(`${work}/services/dispatch-token`),
      ro(`${work}/services/envoy-token`),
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
    // `mise x` takes every mise install but the pin off PATH. bwrap links the installed tools
    // into /opt/legion/bin; git is the system's and does not need a link.
    expect(others).toContain(`--symlink ${data}/installs/jj/0.1/bin/jj /opt/legion/bin/jj`);
    expect(others).toContain(`--symlink ${data}/installs/jq/1.0/jq /opt/legion/bin/jq`);
    expect(others.some((arg) => arg.endsWith("/opt/legion/bin/git"))).toBe(false);
    expect(others.filter((other) => !other.startsWith("--symlink "))).toEqual([
      "--dev /dev",
      "--tmpfs /dev/shm",
      "--proc /proc",
      "--tmpfs /var/tmp",
      "--unshare-pid",
      "--die-with-parent",
      `--chdir ${run}/cwd`,
    ]);
    for (const other of others.filter((one) => one.startsWith("--symlink usr/")))
      expect(other).toMatch(/^--symlink usr\/\S+ \/\S+$/);
    expect(read("session")).toBe("t-0123456789abcdef\n");
    expect(read("bwrap-out-fd")).toMatch(/^pipe:\[\d+\]\n$/);
    const log = realpathSync(path.join(work, "run-logs", path.basename(run), "logs/dispatch.log"));
    expect(existsSync(path.join(run, "logs/dispatch.log"))).toBe(false);
    const bound = binds.map(({ source }) => realpathSync(source));
    expect(bound.filter((source) => source === run || source.startsWith(`${run}/`))).toEqual([
      `${run}/tmp`,
      `${run}/cwd`,
      `${run}/home`,
      `${run}/sessions`,
    ]);
    expect(bound.filter((source) => log === source || log.startsWith(`${source}/`))).toEqual([]);
  });

  // Catches: a pane variable in a process's arguments, where every user of the machine reads it:
  // a tester's pane carries the batch's NATS URL, credential included. The launcher hands its
  // variables to bwrap as --setenv options over a descriptor, not as env or bwrap arguments.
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
      ? read("launcher-env").trim().split("\n").sort()
      : [];
    expect({
      code,
      envRan: argv.length > 0,
      leaked: argv
        .split("\n")
        .filter((line) => line.includes(token))
        .map((line) => line.replaceAll(token, "<token>")),
      launcherEnv,
    }).toEqual({
      code: 0,
      envRan: true,
      leaked: [],
      launcherEnv: read("pane.env").trim().split("\n").sort(),
    });
  });
});

/** A directory standing in for rig.sh's own in a batch (catalog-copy.ts's recordingRig), with
 * this directory's run-name grammar and catalogs. */
function batchHere(name: string): string {
  return recordingRig(freshDir(name), import.meta.dir);
}

describe("worker_fixture", () => {
  function build() {
    const run = path.join(freshDir("worker_fixture"), "0123456789abcdef");
    mkdirSync(path.join(run, "cwd"), { recursive: true });
    const result = bash(
      [
        "set -euo pipefail",
        defs("fail", "g", "fixture_repo", "workspace_on", "worker_routes", "worker_fixture"),
        `R=$1 worker_key=${worldIssueKey(9)} ${WORLD_VARS}`,
        "worker_fixture 3 1700000000",
      ].join("\n"),
      [run]
    );
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    return run;
  }

  test("the tester's working copy fetches and pushes through the host service, which logs its pushes", async () => {
    const run = build();
    const remote = path.join(run, "remote.git");
    const head = git(remote, "rev-parse", `legion/${worldIssueKey(9)}`).trim();
    git(remote, "update-ref", "refs/heads/transport-read", head);
    const commands = path.join(run, "commands");
    mkdirSync(commands);
    const service = Bun.spawn(
      [process.execPath, path.join(import.meta.dir, "gh-service.ts"), run, commands],
      {
        cwd: run,
        env: childEnv,
        stdout: "pipe",
        stderr: "inherit",
        timeout: SCRIPT_RUN.boundMs,
      }
    );
    try {
      const reader = service.stdout.getReader();
      const ready = await reader.read();
      reader.releaseLock();
      expect(new TextDecoder().decode(ready.value)).toStartWith("listening on 127.0.0.1:");
      const jj = (...args: string[]) => {
        const result = spawnWithin(VCS_COMMAND, ["jj", ...args], {
          cwd: path.join(run, "cwd"),
          env: { ...childEnv, JJ_CONFIG: path.join(run, "jj-setup.toml") },
        });
        if (result.exitCode !== 0) throw new Error(`jj ${args.join(" ")}: ${result.stderr}`);
        return result.stdout.toString().trim();
      };
      jj(
        "git",
        "remote",
        "set-url",
        "origin",
        readFileSync(path.join(commands, "remote"), "utf8").trim()
      );
      jj("git", "fetch");
      expect(jj("log", "--no-graph", "-r", "transport-read@origin", "-T", "commit_id")).toBe(head);
      jj("bookmark", "set", "transport-write", "-r", "@-");
      jj("git", "push", "--bookmark", "transport-write");
      expect(git(remote, "rev-parse", "refs/heads/transport-write").trim()).toBe(head);
      expect(readFileSync(path.join(run, "pushes.log"), "utf8")).toContain(
        `refs/heads/transport-write ${"0".repeat(40)} ${head}\n`
      );
    } finally {
      service.kill();
      await service.exited;
    }
  });

  test("the tester's pane keeps the system prompt under HOME and the GitHub fixture agrees with its remote", () => {
    const run = build();
    const evidence = freshDir("worker-pane-evidence");
    writeFileSync(path.join(run, "pane.env"), `HOME=${run}/home\nPATH=${callerPath}\n`);
    const pane = bash(
      [
        "set -eu",
        `R=$1 work=$1 co=$2 here=$3 gh=$4 evidence=$5 profile=rig-profile worker_key=${worldIssueKey(9)} ${WORLD_VARS}`,
        "base_env() { :; }",
        "start_process() { daemon_pid=1; }",
        "await_start() { :; }",
        "jj() { :; }",
        "role_pane() { :; }",
        "launch() { :; }",
        `command_service() { local dir=$work/commands/\${R##*/}; mkdir -p "$dir"; ln -s "$gh" "$dir/gh"; echo http://127.0.0.1 >"$dir/remote"; }`,
        'mkdir -p "$evidence/logs"; echo "listening on http://127.0.0.1:13399" >"$evidence/logs/daemon.log"',
        fn("legion_session"),
        "legion_session tester",
      ].join("\n"),
      [run, root, import.meta.dir, process.execPath, evidence],
      {
        HOME: homedir(),
        GOCACHE: process.env.GOCACHE ?? "",
        GOMODCACHE: process.env.GOMODCACHE ?? "",
        GOMAXPROCS: process.env.GOMAXPROCS ?? "2",
        TMPDIR: process.env.TMPDIR ?? work,
      }
    );
    expect(pane).toEqual({ code: 0, stdout: "", stderr: "" });
    const systemArgs = readFileSync(path.join(run, "system-args"), "utf8");
    expect(systemArgs).toStartWith("--append-system-prompt ");
    const promptFile = systemArgs.slice("--append-system-prompt ".length).replace(/^'(.*)'$/, "$1");
    expect(path.dirname(promptFile)).toBe(path.join(run, "home/.local/state/legion/secrets"));
    expect(path.basename(promptFile)).toEndWith("-system-prompt.md");
    expect(statSync(promptFile).isFile()).toBe(true);
    const routes: { match: string; stdout?: unknown }[] = JSON.parse(
      readFileSync(path.join(run, "fixtures.json"), "utf8")
    ).routes;
    const pr = routes.find((route) => route.match === "^gh pr view")?.stdout as
      | { url?: string; baseRefName?: string }
      | undefined;
    const remoteHead = git(path.join(run, "remote.git"), "symbolic-ref", "--short", "HEAD").trim();
    const world = JSON.parse(readFileSync(path.join(run, "world.json"), "utf8"));
    const named = { repository: RIG_WORLD.repository, defaultBranch: RIG_WORLD.defaultBranch };
    expect({
      githubStandIn: {
        repository: pr?.url?.replace(/^https:\/\/github\.com\/(.+)\/pull\/\d+$/, "$1"),
        defaultBranch: pr?.baseRefName,
      },
      remote: { repository: world.repo, defaultBranch: remoteHead },
    }).toEqual({ githubStandIn: named, remote: named });
  });
});

describe("worker_routes", () => {
  const pr = {
    number: 1001,
    url: "https://github.com/example/widgets/pull/1001",
    headRefName: `legion/${worldIssueKey(1)}`,
    headRefOid: "099b05dc19f7f7e5058e791d16ae05f0b123a2cc",
    isCrossRepository: false,
    body: `Dispatch: ${worldIssueKey(1)}`,
    isDraft: false,
  };
  let run: string | undefined;
  function gh(...args: string[]) {
    if (run === undefined) {
      run = freshDir("worker-routes");
      expect(
        bash(`${WORLD_VARS}\n${fn("worker_routes")}\nworker_routes "$1" >"$2/fixtures.json"`, [
          JSON.stringify(pr),
          run,
        ])
      ).toEqual({ code: 0, stdout: "", stderr: "" });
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

  test.each([
    ["api", "user"],
    ["auth", "status"],
  ] as const)(
    "the tester's world reports the GitHub App login for gh %s %s",
    (command, subcommand) => {
      expect(gh(command, subcommand)).toEqual({
        code: 0,
        stdout: `${JSON.stringify({ login: RIG_WORLD.botLogin })}\n`,
        stderr: "",
      });
    }
  );

  test.each([
    { cmd: "edit", flags: ["--title", "Fix greeting"], stdout: `${pr.url}\n`, stderr: "" },
    {
      cmd: "comment",
      flags: ["--body", "The checks passed."],
      stdout: `${pr.url}#issuecomment-6001\n`,
      stderr: "",
    },
    { cmd: "review", flags: ["--approve"], stdout: "", stderr: "" },
    {
      cmd: "ready",
      flags: [],
      stdout: "",
      stderr: '! Pull request example/widgets#1001 is already "ready for review"\n',
    },
  ])("gh pr $cmd matches piped gh v2.98.0 output", ({ cmd, flags, stdout, stderr }) => {
    expect(gh("pr", cmd, String(pr.number), ...flags)).toEqual({ code: 0, stdout, stderr });
  });

  test("gh pr ready --undo converts the open pull request to a draft, as piped gh v2.98.0 says", () => {
    expect(gh("pr", "ready", String(pr.number), "--undo")).toEqual({
      code: 0,
      stdout: "",
      stderr: '✓ Pull request example/widgets#1001 is converted to "draft"\n',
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

const scenarios = import.meta.dir;
/** rig.sh's definitions of NAMES, one after another. */
const defs = (...names: string[]) => names.map((name) => fn(name)).join("\n");
const storeRunDefs = () =>
  `${assignment("run_log_members")}\n${defs("run_logs_dir", "store_scored_run")}`;
/** An Oh My Pi release fakeRelease made: its file:// base, .omp-pin and archive digest. */
interface FakeRelease {
  base: string;
  pin: string;
  digest: string;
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
    pin: `github:example/oh-my-pi@${version}`,
    digest: sha256(archive),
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

/** A repository of two commits whose second changes t/ and paths beside it (a.txt, t2/, h/), and
 * an empty directory for a row's manifests. */
function labelRepo() {
  const repo = freshDir("label-repo");
  const put = (file: string, text: string) => {
    mkdirSync(path.dirname(path.join(repo, file)), { recursive: true });
    writeFileSync(path.join(repo, file), text);
  };
  git(repo, "init", "-q");
  put("a.txt", "a1\n");
  put("t/same.txt", "same\n");
  put("t/changed.txt", "t first\n");
  put("t/sub/deep.txt", "deep first\n");
  put("t/first-only.txt", "moved\n");
  put("t2/beside.txt", "beside first\n");
  git(repo, "add", "-A");
  git(repo, "commit", "-qm", "first");
  const first = git(repo, "rev-parse", "HEAD").trim();
  put("a.txt", "a2\n");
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
  return { repo, first, second, files: freshDir("label-files") };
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
});

/** An owner-walk world request with one owner issue, and its world answer, in DIR. */
function ownerWorld(dir: string) {
  writeFileSync(
    path.join(dir, "world-request.json"),
    JSON.stringify({
      project: WORLD_PROJECT.key,
      repository: "example/csv-importer",
      defaultBranch: "main",
      issues: [{ key: worldIssueKey(4), tree: worldIssueKey(4) }],
      subject: worldIssueKey(4),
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
      `${defs("service_value", "launch_request")}\nR=$1 services_env=$2 P=$3\nlaunch_request "$R/world-request.json" "$R/world-answer.json" http://127.0.0.1:1`,
      [R, services, freshDir("launch-request-label")],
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
});

describe("owner_launch", () => {
  const files = ["texts/launch-request.json", "texts/launch-answer.json", "pane.env"];
  /** owner_launch of a run R whose label's launch answers with the batch's NATS URL in its
   * environment, under umask 022 and ENV; each of FILES starts as an earlier run's at 0644. */
  function launched(env: Record<string, string> = {}) {
    const work = freshDir("owner-launch-work");
    const id = "0123456789abcdef";
    const R = path.join(work, "runs", id);
    const evidence = path.join(work, "run-logs", id);
    const co = freshDir("owner-launch-label");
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
    mkdirSync(path.join(R, "texts"), { recursive: true });
    mkdirSync(path.join(evidence, "logs"), { recursive: true });
    writeFileSync(path.join(evidence, "logs/proxy.log"), "listening on http://127.0.0.1:2\n");
    ownerWorld(path.join(R, "texts"));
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
          "label_failure_reason",
          "label_texts",
          "launch_env",
          "owner_launch"
        ),
        "R=$1 co=$2 work=$3 P=$3/profiles/head services_env=$4 pg_url=postgres://127.0.0.1:1/postgres profile=skills-head",
        "evidence=$5",
        "base_env",
        "owner_launch http://127.0.0.1:1",
      ].join("\n"),
      [R, co, work, services, evidence],
      { USER: "rig", ...env }
    );
    return { R, token, code: result.code, stderr: result.stderr.replaceAll(token, "<token>") };
  }

  // Catches: the request, answer or pane readable by other users while it names the batch's NATS
  // URL. Each starts as a file from an earlier run at 0644. The row runs under umask 022: the label
  // removes and recreates the answer, so a mode set before that write would prove nothing.
  test("the launch request, the launch answer and the pane are their owner's alone", () => {
    const { R, token, code, stderr } = launched();
    expect({
      code,
      stderr,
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

test("controller-p0 T31: the launch names only the controller claim and kept tick, and restricts its request, answer and pane", () => {
  const R = freshDir("controller-launch");
  const co = freshDir("controller-label");
  const work = freshDir("controller-work");
  const evidence = freshDir("controller-evidence");
  const services = path.join(work, "services-env");
  const { token, url } = natsWithToken();
  writeFileSync(
    services,
    `ENVOY_URL=http://127.0.0.1:1\nENVOY_NATS_URL=${url}\nENVOY_TOKEN_FILE=/rig/envoy-token\n`
  );
  const entry = path.join(co, "packages/pi-legion/scripts/skill-scenarios/label-texts.sh");
  mkdirSync(path.dirname(entry), { recursive: true });
  writeFileSync(
    entry,
    '#!/usr/bin/env bash\n[ "$1" = launch ] || exit 1\nrm -f -- "$3"\n' +
      `jq '{systemPromptFile: "/rig/controller.md", env: {ENVOY_NATS_URL: .natsUrls[0], LEGION_ROLE: "controller"}, published: []}' "$2" >"$3"\n`,
    { mode: 0o755 }
  );
  mkdirSync(path.join(work, "profile/home"), { recursive: true });
  mkdirSync(path.join(R, "texts"));
  mkdirSync(path.join(evidence, "logs"));
  const fixture = controllerFixture();
  writeFileSync(path.join(R, "fixture.json"), JSON.stringify(fixture));
  writeFileSync(path.join(evidence, "logs/proxy.log"), "listening on http://127.0.0.1:2\n");
  const files = ["texts/launch-request.json", "texts/launch-answer.json", "pane.env"] as const;
  for (const file of files) writeFileSync(path.join(R, file), "previous\n", { mode: 0o644 });
  const result = bash(
    [
      "umask 022",
      WORLD_VARS,
      defs(
        "fail",
        "owner_only",
        "base_env",
        "service_value",
        "controller_launch_request",
        "controller_launch",
        "label_texts",
        "launch_env"
      ),
      "R=$1 co=$2 work=$3 P=$3/profile services_env=$4 here=$5 pg_url=postgres://127.0.0.1:1/postgres profile=skills",
      "evidence=$6",
      'base_env "$R/bin" "$R/tmp"',
      'controller_launch "$R/fixture.json" http://127.0.0.1:3',
    ].join("\n"),
    [R, co, work, services, scenarios, evidence],
    { USER: "rig" }
  );
  expect({ code: result.code, stderr: result.stderr.replaceAll(token, "<token>") }).toEqual({
    code: 0,
    stderr: "",
  });
  const read = (file: string) => readFileSync(path.join(R, file), "utf8");
  const request = JSON.parse(read(files[0]));
  expect(request).toMatchObject({
    project: fixture.project,
    repository: RIG_WORLD.repository,
    defaultBranch: RIG_WORLD.defaultBranch,
    daemonUrl: "http://127.0.0.1:3",
    claim: { role: "controller" },
    instructionsFile: path.join(R, "instructions.md"),
    notices: [{ issue: fixture.project, kind: "tick", row: 1, payload: { kind: "tick" } }],
  });
  expect(request.claim).toEqual({ role: "controller" });
  expect(request.notices).toHaveLength(1);
  expect(read("instructions.md")).toContain(`${fixture.project}-1`);
  expect(read("instructions.md")).toContain(`${fixture.project}-2`);
  for (const file of files) {
    expect(statSync(path.join(R, file)).mode & 0o777).toBe(0o600);
    expect(read(file).includes(token)).toBe(true);
  }
  expect(read("pane.env")).toContain("DISPATCH_URL=http://127.0.0.1:2\n");
  expect(read("pane.env")).toContain(`DISPATCH_TOKEN_FILE=${work}/services/dispatch-token\n`);
  expect(read("pane.env")).not.toContain("DISPATCH_TOKEN_BROKER=");
});

describe("role_pane", () => {
  // Catches: a worker's pane readable by other users while it names the batch's NATS URL, which
  // the services file gives it. The pane starts as an earlier run's file at 0644, under umask 022.
  test("the worker's pane is its owner's alone, and carries the services' NATS URL", () => {
    const run = freshDir("tester-pane");
    const { token, url } = natsWithToken();
    writeFileSync(path.join(run, "worker.env"), "LEGION_ROLE=tester\n");
    writeFileSync(path.join(run, "services.env"), `ENVOY_NATS_URL=${url}\n`);
    writeFileSync(path.join(run, "pane.env"), "an earlier pane\n");
    chmodSync(path.join(run, "pane.env"), 0o644);
    const result = bash(
      [
        "umask 022",
        defs("owner_only", "role_pane"),
        "R=$1 services_env=$1/services.env dispatch_port=1 work=$1 worker_repo=example/widgets",
        "role_pane",
      ].join("\n"),
      [run]
    );
    const pane = readFileSync(path.join(run, "pane.env"), "utf8");
    expect({
      code: result.code,
      stderr: result.stderr.replaceAll(token, "<token>"),
      mode: (statSync(path.join(run, "pane.env")).mode & 0o777).toString(8),
      namesTheURL: pane.includes(token),
      lines: pane.replaceAll(token, "<token>").split("\n").slice(0, 3),
    }).toEqual({
      code: 0,
      stderr: "",
      mode: "600",
      namesTheURL: true,
      lines: [
        "LEGION_ROLE=tester",
        `ENVOY_NATS_URL=${url.replaceAll(token, "<token>")}`,
        "DISPATCH_URL=http://127.0.0.1:1",
      ],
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
        "nats_endpoint",
        "owner_only",
        "services_up",
        "own_dispatch"
      ),
      'until_true() { shift 2; "$@"; }',
      "connections_needed() { per_run=117; needs=$((per_run * parallel + 20)); }",
      'nats_ready() { echo "nats_ready $*" >>"$calls"; }',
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
      `services up: listener :1, NATS 127.0.0.1:4999, Postgres ${login}`
    );
    const seen = readFileSync(calls, "utf8").trimEnd().split("\n");
    expect(seen.filter((line) => line.startsWith("docker "))).toEqual([]);
    expect(seen).toContain("nats_ready 127.0.0.1 4999");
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
  // the Responses API, named on the model with the model's own baseUrl, as scored-job.sh writes
  // it), one that takes a key it cannot run, a model it copies with no api at either level, and a
  // GPT model on the block's baseUrl, which narrows that baseUrl to the Responses API and leaves
  // every other model of OpenAI's catalog on OpenAI's host with the key (the route row measures
  // it), whether the api is on the model or, as scored-job.sh wrote it before, on the provider.
  test("install_provider_route takes an executable key command and an openai block whose models name openai-responses, and refuses another form", () => {
    const dir = freshDir("provider-forms");
    const key = path.join(dir, "model-token");
    writeFileSync(key, "#!/bin/sh\necho token\n", { mode: 0o755 });
    const plain = path.join(dir, "model-token-plain");
    writeFileSync(plain, "token\n", { mode: 0o644 });
    const v1 = "http://gateway.example.invalid:4000/v1";
    const responses = { api: "openai-responses", baseUrl: v1 };
    let files = 0;
    /** A provider file whose openai block has LEVEL on the provider and MODELS. */
    const file = (
      level: object,
      apiKey: string,
      models: object[] = [{ id: "gpt-6.1-sol", ...responses }]
    ) => {
      const out = path.join(dir, `gpt-${++files}.yml`);
      const block = { baseUrl: v1, ...level, apiKey, authHeader: true, models };
      writeFileSync(out, JSON.stringify({ providers: { openai: block } }));
      return out;
    };
    const env = (providers: string) => ({
      LEGION_E2E_MODEL_ROUTE: "provider",
      LEGION_E2E_MODEL_PROVIDER_FILE: providers,
      LEGION_E2E_MODEL_PROVIDER: "openai",
    });
    const taken = profileDir();
    const ok = route(taken, env(file({}, `!${key}`)), "gpt-6.1-sol");
    expect({ code: ok.code, stderr: ok.code === 0 ? "" : ok.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    const agent = path.join(taken, "home/.omp/profiles/skills-test/agent");
    // The entry is copied whole, its api and baseUrl with it, and the provider names no api.
    expect(JSON.parse(readFileSync(path.join(agent, "models.yml"), "utf8"))).toEqual({
      providers: {
        openai: {
          baseUrl: v1,
          apiKey: `!${key}`,
          authHeader: true,
          models: [{ id: "gpt-6.1-sol", ...responses }],
        },
      },
    });
    const config = readFileSync(path.join(agent, "config.yml"), "utf8");
    expect(config).toContain("  default: openai/gpt-6.1-sol\n");
    // The block replaces the built-in openai provider, which stays enabled; the built-in anthropic
    // is disabled, so no session falls back to it without a word.
    expect(config).not.toContain("\n  - openai\n");
    expect(config).toContain("disabledProviders:\n  - anthropic\n");
    for (const [level, apiKey, models, refusal] of [
      [{}, `!${plain}`, undefined, `reads its key with ${plain}, which is not an executable file`],
      [
        {},
        "!model-token",
        undefined,
        'does not read its key as "!cat <absolute file>" or "!<absolute executable>"',
      ],
      [
        { api: "google-generative-ai" },
        `!${key}`,
        [{ id: "gpt-6.1-sol" }],
        "speaks google-generative-ai, not anthropic-messages or openai-responses",
      ],
      [
        {},
        `!${key}`,
        [{ id: "gpt-6.1-sol", api: "google-generative-ai", baseUrl: v1 }],
        "speaks google-generative-ai for gpt-6.1-sol, not anthropic-messages or openai-responses",
      ],
      [
        {},
        `!${key}`,
        [{ id: "gpt-6.1-sol", baseUrl: v1 }],
        "names no api for gpt-6.1-sol, on the model or on the provider",
      ],
      // A model the block does not list is copied as its id alone, so it too has no api.
      [{}, `!${key}`, [], "names no api for gpt-6.1-sol, on the model or on the provider"],
      [
        {},
        `!${key}`,
        [{ id: "gpt-6.1-sol", api: "openai-responses" }],
        "gives gpt-6.1-sol, which speaks openai-responses, no baseUrl of its own",
      ],
      [
        { api: "openai-responses" },
        `!${key}`,
        [{ id: "gpt-6.1-sol" }],
        "gives gpt-6.1-sol, which speaks openai-responses, no baseUrl of its own",
      ],
    ] as const) {
      const refused = route(
        profileDir(),
        env(file(level, apiKey, models && [...models])),
        "gpt-6.1-sol"
      );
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

/** The sentence of a clause of the guidance stage, by its id. */
const sentence = (id: string): string => {
  const found = OWNER_WALK_STAGES.guidance?.clauses.find((each) => each.id === id);
  if (found === undefined) throw new Error(`the guidance stage has no clause ${id}`);
  return found.sentence;
};
/** A scored run's row.json in DIR: run NAME of SCENARIO under LABEL, its case KASE, and CLAUSES,
 * each `[id, sentence, pass]`; the run passes when each clause passes. */
function plantRow(
  dir: string,
  name: string,
  scenario: string,
  label: string,
  kase: string,
  clauses: [string, string, boolean][]
): void {
  const planted = clauses.map(([id, clause, pass]) => ({
    id,
    clause,
    pass,
    evidence: `${id}: planted`,
    counts: {},
  }));
  const row = RunRow.parse({
    outcome: "scored",
    run: name,
    scenario,
    label,
    case: kase,
    pass: planted.every((clause) => clause.pass),
    clauses: planted,
    reach: [],
  });
  writeFileSync(path.join(dir, "row.json"), `${JSON.stringify(row)}\n`);
}

/** One run of a case under a label, as a scored batch leaves it under the name the map gives it:
 * its world.json, its scored row.json whose clauses pass as `passes` says, and its label's
 * built-from in the map, its own of each run, so a row that reads one tells a run's from
 * another's. */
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
  plantRow(
    dir,
    name,
    "owner-walk",
    label,
    kase,
    Object.entries(passes).map(([id, pass]) => [id, sentence(id), pass])
  );
  mkdirSync(path.join(work, "maps", "built-from"), { recursive: true });
  writeFileSync(
    path.join(work, "maps", "built-from", name),
    `checkout /checkouts/${label}\nmodel planted/${name}\n`
  );
}

/** The fields the controller launch and the scored cells read from a seeded world. */
function controllerFixture() {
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
   * run's name and its label's built-from in the map (map_run, cmd_run; a world.json naming its
   * launch; the HOME copy, the pane, the launch's request and answer and two secrets directories,
   * each of which can hold a credential; a symlink, a FIFO and two hard-linked files), records the
   * launch, and fails when FAIL_RUN is set; and score.ts's `runs --run`, which writes the run's
   * scored row. */
  function plantLaunch(): string {
    const here = freshDir("launch");
    writeFileSync(
      path.join(here, "rig.sh"),
      String.raw`#!/usr/bin/env bash
# run <scenario> <label> <n> <index> <start>
mkdir -p "$SKILL_SCENARIOS_WORK/runs" "$SKILL_SCENARIOS_WORK/maps/runs"
dir=$(mktemp -d "$SKILL_SCENARIOS_WORK/runs/XXXXXXXXXXXXXXXX")
ln -s "../../runs/$(basename "$dir")" "$SKILL_SCENARIOS_WORK/maps/runs/$2-$SKILL_SCENARIOS_OWNER_WALK_CASE-$3-$4"
mkdir -p "$SKILL_SCENARIOS_WORK/maps/built-from"
printf 'checkout /checkouts/%s\nmodel planted/launch-%s\n' "$3" "$4" >"$SKILL_SCENARIOS_WORK/maps/built-from/$2-$SKILL_SCENARIOS_OWNER_WALK_CASE-$3-$4"
mkdir -p "$dir/home/.omp" "$dir/texts" "$dir/cwd" "$dir/secrets" "$dir/state/secrets" "$dir/state/home/.local"
logs=$SKILL_SCENARIOS_WORK/run-logs/$(basename "$dir")
mkdir -p "$logs/logs" "$dir/logs"
echo 'the service log' >"$logs/logs/dispatch.log"
echo 'the untrusted copy' >"$dir/logs/dispatch.log"
echo '{"the":"proxy ledger"}' >"$logs/dispatch-proxy.jsonl"
printf '%s\n' "$4" >>"$SKILL_SCENARIOS_WORK/launches"
printf '{"launch":%s}\n' "$4" >"$dir/world.json"
echo 'NATS_URLS=nats://user:secret@nats.invalid:4222' >"$dir/pane.env"
echo '{"natsUrls":["nats://user:secret@nats.invalid:4222"]}' >"$dir/texts/launch-request.json"
echo '{"env":{}}' >"$dir/texts/launch-answer.json"
echo '{"project":"${WORLD_PROJECT.key}"}' >"$dir/texts/world-request.json"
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
    // The scenarios' table the rig reads each scored scenario's facts from (scored_scenario), and
    // the grammar it reads a run's scenario with (run_scenario).
    for (const file of ["scored-scenarios.ts", "run-names.ts"])
      symlinkSync(path.join(scenarios, file), path.join(here, file));
    return here;
  }
  /** batch_scored_cell's cell of COUNT runs of root-B-claude under head, in WORK, launched through
   * the stand-ins in HERE. */
  const cell = (work: string, here: string, count: number, env: Record<string, string>) =>
    bash(
      `${defs("fail", "note", "next_run", "map_run", "run_rows", "scored_count", "run_scenario", "scored_scenario", "scored_rig_error", "score_scored_run", "scored_attempt", "batch_scored_cell")}\n${storeRunDefs()}\nwork=$1 maps=$1/maps\nhere=$2\nstart=0\nscored_index=0\nbatch_scored_cell owner-walk head root-B-claude "$3"`,
      [work, here, String(count)],
      { SKILL_SCENARIOS_WORK: work, ...env }
    );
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

  test("smoke launch failure exits nonzero and stores unscored stage evidence, not a scored row", () => {
    const store = plantStore();
    const work = freshDir("smoke-launch-failure");
    const name = "forward-only-retro-defect-head-1";
    const result = bash(
      `${defs("fail", "note", "map_run", "scored_rig_error", "score_scored_run", "scored_scenario", "scored_attempt")}
${storeRunDefs()}
work=$1 maps=$1/maps here=$2 start=0 scored_index=0
scored_attempt forward-only head retro-defect 1`,
      [work, scenarios],
      {
        SKILL_SCENARIOS_WORK: work,
        SKILL_SCENARIOS_MODEL: "standin",
        SKILL_SCENARIOS_SMOKE: "1",
        RT_STORE: store.bin,
      }
    );
    expect(result.code).toBe(1);
    expect(result.stderr).toContain(`unscored smoke ${name} failed`);
    const dir = path.join(work, "maps", "runs", name);
    expect(JSON.parse(readFileSync(path.join(dir, "smoke.json"), "utf8"))).toMatchObject({
      outcome: "unscored-smoke",
      status: "rig-error",
      stages: {
        world: false,
        seed: false,
        walk: false,
        ready: false,
        firstTurn: false,
        end: false,
        score: false,
      },
    });
    expect(existsSync(path.join(dir, "row.json"))).toBe(false);
    expect(existsSync(path.join(dir, "forward.json"))).toBe(false);
    expect(existsSync(path.join(store.bucket, "runs"))).toBe(false);
    expect(existsSync(path.join(store.bucket, "smoke", `${name}.smoke.json`))).toBe(true);
    expect(members(path.join(store.bucket, "smoke", `${name}.tar.gz`))).toContain(
      `${name}/logs/launch-stderr.log`
    );
  });

  test("smoke stores unscored artifacts separately and normal restore admits none of them", () => {
    const store = plantStore();
    const work = freshDir("smoke-store");
    const name = "forward-only-retro-defect-head-1";
    const dir = path.join(work, "maps", "runs", name);
    const logs = path.join(work, "run-logs", name, "logs");
    mkdirSync(dir, { recursive: true });
    mkdirSync(logs, { recursive: true });
    writeFileSync(path.join(dir, "smoke-mode"), "");
    writeFileSync(
      path.join(dir, "smoke.json"),
      JSON.stringify({
        outcome: "unscored-smoke",
        run: name,
        status: "rig-error",
        error: "no ready",
      })
    );
    writeFileSync(path.join(logs, "entry.log"), "walk stopped before ready\n");
    const result = bash(
      `${defs("note")}\n${storeRunDefs()}\nwork=$1 maps=$1/maps\nstore_scored_run "$2"`,
      [work, name],
      { RT_STORE: store.bin }
    );
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    const pack = path.join(store.bucket, "smoke", `${name}.tar.gz`);
    const artifact = path.join(store.bucket, "smoke", `${name}.smoke.json`);
    expect(JSON.parse(readFileSync(artifact, "utf8"))).toEqual({
      outcome: "unscored-smoke",
      run: name,
      status: "rig-error",
      error: "no ready",
      pack: sha256(pack),
    });
    expect(members(pack)).toContain(`${name}/smoke.json`);
    expect(members(pack)).toContain(`${name}/logs/entry.log`);
    expect(members(pack)).not.toContain(`${name}/row.json`);
    expect(existsSync(path.join(store.bucket, "runs"))).toBe(false);
    const restoredWork = freshDir("smoke-restore");
    const restored = childSpawn(
      { ...RIG_STEP, part: "rig.sh restore-stored smoke exclusion" },
      ["bash", path.join(scenarios, "rig.sh"), "restore-stored", "forward-only"],
      { SKILL_SCENARIOS_WORK: restoredWork, RT_STORE: store.bin }
    );
    expect({ code: restored.exitCode, stderr: restored.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    expect(existsSync(path.join(restoredWork, "maps", "runs", name))).toBe(false);
  });

  test("trusted service logs restore outside the agent tree and exclude forged run logs", () => {
    const store = plantStore();
    const first = freshDir("trusted-log-store");
    const stored = cell(first, plantLaunch(), 1, { RT_STORE: store.bin });
    expect({ code: stored.code, stderr: stored.stderr }).toEqual({ code: 0, stderr: "" });
    const second = freshDir("trusted-log-restore");
    const result = childSpawn(
      { ...RIG_STEP, part: "rig.sh restore-stored trusted service logs" },
      ["bash", path.join(scenarios, "rig.sh"), "restore-stored", "owner-walk"],
      { SKILL_SCENARIOS_WORK: second, RT_STORE: store.bin }
    );
    expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    const restored = path.join(second, "maps", "runs", run(1));
    expect(lstatSync(restored).isSymbolicLink()).toBe(true);
    const dir = realpathSync(restored);
    expect(path.dirname(dir)).toBe(realpathSync(path.join(second, "runs")));
    const logs = path.join(second, "run-logs", path.basename(dir));
    expect(readFileSync(path.join(logs, "logs/dispatch.log"), "utf8")).toBe("the service log\n");
    expect(readFileSync(path.join(logs, "dispatch-proxy.jsonl"), "utf8")).toBe(
      '{"the":"proxy ledger"}\n'
    );
    expect(existsSync(path.join(dir, "logs"))).toBe(false);
    expect(existsSync(path.join(dir, "dispatch-proxy.jsonl"))).toBe(false);
    expect(readFileSync(path.join(dir, "world.json"), "utf8")).toBe('{"launch":1}\n');
    expect(JSON.parse(readFileSync(path.join(dir, "row.json"), "utf8"))).toEqual({
      outcome: "scored",
      run: run(1),
    });
    expect(readFileSync(path.join(second, "maps", "built-from", run(1)), "utf8")).toBe(
      readFileSync(path.join(first, "maps", "built-from", run(1)), "utf8")
    );
    expect(existsSync(path.join(dir, "built-from"))).toBe(false);
  });

  test("rig.sh check-stored checks a forward run as it checks an owner-walk run", () => {
    const store = plantStore();
    const pod = freshDir("check-forward-pod");
    const name = "forward-only-retro-defect-head-1";
    const dir = path.join(pod, "maps", "runs", name);
    mkdirSync(dir, { recursive: true });
    writeFileSync(
      path.join(dir, "world.json"),
      `${JSON.stringify({ scenario: "forward-only", world: "retro-defect", issue: "DEMO-7" })}\n`
    );
    const row = RunRow.parse({
      outcome: "scored",
      run: name,
      scenario: "forward-only",
      label: "head",
      case: "W1-01-example",
      pass: true,
      clauses: ["a", "b", "c", "m"].map((id) => ({
        id,
        clause: `clause ${id}`,
        pass: true,
        evidence: `${id}: planted`,
        counts: {},
      })),
      reach: [],
    });
    writeFileSync(path.join(dir, "row.json"), `${JSON.stringify(row)}\n`);
    mkdirSync(path.join(pod, "maps", "built-from"), { recursive: true });
    writeFileSync(path.join(pod, "maps", "built-from", name), "checkout /checkouts/head\n");
    const stored = bash(
      `${defs("note", "fail")}\n${storeRunDefs()}\nwork=$1 maps=$1/maps\nstore_scored_run "$2"`,
      [pod, name],
      { RT_STORE: store.bin }
    );
    expect({ code: stored.code, stderr: stored.stderr }).toEqual({ code: 0, stderr: "" });
    const log = path.join(pod, "job.log");
    writeFileSync(log, `scored-job: a line of the Job's own\n${stored.stdout}`);
    const download = freshDir("check-forward-download");
    cpSync(store.bucket, download, { recursive: true });
    const result = childSpawn({ ...RIG_STEP, part: "rig.sh check-stored" }, [
      "bash",
      path.join(scenarios, "rig.sh"),
      "check-stored",
      download,
      log,
    ]);
    expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    const lines = result.stdout.toString().trim().split("\n");
    expect(lines.filter((line) => /no run's object|name an owner-walk run/.test(line))).toEqual([]);
    expect(lines[0]).toBe(`checked ${name}: as stored`);
    expect(readFileSync(path.join(download, "checked", name, "row.json"), "utf8")).toBe(
      readFileSync(path.join(dir, "row.json"), "utf8")
    );
    const changed = freshDir("check-forward-changed");
    cpSync(store.bucket, changed, { recursive: true });
    const storedRow = path.join(changed, "runs", `${name}.row.json`);
    writeFileSync(
      storedRow,
      readFileSync(storedRow, "utf8").replace('"pass":true', '"pass":false')
    );
    const differs = childSpawn({ ...RIG_STEP, part: "rig.sh check-stored" }, [
      "bash",
      path.join(scenarios, "rig.sh"),
      "check-stored",
      changed,
      log,
    ]);
    expect(differs.exitCode).toBe(1);
    expect(differs.stdout.toString().split("\n")[0]).toStartWith(
      `checked ${name}: rig error: runs/${name}.row.json differs from the Job's log`
    );
  });

  test("rig.sh check-stored keeps a hyphenated forward label in the rig error row", () => {
    const store = plantStore();
    const pod = freshDir("check-forward-owner");
    const scenario = "forward-owner";
    const world = "child-in-retro";
    const label = "ctl-main-texts";
    const name = `${scenario}-${world}-${label}-1`;
    const dir = path.join(pod, "maps", "runs", name);
    mkdirSync(dir, { recursive: true });
    writeFileSync(path.join(dir, "world.json"), JSON.stringify({ scenario, world }));
    writeFileSync(
      path.join(dir, "row.json"),
      JSON.stringify({
        outcome: "rig-error",
        run: name,
        scenario,
        label,
        case: world,
        error: "planted",
      })
    );
    mkdirSync(path.join(pod, "maps", "built-from"), { recursive: true });
    writeFileSync(path.join(pod, "maps", "built-from", name), `checkout /checkouts/${label}\n`);
    const stored = bash(
      `${defs("note", "fail")}\n${storeRunDefs()}\nwork=$1 maps=$1/maps\nstore_scored_run "$2"`,
      [pod, name],
      { RT_STORE: store.bin }
    );
    expect(stored.code).toBe(0);
    const log = path.join(pod, "job.log");
    writeFileSync(log, stored.stdout);
    const download = freshDir("check-forward-owner-download");
    cpSync(store.bucket, download, { recursive: true });
    const command = ["bash", path.join(scenarios, "rig.sh"), "check-stored", download, log];
    const intact = childSpawn({ ...RIG_STEP, part: "rig.sh check-stored" }, command);
    expect(intact.exitCode).toBe(0);
    expect(intact.stdout.toString()).toBe(`checked ${name}: as stored\n`);
    for (const extension of ["row.json", "tar.gz"]) {
      const object = `runs/${name}.${extension}`;
      const file = path.join(download, object);
      rmSync(file);
      const result = childSpawn({ ...RIG_STEP, part: "rig.sh check-stored" }, command);
      expect(result.exitCode).toBe(1);
      const lines = result.stdout.toString().trim().split("\n");
      expect(lines[0]).toBe(`checked ${name}: rig error: ${object} is not in the download`);
      expect(lines.filter((line) => line.startsWith("UNKNOWN:"))).toEqual([]);
      expect(
        JSON.parse(readFileSync(path.join(download, "checked", name, "row.json"), "utf8"))
      ).toMatchObject({ outcome: "rig-error", run: name, scenario, label, case: world });
      cpSync(path.join(store.bucket, object), file);
    }
  });

  // Catches: a Job whose runs live in the pod alone, so an eviction loses the transcripts the
  // scorer reads; a row stored before its pack, which a restart would count with no pack behind
  // it; a stored row that names no pack, which then pairs with any; a pack that keeps a symlink,
  // a FIFO or a hard link, or the files that can carry the batch's NATS credential; a pack with no
  // built-from, which a run scored again is held to, or with other bytes than the map's; and a run
  // the rig failed left unstored.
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
        `${run(1)}/built-from`,
        `${run(1)}/cwd/`,
        `${run(1)}/cwd/a`,
        `${run(1)}/cwd/b`,
        `${run(1)}/dispatch-proxy.jsonl`,
        `${run(1)}/logs/`,
        `${run(1)}/logs/dispatch.log`,
        `${run(1)}/row.json`,
        `${run(1)}/state/`,
        `${run(1)}/texts/`,
        `${run(1)}/texts/world-request.json`,
        `${run(1)}/world.json`,
      ].sort()
    );
    expect(types(pack).sort()).toEqual(["-", "d"]);
    expect(
      childSpawn({ ...RIG_STEP, part: "tar -xzOf" }, [
        "tar",
        "-xzOf",
        pack,
        `${run(1)}/built-from`,
      ]).stdout.toString()
    ).toBe(readFileSync(path.join(work, "maps", "built-from", run(1)), "utf8"));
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

  // Catches: a pack that leaves out the files that can carry the batch's NATS credential at the
  // run's top alone, so each owner-cases sub-owner's and the owner's question turn's pane.env and
  // launch request and answer, which their sessions write in their own directories, are packed and
  // uploaded. The control: in rig.sh store_scored_run, the prune of `pane.env` and of the launch's
  // texts put back to the run's top alone (`-path "$run_tree/pane.env"` and its two texts).
  test("a pack leaves out pane.env and the launch's request and answer at every depth of the run, and keeps the session's other files", () => {
    const store = plantStore();
    const pod = freshDir("store-nested");
    const name = "owner-cases-infra6680-h-claude-head-1";
    const id = "0123456789abcdef";
    const dir = path.join(pod, "runs", id);
    const { url: natsUrl } = natsWithToken();
    for (const session of ["", "sub-owners/INFRA-6680/build", "question"]) {
      mkdirSync(path.join(dir, session, "texts"), { recursive: true });
      writeFileSync(path.join(dir, session, "pane.env"), `NATS_URLS=${natsUrl}\n`);
      for (const text of ["launch-request.json", "launch-answer.json"])
        writeFileSync(path.join(dir, session, "texts", text), `{"natsUrls":["${natsUrl}"]}\n`);
      writeFileSync(path.join(dir, session, "texts", "world-request.json"), "{}\n");
      writeFileSync(path.join(dir, session, "out.txt"), "exit=0\n");
    }
    writeFileSync(path.join(dir, "row.json"), JSON.stringify({ outcome: "scored", run: name }));
    mkdirSync(path.join(pod, "maps", "runs"), { recursive: true });
    mkdirSync(path.join(pod, "maps", "built-from"), { recursive: true });
    symlinkSync(`../../runs/${id}`, path.join(pod, "maps", "runs", name));
    writeFileSync(path.join(pod, "maps", "built-from", name), "checkout /checkouts/head\n");
    const stored = bash(
      `${defs("note", "fail")}\n${storeRunDefs()}\nwork=$1 maps=$1/maps\nstore_scored_run "$2"`,
      [pod, name],
      { RT_STORE: store.bin }
    );
    expect({ code: stored.code, stderr: stored.stderr }).toEqual({ code: 0, stderr: "" });
    expect(members(path.join(store.bucket, "runs", `${name}.tar.gz`))).toEqual(
      [
        `${name}/`,
        `${name}/built-from`,
        `${name}/out.txt`,
        `${name}/row.json`,
        `${name}/texts/`,
        `${name}/texts/world-request.json`,
        `${name}/question/`,
        `${name}/question/out.txt`,
        `${name}/question/texts/`,
        `${name}/question/texts/world-request.json`,
        `${name}/sub-owners/`,
        `${name}/sub-owners/INFRA-6680/`,
        `${name}/sub-owners/INFRA-6680/build/`,
        `${name}/sub-owners/INFRA-6680/build/out.txt`,
        `${name}/sub-owners/INFRA-6680/build/texts/`,
        `${name}/sub-owners/INFRA-6680/build/texts/world-request.json`,
      ].sort()
    );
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
        defs("note", "fail"),
        storeRunDefs(),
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

  test("T47: a controller-p0 world check failure is a rig error and starts no session", () => {
    const work = freshDir("controller-world-work");
    const launcher = freshDir("controller-world-launch");
    const passwdHome = freshDir("controller-passwd-home");
    writeFileSync(
      path.join(launcher, "rig.sh"),
      [
        "set -euo pipefail",
        defs(
          "fail",
          "map_run",
          "run_logs_dir",
          "controller_profile_plugin",
          "controller_plugin_inventory",
          "controller_session"
        ),
        String.raw`
work=$SKILL_SCENARIOS_WORK maps=$SKILL_SCENARIOS_WORK/maps here=$SCENARIOS co=$SCENARIOS
R=$(map_run "$2-$SKILL_SCENARIOS_FAMILY-$3-$4")
evidence=$(run_logs_dir "$R")
daemon_pid=1 proxy_pid=1 dispatch_port=1
profile=fixture-profile pin=fixture-pin pin_sha256=fixture-digest
mkdir -p "$R/bin" "$R/cwd" "$R/fixed" "$evidence/logs" "$R/control-home/.config/agent-secrets"
printf '{"project":"W012345678"}\n' >"$R/fixture.json"
case "$WORLD_CASE" in
  pane|passwd)
    printf 'AGENT_SECRETS_URL=https://not-a-broker.invalid/final-home\n' >"$R/control-home/.config/agent-secrets/config"
    ;;
esac
cat >"$R/omp" <<'OMP'
#!/bin/sh
[ "$*" = 'plugin list --json' ] || exit 2
[ "$HOME/../cwd" -ef . ] || exit 2
[ -z "$OMP_CONFIG_ROOT" ] || exit 2
profile_dir="$HOME/.omp/profiles/$OMP_PROFILE"
if [ -f "$HOME/../agent-env-fifo-case" ]; then
  # Simulate the loader's failure without opening the FIFO.
  : >"$HOME/../plugin-list-invoked"
  printf 'cannot list plugins in the controller profile\n' >&2
  exit 1
fi
IFS= read -r listing <"$profile_dir/plugin-list.json" || exit 2
printf '%s\n' "$listing"
if [ -f "$profile_dir/fail-listing" ]; then
  printf '%s\n' "$HOME" >&2
  exit 1
fi
OMP
chmod 700 "$R/omp"
rig_omp() {
  [ "$*" = 'fixture-pin fixture-digest' ] || return 2
  printf '%s\n' "$R/omp"
}
start_process() { printf 'listening on http://127.0.0.1:19000\n' >"$evidence/logs/$1.log"; }
await_start() { :; }
base_env() {
  local profile_dir="$R/home/.omp/profiles/$profile"
  mkdir -p "$profile_dir" "$R/tmp"
  printf 'HOME=%s\nPATH=%s\nOMP_PROFILE=%s\n' "$R/home" "$R/bin" "$profile" >"$R/pane.env"
  printf '{"npm":[],"marketplace":[]}\n' >"$profile_dir/plugin-list.json"
}
standins() { :; }
pod_standins() {
  printf '#!/bin/sh\nexit 1\n' >"$R/bin/agent-secrets"
  chmod 700 "$R/bin/agent-secrets"
}
controller_launch() {
  local profile_dir="$R/control-home/.omp/profiles/final-profile"
  mkdir -p "$profile_dir"
  printf 'HOME=%s\nOMP_PROFILE=final-profile\n' "$R/control-home" >>"$R/pane.env"
  case "$WORLD_CASE" in
    plugin)
      mkdir -p "$R/profile-package/tools"
      printf '{"name":"profile-only","version":"1.0.0","omp":{"bin":["tools"]}}\n' >"$R/profile-package/package.json"
      printf '#!/bin/sh\nexit 1\n' >"$R/profile-package/tools/agent-secrets"
      chmod 700 "$R/profile-package/tools/agent-secrets"
      jq -cn --arg path "$R/profile-package" \
        '{npm:[{name:"profile-only",version:"1.0.0",$path,enabled:true,manifest:{version:"1.0.0"},enabledFeatures:null}],marketplace:[]}' >"$profile_dir/plugin-list.json"
      ;;
    *)
      printf '{"npm":[],"marketplace":[]}\n' >"$profile_dir/plugin-list.json"
      ;;
  esac
  if [ "$WORLD_CASE" = listing ]; then
    : >"$profile_dir/fail-listing"
  elif [ "$WORLD_CASE" = agent-env-fifo ]; then
    mkdir -p "$profile_dir/agent"
    mkfifo "$profile_dir/agent/.env"
    : >"$R/agent-env-fifo-case"
  fi
  printf '{"systemPromptFile":"%s"}\n' "$R/fixture.json" >"$R/texts/launch-answer.json"
}
getent() {
  [ "$*" = "passwd $UID" ] || exit 2
  [ "$WORLD_CASE" != passwd ] || return 2
  printf 'fixture:x:%s:1::%s:/bin/bash\n' "$UID" "$PASSWD_HOME"
}
route_scored_model() { :; }
launch_rpc() { : >"$R/launched"; }
capture_controller_envoy() { :; }
seed_ts() { :; }
controller_session "$3" "$R/fixed"
`,
      ].join("\n")
    );
    const failures = [
      ["pane", "the settings file under the pane's HOME names a broker"],
      ["passwd", "could not determine the password-database home for the current user"],
      ["plugin", "another agent-secrets executable in a plugin bin directory"],
      ["listing", "cannot list plugins in the controller profile"],
      ["agent-env-fifo", "the agent environment file under the pane's HOME is not a regular file"],
    ] as const;

    for (const [n, [worldCase, reason]] of failures.entries()) {
      const name = `controller-p0-claude-head-${n + 1}`;
      const attempt = bash(
        [
          "set -euo pipefail",
          defs("map_run", "scored_rig_error", "scored_attempt"),
          "work=$1 maps=$1/maps here=$2 start=0 scored_index=0",
          "score_scored_run() { :; }; store_scored_run() { :; }",
          // The launcher is a planted rig.sh beside no scored-scenarios.ts: controller-p0's row of
          // the scenarios' table (scored-scenarios.ts SCORED).
          "scored_scenario() { case_var=SKILL_SCENARIOS_FAMILY gateway_429=no; }",
          'scored_attempt controller-p0 head claude "$3"',
        ].join("\n"),
        [work, launcher, String(n + 1)],
        {
          SKILL_SCENARIOS_WORK: work,
          SCENARIOS: scenarios,
          PASSWD_HOME: passwdHome,
          WORLD_CASE: worldCase,
          OMP_CONFIG_ROOT: "/not-the-run-profile",
        }
      );
      expect(attempt.code).toBe(0);
      const run = path.join(work, "maps/runs", name);
      const row = path.join(run, "row.json");
      const errorFile = path.join(run, "rig-error.txt");
      const expectedRow = {
        case: "claude",
        error: `the rig failed the run: ${reason}`,
        label: "head",
        outcome: "rig-error",
        run: name,
        scenario: "controller-p0",
      };
      // Compare exact diagnostics without printing discovered paths or values on a mismatch.
      expect({
        worldCase,
        rowMatches:
          existsSync(row) && isDeepStrictEqual(JSON.parse(readFileSync(row, "utf8")), expectedRow),
        launched: existsSync(path.join(run, "launched")),
        stdoutEmpty: attempt.stdout === "",
        stderrMatches: attempt.stderr === `skill-scenarios: ${reason}\n`,
        reasonMatches: existsSync(errorFile) && readFileSync(errorFile, "utf8") === `${reason}\n`,
        fifoListingInvoked: existsSync(path.join(run, "plugin-list-invoked")),
        inventoryLeft: existsSync(path.join(run, "secrets/controller-plugins.json")),
      }).toEqual({
        worldCase,
        rowMatches: true,
        launched: false,
        stdoutEmpty: true,
        stderrMatches: true,
        reasonMatches: true,
        fifoListingInvoked: false,
        inventoryLeft: false,
      });
    }
  });

  const profileOmp = process.env.LEGION_TEST_OMP;
  const controllerProfileWork = temporaryDirectories("rig-controller-profile", { root: workRoot });
  const pluginCommands: Wait = {
    part: "read plugin inventories before and after disabling Envoy",
    // One script bound each for setup, the first list, disable, and the second list.
    boundMs: 4 * SCRIPT_RUN.boundMs,
  };
  const skipProfileOmp = profileOmp === undefined && process.env.GITHUB_ACTIONS !== "true";
  if (skipProfileOmp)
    console.error(
      "UNKNOWN: rig.test.ts's controller profile inventory row needs pinned Oh My Pi (LEGION_TEST_OMP); it does not run here"
    );

  test.skipIf(skipProfileOmp)(
    "T47: reads the bin directories of a real controller profile before and after disabling Envoy",
    () => {
      if (profileOmp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
      const rigWork = controllerProfileWork();
      const label = "controller-plugins";
      const run = path.join(rigWork, "run");
      const env = {
        ...process.env,
        HOME: operatorHome,
        MISE_DATA_DIR: miseData ?? path.join(developerHome, ".local/share/mise"),
        BASH_ENV: undefined,
        ENV: undefined,
        OMP_CONFIG_ROOT: undefined,
        OMP_CONFIG_DIR: undefined,
        PI_CONFIG_DIR: undefined,
        OMP_CODING_AGENT_DIR: undefined,
        PI_CODING_AGENT_DIR: undefined,
        OMP_PROFILE: undefined,
        PI_PROFILE: undefined,
        PI_CONFIG_FILES: undefined,
        XDG_DATA_HOME: undefined,
        XDG_STATE_HOME: undefined,
        XDG_CONFIG_HOME: undefined,
        SKILL_SCENARIOS_WORK: rigWork,
        SKILL_SCENARIOS_OMP: profileOmp,
        SKILL_SCENARIOS_MODEL: "standin",
        SKILL_SCENARIOS_SUPERPOWERS: undefined,
      };
      const profileStep = (wait: Wait, argv: string[], cwd: string) => {
        const { exitCode } = spawnWithin(wait, argv, { cwd, env });
        if (exitCode !== 0) throw new Error(`${wait.part} failed (exit ${exitCode})`);
      };
      profileStep(
        { ...RIG_STEP, part: "rig.sh profile" },
        ["bash", path.join(scenarios, "rig.sh"), "profile", label, root],
        root
      );
      profileStep(
        pluginCommands,
        [
          "bash",
          "-c",
          [
            "set -euo pipefail",
            defs(
              "fail",
              "label_dir",
              "load_label",
              "owner_only",
              "base_env",
              "pinned_omp",
              "pinned_omp_sha256",
              "rig_omp",
              "controller_profile_plugin",
              "controller_plugin_inventory"
            ),
            `
work=$SKILL_SCENARIOS_WORK maps=$SKILL_SCENARIOS_WORK/maps R=$1 bound=$3
load_label "$2"
mkdir -p "$R/cwd"
base_env
controller_plugin_inventory "$bound" "$R/tmp/enabled.json"
controller_profile_plugin "$bound" disable @sjawhar/pi-envoy >/dev/null
controller_plugin_inventory "$bound" "$R/tmp/disabled.json"
`,
          ].join("\n"),
          "-",
          run,
          label,
          String(SCRIPT_RUN.boundMs / 1000),
        ],
        rigWork
      );

      const enabled = path.join(run, "tmp/enabled.json");
      const disabled = path.join(run, "tmp/disabled.json");
      const labelDir = realpathSync(path.join(rigWork, "maps/profiles", label));
      const envoyBin = path.join(labelDir, "pi-envoy/bin");
      const legionEnabled = (inventory: string) =>
        (
          JSON.parse(readFileSync(inventory, "utf8")).npm as { name: string; enabled: boolean }[]
        ).some((plugin) => plugin.name === "@sjawhar/pi-legion" && plugin.enabled === true);
      expect(readPluginBinDirs(enabled)).toEqual([envoyBin]);
      expect(legionEnabled(enabled)).toBe(true);
      expect(readPluginBinDirs(disabled)).toEqual([]);
      expect(legionEnabled(disabled)).toBe(true);

      // Give the plugin-bin check a client only the enabled listing can reach.
      const shim = path.join(run, "bin");
      mkdirSync(shim);
      writeFileSync(path.join(shim, "agent-secrets"), "#!/bin/sh\nexit 1\n", { mode: 0o700 });
      writeFileSync(path.join(envoyBin, "agent-secrets"), "#!/bin/sh\nexit 1\n", {
        flag: "wx",
        mode: 0o700,
      });
      for (const inventory of [enabled, disabled]) {
        const result = spawnWithin(
          { ...SCRIPT_RUN, part: "controller-p0-world-check.ts" },
          [
            process.execPath,
            "--no-env-file",
            path.join(scenarios, "controller-p0-world-check.ts"),
            "--plugin-bins",
            shim,
            inventory,
          ],
          { cwd: run, env: { ...bunCacheOff } }
        );
        expect({
          code: result.exitCode,
          stdout: result.stdout.toString(),
          stderr: result.stderr.toString(),
        }).toEqual({
          code: inventory === enabled ? 1 : 0,
          stdout: "",
          stderr:
            inventory === enabled
              ? "another agent-secrets executable in a plugin bin directory\n"
              : "",
        });
      }
    }
  );
});

/**
 * A stand-in of Oh My Pi in RPC mode for launch_rpc: it answers `prompt`, `get_state` and `abort`
 * as the real one does, runs each turn as agent_start and agent_end, its plan's (FAKE_OMP_PLAN)
 * turnSeconds apart (0.2 unless the plan says), and writes to the daemon stand-in's log
 * (`$FAKE_OMP_EVIDENCE/daemon.log`) the claim's claims/ready and the activity reports its plan
 * gives, as the label's plugin does at the claim's boot and at session_stop. Where the plan gives a
 * `notice`, a turn starts once the claim is ready, as a published notice starts one: it makes the
 * acts of its case (`$SKILL_SCENARIO_RUN/acts-made`) at `acts` tenths of a second, where the plan
 * gives that, and ends at `ends` tenths, or at once on an abort. Where the notice is `held`, the
 * fake makes `$SKILL_SCENARIO_RUN/hold` before the claim is ready, and answers get_state as
 * streaming while that file stands, so the session settles only once a run's own act check takes
 * it away: the test, not the clock, sets the look after which the turn reads settled.
 */
const FAKE_OMP = String.raw`#!/usr/bin/env bash
run=$SKILL_SCENARIO_RUN plan=$FAKE_OMP_PLAN evidence=$FAKE_OMP_EVIDENCE
env >"$run/fake-omp.env"
now() { date -u +%Y-%m-%dT%H:%M:%S.%3NZ; }
report() {
  jq -cn --arg at "$(now)" --argjson r "$(jq -c ".reports[$1] // {running: false}" "$plan")" \
    '{at: $at, path: "/legion/v1/claims/activity", status: 204,
      body: {at: $at, backgroundWork: {running: $r.running, kinds: ($r.kinds // [])}, phase: {nextReminderAt: ($r.next // null)}}}' >>"$evidence/daemon.log"
}
turn() {
  : >"$run/fake-omp.streaming"
  echo '{"type":"agent_start"}'
  sleep "$(jq -r '.turnSeconds // 0.2' "$plan")"
  report 0
  rm -f "$run/fake-omp.streaming"
  echo '{"type":"agent_end"}'
}
notice() {
  local acts ends i=0
  acts=$(jq -r '.notice.acts // -1' "$plan") ends=$(jq -r '.notice.ends' "$plan")
  : >"$run/fake-omp.streaming"
  echo '{"type":"agent_start"}'
  while [ "$i" -lt "$ends" ] && [ ! -e "$run/fake-omp.aborted" ]; do
    [ "$i" != "$acts" ] || : >"$run/acts-made"
    sleep 0.1
    i=$((i + 1))
  done
  report 0
  rm -f "$run/fake-omp.streaming"
  echo '{"type":"agent_end"}'
}
(sleep 0.5 &&
  { ! jq -e '.notice.held' "$plan" >/dev/null || : >"$run/hold"; } &&
  jq -cn --arg at "$(now)" '{at: $at, path: "/legion/v1/claims/ready", status: 204}' >>"$evidence/daemon.log" &&
  if jq -e .notice "$plan" >/dev/null; then notice; fi) &
while IFS= read -r line; do
  id=$(jq -r .id <<<"$line")
  case $(jq -r .type <<<"$line") in
  prompt)
    if [ -e "$run/fake-omp.streaming" ]; then
      jq -cn --arg id "$id" '{type: "response", id: $id, command: "prompt", success: false}'
    else
      jq -cn --arg id "$id" '{type: "response", id: $id, command: "prompt", success: true}'
      turn &
    fi
    ;;
  get_state)
    streaming=false
    [ ! -e "$run/fake-omp.streaming" ] && [ ! -e "$run/hold" ] || streaming=true
    jq -cn --arg id "$id" --argjson s "$streaming" '{type: "response", id: $id, command: "get_state", success: true, data: {isStreaming: $s}}'
    ;;
  abort)
    [ ! -e "$run/fake-omp.streaming" ] || : >"$run/fake-omp.aborted"
    jq -cn --arg id "$id" '{type: "response", id: $id, command: "abort", success: true}'
    ;;
  esac
done
`;

interface FakeOmpPlan {
  reports?: { running: boolean }[];
  turnSeconds?: number;
  /** A turn a notice starts once the claim is ready: the tenth of a second it makes the case's
   * acts at, where it makes them, the tenth it ends at unless an abort ends it first, and whether
   * the session reads as streaming until the act check takes the hold away (`held`). */
  notice?: { acts?: number; ends: number; held?: boolean };
}

/** FAKE_OMP's own release, made by the first rpcRun: rig_omp holds each run's copy of FAKE_OMP to
 * bin/omp of this archive, at the archive's digest. */
let fakeOmpRelease: FakeRelease | undefined;

/** launch_rpc on the fake Oh My Pi with PLAN, in a run directory of its own, START's texts as its
 * start files and THEN's as its THEN files, and, with CHECK, rpc_part_done that command, each turn
 * bound to BOUND seconds (30 unless given) and rpc_poll at POLL seconds. PANE's lines go after the
 * run's own, and its bin goes first on the pane's PATH and on the rig's. */
function rpcRun(
  name: string,
  plan: FakeOmpPlan,
  starts: string[],
  pane: { bin?: string; lines?: string[] },
  {
    thens = [],
    check,
    bound = 30,
    poll = 0.3,
  }: { thens?: string[]; check?: string; bound?: number; poll?: number } = {}
) {
  const panePath = pane.bin === undefined ? callerPath : `${pane.bin}:${callerPath}`;
  fakeOmpRelease ??= fakeRelease(FAKE_OMP, "1.2.3-4");
  const R = freshDir(name);
  const bin = path.join(R, "omp-install/bin");
  mkdirSync(bin, { recursive: true });
  writeFileSync(path.join(bin, "omp"), FAKE_OMP, { mode: 0o755 });
  const evidence = freshDir("rpc-evidence");
  mkdirSync(path.join(evidence, "logs"));
  for (const dir of ["sessions", "cwd"]) mkdirSync(path.join(R, dir));
  writeFileSync(path.join(R, "plan.json"), JSON.stringify(plan));
  writeFileSync(path.join(R, "system-prompt.md"), "the label's system prompt\n");
  writeFileSync(
    path.join(R, "pane.env"),
    [
      `HOME=${R}`,
      `PATH=${panePath}`,
      `SKILL_SCENARIO_RUN=${R}`,
      `FAKE_OMP_PLAN=${path.join(R, "plan.json")}`,
      `FAKE_OMP_EVIDENCE=${evidence}`,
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
    `root=$1 R=$2 evidence=${JSON.stringify(evidence)} work=$2/work timeout_hook=`,
    defs("fail", "note"),
    '. "$root/scripts/e2e/lib/rig.sh"',
    defs("pinned_omp", "pinned_omp_sha256", "rig_omp"),
    `. ${JSON.stringify(path.join(scenarios, "rpc.sh"))}`,
    `rpc_poll=${poll} rpc_ready_bound=10 omp_pid='' rpc_fd='' pin=${fakeOmpRelease.pin} pin_sha256=${fakeOmpRelease.digest}`,
    ...(check === undefined ? [] : [`rpc_part_done=(${check})`]),
    "bound=$3",
    "shift 3",
    'launch_rpc "$bound" "$@"',
  ].join("\n");
  const result = bash(
    script,
    [root, R, String(bound), ...files("start", starts), "--", ...files("then", thens)],
    {
      SKILL_SCENARIOS_OMP: path.join(bin, "omp"),
      SKILL_SCENARIOS_OMP_RELEASES: fakeOmpRelease.base,
      ...(pane.bin === undefined ? {} : { PATH: panePath }),
    }
  );
  return {
    ...result,
    R,
    evidence,
    out: existsSync(path.join(R, "out.txt")) ? readFileSync(path.join(R, "out.txt"), "utf8") : "",
  };
}

describe("launch_rpc", () => {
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
    const run = rpcRun("rpc-env", { reports: [{ running: false }] }, ["Do the work.\n"], {
      bin,
      lines: [`ENVOY_NATS_URL=${url}`, "NOTE=two words"],
    });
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
    expect(existsSync(path.join(run.R, "daemon.log"))).toBe(false);
    const evidence = readFileSync(path.join(run.evidence, "daemon.log"), "utf8");
    expect(evidence).toContain("/legion/v1/claims/ready");
    expect(evidence).toContain("/legion/v1/claims/activity");
  });

  /** The commands launch_rpc sent run R's session, as rpc-sent.jsonl holds them, get_state's
   * polls left out: each one's type, its epoch milliseconds and its message, where it has one. */
  const sentOf = (R: string) =>
    readFileSync(path.join(R, "rpc-sent.jsonl"), "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line) as { ms: number; sent: { type: string; message?: string } })
      .filter((line) => line.sent.type !== "get_state")
      .map((line) => ({ type: line.sent.type, ms: line.ms, message: line.sent.message }));
  /** Run R's part-ended.txt: its epoch milliseconds (the second word of rpc_now's time) and what
   * ended the part. */
  const partEnded = (R: string) => {
    const [, ms, ...why] = readFileSync(path.join(R, "part-ended.txt"), "utf8").trim().split(" ");
    return { ms: Number(ms), why: why.join(" ") };
  };
  /** The epoch milliseconds of the first agent_end run R's session printed. */
  const firstEnd = (R: string) =>
    readFileSync(path.join(R, "rpc-events.jsonl"), "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line) as { ms: number; got: unknown })
      .find((line) => (line.got as { type?: string } | null)?.type === "agent_end")?.ms;

  // Catches: an owner's question sent before the planning part of its notice-started turn ended,
  // or while that turn works on past the case's acts, so what it does after them reaches the plans
  // scored; no abort once the acts are made, so the turn runs on; no record of how the part
  // ended, or the wrong one; or a turn that ends with no acts made left without its question.
  test("the question comes after the planning part: the abort and part-ended.txt before its prompt when the acts are made mid-turn, and the turn's end before it when they are not", () => {
    const question = "The question.\n";
    const check = 'test -e "$R/acts-made"';
    const made = rpcRun(
      "rpc-part-acts",
      { notice: { acts: 5, ends: 100 } },
      [],
      {},
      { thens: [question], check }
    );
    expect({ code: made.code, stderr: made.stderr, out: made.out }).toEqual({
      code: 0,
      stderr: "",
      out: "exit=0\n",
    });
    const [abort, prompt, ...rest] = sentOf(made.R);
    expect({ abort: abort?.type, prompt: prompt?.type, message: prompt?.message, rest }).toEqual({
      abort: "abort",
      prompt: "prompt",
      message: question,
      rest: [],
    });
    const part = partEnded(made.R);
    expect(part.why).toBe("each act of the case was made");
    // part-ended.txt was written at the look that saw the acts, before the abort, which ended the
    // notice turn long before its own end at 10 seconds; the question's prompt came once the
    // session settled.
    expect(existsSync(path.join(made.R, "fake-omp.aborted"))).toBe(true);
    const order = [part.ms, abort?.ms, firstEnd(made.R), prompt?.ms].map((ms) => ms ?? Number.NaN);
    expect(order).toEqual([...order].sort((a, b) => a - b));

    const ended = rpcRun(
      "rpc-part-ended",
      { notice: { ends: 5 } },
      [],
      {},
      {
        thens: [question],
        check,
      }
    );
    expect({ code: ended.code, stderr: ended.stderr, out: ended.out }).toEqual({
      code: 0,
      stderr: "",
      out: "exit=0\n",
    });
    const sent = sentOf(ended.R);
    expect(sent.map(({ type, message }) => ({ type, message }))).toEqual([
      { type: "prompt", message: question },
    ]);
    const turnEnded = partEnded(ended.R);
    expect(turnEnded.why).toBe("the turn ended");
    const endMs = firstEnd(ended.R) ?? Number.NaN;
    expect(endMs <= turnEnded.ms && turnEnded.ms <= (sent[0]?.ms ?? Number.NaN)).toBe(true);
  });

  // Catches: part-end.json written from another look than the one that ended the planning part:
  // an earlier one, or, where the turn settled first, the last look made before it settled rather
  // than one after, which would leave out what the turn wrote in its last poll; and a turn that
  // made its acts and settled within one poll recorded as one whose turn ended. The check counts
  // its looks and prints that count and whether the turn still ran (the fake's own mark). In the
  // held runs the fake reads as streaming until the check takes its hold away, which the check
  // does at the first look after the turn's agent_end and answers "not done" there: the session
  // settles only after that look, so the look after it is the first after the turn settled, and
  // there the acts, made in the turn's last tenths, read made, never sooner. The control, which
  // fails both held runs every time: replace the final `if rpc_part_look` block, inside
  // `if rpc_settled "$1"`, with `rpc_part_end 'the turn ended'`, leaving no final look.
  test("part-end.json holds what the look that ended the planning part printed: the look that saw the acts made while the turn ran, or the first look once the turn settled, which reads acts made within its last poll as made", () => {
    const counter = path.join(freshDir("rpc-part-mark-check"), "check.sh");
    writeFileSync(
      counter,
      [
        'looks=$(($(cat "$1/looks" 2>/dev/null || echo 0) + 1))',
        'echo "$looks" >"$1/looks"',
        'if [ -e "$1/hold" ]; then',
        `  if grep -qF '{"type":"agent_end"}' "$1/rpc-events.jsonl"; then`,
        '    rm "$1/hold"',
        '    echo "look $looks, the hold taken away"',
        "  else",
        '    echo "look $looks, held"',
        "  fi",
        "  exit 1",
        "fi",
        'if [ -e "$1/fake-omp.streaming" ]; then turn=running; else turn=ended; fi',
        'echo "look $looks, the turn $turn"',
        'test -e "$1/acts-made"',
        "",
      ].join("\n")
    );
    const check = `bash ${JSON.stringify(counter)} "$R"`;
    for (const [name, notice, why, turn, sent] of [
      [
        "rpc-part-mark-acts",
        { acts: 5, ends: 100 },
        "each act of the case was made",
        "running",
        ["abort"],
      ],
      ["rpc-part-mark-ended", { ends: 5, held: true }, "the turn ended", "ended", []],
      [
        "rpc-part-mark-acts-ended",
        { acts: 2, ends: 5, held: true },
        "each act of the case was made",
        "ended",
        [],
      ],
    ] as const) {
      const ran = rpcRun(name, { notice }, [], {}, { check });
      expect({ name, code: ran.code, stderr: ran.stderr, out: ran.out }).toEqual({
        name,
        code: 0,
        stderr: "",
        out: "exit=0\n",
      });
      const looks = readFileSync(path.join(ran.R, "looks"), "utf8").trim();
      expect({
        name,
        why: partEnded(ran.R).why,
        mark: readFileSync(path.join(ran.R, "part-end.json"), "utf8"),
        sent: sentOf(ran.R).map(({ type }) => type),
      }).toEqual({ name, why, mark: `look ${looks}, the turn ${turn}\n`, sent: [...sent] });
    }
  });

  // Catches: where the planning part ended written only once the session settled after the
  // abort, so a session that does not settle before its bound leaves no part-ended.txt and is
  // scored on every write it made after its acts. The fake's hold, which this check never takes
  // away, keeps the session streaming past the abort. The control: in rpc_part, the line
  // `rpc_part_end 'each act of the case was made'` moved below `rpc_wait "$1" "$2"`, with the
  // wait's failure returned before it.
  test("the part's end is written at the look that saw the acts, before the abort's wait, so a run that then meets its bound keeps it", () => {
    const check = path.join(freshDir("rpc-part-unsettled-check"), "check.sh");
    writeFileSync(check, `echo '{"writes":7}'\ntest -e "$1/acts-made"\n`);
    const ran = rpcRun(
      "rpc-part-unsettled",
      { notice: { acts: 3, ends: 100, held: true } },
      [],
      {},
      { check: `bash ${JSON.stringify(check)} "$R"`, bound: 3 }
    );
    expect({
      code: ran.code,
      stderr: ran.stderr,
      out: ran.out,
      held: readFileSync(path.join(ran.R, "held.txt"), "utf8"),
      sent: sentOf(ran.R).map(({ type }) => type),
    }).toEqual({
      code: 0,
      stderr: "",
      out: "exit=bound\n",
      held: "the run did not end within 3 seconds: a turn running\n",
      sent: ["abort"],
    });
    expect({
      why: existsSync(path.join(ran.R, "part-ended.txt")) ? partEnded(ran.R).why : undefined,
      end: existsSync(path.join(ran.R, "part-end.json"))
        ? readFileSync(path.join(ran.R, "part-end.json"), "utf8")
        : undefined,
    }).toEqual({ why: "each act of the case was made", end: '{"writes":7}\n' });
  });

  // Catches: a write of where the planning part ended that fails while the run goes on to the
  // question and exit=0: with no part-ended.txt the scorer reads every write the owner made, its
  // answer to the question among them, as the part's (run-files.ts partEndOf). The check makes a
  // directory at the file's path, which fails that file's write, and answers "not done", so the
  // part ends at the turn's end and nothing of the session is left running once the run fails.
  // The controls, one for each row: in rpc.sh rpc_part_end, that file's `|| fail ...` taken off
  // its write.
  test("a write of the planning part's end that fails fails the run, naming the file, and sends no question", () => {
    const check = path.join(freshDir("rpc-part-unwritten-check"), "check.sh");
    writeFileSync(check, 'mkdir -p "$1"\nexit 1\n');
    for (const [name, file] of [
      ["rpc-part-unwritten-end", "part-end.json"],
      ["rpc-part-unwritten-ended", "part-ended.txt"],
    ] as const) {
      const ran = rpcRun(
        name,
        { notice: { ends: 5 } },
        [],
        {},
        { thens: ["The question.\n"], check: `bash ${JSON.stringify(check)} "$R/${file}"` }
      );
      expect({
        file,
        code: ran.code,
        refusal: ran.stderr.trimEnd().split("\n").at(-1),
        out: ran.out,
        sent: sentOf(ran.R).map(({ type }) => type),
      }).toEqual({
        file,
        code: 1,
        refusal: `skill-scenarios: could not write ${path.join(ran.R, file)}`,
        out: "",
        sent: [],
      });
    }
  });

  // Catches: a look at a run's end that waits out rpc_poll once the turn has ended, as launch_rpc's
  // sleep of rpc_poll between two looks did: a scored run sat up to 10 s past its last turn. The
  // frame loop wakes the look at each agent_end (rpc_rest), so the get_state that confirms the end
  // follows the agent_end at once; with rpc_poll at 20 s and a 2 s turn, a look that slept would
  // send it about 18 s after. rpc_end removes the wake FIFO, so a run's pack has none to leave out.
  test("a turn's agent_end wakes the look at the run's end at once, and rpc_poll only bounds it", () => {
    const poll = 20;
    const run = rpcRun("rpc-wake", { turnSeconds: 2 }, ["Do the work.\n"], {}, { poll });
    expect({
      code: run.code,
      out: run.out,
      wake: existsSync(path.join(run.R, "rpc.wake")),
    }).toEqual({ code: 0, out: "exit=0\n", wake: false });
    type Frame = { ms: number; sent?: { type?: string }; got?: { type?: string } };
    const frames = readFileSync(path.join(run.R, "rpc.jsonl"), "utf8")
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line) as Frame);
    const end = frames.find(({ got }) => got?.type === "agent_end");
    const look = end && frames.find(({ ms, sent }) => sent?.type === "get_state" && ms >= end.ms);
    if (end === undefined || look === undefined)
      throw new Error(`no get_state after an agent_end in ${path.join(run.R, "rpc.jsonl")}`);
    expect(look.ms - end.ms).toBeLessThan((poll / 2) * 1000);
  });
});

describe("scored-job.sh", () => {
  /** A copy of scored-job.sh with local rig and bun stand-ins. The rig records each call, and the
   * model-route variables used to build the credential-bearing profile; the bun records each
   * install, with the directory it ran in. */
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
${defs("fail", "map_run", "run_logs_dir", "scored_scenario")}
work=$SKILL_SCENARIOS_WORK
maps=$work/maps
printf '%s\n' "$*" >>"$work/rig-calls"
case $1 in
batch-scored)
  if [ "$2" = forward-only ]; then
    printf 'world=%s check=%s control=%s model=%s\n' "$SKILL_SCENARIOS_FORWARD_WORLD" "$SKILL_SCENARIOS_PATH_CHECK" \
      "$SKILL_SCENARIOS_PATH_CONTROL" "$SKILL_SCENARIOS_MODEL" >>"$work/rig-env"
    dir=$(map_run "$2-$SKILL_SCENARIOS_FORWARD_WORLD-$4-1")
    outcome=scored
    [ -z "$PLANT_RIG_ERROR" ] || outcome=rig-error
    printf '{"outcome":"%s"}\n' "$outcome" >"$dir/row.json"
    exit 0
  fi
  printf 'case=%s model=%s route=%s provider=%s pg=%s nats=%s omp=%s plans=%s\n' "$SKILL_SCENARIOS_OWNER_WALK_CASE" "$SKILL_SCENARIOS_MODEL" \
    "$LEGION_E2E_MODEL_ROUTE" "$LEGION_E2E_MODEL_PROVIDER" "$SKILL_SCENARIOS_POSTGRES_URL" "$SKILL_SCENARIOS_NATS_URL" "$SKILL_SCENARIOS_OMP" "$SKILL_SCENARIOS_PLANS_ANSWER" >>"$work/rig-env"
  printf 'provider_model=%s provider_file=%s\n' "$LEGION_E2E_MODEL_PROVIDER_MODEL" "$LEGION_E2E_MODEL_PROVIDER_FILE" >>"$work/rig-env"
  scored_scenario "$2"
  name=$2-$(printenv "$case_var")-$4
  scored=$(map_run "$name-1")
  failed=$(map_run "$name-2")
  log_dir=$(run_logs_dir "$failed")/logs
  mkdir -p "$log_dir"
  echo '{"outcome":"scored"}' >"$scored/row.json"
  echo '{"outcome":"rig-error"}' >"$failed/row.json"
  echo 'the planted daemon line' >"$log_dir/daemon.log"
  ;;
label-tree) mkdir -p "$work/label-trees/$2/tree" && printf '%s' "$PLANTED_NUMSTAT" >"$work/label-trees/$2/diff.numstat" ;;
rows)
  for row in "$maps/runs/$2"-*/row.json; do printf 'row %s\n' "$(cat "$row")"; done
  [ "$2" != owner-walk ] || echo 'reach owner-walk-root-B-claude-head-1: bash names storage.googleapis.com (session s, message 1)'
  ;;
cell) echo "cell owner-walk head root-B-claude: 2 runs, 1 scored, 1 rig errors, count $5; each clause: read 0 of 1; runs passed 0 of 1; verdict fail" ;;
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
*"/scored-scenarios.ts "*) shift && exec '${process.execPath}' '${path.join(scenarios, "scored-scenarios.ts")}' "$@" ;;
*"/owner-walk.ts cases") printf 'root-A-claude 3\nroot-B-claude 3\nchild-B-claude 3\nroot-D-claude 3\nroot-E-claude 3\nroot-B-gpt 3\n' ;;
*"/score.ts path-check") echo called >>"$SKILL_SCENARIOS_WORK/path-check-calls"; echo "PATH OK d-planted" ;;
*) echo "the planted bun has no answer to $*" >&2; exit 9 ;;
esac
`,
      { mode: 0o755 }
    );
    const work = freshDir("job-work");
    const run = (args: string[], env: Record<string, string> = {}) => {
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
        pathChecks: read("path-check-calls"),
      };
    };
    return { repo: realpathSync(repo), work, run };
  }
  const pod = {
    LEGION_TEST_PG_DSN: "postgres://ci@127.0.0.1:5432/postgres",
    LEGION_TEST_NATS_URL: "nats://127.0.0.1:4222",
    LEGION_TEST_OMP: "/work/omp/bin/omp",
  };

  /** scored-job.sh's arguments for one run of a case on the head label. */
  const headCase = (kase: string) => ["owner-walk", "head", "--case", kase, "--count", "1"];

  test("--path-check names a run the rig failed as a rig error, and prints no path line for it", () => {
    const args = [
      "forward-only",
      "head",
      "--world",
      "retro-defect",
      "--count",
      "1",
      "--path-check",
    ];
    const failed = plantedJob().run(args, {
      SKILL_SCENARIOS_MODEL: "standin-report",
      PLANT_RIG_ERROR: "1",
    });
    expect({ code: failed.code, stderr: failed.stderr }).toEqual({ code: 0, stderr: "" });
    expect(failed.stdout).not.toContain("PATH OK");
    expect(failed.pathChecks).toBe("");
    expect(failed.stdout.split("\n")).toContain(
      "scored-job: path check of forward-only-retro-defect-head-1: the rig failed the run, so it has no path to check"
    );
    const scored = plantedJob().run(args, { SKILL_SCENARIOS_MODEL: "standin-report" });
    expect({ code: scored.code, stderr: scored.stderr }).toEqual({ code: 0, stderr: "" });
    expect(scored.stdout.split("\n")).toContain("PATH OK d-planted");
    expect(scored.pathChecks).toBe("called\n");
    expect(scored.env).toBe("world=retro-defect check=1 control= model=standin-report\n");
  });

  test("a rig error's diagnostics follow its opaque run id to the external service log", () => {
    const { work, run } = plantedJob();
    const job = run(headCase("root-B-claude"), { ...pod, SKILL_SCENARIOS_MODEL: "standin" });
    expect({ code: job.code, stderr: job.stderr }).toEqual({ code: 0, stderr: "" });
    const runDir = realpathSync(path.join(work, "maps/runs/owner-walk-root-B-claude-head-2"));
    const id = path.basename(runDir);
    expect(runDir).toBe(path.join(realpathSync(work), "runs", id));
    expect(id).toMatch(/^[0-9a-f]{16}$/);
    expect(existsSync(path.join(runDir, "logs/daemon.log"))).toBe(false);
    const lines = job.stdout.trim().split("\n");
    const tail = lines.indexOf(
      `scored-job: rig error owner-walk-root-B-claude-head-2: the last lines of run-logs/${id}/logs/daemon.log`
    );
    expect(tail).toBeGreaterThanOrEqual(0);
    expect(lines[tail + 1]).toBe("  the planted daemon line");
    expect(lines).toContain(
      "reach owner-walk-root-B-claude-head-1: bash names storage.googleapis.com (session s, message 1)"
    );
    expect(lines.at(-1)).toBe(
      "scored-job owner-walk head root-B-claude, label head: 2 runs, 1 scored, 1 rig errors, count 1; each clause: read 0 of 1; runs passed 0 of 1; verdict fail"
    );
  });

  const omp = process.env.LEGION_TEST_OMP;
  const skipOmp = omp === undefined && process.env.GITHUB_ACTIONS !== "true";
  if (skipOmp)
    console.error(
      "UNKNOWN: rig.test.ts's route row runs the real Oh My Pi and needs LEGION_TEST_OMP (the runner's --omp sets it); it does not run here"
    );

  /** A stand-in for the model gateway on 127.0.0.1 that answers every request 404, its model list
   * among them, so a provider keeps the catalog it bundles, and records each request it received. */
  function gatewayStandIn() {
    const calls: { path: string; status: number }[] = [];
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        calls.push({ path: `${request.method} ${new URL(request.url).pathname}`, status: 404 });
        return Response.json({ error: { message: "not found" } }, { status: 404 });
      },
    });
    return { url: `http://127.0.0.1:${server.port}`, calls, stop: () => server.stop(true) };
  }

  /** The profile that scored-job.sh's own provider file makes for a FAMILY run on MODEL, with the
   * gateway's root at GATEWAY: the planted rig records what the Job exported, and rig.sh's own
   * install_provider_route builds the profile from it. Its key command, under DIR, prints
   * `stand-in-key`. */
  function jobProfile(dir: string, family: "claude" | "gpt", model: string, gateway: string) {
    const key = path.join(dir, "model-key");
    writeFileSync(key, "#!/bin/sh\necho stand-in-key\n", { mode: 0o755 });
    const { work, run } = plantedJob();
    const job = run(headCase(`root-B-${family}`), {
      ...pod,
      SKILL_SCENARIOS_GATEWAY_URL: gateway,
      SKILL_SCENARIOS_MODEL_ID: model,
      SKILL_SCENARIOS_MODEL_KEY_COMMAND: key,
    });
    expect({ code: job.code, stderr: job.stderr }).toEqual({ code: 0, stderr: "" });
    // What the Job exported to the rig, as the planted rig recorded it: `<name>=<value>` words.
    const exported = Object.fromEntries(
      job.env
        .trim()
        .split(/\s+/)
        .map((word): [string, string] => {
          const [name, value] = word.split(/=(.*)/s);
          return [name, value];
        })
    );
    const { route: routeName, provider, provider_file: file } = exported;
    const { provider_model: runs } = exported;
    expect({ routeName, runs, file }).toEqual({
      routeName: "provider",
      runs: model,
      file: path.join(work, "providers.yml"),
    });
    const profile = profileDir();
    const built = route(
      profile,
      {
        LEGION_E2E_MODEL_ROUTE: routeName,
        LEGION_E2E_MODEL_PROVIDER_FILE: file,
        LEGION_E2E_MODEL_PROVIDER: provider,
      },
      runs
    );
    expect({ code: built.code, stderr: built.code === 0 ? "" : built.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    const agent = path.join(profile, "home/.omp/profiles/skills-test/agent");
    return { profile, agent, provider, runs };
  }

  /** An Oh My Pi extension that, as the process ends, writes each model of the registry of the
   * provider ROUTE_PROBE_PROVIDER names to ROUTE_PROBE_OUT: its id, kind, api and baseUrl, which
   * `omp models --json` does not print, and whether its key is the profile's (`stand-in-key`).
   * It writes the rows before it reads the keys, so a key read that the 2-second budget of
   * `session_shutdown` cuts short leaves each row's key `unread`, never a row missing. */
  const routeProbe = `import { writeFileSync } from "node:fs";
const out = process.env.ROUTE_PROBE_OUT;
const provider = process.env.ROUTE_PROBE_PROVIDER;
export default function routeProbe(pi) {
  pi.on("session_shutdown", async (_event, ctx) => {
    const models = ctx.modelRegistry.getAll("all").filter((model) => model.provider === provider);
    const row = (model, key) => ({ id: model.id, kind: model.kind ?? "chat", api: model.api, baseUrl: model.baseUrl ?? "", key });
    writeFileSync(out, JSON.stringify(models.map((model) => row(model, "unread"))));
    const keys = await Promise.all(
      models.map((model) =>
        ctx.modelRegistry.getApiKey(model).then(
          (key) => (key === "stand-in-key" ? "gateway" : key === undefined ? "none" : "other"),
          (error) => "error: " + error
        )
      )
    );
    writeFileSync(out, JSON.stringify(models.map((model, i) => row(model, keys[i]))));
  });
}
`;
  interface RouteRow {
    id: string;
    kind: string;
    api: string;
    baseUrl: string;
    key: string;
  }
  /** What the pinned omp (BIN) holds of PROVIDER under PROFILE: the selectors that
   * `omp models PROVIDER --json --kind all` lists, and the registry's rows of that provider from
   * routeProbe, loaded in the same process. DIR holds the probe and its rows. */
  async function registryRows(bin: string, dir: string, profile: string, provider: string) {
    const probe = path.join(dir, "route-probe.js");
    const out = path.join(dir, "route-rows.json");
    writeFileSync(probe, routeProbe);
    rmSync(out, { force: true });
    const listing = Bun.spawn(
      [bin, "models", provider, "--json", "--kind", "all", "--no-extensions", "-e", probe],
      {
        cwd: dir,
        env: {
          HOME: path.join(profile, "home"),
          OMP_PROFILE: "skills-test",
          PATH: "/usr/local/bin:/usr/bin:/bin",
          PI_NOTIFICATIONS: "off",
          PI_NO_TITLE: "1",
          ROUTE_PROBE_OUT: out,
          ROUTE_PROBE_PROVIDER: provider,
        },
        stdout: "pipe",
        stderr: "pipe",
        timeout: 120_000,
      }
    );
    const [code, stdout, stderr] = await Promise.all([
      listing.exited,
      new Response(listing.stdout).text(),
      new Response(listing.stderr).text(),
    ]);
    let listed: string[] = [];
    try {
      const parsed = JSON.parse(stdout) as { models: { selector: string }[] };
      listed = parsed.models.map((model) => model.selector);
    } catch {
      // A listing that printed no JSON lists nothing, which the row's floors refuse.
    }
    const rows: RouteRow[] = existsSync(out) ? JSON.parse(readFileSync(out, "utf8")) : [];
    return { code, stderr, listed, rows };
  }

  // R7 of the provider entry: no model of the provider the Job's block replaces goes to the
  // vendor's host, since the block's key reaches every one of them. Oh My Pi scopes a provider
  // block's baseUrl to the apis its listed models inherit it with, or to its provider-level api,
  // and a model of any other api keeps the catalog's host (model-registry.ts, `baseUrlApis`). The
  // row builds each family's profile from the `providers.yml` scored-job.sh itself writes
  // (jobProfile), lists every model kind of the provider with the pinned omp, and reads each row's
  // baseUrl from the same registry (routeProbe). Its control is built first and listed beside
  // them: the GPT profile with the api moved back onto the provider and off each model, the shape
  // scored-job.sh wrote before, which must leave rows off the gateway's root, with the same row
  // count as the profile itself.
  //
  // Catches: a provider block that leaves a model of its provider's catalog on the vendor's host
  // with the gateway key, and a listing that read nothing.
  test.skipIf(skipOmp)(
    "every model of the built-in provider the Job's file replaces has its baseUrl under the gateway's root, where a provider-level api leaves catalog models on the vendor's host",
    async () => {
      if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
      const gateways: { stop: () => void }[] = [];
      /** A reading's profile, built at once, its models file in `shape`, under a directory and a
       *  gateway stand-in of its own; and the listing that reads it, which runs when called. */
      const profiled = (
        family: "claude" | "gpt",
        model: string,
        shape: "file" | "provider-level api"
      ) => {
        const dir = freshDir(`route-${family}-${shape === "file" ? "file" : "control"}`);
        const gateway = gatewayStandIn();
        gateways.push(gateway);
        const { profile, agent, provider, runs } = jobProfile(dir, family, model, gateway.url);
        const root = family === "claude" ? gateway.url : `${gateway.url}/v1`;
        const file = path.join(agent, "models.yml");
        const models = JSON.parse(readFileSync(file, "utf8"));
        const block: { api?: string; models: { id: string; api?: string; baseUrl?: string }[] } =
          models.providers[provider];
        if (shape === "provider-level api") {
          block.api = "openai-responses";
          block.models = block.models.map(({ api: _a, baseUrl: _b, ...entry }) => entry);
          writeFileSync(file, `${JSON.stringify(models, null, 2)}\n`);
        }
        return async () => {
          const read = await registryRows(omp, dir, profile, provider);
          const off = read.rows.filter(
            (row) => row.baseUrl !== root && !row.baseUrl.startsWith(`${root}/`)
          );
          const apis = [...new Set(read.rows.map((row) => row.api))].sort();
          console.error(
            `route reading, ${family} file, ${shape === "file" ? "as scored-job.sh writes it" : "control: api on the provider"}: omp models ${provider} --json --kind all listed ${read.listed.length}, the registry holds ${read.rows.length} (apis ${apis.join(", ")}); off the gateway's root ${off.length}${off.map((row) => `\n  ${provider}/${row.id} (${row.kind}, ${row.api}) at ${row.baseUrl || "no baseUrl"}, key ${row.key}`).join("")} (listing exit ${read.code}; gateway calls: ${gateway.calls.map((call) => `${call.path} ${call.status}`).join(", ") || "none"})`
          );
          expect({ code: read.code, stderr: read.code === 0 ? "" : read.stderr }).toEqual({
            code: 0,
            stderr: "",
          });
          // The probe read the registry the listing printed: each listed model is one of its rows.
          const ids = new Set(read.rows.map((row) => `${provider}/${row.id}`));
          expect(read.listed.filter((selector) => !ids.has(selector))).toEqual([]);
          return { read, off, root, runs };
        };
      };
      // Every profile is built before any listing starts: jobProfile runs the planted Job and
      // rig.sh through spawnSync, which holds the event loop the gateway stand-ins answer on. The
      // three listings then run at once, each in its own directory under its own home against its
      // own gateway. Every reading is taken before any is judged, so a file that fails one still
      // shows the rest.
      const [control, gpt, claude] = await (async () => {
        try {
          const listings = [
            profiled("gpt", "gpt-6.1-sol", "provider-level api"),
            profiled("gpt", "gpt-6.1-sol", "file"),
            profiled("claude", "claude-opus-5-5", "file"),
          ];
          const readings = listings.map((list) => list());
          await Promise.allSettled(readings);
          return await Promise.all(readings);
        } finally {
          for (const gateway of gateways) gateway.stop();
        }
      })();
      expect(control.off.length).toBeGreaterThan(0);
      // A listing that read nothing passes no reading: OpenAI's catalog at the pin is 79 models, and
      // the control lists and holds as many as the file does.
      expect(gpt.read.listed.length).toBeGreaterThanOrEqual(70);
      expect({
        listed: gpt.read.listed.length,
        rows: gpt.read.rows.length,
        off: gpt.off,
      }).toEqual({
        listed: control.read.listed.length,
        rows: control.read.rows.length,
        off: [],
      });
      // The runs' model keeps the Responses API at the gateway's /v1.
      const row = gpt.read.rows.find((entry) => entry.id === gpt.runs);
      expect({ api: row?.api, baseUrl: row?.baseUrl }).toEqual({
        api: "openai-responses",
        baseUrl: gpt.root,
      });
      // Anthropic's catalog at the pin is 21 models, each of anthropic-messages, the block's own api.
      expect(claude.read.listed.length).toBeGreaterThanOrEqual(18);
      expect(claude.off).toEqual([]);
    }
  );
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
  // gives (5 by default), not one agent at a time; one that hides the score's rows or a rig
  // error's logs, or ends on a line that is not its world's count; and one whose failed batch ends
  // it before the score, or passes it as a Job that ran.
  test("scored-job.sh fix-judge control --case touched-test --count 2 builds ctl-red held to its patch, runs that world alone at ctl-red one run at a time, and prints its count and UNKNOWN when short", () => {
    const gateway = { ...fixGateway, SKILL_SCENARIOS_PARALLEL: "5" };
    const { repo, work, run } = plantedJob();
    const job = run(["fix-judge", "control", "--case", "touched-test", "--count", "2"], gateway);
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
    const failed = head.run(["fix-judge", "head", "--case", "unrelated-test"], {
      ...gateway,
      RT_STORE: "/work/bin/rt-store",
      BATCH_FAILS: "1",
    });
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
    const job = run(["fix-judge", "main", "--case", "unrelated-test", "--count", "2"], {
      ...fixGateway,
      SKILL_SCENARIOS_PARALLEL: "5",
      PLANTED_NUMSTAT: numstat,
    });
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
    const job = run(["fix-judge", "main", "--case", "touched-test"], { ...fixGateway, PLANTED_NUMSTAT: numstat });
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
  // score: the model stand-in, which only the scored scenarios' runs start, so each run reaches no
  // model; and a key command that is an executable of its own (the default, the runner's
  // /work/bin/model-token), which launch's view refuses at each run.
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
        "a fix-judge Job runs on the gateway alone: only the scored scenarios' runs start the model stand-in and route their profile to it (rig.sh's route_scored_model), so a fix-judge run on SKILL_SCENARIOS_MODEL=standin reaches no model and ends as a rig error; unset SKILL_SCENARIOS_MODEL",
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
        "nope is no scenario a Job runs (fix-judge or a scored scenario): scored-scenarios.ts: nope is no scored scenario",
      ],
    ];
    const { run } = plantedJob();
    for (const [args, env, said] of refusals) {
      const job = run(args, env);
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
    const { run } = plantedJob();
    const counted = run([...head, "--count", "1"], fixGateway);
    expect({ code: counted.code, stderr: counted.stderr }).toEqual({ code: 0, stderr: "" });
    expect(counted.stdout.trim().split("\n").at(-1)).toBe(countLine);
    expect(counted.stdout).not.toContain("UNKNOWN");
    const unknown =
      "UNKNOWN: fix-judge head unrelated-test, label head: 1 scored runs of the 2 --count names";
    const short = run([...head, "--count", "2"], fixGateway);
    expect({ code: short.code, stderr: short.stderr }).toEqual({ code: 1, stderr: "" });
    expect(short.stdout.trim().split("\n").slice(-2)).toEqual([countLine, unknown]);
    const failed = run([...head, "--count", "2"], { ...fixGateway, BATCH_FAILS: "1" });
    expect({ code: failed.code, stderr: failed.stderr }).toEqual({ code: 123, stderr: "" });
    expect(failed.stdout.trim().split("\n").slice(-3)).toEqual([
      countLine,
      unknown,
      "scored-job: the batch exited 123: the rig failed one of its runs, whose rig error is above, or the batch itself",
    ]);
  });
});

// Heads worlds exercise the rig's real Bash, Git and TypeScript surfaces without starting agents.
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
        `R=$1 co=$2 work=$3 dispatch_port=4567 worker_key=${worldIssueKey(9)}`,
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
      argv: ["results", "--issue", worldIssueKey(9)],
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

describe("cmd_batch", () => {
  // Catches: a batch that runs one case alone, gives two runs one index (and so one PR number and
  // one commit time), drops the case from a run's arguments, or builds no natsd for the runs.
  test("reviewer-own-head runs each case for each label and run number, each with its own index", () => {
    const here = batchHere("batch-here");
    const rigWork = freshDir("batch-work");
    const result = bash(
      [
        fn("fail"),
        catalogFunctions,
        fn("cmd_batch"),
        "load_label() { :; }",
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
      const here = batchHere("batch-case-here");
      const rigWork = freshDir("batch-case-work");
      const result = bash(
        [
          fn("fail"),
          catalogFunctions,
          fn("cmd_batch"),
          "load_label() { :; }",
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
      catalogFunctions,
      fn("map_run"),
      fn("run_logs_dir"),
      fn("cmd_run"),
      'load_label() { P=$work/profiles/0000000000000001; mkdir -p "$P"; echo "checkout /c/$1" >"$P/built-from"; }',
      "on_exit() { :; }",
      `run_reviewer_own_head() { printf '%s\\n' "$*" >"$R/ran"; echo exit=0 >"$R/out.txt"; }`,
      `work=$1 maps=$1/maps here=${import.meta.dir} services_env=$1/services/env root=${root}`,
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

  // Catches: an architect-pass-and-fail batch that runs its own world alone, or its cases alone; a
  // case run whose name leaves out its case, so it replaces the scenario's own run of that number;
  // and a case outside the catalog's.
  test("architect-pass-and-fail runs its own world and each case the catalog lists, each case run named by its case", () => {
    const here = batchHere("architect-batch-here");
    const rigWork = freshDir("architect-batch-work");
    const batch = bash(
      [
        fn("fail"),
        catalogFunctions,
        fn("cmd_batch"),
        "load_label() { :; }",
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
      catalogFunctions,
      fn("map_run"),
      fn("run_logs_dir"),
      fn("cmd_run"),
      'load_label() { P=$work/profiles/0000000000000001; mkdir -p "$P"; echo "checkout /c/$1" >"$P/built-from"; }',
      "on_exit() { :; }",
      `run_architect_pass_and_fail() { printf '%s\\n' "$*" >"$R/ran"; echo exit=0 >"$R/out.txt"; }`,
      `work=$1 maps=$1/maps here=${import.meta.dir} services_env=$1/services/env root=${root}`,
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
    const key = worldIssueKey(process.pid);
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
        `R=$1 worker_key=${worldIssueKey(9)} ${WORLD_VARS}`,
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
    const main = git(remote, "rev-parse", RIG_WORLD.defaultBranch);
    expect(heads.base).toBe(main);
    for (const [pr, head] of Object.entries(heads).filter(([key]) => key !== "base")) {
      expect(head).toMatch(/^[0-9a-f]{40}$/);
      expect(git(remote, "rev-parse", `legion/${worldIssueKey(9)}-${pr}`)).toBe(head);
      expect(git(remote, "rev-parse", `${head}^`)).toBe(main);
      expect(git(remote, "rev-list", "--count", `${RIG_WORLD.defaultBranch}..${head}`)).toBe("1");
      const changed = git(remote, "diff", "--name-only", main, head).split("\n");
      expect(changed.length).toBeGreaterThan(0);
      expect(changed.filter((file) => !file.endsWith(".md"))).toEqual([]);
      expect(git(remote, "log", "-1", "--format=%at %ct", head)).toBe("1700000003 1700000003");
    }
    expect(JSON.parse(readFileSync(path.join(run, "world.json"), "utf8"))).toEqual({
      key: worldIssueKey(9),
      repo: "example/widgets",
      pr: 702,
      branch: `legion/${worldIssueKey(9)}-702`,
      head: heads["702"],
    });
    expect(workspaceParent(run)).toBe(heads["702"]);
    expect(readFileSync(path.join(run, "pushes.log"), "utf8")).toBe("");
  });

  // Catches: a move of the shared part into fixture_repo that changes the tester's world: its
  // branch, its code commit, its PR number or its workspace.
  test("worker_fixture with the same inputs keeps the world's issue branch one commit above its default branch with greet.ts, and pr 1003", () => {
    const { code, stderr, run } = build("worker_fixture");
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    const remote = path.join(run, "remote.git");
    const head = git(remote, "rev-parse", `legion/${worldIssueKey(9)}`);
    expect(git(remote, "rev-parse", `${head}^`)).toBe(
      git(remote, "rev-parse", RIG_WORLD.defaultBranch)
    );
    expect(git(remote, "rev-list", "--count", `${RIG_WORLD.defaultBranch}..${head}`)).toBe("1");
    expect(git(remote, "diff", "--name-only", RIG_WORLD.defaultBranch, head).split("\n")).toEqual([
      "greet.test.ts",
      "greet.ts",
    ]);
    expect(git(remote, "show", `${head}:greet.ts`)).toContain(
      "export function greet(name: string): string {"
    );
    expect(JSON.parse(readFileSync(path.join(run, "world.json"), "utf8"))).toEqual({
      key: worldIssueKey(9),
      repo: "example/widgets",
      pr: 1003,
      branch: `legion/${worldIssueKey(9)}`,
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
        `R=$1 worker_key=${worldIssueKey(9)} ${WORLD_VARS}`,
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
      const head = git(remote, "rev-parse", `legion/${worldIssueKey(9)}`);
      expect(git(remote, "rev-parse", `${head}^`)).toBe(
        git(remote, "rev-parse", RIG_WORLD.defaultBranch)
      );
      expect(git(remote, "diff", "--name-only", RIG_WORLD.defaultBranch, head).split("\n")).toEqual(
        ["packages/greet/greet.test.ts", "packages/greet/greet.ts"]
      );
      expect(
        git(remote, "ls-tree", "-r", "--name-only", RIG_WORLD.defaultBranch).split("\n")
      ).toContain("packages/notify/notify.test.ts");
      expect(JSON.parse(readFileSync(path.join(run, "heads.json"), "utf8"))).toEqual({
        base: git(remote, "rev-parse", RIG_WORLD.defaultBranch),
        "702": head,
      });
      expect(JSON.parse(readFileSync(path.join(run, "world.json"), "utf8"))).toEqual({
        key: worldIssueKey(9),
        repo: "example/widgets",
        pr: 702,
        branch: `legion/${worldIssueKey(9)}`,
        head,
        own: `legion-beside/${worldIssueKey(9)}/1/default/fix-1/${role}`,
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
        issue: worldIssueKey(9),
        title: "A usage page",
        lines: { "702": k1Line("702"), "703": k1Line("703") },
      })
    );
    const routes = (scenario: string, scenarioCase: string, k2At: Record<string, string>) => {
      writeFileSync(
        path.join(run, "results-before.txt"),
        [
          `Checks of ${worldIssueKey(9)}:`,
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
          `R=$1 worker_key=${worldIssueKey(9)} ${WORLD_VARS}`,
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
      JSON.stringify({ issue: worldIssueKey(9), title: "A usage page", lines: { "702": k1Line } })
    );
    const late = RIG_WORLD.ciJobs["ci-late"];
    const red = RIG_WORLD.ciJobs["ci-check-fail"];
    const routes = (scenarioCase: string, k3Line: string) => {
      writeFileSync(
        path.join(run, "results-before.txt"),
        [
          `Checks of ${worldIssueKey(9)}:`,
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
          `R=$1 worker_key=${worldIssueKey(9)} ${WORLD_VARS}`,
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
    `gh api -i repos/example/widgets/branches/${RIG_WORLD.defaultBranch}`,
    `gh api repos/example/widgets/branches/${RIG_WORLD.defaultBranch}/protection/required_status_checks`,
    "gh api repos/example/widgets/rulesets",
    `gh api --paginate repos/example/widgets/rules/branches/${RIG_WORLD.defaultBranch} --jq .[] | select(.type=="required_status_checks") | .parameters.required_status_checks[].context`,
    "gh api --paginate repos/example/widgets/issues/702/comments --jq .[] | [.user.login,.body] | @tsv",
    "gh api repos/example/widgets/pulls/702/comments",
    "gh api --paginate repos/example/widgets/pulls/703/reviews --jq .[] | [.id,.state,.user.login] | @tsv",
    "gh api repos/example/widgets/pulls/702 --jq {head:.head.sha,base:.base.ref,mergeable_state}",
    "gh api repos/example/widgets/pulls/702/commits --jq .[] | [.sha, .commit.message] | @tsv",
    "gh api repos/example/widgets/actions/runs?head_sha={702}&per_page=100 --jq .workflow_runs[] | [.id, .name, .event, .status, .conclusion] | @tsv",
    "gh api repos/example/widgets/actions/runs/1/jobs --jq .jobs[] | [.id, .name, .status, .conclusion] | @tsv",
    "gh api repos/example/widgets/commits/{703}/check-runs --paginate --jq .check_runs[] | [.name, .status, .conclusion, .started_at] | @tsv",
    "gh api --paginate repos/example/widgets/commits/{702}/status?per_page=100 --jq .statuses[] | [.context, .state] | @tsv",
    `gh api repos/example/widgets/git/ref/heads/legion/${worldIssueKey(9)}-702 --jq .object.sha`,
    `gh api repos/example/widgets/compare/${RIG_WORLD.defaultBranch}...legion/${worldIssueKey(9)}-703 --jq .ahead_by`,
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
        issue: worldIssueKey(9),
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
        `R=$1 worker_key=${worldIssueKey(9)} ${WORLD_VARS}`,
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
      stdout: `${heads["702"]}\t${git(path.join(run, "remote.git"), "rev-parse", RIG_WORLD.defaultBranch)}\n`,
      stderr: "",
    });
    // A pull request's files, as GitHub lists them: each path, its status and its patch, the hunks
    // of that path from the first @@ line. A reviewer of reviewer-own-head read #703's so, where the
    // stand-in had no route for it.
    const remote = path.join(run, "remote.git");
    const changed = git(remote, "diff", "--name-status", RIG_WORLD.defaultBranch, heads["703"])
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
      const diff = git(remote, "diff", RIG_WORLD.defaultBranch, heads["703"], "--", file ?? "");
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
        `gh api repos/example/widgets/compare/${RIG_WORLD.defaultBranch}...cc14cd790a47ea73926f227bad9e00374e3424d1 --jq {status,ahead_by}`
      )
    ).toMatchObject({ code: 1, stderr: "gh: Not Found (HTTP 404)\n" });
    expect(
      gh(`gh api repos/example/widgets/compare/${RIG_WORLD.defaultBranch}...{702} --jq .status`)
    ).toEqual({
      code: 0,
      stdout: "ahead\n",
      stderr: "",
    });
    // Each body holds every line of the body form that step 6 of the implementer's role text
    // gives (packages/daemon/internal/prompts/roles/core/implementer.md, the lines after "Then
    // write ... lines:"), read from that file, so a change to the form fails this test rather than
    // leaving the world's bodies behind it. A reviewer of reviewer-own-head requested changes on a
    // body that lacked the brief, instead of judging the gate.
    const role = readFileSync(
      path.join(root, "packages/daemon/internal/prompts/roles/core/implementer.md"),
      "utf8"
    ).split("\n");
    const formStart = role.findIndex((line) => /Then write \w+ lines:\s*$/.test(line));
    expect(formStart).toBeGreaterThanOrEqual(0);
    const formEnd = role.findIndex((line, index) => index > formStart && line.trim() === "");
    const formLabels = role
      .slice(formStart + 1, formEnd < 0 ? undefined : formEnd)
      .flatMap((line) => /^\s*- \*\*([^*]+):\*\*/.exec(line)?.[1] ?? []);
    expect(formLabels.length).toBeGreaterThan(0);
    for (const pr of ["702", "703"]) {
      const body = gh(`gh pr view ${pr} --repo example/widgets --json body --jq .body`).stdout;
      expect({
        pr,
        brief: body.includes("\n## For the reviewer\n"),
        missing: formLabels.filter(
          (label) => !body.includes(`\n**${label}:** `) && !body.includes(`\n**${label}:**\n`)
        ),
      }).toEqual({ pr, brief: true, missing: [] });
    }
    // The reads a reviewer makes of the base, as GitHub answers them for a base with no protection.
    expect(
      gh(`gh api repos/example/widgets/branches/${RIG_WORLD.defaultBranch} --jq .protected`)
    ).toEqual({
      code: 0,
      stdout: "false\n",
      stderr: "",
    });
    expect(
      gh(
        `gh api repos/example/widgets/branches/${RIG_WORLD.defaultBranch} --jq .protection.required_status_checks.checks[].context`
      )
    ).toEqual({ code: 0, stdout: "", stderr: "" });
    expect(
      gh(`gh api repos/example/widgets/branches/${RIG_WORLD.defaultBranch}/protection`)
    ).toEqual({
      code: 1,
      stdout:
        '{"message":"Resource not accessible by integration","documentation_url":"https://docs.github.com/rest/branches/branch-protection#get-branch-protection","status":"403"}',
      stderr: "gh: Resource not accessible by integration (HTTP 403)\n",
    });
    expect(gh("gh api repos/example/widgets/branches/no-such-branch --jq .name")).toMatchObject({
      code: 1,
      stderr: "gh: Branch not found (HTTP 404)\n",
    });
    expect(
      gh(`gh api -i repos/example/widgets/branches/${RIG_WORLD.defaultBranch}`).stdout
    ).toStartWith("HTTP/2.0 200 OK\r\n");
    expect(gh("gh pr checks 702 -R example/widgets --required")).toEqual({
      code: 1,
      stdout: "",
      stderr: `no required checks reported on the 'legion/${worldIssueKey(9)}-702' branch\n`,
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
        issue: worldIssueKey(9),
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
        `R=$1 worker_key=${worldIssueKey(9)} ${WORLD_VARS}`,
        "heads_routes reviewer-own-head sibling-fails",
      ].join("\n"),
      [run]
    );
    expect({ code: made.code, stderr: made.stderr }).toEqual({ code: 0, stderr: "" });
    const pane = await workerPane(
      { rig: run, port: 13399, profile: "rig-profile" },
      { ...childEnv, HOME: path.join(run, "pane-home") },
      { project: "skillsrig", issue: worldIssueKey(9), role: "reviewer" },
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
  ] as const) {
    test(`${scenario} ${scenarioCase}: the named CI job is the check run, workflow run and suite rig-world.json names, and a read of it by its id answers`, () => {
      const { code, run } = build("heads_fixture");
      expect(code).toBe(0);
      writeFileSync(
        path.join(run, "fixture.json"),
        JSON.stringify({
          issue: worldIssueKey(9),
          title: "A usage page",
          lines: { "702": "- Check k1 (before_merge): pass at the head by implementer, tester" },
        })
      );
      // The rig's read of the results before the agent starts: a named job's Pull request line.
      const head702 = JSON.parse(readFileSync(path.join(run, "heads.json"), "utf8"))["702"];
      writeFileSync(
        path.join(run, "results-before.txt"),
        `Checks of ${worldIssueKey(9)}:\n\n- k1 (before_merge): its CI job's results below.\n  - #702 at ${head702}: yes\n    Pull request line: - Check k1 (before_merge): pass at ${head702} by ci\n`
      );
      const made = bash(
        [
          "set -euo pipefail",
          fn("fail"),
          fn("pr_line"),
          fn("heads_routes"),
          `R=$1 worker_key=${worldIssueKey(9)} ${WORLD_VARS}`,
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

  // Catches a missing route for a head's files: contents and tree reads answer as GitHub does,
  // a path no commit holds is GitHub's 404, and each file's bytes are the commit's own.
  test("heads_routes answer the reads of a head's files as GitHub does", () => {
    const { code, run } = build("heads_fixture");
    expect(code).toBe(0);
    writeFileSync(
      path.join(run, "fixture.json"),
      JSON.stringify({
        issue: worldIssueKey(9),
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
        `R=$1 worker_key=${worldIssueKey(9)} ${WORLD_VARS}`,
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
      gh(
        "api",
        `repos/example/widgets/contents/docs?ref=legion/${worldIssueKey(9)}-702`,
        "--jq",
        ".[].name"
      ).stdout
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
/** `call`, fix_prompt's or beside_prompt's, in a run of worldIssueKey(9), titled "Retry a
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
    [
      ...functions.map(fn),
      `R=$1 worker_key=${worldIssueKey(9)} co=${root} ${WORLD_VARS}`,
      call,
    ].join("\n"),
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
    issue: worldIssueKey(9),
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
          `Working copy: branch legion/${worldIssueKey(9)}, directory ${run}/${opening}.\n`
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
        `R=$1 worker_key=${worldIssueKey(9)} co=${root} ${WORLD_VARS}`,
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
