import { createHash, randomUUID } from "node:crypto";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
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
import { natsConnection, ompNatsGuard } from "@legion/pi-shared/test/omp-harness";
import {
  STAND_IN_ANSWERS,
  STAND_IN_ROLES,
  STAND_IN_SESSION,
  STAND_IN_TOPICS,
  sendMail,
} from "@legion/pi-shared/test/omp-native-mail";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { connect } from "@nats-io/transport-node";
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
    startCaseDispatch: (directories: DispatchCliDirectories, base: string) =>
      startCaseDispatch(fixture, directories, base),
    startDispatchController: (...args: FixtureArgs<Parameters<typeof startDispatchController>>) =>
      startDispatchController(fixture, ...args),
  };
}

interface DispatchListener {
  readonly route: NonNullable<StandinHooks["listener"]>;
  give(sid: string, envelope: Record<string, unknown>, storedAt?: string): Promise<Delivery>;
  readonly sends: readonly {
    readonly target: string;
    readonly envelope: Record<string, unknown>;
  }[];
  fault(): Error | undefined;
  hold(sid: string): void;
  resume(sid: string): void;
  held(sid: string): readonly StoredMessage[];
  readonly handovers: readonly Handover[];
}

interface StoredMessage {
  readonly envelope: Record<string, unknown>;
  readonly storedAt: string;
}

interface Delivery {
  handled(): boolean;
}

interface Handover {
  readonly from: string;
  readonly to: string;
  readonly copy: Promise<Delivery>;
}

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
  const connection = await natsConnection(connect, nats, "the stand-in listener's mail");
  cleanup.push(() => connection.close());
  const presences = new Map<string, Record<string, unknown>>();
  const followed = new Map<string, unknown>();
  const holders = new Map<unknown, string>();
  const sends: { readonly target: string; readonly envelope: Record<string, unknown> }[] = [];
  const holding = new Set<string>();
  const kept = new Map<string, StoredMessage[]>();
  const successors = new Map<string, string[]>();
  const handovers: Handover[] = [];
  const handled = new Set<unknown>();
  let sequence = 0;
  let behind: Promise<unknown> = Promise.resolve();
  let mailFault: Error | undefined;
  const give = (
    sid: string,
    envelope: Record<string, unknown>,
    storedAt = new Date().toISOString()
  ): Promise<Delivery> => {
    sequence += 1;
    const mail = { id: randomUUID(), raw: JSON.stringify(envelope), seq: sequence, storedAt };
    const sent = behind
      .catch(() => undefined)
      .then(async () => {
        await sendMail(connection, sid, mail);
        return { handled: () => handled.has(mail.id) };
      });
    behind = sent;
    sent.catch((error: unknown) => {
      mailFault ??= new Error(
        `the message ${String(envelope.event_id)} never reached ${sid}: ${String(error)}`
      );
    });
    return sent;
  };
  const text = (value: unknown): string => (typeof value === "string" ? value : "");
  const handedOver = ({ envelope }: StoredMessage, successor: string): Record<string, unknown> => {
    const copied = createHash("sha256").update(text(envelope.dedupe_key)).digest("hex");
    return {
      ...envelope,
      topic: `notifications.agent.${successor}`,
      dedupe_key: `agent.takeover.${copied.slice(0, 32)}`,
    };
  };
  const route = (url: URL, body: Record<string, unknown>): Response | undefined => {
    if (url.pathname === STAND_IN_SESSION) {
      presences.set(text(body.session_id), body);
      followed.set(text(body.session_id), body.topics);
      return undefined;
    }
    if (url.pathname === STAND_IN_TOPICS) {
      followed.set(text(body.session_id), body.topics);
      return undefined;
    }
    if (url.pathname === STAND_IN_ANSWERS) {
      if (body.word === "handled") handled.add(body.id);
      return undefined;
    }
    if (url.pathname === STAND_IN_ROLES && body.ask !== "release") {
      const replaced = holders.get(body.role) ?? "";
      const claimant = text(body.session_id);
      holders.set(body.role, claimant);
      if (replaced !== "" && claimant !== "" && replaced !== claimant) {
        successors.set(
          replaced,
          [...new Set([...(successors.get(replaced) ?? []), claimant])].sort()
        );
        const unread = kept.get(replaced) ?? [];
        kept.set(replaced, []);
        setTimeout(() => {
          for (const message of unread) {
            handovers.push({
              from: replaced,
              to: claimant,
              copy: give(claimant, handedOver(message, claimant)),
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
      const registered = presences.get(sid);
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
        topics: followed.get(sid) ?? [],
        roles: [],
        updated_at: now,
        last_seen: now,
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
      kept.set(target, [...(kept.get(target) ?? []), { envelope, storedAt }]);
    } else {
      setTimeout(() => void give(target, envelope, storedAt).catch(() => undefined), 0);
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
    give,
    sends,
    fault: () => mailFault,
    hold: (sid) => {
      holding.add(sid);
    },
    resume: (sid) => {
      holding.delete(sid);
      kept.delete(sid);
    },
    held: (sid) => kept.get(sid) ?? [],
    handovers,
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
  useControllerDispatchServer,
};
