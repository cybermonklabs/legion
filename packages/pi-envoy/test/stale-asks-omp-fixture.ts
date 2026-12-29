import { afterEach, expect } from "bun:test";
import { link, readdir, readFile, rm, writeFile } from "node:fs/promises";
import * as path from "node:path";
import {
  type Block,
  type Cleanup,
  deliveryFor,
  isSelfCheck,
  isSummarization,
  messageStream,
  newestMessage,
  ompRoot,
  ownMessages,
  type Request,
  type Rpc,
  resumeId,
  serveStandin,
  spawnRpc,
  transcriptRecordsIn,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled } from "@legion/test-fixtures/wait";

const omp = process.env.LEGION_TEST_OMP;
export const onActions = process.env.GITHUB_ACTIONS === "true";
export const skipped = omp === undefined && !onActions;
export const binary = (): string => {
  if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
  return omp;
};

export const DISPATCH_TOKEN = fixtureSecret("dsp");

export const HOUR = 3_600;
export const T = "2026-12-01T12:00:00.000Z";
const T_MS = Date.parse(T);
export const OPENED_MS = T_MS - 25 * HOUR * 1000;
export const ASK_ID = "00000000-0000-4000-8000-0000000000a1";
export const QUESTION = "Which window should the deploy use?";

export const REMINDER_HEAD =
  "Before you end this turn, check the old asks you have open in Dispatch.";
const STAMP_ENTRY = "envoy-stale-asks-prompted";

export function at(seconds: number): string {
  return new Date(T_MS + seconds * 1000).toISOString();
}

function openAsks(session: string, asOf: string | undefined): Record<string, unknown> {
  const asks =
    asOf === undefined
      ? []
      : [
          {
            id: ASK_ID,
            ref: `/issues/ACME-1/asks/${ASK_ID}`,
            question: QUESTION,
            kind: "question",
            urgency: "med",
            created_at: new Date(OPENED_MS).toISOString(),
            age_seconds: Math.floor((Date.parse(asOf) - OPENED_MS) / 1000),
            priority: null,
            priority_from: null,
            resolved_priority: null,
            owner: { issue: { key: "ACME-1", title: "The deploy", assignee: null } },
            human_replied: false,
            last_reply: null,
            waiting_on: "human",
            waiting_on_person: "person@example.org",
          },
        ];
  return {
    session_id: session,
    as_of: asOf ?? T,
    opened_since: false,
    count: asks.length,
    waiting_on_human: asks.length,
    waiting_on_agent: 0,
    asks,
  };
}

interface Read {
  readonly index: number;
  readonly step: number;
  readonly session: string;
  readonly kind: "arming" | "stop" | "self-check";
  aborted: boolean;
}

export interface Turn {
  readonly index: number;
  readonly step: number;
  readonly request: Request;
}

type StopAnswer = "snapshot" | "unavailable" | "hold";

export function createStaleAskFixture() {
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
  return {
    cleanup,
    staleSession: (ompBinary: string, options?: Parameters<typeof staleSession>[2]) =>
      staleSession(cleanup, ompBinary, options),
    standIn: (workspace: string, options: Parameters<typeof standIn>[2]) =>
      standIn(cleanup, workspace, options),
  };
}

