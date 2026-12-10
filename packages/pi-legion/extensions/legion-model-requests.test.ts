// The wiring of the report of model requests (`src/model-requests.ts`) in this entry: a session's
// `session_shutdown` reaches the reporter's shutdown and waits for it. The reporter's own rows are
// `src/model-requests*.test.ts`; this file runs the entry's real handlers in one process, booted as
// `legion-role-claim.test.ts`'s are (`../test/entries-test-support.ts`).
import { expect, test } from "bun:test";
import { join } from "node:path";
import { roleToken } from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled, until } from "@legion/test-fixtures/wait";
import { logger } from "@oh-my-pi/pi-utils";
import { GOES_AGAIN } from "../src/model-requests-test-support";
import {
  bootEntries,
  type Context,
  createPi,
  type Handler,
  registered,
} from "../test/entries-test-support";

const { entries, paneDirectory } = bootEntries("legion-model-requests");

// A root architect's pane, booted on a stand-in daemon, ends its session with a put-back request
// pending that waits for its owner's report of put-back requests on its way: request A's first
// report fails, a run's end sends A again in a report the daemon holds, and request B's first
// report fails, so B waits for A's report and no run's end would send it. The session's shutdown
// sends B at once, and the entry's handler returns only once the daemon has answered both reports.
// A handler that made a run's end's send (`turnEnded`) sends no B, and one that does not wait
// returns while the daemon holds them.
test("a session's shutdown sends the put-back request pending and waits for the daemon's answer", async () => {
  const { envoyExtension, legionExtension } = entries();
  const tree = "REPO-77";
  const sessionID = "ses_model_requests_shutdown";
  process.env.ENVOY_NATS_URL = "nats://nats-under-test:4222";
  process.env.ENVOY_URL = "http://envoy.test";
  process.env.LEGION_DAEMON_URL = "http://daemon.test";
  process.env.LEGION_BOOT_TOKEN = fixtureSecret("boot");
  process.env.LEGION_STATE_DIR = paneDirectory("state");
  process.env.LEGION_TREE = tree;
  process.env.LEGION_ROLE = "architect";
  process.env.LEGION_ISSUE = tree;

  /** The ids of each report of model requests the daemon took, in the order it took them. */
  const reports: string[][] = [];
  const seen = new Set<string>();
  const released = Promise.withResolvers<void>();
  globalThis.fetch = (async (input, init) => {
    const route = new URL(input.toString()).pathname;
    if (route === "/legion/v1/claims/register") {
      return Response.json({
        ...registered,
        claimToken: roleToken("omp", tree, "architect"),
        tree,
        issue: tree,
        role: "architect",
        generation: 3,
        secret: fixtureSecret("reg"),
      });
    }
    if (route === "/legion/v1/claims/ready") return new Response(null, { status: 204 });
    if (route === "/legion/v1/claims/turn-outcome") {
      return Response.json({ refusedRun: 0, failed: false });
    }
    if (route === "/legion/v1/claims/model-requests") {
      const ids = (JSON.parse(String(init?.body)).requests as { id: string }[]).map(({ id }) => id);
      reports.push(ids);
      const again = ids.some((id) => seen.has(id));
      for (const id of ids) seen.add(id);
      // A request's first report fails; a report that carries one again is held until the row
      // releases it, and then kept.
      if (!again) return Response.json({ error: "the store is unavailable" }, { status: 503 });
      await released.promise;
      return Response.json({ kept: ids });
    }
    return Response.json({ session_id: sessionID, machine_id: "test", dir: "/tmp", topics: [] });
  }) as typeof fetch;

  const handlers = new Map<string, Handler[]>();
  legionExtension(createPi(handlers) as never);
  // The Envoy entry's handlers go to a map that `run` never reads: the pane's Envoy session never
  // starts, and nothing here dials NATS.
  await envoyExtension(createPi(new Map()) as never);
  const sessionFile = join(paneDirectory("sessions"), "legion-model-requests.jsonl");
  const context: Context = {
    cwd: paneDirectory("workspace"),
    sessionManager: {
      getSessionId: () => sessionID,
      getSessionFile: () => sessionFile,
      ensureOnDisk: async () => undefined,
      getEntries: () => [],
    },
    setInterval: () => undefined,
    setTimeout: () => undefined,
    ui: {
      notify: () => undefined,
      onTerminalInput: () => () => undefined,
      getEditorText: () => "",
    },
  };
  /** Runs every handler the entry registered for `name`, in order, as the host does. */
  const run = async (name: string, event: unknown): Promise<void> => {
    const registeredHandlers = handlers.get(name) ?? [];
    if (registeredHandlers.length === 0) throw new Error(`no ${name} handler was registered`);
    for (const handler of registeredHandlers) await handler(event, context);
  };
  const requestEnds = (responseId: string) =>
    run("message_end", {
      message: {
        role: "assistant",
        model: "standin-model",
        responseId,
        stopReason: "stop",
        usage: { input: 11, output: 3, cacheRead: 100, cacheWrite: 7 },
        completedAt: Date.now(),
      },
    });
  const goesAgain: string[] = [];
  const stopSink = logger.registerLogSink((entry) => {
    if (entry.level === "warn" && entry.message === GOES_AGAIN) goesAgain.push(entry.message);
  });
  try {
    await run("session_start", {});

    // A's first report fails, and A is put back.
    await requestEnds("msg_a");
    await run("agent_end", { messages: [] });
    await until("the daemon's 503 put request A back", () => goesAgain.length === 1);
    // A run's end sends A again, in a report of put-back requests the daemon holds.
    await run("agent_end", { messages: [] });
    // B's first report fails, and B is put back behind A's report.
    await requestEnds("msg_b");
    await run("agent_end", { messages: [] });
    await until("the daemon's 503 put request B back", () => goesAgain.length === 2);
    const [a, b] = [reports[0] ?? [], reports[2] ?? []];
    expect(reports).toEqual([a, a, b]);

    let returned = false;
    const shutDown = run("session_shutdown", {}).then(() => {
      returned = true;
    });
    await until("the shutdown sent B", () => reports.length === 4);
    // The daemon holds both reports, so the handler has not returned.
    expect(reports).toEqual([a, a, b, b]);
    expect(returned).toBe(false);

    released.resolve();
    await settled("the session's shutdown handler returns", shutDown);
    expect(returned).toBe(true);
  } finally {
    released.resolve();
    stopSink();
  }
});
