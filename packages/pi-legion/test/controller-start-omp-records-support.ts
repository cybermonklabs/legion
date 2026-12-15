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

const { setup } = ompNatsGuard();

// A person's request to a daemon-launched controller becomes an open Dispatch record, an issue
// with the label `REQUEST_LABEL`, and the first model request after a compaction and after a
// restart holds the controller's job, its open records, and the records closed since its last
// read with their outcomes, with no second message from the person. Dispatch is the real server
// this checkout builds (`startDispatchStack`, on a database of its own), and every write and read
// of the records is that server's: the files and the closes the real `dispatch issue` and
// `dispatch issue-update` make as the controller's session, as a controller keeps its records,
// and the re-read's own reads. A person's message is the real Dispatch's too, sent as a person
// sends it (POST /api/v1/agents/<session>/messages, header identity), and so is the accept the
// session asks Dispatch for before it takes the message as its turn. What stands in is what stands
// in for every controller-start case: the model, whose requests the case reads and answers; the
// daemon; and the Envoy listener, which here also serves the two routes Dispatch delivers a
// message through (`dispatchListener`).
//
// Three requests a person sends, one of them before the controller's start turn, which waits in
// the relay until that turn is over; the controller files each as a labelled issue, closes one as
// done and one as declined; an agent sends a message for its person through Dispatch (its actor's
// `act` names the agent) and an agent's own Envoy message arrives, and neither reaches the model.
// Then, each followed by a prompt of the daemon's:
//   - a compaction, Oh My Pi's own (RPC `compact`), under `compaction.keepRecentTokens: 1`, so the
//     turns that carried the requests are summarized;
//   - a restart of the process that resumes the session (`--resume`), as the daemon resumes its
//     controller's recorded session after a death;
//   - a restart into a new session, as the daemon's controller starts one when it replaces a
//     session, which has no transcript of any request and a session id of its own.
// The first request after each holds the open record in the newest re-read. After the compaction
// it also holds the two closed records with their outcomes, which closed after the read at the
// start; after the resume it holds neither, since they closed before the read it takes its time
// from; and the new session, which holds no read of its own, holds them again from the day before.
// Outside the re-read, the open request's words are in fewer texts after the compaction than
// before it: what carries them there is pi-envoy's reference of what people wrote to the session in
// the last 72 hours, which it reads from Dispatch by the session's id. A new session's id reads
// none of it, so in the new session the re-read, read again from Dispatch by the label, is the one
// path the open request's words come by.
//
// The control is LEGION_TEST_CONTROLLER_REREAD=off, which a person sets by hand (nothing in CI or
// in this repository sets it): an extension loaded after both plugins takes every re-read out of
// each request from the moment the compaction is asked for, as a controller with the re-read
// turned off sends them, and the case fails on the first request after the compaction, by name.
//
// The case needs a real Dispatch, the server Bazel builds from this checkout
// (`useControllerDispatchServer`) or, outside Bazel, one ./cmd/dispatch the file builds with Go,
// and a database on the Postgres DISPATCH_TEST_DATABASE_URL names, so it runs only where
// LEGION_E2E_DISPATCH_STACK=1 says both are there (`dispatchStackEnabled`), beside LEGION_TEST_OMP
// and LEGION_TEST_NATS_URL.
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

/**
 * The control's extension: once the file LEGION_TEST_REREAD_OFF_FROM names exists, each request
 * carries no re-read (a user message whose first text opens with `REREAD_MARKER`).
 */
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

/** The project's key in Dispatch: the daemon's project, as pi-legion names the re-read's project. */
const DISPATCH_PROJECT = PROJECT.toUpperCase();
/** The session of the agent that sends the controller a message for its person. */
const PEER_SESSION = "ses-peer-agent";

/**
 * The Dispatch server a test file's stacks run, as `RecordsFixture.server` takes it. Where the run
 * names one (LEGION_TEST_DISPATCH_SERVER: //packages/pi-legion:bun_test gives it the runfiles path
 * of //packages/envoy/cmd/dispatch, which Bazel builds from this checkout's sources and caches), it
 * is that binary, so no row links a server of its own; elsewhere it is the one ./cmd/dispatch the
 * file builds once with the host go (`useDispatchServerBuild`). A relative path is read under
 * TEST_SRCDIR, and one with no TEST_SRCDIR to read it under throws, naming the variable. Called
 * once per file, at its own module scope, as `useDispatchServerBuild` is.
 */
