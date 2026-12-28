import { beforeAll } from "bun:test";
import { existsSync, mkdirSync, realpathSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import path from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { callerMiseEnvironment } from "@legion/test-fixtures/mise-environment";
import { spawnWithin, type Wait } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { SyncSubprocess } from "bun";
import { OWNER_CASES_FIXTURE } from "./owner-cases-fixture";
import { RIG_STEP } from "./test-limit";

export const SYSTEMCTL_USER_MANAGER =
  '#!/bin/sh\n[ "$#" = 2 ] && [ "$1" = --user ] && [ "$2" = show-environment ]\n';

export function bunBinLine(bun: string = process.execPath): string {
  return `bun_bin='${bun.replaceAll("'", "'\\''")}'`;
}

export interface RigChildren {
  readonly workRoot: string;
  readonly work: string;
  readonly operatorHome: string;
  readonly callerPath: string;
  readonly childEnv: Readonly<Record<string, string>>;
  readonly mise: Readonly<Record<string, string>>;
  childSpawn(
    wait: Wait,
    argv: string[],
    env?: Record<string, string | undefined>
  ): SyncSubprocess<"pipe", "pipe">;
}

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

const PREBUILT_PROGRAMS = [
  "LEGION_TEST_DISPATCH_SERVER",
  "LEGION_TEST_LEGION",
  "LOOPBACK_LIBPQ",
  "SKILL_SCENARIOS_DAEMON_PANE",
  "TEST_SRCDIR",
] as const;

export function useRigChildren(file: string): RigChildren {
  const memory = memoryRoot({ need: 256 * 1024 * 1024 });
  const memoryPath = realpathSync(memory);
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

export function useRigShell(file: string) {
  const rig = useRigChildren(file);
  const { childSpawn, work } = rig;
  let dirs = 0;

  function freshDir(name: string): string {
    const dir = path.join(work, `${name}-${++dirs}`);
    mkdirSync(dir, { recursive: true });
    return dir;
  }

  function bash(script: string, args: string[] = [], env: Record<string, string> = {}) {
    const result = childSpawn(
      { ...RIG_STEP, part: `rig.sh ${script.split("\n").at(-1)}` },
      ["bash", "-c", `${bunBinLine()}\n${script}`, "-", ...args],
      env
    );
    return {
      code: result.exitCode,
      stdout: result.stdout.toString(),
      stderr: result.stderr.toString(),
    };
  }

  return { ...rig, bash, freshDir };
}

export function natsWithToken() {
  const token = fixtureSecret("tok");
  const url = new URL("nats://127.0.0.1:4222");
  url.username = token;
  return { token, url: url.href };
}
