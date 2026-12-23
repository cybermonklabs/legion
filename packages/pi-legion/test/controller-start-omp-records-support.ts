import { expect } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import { appendFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import {
  type DispatchCliDirectories,
  type DispatchCliLive,
  dispatchCliLive,
} from "@legion/envoy-client/test/dispatch-cli-live";
import {
  type DispatchStack,
  startDispatchStack,
  useDispatchServerBuild,
} from "@legion/envoy-client/test/dispatch-stack";
import {
  deleteRelayCapturingStreams,
  ompNatsGuard,
  type Request,
  STANDIN_STREAM_ID,
  sendRelayFrame,
} from "@legion/pi-shared/test/omp-harness";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled, until } from "@legion/test-fixtures/wait";
import { connect, headers as natsHeaders, StringCodec } from "nats";
import { REQUEST_LABEL, REREAD_MARKER } from "../src/controller-open-records";
import {
  type ControllerFixture,
  type DaemonController,
  type FixtureArgs,
  newHold,
  PROJECT,
  START_MESSAGE,
  type StandinHooks,
  startDaemonController,
} from "./controller-start-omp-support";
import { useHttpServers } from "./http-servers";
import { prebuiltProgram } from "./prebuilt";

const { setup } = ompNatsGuard();

const REREAD_ARMS = ["off"] as const;
const rereadArm = ((): (typeof REREAD_ARMS)[number] | undefined => {
  const given = process.env.LEGION_TEST_CONTROLLER_REREAD;
  if (given === undefined) return undefined;
  if (!(REREAD_ARMS as readonly string[]).includes(given)) {
    throw new Error(
      `LEGION_TEST_CONTROLLER_REREAD is ${JSON.stringify(given)}, which is none of ` +
        `${REREAD_ARMS.join(", ")}; leave it unset for the shipped shape`
    );
  }
  return given as (typeof REREAD_ARMS)[number];
})();

const REREAD_OFF_EXTENSION = `import { existsSync } from "node:fs";
const marker = ${JSON.stringify(REREAD_MARKER)};
const reread = (message) =>
  message?.role === "user" &&
  Array.isArray(message.content) &&
  typeof message.content[0]?.text === "string" &&
  message.content[0].text.startsWith(marker);
export default function rereadOff(pi) {
  pi.on("context", (event) => {
    if (!existsSync(process.env.LEGION_TEST_REREAD_OFF_FROM)) return undefined;
    return { messages: event.messages.filter((message) => !reread(message)) };
  });
}
`;

const DISPATCH_PROJECT = PROJECT.toUpperCase();
const PEER_SESSION = "ses-peer-agent";

function useControllerDispatchServer(): () => Promise<string> {
  const server = prebuiltProgram("LEGION_TEST_DISPATCH_SERVER");
  if (server === undefined) return useDispatchServerBuild();
  return async () => server;
}

interface RecordsFixture extends ControllerFixture {
  readonly person: string;
  readonly server: () => Promise<string>;
}

function createRecordsFixture(options: Omit<RecordsFixture, "listen">) {
  const fixture: RecordsFixture = { ...options, listen: useHttpServers({ autoRelease: false }) };
  return {
    dispatchListener: (nats: string) => dispatchListener(fixture, nats),
    startCaseDispatch: (directories: DispatchCliDirectories, base: string) =>
      startCaseDispatch(fixture, directories, base),
    startRecordsController: (...args: FixtureArgs<Parameters<typeof startRecordsController>>) =>
      startRecordsController(fixture, ...args),
  };
}

interface DispatchListener {
  readonly route: NonNullable<StandinHooks["listener"]>;
  relay(sid: string, envelope: Record<string, unknown>, storedAt?: string): Promise<unknown>;
  readonly sends: readonly {
    readonly target: string;
    readonly envelope: Record<string, unknown>;
  }[];
  fault(): Error | undefined;
  hold(sid: string): void;
  resume(sid: string): void;
  held(sid: string): readonly StoredFrame[];
  deliverUntilSettled(
    sid: string,
    frame: StoredFrame,
    options: {
      readonly deliveries: number;
      readonly before?: (delivery: number) => void | Promise<void>;
    }
  ): SettlingFrame;
  readonly handovers: readonly Handover[];
  redeliverHandoversWhen(ready: () => Promise<unknown>): void;
}

