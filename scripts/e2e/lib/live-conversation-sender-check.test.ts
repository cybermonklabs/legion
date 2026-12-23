import { expect, test } from "bun:test";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import type {
  HistoryProbeResponse,
  Row,
  SendBinding,
  SendOrder,
  Wire,
} from "./live-conversation-browser";
import {
  assess,
  bindingProblems,
  type Check,
  dispatchLogRefusals,
  drawnBelowReplay,
  drawnLines,
  earlierTurnsProblems,
  frameBody,
  type HistoryProbeRecord,
  historyProbesOwed,
  journalOrderInversions,
  literalTagsExposed,
  MainReference,
  misplacedAmongRows,
  noteWatchedRows,
  problems,
  type RowWatch,
  referenceProblems,
  replayedRowIds,
  rowWatchProblems,
  type SendTake,
  stillUndrawn,
  takePlaceInversions,
} from "./live-conversation-check";
import {
  codexMergeBase,
  driverMergeBase,
  OLD_HOST_FRAME_SHAPE,
  oldHostWitness,
  oldPluginRefusals,
  personLiveSocket,
  settledOldPluginRefusals,
} from "./live-conversation-codex";
import { blocks, type Fields, fields, type TranscriptRow, text } from "./live-conversation-runtime";
import { taskReminder } from "./live-conversation-scenarios";
import {
  bridgeWaiting,
  cardBoundProblems,
  cardBounds,
  cardTakeJournal,
  cardTakeOrder,
  enteredConversation,
  namedOrder,
  paneHolds,
  peerLanding,
  unansweredReplies,
} from "./live-conversation-send-order";
import { busyPaneFailure, paneDelivery, paneSendRow } from "./live-conversation-sender-origin";
import { liveSocketURL } from "./live-socket";

const temporary = temporaryDirectories("live-conversation-sender-check");

function frame(id: string, body: string, dispatchMessageId?: string): Fields {
  return {
    v: 1,
    kind: "message",
    seq: 1,
    publishedAt: 1794614360000,
    message: {
      id,
      at: 1794614355037,
      order: 1,
      role: "user",
      streaming: false,
      parts: [{ type: "text", text: body }],
      ...(dispatchMessageId === undefined ? {} : { dispatchMessageId }),
    },
  };
}

function row(id: string, body: string, dispatchMessageId?: string): Row {
  return {
    id,
    dispatchTurn: dispatchMessageId === undefined ? null : `dispatch:${dispatchMessageId}`,
    event: { source: null, body: null, expanded: null },
    model: "",
    pending: false,
    reasoning: [],
    testId: "agent-message-user",
    text: [body.replaceAll("\n", " ")],
    tools: [],
  };
}

const typedRow = {
  line: 1,
  type: "event_msg",
  payload: {
    type: "item_completed",
    item: {
      type: "UserMessage",
      id: "terminal-a",
      client_id: "4f0e3b7c-1f40-4c2e-9a77-6e1b0c9d2a11",
    },
  },
};

function inspect(
  check: Check,
  frames: Fields[],
  rows: Row[],
  selected: Fields & { line: number } = { line: 1, type: "event_msg" },
  expected: "shown" | "missing" = "shown",
  baseline = false,
  olderWeb = false
) {
  return assess(
    check,
    { row: selected },
    rows,
    {
      messages: new Map(frames.map((value) => [String(fields(value.message).id), value])),
      results: new Map(),
    },
    expected,
    new Set(),
    baseline,
    olderWeb
  );
}

test("Dispatch identity keeps equal words distinct and rejects duplicate message rows", () => {
  const body = "<realtime_delegation>\n  <input>same words</input>\n</realtime_delegation>";
  const first: Check = {
    baseline: "missing",
    dispatch: { id: "send-a", body },
    id: "native-a",
    kind: "first Send",
    operation: "equal-text native delivery",
    role: "user",
    testId: "agent-message-user",
  };
  const second: Check = { ...first, id: "native-b", dispatch: { id: "send-b", body } };
  const frames = [frame("native-a", body, "send-a"), frame("native-b", body, "send-b")];
  const rows = [row("native-a", body, "send-a"), row("native-b", body, "send-b")];
  for (const [check, id] of [
    [first, "native-a"],
    [second, "native-b"],
  ] as const) {
    const result = inspect(check, frames, rows);
    expect(problems(result, "shown")).toEqual([]);
    expect(result.wireKeys).toEqual([id]);
    expect(result.count).toBe(1);
  }

  const duplicated = inspect(
    first,
    [frame("native-a", body, "send-a"), frame("native-b", body, "send-a")],
    [row("native-a", body, "send-a"), row("native-b", body, "send-a")]
  );
  expect(problems(duplicated, "shown")).toContain("duplicate wire identities");
  expect(duplicated.count).toBe(2);

  const twoRows = inspect(first, [frames[0] as Fields], [rows[0] as Row, rows[0] as Row]);
  expect(problems(twoRows, "shown")).toContain("2 matching rendered rows, expected one");

  expect(problems(inspect(first, [frames[1] as Fields], [rows[1] as Row]), "shown")).not.toEqual(
    []
  );
  expect(
    problems(inspect(first, [frame("native-a", `${body} `, "send-a")], [rows[0] as Row]), "shown")
  ).not.toEqual([]);

  const unidentified: Check = { ...first, id: undefined };
  const beside = inspect(
    unidentified,
    [frame("untagged-copy", body), frame("native-a", body, "send-a")],
    [row("untagged-copy", body), row("native-a", body, "send-a")]
  );
  expect(problems(beside, "shown")).toEqual([]);
  expect(beside.wireKeys).toEqual(["native-a"]);
  expect(beside.count).toBe(1);
  const omitted = inspect(
    unidentified,
    [frame("untagged-copy", body)],
    [row("untagged-copy", body)],
    { line: 1, type: "event_msg" },
    "missing",
    true
  );
  expect(omitted.transport).toBe(true);
  expect(problems(omitted, "missing")).toEqual([
    "the baseline was expected to omit this native event",
  ]);
});

test("Literal terminal tags stay in their own native row and reject other tags, including a 1,000,000-character row within 1,000 ms", () => {
  const body = "<local-command-stdout>literal\n  terminal words</local-command-stdout>";
  const inputs = [{ nativeId: "terminal-a", body }];
  const native = frame("terminal-a", body);
  const observation = {
    id: "terminal-a",
    value: JSON.stringify(fields(native.message)),
    body,
  };
  expect(literalTagsExposed(inputs, observation)).toBe(false);
  expect(
    literalTagsExposed(inputs, {
      id: "terminal-a",
      value: body.replaceAll("\n", " "),
      dom: true,
    })
  ).toBe(false);
  const check: Check = {
    baseline: "missing",
    id: "terminal-a",
    kind: "typed terminal command block",
    marker: body,
    operation: "real terminal input",
    personText: body,
    role: "user",
    testId: "agent-message-user",
  };
  expect(problems(inspect(check, [native], [row("terminal-a", body)], typedRow), "shown")).toEqual(
    []
  );
  const besideSend = inspect(
    check,
    [native, frame("dispatch-copy", body, "send-x")],
    [row("terminal-a", body), row("dispatch-copy", body, "send-x")],
    typedRow
  );
  expect(problems(besideSend, "shown")).toEqual([]);
  expect(besideSend.wireKeys).toEqual(["terminal-a"]);

  expect(literalTagsExposed(inputs, { ...observation, id: "unrelated-row" })).toBe(true);
  expect(
    literalTagsExposed(inputs, {
      id: "unrelated-row",
      value: body,
      dom: true,
    })
  ).toBe(true);
  const extra = `${body}<local-command-stderr>not typed</local-command-stderr>`;
  expect(
    literalTagsExposed(inputs, {
      ...observation,
      body: extra,
      value: JSON.stringify(fields(frame("terminal-a", extra).message)),
    })
  ).toBe(true);
  expect(literalTagsExposed(inputs, { id: "terminal-a", value: extra, dom: true })).toBe(true);
  expect(
    literalTagsExposed(inputs, {
      ...observation,
      value: JSON.stringify({ ...fields(native.message), extra: body }),
    })
  ).toBe(true);

  const long = `${"x".repeat(1_000_000)}<local-command-stderr>not typed</local-command-stderr>`;
  const longAllowed = `<local-command-stdout>${"x".repeat(1_000_000)}</local-command-stdout>`;
  const start = performance.now();
  expect(literalTagsExposed(inputs, { id: "terminal-a", value: long, body: long })).toBe(true);
  expect(
    problems(
      inspect(
        { ...check, marker: longAllowed, personText: longAllowed },
        [frame("terminal-a", longAllowed)],
        [row("terminal-a", longAllowed)],
        typedRow
      ),
      "shown"
    )
  ).toEqual([]);
  expect(
    literalTagsExposed([{ nativeId: "terminal-a", body: longAllowed }], {
      id: "terminal-a",
      value: JSON.stringify(fields(frame("terminal-a", longAllowed).message)),
      body: longAllowed,
    })
  ).toBe(false);
  expect(performance.now() - start).toBeLessThan(1000);
});

test("A baseline still detects an expected-missing event drawn under its legacy identity and source", () => {
  const source = "Envoy message from conversation-driver";
  const check: Check = {
    baseline: "missing",
    eventBody: () => ["the legacy card words"],
    id: "e:head-native-id",
    kind: "Envoy card the baseline must omit",
    operation: "legacy omission guard",
    source,
    testId: "agent-message-user",
  };
  const legacy = frame("u-legacy-1", `${source}:`);
  const result = inspect(
    check,
    [legacy],
    [row("u-legacy-1", `${source}: the legacy card words`)],
    { line: 1, type: "event_msg" },
    "missing",
    true
  );
  expect(result.transport).toBe(true);
  expect(result.wireKeys).toEqual(["u-legacy-1"]);
  expect(result.count).toBe(1);
  expect(problems(result, "missing")).toEqual([
    "the baseline was expected to omit this native event",
  ]);
});

test("A frame's own literal words are its body part where it is a card that names its sender, and its one text part otherwise", () => {
  const body = "<local-command-stdout>pasted\n  command words</local-command-stdout>";
  const inputs = [{ body, dispatchMessageId: "send-a" }];
  const exposed = (message: Fields) =>
    literalTagsExposed(inputs, {
      id: text(message.id),
      value: JSON.stringify(message),
      dispatchMessageId: text(message.dispatchMessageId) || undefined,
      body: frameBody(message),
    });
  const card: Fields = {
    ...fields(
      frame("c1796614355037:send-a", "Envoy message from person@example.test:", "send-a").message
    ),
    sender: "person@example.test",
    parts: [
      { type: "text", text: "Envoy message from person@example.test:" },
      { type: "text", text: body },
      { type: "text", text: "Reply in Dispatch." },
    ],
  };
  expect(frameBody(card)).toBe(body);
  expect(exposed(card)).toBe(false);
  const noted: Fields = {
    ...card,
    parts: [...blocks(card.parts), { type: "text", text: "<local-command-stdout>x" }],
  };
  expect(exposed(noted)).toBe(true);
  expect(
    frameBody({
      ...card,
      parts: [{ type: "text", text: "Envoy message:" }, ...blocks(card.parts).slice(1)],
    })
  ).toBeUndefined();
  const own = fields(frame("native-a", body, "send-a").message);
  expect(frameBody(own)).toBe(body);
  expect(exposed(own)).toBe(false);
  const split: Fields = {
    ...own,
    parts: [
      { type: "text", text: "Envoy message from person@example.test:" },
      { type: "text", text: body },
    ],
  };
  expect(frameBody(split)).toBeUndefined();
  expect(exposed(split)).toBe(true);
});

