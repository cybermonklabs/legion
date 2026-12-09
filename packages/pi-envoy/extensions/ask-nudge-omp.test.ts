import { afterEach, expect, test } from "bun:test";
import * as path from "node:path";
import {
  type Cleanup,
  isSelfCheck,
  messageStream,
  newestMessage,
  ompRoot,
  type Request,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled } from "@legion/test-fixtures/wait";

const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";
const extension =
  process.env.LEGION_TEST_PI_ENVOY_EXTENSION ?? path.join(import.meta.dir, "envoy.ts");
const DISPATCH_TOKEN = fixtureSecret("dsp");
const SELF_CHECK = "Your run has just ended.";
const REMINDER =
  "You just said you are waiting on a human for something no open ask in Dispatch covers.";
const PROMPT = "Reply with one short sentence about the task.";

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
});

/** One typed turn, including the hidden check and its continuation when the switch is on. */
async function runSession(binary: string, disabled?: "environment" | "file"): Promise<Request[]> {
  const { home, workspace, sessions, root } = await ompRoot(binary, "ask-nudge-omp-", cleanup);
  const expectedTurns = disabled === undefined ? 2 : 1;
  let terminalEnds = 0;
  let timerBarriers = 0;
  const stopped = Promise.withResolvers<void>();
  const state = Promise.withResolvers<object>();
  const errors: object[] = [];
  const observeStop = () => {
    if (terminalEnds >= expectedTurns && timerBarriers >= expectedTurns) stopped.resolve();
  };
  const { requests, base } = serveStandin(cleanup, (url, body) => {
    if (url.pathname === "/anthropic/v1/messages") {
      const reply = newestMessage(body).includes(SELF_CHECK) ? "WAITING" : "The task is complete.";
      return new Response(
        messageStream([{ type: "text", text: reply }], `msg_${requests.length}`),
        {
          headers: { "content-type": "text/event-stream" },
        }
      );
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === "/api/v1/asks/open") {
      return Response.json({
        session_id: url.searchParams.get("author_session"),
        as_of: new Date().toISOString(),
        opened_since: false,
        count: 0,
        waiting_on_human: 0,
        waiting_on_agent: 0,
        asks: [],
      });
    }
    const answers = /^\/api\/v1\/agents\/([^/]+)\/answers$/.exec(url.pathname);
    if (answers !== null) {
      return Response.json({
        session_id: decodeURIComponent(answers[1] ?? ""),
        since: new Date(Date.now() - 72 * 3_600_000).toISOString(),
        total: 0,
        items: [],
      });
    }
    if (url.pathname === "/ask-nudge-settle") {
      if (body.hasUI !== true || body.sideTurn !== true) {
        stopped.reject(
          new Error(`omp supplied no UI or side-turn context: ${JSON.stringify(body)}`)
        );
      }
      timerBarriers += 1;
      observeStop();
      return Response.json({});
    }
    return Response.json({ code: "NOT_FOUND" }, { status: 404 });
  });
  await writeStandinProfile(home, base);
  const config = path.join(home, "envoy.json");
  await Bun.write(
    config,
    JSON.stringify({
      askgate: { enabled: false },
      envoy: { enabled: false },
      ...(disabled === "file" ? { askNudge: { enabled: false } } : {}),
    })
  );

  // This observer changes no product handler, context or model call. The real host dispatches
  // handlers in extension order. Its managed timer runs after pi-envoy's agent_end handler and
  // any zero-delay timer that handler armed. A terminal frame alone can precede that work.
  // A fake clock cannot drive another process's host-managed timers, so this uses its real timer.
  const observer = path.join(root, "settle-observer.ts");
  await Bun.write(
    observer,
    `export default function (pi) {
      pi.on("agent_end", (event, context) => {
        if (event.willContinue === true) return;
        context.setTimeout(async () => {
          await fetch(${JSON.stringify(`${base}/ask-nudge-settle`)}, {
            method: "POST",
            headers: { "content-type": "application/json" },
            body: JSON.stringify({
              hasUI: context.hasUI,
              sideTurn: typeof context.runEphemeralTurn === "function",
            }),
          });
        }, 0);
      });
    }`
  );
  const rpc = spawnRpc(
    binary,
    {
      extensions: [extension, observer],
      home,
      workspace,
      sessions,
      env: {
        TMPDIR: root,
        ENVOY_CONFIG_FILE: config,
        DISPATCH_URL: base,
        DISPATCH_TOKEN,
        DISPATCH_STATE_DIR: path.join(root, "dispatch-state"),
        ...(disabled === "environment" ? { ENVOY_ASK_NUDGE: "off" } : {}),
        // The turn-end stale-ask check (`../src/stale-asks-stop`) reads the same open asks at the
        // stop, under a switch of its own, which these switches do not reach: it is off here, so
        // each open-asks read counted below is the self-check's.
        ENVOY_STALE_ASK_HOURS: "0",
      },
      onFrame: (frame) => {
        if (!("type" in frame)) return;
        if (frame.type === "extension_error") {
          errors.push(frame);
          stopped.reject(new Error(`omp extension failed: ${JSON.stringify(frame)}`));
        }
        if (frame.type === "agent_end" && !("isTerminal" in frame && frame.isTerminal === false)) {
          terminalEnds += 1;
          observeStop();
        }
        if (frame.type === "response" && "id" in frame && frame.id === "settled-state") {
          state.resolve(frame);
        }
      },
    },
    cleanup
  );
  rpc.send({ type: "prompt", message: PROMPT });
  await settled(
    "the typed run and its managed stop timers in omp",
    Promise.race([stopped.promise, rpc.closed])
  );
  rpc.send({ type: "get_state", id: "settled-state" });
  const finalState = await settled(
    "omp to report the session settled",
    Promise.race([state.promise, rpc.closed])
  );
  expect(finalState).toMatchObject({ success: true, data: { isSettled: true } });
  await rpc.end();
  expect(errors).toEqual([]);
  expect(terminalEnds).toBe(expectedTurns);
  expect(timerBarriers).toBe(expectedTurns);
  for (const barrier of requests.filter((request) => request.path === "/ask-nudge-settle")) {
    expect(barrier.body).toEqual({ hasUI: true, sideTurn: true });
  }
  return requests;
}

