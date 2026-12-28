import { describe, expect, spyOn, test } from "bun:test";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import type { LedgerState } from "@legion/envoy-client/delivery-ledger";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import { consumerDelivery, projectRefusal } from "@legion/envoy-client/test/subscribe-answer";
import { settled, until } from "@legion/test-fixtures/wait";
import { resolveSubagentTopicRelay, type SubagentTopicTarget } from "../src/envoy-session";
import { newestReplayState } from "../src/missed-messages";
import { peer } from "../test/consumer-delivery-session";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  type PiFixture,
  rowProbe,
  sessionContext,
  settle,
  useExtensionHarness,
} from "../test/extension-harness";
import {
  claimGranted,
  inRow,
  natsState,
  response,
  responseWithRegistration,
  standInFetch,
  TEST_STREAM_ID,
} from "../test/listener-stand-in";
import type { SessionContext, ToolResult } from "../test/stand-in-host";

useExtensionHarness();

const A = "ses_contract_a";
const B = "ses_contract_b";
const T = "notifications.team.contract";
const ALPHA = "contract-alpha";
const BETA = "contract-beta";
const ALPHA_TOPIC = "notifications.team.alpha-desk";
const U = "notifications.team.other";

interface FrameOptions {
  readonly to?: string;
  readonly storedAgoMs?: number;
}

interface Wire {
  readonly path: string;
  readonly method: string;
  readonly sessionID: string;
  readonly topics: readonly string[];
  readonly body: Readonly<Record<string, unknown>>;
  readonly host: string;
}

interface Held {
  readonly reached: Promise<void>;
  readonly at: () => number;
  readonly release: (answer?: () => Response) => void;
}

interface Host {
  readonly fixture: PiFixture;
  readonly context: SessionContext;
  readonly calls: readonly Wire[];
  readonly rows: Map<string, readonly string[]>;
  readonly holders: Map<string, string>;
  readonly unknownReads: Set<string>;
  readonly hold: (match: (call: Wire) => boolean, answer?: () => Response) => Held;
  readonly answer: (match: (call: Wire) => boolean, answer: () => Response) => () => void;
  readonly tool: (name: string, parameters: Record<string, unknown>) => Promise<ToolResult>;
  readonly start: () => Promise<unknown>;
  readonly switchTo: (id: string, reason: "resume" | "new" | "fork") => Promise<unknown>;
  readonly moveTo: (id: string) => void;
  readonly tick: () => void;
  readonly entries: (id: string) => readonly unknown[];
  readonly ledger: (id: string) => LedgerState | undefined;
  readonly branchFor: (id: string, branch: readonly unknown[]) => void;
  readonly frame: (topic: string, label: string, sent?: FrameOptions) => string;
  readonly stop: () => Promise<unknown>;
  readonly removalFrame: (topic: string) => void;
  readonly replies: (inbox: string) => readonly string[];
  readonly shown: (label: string) => number;
  readonly childRelay: (parent: string) => ChildTopics;
}

interface ChildTopics {
  readonly target: SubagentTopicTarget;
  readonly subscribe: (topics: readonly string[]) => Promise<unknown>;
  readonly unsubscribe: (topics: readonly string[]) => Promise<unknown>;
  readonly directAddress: (childID: string) => Promise<string | undefined>;
}

const isRead = (call: Wire, sessionID: string): boolean =>
  call.method === "GET" && call.path === `/v1/interests/${sessionID}`;
const isRegistration = (call: Wire, sessionID: string): boolean =>
  call.path === "/v1/interests/subscribe" && call.sessionID === sessionID;
const isRemoval = (call: Wire, sessionID: string, topic: string): boolean =>
  call.path === "/v1/interests/unsubscribe" &&
  call.sessionID === sessionID &&
  call.topics.includes(topic);
const removals = (host: Host, sessionID: string, topic: string): number =>
  host.calls.filter((call) => isRemoval(call, sessionID, topic)).length;

const listenerFailed = (): Response => Response.json({ error: "listener failed" }, { status: 500 });
const badRequest = (): Response => Response.json({ error: "bad request" }, { status: 400 });