test("A stored Send's restored dispatch:<id> row keeps only its own literal words and refuses another Send's identity", () => {
  const body = "<local-command-stdout>pasted\n  command words</local-command-stdout>";
  const inputs = [
    { body, nativeId: "native-a", dispatchMessageId: "send-a" },
    { body: "Send b's own words.", dispatchMessageId: "send-b" },
  ];
  const restored = { id: "dispatch:send-a", value: body.replaceAll("\n", " "), dom: true };
  expect(literalTagsExposed(inputs, restored)).toBe(false);
  expect(literalTagsExposed(inputs, { ...restored, id: "dispatch:send-b" })).toBe(true);
  expect(literalTagsExposed(inputs, { ...restored, id: "dispatch:send-c" })).toBe(true);
  expect(literalTagsExposed(inputs, { ...restored, dispatchMessageId: "send-b" })).toBe(true);
  expect(
    literalTagsExposed(inputs, { ...restored, id: "send:local-key", dispatchMessageId: "send-a" })
  ).toBe(false);
  expect(
    literalTagsExposed(inputs, {
      ...restored,
      value: `${restored.value}<local-command-stderr>not sent</local-command-stderr>`,
    })
  ).toBe(true);
  const claimed = frame("dispatch:send-a", body);
  expect(
    literalTagsExposed(inputs, {
      id: "dispatch:send-a",
      value: JSON.stringify(fields(claimed.message)),
      body,
    })
  ).toBe(true);
  const elsewhere = frame("native-a", body, "send-b");
  expect(
    literalTagsExposed(inputs, {
      id: "native-a",
      value: JSON.stringify(fields(elsewhere.message)),
      dispatchMessageId: "send-b",
      body,
    })
  ).toBe(true);
  expect(
    literalTagsExposed(inputs, { ...restored, id: "native-a", dispatchMessageId: "send-b" })
  ).toBe(true);
  const taken = frame("native-a", body, "send-a");
  expect(
    literalTagsExposed(inputs, {
      id: "native-a",
      value: JSON.stringify(fields(taken.message)),
      dispatchMessageId: "send-a",
      body,
    })
  ).toBe(false);
  const extra = `${body}<local-command-stderr>not sent</local-command-stderr>`;
  expect(
    literalTagsExposed(inputs, {
      id: "native-a",
      value: JSON.stringify(fields(frame("native-a", extra, "send-a").message)),
      dispatchMessageId: "send-a",
      body: extra,
    })
  ).toBe(true);

  const send: Check = {
    baseline: "missing",
    dispatch: { id: "send-a", body },
    id: "native-a",
    kind: "Dispatch pasted command-output block",
    operation: "restored Dispatch Send",
    role: "user",
    testId: "agent-message-user",
  };
  expect(problems(inspect(send, [taken], [row("dispatch:send-a", body)]), "shown")).toEqual([]);
  expect(problems(inspect(send, [taken], [row("dispatch:send-b", body)]), "shown")).toContain(
    "0 matching rendered rows, expected one"
  );
});

const olderWords = "CONVERSATION-OLDER-PERSON-ROW: typed before either Send.";
const wordsA = "Dispatch Send a: the person's first pasted words.";
const wordsB = "Dispatch Send b: the person's next pasted words.";
const wordsC = "Dispatch Send c: new enough for the replay.";

function reply(id: string): Row {
  return { ...row(id, `The session's reply ${id}.`), testId: "agent-message-assistant" };
}

function said(id: string): Fields {
  const sent = frame(id, `The session's reply ${id}.`);
  return { ...sent, message: { ...fields(sent.message), role: "assistant" } };
}

const older = row("native-older", olderWords);
const sendA = row("dispatch:send-a", wordsA);
const sendB = row("dispatch:send-b", wordsB);
const sendC = row("dispatch:send-c", wordsC);
const [p1, p2, p3, r1, r2] = ["p1", "p2", "p3", "r1", "r2"].map(reply);
const replayWires = [said("r1"), frame("native-c", wordsC, "send-c"), said("r2")].map(
  (value): Wire => ({ frame: value, mode: "replay" })
);
const opening = [sendA, sendB, r1, sendC, r2];
const historyFrames = [
  frame("native-older", olderWords),
  said("p1"),
  frame("native-a", wordsA, "send-a"),
  said("p2"),
  frame("native-b", wordsB, "send-b"),
  said("p3"),
  ...replayWires.map((wire) => wire.frame),
];
const historyMessages: ReadonlyMap<string, Fields> = new Map(
  historyFrames.map((value) => [String(fields(value.message).id), value])
);
const nativeLines: Record<string, number> = {
  "native-older": 10,
  p1: 15,
  "native-a": 20,
  p2: 25,
  "native-b": 30,
  p3: 35,
  r1: 40,
  "native-c": 45,
  r2: 50,
};
const sendCase: Check = {
  baseline: "missing",
  dispatch: { id: "send-a", body: wordsA },
  id: "native-a",
  kind: "Dispatch Send a",
  operation: "Load earlier turns",
  role: "user",
  testId: "agent-message-user",
};
const historyCases: { check: Check; line: number }[] = [
  {
    check: {
      baseline: "missing",
      id: "native-older",
      kind: "older person row",
      marker: olderWords,
      operation: "Load earlier turns",
      personText: olderWords,
      role: "user",
      testId: "agent-message-user",
    },
    line: 10,
  },
  { check: sendCase, line: 20 },
  {
    check: {
      ...sendCase,
      dispatch: { id: "send-b", body: wordsB },
      id: "native-b",
      kind: "Dispatch Send b",
    },
    line: 30,
  },
];

function judgeHistory(settled: Row[]) {
  const results = historyCases.map(({ check, line }) =>
    inspect(check, historyFrames, settled, { line, type: "event_msg" })
  );
  const inversions = journalOrderInversions(
    historyCases.map(({ line }) => ({ row: { line } })),
    results
  );
  const below = drawnBelowReplay(
    replayedRowIds(opening, replayWires),
    settled.map(({ id }) => id),
    results.map(({ index }) => index)
  );
  const lines = drawnLines(settled, historyMessages, (id) => nativeLines[id]);
  const sends = historyCases.flatMap(({ check, line }, index) => {
    const shown = results[index]?.index ?? -1;
    return check.dispatch !== undefined && shown >= 0 ? [{ line, index, shown }] : [];
  });
  const misplaced = misplacedAmongRows(
    sends,
    settled.map(({ id }) => id),
    lines
  );
  return {
    failures: results.map((result) => problems(result, "shown")),
    below: [...below],
    reversed: inversions.map(({ previous, current }) => [
      historyCases[previous.index]?.check.kind,
      historyCases[current.index]?.check.kind,
    ]),
    misplaced: misplaced.map(({ index, against }) => [historyCases[index]?.check.kind, against]),
  };
}

test("Load earlier turns bounds the pages by the replay's own rows and refuses a reordered history row", () => {
  expect(replayedRowIds(opening, replayWires)).toEqual(["r1", "dispatch:send-c", "r2"]);
  expect(judgeHistory([older, p1, sendA, p2, sendB, p3, r1, sendC, r2])).toEqual({
    failures: [[], [], []],
    below: [],
    reversed: [],
    misplaced: [],
  });

  const swapped = judgeHistory([p1, sendA, older, p2, sendB, p3, r1, sendC, r2]);
  expect(swapped.below).toEqual([]);
  expect(swapped.reversed).toEqual([["older person row", "Dispatch Send a"]]);
  expect(swapped.misplaced).toEqual([["Dispatch Send a", "native-older"]]);
  const replayed = judgeHistory([p1, sendA, p2, sendB, p3, r1, older, sendC, r2]);
  expect(replayed.below).toEqual([0]);
  expect(replayed.reversed).toEqual([
    ["older person row", "Dispatch Send a"],
    ["older person row", "Dispatch Send b"],
  ]);
  expect(replayed.misplaced).toEqual([
    ["Dispatch Send a", "native-older"],
    ["Dispatch Send b", "native-older"],
  ]);
});

test("Load earlier turns refuses a stored Send left above paged rows older than it", () => {
  const stayed = judgeHistory([sendA, older, p1, p2, sendB, p3, r1, sendC, r2]);
  expect(stayed.failures).toEqual([[], [], []]);
  expect(stayed.below).toEqual([]);
  expect(stayed.reversed).toEqual([["older person row", "Dispatch Send a"]]);
  expect(stayed.misplaced).toEqual([["Dispatch Send a", "native-older"]]);
  const both = judgeHistory([sendA, sendB, older, p1, p2, p3, r1, sendC, r2]);
  expect(both.reversed).toEqual([
    ["older person row", "Dispatch Send a"],
    ["older person row", "Dispatch Send b"],
  ]);
  expect(both.misplaced).toEqual([
    ["Dispatch Send a", "native-older"],
    ["Dispatch Send b", "native-older"],
  ]);
  const aboveReply = judgeHistory([older, sendA, p1, p2, sendB, p3, r1, sendC, r2]);
  expect(aboveReply.failures).toEqual([[], [], []]);
  expect(aboveReply.below).toEqual([]);
  expect(aboveReply.reversed).toEqual([]);
  expect(aboveReply.misplaced).toEqual([["Dispatch Send a", "p1"]]);
  const untaken = drawnLines([sendA], new Map(), (id) => nativeLines[id]);
  expect(untaken).toEqual([undefined]);
  expect(misplacedAmongRows([{ line: 20, index: 1, shown: 0 }], [sendA.id], untaken)).toEqual([
    { index: 1 },
  ]);
});

test("Transcript order compares every pair of cases, and a bundle's items on their one line by their place in it", () => {
  const cases = [
    { row: { line: 10 }, id: "e:msg-a" },
    { row: { line: 20 }, id: "e:msg-bundle:0" },
    { row: { line: 20 }, id: "e:msg-bundle:1" },
    { row: { line: 30 }, id: "e:msg-b" },
  ];
  const names = ["A", "I0", "I1", "B"];
  const reversed = (...shown: number[]) =>
    journalOrderInversions(
      cases,
      shown.map((index) => ({ index }))
    ).map(({ previous, current }) => [names[previous.index], names[current.index]]);
  expect(reversed(0, 1, 2, 3)).toEqual([]);
  expect(reversed(0, 3, 1, 2)).toEqual([
    ["I0", "I1"],
    ["I0", "B"],
  ]);
  expect(reversed(0, 2, 1, 3)).toEqual([["I0", "I1"]]);
  expect(reversed(3, 0, 1, 2)).toEqual([
    ["A", "I0"],
    ["A", "I1"],
    ["A", "B"],
  ]);
  expect(
    journalOrderInversions(
      [{ row: { line: 10 }, id: "e:card" }, { row: { line: 10 } }],
      [{ index: 1 }, { index: 0 }]
    )
  ).toEqual([]);
});

function pressesAgain(check: Check, line: number, sent: Fields[], drawn: Row[]) {
  return stillUndrawn(
    check,
    { row: { line, type: "event_msg" } },
    drawn,
    {
      messages: new Map(sent.map((value) => [String(fields(value.message).id), value])),
      results: new Map(),
    },
    "shown",
    new Set(),
    false,
    false
  );
}

