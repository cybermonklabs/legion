import { describe, expect, test } from "bun:test";
import { renderInbound } from "@legion/envoy-client/delivery";
import type { HandledIdentity } from "@legion/envoy-client/host/identity";
import type {
  Binding,
  CompletionPayload,
  DispatchAnswer,
  DurableEffect,
  HostRecord,
  HostRecordKind,
  HostRecordPayloads,
  RowReference,
} from "@legion/envoy-client/host/records";
import { commentFrame } from "../test/comment-frames";
import {
  HANDLED_ATTEMPT_ENTRY,
  handledMessages,
  hostRecordsFromEntry,
  isTargetedPost,
  typedInputReply,
} from "./dispatch-user-turn";

const BINDING: Binding = { sessionId: "reader-session", journalId: "reader-journal" };
const AT = 1_700_000_000_000;

function person(id: string, binding = BINDING): HandledIdentity {
  return {
    sessionId: binding.sessionId,
    source: "dispatch",
    eventId: `event-${id}`,
    person: {
      resource: "message",
      id,
      target: `session:${binding.sessionId}`,
      mode: "steer",
      attempt: 1,
    },
  };
}

function record<Kind extends HostRecordKind>(
  id: string,
  kind: Kind,
  payload: HostRecordPayloads[Kind],
  binding = BINDING
): HostRecord<Kind> {
  return {
    format: 1,
    required: true,
    ...binding,
    id,
    recordedAt: AT,
    kind,
    payload,
  } as HostRecord<Kind>;
}

function row(id: string, binding = BINDING): RowReference {
  return {
    binding,
    journal: { journalId: binding.journalId, incarnation: binding.journalId },
    location: { kind: "entry", entryId: id, ordinal: 1 },
  };
}

function effect(id: string, binding = BINDING): DurableEffect {
  const reference = row(id, binding);
  return {
    kind: "conversation",
    row: reference,
    receipt: {
      binding,
      journal: reference.journal,
      frontier: { kind: "entry", entryId: id, ordinal: 1 },
      fence: { kind: "local" },
    },
    confirmedAt: AT,
  };
}

function answer(id: string): DispatchAnswer {
  return {
    kind: "dispatch-answer",
    resource: "message",
    id,
    attempt: 1,
    target: `session:${BINDING.sessionId}`,
    mode: "steer",
    confirmedAt: AT,
  };
}

function saved(records: readonly HostRecord[]) {
  return { type: "custom", customType: "envoy-host-record", data: { records } };
}

function shown(id: string, binding = BINDING): HostRecord<"completion"> {
  return record(
    `shown-${id}`,
    "completion",
    {
      identity: person(id, binding),
      confirmation: "confirmed",
      outcome: { kind: "conversation", shown: true, effect: effect(id, binding) },
    },
    binding
  );
}

