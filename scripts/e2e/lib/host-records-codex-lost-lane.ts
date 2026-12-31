import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import {
  createServer,
  type ClientRequest,
  type IncomingMessage,
  request as requestTo,
  type Server,
  type ServerResponse,
} from "node:http";
import type { AddressInfo } from "node:net";
import { join } from "node:path";
import { asSetup, premise } from "./host-records-codex-code-mode";
import { type CodexHost, marker } from "./host-records-codex-host";
import type { CodexModelRequest } from "./host-records-codex-model";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { endHost, type Json, record, Refusal, until } from "./host-records-runtime";

/** Matches packages/envoy-client/src/host/follows.ts FOLLOW_CLOCK_ALLOWANCE_MS. */
const FOLLOW_CLOCK_ALLOWANCE_MS = 2_000;

type SubscribeCapture = {
  requestedAt: number;
  at: number;
  session: string;
  rawTopics: string[];
  topics: string[];
  status: number;
  warnings: string[];
};

type RoleSetCapture = {
  requestedAt: number;
  at: number;
  path: string;
  session: string;
  role: string;
  soft: boolean;
  status: number;
  claimed: boolean;
  holder?: string;
  warnings: string[];
};

type RoleReadCapture = {
  requestedAt: number;
  at: number;
  role: string;
  status: number;
  holder?: string;
};

type PublishedPost = {
  topic: string;
  words: string;
  eventId: string;
  data: string;
  recipients: number | null;
  recipientsConnected: number | null;
};

function firstHeader(delivery: Json, name: string): string {
  const value = [delivery.headers?.[name]].flat()[0];
  premise(typeof value === "string" && value.length > 0, `Delivery is missing header ${name}`);
  return value;
}

function parseJson(raw: Buffer): Json | undefined {
  if (raw.length === 0) return undefined;
  try {
    return JSON.parse(raw.toString("utf8")) as Json;
  } catch {
    return undefined;
  }
}

function stringList(value: unknown): string[] {
  return Array.isArray(value) ? value.filter((item): item is string => typeof item === "string") : [];
}

/**
 * Purely transparent HTTP observer between Host A and the real rig listener.
 * Forwards every request and response unmodified; never holds, drops, or forges answers.
 */
let nextLostLaneGateOctet = 16;
class ListenerGate {
  readonly subscribes: SubscribeCapture[] = [];
  readonly roleSets: RoleSetCapture[] = [];
  readonly roleReads: RoleReadCapture[] = [];
  private readonly onward = new Set<ClientRequest>();
  private readonly server: Server;
  private failure?: unknown;
  private address = "";

  private constructor(
    readonly target: string,
    readonly evidence: string
  ) {
    this.server = createServer((request, answer) => {
      void this.take(request, answer).catch((error: unknown) => {
        this.failure = error;
        record(this.evidence, { at: Date.now(), kind: "gate-error", error: String(error) });
        answer.destroy(error instanceof Error ? error : undefined);
      });
    });
  }

  static async open(target: string, evidence: string): Promise<ListenerGate> {
    const gate = new ListenerGate(target, evidence);
    const ready = Promise.withResolvers<void>();
    gate.server.once("error", (error) => {
      gate.failure = error;
      ready.reject(error);
    });
    nextLostLaneGateOctet += 1;
    premise(nextLostLaneGateOctet <= 32, "The stack names no further address for a route to the listener");
    const host = `127.0.0.${nextLostLaneGateOctet}`;
    const port = Number(new URL(target).port);
    premise(Number.isInteger(port) && port > 0 && port <= 65_535, `Invalid listener port in ${target}`);
    gate.server.listen(port, host, ready.resolve);
    await ready.promise;
    gate.server.unref();
    gate.address = `http://${host}:${(gate.server.address() as AddressInfo).port}`;
    return gate;
  }

  route(host: CodexHost): void {
    const path = join(host.home, ".config", "legion", "envoy.json");
    const config = JSON.parse(readFileSync(path, "utf8")) as Json;
    premise(config.envoy.url === this.target, "ListenerGate would replace an unexpected listener URL");
    config.envoy.url = this.address;
    writeFileSync(path, JSON.stringify(config), { mode: 0o600 });
  }

  checkHealthy(): void {
    if (this.failure !== undefined) premise(false, `ListenerGate failed: ${String(this.failure)}`);
  }