test("Load earlier turns presses again while only Dispatch's copy of a stored Send is drawn, and stops once the session's row of it is", () => {
  const replayed = replayWires.map(({ frame }) => frame);
  const copy = inspect(sendCase, replayed, opening, { line: 20, type: "event_msg" });
  expect(copy.count).toBe(1);
  expect(copy.transport).toBe(false);
  expect(pressesAgain(sendCase, 20, replayed, opening)).toBe(true);
  const paged = [older, p1, sendA, p2, sendB, p3, r1, sendC, r2];
  expect(pressesAgain(sendCase, 20, historyFrames, paged)).toBe(false);
});

test("Load earlier turns requires the session's replay rows of a baseline that answers no page too", () => {
  const observation = (ids: string[], replayed: string[], presses: number) => ({
    opening: { ids, replayed },
    presses,
    start: false,
  });
  expect(
    earlierTurnsProblems("opening replay", observation(["dispatch:send-a"], [], 0), false, true)
  ).toEqual(["opening replay: the thread drew no row of the session's replay"]);
  expect(
    earlierTurnsProblems(
      "opening replay",
      observation(["dispatch:send-a", "r1"], ["r1"], 0),
      false,
      true
    )
  ).toEqual([]);
  expect(
    earlierTurnsProblems("reload replay", observation(["r1"], ["r1"], 1), false, true)
  ).toEqual(["reload replay: a press of Load earlier turns read a page"]);
  expect(
    earlierTurnsProblems("reload replay", observation(["dispatch:send-a"], [], 2), true, false)
  ).toEqual(["reload replay: the thread drew no row of the session's replay"]);
});

function styleProblems(
  check: Check,
  body: string[],
  sent: Fields,
  drawn: Row,
  { baseline, olderWeb }: { baseline: boolean; olderWeb: boolean }
) {
  const messages = new Map([[String(fields(sent.message).id), sent]]);
  const result = assess(
    check,
    { row: { line: 65, type: "custom_message" }, body },
    [drawn],
    { messages, results: new Map() },
    "shown",
    new Set(),
    baseline,
    olderWeb
  );
  return problems(result, "shown");
}
const wrongShape = "wrong frame shape, source or rendered content";

test("A legacy Oh My Pi Envoy card takes the style of the web under test, not of its plugin", () => {
  const source = "Envoy message from conversation-driver";
  const words = "Reply CONVERSATION-PI-ENVOY-ACK. Do not call tools.";
  const id = "c1796811670648:5d2c2db5-aa48-43f9-8e3a-a20ec2cdd43d";
  const card: Check = {
    baseline: "shown",
    eventBody: () => [words],
    id,
    kind: "visible Envoy card",
    marker: "CONVERSATION-PI-ENVOY",
    operation: "Envoy direct send to Pi",
    piCard: true,
    role: "user",
    source,
    testId: "agent-message-user",
  };
  const sent = frame(id, `${source}:\n\n${words}`);
  const asEvent: Row = {
    ...row(id, words),
    event: { source: `${source}:`, body: words, expanded: null },
    testId: "agent-message-event",
  };
  const asPerson = row(id, `${source}:\n\n${words}`);
  const judge = (drawn: Row, olderWeb: boolean) =>
    styleProblems(card, [words], sent, drawn, { baseline: true, olderWeb });
  const otherSender: Row = { ...asEvent, event: { ...asEvent.event, source: "Envoy message:" } };
  expect(judge(asEvent, false)).toEqual([]);
  expect(judge(asPerson, false)).toContain(wrongShape);
  expect(judge(otherSender, false)).toContain(wrongShape);
  expect(judge(asPerson, true)).toEqual([]);
  expect(judge(asEvent, true)).toContain(wrongShape);
});

test("A head event on an older web is its exact frame's row, heading first", () => {
  const source = "Oh My Pi file mention";
  const body = ["@./conversation-mention.txt", "CONVERSATION-CTX-FILE"];
  const id = "e:omp:2c616117";
  const mention: Check = {
    baseline: "missing",
    eventBody: () => body,
    id,
    kind: "file mention",
    operation: "Pi /conversation-context and @file input",
    source,
    testId: "agent-message-user",
  };
  const heading = frame(id, `${source}:`);
  const parts = [`${source}:`, ...body].map((part) => ({ type: "text", text: part }));
  const sent = { ...heading, message: { ...fields(heading.message), parts } };
  const legacy: Row = { ...row(id, ""), text: [`${source}:`, ...body] };
  const asEvent: Row = {
    ...row(id, ""),
    event: { source: `${source}:`, body: body.join("\n"), expanded: null },
    testId: "agent-message-event",
  };
  const judge = (drawn: Row, olderWeb: boolean, frameSent: Fields = sent) =>
    styleProblems(mention, body, frameSent, drawn, { baseline: false, olderWeb });
  expect(judge(legacy, true)).toEqual([]);
  const rendered: Row = { ...legacy, text: [`${source}:`, "./conversation-mention.txt"] };
  expect(judge(rendered, true)).toEqual([]);
  expect(judge({ ...legacy, text: body }, true)).toContain(wrongShape);
  expect(judge({ ...legacy, text: [...body, `${source}:`] }, true)).toContain(wrongShape);
  expect(judge({ ...legacy, text: [`${source}: ${body[0]}`] }, true)).toContain(wrongShape);
  expect(judge(asEvent, true)).toContain(wrongShape);
  const unsourced = { ...sent, message: { ...fields(sent.message), parts: parts.slice(1) } };
  expect(judge(legacy, true, unsourced)).toContain(wrongShape);
  expect(judge(asEvent, false)).toEqual([]);
  expect(judge(legacy, false)).toContain(wrongShape);
});

test("An older web's exact-frame comparison reads 1,000,000 characters within 1,000 ms", () => {
  const id = "e:large-legacy-event";
  const source = "Runtime event";
  const words = `${"x".repeat(999_999)}Z`;
  const check: Check = {
    baseline: "missing",
    eventBody: () => [words],
    id,
    kind: "large runtime event",
    operation: "older web",
    source,
    testId: "agent-message-user",
  };
  const sent = frame(id, `${source}:`);
  const event = {
    ...sent,
    message: {
      ...fields(sent.message),
      parts: [
        { type: "text", text: `${source}:` },
        { type: "text", text: words },
      ],
    },
  };
  const changed = {
    ...event,
    message: {
      ...fields(event.message),
      parts: [
        { type: "text", text: `${source}:` },
        { type: "text", text: `${words.slice(0, -1)}Y` },
      ],
    },
  };
  const drawn: Row = { ...row(id, ""), text: [`${source}:`, words] };
  const onOlderWeb = { baseline: false, olderWeb: true };
  const start = performance.now();
  expect(styleProblems(check, [words], event, drawn, onOlderWeb)).toEqual([]);
  expect(styleProblems(check, [words], changed, drawn, onOlderWeb)).toContain(wrongShape);
  expect(performance.now() - start).toBeLessThan(1000);
});

test("A person's input quoted by a separate event, which an older web draws as a person's row, is drawn once", () => {
  const marker = "@./conversation-mention.txt";
  const input: Check = {
    baseline: "shown",
    kind: "user input",
    marker,
    operation: "Pi /conversation-context and @file input",
    role: "user",
    testId: "agent-message-user",
  };
  const words = `Read ${marker} as context. Reply CONVERSATION-PI-REPLY only.`;
  const quoting = `Oh My Pi file mention:\n${marker}`;
  const frames = [frame("u1796812881680", words), frame("e:omp:2c616117", quoting)];
  const own = row("u1796812881680", words);
  const quote = row("e:omp:2c616117", quoting);
  const onOlderWeb = (sent: Fields[], drawn: Row[]) =>
    inspect(input, sent, drawn, undefined, "shown", false, true);
  const once = onOlderWeb(frames, [own, quote]);
  expect(problems(once, "shown")).toEqual([]);
  expect(once.count).toBe(1);
  expect(once.wireKeys).toEqual(["u1796812881680"]);
  const twice = onOlderWeb(frames, [own, quote, own]);
  expect(problems(twice, "shown")).toContain("2 matching rendered rows, expected one");
  const doubled = onOlderWeb(
    [...frames, frame("u-copy", words)],
    [own, quote, row("u-copy", words)]
  );
  expect(problems(doubled, "shown")).toContain("2 matching rendered rows, expected one");
  expect(problems(doubled, "shown")).toContain("duplicate wire identities");
});

function bindingRecord(ids: string[], to: string): NonNullable<SendOrder["turn"]> {
  return {
    record: 3,
    batch: 2,
    rowId: "send:pressed",
    sameElement: true,
    from: null,
    to,
    index: ids.indexOf(to),
    rows: ids.length,
    ids,
  };
}

function watchedOrder(shown: string[], turn: SendOrder["turn"]): SendOrder {
  const drawn = { record: 0, batch: 0, index: shown.length, rows: shown.length + 1 };
  return { records: 4, batches: 3, shown, drawn, turn };
}

const polled: SendBinding = {
  sendId: "send:pressed",
  sameElement: true,
  index: 11,
  rows: 12,
  focusKept: true,
  held: true,
};
const firstShown = "e:omp:dispatch-first";
const piShown = [
  firstShown,
  "u1796822005956",
  "a1796822006126",
  "u1796822007994",
  "dispatch:case1-aside",
  "a1796822009708",
  "dispatch:case1-send",
  "a1796822011034",
  "a1796822011090",
  "e:omp:7ee7162f",
];
const piSend = "dispatch:case3-send";
const piLines: Record<string, number> = {
  "dispatch:case1-aside": 19,
  "dispatch:case1-send": 27,
  "e:omp:530a95f5": 33,
  [piSend]: 34,
  "e:omp:88b3a12d": 34,
  a1796822133639: 38,
  a1796822300000: 52,
};
const piLine = (key: string) => piLines[key];
const piTake: SendTake = { line: 34, next: 50, journalAtBinding: 34 };
const piBound = bindingRecord([...piShown, "e:omp:530a95f5", piSend], piSend);
const ccShown = ["u:held-prompt", "a:held-turn:0"];
const ccSend = "dispatch:cc-case3-send";
const ccLines: Record<string, number> = {
  "a:held-turn:1": 30,
  [ccSend]: 32,
  "e:send-context": 33,
  "a:send-turn:0": 35,
  "u:next-prompt": 40,
  "a:next-turn:0": 42,
};
const ccLine = (key: string) => ccLines[key];
const ccTake: SendTake = { line: 32, next: 40, journalAtBinding: 36 };

test("A pending Send binds below the rows taken before it and above its own turn's rows", () => {
  expect(piBound.index).toBe(11);
  expect(bindingProblems(polled, watchedOrder(piShown, piBound), piTake, piLine)).toEqual([]);
  const reply = bindingRecord([...piShown, "e:omp:530a95f5", piSend, "a1796822133639"], piSend);
  expect(bindingProblems(polled, watchedOrder(piShown, reply), piTake, piLine)).toEqual([]);
  const own = bindingRecord(
    [...ccShown, "a:held-turn:1", ccSend, "e:send-context", "a:send-turn:0"],
    ccSend
  );
  expect(bindingProblems(polled, watchedOrder(ccShown, own), ccTake, ccLine)).toEqual([]);
  const never: SendTake = { line: null, next: null, journalAtBinding: 40 };
  expect(bindingProblems(polled, watchedOrder(piShown, piBound), never, piLine)).toEqual([]);
});

