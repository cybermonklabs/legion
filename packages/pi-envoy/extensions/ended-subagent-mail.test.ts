import { describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { createConnection } from "node:net";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { renderInbound } from "@legion/envoy-client/delivery";
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer";
import type { PiApi } from "@legion/pi-shared/pi-types";
import {
  hostAgentRegistryMock,
  type TestAgentRef,
  testAgentRoster,
} from "@legion/pi-shared/test/host-registry";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { decode } from "@toon-format/toon";
import { z } from "zod";
import { type ChildRefusal, LISTENER_LONGEST_WAIT_MS } from "../src/ended-subagent-mail";
import type { EnvoyModule } from "../test/envoy-module";
import type { WorkerTask } from "../test/envoy-session-worker";
import {
  createPi,
  onPassClock,
  type PassClock,
  plainIntervals,
  rowLogSink,
  rowSessionShutdown,
  rowShutdown,
  sessionContext,
  settle,
  topLevelSession,
  useExtensionHarness,
  useListenerRetryDelay,
} from "../test/extension-harness";
import {
  inRow,
  natsState,
  pushNatsStatus,
  response,
  standInFetch,
  TEST_STREAM_ID,
} from "../test/listener-stand-in";
import type { SessionContext } from "../test/stand-in-host";
import { positionsIn } from "../test/stored-records";
import { startWorkerThread } from "../test/worker-thread";

useExtensionHarness();
useListenerRetryDelay(0);
const socketScratch = temporaryDirectories("admit", {
  root: socketRoot("admission test", (root) => socketPathRefusal(join(root, "admit-XXXXXX", "s"))),
});

const PARENT = "ses_parent";
const ADDRESS = "subagent~c2VzX3BhcmVudA~ses_child";
const TOPIC = `notifications.agent.${ADDRESS}`;
const RELAY = `notifications.envoy.deliver.${PARENT}`;
const idleWork = () => ({ turnRunning: false, backgroundJobs: 0, earliestWakeup: null });
const WORKER_CHANNEL = "legion.pi-envoy.envoy-session";
const CLOSE_REQUEST = 3;
const LOST_HISTORY = "the stored state or loaded entries do not retain the required history";
const REVIVAL_LOST =
  'Agent "Scout" was replaced or became terminal while its persisted session was reviving.';

const LISTENER_WINDOW = 1024;
const EDGE_WINDOW = 16;
const LISTENER_RETRY_FIRST_MS = 1_000;

interface Stored {
  readonly seq: number;
  readonly data: string;
  readonly storedAt: string;
  delivered: number;
  state: "waiting" | "sent" | "refused" | "done";
}

function mailListener(window: number) {
  const topics = new Set<string>();
  const stored: Stored[] = [];
  const out = new Map<string, Stored>();
  const events: string[] = [];
  let connected = true;
  let sending = true;
  let inboxes = 0;
  let removal: Promise<void> | undefined;
  const pump = (): void => {
    const relay = natsState.controls.get(RELAY);
    if (!connected || !sending || relay?.active() !== true || !topics.has(TOPIC)) return;
    let taken = stored.filter(({ state }) => state === "sent" || state === "refused").length;
    for (const message of stored) {
      if (taken >= window) return;
      if (message.state !== "waiting") continue;
      taken += 1;
      message.state = "sent";
      message.delivered += 1;
      inboxes += 1;
      const inbox = `_INBOX.mail.${inboxes}`;
      out.set(inbox, message);
      relay.push(message.data, inbox, {
        [RelayHeader.subject]: TOPIC,
        [RelayHeader.streamSeq]: String(message.seq),
        [RelayHeader.streamID]: TEST_STREAM_ID,
        [RelayHeader.delivered]: String(message.delivered),
        [RelayHeader.storedAt]: message.storedAt,
      });
    }
  };
  natsState.onPublish = (inbox) => {
    const message = out.get(inbox);
    const data = natsState.published.at(-1)?.data;
    if (message === undefined || data === undefined) return;
    const reply = new TextDecoder().decode(data);
    if (reply.startsWith("refused:")) events.push(`${reply} ${message.seq}`);
    if (reply !== "done" && reply !== "nak") return;
    out.delete(inbox);
    events.push(`${reply} ${message.seq}`);
    if (reply === "done") {
      message.state = "done";
      setImmediate(pump);
      return;
    }
    message.state = "refused";
    setTimeout(
      () => {
        if (message.state !== "refused") return;
        message.state = "waiting";
        pump();
      },
      Math.min(LISTENER_LONGEST_WAIT_MS, LISTENER_RETRY_FIRST_MS * 2 ** (message.delivered - 1))
    );
  };
  globalThis.fetch = standInFetch(async (input, init) => {
    const path = new URL(input.toString()).pathname;
    const body = JSON.parse(init?.body?.toString() ?? "{}");
    if (!connected) return response({});
    if (path === "/v1/interests/unsubscribe") {
      await removal;
      for (const topic of body.topics) topics.delete(topic);
      if (body.topics.includes(TOPIC)) events.push("released");
      return response({});
    }
    if (path === "/v1/interests/subscribe") {
      for (const topic of body.topics) topics.add(topic);
      setImmediate(pump);
      return response({
        session_id: body.session_id,
        machine_id: "test",
        dir: body.dir,
        topics: body.topics,
        subagent_direct: true,
        delivery: consumerDelivery(body.session_id, { streamID: TEST_STREAM_ID }),
      });
    }
    if (path.startsWith("/v1/interests/")) {
      return response({
        session_id: PARENT,
        machine_id: "test",
        dir: "/tmp",
        topics: [...topics],
      });
    }
    return response({});
  });
  return {
    events,
    stored,
    registered: () => topics.has(TOPIC),
    send: (sender: string, text: string, delivered = 0, changed: object = {}): number => {
      const seq = stored.length + 1;
      const line = text.split("\n")[0] ?? "";
      stored.push({
        seq,
        data: JSON.stringify({
          event_id: `evt-${seq}`,
          source: "agent",
          source_event_id: `source-${seq}`,
          source_session: sender,
          topic: TOPIC,
          dedupe_key: `agent.send.${ADDRESS}.${seq}`,
          issued_at: Date.now(),
          payload_summary: line.length > 160 ? `${line.slice(0, 159)}…` : line,
          payload: text === line && line.length <= 160 ? "" : text,
          trace_id: `trace-${seq}`,
          ...changed,
        }),
        storedAt: new Date().toISOString(),
        delivered,
        state: "waiting",
      });
      pump();
      return seq;
    },
    repeat: (seq: number): void => {
      const message = stored.find((each) => each.seq === seq);
      if (message === undefined) throw new Error(`no stored message ${seq}`);
      message.state = "waiting";
      pump();
    },
    holdRemoval: (): (() => void) => {
      const held = Promise.withResolvers<void>();
      removal = held.promise;
      return held.resolve;
    },
    disconnect: (keepsTopics: boolean): void => {
      connected = false;
      out.clear();
      for (const message of stored) if (message.state === "sent") message.state = "waiting";
      if (!keepsTopics) topics.clear();
    },
    connect: (): void => {
      connected = true;
    },
    breakConnection: (): void => {
      sending = false;
      out.clear();
      for (const message of stored) if (message.state === "sent") message.state = "waiting";
      pushNatsStatus("disconnect");
    },
    mendConnection: (sendsAfterMs: number): void => {
      setTimeout(() => {
        sending = true;
        pump();
      }, sendsAfterMs);
      pushNatsStatus("reconnect");
    },
  };
}

type MailListener = ReturnType<typeof mailListener>;

type SentMessage = {
  readonly content: string;
  readonly customType?: string;
  readonly display?: boolean;
  readonly details?: Readonly<Record<string, unknown>>;
};

const NoticeCard = z.object({
  envoy: z.object({
    notice: z.string(),
    subagent: z.string(),
    detail: z.string().optional(),
    whole: z.string().optional(),
    repeat: z.string().optional(),
    messages: z.array(z.object({ from: z.string(), text: z.string() })),
  }),
});

let processes = 0;

function transcripts() {
  const directory = mkdtempSync(join(tmpdir(), "envoy-ended-subagent-"));
  const file = (name: string): string => {
    const path = join(directory, name);
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, "");
    return path;
  };
  return {
    parent: file(`2026-09-23T00-00-00-000Z_${PARENT}.jsonl`),
    child: file(`2026-09-23T00-00-00-000Z_${PARENT}/Scout.jsonl`),
    other: file("2026-09-23T00-01-00-000Z_ses_other.jsonl"),
    remove: () => rmSync(directory, { recursive: true, force: true }),
  };
}

type Files = ReturnType<typeof transcripts>;

