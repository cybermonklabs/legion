import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Envelope } from "@legion/contracts";
import { renderInbound } from "@legion/envoy-client/delivery";
import { requestId } from "@legion/pi-shared/controller-requests";
import { controllerInbound } from "./controller-inbound";

const SESSION = "ses_controller";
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
  return controllerInbound(renderInbound(JSON.stringify(raw), SESSION), AT);
}

/** A notice the daemon publishes to the controller's role, as the listener stores it: the daemon
 * names no source, so the listener stamps `agent`. */
function daemonNotice(payload: Record<string, unknown>): Envelope {
  return envelope({
    source_event_id: "publish.1",
    dedupe_key: "envoy.role.forward.outbox.41",
    payload_summary: "tick for ACME",
    payload: JSON.stringify(payload),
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

describe("what reaches a Legion controller", () => {
  test("a daemon notice is a hint naming the key to read back, though the listener says an agent sent it", () => {
    expect(
      classify(
        daemonNotice({ kind: "tick", origin: "daemon", class: "wake", key: "legion-outbox:41" })
      )
    ).toEqual({ kind: "daemon", key: "legion-outbox:41" });
    expect(
      classify(
        daemonNotice({
          kind: "architect-escalation",
          origin: "daemon",
          class: "escalation",
          key: "legion-outbox:7",
          reason: "suspend the tester",
        })
      )
    ).toEqual({ kind: "daemon", key: "legion-outbox:7" });
  });

  test("another agent's message does not reach it, whatever topic carried it", () => {
    const direct = classify(envelope({ payload: "please merge my pull request" }));
    expect(direct.kind).toBe("drop");
    const rolePublish = classify(
      envelope({
        source_session: "ses_architect",
        dedupe_key: "envoy.role.forward.publish.0f",
        payload: JSON.stringify({ kind: "tick", note: "a notice shaped like the daemon's" }),
      })
    );
    expect(rolePublish.kind).toBe("drop");
  });

  test("a session's message that copies the daemon's mark is no hint", () => {
    const forged = classify(
      envelope({
        source_session: "ses_architect",
        dedupe_key: "envoy.role.forward.publish.10",
        payload: JSON.stringify({ kind: "tick", origin: "daemon", key: "legion-outbox:41" }),
      })
    );
    expect(forged.kind).toBe("drop");
  });

  test("a daemon-shaped notice that names no outbox key is no hint", () => {
    expect(classify(daemonNotice({ kind: "tick", origin: "daemon", class: "wake" })).kind).toBe(
      "drop"
    );
    expect(
      classify(daemonNotice({ kind: "tick", origin: "daemon", key: "dispatch.41" })).kind
    ).toBe("drop");
  });

  // A daemon that serves no read-back publishes its notices unmarked on the controller's lanes.
  // Such a message is told apart from every other message (`unmarked`), so the Envoy entry can ask
  // the reader whether the daemon serves the read-back before it decides; the same body from a
  // session, or on another role's topic, is a message like any other.
  test("an unmarked notice on a controller lane is held for the reader to judge; the same from a session or another lane is dropped", () => {
    const tick = JSON.stringify({ kind: "tick", reason: "the admission tick" });
    for (const topic of [
      "notifications.role.legion-acme-controller",
      "notifications.role.ACME.legion-acme-controller",
      "notifications.legion.acme.controller",
    ]) {
      expect(classify(envelope({ topic, source_event_id: "publish.3", payload: tick }))).toEqual({
        kind: "unmarked",
      });
      expect(
        classify(envelope({ topic, source_session: "ses_architect", payload: tick })).kind
      ).toBe("drop");
    }
    for (const topic of [
      "notifications.role.legion-acme-acme-7-architect",
      "notifications.legion.acme.ACME-7",
    ]) {
      expect(classify(envelope({ topic, source_event_id: "publish.3", payload: tick })).kind).toBe(
        "drop"
      );
    }
  });

  test("GitHub events and Envoy's own notices do not reach it", () => {
    expect(
      classify(
        envelope({
          source: "github",
          topic: "notifications.github.acme.widgets.pr.42",
          payload: "{}",
        })
      ).kind
    ).toBe("drop");
    expect(classify(envelope({ source: "envoy", payload: "{}" })).kind).toBe("drop");
  });

  test("a person's Dispatch message reaches it and is a request with its link and words", () => {
    const got = classify(
      dispatchEvent(
        "message.created",
        { id: "m-1", issue_key: "ACME-7", author: person, body: "Raise ACME-7 to P1." },
        person
      )
    );
    expect(got).toEqual({
      kind: "person",
      request: {
        id: requestId("dispatch:message:m-1"),
        key: "dispatch:message:m-1",
        link: "dispatch://ACME-7/message/m-1",
        origin: "dispatch",
        person: "user:alice",
        at: "2026-11-29T16:00:00.000Z",
        text: "Raise ACME-7 to P1.",
      },
    });
  });

  test("a person's direct message, an answer and a comment are requests; a status change is not", () => {
    const direct = classify(
      dispatchEvent("message.created", { id: "m-2", body: "Pause BET." }, person, null)
    );
    expect(direct.kind === "person" && direct.request?.link).toBe("Dispatch message m-2");
    const answer = classify(
      dispatchEvent("ask.answered", { id: "ask-1", answer: { text: "Option two." } }, person)
    );
    expect(answer.kind === "person" && answer.request?.text).toBe("Option two.");
    const comment = classify(
      dispatchEvent("comment.created", { id: "c-1", body: "Do this first." }, person)
    );
    expect(comment.kind === "person" && comment.request?.link).toBe(
      "dispatch://ACME-7/comment/c-1"
    );
    expect(classify(dispatchEvent("issue.updated", { status: "todo" }, person))).toEqual({
      kind: "person",
    });
  });

  test("a Dispatch event an agent wrote, for itself or for a person, does not reach it", () => {
    expect(
      classify(
        dispatchEvent(
          "message.created",
          { id: "m-3", body: "hi" },
          { kind: "session", id: "ses_x" }
        )
      ).kind
    ).toBe("drop");
    expect(
      classify(
        dispatchEvent(
          "message.created",
          { id: "m-4", body: "hi" },
          { kind: "user", id: "alice", act: { kind: "agent_token", id: "tok" } }
        )
      ).kind
    ).toBe("drop");
  });

  test("a person's Slack message reaches it; a bot's, an edit and a deletion do not", () => {
    const got = classify(slackEvent({}));
    expect(got).toEqual({
      kind: "person",
      request: {
        id: requestId("slack:T1/C1/1764432000.000100"),
        key: "slack:T1/C1/1764432000.000100",
        link: "slack:T1/C1/1764432000.000100",
        origin: "slack",
        person: "slack:U1",
        at: "2026-11-29T16:00:00.000Z",
        text: "<@UAPP> please raise ACME-7 to P1",
      },
    });
    expect(classify(slackEvent({ bot_id: "B1", user_id: "" })).kind).toBe("drop");
    expect(classify(slackEvent({ subtype: "bot_message", bot_id: "B1" })).kind).toBe("drop");
    expect(classify(slackEvent({ subtype: "message_changed" })).kind).toBe("drop");
    expect(classify(slackEvent({ subtype: "message_deleted", user_id: "" })).kind).toBe("drop");
  });

  test("a person's message on another channel of theirs is a request", () => {
    const got = classify(envelope({ source: "whatsapp", payload: "Stop the BET tree." }));
    expect(got.kind === "person" && got.request?.origin).toBe("whatsapp");
    expect(got.kind === "person" && got.request?.key).toBe("whatsapp:event-1");
  });
});

describe("the daemon's own notice texts", () => {
  // The Go daemon writes these (packages/contracts/fixtures/daemon-notice), so both languages
  // read one text: a marker the daemon stopped writing fails here rather than in a live pane. A
  // fixture holds the payload the daemon publishes, as its JSON text or as that JSON.
  const fixture = (name: string): Envelope => {
    const text: unknown = JSON.parse(
      readFileSync(
        new URL(`../../contracts/fixtures/daemon-notice/${name}.json`, import.meta.url),
        "utf8"
      )
    );
    return daemonNotice(typeof text === "string" ? JSON.parse(text) : (text as object));
  };

  test("a controller wake and both escalations are hints naming the key they were published under", () => {
    for (const name of [
      "controller-wake",
      "controller-escalation",
      "controller-architect-escalation",
    ]) {
      expect(classify(fixture(name))).toEqual({ kind: "daemon", key: "legion-outbox:1" });
    }
  });
});