test("A binding refuses a replaced Send, a later turn above it and an older row below it", () => {
  const order = watchedOrder(piShown, piBound);
  const replaced = "another element stood for the Send before it bound";
  const other = watchedOrder(piShown, { ...piBound, sameElement: false });
  expect(bindingProblems(polled, other, piTake, piLine)).toEqual([replaced]);
  expect(bindingProblems({ ...polled, sameElement: false }, order, piTake, piLine)).toEqual([
    replaced,
  ]);
  const unbound = watchedOrder(piShown, null);
  expect(bindingProblems({ ...polled, sameElement: false }, unbound, piTake, piLine)).toEqual([
    replaced,
    "no record of the Send's own element bound it to its stored message",
  ]);
  const later = bindingRecord([...piShown, "e:omp:530a95f5", "a1796822300000", piSend], piSend);
  expect(bindingProblems(polled, watchedOrder(piShown, later), piTake, piLine)).toEqual([
    "a1796822300000, written at line 52 after the Send's take, stood above it when it bound",
  ]);
  const older = bindingRecord([...piShown, piSend, "e:omp:530a95f5"], piSend);
  expect(bindingProblems(polled, watchedOrder(piShown, older), piTake, piLine)).toEqual([
    "e:omp:530a95f5, written at line 33 before the Send's take, stood below it when it bound",
  ]);
  const pressed = bindingRecord([...piShown.slice(1), piSend, firstShown], piSend);
  expect(bindingProblems(polled, watchedOrder(piShown, pressed), piTake, piLine)).toEqual([
    "e:omp:dispatch-first, drawn before the press, stood below the Send when it bound",
  ]);
  const next = bindingRecord([...ccShown, "a:held-turn:1", ccSend, "a:next-turn:0"], ccSend);
  expect(bindingProblems(polled, watchedOrder(ccShown, next), ccTake, ccLine)).toEqual([
    "a:next-turn:0, written at line 42 in a later turn, stood below the Send when it bound",
  ]);
  const never: SendTake = { line: null, next: null, journalAtBinding: 40 };
  const reply = bindingRecord([...piShown, piSend, "a1796822133639"], piSend);
  expect(bindingProblems(polled, watchedOrder(piShown, reply), never, piLine)).toEqual([
    "a1796822133639 stood below the Send, which the session never took, when it bound",
  ]);
  const unknown = bindingRecord([...piShown, "t:call-1", piSend], piSend);
  expect(bindingProblems(polled, watchedOrder(piShown, unknown), piTake, piLine)).toEqual([
    "t:call-1 stood above the Send when it bound, and names no row of the session's journal",
  ]);
  const again = bindingRecord([...piShown, piSend, "e:omp:88b3a12d"], piSend);
  expect(bindingProblems(polled, watchedOrder(piShown, again), piTake, piLine)).toEqual([
    "the Send stood again below itself when it bound, as e:omp:88b3a12d",
  ]);
  expect(bindingProblems({ ...polled, focusKept: false }, order, piTake, piLine)).toEqual([
    "the focus moved before the Send bound",
  ]);
});

test("A waiting Send stands above a pending Send only if both wait and it was drawn first", () => {
  const shown = ["u1796822005956", "a1796822006126", "dispatch:case1-send"];
  const aside = "dispatch:case1-aside";
  const lines: Record<string, number> = { "dispatch:case1-send": 27, [aside]: 19 };
  const lineOf = (key: string) => lines[key];
  const waited: SendTake = { line: 19, next: 27, journalAtBinding: 12 };
  const turn = bindingRecord([...shown, aside], aside);
  expect(bindingProblems(polled, watchedOrder(shown, turn), waited, lineOf)).toEqual([]);
  const above =
    "dispatch:case1-send, a Send the session had not taken, stood above the Send when it bound";
  const taken: SendTake = { ...waited, journalAtBinding: 20 };
  expect(bindingProblems(polled, watchedOrder(shown, turn), taken, lineOf)).toEqual([above]);
  const late = watchedOrder(shown.slice(0, 2), turn);
  expect(bindingProblems(polled, late, waited, lineOf)).toEqual([above]);
  const below = bindingRecord([...shown.slice(0, 2), aside, "dispatch:case1-send"], aside);
  expect(bindingProblems(polled, watchedOrder(shown, below), waited, lineOf)).toEqual([
    "dispatch:case1-send, a Send the session had not taken, stood below the Send when it bound",
  ]);
  const unnamed = watchedOrder(["send:earlier"], bindingRecord(["send:earlier", aside], aside));
  expect(bindingProblems(polled, unnamed, waited, lineOf)).toEqual([]);
  expect(bindingProblems(polled, unnamed, taken, lineOf)).toEqual([
    "send:earlier, a Send the session had not taken, stood above the Send when it bound",
  ]);
});

test("A reloaded Send stands below each row the session wrote before its take and above each later row", () => {
  const earlier = [
    ["the held call", [0]],
    ["the steer", [1]],
    ["the second held call", [2]],
  ] as const;
  const later = [
    ["its reply", [4]],
    ["a padding row", [5, 6, 7]],
  ] as const;
  expect(takePlaceInversions(3, earlier, later)).toEqual({ aboveEarlier: [], belowLater: [] });
  const pressed = [
    ["the held call", [0]],
    ["the steer", [2]],
    ["the second held call", [3]],
  ] as const;
  expect(takePlaceInversions(1, pressed, later)).toEqual({
    aboveEarlier: ["the steer", "the second held call"],
    belowLater: [],
  });
  const waited = [
    ["its reply", [3]],
    ["a padding row", [4, 5, 6]],
  ] as const;
  expect(takePlaceInversions(7, earlier, waited)).toEqual({
    aboveEarlier: [],
    belowLater: ["its reply", "a padding row"],
  });
  const replayed = [
    ["its reply", []],
    ["a padding row", [1, 2]],
  ] as const;
  expect(takePlaceInversions(0, [["the steer", []]], replayed)).toEqual({
    aboveEarlier: [],
    belowLater: [],
  });
  expect(takePlaceInversions(1, [], [["a padding row", [0, 2]]])).toEqual({
    aboveEarlier: [],
    belowLater: ["a padding row"],
  });
  expect(takePlaceInversions(-1, pressed, waited)).toEqual({ aboveEarlier: [], belowLater: [] });
});

function drawnFrom(
  check: Check,
  sent: Fields[],
  drawn: Row[],
  { baseline, olderWeb, body }: { baseline: boolean; olderWeb: boolean; body?: string[] }
) {
  return assess(
    check,
    { row: { line: 65, type: "custom_message" }, body },
    drawn,
    {
      messages: new Map(sent.map((value) => [String(fields(value.message).id), value])),
      results: new Map(),
    },
    baseline ? check.baseline : "shown",
    new Set(),
    baseline,
    olderWeb
  );
}
const onMain = { baseline: true, olderWeb: true };
const onHead = { baseline: true, olderWeb: false };
const sameStyle = { restyled: false, modelWords: false };
const otherWords = "drawn in other words than main's web draws";

test("Against main's drawing, a case is drawn once in main's style and words", () => {
  const prompt = "CONVERSATION-CC-FG: run the held Bash call, then reply.";
  const bridge: Check = {
    baseline: "wrong source",
    eventBody: () => [prompt],
    kind: "bridge RPC prompt",
    marker: prompt,
    operation: "Claude Code foreground Bash",
    role: "user",
    source: "Legion",
    testId: "agent-message-user",
  };
  const recorded = drawnFrom(bridge, [frame("u:run-a", prompt)], [row("u:run-a", prompt)], onMain);
  expect(problems(recorded, "wrong source")).toContain(
    "expected the exact native text under the old user attribution"
  );
  const own = row("u:run-b", prompt);
  const judge = (drawn: Row[]) => {
    const observed = drawnFrom(bridge, [frame("u:run-b", prompt)], drawn, onHead);
    return referenceProblems(observed, recorded, sameStyle);
  };
  expect(judge([own])).toEqual([]);
  expect(judge([])).toContain("0 matching rendered rows, expected one");
  expect(judge([own, own])).toContain("2 matching rendered rows, expected one");
  expect(judge([row("u:run-b", prompt.slice(0, -7))])).toContain(otherWords);
  expect(judge([{ ...own, testId: "agent-message-other" }])).toContain(
    "drawn as agent-message-other, where main's web draws agent-message-user"
  );
  const none = drawnFrom(bridge, [], [], onMain);
  expect(referenceProblems(drawnFrom(bridge, [], [], onHead), none, sameStyle)).toEqual([]);
  const added = drawnFrom(bridge, [frame("u:run-b", prompt)], [own], onHead);
  expect(referenceProblems(added, none, sameStyle)).toEqual([
    "1 matching rendered rows, where main's web draws none",
    "a frame of this row crossed the transport, where main's stack carried none",
  ]);

  const task: Check = {
    baseline: "shown",
    kind: "task notification",
    marker: "<task-notification>",
    operation: "background task",
    role: "user",
    testId: "agent-message-user",
  };
  const notice = (id: string) =>
    `<task-notification>\n<task-id>${id}</task-id>\n</task-notification>`;
  const first = notice("a");
  const second = notice("b");
  const taskSeen = drawnFrom(task, [frame("u:t-a", first)], [row("u:t-a", first)], onMain);
  const taskJudge = (drawn: string) => {
    const observed = drawnFrom(task, [frame("u:t-b", second)], [row("u:t-b", drawn)], onHead);
    return referenceProblems(observed, taskSeen, sameStyle);
  };
  expect(taskJudge(second)).toEqual([]);
  expect(taskJudge("<task-notification>")).toContain(otherWords);
});

test("Against main's drawing, a row not the person's may be an event row", () => {
  const words = "Reply CONVERSATION-PI-ENVOY-ACK. Do not call tools.";
  const source = "Envoy message from conversation-driver";
  const id = "c1796811670648:5d2c2db5-aa48-43f9-8e3a-a20ec2cdd43d";
  const card: Check = {
    baseline: "shown",
    eventBody: () => [words],
    id,
    kind: "visible Envoy card",
    marker: "CONVERSATION-PI-ENVOY",
    operation: "Envoy direct send to Pi",
    piCard: true,
    role: "user",
    source,
    testId: "agent-message-user",
  };
  const sent = frame(id, `${source}:\n\n${words}`);
  const asPerson = row(id, `${source}:\n\n${words}`);
  const asEvent: Row = {
    ...row(id, words),
    event: { source: `${source}:`, body: words, expanded: null },
    testId: "agent-message-event",
  };
  const recorded = drawnFrom(card, [sent], [asPerson], { ...onMain, body: [words] });
  const judge = (drawn: Row, restyled: boolean) => {
    const observed = drawnFrom(card, [sent], [drawn], { ...onHead, body: [words] });
    return referenceProblems(observed, recorded, { restyled, modelWords: false });
  };
  expect(judge(asEvent, true)).toEqual([]);
  expect(judge(asPerson, true)).toContain(wrongShape);
  expect(judge(asEvent, false)).toContain(
    "drawn as agent-message-event, where main's web draws agent-message-user"
  );
});