async function startParent(
  clock: PassClock,
  listener: MailListener,
  files: Files,
  prior: readonly unknown[] = [],
  saved = true,
  flush?: () => Promise<void>
) {
  processes += 1;
  const { default: envoyExtension }: EnvoyModule = await import(
    `./envoy.ts?ended-subagent-${processes}`
  );
  const fixture = createPi();
  const written: unknown[] = [];
  const cards: string[] = [];
  const wakes: string[] = [];
  const intervals: (() => void)[] = [];
  const state = {
    revival: undefined as Promise<void> | undefined,
    wake: async (): Promise<void> => {
      throw new Error(LOST_HISTORY);
    },
    refusesCards: false,
    refusesPlaces: false,
    refusesMailRecords: false,
    turn: Promise.resolve(),
  };
  const entries = () => [...prior, ...fixture.entries, ...written];
  const notices = () => cards.map((card) => NoticeCard.parse(decode(card)).envoy);
  const context = {
    ...sessionContext(PARENT),
    sessionManager: {
      ...topLevelSession,
      getSessionId: () => PARENT,
      getSessionFile: () => (saved ? files.parent : undefined),
      getBranch: entries,
      getEntries: entries,
      ...(flush === undefined ? {} : { flushSyncThenConfirm: flush }),
    },
    isIdle: () => true,
    hasPendingMessages: () => false,
    pendingWork: idleWork,
    setInterval: (callback: () => void) => {
      intervals.push(callback);
    },
  } satisfies SessionContext & Record<string, unknown>;
  await envoyExtension({
    ...fixture.pi,
    agents: {
      list: () => testAgentRoster(),
      ensureLive: async (id: string) => {
        if (state.revival !== undefined) return await state.revival;
        if (testAgentRoster().some((ref) => ref.id === id && ref.session !== null)) return;
        wakes.push(id);
        await state.wake();
      },
    },
    appendEntry: (customType: string, data: unknown) => {
      if (
        state.refusesMailRecords &&
        JSON.stringify(data).includes("the parent of the subagent was told")
      ) {
        throw new Error("the completion cannot be saved yet");
      }
      if (state.refusesPlaces && positionsIn([{ type: "custom", customType, data }]).length > 0) {
        throw new Error("the session file takes no entry");
      }
      fixture.pi.appendEntry(customType, data);
    },
    sendMessage: (message: SentMessage) => {
      const { content, customType, display, details } = message;
      const isCard = content.startsWith("envoy:");
      if (isCard && state.refusesCards) throw new Error("the session takes no card");
      void state.turn.then(() =>
        setImmediate(() => {
          written.push({ type: "custom_message", customType, content, display, details });
          if (isCard) {
            cards.push(content);
            listener.events.push("card");
          }
          void fixture.handlers.get("message_end")?.(
            { message: { role: "custom", customType, content, display, details, timestamp: 1 } },
            context
          );
        })
      );
    },
  } as unknown as PiApi);
  const stop = rowSessionShutdown(fixture, context);
  await clock.stepping(
    "the parent's start",
    fixture.handlers.get("session_start")?.({}, context),
    5_000
  );
  const enlistScout = (): TestAgentRef & { status: string } => {
    const scout = {
      id: "Scout",
      kind: "sub" as const,
      parentId: "Main",
      session: { sessionManager: { getSessionId: () => "ses_child" } },
      sessionFile: files.child,
      status: "running",
    };
    testAgentRoster().splice(
      0,
      Number.POSITIVE_INFINITY,
      {
        id: "Main",
        kind: "main",
        session: { sessionManager: { getSessionId: () => PARENT } },
        sessionFile: saved ? files.parent : null,
      },
      scout
    );
    return scout;
  };
  return {
    context,
    fixture,
    state,
    beat: () => {
      for (const callback of [...intervals, ...plainIntervals()]) callback();
    },
    wakes,
    entries,
    cards,
    notices,
    texts: () => notices().flatMap(({ messages }) => messages.map(({ text }) => text)),
    switchTo: (to: SessionContext, reason: string) =>
      clock.stepping(
        "the session switch",
        fixture.handlers.get("session_switch")?.({ reason }, to),
        5_000
      ),
    end: async (how: "killed" | "stopped"): Promise<readonly unknown[]> => {
      const left = entries();
      listener.disconnect(how === "killed");
      await clock.stepping("the parent's end", stop(), 10_000);
      listener.connect();
      return left;
    },
    startThread: async () => {
      const scout = enlistScout();
      const thread = startWorkerThread();
      const kill = rowShutdown(() => thread.stop());
      const ask = (task: WorkerTask) =>
        clock.waitOn(`the worker thread's reply to ${task.kind}`, thread.ask(task));
      const copies = async () =>
        z.array(z.string()).parse(JSON.parse(await ask({ kind: "inbox-copies" })));
      await ask({ kind: "inbox-start", transcript: files.child, sessionID: "ses_child" });
      expect(await ask({ kind: "direct-address" })).toBe(ADDRESS);
      return {
        copies,
        modelEnds: (stopReason: string) => ask({ kind: "model-ends", stopReason }),
        steps: async (ms: number) => {
          for (let moved = 0; moved < ms; moved += 500) {
            await clock.advance(500);
            await copies();
          }
        },
        end: async (how: "parked" | "finished") => {
          const roster = testAgentRoster();
          const status = how === "parked" ? "parked" : "aborted";
          roster.splice(roster.indexOf(scout), 1, { ...scout, session: null, status });
          await ask({ kind: "inbox-close" });
        },
        kill: () => clock.waitOn("the worker thread's end", kill()),
      };
    },
    startWorker: async (writesAfterMs: number) => {
      const scout = enlistScout();
      const linkID = crypto.randomUUID();
      const discovery = new BroadcastChannel(WORKER_CHANNEL);
      const link = new BroadcastChannel(`${WORKER_CHANNEL}.direct.${linkID}`);
      let address: string | undefined;
      let endHeard = false;
      let state: "idle" | "writing" | "written" = "idle";
      let writing: number | undefined;
      link.addEventListener("message", ({ data }: MessageEvent) => {
        if (data.kind === "direct-result" && data.requestID === CLOSE_REQUEST) endHeard = true;
        else if (data.kind === "direct-result") address = data.value;
        if (data.kind !== "direct-deliver") return;
        const answer = (result: { readonly value: string } | { readonly error: string }) =>
          link.postMessage({ kind: "direct-written", requestID: data.requestID, ...result });
        if (state === "written") answer({ value: "" });
        if (state === "writing") {
          answer({ error: "the task subagent is still writing this direct Envoy message" });
        }
        if (state !== "idle") return;
        state = "writing";
        writing = data.requestID;
        setTimeout(() => {
          state = "written";
          answer({ value: "" });
        }, writesAfterMs);
      });
      for (const [index, kind] of ["direct-attach", "direct-address"].entries()) {
        discovery.postMessage({
          kind,
          linkID,
          childID: "ses_child",
          sessionFile: files.child,
          requestID: index + 1,
        });
      }
      await clock.wait("the worker's address", () => address !== undefined);
      return {
        address,
        written: () => state === "written",
        endHeard: () => endHeard,
        close: () => {
          discovery.close();
          link.close();
        },
        vanish: () => {
          const roster = testAgentRoster();
          roster.splice(roster.indexOf(scout), 1, { ...scout, session: null, status: "parked" });
          discovery.close();
          link.close();
        },
        end: (how: "parked" | "finished", childRefusal?: ChildRefusal) => {
          if (childRefusal !== undefined) {
            link.postMessage({
              kind: "direct-written",
              requestID: writing,
              error: "the task subagent refused the message",
              childRefusal,
            });
          }
          const roster = testAgentRoster();
          const status = how === "parked" ? "parked" : "aborted";
          roster.splice(roster.indexOf(scout), 1, { ...scout, session: null, status });
          discovery.postMessage({
            kind: "direct-close",
            linkID,
            childID: "ses_child",
            sessionFile: files.child,
            requestID: CLOSE_REQUEST,
          });
        },
      };
    },
    startChild: async (
      options: {
        readonly write?: () => Promise<void>;
        readonly session?: unknown[];
        readonly save?: () => Promise<void>;
        readonly model?: () => Promise<string>;
      } = {}
    ) => {
      const scout = enlistScout();
      const child = createPi();
      const got: string[] = [];
      const childRows = options.session ?? [];
      const loading = envoyExtension({
        ...child.pi,
        sendMessage: async (message: SentMessage) => {
          got.push(message.content);
          const line = { type: "custom_message", ...message };
          if (options.session !== undefined && options.model === undefined) {
            childRows.push(line);
            return;
          }
          await options.write?.();
          childRows.push(line);
          const { customType, details } = message;
          await reported({ role: "custom", customType, details });
          const answer = reply((await options.model?.()) ?? "stop");
          childRows.push(answer);
          await reported(answer.message);
        },
      } as unknown as PiApi);
      await clock.realWork(loading);
      const childContext = {
        ...sessionContext("ses_child"),
        pendingWork: idleWork,
        sessionManager: {
          ...topLevelSession,
          getSessionId: () => "ses_child",
          getSessionFile: () => files.child,
          getEntries: () => childRows,
          ...(options.save === undefined ? {} : { flushSyncThenConfirm: options.save }),
        },
      };
      const reported = async (message: unknown) => {
        await child.handlers.get("message_end")?.({ message }, childContext);
      };
      const stopChild = rowSessionShutdown(child, childContext);
      await child.handlers.get("session_start")?.({}, childContext);
      return {
        got,
        written: async () => {
          const entry = childRows.findLast(
            (entry): entry is { readonly customType: string; readonly details?: unknown } =>
              typeof entry === "object" &&
              entry !== null &&
              "customType" in entry &&
              entry.customType === "envoy-message"
          );
          if (entry === undefined) throw new Error("the child has no written message");
          await child.handlers.get("message_end")?.({ message: entry }, childContext);
        },
        address: async () => {
          const whoami = child.tools.find((tool) => tool.name === "envoy_whoami");
          const answer = await clock.stepping(
            "the subagent's address",
            whoami?.execute("whoami", {}, undefined, undefined, childContext),
            5_000
          );
          return answer?.details.sessionID;
        },
        end: async (how: "parked" | "finished") => {
          const roster = testAgentRoster();
          const ended = {
            ...scout,
            session: null,
            status: how === "parked" ? "parked" : "aborted",
          };
          roster.splice(roster.indexOf(scout), 1, ended);
          await clock.stepping("the subagent's end", stopChild(), 5_000);
        },
      };
    },
  };
}

function row(body: (clock: PassClock, files: Files) => Promise<void>): () => Promise<unknown> {
  return inRow(async () => {
    const files = transcripts();
    try {
      await onPassClock((clock) => body(clock, files));
    } finally {
      files.remove();
    }
  });
}

async function parkedSubagent(clock: PassClock, listener: MailListener, files: Files) {
  const parent = await startParent(clock, listener, files);
  const child = await parent.startChild();
  expect(await child.address()).toBe(ADDRESS);
  await child.end("parked");
  expect(listener.registered()).toBe(true);
  return parent;
}

async function returningSubagent(
  clock: PassClock,
  listener: MailListener,
  files: Files,
  restarted: boolean
) {
  let parent = await parkedSubagent(clock, listener, files);
  if (restarted) {
    const left = await parent.end("killed");
    testAgentRoster().splice(0);
    parent = await startParent(clock, listener, files, left);
  }
  const revival = Promise.withResolvers<void>();
  parent.state.revival = revival.promise;
  return { parent, revival, back: await parent.startChild() };
}

async function parentWithHeldSave(clock: PassClock, listener: MailListener, files: Files) {
  const held = Promise.withResolvers<void>();
  let isHeld = false;
  let isSaving = false;
  const parent = await startParent(clock, listener, files, [], true, async () => {
    if (!isHeld) return;
    isSaving = true;
    await held.promise;
  });
  return {
    parent,
    holdSave: () => {
      isHeld = true;
    },
    isSaving: () => isSaving,
    endSave: (refusal?: Error) => {
      isHeld = false;
      if (refusal === undefined) held.resolve();
      else held.reject(refusal);
    },
  };
}

async function subagentWithTwoCopies(clock: PassClock, listener: MailListener, files: Files) {
  const parent = await startParent(clock, listener, files);
  const session: unknown[] = [];
  const failing = { session, save: async () => undefined, model: async () => "error" };
  const first = await parent.startChild(failing);
  const children = [first];
  parent.state.wake = async () => {
    children.push(await parent.startChild(failing));
  };
  const copies = () => children.flatMap(({ got }) => got);
  expect(await first.address()).toBe(ADDRESS);
  listener.send("ses_peer", "are you there?");
  await clock.steps(1_000, 500);
  await first.end("parked");
  await clock.steps(5_000, 500);
  expect(copies()).toEqual([
    expect.not.stringContaining(MAY_BE_A_REPEAT),
    expect.stringContaining(MAY_BE_A_REPEAT),
  ]);
  expect(settledSeqs(listener)).toEqual([]);
  expect(parent.cards).toEqual([]);
  return { parent, failing, children, copies };
}

function admission(path: string, command: "close" | "open"): Promise<string> {
  const { promise, resolve, reject } = Promise.withResolvers<string>();
  const socket = createConnection(path, () => socket.write(`${command}\n`));
  let body = "";
  socket.setEncoding("utf8");
  socket.on("data", (chunk) => {
    body += chunk;
  });
  socket.once("end", () => resolve(body));
  socket.once("error", reject);
  return promise;
}

const otherSession = (files: Files): SessionContext => ({
  ...sessionContext("ses_other"),
  sessionManager: {
    ...topLevelSession,
    getSessionId: () => "ses_other",
    getSessionFile: () => files.other,
  },
});

const settledSeqs = (listener: MailListener): number[] =>
  listener.stored.filter(({ state }) => state === "done").map(({ seq }) => seq);

const reply = (stopReason: string) => ({
  type: "message",
  message: { role: "assistant", stopReason, content: [] },
});