interface StoredFrame {
  readonly envelope: Record<string, unknown>;
  readonly seq: number;
  readonly storedAt: string;
}

interface SettlingFrame {
  readonly answers: readonly string[];
  readonly settled: boolean;
}

interface Handover {
  readonly from: string;
  readonly to: string;
  readonly copy: SettlingFrame;
}

const RELAY_FAILURES_BEFORE_NOTICE = 3;

function oneLineSummary(text: string): string {
  const line =
    text
      .split("\n")
      .map((each) => each.replace(/^[ \t\r]+/, ""))
      .find((each) => each.trim() !== "") ?? "";
  const runes = [...line];
  return runes.length <= 160 ? line : `${runes.slice(0, 159).join("")}…`;
}

async function dispatchListener(
  fixture: ControllerFixture,
  nats: string
): Promise<DispatchListener> {
  const { cleanup } = fixture;
  const connection = await connect({ servers: nats });
  cleanup.push(() => connection.close());
  await deleteRelayCapturingStreams(connection);
  const codec = StringCodec();
  const registrations = new Map<string, Record<string, unknown>>();
  const sends: { readonly target: string; readonly envelope: Record<string, unknown> }[] = [];
  const holding = new Set<string>();
  const kept = new Map<string, StoredFrame[]>();
  const successors = new Map<string, string[]>();
  const handovers: Handover[] = [];
  let handoverReady: (() => Promise<unknown>) | undefined;
  let sequence = 0;
  let behind: Promise<unknown> = Promise.resolve();
  let relayFault: Error | undefined;
  const relay = (
    sid: string,
    envelope: Record<string, unknown>,
    storedAt = new Date().toISOString()
  ): Promise<unknown> => {
    sequence += 1;
    const seq = sequence;
    const sent = behind
      .catch(() => undefined)
      .then(() =>
        sendRelayFrame({
          connection,
          newHeaders: natsHeaders,
          sessionID: sid,
          subject: `notifications.agent.${sid}`,
          payload: codec.encode(JSON.stringify(envelope)),
          seq,
          storedAt,
          delivered: 1,
        })
      );
    behind = sent;
    sent.catch((error: unknown) => {
      relayFault ??= new Error(
        `the frame ${String(envelope.event_id)} never reached ${sid}: ${String(error)}`
      );
    });
    return sent;
  };
  const probe = natsHeaders();
  probe.set(RelayHeader.probe, "1");
  const deliverUntilSettled: DispatchListener["deliverUntilSettled"] = (
    sid,
    frame,
    { deliveries, before }
  ) => {
    const settling: { answers: string[]; settled: boolean } = { answers: [], settled: false };
    const deliverOnce = async (delivered: number): Promise<string> => {
      await until(`${sid} to hold its deliver subject`, async () => {
        try {
          await connection.request(deliverSubject(sid), new Uint8Array(), {
            timeout: 1_000,
            headers: probe,
          });
          return true;
        } catch {
          return undefined;
        }
      });
      const inbox = `_INBOX.${randomUUID()}`;
      const last = Promise.withResolvers<string>();
      const replies = connection.subscribe(inbox, {
        callback: (error, message) => {
          if (error !== null) {
            last.reject(error);
            return;
          }
          const word = codec.decode(message.data);
          if (word === "done" || word === "nak") last.resolve(word);
        },
      });
      try {
        const headers = natsHeaders();
        headers.set(RelayHeader.subject, `notifications.agent.${sid}`);
        headers.set(RelayHeader.streamSeq, String(frame.seq));
        headers.set(RelayHeader.streamID, STANDIN_STREAM_ID);
        headers.set(RelayHeader.delivered, String(delivered));
        headers.set(RelayHeader.storedAt, frame.storedAt);
        connection.publish(deliverSubject(sid), codec.encode(JSON.stringify(frame.envelope)), {
          reply: inbox,
          headers,
        });
        return await settled(
          `${sid}'s last word to delivery ${delivered} of ${String(frame.envelope.event_id)}`,
          last.promise
        );
      } finally {
        replies.unsubscribe();
      }
    };
    void (async () => {
      for (let delivered = 1; delivered <= deliveries; delivered += 1) {
        await before?.(delivered);
        const word = await deliverOnce(delivered);
        settling.answers.push(word);
        if (word === "done") break;
      }
      settling.settled = true;
    })().catch((error: unknown) => {
      relayFault ??= new Error(
        `the frame ${String(frame.envelope.event_id)} never settled at ${sid}: ${String(error)}`
      );
    });
    return settling;
  };
  const text = (value: unknown): string => (typeof value === "string" ? value : "");
  const handedOver = (frame: StoredFrame, successor: string): StoredFrame => {
    sequence += 1;
    const copied = createHash("sha256")
      .update(`${text(frame.envelope.dedupe_key)}:frame:${frame.seq}`)
      .digest("hex")
      .slice(0, 32);
    return {
      envelope: {
        ...frame.envelope,
        topic: `notifications.agent.${successor}`,
        dedupe_key: `agent.takeover.${copied}`,
      },
      seq: sequence,
      storedAt: new Date().toISOString(),
    };
  };
  const route = (url: URL, body: Record<string, unknown>): Response | undefined => {
    if (url.pathname === "/v1/interests/subscribe" && text(body.session_id) !== "") {
      registrations.set(text(body.session_id), body);
      return undefined;
    }
    if (url.pathname === "/v1/roles/set") {
      const replaced = text(body.previous_session_id);
      const claimant = text(body.session_id);
      if (replaced !== "" && claimant !== "" && replaced !== claimant) {
        successors.set(
          replaced,
          [...new Set([...(successors.get(replaced) ?? []), claimant])].sort()
        );
        const unread = kept.get(replaced) ?? [];
        kept.set(replaced, []);
        setTimeout(() => {
          for (const frame of unread) {
            handovers.push({
              from: replaced,
              to: claimant,
              copy: deliverUntilSettled(claimant, handedOver(frame, claimant), {
                deliveries: RELAY_FAILURES_BEFORE_NOTICE + 1,
                before: async (delivery) => {
                  if (delivery > 1) await handoverReady?.();
                },
              }),
            });
          }
        }, 0);
      }
      return undefined;
    }
    const replacedBy = /^\/v1\/sessions\/([^/]+)\/successors$/.exec(url.pathname);
    if (replacedBy !== null) {
      const sid = decodeURIComponent(replacedBy[1] ?? "");
      return Response.json({
        session_id: sid,
        principal: "",
        successors: successors.get(sid) ?? [],
      });
    }
    const registry = /^\/v1\/registry\/([^/]+)$/.exec(url.pathname);
    if (registry !== null) {
      const sid = decodeURIComponent(registry[1] ?? "");
      const registered = registrations.get(sid);
      if (registered === undefined) {
        return Response.json({ error: `no live session ${sid}` }, { status: 404 });
      }
      const now = Date.now();
      return Response.json({
        session_id: sid,
        state: "live",
        machine_id: "controller-start-machine",
        host: "controller-start-machine",
        dir: text(registered.dir),
        port: 0,
        title: text(registered.title),
        capabilities: Array.isArray(registered.capabilities) ? registered.capabilities : [],
        self_subscribed: false,
        topics: Array.isArray(registered.topics) ? registered.topics : [],
        roles: [],
        updated_at: now,
        last_seen: now,
        delivery: "consumer",
      });
    }
    if (url.pathname !== "/v1/messages/send") return undefined;
    const target = text(body.target_session);
    const message = text(body.message);
    const summary = oneLineSummary(message);
    const envelope: Record<string, unknown> = {
      event_id: randomUUID(),
      source: text(body.source) === "" ? "agent" : text(body.source),
      ...(text(body.source_session) === "" ? {} : { source_session: text(body.source_session) }),
      source_event_id: randomUUID(),
      topic: `notifications.agent.${target}`,
      dedupe_key: `agent.${target}.${text(body.idempotency_key) || randomUUID()}`,
      issued_at: Date.now(),
      payload_summary: summary,
      payload: typeof body.payload === "string" ? body.payload : message === summary ? "" : message,
      trace_id: randomUUID(),
      ...(typeof body.urgency === "string" ? { urgency: body.urgency } : {}),
      ...(body.expects_reply === undefined ? {} : { expects_reply: body.expects_reply }),
    };
    sends.push({ target, envelope });
    const storedAt = new Date().toISOString();
    if (holding.has(target)) {
      sequence += 1;
      kept.set(target, [...(kept.get(target) ?? []), { envelope, seq: sequence, storedAt }]);
    } else {
      setTimeout(() => void relay(target, envelope, storedAt).catch(() => undefined), 0);
    }
    return Response.json({
      ...envelope,
      recipient: target,
      recipient_state: "live",
      state: "connected",
    });
  };
  return {
    route,
    relay,
    sends,
    fault: () => relayFault,
    hold: (sid) => {
      holding.add(sid);
    },
    resume: (sid) => {
      holding.delete(sid);
      kept.delete(sid);
    },
    held: (sid) => kept.get(sid) ?? [],
    deliverUntilSettled,
    handovers,
    redeliverHandoversWhen: (ready) => {
      handoverReady = ready;
    },
  };
}