async function withHost<T>(
  options: {
    readonly query: string;
    readonly first: string;
    readonly roleTopics?: Readonly<Record<string, readonly string[]>>;
    readonly subagentDirect?: boolean;
  },
  body: (host: Host) => Promise<T>
): Promise<T> {
  const calls: Wire[] = [];
  const rows = new Map<string, readonly string[]>();
  const holders = new Map<string, string>();
  const unknownReads = new Set<string>();
  const hooks: {
    readonly match: (call: Wire) => boolean;
    readonly answer: (call: Wire) => Promise<Response | undefined>;
    readonly once: boolean;
  }[] = [];
  let hostID = options.first;
  const transcripts = new Map<string, unknown[]>();
  const branches = new Map<string, readonly unknown[]>();
  const transcript = (id: string): unknown[] => {
    let entries = transcripts.get(id);
    if (entries === undefined) {
      entries = [{ type: "custom", customType: "session-note", data: {} }];
      transcripts.set(id, entries);
    }
    return entries;
  };
  const registered = (call: Wire, input: string | URL | Request, init?: RequestInit): Response =>
    options.subagentDirect === true
      ? response({
          session_id: call.sessionID,
          machine_id: "test",
          dir: call.body.dir,
          topics: call.topics,
          delivery: consumerDelivery(call.sessionID, { streamID: TEST_STREAM_ID }),
          subagent_direct: true,
        })
      : responseWithRegistration(input, init, {});
  const standard = (call: Wire, input: string | URL | Request, init?: RequestInit): Response => {
    if (call.path === "/v1/interests/subscribe") {
      rows.set(call.sessionID, [...new Set([...(rows.get(call.sessionID) ?? []), ...call.topics])]);
      return registered(call, input, init);
    }
    if (call.path === "/v1/interests/unsubscribe") {
      rows.set(
        call.sessionID,
        (rows.get(call.sessionID) ?? []).filter((topic) => !call.topics.includes(topic))
      );
      return response({});
    }
    if (call.method === "GET" && call.path.startsWith("/v1/interests/")) {
      if (unknownReads.has(call.sessionID)) return listenerFailed();
      return response({
        session_id: call.sessionID,
        machine_id: "test",
        dir: "/tmp",
        topics: rows.get(call.sessionID) ?? [],
      });
    }
    if (call.path === "/v1/roles/set") {
      const role = String(call.body.role);
      holders.set(role, call.sessionID);
      return claimGranted(call.sessionID, role);
    }
    if (call.method === "GET" && call.path.startsWith("/v1/roles/")) {
      const role = decodeURIComponent(call.path.slice("/v1/roles/".length));
      const holder = holders.get(role);
      return holder === undefined
        ? Response.json({ error: "no live holder" }, { status: 404 })
        : response({ role, holder, last_seen: 1, state: "live" });
    }
    return responseWithRegistration(input, init, {});
  };
  globalThis.fetch = standInFetch(async (input, init) => {
    const url = new URL(input.toString());
    const method = init?.method ?? "GET";
    const parsed: Record<string, unknown> =
      typeof init?.body === "string" ? JSON.parse(init.body) : {};
    const sessionID =
      method === "GET" && url.pathname.startsWith("/v1/interests/")
        ? decodeURIComponent(url.pathname.slice("/v1/interests/".length))
        : String(parsed.session_id ?? "");
    const call: Wire = {
      path: url.pathname,
      method,
      sessionID,
      topics: Array.isArray(parsed.topics) ? parsed.topics.map(String) : [],
      body: parsed,
      host: hostID,
    };
    calls.push(call);
    const index = hooks.findIndex((hook) => hook.match(call));
    if (index >= 0) {
      const hook = hooks[index];
      if (hook !== undefined) {
        if (hook.once) hooks.splice(index, 1);
        const answered = await hook.answer(call);
        if (answered !== undefined) {
          if (answered.ok) standard(call, input, init);
          return call.path === "/v1/interests/subscribe" && answered.ok
            ? registered(call, input, init)
            : answered;
        }
      }
    }
    return standard(call, input, init);
  });
  const draws = spyOn(Math, "random").mockReturnValue(0);
  try {
    if (options.roleTopics !== undefined) {
      process.env.ENVOY_ROLE_TOPICS = JSON.stringify(options.roleTopics);
    }
    const boot = async (query: string) => {
      const { default: envoyExtension }: EnvoyModule = await import(
        `./envoy.ts?role-contract-${query}`
      );
      const fixture = createPi();
      const intervals: (() => void)[] = [];
      const base = sessionContext(options.first);
      const context: SessionContext = {
        ...base,
        sessionManager: {
          ...base.sessionManager,
          getSessionId: () => hostID,
          getSessionFile: () => `/tmp/${hostID}.jsonl`,
          getBranch: () => branches.get(hostID) ?? transcript(hostID),
          getEntries: () => transcript(hostID),
        },
        setInterval: (run) => {
          intervals.push(run);
        },
      };
      await envoyExtension({
        ...fixture.pi,
        appendEntry: (customType, data) => {
          fixture.pi.appendEntry(customType, data);
          const entry = { type: "custom", customType, data };
          transcript(hostID).push(entry);
          const branch = branches.get(hostID);
          if (branch !== undefined) branches.set(hostID, [...branch, entry]);
        },
      });
      return { fixture, context, intervals };
    };
    const instance = await boot(options.query);
    const replies = (inbox: string): readonly string[] =>
      natsState.published
        .filter((published) => published.subject === inbox)
        .map((published) => new TextDecoder().decode(published.data));
    let frames = 0;
    const push = (subject: string, data: string, sent: FrameOptions = {}): string => {
      const relay = natsState.controls.get(deliverSubject(sent.to ?? hostID));
      if (relay === undefined) throw new Error("the session's relay subject was never open");
      frames += 1;
      const inbox = `_INBOX.contract.${options.query}.${frames}`;
      relay.push(data, inbox, {
        [RelayHeader.subject]: subject,
        [RelayHeader.streamSeq]: String(frames),
        [RelayHeader.streamID]: TEST_STREAM_ID,
        [RelayHeader.delivered]: "1",
        [RelayHeader.storedAt]: new Date(Date.now() - (sent.storedAgoMs ?? 0)).toISOString(),
      });
      return inbox;
    };
    const host: Host = {
      get fixture() {
        return instance.fixture;
      },
      get context() {
        return instance.context;
      },
      calls,
      rows,
      holders,
      unknownReads,
      hold: (match, answer) => {
        const reached = Promise.withResolvers<void>();
        const released = Promise.withResolvers<(() => Response) | undefined>();
        let at = -1;
        hooks.push({
          match,
          once: true,
          answer: async (call) => {
            at = calls.indexOf(call);
            reached.resolve();
            const given = await released.promise;
            return (given ?? answer)?.();
          },
        });
        return {
          reached: reached.promise,
          at: () => at,
          release: (given) => released.resolve(given),
        };
      },
      answer: (match, answer) => {
        const hook = { match, once: false, answer: async () => answer() };
        hooks.push(hook);
        return () => {
          const at = hooks.indexOf(hook);
          if (at >= 0) hooks.splice(at, 1);
        };
      },
      tool: (name, parameters) => {
        const found = instance.fixture.tools.find((each) => each.name === name);
        if (found === undefined) throw new Error(`${name} was not registered`);
        return found.execute("", parameters);
      },
      start: () =>
        Promise.resolve(instance.fixture.handlers.get("session_start")?.({}, instance.context)),
      switchTo: (id, reason) => {
        hostID = id;
        return Promise.resolve(
          instance.fixture.handlers.get("session_switch")?.({ reason }, instance.context)
        );
      },
      stop: () =>
        Promise.resolve(instance.fixture.handlers.get("session_shutdown")?.({}, instance.context)),
      moveTo: (id) => {
        hostID = id;
      },
      tick: () => {
        const heartbeat = instance.intervals[0];
        if (heartbeat === undefined) throw new Error("no heartbeat was registered");
        heartbeat();
      },
      entries: (id) => transcript(id),
      ledger: (id) => newestReplayState(transcript(id)),
      branchFor: (id, branch) => {
        branches.set(id, branch);
      },
      frame: (topic, label, sent) =>
        push(topic, JSON.stringify({ ...JSON.parse(peer(label)), topic }), sent),
      removalFrame: (topic) => {
        const by = { kind: "user", id: "alice" };
        const agent = `notifications.agent.${hostID}`;
        push(
          agent,
          JSON.stringify({
            source: "dispatch",
            topic: agent,
            payload: JSON.stringify({
              issue_key: "LEGION-1",
              type: "subscription.removed",
              actor: by,
              notify: true,
              payload: { session_id: hostID, by, topics: [topic] },
            }),
          })
        );
      },
      replies,
      shown: (label) =>
        instance.fixture.deliveries.filter(
          (delivery) =>
            delivery.customType === "envoy-message" &&
            delivery.content.includes(`peer message ${label}`)
        ).length,
      childRelay: (parent) => {
        const relay = resolveSubagentTopicRelay(`/tmp/${parent}/Scout.jsonl`, "ses_child");
        if (relay === undefined) throw new Error(`${parent} has no child topic relay`);
        const target: SubagentTopicTarget = {
          topics: new Map(),
          open: () => true,
          deliver: () => undefined,
        };
        return {
          target,
          subscribe: (topics) => relay.subscribe(target, topics),
          unsubscribe: (topics) => relay.unsubscribe(target, topics),
          directAddress: (childID) => relay.directAddress(target, childID),
        };
      },
    };
    return await body(host);
  } finally {
    draws.mockRestore();
    delete process.env.ENVOY_ROLE_TOPICS;
  }
}