function useControllerDispatchServer(): () => Promise<string> {
  const given = process.env.LEGION_TEST_DISPATCH_SERVER;
  if (given === undefined || given === "") return useDispatchServerBuild();
  if (path.isAbsolute(given)) return async () => given;
  const runfiles = process.env.TEST_SRCDIR;
  if (runfiles === undefined || runfiles === "") {
    throw new Error(
      `LEGION_TEST_DISPATCH_SERVER is the runfiles path ${JSON.stringify(given)}, and TEST_SRCDIR, which it is read under, is unset`
    );
  }
  const server = path.join(runfiles, given);
  return async () => server;
}

/**
 * What the records cases run on beside the controller harness: the harness's own cleanup list
 * (`ControllerFixture`), on which every step here registers its cleanups, the test file's Dispatch
 * server (`useControllerDispatchServer`), and the person whose requests the cases send.
 */
interface RecordsFixture extends ControllerFixture {
  /** The person the controller's requests come from (`dispatchCliLive`'s `person`). */
  readonly person: string;
  /** The test file's one Dispatch server (`useControllerDispatchServer`): answers the binary. */
  readonly server: () => Promise<string>;
}

function createRecordsFixture(fixture: RecordsFixture) {
  return {
    dispatchListener: (nats: string) => dispatchListener(fixture, nats),
    startCaseDispatch: (directories: DispatchCliDirectories, base: string) =>
      startCaseDispatch(fixture, directories, base),
    startRecordsController: (...args: FixtureArgs<Parameters<typeof startRecordsController>>) =>
      startRecordsController(fixture, ...args),
  };
}

/** The listener routes a real Dispatch delivers a message to a session through. */
interface DispatchListener {
  /** The stand-in's `listener` hook. */
  readonly route: NonNullable<StandinHooks["listener"]>;
  /**
   * Relays `envelope`, as the stream stored it on the session's agent subject, to the session's
   * own consumer after every frame relayed before it, and resolves with the word the session took
   * it with.
   */
  relay(sid: string, envelope: Record<string, unknown>, storedAt?: string): Promise<unknown>;
  /** Every send Dispatch made, in order: its target and the envelope relayed or kept for it. */
  readonly sends: readonly {
    readonly target: string;
    readonly envelope: Record<string, unknown>;
  }[];
  /** The first frame the session did not take, for the stand-in's `fault` hook. */
  fault(): Error | undefined;
  /**
   * From now on keeps each message Dispatch sends to `sid` and relays none of them, as the stream
   * keeps a message for a session whose process died before its consumer relayed it.
   */
  hold(sid: string): void;
  /** Lets later sends go straight to the relay without replaying the frames already kept. */
  resume(sid: string): void;
  /** The frames kept for `sid`, in the order Dispatch sent them, less those a hand-over copied. */
  held(sid: string): readonly StoredFrame[];
  /**
   * Delivers `frame` to `sid`'s own consumer as the listener's relay does, and again, as the next
   * delivery of the same stream sequence, each time the session answers `nak`, for at most
   * `deliveries` deliveries: the listener's redelivery (`relayNakDelayFor` in
   * packages/envoy/cmd/listener/session_relay.go) without its waits. `before` runs ahead of each
   * delivery, given its number from 1.
   */
  deliverUntilSettled(
    sid: string,
    frame: StoredFrame,
    options: {
      readonly deliveries: number;
      readonly before?: (delivery: number) => void | Promise<void>;
    }
  ): SettlingFrame;
  /** Each copy a role claim's hand-over made, in the order the claims arrived. */
  readonly handovers: readonly Handover[];
  /**
   * Holds each delivery of a hand-over copy after its first until `ready` resolves, in place of
   * the listener's own wait before it delivers a frame the session sent back
   * (`relayNakDelayFor`: 1 s, then twice the wait before it). A case gives the moment the
   * session can take the copy, which ends that wait for the listener as surely as its clock does.
   */
  redeliverHandoversWhen(ready: () => Promise<unknown>): void;
}

/** A message the stream stored: its envelope, its sequence and when it stored it. */
interface StoredFrame {
  readonly envelope: Record<string, unknown>;
  readonly seq: number;
  readonly storedAt: string;
}

