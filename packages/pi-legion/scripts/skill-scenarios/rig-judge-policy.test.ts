import { beforeAll, describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { callerMiseEnvironment } from "@legion/test-fixtures/mise-environment";
import { fileLimit, spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { rowWaits } from "../../../../scripts/e2e/lib/row-waits";
import { JUDGE_OMP, JUDGE_OMP_ENVIRONMENT, rowLimit } from "./test-limit";

rowWaits(fileLimit(rowLimit(JUDGE_OMP)));

const scratch = temporaryDirectory("skill-scenarios-judge-policy", {
  root: process.env.TEST_TMPDIR,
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

  function recordingDocker() {
    const bin = freshDir("judge-recording-docker");
    const calls = path.join(bin, "calls.txt");
    writeFileSync(
      path.join(bin, "docker"),
      `#!/bin/bash\nprintf '%s\\0' "$#" "$@" >>${JSON.stringify(calls)}\n`,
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

  const digestReference = /^[^\s@]+@sha256:([0-9a-f]{8})[0-9a-f]{56}$/;
  let imageResult: typeof judgedCleanly;
  let imageCalls: string[][];
  beforeAll(() => {
    const docker = recordingDocker();
    const result = spawnWithin(
      { ...JUDGE_OMP, part: "rig.sh judge-image" },
      ["bash", rig, "judge-image"],
      { cwd: scratch, env: { ...childEnv, ...SHORT, PATH: docker.PATH } }
    );
    imageResult = judged(result);
    imageCalls = docker.calls();
  });

  test("judge-image does not pull an image that is already present", () => {
    expect(imageResult).toEqual(judgedCleanly);
    expect(imageCalls).toEqual([["image", "inspect", expect.stringMatching(digestReference)]]);
  });

  function defaultImage() {
    const judgeImage = imageCalls[0]?.[2] ?? "";
    const judgeDigestStart = digestReference.exec(judgeImage)?.[1];
    if (!judgeDigestStart) {
      const observed = JSON.stringify({ imageResult, imageCalls });
      throw new Error(`Expected a digest reference from judge-image: ${observed}`);
    }
    return { judgeImage, judgeDigestStart };
  }

  test("a judge inspects and runs the loaded tag SKILL_SCENARIOS_JUDGE_IMAGE names", () => {
    const docker = recordingDocker();
    const { judgeDigestStart } = defaultImage();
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
      "image inspect",
      "run --rm",
    ]);
    expect(calls[0]).toEqual(["image", "inspect", tag]);
    expect(calls[1]).toContain(tag);
    const args = calls[1] ?? [];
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

  test("a SKILL_SCENARIOS_JUDGE_IMAGE that does not end in the start of judge_image's digest is refused before any Docker call", () => {
    const docker = recordingDocker();
    const { judgeImage, judgeDigestStart } = defaultImage();
    const wrongDigest = judgeDigestStart.slice(0, 7) + (judgeDigestStart.endsWith("0") ? "1" : "0");
    const tag = `ghcr.io/cybermonklabs/legion/ci:ubuntu-${wrongDigest}`;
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
});