interface RecoveryRead {
  readonly answer: () => Promise<number>;
}

const heldRead = async (host: Host, sessionID: string): Promise<RecoveryRead> => {
  host.unknownReads.delete(sessionID);
  const read = host.hold((call) => isRead(call, sessionID));
  const from = host.calls.length;
  host.tick();
  await settled(`the recovery's read of ${sessionID}'s row`, read.reached);
  const registration = host.hold((call) => isRegistration(call, sessionID));
  return {
    answer: async () => {
      read.release();
      await settle();
      const reads = host.calls.slice(from).filter((call) => isRead(call, sessionID)).length;
      registration.release();
      return reads;
    },
  };
};

describe("the role contract on today's code", () => {
  describe("K1: a read whose session got an addressed change after it began arrives not current", () => {
    test(
      "a follow-ledger write during a recovery voids that recovery's read",
      inRow(() =>
        withHost({ query: "k1-ledger-write", first: A }, async (host) => {
          host.unknownReads.add(A);
          await host.start();
          const registration = host.hold(
            (call) => isRegistration(call, A) && call.topics.includes(T),
            badRequest
          );
          const subscribing = host.tool("envoy_subscribe", { topics: [T] });
          await settled("the subscribe tool's registration", registration.reached);
          const read = await heldRead(host, A);
          registration.release();
          const answer = await settled("the subscribe tool's answer", subscribing);
          expect(answer.details.registrationError).toBeDefined();
          expect(await read.answer()).toBe(2);
        })
      )
    );

    test(
      "a child's subscribe during a recovery voids that recovery's read",
      inRow(() =>
        withHost({ query: "k1-child-subscribe", first: A }, async (host) => {
          host.unknownReads.add(A);
          await host.start();
          const child = host.childRelay(A);
          const read = await heldRead(host, A);
          const subscribing = child.subscribe([T]);
          await settle();
          expect(await read.answer()).toBe(2);
          await settled("the child's subscribe", subscribing);
        })
      )
    );

    test(
      "a child's direct address during a recovery voids that recovery's read",
      inRow(() =>
        withHost({ query: "k1-child-direct", first: A, subagentDirect: true }, async (host) => {
          host.unknownReads.add(A);
          await host.start();
          await host.tool("envoy_subscribe", { topics: [T] });
          const child = host.childRelay(A);
          const read = await heldRead(host, A);
          const opening = child.directAddress("ses_child");
          await settle();
          expect(await read.answer()).toBe(2);
          expect(await settled("the child's direct address", opening)).toBe(
            "subagent~c2VzX2NvbnRyYWN0X2E~ses_child"
          );
        })
      )
    );

    test(
      "a child's unsubscribe during a recovery voids that recovery's read",
      inRow(() =>
        withHost({ query: "k1-child-unsubscribe", first: A }, async (host) => {
          host.unknownReads.add(A);
          await host.start();
          const child = host.childRelay(A);
          await child.subscribe([T]);
          const read = await heldRead(host, A);
          const removal = host.hold((call) => isRemoval(call, A, T));
          const unsubscribing = child.unsubscribe([T]);
          await settled("the child's release", removal.reached);
          expect(await read.answer()).toBe(2);
          removal.release();
          await settled("the child's unsubscribe", unsubscribing);
        })
      )
    );

    test(
      "a child release answered during a recovery voids that recovery's read",
      inRow(() =>
        withHost({ query: "k1-child-release-answer", first: A }, async (host) => {
          host.unknownReads.add(A);
          await host.start();
          const child = host.childRelay(A);
          await child.subscribe([T]);
          const removal = host.hold((call) => isRemoval(call, A, T));
          const unsubscribing = child.unsubscribe([T]);
          await settled("the child's release", removal.reached);
          const read = await heldRead(host, A);
          removal.release();
          await settle();
          expect(await read.answer()).toBe(2);
          await settled("the child's unsubscribe", unsubscribing);
        })
      )
    );

    test(
      "a role move off a held role during a recovery voids that recovery's read",
      inRow(() =>
        withHost(
          { query: "k1-role-move", first: A, roleTopics: { [ALPHA]: [ALPHA_TOPIC] } },
          async (host) => {
            host.unknownReads.add(A);
            await host.start();
            await host.tool("envoy_role_set", { role: ALPHA });
            const read = await heldRead(host, A);
            const removal = host.hold((call) => isRemoval(call, A, ALPHA_TOPIC));
            const moving = host.tool("envoy_role_set", { role: BETA });
            await settled("the release of alpha's topics", removal.reached);
            expect(await read.answer()).toBe(2);
            removal.release();
            await settled("the move to beta", moving);
          }
        )
      )
    );

    const removalSetUp = {
      envoy_unsubscribe: (host: Host) => host.tool("envoy_subscribe", { topics: [T] }),
      "a replayed removal": (host: Host) => host.tool("envoy_subscribe", { topics: [T] }),
      "a role move's closeSubjects": (host: Host) => host.tool("envoy_role_set", { role: ALPHA }),
    };
    const removalStart = {
      envoy_unsubscribe: (host: Host) => {
        void host.tool("envoy_unsubscribe", { topics: [T] });
      },
      "a replayed removal": (host: Host) => host.removalFrame(T),
      "a role move's closeSubjects": (host: Host) => {
        void host.tool("envoy_role_set", { role: BETA });
      },
    };
    test.each([
      ["envoy_unsubscribe", T, "succeeds", 2],
      ["envoy_unsubscribe", T, "fails", 1],
      ["a replayed removal", T, "succeeds", 2],
      ["a replayed removal", T, "fails", 1],
      ["a role move's closeSubjects", ALPHA_TOPIC, "succeeds", 2],
      ["a role move's closeSubjects", ALPHA_TOPIC, "fails", 1],
    ] as const)(
      "a removal answer voids a recovery's read only when it succeeds: %s, %s %s",
      (kind, topic, outcome, reads) =>
        inRow(() =>
          withHost(
            {
              query: `k1-removal-${kind.replaceAll(/\W+/g, "-")}-${outcome}`,
              first: A,
              roleTopics: { [ALPHA]: [ALPHA_TOPIC] },
            },
            async (host) => {
              host.unknownReads.add(A);
              await host.start();
              await removalSetUp[kind](host);
              const removal = host.hold(
                (call) => isRemoval(call, A, topic),
                outcome === "succeeds" ? () => response({}) : badRequest
              );
              removalStart[kind](host);
              await settled("the removal", removal.reached);
              await settle();
              const read = await heldRead(host, A);
              removal.release();
              await settle();
              expect(await read.answer()).toBe(reads);
            }
          )
        )()
    );
  });

  describe("K2: a stopped or abandoned task's later steps are refused", () => {
    test(
      "a role move whose claim is answered after the stop began takes no later step",
      inRow(() =>
        withHost(
          { query: "k2-stopped-move", first: A, roleTopics: { [ALPHA]: [ALPHA_TOPIC] } },
          async (host) => {
            await host.start();
            const claim = host.hold(
              (call) => call.path === "/v1/roles/set" && call.body.role === ALPHA
            );
            const setting = host.tool("envoy_role_set", { role: ALPHA }).then(
              (result) => `answered: ${result.content[0]?.text}`,
              (error: unknown) => `refused: ${String(error)}`
            );
            await settled("the claim of alpha", claim.reached);
            const stopping = host.stop();
            await settle();
            const from = host.calls.length;
            claim.release();
            expect(await settled("the role move's answer", setting)).toBe(
              `answered: this session is stopping, so it claims no role: role ${ALPHA} is not held here`
            );
            await settled("the stop", stopping);
            expect(host.calls.slice(from).filter((call) => isRegistration(call, A))).toEqual([]);
          }
        )
      )
    );
  });

  describe("K3: a removal the module asks for is either sent or stays owed", () => {
    test(
      "an envoy_unsubscribe queued while the host moved away is still sent, once",
      inRow(() =>
        withHost({ query: "k3-queued-unsubscribe", first: A }, async (host) => {
          await host.start();
          await host.tool("envoy_subscribe", { topics: [T] });
          const child = host.childRelay(A);
          const registration = host.hold(
            (call) => isRegistration(call, A) && call.topics.includes(T)
          );
          const childSubscribing = child.subscribe([T]).catch(() => undefined);
          await settled("the child's registration", registration.reached);
          const unsubscribing = host.tool("envoy_unsubscribe", { topics: [T] });
          await settle();
          expect(removals(host, A, T)).toBe(0);
          host.moveTo(B);
          registration.release(badRequest);
          await settled("the child's subscribe", childSubscribing);
          const answer = await settled("the unsubscribe", unsubscribing);
          expect(
            host.calls.filter((call) => isRemoval(call, A, T)).map((call) => call.host)
          ).toEqual([B]);
          expect(answer.details.removed).toEqual([T]);
        })
      )
    );

    test(
      "a child release whose parent closes before it is sent stays owed and is sent once the parent is open",
      inRow(() =>
        withHost({ query: "k3-child-owed", first: A }, async (host) => {
          await host.start();
          const child = host.childRelay(A);
          await child.subscribe([T]);
          const registration = host.hold(
            (call) => isRegistration(call, A) && call.topics.includes(U)
          );
          const subscribing = host.tool("envoy_subscribe", { topics: [U] });
          await settled("a registration on the wire", registration.reached);
          const unsubscribing = child.unsubscribe([T]);
          await settle();
          host.moveTo(B);
          registration.release();
          await settled("the child's unsubscribe", unsubscribing);
          await settled("the subscribe", subscribing);
          expect(removals(host, A, T)).toBe(0);
          host.moveTo(A);
          host.tick();
          await until(
            "the owed child release",
            rowProbe(() => removals(host, A, T) === 1)
          );
          host.tick();
          await settle();
          expect(removals(host, A, T)).toBe(1);
        })
      )
    );
  });

  describe("K4: an owed child release stays owed until a successful answer", () => {
    test(
      "a failed child release stays owed across a host move until a release succeeds",
      inRow(() =>
        withHost({ query: "k4-host-move", first: A }, async (host) => {
          await host.start();
          const child = host.childRelay(A);
          await child.subscribe([T]);
          const failing = host.answer((call) => isRemoval(call, A, T), badRequest);
          await child.unsubscribe([T]).catch(() => undefined);
          failing();
          expect(host.ledger(A)?.unfollowed).toContain(T);
          host.moveTo(B);
          host.tick();
          await settle();
          host.moveTo(A);
          host.tick();
          await until(
            "the owed release after the move back",
            rowProbe(() => removals(host, A, T) === 2)
          );
          await until(
            "the release written to A's ledger",
            rowProbe(() => !(host.ledger(A)?.unfollowed ?? []).includes(T))
          );
          host.tick();
          await settle();
          expect(removals(host, A, T)).toBe(2);
        })
      )
    );

    test(
      "a failed child release stays owed across a switch until a release succeeds",
      inRow(() =>
        withHost({ query: "k4-switch", first: A }, async (host) => {
          await host.start();
          const child = host.childRelay(A);
          await child.subscribe([T]);
          const failing = host.answer((call) => isRemoval(call, A, T), badRequest);
          await child.unsubscribe([T]).catch(() => undefined);
          failing();
          expect(host.ledger(A)?.unfollowed).toContain(T);
          await host.switchTo(B, "new");
          await host.switchTo(A, "resume");
          await until(
            "the owed release after the resume",
            rowProbe(() => removals(host, A, T) === 2)
          );
          await until(
            "the release written to A's ledger",
            rowProbe(() => !(host.ledger(A)?.unfollowed ?? []).includes(T))
          );
        })
      )
    );

    test(
      "a child that ends while its parent is not open still owes its release in the delivery ledger",
      inRow(() =>
        withHost({ query: "k4-child-ends-closed", first: A }, async (host) => {
          await host.start();
          const child = host.childRelay(A);
          await child.subscribe([T]);
          host.moveTo(B);
          await child.unsubscribe([T]);
          expect(removals(host, A, T)).toBe(0);
          expect(host.ledger(A)?.unfollowed).toContain(T);
          await host.switchTo(B, "new");
          await host.switchTo(A, "resume");
          await until(
            "the owed release after the resume",
            rowProbe(() => removals(host, A, T) === 1)
          );
          await until(
            "the release written to A's ledger",
            rowProbe(() => !(host.ledger(A)?.unfollowed ?? []).includes(T))
          );
        })
      )
    );
  });

  describe("K5: the consumer follows the last accepted set", () => {
    test(
      "a project refusal of a later registration unfollows an accepted topic and keeps its recorded right",
      inRow(() =>
        withHost({ query: "k5-refusal-unfollows", first: A }, async (host) => {
          host.unknownReads.add(A);
          await host.start();
          await host.tool("envoy_subscribe", { topics: [T] });
          expect(host.ledger(A)?.topics).toContain(T);
          host.answer(
            (call) => isRegistration(call, A) && call.topics.includes(T),
            () => Response.json(projectRefusal([T]), { status: 403 })
          );
          host.unknownReads.delete(A);
          const from = host.calls.length;
          host.tick();
          await until(
            "the registration sent again without the refused topic",
            rowProbe(() =>
              host.calls
                .slice(from)
                .some((call) => isRegistration(call, A) && !call.topics.includes(T))
            )
          );
          await settle();
          const inbox = host.frame(T, "k5-refused");
          await until(
            "the frame's answer or its write",
            rowProbe(() => host.replies(inbox).includes("done") || host.shown("k5-refused") > 0)
          );
          await settle();
          expect(host.shown("k5-refused")).toBe(0);
          expect(host.replies(inbox)).toContain("done");
          const next = host.calls.length;
          host.tick();
          await until(
            "the next tick's registration",
            rowProbe(() => host.calls.slice(next).some((call) => isRegistration(call, A)))
          );
          expect(
            host.calls.slice(next).find((call) => isRegistration(call, A))?.topics
          ).not.toContain(T);
          await settle();
          expect(host.ledger(A)?.topics).toContain(T);
        })
      )
    );
  });

  describe("K6: a frame is written only if the live-right query holds at the write", () => {
    test(
      "a frame that reaches a session's relay after the host moved away is refused and not written",
      inRow(() =>
        withHost({ query: "k6-relay-closed", first: A }, async (host) => {
          await host.start();
          await host.tool("envoy_subscribe", { topics: [T] });
          host.moveTo(B);
          const inbox = host.frame(T, "k6-closed", { to: A });
          await until(
            "the frame's answer",
            rowProbe(() => host.replies(inbox).length > 0)
          );
          await settle();
          expect(host.shown("k6-closed")).toBe(0);
          expect(host.replies(inbox)).toEqual(["received", "refused:switch", "nak"]);
        })
      )
    );

    test(
      "a frame stored before its topic was followed is answered done and not written",
      inRow(() =>
        withHost({ query: "k6-follow-clock", first: A }, async (host) => {
          await host.start();
          await host.tool("envoy_subscribe", { topics: [T] });
          const inbox = host.frame(T, "k6-old", { storedAgoMs: 3_600_000 });
          await until(
            "the frame's answer",
            rowProbe(() => host.replies(inbox).includes("done"))
          );
          await settle();
          expect(host.shown("k6-old")).toBe(0);
        })
      )
    );
  });
});
