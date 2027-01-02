import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Envelope } from "@legion/contracts";
import { renderInbound } from "@legion/envoy-client/delivery";
import {
  controllerInbound,
  matchesRetiredControllerNotice,
  RETIRED_CONTROLLER_CLASS,
} from "./controller-inbound";

const SESSION = "ses_controller";
const ROLE = "legion-acme-controller";
const AT = Date.parse("2026-11-29T16:00:00.000Z");

function envelope(overrides: Partial<Envelope> = {}): Envelope {
  return {
    event_id: "event-1",
    source: "agent",
    source_event_id: "agent.ses_sender.event-1",
    topic: `notifications.agent.${SESSION}`,
    dedupe_key: `agent.${SESSION}.event-1`,
    issued_at: AT,
    payload_summary: "message",
    trace_id: "trace-1",
    ...overrides,
  };
}

function classify(raw: Envelope) {
  return controllerInbound(renderInbound(JSON.stringify(raw), SESSION));
}

function sessionMessage(topic: string, payload = "please review ACME-7 first"): Envelope {
  return envelope({
    source_session: "ses_architect",
    source_event_id: "agent.ses_architect.1",
    dedupe_key: "envoy.role.forward.publish.0f",
    topic,
    payload,
  });
}

function dispatchEvent(
  type: string,
  payload: Record<string, unknown>,
  actor: Record<string, unknown>,
  issueKey: string | null = "ACME-7"
): Envelope {
  return envelope({
    event_id: "dispatch-1",
    source: "dispatch",
    source_event_id: "1",
    topic: "notifications.dispatch.issue.ACME-7.message",
    dedupe_key: "dispatch.1",
    payload_summary: "Dispatch update",
    payload: JSON.stringify({
      id: 1,
      issue_key: issueKey,
      seq: 7,
      type,
      actor,
      notify: true,
      created_at: "2026-11-29T16:00:00Z",
      payload,
    }),
  });
}

function targetedAgentComment(): Envelope {
  const actor = { kind: "session", id: "ses_architect" };
  return envelope({
    event_id: "dispatch-targeted-1",
    source: "dispatch",
    source_event_id: "1",
    dedupe_key: "dispatch.targeted.1",
    payload_summary: "Dispatch comment",
    payload: JSON.stringify({
      event: {
        actor,
        issue_key: "ACME-7",
        type: "comment.created",
        payload: {
          artifact_id: null,
          artifact_name: "spec.md",
          artifact_slug: "spec",
          author: actor,
          body: "@legion-acme-controller ACME-7 waits on your order.",
          created_at: "2026-11-29T16:00:00Z",
          deliveries: [],
          mentions: [],
          id: "22222222-2222-4222-8222-222222222222",
          issue_key: "ACME-7",
          project_key: "ACME",
          reply_to: null,
          ask_id: null,
        },
      },
      delivery: {
        attempt: 1,
        mode: "aside",
        comment_id: "33333333-3333-4333-8333-333333333333",
        target: `session:${SESSION}`,
      },
    }),
  });
}

function slackEvent(fields: Record<string, string>): Envelope {
  return envelope({
    event_id: "slack-1",
    source: "slack",
    source_event_id: "Ev1",
    topic: "notifications.slack.T1.C1.mention",
    dedupe_key: "slack.Ev1",
    payload_summary: "slack mention in C1",
    payload: JSON.stringify({
      kind: "mention",
      event_type: "app_mention",
      subtype: "",
      team_id: "T1",
      channel_id: "C1",
      channel_type: "channel",
      user_id: "U1",
      bot_id: "",
      bot_name: "",
      ts: "1764432000.000100",
      event_ts: "1764432000.000100",
      thread_ts: "",
      text: "<@UAPP> please raise ACME-7 to P1",
      ...fields,
    }),
  });
}

const person = { kind: "user", id: "alice" };
const agent = { kind: "session", id: "ses_architect" };
const acting = { kind: "user", id: "alice", act: { session: "ses_architect", token_id: "tok" } };