/** A frame `DispatchListener.deliverUntilSettled` delivers, as its deliveries go. */
interface SettlingFrame {
  /** The session's last word to each delivery so far, in order: `nak` or `done`. */
  readonly answers: readonly string[];
  /** Whether the session answered `done`, or the deliveries the case allowed ran out. */
  readonly settled: boolean;
}

/** The copy of one frame a role claim's hand-over made (`DispatchListener.handovers`). */
interface Handover {
  /** The session the claim names as the one it replaces. */
  readonly from: string;
  /** The claiming session, whose consumer the copy is delivered to. */
  readonly to: string;
  readonly copy: SettlingFrame;
}

/**
 * How many failed deliveries of one frame a session's relay takes before it shows the frame's
 * failure notice in place of the frame and settles it: `RELAY_ATTEMPTS_BEFORE_FAILED` in
 * packages/envoy-client/src/consumer-delivery.ts, which that module does not export.
 */
const RELAY_FAILURES_BEFORE_NOTICE = 3;

/** Envoy's one-line summary of a message (contracts.OneLineSummary in packages/envoy). */
function oneLineSummary(text: string): string {
  const line =
    text
      .split("\n")
      .map((each) => each.replace(/^[ \t\r]+/, ""))
      .find((each) => each.trim() !== "") ?? "";
  const runes = [...line];
  return runes.length <= 160 ? line : `${runes.slice(0, 159).join("")}…`;
}