test(
  "a step of the test's clock ends only after the real work that began in it",
  inRow(() =>
    onPassClock(async (clock) => {
      const began = clock.now();
      let endedAt: number | undefined;
      setTimeout(async () => {
        await clock.realWork(settle().then(settle));
        endedAt = clock.now();
      }, 1_000);
      await clock.steps(10_000, 500);
      expect(endedAt).toBe(began + 1_000);
    })
  )
);

describe("subagent repeat notes name the message, not its stream place", () => {
  for (const saved of [false, true]) {
    test(
      `a refused child save keeps R10 when its rows ${saved ? "survive" : "are lost"} on restart`,
      row(async (clock, files) => {
        const listener = mailListener(LISTENER_WINDOW);
        const first = await startParent(clock, listener, files);
        const session: unknown[] = [];
        const child = await first.startChild({
          session,
          save: async () => {
            throw new Error("the child store did not answer");
          },
        });
        expect(await child.address()).toBe(ADDRESS);
        listener.send("ses_peer", "send the mail once");
        await clock.steps(1_000, 500);
        expect(child.got).toHaveLength(1);
        const before = await first.end("killed");
        testAgentRoster().splice(0);
        const second = await startParent(clock, listener, files, before);
        const back = await second.startChild({
          session: saved ? session : [],
          model: async () => "stop",
        });
        await clock.steps(35_000, 500);
        expect(back.got).toHaveLength(1);
        expect(back.got[0]).toContain(MAY_BE_A_REPEAT);
        await back.written();
        await clock.steps(1_000, 100);
        expect(second.cards).toEqual([]);
        expect(settledSeqs(listener)).toEqual([1]);
        await back.end("finished");
      })
    );
  }

  test(
    "a child whose failed save parks and wakes again gets R10 in the same parent",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await startParent(clock, listener, files);
      const session: unknown[] = [];
      const child = await parent.startChild({
        session,
        save: async () => {
          throw new Error("the child store did not answer");
        },
      });
      expect(await child.address()).toBe(ADDRESS);
      listener.send("ses_peer", "send the mail once");
      await clock.steppingUntil(
        "the first child to receive the mail before its failed save",
        () => child.got.length === 1,
        5_000,
        100
      );
      expect(child.got[0]).not.toContain(MAY_BE_A_REPEAT);
      session.push(reply("toolUse"));
      let back: Awaited<ReturnType<typeof parent.startChild>> | undefined;
      parent.state.wake = async () => {
        back ??= await parent.startChild();
      };
      await child.end("parked");
      await clock.steps(35_000, 500);
      if (back?.got.length !== 1) {
        throw new Error(
          JSON.stringify({
            reason: "the parked child's repeat did not reach its restarted conversation",
            original: child.got,
            restarted: back?.got,
            wakes: parent.wakes,
            listener: listener.events,
            mail: listener.stored,
            cards: parent.cards,
            roster: testAgentRoster().map(({ id, session }) => ({
              id,
              attached: session !== null,
            })),
          })
        );
      }
      expect(back.got[0]).toContain(MAY_BE_A_REPEAT);
      await back.written();
      await clock.steps(1_000, 100);
      expect(parent.cards).toEqual([]);
      expect(settledSeqs(listener)).toEqual([1]);
      await back.end("finished");
    })
  );
});

