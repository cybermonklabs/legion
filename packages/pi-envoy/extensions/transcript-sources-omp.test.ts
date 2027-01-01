import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { mkdir, rm, writeFile } from "node:fs/promises";
import * as path from "node:path";
import {
  AGENT_STREAM_HISTORY_PROBE,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type TranscriptSources,
} from "@legion/contracts";
import {
  type Block,
  type Cleanup,
  call,
  deleteRelayCapturingStreams,
  deliveryFor,
  type Interactive,
  messageStream,
  ompNatsGuard,
  ompRoot,
  serveStandin,
  spawnInteractive,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { settled, until } from "@legion/test-fixtures/wait";
import { connect } from "@nats-io/transport-node";

const { setup, skip } = ompNatsGuard();
const cleanup: Cleanup = [];

afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
});

type Answer = Readonly<Record<string, unknown>>;

/** The rows of the conversation. Only the other frames, which tell a state, say where the transcript comes from. */
const ROWS: ReadonlySet<unknown> = new Set<AgentStreamFrame["kind"]>([
  "conversation-cleared",
  "message",
  "tool-result",
]);

interface Session {
  readonly id: string;
  readonly file: string;
}

interface Host {
  session(): Promise<Session>;
  says(statement: TranscriptSources): Promise<void>;
  command(command: Answer): Promise<Answer>;
  prompt(message: string): Promise<void>;
  watchSubagents(): Promise<(name: string) => Promise<AgentStreamHistoryPage>>;
  end(): Promise<void>;
}

interface Told {
  readonly session: unknown;
  readonly sources: unknown;
}