  close(): void {
    for (const request of this.onward) request.destroy();
    this.server.closeAllConnections();
    this.server.close();
  }

  private async take(request: IncomingMessage, answer: ServerResponse): Promise<void> {
    const target = new URL(request.url ?? "/", this.target);
    assert.equal(target.origin, new URL(this.target).origin);
    const reqChunks: Buffer[] = [];
    try {
      for await (const chunk of request) reqChunks.push(Buffer.from(chunk));
    } catch {
      return;
    }
    const reqBody = Buffer.concat(reqChunks);
    const requestedAt = Date.now();
    const method = request.method ?? "GET";
    const pathname = target.pathname;

    const onward = requestTo(
      target,
      {
        method,
        headers: { ...request.headers, host: target.host, "content-length": reqBody.length },
      },
      (response) => {
        const resChunks: Buffer[] = [];
        response.on("data", (chunk: Buffer | string) => {
          resChunks.push(typeof chunk === "string" ? Buffer.from(chunk) : chunk);
        });
        response.on("end", () => {
          this.observe(
            requestedAt,
            method,
            pathname,
            reqBody,
            response.statusCode ?? 0,
            Buffer.concat(resChunks)
          );
        });
        response.on("error", (error) => {
          if (!answer.destroyed) this.failure = error;
          answer.destroy(error);
        });
        if (answer.destroyed) {
          response.destroy();
          return;
        }
        answer.writeHead(response.statusCode ?? 502, response.headers);
        response.pipe(answer);
      }
    );
    this.onward.add(onward);
    onward.once("close", () => this.onward.delete(onward));
    onward.on("error", (error) => {
      if (!answer.destroyed) this.failure = error;
      record(this.evidence, { at: Date.now(), kind: "onward-error", path: pathname, error: String(error) });
      answer.destroy(error);
    });
    answer.once("close", () => onward.destroy());
    onward.end(reqBody);
  }

  private observe(
    requestedAt: number,
    method: string,
    pathname: string,
    reqBody: Buffer,
    status: number,
    resBody: Buffer
  ): void {
    const at = Date.now();
    const sent = parseJson(reqBody);
    const received = parseJson(resBody);
    if (method === "POST" && pathname === "/v1/interests/subscribe" && sent !== undefined) {
      const rawTopics = stringList(sent.topics);
      const capture: SubscribeCapture = {
        requestedAt,
        at,
        session: typeof sent.session_id === "string" ? sent.session_id : "",
        rawTopics,
        topics: rawTopics
          .map((topic) => (topic.startsWith("notifications.") ? topic : `notifications.${topic}`))
          .sort(),
        status,
        warnings: stringList(received?.warnings),
      };
      this.subscribes.push(capture);
      record(this.evidence, { kind: "subscribe", ...capture });
      return;
    }
    if (
      method === "POST" &&
      (pathname === "/v1/roles/set" || pathname === "/v1/roles/set-if-holder") &&
      sent !== undefined
    ) {
      const capture: RoleSetCapture = {
        requestedAt,
        at,
        path: pathname,
        session: typeof sent.session_id === "string" ? sent.session_id : "",
        role: typeof sent.role === "string" ? sent.role : "",
        soft: sent.soft === true,
        status,
        claimed: status >= 200 && status < 300,
        ...(typeof received?.holder === "string" ? { holder: received.holder } : {}),
        warnings: stringList(received?.warnings),
      };
      this.roleSets.push(capture);
      record(this.evidence, { kind: "role-set", ...capture });
      return;
    }
    if (method === "GET" && pathname.startsWith("/v1/roles/")) {
      const role = decodeURIComponent(pathname.slice("/v1/roles/".length));
      const capture: RoleReadCapture = {
        requestedAt,
        at,
        role,
        status,
        ...(typeof received?.holder === "string" ? { holder: received.holder } : {}),
      };
      this.roleReads.push(capture);
      record(this.evidence, { kind: "role-get", ...capture });
    }
  }
}

async function roleHolder(listener: string, role: string): Promise<string | undefined> {
  const response = await asSetup(fetch(`${listener}/v1/roles/${encodeURIComponent(role)}`, {
    signal: AbortSignal.timeout(10_000),
  }));
  if (response.status === 404) return undefined;
  premise(response.ok, `GET /v1/roles/${role}: HTTP ${response.status}`);
  const body = (await asSetup(response.json())) as Json;
  return typeof body.holder === "string" ? body.holder : undefined;
}

