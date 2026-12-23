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
  type Request,
  serveStandin,
  spawnRpc,
  toolResultsIn,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { until } from "@legion/test-fixtures/wait";
import { z } from "zod";

// The address a `task` subagent sends as on the real Oh My Pi, when the host runs that subagent on
// a worker thread (dispatch://INFRA-7414). The host places each subagent run on the main thread
// or on a worker thread of its own by how many runs are in flight: none goes to a worker below
// nine, the pin's `SUBAGENT_WORKER_THRESHOLD` (`SubagentWorkerPool#select` and
// `allowedSubagentWorkers`, packages/coding-agent/src/thread/subagent-worker.ts at the pinned
// tag). A worker thread has a `globalThis` of its own, so a subagent there cannot read the record
// of top-level sessions that pi-envoy keeps on the main thread's (src/envoy-session.ts). The
// session's one turn starts nine subagents in one `task` call; the stand-in gateway holds the
// first request of each until all nine have arrived, so all nine are in flight when the last is
// placed, and then has each call `envoy_send` once. Every send the stand-in listener records
// must carry the top-level session's id as its `source_session`, the one address a reply to a
// subagent reaches.
//
// That a subagent ran on a worker is read off the host, never assumed: a row that passed with
// every subagent on the main thread would prove nothing. The host writes one debug record to its
// process log for each run its pool places (`SubagentWorkerPool#logPlacement`), the message
// `Subagent run placed` whose `where` is `main` or the worker's id, such as `w1`. The log is
// `omp.<day>.<pid>.log` under the profile's `.omp/logs`, at every level, since nothing here sets
// `OMP_LOG_LEVEL`; the row fails unless one of those records names a worker.
//
// The stand-in is no secrets broker, and the session is given no `AGENT_SECRETS_URL`, so its
// listener calls carry no credential and no broker trade is made. A send that names a
// `source_session` trades as that session (`actingSession` in
// packages/envoy-client/src/transport.ts), so the field this row reads is also the session such a
// trade would act as.
//
// LEGION_TEST_OMP names the binary, as in dispatch-first-omp.test.ts. A run without one skips,
// except on GitHub Actions.
const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";

/** How many subagents the one `task` call starts: the fewest runs in flight at which the pin's
 *  pool places a run on a worker thread. */
const SUBAGENTS = 9;

/** Each subagent's number, 1 to `SUBAGENTS`. */
const SUBAGENT_NUMBERS = Array.from({ length: SUBAGENTS }, (_, index) => index + 1);

/** The session every subagent sends to, which the stand-in listener answers as live. */
const TARGET_SESSION = "ses_worker_pin_target";

/** What the person's prompt carries, and so every turn of the top-level conversation. */
const PROMPT_MARK = "WORKER-PIN-PROMPT";

/** The mark subagent `n` carries in its assignment and in the message it sends; closed, so no
 *  mark holds another. */
function subagentMark(n: number): string {
  return `[worker-pin subagent ${n}]`;
}

/** The id of the `get_state` command the row sends once the session has settled. */
const STATE_REQUEST = "worker-pin-state";

/** The field of `get_state`'s answer (the pin's `RpcSessionState`) the row reads. */
const StateAnswer = z.object({ data: z.object({ sessionId: z.string().min(1) }) });

/** One placement record of the host's log, as `SubagentWorkerPool#logPlacement` writes it. */
const Placement = z.object({ message: z.literal("Subagent run placed"), where: z.string() });

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, 266_000);

function text(reply: string): Block {
  return { type: "text", text: reply };
}

/**
 * Whose turn a Messages request is: `"prompt"` for the top-level session's first turn, the one
 * the person's prompt starts, `"top"` for its later turns, a subagent's number for that
 * subagent's, and undefined for the host's own side requests. A turn offers the tools,
 * `envoy_send` among them, and a side request offers none: a spawn's label (`generateTaskLabel`)
 * carries the subagent's assignment, and so its mark, as a completion with no tools. The
 * top-level conversation holds the prompt's mark, and the `task` call that names every subagent's;
 * a subagent's holds its own assignment alone.
 */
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

/**
 * The placement records the host's process log under `logs` holds so far. Its files are
 * `omp.<day>.<pid>.log` and their rotations, one JSON record per line; a line that is not a whole
 * JSON record is no placement record. Every file there is this row's: the directory is under the
 * row's own profile. A directory not made yet holds none.
 */
