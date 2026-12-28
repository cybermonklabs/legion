import { describe, expect, test } from "bun:test";
import { renderInbound } from "@legion/envoy-client/delivery";
import { commentFrame } from "../test/comment-frames";
import { isTargetedPost, typedInputReply } from "./dispatch-user-turn";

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
