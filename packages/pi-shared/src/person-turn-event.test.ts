import { expect, test } from "bun:test";
import { parseDisposition } from "./person-turn-event";

const turn = {
  kind: "accepted",
  messageId: "m",
  conversation: "c",
  body: "reply",
  mode: "aside",
} as const;

test("only aside and steer can be accepted as a person turn", () => {
  for (const mode of ["aside", "steer"] as const) {
    const result = { ...turn, mode };
    expect(parseDisposition(result)).toEqual(result);
  }
  for (const mode of ["btw", "unknown", "", 0, null, undefined]) {
    expect(parseDisposition({ ...turn, mode })).toBeUndefined();
  }
});

test("all dispositions identify the message", () => {
  for (const result of [
    turn,
    { kind: "refused", messageId: "m", reason: "closed" },
    { kind: "withdrawn", messageId: "m" },
  ] as const) {
    expect(parseDisposition(result)).toEqual(result);
    for (const messageId of [undefined, false, "", "  "]) {
      expect(parseDisposition({ ...result, messageId })).toBeUndefined();
    }
  }
});
