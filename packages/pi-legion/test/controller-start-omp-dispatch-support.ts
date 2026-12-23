import { createHash, randomUUID } from "node:crypto";
import { writeFile } from "node:fs/promises";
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
  STANDIN_STREAM_ID,
  sendRelayFrame,
} from "@legion/pi-shared/test/omp-harness";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled, until } from "@legion/test-fixtures/wait";
import { connect, headers as natsHeaders, StringCodec } from "nats";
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
import { prebuiltProgram } from "./prebuilt";

const { setup } = ompNatsGuard();

/** The controller project's key in Dispatch. */
const DISPATCH_PROJECT = PROJECT.toUpperCase();
/** The session of the agent that sends the controller a message for its person. */
const PEER_SESSION = "ses-peer-agent";

/**
 * The Dispatch server a test file's stacks run, as `DispatchFixture.server` takes it: the one
 * LEGION_TEST_DISPATCH_SERVER names (`prebuiltProgram`; //packages/pi-legion:bun_test names
 * //packages/envoy/cmd/dispatch:dispatch_test_plain, the server with testhooks, which Bazel builds
 * from this checkout's sources and caches), so no row links a server of its own; elsewhere the one
 * ./cmd/dispatch the file builds once with the host go, also with testhooks
 * (`useDispatchServerBuild`). Called once per file, at its own module scope, as
 * `useDispatchServerBuild` is.
 */
function useControllerDispatchServer(): () => Promise<string> {
  const server = prebuiltProgram("LEGION_TEST_DISPATCH_SERVER");
  if (server === undefined) return useDispatchServerBuild();
  return async () => server;
}

/**
 * What the records cases run on beside the controller harness: the harness's own cleanup list
 * (`ControllerFixture`), on which every step here registers its cleanups, the test file's Dispatch
 * server (`useControllerDispatchServer`), and the person whose requests the cases send.
 */
interface DispatchFixture extends ControllerFixture {
  /** The person the controller's requests come from (`dispatchCliLive`'s `person`). */
  readonly person: string;
  /** The test file's one Dispatch server (`useControllerDispatchServer`): answers the binary. */
  readonly server: () => Promise<string>;
}

function createDispatchFixture(fixture: DispatchFixture) {
  return {
    dispatchListener: (nats: string) => dispatchListener(fixture, nats),
    startCaseDispatch: (directories: DispatchCliDirectories, base: string) =>
      startCaseDispatch(fixture, directories, base),
    startDispatchController: (...args: FixtureArgs<Parameters<typeof startDispatchController>>) =>
      startDispatchController(fixture, ...args),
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

/** A daemon-launched controller on a real Dispatch, past its start turn. */
interface DispatchController {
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
 * the server the fixture names (`DispatchFixture.server`). Dispatch makes every send to a session on
 * its own identity at the listener, and with none it refuses each send before it calls the
 * listener (`ErrNoListenerIdentity`, packages/envoy/internal/dispatch/envoy/client.go, `Send`), so
 * a person's message would never reach the stand-in. The stack is given an account token file, as
 * a deployment gives Dispatch its projected token and as cmd/dispatch's own tests give theirs
 * (`startDispatchProcessWith`): any token, since the stand-in checks no bearer.
 */
async function startCaseDispatch(
  fixture: DispatchFixture,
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
 * Starts a controller against the test's real Dispatch server and settles its start turn.
 * `dispatchURL` can put a proxy between the controller and Dispatch.
 */
async function startDispatchController(
  fixture: DispatchFixture,
  directories: DispatchCliDirectories,
  options: {
    readonly register?: NonNullable<StandinHooks["register"]>;
    readonly dispatchURL?: (stack: string) => Promise<string>;
  } = {}
): Promise<DispatchController> {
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
          name: "Legion controller messaging",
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

export {
  createDispatchFixture,
  DISPATCH_PROJECT,
  forwardToStack,
  PEER_SESSION,
  RELAY_FAILURES_BEFORE_NOTICE,
  useControllerDispatchServer,
};