for (const [name, disabled] of [
  ["no switch", undefined],
  ["ENVOY_ASK_NUDGE=off", "environment"],
  ["askNudge.enabled false in the session file", "file"],
] as const) {
  test.skipIf(omp === undefined && !onActions)(
    `the real omp ask self-check with ${name}`,
    async () => {
      if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
      const requests = await runSession(omp, disabled);
      const openAsks = requests.filter((request) => request.path === "/api/v1/asks/open");
      const messages = requests.filter((request) => request.path === "/anthropic/v1/messages");
      // Only the newest message identifies a request, never a prompt in its older history.
      const checks = messages.filter((request) => newestMessage(request.body).includes(SELF_CHECK));
      const reminders = messages.filter((request) =>
        newestMessage(request.body).includes(REMINDER)
      );
      expect(newestMessage(messages[0]?.body ?? {})).toContain(PROMPT);
      if (disabled === undefined) {
        expect(openAsks.length).toBeGreaterThan(0);
        expect(messages).toHaveLength(3);
        expect(checks).toHaveLength(1);
        expect(isSelfCheck(checks[0] as Request)).toBe(true);
        expect(reminders).toHaveLength(1);
        expect(isSelfCheck(reminders[0] as Request)).toBe(false);
        expect(messages.indexOf(checks[0] as Request)).toBe(1);
        expect(messages.indexOf(reminders[0] as Request)).toBe(2);
      } else {
        expect(openAsks).toEqual([]);
        expect(checks).toEqual([]);
        expect(reminders).toEqual([]);
        expect(messages).toHaveLength(1);
      }
    }
  );
}
