import { beforeAll, expect, onTestFinished, test } from "bun:test";
import { existsSync, mkdtempSync, readFileSync, rmSync, utimesSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { Worker } from "node:worker_threads";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const cli = fileURLToPath(
  new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url)
);
const lib = join(dirname(cli), "lib");
const session = "00000000-0000-0000-0000-000000000001";
const ask = "11111111-1111-4111-8111-111111111111";

const memory = memoryRoot();
const programs = temporaryDirectory("owner-proxy-write-grants-programs", {
  root: memory === "/dev/shm" ? memory : bunModuleRoot(),
});
const bundledCli = join(programs, "owner-proxy.js");
const preload = join(programs, "broker.mjs");
const workerEntry = join(programs, "lifecycle-worker.ts");
const bundledWorker = join(programs, "lifecycle-worker.js");

beforeAll(async () => {
  writeFileSync(preload, broker);
  writeFileSync(
    workerEntry,
    `import ${JSON.stringify(preload)};
import { parentPort, workerData } from "node:worker_threads";
import { runStart } from ${JSON.stringify(join(lib, "lifecycle.ts"))};
import { wakeCommand } from ${JSON.stringify(join(lib, "wake.ts"))};

const { config } = workerData;
parentPort.on("message", async ({ action, phase, grantStatus }) => {
  process.env.FIXTURE_PHASE = phase;
  process.env.FIXTURE_SELF = grantStatus;
  const command = action === "start" ? runStart : wakeCommand;
  try {
    parentPort.postMessage({ result: JSON.stringify(await command([], config)) });
  } catch (error) {
    parentPort.postMessage({ error: error instanceof Error ? error.message : String(error) });
  }
});
`
  );
  const build = await Bun.build({
    entrypoints: [cli, workerEntry],
    target: "bun",
    format: "esm",
    outdir: programs,
    naming: "[name].js",
  });
  if (!build.success) throw new Error(`Could not bundle owner-proxy: ${build.logs.join("\n")}`);
});

const broker = `import { appendFileSync, readFileSync } from "node:fs";

const now = Number(process.env.FIXTURE_NOW);
Date.now = () => now;
globalThis.Date = new Proxy(Date, {
  construct(target, args) {
    return Reflect.construct(target, args.length ? args : [now]);
  },
});

function dispatchReply(cmd, env) {
  const separator = cmd.indexOf("--");
  const [binary, verb, ownerFlag, owner, pathFlag, path] = cmd.slice(separator + 1);
  if (
    separator < 0 || binary !== "dispatch" || verb !== "api" ||
    ownerFlag !== "--expect-owner" || owner !== "owner@example.com" ||
    pathFlag !== "--path" || !path?.startsWith("/")
  ) return [92, ""];

  const url = new URL(path, "http://127.0.0.1:1");
  if (url.pathname === "/auth/whoami") return [0, '{"event_head":"42"}'];
  if (url.pathname === "/api/v1/events/log") return [0, "[]"];
  if (url.pathname !== "/api/v1/inbox" || url.searchParams.get("kind") !== env.FIXTURE_QUERY_KIND)
    return [92, ""];

  if (env.FIXTURE_PHASE === "lost-release" || env.FIXTURE_PHASE === "lost-list") {
    try {
      const ledger = readFileSync(env.FIXTURE_LEDGER, "utf8");
      if (!ledger.includes("No usable write grant for WRITER")) return [93, ""];
    } catch {
      return [93, ""];
    }
  }
  return [0, env.FIXTURE_ITEM];
}

function brokerReply(cmd, env) {
  const [, operation, subject, binding, reason, , separator, program] = cmd;
  if (operation === "self" && subject === "--json")
    return [env.FIXTURE_SELF ? 0 : 1, env.FIXTURE_SELF ?? ""];
  if (operation === "request" && subject === "READER")
    return [0, '{"state":"granted","request_id":"read-1","grant_id":"read-grant"}'];
  if (operation === "request" && subject === "WRITER") {
    if (env.FIXTURE_PHASE === "start")
      return [0, '{"state":"granted","request_id":"write-1","grant_id":"write-grant"}'];
    return [75, '{"state":"pending","request_id":"write-2"}'];
  }
  if (
    operation === "--grant" &&
    (subject === "write-grant" || subject === "next-grant") &&
    binding === "WRITER=OWNER_PROXY_GRANT_CHECK" &&
    reason === "--reason" &&
    separator === "--" &&
    program === "/bin/true" &&
    cmd.length === 8
  ) {
    if (env.FIXTURE_PHASE === "lost-release") return [78, ""];
    if (env.FIXTURE_PHASE === "unavailable") return [1, ""];
    return [0, ""];
  }
  if (operation === "READER=DISPATCH_TOKEN" && subject === "--reason")
    return dispatchReply(cmd, env);
  return [91, ""];
}

function completed(code, stdout = "") {
  return {
    exited: Promise.resolve(code),
    stdout: new Blob([stdout]).stream(),
    stderr: new Blob().stream(),
    kill() {},
  };
}

const spawn = Bun.spawn;
Bun.spawn = (...args) => {
  const [command, options] = args;
  const cmd = Array.isArray(command) ? command : command.cmd;
  if (cmd[0] === "dispatch" || cmd[0] === "envoy") return completed(0);

  const env = (Array.isArray(command) ? options?.env : command.env) ?? process.env;
  if (cmd[0] !== "agent-secrets") {
    const cwd = env.FIXTURE_DIRECTORY;
    return Array.isArray(command)
      ? spawn(cmd, { cwd, ...options, env })
      : spawn({ cwd, ...command, env });
  }
  appendFileSync(env.FIXTURE_COMMANDS, cmd.slice(1).join(" ") + "\\n");
  return completed(...brokerReply(cmd, env));
};
`;