async function waitForRoleHolder(listener: string, role: string, expected: string): Promise<void> {
  await asSetup(until(
    `GET /v1/roles/${role} to report holder ${expected}`,
    async () => ((await roleHolder(listener, role)) === expected ? true : undefined),
    60_000
  ));
}

/**
 * Publishes via the real listener's public POST /v1/messages/publish endpoint using an
 * independent driver sender (never self-authored by Host A or Host B, never bypassing auth).
 */
async function publishTopic(
  scenarios: CodexScenarios,
  topic: string,
  label: string
): Promise<PublishedPost> {
  const words = marker(label);
  const answer = await asSetup(scenarios.relay.post(scenarios.rig.listener, "/v1/messages/publish", {
    source: "agent",
    source_session: "host-records-driver",
    topic,
    message: words,
    idempotency_key: randomUUID(),
  }));
  const { recipients, recipients_connected, ...envelope } = answer;
  premise(
    typeof envelope.event_id === "string" && envelope.event_id.length > 0 &&
      envelope.topic === topic && envelope.payload_summary === words,
    `POST /v1/messages/publish returned no matching top-level envelope for ${topic}`
  );
  return {
    topic,
    words,
    eventId: envelope.event_id,
    data: JSON.stringify(envelope),
    recipients: typeof recipients === "number" ? recipients : null,
    recipientsConnected: typeof recipients_connected === "number" ? recipients_connected : null,
  };
}

function modelRequestsFor(
  scenarios: CodexScenarios,
  host: CodexHost,
  anchor: string,
  words: string
): CodexModelRequest[] {
  return scenarios.model.requests.filter(
    (req) =>
      (req.thread !== null ? req.thread === host.thread : req.whole.includes(anchor)) &&
      req.whole.includes(words)
  );
}

function assertNotHandled(
  scenarios: CodexScenarios,
  host: CodexHost,
  anchor: string,
  post: PublishedPost,
  phase: string
): void {
  assert.equal(host.shown(post.words).length, 0, `${phase}: Host A showed forbidden lost-lane post ${post.words}`);
  assert.equal(
    modelRequestsFor(scenarios, host, anchor, post.words).length,
    0,
    `${phase}: Host A sent forbidden lost-lane post ${post.words} to the model`
  );
  assert.equal(
    scenarios.completions(host, { data: post.data }).length,
    0,
    `${phase}: Host A recorded a completion for forbidden lost-lane post ${post.words}`
  );
}

async function expectTopicDeliveredOnce(
  scenarios: CodexScenarios,
  host: CodexHost,
  anchor: string,
  post: PublishedPost,
  floor: number,
  phase: string
): Promise<Json> {
  await scenarios.shown(host, post.words, 1);
  const delivery = await scenarios.relay.settled(host.id, post.words, floor);
  assert(
    !scenarios.relay.deliveries.slice(floor).some((row) =>
      row.session === host.id && row.data.includes(post.words) &&
      scenarios.relay.answers(row).some(({ data }) => data === "nak")),
    `${phase}: the relay answered nak for ${post.words}`
  );
  assert.equal(
    firstHeader(delivery, "Envoy-Subject"),
    post.topic,
    `${phase}: ${post.words} arrived on an unexpected subject instead of ${post.topic}`
  );
  await scenarios.committed(host, delivery);
  await host.idle();
  const requests = modelRequestsFor(scenarios, host, anchor, post.words);
  assert(
    requests.length >= 1,
    `${phase}: ${post.words} showed on ${host.id} with no real Codex model request`
  );
  assert.equal(
    host.shown(post.words).length,
    1,
    `${phase}: ${post.words} showed ${host.shown(post.words).length} times instead of once`
  );
  return delivery;
}

