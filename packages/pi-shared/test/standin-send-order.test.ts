import { describe, expect, test } from "bun:test";
import { formatSendOrder, inSendOrder, parseSendOrder, type SendOrder } from "./standin-send-order";

const THREAD = "00000000-0000-4000-8000-000000000001";
const OTHER_THREAD = "00000000-0000-4000-8000-000000000002";

function sent(path: string, call: number, launch = 0, thread = THREAD) {
  return { path, sendOrder: { launch, thread, call } };
}

const paths = (requests: readonly { readonly path: string }[]) => requests.map(({ path }) => path);

describe("the order in which Oh My Pi sent a pane's requests", () => {
  test("is the order of the calls, not the order of the record", () => {
    const recorded = [sent("/model", 3), sent("/report", 10), sent("/owed", 2)];
    expect(paths(inSendOrder(recorded, () => true))).toEqual(["/owed", "/model", "/report"]);
    expect(paths(inSendOrder(recorded, ({ path }) => path !== "/model"))).toEqual([
      "/owed",
      "/report",
    ]);
  });

  test("puts an earlier launch first, whatever the call numbers are", () => {
    const recorded = [sent("/second", 1, 1, OTHER_THREAD), sent("/first", 9)];
    expect(paths(inSendOrder(recorded, () => true))).toEqual(["/first", "/second"]);
  });

  test("is refused for a selected request with no number, and only for a selected one", () => {
    const recorded: { path: string; sendOrder?: SendOrder }[] = [
      sent("/model", 2),
      { path: "/unnumbered" },
      sent("/owed", 1),
    ];
    expect(() => inSendOrder(recorded, () => true)).toThrow("recorded /unnumbered with no");
    expect(paths(inSendOrder(recorded, ({ path }) => path !== "/unnumbered"))).toEqual([
      "/owed",
      "/model",
    ]);
  });

  test("is refused where two threads sent requests in one launch", () => {
    const recorded = [sent("/model", 1), sent("/subagent", 2, 0, OTHER_THREAD)];
    expect(() => inSendOrder(recorded, () => true)).toThrow(
      `launch 0 of the pane (${THREAD} and ${OTHER_THREAD})`
    );
  });
});

describe("the send-order header", () => {
  test("is read back as it was written", () => {
    const order = { launch: 2, thread: THREAD, call: 41 };
    expect(parseSendOrder(formatSendOrder(order))).toEqual(order);
  });

  test.each([
    ["no call", `0:${THREAD}`],
    ["a call before the first", `0:${THREAD}:0`],
    ["a call no number holds", `0:${THREAD}:9007199254740993`],
    ["a thread that is no id", "0:main:1"],
    ["a launch that is no number", `first:${THREAD}:1`],
    ["two headers joined into one", `0:${THREAD}:1, 0:${THREAD}:2`],
  ])("is refused with %s", (_, value) => {
    expect(parseSendOrder(value)).toBeUndefined();
  });
});