function requestTexts(request: Request): string[] {
  const messages = Array.isArray(request.body.messages) ? request.body.messages : [];
  return messages.flatMap((message: unknown): string[] => {
    const content =
      typeof message === "object" && message !== null && "content" in message
        ? message.content
        : undefined;
    if (typeof content === "string") return [content];
    if (!Array.isArray(content)) return [JSON.stringify(message)];
    return content.map((block: unknown) =>
      typeof block === "object" &&
      block !== null &&
      "type" in block &&
      block.type === "text" &&
      "text" in block &&
      typeof block.text === "string"
        ? block.text
        : JSON.stringify(block)
    );
  });
}

function rereadIn(request: Request): {
  readonly rereads: readonly string[];
  readonly rest: string;
} {
  const texts = requestTexts(request);
  return {
    rereads: texts.filter((each) => each.startsWith(REREAD_MARKER)),
    rest: texts.filter((each) => !each.startsWith(REREAD_MARKER)).join("\n"),
  };
}

interface PersonRequest {
  readonly words: string;
  readonly key: string;
}

interface ClosedRequest extends PersonRequest {
  readonly outcome: string;
}

async function recordProof(entry: Readonly<Record<string, unknown>>): Promise<void> {
  const file = process.env.LEGION_TEST_CONTROLLER_REREAD_RECORD;
  if (file === undefined || file === "") return;
  await appendFile(file, `${JSON.stringify({ at: new Date().toISOString(), ...entry })}\n`);
}

