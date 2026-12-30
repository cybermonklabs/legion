import { describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer";
import type { PiApi } from "@legion/pi-shared/pi-types";
import {
  hostAgentRegistryMock,
  type TestAgentRef,
  testAgentRoster,
} from "@legion/pi-shared/test/host-registry";
import { decode } from "@toon-format/toon";
import { z } from "zod";
import { LISTENER_LONGEST_WAIT_MS } from "../src/ended-subagent-mail";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  onPassClock,
  type PassClock,
  rowSessionShutdown,
  sessionContext,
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

useExtensionHarness();
useListenerRetryDelay(0);

const PARENT = "ses_parent";
const ADDRESS = "subagent~c2VzX3BhcmVudA~ses_child";
const TOPIC = `notifications.agent.${ADDRESS}`;
const RELAY = `notifications.envoy.deliver.${PARENT}`;
const WORKER_CHANNEL = "legion.pi-envoy.envoy-session";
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
    send: (sender: string, text: string, delivered = 0, eventId?: string): number => {
      const seq = stored.length + 1;
      const line = text.split("\n")[0] ?? "";
      stored.push({
        seq,
        data: JSON.stringify({
          event_id: eventId ?? `evt-${seq}`,
          source: "agent",
          source_event_id: `source-${seq}`,
          source_session: sender,
          topic: TOPIC,
          dedupe_key: `agent.send.${ADDRESS}.${seq}`,
          issued_at: Date.now(),
          payload_summary: line.length > 160 ? `${line.slice(0, 159)}…` : line,
          payload: text === line && line.length <= 160 ? "" : text,
          trace_id: `trace-${seq}`,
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
  saved = true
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
    },
    isIdle: () => true,
    hasPendingMessages: () => false,
    setInterval: (callback: () => void) => {
      intervals.push(callback);
    },
  } satisfies SessionContext & Record<string, unknown>;
  await envoyExtension({
    ...fixture.pi,
    agents: {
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
      for (const callback of intervals) callback();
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
    startWorker: async (writesAfterMs: number) => {
      const scout = enlistScout();
      const linkID = crypto.randomUUID();
      const discovery = new BroadcastChannel(WORKER_CHANNEL);
      const link = new BroadcastChannel(`${WORKER_CHANNEL}.direct.${linkID}`);
      let address: string | undefined;
      let state: "idle" | "writing" | "written" = "idle";
      link.addEventListener("message", ({ data }: MessageEvent) => {
        if (data.kind === "direct-result") address = data.value;
        if (data.kind !== "direct-deliver") return;
        const answer = (result: { readonly value: string } | { readonly error: string }) =>
          link.postMessage({ kind: "direct-written", requestID: data.requestID, ...result });
        if (state === "written") answer({ value: "" });
        if (state === "writing") {
          answer({ error: "the task subagent is still writing this direct Envoy message" });
        }
        if (state !== "idle") return;
        state = "writing";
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
        end: (how: "parked" | "finished") => {
          const roster = testAgentRoster();
          const status = how === "parked" ? "parked" : "aborted";
          roster.splice(roster.indexOf(scout), 1, { ...scout, session: null, status });
          discovery.postMessage({
            kind: "direct-close",
            linkID,
            childID: "ses_child",
            sessionFile: files.child,
            requestID: 3,
          });
        },
      };
    },
    startChild: async (
      options: {
        readonly write?: () => Promise<void>;
        readonly session?: unknown[];
        readonly save?: () => Promise<void>;
      } = {}
    ) => {
      const scout = enlistScout();
      const child = createPi();
      const got: string[] = [];
      const childRows = options.session ?? [];
      await envoyExtension({
        ...child.pi,
        sendMessage: (message: SentMessage) => {
          got.push(message.content);
          childRows.push({ type: "custom_message", ...message });
          if (options.session !== undefined) return Promise.resolve();
          return options.write?.().then(() =>
            child.handlers.get("message_end")?.(
              {
                message: {
                  role: "custom",
                  customType: message.customType,
                  details: message.details,
                },
              },
              childContext
            )
          );
        },
      } as unknown as PiApi);
      const childContext: SessionContext = {
        ...sessionContext("ses_child"),
        sessionManager: {
          ...topLevelSession,
          getSessionId: () => "ses_child",
          getSessionFile: () => files.child,
          getEntries: () => childRows,
          ...(options.save === undefined ? {} : { flushSyncThenConfirm: options.save }),
        },
      };
      const stopChild = rowSessionShutdown(child, childContext);
      await child.handlers.get("session_start")?.({}, childContext);
      return {
        got,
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
  message: { role: "assistant", stopReason },
});

describe("zz a subagent gets a message a second time", () => {
  test(
    "same parent: the child answered, its save was refused, it parked and is woken",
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
      await clock.steps(1_000, 500);
      session.push(reply("toolUse"));
      let back: { got: string[] } | undefined;
      parent.state.wake = async () => {
        back ??= await parent.startChild({ session: [] });
      };
      await child.end("parked");
      await clock.steps(120_000, 500);
      console.log("ZZ1 first", child.got.length, "second", back?.got.length, "line", back?.got.map((t) => t.includes(MAY_BE_A_REPEAT)), "parent", parent.texts(), parent.notices().map((n) => n.repeat), settledSeqs(listener));
      console.log("ZZ1 text", back?.got[0]);
    })
  );
  for (const saved of [false, true]) {
    test(
      `new parent process: the child had the message and began to answer, its rows ${saved ? "are saved" : "are lost"}`,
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
        const left = await first.end("killed");
        testAgentRoster().splice(0);
        const second = await startParent(clock, listener, files, left);
        const back = await second.startChild({ session: saved ? session : [] });
        await clock.steps(120_000, 500);
        console.log("ZZ2", saved, "second", back.got.length, "line", back.got.map((t) => t.includes(MAY_BE_A_REPEAT)), "parent", second.texts(), settledSeqs(listener));
      })
    );
  }
});
