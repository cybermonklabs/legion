import { afterEach, beforeAll, expect, test } from "bun:test";
import { existsSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { runStart } from "../../../skills/owner-proxy/scripts/lib/lifecycle.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const cli = join(import.meta.dir, "../../../skills/owner-proxy/scripts/owner-proxy.ts");
const monitoring = join(import.meta.dir, "fixtures", "monitoring.ts");
const session = "00000000-0000-0000-0000-000000000001";
const replacement = "00000000-0000-0000-0000-000000000002";
const email = "owner@example.com";
const ask = "11111111-1111-4111-8111-111111111111";
const children = new Set<Bun.Subprocess<"ignore", "pipe", "pipe">>();

afterEach(async () => {
  const pending = [...children];
  for (const child of pending) {
    if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL");
  }
  await Promise.all(pending.map((child) => child.exited));
});

const memory = memoryRoot();
const makeDirectory = temporaryDirectories("owner-proxy-start-boundary", { root: memory });
const bundleDirectory = temporaryDirectory("owner-proxy-start-cli", {
  root: memory === "/dev/shm" ? memory : bunModuleRoot(),
});
const bundledCli = join(bundleDirectory, "owner-proxy.js");
const brokerModule = join(bundleDirectory, "broker.mjs");
const preload = join(bundleDirectory, "preload.mjs");

const broker = `import { appendFileSync, existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const owner = ${JSON.stringify(email)};

function fixtureBody(dir, name) {
  const path = join(dir, name);
  return existsSync(path) ? [0, readFileSync(path, "utf8")] : [2, ""];
}

function brokerReply(cmd, env) {
  const [, operation, subject] = cmd;
  const dir = env.FIXTURE;
  const granted = join(dir, "granted");
  if (operation === "request" && subject === "READER") {
    writeFileSync(granted, "");
    return [0, '{"state":"granted","request_id":"read-1","grant_id":"read-grant"}\\n'];
  }
  if (operation === "request" && subject === "GITHUB")
    return [0, '{"state":"granted","request_id":"github-1","grant_id":"github-grant"}\\n'];
  if (operation === "self" && subject === "--json")
    return [0, '{"grants":[],"pending_requests":[]}\\n'];
  if (operation !== "READER=DISPATCH_TOKEN" || subject !== "--reason") return [95, ""];
  if (!existsSync(granted)) return [91, ""];

  const separator = cmd.indexOf("--");
  const [program, verb, ownerFlag, expectedOwner, pathFlag, path] = cmd.slice(separator + 1);
  if (
    separator < 0 || cmd.length !== separator + 7 || program !== "dispatch" || verb !== "api" ||
    ownerFlag !== "--expect-owner" || expectedOwner !== owner || pathFlag !== "--path"
  ) return [92, ""];

  switch (path) {
    case "/auth/whoami": {
      const head = existsSync(join(dir, "event-index")) ? "43" : env.FIXTURE_HEAD || "42";
      const ledger = join(dir, "ledger.md");
      if (head === "42" && existsSync(ledger) && readFileSync(ledger, "utf8").includes('"config_at"'))
        return [93, ""];
      appendFileSync(join(dir, "head-reads"), head + "\\n");
      return [0, JSON.stringify({ kind: "user", login: owner, event_head: head }) + "\\n"];
    }
    case "/api/v1/events/log?view=ids&after=42&limit=1000":
      return fixtureBody(dir, "event-index");
    case "/api/v1/events/log?view=ids&after=43&limit=1000":
      return [0, "[]\\n"];
    case "/api/v2/events/43?assignee=me&kind=ask&project=EXAMPLE":
      return fixtureBody(dir, "event-detail");
    default:
      return path?.startsWith("/api/v1/inbox?assignee=me&kind=ask&waiting_on=human&project=EXAMPLE&")
        ? [0, '{"status":"none_waiting"}\\n']
        : [94, ""];
  }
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
export function spawnFixtureCommand(...args) {
  const [command, options] = args;
  const cmd = Array.isArray(command) ? command : command.cmd;
  if (cmd[0] === "dispatch" || cmd[0] === "envoy") return completed(0);
  if (cmd[0] !== "agent-secrets") return Reflect.apply(spawn, Bun, args);

  const env = (Array.isArray(command) ? options?.env : command.env) ?? process.env;
  return completed(...brokerReply(cmd, env));
}
`;

beforeAll(async () => {
  const result = await Bun.build({
    entrypoints: [cli],
    target: "bun",
    format: "esm",
    outdir: bundleDirectory,
    naming: "owner-proxy.js",
  });
  if (!result.success) throw new Error(`Could not bundle owner-proxy: ${result.logs.join("\n")}`);
  writeFileSync(brokerModule, broker);
  writeFileSync(
    preload,
    `import { join } from "node:path";
import { spawnFixtureCommand } from "./broker.mjs";
import { installMonitoringStartFixture } from ${JSON.stringify(monitoring)};
Bun.spawn = spawnFixtureCommand;
installMonitoringStartFixture("EXAMPLE-2", join(process.env.FIXTURE, "markers.jsonl"));
`
  );
});

function fixture(dir: string, sources: "dispatch" | "github" | "off" = "dispatch") {
  const ledgerPath = join(dir, "ledger.md");
  const config = join(dir, "config.yaml");
  const headReads = join(dir, "head-reads");
  writeFileSync(
    config,
    JSON.stringify({
      owner: { email, github: "example-owner" },
      model: "fixture",
      ledger: ledgerPath,
      report_to: "dispatch://EXAMPLE-1",
      kinds: {
        approvals: "off",
        questions: "off",
        code_owner_reviews: sources === "github" ? "shadow" : "off",
        deployments: "off",
      },
      projects: sources === "dispatch" ? { EXAMPLE: { kinds: { questions: "shadow" } } } : {},
      github: { orgs: ["example-org"] },
      credentials: { dispatch: "READER", github: "GITHUB" },
    })
  );
  for (const tool of ["agent-secrets", "dispatch", "envoy"]) {
    symlinkSync("/bin/false", join(dir, tool));
  }
  const dispatch = attestDispatchFixture(dir, "http://127.0.0.1:1");
  function environment(parent = session, head?: string) {
    return {
      OMP_SESSION_ID: parent,
      XDG_STATE_HOME: join(dir, "state"),
      ...dispatch,
      OWNER_PROXY_SHADOW_DISPATCH_ORIGIN: undefined,
      OWNER_PROXY_DOWNTIME_ISSUE: "EXAMPLE-2",
      PATH: `${dir}:${process.env.PATH}`,
      FIXTURE: dir,
      FIXTURE_HEAD: head,
    };
  }
  async function call(action: string, parent = session, head?: string) {
    const child = Bun.spawn(
      [
        process.execPath,
        "--no-env-file",
        "--preload",
        preload,
        bundledCli,
        action,
        "--config",
        config,
      ],
      {
        cwd: dir,
        env: { ...process.env, ...bunCacheOff, ...environment(parent, head) },
        stdin: "ignore",
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    children.add(child);
    const [code, out, err] = await Promise.all([
      child.exited.finally(() => {
        children.delete(child);
      }),
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    if (code !== 0) {
      throw new Error(err || out || `owner-proxy ${action} exited with code ${code}`);
    }
    return JSON.parse(out);
  }
  return { call, config, environment, headReads, ledger: openLedger(ledgerPath) };
}

function plantAnswer(dir: string) {
  const row = { id: 43, project: "EXAMPLE", kind: "question", type: "ask.answered" };
  const at = new Date().toISOString();
  writeFileSync(join(dir, "event-index"), JSON.stringify([row]));
  writeFileSync(
    join(dir, "event-detail"),
    JSON.stringify({
      ...row,
      created_at: at,
      issue_key: "EXAMPLE-1",
      actor: { kind: "user", id: email },
      payload: {
        id: ask,
        kind: "question",
        state: "answered",
        created_at: at,
        answer: { user: email, at, selected: ["Yes"] },
      },
    })
  );
}

test.each(["first start", "replacement start", "durable cursor", "historical start"] as const)(
  "first wake replays a Dispatch answer posted after start (%s)",
  async (boundary) => {
    const dir = makeDirectory();
    const { call, headReads, ledger } = fixture(dir);
    const identity = { kind: "proxy", session, actor: session };
    if (boundary === "durable cursor" || boundary === "historical start") {
      await ledger.append(newEntry({ ...identity, type: "start", state: "running" }));
    }
    if (boundary === "historical start") {
      await ledger.append(newEntry({ ...identity, type: "start", event_cursor: 42 }));
    }
    if (boundary === "durable cursor") {
      await ledger.append(newEntry({ ...identity, type: "cursor", cursor: 42, verified: true }));
    }
    const start = await call("start");
    if (boundary === "first start") expect((await call("start")).started).toBe(start.started);
    plantAnswer(dir);
    const parent =
      boundary === "first start" || boundary === "historical start" ? session : replacement;
    if (parent === replacement)
      expect((await call("start", parent)).started).not.toBe(start.started);
    expect(await call("wake", parent)).toMatchObject({
      cursor: 43,
      sources: { questions: { ok: true, count: 0 } },
    });
    const records = await ledger.readDays();
    expect(records.find((entry) => entry.type === "handled")).toMatchObject({
      event_id: 43,
      state: "closed",
      item: `dispatch://EXAMPLE-1/ask/${ask}`,
    });
    if (boundary === "historical start")
      expect(records.findLast(({ type }) => type === "cursor")).toMatchObject({
        verified: false,
      });
    const record = records.find(({ id }) => id === start.started);
    if (boundary === "durable cursor" || boundary === "historical start") {
      expect(record).not.toHaveProperty("event_cursor");
      expect(existsSync(headReads)).toBe(false);
    } else {
      expect(record).toMatchObject({ event_cursor: 42 });
      expect(readFileSync(headReads, "utf8")).toBe("42\n");
    }
  }
);

test("a new Dispatch start fails if it cannot read a valid event head", async () => {
  const { call, config, environment, ledger } = fixture(makeDirectory("unsafe-head"));
  await expect(call("start", session, "9007199254740993")).rejects.toThrow("invalid event head");
  expect((await ledger.readDays()).some(({ type }) => type === "start")).toBe(false);
  const { spawnFixtureCommand } = await import(brokerModule);
  const spawn = Bun.spawn;
  const env = environment();
  const restore = captureEnvironment(Object.keys(env));
  try {
    for (const [name, value] of Object.entries(env)) {
      if (value === undefined) delete process.env[name];
      else process.env[name] = value;
    }
    Bun.spawn = spawnFixtureCommand;
    expect((await runStart([], config)).started).toBeString();
  } finally {
    Bun.spawn = spawn;
    restore();
  }
  expect((await ledger.readDays()).find(({ type }) => type === "start")).toMatchObject({
    event_cursor: 42,
  });
});

test("a replacement start does not sample a new head after a legacy Dispatch start", async () => {
  const dir = makeDirectory("legacy");
  const { call, headReads, ledger } = fixture(dir);
  await ledger.append(newEntry({ kind: "proxy", type: "start", session, actor: session }));
  plantAnswer(dir);
  const { started } = await call("start", replacement);
  expect((await ledger.readDays()).find(({ id }) => id === started)).not.toHaveProperty(
    "event_cursor"
  );
  expect(existsSync(headReads)).toBe(false);
});

test.each(["off", "github"] as const)(
  "a %s start reads no Dispatch event head",
  async (sources) => {
    const { call, headReads, ledger } = fixture(makeDirectory(sources), sources);
    const start = await call("start");
    expect(start.grants).toMatchObject(
      sources === "off"
        ? []
        : [
            { secret: "GITHUB", permission: "read" },
            { secret: "READER", permission: "read" },
          ]
    );
    const record = (await ledger.readDays()).find(({ id }) => id === start.started);
    expect(record).toMatchObject({ dispatch_events_off: true });
    expect(record).not.toHaveProperty("event_cursor");
    expect(existsSync(headReads)).toBe(false);
  }
);
