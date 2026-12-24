import { expect, test } from "bun:test";
import { legacyDispatchIssueSubject } from "@legion/contracts";
import { DISPATCH_FIRST_MARKER } from "@legion/envoy-client/dispatch-first";
import { SESSION_ANSWERS_MARKER } from "@legion/envoy-client/session-answers";
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer";
import { consumerDelivery, projectRefusal } from "@legion/envoy-client/test/subscribe-answer";
import { userTextMessage } from "@legion/pi-shared/context-request";
import { envoyPluginInterface, LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";
import { claimEnvoyRole } from "@legion/pi-shared/role-claim-bridge";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { until } from "@legion/test-fixtures/wait";
import { REPLAY_DELIVERED_ENTRY } from "../src/missed-messages";
import {
  AGENT,
  bootConsumer,
  interestEntry,
  peer,
  SESSION,
  STREAM,
} from "../test/consumer-delivery-session";
import {
  configDirectory,
  onPassClock,
  rowLogSink,
  rowProbe,
  targetedDispatchEnvelope,
  useExtensionHarness,
} from "../test/extension-harness";
import { inRow, response } from "../test/listener-stand-in";

useExtensionHarness();

const markController = () => {
  envoyPluginInterface().controllerSession = SESSION;
};
const OTHER = "ses_other";
const ROLE = "legion-demo-controller";
const MESSAGE = "11111111-1111-4111-8111-111111111111";
const RECEIPT_SUMMARY = "secret request expired";
const RECEIPT_BODY = JSON.stringify({
  type: "secret-request",
  request_id: "req-test",
  state: "expired",
});

function noticeLog() {
  const lines: string[] = [];
  rowLogSink(({ message }) => lines.push(message));
  return lines;
}

function expectNotice(notes: readonly string[], logs: readonly string[], text: string) {
  expect(notes.filter((line) => line.includes(text))).toHaveLength(1);
  expect(logs.some((line) => line.includes(text))).toBe(true);
}

function receipt(event: string, source: "envoy" | "agent", sender?: string) {
  return JSON.stringify({
    event_id: event,
    source,
    source_event_id: event,
    source_session: sender,
    topic: AGENT,
    dedupe_key: event,
    issued_at: 1,
    payload_summary: RECEIPT_SUMMARY,
    payload: RECEIPT_BODY,
    trace_id: event,
  });
}

test(
  "a live controller gets pane and log notices for an inbound outage and recovery",
  inRow(async () => {
    const logs = noticeLog();
    await onPassClock(async (clock) => {
      const session = await bootConsumer("controller-inbound-outage", {
        beforeStart: markController,
        refuse: { status: 409, reason: "not_requested" },
        clock,
      });
      expect(
        session.notifications.filter((line) => line.includes("inbound messages are unavailable"))
      ).toHaveLength(1);
      expect(logs.filter((line) => line.includes("this session receives nothing:"))).toHaveLength(
        1
      );
      session.accept();
      await session.tick(clock);
      expect(
        session.notifications.filter((line) => line.includes("inbound messages are back"))
      ).toHaveLength(1);
      expect(logs.filter((line) => line.includes("this session receives again:"))).toHaveLength(1);
      expect(session.fixture.deliveries).toEqual([]);
    });
  })
);

test(
  "a busy controller gets a registration gap card when the host settles",
  inRow(async () => {
    const session = await bootConsumer("controller-inbound-gap", {
      beforeStart: markController,
      gap: true,
      turn: "streaming",
    });
    expect(session.fixture.deliveries).toEqual([]);
    expect(session.heldNotices("no longer holds some messages")).toHaveLength(1);
    await session.interrupt();
    await session.tick();
    await until(
      "the gap card to reach the settled controller",
      rowProbe(() => session.cards("no longer holds some messages").length === 1)
    );
  })
);

test(
  "a rejected topic notifies the controller and stays out of later registrations",
  inRow(async () => {
    const logs = noticeLog();
    const denied = "notifications.github.example.denied";
    const session = await bootConsumer("controller-rejected-topic", {
      beforeStart: markController,
      respond: (url, init) => {
        if (url.pathname !== "/v1/interests/subscribe") return undefined;
        const { topics } = JSON.parse(String(init?.body)) as { topics: string[] };
        return topics.includes(denied)
          ? Response.json(projectRefusal([denied]), { status: 403 })
          : undefined;
      },
    });
    await session.follow(denied);
    expectNotice(session.notifications, logs, denied);
    expect(session.fixture.deliveries).toEqual([]);
    expect(session.registrations.some(({ topics }) => topics.includes(denied))).toBe(true);
    await session.tick();
    expect(session.registrations.at(-1)?.topics).not.toContain(denied);
  })
);

test(
  "a branch from a controller notifies once even when Legion clears the old identity first",
  inRow(async () => {
    const logs = noticeLog();
    let id = SESSION;
    const session = await bootConsumer("controller-id-changed", { hostSessionID: () => id });
    markController();
    await session.fixture.handlers.get("session_before_branch")?.({}, session.context);
    id = OTHER;
    envoyPluginInterface().controllerSession = undefined;
    await session.fixture.handlers.get("session_branch")?.({}, session.context);
    await session.navigate();
    expectNotice(session.notifications, logs, "session id changed");
    expect(session.notifications.find((line) => line.includes("session id changed"))).toContain(
      SESSION
    );
    expect(session.notifications.find((line) => line.includes("session id changed"))).toContain(
      OTHER
    );
    expect(session.fixture.deliveries).toEqual([]);
  })
);

test(
  "giving up on an addressed frame shows the controller a recovery card",
  inRow(async () => {
    const session = await bootConsumer("controller-failed-frame", {
      beforeStart: markController,
      refuseCard: (message) =>
        message.details?.event_id === "evt-controller-refused-card" &&
        !message.content.includes("message not shown"),
    });
    await onPassClock(async (clock) => {
      for (const delivered of [1, 2, 3]) {
        const inbox = session.relay(9, peer("controller-refused-card"), { delivered });
        const disposition = delivered === 3 ? "done" : "nak";
        await clock.hold(`frame attempt ${delivered} to settle`, () =>
          session.replies(inbox).includes(disposition)
        );
      }
    });
    const [notice] = session.cards("evt-controller-refused-card");
    expect(notice?.content).toMatch(/message not shown[\s\S]*envoy_inbox/i);
    expect(session.entries()).toContainEqual(
      expect.objectContaining({
        customType: REPLAY_DELIVERED_ENTRY,
        data: expect.objectContaining({ event_id: "evt-controller-refused-card" }),
      })
    );
  })
);

test(
  "a typed shell result reaches controller context without replacing the Dispatch reply",
  inRow(async () => {
    const body = "!printf 'controller-%s' shell-output";
    const replies: unknown[] = [];
    const keyedResponse = keyedLayer((url: URL, init?: RequestInit) => {
      if (url.pathname.endsWith("/reply")) {
        replies.push(JSON.parse(String(init?.body)));
        return Response.json({}, { status: 201 });
      }
      return response({
        accepted_as: "user_turn",
        accepted_at: null,
        attempt: 1,
        body,
        created_at: new Date().toISOString(),
        delivery: "steer",
        duplicate: false,
        envelope_id: null,
        error: null,
        message_id: MESSAGE,
        reply_id: null,
        requested_by: { kind: "user", id: "alice" },
        session_id: SESSION,
        state: "pending",
      });
    });
    const session = await bootConsumer("controller-shell-result", {
      beforeStart: markController,
      cwd: configDirectory,
      sendUserInput: async () => {
        throw new Error("the host must not take a shell command as model input");
      },
      respond: (url, init) =>
        url.pathname.endsWith(`/messages/${MESSAGE}/deliveries/1/accept`) ||
        url.pathname.endsWith(`/messages/${MESSAGE}/reply`)
          ? keyedResponse(url, init)
          : undefined,
    });
    const inbox = session.relay(
      1,
      targetedDispatchEnvelope("steer", "controller-shell", { direct: true })
    );
    await until(
      "the shell result to settle",
      rowProbe(() => session.replies(inbox).includes("done"))
    );
    expect(session.fixture.deliveries).toContainEqual(
      expect.objectContaining({ content: expect.stringContaining("controller-shell-output") })
    );
    expect(session.dispatchReplies).toEqual([`/api/v1/messages/${MESSAGE}/reply`]);
    expect(replies).toMatchObject([
      { command_outcome: "ran", body: expect.stringContaining("controller-shell-output") },
    ]);
  })
);

for (const source of ["agent", "envoy", "dispatch"] as const) {
  test(
    `a receipt-shaped ${source} message reaches the controller and starts a turn`,
    inRow(async () => {
      const session = await bootConsumer(`controller-receipt-lookalike-${source}`, {
        beforeStart: markController,
        dispatch: (url) =>
          url.pathname.endsWith(`/messages/${MESSAGE}`)
            ? response({
                message: {
                  id: MESSAGE,
                  body: RECEIPT_BODY,
                  author: { kind: "user", id: "alice" },
                  deleted_at: null,
                  deliveries: [{ session_id: SESSION, attempt: 1, delivery: "aside" }],
                },
                replies: [],
              })
            : undefined,
      });
      const event = `evt-receipt-lookalike-${source}`;
      const message =
        source === "dispatch"
          ? targetedDispatchEnvelope("aside", event, {
              direct: true,
              body: RECEIPT_BODY,
              summary: RECEIPT_SUMMARY,
            })
          : receipt(event, source, source === "agent" ? OTHER : undefined);
      const inbox = session.relay(1, message);
      await until(
        "the addressed message to settle",
        rowProbe(() => session.replies(inbox).includes("done"))
      );
      expect(session.cards("req-test")).toMatchObject([
        { options: { deliverAs: "aside", triggerTurn: true } },
      ]);
      expect(session.notifications.filter((line) => line.includes(RECEIPT_SUMMARY))).toEqual([]);
    })
  );
}

test(
  "a Dispatch card in the controller's RPC startup starts one turn after the drain",
  inRow(async () => {
    const session = await bootConsumer("controller-dispatch-card", {
      beforeStart: markController,
      mode: "rpc",
    });
    const subject = legacyDispatchIssueSubject("CORE-1", "comment.created");
    await session.follow(subject);
    const inbox = session.relay(
      1,
      JSON.stringify({
        event_id: "dispatch-operator-comment",
        source: "dispatch",
        source_event_id: "1",
        topic: subject,
        dedupe_key: "dispatch-operator-comment",
        issued_at: Date.now(),
        payload: JSON.stringify({
          id: 1,
          seq: 1,
          actor: { kind: "user", id: "alice" },
          issue_key: "CORE-1",
          type: "comment.created",
          notify: true,
          quiet: false,
          payload: { author: { kind: "user", id: "alice" }, body: "Real Dispatch input" },
        }),
        payload_summary: "CORE-1 comment created",
        trace_id: "operator-comment",
      }),
      { subject }
    );
    await until(
      "the startup card's turn to be requested",
      rowProbe(() => session.fixture.deliveries.length >= 2)
    );
    expect(session.replies(inbox)).toContain("done");
    expect(session.fixture.deliveries).toMatchObject([
      {
        content: expect.stringContaining("Real Dispatch input"),
        options: { deliverAs: "followUp", triggerTurn: false },
      },
      {
        content: expect.stringContaining("1 Envoy message"),
        options: { deliverAs: "nextTurn", triggerTurn: true },
      },
    ]);
  })
);

test(
  "the controller omits synthetic context and another session gets only Dispatch-first",
  inRow(async () => {
    const reads: string[] = [];
    const session = await bootConsumer("controller-context", {
      beforeStart: markController,
      dispatch: (url) => {
        if (url.pathname.endsWith("/answers")) reads.push(url.pathname);
        return undefined;
      },
    });
    const hook = session.fixture.handlers.get("context");
    if (hook === undefined) throw new Error("Envoy did not register the context hook");
    const summary = { role: "compactionSummary", content: "Earlier conversation" };
    const human = {
      role: "user",
      content: [{ type: "text", text: DISPATCH_FIRST_MARKER }],
      timestamp: 1,
    };
    const tail = {
      role: "user",
      content: [{ type: "text", text: "Real operator input" }],
      timestamp: 2,
    };
    const historical = [
      "message not shown",
      "no longer holds some messages",
      "controller-shell-output",
    ].map((content) => ({
      role: "custom",
      customType: "envoy-message",
      content,
      display: true,
      details: LOCAL_ENVOY_NOTICE,
    }));
    const conversation = [summary, human, ...historical, tail];
    const stale = [
      summary,
      userTextMessage(DISPATCH_FIRST_MARKER),
      human,
      userTextMessage(SESSION_ANSWERS_MARKER),
      ...historical,
      tail,
    ];
    expect(await hook({ messages: stale }, session.context)).toEqual({ messages: conversation });
    expect(await hook({ messages: conversation }, session.context)).toBeUndefined();
    expect(reads).toEqual([]);

    const bridge = envoyPluginInterface();
    bridge.controllerSession = undefined;
    bridge.roleClaim.controllerProcess = true;
    expect(await hook({ messages: stale }, session.context)).toEqual({ messages: conversation });
    expect(reads).toEqual([]);
    bridge.roleClaim.controllerProcess = false;

    envoyPluginInterface().controllerSession = OTHER;
    const result = JSON.stringify(await hook({ messages: [summary, tail] }, session.context));
    expect(result).toContain("<dispatch-first-skill>");
    expect(result).not.toContain(SESSION_ANSWERS_MARKER);
    expect(reads).toEqual([]);
  })
);

test(
  "a resumed controller omits the tagged startup turn but keeps the same words from its operator",
  inRow(async () => {
    const text =
      "Legion controller start: read your open records and the live state, as step 1 of your role's Workflow says. Then end the turn.";
    const addressed = {
      role: "user",
      content: [{ type: "text", text }],
      timestamp: 2,
    };
    const startup = { ...addressed, timestamp: 1, tag: "legion:controller-start" };
    const session = await bootConsumer("controller-old-startup", {
      beforeStart: markController,
      entries: [
        { type: "message", id: "old-startup", parentId: null, message: startup },
        { type: "message", id: "addressed", parentId: "old-startup", message: addressed },
      ],
    });
    const hook = session.fixture.handlers.get("context");
    if (hook === undefined) throw new Error("Envoy did not register the context hook");

    const messages = [startup, addressed];
    expect(await hook({ messages }, session.context)).toEqual({ messages: [addressed] });
  })
);

test(
  "the controller registers its broker wake preference before claiming the role",
  inRow(async () => {
    const capabilities: string[][] = [];
    await bootConsumer("controller-broker-wake", {
      beforeStart: () => {
        envoyPluginInterface().roleClaim.controllerProcess = true;
      },
      respond: (url, init) => {
        if (url.pathname === "/v1/interests/subscribe") {
          capabilities.push(JSON.parse(String(init?.body)).capabilities);
        }
        return undefined;
      },
    });
    expect(capabilities[0]).toContain("no-secret-request-wake");
    expect(capabilities[0]).toContain("aside");
  })
);

test(
  "only the confirmed controller session registers the broker wake preference",
  inRow(async () => {
    const restore = captureEnvironment(["LEGION_PROJECT", "ENVOY_TOKEN"]);
    process.env.LEGION_PROJECT = "demo";
    process.env.ENVOY_TOKEN = "fixture-listener-token";
    const registrations: { session_id: string; capabilities: string[] }[] = [];
    let refuse = true;
    const released: unknown[] = [];
    const respond = (url: URL, init?: RequestInit) => {
      if (url.pathname === "/v1/interests/subscribe") {
        expect(new Headers(init?.headers).get("authorization")).toBe(
          "Bearer fixture-listener-token"
        );
        registrations.push(JSON.parse(String(init?.body)));
      }
      if (url.pathname === "/v1/roles/set") {
        const body = JSON.parse(String(init?.body));
        if (refuse) {
          return Response.json({ error: "role held", role: ROLE, holder: OTHER }, { status: 409 });
        }
        return response({
          session_id: body.session_id,
          machine_id: "test",
          dir: "/tmp",
          topics: [`notifications.role.${body.role}`],
        });
      }
      if (url.pathname === "/v1/interests/unsubscribe") {
        released.push(...JSON.parse(String(init?.body)).topics);
      }
      return undefined;
    };
    try {
      const controller = await bootConsumer("broker-wake-hand-claim", { respond });
      const iface = envoyPluginInterface();
      const host = iface.roleClaim.instances[0];
      if (host === undefined) throw new Error("Envoy did not publish the claim bridge");
      const preference = "no-secret-request-wake";
      await expect(host.claim(SESSION, ROLE)).rejects.toThrow("the claim was refused");
      expect(iface.controllerSession).toBeUndefined();
      await controller.tick();
      expect(registrations.every((row) => !row.capabilities.includes(preference))).toBe(true);

      refuse = false;
      await host.claim(SESSION, ROLE);
      expect(iface.controllerSession).toBe(SESSION);
      await host.claim(SESSION, "legion-demo-demo-9-reviewer");
      expect(iface.controllerSession).toBeUndefined();
      expect(registrations.at(-1)?.capabilities).not.toContain(preference);
      await host.claim(SESSION, ROLE);
      const confirmed = registrations.at(-1);
      const beforeStop = released.length;
      await controller.stop();
      expect(released.slice(beforeStop)).toContain(`notifications.role.${ROLE}`);
      expect(iface.controllerSession).toBeUndefined();

      const worker = await bootConsumer("broker-wake-reuses-session", { respond });
      const workerHost = envoyPluginInterface().roleClaim.instances.at(-1);
      if (workerHost === undefined)
        throw new Error("Envoy did not publish the worker claim bridge");
      await workerHost.claim(SESSION, "legion-demo-demo-9-reviewer");
      const ordinary = registrations.at(-1);
      await worker.stop();
      expect(confirmed).toMatchObject({
        session_id: SESSION,
        capabilities: expect.arrayContaining([preference, "aside"]),
      });
      expect(ordinary?.session_id).toBe(SESSION);
      expect(ordinary?.capabilities).toContain("aside");
      expect(ordinary?.capabilities).not.toContain(preference);
    } finally {
      restore();
    }
  })
);

for (const { name, role, allowed } of [
  { name: "fresh restored controller", role: ROLE, allowed: true },
  { name: "refused controller replay", role: ROLE, allowed: false },
  { name: "fresh worker replay", role: "legion-demo-demo-9-reviewer", allowed: true },
]) {
  test(
    `${name} registers only confirmed controller receipt preferences`,
    inRow(async () => {
      const restore = captureEnvironment(["LEGION_PROJECT"]);
      process.env.LEGION_PROJECT = "demo";
      const preference = "no-secret-request-wake";
      const wire: { kind: string; capabilities?: string[] }[] = [];
      try {
        const session = await bootConsumer(`broker-wake-${name}`, {
          beforeStart: () => {
            expect(envoyPluginInterface().controllerSession).toBeUndefined();
            expect(envoyPluginInterface().roleClaim.controllerProcess).toBe(false);
          },
          entries: [
            {
              type: "custom",
              customType: "envoy-role-claim",
              data: {
                role,
                session_id: SESSION,
                client_instance_id: "11111111111111111111111111111111",
              },
            },
          ],
          respond: (url, init) => {
            if (url.pathname === "/v1/interests/subscribe") {
              const body = JSON.parse(String(init?.body));
              expect(body.session_id).toBe(SESSION);
              wire.push({ kind: "registration", capabilities: body.capabilities });
            }
            if (url.pathname === "/v1/roles/set") {
              expect(JSON.parse(String(init?.body))).toMatchObject({
                role,
                session_id: SESSION,
                soft: true,
              });
              wire.push({ kind: "claim" });
              return allowed
                ? response({ session_id: SESSION, machine_id: "test", dir: "/tmp", topics: [] })
                : Response.json(
                    { error: "role held by another session", role, holder: OTHER },
                    { status: 409 }
                  );
            }
            return undefined;
          },
        });
        const claim = wire.findIndex(({ kind }) => kind === "claim");
        expect(claim).toBeGreaterThan(0);
        expect(wire.filter(({ kind }) => kind === "claim")).toHaveLength(1);
        for (const row of wire.slice(0, claim)) {
          expect(row.capabilities).toContain("aside");
          expect(row.capabilities).not.toContain(preference);
        }
        const context = session.fixture.handlers.get("context");
        if (context === undefined) throw new Error("Envoy did not register the context hook");
        const reply = await context(
          {
            messages: [
              { role: "user", timestamp: 1, content: [{ type: "text", text: "Addressed input" }] },
            ],
          },
          session.context
        );
        if (allowed && role === ROLE) {
          expect(wire.slice(claim + 1)).toContainEqual({
            kind: "registration",
            capabilities: expect.arrayContaining([preference, "aside"]),
          });
          expect(envoyPluginInterface().controllerSession).toBe(SESSION);
          expect(JSON.stringify(reply ?? {})).not.toContain("<dispatch-first-skill>");
        } else {
          expect(wire.every((row) => !row.capabilities?.includes(preference))).toBe(true);
          expect(envoyPluginInterface().controllerSession).toBeUndefined();
          expect(JSON.stringify(reply ?? {})).toContain("<dispatch-first-skill>");
        }
        await session.stop();
      } finally {
        restore();
      }
    })
  );
}

test(
  "a controller leaves its retired topic out of restored interests",
  inRow(async () => {
    const old = "notifications.legion.demo.controller";
    const kept = "notifications.dispatch.issue.CORE-1";
    const registry = interestEntry();
    for (const topic of [old, `${old}.>`, kept]) registry.topics.add(topic);
    const session = await bootConsumer("controller-retired-topic", {
      beforeStart: () => {
        envoyPluginInterface().roleClaim.controllerProcess = true;
      },
      registry,
      entries: [
        {
          type: "message",
          id: "previous",
          parentId: null,
          message: { role: "user", content: "Earlier input", timestamp: 1 },
        },
      ],
    });
    expect(registry.releases.flat()).toEqual(expect.arrayContaining([old, `${old}.>`]));
    expect(session.registrations.at(-1)?.topics).toContain(kept);
    expect(session.registrations.at(-1)?.topics).not.toContain(old);
    expect(session.registrations.at(-1)?.topics).not.toContain(`${old}.>`);
  })
);

test(
  "an incomplete handover marks the holder and a restart after failed release retries its predecessor",
  inRow(async () => {
    const restore = captureEnvironment(["LEGION_PROJECT"]);
    process.env.LEGION_PROJECT = "demo";
    try {
      const predecessors: string[] = [];
      const released: string[] = [];
      let restarted = false;
      const respond = (url: URL, init?: RequestInit) => {
        if (!restarted && url.pathname === "/v1/interests/unsubscribe") {
          released.push(...JSON.parse(String(init?.body)).topics);
          return Response.json({ error: "release refused" }, { status: 409 });
        }
        if (url.pathname !== "/v1/roles/set") return undefined;
        const body = JSON.parse(String(init?.body));
        if (!body.soft) predecessors.push(body.previous_session_id);
        return restarted
          ? response({ session_id: SESSION, machine_id: "test", dir: "/tmp", topics: [] })
          : Response.json(
              { error: "handover was not recorded", code: "handover_unrecorded" },
              { status: 503 }
            );
      };
      const session = await bootConsumer("controller-handover-pending", { respond });
      const iface = envoyPluginInterface();
      const host = iface.roleClaim.instances[0];
      if (host === undefined) throw new Error("Envoy did not publish the claim bridge");
      await expect(host.claim(SESSION, ROLE, undefined, OTHER)).rejects.toThrow(
        "handover was not recorded"
      );
      expect(iface.controllerSession).toBe(SESSION);
      expect(session.entries()).toContainEqual(
        expect.objectContaining({
          data: expect.objectContaining({ role: ROLE, session_id: SESSION }),
        })
      );
      expect(predecessors).toEqual([OTHER, OTHER]);
      await session.stop();
      expect(released).toContain(`notifications.role.${ROLE}`);
      expect(iface.controllerSession).toBeUndefined();

      restarted = true;
      const resumed = await bootConsumer("controller-handover-restart", {
        entries: session.entries(),
        respond,
      });
      await claimEnvoyRole(SESSION, ROLE, undefined, OTHER);
      expect(predecessors).toEqual([OTHER, OTHER, OTHER]);
      expect(iface.controllerSession).toBe(SESSION);
      await resumed.stop();
    } finally {
      restore();
    }
  })
);

test(
  "a controller stops being live when ownership is lost and becomes live on a new claim",
  inRow(async () => {
    const restore = captureEnvironment(["LEGION_PROJECT"]);
    process.env.LEGION_PROJECT = "demo";
    try {
      let lost = false;
      const session = await bootConsumer("controller-role-lost", {
        respond: (url) => {
          if (url.pathname === "/v1/roles/set") {
            return lost
              ? Response.json(
                  { error: "role held by another session", role: ROLE, holder: OTHER },
                  { status: 409 }
                )
              : response({
                  session_id: SESSION,
                  machine_id: "test",
                  dir: "/tmp",
                  topics: [`notifications.role.${ROLE}`],
                });
          }
          if (url.pathname === `/v1/roles/${ROLE}`) {
            return response({ role: ROLE, holder: OTHER, state: "live", last_seen: 1 });
          }
          return undefined;
        },
      });
      const iface = envoyPluginInterface();
      const host = iface.roleClaim.instances[0];
      if (host === undefined) throw new Error("Envoy did not publish the claim bridge");
      await host.claim(SESSION, ROLE);
      expect(iface.controllerSession).toBe(SESSION);
      lost = true;
      await session.tick();
      await until(
        "the role-loss notification",
        rowProbe(() => session.notifications.some((line) => line.includes("no longer holds it")))
      );
      expect(iface.controllerSession).toBeUndefined();
      lost = false;
      await host.claim(SESSION, ROLE);
      expect(iface.controllerSession).toBe(SESSION);
    } finally {
      restore();
    }
  })
);

test(
  "an Envoy stop clears only the controller it serves",
  inRow(async () => {
    const first = await bootConsumer("controller-stop-own");
    markController();
    await first.stop();
    expect(envoyPluginInterface().controllerSession).toBeUndefined();

    const second = await bootConsumer("controller-stop-other");
    envoyPluginInterface().controllerSession = OTHER;
    await second.stop();
    expect(envoyPluginInterface().controllerSession).toBe(OTHER);
  })
);

test(
  "a controller branch retries unrecorded handover and delivers each unread direct message once",
  inRow(async () => {
    const restore = captureEnvironment(["LEGION_PROJECT"]);
    process.env.LEGION_PROJECT = "demo";
    try {
      let id = OTHER;
      let holder = OTHER;
      let handoverRecorded = false;
      const predecessors: (string | undefined)[] = [];
      const received = ["predecessor-direct-one", "predecessor-direct-two"];
      const session = await bootConsumer("controller-branch-handover-unrecorded", {
        hostSessionID: () => id,
        entries: [
          {
            type: "custom",
            customType: "envoy-role-claim",
            data: {
              role: ROLE,
              session_id: OTHER,
              client_instance_id: "11111111111111111111111111111111",
            },
          },
        ],
        respond: (url, init) => {
          if (url.pathname === "/v1/interests/subscribe") {
            const body = JSON.parse(String(init?.body));
            return response({
              session_id: body.session_id,
              machine_id: "test",
              dir: "/tmp",
              topics: body.topics,
              delivery: consumerDelivery(body.session_id, { streamID: STREAM }),
            });
          }
          if (url.pathname === `/v1/roles/${ROLE}`) {
            return response({ role: ROLE, holder, last_seen: 1, state: "live" });
          }
          if (url.pathname === "/v1/roles/set") {
            const body = JSON.parse(String(init?.body));
            holder = body.session_id;
            if (holder === SESSION) {
              predecessors.push(body.previous_session_id);
              if (predecessors.length <= 2) {
                return Response.json(
                  { error: "handover was not recorded", code: "handover_unrecorded" },
                  { status: 503 }
                );
              }
              handoverRecorded = body.previous_session_id === OTHER;
            }
            return response({ session_id: holder, machine_id: "test", dir: "/tmp", topics: [] });
          }
          return undefined;
        },
      });
      expect(envoyPluginInterface().controllerSession).toBe(OTHER);
      await session.fixture.handlers.get("session_before_branch")?.({}, session.context);
      id = SESSION;
      await session.fixture.handlers.get("session_branch")?.({}, session.context);
      expect(predecessors).toEqual([OTHER, OTHER]);
      expect(handoverRecorded).toBe(false);

      await session.navigate();
      expect(predecessors).toEqual([OTHER, OTHER, OTHER]);
      expect(handoverRecorded).toBe(true);
      expect(envoyPluginInterface().controllerSession).toBe(SESSION);

      const inboxes = received.flatMap((label, index) => {
        if (!handoverRecorded) return [];
        const seq = 20 + index;
        return [session.relay(seq, peer(label)), session.relay(seq, peer(label), { delivered: 2 })];
      });
      for (const inbox of inboxes) {
        await until(
          "the handover delivery to settle",
          rowProbe(() => session.replies(inbox).includes("done"))
        );
      }
      for (const label of received) {
        expect(session.cards(`evt-${label}`)).toHaveLength(1);
      }
      await session.stop();
    } finally {
      restore();
    }
  })
);
