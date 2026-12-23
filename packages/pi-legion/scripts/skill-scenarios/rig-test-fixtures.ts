import { beforeAll } from "bun:test";
import { existsSync, mkdirSync, realpathSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import path from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { callerMiseEnvironment } from "@legion/test-fixtures/mise-environment";
import { spawnWithin, type Wait } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { SyncSubprocess } from "bun";
import { OWNER_CASES_FIXTURE } from "./owner-cases-fixture";

export const SYSTEMCTL_USER_MANAGER =
  '#!/bin/sh\n[ "$#" = 2 ] && [ "$1" = --user ] && [ "$2" = show-environment ]\n';

export function bunBinLine(bun: string = process.execPath): string {
  return `bun_bin='${bun.replaceAll("'", "'\\''")}'`;
}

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
  readonly childEnv: Readonly<Record<string, string>>;
  readonly mise: Readonly<Record<string, string>>;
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
  const miseState = path.join(work, "mise-state");
  const childCwd = path.join(work, "child-cwd");
  const callerPath = process.env.PATH ?? "";
  const mise: Record<string, string> = {};
  const childEnv: Record<string, string> = {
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
  };
  beforeAll(() => {
    mkdirSync(operatorHome);
    mkdirSync(path.join(operatorHome, ".ssh"));
    writeFileSync(path.join(operatorHome, ".ssh", "id_ed25519"), "not a key\n", { mode: 0o600 });
    Object.assign(childEnv, Object.assign(mise, callerMiseEnvironment(miseState)));
    mkdirSync(childCwd);
  });
  return {
    workRoot,
    work,
    operatorHome,
    callerPath,
    childEnv,
    mise,
    childSpawn: (wait, argv, env = {}) =>
      spawnWithin(wait, argv, { env: { ...childEnv, ...env }, cwd: childCwd }),
  };
}