function standIn(
  cleanup: Cleanup,
  workspace: string,
  options: {
    readonly arm?: boolean;
    readonly reply?: (step: number, turn: number) => readonly Block[] | undefined;
  }
) {
  const reads: Read[] = [];
  const turns: Turn[] = [];
  const selfChecks: Request[] = [];
  const state = {
    step: 0,
    turnsInStep: 0,
    asOf: undefined as string | undefined,
    stopAnswer: "snapshot" as StopAnswer,
    owner: undefined as string | undefined,
  };
  let held = Promise.withResolvers<Read>();
  let letGo = Promise.withResolvers<void>();
  cleanup.push(async () => letGo.resolve());
  let answered = 0;
  const answer: Parameters<typeof serveStandin>[1] = async (url, body, request) => {
    const index = requests.length - 1;
    if (url.pathname === "/anthropic/v1/messages") {
      answered += 1;
      const record: Request = { path: url.pathname, body };
      let blocks: readonly Block[];
      if (isSelfCheck(record)) {
        selfChecks.push(record);
        blocks = [{ type: "text", text: "PROCEEDING" }];
      } else if (isSummarization(record) || !(Array.isArray(body.tools) && body.tools.length > 0)) {
        blocks = [{ type: "text", text: "Label." }];
      } else {
        turns.push({ index, step: state.step, request: record });
        blocks = options.reply?.(state.step, state.turnsInStep) ?? [
          { type: "text", text: `Answer ${answered}.` },
        ];
        state.turnsInStep += 1;
      }
      return new Response(messageStream(blocks, `msg_${answered}`), {
        headers: { "content-type": "text/event-stream" },
      });
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === "/api/v1/asks/open") {
      const session = url.searchParams.get("author_session") ?? "";
      const read: Read = {
        index,
        step: state.step,
        session,
        kind: url.searchParams.has("since")
          ? "self-check"
          : state.turnsInStep === 0
            ? "arming"
            : "stop",
        aborted: false,
      };
      reads.push(read);
      const snapshot = () =>
        Response.json(
          openAsks(
            session,
            state.owner === undefined || state.owner === session ? state.asOf : undefined
          )
        );
      if (read.kind === "arming" && options.arm !== true) {
        return new Response("unavailable", { status: 503 });
      }
      if (read.kind !== "stop" || state.stopAnswer === "snapshot") return snapshot();
      if (state.stopAnswer === "unavailable") return new Response("unavailable", { status: 503 });
      held.resolve(read);
      const over = Promise.withResolvers<void>();
      request.signal.addEventListener("abort", () => {
        read.aborted = true;
        over.resolve();
      });
      void letGo.promise.then(over.resolve);
      await over.promise;
      return snapshot();
    }
    if (/^\/api\/v1\/agents\/[^/]+\/answers$/.test(url.pathname)) {
      return Response.json(
        {
          code: "NOT_FOUND",
          error: `no route for GET ${url.pathname}`,
          hint: "GET /api/v1 lists every route",
        },
        { status: 404 }
      );
    }
    const id = typeof body.session_id === "string" ? body.session_id : "";
    return Response.json({
      session_id: id,
      machine_id: "stale-asks-machine",
      dir: workspace,
      topics: [],
      ...deliveryFor(url.pathname, body, id),
    });
  };
  const { requests, base } = serveStandin(cleanup, answer, { idleTimeout: 0 });
  return {
    base,
    state,
    reads,
    turns,
    selfChecks,
    held: () => held.promise,
    releaseHold: () => {
      letGo.resolve();
      letGo = Promise.withResolvers<void>();
      held = Promise.withResolvers<Read>();
    },
  };
}

export async function stamps(
  sessions: string
): Promise<{ readonly file: string; readonly data: unknown }[]> {
  const files = (await readdir(sessions, { recursive: true }))
    .filter((file) => file.endsWith(".jsonl"))
    .sort();
  const found: { readonly file: string; readonly data: unknown }[] = [];
  for (const file of files) {
    const entries = (await readFile(path.join(sessions, file), "utf8"))
      .split("\n")
      .filter(Boolean)
      .map((line) => JSON.parse(line) as unknown);
    for (const { data } of transcriptRecordsIn(entries, STAMP_ENTRY)) found.push({ file, data });
  }
  return found;
}

export function conversationOf(request: Request): string {
  return JSON.stringify(ownMessages(request.body));
}