async function placementsIn(logs: string): Promise<z.infer<typeof Placement>[]> {
  let names: string[];
  try {
    names = await readdir(logs);
  } catch (error) {
    if (typeof error === "object" && error !== null && "code" in error && error.code === "ENOENT") {
      return [];
    }
    throw error;
  }
  const placements: z.infer<typeof Placement>[] = [];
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
    }
  }
  return placements;
}

test.skipIf(omp === undefined && !onActions)(
  "every subagent of a nine-wide task call sends as its top-level session, the one on a worker thread too",
  async () => {
    if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    const { home, workspace, sessions } = await ompRoot(omp, "worker-thread-session-omp-", cleanup);

    // The subagents whose first request has arrived, and the hold each such request waits on
    // until the last of them has: a subagent can end only once its first request is answered, so
    // while one is held its run stays in flight, and the ninth placement sees all nine.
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
            call("envoy_send", {
              session_id: TARGET_SESSION,
              message: `${subagentMark(turn)} reports in.`,
            }),
          ]);
        }
        if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
        // The listener's answer to a send: the message it stored, delivered to a live target.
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
        // The rest of the listener: registration and any read answer with an interest, and a
        // registration with the consumer the listener gave the session (`deliveryFor`), as in
        // dispatch-first-omp.test.ts.
        const id = typeof body.session_id === "string" ? body.session_id : "";
        return Response.json({
          session_id: id,
          machine_id: "worker-pin-machine",
          dir: workspace,
          topics: [],
          ...deliveryFor(url.pathname, body, id),
        });
      },
      // A held request sends nothing until the last subagent's first request arrives, which on
      // a loaded runner can be longer than the server's default ten idle seconds.
      { idleTimeout: 0 }
    );
    // Run before the stand-in stops, so a row that fails while requests are held answers them.
    cleanup.push(async () => allInFlight.resolve());
    await writeStandinProfile(home, base, [
      // The pin places runs on worker threads only with `task.workerThreads` above 0 (its default
      // is 4), and runs at most `task.maxConcurrency` subagents at once (its default is 32): both
      // are named, so the nine runs are in flight together on a later pin's defaults too.
      "task:",
      "  workerThreads: 1",
      "  maxConcurrency: 16",
      // Every tool top-level rather than mounted under `xd://`, so a turn is told from the host's
      // side requests by the `envoy_send` it offers (`turnOf`). A direct call and a device write
      // run the same tool (packages/coding-agent/src/tools/xdev.ts at the pin).
      "tools:",
      "  xdev: false",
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
    /** Waits until `probe` answers; omp closing its RPC stream ends the wait at once. */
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
    // The session settles once no background job is left, so every subagent has ended.
    await waitFor("the session to settle once every subagent has ended", () =>
      frames.some((frame) => "type" in frame && frame.type === "session_settled")
    );
    // The top-level session's id as the host reports it: the id pi-envoy's top-level instance
    // takes as its own and records for its subagents (`restoreLocalSessionState`).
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
    // The log takes its records in batches, a write a second at most, so the row reads it until
    // the placement of every run is there.
    const placements = await waitFor(
      `the host's log to hold the placement of each of the ${SUBAGENTS} subagent runs`,
      async () => {
        const read = await placementsIn(path.join(home, ".omp", "logs"));
        return read.length >= SUBAGENTS ? read : undefined;
      }
    );

    // The control: at least one subagent ran on a worker thread.
    const where = placements.map((placement) => placement.where);
    expect(
      where.filter((place) => place !== "main").length,
      `where the host placed each subagent run: ${where.join(", ")}`
    ).toBeGreaterThan(0);

    const sent = requests.filter((request) => request.path === "/v1/messages/send");
    const bySubagent = <T>(value: (n: number) => T) =>
      Object.fromEntries(SUBAGENT_NUMBERS.map((n) => [subagentMark(n), value(n)]));
    const sentBy = bySubagent((n) =>
      sent.filter(
        (request) =>
          typeof request.body.message === "string" && request.body.message.includes(subagentMark(n))
      )
    );
    // One send per subagent, and none else.
    expect(bySubagent((n) => sentBy[subagentMark(n)]?.length)).toEqual(bySubagent(() => 1));
    expect(sent).toHaveLength(SUBAGENTS);
    // Each sent as the top-level session, the subagent on a worker thread among them.
    expect(
      bySubagent((n) => {
        const source = sentBy[subagentMark(n)]?.[0]?.body.source_session;
        return typeof source === "string" ? source : "(no source_session)";
      })
    ).toEqual(bySubagent(() => topLevel));
  }
);
