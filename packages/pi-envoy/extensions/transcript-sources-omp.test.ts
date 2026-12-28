import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { rm } from "node:fs/promises";
import * as path from "node:path";
import { AGENT_STREAM_HISTORY_PROBE, type TranscriptSources } from "@legion/contracts";
import {
  type Cleanup,
  deleteRelayCapturingStreams,
  deliveryFor,
  messageStream,
  ompNatsGuard,
  ompRoot,
  serveStandin,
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

interface Session {
  readonly id: string;
  readonly file: string;
}

interface Host {
  session(): Promise<Session>;
  says(statement: TranscriptSources): Promise<void>;
  command(command: Answer): Promise<Answer>;
  prompt(message: string): Promise<void>;
  end(): Promise<void>;
}

async function startHost() {
  const { binary, nats } = setup();
  const { home, sessions, workspace } = await ompRoot(binary, "transcript-sources-omp-", cleanup);
  let turns = 0;
  const { base, requests } = serveStandin(cleanup, (url, body) => {
    if (url.pathname === "/anthropic/v1/messages") {
      turns += 1;
      return new Response(
        messageStream([{ type: "text", text: `Answer ${turns}.` }], `msg_${turns}`),
        { headers: { "content-type": "text/event-stream" } }
      );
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
  await writeStandinProfile(home, base);
  const bus = await connect({ servers: nats });
  cleanup.push(() => bus.close());
  await deleteRelayCapturingStreams(bus);

  const ask = async (id: string, request: Answer): Promise<Answer | undefined> => {
    const subject = `agentstream.${id}.control`;
    const sent = JSON.stringify({ v: 1, ...request });
    const answer = await bus.request(subject, sent, { timeout: 2_000 }).catch(() => undefined);
    return answer?.json<Answer>();
  };

  const open = (...args: string[]): Host => {
    const responses = new Map<string, PromiseWithResolvers<Answer>>();
    const seen = requests.length;
    const rpc = spawnRpc(
      binary,
      {
        args,
        env: { ENVOY_NATS_URL: nats, ENVOY_URL: base },
        extensions: [path.join(import.meta.dir, "envoy.ts")],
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
          requests.slice(seen).flatMap(({ body, path: route }) => {
            const told = route === "/v1/interests/subscribe" && body.session_id === id;
            return told ? [body.transcript_sources as Answer] : [];
          });
        await until(`a registration of ${id} that says ${JSON.stringify(statement)}`, () =>
          Bun.deepEquals(registered().at(-1), statement)
        );
        for (const told of registered()) {
          if (told.kind !== "incomplete") expect(told).toEqual(statement);
        }
        const frames: Answer[] = [];
        const stream = bus.subscribe(`agentstream.${id}.frames`, {
          callback: (_error, message) => void frames.push(message.json<Answer>()),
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
      end: () => rpc.end(),
    };
  };
  return { open };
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
    await host.prompt("What is the second case?");

    await host.command({ type: "fork" });
    const second = await host.session();
    const chain: TranscriptSources = { kind: "sessions", sessions: [fork.id, first.id] };
    await host.says(chain);
    await host.end();

    const restarted = open("--resume", second.id);
    expect((await restarted.session()).id).toBe(second.id);
    await restarted.says(chain);

    await rm(first.file);
    await restarted.command({ type: "switch_session", sessionPath: fork.file });
    expect((await restarted.session()).id).toBe(fork.id);
    await restarted.says({ kind: "incomplete", sessions: [first.id] });
    await restarted.end();
  }
);