test("A reference of another run, or one lacking a case, is refused", () => {
  const revision = "f6e969538d9747d457ad3cf40e39593b7e7e07c6";
  const path = "/evidence/live-conv.reference/report.json";
  const phase = "Claude Code native inputs";
  const drawn = {
    count: 1,
    index: 3,
    source: true,
    transport: true,
    wireKeys: ["u:run-a"],
    style: "agent-message-user",
    words: { frame: "frame-digest", drawn: "drawn-digest", own: true },
  };
  const bridge = { kind: "bridge RPC prompt", operation: "Claude Code foreground Bash" };
  const tool = { kind: "tool call", operation: bridge.operation };
  const recordedCase = (kind: string, observed: Fields) => ({
    afterReload: observed,
    baseline: "wrong source",
    beforeReload: observed,
    failures: [],
    kind,
    operation: bridge.operation,
    phase,
    witness: { kind: "journal", line: 4, type: "user" },
  });
  const report = {
    cases: [
      recordedCase(bridge.kind, drawn),
      recordedCase(bridge.kind, drawn),
      recordedCase(tool.kind, { ...drawn, style: undefined }),
      {
        baseline: "shown",
        failures: ["the live observation did not settle"],
        kind: "settled conversation",
        operation: "inspect rendered thread",
        phase,
      },
    ],
    label: "baseline",
    olderDispatch: true,
    plugins: `${revision} (git archive into /tmp/plugins-tree-f6e969538d97)`,
  };
  const noCase = "the reference run recorded no such case";
  const reference = new MainReference(path, report);
  expect(reference.revision).toBe(revision);
  expect(reference.take(phase, bridge)).toEqual({ beforeReload: drawn, afterReload: drawn });
  expect(reference.untaken()).toBe(2);
  expect(reference.take(phase, bridge)).toEqual({ beforeReload: drawn, afterReload: drawn });
  expect(reference.take(phase, bridge)).toBe(noCase);
  expect(reference.take("Oh My Pi native inputs", bridge)).toBe(noCase);
  expect(reference.take(phase, tool)).toBe(
    "the reference run did not record main's drawing of this case"
  );
  expect(reference.untaken()).toBe(0);

  const refused = (changed: Fields) => () => new MainReference(path, changed);
  const notBaseline = `${path} is no report of a --baseline --older-dispatch run`;
  expect(refused({ ...report, olderDispatch: undefined })).toThrow(notBaseline);
  expect(refused({ ...report, label: "head" })).toThrow(notBaseline);
  const unbuilt = { ...report, plugins: "this checkout (12e3d298 plus the working copy)" };
  expect(refused(unbuilt)).toThrow(`${path} names no revision its plugins were built from`);
  expect(refused({ ...report, cases: [] })).toThrow(`${path} records no case`);
});

test("On main's web, a head event is drawn once under its id, heading first", () => {
  const source = "Oh My Pi compaction summary";
  const body = ["**Goal**: keep the `fixture` running.", "- step one"];
  const id = "e:omp:5d1e0c2a";
  const summary: Check = {
    baseline: "missing",
    eventBody: () => body,
    id,
    kind: "compaction summary",
    operation: "Pi compact RPC",
    source,
    testId: "agent-message-user",
  };
  const parts = [`${source}:`, ...body].map((part) => ({ type: "text", text: part }));
  const heading = frame(id, `${source}:`);
  const sent = { ...heading, message: { ...fields(heading.message), parts } };
  const rendered: Row = {
    ...row(id, ""),
    text: [`${source}:`, "Goal: keep the fixture running.", "step one"],
  };
  const stepTwo = { baseline: false, olderWeb: true, body };
  const judge = (drawn: Row[], frames: Fields[] = [sent]) =>
    problems(drawnFrom(summary, frames, drawn, stepTwo), "shown");
  expect(judge([rendered])).toEqual([]);
  expect(judge([rendered, rendered])).toContain("2 matching rendered rows, expected one");
  const elsewhere = { ...sent, message: { ...fields(sent.message), id: "e:omp:another" } };
  const movedRow: Row = { ...rendered, id: "e:omp:another" };
  expect(judge([movedRow], [elsewhere])).toContain("no matching frame");
  const personRow: Row = { ...rendered, id: "u1796818829283" };
  expect(judge([personRow])).toContain("0 matching rendered rows, expected one");
  expect(judge([{ ...rendered, text: rendered.text.slice(1) }])).toContain(wrongShape);
  const runOn: Row = { ...rendered, text: [`${source}: Goal: keep the fixture running.`] };
  expect(judge([runOn])).toContain(wrongShape);
});

test("Dispatch's log refuses errors, agent warnings and 4xx or 5xx answers", () => {
  const request = (route: string, status: number) =>
    `level=INFO msg="dispatch: request" method=POST route=${route} status=${status}`;
  const quiet = [
    request("/api/v1/agents/{session_id}/answers", 200),
    request("/stream", 101),
    'level=WARN msg="dispatch: health probe failed" error="context canceled"',
    'level=WARN msg="dispatch: using test/local header identity" header=X-Dispatch-User',
    'level=INFO msg="dispatch: block index" documents=0 bytes=4040',
  ];
  expect(dispatchLogRefusals(quiet.join("\n"))).toEqual([]);
  for (const refusal of [
    request("/api/v1/agents/{session_id}/frames", 409),
    request("/api/v1/agents/{session_id}/register", 400),
    request("/api/v1/agents/{session_id}/stream", 503),
    'level=ERROR msg="dispatch: agent stream relay failed" error="closed"',
    'level=WARN msg="dispatch: refused a message frame" reason="no order"',
  ]) {
    expect(dispatchLogRefusals([...quiet, refusal].join("\n"))).toEqual([refusal]);
  }
});

test("The older Codex host's step refuses each 4xx or 5xx answer in its part of Dispatch's log, and excuses a reference run's probe answers only as the driver excuses them", () => {
  const session = "019b2c4e-7a10-7d3e-9c55-0d1f2e3a4b5c";
  const request = (route: string, path: string, status: number) =>
    `level=INFO msg="dispatch: request" method=GET route=${route} path=${path} status=${status}`;
  const history = "/api/v1/agents/{session_id}/stream/history";
  const probeAnswer = request(history, `/api/v1/agents/${session}/stream/history`, 409);
  const frames = request(
    "/api/v1/agents/{session_id}/frames",
    `/api/v1/agents/${session}/frames`,
    409
  );
  const answered = request(
    "/api/v1/agents/{session_id}/frames",
    `/api/v1/agents/${session}/frames`,
    200
  );
  const probe = `http://127.0.0.1:41000/api/v1/agents/${session}/stream/history?before=probe`;
  const refused: HistoryProbeRecord = {
    session,
    errors: ["browser console error"],
    historyProbeErrors: [probe],
    historyProbeResponses: [{ url: probe, status: 409, probeHeader: false }],
    historyProbeFailures: [],
  };
  const quiet: HistoryProbeRecord = {
    session,
    errors: [],
    historyProbeErrors: [],
    historyProbeResponses: [],
    historyProbeFailures: [],
  };
  expect(oldPluginRefusals([answered, frames].join("\n"), false, quiet)).toEqual([frames]);
  expect(oldPluginRefusals(probeAnswer, false, refused)).toEqual([probeAnswer]);
  expect(oldPluginRefusals([answered, probeAnswer].join("\n"), true, refused)).toEqual([]);
  expect(oldPluginRefusals([probeAnswer, probeAnswer].join("\n"), true, refused)).toEqual([
    probeAnswer,
  ]);
  expect(oldPluginRefusals([probeAnswer, frames].join("\n"), true, refused)).toEqual([frames]);
  const elsewhere = request(history, "/api/v1/agents/another-session/stream/history", 409);
  expect(oldPluginRefusals(elsewhere, true, refused)).toEqual([elsewhere]);
  for (const page of [
    { ...refused, errors: [...refused.errors, "pageerror"] },
    {
      ...refused,
      historyProbeResponses: [
        ...refused.historyProbeResponses,
        { url: probe, status: 500, probeHeader: false },
      ],
    },
    { ...refused, historyProbeFailures: [probe] },
    quiet,
  ]) {
    expect(oldPluginRefusals(probeAnswer, true, page)).toEqual([probeAnswer]);
  }
});

test("The older Codex host's step reads Dispatch's log only once the page recorded every history probe it sent, and names a probe still owed at its bound", async () => {
  const session = "33966982-53a2-4130-952b-c87843be7ac8";
  const probe = `http://127.0.0.1:41867/api/v1/agents/${session}/stream/history?before=probe`;
  const line = (status: number) =>
    `level=INFO msg="dispatch: request" method=GET route=/api/v1/agents/{session_id}/stream/history path=/api/v1/agents/${session}/stream/history caller_kind=user status=${status} elapsed_ms=2002`;
  const log = [line(200), line(409)].join("\n");
  const page = (arrivals: ("answer" | "console error")[]) => {
    const inFlight = [probe];
    const record = {
      session,
      errors: [] as string[],
      historyProbeErrors: [] as string[],
      historyProbeResponses: [] as HistoryProbeResponse[],
      historyProbeFailures: [] as string[],
      historyProbesOwed: () => {
        const owed = historyProbesOwed(inFlight, record);
        arrive(arrivals.shift());
        return owed;
      },
    };
    const arrive = (arrival: (typeof arrivals)[number] | undefined) => {
      if (arrival === "answer") {
        inFlight.length = 0;
        record.historyProbeResponses.push({ url: probe, status: 409, probeHeader: false });
      } else if (arrival === "console error") {
        record.errors.push("browser console error");
        record.historyProbeErrors.push(probe);
      }
    };
    return { record, arrive };
  };
  const signal = new AbortController().signal;
  const early = page(["answer", "console error"]);
  expect(await settledOldPluginRefusals(async () => log, true, early.record, 5000, signal)).toEqual(
    { refused: [], owed: [] }
  );
  const late = page([]);
  late.arrive("answer");
  late.arrive("console error");
  expect(await settledOldPluginRefusals(async () => log, true, late.record, 5000, signal)).toEqual({
    refused: [],
    owed: [],
  });
  const silent = page([]);
  expect(await settledOldPluginRefusals(async () => log, true, silent.record, 0, signal)).toEqual({
    refused: [line(409)],
    owed: [`the history probe ${probe} has no answer and no failure`],
  });
  const mute = page([]);
  mute.arrive("answer");
  expect(await settledOldPluginRefusals(async () => log, true, mute.record, 0, signal)).toEqual({
    refused: [line(409)],
    owed: ["history probe answers of 400 or more with no console error: 1"],
  });
});

