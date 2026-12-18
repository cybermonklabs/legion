import { type FileHandle, mkdir, mkdtemp, open, readFile, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { AGENT_STREAM_LIMITS } from "@legion/contracts/agent-stream";
import type { Subprocess } from "bun";
import type { ConversationPage } from "./live-conversation-browser";
import {
  type Check,
  checkPhase,
  failureStatus,
  type Report,
  rowWatchProblems,
} from "./live-conversation-check";
import {
  blocks,
  type Fields,
  fields,
  Journal,
  type Runtime,
  rpc,
  type TranscriptRow,
  text,
  waitFor,
} from "./live-conversation-runtime";
import {
  answerTo,
  custom,
  customBody,
  earlierPresses,
  event,
  includes,
  nonempty,
  promptWhenIdle,
  roleOf,
  words,
} from "./live-conversation-scenarios";

const model = "claude-opus-5-5";
const prompts = [
  "CONVERSATION-COPIED-PROMPT-1",
  "CONVERSATION-COPIED-PROMPT-2",
  "CONVERSATION-COPIED-PROMPT-3",
] as const;
const firstReply = "CONVERSATION-COPIED-REPLY-1";
const lastReply = "CONVERSATION-COPIED-REPLY-3";
// The regular cases' marker, so their guards keep these words out of every row but the events'.
const context = "CONVERSATION-CTX";
const padMarker = "CONVERSATION-COPIED-PAD";
const livePhase = "Oh My Pi rows copied onto a new branch";
const earlierPhase = "Oh My Pi rows copied onto a new branch, earlier turns";
const stopOperation = "Pi reply, then an empty length stop, then a relaunch";
const rowsOperation = "Pi /conversation-context after the stopped turn";
const copyOperation = "Pi prompt whose recovery drops the stopped turn";

/** An Anthropic Messages stream of the fixture model's `turn`th reply: `events` between its start
 *  and its stop. */
function stream(turn: number, events: Fields[]): Response {
  const start = {
    type: "message_start",
    message: {
      id: `msg_${turn}`,
      type: "message",
      role: "assistant",
      content: [],
      model,
      stop_reason: null,
      stop_sequence: null,
      usage: {
        input_tokens: 5,
        output_tokens: 0,
        cache_read_input_tokens: 0,
        cache_creation_input_tokens: 0,
      },
    },
  };
  const wire = [start, ...events, { type: "message_stop" }].map(
    (frame) => `event: ${text(frame.type)}\ndata: ${JSON.stringify(frame)}\n\n`
  );
  return new Response(wire.join(""), { headers: { "Content-Type": "text/event-stream" } });
}

function textReply(turn: number, answer: string): Response {
  return stream(turn, [
    { type: "content_block_start", index: 0, content_block: { type: "text", text: "" } },
    { type: "content_block_delta", index: 0, delta: { type: "text_delta", text: answer } },
    { type: "content_block_stop", index: 0 },
    {
      type: "message_delta",
      delta: { stop_reason: "end_turn", stop_sequence: null },
      usage: { output_tokens: 3 },
    },
  ]);
}

/** A reply cut at its output limit before any content, which Oh My Pi stores as an empty `length`
 *  stop. */
function emptyLengthStop(turn: number): Response {
  return stream(turn, [
    {
      type: "message_delta",
      delta: { stop_reason: "max_tokens", stop_sequence: null },
      usage: { output_tokens: 0 },
    },
  ]);
}

type RpcProcess = { runtime: Runtime; child: Subprocess; input: FileHandle };

/**
 * Oh My Pi in RPC mode (`args`), reading its commands from a FIFO the driver holds open, as the
 * stack's sessions do, so `rpc` drives it; its session once `get_state` names it.
 */
async function startRpc(
  root: string,
  name: string,
  args: string[],
  { cwd, env }: { cwd: string; env: Record<string, string> },
  signal: AbortSignal
): Promise<RpcProcess> {
  const fifo = join(root, `${name}.stdin`);
  const rpcLog = join(root, `${name}.out`);
  const stderr = join(root, `${name}.err`);
  if (Bun.spawnSync(["mkfifo", "-m", "600", fifo]).exitCode !== 0) {
    throw new Error(`Could not create the ${name} process's RPC input`);
  }
  await writeFile(rpcLog, "", { mode: 0o600 });
  const input = await open(fifo, "r+");
  const child = Bun.spawn(args, {
    cwd,
    env,
    killSignal: "SIGKILL",
    signal,
    stdin: input.fd,
    stdout: Bun.file(rpcLog),
    stderr: Bun.file(stderr),
  });
  const runtime: Runtime = { id: "", transcript: "", home: root, fifo, rpcLog, stderr };
  const started = { runtime, child, input };
  try {
    const state = await rpc(runtime, { type: "get_state" }, "response", signal);
    runtime.id = text(state.sessionId);
    runtime.transcript = text(state.sessionFile);
  } catch (error) {
    await stopRpc(started);
    throw error;
  }
  return started;
}

async function stopRpc({ runtime, child, input }: RpcProcess): Promise<void> {
  if (child.exitCode === null && child.signalCode === null) child.kill("SIGTERM");
  if ((await Promise.race([child.exited, sleep(30000, "timeout", { ref: false })])) === "timeout") {
    child.kill("SIGKILL");
    await child.exited;
  }
  await input.close();
  await rm(runtime.fifo, { force: true });
}

/**
 * `check` of the copy the runtime wrote of the row `check` selects, which must be the one row of
 * its words: a second row or frame of `marker` is the original still drawn beside it.
 */
function copied(check: Check, marker: string): Check {
  return {
    ...check,
    marker,
    role: "user",
    select: (rows) => {
      const original = text(check.select?.(rows)?.id);
      return original === "" ? undefined : rows.find((row) => row.copyOf === original);
    },
  };
}

/**
 * A recovery that drops a stored turn copies the rows after it onto a new branch, each under a new
 * entry id with `copyOf` naming its original (`SessionManager.appendEntryCopies` of the pinned Oh
 * My Pi). A first process gets a reply and then an empty `length` stop, which with compaction off
 * stays the branch's last turn. A second process resumes the session with the plugin under test
 * and the fixture extension, and the live view opens on it. The extension's `/conversation-context`
 * saves its context rows after the stopped turn, which the view draws live; the next prompt's
 * recovery then drops the stopped turn and copies those rows in its place. Each row must be drawn
 * once, in the new branch's order, live, after a reload, and in the pages "Load earlier turns"
 * reads once more cards than the replay keeps have pushed them out of it. A local stand-in model
 * answers each request; the driver writes no journal row and no frame.
 */
export async function copiedRowsScenario(
  view: ConversationPage,
  baseline: boolean,
  options: { omp: string; plugin: string; envoyConfig: string; evidence: string }
): Promise<Report[]> {
  const { omp, plugin, envoyConfig } = options;
  const { signal } = view;
  signal.throwIfAborted();
  const root = await mkdtemp(join(options.evidence, "copied-rows."));
  const home = join(root, "home");
  const cwd = join(root, "cwd");
  const tmp = join(root, "tmp");
  const sessions = join(root, "sessions");
  const agent = join(home, ".omp/profiles/legion/agent");
  await Promise.all([cwd, tmp, sessions, agent].map((path) => mkdir(path, { recursive: true })));
  const requests: number[] = [];
  const refusedRequests: string[] = [];
  // This credential is valid only for this run's loopback model.
  const apiKey = crypto.randomUUID();
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const { pathname } = new URL(request.url);
      if (request.method !== "POST" || pathname !== "/v1/messages") {
        refusedRequests.push(`${request.method} ${pathname}`);
        return new Response("Not a fixture model request", { status: 404 });
      }
      if (
        request.headers.get("x-api-key") !== apiKey &&
        request.headers.get("authorization") !== `Bearer ${apiKey}`
      ) {
        refusedRequests.push("a request without the fixture key");
        return new Response("Expected the fixture key", { status: 401 });
      }
      // The newest prompt a request holds is its turn's, whatever reminder follows it.
      const wire = JSON.stringify(fields(await request.json()).messages);
      const turn = prompts.findLastIndex((prompt) => wire.includes(prompt)) + 1;
      if (turn !== requests.length + 1) {
        refusedRequests.push(`a request for prompt ${turn} after ${requests.length} requests`);
        return new Response("Unexpected fixture turn", { status: 400 });
      }
      requests.push(turn);
      return turn === 2
        ? emptyLengthStop(turn)
        : textReply(turn, turn === 1 ? firstReply : lastReply);
    },
  });
  const evidence: Record<string, unknown> = { requests, refusedRequests };
  const failures: string[] = [];
  const reports: Report[] = [];
  const running = new Set<RpcProcess>();
  const copies: { check: Check; marker: string }[] = [
    {
      check: event(
        "plug-in context (visible)",
        rowsOperation,
        "Oh My Pi plug-in or hook context",
        (row) => custom("conversation-fixture")(row) && row.display === true,
        customBody
      ),
      marker: `${context}-VISIBLE`,
    },
    {
      check: event(
        "plug-in context (hidden)",
        rowsOperation,
        "Oh My Pi plug-in or hook context",
        (row) => custom("conversation-fixture")(row) && row.display === false,
        customBody
      ),
      marker: `${context}-HIDDEN`,
    },
    {
      check: event(
        "hidden Envoy card",
        rowsOperation,
        "Envoy notice",
        (row) =>
          custom("envoy-message")(row) &&
          row.display === false &&
          includes(row, `${context}-ENVOY-HIDDEN`),
        customBody
      ),
      marker: `${context}-ENVOY-HIDDEN`,
    },
    {
      check: event(
        "workspace recreation notice",
        rowsOperation,
        "Legion workspace notice",
        custom("legion-workspace-recreated"),
        customBody
      ),
      marker: `${context}-WORKSPACE-NOTICE`,
    },
    {
      check: event(
        "Dispatch ask reminder",
        rowsOperation,
        "Envoy Dispatch ask reminder",
        custom("dispatch-ask-reminder"),
        customBody
      ),
      marker: `${context}-ASK-REMINDER`,
    },
    {
      check: event(
        "context notes",
        rowsOperation,
        "Oh My Pi context notes",
        custom("experimental_context_notes"),
        (row) => nonempty(fields(row.data).text)
      ),
      marker: `${context}-NOTE`,
    },
  ];
  const cases: Check[] = [
    words("prompt before the stopped turn", stopOperation, "user", prompts[0]),
    words("reply before the stopped turn", stopOperation, "assistant", firstReply),
    words("prompt of the stopped turn", stopOperation, "user", prompts[1]),
    ...copies.map(({ check, marker }) => copied(check, marker)),
    words("prompt that drops the stopped turn", copyOperation, "user", prompts[2]),
    {
      ...words("reply after the copied rows", copyOperation, "assistant", lastReply),
      select: (rows) => answerTo(rows, prompts[2], lastReply),
    },
  ];
  try {
    await writeFile(
      join(agent, "models.yml"),
      `providers:
  anthropic:
    baseUrl: http://127.0.0.1:${server.port}
    api: anthropic-messages
    auth: apiKey
    apiKey: ${apiKey}
    models:
      - {id: ${model}, name: Copied rows fixture, reasoning: false, input: [text], contextWindow: 200000, maxTokens: 8192, cost: {input: 0, output: 0, cacheRead: 0, cacheWrite: 0}}
`,
      { mode: 0o600 }
    );
    const launch = {
      cwd,
      env: {
        HOME: home,
        OMP_PROFILE: "legion",
        OMP_SESSION_STORAGE: "file",
        PATH: "/usr/bin:/bin",
        TMPDIR: tmp,
      },
    };
    const args = [
      omp,
      "--mode",
      "rpc",
      "--no-ui",
      "--model",
      `anthropic/${model}`,
      "--thinking",
      "off",
      "--no-extensions",
      "--no-rules",
      "--no-skills",
      "--no-lsp",
      "--no-title",
      "--no-tools",
      "--cwd",
      cwd,
      "--session-dir",
      sessions,
    ];
    const first = await startRpc(root, "stop", args, launch, signal);
    running.add(first);
    await rpc(first.runtime, { type: "set_auto_compaction", enabled: false }, "response", signal);
    await promptWhenIdle(first.runtime, prompts[0], signal);
    await promptWhenIdle(first.runtime, prompts[1], signal);
    const journal = new Journal(first.runtime.transcript);
    const stopped = await waitFor(
      "the stored empty length stop",
      async () =>
        (await journal.read()).find((row) => {
          const message = fields(row.message);
          return (
            roleOf(row) === "assistant" &&
            message.stopReason === "length" &&
            blocks(message.content).length === 0
          );
        }),
      60000,
      signal
    );
    running.delete(first);
    await stopRpc(first);

    // A named Oh My Pi profile reads Envoy configuration from its agent directory.
    await writeFile(join(agent, "envoy.json"), await readFile(envoyConfig, { signal }), {
      mode: 0o600,
    });
    const second = await startRpc(
      root,
      "resume",
      [
        ...args,
        "--resume",
        first.runtime.transcript,
        "-e",
        plugin,
        "-e",
        join(import.meta.dir, "live-conversation-pi.ts"),
      ],
      launch,
      signal
    );
    running.add(second);
    const session = second.runtime;
    if (session.id !== first.runtime.id || session.transcript !== first.runtime.transcript) {
      throw new Error("Oh My Pi did not resume the session of the stopped turn");
    }
    await view.open(session.id);
    await waitFor(
      "the opening replay of the reply before the stopped turn",
      async () =>
        view.frames.find(
          ({ frame, mode }) =>
            mode === "replay" &&
            frame.kind === "message" &&
            blocks(fields(frame.message).parts).some((part) => part.text === firstReply)
        ),
      60000,
      signal
    );
    await promptWhenIdle(session, `/conversation-context ${context}`, signal);
    await waitFor(
      "the rows saved after the stopped turn",
      async () => {
        const rows = (await journal.read()).filter((row) => row.line > stopped.line);
        return copies.every(({ check }) => check.select?.(rows)) ? true : undefined;
      },
      30000,
      signal
    );
    // The baseline's plugin sends no event, so only the head's view draws the originals.
    if (!baseline) {
      await waitFor(
        "the live view to draw the rows saved after the stopped turn",
        async (budget) => {
          const rows = await view.rows(budget, false, new Set());
          return copies.every(({ marker }) => rows.some((row) => row.event.body?.includes(marker)))
            ? true
            : undefined;
        },
        60000,
        signal
      );
    }
    // The branch the copies start replaces the conversation the view holds: the frames of the
    // originals it drew belong to the conversation it leaves, so the live observation reads only
    // the frames sent from here on, and the thread itself for any original still drawn. Between
    // the prompt and the live observation's settling the watch reads the thread at each change,
    // so a copy drawn beside its original before the view settles still shows.
    view.clearCapture();
    await view.watchRows(copies.map(({ marker }) => marker));
    await promptWhenIdle(session, prompts[2], signal);

    const rows = await journal.read();
    const byId = new Map(rows.map((row) => [text(row.id), row]));
    const reply = answerTo(rows, prompts[2], lastReply);
    // The new branch: each entry from the reply after the copies back to the root.
    const branch = new Set<string>();
    for (
      let id = text(reply?.id);
      id !== "" && !branch.has(id);
      id = text(byId.get(id)?.parentId)
    ) {
      branch.add(id);
    }
    const line = (row: TranscriptRow | undefined) =>
      row && {
        line: row.line,
        id: text(row.id),
        parentId: row.parentId,
        type: text(row.type),
        kind: text(row.customType) || text(fields(row.message).role),
        onBranch: branch.has(text(row.id)),
      };
    evidence.droppedTurn = { ...line(stopped), stopReason: fields(stopped.message).stopReason };
    evidence.copies = rows
      .filter((row) => typeof row.copyOf === "string")
      .map((row) => ({
        ...line(row),
        copyOf: row.copyOf,
        originalLine: byId.get(text(row.copyOf))?.line,
      }));
    evidence.cases = copies.map(({ check }) => {
      const original = check.select?.(rows);
      const copy = rows.find((row) => original !== undefined && row.copyOf === text(original.id));
      if (!original || !copy || branch.has(text(original.id)) || !branch.has(text(copy.id))) {
        failures.push(`${check.kind}: no copy on the new branch in place of its original`);
      }
      return { kind: check.kind, original: line(original), copy: line(copy) };
    });
    if (branch.has(text(stopped.id)) || !branch.has(text(stopped.parentId))) {
      failures.push("the new branch does not leave the stopped turn out after its prompt");
    }
    if (JSON.stringify(requests) !== "[1,2,3]") {
      failures.push(`the fixture model answered prompts ${JSON.stringify(requests)}, not 1, 2, 3`);
    }

    reports.push(
      ...(await checkPhase({
        baseline,
        cases,
        journal,
        // `main`'s plugin sends the new branch only in the replay the page asks for once the
        // conversation is replaced; the head's live observation reads its live frames alone.
        liveReplay: baseline,
        mode: "frame",
        phase: livePhase,
        scope: (all) => all,
        view,
      }))
    );
    const watch = view.endRowWatch();
    evidence.watch = watch;
    // Only the head's plugin sends these rows, so only its watch must have read each of them.
    failures.push(
      ...rowWatchProblems(
        watch ?? { markers: [], changes: 0, seen: {}, doubled: [] },
        baseline ? [] : copies.map(({ marker }) => marker)
      )
    );

    // One card more than the replay keeps messages, so the session's ring holds none of the rows.
    const cards = AGENT_STREAM_LIMITS.historyMessages + 1;
    await promptWhenIdle(session, `/conversation-history-cards ${cards} ${padMarker}`, signal);
    const pad = (row: TranscriptRow) =>
      custom("envoy-message")(row) &&
      row.display === true &&
      text(row.content).startsWith(`${padMarker}-`);
    const padded = await waitFor(
      "the session's padding cards",
      async () => {
        const all = await journal.read();
        return all.filter(pad).length >= cards ? all : undefined;
      },
      60000,
      signal
    );
    const written = padded.filter(pad);
    const firstCard = written[0]?.line ?? 0;
    const padding = {
      rows: written.length,
      characters: written.reduce((sum, row) => sum + text(row.content).length, 0),
      modelCalls: padded.filter((row) => row.line > firstCard && roleOf(row) === "assistant")
        .length,
    };
    if (padding.modelCalls > 0 || requests.length !== 3) {
      failures.push("a padding card started a turn");
    }
    await view.open(session.id);
    const earlier = await checkPhase({
      baseline,
      cases,
      journal,
      mode: "replay",
      pages: earlierPresses,
      phase: earlierPhase,
      scope: (all) => all,
      view,
    });
    for (const report of earlier) {
      if (report.kind === "earlier turns") report.padding = padding;
    }
    reports.push(...earlier);
  } catch (error) {
    signal.throwIfAborted();
    failures.push(failureStatus(error));
  } finally {
    for (const process of running) await stopRpc(process);
    await server.stop(true);
    // Keep the journals and logs, but not the copy of the stack's agent token.
    await rm(home, { recursive: true, force: true });
  }
  return [
    {
      baseline: "shown",
      evidence,
      failures,
      kind: "copied rows",
      operation: copyOperation,
      phase: livePhase,
      ...(failures.length === 0 && { verdict: "shown" as const }),
    },
    ...reports,
  ];
}
