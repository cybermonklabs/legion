import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Envelope } from "@legion/contracts";
import { renderInbound } from "@legion/envoy-client/delivery";
import { type ControllerAddress, controllerInbound } from "./controller-inbound";

const SESSION = "ses_controller";
const ROLE = "legion-acme-controller";
const AT = Date.parse("2026-11-29T16:00:00.000Z");
const ADDRESS: ControllerAddress = { session: SESSION, role: ROLE, ownTopics: [] };
const SPEC_LOCKS = "notifications.github.acme.widgets.push.branch.spec-locks";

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

/** What `raw` is to the controller `address`, delivered on `subject` (its own topic by default). */
function classify(raw: Envelope, address: ControllerAddress = ADDRESS, subject?: string) {
  return controllerInbound(
    renderInbound(JSON.stringify(raw), SESSION),
    subject ?? raw.topic ?? "",
    address
  );
}

/** A notice the daemon publishes to the controller's role, as the listener stores it: the daemon
 * names no source, so the listener stamps `agent`. */
function daemonNotice(payload: Record<string, unknown>, topic = `notifications.role.${ROLE}`) {
  return envelope({
    source_event_id: "publish.1",
    topic,
    dedupe_key: "envoy.role.forward.outbox.41",
    payload_summary: "tick for ACME",
    payload: JSON.stringify(payload),
  });
}

/** A session's Envoy message, as the listener stores it: it names the session that sent it. */
function sessionMessage(topic: string, payload = "please review ACME-7 first"): Envelope {
  return envelope({
    source_session: "ses_architect",
    source_event_id: "agent.ses_architect.1",
    dedupe_key: "envoy.role.forward.publish.0f",
    topic,
    payload,
  });
}