test("The older Codex host's step counts frames named by their host's time, which the head's host never writes, from a host built from the merge base", () => {
  const mergeBase = "0ba29150f1a6c816d40dc334862d9d62fc20564a";
  const wire = (id: string, mode: Wire["mode"] = "frame"): Wire => ({
    frame: frame(id, "CONVERSATION-CODEX-OLD-PLUGIN-OPENED"),
    mode,
  });
  const host = { revision: mergeBase, mergeBase };
  const older = oldHostWitness(
    [wire("a1796614355037"), wire("u1796614355040:019b2c4e-7a10-7d3e-9c55-0d1f2e3a4b5c")],
    [wire("u1796614355001", "replay")],
    host
  );
  expect(older.failures).toEqual([]);
  expect(older.shaped).toEqual({
    live: ["a1796614355037", "u1796614355040:019b2c4e-7a10-7d3e-9c55-0d1f2e3a4b5c"],
    replay: ["u1796614355001"],
  });
  const head = oldHostWitness(
    [wire("msg_0a1b2c"), wire("e:msg_0a1b2c:0")],
    [wire("019b2c4e-7a10-7d3e-9c55-0d1f2e3a4b5c", "replay")],
    host
  );
  expect(head.failures).toEqual([
    `no frame in the shape the merge base's Codex host writes and the head's does not (${OLD_HOST_FRAME_SHAPE}) crossed the transport`,
  ]);
  const other = "bc78528942a7c1f03e2d5b6a4c8e9f0d1a2b3c4d";
  expect(
    oldHostWitness([wire("a1796614355037")], [], { revision: other, mergeBase }).failures
  ).toEqual([`the Codex host was built from ${other}, not the merge base ${mergeBase}`]);
});

test("The copied-row watch refuses a copy drawn beside its original, and a watch that read nothing", () => {
  const markers = ["CONVERSATION-CTX-VISIBLE", "CONVERSATION-CTX-NOTE"];
  const watch = (): RowWatch => ({ markers, changes: 0, seen: {}, doubled: [] });
  const prompt = { id: "u1797136344918", text: "CONVERSATION-COPIED-PROMPT-2" };
  const original = {
    id: "e:omp:3f3a87f9",
    text: "Oh My Pi plug-in or hook context:CONVERSATION-CTX-VISIBLE",
  };
  const copy = { id: "e:omp:41f58295", text: original.text };
  const note = { id: "e:omp:58f833e7", text: "Oh My Pi context notes:CONVERSATION-CTX-NOTE" };

  const beside = watch();
  noteWatchedRows(beside, 1, 12.2, [prompt, original, note]);
  noteWatchedRows(beside, 2, 140.4, [prompt, original, copy, note]);
  noteWatchedRows(beside, 3, 151, [prompt, copy, note]);
  expect(rowWatchProblems(beside, markers)).toEqual([
    "CONVERSATION-CTX-VISIBLE drawn in rows e:omp:3f3a87f9, e:omp:41f58295 at once, at change 2 (140 ms into the watch)",
  ]);

  const inPlace = watch();
  noteWatchedRows(inPlace, 1, 12.2, [prompt, original, note]);
  noteWatchedRows(inPlace, 2, 151, [prompt, copy, note]);
  expect(rowWatchProblems(inPlace, markers)).toEqual([]);
  expect(inPlace.seen).toEqual({ "CONVERSATION-CTX-VISIBLE": 1, "CONVERSATION-CTX-NOTE": 1 });

  const blind = watch();
  noteWatchedRows(blind, 1, 12.2, [prompt, { ...copy, text: "" }, { ...note, text: "" }]);
  expect(rowWatchProblems(blind, markers)).toEqual([
    "the thread watch never read a row of CONVERSATION-CTX-VISIBLE",
    "the thread watch never read a row of CONVERSATION-CTX-NOTE",
  ]);
  expect(rowWatchProblems(watch(), [])).toEqual([
    "the thread watch saw no change of the thread's rows",
  ]);
});

function git(home: string, args: readonly string[], input?: string): string {
  const result = Bun.spawnSync(["git", ...args], {
    env: {
      ...gitEnvironment(home),
      GIT_AUTHOR_NAME: "Legion Test",
      GIT_AUTHOR_EMAIL: "legion-test@example.invalid",
      GIT_COMMITTER_NAME: "Legion Test",
      GIT_COMMITTER_EMAIL: "legion-test@example.invalid",
    },
    stdin: input === undefined ? "ignore" : new TextEncoder().encode(input),
    stdout: "pipe",
    stderr: "pipe",
  });
  if (result.exitCode !== 0) {
    throw new Error(`git ${args.join(" ")} exited ${result.exitCode}: ${result.stderr.toString()}`);
  }
  return result.stdout.toString().trim();
}

function gitEnvironment(home: string): Record<string, string> {
  return { PATH: process.env.PATH ?? "", ...versionControlEnvironment(home) };
}

function commit(home: string, repository: string, words: string, parent?: string): string {
  const blob = git(home, ["-C", repository, "hash-object", "-w", "--stdin"], words);
  const tree = git(home, ["-C", repository, "mktree"], `100644 blob ${blob}\tREADME\n`);
  return git(home, [
    "-C",
    repository,
    "commit-tree",
    ...(parent === undefined ? [] : ["-p", parent]),
    "-m",
    words,
    tree,
  ]);
}

test("The Codex host's revision is the checkout's merge base with origin/main, which a clone without it fetches by name", async () => {
  const directory = temporary();
  const home = join(directory, "home");
  mkdirSync(home);
  const origin = join(directory, "origin");
  git(home, ["init", "--quiet", "--initial-branch=main", origin]);
  const start = commit(home, origin, "the branch's start\n");
  const main = commit(home, origin, "main after the branch\n", start);
  const head = commit(home, origin, "the branch's head\n", start);
  git(home, ["-C", origin, "update-ref", "refs/heads/main", main]);
  git(home, ["-C", origin, "update-ref", "refs/heads/legion/LINUX-1", head]);
  const clone = join(directory, "clone");
  git(home, ["clone", "--quiet", "--single-branch", "--branch", "legion/LINUX-1", origin, clone]);
  expect(git(home, ["-C", clone, "for-each-ref", "refs/remotes/origin/main"])).toBe("");

  expect(await codexMergeBase(clone, gitEnvironment(home))).toBe(start);
  expect(git(home, ["-C", clone, "rev-parse", "refs/remotes/origin/main"])).toBe(main);
  const alone = join(directory, "alone");
  git(home, ["init", "--quiet", "--initial-branch=main", alone]);
  const refused = codexMergeBase(alone, gitEnvironment(home));
  await expect(refused).rejects.toThrow(
    `the merge base is derived from origin's main, and git fetch of main in ${alone} failed:`
  );
  await expect(codexMergeBase(alone, gitEnvironment(home))).rejects.not.toThrow("--plugins-from");
});

test("The driver derives the merge base for the older Codex host and an unnamed c-codex-history baseline, and only the baseline's failure names --plugins-from", async () => {
  const directory = temporary();
  const home = join(directory, "home");
  mkdirSync(home);
  const alone = join(directory, "alone");
  git(home, ["init", "--quiet", "--initial-branch=main", alone]);
  const env = gitEnvironment(home);
  const run = { oldPlugin: false, baseline: true, codexHistory: true };
  await expect(driverMergeBase(run, alone, env)).rejects.toThrow(
    "--plugins-from names the plugins' revision instead and skips the fetch"
  );
  const older = driverMergeBase({ ...run, oldPlugin: true, pluginsFrom: "main" }, alone, env);
  await expect(older).rejects.toThrow("the merge base is derived from origin's main");
  await expect(
    driverMergeBase({ ...run, oldPlugin: true, pluginsFrom: "main" }, alone, env)
  ).rejects.not.toThrow("--plugins-from");
  expect(await driverMergeBase({ ...run, pluginsFrom: "main" }, alone, env)).toBeUndefined();
  expect(await driverMergeBase({ ...run, baseline: false }, alone, env)).toBeUndefined();
  expect(await driverMergeBase({ ...run, codexHistory: false }, alone, env)).toBeUndefined();
  const origin = join(directory, "origin");
  git(home, ["init", "--quiet", "--initial-branch=main", origin]);
  git(home, ["-C", origin, "update-ref", "refs/heads/main", commit(home, origin, "main\n")]);
  const unrelated = join(directory, "unrelated");
  git(home, ["init", "--quiet", "--initial-branch=main", unrelated]);
  const head = commit(home, unrelated, "a head with no history in common with main\n");
  git(home, ["-C", unrelated, "update-ref", "refs/heads/main", head]);
  git(home, ["-C", unrelated, "remote", "add", "origin", origin]);
  const disjoint = driverMergeBase(run, unrelated, env);
  await expect(disjoint).rejects.toThrow(
    `the merge base is derived from origin's main, and git merge-base origin/main HEAD in ${unrelated} failed: `
  );
  await expect(driverMergeBase(run, unrelated, env)).rejects.toThrow(
    /; --plugins-from names the plugins' revision instead and skips the fetch$/
  );
  await expect(driverMergeBase({ ...run, oldPlugin: true }, unrelated, env)).rejects.not.toThrow(
    "--plugins-from"
  );
});

test("The Codex host's revision is the merge base with origin's main of now, not with a stale origin/main", async () => {
  const directory = temporary();
  const home = join(directory, "home");
  mkdirSync(home);
  const origin = join(directory, "origin");
  git(home, ["init", "--quiet", "--initial-branch=main", origin]);
  const older = commit(home, origin, "main when the clone was made\n");
  git(home, ["-C", origin, "update-ref", "refs/heads/main", older]);
  const clone = join(directory, "clone");
  git(home, ["clone", "--quiet", origin, clone]);
  const main = commit(home, origin, "main now\n", older);
  const head = commit(home, origin, "the branch's head\n", main);
  git(home, ["-C", origin, "update-ref", "refs/heads/main", main]);
  git(home, ["-C", origin, "update-ref", "refs/heads/legion/LINUX-1", head]);
  git(home, ["-C", clone, "fetch", "--quiet", "origin", "refs/heads/legion/LINUX-1"]);
  git(home, ["-C", clone, "checkout", "--quiet", "--detach", "FETCH_HEAD"]);
  expect(git(home, ["-C", clone, "rev-parse", "refs/remotes/origin/main"])).toBe(older);

  expect(await codexMergeBase(clone, gitEnvironment(home))).toBe(main);
});

test("A pasted card's case reads the pane's row written after the Send, never the card's own row", () => {
  const card = [
    "Envoy message from conversation-driver",
    "  id: 019b2c4e-7a10-7d3e-9c55-0d1f2e3a4b5c",
    "CONVERSATION-ORIGIN-PANE-CARD-1a2b3c4d",
  ].join("\n");
  const userRow = (line: number, uuid: string, words: string): TranscriptRow => ({
    line,
    type: "user",
    uuid,
    message: { role: "user", content: [{ type: "text", text: words }] },
  });
  const cardRow = userRow(4, "card-row", card);
  const pasted = userRow(9, "pasted-row", card);
  const select = (rows: TranscriptRow[]) =>
    rows.find((row) => paneSendRow(row, card, 6, "card-row"));
  expect(select([cardRow])).toBeUndefined();
  expect(select([cardRow, pasted])).toBe(pasted);
  expect(select([userRow(5, "earlier-row", card)])).toBeUndefined();
  expect(select([userRow(8, "card-row", card)])).toBeUndefined();
  expect(select([userRow(8, "other-words", `${card} and more`)])).toBeUndefined();
});

const paneSend = {
  id: "019b2c4e-7a10-7d3e-9c55-0d1f2e3a4b5c",
  body: "<local-command-stdout>CONVERSATION-ORIGIN-COMMAND-1a2b3c4d: the person pasted this block. Reply OK only and call no tools.</local-command-stdout>",
};
const paneRow = (line: number, uuid: string, extra: Fields = {}): TranscriptRow => ({
  line,
  type: "user",
  uuid,
  message: { role: "user", content: [{ type: "text", text: paneSend.body }] },
  ...extra,
});
const paneCarriers = [
  paneRow(3, "before-press"),
  paneRow(7, "first-delivery"),
  paneRow(9, "second-delivery"),
  paneRow(10, "meta-row", { isMeta: true }),
].filter((row) => paneSendRow(row, paneSend.body, 5, undefined));

