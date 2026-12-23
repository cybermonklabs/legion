import { beforeAll, describe, expect, test } from "bun:test";
import { chmodSync, existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import { fileLimit } from "@legion/test-fixtures/row-clock";
import { rowWaits } from "../../../../scripts/e2e/lib/row-waits";
import { useRigChildren } from "./rig-test-fixtures";
import {
  JUDGE_IMAGE,
  JUDGE_IMAGE_ENVIRONMENT,
  JUDGE_OMP,
  JUDGE_OMP_ENVIRONMENT,
  rowLimit,
} from "./test-limit";

rowWaits(fileLimit(rowLimit(JUDGE_OMP)));

const withoutDocker = skipWithout("docker");

const { work, operatorHome, callerPath, childEnv, childSpawn } =
  useRigChildren("rig-judge-omp.test.ts");

const judgeDocker = Object.fromEntries(
  ["DOCKER_HOST", "SKILL_SCENARIOS_JUDGE_IMAGE"].flatMap((name) => {
    const value = process.env[name];
    return value === undefined ? [] : [[name, value]];
  })
);

let dirs = 0;
function freshDir(name: string): string {
  const dir = path.join(work, `${name}-${++dirs}`);
  mkdirSync(dir, { recursive: true });
  return dir;
}

let keys = 0;
function keyFile(mode: number): string {
  const file = path.join(work, `key-${++keys}-${mode.toString(8)}`);
  writeFileSync(file, "sk-ant-rig-test-0000000000000000\n");
  chmodSync(file, mode);
  return file;
}

describe("judge-omp", () => {
  const onActions = process.env.GITHUB_ACTIONS === "true";
  const skip = withoutDocker && !onActions;
  let work = "";
  let outside = "";
  let omp = "";
  beforeAll(() => {
    work = freshDir("judge-work");
    outside = path.join(work, "outside.txt");
    writeFileSync(outside, "a file beside the judge's directory\n");
    mkdirSync(path.join(work, "runs"), { recursive: true });
    omp = path.join(freshDir("judge-omp-bin"), "omp");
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
  let daemonStall: string | undefined;
  const LATE_CALL = /^skill-scenarios: judge-omp: docker .+ did not end within its bound of \d+ s/;
  const dockerTest = (name: string, row: () => void) =>
    test.skipIf(skip)(name, () => {
      if (daemonStall !== undefined) {
        throw new Error(
          `${daemonStall}: the judge of an earlier row met that stall, and this row starts no judge on the stalled daemon`
        );
      }
      row();
    });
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
        ...judgeDocker,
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

  beforeAll(() => {
    if (skip) return;
    const start = performance.now();
    const result = childSpawn(
      JUDGE_IMAGE,
      ["bash", path.join(import.meta.dir, "rig.sh"), "judge-image"],
      { ...JUDGE_IMAGE_ENVIRONMENT, ...judgeDocker, SKILL_SCENARIOS_WORK: work }
    );
    console.log(`judge-omp: rig.sh judge-image took ${(performance.now() - start).toFixed(2)} ms`);
    expect(judged(result)).toEqual(judgedCleanly);
  }, rowLimit(JUDGE_IMAGE));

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
  const SHORT = { SKILL_SCENARIOS_DOCKER_TIMEOUT: "2", SKILL_SCENARIOS_TIMEOUT: "1" };
  const refusals = (result: { stderr: Buffer }) =>
    result.stderr
      .toString()
      .split("\n")
      .filter((line) => line.startsWith("skill-scenarios: "));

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
      `#!/bin/bash\n{ printf '%q ' "$@"; printf '\\n'; } >>${JSON.stringify(calls)}\n`,
      { mode: 0o755 }
    );
    return {
      PATH: `${bin}:${childEnv.PATH}`,
      calls: () =>
        existsSync(calls)
          ? readFileSync(calls, "utf8")
              .split("\n")
              .filter(Boolean)
              .map((line) => line.trim().split(" "))
          : [],
    };
  }

  test("a judge inspects and runs the loaded tag SKILL_SCENARIOS_JUDGE_IMAGE names", () => {
    const docker = recordingDocker();
    const tag = `ghcr.io/cybermonklabs/legion/ci:ubuntu-${judgeDigestStart}`;
    const result = judge("bare", judgeDir(), "answer.json", {
      ...SHORT,
      PATH: docker.PATH,
      SKILL_SCENARIOS_JUDGE_IMAGE: tag,
    });
    expect(judged(result)).toEqual(judgedCleanly);
    const calls = docker.calls();
    expect(calls.map((words) => words.slice(0, 2).join(" "))).toEqual([
      "image inspect",
      "run --rm",
    ]);
    expect(calls[0]).toEqual(["image", "inspect", tag]);
    expect(calls[1]).toContain(tag);
    expect(calls.flat().join(" ")).not.toContain("@sha256:");
  });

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

    dockerTest(
      "a gateway judge starts in the container on a token the host minted once, and the token file is gone after",
      () => {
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

    dockerTest("the token file is the owner's alone while the judge runs", () => {
      const dir = gatewayDir();
      const result = gatewayJudge("bare", dir);
      expect(judged(result)).toEqual(judgedCleanly);
      expect(recorded(dir, "mode")).toEqual(["key-dir 700", "token 600"]);
      expect(existsSync(`${dir}.key`)).toBe(false);
    });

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