function placesOutsideTheReread(rest: string, words: string): string[] {
  return rest
    .split(words)
    .slice(0, -1)
    .map((before) => `${before.slice(-300)}${words}`);
}

async function expectTheRecords(
  request: Request,
  open: PersonRequest,
  closed: readonly ClosedRequest[],
  when: string,
  { only, closedShown }: { readonly only: boolean; readonly closedShown: boolean }
): Promise<number> {
  const { rereads, rest } = rereadIn(request);
  const newest = rereads.at(-1);
  const elsewhere = placesOutsideTheReread(rest, open.words);
  await recordProof({
    when: `the first model request ${when}`,
    rereads: rereads.length,
    newest: newest ?? null,
    openWordsOutsideTheReread: elsewhere,
    closedWordsOutsideTheReread: closed.flatMap((each) => placesOutsideTheReread(rest, each.words)),
  });
  if (newest === undefined) {
    throw new Error(`the first model request ${when} holds no re-read of the open records`);
  }
  const [openPart = "", closedPart] = newest.split("\nRecords closed since ");
  if (closedPart === undefined) {
    throw new Error(`the newest re-read of the first model request ${when} read no records`);
  }
  expect(openPart).toContain(`- dispatch://${open.key} · `);
  expect(openPart).toContain(open.words);
  for (const each of closed) {
    expect(openPart).not.toContain(`dispatch://${each.key} · `);
    if (closedShown) {
      expect(closedPart).toContain(`- dispatch://${each.key} · ${each.words}: closed at `);
      expect(closedPart).toContain(each.outcome);
    } else {
      expect(closedPart).not.toContain(`dispatch://${each.key} · `);
    }
  }
  if (only) {
    expect(elsewhere).toEqual([]);
    for (const each of closed) expect(rest).not.toContain(each.words);
  }
  return elsewhere.length;
}

