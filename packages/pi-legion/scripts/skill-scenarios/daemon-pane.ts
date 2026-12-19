/**
 * The rig's reading of the Legion daemon: `daemon-pane.go`, run with `go run -overlay` as a main
 * inside a checkout's daemon module, which is how it reaches the daemon's internal packages. The
 * rig asks it rather than restating the daemon: a change to the daemon reaches the rig by
 * construction. The exceptions are `daemon-pane.go`'s own copies of the daemon's tables of the
 * handoff words and role phases (`handoffWords`, `rolePhases`), its resolution of the real gh,
 * its write of the claim's gh bundle, its rule that the launcher directory leads a pane's PATH,
 * its join and write of a system prompt, the parts of a step of a role of the deployment
 * (`stepPromptPaths`), the sentence that tells an architect the roles of its deployment
 * (`deploymentRolesLine`), the sentence that tells it the models a role of its plan can name
 * (`modelsFragmentCopy`), the sentence of its production check (`productionCheckLine`), and its
 * rule of an owner's launch and its read and copy of a plan guidance. The program carries these
 * because one program runs against each label's checkout of the daemon module, and an older one
 * names them otherwise or lacks them; each one's comment says so. `daemon-pane_test.go` holds
 * the step parts, the role, models and production check sentences, the owner rule, the read, the
 * copy and the join to the daemon's at this checkout
 * (`goInDaemonModule` compiles it with the program under `go test -c`).
 * `workerPane` builds a phase worker's whole pane environment over it, `composeRolePrompt` the
 * prompt a launch of any role starts with, and `composeStepPrompt` the prompt a launch of a step
 * of a role of the rig's deployment starts with.
 */