function githubEvent(topic: string): Envelope {
  return envelope({ source: "github", topic, payload: "{}" });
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

/** An agent's comment on ACME-7's spec, with `mentions` as Dispatch's outbox writes them. */
function agentComment(mentions: readonly Record<string, unknown>[]): Envelope {
  return dispatchEvent(
    "comment.created",
    { id: "c-9", body: "Please decide the order of ACME-7 and ACME-8.", mentions },
    { kind: "session", id: "ses_architect" }
  );
}

/** An agent's comment that mentions the controller, as Dispatch delivers it to the controller's
 *  session: a targeted frame whose delivery line names the attempt the session answers. */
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
/** A person's credential used by an agent (`act`): Dispatch counts its writes as the agent's. */
const acting = { kind: "user", id: "alice", act: { session: "ses_architect", token_id: "tok" } };

describe("what reaches a Legion controller", () => {
  test("a daemon's wake and escalation reach it on its role topic, its session subject and its project's older controller topic", () => {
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
    ]) {
      for (const topic of [
        `notifications.role.${ROLE}`,
        `notifications.role.ACME.${ROLE}`,
        `notifications.agent.${SESSION}`,
        "notifications.legion.acme.controller",
      ]) {
        expect(classify(daemonNotice(payload, topic))).toEqual({ kind: "daemon" });
      }
    }
  });

  test("a message with no sender on a lane that is not the controller's does not reach it", () => {
    for (const topic of [
      "notifications.role.legion-acme-acme-7-architect",
      "notifications.role.legion-bet-controller",
      "notifications.agent.ses_other",
      "notifications.legion.acme.ACME-7",
    ]) {
      expect(classify(daemonNotice({ kind: "tick" }, topic)).kind).toBe("drop");
    }
    // Without a held role, the role topic names no one the session is.
    expect(classify(daemonNotice({ kind: "tick" }), { ...ADDRESS, role: undefined }).kind).toBe(
      "drop"
    );
  });

  test("an agent's message sent to the controller's own session reaches it, in either subject form", () => {
    for (const topic of [`notifications.agent.${SESSION}`, `notifications.agent.ACME.${SESSION}`]) {
      expect(classify(sessionMessage(topic))).toEqual({ kind: "agent" });
    }
  });

  test("an agent's message on the controller's role topic reaches it, in either topic form and either role form", () => {
    for (const topic of [`notifications.role.${ROLE}`, `notifications.role.ACME.${ROLE}`]) {
      for (const role of [ROLE, `ACME.${ROLE}`]) {
        expect(classify(sessionMessage(topic), { ...ADDRESS, role })).toEqual({ kind: "agent" });
      }
    }
  });

  test("a session's message that copies the daemon's mark reaches it as that session's message", () => {
    const copied = sessionMessage(
      `notifications.role.${ROLE}`,
      JSON.stringify({ kind: "tick", origin: "daemon", class: "alert", key: "legion-outbox:41" })
    );
    expect(classify(copied)).toEqual({ kind: "agent" });
  });

  test("an agent's message on any other topic does not reach it", () => {
    for (const topic of [
      "notifications.agent.ses_other",
      "notifications.role.legion-acme-acme-7-architect",
      "notifications.role.legion-bet-controller",
      "notifications.legion.acme.ACME-7",
      "notifications.legion.acme.controller",
      "notifications.dispatch.issue.ACME-7.message",
    ]) {
      expect(classify(sessionMessage(topic)).kind).toBe("drop");
    }
    expect(
      classify(sessionMessage(`notifications.role.${ROLE}`), { ...ADDRESS, role: undefined }).kind
    ).toBe("drop");
  });

  test("GitHub events on topics it did not subscribe to and Envoy's own notices do not reach it", () => {
    for (const topic of [
      SPEC_LOCKS,
      "notifications.github.acme.widgets.pr.42",
      "notifications.github.acme.widgets.workflow.ci_yaml.completed",
    ]) {
      expect(classify(githubEvent(topic)).kind).toBe("drop");
    }
    expect(classify(envelope({ source: "envoy", payload: "{}" })).kind).toBe("drop");
  });

  test("an event on a topic the controller subscribed to itself reaches it, whatever its source", () => {
    const own = (...ownTopics: string[]): ControllerAddress => ({ ...ADDRESS, ownTopics });
    expect(classify(githubEvent(SPEC_LOCKS), own(SPEC_LOCKS))).toEqual({ kind: "subscribed" });
    expect(
      classify(
        githubEvent("notifications.github.acme.widgets.pr.42"),
        own("notifications.github.acme.widgets.>")
      )
    ).toEqual({ kind: "subscribed" });
    expect(
      classify(
        slackEvent({ subtype: "bot_message", bot_id: "B1" }),
        own("notifications.slack.*.C1.>")
      )
    ).toEqual({ kind: "subscribed" });
    // An issue topic it subscribed to in the new form covers the event Dispatch publishes in the
    // old form.
    expect(
      classify(
        dispatchEvent("issue.updated", { status: "in_progress" }, agent),
        own("notifications.dispatch.issue.ACME.ACME-7.>")
      )
    ).toEqual({ kind: "subscribed" });
    // Another branch's push, on a subject none of its own topics covers, is cut.
    expect(
      classify(githubEvent("notifications.github.acme.widgets.push.branch.main"), own(SPEC_LOCKS))
        .kind
    ).toBe("drop");
    // The session follows its own subject for its messages: an event that reaches it there is
    // judged by whom it is addressed to, and so is one on a role topic.
    for (const subject of [`notifications.agent.${SESSION}`, `notifications.role.${ROLE}`]) {
      expect(
        classify(
          githubEvent("notifications.github.acme.widgets.pr.42"),
          own(`notifications.agent.${SESSION}`, `notifications.role.${ROLE}`),
          subject
        ).kind
      ).toBe("drop");
    }
  });

  test("a person's Dispatch message, answer and comment reach it, and so does a status change", () => {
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

  test("an agent's Dispatch comment that mentions the controller's role or session reaches it", () => {
    for (const mention of [
      { target: `role:${ROLE}`, delivery: "aside", session_id: null },
      { target: `role:ACME.${ROLE}`, delivery: "aside", session_id: null },
      { target: `session:${SESSION}`, delivery: "aside", session_id: SESSION },
      { target: "role:legion-acme-lead", delivery: "aside", session_id: SESSION },
    ]) {
      expect(classify(agentComment([mention]))).toEqual({ kind: "agent" });
    }
  });

  test("an agent's Dispatch message aimed at the controller, or a reply in a thread aimed at it, reaches it", () => {
    for (const payload of [
      { id: "m-5", body: "ACME-7 is blocked.", target: `role:${ROLE}` },
      { id: "m-6", body: "ACME-7 is blocked.", target: `session:${SESSION}` },
      { id: "m-7", body: "Done.", in_reply_to: "m-5", thread_target: `role:${ROLE}` },
    ]) {
      expect(classify(dispatchEvent("message.created", payload, agent))).toEqual({
        kind: "agent",
      });
    }
  });

  // Dispatch's outbox sends an answer to each party its text names (`named_targets`), so an
  // answer an agent wrote that names the controller is a request addressed to it.
  test("an agent's answer whose text names the controller's role or session reaches it; one naming another role does not", () => {
    const answer = (named: string[], actor: Record<string, unknown>): Envelope =>
      dispatchEvent(
        "ask.answered",
        {
          id: "ask-2",
          opened_event_id: 7,
          answer: { id: "answer-2", text: "Option one; the controller orders ACME-7 first." },
          named_targets: named,
        },
        actor
      );
    for (const actor of [agent, acting]) {
      expect(classify(answer([`role:${ROLE}`], actor))).toEqual({ kind: "agent" });
      expect(classify(answer([`session:${SESSION}`], actor))).toEqual({ kind: "agent" });
      expect(classify(answer(["role:legion-bet-controller"], actor)).kind).toBe("drop");
      expect(classify(answer([], actor)).kind).toBe("drop");
    }
  });

  test("an agent's targeted Dispatch delivery to the controller reaches it", () => {
    expect(classify(targetedAgentComment())).toEqual({ kind: "agent" });
  });

  // A targeted frame the renderer cannot read (`rejectedDelivery`) still names its attempt, and
  // Dispatch relays it only to its target: it reaches the Envoy entry, which refuses it by name as
  // every session does, rather than being dropped with its attempt unanswered.
  test("a targeted Dispatch frame the renderer cannot read is addressed to the controller", () => {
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
    expect(classify(unreadable)).toEqual({ kind: "agent" });
  });

  test("a person's credential used by an agent counts as an agent: its mention of the controller reaches it, and nothing else of it", () => {
    expect(
      classify(
        dispatchEvent(
          "comment.created",
          {
            id: "c-2",
            body: "hi",
            mentions: [{ target: `role:${ROLE}`, delivery: "aside", session_id: null }],
          },
          acting
        )
      )
    ).toEqual({ kind: "agent" });
    expect(classify(dispatchEvent("message.created", { id: "m-4", body: "hi" }, acting)).kind).toBe(
      "drop"
    );
  });

  test("an agent's Dispatch event that names no controller, or another one, does not reach it", () => {
    for (const event of [
      dispatchEvent("message.created", { id: "m-3", body: "hi" }, agent),
      dispatchEvent("issue.updated", { status: "in_progress" }, agent),
      dispatchEvent(
        "message.created",
        { id: "m-8", body: "hi", target: "role:legion-bet-controller" },
        agent
      ),
      agentComment([]),
      agentComment([
        { target: "role:legion-bet-controller", delivery: "aside", session_id: "ses_bet" },
      ]),
      agentComment([{ target: "session:ses_other", delivery: "aside", session_id: "ses_other" }]),
      // A role that is neither form of a role (`canonicalRole`) names no controller.
      agentComment([{ target: `role:X.Y.${ROLE}`, delivery: "aside", session_id: null }]),
      dispatchEvent(
        "issue.updated",
        { status: "done" },
        { kind: "system", id: "parent-status-rule" }
      ),
    ]) {
      expect(classify(event).kind).toBe("drop");
    }
  });

  test("a person's Slack message reaches it; a bot's, an edit and a deletion do not", () => {
    expect(classify(slackEvent({}))).toEqual({ kind: "person" });
    expect(classify(slackEvent({ bot_id: "B1", user_id: "" })).kind).toBe("drop");
    expect(classify(slackEvent({ subtype: "bot_message", bot_id: "B1" })).kind).toBe("drop");
    expect(classify(slackEvent({ subtype: "message_changed" })).kind).toBe("drop");
    expect(classify(slackEvent({ subtype: "message_deleted", user_id: "" })).kind).toBe("drop");
  });

  test("a person's message on another channel of theirs reaches it", () => {
    for (const source of ["whatsapp", "human", "ghostwispr"] as const) {
      expect(classify(envelope({ source, payload: "Stop the BET tree." }))).toEqual({
        kind: "person",
      });
    }
  });

  test("a frame with no envelope does not reach it", () => {
    const rendered = renderInbound("not an envelope", SESSION);
    expect(rendered.envelope).toBeUndefined();
    expect(controllerInbound(rendered, `notifications.agent.${SESSION}`, ADDRESS).kind).toBe(
      "drop"
    );
  });
});

describe("the daemon's own notice texts", () => {
  // The Go daemon writes these (packages/contracts/fixtures/daemon-notice), so both languages
  // read one text. A fixture holds the payload the daemon publishes, as its JSON text or as that
  // JSON.
  const fixture = (name: string): Envelope => {
    const text: unknown = JSON.parse(
      readFileSync(
        new URL(`../../contracts/fixtures/daemon-notice/${name}.json`, import.meta.url),
        "utf8"
      )
    );
    return daemonNotice(typeof text === "string" ? JSON.parse(text) : (text as object));
  };

  test("a controller wake and both escalations reach it", () => {
    for (const name of [
      "controller-wake",
      "controller-escalation",
      "controller-architect-escalation",
    ]) {
      expect(classify(fixture(name))).toEqual({ kind: "daemon" });
    }
  });

  // The daemon sends an alert to the deployment's alert route. One that reaches the controller's
  // lane all the same, marked as an alert, is cut.
  test("the daemon's alert does not reach it", () => {
    expect(classify(fixture("controller-alert")).kind).toBe("drop");
  });
});
