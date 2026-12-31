import { expect, test } from "bun:test";
import {
  existsSync,
  lstatSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  utimesSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const judgeModel = new URL(
  "../../../skills/owner-proxy/scripts/lib/judge-model.ts",
  import.meta.url
).pathname;
const launcherRevision = "f6a1da38d7585e18004016ae1ed28505837be73a";
const launcherCheckout = process.env.OWNER_PROXY_TRANSCRIPT_AGENT_INFRA;
const parent = "00000000-0000-4000-8000-000000000001";
const now = Date.parse("2026-02-01T12:00:00Z");
const day = 86_400;

function command(args: string[], options: { cwd: string; env: NodeJS.ProcessEnv }): string {
  const result = Bun.spawnSync(args, { ...options, timeout: 15_000 });
  if (result.exitCode !== 0)
    throw new Error(`${args[0]} exited ${result.exitCode}: ${result.stderr.toString()}`);
  return result.stdout.toString();
}

function wake(root: string, state: string, home: string) {
  mkdirSync(home);
  const config = join(root, "owner-proxy.yaml");
  const clock = join(root, "clock.ts");
  writeFileSync(
    config,
    JSON.stringify({
      owner: { email: "owner@example.com", github: "example-owner" },
      model: "example-model",
      ledger: join(root, "ledger.md"),
      report_to: "dispatch://FIXTURE-9",
      credentials: { dispatch: "EXAMPLE_DISPATCH" },
      kinds: { approvals: "off", questions: "off", code_owner_reviews: "off", deployments: "off" },
    })
  );
  writeFileSync(
    clock,
    `Date.now = () => ${now};
    globalThis.Date = new Proxy(Date, {
      construct(target, args) { return Reflect.construct(target, args.length ? args : [${now}]); },
    });\n`
  );
  const output = command([process.execPath, "--preload", clock, cli, "wake", "--config", config], {
    cwd: home,
    env: {
      HOME: home,
      PATH: "/usr/bin:/bin",
      TMPDIR: root,
      XDG_STATE_HOME: state,
      OMP_SESSION_ID: parent,
      ...attestDispatchFixture(root, "http://127.0.0.1:32579"),
    },
  });
  expect(JSON.parse(output)).toMatchObject({ sources: {}, work: [] });
}

function writeAged(path: string, ageDays: number, content: string): string {
  writeFileSync(path, content);
  const modified = now / 1_000 - ageDays * day;
  utimesSync(path, modified, modified);
  return path;
}

function transcript(directory: string, session: string, ageDays: number): string {
  mkdirSync(directory, { recursive: true });
  const path = join(directory, `2026-01-01T12-00-00-000Z_${session}.jsonl`);
  const header = { type: "session", version: 3, id: session, cwd: directory };
  const message = {
    type: "message",
    id: "12345678",
    message: { role: "user", content: "fixture" },
  };
  return writeAged(path, ageDays, `${JSON.stringify(header)}\n${JSON.stringify(message)}\n`);
}

test("wake prunes old judge transcripts from a preexisting kept work directory", async () => {
  const root = mkdtempSync(join(tmpdir(), "owner-proxy-transcripts-"));
  const state = join(root, "kept-work", ".local", "state");
  const judges = join(state, "legion", "owner-proxy", "judges");
  const freshId = "00000000-0000-4000-8000-000000000002";
  const boundaryId = "00000000-0000-4000-8000-000000000003";
  const oldId = "00000000-0000-4000-8000-000000000004";
  const activeId = "00000000-0000-4000-8000-000000000005";
  const verificationId = "00000000-0000-4000-8000-000000000006";
  try {
    const fresh = transcript(join(judges, freshId), freshId, 1);
    const boundary = transcript(join(judges, boundaryId), boundaryId, 30);
    const old = transcript(join(judges, oldId), oldId, 31);
    const active = transcript(join(judges, activeId), activeId, 31);
    const verification = join(judges, oldId, "fact-verification");
    const oldVerification = transcript(verification, verificationId, 31);
    const oldRpc = writeAged(join(judges, oldId, "omp.jsonl"), 31, '{"type":"message_end"}\n');
    const oldVerificationRpc = writeAged(
      join(verification, "omp.jsonl"),
      31,
      '{"type":"message_end"}\n'
    );
    const job = writeAged(join(judges, oldId, "job.json"), 31, "{}");
    const idleLock = writeAged(join(judges, oldId, "process.lock"), 31, "");
    const unrelated = writeAged(join(judges, oldId, "notes.jsonl"), 31, "notes\n");
    const unrelatedDir = transcript(join(judges, "other"), oldId, 31);
    const outside = writeAged(join(root, "outside.jsonl"), 31, "outside\n");
    const link = join(judges, boundaryId, "omp.jsonl");
    symlinkSync(outside, link);
    const retained = [fresh, boundary, active, job, idleLock, unrelated, unrelatedDir, outside].map(
      (path) => [path, readFileSync(path, "utf8")] as const
    );
    const discarded = [old, oldVerification, oldRpc, oldVerificationRpc];
    expect(discarded.map(existsSync)).toEqual([true, true, true, true]);
    const lock = Bun.spawn(
      [
        "/usr/bin/flock",
        "-nF",
        join(judges, activeId, "process.lock"),
        "/bin/sh",
        "-c",
        "printf 'locked\\n' && exec cat >/dev/null",
      ],
      { env: { PATH: "/usr/bin:/bin" }, stdin: "pipe", stdout: "pipe" }
    );
    const ready = lock.stdout.getReader();
    try {
      expect(new TextDecoder().decode((await ready.read()).value)).toBe("locked\n");
      wake(root, state, join(root, "before-restart"));
      wake(root, state, join(root, "after-restart"));
      for (const [path, content] of retained) expect(readFileSync(path, "utf8")).toBe(content);
      expect(lstatSync(link).isSymbolicLink()).toBe(true);
      expect(discarded.filter(existsSync)).toEqual([]);
    } finally {
      ready.releaseLock();
      await lock.stdin.end();
      await lock.exited;
    }
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
}, 60_000);

test("the judge uses local transcripts even when the parent uses SQL storage", () => {
  const root = mkdtempSync(join(tmpdir(), "owner-proxy-transcript-storage-"));
  try {
    const session = "00000000-0000-4000-8000-000000000008";
    const launcher = join(root, "omp");
    const receipt = join(root, "omp-args");
    writeFileSync(
      launcher,
      `#!/bin/sh
printf '%s\\000' "\${OMP_SESSION_STORAGE-unset}" "\${OMP_SESSION_SQL_DSN_FILE-unset}" "$@" > "$OMP_TEST_RECEIPT"
`,
      { mode: 0o700 }
    );
    const runner = `import { judgeModel } from ${JSON.stringify(judgeModel)};
const model = judgeModel({
  directory: ${JSON.stringify(root)},
  session: ${JSON.stringify(session)},
  model: "example-model",
  timeoutMs: 10_000,
  verification: true,
});
await model.close();`;
    command([process.execPath, "-e", runner], {
      cwd: root,
      env: {
        HOME: root,
        PATH: "/usr/bin:/bin",
        OMP_SESSION_STORAGE: "sql",
        OMP_SESSION_SQL_DSN_FILE: join(root, "not-a-database"),
        OMP_TEST_RECEIPT: receipt,
        OWNER_PROXY_OMP: launcher,
      },
    });
    const [storage, dsn, ...args] = readFileSync(receipt, "utf8").split("\0").slice(0, -1);
    expect(dsn).toBe("unset");
    const sessionDir = args.indexOf("--session-dir");
    expect(args.slice(sessionDir, sessionDir + 4)).toEqual([
      "--session-dir",
      root,
      "--session-id",
      session,
    ]);
    expect(storage).toBe("file");
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
}, 60_000);

test.skipIf(launcherCheckout === undefined)(
  "the pinned standing launcher reuses the work volume's state after restart",
  () => {
    if (!launcherCheckout)
      throw new Error("Set OWNER_PROXY_TRANSCRIPT_AGENT_INFRA to the local checkout");
    const root = mkdtempSync(join(tmpdir(), "owner-proxy-launcher-"));
    try {
      const launcher = `${launcherRevision}:sessions/owner-proxy.sh`;
      const source = command(["/usr/bin/git", "show", launcher], {
        cwd: launcherCheckout,
        env: { PATH: "/usr/bin:/bin", GIT_NO_LAZY_FETCH: "1" },
      });
      writeFileSync(join(root, "theorem-session"), "#!/bin/sh\nprintf '%s\\000' \"$@\"\n", {
        mode: 0o700,
      });
      const work = join(root, "kept-work");
      const launch = () => {
        const invocation = ["/bin/bash", "-c", source, "owner-proxy", "parent", "example-owner"];
        const args = command(invocation, {
          cwd: root,
          env: { HOME: root, PATH: root },
        })
          .split("\0")
          .slice(0, -1);
        const separator = args.indexOf("--");
        expect(separator).toBeGreaterThan(0);
        const flags = args.slice(0, separator);
        expect(flags[0]).toBe("launch");
        expect(flags).toContain("--keep-work");
        const lifetime = flags.indexOf("--lifetime");
        expect(lifetime).toBeGreaterThan(0);
        expect(flags[lifetime + 1]).toBe("standing");
        const state = args[separator + 2];
        expect(args.slice(separator + 1)).toEqual([
          "env",
          "XDG_STATE_HOME=/work/.local/state",
          "omp",
        ]);
        return join(work, state.slice("XDG_STATE_HOME=/work/".length));
      };
      const firstState = launch();
      const id = "00000000-0000-4000-8000-000000000007";
      const path = transcript(join(firstState, "legion", "owner-proxy", "judges", id), id, 1);
      const saved = readFileSync(path, "utf8");
      wake(root, firstState, join(root, "first-home"));
      const restartedState = launch();
      expect(restartedState).toBe(firstState);
      wake(root, restartedState, join(root, "new-home"));
      expect(readFileSync(path, "utf8")).toBe(saved);
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  },
  60_000
);
