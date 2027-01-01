import { afterEach, expect, test } from "bun:test";
import { readdir, readFile } from "node:fs/promises";
import * as path from "node:path";
import {
  type Block,
  type Cleanup,
  call,
  deliveryFor,
  messageStream,
  ompRoot,
  pluginCall,
  type Request,
  serveStandin,
  spawnRpc,
  toolResultsIn,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { until } from "@legion/test-fixtures/wait";
import { z } from "zod";

const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";

const SUBAGENTS = 9;

const SUBAGENT_NUMBERS = Array.from({ length: SUBAGENTS }, (_, index) => index + 1);

const TARGET_SESSION = "ses_worker_pin_target";

const PROMPT_MARK = "WORKER-PIN-PROMPT";

function subagentMark(n: number): string {
  return `[worker-pin subagent ${n}]`;
}

const STATE_REQUEST = "worker-pin-state";

const StateAnswer = z.object({ data: z.object({ sessionId: z.string().min(1) }) });

const Placement = z.object({ message: z.literal("Subagent run placed"), where: z.string() });

const Booted = z.object({ message: z.literal("Subagent worker booted") });

interface WorkerLog {
  readonly placements: z.infer<typeof Placement>[];
  readonly boots: number;
}

const cleanup: Cleanup = [];
afterEach(async () => {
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
});

function text(reply: string): Block {
  return { type: "text", text: reply };
}

function turnOf(request: Request): "prompt" | "top" | number | undefined {
  const { tools, messages } = request.body;
  const offered = Array.isArray(tools) ? tools : [];
  const offersSend = offered.some(
    (tool: unknown) =>
      typeof tool === "object" && tool !== null && "name" in tool && tool.name === "envoy_send"
  );
  if (!offersSend) return undefined;
  const conversation = JSON.stringify(messages ?? null);
  if (conversation.includes(PROMPT_MARK)) {
    const answered = (Array.isArray(messages) ? messages : []).some(
      (message: unknown) =>
        typeof message === "object" &&
        message !== null &&
        "role" in message &&
        message.role === "assistant"
    );
    return answered ? "top" : "prompt";
  }
  const marked = SUBAGENT_NUMBERS.filter((n) => conversation.includes(subagentMark(n)));
  return marked.length === 1 ? marked[0] : undefined;
}

async function workerLogIn(logs: string): Promise<WorkerLog> {
  const placements: z.infer<typeof Placement>[] = [];
  let boots = 0;
  let names: string[];
  try {
    names = await readdir(logs);
  } catch (error) {
    if (typeof error === "object" && error !== null && "code" in error && error.code === "ENOENT") {
      return { placements, boots };
    }
    throw error;
  }
  for (const name of names.filter((file) => /^omp\..+\.log(\.\d+)?$/.test(file))) {
    for (const line of completeLines(await readFile(path.join(logs, name), "utf8"))) {
      let record: unknown;
      try {
        record = JSON.parse(line);
      } catch {
        continue;
      }
      const placement = Placement.safeParse(record);
      if (placement.success) placements.push(placement.data);
      if (Booted.safeParse(record).success) boots += 1;
    }
  }
  return { placements, boots };
}

test.skipIf(omp === undefined && !onActions)(
  "every subagent of a nine-wide task call sends as its top-level session, the one on a worker thread too",
  async () => {
    if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    const { home, workspace, sessions } = await ompRoot(omp, "worker-thread-session-omp-", cleanup);

    const firstTurns = new Set<number>();
    const allInFlight = Promise.withResolvers<void>();
    let replies = 0;
    const reply = (blocks: readonly Block[]): Response => {
      replies += 1;
      return new Response(messageStream(blocks, `msg_worker_pin_${replies}`), {
        headers: { "content-type": "text/event-stream" },
      });
    };
    let sends = 0;
    const { requests, base } = serveStandin(
      cleanup,
      async (url, body) => {
        if (url.pathname === "/anthropic/v1/messages") {
          const request: Request = { path: url.pathname, body };
          const turn = turnOf(request);
          if (turn === undefined) return reply([text("Noted.")]);
          if (turn === "top") return reply([text("The senders are done.")]);
          if (turn === "prompt") {
            return reply([
              call("task", {
                context: "Each sender reports in to one peer session, once.",
                tasks: SUBAGENT_NUMBERS.map((n) => ({
                  name: `Sender${n}`,
                  task: `${subagentMark(n)} Send ${TARGET_SESSION} a message that names you.`,
                  solutionSpace: "one step: the recipient and the message are given",
                })),
              }),
            ]);
          }
          if (toolResultsIn(request).length > 0) {
            return reply([text(`${subagentMark(turn)} sent its message.`)]);
          }
          firstTurns.add(turn);
          if (firstTurns.size === SUBAGENTS) allInFlight.resolve();
          await allInFlight.promise;
          return reply([
            pluginCall(request, "envoy_send", {
              session_id: TARGET_SESSION,
              message: `${subagentMark(turn)} reports in.`,
            }),
          ]);
        }
        if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
        if (url.pathname === "/v1/messages/send") {
          sends += 1;
          const source = body.source_session;
          return Response.json({
            event_id: `evt-worker-pin-${sends}`,
            source: "agent",
            ...(typeof source === "string" ? { source_session: source } : {}),
            source_event_id: `agent.worker-pin-${sends}`,
            topic: `notifications.agent.${TARGET_SESSION}`,
            dedupe_key: `agent.${TARGET_SESSION}.worker-pin-${sends}`,
            issued_at: Date.now(),
            payload_summary: typeof body.message === "string" ? body.message : "message",
            trace_id: `trace-worker-pin-${sends}`,
            recipient: TARGET_SESSION,
            recipient_state: "live",
            state: "connected",
          });
        }
        const id = typeof body.session_id === "string" ? body.session_id : "";
        return Response.json({
          session_id: id,
          machine_id: "worker-pin-machine",
          dir: workspace,
          topics: [],
          ...deliveryFor(url.pathname, body, id),
        });
      },
      { idleTimeout: 0 }
    );
    cleanup.push(async () => allInFlight.resolve());
    await writeStandinProfile(home, base, [
      "task:",
      "  workerThreads: 1",
      "  maxConcurrency: 16",
      "tools:",
      "  xdev: false",
      "  commands: false",
    ]);

    const frames: object[] = [];
    const closed: { error?: unknown } = {};
    const rpc = spawnRpc(
      omp,
      {
        extensions: [path.join(import.meta.dir, "envoy.ts")],
        home,
        workspace,
        sessions,
        env: { ENVOY_URL: base },
        onFrame: (frame) => frames.push(frame),
      },
      cleanup
    );
    rpc.closed.catch((error: unknown) => {
      closed.error = error;
    });
    const waitFor = <T>(what: string, probe: () => T | PromiseLike<T>) =>
      until(what, () => {
        if (closed.error !== undefined) throw closed.error;
        return probe();
      });

    rpc.send({ type: "prompt", message: `${PROMPT_MARK}: start the senders.` });
    await waitFor(
      `the first model request of each of the ${SUBAGENTS} subagents`,
      () => firstTurns.size === SUBAGENTS
    );
    await waitFor("the session to settle once every subagent has ended", () =>
      frames.some((frame) => "type" in frame && frame.type === "session_settled")
    );
    rpc.send({ id: STATE_REQUEST, type: "get_state" });
    const state = await waitFor("omp's answer to get_state", () =>
      frames.find(
        (frame) =>
          "type" in frame &&
          frame.type === "response" &&
          "id" in frame &&
          frame.id === STATE_REQUEST
      )
    );
    const topLevel = StateAnswer.parse(state).data.sessionId;
    const { placements } = await waitFor(
      `the host's log to hold the placement of each of the ${SUBAGENTS} subagent runs, or a subagent worker's boot where it logs no placement`,
      async () => {
        const read = await workerLogIn(path.join(home, ".omp", "logs"));
        const placed = read.placements.length >= SUBAGENTS;
        return placed || (read.placements.length === 0 && read.boots > 0) ? read : undefined;
      }
    );

    const where = placements.map((placement) => placement.where);
    if (placements.length > 0) {
      expect(
        where.filter((place) => place !== "main").length,
        `where the host placed each subagent run: ${where.join(", ")}`
      ).toBeGreaterThan(0);
    }

    const sent = requests.filter((request) => request.path === "/v1/messages/send");
    const bySubagent = <T>(value: (n: number) => T) =>
      Object.fromEntries(SUBAGENT_NUMBERS.map((n) => [subagentMark(n), value(n)]));
    const sentBy = bySubagent((n) =>
      sent.filter(
        (request) =>
          typeof request.body.message === "string" && request.body.message.includes(subagentMark(n))
      )
    );
    expect(bySubagent((n) => sentBy[subagentMark(n)]?.length)).toEqual(bySubagent(() => 1));
    expect(sent).toHaveLength(SUBAGENTS);
    expect(
      bySubagent((n) => {
        const source = sentBy[subagentMark(n)]?.[0]?.body.source_session;
        return typeof source === "string" ? source : "(no source_session)";
      })
    ).toEqual(bySubagent(() => topLevel));
  }
);