function assertPrivateLaneOmitted(
  subscribes: readonly SubscribeCapture[],
  lane: string,
  ownTopic: string,
  phase: string
): void {
  assert(subscribes.length > 0, `${phase}: Host A sent no POST /v1/interests/subscribe request`);
  for (const capture of subscribes) {
    assert(
      !capture.topics.includes(lane),
      `${phase}: Host A plugin still requested lost private lane ${lane} in POST /v1/interests/subscribe (topics=${JSON.stringify(capture.topics)}, warnings=${JSON.stringify(capture.warnings)})`
    );
    assert(
      capture.topics.includes(ownTopic),
      `${phase}: Host A plugin dropped independently followed topic ${ownTopic} from POST /v1/interests/subscribe (topics=${JSON.stringify(capture.topics)})`
    );
    const laneWarnings = capture.warnings.filter((warning) => warning.includes(lane));
    assert.equal(
      laneWarnings.length,
      0,
      `${phase}: listener returned private-stream warning for ${lane}: ${JSON.stringify(laneWarnings)}`
    );
  }
}

/**
 * Re-delivers an exact real JetStream-stored frame (captured from the real listener's delivery
 * to Rival B on the same ENVOY_NOTIFICATIONS stream) directly to Host A's relay subject so that
 * removing registration alone cannot hide a missing consumer-side refusal.
 */
async function deliverRealStaleFrameToHost(
  scenarios: CodexScenarios,
  hostA: CodexHost,
  anchorA: string,
  rivalFrame: Json,
  post: PublishedPost,
  endedAt: number,
  phase: string
): Promise<Json> {
  const subject = firstHeader(rivalFrame, "Envoy-Subject");
  const streamId = firstHeader(rivalFrame, "Envoy-Stream-Id");
  const streamSeq = Number(firstHeader(rivalFrame, "Envoy-Stream-Seq"));
  const storedAt = firstHeader(rivalFrame, "Envoy-Stored-At");
  const storedAtMs = Date.parse(storedAt);

  premise(subject === post.topic, `${phase}: rival frame subject did not match ${post.topic}`);
  premise(Number.isInteger(streamSeq) && streamSeq > 0, `${phase}: invalid Envoy-Stream-Seq`);
  premise(
    Number.isFinite(storedAtMs) && storedAtMs > endedAt + FOLLOW_CLOCK_ALLOWANCE_MS,
    `${phase}: stale lane frame storedAt (${storedAt}) is not past endedAt + ${FOLLOW_CLOCK_ALLOWANCE_MS}ms (${new Date(endedAt + FOLLOW_CLOCK_ALLOWANCE_MS).toISOString()})`
  );

  const staleFrame = await asSetup(scenarios.relay.deliverDirectly(hostA.id, rivalFrame.data, {
    subject,
    streamId,
    streamSeq,
    storedAt,
  }));
  await scenarios.relay.done(staleFrame);

  // Confirm no queued/async display of the stale frame slipped into Host A's rollout or model.
  assert.equal(
    hostA.shown(post.words).length,
    0,
    `${phase}: Host A showed a stale private-lane frame after losing controller role (${post.words})`
  );
  assert.equal(
    modelRequestsFor(scenarios, hostA, anchorA, post.words).length,
    0,
    `${phase}: Host A sent a stale private-lane frame to the model (${post.words})`
  );
  assert.equal(
    scenarios.completions(hostA, staleFrame).length,
    0,
    `${phase}: Host A recorded a completion for a refused stale private-lane frame (${post.words})`
  );
  return staleFrame;
}

function recordedLaneEnd(host: CodexHost, lane: string): number | undefined {
  for (const row of host.records().toReversed()) {
    if (row.kind !== "relay-position") continue;
    const ended = row.payload?.ended?.[lane];
    if (typeof ended === "number" && Number.isFinite(ended)) return ended;
  }
  return undefined;
}

function roleStatePath(host: CodexHost): string {
  return join(host.stateDir, "roles", `${encodeURIComponent(host.id)}.json`);
}

/**
 * Real packed Codex proof for lost controller role with an unseen private-lane post and an
 * independently followed-topic post across heartbeat and restart, including direct stale-frame
 * arrival on Host A so neither listener-side drops nor registration removal alone can pass.
 */
