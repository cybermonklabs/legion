/**
 * The rig's reading of the Legion daemon: `daemon-pane.go`, run with `go run -overlay` as a main
 * inside a checkout's daemon module, which is how it reaches the daemon's internal packages. The
 * rig asks it rather than restating the daemon: a change to the daemon reaches the rig by
 * construction. The exceptions are `daemon-pane.go`'s own copies of the daemon's table of the
 * handoff words, its resolution of the real gh, its rule that the launcher directory leads a
 * pane's PATH, and its join and write of a system prompt, which the program carries because one
 * program runs against each label's checkout of the daemon module, and an older one names them
 * otherwise or lacks them; each one's comment says so. `workerPane`
 * builds a phase worker's whole pane environment over it, and `composeRolePrompt` the prompt a
 * launch of any role starts with.
 */
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import type { LegionRole } from "@legion/contracts";
import { DEFAULT_ENVOY_URL } from "@legion/envoy-client/envoy-settings";
import { sessionConfigFile, sessionEnvoySettings } from "@legion/envoy-client/session-settings";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { RIG_WORLD } from "./rig-world";

/** This checkout's daemon module, the one the rig reads unless a run names another checkout's. */
export const DAEMON_MODULE = path.resolve(import.meta.dir, "../../../daemon");

const PROGRAM = path.join(import.meta.dir, "daemon-pane.go");

/** Runs daemon-pane.go in `module` with `args`, `input` on its stdin (the caller's own stdin when
 * there is none), and returns its stdout. */
export function runDaemonPane(module: string, args: readonly string[], input?: string): string {
  const scratch = mkdtempSync(path.join(os.tmpdir(), "daemon-pane-"));
  try {
    const overlay = path.join(scratch, "overlay.json");
    const main = path.join(module, "cmd", "daemon-pane", "main.go");
    writeFileSync(overlay, JSON.stringify({ Replace: { [main]: PROGRAM } }));
    const result = Bun.spawnSync(["go", "run", "-overlay", overlay, "./cmd/daemon-pane", ...args], {
      cwd: module,
      stdin: input === undefined ? "inherit" : new TextEncoder().encode(input),
      stdout: "pipe",
      stderr: "pipe",
    });
    if (result.exitCode !== 0) {
      throw new Error(
        `daemon-pane ${args.join(" ")} in ${module} exited ${result.exitCode}: ${result.stderr.toString().trim()}`
      );
    }
    return result.stdout.toString();
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}

/** The prompt a launch of `role` starts with, as the daemon in `module` composes it (daemon-pane.go
 * `prompt`): the role's parts, a blank line, then its addressing, and for the architect of a tree's
 * root (`root`) the design gate steps after that, byte for byte as the daemon writes the prompt
 * file. The claim is the rig's: its issue is the root of its tree, or a child under that root, in
 * the world's repository (`RIG_WORLD`). */
export function composeRolePrompt(module: string, role: LegionRole, root: boolean): string {
  return runDaemonPane(module, [
    "prompt",
    role,
    root ? "root" : "child",
    RIG_WORLD.repository,
    RIG_WORLD.defaultBranch,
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

/** Where a worker pane runs: the run directory that stands for the daemon's state directory and
 * the issue's workspace, the stand-in daemon's port, and the Oh My Pi profile. */
export interface WorkerLaunch {
  readonly rig: string;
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
  const stateDir = path.join(launch.rig, "state");
  const workspace = path.join(launch.rig, "ws");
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