async function staleSession(
  cleanup: Cleanup,
  ompBinary: string,
  options: {
    readonly arm?: boolean;
    readonly reply?: (step: number, turn: number) => readonly Block[] | undefined;
    readonly extension?: string;
    readonly twoCopies?: boolean;
    /** What the extension reads as the host's `sessionReducerReads`, in place of the host's own. */
    readonly sessionReducerReads?: 1 | "absent";
    readonly env?: Readonly<Record<string, string>>;
  } = {}
) {
  const { home, workspace, sessions, root } = await ompRoot(ompBinary, "stale-asks-omp-", cleanup);
  const stand = standIn(cleanup, workspace, options);
  await writeStandinProfile(home, stand.base);
  const extensionDir = path.join(import.meta.dir, "..", "extensions");
  const envoy = path.join(extensionDir, "envoy.ts");
  const extensions = [envoy];
  if (options.sessionReducerReads !== undefined) {
    const reads = options.sessionReducerReads === "absent" ? undefined : 1;
    const file = path.join(extensionDir, `.envoy-reads-${process.pid}-${Date.now()}.ts`);
    cleanup.push(() => rm(file, { force: true }));
    await writeFile(
      file,
      `import envoy from "./envoy.ts";
export default (pi) =>
  envoy(
    new Proxy(pi, {
      get: (host, name) => (name === "sessionReducerReads" ? ${reads} : Reflect.get(host, name, host)),
    })
  );
`
    );
    extensions.splice(0, 1, file);
  }
  if (options.twoCopies === true) {
    const copy = path.join(extensionDir, `.envoy-copy-${process.pid}-${Date.now()}.ts`);
    await link(envoy, copy);
    cleanup.push(() => rm(copy, { force: true }));
    extensions.push(copy);
  }
  if (options.extension !== undefined) {
    const file = path.join(root, "beside.ts");
    await writeFile(file, options.extension);
    extensions.push(file);
  }
  const extensionErrors: object[] = [];
  let runEnded = Promise.withResolvers<void>();
  const responses = new Map<string, PromiseWithResolvers<Record<string, unknown>>>();
  let commands = 0;
  const start = (args: readonly string[]): Rpc =>
    spawnRpc(
      ompBinary,
      {
        extensions,
        home,
        workspace,
        sessions,
        env: { ENVOY_URL: stand.base, DISPATCH_URL: stand.base, DISPATCH_TOKEN, ...options.env },
        args,
        onFrame: (frame) => {
          if (
            "type" in frame &&
            frame.type === "agent_end" &&
            !("isTerminal" in frame && frame.isTerminal === false) &&
            stand.state.turnsInStep > 0
          ) {
            runEnded.resolve();
          }
          if ("type" in frame && frame.type === "response" && "id" in frame) {
            responses.get(String(frame.id))?.resolve(frame as Record<string, unknown>);
          }
          if ("type" in frame && frame.type === "extension_error") extensionErrors.push(frame);
        },
      },
      cleanup
    );
  let rpc = start([]);
  const sendPrompt = (message: string): void => {
    stand.state.step += 1;
    stand.state.turnsInStep = 0;
    runEnded = Promise.withResolvers<void>();
    rpc.send({ type: "prompt", message });
  };
  const prompt = (message: string): Promise<void> => {
    sendPrompt(message);
    return settled(
      `the run of "${message}" to settle`,
      Promise.race([runEnded.promise, rpc.closed])
    );
  };
  return {
    ...stand,
    extensionErrors,
    sessions,
    sendPrompt,
    prompt,
    command: async (command: Record<string, unknown>): Promise<Record<string, unknown>> => {
      commands += 1;
      const id = `stale-asks-${commands}`;
      const response = Promise.withResolvers<Record<string, unknown>>();
      responses.set(id, response);
      rpc.send({ ...command, id });
      const frame = await settled(
        `omp to answer ${String(command.type)}`,
        Promise.race([response.promise, rpc.closed])
      );
      if (frame.success !== true) {
        throw new Error(`omp refused ${String(command.type)}: ${JSON.stringify(frame)}`);
      }
      return (frame.data ?? {}) as Record<string, unknown>;
    },
    restart: async () => {
      await rpc.end();
      rpc = start(["--resume", await resumeId(sessions)]);
    },
    end: () => rpc.end(),
    stepOf: (step: number) => {
      const turns = stand.turns.filter((turn) => turn.step === step);
      const reads = stand.reads.filter((read) => read.step === step && read.kind !== "self-check");
      const first = turns[0]?.index ?? Number.POSITIVE_INFINITY;
      const last = turns.at(-1)?.index ?? Number.NEGATIVE_INFINITY;
      return {
        turns,
        before: reads.filter((read) => read.index < first),
        between: reads.filter((read) => read.index > first && read.index < last),
        after: reads.filter((read) => read.index > last),
      };
    },
  };
}

export function isReminder(turn: Turn): boolean {
  return newestMessage(turn.request.body).includes(REMINDER_HEAD);
}

export function reminderOf(turns: readonly Turn[]): string {
  expect(turns.map(isReminder)).toEqual([false, true]);
  return newestMessage((turns[1] as Turn).request.body);
}