export async function codexLostControllerLane(
  scenarios: CodexScenarios,
  dir: string
): Promise<void> {
  const evidence = join(dir, "lost-lane.jsonl");
  const runSuffix = randomUUID().replaceAll("-", "").slice(0, 12);
  // Lowercase alphanumeric project token matching packages/envoy/internal/roles/roles.go PatternString.
  const project = `hr${runSuffix}`;
  const role = `legion-${project}-controller`;
  const lane = `notifications.legion.${project}.controller`;
  const ownTopic = `notifications.team.host-records-own-${runSuffix}`;
  const anchorA = `HOST-RECORDS-LOST-LANE-ANCHOR-A-${runSuffix}`;
  const anchorB = `HOST-RECORDS-LOST-LANE-ANCHOR-B-${runSuffix}`;

  const hostA = await asSetup(Promise.resolve().then(() => scenarios.host(join(dir, "holder"))));
  const hostB = await asSetup(Promise.resolve().then(() => scenarios.host(join(dir, "rival"))));
  const gate = await asSetup(ListenerGate.open(scenarios.rig.listener, join(dir, "listener-gate.jsonl")));

  let releaseMail: (() => Promise<void>) | undefined;
  let failed = true;
  try {
    await asSetup((async () => {
      gate.route(hostA);
      await hostA.start();
      await hostA.prompt(anchorA);
      await hostA.idle();
    })());

    // 1. Host A claims the controller role and follows both the private controller lane and its own topic.
    const beforeClaim = gate.roleSets.length;
    await asSetup(hostA.prompt(`HOST-RECORDS-ROLE:${role}`));
    await waitForRoleHolder(scenarios.rig.listener, role, hostA.id);
    const claimCapture = await asSetup(until(
      "Host A POST /v1/roles/set capture",
      () => {
        gate.checkHealthy();
        return gate.roleSets
          .slice(beforeClaim)
          .find((entry) => entry.session === hostA.id && entry.role === role && entry.claimed);
      },
      30_000
    ));
    premise(existsSync(roleStatePath(hostA)), `Host A persisted no role record at ${roleStatePath(hostA)}`);

    await asSetup(hostA.follow(lane));
    await asSetup(hostA.follow(ownTopic));

    const heldSubscribe = await asSetup(until(
      "Host A POST /v1/interests/subscribe holding both lane and ownTopic",
      () => {
        gate.checkHealthy();
        return gate.subscribes
          .toReversed()
          .find(
            (entry) =>
              entry.session === hostA.id &&
              entry.topics.includes(lane) &&
              entry.topics.includes(ownTopic) &&
              entry.warnings.filter((warning) => warning.includes(lane)).length === 0
          );
      },
      30_000
    ));
    record(evidence, {
      at: Date.now(),
      step: "role-held-and-followed",
      project,
      role,
      lane,
      ownTopic,
      hostA: hostA.id,
      claimCapture,
      heldSubscribe,
    });

    // 2. Live baseline before role loss: both private lane and own topic deliver once with model requests.
    const liveFloor = scenarios.relay.deliveries.length;
    const liveLane = await publishTopic(scenarios, lane, "lost-lane-live-lane");
    premise(liveLane.recipients === 1, `Expected 1 recipient on ${lane} while Host A holds ${role}`);
    const liveOwn = await publishTopic(scenarios, ownTopic, "lost-lane-live-own");
    premise(liveOwn.recipients === 1, `Expected 1 recipient on ${ownTopic}`);

    await asSetup(expectTopicDeliveredOnce(scenarios, hostA, anchorA, liveLane, liveFloor, "live-before-loss"));
    await asSetup(expectTopicDeliveredOnce(scenarios, hostA, anchorA, liveOwn, liveFloor, "live-before-loss"));
    await asSetup(hostA.capture("before-role-loss"));

    // 3. Start Rival B (second real packed Codex session), pause Host A's consumer, and transfer role.
    await asSetup(hostB.start());
    await asSetup(hostB.prompt(anchorB));
    await asSetup(hostB.idle());

    releaseMail = await asSetup(scenarios.relay.holdMail(hostA.id));
    const prelossFloor = scenarios.relay.deliveries.length;
    const unseenLanePreloss = await publishTopic(scenarios, lane, "lost-lane-unseen-before-takeover");
    premise(
      unseenLanePreloss.recipients === 1,
      `Expected 1 recipient (Host A) on ${lane} before Rival B claims ${role}`
    );
    premise(
      !scenarios.relay.deliveries.slice(prelossFloor).some(
        (entry) => entry.session === hostA.id && entry.data.includes(unseenLanePreloss.words)
      ),
      "Host A received the preloss lane post while its mail was paused before takeover"
    );
    record(evidence, {
      at: Date.now(),
      step: "preloss-lane-waiting",
      hostA: hostA.id,
      unseenLanePreloss,
      deliveriesToHostA: 0,
    });
    const beforeTakeoverRoleSets = gate.roleSets.length;
    await asSetup(hostB.prompt(`HOST-RECORDS-ROLE:${role}`));
    await waitForRoleHolder(scenarios.rig.listener, role, hostB.id);
    // Rival B follows the private lane so subsequent legitimate publishes route to Rival B and produce real listener frames.
    await asSetup(hostB.follow(lane));

    // 4. Wait for Host A's heartbeat to detect role loss (soft claim 409 -> endFollowsAt + role file removal).
    const softRefusal = await until(
      "Host A heartbeat soft role re-assertion refusal (409)",
      () => {
        gate.checkHealthy();
        return gate.roleSets
          .slice(beforeTakeoverRoleSets)
          .find(
            (entry) =>
              entry.session === hostA.id &&
              entry.role === role &&
              entry.soft &&
              entry.status === 409 &&
              entry.holder === hostB.id
          );
      },
      60_000
    );

    const endedAt = await until(
      `Host A durable relay-position ended[${lane}]`,
      () => recordedLaneEnd(hostA, lane),
      60_000
    );
    await until(
      `Host A persisted role file ${roleStatePath(hostA)} removal`,
      () => (!existsSync(roleStatePath(hostA)) ? true : undefined),
      30_000
    );

    // Wait for Host A's NEXT outgoing POST /v1/interests/subscribe initiated AFTER softRefusal + endedAt.
    // Asserting Host A's outgoing request body omits `lane` proves plugin-side refusal rather than listener-side drop.
    const settledLossAt = Math.max(softRefusal.at, endedAt);
    const postHeartbeatSubscribes = await until(
      "Host A post-role-loss heartbeat POST /v1/interests/subscribe",
      () => {
        gate.checkHealthy();
        const after = gate.subscribes.filter(
          (entry) => entry.session === hostA.id && entry.requestedAt > settledLossAt
        );
        return after.length > 0 ? after : undefined;
      },
      60_000
    );
    assertPrivateLaneOmitted(postHeartbeatSubscribes, lane, ownTopic, "after-heartbeat");

    // 5. A separate post-loss frame must be stored beyond the ended-follow clock allowance.
    await Bun.sleep(Math.max(0, endedAt + FOLLOW_CLOCK_ALLOWANCE_MS - Date.now()) + 1_000);

    // Publish one unseen private-lane post and one independently followed-topic post while Host A's consumer is paused.
    const hbFloor = scenarios.relay.deliveries.length;
    const unseenLaneHb = await publishTopic(scenarios, lane, "lost-lane-unseen-after-heartbeat");
    premise(
      unseenLaneHb.recipients === 1,
      `Expected only Rival B (1 recipient) for ${lane} after heartbeat, got ${unseenLaneHb.recipients}`
    );
    const rivalHbFrame = await asSetup(expectTopicDeliveredOnce(
      scenarios,
      hostB,
      anchorB,
      unseenLaneHb,
      hbFloor,
      "rival-after-heartbeat"
    ));

    const ownHb = await publishTopic(scenarios, ownTopic, "lost-lane-own-after-heartbeat");
    premise(ownHb.recipients === 1, `Expected 1 recipient (Host A) on ${ownTopic} after heartbeat`);
    for (const pausedPost of [unseenLanePreloss, ownHb]) {
      premise(
        !scenarios.relay.deliveries.slice(prelossFloor).some(
          (entry) => entry.session === hostA.id && entry.data.includes(pausedPost.words)
        ),
        `Host A received ${pausedPost.words} before releasing its paused consumer`
      );
    }
    record(evidence, {
      at: Date.now(),
      step: "pause-held-through-takeover",
      unseenLanePreloss,
      ownHb,
      deliveriesToHostA: 0,
    });

    // Release Host A's paused consumer: own post must deliver once with model request; private lane must not.
    const release = releaseMail;
    await asSetup(release());
    releaseMail = undefined;

    await expectTopicDeliveredOnce(scenarios, hostA, anchorA, ownHb, hbFloor, "hostA-after-heartbeat");
    const listenerPrelossDeliveries = scenarios.relay.deliveries
      .slice(prelossFloor)
      .filter((entry) => entry.session === hostA.id && entry.data.includes(unseenLanePreloss.words));
    assert.equal(
      listenerPrelossDeliveries.length,
      0,
      "Real listener delivered Host A's unseen preloss private-lane post after takeover and release"
    );
    assertNotHandled(scenarios, hostA, anchorA, unseenLanePreloss, "listener-narrowing-after-release");
    const listenerLaneDeliveriesHb = scenarios.relay.deliveries
      .slice(hbFloor)
      .filter((entry) => entry.session === hostA.id && entry.data.includes(unseenLaneHb.words));
    assert.equal(
      listenerLaneDeliveriesHb.length,
      0,
      "Real listener still delivered a lost private-lane frame to Host A after heartbeat"
    );

    // 6. Deliver the exact real JetStream-stored stale lane frame directly to Host A's relay subject.
    const staleHbFrame = await deliverRealStaleFrameToHost(
      scenarios,
      hostA,
      anchorA,
      rivalHbFrame,
      unseenLaneHb,
      endedAt,
      "stale-frame-after-heartbeat"
    );
    // Barrier ensures any erroneously queued turn from the stale frame would flush before checking counts.
    await scenarios.handled(hostA, marker("lost-lane-hb-barrier"));
    for (const forbidden of [unseenLanePreloss, unseenLaneHb]) {
      assertNotHandled(scenarios, hostA, anchorA, forbidden, "after-heartbeat-barrier");
    }
    assert.equal(
      scenarios.completions(hostA, staleHbFrame).length,
      0,
      "after-heartbeat-barrier: Host A recorded a completion for the refused stale frame"
    );
    await asSetup(hostA.capture("after-heartbeat-and-stale-frame"));

    record(evidence, {
      at: Date.now(),
      step: "after-heartbeat-verified",
      hostB: hostB.id,
      softRefusal,
      endedAt,
      postHeartbeatSubscribes,
      unseenLanePreloss,
      listenerPrelossDeliveries: listenerPrelossDeliveries.length,
      unseenLaneHb,
      ownHb,
      staleHbReply: staleHbFrame.reply,
    });

    // 7. Kill Host A and queue one unseen private-lane post and one own followed-topic post across restart.
    await asSetup(hostA.kill());
    const beforeRestartSubscribes = gate.subscribes.length;
    const restartFloor = scenarios.relay.deliveries.length;

    const unseenLaneRestart = await publishTopic(scenarios, lane, "lost-lane-unseen-waiting-restart");
    premise(
      unseenLaneRestart.recipients === 1,
      `Expected only Rival B (1 recipient) for ${lane} while Host A is stopped, got ${unseenLaneRestart.recipients}`
    );
    const rivalRestartFrame = await asSetup(expectTopicDeliveredOnce(
      scenarios,
      hostB,
      anchorB,
      unseenLaneRestart,
      restartFloor,
      "rival-during-restart"
    ));

    const ownRestart = await publishTopic(scenarios, ownTopic, "lost-lane-own-waiting-restart");
    premise(
      ownRestart.recipients === 1,
      `Expected 1 recipient (Host A known session) on ${ownTopic} while Host A is stopped`
    );

    // 8. Resume Host A: startup + post-restart heartbeat registrations must omit lane and keep ownTopic.
    await hostA.resume();
    await expectTopicDeliveredOnce(
      scenarios,
      hostA,
      anchorA,
      ownRestart,
      restartFloor,
      "hostA-after-restart"
    );

    await until(
      "at least two post-restart POST /v1/interests/subscribe calls from Host A (startup + heartbeat)",
      () => {
        gate.checkHealthy();
        const after = gate.subscribes
          .slice(beforeRestartSubscribes)
          .filter((entry) => entry.session === hostA.id);
        return after.length >= 2 ? after : undefined;
      },
      60_000
    );
    const postRestartSubscribes = gate.subscribes
      .slice(beforeRestartSubscribes)
      .filter((entry) => entry.session === hostA.id);
    assertPrivateLaneOmitted(postRestartSubscribes, lane, ownTopic, "after-restart");

    const listenerLaneDeliveriesRestart = scenarios.relay.deliveries
      .slice(restartFloor)
      .filter((entry) => entry.session === hostA.id && entry.data.includes(unseenLaneRestart.words));
    assert.equal(
      listenerLaneDeliveriesRestart.length,
      0,
      "Real listener delivered a lost private-lane frame to Host A after restart"
    );

    // 9. Deliver the exact real JetStream-stored post-restart stale lane frame directly to Host A too.
    const staleRestartFrame = await deliverRealStaleFrameToHost(
      scenarios,
      hostA,
      anchorA,
      rivalRestartFrame,
      unseenLaneRestart,
      endedAt,
      "stale-frame-after-restart"
    );

    // 10. Verify ordinary follow stays alive after restart and doubles as a post-stale-frame barrier.
    const liveAfterRestartFloor = scenarios.relay.deliveries.length;
    const ownLiveAfterRestart = await publishTopic(scenarios, ownTopic, "lost-lane-own-live-after-restart");
    premise(ownLiveAfterRestart.recipients === 1, `Expected 1 recipient (Host A) on ${ownTopic} after restart`);
    await expectTopicDeliveredOnce(
      scenarios,
      hostA,
      anchorA,
      ownLiveAfterRestart,
      liveAfterRestartFloor,
      "hostA-live-after-restart"
    );
    assert.equal(
      scenarios.completions(hostA, staleRestartFrame).length,
      0,
      "after-restart-barrier: Host A recorded a completion for the refused stale frame"
    );

    // 11. Final state invariants across both heartbeat and restart.
    gate.checkHealthy();
    const finalInterests = await asSetup(hostA.interests());
    assert(!finalInterests.includes(lane), `Host A interests still list lost lane ${lane}`);
    assert(finalInterests.includes(ownTopic), `Host A interests dropped ordinary follow ${ownTopic}`);
    assert.equal(
      await roleHolder(scenarios.rig.listener, role),
      hostB.id,
      `Controller role ${role} did not remain held by Rival B`
    );
    assert(!existsSync(roleStatePath(hostA)), `Host A re-created persisted role file ${roleStatePath(hostA)}`);

    assert.equal(
      scenarios.relay.deliveries.slice(prelossFloor).filter(
        (entry) => entry.session === hostA.id && entry.data.includes(unseenLanePreloss.words)
      ).length,
      0,
      "Real listener delivered the unseen preloss private-lane post to Host A before the final barrier"
    );
    for (const forbidden of [unseenLanePreloss, unseenLaneHb, unseenLaneRestart]) {
      assertNotHandled(scenarios, hostA, anchorA, forbidden, "final");
    }
    for (const staleFrame of [staleHbFrame, staleRestartFrame]) {
      assert.equal(
        scenarios.completions(hostA, staleFrame).length,
        0,
        `final: Host A recorded a completion for refused stale frame ${staleFrame.reply}`
      );
    }
    for (const expectedOnce of [liveLane, liveOwn, ownHb, ownRestart, ownLiveAfterRestart]) {
      assert.equal(
        hostA.shown(expectedOnce.words).length,
        1,
        `Expected ${expectedOnce.words} to remain shown exactly once on Host A`
      );
    }

    // Observe role-loss / refused-topic notices on Host A.
    // This records notice repetition, not whether a relay role-loss notice is owed.
    const roleNotices = hostA
      .shown("")
      .map(({ text }) => text)
      .filter(
        (text) =>
          /no longer holds|another session took|refused.*topic/i.test(text) &&
          (text.includes(role) || text.includes(lane))
      );
    assert(
      roleNotices.length <= 1,
      `Host A repeated a role-loss/refusal notice ${roleNotices.length} times: ${JSON.stringify(roleNotices)}`
    );

    await asSetup(hostA.capture("after-restart-final"));
    await asSetup(hostB.capture("rival-final"));
    record(evidence, {
      at: Date.now(),
      step: "completed",
      hostA: hostA.id,
      hostB: hostB.id,
      role,
      lane,
      ownTopic,
      endedAt,
      unseenLanePreloss,
      prelossListenerDeliveries: 0,
      finalInterests,
      postRestartSubscribes,
      staleRestartReply: staleRestartFrame.reply,
      roleNoticesCount: roleNotices.length,
      roleNotices,
    });
    failed = false;
  } catch (error) {
    if (error instanceof Refusal) gate.checkHealthy();
    throw error;
  } finally {
    if (releaseMail !== undefined) {
      await releaseMail().catch(() => undefined);
    }
    try {
      await endHost(hostB, failed);
    } finally {
      try {
        await endHost(hostA, failed);
      } finally {
        gate.close();
      }
    }
  }
}