/**
 * The routes a real Dispatch calls to deliver a person's message to one session, served as the
 * Envoy listener serves them (packages/envoy/cmd/listener): `GET /v1/registry/<session>` answers
 * the session's last registration (`POST /v1/interests/subscribe`, whose capabilities say which
 * delivery modes it takes), and `POST /v1/messages/send` builds the envelope the listener stores
 * (contracts.AgentSendEnvelope: the sender's source, the session's agent subject, the key
 * `agent.<session>.<idempotency key>`, Dispatch's frame as its payload whole), answers it, and
 * relays it to the session's own consumer over the real NATS server after the answer, as the
 * listener's relay hands a stored message on, or keeps it for a session a case holds (`hold`).
 *
 * A role claim that names the session it replaces (`previous_session_id` on `POST /v1/roles/set`)
 * has each frame kept for that session copied to the claimant and delivered there, as the
 * listener's hand-over copies a replaced session's unread direct messages (`handedOver`), and
 * `GET /v1/sessions/<session>/successors` names the claimant from then on, as the listener
 * answers Dispatch (listenerwire.SessionSuccessors). Every other route is the stand-in's.
 */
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
  // The listener's connection probe, which a session answers without reading it as a frame.
  const probe = natsHeaders();
  probe.set(RelayHeader.probe, "1");
  const deliverUntilSettled: DispatchListener["deliverUntilSettled"] = (
    sid,
    frame,
    { deliveries, before }
  ) => {
    const settling: { answers: string[]; settled: boolean } = { answers: [], settled: false };
    const deliverOnce = async (delivered: number): Promise<string> => {
      // A frame published on a deliver subject nobody subscribes is lost without a word, so the
      // relay first asks whether the session holds it, as the listener's probe does.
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
  // The copy the listener's hand-over stores on the successor's agent subject
  // (handOverDirectFrame in packages/envoy/cmd/listener/role_handover.go): the envelope with the
  // successor's subject as its topic and a dedupe key of its own (takenFrameDedupeKey in
  // role_takeover.go), and its event id, sender and payload, Dispatch's delivery among them, as
  // they were.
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
        // Copied once the claim is answered, as the listener hands over once the claim lands.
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
      // The listener names the principal to Dispatch's own identity alone. The stack's agent
      // token proves no session, so Dispatch asks nothing of the principal for a reply made on it
      // (actsForSuccessorPrincipal in packages/envoy/internal/dispatch/api/role_route_reply.go).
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
      // Relayed once this answer is out, on the event loop's next turn and not on a clock: the
      // listener answers a send once the stream stored it, and its relay hands the stored copy on
      // after, so the session's accept of the message never reaches Dispatch ahead of this answer.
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

/** Each text a Messages request's conversation carries, a block at a time; any other block whole. */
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

/** What a request holds of the re-read: each re-read message, in order, and every other text it
 *  carries. */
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

/** A request a person sent the controller: the person's words, and the key of the issue with the
 *  label that the controller filed for it, titled with the words. */
interface PersonRequest {
  readonly words: string;
  readonly key: string;
}

/** A request the controller closed, with the outcome it closed the issue with. */
interface ClosedRequest extends PersonRequest {
  readonly outcome: string;
}

/**
 * Appends `entry`, with the time it was written, as one JSON line to the file
 * LEGION_TEST_CONTROLLER_REREAD_RECORD names, which a person sets by hand to keep what the case
 * read (nothing in CI or in this repository sets it); nothing where it is unset.
 */
async function recordProof(entry: Readonly<Record<string, unknown>>): Promise<void> {
  const file = process.env.LEGION_TEST_CONTROLLER_REREAD_RECORD;
  if (file === undefined || file === "") return;
  await appendFile(file, `${JSON.stringify({ at: new Date().toISOString(), ...entry })}\n`);
}

/** Each place outside the re-read `words` appear in `rest`: the 300 characters before, and the
 *  words. */
function placesOutsideTheReread(rest: string, words: string): string[] {
  return rest
    .split(words)
    .slice(0, -1)
    .map((before) => `${before.slice(-300)}${words}`);
}

/**
 * Holds that `request`, the first model request after `when`, carries a re-read whose open records
 * name `open` and none of `closed`, and whose closed records name each of `closed` with its outcome
 * where `closedShown`, else none of them. Answers the places outside the re-read the open request's
 * words appear in it. With `only`, there are none: the re-read is the one path they came by. What
 * it read is recorded first (`recordProof`), so a failing run keeps it too.
 */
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

/** Files `words` as an issue of the project with the label, as the controller's session files a
 *  person's request with the real CLI, and answers the issue's key. */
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

/** Closes issue `key` with `outcome` as its reason, as the controller's session closes a record
 *  with the real CLI. */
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

/** A daemon-launched controller on a real Dispatch, past its start turn. */
interface RecordsController {
  readonly session: DaemonController;
  readonly live: DispatchCliLive;
  readonly listener: DispatchListener;
  /** The session that claimed the controller role first. */
  readonly controller: string;
  /** The model requests answered so far: the next one is `session.turns[taken]`, and the start
   *  turn's is `session.turns[taken - 1]`. */
  readonly taken: number;
}

/**
 * Forwards `request`, which a case's proxy in front of the Dispatch stack took, to the stack at
 * `upstream`, and answers what the stack answered, as the stack sent it. Dispatch gzips an answer
 * of 1 KiB or more for a caller that takes gzip (`compressAnswers`,
 * packages/envoy/internal/dispatch/api/response_compression.go). Bun's fetch decodes such an answer
 * and keeps its `Content-Encoding: gzip`, so the controller's own fetch would decode it a second
 * time and fail with `ZlibError`; `decompress: false` passes the compressed body on with its
 * header, as the rig's Dispatch proxy does (scripts/skill-scenarios/dispatch-proxy.ts, `forward`).
 */
function forwardToStack(upstream: string, request: globalThis.Request): Promise<Response> {
  const url = new URL(request.url);
  return fetch(new Request(new URL(url.pathname + url.search, upstream).href, request), {
    decompress: false,
  });
}

/**
 * Starts a case's real Dispatch in `directories`, its Envoy listener the stand-in at `base`, on
 * the server the fixture names (`RecordsFixture.server`). Dispatch makes every send to a session on
 * its own identity at the listener, and with none it refuses each send before it calls the
 * listener (`ErrNoListenerIdentity`, packages/envoy/internal/dispatch/envoy/client.go, `Send`), so
 * a person's message would never reach the stand-in. The stack is given an account token file, as
 * a deployment gives Dispatch its projected token and as cmd/dispatch's own tests give theirs
 * (`startDispatchProcessWith`): any token, since the stand-in checks no bearer.
 */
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

/**
 * Starts the controller the daemon launches, as the open-records case does, on a real
 * Dispatch (`startDispatchStack`, in `directories`, on a database of its own, the stand-in its
 * Envoy listener) whose project holds no record yet, and answers its start turn. `register`
 * answers the controller's registrations in place of the fixture. `dispatchURL` makes the URL the
 * controller is given as DISPATCH_URL from the stack's own, which it is given otherwise.
 */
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
