import { expect, test } from "bun:test";
import { OmpCallRecords } from "./omp-call-records";

test("the calls of a reply with no start entry read their results once, at the first draw, and never a result's details", () => {
  let resultReads = 0;
  let detailsReads = 0;
  const result = (toolCallId: string, isError: boolean, timestamp: number) => {
    const message = {
      content: [{ text: "done", type: "text" }],
      get details() {
        detailsReads += 1;
        return { exitCode: isError ? 1 : 0 };
      },
      isError,
      role: "toolResult",
      timestamp,
      toolCallId,
      toolName: "bash",
    };
    return Object.defineProperty({ id: `r-${toolCallId}`, type: "message" }, "message", {
      enumerable: true,
      get() {
        resultReads += 1;
        return message;
      },
    });
  };
  const records = new OmpCallRecords();
  for (const entry of [
    {
      id: "a1",
      message: {
        content: [
          { arguments: {}, id: "call-1", name: "bash", type: "toolCall" },
          { arguments: {}, id: "call-2", name: "bash", type: "toolCall" },
        ],
        role: "assistant",
        stopReason: "toolUse",
        timestamp: 1_000,
      },
      type: "message",
    },
    result("call-1", true, 1_200),
    result("call-2", false, 1_300),
  ]) {
    records.replies.add(entry);
  }
  resultReads = 0;

  const draws = [1, 2, 3].flatMap(() => [
    records.record("call-1", 1_000),
    records.record("call-2", 1_000),
  ]);
  expect(draws).toEqual(
    [1, 2, 3].flatMap(() => [
      { ended: "failed", endedAt: 1_200 },
      { ended: "completed", endedAt: 1_300 },
    ])
  );
  expect(resultReads).toBe(2);
  expect(detailsReads).toBe(0);
});