describe("mail for a task subagent that has ended", () => {
  test(
    "messages for a subagent that cannot be woken are told to the parent in one notice after 30 s, are answered done only once it stands, and end the address",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await parkedSubagent(clock, listener, files);
      const texts = Array.from({ length: 5 }, (_, index) => `question ${index + 1}`);
      for (const [index, text] of texts.entries()) listener.send(`ses_peer_${index + 1}`, text);

      await clock.steps(29_500, 500);
      expect(parent.cards).toEqual([]);
      expect(settledSeqs(listener)).toEqual([]);
      expect(parent.wakes.length).toBeGreaterThan(texts.length);

      await clock.steps(1_000, 500);
      expect(parent.notices()).toHaveLength(1);
      expect(parent.notices()[0]).toMatchObject({
        subagent: "Scout",
        messages: texts.map((text, index) => ({ from: `ses_peer_${index + 1}`, text })),
      });
      const wakes = parent.wakes.length;

      await clock.steps(120_000, 1_000);
      expect(settledSeqs(listener)).toEqual(texts.map((_, index) => index + 1));
      const stood = listener.events.indexOf("card");
      expect(listener.events.findIndex((event) => event.startsWith("done"))).toBeGreaterThan(stood);
      expect(listener.events.slice(stood).filter((event) => event.startsWith("nak"))).toEqual([]);
      expect(parent.cards).toHaveLength(1);
      expect(parent.wakes).toHaveLength(wakes);
      expect(listener.registered()).toBe(false);
      expect(listener.events.at(-1)).toBe("released");
    })
  );

  test(
    "79 waiting messages make one notice that a working session can read",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await parkedSubagent(clock, listener, files);
      const long = `the long one\n${"every word of it matters. ".repeat(200)}the end`;
      const texts = Array.from({ length: 78 }, (_, index) => `short question ${index + 1}`);
      for (const text of [long, ...texts]) listener.send("ses_peer", text);

      await clock.steps(120_000, 1_000);
      expect(parent.notices()).toHaveLength(1);
      expect(parent.texts().slice(1)).toEqual(texts);
      expect(parent.cards[0]?.length).toBeLessThan(12_000);
      expect(parent.cards[0]).toContain(files.parent);
      expect(parent.texts()[0]).toStartWith("the long one");
      expect(parent.texts()[0]).not.toContain("the end");
      const kept = parent.fixture.entries.filter((entry) =>
        JSON.stringify(entry.data).includes("the end")
      );
      expect(kept).toHaveLength(1);
      expect(parent.notices()[0]?.whole).toContain(kept[0]?.customType ?? "no entry");
      expect(settledSeqs(listener)).toHaveLength(79);
      expect(listener.registered()).toBe(false);
    })
  );

  for (const refusals of [0, 3]) {
    test(
      `79 messages behind a window of 16 make one notice and short lines after it, and the address outlasts the last of them (the first was refused ${refusals} times before)`,
      row(async (clock, files) => {
        const listener = mailListener(EDGE_WINDOW);
        const parent = await parkedSubagent(clock, listener, files);
        const texts = Array.from({ length: 79 }, (_, index) => `question ${index + 1}`);
        const [first = "", ...rest] = texts;
        listener.send("ses_peer", first, refusals);
        await clock.steps(25_000, 1_000);
        for (const text of rest) listener.send("ses_peer", text, 10);

        await clock.steps(240_000, 1_000);
        expect(parent.texts().sort()).toEqual([...texts].sort());
        expect(parent.cards.length).toBeLessThanOrEqual(Math.ceil(79 / EDGE_WINDOW));
        expect(parent.notices().filter(({ detail }) => detail !== undefined)).toHaveLength(1);
        for (const line of parent.cards.slice(1)) expect(line.length).toBeLessThan(1_000);
        expect(settledSeqs(listener)).toHaveLength(79);
        expect(listener.events.at(-1)).toBe("released");
      })
    );
  }

  test(
    "a subagent that wakes within the limit gets its message, and its parent is shown nothing",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await parkedSubagent(clock, listener, files);
      let woken: Awaited<ReturnType<typeof parent.startChild>> | undefined;
      parent.state.wake = async () => {
        if (parent.wakes.length < 4) throw new Error(LOST_HISTORY);
        woken ??= await parent.startChild();
      };
      listener.send("ses_peer", "are you there?");

      await clock.steps(8_000, 500);
      await clock.wait("the woken subagent's message", () => settledSeqs(listener).length === 1);
      expect(woken?.got).toHaveLength(1);
      expect(woken?.got[0]).toContain("are you there?");

      await clock.steps(120_000, 1_000);
      expect(parent.cards).toEqual([]);
      expect(listener.registered()).toBe(true);
    })
  );

  test(
    "a message with no source that names a publisher as its session does not reach the subagent",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await parkedSubagent(clock, listener, files);
      let woken: Awaited<ReturnType<typeof parent.startChild>> | undefined;
      parent.state.wake = async () => {
        woken ??= await parent.startChild();
      };
      listener.send("slack", "no source says who sent this", 0, {
        source: undefined,
      });
      listener.send("ses_peer", "are you there?");

      await clock.steps(8_000, 500);
      await clock.wait("both messages' answers", () => settledSeqs(listener).length === 2);
      expect(woken?.got).toHaveLength(1);
      expect(woken?.got[0]).toContain("are you there?");
      expect(parent.cards).toEqual([]);
    })
  );

  for (const restarted of [false, true]) {
    const parentWas = restarted ? "its parent restarted" : "its parent ran on";

    test(
      `messages for a subagent that is attached before its revival ends are written once each, in order, when it ends (${parentWas})`,
      row(async (clock, files) => {
        const listener = mailListener(LISTENER_WINDOW);
        const { parent, revival, back } = await returningSubagent(
          clock,
          listener,
          files,
          restarted
        );
        const texts = ["question 1", "question 2", "question 3"];
        for (const text of texts) listener.send("ses_peer", text);
        await clock.steps(20_000, 500);
        expect(back.got).toEqual([]);
        expect(settledSeqs(listener)).toEqual([]);

        parent.state.revival = undefined;
        revival.resolve();
        await clock.steps(120_000, 1_000);
        expect(back.got).toEqual(texts.map((text) => expect.stringContaining(text)));
        expect(settledSeqs(listener)).toEqual([1, 2, 3]);
        expect(parent.wakes).toEqual([]);
        expect(parent.cards).toEqual([]);
        expect(listener.registered()).toBe(true);
      })
    );

    test(
      `a message for a subagent whose revival fails after it attached is not written to it, and is answered done only once the parent has it (${parentWas})`,
      row(async (clock, files) => {
        const listener = mailListener(LISTENER_WINDOW);
        const { parent, revival, back } = await returningSubagent(
          clock,
          listener,
          files,
          restarted
        );
        listener.send("ses_peer", "are you there?");
        await clock.steps(5_000, 500);
        expect(back.got).toEqual([]);

        // Oh My Pi closes the session of a failed revival before it answers.
        await back.end("parked");
        parent.state.revival = undefined;
        revival.reject(new Error(REVIVAL_LOST));
        await clock.hold("the refusal", () => listener.events.includes("nak 1"));
        expect(back.got).toEqual([]);
        expect(settledSeqs(listener)).toEqual([]);

        await clock.steps(180_000, 1_000);
        expect(back.got).toEqual([]);
        expect(parent.texts()).toEqual(["are you there?"]);
        expect(settledSeqs(listener)).toEqual([1]);
        expect(listener.events.indexOf("done 1")).toBeGreaterThan(listener.events.indexOf("card"));
      })
    );
  }

  test(
    "a live subagent at work is written to at once",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await startParent(clock, listener, files);
      const child = await parent.startChild({ write: () => new Promise<void>(() => undefined) });
      expect(await child.address()).toBe(ADDRESS);
      for (const count of [1, 2]) {
        listener.send("ses_peer", `question ${count}`);
        await clock.hold(`message ${count}`, () => child.got.length === count);
      }
      expect(parent.wakes).toEqual([]);
    })
  );

  test(
    "a subagent at work is written to though the host does not name it live",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await startParent(clock, listener, files);
      const child = await parent.startChild();
      expect(await child.address()).toBe(ADDRESS);
      parent.state.revival = Promise.reject(
        new Error('Agent "Scout" is not visible to this session.')
      );
      listener.send("ses_peer", "are you there?");
      await clock.steps(60_000, 1_000);
      expect(child.got).toHaveLength(1);
      expect(settledSeqs(listener)).toEqual([1]);
      expect(parent.cards).toEqual([]);
      expect(listener.registered()).toBe(true);
    })
  );

  test(
    "a parent that keeps no session file wakes its parked subagent for a message",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await startParent(clock, listener, files, [], false);
      const child = await parent.startChild();
      expect(await child.address()).toBe(ADDRESS);
      await child.end("parked");
      let woken: Awaited<ReturnType<typeof parent.startChild>> | undefined;
      parent.state.wake = async () => {
        woken = await parent.startChild();
      };
      listener.send("ses_peer", "are you there?");
      await clock.wait("the woken subagent's message", () => settledSeqs(listener).length === 1);
      expect(woken?.got).toHaveLength(1);
      expect(settledSeqs(listener)).toEqual([1]);
      expect(parent.cards).toEqual([]);
    })
  );

  for (const how of ["parked", "finished"] as const) {
    test(
      `messages that a subagent answered count as taken when it has ${how} before the host reported their entries`,
      row(async (clock, files) => {
        const listener = mailListener(LISTENER_WINDOW);
        const parent = await startParent(clock, listener, files);
        const session: unknown[] = [];
        const child = await parent.startChild({ session });
        expect(await child.address()).toBe(ADDRESS);
        for (const text of ["one", "two", "three"]) listener.send("ses_peer", text);
        await clock.steps(1_000, 500);
        expect(child.got).toHaveLength(3);
        expect(settledSeqs(listener)).toEqual([]);
        session.push(reply("stop"));

        await child.end(how);
        await clock.steps(180_000, 1_000);
        expect(parent.cards).toEqual([]);
        expect(parent.wakes).toEqual([]);
        expect(settledSeqs(listener)).toEqual([1, 2, 3]);
        expect(listener.registered()).toBe(how === "parked");
      })
    );
  }

  for (const saved of [true, false]) {
    test(
      `an answered child message is completed only if its final save is confirmed (${saved})`,
      row(async (clock, files) => {
        const listener = mailListener(LISTENER_WINDOW);
        const parent = await startParent(clock, listener, files);
        const session: unknown[] = [];
        let saves = 0;
        const child = await parent.startChild({
          session,
          save: async () => {
            saves += 1;
            if (!saved) throw new Error("the child store did not save its answer");
          },
        });
        expect(await child.address()).toBe(ADDRESS);
        listener.send("ses_peer", "keep the answer");
        await clock.steps(1_000, 500);
        expect(child.got).toHaveLength(1);
        expect(settledSeqs(listener)).toEqual([]);
        session.push(reply("stop"));

        await child.end("finished");
        await clock.steps(35_000, 500);
        expect(saves).toBe(1);
        expect(settledSeqs(listener)).toEqual([1]);
        expect(parent.texts()).toEqual(saved ? [] : ["keep the answer"]);
        if (!saved) expect(parent.notices()[0]?.repeat).toBe(MAY_BE_A_REPEAT);
      })
    );
  }

  test(
    "mail behind the messages that a finished subagent answered reaches its parent",
    row(async (clock, files) => {
      const listener = mailListener(EDGE_WINDOW);
      const parent = await startParent(clock, listener, files);
      const session: unknown[] = [];
      const child = await parent.startChild({ session });
      expect(await child.address()).toBe(ADDRESS);
      const texts = Array.from({ length: EDGE_WINDOW + 4 }, (_, index) => `question ${index + 1}`);
      for (const text of texts) listener.send("ses_peer", text);
      await clock.steps(1_000, 500);
      expect(child.got).toHaveLength(EDGE_WINDOW);
      session.push(reply("stop"));

      await child.end("finished");
      await clock.steps(180_000, 1_000);
      expect(parent.texts()).toEqual(texts.slice(EDGE_WINDOW));
      expect(settledSeqs(listener)).toHaveLength(texts.length);
      expect(listener.registered()).toBe(false);
    })
  );

  for (const [left, stopReason, copies] of [
    ["answered", "stop", 0],
    ["did not answer", "aborted", 1],
  ] as const) {
    test(
      `a message that stands in the session of a subagent that ${left} it is written ${copies} more times after a restart`,
      row(async (clock, files) => {
        const listener = mailListener(LISTENER_WINDOW);
        const first = await startParent(clock, listener, files);
        const session: unknown[] = [];
        const child = await first.startChild({ session });
        expect(await child.address()).toBe(ADDRESS);
        listener.send("ses_peer", "are you there?");
        await clock.steps(1_000, 500);
        expect(child.got).toHaveLength(1);
        session.push(reply(stopReason));

        const before = await first.end("killed");
        testAgentRoster().splice(0);
        const second = await startParent(clock, listener, files, before);
        const back = await second.startChild({ session });
        await clock.steps(10_000, 500);
        expect(back.got).toHaveLength(copies);
        if (copies > 0) expect(back.got[0]).toContain(MAY_BE_A_REPEAT);
        session.push(reply("stop"));
        await back.end("parked");
        await clock.steps(180_000, 1_000);
        expect(back.got).toHaveLength(copies);
        expect(settledSeqs(listener)).toEqual([1]);
        expect(second.cards).toEqual([]);
      })
    );
  }

  for (const [line, outcome, sender, stopReason, copies] of [
    ["its answered line", "does not come again", "ses_peer", "stop", []],
    [
      "its line without an answer",
      "comes once as a possible repeat",
      "ses_peer",
      "aborted",
      [expect.stringContaining(MAY_BE_A_REPEAT)],
    ],
    [
      "another sender's line of its stream place",
      "comes as new",
      "ses_first_peer",
      "stop",
      [expect.not.stringContaining(MAY_BE_A_REPEAT)],
    ],
  ] as const) {
    test(
      `a message to a subagent whose conversation holds ${line} from an older release ${outcome}`,
      row(async (clock, files) => {
        const listener = mailListener(LISTENER_WINDOW);
        const seq = listener.send("ses_peer", "are you there?");
        const older = JSON.stringify({
          ...JSON.parse(listener.stored[0]?.data ?? ""),
          source_session: sender,
        });
        const session: unknown[] = [
          {
            type: "custom_message",
            customType: "envoy-message",
            content: renderInbound(older, ADDRESS, TOPIC).content,
            display: true,
            details: { subagentDelivery: `${TEST_STREAM_ID}:${seq}` },
          },
          reply(stopReason),
        ];
        const parent = await startParent(clock, listener, files);
        const child = await parent.startChild({ session });
        expect(await child.address()).toBe(ADDRESS);
        await clock.steps(10_000, 500);
        expect(child.got).toEqual([...copies]);
        session.push(reply("stop"));
        await child.end("parked");
        await clock.steps(180_000, 1_000);
        expect(child.got).toHaveLength(copies.length);
        expect(settledSeqs(listener)).toEqual([seq]);
        expect(parent.cards).toEqual([]);
      })
    );
  }

  test(
    "an answer recovered from a child waits for its store without submitting the message again",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const first = await startParent(clock, listener, files);
      const session: unknown[] = [];
      const child = await first.startChild({ session });
      expect(await child.address()).toBe(ADDRESS);
      listener.send("ses_peer", "save the recovered answer");
      await clock.steps(1_000, 500);
      expect(child.got).toHaveLength(1);
      session.push(reply("stop"));

      const before = await first.end("killed");
      testAgentRoster().splice(0);
      const second = await startParent(clock, listener, files, before);
      let answers = false;
      let saves = 0;
      const back = await second.startChild({
        session,
        save: async () => {
          saves += 1;
          if (!answers) throw new Error("the recovered child's store did not answer");
        },
      });
      await clock.steppingUntil("the recovered child's save refusal", () => saves > 0, 5_000, 100);
      expect(settledSeqs(listener)).toEqual([]);
      expect(back.got).toEqual([]);
      answers = true;
      await clock.steps(2_000, 100);
      expect(settledSeqs(listener)).toEqual([1]);
      expect(back.got).toEqual([]);
      expect(second.cards).toEqual([]);
      await back.end("finished");
    })
  );

  test(
    "another sender's mail at the same restored stream place is not a child's saved answer",
    row(async (clock, files) => {
      const oldListener = mailListener(LISTENER_WINDOW);
      const first = await startParent(clock, oldListener, files);
      const session: unknown[] = [];
      const child = await first.startChild({ session });
      expect(await child.address()).toBe(ADDRESS);
      oldListener.send("ses_first_peer", "the old question", 0, {
        event_id: "same-restored-event",
      });
      await clock.steps(1_000, 100);
      expect(child.got).toHaveLength(1);
      session.push(reply("stop"));
      const before = await first.end("killed");
      await child.end("parked");
      testAgentRoster().splice(0);

      const listener = mailListener(LISTENER_WINDOW);
      const second = await startParent(clock, listener, files, before);
      const back = await second.startChild({ session });
      expect(await back.address()).toBe(ADDRESS);
      listener.send("ses_second_peer", "the new question", 0, { event_id: "same-restored-event" });
      await clock.steps(2_000, 100);
      expect(back.got).toHaveLength(1);
      expect(back.got[0]).toContain("the new question");
      expect(back.got[0]).not.toContain(MAY_BE_A_REPEAT);
      expect(settledSeqs(listener)).toEqual([]);
      session.push(reply("stop"));
      await back.end("finished");
      await clock.steps(35_000, 500);
      expect(settledSeqs(listener)).toEqual([1]);
      expect(second.cards).toEqual([]);
    })
  );

  test(
    "a message that a subagent never answered before it finished is told to the parent",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await startParent(clock, listener, files);
      const session: unknown[] = [];
      const child = await parent.startChild({ session });
      expect(await child.address()).toBe(ADDRESS);
      listener.send("ses_peer", "one last thing");
      await clock.steps(1_000, 500);
      expect(child.got).toHaveLength(1);
      session.push(reply("aborted"));

      await child.end("finished");
      await clock.steps(180_000, 1_000);
      expect(parent.texts()).toEqual(["one last thing"]);
      expect(settledSeqs(listener)).toEqual([1]);
    })
  );

  for (const how of ["parked", "finished"] as const) {
    test(
      `a message whose line a subagent saved as it ${how}, with no answer after it, comes again and says that it may be a repeat`,
      row(async (clock, files) => {
        const listener = mailListener(LISTENER_WINDOW);
        const parent = await startParent(clock, listener, files);
        const session: unknown[] = [];
        const save = async () => undefined;
        const child = await parent.startChild({ session, save });
        expect(await child.address()).toBe(ADDRESS);
        listener.send("ses_peer", "one last thing");
        await clock.steps(1_000, 500);
        expect(child.got).toHaveLength(1);
        const back: string[][] = [];
        parent.state.wake = async () => {
          const { got } = await parent.startChild({ session, save, model: async () => "stop" });
          back.push(got);
        };

        await child.end(how);
        await clock.steps(35_000, 500);
        const again = [expect.stringContaining(MAY_BE_A_REPEAT)];
        expect(back.flat()).toEqual(how === "parked" ? again : []);
        expect(parent.texts()).toEqual(how === "parked" ? [] : ["one last thing"]);
        expect(parent.notices().map(({ repeat }) => repeat)).toEqual(
          how === "parked" ? [] : [MAY_BE_A_REPEAT]
        );
        expect(settledSeqs(listener)).toEqual([1]);
      })
    );

    test(
      `a subagent whose model failed after each of two copies gets no third when it has ${how}, and its parent is told once`,
      row(async (clock, files) => {
        const listener = mailListener(LISTENER_WINDOW);
        const { parent, children, copies } = await subagentWithTwoCopies(clock, listener, files);
        await children.at(-1)?.end(how);
        await clock.steps(180_000, 1_000);
        expect(copies()).toHaveLength(2);
        expect(parent.wakes).toEqual(["Scout"]);
        expect(parent.texts()).toEqual(["are you there?"]);
        expect(parent.notices()[0]?.repeat).toBe(MAY_BE_A_REPEAT);
        expect(settledSeqs(listener)).toEqual([1]);
        expect(listener.registered()).toBe(how === "parked");
      })
    );
  }

  test(
    "a subagent that had two copies before a restart gets no third after it, and its parent is told once",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const { parent, failing } = await subagentWithTwoCopies(clock, listener, files);
      const left = await parent.end("killed");
      testAgentRoster().splice(0);
      const second = await startParent(clock, listener, files, left);
      const back = await second.startChild(failing);
      await clock.steps(180_000, 1_000);
      expect(back.got).toEqual([]);
      expect(second.texts()).toEqual(["are you there?"]);
      expect(second.notices()[0]?.repeat).toBe(MAY_BE_A_REPEAT);
      expect(settledSeqs(listener)).toEqual([1]);
      expect(listener.registered()).toBe(true);
    })
  );

  test(
    "a message that a kill caught between its save and the model's answer comes again and says that it may be a repeat",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const first = await startParent(clock, listener, files);
      const session: unknown[] = [];
      let saves = 0;
      const save = async () => {
        saves += 1;
      };
      const child = await first.startChild({
        session,
        save,
        model: () => Promise.withResolvers<string>().promise,
      });
      expect(await child.address()).toBe(ADDRESS);
      listener.send("ses_peer", "are you there?");
      await clock.hold("the save of the line", () => saves > 0);
      await clock.steps(60_000, 1_000);
      expect(settledSeqs(listener)).toEqual([]);
      expect(first.cards).toEqual([]);

      const left = await first.end("killed");
      testAgentRoster().splice(0);
      const second = await startParent(clock, listener, files, left);
      const back = await second.startChild({ session, save, model: async () => "stop" });
      await clock.steps(35_000, 500);
      expect(back.got).toEqual([expect.stringContaining(MAY_BE_A_REPEAT)]);
      expect(second.cards).toEqual([]);
      expect(settledSeqs(listener)).toEqual([1]);
    })
  );

  test(
    "a message that two kills in a row left with no answer gets no third copy, and the parent is told once",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const session: unknown[] = [];
      const save = async () => undefined;
      const copies: string[] = [];
      let left: readonly unknown[] = [];
      for (const copy of ["first", "second"]) {
        const parent = await startParent(clock, listener, files, left);
        const child = await parent.startChild({
          session,
          save,
          model: () => Promise.withResolvers<string>().promise,
        });
        expect(await child.address()).toBe(ADDRESS);
        if (copy === "first") listener.send("ses_peer", "are you there?");
        await clock.steppingUntil(`the ${copy} copy`, () => child.got.length > 0, 35_000, 500);
        expect(parent.cards).toEqual([]);
        expect(settledSeqs(listener)).toEqual([]);
        copies.push(...child.got);
        left = await parent.end("killed");
        testAgentRoster().splice(0);
      }
      expect(copies).toEqual([
        expect.not.stringContaining(MAY_BE_A_REPEAT),
        expect.stringContaining(MAY_BE_A_REPEAT),
      ]);

      const last = await startParent(clock, listener, files, left);
      const back = await last.startChild({ session, save, model: async () => "stop" });
      await clock.steps(180_000, 1_000);
      expect(back.got).toEqual([]);
      expect(last.texts()).toEqual(["are you there?"]);
      expect(last.notices()[0]?.repeat).toBe(MAY_BE_A_REPEAT);
      expect(settledSeqs(listener)).toEqual([1]);
    })
  );

  test(
    "a delivery that works ends the count, so a later failure has 30 s of its own",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await parkedSubagent(clock, listener, files);
      let woken: Awaited<ReturnType<typeof parent.startChild>> | undefined;
      const wakesOnce = async () => {
        if (parent.wakes.length < 5) throw new Error(LOST_HISTORY);
        woken ??= await parent.startChild();
      };
      parent.state.wake = wakesOnce;
      listener.send("ses_peer", "first");
      await clock.steps(16_000, 500);
      await clock.wait("the woken subagent's message", () => settledSeqs(listener).length === 1);
      expect(woken?.got).toHaveLength(1);

      parent.state.wake = async () => {
        throw new Error(LOST_HISTORY);
      };
      await woken?.end("parked");
      listener.send("ses_peer", "second");
      await clock.steps(25_000, 500);
      expect(parent.cards).toEqual([]);
      await clock.steps(6_000, 500);
      expect(parent.texts()).toEqual(["second"]);
    })
  );

  test(
    "a subagent that is slow to write a message it took is not given up",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await parkedSubagent(clock, listener, files);
      const writing = Promise.withResolvers<void>();
      let woken: Awaited<ReturnType<typeof parent.startChild>> | undefined;
      parent.state.wake = async () => {
        if (parent.wakes.length < 2) throw new Error(LOST_HISTORY);
        woken ??= await parent.startChild({ write: () => writing.promise });
      };
      listener.send("ses_peer", "take your time");

      await clock.steps(2_000, 500);
      await clock.wait("the message the woken subagent took", () => woken?.got.length === 1);
      await clock.steps(50_000, 1_000);
      expect(parent.cards).toEqual([]);
      writing.resolve();
      await clock.steps(120_000, 1_000);
      expect(settledSeqs(listener)).toEqual([1]);
      expect(parent.cards).toEqual([]);
      expect(listener.registered()).toBe(true);
    })
  );

  test(
    "mail that waits when its subagent finishes for good is told before the address goes",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await startParent(clock, listener, files);
      const child = await parent.startChild({ write: () => new Promise<void>(() => undefined) });
      expect(await child.address()).toBe(ADDRESS);
      listener.send("ses_peer", "one last thing");
      await clock.steps(1_000, 500);
      expect(child.got).toHaveLength(1);

      await child.end("finished");
      await clock.steps(5_000, 500);
      expect(parent.texts()).toEqual(["one last thing"]);
      expect(parent.notices()[0]?.subagent).toBe("Scout");
      await clock.steps(120_000, 1_000);
      expect(settledSeqs(listener)).toEqual([1]);
      expect(listener.events.at(-1)).toBe("released");
    })
  );

  test(
    "mail held by a closed admission is told to the parent when its subagent finishes before open",
    row(async (clock, files) => {
      const restore = captureEnvironment(["AGENT_ADMISSION_SOCKET"]);
      const socket = join(socketScratch(), "s");
      process.env.AGENT_ADMISSION_SOCKET = socket;
      try {
        const listener = mailListener(LISTENER_WINDOW);
        const parent = await startParent(clock, listener, files);
        const child = await parent.startChild();
        expect(await child.address()).toBe(ADDRESS);
        expect(await clock.realWork(admission(socket, "close"))).toContain("turn_running");
        listener.send("ses_peer", "one last thing");
        await clock.steps(1_000, 500);
        expect(child.got).toEqual([]);

        await child.end("finished");
        await clock.steps(2_000, 500);
        expect(settledSeqs(listener)).toEqual([]);
        expect(parent.cards).toEqual([]);

        await clock.realWork(admission(socket, "open"));
        await clock.steps(120_000, 1_000);
        expect(parent.texts()).toEqual(["one last thing"]);
        expect(settledSeqs(listener)).toEqual([1]);
        expect(listener.registered()).toBe(false);
      } finally {
        restore();
      }
    })
  );

  const whileClosed = (
    body: (
      clock: PassClock,
      files: Files,
      command: (name: "close" | "open") => Promise<void>
    ) => Promise<void>
  ) =>
    row(async (clock, files) => {
      const restore = captureEnvironment(["AGENT_ADMISSION_SOCKET"]);
      const socket = join(socketScratch(), "s");
      process.env.AGENT_ADMISSION_SOCKET = socket;
      try {
        await body(clock, files, async (command) => {
          await clock.realWork(admission(socket, command));
        });
      } finally {
        restore();
      }
    });

  test(
    "a subagent that ends and comes back while admission is closed keeps its address after open",
    whileClosed(async (clock, files, command) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await startParent(clock, listener, files);
      const child = await parent.startChild();
      expect(await child.address()).toBe(ADDRESS);
      await command("close");
      await child.end("finished");
      await clock.steps(2_000, 500);
      const back = await parent.startChild();
      expect(await back.address()).toBe(ADDRESS);

      await command("open");
      await clock.steps(5_000, 500);
      expect(listener.registered()).toBe(true);
      listener.send("ses_peer", "one last thing");
      await clock.steps(60_000, 1_000);
      expect(back.got).toHaveLength(1);
      expect(parent.cards).toEqual([]);
      expect(settledSeqs(listener)).toEqual([1]);
    })
  );

  test(
    "a worker that is removed without a word while admission is closed loses its address after open",
    whileClosed(async (clock, files, command) => {
      const registry = hostAgentRegistryMock.AgentRegistry;
      const { global } = registry;
      const watchers = new Set<(event: { type: "removed"; ref: TestAgentRef }) => void>();
      const onChange = (watcher: (event: { type: "removed"; ref: TestAgentRef }) => void) => {
        watchers.add(watcher);
        return () => watchers.delete(watcher);
      };
      registry.global = () => ({ ...global(), onChange });
      try {
        const listener = mailListener(LISTENER_WINDOW);
        const parent = await startParent(clock, listener, files);
        const worker = await parent.startWorker(0);
        expect(worker.address).toBe(ADDRESS);
        await command("close");
        worker.vanish();
        const [scout] = testAgentRoster().splice(1);
        if (scout === undefined) throw new Error("the subagent is not on the roster");
        for (const watcher of watchers) watcher({ type: "removed", ref: scout });
        await clock.steps(1_000, 500);
        expect(listener.registered()).toBe(true);

        await command("open");
        await clock.steps(5_000, 500);
        expect(listener.registered()).toBe(false);
      } finally {
        registry.global = global;
      }
    })
  );

  test(
    "an address that the listener refused while admission is closed is not given to the subagent later",
    whileClosed(async (clock, files, command) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await startParent(clock, listener, files);
      await command("close");
      const child = await parent.startChild();
      const answers = globalThis.fetch;
      let refused = 0;
      globalThis.fetch = standInFetch(async (input, init) => {
        const asked = new URL(input.toString()).pathname === "/v1/interests/subscribe";
        if (!asked || !init?.body?.toString().includes(TOPIC)) return await answers(input, init);
        refused += 1;
        return new Response("no", { status: 400 });
      });
      const first = await child.address().catch((error: unknown) => String(error));
      globalThis.fetch = answers;
      expect(refused).toBeGreaterThan(0);
      expect(first).not.toBe(ADDRESS);
      expect(listener.registered()).toBe(false);

      expect(await child.address()).not.toBe(ADDRESS);
      expect(listener.registered()).toBe(false);
    })
  );

  test(
    "a parent killed between the saved notice and its done tells only new mail after the restart",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const first = await parkedSubagent(clock, listener, files);
      first.state.refusesMailRecords = true;
      listener.send("ses_peer", "did this reach anyone?");
      await clock.steps(31_000, 500);
      expect(first.texts()).toEqual(["did this reach anyone?"]);
      expect(settledSeqs(listener)).toEqual([]);

      const left = await first.end("killed");
      testAgentRoster().splice(0);
      const second = await startParent(clock, listener, files, left);
      listener.send("ses_other", "a later question", 0, { event_id: "evt-1" });
      await clock.steps(35_000, 500);
      expect(second.texts()).toEqual(["a later question"]);
      expect(settledSeqs(listener)).toEqual([1, 2]);
      listener.send("ses_third", "a third sender's question", 0, { event_id: "evt-1" });
      await clock.steps(180_000, 1_000);
      expect(second.texts()).toEqual(["a later question", "a third sender's question"]);
      expect(settledSeqs(listener)).toEqual([1, 2, 3]);
      expect(listener.registered()).toBe(false);
    })
  );

  for (const how of ["killed", "stopped"] as const) {
    test(
      `a parent ${how} before the notice tells the message after its restart by the address, and not one the subagent had`,
      row(async (clock, files) => {
        const listener = mailListener(LISTENER_WINDOW);
        const first = await startParent(clock, listener, files);
        const child = await first.startChild();
        expect(await child.address()).toBe(ADDRESS);
        const had = listener.send("ses_peer", "the subagent had this");
        await clock.steps(1_000, 500);
        expect(child.got).toHaveLength(1);
        expect(settledSeqs(listener)).toEqual([had]);
        await child.end("parked");
        listener.send("ses_peer", "nobody had this");
        await clock.steps(10_000, 500);
        expect(first.cards).toEqual([]);

        const left = await first.end(how);
        testAgentRoster().splice(0);
        const second = await startParent(clock, listener, files, left);
        listener.repeat(had);
        await clock.steps(180_000, 1_000);
        expect(second.texts()).toEqual(["nobody had this"]);
        expect(second.notices()[0]?.subagent).toBe(ADDRESS);
        expect(settledSeqs(listener)).toHaveLength(2);
        expect(listener.registered()).toBe(false);
      })
    );
  }

  test(
    "messages refused at different times before a restart make one notice after it",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const first = await parkedSubagent(clock, listener, files);
      listener.send("ses_peer", "one");
      await clock.steps(5_000, 500);
      listener.send("ses_peer", "two");
      await clock.steps(4_000, 500);
      listener.send("ses_peer", "three", 4);
      await clock.steps(1_000, 500);
      expect(first.cards).toEqual([]);

      const left = await first.end("killed");
      testAgentRoster().splice(0);
      const second = await startParent(clock, listener, files, left);
      await clock.steps(180_000, 1_000);
      expect(second.cards).toHaveLength(1);
      expect(second.texts().sort()).toEqual(["one", "three", "two"]);
      expect(settledSeqs(listener)).toEqual([1, 2, 3]);
      expect(listener.registered()).toBe(false);
    })
  );

  test(
    "an address with no mail is given up after a restart without a word",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const first = await parkedSubagent(clock, listener, files);
      const left = await first.end("killed");
      testAgentRoster().splice(0);
      const second = await startParent(clock, listener, files, left);
      await clock.steps(180_000, 1_000);
      expect(second.cards).toEqual([]);
      expect(listener.registered()).toBe(false);
    })
  );

  test(
    "a message that arrives after the notice, or while the address is being taken back, reaches the parent in a short line",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await parkedSubagent(clock, listener, files);
      listener.send("ses_peer", "first");
      await clock.steps(62_000, 500);
      expect(parent.texts()).toEqual(["first"]);

      listener.send("ses_peer", "second");
      await clock.steps(3_000, 500);
      expect(parent.texts()).toEqual(["first", "second"]);
      expect(parent.notices()[1]?.subagent).toBe("Scout");
      expect(parent.notices()[1]?.detail).toBeUndefined();

      const release = listener.holdRemoval();
      await clock.steps(80_000, 1_000);
      expect(listener.registered()).toBe(true);
      listener.send("ses_peer", "third");
      await clock.steps(3_000, 500);
      expect(parent.texts()).toEqual(["first", "second", "third"]);
      expect(parent.notices()[2]?.detail).toBeUndefined();
      release();
      await clock.steps(1_000, 500);
      expect(settledSeqs(listener)).toEqual([1, 2, 3]);
      expect(listener.registered()).toBe(false);
    })
  );

  test(
    "a subagent that comes back after the notice gets its next message itself",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await parkedSubagent(clock, listener, files);
      listener.send("ses_peer", "first");
      await clock.steps(32_000, 500);
      expect(parent.texts()).toEqual(["first"]);

      const back = await parent.startChild();
      listener.send("ses_peer", "second");
      await clock.steps(120_000, 1_000);
      expect(back.got).toHaveLength(1);
      expect(back.got[0]).toContain("second");
      expect(parent.texts()).toEqual(["first"]);
      expect(listener.registered()).toBe(true);
    })
  );

  test(
    "a subagent that comes back within the limit with no mail in between keeps its address and gets its message",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await parkedSubagent(clock, listener, files);
      listener.send("ses_peer", "are you there?");
      await clock.steps(20_000, 500);
      expect(parent.wakes).toHaveLength(5);

      const back = await parent.startChild();
      await clock.steps(180_000, 1_000);
      expect(parent.cards).toEqual([]);
      expect(back.got).toHaveLength(1);
      expect(back.got[0]).toContain("are you there?");
      expect(settledSeqs(listener)).toEqual([1]);
      expect(listener.registered()).toBe(true);
    })
  );

  test(
    "a subagent that comes back after a restart of its parent keeps its address, and is woken there once it parks",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const first = await parkedSubagent(clock, listener, files);
      const left = await first.end("killed");
      testAgentRoster().splice(0);
      const second = await startParent(clock, listener, files, left);

      const back = await second.startChild();
      await clock.steps(180_000, 1_000);
      expect(listener.registered()).toBe(true);
      listener.send("ses_peer", "are you there?");
      await clock.steps(1_000, 500);
      expect(back.got).toHaveLength(1);

      await back.end("parked");
      let woken: Awaited<ReturnType<typeof second.startChild>> | undefined;
      second.state.wake = async () => {
        woken ??= await second.startChild();
      };
      listener.send("ses_peer", "and now?");
      await clock.steps(1_000, 500);
      await clock.wait("the woken subagent's message", () => settledSeqs(listener).length === 2);
      await clock.steps(180_000, 1_000);
      expect(second.wakes).toEqual(["Scout"]);
      expect(woken?.got).toHaveLength(1);
      expect(second.cards).toEqual([]);
      expect(settledSeqs(listener)).toEqual([1, 2]);
      expect(listener.registered()).toBe(true);
    })
  );

  test(
    "mail that waited over a restart of the parent goes to its subagent when that comes back before the notice",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const first = await parkedSubagent(clock, listener, files);
      listener.send("ses_peer", "are you there?");
      await clock.steps(10_000, 500);
      const left = await first.end("killed");
      testAgentRoster().splice(0);
      const second = await startParent(clock, listener, files, left);
      await clock.steps(10_000, 500);
      expect(second.cards).toEqual([]);

      const back = await second.startChild();
      await clock.steps(180_000, 1_000);
      expect(second.cards).toEqual([]);
      expect(back.got).toHaveLength(1);
      expect(back.got[0]).toContain("are you there?");
      expect(settledSeqs(listener)).toEqual([1]);
      expect(listener.registered()).toBe(true);
    })
  );

  test(
    "a subagent keeps its address when the session file takes no entry after a good write",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await startParent(clock, listener, files);
      const child = await parent.startChild();
      expect(await child.address()).toBe(ADDRESS);
      parent.state.refusesPlaces = true;
      listener.send("ses_peer", "are you there?");
      await clock.steps(1_000, 500);
      expect(child.got).toHaveLength(1);
      parent.state.refusesPlaces = false;

      await clock.steps(180_000, 1_000);
      expect(settledSeqs(listener)).toEqual([1]);
      expect(parent.cards).toEqual([]);
      expect(listener.registered()).toBe(true);
    })
  );

  test(
    "later mail still reaches the parent when the session file takes no entry after a notice",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await parkedSubagent(clock, listener, files);
      listener.send("ses_peer", "first");
      await clock.steps(62_000, 500);
      parent.state.refusesPlaces = true;
      listener.send("ses_peer", "second");
      await clock.steps(3_000, 500);
      expect(parent.texts()).toEqual(["first", "second"]);
      parent.state.refusesPlaces = false;

      listener.send("ses_peer", "third");
      await clock.steps(180_000, 1_000);
      expect(parent.texts()).toEqual(["first", "second", "third"]);
      expect(settledSeqs(listener)).toEqual([1, 2, 3]);
      expect(listener.registered()).toBe(false);
    })
  );

  test(
    "a message sent while the connection is broken is read, though the quiet time would end before it is sent again",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await parkedSubagent(clock, listener, files);
      listener.send("ses_peer", "first");
      await clock.steps(70_000, 500);
      expect(parent.texts()).toEqual(["first"]);

      listener.breakConnection();
      listener.send("ses_peer", "second");
      await clock.steps(5_000, 500);
      listener.mendConnection(25_000);
      await clock.steps(20_000, 500);
      expect(listener.registered()).toBe(true);
      await clock.steps(10_000, 500);
      expect(parent.texts()).toEqual(["first", "second"]);

      await clock.steps(180_000, 1_000);
      expect(settledSeqs(listener)).toEqual([1, 2]);
      expect(listener.events.at(-1)).toBe("released");
    })
  );

  test(
    "an address is not given up while the connection is down",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await parkedSubagent(clock, listener, files);
      listener.send("ses_peer", "first");
      await clock.steps(70_000, 500);
      expect(parent.texts()).toEqual(["first"]);

      listener.breakConnection();
      listener.send("ses_peer", "second");
      await clock.steps(180_000, 1_000);
      expect(listener.registered()).toBe(true);

      listener.mendConnection(0);
      await clock.steps(3_000, 500);
      expect(parent.texts()).toEqual(["first", "second"]);
      await clock.steps(180_000, 1_000);
      expect(settledSeqs(listener)).toEqual([1, 2]);
      expect(listener.events.at(-1)).toBe("released");
    })
  );

  test(
    "a message goes to its subagent alone when that comes back after a notice that failed",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await parkedSubagent(clock, listener, files);
      parent.state.refusesCards = true;
      listener.send("ses_peer", "are you there?");
      await clock.steps(30_500, 500);
      expect(settledSeqs(listener)).toEqual([]);

      const back = await parent.startChild();
      parent.state.refusesCards = false;
      await clock.steps(180_000, 1_000);
      expect(back.got).toHaveLength(1);
      expect(parent.cards).toEqual([]);
      expect(settledSeqs(listener)).toEqual([1]);
      expect(listener.registered()).toBe(true);
    })
  );

  test(
    "a message goes to the parent alone when its subagent comes back while the notice waits for the parent's turn",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await parkedSubagent(clock, listener, files);
      const turn = Promise.withResolvers<void>();
      parent.state.turn = turn.promise;
      listener.send("ses_peer", "are you there?");
      await clock.steps(30_500, 500);
      const back = await parent.startChild();
      await clock.steps(10_000, 500);
      expect(parent.cards).toEqual([]);

      turn.resolve();
      await clock.steps(180_000, 1_000);
      expect(parent.texts()).toEqual(["are you there?"]);
      expect(back.got).toEqual([]);
      expect(settledSeqs(listener)).toEqual([1]);
      listener.send("ses_peer", "and now?");
      await clock.steps(1_000, 500);
      expect(back.got).toHaveLength(1);
      expect(listener.registered()).toBe(true);
    })
  );

  test(
    "a message that came while the notice of an earlier one waits for the parent's turn goes to its subagent as soon as that comes back",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await parkedSubagent(clock, listener, files);
      const turn = Promise.withResolvers<void>();
      parent.state.turn = turn.promise;
      listener.send("ses_peer", "are you there?");
      await clock.steps(30_500, 500);
      listener.send("ses_peer", "and now?");
      await clock.steps(2_000, 500);

      const back = await parent.startChild();
      await clock.steps(10_000, 500);
      expect(parent.cards).toEqual([]);
      expect(back.got).toHaveLength(1);
      expect(back.got[0]).toContain("and now?");

      turn.resolve();
      await clock.steps(180_000, 1_000);
      expect(parent.texts()).toEqual(["are you there?"]);
      expect(back.got).toHaveLength(1);
      expect(settledSeqs(listener)).toEqual([1, 2]);
      expect(listener.registered()).toBe(true);
    })
  );

  test(
    "a subagent that stays live over a session switch and back gets the mail that waited",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await startParent(clock, listener, files);
      const child = await parent.startChild();
      expect(await child.address()).toBe(ADDRESS);

      await parent.switchTo(otherSession(files), "new");
      listener.send("ses_peer", "are you there?");
      await clock.steps(5_000, 500);
      await parent.switchTo(parent.context, "resume");
      await clock.steps(180_000, 1_000);
      expect(parent.cards).toEqual([]);
      expect(child.got).toHaveLength(1);
      expect(settledSeqs(listener)).toEqual([1]);
      expect(listener.registered()).toBe(true);
    })
  );

  test(
    "a subagent that comes back after a restart before its parent is connected gets the mail that waited",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const first = await parkedSubagent(clock, listener, files);
      listener.send("ses_peer", "are you there?");
      await clock.steps(10_000, 500);
      const left = await first.end("killed");
      testAgentRoster().splice(0);
      natsState.failConnects = 1;
      const second = await startParent(clock, listener, files, left);
      expect(natsState.controls.get(RELAY)?.active()).not.toBe(true);
      const back = await second.startChild();
      second.beat();
      await clock.steps(180_000, 1_000);
      expect(second.cards).toEqual([]);
      expect(back.got).toHaveLength(1);
      expect(settledSeqs(listener)).toEqual([1]);
      expect(listener.registered()).toBe(true);
    })
  );

  for (const seconds of [12, 24, 45]) {
    test(
      `a subagent on a worker thread that writes its message only after ${seconds} s keeps its address, and its parent is shown nothing`,
      row(async (clock, files) => {
        const listener = mailListener(LISTENER_WINDOW);
        const parent = await startParent(clock, listener, files);
        const logged: string[] = [];
        rowLogSink(({ message }) => logged.push(message));
        const worker = await parent.startWorker(seconds * 1_000);
        try {
          expect(worker.address).toBe(ADDRESS);
          listener.send("ses_peer", "are you there?");
          await clock.steps(180_000, 500);
          expect(worker.written()).toBe(true);
          expect(logged.filter((line) => line.includes("could not take its direct"))).toEqual([]);
          expect(parent.cards).toEqual([]);
          expect(settledSeqs(listener)).toEqual([1]);
          expect(listener.registered()).toBe(true);
        } finally {
          worker.close();
        }
      })
    );
  }

  for (const how of ["parked", "finished"] as const) {
    test(
      `a message that a subagent on a worker thread wrote after 24 s is not told to the parent when the subagent has ${how} before the next try`,
      row(async (clock, files) => {
        const listener = mailListener(LISTENER_WINDOW);
        const parent = await startParent(clock, listener, files);
        const worker = await parent.startWorker(24_000);
        try {
          listener.send("ses_peer", "are you there?");
          await clock.steps(28_000, 500);
          expect(worker.written()).toBe(true);
          expect(settledSeqs(listener)).toEqual([]);
          worker.end(how);
          await clock.steps(180_000, 500);
          expect(parent.cards).toEqual([]);
          expect(parent.wakes).toEqual([]);
          expect(settledSeqs(listener)).toEqual([1]);
          expect(listener.registered()).toBe(how === "parked");
        } finally {
          worker.close();
        }
      })
    );
  }

  for (const [seconds, refusal, says] of [
    [2, "stopped-unanswered", "refused"],
    [8, "stopped-unanswered", "refused"],
    [8, undefined, "said nothing of"],
  ] as const) {
    test(
      `a message that a subagent on a worker thread ${says} when it finished after ${seconds} s is told to its parent as a possible repeat`,
      row(async (clock, files) => {
        const listener = mailListener(LISTENER_WINDOW);
        const parent = await startParent(clock, listener, files);
        const worker = await parent.startWorker(600_000);
        try {
          listener.send("ses_peer", "are you there?");
          await clock.steps(seconds * 1_000, 500);
          worker.end("finished", refusal);
          await clock.steps(60_000, 500);
          expect(parent.texts()).toEqual(["are you there?"]);
          expect(parent.notices()[0]?.repeat).toBe(MAY_BE_A_REPEAT);
          expect(settledSeqs(listener)).toEqual([1]);
        } finally {
          worker.close();
        }
      })
    );
  }

  test(
    "a message that a subagent on a worker thread said nothing of when it parked comes to it once more as a possible repeat",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await startParent(clock, listener, files);
      const worker = await parent.startWorker(600_000);
      let back: Awaited<ReturnType<typeof parent.startChild>> | undefined;
      parent.state.wake = async () => {
        back ??= await parent.startChild();
      };
      try {
        listener.send("ses_peer", "are you there?");
        await clock.steps(8_000, 500);
        worker.end("parked");
        await clock.wait("the worker's close to be answered", worker.endHeard);
        await clock.steps(35_000, 500);
        expect(back?.got).toEqual([expect.stringContaining(MAY_BE_A_REPEAT)]);
        expect(settledSeqs(listener)).toEqual([1]);
        expect(parent.cards).toEqual([]);
      } finally {
        worker.close();
      }
    })
  );

  test(
    "a message that a subagent on a worker thread has saved is handled only once its model has answered it",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await startParent(clock, listener, files);
      const thread = await parent.startThread();
      listener.send("ses_peer", "are you there?");
      await thread.steps(60_000);
      await thread.modelEnds("error");
      await thread.steps(60_000);
      expect(settledSeqs(listener)).toEqual([]);
      expect(listener.events.filter((event) => event === "nak 1").length).toBeGreaterThan(1);
      expect(
        parent.entries().filter((entry) => JSON.stringify(entry).includes('"kind":"hand-over"'))
      ).toHaveLength(1);
      expect(await thread.copies()).toEqual([expect.not.stringContaining(MAY_BE_A_REPEAT)]);

      await thread.modelEnds("stop");
      await thread.steps(35_000);
      expect(settledSeqs(listener)).toEqual([1]);
      expect(await thread.copies()).toHaveLength(1);
      expect(parent.cards).toEqual([]);
      expect(listener.registered()).toBe(true);
    })
  );

  for (const [does, end, save] of [
    ["works on while the parent saves that", undefined, { ms: 100 }],
    ["works on while the parent saves that for 40 seconds", undefined, { ms: 40_000 }],
    ["works on and the parent's first save of that fails", undefined, { ms: 100, fails: true }],
    ["parks while the parent saves that", "parked", { ms: 100 }],
    ["is killed while the parent saves that", "finished", { ms: 100 }],
    ["is killed while the parent saves that for 40 seconds", "finished", { ms: 40_000 }],
    ["is killed and the parent's first save of that fails", "finished", { ms: 100, fails: true }],
    ["is killed after the parent saved that", "finished", { ms: 0 }],
  ] as const) {
    test(
      `a message that a subagent on a worker thread answers late is handed over once and never told to its parent when it ${does}`,
      row(async (clock, files) => {
        const listener = mailListener(LISTENER_WINDOW);
        const store = await parentWithHeldSave(clock, listener, files);
        const { parent } = store;
        const endSave = () =>
          store.endSave("fails" in save ? new Error("the disk is full") : undefined);
        const thread = await parent.startThread();
        listener.send("ses_peer", "are you there?");
        await thread.steps(8_000);
        expect(settledSeqs(listener)).toEqual([]);

        store.holdSave();
        await thread.modelEnds("stop");
        await clock.wait("the parent's save of the answer", store.isSaving);
        if (save.ms === 0) {
          endSave();
          await clock.steps(1_000, 100);
        }
        if (end !== undefined) await thread.end(end);
        await clock.steps(save.ms, Math.min(save.ms, 500));
        expect(parent.cards).toEqual([]);
        if (save.ms > 0) endSave();
        await clock.steps(60_000, 500);

        expect(parent.cards).toEqual([]);
        expect(settledSeqs(listener)).toEqual([1]);
        expect(
          parent.entries().filter((entry) => JSON.stringify(entry).includes('"kind":"hand-over"'))
        ).toHaveLength(1);
      })
    );
  }

  test(
    "a message that a subagent on a worker thread answers late, after one stop without an answer, is not told to its parent when it parks, comes back and is sent the message again while the parent saves that",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const { parent, holdSave, isSaving, endSave } = await parentWithHeldSave(
        clock,
        listener,
        files
      );
      const first = await parent.startThread();
      listener.send("ses_peer", "are you there?");
      await first.steps(8_000);
      await first.modelEnds("error");
      await first.end("parked");

      const second = await parent.startThread();
      await second.steps(45_000);
      expect(await second.copies()).toEqual([expect.stringContaining(MAY_BE_A_REPEAT)]);
      holdSave();
      await second.modelEnds("stop");
      await clock.wait("the parent's save of the answer", isSaving);
      await second.end("parked");

      const third = await parent.startThread();
      listener.repeat(1);
      await third.steps(3_000);
      expect(parent.cards).toEqual([]);
      endSave();
      await third.steps(60_000);
      expect(await third.copies()).toEqual([]);
      expect(parent.cards).toEqual([]);
      expect(settledSeqs(listener)).toEqual([1]);
    })
  );

  test(
    "a message that a subagent on a worker thread left unanswered at two stops, each after a try had timed out, is told to its parent once",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await startParent(clock, listener, files);
      const copies: string[] = [];
      for (const stop of ["first", "second"]) {
        const thread = await parent.startThread();
        if (stop === "first") listener.send("ses_peer", "are you there?");
        await thread.steps(45_000);
        await thread.modelEnds("error");
        copies.push(...(await thread.copies()));
        await thread.end("parked");
        expect(parent.cards).toEqual([]);
        expect(settledSeqs(listener)).toEqual([]);
      }
      expect(copies).toEqual([
        expect.not.stringContaining(MAY_BE_A_REPEAT),
        expect.stringContaining(MAY_BE_A_REPEAT),
      ]);

      await clock.steps(120_000, 500);
      expect(parent.wakes).toEqual([]);
      expect(parent.texts()).toEqual(["are you there?"]);
      expect(parent.notices()[0]?.repeat).toBe(MAY_BE_A_REPEAT);
      expect(settledSeqs(listener)).toEqual([1]);
      expect(listener.registered()).toBe(true);
    })
  );

  for (const line of ["stands", "is lost"] as const) {
    test(
      `a message that a worker thread held when it died without a word goes to the subagent that comes back (its line ${line})`,
      row(async (clock, files) => {
        const listener = mailListener(LISTENER_WINDOW);
        const parent = await startParent(clock, listener, files);
        const first = await parent.startThread();
        listener.send("ses_peer", "are you there?");
        await first.steps(45_000);
        expect(await first.copies()).toHaveLength(1);
        await first.kill();
        if (line === "is lost") writeFileSync(files.child, "");

        const back = await parent.startThread();
        await back.steps(45_000);
        expect(await back.copies()).toEqual([expect.stringContaining(MAY_BE_A_REPEAT)]);
        await back.modelEnds("stop");
        await back.steps(45_000);
        expect(settledSeqs(listener)).toEqual([1]);
        expect(parent.cards).toEqual([]);
      })
    );
  }

  for (const [kills, outcome] of [
    [1, "a program kill comes once more"],
    [2, "two program kills gets no third copy, and its parent is told once"],
  ] as const) {
    test(
      `a message that a subagent on a worker thread had saved and not answered at ${outcome}`,
      row(async (clock, files) => {
        const listener = mailListener(LISTENER_WINDOW);
        const copies: string[] = [];
        let left: readonly unknown[] = [];
        for (let kill = 1; kill <= kills; kill += 1) {
          const parent = await startParent(clock, listener, files, left);
          const thread = await parent.startThread();
          if (kill === 1) listener.send("ses_peer", "are you there?");
          await thread.steps(45_000);
          copies.push(...(await thread.copies()));
          expect(copies).toHaveLength(kill);
          expect(parent.cards).toEqual([]);
          expect(settledSeqs(listener)).toEqual([]);
          await thread.kill();
          left = await parent.end("killed");
          testAgentRoster().splice(0);
        }

        const last = await startParent(clock, listener, files, left);
        const thread = await last.startThread();
        await thread.steps(45_000);
        await thread.modelEnds("stop");
        await thread.steps(120_000);
        copies.push(...(await thread.copies()));
        expect(copies).toEqual([
          expect.not.stringContaining(MAY_BE_A_REPEAT),
          expect.stringContaining(MAY_BE_A_REPEAT),
        ]);
        expect(last.texts()).toEqual(kills === 1 ? [] : ["are you there?"]);
        expect(last.notices().map(({ repeat }) => repeat)).toEqual(
          kills === 1 ? [] : [MAY_BE_A_REPEAT]
        );
        expect(settledSeqs(listener)).toEqual([1]);
        expect(listener.registered()).toBe(true);
      })
    );
  }

  test(
    "a message that a subagent on a worker thread wrote after 24 s, during a session switch, is not told to the parent later",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await startParent(clock, listener, files);
      const worker = await parent.startWorker(24_000);
      try {
        listener.send("ses_peer", "are you there?");
        await clock.steps(10_000, 500);
        await parent.switchTo(otherSession(files), "new");
        await clock.steps(20_000, 500);
        expect(worker.written()).toBe(true);
        worker.end("finished");
        await clock.steps(1_000, 500);

        await parent.switchTo(parent.context, "resume");
        await clock.steps(180_000, 500);
        expect(parent.cards).toEqual([]);
        expect(settledSeqs(listener)).toEqual([1]);
      } finally {
        worker.close();
      }
    })
  );

  test(
    "mail for a worker that ended without a word is told to the parent after a session switch and back",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await startParent(clock, listener, files);
      const worker = await parent.startWorker(0);
      expect(worker.address).toBe(ADDRESS);
      worker.vanish();

      await parent.switchTo(otherSession(files), "new");
      await parent.switchTo(parent.context, "resume");
      listener.send("ses_peer", "are you there?");
      await clock.steps(180_000, 500);
      expect(parent.texts()).toEqual(["are you there?"]);
      expect(settledSeqs(listener)).toEqual([1]);
      expect(listener.registered()).toBe(false);
    })
  );

  test(
    "a subagent that came back after a restart and is then removed from the roster loses its address",
    row(async (clock, files) => {
      const registry = hostAgentRegistryMock.AgentRegistry;
      const { global } = registry;
      const watchers = new Set<(event: { type: "removed"; ref: TestAgentRef }) => void>();
      const onChange = (watcher: (event: { type: "removed"; ref: TestAgentRef }) => void) => {
        watchers.add(watcher);
        return () => watchers.delete(watcher);
      };
      registry.global = () => ({ ...global(), onChange });
      try {
        const listener = mailListener(LISTENER_WINDOW);
        const first = await parkedSubagent(clock, listener, files);
        const left = await first.end("killed");
        testAgentRoster().splice(0);
        watchers.clear();
        const second = await startParent(clock, listener, files, left);
        await second.startChild();
        await clock.steps(1_000, 500);
        expect(listener.registered()).toBe(true);

        const [scout] = testAgentRoster().splice(1);
        if (scout === undefined) throw new Error("the subagent is not on the roster");
        for (const watcher of watchers) watcher({ type: "removed", ref: scout });
        await clock.steps(1_000, 500);
        expect(listener.registered()).toBe(false);
      } finally {
        registry.global = global;
      }
    })
  );

  test(
    "a message that its subagent still writes when the parent switches session and back is not told to the parent",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await startParent(clock, listener, files);
      const writing = Promise.withResolvers<void>();
      const child = await parent.startChild({ write: () => writing.promise });
      expect(await child.address()).toBe(ADDRESS);
      listener.send("ses_peer", "take your time");
      await clock.steps(1_000, 500);
      expect(child.got).toHaveLength(1);

      await parent.switchTo(otherSession(files), "new");
      await parent.switchTo(parent.context, "resume");
      await clock.steps(60_000, 1_000);
      writing.resolve();
      await clock.steps(180_000, 1_000);
      expect(child.got).toHaveLength(1);
      expect(parent.cards).toEqual([]);
      expect(settledSeqs(listener)).toEqual([1]);
      expect(listener.registered()).toBe(true);
    })
  );

  test(
    "the notice names a subagent that came back after a restart and parked again before it had its mail",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const first = await parkedSubagent(clock, listener, files);
      listener.send("ses_peer", "are you there?");
      await clock.steps(10_000, 500);
      const left = await first.end("killed");
      testAgentRoster().splice(0);
      const second = await startParent(clock, listener, files, left);
      await clock.steps(20_000, 500);
      expect(second.cards).toEqual([]);

      const back = await second.startChild();
      await back.end("parked");
      await clock.steps(180_000, 1_000);
      expect(back.got).toEqual([]);
      expect(second.texts()).toEqual(["are you there?"]);
      expect(second.notices()[0]?.subagent).toBe("Scout");
    })
  );

  test(
    "a message its subagent wrote during a session switch is not told to the parent later",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await startParent(clock, listener, files);
      const writing = Promise.withResolvers<void>();
      const child = await parent.startChild({ write: () => writing.promise });
      expect(await child.address()).toBe(ADDRESS);
      listener.send("ses_peer", "take your time");
      await clock.steps(1_000, 500);
      expect(child.got).toHaveLength(1);

      await parent.switchTo(otherSession(files), "new");
      writing.resolve();
      await clock.steps(1_000, 500);
      await parent.switchTo(parent.context, "resume");
      await clock.steps(180_000, 1_000);
      expect(child.got).toHaveLength(1);
      expect(parent.cards).toEqual([]);
      expect(settledSeqs(listener)).toEqual([1]);
      expect(listener.registered()).toBe(true);
    })
  );

  test(
    "a session switch inside the 30 s refuses the mail as a switch, tells the other session nothing, and loses nothing",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await parkedSubagent(clock, listener, files);
      const waking = Promise.withResolvers<void>();
      listener.send("ses_peer", "are you there?");
      await clock.steps(10_000, 500);
      parent.state.wake = () => waking.promise;
      await clock.steps(10_000, 500);

      await parent.switchTo(otherSession(files), "new");
      waking.reject(new Error(LOST_HISTORY));
      expect(listener.events.slice(-2)).toEqual(["refused:switch 1", "nak 1"]);
      await clock.steps(60_000, 1_000);
      expect(parent.cards).toEqual([]);
      expect(settledSeqs(listener)).toEqual([]);

      await parent.switchTo(parent.context, "resume");
      await clock.steps(180_000, 1_000);
      expect(parent.texts()).toEqual(["are you there?"]);
      expect(settledSeqs(listener)).toEqual([1]);
    })
  );

  test(
    "a wake that fails after a session switch starts no count, so the address of a subagent that is back stays",
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const parent = await parkedSubagent(clock, listener, files);
      const waking = Promise.withResolvers<void>();
      parent.state.wake = () => waking.promise;
      listener.send("ses_peer", "are you there?");
      await clock.steps(1_000, 500);
      expect(parent.wakes).toHaveLength(1);

      await parent.switchTo(otherSession(files), "new");
      waking.reject(new Error(LOST_HISTORY));
      await clock.steps(1_000, 500);
      await parent.switchTo(parent.context, "resume");
      const back = await parent.startChild();
      expect(await back.address()).toBe(ADDRESS);
      await clock.steps(180_000, 1_000);
      expect(listener.registered()).toBe(true);
      expect([...back.got, ...parent.texts()].join("\n")).toContain("are you there?");
      expect(settledSeqs(listener)).toEqual([1]);
    })
  );
});

