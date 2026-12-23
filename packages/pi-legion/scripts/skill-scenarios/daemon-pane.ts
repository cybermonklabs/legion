import { existsSync, mkdtempSync, readFileSync, realpathSync, rmSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import type { LegionRole } from "@legion/contracts";
import { DEFAULT_ENVOY_URL } from "@legion/envoy-client/envoy-settings";
import { sessionConfigFile, sessionEnvoySettings } from "@legion/envoy-client/session-settings";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { prebuiltProgram } from "../../test/prebuilt";
import { withGoOverlay } from "./go-overlay";
import { RIG_WORLD } from "./rig-world";

export const DAEMON_MODULE = path.resolve(import.meta.dir, "../../../daemon");

const PROGRAM = path.join(import.meta.dir, "daemon-pane.go");

export const PROGRAM_TEST = path.join(import.meta.dir, "testdata", "daemon-pane_test.go");

export const KEY_TABLE = "internal/config/keytable.go";

const KEY_TABLE_WITHOUT = path.join(import.meta.dir, "key-table-without.sh");

const UNKEYED = "plan_guidance";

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
          return spawnOrThrow(
            ["go", "run", "-overlay", overlay, "./cmd/daemon-pane", ...args],
            module,
            input
          );
        }
        const binary = path.join(scratch, "daemon-pane.test");
        const built = spawnOrThrow(
          ["go", "test", "-c", "-vet=off", "-o", binary, "-overlay", overlay, "./cmd/daemon-pane"],
          module
        );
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

export function runDaemonPane(module: string, args: readonly string[], input?: string): string {
  return goInDaemonModule(module, { "cmd/daemon-pane/main.go": PROGRAM }, "run", args, input);
}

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

export type RigRole = "checker" | "critic";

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
  readonly repository: string;
  readonly defaultBranch: string;
}

export interface DaemonPane {
  readonly env: Record<string, string>;
  readonly systemPromptArgument?: string;
}

export const RIG_GH_TOKEN = fixtureSecret("gh");

export interface WorkerLaunch {
  readonly rig: string;
  readonly stateDir?: string;
  readonly workspace?: string;
  readonly port: number;
  readonly profile: string;
}

export interface WorkerClaim {
  readonly project: string;
  readonly issue: string;
  readonly role: LegionRole;
}

export interface PaneSource {
  readonly daemonModule: string;
  readonly systemPrompt?: boolean;
  readonly ghPath?: string;
}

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
