import { beforeAll, describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { callerMiseEnvironment } from "@legion/test-fixtures/mise-environment";
import { fileLimit, spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { rowWaits } from "../../../../scripts/e2e/lib/row-waits";
import { memoryThen, rigWorkRoot } from "./rig-work-root";
import { JUDGE_OMP, JUDGE_OMP_ENVIRONMENT, rowLimit } from "./test-limit";

rowWaits(fileLimit(rowLimit(JUDGE_OMP)));

const scratch = temporaryDirectory("skill-scenarios-judge-policy", {
  root: rigWorkRoot(import.meta.file, memoryThen(process.env.TEST_TMPDIR ?? tmpdir())),
  real: true,
});
const rig = path.join(import.meta.dir, "rig.sh");
const work = path.join(scratch, "judge-work");
const key = path.join(scratch, "test-key");
const omp = path.join(scratch, "judge-omp-bin", "omp");
const childEnv: Record<string, string> = {
  ...bunCacheOff,
  ...JUDGE_OMP_ENVIRONMENT,
  HOME: path.join(scratch, "operator-home"),
  PATH: process.env.PATH ?? "",
  TMPDIR: scratch,
  USER: "rig",
};

beforeAll(() => {
  mkdirSync(childEnv.HOME, { recursive: true });
  Object.assign(childEnv, callerMiseEnvironment(path.join(scratch, "mise-state")));
  writeFileSync(key, "sk-ant-rig-test-0000000000000000\n", { mode: 0o600 });
  mkdirSync(path.dirname(omp));
  writeFileSync(omp, "#!/bin/sh\nexit 97\n", { mode: 0o755 });
});

let dirs = 0;
function freshDir(name: string): string {
  const dir = path.join(scratch, `${name}-${++dirs}`);
  mkdirSync(dir, { recursive: true });
  return dir;
}

function judgeDir(): string {
  const dir = path.join(work, "judging", `job-${++dirs}`);
  mkdirSync(dir, { recursive: true });
  writeFileSync(path.join(dir, "prompt.txt"), "Write answer.json.\n");
  return dir;
}

function judge(kind: string, dir: string, output: string, env: Record<string, string>) {
  return spawnWithin(
    { ...JUDGE_OMP, part: `rig.sh judge-omp ${kind}` },
    ["bash", rig, "judge-omp", kind, dir, output],
    {
      cwd: scratch,
      env: {
        ...childEnv,
        SKILL_SCENARIOS_WORK: work,
        SKILL_SCENARIOS_JUDGE_OMP: omp,
        LEGION_E2E_MODEL_ROUTE: "key-file",
        LEGION_E2E_MODEL_BASE_URL: "http://127.0.0.1",
        LEGION_E2E_ANTHROPIC_KEY_FILE: key,
        ...env,
      },
    }
  );
}

const judged = (result: { exitCode: number; stderr: Buffer }) => {
  const stderr = result.stderr.toString();
  const refused = stderr.split("\n").some((line) => line.startsWith("skill-scenarios: "));
  const clean = !refused && result.exitCode === 0;
  return { code: result.exitCode, refused, stderr: clean ? "" : stderr };
};
const judgedCleanly = { code: 0, refused: false, stderr: "" };

describe("judge-omp command policy", () => {
  const runOptionValues: Record<string, 0 | 1 | undefined> = {
    "--rm": 0,
    "--init": 0,
    "--read-only": 0,
    "--cpus": 1,
    "--memory": 1,
    "--user": 1,
    "--tmpfs": 1,
    "--add-host": 1,
    "-v": 1,
    "-w": 1,
    "-e": 1,
  };

  function dockerRunImage(args: string[]): string {
    const words = args.slice(1).values();
    for (const word of words) {
      if (!word.startsWith("-")) return word;
      const values = runOptionValues[word];
      if (values === undefined) {
        throw new Error(`Unrecognised docker run option: ${word}`);
      }
      if (values === 1) words.next();
    }
    throw new Error("docker run has no image operand");
  }

  const keyDirectory = (args: string[]) =>
    args.find((word) => word.endsWith(":/opt/key:ro"))?.replace(/:\/opt\/key:ro$/, "") ?? "";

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

  test("a run that does not end within the daemon's bound and omp's own ends the judge, naming both", () => {
    const docker = recordingDocker({ stallOnRun: true });
    const dir = judgeDir();
    const result = judge("bare", dir, "answer.json", { ...SHORT, PATH: docker.PATH });
    expect(result.exitCode).toBe(1);
    expect(refusals(result)).toHaveLength(1);
    expect(refusals(result)[0]).toContain("137 (deadline,");
    expect(refusals(result)[0]).toContain("SKILL_SCENARIOS_DOCKER_TIMEOUT=2");
    expect(refusals(result)[0]).toContain("SKILL_SCENARIOS_TIMEOUT=1");
    // The judge pins its image by digest: it must inspect and run that one reference.
    const inspected = docker.calls()[1]?.[2] ?? "";
    expect(inspected).toMatch(/^[^\s@]+@sha256:[0-9a-f]{64}$/);
    const calls = docker
      .calls()
      .map((args) => (args[0] === "run" ? [...args.slice(0, 2), dockerRunImage(args)] : args));
    expect(calls).toEqual([
      ["version", "--format", "{{.Server.Version}}"],
      ["image", "inspect", inspected],
      ["run", "--rm", inspected],
    ]);
    expect(readFileSync(path.join(dir, "out.txt"), "utf8")).toBe("exit=137\n");
    const keys = keyDirectory(docker.calls().find(([command]) => command === "run") ?? []);
    expect(keys).toStartWith("/dev/shm/skill-scenarios-judge.");
    expect(existsSync(keys)).toBe(false);
  });

  function recordingDocker({ stallOnRun = false } = {}) {
    const bin = freshDir("judge-recording-docker");
    const calls = path.join(bin, "calls.txt");
    const stall = stallOnRun ? '[ "$1" != run ] || exec sleep 600\n' : "";
    writeFileSync(
      path.join(bin, "docker"),
      `#!/bin/bash\nprintf '%s\\0' "$#" "$@" >>${JSON.stringify(calls)}\n[ "$1" != version ] || echo 29.1.0\n${stall}`,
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
    // The fixture's tag must end in the start of judge_image's digest, which rig.sh checks.
    const [, judgeImageRepository, judgeDigestStart] =
      /^judge_image=([^\s@]+)@sha256:([0-9a-f]{8})[0-9a-f]{56}$/m.exec(readFileSync(rig, "utf8")) ??
      [];
    if (!judgeImageRepository || !judgeDigestStart) {
      throw new Error("rig.sh assigns judge_image no digest reference");
    }
    const docker = recordingDocker();
    const tag = `${judgeImageRepository}:ubuntu-${judgeDigestStart}`;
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
    const args = calls[2] ?? [];
    expect(dockerRunImage(args)).toBe(tag);
    expect(args).toContain("--read-only");
    expect(args.flatMap((word, at) => (word === "-v" ? [args[at + 1]] : []))).toEqual([
      `${path.dirname(omp)}:/opt/omp:ro`,
      `${work}/judge-profiles/bare/home/.omp/profiles/judge-bare/agent:/opt/profile:ro`,
      expect.stringMatching(/^\/dev\/shm\/skill-scenarios-judge\.\w+:\/opt\/key:ro$/),
      `${key}:${key}:ro`,
      `${dir}:${dir}:ro`,
      `${dir}/sessions:${dir}/sessions`,
      `${dir}/answer.json:${dir}/answer.json`,
    ]);
    expect(calls.flat().join(" ")).not.toContain("@sha256:");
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
        ["bash", rig, "judge-image"],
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
        ["bash", rig, "judge-image"],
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
});
