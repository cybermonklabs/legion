import { expect, test } from "bun:test";
import type { PiApi } from "@legion/pi-shared/pi-types";
import type { StallEvidence } from "@legion/pi-shared/stall-watchdog";
import { settled } from "@legion/test-fixtures/wait";
import { recoverStalledCall } from "./stall-recovery";

test.each([
  {
    description: "declines",
    background: () => undefined,
  },
  {
    description: "throws",
    background: () => {
      throw new Error("fixture refused promotion");
    },
    reason: "fixture refused promotion",
  },
])("a host that $description leaves one foreground notice", async ({ background, reason }) => {
  const attempted: string[] = [];
  const sent: Parameters<PiApi["sendMessage"]>[] = [];
  const reported = Promise.withResolvers<StallEvidence>();
  recoverStalledCall({
    context: {
      backgroundToolCall: (id) => {
        attempted.push(id);
        return background();
      },
    },
    call: {
      toolName: "custom_tool",
      toolCallId: "toolu_held",
      input: {},
      startedAt: 1_000,
      deadlineMs: undefined,
      handled: false,
    },
    overdue: { rule: { kind: "bound", boundMs: 2_000 }, pastMs: 1, openMs: 2_001 },
    sendMessage: (...message) => {
      sent.push(message);
    },
    tellOverdue: async (evidence) => {
      reported.resolve(evidence);
    },
    log: { debug: () => {}, warn: () => {} },
  });
  expect(attempted).toEqual(["toolu_held"]);
  expect(sent).toEqual([
    [
      {
        customType: "legion-stall-foreground",
        content: expect.stringContaining("toolu_held"),
        display: true,
      },
      { deliverAs: "followUp", triggerTurn: false },
    ],
  ]);
  if (reason !== undefined) {
    expect(sent[0]?.[0]).toMatchObject({ content: expect.stringContaining(reason) });
  }
  const evidence = await settled("the worker's stall diagnostics", reported.promise);
  expect(evidence.call.toolCallId).toBe("toolu_held");
});
