import { expect, test } from "bun:test";
import { INBOUND_RESTORED_LINES, INBOUND_UNAVAILABLE_LINES } from "./inbound-outage-lines";

// Each kind of outage is logged and noted in the pane in words of its own, and a refusal and a
// lost relay subject in the same words: the session receives nothing, then receives again. A
// registration put off says that a consumer the session already has keeps delivering, never that
// the session receives nothing, and its end that a registration was accepted after it, never that
// the session receives again. A kind the table lacks fails here.
test("each kind of outage is logged and noted in the pane in exactly its own words", () => {
  const unavailable = Object.fromEntries(
    Object.entries(INBOUND_UNAVAILABLE_LINES).map(([kind, lines]) => [
      kind,
      { log: lines.log("WHY"), pane: lines.pane("WHY") },
    ])
  );

  expect(unavailable).toEqual({
    unrecorded: {
      log: "envoy: this session's registration is not recorded for certain: WHY",
      pane: "envoy: this session's registration is not recorded for certain (WHY), and the session registers again at every heartbeat",
    },
    deferred: {
      log: "envoy: the listener put this session's registration off and changed nothing: WHY",
      pane: "envoy: the listener put this session's registration off (WHY) and changed nothing: a consumer the session already has keeps delivering, and the session registers again at every heartbeat",
    },
    refused: {
      log: "envoy: this session receives nothing: WHY",
      pane: "envoy: inbound messages are unavailable (WHY); registering again every heartbeat",
    },
    no_relay: {
      log: "envoy: this session receives nothing: WHY",
      pane: "envoy: inbound messages are unavailable (WHY); registering again every heartbeat",
    },
  });
});

test("the end of each kind of outage is logged and noted in the pane in exactly its own words", () => {
  expect(INBOUND_RESTORED_LINES).toEqual({
    unrecorded: {
      log: "envoy: the listener recorded a registration of this session",
      pane: "envoy: the listener recorded a registration of this session",
    },
    deferred: {
      log: "envoy: the listener accepted a registration of this session after it put one off",
      pane: "envoy: the listener accepted a registration of this session after it put one off",
    },
    refused: {
      log: "envoy: this session receives again: a registration was accepted",
      pane: "envoy: inbound messages are back",
    },
    no_relay: {
      log: "envoy: this session receives again: a registration was accepted",
      pane: "envoy: inbound messages are back",
    },
  });
});
