import { createHash, randomUUID } from "node:crypto";
import { DISPATCH_AGENT_PREFIX, encodeRoleHoldersAnswer } from "@legion/contracts/envoy-native";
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
  natsConnection,
  ompNatsGuard,
  STANDIN_STREAM_ID,
  sendRelayFrame,
} from "@legion/pi-shared/test/omp-harness";
import { settled, until } from "@legion/test-fixtures/wait";
import { headers as natsHeaders } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { z } from "zod";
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

const DISPATCH_PROJECT = PROJECT.toUpperCase();
const PEER_SESSION = "ses-peer-agent";

function useControllerDispatchServer(): () => Promise<string> {
  const server = prebuiltProgram("LEGION_TEST_DISPATCH_SERVER");
  if (server === undefined) return useDispatchServerBuild();
  return async () => server;
}

interface DispatchFixture extends ControllerFixture {
  readonly person: string;
  readonly server: () => Promise<string>;
}

function createDispatchFixture(fixture: DispatchFixture) {
  return {
    dispatchListener: (nats: string) => dispatchListener(fixture, nats),
    startCaseDispatch: (directories: DispatchCliDirectories, listener: DispatchListener) =>
      startCaseDispatch(fixture, directories, listener),
    startDispatchController: (...args: FixtureArgs<Parameters<typeof startDispatchController>>) =>
      startDispatchController(fixture, ...args),
  };
}

interface DispatchListener {
  readonly envoy: string;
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

async function dispatchListener(
  fixture: ControllerFixture,
  nats: string
): Promise<DispatchListener> {
  const { cleanup } = fixture;
  const connection = await natsConnection(connect, nats, "the stand-in listener's frames");
  cleanup.push(() => connection.close());
  await deleteRelayCapturingStreams(connection);
  const encoder = new TextEncoder();
  const registrations = new Map<string, Record<string, unknown>>();
  const sends: { readonly target: string; readonly envelope: Record<string, unknown> }[] = [];
  const holding = new Set<string>();
  const kept = new Map<string, StoredFrame[]>();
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
          payload: encoder.encode(JSON.stringify(envelope)),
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
          const word = message.string();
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
        connection.publish(deliverSubject(sid), JSON.stringify(frame.envelope), {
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
    return undefined;
  };
  const registered = (sid: string): Record<string, unknown> | undefined => registrations.get(sid);
  const presence = (sid: string) => {
    const { dir, title, capabilities } = registered(sid) ?? {};
    return {
      session_id: sid,
      stored_at: Date.now(),
      record: {
        session_id: sid,
        client_instance_id: `the-process-of-${sid}`,
        machine_id: "controller-start-machine",
        host: "controller-start-machine",
        dir: text(dir),
        title: text(title),
        capabilities: Array.isArray(capabilities) ? capabilities : [],
      },
    };
  };
  const store = (subject: string, stored: Record<string, unknown>): void => {
    const target = subject.slice(subject.indexOf(".", DISPATCH_AGENT_PREFIX.length) + 1);
    const envelope = { ...stored, topic: `notifications.agent.${target}` };
    sends.push({ target, envelope });
    const storedAt = new Date().toISOString();
    if (holding.has(target)) {
      sequence += 1;
      kept.set(target, [...(kept.get(target) ?? []), { envelope, seq: sequence, storedAt }]);
    } else {
      setTimeout(() => void relay(target, envelope, storedAt).catch(() => undefined), 0);
    }
  };
  const answerDispatch = (question: string, asked: Record<string, unknown>): Response => {
    const sid = text(asked.session_id);
    switch (question) {
      case "every-session":
        return Response.json([...registrations.keys()].map(presence));
      case "present": {
        const { session_ids } = z.looseObject({ session_ids: z.array(z.string()) }).parse(asked);
        return Response.json(session_ids.filter((id) => registrations.has(id)).map(presence));
      }
      case "read":
        return Response.json({
          outcome: "session",
          session: {
            session_id: sid,
            state: registrations.has(sid) ? "live" : "unknown",
            title: text(registered(sid)?.title),
            capabilities: [],
            last_seen: registrations.has(sid) ? Date.now() : 0,
            handoff: false,
            from_record: false,
          },
        });
      case "resolve":
        return Response.json({ outcome: registrations.has(sid) ? "connected" : "unknown" });
      case "store": {
        const { subject, envelope } = z
          .looseObject({ subject: z.string(), envelope: z.record(z.string(), z.unknown()) })
          .parse(asked);
        store(subject, envelope);
        return Response.json(false);
      }
      case "roles":
        return Response.json({ outcome: "roles", registered: [], unregistered: [] });
      case "role-holders": {
        const group = { number: 1, side: "listener" } as const;
        return new Response(
          encodeRoleHoldersAnswer({
            result: "page",
            holders: [],
            groups: { small: group, rest: group },
            listener_serves_all: true,
            next: null,
          })
        );
      }
      case "follows":
        return Response.json([]);
      default:
        return Response.json(
          {
            error: `the stand-in for Envoy answers no ${question}`,
            reason: "failed",
            retry_after_ms: 0,
          },
          { status: 503 }
        );
    }
  };
  const envoy = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: async (request) =>
      answerDispatch(
        new URL(request.url).pathname.replace("/__envoy/", ""),
        z.record(z.string(), z.unknown()).parse(await request.json())
      ),
  });
  cleanup.push(() => envoy.stop(true));
  return {
    envoy: `http://127.0.0.1:${envoy.port}`,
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

interface DispatchController {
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
  fixture: DispatchFixture,
  directories: DispatchCliDirectories,
  listener: DispatchListener
): Promise<DispatchStack> {
  return startDispatchStack({
    work: directories.stack,
    server: await fixture.server(),
    env: { DISPATCH_TEST_ENVOY_STAND_IN: listener.envoy },
  });
}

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
      environment: async () => {
        stack = await startCaseDispatch(fixture, directories, listener);
        cleanup.push(() => running().stop());
        await live.asPerson("POST", "/api/v2/projects", {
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