for (const [loss, kind, project] of [
  ["lost-list", "questions", undefined],
  ["lost-release", "questions", undefined],
  ["lost-release", "questions", "EXAMPLE"],
  ["lost-release", "approvals", "EXAMPLE"],
] as const) {
  test(`wake reports ${loss} once and gates ${project ?? "owner-wide"} ${kind} before reading work`, async () => {
    const dir = mkdtempSync(join(memory, "owner-proxy-write-grants-"));
    let stopWorker: (() => Promise<number>) | undefined;
    onTestFinished(async () => {
      await stopWorker?.();
    });
    try {
      const config = join(dir, "config.yaml");
      const ledgerPath = join(dir, "ledger.md");
      const commands = join(dir, "commands.log");
      const clock = new Date().setUTCHours(12, 0, 0, 0);
      const at = (offset: number) => new Date(clock + offset).toISOString();
      const initial = {
        grant_id: "write-grant",
        request_id: "write-1",
        expires_at: at(48 * 60 * 60_000),
        session_id: session,
      };
      let grantStatus = "";
      function setLiveGrants(grants: (typeof initial)[]) {
        grantStatus = JSON.stringify({ grants, pending_requests: [] });
      }
      const ledger = openLedger(ledgerPath);
      const round = newEntry({
        type: "round",
        kind,
        measurement: "shadow",
        actor: session,
        session,
        at: at(-3000),
        state: "met",
        owner_answers: 20,
        report: "dispatch://EXAMPLE/artifact/measurement-md",
      });
      await ledger.appendBatch([
        newEntry({
          type: "round",
          measurement: "historical",
          kind,
          actor: session,
          session,
          at: at(-4000),
          state: "met",
        }),
        round,
        newEntry({
          type: "shadow_report",
          kind,
          actor: session,
          session,
          at: at(-2000),
          round_id: round.id,
          report: round.report,
          answered_at: at(-1000),
        }),
      ]);
      writeFileSync(
        config,
        JSON.stringify({
          owner: { email: "owner@example.com", github: "example-owner" },
          model: "fixture",
          ledger: ledgerPath,
          report_to: `file:${join(dir, "owner-reports.jsonl")}`,
          review_at: "18:00Z",
          kinds: {
            approvals: kind === "approvals" ? "decide" : "off",
            questions: kind === "questions" ? "decide" : "off",
            code_owner_reviews: "off",
            deployments: "off",
          },
          credentials: { dispatch: { read: "READER", write: "WRITER" } },
        })
      );
      utimesSync(config, new Date(clock), new Date(clock));
      const item = JSON.stringify([
        {
          id: ask,
          project: "EXAMPLE",
          issue_key: "EXAMPLE-1",
          kind: kind === "approvals" ? "approval" : "question",
          ...(kind === "approvals" && {
            approval: { documents: [{ artifact_id: "example-artifact", version: 1 }] },
          }),
          created_at: at(-2000),
          revision: 1,
        },
      ]);
      const env = {
        ...process.env,
        ...bunCacheOff,
        OMP_SESSION_ID: session,
        XDG_STATE_HOME: join(dir, "state"),
        DISPATCH_URL: "http://127.0.0.1:1",
        FIXTURE_COMMANDS: commands,
        FIXTURE_DIRECTORY: dir,
        FIXTURE_ITEM: item,
        FIXTURE_LEDGER: ledgerPath,
        FIXTURE_NOW: String(clock),
        FIXTURE_QUERY_KIND: kind === "approvals" ? "approval" : "ask",
      };
      const worker = new Worker(bundledWorker, { env, execArgv: [], workerData: { config } });
      let workerExit: Promise<number> | undefined;
      stopWorker = () => (workerExit ??= worker.terminate());
      async function invokeWorker(action: "start" | "wake", phase: string) {
        const { promise, resolve, reject } = Promise.withResolvers<
          { result: string } | { error: string }
        >();
        const exited = (code: number) =>
          reject(new Error(`owner-proxy ${action} (${phase}) worker exited ${code}`));
        worker.once("message", resolve);
        worker.once("error", reject);
        worker.once("exit", exited);
        try {
          worker.postMessage({ action, phase, grantStatus });
          const reply = await promise;
          if ("error" in reply) throw new Error(`owner-proxy ${action} (${phase}): ${reply.error}`);
          return JSON.parse(reply.result);
        } finally {
          worker.off("message", resolve);
          worker.off("error", reject);
          worker.off("exit", exited);
        }
      }
      async function invokeLoss() {
        const child = Bun.spawn(
          [
            process.execPath,
            "--no-env-file",
            "--preload",
            preload,
            bundledCli,
            "wake",
            "--config",
            config,
          ],
          {
            cwd: dir,
            env: { ...env, FIXTURE_PHASE: loss, FIXTURE_SELF: grantStatus },
            stdout: "pipe",
            stderr: "pipe",
          }
        );
        const [code, out, err] = await Promise.all([
          child.exited,
          new Response(child.stdout).text(),
          new Response(child.stderr).text(),
        ]);
        if (code !== 0) throw new Error(`owner-proxy wake (${loss}) exited ${code}: ${err || out}`);
        return JSON.parse(out);
      }
      if (project) {
        const coldWake = await invokeWorker("wake", "before-start");
        expect(coldWake).toMatchObject({ wake: null, sources: {}, work: [] });
        expect(existsSync(commands)).toBe(false);
      }
      expect((await invokeWorker("start", "start")).grants).toMatchObject([
        { secret: "READER", permission: "read" },
        { secret: "WRITER", permission: "write" },
      ]);
      setLiveGrants([initial]);
      expect((await invokeWorker("wake", "usable")).work).toMatchObject([{ mode: "decide" }]);
      expect((await invokeWorker("wake", "unavailable")).work).toMatchObject([{ mode: "shadow" }]);
      expect(readFileSync(commands, "utf8").match(/^request WRITER\b/gm)).toHaveLength(1);
      if (loss === "lost-list") setLiveGrants([]);
      const lostWake = await invokeLoss();
      expect(lostWake.sources[kind]).toMatchObject({ ok: true, count: 1 });
      expect(lostWake.work).toMatchObject([{ kind, mode: "shadow" }]);
      expect((await invokeLoss()).work).toMatchObject([{ mode: "shadow" }]);
      const records = await ledger.readDays();
      const lost = records.filter((entry) => entry.failure_type === "grant_lost");
      expect(lost).toMatchObject([
        { state: "observed", report_notice_key: expect.any(String) },
        {
          state: "reported",
          delivery_route: "local",
          delivery_file_written: true,
          owner_delivered: false,
          delivery_key: lost[0]?.report_notice_key,
        },
      ]);
      const log = readFileSync(join(dir, "owner-reports.jsonl"), "utf8");
      const notices = log
        .trimEnd()
        .split("\n")
        .map((line) => JSON.parse(line))
        .filter(({ failure }) => failure?.type === "grant_lost");
      expect(notices).toMatchObject([
        {
          notice_key: lost[0]?.report_notice_key,
          failure: {
            type: "grant_lost",
            message: expect.stringContaining("Broker request write-2 is pending"),
          },
        },
      ]);
      expect(readFileSync(commands, "utf8").match(/^request WRITER\b/gm)).toHaveLength(2);
      setLiveGrants([
        { ...initial, grant_id: "next-grant", request_id: "write-2", expires_at: at(60 * 60_000) },
      ]);
      expect((await invokeWorker("wake", "usable")).work).toMatchObject([{ mode: "decide" }]);
      expect(readFileSync(commands, "utf8")).toMatch(/^request WRITER .* --replaces next-grant$/m);
    } finally {
      try {
        await stopWorker?.();
      } finally {
        rmSync(dir, { recursive: true, force: true });
      }
    }
  });
}