async function fileRequest(
  live: DispatchCliLive,
  controller: string,
  words: string
): Promise<string> {
  const filed = await live.runAs(controller, "issue", [
    "--project",
    DISPATCH_PROJECT,
    "--title",
    words,
    "--label",
    REQUEST_LABEL,
    "--force",
  ]);
  if (filed.code !== 0) {
    throw new Error(`dispatch issue exited ${filed.code}: ${filed.stdout}${filed.stderr}`);
  }
  const labelled = await live.asPerson<readonly { readonly key: string; readonly title: string }[]>(
    "GET",
    `/api/v1/issues?project=${DISPATCH_PROJECT}&label=${REQUEST_LABEL}`
  );
  const key = labelled.find((issue) => issue.title === words)?.key;
  if (key === undefined) throw new Error(`no issue with the label is titled ${words}`);
  return key;
}

async function closeRequest(
  live: DispatchCliLive,
  controller: string,
  key: string,
  outcome: string
): Promise<void> {
  const closed = await live.runAs(controller, "issue-update", [
    "--issue",
    key,
    "--status",
    "done",
    "--reason",
    outcome,
  ]);
  if (closed.code !== 0) {
    throw new Error(
      `dispatch issue-update exited ${closed.code}: ${closed.stdout}${closed.stderr}`
    );
  }
}

interface RecordsController {
  readonly session: DaemonController;
  readonly live: DispatchCliLive;
  readonly listener: DispatchListener;
  readonly controller: string;
  readonly taken: number;
}

function forwardToStack(upstream: string, request: globalThis.Request): Promise<Response> {
  const url = new URL(request.url);
  return fetch(new Request(new URL(url.pathname + url.search, upstream).href, request), {
    decompress: false,
  });
}

async function startCaseDispatch(
  fixture: RecordsFixture,
  directories: DispatchCliDirectories,
  base: string
): Promise<DispatchStack> {
  const accountToken = path.join(directories.state, "envoy-account-token");
  await writeFile(accountToken, `${fixtureSecret("envoy")}\n`, { mode: 0o600 });
  return startDispatchStack({
    work: directories.stack,
    server: await fixture.server(),
    env: { ENVOY_URL: base, ENVOY_ACCOUNT_TOKEN_FILE: accountToken },
  });
}

async function startRecordsController(
  fixture: RecordsFixture,
  directories: DispatchCliDirectories,
  options: {
    readonly register?: NonNullable<StandinHooks["register"]>;
    readonly dispatchURL?: (stack: string) => Promise<string>;
  } = {}
): Promise<RecordsController> {
  const { cleanup, person } = fixture;
  let stack: DispatchStack | undefined;
  const running = (): DispatchStack => {
    if (stack === undefined) throw new Error("the Dispatch stack did not start");
    return stack;
  };
  const live = dispatchCliLive({
    stack: () => stack,
    session: PEER_SESSION,
    person,
    spec: "",
    directories,
  });
  const listener = await dispatchListener(fixture, setup().nats);
  const ready = newHold();
  let sid: string | undefined;
  const session = await startDaemonController(
    fixture,
    {
      ready,
      onRoleClaim: (claimed) => {
        sid = claimed;
      },
      listener: listener.route,
      fault: listener.fault,
      ...(options.register === undefined ? {} : { register: options.register }),
    },
    {
      environment: async (base) => {
        stack = await startCaseDispatch(fixture, directories, base);
        cleanup.push(() => running().stop());
        await live.asPerson("POST", "/api/v1/projects", {
          key: DISPATCH_PROJECT,
          name: "Legion open records",
        });
        return {
          LEGION_ROLE_PROFILE: "rebuilt",
          DISPATCH_URL:
            options.dispatchURL === undefined
              ? running().url
              : await options.dispatchURL(running().url),
          DISPATCH_TOKEN: running().token,
        };
      },
    }
  );
  await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
  const controller = await session.until("the controller role's claim", () => sid);
  ready.release();
  await session.state();
  session.deliver(START_MESSAGE);
  const start = await session.nextTurn("the start turn's model request");
  start.reply("Start procedure done.");
  await session.until("the start turn to settle", async () =>
    (await session.state()).isSettled ? true : undefined
  );
  return { session, live, listener, controller, taken: session.turns.length };
}

export type { ClosedRequest, PersonRequest, RecordsFixture };
export {
  closeRequest,
  createRecordsFixture,
  DISPATCH_PROJECT,
  expectTheRecords,
  fileRequest,
  forwardToStack,
  PEER_SESSION,
  placesOutsideTheReread,
  RELAY_FAILURES_BEFORE_NOTICE,
  REREAD_OFF_EXTENSION,
  recordProof,
  rereadArm,
  rereadIn,
  useControllerDispatchServer,
};
