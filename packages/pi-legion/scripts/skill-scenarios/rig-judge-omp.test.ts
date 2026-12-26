import { beforeAll, describe, expect, test } from "bun:test";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { callerMiseEnvironment } from "@legion/test-fixtures/mise-environment";
import { fileLimit, spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { rowWaits } from "../../../../scripts/e2e/lib/row-waits";
import { SYSTEMCTL_USER_MANAGER } from "./rig-test-fixtures";
import { JUDGE_OMP, JUDGE_OMP_ENVIRONMENT, rowLimit } from "./test-limit";

rowWaits(fileLimit(rowLimit(JUDGE_OMP)));

const scratch = temporaryDirectory("skill-scenarios-judge", {
  root: process.env.TEST_TMPDIR,
  real: true,
});
const operatorHome = path.join(scratch, "operator-home");
const callerPath = process.env.PATH ?? "";
const childEnv: Record<string, string> = {
  ...bunCacheOff,
  HOME: operatorHome,
  PATH: callerPath,
  TMPDIR: scratch,
};

const runfiles = process.env.TEST_SRCDIR;
const bwrapRunfile = process.env.LEGION_TEST_BWRAP;
const bubblewrap = runfiles
  ? bwrapRunfile && path.join(runfiles, bwrapRunfile)
  : Bun.which("bwrap");

beforeAll(() => {
  mkdirSync(path.join(operatorHome, ".ssh"), { recursive: true });
  writeFileSync(path.join(operatorHome, ".ssh", "id_ed25519"), "not a key\n", { mode: 0o600 });
  Object.assign(childEnv, callerMiseEnvironment(path.join(scratch, "mise-state")));
});

let dirs = 0;
function freshDir(name: string): string {
  const dir = path.join(scratch, `${name}-${++dirs}`);
  mkdirSync(dir, { recursive: true });
  return dir;
}

describe("judge-omp", () => {
  let capBin = "";
  let bwrapBin = "";
  let work = "";
  let outside = "";
  let omp = "";
  let key = "";
  beforeAll(() => {
    if (bubblewrap == null)
      throw new Error("judge-omp needs Bubblewrap (LEGION_TEST_BWRAP in Bazel)");
    bwrapBin = freshDir("judge-bwrap-bin");
    symlinkSync(path.resolve(bubblewrap), path.join(bwrapBin, "bwrap"));
    capBin = freshDir("judge-scope-bin");
    writeFileSync(path.join(capBin, "systemctl"), SYSTEMCTL_USER_MANAGER, { mode: 0o755 });
    writeFileSync(
      path.join(capBin, "systemd-run"),
      `#!/bin/bash
set -eu
[[ "$#" -gt 8 && "$*" == '--user --scope --quiet -p MemoryMax=4G -p MemorySwapMax=0 -- '* ]]
shift 8
exec "$@"
`,
      { mode: 0o755 }
    );
    writeFileSync(path.join(capBin, "docker"), "#!/bin/sh\nexit 97\n", { mode: 0o755 });
    work = freshDir("judge-work");
    key = path.join(scratch, "anthropic-key");
    writeFileSync(key, "sk-ant-rig-test-0000000000000000\n", { mode: 0o600 });
    chmodSync(key, 0o600);
    outside = path.join(work, "outside.txt");
    writeFileSync(outside, "a file beside the judge's directory\n");
    mkdirSync(path.join(work, "runs"), { recursive: true });
    omp = path.join(freshDir("judge-omp-bin"), "omp");
    writeFileSync(
      omp,
      `#!/bin/bash
probe() { if "\${@:2}" >/dev/null 2>&1; then echo "probe $1 allowed"; else echo "probe $1 denied"; fi; }
{
  printf 'mount-namespace %s\\n' "$(readlink /proc/self/ns/mnt)"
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
} >"$PWD/answer.json"
echo judged
exit "$(cat "$PWD/exit-status" 2>/dev/null || echo 0)"
`,
      { mode: 0o755 }
    );
  });
  const judge = (
    kind: string,
    dir: string,
    output = "answer.json",
    env: Record<string, string> = {}
  ) => {
    const bwrap = env.SKILL_SCENARIOS_JUDGE_BWRAP ?? bubblewrap;
    if (bwrap == null) throw new Error("judge-omp needs Bubblewrap (LEGION_TEST_BWRAP in Bazel)");
    return spawnWithin(
      { ...JUDGE_OMP, part: `rig.sh judge-omp ${kind}` },
      ["bash", path.join(import.meta.dir, "rig.sh"), "judge-omp", kind, dir, output],
      {
        cwd: scratch,
        env: {
          ...childEnv,
          ...JUDGE_OMP_ENVIRONMENT,
          PATH: `${capBin}:${callerPath}`,
          USER: "rig",
          SKILL_SCENARIOS_WORK: work,
          SKILL_SCENARIOS_JUDGE_BWRAP: bwrap,
          SKILL_SCENARIOS_JUDGE_OMP: omp,
          SKILL_SCENARIOS_JUDGE_ENV: `OUTSIDE=${outside} OPERATOR_HOME=${operatorHome} WORK=${work}`,
          LEGION_E2E_MODEL_ROUTE: "key-file",
          LEGION_E2E_ANTHROPIC_KEY_FILE: key,
          ...env,
        },
      }
    );
  };
  let jobs = 0;
  function judgeDir(): string {
    const dir = path.join(work, "judging", `job-${++jobs}`);
    mkdirSync(dir, { recursive: true });
    writeFileSync(path.join(dir, "prompt.txt"), "Write answer.json.\n");
    return dir;
  }
  const recorded = (dir: string, kind: string) =>
    readFileSync(path.join(dir, "answer.json"), "utf8")
      .split("\n")
      .filter((line) => line.startsWith(`${kind} `))
      .map((line) => line.slice(kind.length + 1));
  const judged = (result: { exitCode: number; stderr: Buffer }) => {
    const stderr = result.stderr.toString();
    const refused = stderr.split("\n").some((line) => line.startsWith("skill-scenarios: "));
    const clean = !refused && result.exitCode === 0;
    return { code: result.exitCode, refused, stderr: clean ? "" : stderr };
  };
  const judgedCleanly = { code: 0, refused: false, stderr: "" };

  test("a judge sees only its own directory, read-only, with its answer file and sessions writable", () => {
    const dir = judgeDir();
    const result = judge("ste", dir);
    const log = path.join(dir, "out.txt");
    expect({
      ...judged(result),
      log: existsSync(log) ? readFileSync(log, "utf8") : "<judge did not start>",
    }).toEqual({ ...judgedCleanly, log: "judged\nexit=0\n" });
    const namespaces = recorded(dir, "mount-namespace");
    expect(namespaces).toEqual([expect.stringMatching(/^mnt:\[\d+\]$/)]);
    expect(namespaces[0]).not.toBe(readlinkSync("/proc/self/ns/mnt"));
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
  });

  test("the Bubblewrap judge resolves the refusal only when its directory is mounted", () => {
    if (!bubblewrap) throw new Error("the judge lookup fixture needs Bubblewrap");
    const fixture = freshDir("judge-docker-lookup");
    const systemBin = path.join(fixture, "usr-bin");
    mkdirSync(systemBin);
    for (const tool of ["bash", "sh", "env", "mkdir", "cp", "timeout"]) {
      writeFileSync(path.join(systemBin, tool), readFileSync(`/usr/bin/${tool}`), { mode: 0o555 });
    }
    const client = path.join(systemBin, "docker");
    const probe = path.join(fixture, "omp");
    const wrapper = path.join(fixture, "bwrap");
    // This is client lookup: the namespace receives no daemon socket.
    const realClient = process.env.LEGION_TEST_JUDGE_DOCKER;
    if (realClient) writeFileSync(client, readFileSync(realClient), { mode: 0o555 });
    else
      writeFileSync(client, '#!/bin/sh\n[ "$*" = "--version" ] && echo "fixture Docker client"\n', {
        mode: 0o755,
      });
    writeFileSync(
      probe,
      `#!/bin/bash
{
  printf 'path %s\\n' "$PATH"
  printf 'lookup %s\\n' "$(command -v docker)"
  status=0
  docker --version 2>&1 || status=$?
  printf 'status %s\\n' "$status"
} >answer.json
`,
      { mode: 0o755 }
    );
    writeFileSync(
      wrapper,
      `#!/bin/bash
set -eu
[[ $1 = --args && $3 = -- ]]
mapfile -d '' -t view <&"$2"
shift 3
mounts=() guard=0
while (( \${#view[@]} )); do
  if [[ \${view[0]} = --ro-bind && \${view[2]:-} = /opt/rig/docker-path ]]; then
    (( guard += 1 ))
    if [ -e ${JSON.stringify(path.join(fixture, "omit"))} ]; then
      view=("\${view[@]:3}")
      continue
    fi
  fi
  mounts+=("\${view[0]}")
  view=("\${view[@]:1}")
done
[[ $guard = 1 ]]
exec ${JSON.stringify(bubblewrap)} "\${mounts[@]}" --ro-bind ${JSON.stringify(systemBin)} /usr/bin -- "$@"
`,
      { mode: 0o755 }
    );
    const results: string[] = [];
    for (const mounted of [true, false]) {
      if (!mounted) writeFileSync(path.join(fixture, "omit"), "");
      const dir = judgeDir();
      const result = judge("bare", dir, "answer.json", {
        SKILL_SCENARIOS_JUDGE_BWRAP: wrapper,
        SKILL_SCENARIOS_JUDGE_OMP: probe,
      });
      expect(judged(result)).toEqual(judgedCleanly);
      results.push(readFileSync(path.join(dir, "answer.json"), "utf8"));
      expect(readdirSync(work).filter((name) => name.startsWith("judge-docker."))).toEqual([]);
    }
    const [mounted, omitted] = results;
    expect(mounted).toContain("lookup /opt/rig/docker-path/docker\n");
    expect(mounted).toContain("status 126\n");
    expect(mounted).toContain("rig_docker");
    expect(omitted).toContain("lookup /usr/bin/docker\n");
    expect(omitted).toContain(realClient ? "Docker version " : "fixture Docker client\n");
    expect(omitted).toContain("status 0\n");
    expect(mounted?.split("\n")[0]).toBe("path /opt/rig/docker-path:/usr/bin:/bin");
    expect(omitted?.split("\n")[0]).toBe(mounted?.split("\n")[0]);
    if (realClient)
      console.log(`judge lookup with the bind:\n${mounted}judge lookup without it:\n${omitted}`);
  });

  function stalledDocker(hang: "version" | "image" | "pull" | "run" | "none", inspect = 0) {
    const bin = freshDir("judge-stalled-docker");
    const calls = path.join(bin, "calls.txt");
    writeFileSync(
      path.join(bin, "docker"),
      `#!/bin/bash
printf '%s %s\\n' "$1" "$2" >>${JSON.stringify(calls)}
[ "$1" != ${hang} ] || exec sleep 600
case $1 in
  version) echo 29.1.0 ;;
  image) if [ "${inspect}" != 0 ]; then echo 'Error: No such image: fixture' >&2; fi; exit ${inspect} ;;
  pull) echo 'the registry refused the pull' >&2; exit 1 ;;
esac`,
      { mode: 0o755 }
    );
    return {
      bin,
      PATH: `${bin}:${childEnv.PATH}`,
      calls: () => readFileSync(calls, "utf8").split("\n").filter(Boolean),
    };
  }
  const SHORT = {
    SKILL_SCENARIOS_DOCKER_TIMEOUT: "2",
    SKILL_SCENARIOS_TIMEOUT: "1",
    SKILL_SCENARIOS_JUDGE_BWRAP: "",
  };
  const refusals = (result: { stderr: Buffer }) =>
    result.stderr
      .toString()
      .split("\n")
      .filter((line) => line.startsWith("skill-scenarios: "));

  // If this test fails because it is brittle, delete it.
  test("a run that does not end within the daemon's bound and omp's own ends the judge, naming both", () => {
    const docker = stalledDocker("run");
    const dir = judgeDir();
    const result = judge("bare", dir, "answer.json", { ...SHORT, PATH: docker.PATH });
    expect(result.exitCode).toBe(1);
    expect(refusals(result)).toHaveLength(1);
    expect(refusals(result)[0]).toContain("137 (deadline,");
    expect(refusals(result)[0]).toContain("SKILL_SCENARIOS_DOCKER_TIMEOUT=2");
    expect(refusals(result)[0]).toContain("SKILL_SCENARIOS_TIMEOUT=1");
    expect(docker.calls()).toEqual(["version --format", "image inspect", "run --rm"]);
    expect(readFileSync(path.join(dir, "out.txt"), "utf8")).toBe("exit=137\n");
    expect(existsSync(`${dir}.key`)).toBe(false);
  });

  const [judgeImage, judgeDigestStart] = ((): [string, string] => {
    const rig = readFileSync(path.join(import.meta.dir, "rig.sh"), "utf8");
    const found = /^judge_image=(\S+@sha256:([0-9a-f]{8})[0-9a-f]{56})$/m.exec(rig);
    if (found?.[1] === undefined || found[2] === undefined) {
      throw new Error("rig.sh assigns judge_image no digest reference");
    }
    return [found[1], found[2]];
  })();
  function recordingDocker() {
    const bin = freshDir("judge-recording-docker");
    const calls = path.join(bin, "calls.txt");
    writeFileSync(
      path.join(bin, "docker"),
      `#!/bin/bash\nprintf '%s\\0' "$#" "$@" >>${JSON.stringify(calls)}\n[ "$1" != version ] || echo 29.1.0\n`,
      { mode: 0o755 }
    );
    return {
      PATH: `${bin}:${childEnv.PATH}`,
      calls: () => {
        if (!existsSync(calls)) return [];
        const words = readFileSync(calls, "utf8").split("\0");
        const argv: string[][] = [];
        for (let at = 0; at < words.length - 1; ) {
          const count = Number(words[at++]);
          argv.push(words.slice(at, at + count));
          at += count;
        }
        return argv;
      },
    };
  }

  test("a judge inspects and runs the loaded tag SKILL_SCENARIOS_JUDGE_IMAGE names", () => {
    const docker = recordingDocker();
    const tag = `ghcr.io/cybermonklabs/legion/ci:ubuntu-${judgeDigestStart}`;
    const dir = judgeDir();
    const result = judge("bare", dir, "answer.json", {
      ...SHORT,
      PATH: docker.PATH,
      SKILL_SCENARIOS_JUDGE_IMAGE: tag,
    });
    expect(judged(result)).toEqual(judgedCleanly);
    const calls = docker.calls();
    expect(calls.map((words) => words.slice(0, 2).join(" "))).toEqual([
      "version --format",
      "image inspect",
      "run --rm",
    ]);
    expect(calls[0]).toEqual(["version", "--format", "{{.Server.Version}}"]);
    expect(calls[1]).toEqual(["image", "inspect", tag]);
    expect(calls[2]).toContain(tag);
    const args = calls[2] ?? [];
    expect(args).toContain("--read-only");
    expect(args.flatMap((word, at) => (word === "-v" ? [args[at + 1]] : []))).toEqual([
      `${path.dirname(omp)}:/opt/omp:ro`,
      `${work}/judge-profiles/bare/home/.omp/profiles/judge-bare/agent:/opt/profile:ro`,
      `${dir}.key:/opt/key:ro`,
      `${key}:${key}:ro`,
      `${dir}:${dir}:ro`,
      `${dir}/sessions:${dir}/sessions`,
      `${dir}/answer.json:${dir}/answer.json`,
    ]);
    expect(calls.flat().join(" ")).not.toContain("@sha256:");
  });

  test("judge-image does not pull an image that is already present", () => {
    const docker = recordingDocker();
    const result = spawnWithin(
      { ...JUDGE_OMP, part: "rig.sh judge-image" },
      ["bash", path.join(import.meta.dir, "rig.sh"), "judge-image"],
      { cwd: scratch, env: { ...childEnv, ...SHORT, PATH: docker.PATH } }
    );
    expect(judged(result)).toEqual(judgedCleanly);
    expect(docker.calls()).toEqual([["image", "inspect", judgeImage]]);
  });

  for (const [how, end] of [
    ["exit", "exit 137"],
    ["signal", '(kill -KILL "$$")'],
    ["deadline", "exec sleep 600"],
    ["not found", "exit 1"],
  ] as const) {
    test(`judge-image distinguishes ${how} with missing-image text`, () => {
      const bin = freshDir("judge-inspect-result");
      const calls = path.join(bin, "calls");
      const pulled = path.join(bin, "pulled");
      writeFileSync(
        path.join(bin, "docker"),
        `#!/bin/bash
printf '%s %s\\n' "$1" "$2" >>${JSON.stringify(calls)}
case $1 in
image) echo 'Error: No such image: fixture' >&2; ${end} ;;
pull) touch ${JSON.stringify(pulled)} ;;
esac`,
        { mode: 0o755 }
      );
      const result = spawnWithin(
        { ...JUDGE_OMP, part: "rig.sh judge-image" },
        ["bash", path.join(import.meta.dir, "rig.sh"), "judge-image"],
        { cwd: scratch, env: { ...childEnv, ...SHORT, PATH: `${bin}:${childEnv.PATH}` } }
      );
      const absent = how === "not found";
      expect(readFileSync(calls, "utf8").trim().split("\n")).toEqual(
        absent ? ["image inspect", "pull --quiet"] : ["image inspect"]
      );
      expect(existsSync(pulled)).toBe(absent);
      expect(result.exitCode).toBe(absent ? 0 : 1);
      if (!absent) expect(result.stderr.toString()).toContain(`137 (${how},`);
    });
  }

  for (const [how, end] of [
    ["exit", "exit 137"],
    ["signal", '(kill -KILL "$$")'],
    ["deadline", "exec sleep 600"],
  ] as const) {
    test(`judge-image retries a pull only after a completed response: ${how}`, () => {
      const bin = freshDir("judge-pull-result");
      const calls = path.join(bin, "calls");
      const pulled = path.join(bin, "pulled");
      const attempting = path.join(bin, "attempting");
      writeFileSync(
        path.join(bin, "docker"),
        `#!/bin/bash
printf '%s %s\\n' "$1" "$2" >>${JSON.stringify(calls)}
case $1 in
image) echo 'Error: No such image: fixture' >&2; exit 1 ;;
pull) if [ ! -f ${JSON.stringify(attempting)} ]; then
  touch ${JSON.stringify(attempting)}
  echo 'registry message' >&2
  ${end}
fi
touch ${JSON.stringify(pulled)} ;;
esac`,
        { mode: 0o755 }
      );
      const result = spawnWithin(
        { ...JUDGE_OMP, part: "rig.sh judge-image" },
        ["bash", path.join(import.meta.dir, "rig.sh"), "judge-image"],
        { cwd: scratch, env: { ...childEnv, ...SHORT, PATH: `${bin}:${childEnv.PATH}` } }
      );
      const retried = how === "exit";
      expect(readFileSync(calls, "utf8").trim().split("\n")).toEqual(
        retried
          ? ["image inspect", "pull --quiet", "pull --quiet"]
          : ["image inspect", "pull --quiet"]
      );
      expect(existsSync(pulled)).toBe(retried);
      expect(result.exitCode).toBe(retried ? 0 : 1);
      if (!retried) expect(result.stderr.toString()).toContain(`137 (${how},`);
    });
  }

  // The fallback is found on PATH, as on a host with no SKILL_SCENARIOS_JUDGE_BWRAP.
  const fallbackPath = (dockerBin: string) => `${dockerBin}:${bwrapBin}:${capBin}:${callerPath}`;
  const judgedUnderBwrap = (dir: string) => ({
    log: existsSync(path.join(dir, "out.txt"))
      ? readFileSync(path.join(dir, "out.txt"), "utf8")
      : "<judge did not start>",
    namespaces: existsSync(path.join(dir, "answer.json"))
      ? recorded(dir, "mount-namespace").map((ns) => ns !== readlinkSync("/proc/self/ns/mnt"))
      : [],
  });

  test("a docker client whose daemon does not answer leaves the judge to Bubblewrap", () => {
    const bin = freshDir("judge-daemonless-docker");
    const calls = path.join(bin, "calls.txt");
    writeFileSync(
      path.join(bin, "docker"),
      `#!/bin/sh\nprintf '%s\\n' "$*" >>${JSON.stringify(calls)}\necho 'Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?' >&2\nexit 1\n`,
      { mode: 0o755 }
    );
    const dir = judgeDir();
    const result = judge("bare", dir, "answer.json", { ...SHORT, PATH: fallbackPath(bin) });
    expect({ ...judged(result), ...judgedUnderBwrap(dir) }).toEqual({
      ...judgedCleanly,
      log: "judged\nexit=0\n",
      namespaces: [true],
    });
    expect(readFileSync(calls, "utf8").split("\n").filter(Boolean)).toEqual([
      "version --format {{.Server.Version}}",
    ]);
  });

  test("a daemon that does not answer within SKILL_SCENARIOS_DOCKER_TIMEOUT leaves the judge to Bubblewrap", () => {
    const docker = stalledDocker("version");
    const dir = judgeDir();
    const started = performance.now();
    const result = judge("bare", dir, "answer.json", { ...SHORT, PATH: fallbackPath(docker.bin) });
    const seconds = (performance.now() - started) / 1000;
    expect({ ...judged(result), ...judgedUnderBwrap(dir), quick: seconds < 30 }).toEqual({
      ...judgedCleanly,
      log: "judged\nexit=0\n",
      namespaces: [true],
      quick: true,
    });
    expect(docker.calls()).toEqual(["version --format"]);
  });

  test("an invalid Bubblewrap path does not fall back to Docker", () => {
    const docker = recordingDocker();
    const bwrap = path.join(scratch, "missing-bwrap");
    const result = judge("bare", judgeDir(), "answer.json", {
      ...SHORT,
      PATH: docker.PATH,
      SKILL_SCENARIOS_JUDGE_BWRAP: bwrap,
    });
    expect(result.exitCode).toBe(1);
    expect(refusals(result)).toEqual([
      `skill-scenarios: judge-omp: SKILL_SCENARIOS_JUDGE_BWRAP '${bwrap}' is not an absolute path to an executable file`,
    ]);
    expect(docker.calls()).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
  test("a SKILL_SCENARIOS_JUDGE_IMAGE that does not end in the start of judge_image's digest is refused before any Docker call", () => {
    const docker = recordingDocker();
    const tag = "ghcr.io/cybermonklabs/legion/ci:ubuntu-00000000";
    const result = judge("bare", judgeDir(), "answer.json", {
      ...SHORT,
      PATH: docker.PATH,
      SKILL_SCENARIOS_JUDGE_IMAGE: tag,
    });
    expect({ code: result.exitCode, refusals: refusals(result) }).toEqual({
      code: 1,
      refusals: [
        `skill-scenarios: SKILL_SCENARIOS_JUDGE_IMAGE is ${tag}, which does not end in -${judgeDigestStart}, the start of judge_image's digest: it names another image than ${judgeImage}`,
      ],
    });
    expect(docker.calls()).toEqual([]);
  });

  describe("on the gateway route", () => {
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
        PATH: `${fakeBin}:${capBin}:${callerPath}`,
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

    test("a gateway judge starts on a token the host minted once, and the token file is gone after", () => {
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
    });

    test("the token file is the owner's alone while the judge runs", () => {
      const dir = gatewayDir();
      const result = gatewayJudge("bare", dir);
      expect(judged(result)).toEqual(judgedCleanly);
      expect(recorded(dir, "mode")).toEqual(["key-dir 700", "token 600"]);
      expect(existsSync(`${dir}.key`)).toBe(false);
    });

    test("removes the token file when the judge fails, and starts no judge when the key command fails", () => {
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
      const result = gatewayJudge("ste", refused, { PATH: `${broken}:${capBin}:${callerPath}` });
      expect(result.exitCode).toBe(1);
      expect(result.stderr.toString()).toContain(
        "judge-omp: the gateway's key command gave no key"
      );
      expect(existsSync(path.join(refused, "answer.json"))).toBe(false);
    });
  });
});
