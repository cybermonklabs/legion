import { afterEach } from "bun:test";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import {
  type Block,
  type Cleanup,
  deliveryFor,
  isSelfCheck,
  messageStream,
  ompNatsGuard,
  ompRoot,
  type Request,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { awaitSettled, transcriptEntries } from "./transcript-entries";

const ompNats = ompNatsGuard();

export const skip = ompNats.skip;

const PROJECT = "watch";
const ROLE = "implementer";
const TREE = "WATCH-1";
const ISSUE = "WATCH-2";

const REGISTRATION_SECRET = fixtureSecret("reg");
const BOOT_TOKEN = fixtureSecret("boot");

const ASSIGNMENT = `Implement ${ISSUE}. WATCH-ROLE-ASSIGNMENT.`;

const LEGACY_BASH_GRACE_MS = 1_000;

export function useWatchdogPane() {
  const cleanup: Cleanup = [];
  afterEach(async () => {
    useRowGuard(55_000);
    const failures: unknown[] = [];
    for (const step of cleanup.splice(0).reverse()) {
      try {
        await step();
      } catch (error) {
        failures.push(error);
      }
    }
    if (failures.length === 1) throw failures[0];
    if (failures.length > 1) {
      throw new AggregateError(failures, `${failures.length} cleanup steps failed`, {
        cause: failures[0],
      });
    }
  }, 55_000);
  const launch = startPane.bind(undefined, cleanup);
  const child = childOf.bind(undefined, cleanup);
  return {
    scratchDir: temporaryDirectories("legion-watch"),
    startPane: launch,
    childOf: child,
  };
}

export function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

export async function runs(pid: number): Promise<boolean> {
  if (!Number.isInteger(pid) || pid <= 0) throw new Error(`${pid} is no process to ask about`);
  let stat: string;
  try {
    stat = await readFile(`/proc/${pid}/stat`, "utf8");
  } catch {
    return false;
  }
  return (
    stat
      .slice(stat.lastIndexOf(")") + 1)
      .trim()
      .charAt(0) !== "Z"
  );
}

export interface PaneOptions {
  readonly name: string;
  readonly stateDir: string;
  readonly reply: (index: number, request: Request) => readonly Block[];
  readonly boundMs?: number;
  readonly stepMs?: number;
  readonly extensionSource?: string;
  readonly publishResponse?: (body: Readonly<Record<string, unknown>>) => Response | undefined;
}

export interface StallPane {
  readonly pid: number;
  readonly entries: (customType: string) => Promise<Record<string, unknown>[]>;
  readonly turns: () => Request[];
  readonly publishes: () => Record<string, unknown>[];
  readonly frames: () => Record<string, unknown>[];
  readonly running: () => boolean;
  readonly steer: (message: string) => void;
  settled(): Promise<void>;
  until<T>(what: string, probe: () => T | undefined | Promise<T | undefined>): Promise<T>;
}

async function startPane(cleanup: Cleanup, options: PaneOptions): Promise<StallPane> {
  const { binary, nats } = ompNats.setup();
  const registered: Record<string, unknown> = JSON.parse(
    await readFile(
      path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/register.json"),
      "utf8"
    )
  );
  const { root, home, workspace, sessions } = await ompRoot(
    binary,
    `legion-${options.name}-`,
    cleanup
  );

  const turns: Request[] = [];
  let sides = 0;
  let grants = 0;
  const { requests, base } = serveStandin(cleanup, (url, body) => {
    if (url.pathname === "/anthropic/v1/messages") {
      const request: Request = { path: url.pathname, body };
      const own = conversation(request).includes("WATCH-ROLE-ASSIGNMENT") && !isSelfCheck(request);
      if (!own) {
        sides += 1;
        return new Response(
          messageStream([{ type: "text", text: "PROCEEDING" }], `side_${sides}`),
          {
            headers: { "content-type": "text/event-stream" },
          }
        );
      }
      turns.push(request);
      return new Response(
        messageStream(options.reply(turns.length, request), `msg_${turns.length}`),
        { headers: { "content-type": "text/event-stream" } }
      );
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === "/legion/v1/claims/register") {
      return Response.json({
        ...registered,
        claimToken: `legion-${PROJECT}-${ISSUE.toLowerCase()}-${ROLE}`,
        tree: TREE,
        issue: ISSUE,
        role: ROLE,
        generation: 1,
        secret: REGISTRATION_SECRET,
      });
    }
    if (url.pathname === "/legion/v1/claims/ready") return new Response(null, { status: 204 });
    if (url.pathname === "/legion/v1/claims/activity") return new Response(null, { status: 204 });
    if (url.pathname === "/legion/v1/claims/owed") return Response.json({ owes: false, work: "" });
    if (url.pathname === "/legion/v1/grants") {
      grants += 1;
      return Response.json({
        grantId: `${PROJECT}-grant-${grants}`,
        expiresAt: "2099-01-01T00:00:00Z",
      });
    }
    if (url.pathname.startsWith("/legion/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    }
    if (!url.pathname.startsWith("/v1/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    }
    if (url.pathname === "/v1/messages/publish") {
      const response = options.publishResponse?.(body);
      if (response !== undefined) return response;
      const key = String(body.idempotency_key ?? "");
      return Response.json({
        event_id: `evt-${key}`,
        source: "agent",
        source_event_id: key,
        topic: String(body.topic ?? ""),
        dedupe_key: `publish.${key}`,
        issued_at: 1,
        payload_summary: "a worker has a tool call that has not returned",
        trace_id: `trace-${key}`,
      });
    }
    return Response.json({
      session_id: typeof body.session_id === "string" ? body.session_id : "",
      machine_id: `${PROJECT}-machine`,
      dir: workspace,
      topics: [],
      ...deliveryFor(url.pathname, body, `ses_${PROJECT}`),
    });
  });
  await writeStandinProfile(home, base);

  const extensions = [
    path.resolve(import.meta.dir, "../../pi-envoy/extensions/envoy.ts"),
    path.resolve(import.meta.dir, "../extensions/legion.ts"),
  ];
  if (options.extensionSource !== undefined) {
    const file = path.join(root, "fixture.ts");
    await writeFile(file, options.extensionSource);
    extensions.push(file);
  }
  const temporary = path.join(root, "tmp");
  await mkdir(temporary, { recursive: true });

  const frames: Record<string, unknown>[] = [];
  const rpc = spawnRpc(
    binary,
    {
      extensions,
      home,
      workspace,
      sessions,
      env: {
        TMPDIR: temporary,
        ENVOY_URL: base,
        ENVOY_NATS_URL: nats,
        LEGION_DAEMON_URL: base,
        LEGION_ROLE: ROLE,
        LEGION_TREE: TREE,
        LEGION_ISSUE: ISSUE,
        LEGION_GENERATION: "1",
        LEGION_PROJECT: PROJECT,
        LEGION_BOOT_TOKEN: BOOT_TOKEN,
        LEGION_STATE_DIR: options.stateDir,
        LEGION_WORKSPACE: workspace,
        LEGION_STALL_CALL_GRACE_MS: String(LEGACY_BASH_GRACE_MS),
        LEGION_STALL_CALL_BOUND_MS: String(options.boundMs ?? 6_000),
        LEGION_STALL_STEP_MS: String(options.stepMs ?? 5_000),
      },
      onFrame: (frame) => frames.push(frame as Record<string, unknown>),
    },
    cleanup
  );
  rpc.closed.catch(() => undefined);
  let running = true;
  void rpc.exited.then(() => {
    running = false;
  });
  rpc.send({ type: "prompt", message: ASSIGNMENT });

  const entries = async (customType: string): Promise<Record<string, unknown>[]> =>
    transcriptEntries(sessions, customType, running ? "alive" : "gone");

  const pane: StallPane = {
    pid: rpc.pid,
    steer: (message) => rpc.send({ type: "steer", message }),
    entries,
    turns: () => turns,
    publishes: () =>
      requests
        .filter((request) => request.path === "/v1/messages/publish")
        .map((request) => request.body),
    frames: () => frames,
    running: () => running,
    settled: () => awaitSettled(sessions),
    async until(what, probe) {
      const answered = await until(what, async () => {
        const value = await probe();
        if (value !== undefined) return { value };
        if (!running) {
          throw new Error(`omp exited while this case waited for ${what}`);
        }
        return undefined;
      });
      return answered.value;
    },
  };
  await pane.until("the pane's registration with the Envoy listener", () =>
    requests.find((request) => request.path === "/v1/interests/subscribe")
  );
  return pane;
}

async function childOf(cleanup: Cleanup, pane: StallPane, pidFile: string): Promise<number> {
  const pid = await pane.until("the pid of the child the cell started", async () => {
    try {
      const read = Number(await readFile(pidFile, "utf8"));
      return Number.isInteger(read) && read > 0 ? read : undefined;
    } catch {
      return undefined;
    }
  });
  cleanup.push(async () => {
    try {
      process.kill(pid, "SIGKILL");
    } catch {}
  });
  return pid;
}
