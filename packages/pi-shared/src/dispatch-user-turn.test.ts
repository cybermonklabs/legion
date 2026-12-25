import { describe, expect, test } from "bun:test";
import { renderInbound } from "@legion/envoy-client/delivery";
import { type CommentFrameOptions, commentFrame } from "../test/comment-frames";
import {
  isTargetedPost,
  recordsTake,
  typedInputReply,
  withAnswerRoute,
} from "./dispatch-user-turn";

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

// Each plugin answers a comment frame's attempt at the direct-reply route when its payload names a
// session as the post's owner, or names no owner at all, and at the comment reply route otherwise.
// A rule that read the event header, or no member at all, sends one of these to the wrong route.
describe("withAnswerRoute", () => {
  const SESSION = "ses_reader";
  const ID = "55555555-5555-4555-8555-555555555555";
  const DIRECT_REPLIES = `/api/v1/comments/${ID}/direct-replies`;
  const REPLY = `/api/v1/comments/${ID}/reply`;

  const answered = (options: Omit<CommentFrameOptions, "session" | "id" | "body">) => {
    const rendered = renderInbound(
      commentFrame({ session: SESSION, id: ID, body: "Look at the build.", ...options }),
      SESSION,
      `notifications.agent.${SESSION}`
    );
    expect(rendered.delivery).toMatchObject({ resource: "comment", id: ID });
    const { delivery } = withAnswerRoute(rendered);
    return { direct: delivery?.direct, replyPath: delivery?.replyPath };
  };

  test("a direct post is answered at the direct-reply route", () => {
    expect(answered({})).toEqual({ direct: true, replyPath: DIRECT_REPLIES });
  });

  test("a broadcast copy is answered at the direct-reply route", () => {
    expect(answered({ broadcastId: "66666666-6666-4666-8666-666666666666" })).toEqual({
      direct: true,
      replyPath: DIRECT_REPLIES,
    });
  });

  // A carried post to a role that no session owns yet names no owner: the listener kept its
  // attempt for the role, and its frame's header is built from the row.
  test("an ownerless carried role post is answered at the direct-reply route", () => {
    expect(
      answered({
        target: "role:controller",
        owner: { direct_session_id: null, issue_key: null, artifact_id: null },
      })
    ).toEqual({ direct: true, replyPath: DIRECT_REPLIES });
  });

  test("an issue comment's mention is answered at the comment reply route", () => {
    expect(
      answered({ owner: { direct_session_id: null, issue_key: "INFRA-7", artifact_id: null } })
    ).toEqual({ direct: undefined, replyPath: REPLY });
  });

  // A carried post's header names no issue; its payload names the issue the post is on.
  test("a carried issue post, whose header names no issue, is answered at the comment reply route", () => {
    expect(
      answered({
        owner: { direct_session_id: null, issue_key: "INFRA-7", artifact_id: null },
        eventIssueKey: null,
      })
    ).toEqual({ direct: undefined, replyPath: REPLY });
  });

  test("a document comment's mention is answered at the comment reply route", () => {
    expect(
      answered({
        owner: {
          direct_session_id: null,
          issue_key: null,
          artifact_id: "77777777-7777-4777-8777-777777777777",
        },
      })
    ).toEqual({ direct: undefined, replyPath: REPLY });
  });
});

describe("recordsTake", () => {
  const SESSION = "ses_reader";
  const delivery = (options: Omit<CommentFrameOptions, "session" | "id" | "body">) =>
    withAnswerRoute(
      renderInbound(
        commentFrame({
          session: SESSION,
          id: "88888888-8888-4888-8888-888888888888",
          body: "Look at the build.",
          ...options,
        }),
        SESSION,
        `notifications.agent.${SESSION}`
      )
    ).delivery;

  test("a host records the take of every delivery, an issue or a document comment's mention included, which isTargetedPost leaves out", () => {
    const direct = delivery({});
    const onIssue = delivery({
      owner: { direct_session_id: null, issue_key: "INFRA-7", artifact_id: null },
    });
    const onDocument = delivery({
      owner: {
        direct_session_id: null,
        issue_key: null,
        artifact_id: "77777777-7777-4777-8777-777777777777",
      },
    });
    if (direct === undefined) throw new Error("the direct post's frame must render a delivery");
    const message = { ...direct, resource: "message" as const, direct: undefined };
    for (const each of [direct, message, onIssue, onDocument]) expect(recordsTake(each)).toBe(true);
    expect([onIssue, onDocument].map(isTargetedPost)).toEqual([false, false]);
    expect(recordsTake(undefined)).toBe(false);
  });
});