describe("handledMessages", () => {
  test("retains a shown person's message from append-only host records without a legacy marker", () => {
    const entries = [
      saved([
        record("accepted", "acceptance-attempt", {
          identity: person("taken"),
          acceptedAt: AT,
        }),
      ]),
      { type: "message", message: { role: "user", tag: "taken", content: "Do this." } },
      saved([shown("taken")]),
    ];
    expect([...handledMessages(entries)]).toEqual(["taken"]);
  });

  test("a tagged row shows a message before its completion is saved only where its own session accepted it from Dispatch", () => {
    const accepted = (identity: HandledIdentity, binding = BINDING) =>
      record(
        `accepted-${identity.person?.id}`,
        "acceptance-attempt",
        { identity, acceptedAt: AT },
        binding
      );
    const parent = { sessionId: "parent-session", journalId: "parent-journal" };
    const tagged = (tag: string) => ({
      type: "message",
      message: { role: "user", tag, content: "Do this." },
    });
    const history = [
      saved([accepted(person("parent-only", parent), parent)]),
      saved([accepted({ ...person("other-source"), source: "slack" }), accepted(person("taken"))]),
      tagged("never-accepted"),
      tagged("parent-only"),
      tagged("other-source"),
    ];
    expect([...handledMessages(history)]).toEqual([]);
    expect([...handledMessages([...history, tagged("taken")])]).toEqual(["taken"]);
  });

  test("retains shown completions from an unconfirmed host and answered side questions", () => {
    const payloads: readonly CompletionPayload[] = [
      {
        identity: person("upstream"),
        confirmation: "unconfirmed-host",
        outcome: {
          kind: "conversation",
          shown: true,
          row: row("upstream"),
          writtenAt: AT,
        },
      },
      {
        identity: person("aside"),
        confirmation: "confirmed",
        outcome: { kind: "answered-side-question", shown: true, answer: answer("aside") },
      },
    ];
    expect([
      ...handledMessages([
        saved(payloads.map((payload, index) => record(`shown-${index}`, "completion", payload))),
      ]),
    ]).toEqual(["upstream", "aside"]);
  });

  test("counts no message that was only accepted, attributed or ended without a display", () => {
    const attributed = person("attributed");
    const records: HostRecord[] = [
      record("accepted", "acceptance-attempt", { identity: person("accepted"), acceptedAt: AT }),
      record("attribution", "person-row", {
        identity: attributed,
        attribution: {
          resource: "message",
          id: "attributed",
          target: `session:${BINDING.sessionId}`,
          mode: "steer",
          attempt: 1,
          recipient: BINDING.sessionId,
          uuid: "00000000-0000-4000-8000-000000000001",
        },
      }),
      ...(["refused", "withdrawn", "failed", "passed-over"] as const).map((kind) =>
        record(`ended-${kind}`, "completion", {
          identity: person(kind),
          confirmation: "confirmed",
          outcome: { kind, shown: false, reason: "No conversation input was shown." },
        })
      ),
      ...(["stop-not-known", "answered-command"] as const).map((kind) =>
        record(`ended-${kind}`, "completion", {
          identity: person(kind),
          confirmation: "confirmed",
          outcome: { kind, shown: false, answer: answer(kind) },
        })
      ),
      shown("neighbour"),
    ];
    expect([...handledMessages([saved(records)])]).toEqual(["neighbour"]);
  });

  test("a late display confirmation adds the taken message without treating Stop as a take", () => {
    const entries = [
      saved([
        shown("neighbour"),
        record("uncertain-stop", "completion", {
          identity: person("late"),
          confirmation: "confirmed",
          outcome: { kind: "stop-not-known", shown: false, answer: answer("late") },
        }),
      ]),
    ];
    expect([...handledMessages(entries)]).toEqual(["neighbour"]);
    entries.push(
      saved([
        record("late-display", "display-confirmed", {
          completionId: "uncertain-stop",
          effect: effect("late"),
        }),
      ])
    );
    expect([...handledMessages(entries)]).toEqual(["neighbour", "late"]);
  });

  test("a direct post is a person's words as a message is, and a comment that mentions the session is not", () => {
    const comment = (id: string, post: { readonly direct?: true }): HandledIdentity => {
      const { person: base, ...identity } = person(id);
      if (base === undefined) throw new Error("the identity names no person");
      return { ...identity, person: { ...base, resource: "comment", ...post } };
    };
    const completed = (id: string, post: { readonly direct?: true }) =>
      record(`shown-${id}`, "completion", {
        identity: comment(id, post),
        confirmation: "confirmed",
        outcome: { kind: "conversation", shown: true, effect: effect(id) },
      });
    const accepted = record("accepted", "acceptance-attempt", {
      identity: comment("own-row", { direct: true }),
      acceptedAt: AT,
    });
    expect([
      ...handledMessages([
        saved([completed("post", { direct: true }), completed("mention", {}), accepted]),
        { type: "message", message: { role: "user", tag: "own-row" } },
      ]),
    ]).toEqual(["post", "own-row"]);
  });

  test("keeps old history and copied parent records beside the fork's own completions", () => {
    const parent = { sessionId: "parent-session", journalId: "parent-journal" };
    const entries = [
      {
        type: "custom",
        customType: HANDLED_ATTEMPT_ENTRY,
        data: { message_id: "legacy", attempt: 1 },
      },
      saved([shown("parent", parent)]),
      { type: "reset_boundary" },
      saved([shown("fork")]),
    ];
    expect([...handledMessages(entries)]).toEqual(["legacy", "parent", "fork"]);
  });

  test("reads each stored record's data once across growing histories and different branches", () => {
    let reads = 0;
    const stored = {
      type: "custom",
      customType: "envoy-host-record",
      get data() {
        reads += 1;
        return { records: [shown("first")] };
      },
    };
    const first = [{ type: "session_init", id: "one" }, stored];
    expect([...handledMessages(first)]).toEqual(["first"]);
    expect([...handledMessages(first.slice())]).toEqual(["first"]);
    expect([...handledMessages([{ type: "session_init", id: "two" }, stored])]).toEqual(["first"]);
    expect(reads).toBe(1);
    const grown = [...first, saved([shown("second")])];
    expect([...handledMessages(grown)]).toEqual(["first", "second"]);
    expect([...handledMessages(grown.slice())]).toEqual(["first", "second"]);
    expect(hostRecordsFromEntry(stored)).toHaveLength(1);
    expect(reads).toBe(1);
  });
});

describe("typedInputReply", () => {
  test("a withdrawn input gets no reply, even when the host returns output", () => {
    for (const text of ["Do not run this queued Send.", "/skill:review queued arguments"]) {
      expect(typedInputReply(text, { handled: "withdrawn" })).toBeUndefined();
      expect(
        typedInputReply(text, { handled: "withdrawn", output: "Output prepared before Stop." })
      ).toBeUndefined();
    }
  });

  test("a non-withdrawn prompt or command still returns its output", () => {
    expect(
      typedInputReply("/force:read queued arguments", {
        handled: "prompt",
        output: "Next turn forced to use read.",
      })
    ).toBe("Next turn forced to use read.");
    expect(typedInputReply("/jobs", { handled: "command", output: "3 jobs running" })).toBe(
      "3 jobs running"
    );
  });
});

// If this test fails because it is brittle, delete it.
test("isTargetedPost holds a direct post and a message, and no comment that mentions the session on an issue or a document", () => {
  const delivery = (issue_key: string | null, artifact_id: string | null, direct: string | null) =>
    renderInbound(
      commentFrame({
        session: "ses_reader",
        id: "88888888-8888-4888-8888-888888888888",
        body: "Look at the build.",
        owner: { direct_session_id: direct, issue_key, artifact_id },
      }),
      "ses_reader"
    ).delivery;
  const direct = delivery(null, null, "ses_reader");
  if (direct === undefined) throw new Error("the direct post's frame must render a delivery");
  const { direct: _direct, ...message } = { ...direct, resource: "message" as const };

  expect([direct, message].map(isTargetedPost)).toEqual([true, true]);
  expect(
    [
      delivery("INFRA-7", null, null),
      delivery(null, "77777777-7777-4777-8777-777777777777", null),
      undefined,
    ].map(isTargetedPost)
  ).toEqual([false, false, false]);
});
