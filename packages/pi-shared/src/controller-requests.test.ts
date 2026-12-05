import { describe, expect, test } from "bun:test";
import {
  CONTROLLER_REQUEST_ENTRY,
  capturedRequest,
  capturedRequests,
  REQUEST_TEXT_LIMIT,
  requestId,
} from "./controller-requests";

const parts = {
  key: "dispatch:message:5f0c",
  link: "dispatch://ACME-7/message/5f0c",
  origin: "dispatch",
  person: "user:alice",
  at: "2026-11-29T16:00:00.000Z",
  text: "  Please move ACME-7 to todo.  ",
};

function entry(data: unknown, customType = CONTROLLER_REQUEST_ENTRY): unknown {
  return { type: "custom", customType, id: "e1", parentId: null, timestamp: "", data };
}

describe("a person's request to the controller", () => {
  test("is named by its key alone, so two copies of one message are one request", () => {
    expect(requestId("dispatch:message:5f0c")).toMatch(/^R-[0-9a-f]{8}$/);
    expect(requestId("dispatch:message:5f0c")).toBe(requestId("dispatch:message:5f0c"));
    expect(requestId("dispatch:message:5f0c")).not.toBe(requestId("dispatch:message:5f0d"));
    expect(capturedRequest(parts).id).toBe(requestId(parts.key));
  });

  test("keeps the person's words, trimmed, and cuts them past the limit saying so", () => {
    expect(capturedRequest(parts).text).toBe("Please move ACME-7 to todo.");
    const long = capturedRequest({ ...parts, text: "x".repeat(REQUEST_TEXT_LIMIT + 5) }).text;
    expect(long.startsWith("x".repeat(REQUEST_TEXT_LIMIT))).toBe(true);
    expect(long).toContain(`cut at ${REQUEST_TEXT_LIMIT} characters`);
    expect(long).not.toContain("x".repeat(REQUEST_TEXT_LIMIT + 1));
  });

  test("is read back from the transcript once, in arrival order, passing over what it cannot read", () => {
    const first = capturedRequest(parts);
    const second = capturedRequest({ ...parts, key: "slack:T1/C1/1.2", link: "slack:T1/C1/1.2" });
    const entries = [
      entry(first),
      entry({ ...first, text: 7 }),
      entry(second, "legion-phase-stall"),
      entry(second),
      entry(first),
      { type: "message", message: { role: "user" } },
    ];
    expect(capturedRequests(entries)).toEqual([first, second]);
    expect(capturedRequests([])).toEqual([]);
  });
});