test("A pane Send's deliveries are counted from the bridge's logs, Dispatch's accepts and the transcript, and fail nothing by themselves", () => {
  const line = (id: string, form: string) => `[claude-bridge] Envoy delivery ${id} ${form}`;
  const bridge = [
    `${line(paneSend.id, "starts a turn")}\n${line("019b2c4e-0000-7000-8000-000000000001", "starts a turn")}\n`,
    `[claude-bridge] resumed session\n${line(paneSend.id, "waits for the next step")}\n`,
  ];
  const accept = (id: string, attempt: number, status: number) =>
    `time=2026-12-16T10:00:0${attempt}Z level=INFO msg="dispatch: request" method=POST route=/api/v1/messages/{id}/deliveries/{attempt}/accept path=/api/v1/messages/${id}/deliveries/${attempt}/accept caller_kind=shared-token status=${status} elapsed_ms=3`;
  const dispatch = [
    accept(paneSend.id, 1, 200),
    accept("019b2c4e-0000-7000-8000-000000000001", 1, 200),
    accept(paneSend.id, 2, 409),
  ].join("\n");
  expect(paneCarriers.map(({ uuid }) => uuid)).toEqual(["first-delivery", "second-delivery"]);
  expect(paneDelivery(paneSend.id, bridge, dispatch, paneCarriers.length)).toEqual({
    deliveryId: paneSend.id,
    bridgeDeliveries: 2,
    accepts: [
      [1, 200],
      [2, 409],
    ],
    transcriptRows: 2,
  });
  expect(paneDelivery("evt-card", [line("evt-card", "starts a turn")], undefined, 1)).toEqual({
    deliveryId: "evt-card",
    bridgeDeliveries: 1,
    transcriptRows: 1,
  });
});

test("Each transcript row that carries a pane Send is drawn by one row of its own, as the person's", () => {
  const send: Check = {
    baseline: "missing",
    dispatch: paneSend,
    kind: "pasted Claude Code command-output block",
    operation: "person's pasted Claude Code command-output block to the pane",
    role: "user",
    testId: "agent-message-user",
  };
  const sent = ["u:first-delivery", "u:second-delivery"].map(
    (id) => [id, frame(id, paneSend.body, paneSend.id)] as const
  );
  const judge = (drawn: Row[]) =>
    problems(
      assess(
        send,
        { row: paneCarriers[0], carriers: paneCarriers },
        drawn,
        { messages: new Map(sent), results: new Map() },
        "shown",
        new Set(),
        false,
        false
      ),
      "shown"
    );
  const first = row("u:first-delivery", paneSend.body, paneSend.id);
  const second = row("u:second-delivery", paneSend.body, paneSend.id);
  expect(judge([first, second])).toEqual([]);
  expect(judge([row("send-local-key", paneSend.body, paneSend.id), second])).toEqual([]);
  expect(judge([first])).toContain(
    "a transcript row that carries the Send is not drawn: second-delivery"
  );
  expect(judge([first, second, second])).toContain(
    "a transcript row that carries the Send is drawn twice: second-delivery (u:second-delivery, u:second-delivery)"
  );
  expect(judge([row(`dispatch:${paneSend.id}`, paneSend.body), first, second])).toContain(
    `a transcript row that carries the Send is drawn beside Dispatch's own copy: first-delivery (dispatch:${paneSend.id})`
  );
  expect(judge([first, row(`dispatch:${paneSend.id}`, paneSend.body)])).toEqual([
    "a transcript row that carries the Send is drawn beside Dispatch's own copy: first-delivery (dispatch:019b2c4e-7a10-7d3e-9c55-0d1f2e3a4b5c)",
    "a transcript row that carries the Send is not drawn: second-delivery",
  ]);
  const event: Row = {
    ...row("e:second-delivery", paneSend.body),
    testId: "agent-message-event",
    event: { source: "Claude Code command output", body: paneSend.body, expanded: null },
  };
  expect(judge([first, event])).toContain(
    "a row that carries the Send is not drawn as the person's own: e:second-delivery"
  );
});

test("A pane left busy after the bridge's deliveries fails naming each Send it redelivered and the busy answer", () => {
  const deliveries = [
    {
      kind: "pasted Claude Code command-output block",
      delivery: {
        deliveryId: paneSend.id,
        bridgeDeliveries: 7,
        accepts: [
          [1, 200],
          [2, 200],
        ] as [number, number][],
        transcriptRows: 7,
      },
    },
    {
      kind: "typed Dispatch item header inside a message",
      delivery: {
        deliveryId: "019b2c4e-0000-7000-8000-000000000002",
        bridgeDeliveries: 1,
        accepts: [[1, 200]] as [number, number][],
        transcriptRows: 1,
      },
    },
  ];
  expect(busyPaneFailure("prompt refused (session_busy)", deliveries)).toBe(
    `the Claude Code pane stayed busy after the bridge's deliveries (prompt refused (session_busy)): pasted Claude Code command-output block (${paneSend.id}): 7 bridge deliveries, 2 accepts, 7 transcript rows`
  );
  expect(busyPaneFailure("prompt refused (session_busy)", deliveries.slice(1))).toBe(
    "the Claude Code pane stayed busy after the bridge's deliveries (prompt refused (session_busy)): typed Dispatch item header inside a message (019b2c4e-0000-7000-8000-000000000002): 1 bridge deliveries, 1 accepts, 1 transcript rows"
  );
});

test("Case 4 counts a card that delivers the withdrawn Send as the Send entering the conversation", () => {
  const stored = {
    id: "019b2c4e-7a10-7d3e-9c55-0d1f2e3a4b5c",
    body: "Reply CONVERSATION-PI-ORDER-CASE4-ACK. Do not call tools.",
  };
  const pi = { label: "pi" } as const;
  const cc = { label: "cc" } as const;
  const piTurn: TranscriptRow = {
    line: 30,
    type: "message",
    message: { role: "user", content: [{ type: "text", text: stored.body }], tag: stored.id },
  };
  const piCard: TranscriptRow = {
    line: 31,
    type: "custom_message",
    customType: "envoy-message",
    content: "Envoy message from a person in Dispatch",
    details: { dispatchMessageId: stored.id },
  };
  const piCardWords: TranscriptRow = {
    line: 32,
    type: "custom_message",
    customType: "envoy-message",
    content: `Envoy message from a person in Dispatch\n${stored.body}`,
    details: {},
  };
  const paneCard: TranscriptRow = {
    line: 33,
    type: "user",
    uuid: "pane-card",
    message: {
      role: "user",
      content: [{ type: "text", text: `Envoy message from a person in Dispatch\n${stored.body}` }],
    },
  };
  expect(enteredConversation(pi, piTurn, stored)).toBe(true);
  expect(enteredConversation(pi, piCard, stored)).toBe(true);
  expect(enteredConversation(pi, piCardWords, stored)).toBe(true);
  expect(enteredConversation(cc, paneCard, stored)).toBe(true);
  const later: TranscriptRow = {
    line: 34,
    type: "user",
    uuid: "later-prompt",
    message: {
      role: "user",
      content: [
        { type: "text", text: "Reply CONVERSATION-PI-ORDER-CASE4-AFTER-ACK. Do not call tools." },
      ],
    },
  };
  expect(enteredConversation(cc, later, stored)).toBe(false);
  expect(
    enteredConversation(pi, { ...piCard, details: { dispatchMessageId: "another-send" } }, stored)
  ).toBe(false);
  const attempt: TranscriptRow = {
    line: 35,
    type: "custom",
    customType: "envoy-dispatch-handled-attempt",
    data: { message_id: stored.id },
  };
  expect(enteredConversation(pi, attempt, stored)).toBe(false);
});

function caseTwoRows() {
  const stored = { id: "019b2c4e-7a10-7d3e-9c55-0d1f2e3a4b5c", body: "Reply CASE2-ACK." };
  const peer = "CONVERSATION-PI-ORDER-CASE2-PEER";
  const held = row("u1797413000270", "read -r _ < ./local-order-case2; printf HELD");
  const card: Row = {
    ...row("c1796614355037:019b2c4e-0000-7000-8000-00000000beef", `Reply ${peer}-ACK.`),
    testId: "agent-message-event",
    event: {
      source: "Envoy message from conversation-driver",
      body: `Reply ${peer}-ACK.`,
      expanded: null,
    },
  };
  const send = row(`dispatch:${stored.id}`, stored.body);
  const answer = { ...reply("a1797413000293"), text: [`${peer}-ACK`] };
  const after = row(
    "c1796614356001:019b2c4e-0000-7000-8000-00000000cafe",
    "CONVERSATION-PI-ORDER-CASE2-AFTER-1"
  );
  const lines = new Map([
    ["u1797413000270", 270],
    [`dispatch:${stored.id}`, 284],
    ["a1797413000293", 293],
  ]);
  const judge = (when: string, drawn: Row[], withPeer = true) =>
    namedOrder(
      when,
      drawn,
      cardTakeOrder(
        stored,
        peer,
        withPeer ? 283 : undefined,
        (shown) => shown.id === after.id,
        lines,
        284
      )(drawn)
    );
  return { held, card, send, answer, after, lines, judge };
}

test("After a reload, case 2's Send stands below the peer's Envoy message, at its card", () => {
  const { held, card, send, answer, after, judge } = caseTwoRows();
  expect(judge("after a reload", [held, card, send, answer, after]).failures).toEqual([]);
  expect(judge("after a reload", [held, send, card, answer, after]).failures).toEqual([
    "after a reload: the Send is drawn above the peer's Envoy message",
  ]);
});

test("Case 2's Send stands above the first row the session wrote after its card, live and after a reload", () => {
  const { held, card, send, answer, after, judge } = caseTwoRows();
  for (const when of ["live", "after a reload"]) {
    expect(judge(when, [held, card, answer, send, after]).failures).toEqual([
      `${when}: the first row the session wrote after the card is drawn above the Send`,
    ]);
    expect(judge(when, [held, card, answer, after, send]).failures).toEqual([
      `${when}: the first row the session wrote after the card is drawn above the Send`,
    ]);
  }
  expect(judge("live", [held, send, card, answer, after], false).failures).toEqual([]);
  expect(judge("live", [held, answer, send, after], false).failures).toEqual([
    "live: the first row the session wrote after the card is drawn above the Send",
  ]);
});

test("Where the driver's row is the first the session wrote after the card, case 2 names it once", () => {
  const { held, card, send, after, lines } = caseTwoRows();
  const withAfter = new Map([...lines, [after.id, 300]]);
  withAfter.delete("a1797413000293");
  const named = cardTakeOrder(
    { id: "019b2c4e-7a10-7d3e-9c55-0d1f2e3a4b5c", body: "Reply CASE2-ACK." },
    "CONVERSATION-PI-ORDER-CASE2-PEER",
    283,
    (shown) => shown.id === after.id,
    withAfter,
    284
  );
  expect(
    namedOrder("live", [held, card, send, after], named([held, card, send, after])).failures
  ).toEqual([]);
  expect(
    namedOrder("live", [held, card, after, send], named([held, card, after, send])).failures
  ).toEqual(["live: the row written after the card is drawn above the Send"]);
});

