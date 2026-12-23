import { beforeAll, describe, expect, test } from "bun:test";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readFileSync,
  readlinkSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fileLimit, spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { rowWaits } from "../../../../scripts/e2e/lib/row-waits";
import { SYSTEMCTL_USER_MANAGER } from "./rig-test-fixtures";
import { JUDGE_OMP, JUDGE_OMP_ENVIRONMENT, rowLimit } from "./test-limit";

// Each live row runs the judge and probes its filesystem. The Docker command rows
// use a stand-in client to exercise calls and timeouts without a daemon.
rowWaits(fileLimit(rowLimit(JUDGE_OMP)));

const scratch = temporaryDirectory("skill-scenarios-judge", {
  root: process.env.TEST_TMPDIR,
  real: true,
});
const operatorHome = path.join(scratch, "operator-home");
const callerPath = process.env.PATH ?? "";
const childEnv = {
  ...bunCacheOff,
  HOME: operatorHome,
  PATH: callerPath,
  TMPDIR: scratch,
  MISE_DATA_DIR: process.env.MISE_DATA_DIR,
  MISE_CONFIG_DIR: process.env.MISE_CONFIG_DIR,
};

const runfiles = process.env.TEST_SRCDIR;
const bwrapRunfile = process.env.LEGION_TEST_BWRAP;
const bubblewrap = runfiles
  ? bwrapRunfile && path.join(runfiles, bwrapRunfile)
  : Bun.which("bwrap");

beforeAll(() => {
  mkdirSync(path.join(operatorHome, ".ssh"), { recursive: true });
  writeFileSync(path.join(operatorHome, ".ssh", "id_ed25519"), "not a key\n", { mode: 0o600 });
});

let dirs = 0;
/** A new directory under the file's work directory. */
function freshDir(name: string): string {
  const dir = path.join(scratch, `${name}-${++dirs}`);
  mkdirSync(dir, { recursive: true });
  return dir;
}