import { existsSync, mkdtempSync, readFileSync, realpathSync, rmSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import type { LegionRole } from "@legion/contracts";
import { DEFAULT_ENVOY_URL } from "@legion/envoy-client/envoy-settings";
import { sessionConfigFile, sessionEnvoySettings } from "@legion/envoy-client/session-settings";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { goOutputSync } from "@legion/test-fixtures/go-command";
import { prebuiltProgram } from "../../test/prebuilt";
import { withGoOverlay } from "./go-overlay";
import { RIG_WORLD } from "./rig-world";

/** This checkout's daemon module, the one the rig reads unless a run names another checkout's. */
export const DAEMON_MODULE = path.resolve(import.meta.dir, "../../../daemon");

const PROGRAM = path.join(import.meta.dir, "daemon-pane.go");

/** The test file daemon-pane.test.ts builds the program with (`goInDaemonModule`'s `test`). */
export const PROGRAM_TEST = path.join(import.meta.dir, "testdata", "daemon-pane_test.go");

/** The daemon module's table of its top-level keys, a path of the module. */
export const KEY_TABLE = "internal/config/keytable.go";

/** The one transform of a key table that drops a key's row (key-table-without.sh), which
 * daemon-pane-build.sh builds the program against too. */
const KEY_TABLE_WITHOUT = path.join(import.meta.dir, "key-table-without.sh");

/** The key whose row daemon-pane-build.sh also builds the program without, as
 * `daemon-pane-unkeyed`, beside the table it built it against, `keytable-without-<key>.go`. */
const UNKEYED = "plan_guidance";

/** `module`'s key table (KEY_TABLE) without the row of `key`: the daemon of a checkout before that
 * key, read without a clone of one. A table whose row is not one brace block throws, naming why. */
export function keyTableWithout(module: string, key: string): string {
  const result = Bun.spawnSync(["bash", KEY_TABLE_WITHOUT, key, path.join(module, KEY_TABLE)], {
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  if (result.exitCode !== 0) {
    throw new Error(
      `key-table-without.sh exited ${result.exitCode}: ${result.stderr.toString().trim()}`
    );
  }
  return result.stdout.toString();
}

/**
 * What Bazel built of the program in this checkout's daemon module, for `command`, where the run
 * names that build (SKILL_SCENARIOS_DAEMON_PANE: //packages/pi-legion:bun_test names
 * //packages/pi-legion:daemon_pane_programs, read through `prebuiltProgram`) and the call asks for
 * that very build: `module` is this checkout's daemon module, and `files` stands the program alone
 * for a run, or the program and PROGRAM_TEST for a test, or the program and a KEY_TABLE whose bytes
 * are the ones Bazel built `daemon-pane-unkeyed` against for a run. Undefined for any other call,
 * which builds its own: another checkout's module, or an overlay of another file.
 */
function prebuiltFor(
  module: string,
  files: Readonly<Record<string, string>>,
  command: "run" | "test"
): string | undefined {
  const programs = prebuiltProgram("SKILL_SCENARIOS_DAEMON_PANE");
  if (programs === undefined || realpathSync(module) !== realpathSync(DAEMON_MODULE)) {
    return undefined;
  }
  const given = Object.entries(files);
  const unkeyedTable = path.join(programs, `keytable-without-${UNKEYED}.go`);
  const table = files[KEY_TABLE];
  if (
    command === "run" &&
    given.length === 2 &&
    files["cmd/daemon-pane/main.go"] !== undefined &&
    path.resolve(files["cmd/daemon-pane/main.go"]) === PROGRAM &&
    table !== undefined &&
    readFileSync(table).equals(readFileSync(unkeyedTable))
  ) {
    return path.join(programs, "daemon-pane-unkeyed");
  }
  // `string | undefined`: a name of `files` the table does not hold reads as undefined.
  const wanted: Record<string, string | undefined> =
    command === "run"
      ? { "cmd/daemon-pane/main.go": PROGRAM }
      : { "cmd/daemon-pane/main.go": PROGRAM, "cmd/daemon-pane/main_test.go": PROGRAM_TEST };
  if (
    given.length !== Object.keys(wanted).length ||
    !given.every(([name, file]) => wanted[name] === path.resolve(file))
  ) {
    return undefined;
  }
  return path.join(programs, command === "run" ? "daemon-pane" : "daemon-pane.test");
}

/** Runs `./cmd/daemon-pane` in `module` and returns its stdout: for `run`, the program, `go run`,
 * with `args`; for `test`, its test binary, built by `go test -c`, with `args`, the binary's flags
 * (`-test.run`, `-test.v`). `input` is its stdin, the caller's own when there is none. Each key of
 * `files` is a path of the module, and the overlay stands the rig's file its value names there:
 * `daemon-pane.go` as `cmd/daemon-pane/main.go`, for a test `daemon-pane_test.go` as
 * `cmd/daemon-pane/main_test.go` beside it, and a file of the module for a run against a daemon
 * that differs from this checkout's in that file alone. The
 * `cmd/daemon-pane` directory is the overlay's alone, never made in the checkout, and `go test`
 * runs a test binary and its vet in the package's directory on disk, so a test is built with vet
 * off and its binary run in the run's scratch directory, which holds the overlay file too. Where
 * Bazel built that very program or test binary (`prebuiltFor`), it runs that build, in the same
 * directory, and builds nothing. */
export function goInDaemonModule(
  module: string,
  files: Record<string, string>,
  command: "run" | "test",
  args: readonly string[],
  input?: string
): string {
  const scratch = mkdtempSync(path.join(os.tmpdir(), "daemon-pane-"));
  const prebuilt = prebuiltFor(module, files, command);
  const replace = Object.fromEntries(
    Object.entries(files).map(([name, file]) => [path.join(module, name), file])
  );
  try {
    if (prebuilt !== undefined) {
      return spawnOrThrow([prebuilt, ...args], command === "run" ? module : scratch, input);
    }
    return withGoOverlay(
      replace,
      (overlay) => {
        if (command === "run") {
          return goOutputSync(["run", "-overlay", overlay, "./cmd/daemon-pane", ...args], {
            cwd: module,
            stdin: input === undefined ? "inherit" : new TextEncoder().encode(input),
          });
        }
        const binary = path.join(scratch, "daemon-pane.test");
        const built = goOutputSync(
          ["test", "-c", "-vet=off", "-o", binary, "-overlay", overlay, "./cmd/daemon-pane"],
          { cwd: module, stdin: "inherit" }
        );
        // `go test -c` exits 0 and writes no binary for a package with no test file.
        if (!existsSync(binary)) {
          throw new Error(`go test -c in ${module} wrote no test binary: ${built.trim()}`);
        }
        return spawnOrThrow([binary, ...args], scratch, input);
      },
      scratch
    );
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}

/** Runs `argv` in `cwd`, `input` on its stdin (the caller's own when there is none), and
 * returns its stdout, or throws with its stderr and its stdout, where a test binary reports a
 * failed test, when it exits other than 0. */
function spawnOrThrow(argv: readonly string[], cwd: string, input?: string): string {
  const result = Bun.spawnSync([...argv], {
    cwd,
    stdin: input === undefined ? "inherit" : new TextEncoder().encode(input),
    stdout: "pipe",
    stderr: "pipe",
  });
  if (result.exitCode !== 0) {
    const report = [result.stderr.toString().trim(), result.stdout.toString().trim()]
      .filter((text) => text !== "")
      .join("\n");
    throw new Error(`${argv.join(" ")} in ${cwd} exited ${result.exitCode}: ${report}`);
  }
  return result.stdout.toString();
}

/** Runs daemon-pane.go in `module` with `args`, `input` on its stdin (the caller's own stdin when
 * there is none), and returns its stdout. */
export function runDaemonPane(module: string, args: readonly string[], input?: string): string {
  return goInDaemonModule(module, { "cmd/daemon-pane/main.go": PROGRAM }, "run", args, input);
}

/** The prompt a launch of `role` starts with, as the daemon in `module` composes it (daemon-pane.go
 * `prompt`): the role's parts, a blank line, then its addressing, which for an architect goes on
 * with the roles of the rig's deployment where the module's daemon has the key `roles`, then with
 * the models sentence of a deployment that lists none where it has the key `models`, for the
 * architect of a tree's root then with the design gate steps, and for every architect ends with
 * the production check where the module's daemon has the key `production_check`, byte for byte as
 * the daemon writes the prompt file. The claim is the rig's: its issue is the root of its tree, or
 * a child under that root, in the world's repository (`RIG_WORLD`). `planGuidance` is the path of
 * a deployment's plan guidance file: an owner's prompt then ends with a blank line and the daemon's
 * copy of that file, and any other role's is unchanged; a checkout whose daemon has no key
 * `plan_guidance` refuses it. */
export function composeRolePrompt(
  module: string,
  role: LegionRole,
  root: boolean,
  options: { planGuidance?: string } = {}
): string {
  const guidance =
    options.planGuidance === undefined ? [] : ["--plan-guidance", options.planGuidance];
  return runDaemonPane(module, [
    "prompt",
    role,
    root ? "root" : "child",
    RIG_WORLD.repository,
    RIG_WORLD.defaultBranch,
    ...guidance,
  ]);
}

/** The two roles of the rig's deployment (daemon-pane.go's `rigRoles`): the checker, whose steps
 * are of the type testing, and the critic, of the type review. */
export type RigRole = "checker" | "critic";

/** The prompt a launch of a step of `role` starts with, as the daemon in `module` composes it
 * (daemon-pane.go `prompt step`): the headless part every phase worker is told, the role's own
 * prompt file, `promptFile`, then the daemon's part every phase worker ends with, a blank line, then
 * the addressing of the rig's claim of that role on a child issue in the world's repository
 * (`RIG_WORLD`), byte for byte as the daemon writes the prompt file. It throws where the module's
 * daemon has no key `roles`, since no launch of that daemon starts a role of a deployment. */
export function composeStepPrompt(
  module: string,
  promptFile: string,
  role: RigRole = "checker"
): string {
  return runDaemonPane(module, [
    "prompt",
    "step",
    path.resolve(promptFile),
    RIG_WORLD.repository,
    RIG_WORLD.defaultBranch,
    role,
  ]);
}

/** The claim a pane is launched for and the rig's stand-ins for what the daemon knows at boot
 * (daemon-pane.go's paneRequest). `environ` is the environment the daemon itself was started
 * under, which the pane inherits less the names Legion owns. `ghToken` stands in for the claim's
 * GitHub App token: it is rendered into the claim's gh bundle under
 * `<stateDir>/secrets/<claim>-gh`, the pane's `LEGION_GH_OWNERS_DIR`, whose one owner's directory
 * is its `GH_CONFIG_DIR`, and its `LEGION_GH_PATH` is `ghPath` when the rig names one (its
 * recording stand-in), else the real gh as the daemon resolves it at boot, the first `gh` on the
 * daemon's PATH past its launcher directory, refused when that is a script; omitted, the pane gets
 * no gh variable, as from a daemon with no GitHub Apps. */
interface PaneRequest {
  readonly project: string;
  readonly issue: string;
  readonly role: string;
  readonly stateDir: string;
  readonly workspace: string;
  readonly daemonUrl: string;
  readonly envoyUrl: string;
  readonly natsUrls: readonly string[];
  readonly bootTokenFile: string;
  readonly ghToken?: string;
  readonly environ: readonly string[];
  readonly ghPath?: string;
  readonly systemPrompt?: boolean;
  /** The issue's repository and its default branch: rig-world.json's (`RIG_WORLD`). */
  readonly repository: string;
  readonly defaultBranch: string;
}

/** What the daemon tells the pane: every variable, PATH included, and, for a request that asks for
 * it, the one `--append-system-prompt` argument as shell text. */
export interface DaemonPane {
  readonly env: Record<string, string>;
  readonly systemPromptArgument?: string;
}

/** The stand-in for the claim's GitHub App token: `daemon-pane.go` renders it into the claim's gh
 * files, and the pane's own `gh auth token` prints it. Random, as a real one is, since a process
 * that reads it holds it and scrubs it from every line it prints
 * (`@legion/contracts/held-secrets`). */
export const RIG_GH_TOKEN = fixtureSecret("gh");

/** Where a worker pane runs: the stand-in daemon's port and the Oh My Pi profile, with state
 * and workspace paths that default to `state` and `ws` under the run directory (`rig`). */
export interface WorkerLaunch {
  readonly rig: string;
  readonly stateDir?: string;
  readonly workspace?: string;
  readonly port: number;
  readonly profile: string;
}

/** The claim a worker pane is launched for: its project, issue and role. */
export interface WorkerClaim {
  readonly project: string;
  readonly issue: string;
  readonly role: LegionRole;
}

/** Where a pane's daemon is read from: a checkout's daemon module (`DAEMON_MODULE` for this one),
 * whose embedded role prompts compose the pane's system prompt when `systemPrompt` is set. */
export interface PaneSource {
  readonly daemonModule: string;
  readonly systemPrompt?: boolean;
  /** The real gh the pane is told, as an operator names one with `LEGION_GH_PATH`: the rig's
   * recording stand-in. Omitted, the daemon's own resolution on the inherited PATH past the
   * launcher directory. */
  readonly ghPath?: string;
}

/** The pane the Legion daemon's tmux runtime gives a phase worker for `claim`, pointed at the
 * scratch state directory and the stand-in daemon, over the caller's own environment. Everything
 * the daemon tells the pane comes from the daemon's own functions in `source`'s module
 * (`daemon-pane.go`): what a pane inherits — `inherited` less the names Legion owns, which is the
 * daemon's own rule (`tmux.PaneEnvironment`: every credential-shaped name, every `LEGION_*`, the
 * `PG*` names, the names that place or identify a session, the git identity and configuration,
 * `TMUX` and `TMUX_PANE`, and the names a runtime tells a pane itself) — and over it the claim's
 * identity, the daemon URL, the state directory and workspace, Envoy (the listener and NATS the
 * pane's own extension reaches from the caller's environment and the profile's envoy.json,
 * `envoySettings`, which reads no Envoy from the workspace's `.envoy/envoy.json`; the default
 * listener and no NATS when that Envoy is off), the claim's gh bundle, which holds `RIG_GH_TOKEN`
 * (`LEGION_GH_OWNERS_DIR`, `GH_CONFIG_DIR` and `LEGION_GH_PATH`, `source.ghPath`, or the first
 * `gh` on the inherited PATH past the launcher directory, which must be no script), with
 * `GH_TOKEN`, `GITHUB_TOKEN` and `GH_HOST` set empty, `PI_SHELL_PREFIX`, the boot token pointer
 * (`<state>/secrets/boot`, the file the stand-in checks), and PATH led by the launcher directory,
 * which the caller's own PATH leads with as a tmux daemon's must; no grant file, since the
 * `legion` tool mints its grants in-process and no agent runs `legion` from bash; and, with
 * `systemPrompt`, the system prompt argument. The rig's own profile comes after that answer, as
 * an operator's `pane_env` comes after what a pane inherits: the daemon tells a pane no profile,
 * and it drops the caller's `PI_CODING_AGENT_DIR`, which places a session. The profile's agent
 * directory, and so its envoy.json, is under the inherited `HOME`. Rejects `envoy: <why>` when
 * that Envoy is off with an error, or on with inbound messages off (`inbound.off`: no NATS
 * server, or its seed refused), since the pane's Legion claim refuses then. */
export async function workerPane(
  launch: WorkerLaunch,
  inherited: NodeJS.ProcessEnv,
  claim: WorkerClaim,
  source: PaneSource
): Promise<DaemonPane> {
  const daemonEnv: Record<string, string> = {};
  for (const [key, value] of Object.entries(inherited)) {
    if (value !== undefined) daemonEnv[key] = value;
  }
  const home = daemonEnv.HOME ?? os.homedir();
  const stateDir = launch.stateDir ?? path.join(launch.rig, "state");
  const workspace = launch.workspace ?? path.join(launch.rig, "ws");
  const profileEnv = {
    ...daemonEnv,
    OMP_PROFILE: launch.profile,
    PI_CODING_AGENT_DIR: path.join(home, ".omp", "profiles", launch.profile, "agent"),
  };
  const envoy = await sessionEnvoySettings(sessionConfigFile("omp", profileEnv), profileEnv, {
    cwd: workspace,
  });
  if (!envoy.enabled && envoy.error !== null) throw new Error(`envoy: ${envoy.error}`);
  if (envoy.enabled && "off" in envoy.inbound) throw new Error(`envoy: ${envoy.inbound.off}`);
  const request: PaneRequest = {
    ...claim,
    stateDir,
    workspace,
    daemonUrl: `http://127.0.0.1:${launch.port}`,
    envoyUrl: envoy.enabled ? envoy.url : DEFAULT_ENVOY_URL,
    natsUrls: envoy.enabled && "natsUrls" in envoy.inbound ? envoy.inbound.natsUrls : [],
    bootTokenFile: path.join(stateDir, "secrets", "boot"),
    ghToken: RIG_GH_TOKEN,
    environ: Object.entries(daemonEnv).map(([key, value]) => `${key}=${value}`),
    systemPrompt: source.systemPrompt,
    ghPath: source.ghPath,
    repository: RIG_WORLD.repository,
    defaultBranch: RIG_WORLD.defaultBranch,
  };
  const pane = JSON.parse(
    runDaemonPane(source.daemonModule, ["pane"], JSON.stringify(request))
  ) as DaemonPane;
  return {
    ...pane,
    env: {
      ...pane.env,
      OMP_PROFILE: profileEnv.OMP_PROFILE,
      PI_PROFILE: launch.profile,
      PI_CODING_AGENT_DIR: profileEnv.PI_CODING_AGENT_DIR,
      PI_NOTIFICATIONS: "off",
      PI_NO_TITLE: "1",
    },
  };
}