describe("what a Legion controller is told", () => {
  // If this test fails because it is brittle, delete it.
  test("a daemon's message is delivered as it came, with its mark or without, on every lane", () => {
    const tick = { kind: "tick", reason: "the admission tick" };
    for (const payload of [
      { ...tick, origin: "daemon", class: "wake", key: "legion-outbox:41" },
      {
        kind: "architect-escalation",
        origin: "daemon",
        class: "escalation",
        key: "legion-outbox:7",
        reason: "suspend the tester",
      },
      tick,
      { ...tick, origin: "daemon", class: "wake" },
    ]) {
      for (const topic of [
        `notifications.role.${ROLE}`,
        `notifications.role.ACME.${ROLE}`,
        "notifications.legion.acme.controller",
        "notifications.role.legion-acme-acme-7-architect",
        "notifications.legion.acme.ACME-7",
      ]) {
        expect(
          classify(
            envelope({ topic, source_event_id: "publish.3", payload: JSON.stringify(payload) })
          )
        ).toEqual({ kind: "deliver" });
      }
    }
  });

  // If this test fails because it is brittle, delete it.
  test("an agent's message is delivered on every topic, addressed to the controller or not", () => {
    for (const topic of [
      `notifications.agent.${SESSION}`,
      `notifications.agent.ACME.${SESSION}`,
      `notifications.role.${ROLE}`,
      `notifications.role.ACME.${ROLE}`,
      "notifications.agent.ses_other",
      "notifications.role.legion-acme-acme-7-architect",
      "notifications.role.legion-bet-controller",
      "notifications.legion.acme.ACME-7",
      "notifications.legion.acme.controller",
      "notifications.dispatch.issue.ACME-7.message",
    ]) {
      expect(classify(sessionMessage(topic))).toEqual({ kind: "deliver" });
    }
  });

  // If this test fails because it is brittle, delete it.
  test("every GitHub event and Envoy's own notice is delivered", () => {
    for (const topic of [
      "notifications.github.acme.widgets.push.branch.spec-locks",
      "notifications.github.acme.site_io.push.branch.legion/ACME-7",
      "notifications.github.acme.widgets.pr.42",
      "notifications.github.acme.widgets.push.tag.v1_2",
      "notifications.github.acme.widgets.push",
      "notifications.github.acme.widgets.workflow.ci_yaml.completed",
      "notifications.github.acme.widgets.issue.7.comment",
    ]) {
      expect(classify(envelope({ source: "github", topic, payload: "{}" }))).toEqual({
        kind: "deliver",
      });
    }
    expect(classify(envelope({ source: "envoy", payload: "{}" }))).toEqual({ kind: "deliver" });
    expect(
      classify(envelope({ source: "envoy", topic: `notifications.role.${ROLE}`, payload: "" }))
    ).toEqual({ kind: "deliver" });
  });

  test("a person's Dispatch message, answer and comment, and a status change, are a person's input", () => {
    for (const event of [
      dispatchEvent(
        "message.created",
        { id: "m-1", issue_key: "ACME-7", author: person, body: "Raise ACME-7 to P1." },
        person
      ),
      dispatchEvent("message.created", { id: "m-2", body: "Pause BET." }, person, null),
      dispatchEvent("ask.answered", { id: "ask-1", answer: { text: "Option two." } }, person),
      dispatchEvent("comment.created", { id: "c-1", body: "Do this first." }, person),
      dispatchEvent("issue.updated", { status: "todo" }, person),
    ]) {
      expect(classify(event)).toEqual({ kind: "person" });
    }
  });

  // If this test fails because it is brittle, delete it.
  test("every Dispatch event no person wrote is delivered, whether or not it names the controller", () => {
    for (const actor of [agent, acting]) {
      for (const event of [
        dispatchEvent("message.created", { id: "m-3", body: "hi" }, actor),
        dispatchEvent(
          "message.created",
          { id: "m-5", body: "blocked", target: `role:${ROLE}` },
          actor
        ),
        dispatchEvent(
          "message.created",
          { id: "m-7", body: "Done.", in_reply_to: "m-5", thread_target: `role:${ROLE}` },
          actor
        ),
        dispatchEvent(
          "message.created",
          { id: "m-8", body: "hi", target: "role:legion-bet-controller" },
          actor
        ),
        dispatchEvent("issue.updated", { status: "in_progress" }, actor),
        dispatchEvent(
          "comment.created",
          {
            id: "c-9",
            body: "Please decide the order of ACME-7 and ACME-8.",
            mentions: [{ target: `role:${ROLE}`, delivery: "aside", session_id: null }],
          },
          actor
        ),
        dispatchEvent("comment.created", { id: "c-10", body: "hi", mentions: [] }, actor),
        dispatchEvent(
          "ask.answered",
          {
            id: "ask-2",
            opened_event_id: 7,
            answer: { id: "answer-2", text: "Option one." },
            named_targets: ["role:legion-bet-controller"],
          },
          actor
        ),
      ]) {
        expect(classify(event)).toEqual({ kind: "deliver" });
      }
    }
    expect(
      classify(
        dispatchEvent(
          "issue.updated",
          { status: "done" },
          { kind: "system", id: "parent-status-rule" }
        )
      )
    ).toEqual({ kind: "deliver" });
    expect(classify(targetedAgentComment())).toEqual({ kind: "deliver" });
  });

  test("a targeted Dispatch frame the renderer cannot read is delivered", () => {
    const unreadable = envelope({
      event_id: "dispatch-unreadable-1",
      source: "dispatch",
      source_event_id: "1",
      dedupe_key: "dispatch.unreadable.1",
      payload_summary: "Dispatch comment",
      payload: JSON.stringify({
        event: {
          type: "comment.created",
          issue_key: "ACME-7",
          payload: { id: "22222222-2222-4222-8222-222222222222", body: "Can this ship?" },
        },
        delivery: {
          attempt: 1,
          mode: "aside",
          comment_id: "33333333-3333-4333-8333-333333333333",
          target: `session:${SESSION}`,
        },
      }),
    });
    expect(renderInbound(JSON.stringify(unreadable), SESSION).rejectedDelivery).toBeDefined();
    expect(classify(unreadable)).toEqual({ kind: "deliver" });
  });

  // If this test fails because it is brittle, delete it.
  test("every Slack post is delivered: a person's, a bot's, an edit and a deletion", () => {
    const posts: Record<string, string>[] = [
      {},
      { bot_id: "B1", user_id: "" },
      { subtype: "bot_message", bot_id: "B1" },
      { subtype: "message_changed" },
      { subtype: "message_deleted", user_id: "" },
    ];
    for (const fields of posts) {
      expect(classify(slackEvent(fields))).toEqual({ kind: "deliver" });
    }
  });

  test("a frame with no envelope is delivered, for the Envoy entry to handle as every session does", () => {
    const rendered = renderInbound("not an envelope", SESSION);
    expect(rendered.envelope).toBeUndefined();
    expect(controllerInbound(rendered)).toEqual({ kind: "deliver" });
  });
});

