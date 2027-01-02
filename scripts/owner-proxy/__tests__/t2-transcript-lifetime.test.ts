import { beforeEach, expect, test } from "bun:test";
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
import { join } from "node:path";
import { markRow } from "@legion/test-fixtures/deadline";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { settled } from "@legion/test-fixtures/wait";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const judgeModel = new URL(
  "../../../skills/owner-proxy/scripts/lib/judge-model.ts",
  import.meta.url
).pathname;
const parent = "00000000-0000-4000-8000-000000000001";
const now = Date.parse("2026-02-01T12:00:00Z");
const day = 86_400;

beforeEach(markRow);

async function command(args: string[], options: { cwd: string; env: NodeJS.ProcessEnv }) {
  const child = Bun.spawn(args, { ...options, stdout: "pipe", stderr: "pipe" });
  const [exit, output, error] = await settled(
    `${args[0]} in ${options.cwd} to exit`,
    Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ])
  ).finally(async () => {
    if (child.exitCode === null) child.kill("SIGKILL");
    await child.exited;
  });
  if (exit !== 0) throw new Error(`${args[0]} exited ${exit}: ${error}`);
  return output;
}

function wakeFixture(root: string, state: string) {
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
  const attestation = attestDispatchFixture(root, "http://127.0.0.1:32579");
  return async (home: string) => {
    mkdirSync(home);
    const output = await command(
      [process.execPath, "--no-env-file", "--preload", clock, cli, "wake", "--config", config],
      {
        cwd: home,
        env: {
          HOME: home,
          PATH: "/usr/bin:/bin",
          TMPDIR: root,
          XDG_STATE_HOME: state,
          OMP_SESSION_ID: parent,
          ...attestation,
        },
      }
    );
    expect(JSON.parse(output)).toMatchObject({ sources: {}, work: [] });
  };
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
  const root = mkdtempSync(join(memoryRoot(), "owner-proxy-transcripts-"));
  const state = join(root, "kept-work", ".local", "state");
  const judges = join(state, "legion", "owner-proxy", "judges");
  const freshId = "00000000-0000-4000-8000-000000000002";
  const boundaryId = "00000000-0000-4000-8000-000000000003";
  const oldId = "00000000-0000-4000-8000-000000000004";
  const activeId = "00000000-0000-4000-8000-000000000005";
  const verificationId = "00000000-0000-4000-8000-000000000006";
  const restartId = "00000000-0000-4000-8000-000000000007";
  try {
    const wake = wakeFixture(root, state);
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
      const first = await settled("the transcript process to hold its lock", ready.read());
      expect(new TextDecoder().decode(first.value)).toBe("locked\n");
      await wake(join(root, "before-restart"));
      expect(discarded.filter(existsSync)).toEqual([]);
      const expiredWhileStopped = transcript(join(judges, restartId), restartId, 31);
      expect(existsSync(expiredWhileStopped)).toBe(true);
      await wake(join(root, "after-restart"));
      expect(existsSync(expiredWhileStopped)).toBe(false);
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
});

test("the judge uses local transcripts even when the parent uses SQL storage", async () => {
  const root = mkdtempSync(join(memoryRoot(), "owner-proxy-transcript-storage-"));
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
    await command([process.execPath, "--no-env-file", "-e", runner], {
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
});