async function startHost(
  config: readonly string[] = [],
  reply: (turn: number, request: string) => Block = (turn) => ({
    type: "text",
    text: `Answer ${turn}.`,
  })
) {
  const { binary, nats } = setup();
  const { home, sessions, workspace } = await ompRoot(binary, "transcript-sources-omp-", cleanup);
  let turns = 0;
  const { base, requests } = serveStandin(cleanup, (url, body) => {
    if (url.pathname === "/anthropic/v1/messages") {
      turns += 1;
      return new Response(messageStream([reply(turns, JSON.stringify(body))], `msg_${turns}`), {
        headers: { "content-type": "text/event-stream" },
      });
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    return Response.json({
      session_id: typeof body.session_id === "string" ? body.session_id : "",
      machine_id: "transcript-sources-machine",
      dir: workspace,
      topics: [],
      ...deliveryFor(url.pathname, body, ""),
    });
  });
  await writeStandinProfile(home, base, config);
  const bus = await connect({ servers: nats });
  cleanup.push(() => bus.close());
  await deleteRelayCapturingStreams(bus);

  const ask = async (id: string, request: Answer): Promise<Answer | undefined> => {
    const subject = `agentstream.${id}.control`;
    const sent = JSON.stringify({ v: 1, ...request });
    const answer = await bus.request(subject, sent, { timeout: 2_000 }).catch(() => undefined);
    return answer?.json<Answer>();
  };

  const env = { ENVOY_NATS_URL: nats, ENVOY_URL: base };
  const envoy = path.join(import.meta.dir, "envoy.ts");
  const told = (): Told[] =>
    requests.flatMap(({ body, path: route }) =>
      route === "/v1/interests/subscribe"
        ? [{ session: body.session_id, sources: body.transcript_sources }]
        : []
    );
  const openTerminal = (extension: string, ...args: string[]): Interactive =>
    spawnInteractive(
      binary,
      { args, env, extensions: [envoy, extension], home, sessions, workspace },
      cleanup
    );

  const open = (...args: string[]): Host => {
    const responses = new Map<string, PromiseWithResolvers<Answer>>();
    const seen = told().length;
    const rpc = spawnRpc(
      binary,
      {
        args,
        env,
        extensions: [envoy],
        home,
        onFrame: (frame) => {
          if ("type" in frame && frame.type === "response" && "id" in frame) {
            responses.get(String(frame.id))?.resolve(frame as Answer);
          }
        },
        sessions,
        workspace,
      },
      cleanup
    );
    const command = async (sent: Answer): Promise<Answer> => {
      const id = randomUUID();
      const response = Promise.withResolvers<Answer>();
      responses.set(id, response);
      rpc.send({ ...sent, id });
      const answer = await settled(
        `omp's answer to ${String(sent.type)}`,
        Promise.race([response.promise, rpc.closed])
      );
      if (answer.success !== true) throw new Error(`omp refused: ${JSON.stringify(answer)}`);
      return (answer.data ?? {}) as Answer;
    };
    const state = async () =>
      (await command({ type: "get_state" })) as {
        readonly isSettled: boolean;
        readonly sessionFile: string;
        readonly sessionId: string;
      };
    const session = async (): Promise<Session> => {
      const { sessionFile, sessionId } = await state();
      return { file: sessionFile, id: sessionId };
    };
    return {
      session,
      command,
      async says(statement) {
        const { id } = await session();
        const registered = () =>
          told()
            .slice(seen)
            .flatMap(({ session, sources }) => (session === id ? [sources as Answer] : []));
        await until(`a registration of ${id} that says ${JSON.stringify(statement)}`, () =>
          Bun.deepEquals(registered().at(-1), statement)
        );
        for (const sources of registered()) {
          if (sources.kind !== "incomplete") expect(sources).toEqual(statement);
        }
        const frames: Answer[] = [];
        const stream = bus.subscribe(`agentstream.${id}.frames`, {
          callback: (_error, message) => {
            const frame = message.json<Answer>();
            if (!ROWS.has(frame.kind)) frames.push(frame);
          },
        });
        const replay = await until("the session's replay", () => ask(id, { type: "replay" }));
        const history = await until("the session's history", () =>
          ask(id, { type: "history", before: AGENT_STREAM_HISTORY_PROBE })
        );
        await until("the session's state", () => frames.length > 0);
        stream.unsubscribe();
        expect(replay.transcriptSources).toEqual(statement);
        expect(history.transcriptSources).toEqual(statement);
        expect(new Set(frames.map((frame) => JSON.stringify(frame.transcriptSources)))).toEqual(
          new Set([JSON.stringify(statement)])
        );
      },
      async prompt(message) {
        const before = turns;
        await command({ type: "prompt", message });
        await until("the turn to settle", async () => turns > before && (await state()).isSettled);
      },
      async watchSubagents() {
        const { id } = await session();
        const cursors = new Map<string, string>();
        const stream = bus.subscribe(`agentstream.${id}.frames`, {
          callback: (_error, message) => {
            const frame = message.json<AgentStreamFrame>();
            if (frame.kind !== "subagents") return;
            for (const { id: name, transcriptCursor } of frame.subagents) {
              if (transcriptCursor !== undefined) cursors.set(name, transcriptCursor);
            }
          },
        });
        cleanup.push(async () => stream.unsubscribe());
        await until("the session's replay", () => ask(id, { type: "replay" }));
        return async (name) => {
          const before = await until(`the cursor of ${name}`, () => cursors.get(name));
          return until(`the rows of ${name}`, async () => {
            const page = (await ask(id, { type: "history", before })) as unknown as
              | AgentStreamHistoryPage
              | undefined;
            return page?.frames.length ? page : undefined;
          });
        };
      },
      end: () => rpc.end(),
    };
  };
  const save = async (header: { id: string; parentSession?: unknown }, ...entries: object[]) => {
    const file = path.join(sessions, `2026-12-28T00-00-00-000Z_${header.id}.jsonl`);
    const rows = [
      { type: "session", version: 3, timestamp: AT, cwd: workspace, ...header },
      ...entries,
    ];
    await mkdir(sessions, { recursive: true });
    await writeFile(file, rows.map((row) => `${JSON.stringify(row)}\n`).join(""));
    return file;
  };
  return { open, openTerminal, save, sessions, told };
}

const AT = "2026-12-28T00:00:00.000Z";

function message(role: "assistant" | "user", id: string, parentId: string | null, text: string) {
  const content = [{ type: "text", text }];
  const zero = { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 };
  const spoken =
    role === "user"
      ? { role, content, timestamp: 1 }
      : {
          role,
          content,
          api: "anthropic-messages",
          model: "",
          provider: "anthropic",
          stopReason: "stop",
          timestamp: 2,
          usage: { ...zero, totalTokens: 0, cost: zero },
        };
  return { type: "message", id, parentId, timestamp: AT, message: spoken };
}

test.skipIf(skip)(
  "a session of Oh My Pi names every session that its transcript comes from, in its registration and in each answer",
  async () => {
    const { open } = await startHost();
    const host = open();
    const first = await host.session();
    await host.says({ kind: "none" });
    await host.prompt("What is the first case?");

    await host.command({ type: "fork" });
    const fork = await host.session();
    expect(fork.id).not.toBe(first.id);
    await host.says({ kind: "sessions", sessions: [first.id] });

    await host.command({ type: "fork" });
    const second = await host.session();
    await host.says({ kind: "sessions", sessions: [fork.id, first.id] });

    await host.command({ type: "new_session" });
    expect((await host.session()).id).not.toBe(second.id);
    await host.says({ kind: "none" });
    await host.end();
  }
);

test.skipIf(skip)(
  "a session that Oh My Pi resumes names the whole chain from its files, and cannot tell once a file is gone",
  async () => {
    const { open, save } = await startHost();
    const [root, fork, second] = ["01", "02", "03"].map(
      (n) => `01a2beba-0000-7000-8000-0000000000${n}`
    );
    if (!root || !fork || !second) throw new Error("the chain has three sessions");
    const said = [message("user", "aaaa0001", null, "The first case?")];
    const first = await save({ id: root }, ...said);
    const middle = await save({ id: fork, parentSession: root }, ...said);
    await save({ id: second, parentSession: middle }, ...said);

    const host = open("--resume", second);
    await host.says({ kind: "sessions", sessions: [fork, root] });

    await rm(first);
    await host.command({ type: "switch_session", sessionPath: middle });
    expect((await host.session()).id).toBe(fork);
    await host.says({ kind: "incomplete", sessions: [root] });
    await host.end();
  }
);

test.skipIf(skip)(
  "a session that Oh My Pi imported from another agent cannot tell what it came from, and nor can its branch",
  async () => {
    const { open, save } = await startHost();
    const id = "01a2beba-0000-7000-8000-00000000abcd";
    await save(
      { id },
      message("user", "aaaa0001", null, "A question that a Claude Code session was asked"),
      message("assistant", "aaaa0002", "aaaa0001", "Its answer"),
      message("user", "aaaa0003", "aaaa0002", "A second question"),
      message("assistant", "aaaa0004", "aaaa0003", "A second answer"),
      {
        type: "custom",
        id: "aaaa0005",
        parentId: "aaaa0004",
        timestamp: AT,
        customType: "foreign_session_import",
        data: {
          source: "claude",
          sourceId: "claude-session",
          sourcePath: "/x/claude-session.jsonl",
        },
      }
    );
    const host = open("--resume", id, "--model", "anthropic/claude-sonnet-4-5");
    await host.says({ kind: "incomplete", sessions: ["claude-session"] });

    await host.command({ type: "branch", entryId: "aaaa0003" });
    const branch = await host.session();
    expect(branch.id).not.toBe(id);
    expect(await Bun.file(branch.file).text()).not.toContain("foreign_session_import");
    await host.says({ kind: "incomplete", sessions: [id, "claude-session"] });
    await host.end();
  }
);

test.skipIf(skip)(
  "a session that Oh My Pi opens for an approved plan names the session that made the plan, and cannot tell after a restart",
  async () => {
    const plan = "The plan's own words.";
    const { open, openTerminal, sessions, told } = await startHost(
      ["plan:", "  defaultOnStartup: true"],
      (turn) =>
        turn === 1
          ? call("write", { path: "local://case-plan.md", content: `# The case\n\n${plan}\n` })
          : { type: "text", text: `Answer ${turn}.` }
    );
    const terminal = openTerminal(
      path.join(import.meta.dir, "../test/plan-approver.ts"),
      "Plan the case."
    );
    const opened = () => [...new Set(told().map(({ session }) => session))];
    await until("the session that executes the plan", () => opened().length === 2).catch(
      (error: unknown) => {
        throw new Error(terminal.screen(), { cause: error });
      }
    );
    const [planner, executor] = opened();
    const last = () => told().findLast(({ session }) => session === executor)?.sources;
    await until("the statement that names the session that made the plan", () =>
      Bun.deepEquals(last(), { kind: "sessions", sessions: [planner] })
    );
    expect(told().find(({ session }) => session === planner)?.sources).toEqual({ kind: "none" });
    const [file] = new Bun.Glob(`**/*_${executor}.jsonl`).scanSync({
      absolute: true,
      cwd: sessions,
    });
    if (file === undefined) throw new Error("the session that executes the plan has no file");
    await until("the plan in the new session", async () =>
      (await Bun.file(file).text()).includes(plan)
    );
    expect(await Bun.file(file).text()).not.toContain('"parentSession"');
    let ended: true | { readonly error: unknown } | undefined;
    void terminal.exited.then(
      () => {
        ended = true;
      },
      (error: unknown) => {
        ended = { error };
      }
    );
    await until("the end of the terminal session", () => {
      if (ended !== undefined) {
        if (ended !== true) throw ended.error;
        return true;
      }
      terminal.write("\x04");
      return false;
    });

    const host = open("--resume", String(executor));
    await host.says({ kind: "incomplete", sessions: [] });
    await host.end();
  }
);

test.skipIf(skip)(
  "a session whose header names a parent that is no text is registered by Oh My Pi's plugin, and cannot tell",
  async () => {
    const { open, save } = await startHost();
    const id = "01a2beba-0000-7000-8000-00000000dcba";
    await save({ id, parentSession: 7 }, message("user", "aaaa0001", null, "The first case?"));
    const host = open("--resume", id);
    await host.says({ kind: "incomplete", sessions: [] });
    await host.end();
  }
);

test.skipIf(skip)(
  "a page of a subagent's record says what Oh My Pi copied into it: nothing for a task, and the whole session for one that is consulted",
  async () => {
    const secret = "What only the consulted session was asked.";
    const delegate = "Start the two agents.";
    let consults = false;
    let thirdID = "";
    const { open } = await startHost([], (turn, request) => {
      const last = request.lastIndexOf(delegate);
      if (last === -1 || request.includes('"tool_result"')) {
        return { type: "text", text: `Answer ${turn}.` };
      }
      consults = request.includes("sourceSession");
      return call("task", {
        i: "Starting two agents",
        context: "Each agent has a conversation of its own.",
        tasks: [
          { name: "Worker", task: "Say one word.", solutionSpace: "Any word." },
          ...(consults
            ? [
                {
                  name: "Sage",
                  agent: "seance",
                  sourceSession: thirdID,
                  task: "Say what was asked.",
                },
              ]
            : []),
        ],
      });
    });
    const host = open();
    await host.prompt(secret);
    thirdID = (await host.session()).id;
    await host.command({ type: "new_session" });
    const pageOf = await host.watchSubagents();
    await host.prompt(delegate);
    await host.says({ kind: "none" });
    const { LEGION_TEST_OMP_ROW: release } = process.env;
    const pinned = release === undefined ? "" : await Bun.file(release).text();
    const major = /^github:cybermonklabs\/oh-my-pi@(\d+)\./.exec(pinned)?.[1];
    if (major !== undefined && Number(major) < 19) expect(consults).toBe(true);

    const worker = await pageOf("Worker");
    expect(JSON.stringify(worker.frames)).toContain("Say one word.");
    expect(worker.transcriptSources).toEqual({ kind: "none" });
    if (consults) {
      const sage = await pageOf("Sage");
      expect(JSON.stringify(sage.frames)).toContain(secret);
      expect(sage.transcriptSources).toEqual({ kind: "sessions", sessions: [thirdID] });
    }
    await host.end();
  }
);