<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
test("a controller renders a quiet private record through the shared renderer", () => {
  const record = dispatchEvent("plan.recorded", { body: "the controller's private plan" }, agent);
  record.topic = "private.ACME.notifications.dispatch.record.ACME.ACME-7.plan.recorded";
  record.payload = JSON.stringify({
    ...JSON.parse(record.payload ?? "{}"),
    project: "ACME",
    quiet: true,
    notify: false,
  });
  expect(renderInbound(JSON.stringify(record), SESSION, record.topic).skip).toBe(true);
  const rendered = renderInbound(JSON.stringify(record), SESSION, record.topic, undefined, {
    skipNothing: true,
  });
  expect(controllerInbound(rendered)).toEqual({ kind: "deliver" });
  expect(rendered.skip).toBe(false);
  expect(rendered.content).toContain("the controller's private plan");
=======
describe("which daemon notices a controller settles unseen", () => {
  const KEY = "legion-outbox:73:1797665400123456";

  function daemonNotice(notice: Record<string, unknown>): Envelope {
    return envelope({
      source_session: "legion-daemon:ACME",
      source_event_id: "publish.73",
      topic: `notifications.role.${ROLE}`,
      dedupe_key: "agent.takeover.1",
      source_dedupe_key: KEY,
      payload_summary: `${String(notice.kind)} on ACME-7`,
      payload: JSON.stringify(notice),
    });
  }

  async function settledUnseen(notice: Record<string, unknown>): Promise<boolean> {
    const rendered = renderInbound(JSON.stringify(daemonNotice(notice)), SESSION);
    return matchesRetiredControllerNotice(rendered.envelope, {
      role: ROLE,
      read: async (key) => {
        expect(key).toBe(KEY);
        return { issue: "ACME-7", notice };
      },
    });
  }

  // Each literal is a notice the daemon reads back as its own; only the
  // listener's retired kinds, with the class the listener retires them under,
  // are settled without reaching the model.
  const settled: [string, Record<string, unknown>][] = [
    ["a marked triage wake", { kind: "triage", origin: "daemon", class: "wake", key: KEY }],
    [
      "a marked architect escalation",
      { kind: "architect-escalation", origin: "daemon", class: "escalation", key: KEY },
    ],
    ["an unmarked worker-died wake", { kind: "worker-died", reason: "the worker died" }],
  ];
  for (const [name, notice] of settled) {
    test(`${name} is settled unseen`, async () => {
      expect(await settledUnseen(notice)).toBe(true);
    });
  }

  const delivered: [string, Record<string, unknown>][] = [
    [
      "a marked tree-stalled notice",
      { kind: "tree-stalled", origin: "daemon", class: "wake", key: KEY },
    ],
    ["an unmarked tree-stalled notice", { kind: "tree-stalled", reason: "the tree is quiet" }],
    [
      "a notice of a kind no listener knows",
      { kind: "goal-check-overdue", origin: "daemon", class: "wake", key: KEY },
    ],
    ["a held notice marked as a wake", { kind: "held", origin: "daemon", class: "wake", key: KEY }],
    [
      "a triage notice marked as an alert",
      { kind: "triage", origin: "daemon", class: "alert", key: KEY },
    ],
    [
      "a triage notice not marked as the daemon's",
      { kind: "triage", origin: "agent", class: "wake", key: KEY },
    ],
  ];
  for (const [name, notice] of delivered) {
    test(`${name} reaches the controller`, async () => {
      expect(await settledUnseen(notice)).toBe(false);
    });
  }

  test("its kinds and classes are the shared fixture the listener's test also reads", () => {
    const fixture = JSON.parse(
      readFileSync(
        new URL("../../contracts/fixtures/retired-controller-notice-kinds.json", import.meta.url),
        "utf8"
      )
    ) as Record<string, string>;
    expect(Object.keys(fixture).length).toBeGreaterThan(0);
    expect(Object.fromEntries(RETIRED_CONTROLLER_CLASS)).toEqual(fixture);
  });
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
});