function paneCaseTwoRows() {
  const stored = { id: "019b2c4e-7a10-7d3e-9c55-0d1f2e3a4b5c", body: "Reply CASE2-ACK." };
  const peer = "CONVERSATION-CC-ORDER-CASE2-PEER";
  const held = row("u:7c1d0a52-0000-4000-8000-000000000700", "read -r _ < ./local-order-case2");
  const peerRow = row("u:7c1d0a52-0000-4000-8000-000000000718", `Reply ${peer}-ACK.`);
  const first = {
    ...row("e:4e8d65a2-0000-4000-8000-000000000719", ""),
    testId: "agent-message-event",
  };
  const second = {
    ...row("e:9afaf261-0000-4000-8000-000000000721", ""),
    testId: "agent-message-event",
  };
  const peerReply = { ...reply("a:149c2eef-0000-4000-8000-000000000724:0"), text: [`${peer}-ACK`] };
  const send = row(`dispatch:${stored.id}`, stored.body);
  const cardReply = { ...reply("a:5e1f0c3b-0000-4000-8000-000000000735:0"), text: ["OK"] };
  const after = row("u:7c1d0a52-0000-4000-8000-000000000740", "/effort high");
  const lines = new Map<string, number>([
    [held.id, 700],
    [peerRow.id, 718],
    [first.id, 719],
    [second.id, 721],
    [peerReply.id, 724],
    [`dispatch:${stored.id}`, 730],
    [cardReply.id, 735],
    [after.id, 740],
  ]);
  const isAfter = (shown: Row) => shown.id === after.id;
  const judge = (when: string, drawn: Row[]) => [
    ...namedOrder(when, drawn, cardTakeOrder(stored, peer, 718, isAfter, lines, 730)(drawn))
      .failures,
    ...cardBoundProblems(when, cardBounds(drawn, stored, peer, 718, isAfter, lines, 730)),
  ];
  return { held, peerRow, first, second, peerReply, send, cardReply, after, lines, judge };
}

test("Case 2's Send stands below the last row the session wrote before its card, live and after a reload", () => {
  const { held, peerRow, first, second, peerReply, send, cardReply, after, judge } =
    paneCaseTwoRows();
  for (const when of ["live", "after a reload"]) {
    expect(judge(when, [held, peerRow, first, second, peerReply, send, cardReply, after])).toEqual(
      []
    );
    expect(judge(when, [held, peerRow, send, first, second, peerReply, cardReply, after])).toEqual([
      `${when}: the Send is drawn above the last row the session wrote before the card`,
    ]);
  }
});

test("Case 2 fails where the thread draws a row near the card that no journal line keys, rather than drop a bound", () => {
  const { held, peerRow, first, second, peerReply, send, after, judge } = paneCaseTwoRows();
  const unknown = { ...reply("a:0d9b7c11-0000-4000-8000-000000000999:0"), text: ["OK"] };
  const cannot = (when: string) =>
    `${when}: the thread draws ${unknown.id} between the held turn's prompt and the row written after the card under an id no journal line names, so the Send's place at its card cannot be told`;
  for (const when of ["live", "after a reload"]) {
    expect(judge(when, [held, peerRow, first, second, peerReply, send, unknown, after])).toEqual([
      cannot(when),
    ]);
    expect(judge(when, [held, peerRow, first, second, peerReply, unknown, send, after])).toEqual([
      cannot(when),
    ]);
  }
});

test("Case 2's peer message must land in the journal between the press and the card, or the run is invalid", () => {
  expect(peerLanding(12, 10, 15)).toEqual([]);
  expect(peerLanding(16, 10, 15)).toEqual([
    "the peer's Envoy message landed at journal line 16, after the card at line 15, so the reload cannot tell the card's place from the press time",
  ]);
  expect(peerLanding(9, 10, 15)).toEqual([
    "the peer's Envoy message landed at journal line 9, before the press after line 10, so the reload cannot tell the card's place from the press time",
  ]);
});

test("Case 2 reads the Send's take from its card in the journal and waits on no reply, whichever message the model answers", () => {
  const stored = {
    id: "019b2c4e-7a10-7d3e-9c55-0d1f2e3a4b5c",
    body: "Reply CONVERSATION-PI-ORDER-CASE2-ACK. Do not call tools.",
  };
  const peer = "CONVERSATION-PI-ORDER-CASE2-PEER";
  const card = (line: number, content: string, details: Fields): TranscriptRow => ({
    line,
    type: "custom_message",
    customType: "envoy-message",
    content,
    display: true,
    details,
  });
  const peerCard = card(283, `Envoy message from conversation-driver:\n\nReply ${peer}-ACK.`, {});
  const sendCard = card(284, `Envoy message from a person in Dispatch:\n\n${stored.body}`, {
    dispatchMessageId: stored.id,
  });
  const wake: TranscriptRow = {
    ...card(
      291,
      "2 Envoy messages above arrived with no turn to read them: read them and act on them.",
      { localNotice: true }
    ),
    display: false,
  };
  const peerAck: TranscriptRow = {
    line: 293,
    type: "message",
    message: { role: "assistant", content: [{ type: "text", text: `${peer}-ACK` }] },
  };
  const journal = [peerCard, sendCard, wake, peerAck];
  expect(cardTakeJournal("pi", journal, stored, peer, 280)).toEqual({
    card: sendCard,
    peer: peerCard,
  });
  expect(cardTakeJournal("pi", [peerCard, wake, peerAck], stored, peer, 280)).toBeUndefined();
  expect(cardTakeJournal("pi", journal, stored, peer, 284)).toBeUndefined();
});

test("Each reply a held turn asked for and the session never gave is owed before the next case's hold", () => {
  const assistantText = (line: number, words: string): TranscriptRow => ({
    line,
    type: "message",
    message: { role: "assistant", content: [{ type: "text", text: words }] },
  });
  const prompt: TranscriptRow = {
    line: 9,
    type: "message",
    message: {
      role: "user",
      content: [{ type: "text", text: "Then reply CONVERSATION-PI-ORDER-CASE1-FIRST-ACK only." }],
    },
  };
  const held = [
    { line: 10, reply: "CONVERSATION-PI-ORDER-CASE1-FIRST-ACK" },
    { line: 40, reply: "CONVERSATION-PI-ORDER-CASE3-HELD-ACK" },
  ];
  const rows = [
    prompt,
    assistantText(5, "CONVERSATION-PI-ORDER-CASE1-FIRST-ACK"),
    assistantText(30, "CONVERSATION-PI-ORDER-CASE1-SEND-ACK"),
    assistantText(45, "CONVERSATION-PI-ORDER-CASE3-HELD-ACK"),
  ];
  expect(unansweredReplies(rows, held)).toEqual(["CONVERSATION-PI-ORDER-CASE1-FIRST-ACK"]);
  expect(
    unansweredReplies(
      [...rows, assistantText(50, "CONVERSATION-PI-ORDER-CASE1-FIRST-ACK\n\nmore words")],
      held
    )
  ).toEqual([]);
});

test("Claude Code's pane holds case 2's Send once Dispatch has its accept, while the bridge logs only the peer's card ahead of it", () => {
  const peer = "50789865ddb283ada595c56d2bc6b0fa";
  const sent = "4e8be163-97e4-477e-a608-d6a63175fbea";
  const earlier = [
    "50c6be27-a93e-4a87-b70c-b6840ae702ae",
    "1eda74a1-61c0-4c82-ae42-25492362e022",
    "38d5da0c-b505-4164-aa29-aac1b1fa26fe",
    "cedd95b4-302b-4329-b720-aab3ee4477bd",
  ];
  const bridge = (line: string) => `[claude-bridge] ${line}\n`;
  const waits = (id: string) => bridge(`Envoy delivery ${id} waits for the next step`);
  const beforePeer = [
    bridge("started env (pid 1412) for session 988807de-6bc4-438a-82ab-965c3b051c52"),
    ...earlier.map(waits),
    bridge("interrupt control response legion-interrupt-1: success"),
    bridge(
      `stop ddd547e4-98cc-4f07-ac2c-7e3ae5c494ea of turn 20125ec68ecd2a205394c86cc59361cd: stopped in 40 ms, withdrew [${earlier[3]}]`
    ),
  ].join("");
  const pressed = beforePeer + waits(peer);
  const accepted = { accepted_as: "user_turn", accepted_at: "2026-12-16T09:28:56.235Z" };
  expect(paneHolds(pressed, peer, accepted)).toEqual({
    ...accepted,
    bridgeWaiting: [...earlier, peer],
  });
  expect(paneHolds(pressed, peer, { accepted_as: null })).toBeUndefined();
  expect(paneHolds(beforePeer, peer, accepted)).toBeUndefined();
  const ended = [
    pressed,
    waits(sent),
    "Claude Code: a delivery waits for the next step\n",
    bridge("Envoy delivery 019b2c4e-0000-7000-8000-000000000009 starts a turn"),
    bridge("signalled to stop: sending SIGTERM to Claude Code"),
  ].join("");
  expect(bridgeWaiting(ended)).toEqual([...earlier, peer, sent]);
});

test("The task reminder case takes the queued turn's reminder, else the phase's first, says which, and fails only on a phase with none", () => {
  const row = (line: number, uuid: string, entry: Fields): TranscriptRow => ({
    line,
    uuid,
    ...entry,
  });
  const reminder = (line: number, uuid: string) =>
    row(line, uuid, {
      type: "attachment",
      attachment: { type: "task_reminder", content: [], itemCount: 0 },
    });
  const tokens = (line: number, uuid: string) =>
    row(line, uuid, { type: "attachment", attachment: { type: "total_tokens_reminder" } });
  const first = reminder(155, "58ce1cd7-f1ab-40fe-aed1-4608d53072d3");
  const compacted = reminder(287, "807694c1-4eae-4c88-ad9b-5f3e035fba3a");
  const journal = [
    first,
    tokens(175, "ff79a3f1-6f25-47b3-b3d2-f6a269a15d12"),
    tokens(189, "3bad0a58-54af-4ec0-be66-7ebcfe4a503a"),
    compacted,
  ];
  const queuedTurn = { bashResult: 173, queuedInput: 188 };
  expect(taskReminder(journal, 173, 188)).toEqual({
    row: first,
    taken: "the phase's first",
    queuedTurn,
  });
  expect(taskReminder(journal, undefined, undefined)).toEqual({
    row: first,
    taken: "the phase's first",
    queuedTurn: {},
  });
  const inside = reminder(180, "35b7ece4-e983-4d7e-ad69-e8c100a15507");
  expect(taskReminder([...journal, inside], 173, 188)).toEqual({
    row: inside,
    taken: "the queued turn's",
    queuedTurn,
  });
  expect(taskReminder(journal.slice(1, 3), 173, 188)).toBeUndefined();
});

test("The driver's own live socket names a page build, as Dispatch requires of a person's socket", () => {
  expect(personLiveSocket("http://127.0.0.1:41000").href).toBe(
    "ws://127.0.0.1:41000/ws/live?web_build=dev"
  );
  expect(personLiveSocket("https://dispatch.internal.example").href).toBe(
    "wss://dispatch.internal.example/ws/live?web_build=dev"
  );
  expect(liveSocketURL("http://127.0.0.1:41000", undefined).href).toBe(
    "ws://127.0.0.1:41000/ws/live"
  );
});
