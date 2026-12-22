import { beforeAll } from "bun:test";
import { existsSync, mkdirSync, realpathSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import path from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { spawnWithin, type Wait } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { SyncSubprocess } from "bun";
import { OWNER_CASES_FIXTURE } from "./owner-cases-fixture";
import { RIG_STEP } from "./test-limit";

export const SYSTEMCTL_USER_MANAGER =
  '#!/bin/sh\n[ "$#" = 2 ] && [ "$1" = --user ] && [ "$2" = show-environment ]\n';

/** What the rows of a rig test file (rig.test.ts, rig-judge-omp.test.ts) start rig.sh with. */
export interface RigChildren {
  /** The directory each rig.sh run's work directory goes in (below). */
  readonly workRoot: string;
  /** The file's work directory, which its afterAll removes. */
  readonly work: string;
  /** The operator's home the probes must not reach, and every child's HOME. */
  readonly operatorHome: string;
  /** The caller's PATH, which a row puts its stand-ins ahead of. */
  readonly callerPath: string;
  /** The caller's mise data directory, where the caller names one. */
  readonly miseData: string | undefined;
  /** The developer's home, as a real path. */
  readonly developerHome: string;
  /** The variables every child gets (below). */
  readonly childEnv: Readonly<Record<string, string>>;
  /** Runs ARGV within WAIT's bound (spawnWithin), in the children's cwd, with childEnv and ENV over it. */
  childSpawn(
    wait: Wait,
    argv: string[],
    env?: Record<string, string | undefined>
  ): SyncSubprocess<"pipe", "pipe">;
}

/** The go settings a caller's go runs under (bazel/tools/with-tools.sh sets each for the declared go,
 * and a CI job's test_env passes its own), which the rig's children keep. */
const GO_SETTINGS = [
  "GOCACHE",
  "GOENV",
  "GOFLAGS",
  "GOINSECURE",
  "GOMODCACHE",
  "GONOPROXY",
  "GONOSUMDB",
  "GOPATH",
  "GOPRIVATE",
  "GOPROXY",
  "GOROOT",
  "GOSUMDB",
  "GOTOOLCHAIN",
  "GOWORK",
] as const;

/** The programs a run of the rig takes Bazel's build of rather than linking its own
 *  (packages/pi-legion/BUILD.bazel _ROW_PROGRAMS, test/prebuilt.ts), which the rig's children keep,
 *  with the TEST_SRCDIR their runfiles paths are read under: a child that lost one links its own
 *  with go, which compiles the daemon or envoy module from an empty cache and passes the row's
 *  bound on a loaded machine, and one that kept a runfiles path without TEST_SRCDIR fails, naming
 *  the variable. */
const PREBUILT_PROGRAMS = [
  "LEGION_TEST_DISPATCH_SERVER",
  "LEGION_TEST_LEGION",
  "SKILL_SCENARIOS_DAEMON_PANE",
  "TEST_SRCDIR",
] as const;

/**
 * The work directory, the operator's home and the children's environment of one rig test file,
 * reserved and staged for that file: call it once, at the file's own module scope, since the work
 * directory's removal is registered there (temporaryDirectory). `file` names the file in the one
 * line printed when the work directory cannot be on memoryRoot.
 *
 * The work directory goes in memoryRoot, so /dev/shm where the machine has a tmpfs there, unless
 * its real path holds a character other than letters, digits and `/._-`, or is in the developer's
 * home, and then /tmp. A plain path, because the model route installers and judge-omp write the
 * path of each key command, and of the key file, into a profile as one plain `!command` word, and
 * refuse any other character in it (install-model-gateway.sh and install-key-file-model-route.sh at
 * `--dest`, rig.sh's judge_keys at the key file): under a TMPDIR with a space or a quote in its name,
 * every row that installs a route failed on that refusal. Not in the developer's home, because the
 * children's cwd is in this directory (memoryRoot gives TMPDIR where /dev/shm does not suit, and a
 * TMPDIR can be in the home). A tmpfs, because the file's afterAll removes the whole directory under
 * the file's 60 s: on the disk TMPDIR names, that removal of about 1,600 entries took 70 to 90 s at
 * a five-minute load of about 2,200, and failed the file with "a beforeEach/afterEach hook timed
 * out" after every row had passed. `need` holds what the rows write there themselves: profiles,
 * plugin trees, checkouts and logs. No row writes Oh My Pi's native module there, about 125 MiB a
 * pin: each row that runs the real binary first links it into the .omp/natives that binary reads,
 * from the one copy under the user's cache directory (linkOmpNatives).
 *
 * The children's cwd: the test runner's own cwd is in the checkout, and every checkout on a devbox
 * is in the developer's home. mise reads a config file in the cwd and in each directory above it.
 * Under a HOME that is not the developer's, it reads the developer's ~/.config/mise/config.toml
 * found there as the config of a project, not as its global config. That file holds [settings],
 * [env] and [tool_alias], and mise loads each of them only from a trusted file. Under that HOME no
 * record marks the file trusted, so every mise shim exits 1 there, python3 included ("Config files
 * in /home/<user>/.config/mise/config.toml are not trusted", in services_up's row). The work
 * directory is not in the developer's home, so no directory above this one is.
 *
 * The operator's home holds the one thing a probe looks for in it: a judge that could read it would
 * list its .ssh. It and the children's cwd are staged in a hook, below the one the reservation
 * registered: a run that selects no row of the file makes none of them. Each level is made on its
 * own, never with `recursive`, so the hook makes nothing above the reserved root and a root the
 * fixture did not make is an error there rather than a directory nothing removes.
 *
 * The children's environment: the caller's PATH, a HOME of the file's own, and the caller's mise
 * data and config directories when the caller names them. A tool on PATH can be a mise shim (jq and
 * jj are, on a devbox). Under a fresh HOME such a shim finds neither its installs nor its global
 * config, so it fails. make_omp_home keeps the operator's two directories for the processes it
 * starts for the same reason, and base_env passes MISE_DATA_DIR to every agent. A caller that names
 * neither variable gets neither: the developer's own home decides nothing here. A Bun process
 * started under that HOME keeps no transpiler cache there (`bunCacheOff`). Each owner-cases case a
 * child reads is of the tests' case list (owner-cases-fixture.ts). The caller's Go settings
 * (GO_SETTINGS) reach each child as the caller names them, for the same reason: a child that runs
 * go (daemon-pane.ts's `go run`) under a fresh HOME without them takes go's defaults, a module cache
 * under that HOME and proxy.golang.org, so it downloads every module again, and under bazel test,
 * whose tests reach no network, it fails; with them it reads the modules bazel/tools' go tool
 * declares (GOPROXY=file://…) into the test's own caches. The programs a run takes Bazel's build of
 * (PREBUILT_PROGRAMS) reach each child for the same reason: a child that lost one links its own,
 * compiling the daemon or envoy module from the test's empty cache.
 */
export function useRigChildren(file: string): RigChildren {
  const memory = memoryRoot({ need: 256 * 1024 * 1024 });
  const memoryPath = realpathSync(memory);
  // A HOME that does not exist holds no config, and realpathSync would throw on it.
  const developerHome = existsSync(homedir()) ? realpathSync(homedir()) : path.resolve(homedir());
  const fromHome = path.relative(developerHome, memoryPath);
  const inDeveloperHome = !(
    fromHome === ".." ||
    fromHome.startsWith(`..${path.sep}`) ||
    path.isAbsolute(fromHome)
  );
  const workRoot = /^[A-Za-z0-9/._-]+$/.test(memoryPath) && !inDeveloperHome ? memory : "/tmp";
  if (workRoot !== memory) {
    console.error(
      `${file}: ${memory} holds a character a plain \`!command\` word cannot, or is in ${developerHome}, so the work directory is under /tmp`
    );
  }
  const work = temporaryDirectory("skill-scenarios-rig", { root: workRoot });
  const operatorHome = path.join(work, "operator-home");
  const childCwd = path.join(work, "child-cwd");
  beforeAll(() => {
    mkdirSync(operatorHome);
    mkdirSync(path.join(operatorHome, ".ssh"));
    writeFileSync(path.join(operatorHome, ".ssh", "id_ed25519"), "not a key\n", { mode: 0o600 });
    mkdirSync(childCwd);
  });
  const callerPath = process.env.PATH ?? "";
  const miseData =
    process.env.MISE_DATA_DIR ??
    (process.env.XDG_DATA_HOME === undefined
      ? undefined
      : path.join(process.env.XDG_DATA_HOME, "mise"));
  const childEnv = {
    ...bunCacheOff,
    ...Object.fromEntries(
      [...GO_SETTINGS, ...PREBUILT_PROGRAMS].flatMap((name) => {
        const value = process.env[name];
        return value === undefined ? [] : [[name, value]];
      })
    ),
    PATH: callerPath,
    HOME: operatorHome,
    SKILL_SCENARIOS_OWNER_CASES_LIST: OWNER_CASES_FIXTURE,
    ...(miseData === undefined ? {} : { MISE_DATA_DIR: miseData }),
    ...(process.env.XDG_CONFIG_HOME === undefined
      ? {}
      : { XDG_CONFIG_HOME: process.env.XDG_CONFIG_HOME }),
  };
  return {
    workRoot,
    work,
    operatorHome,
    callerPath,
    miseData,
    developerHome,
    childEnv,
    childSpawn: (wait, argv, env = {}) =>
      spawnWithin(wait, argv, { env: { ...childEnv, ...env }, cwd: childCwd }),
  };
}

/** A separate work tree and a consistent shell environment for each rig test file. */
export function useRigShell(file: string) {
  const children = useRigChildren(file);
  let dirs = 0;

  function freshDir(name: string): string {
    const dir = path.join(children.work, `${name}-${++dirs}`);
    mkdirSync(dir, { recursive: true });
    return dir;
  }

  function bash(script: string, args: string[] = [], env: Record<string, string> = {}) {
    const result = children.childSpawn(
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

  return { ...children, bash, freshDir };
}

/** A NATS URL and its fixture credential, for tests that check where it is passed. */
export function natsWithToken() {
  const token = fixtureSecret("tok");
  const url = new URL("nats://127.0.0.1:4222");
  url.username = token;
  return { token, url: url.href };
}