// The live rows use the real judge profile and key setup with a stand-in Oh My Pi
// executable (SKILL_SCENARIOS_JUDGE_OMP), so they do not call a model.
describe("judge-omp", () => {
  let capBin = "";
  let work = "";
  let outside = "";
  let omp = "";
  let key = "";
  beforeAll(() => {
    capBin = freshDir("judge-scope-bin");
    writeFileSync(path.join(capBin, "systemctl"), SYSTEMCTL_USER_MANAGER, { mode: 0o755 });
    // The test has no systemd user manager. Check the requested scope, then launch
    // the actual sandbox. The cap's setup and cleanup are tested in rig.test.ts.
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
    // Profile setup runs once per work directory and records the key file's path.
    key = path.join(scratch, "anthropic-key");
    writeFileSync(key, "sk-ant-rig-test-0000000000000000\n", { mode: 0o600 });
    chmodSync(key, 0o600);
    outside = path.join(work, "outside.txt");
    writeFileSync(outside, "a file beside the judge's directory\n");
    mkdirSync(path.join(work, "runs"), { recursive: true });
    omp = path.join(freshDir("judge-omp-bin"), "omp");
    // The stand-in writes everything through the one file the judge may write, answer.json: argv
    // (one word a line), then `env` lines, then one line per probe (`<name> allowed|denied`), then
    // one `mode <name> <bits>` line per key path, which only a judge holding the key can read.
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
  // A row with its own Docker stand-in supplies its own PATH and leaves
  // SKILL_SCENARIOS_JUDGE_BWRAP unset. All other rows select real Bubblewrap.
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
  /** The stand-in's record of one kind (`argv`, `env`, `probe`), from the judge's answer file. */
  const recorded = (dir: string, kind: string) =>
    readFileSync(path.join(dir, "answer.json"), "utf8")
      .split("\n")
      .filter((line) => line.startsWith(`${kind} `))
      .map((line) => line.slice(kind.length + 1));
  /**
   * A judge's exit code, and whether the rig refused: any line of its stderr starting
   * `skill-scenarios: `. On failure keep all stderr so it is clear why the judge did not start.
   */
  const judged = (result: { exitCode: number; stderr: Buffer }) => {
    const stderr = result.stderr.toString();
    const refused = stderr.split("\n").some((line) => line.startsWith("skill-scenarios: "));
    const clean = !refused && result.exitCode === 0;
    return { code: result.exitCode, refused, stderr: clean ? "" : stderr };
  };
  /** What `judged` reads back from a judge that ran and a rig that refused nothing. */
  const judgedCleanly = { code: 0, refused: false, stderr: "" };

  // Catches: a judge that reads the run's transcript, other runs or the operator's files beside its
  // own directory (as a findings judge did, given no check), or that writes anything but its one
  // answer file and its sessions.
  test(
    "a judge sees only its own directory, read-only, with its answer file and sessions writable",
    () => {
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
    }
  );

  /**
   * A `docker` first on PATH for a daemon that never answers one kind of call, `hang` (it sleeps
   * far past any bound, as a stalled daemon's client waits on; `none` stalls no call), answers an
   * image's inspect with `inspect` (1: the daemon lacks the image), fails each pull at once with a
   * line of its own on stderr, and answers a run at once. It writes each call's first two words to
   * calls.txt beside it. No row of it needs Docker itself.
   */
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
  /** Bounds that end a stalled call in seconds: the daemon's 2 s, and omp's own 1 s. */
  const SHORT = {
    SKILL_SCENARIOS_DOCKER_TIMEOUT: "2",
    SKILL_SCENARIOS_TIMEOUT: "1",
    SKILL_SCENARIOS_JUDGE_BWRAP: "",
  };
  /** The rig's refusal lines in a judge's stderr. */
  const refusals = (result: { stderr: Buffer }) =>
    result.stderr
      .toString()
      .split("\n")
      .filter((line) => line.startsWith("skill-scenarios: "));

  // Catches: a judge's run that waits on a stalled daemon past omp's own bound, and one whose
  // refusal leaves its key directory behind or no exit line in out.txt.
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

  /** rig.sh's judge_image, a digest reference, and the first eight hex of its digest, which a
   *  loaded tag of it ends in. */
  const [judgeImage, judgeDigestStart] = ((): [string, string] => {
    const rig = readFileSync(path.join(import.meta.dir, "rig.sh"), "utf8");
    const found = /^judge_image=(\S+@sha256:([0-9a-f]{8})[0-9a-f]{56})$/m.exec(rig);
    if (found?.[1] === undefined || found[2] === undefined) {
      throw new Error("rig.sh assigns judge_image no digest reference");
    }
    return [found[1], found[2]];
  })();
  /** Record the argument count and each argument, delimited by NUL. */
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

  // Catches: a judge that starts judge_image's digest where the caller named the tag its Docker
  // loaded the image under (SKILL_SCENARIOS_JUDGE_IMAGE), which a Docker that cannot pull refuses.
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
      "image inspect",
      "run --rm",
    ]);
    expect(calls[0]).toEqual(["image", "inspect", tag]);
    expect(calls[1]).toContain(tag);
    // Check that the Docker backend still requests a read-only filesystem and
    // mounts only the judge's own output and sessions as writable.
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

  // Catches: a loaded tag of another image than judge_image's digest, whose pass would say nothing
  // of the image a judge runs, taken without a word.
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

  // The gateway route with the real installer and key command, and a stand-in hawk-token first on
  // PATH that mints a JWT and counts each mint. The key command needs the operator's home and
  // session bus, so it runs outside Bubblewrap; the judge gets only the token it printed.
  describe("on the gateway route", () => {
    // Staged in a hook, for the reason the describe above gives.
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

    // Catches: a judge that cannot start, gets the operator's home or session bus,
    // reads the host key command, mints more than once or leaves the token on disk.
    test(
      "a gateway judge starts on a token the host minted once, and the token file is gone after",
      () => {
        // The first judge-omp call builds both profiles, and each install's preflight mints once.
        // Count only a later call's mints: one judge run is one call of the key command.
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

    // Catches: a token directory or file that others can read while the judge runs. The modes
    // are the judge's own reading of them, recorded while it ran
    // (`recorded(dir, "mode")`), rather than a watcher's from outside: the stand-in omp sleeps
    // for nothing now, so there is no window for a watcher to look through, and a row that
    // waited for one would be waiting on a sleep.
    test("the token file is the owner's alone while the judge runs", () => {
      const dir = gatewayDir();
      const result = gatewayJudge("bare", dir);
      expect(judged(result)).toEqual(judgedCleanly);
      expect(recorded(dir, "mode")).toEqual(["key-dir 700", "token 600"]);
      expect(existsSync(`${dir}.key`)).toBe(false);
    });

    // Catches: a token file left behind when the judge fails, and a failed mint that starts the
    // judge anyway.
    test(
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
        const result = gatewayJudge("ste", refused, { PATH: `${broken}:${capBin}:${callerPath}` });
        expect(result.exitCode).toBe(1);
        expect(result.stderr.toString()).toContain(
          "judge-omp: the gateway's key command gave no key"
        );
        expect(existsSync(path.join(refused, "answer.json"))).toBe(false);
      }
    );
  });
});