test.each(["store answers", "save times out", "child ends", "program stops"] as const)(
  "a child line whose first save fails is not confirmed before durability (%s)",
  (end) =>
    row(async (clock, files) => {
      const listener = mailListener(LISTENER_WINDOW);
      const first = await startParent(clock, listener, files);
      let attempts = 0;
      let answers = false;
      const child = await first.startChild({
        write: async () => undefined,
        save: async () => {
          attempts += 1;
          if (end === "save times out" && attempts === 1) {
            return Promise.withResolvers<void>().promise;
          }
          if (!answers) throw new Error("the child store did not answer");
        },
      });
      expect(await child.address()).toBe(ADDRESS);
      listener.send("ses_peer", "save this once");
      await clock.wait("the first child save refusal", () => attempts > 0);
      expect(settledSeqs(listener)).toEqual([]);
      expect(child.got).toHaveLength(1);
      if (end === "store answers" || end === "save times out") {
        answers = true;
        await clock.steps(end === "save times out" ? 12_000 : 2_000, 100);
        expect(attempts).toBe(2);
        expect(settledSeqs(listener)).toEqual([1]);
        expect(listener.events.filter((event) => event === "done 1")).toHaveLength(1);
        expect(child.got).toHaveLength(1);
        expect(first.cards).toEqual([]);
        await child.end("finished");
      } else if (end === "child ends") {
        await child.end("finished");
        await clock.steps(35_000, 500);
        expect(first.texts()).toEqual(["save this once"]);
        expect(settledSeqs(listener)).toEqual([1]);
        expect(first.notices()[0]?.repeat).toBe(MAY_BE_A_REPEAT);
        expect(child.got).toHaveLength(1);
      } else {
        const left = await first.end("killed");
        await child.end("finished");
        testAgentRoster().splice(0);
        const back = await startParent(clock, listener, files, left);
        await clock.steps(180_000, 1_000);
        expect(back.texts()).toEqual(["save this once"]);
        expect(back.notices()[0]?.repeat).toBe(MAY_BE_A_REPEAT);
        expect(settledSeqs(listener)).toEqual([1]);
      }
    })()
);
