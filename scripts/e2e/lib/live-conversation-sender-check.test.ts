import { expect, test } from "bun:test";
import type { Row, SendBinding, SendOrder, Wire } from "./live-conversation-browser";
import {
  assess,
  bindingProblems,
  type Check,
  dispatchLogRefusals,
  drawnBelowReplay,
  drawnLines,
  journalOrderInversions,
  literalTagsExposed,
  MainReference,
  misplacedAmongRows,
  problems,
  referenceProblems,
  replayedRowIds,
  stillUndrawn,
  takePlaceInversions,
} from "./live-conversation-check";
import { type Fields, fields } from "./live-conversation-runtime";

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

// The rollout row a native Codex terminal writes for typed input: its UserMessage with Codex's
// own client id. Other cases select a row with no such id.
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

  // Two native messages claiming one stored Send are not two legitimate equal-text deliveries.
  const duplicated = inspect(
    first,
    [frame("native-a", body, "send-a"), frame("native-b", body, "send-a")],
    [row("native-a", body, "send-a"), row("native-b", body, "send-a")]
  );
  expect(problems(duplicated, "shown")).toContain("duplicate wire identities");
  expect(duplicated.count).toBe(2);

  // One native message rendered twice also fails, even though its wire identity is unique.
  const twoRows = inspect(first, [frames[0] as Fields], [rows[0] as Row, rows[0] as Row]);
  expect(problems(twoRows, "shown")).toContain("2 matching rendered rows, expected one");

  // An unrelated message with the same words cannot stand in for the missing identified Send.
  expect(problems(inspect(first, [frames[1] as Fields], [rows[1] as Row]), "shown")).not.toEqual(
    []
  );
  // DOM whitespace is not a reason to accept different raw frame words.
  expect(
    problems(inspect(first, [frame("native-a", `${body} `, "send-a")], [rows[0] as Row]), "shown")
  ).not.toEqual([]);

  // A known Send with no native id is still joined by its Dispatch message alone: an untagged
  // row of the same words beside it is another input, not a second row of this Send.
  const unidentified: Check = { ...first, id: undefined };
  const beside = inspect(
    unidentified,
    [frame("untagged-copy", body), frame("native-a", body, "send-a")],
    [row("untagged-copy", body), row("native-a", body, "send-a")]
  );
  expect(problems(beside, "shown")).toEqual([]);
  expect(beside.wireKeys).toEqual(["native-a"]);
  expect(beside.count).toBe(1);
  // An omission guard still counts that untagged row of the Send's words.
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
  // A Dispatch row of the same words is another input, not a second row of the typed one.
  const besideSend = inspect(
    check,
    [native, frame("dispatch-copy", body, "send-x")],
    [row("terminal-a", body), row("dispatch-copy", body, "send-x")],
    typedRow
  );
  expect(problems(besideSend, "shown")).toEqual([]);
  expect(besideSend.wireKeys).toEqual(["terminal-a"]);

  // The actual bad input: another row leaks exactly the declared person's literal tags.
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
  // Nor may the same identified envelope hide a second copy in another field.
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
  // The old view's frame has another id and opens with the source heading, as `main` drew it;
  // its rendered row shows more than the heading, so only the frame's heading can join it.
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

test("A stored Send's restored dispatch:<id> row keeps only its own literal words and refuses another Send's identity", () => {
  const body = "<local-command-stdout>pasted\n  command words</local-command-stdout>";
  const inputs = [
    { body, nativeId: "native-a", dispatchMessageId: "send-a" },
    { body: "Send b's own words.", dispatchMessageId: "send-b" },
  ];
  // A reload draws a stored Send under its message's key, with no `data-dispatch-turn`.
  const restored = { id: "dispatch:send-a", value: body.replaceAll("\n", " "), dom: true };
  expect(literalTagsExposed(inputs, restored)).toBe(false);
  // The same words drawn as another Send's row, or as a stored message no case declared.
  expect(literalTagsExposed(inputs, { ...restored, id: "dispatch:send-b" })).toBe(true);
  expect(literalTagsExposed(inputs, { ...restored, id: "dispatch:send-c" })).toBe(true);
  // A row's `data-dispatch-turn` names its message, whatever its own key.
  expect(literalTagsExposed(inputs, { ...restored, dispatchMessageId: "send-b" })).toBe(true);
  expect(
    literalTagsExposed(inputs, { ...restored, id: "send:local-key", dispatchMessageId: "send-a" })
  ).toBe(false);
  // Its own row still refuses a tag the Send did not hold.
  expect(
    literalTagsExposed(inputs, {
      ...restored,
      value: `${restored.value}<local-command-stderr>not sent</local-command-stderr>`,
    })
  ).toBe(true);
  // A frame's own id never names a stored message: the view draws such a raw id under another key.
  const claimed = frame("dispatch:send-a", body);
  expect(
    literalTagsExposed(inputs, {
      id: "dispatch:send-a",
      value: JSON.stringify(fields(claimed.message)),
      body,
    })
  ).toBe(true);
  // The Send's own native id under another stored message is that message's row, as a frame and
  // as a drawn row: the stored message decides, not the native id.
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
  // Under its own stored message the frame keeps its exact words once, and no undeclared tag.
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

  // The assessor joins the restored row to its own Send alone.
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

// One observation of an earlier-turns phase as the native matrix draws it: a person's row, then
// Sends a and b, which the journal wrote before the replay window, a reply after each, then the
// replay, which holds Send c. Dispatch draws its own copy of each stored Send under the message's
// key, and the opening draws those of Sends a and b above the replay's rows.
const olderWords = "CONVERSATION-OLDER-PERSON-ROW: typed before either Send.";
const wordsA = "Dispatch Send a: the person's first pasted words.";
const wordsB = "Dispatch Send b: the person's next pasted words.";
const wordsC = "Dispatch Send c: new enough for the replay.";

/** The row the thread draws of the session's reply `id`. */
function reply(id: string): Row {
  return { ...row(id, `The session's reply ${id}.`), testId: "agent-message-assistant" };
}

/** The session's reply `id` as its stream carries it. */
function said(id: string): Fields {
  const sent = frame(id, `The session's reply ${id}.`);
  return { ...sent, message: { ...fields(sent.message), role: "assistant" } };
}

const older = row("native-older", olderWords);
const sendA = row("dispatch:send-a", wordsA);
const sendB = row("dispatch:send-b", wordsB);
const sendC = row("dispatch:send-c", wordsC);
const [p1, p2, p3, r1, r2] = ["p1", "p2", "p3", "r1", "r2"].map(reply);
// The replay the view opened on, and the rows it drew before any press of Load earlier turns.
const replayWires = [said("r1"), frame("native-c", wordsC, "send-c"), said("r2")].map(
  (value): Wire => ({ frame: value, mode: "replay" })
);
const opening = [sendA, sendB, r1, sendC, r2];
// The frames of the history pages the presses read, then those of the replay.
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
// The journal line of each native row, by the id of the frame that carries it, as a runtime's
// `journalLine` answers it: the replies too, which no case checks.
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
// Each case, with the journal line of its native row.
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

/**
 * What the checker judges of the thread once the pages are in, drawn top to bottom as `settled`:
 * each case's problems, the cases below the first row the opening replay drew, each pair of cases
 * drawn out of journal order, by kind, and each Send out of its place among all the rows, by its
 * kind and the row it stands on the wrong side of.
 */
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
  // The replay drew its replies and Send c; Sends a and b are Dispatch's copies alone.
  expect(replayedRowIds(opening, replayWires)).toEqual(["r1", "dispatch:send-c", "r2"]);
  // Once the pages are in, each row stands at its place in the journal, above the replay.
  expect(judgeHistory([older, p1, sendA, p2, sendB, p3, r1, sendC, r2])).toEqual({
    failures: [[], [], []],
    below: [],
    reversed: [],
    misplaced: [],
  });

  // The person's row drawn after a Send the journal wrote later.
  const swapped = judgeHistory([p1, sendA, older, p2, sendB, p3, r1, sendC, r2]);
  expect(swapped.below).toEqual([]);
  expect(swapped.reversed).toEqual([["older person row", "Dispatch Send a"]]);
  expect(swapped.misplaced).toEqual([["Dispatch Send a", "native-older"]]);
  // The person's row drawn among the replay's rows.
  const replayed = judgeHistory([p1, sendA, p2, sendB, p3, r1, older, sendC, r2]);
  expect(replayed.below).toEqual([0]);
  expect(replayed.reversed).toEqual([["older person row", "Dispatch Send a"]]);
  expect(replayed.misplaced).toEqual([
    ["Dispatch Send a", "native-older"],
    ["Dispatch Send b", "native-older"],
  ]);
});

test("Load earlier turns refuses a stored Send left above paged rows older than it", () => {
  // Send a's copy stayed where the opening drew it, above the rows the journal wrote before it.
  // It stands above every replayed row, so its place in the journal is what refuses it.
  const stayed = judgeHistory([sendA, older, p1, p2, sendB, p3, r1, sendC, r2]);
  expect(stayed.failures).toEqual([[], [], []]);
  expect(stayed.below).toEqual([]);
  expect(stayed.reversed).toEqual([["older person row", "Dispatch Send a"]]);
  expect(stayed.misplaced).toEqual([["Dispatch Send a", "native-older"]]);
  // Both copies left where the opening drew them.
  const both = judgeHistory([sendA, sendB, older, p1, p2, p3, r1, sendC, r2]);
  expect(both.reversed).toEqual([["older person row", "Dispatch Send a"]]);
  expect(both.misplaced).toEqual([
    ["Dispatch Send a", "native-older"],
    ["Dispatch Send b", "native-older"],
  ]);
  // Send a above a reply the journal wrote before it, which no case checks, while every case
  // stands in journal order and above the replay.
  const aboveReply = judgeHistory([older, sendA, p1, p2, sendB, p3, r1, sendC, r2]);
  expect(aboveReply.failures).toEqual([[], [], []]);
  expect(aboveReply.below).toEqual([]);
  expect(aboveReply.reversed).toEqual([]);
  expect(aboveReply.misplaced).toEqual([["Dispatch Send a", "p1"]]);
  // A Send's row that no frame of its native row draws has no place to stand at.
  const untaken = drawnLines([sendA], new Map(), (id) => nativeLines[id]);
  expect(untaken).toEqual([undefined]);
  expect(misplacedAmongRows([{ line: 20, index: 1, shown: 0 }], [sendA.id], untaken)).toEqual([
    { index: 1 },
  ]);
});

/**
 * Whether the checker presses "Load earlier turns" again for `check`, whose native row the journal
 * wrote at `line`, while the thread draws `drawn` from the frames `sent`.
 */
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
  // The opening draws Send a's copy above the replay's rows, and the assessor counts that copy as
  // the Send's row, but no frame of the session's row of it has come: its page is still unread.
  const copy = inspect(sendCase, replayed, opening, { line: 20, type: "event_msg" });
  expect(copy.count).toBe(1);
  expect(copy.transport).toBe(false);
  expect(pressesAgain(sendCase, 20, replayed, opening)).toBe(true);
  // The page that holds the session's row of Send a is in, and the thread draws that row.
  const paged = [older, p1, sendA, p2, sendB, p3, r1, sendC, r2];
  expect(pressesAgain(sendCase, 20, historyFrames, paged)).toBe(false);
});

/**
 * The problems of `check` drawn as `drawn` from the frame `sent`, which the head's plugin sent or,
 * with `baseline`, an old one, on the web under test, older than event rows with `olderWeb`.
 */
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
  // A Pi Envoy card's one part: its sender's heading, a blank line, then its words.
  const sent = frame(id, `${source}:\n\n${words}`);
  const asEvent: Row = {
    ...row(id, words),
    event: { source: `${source}:`, body: words, expanded: null },
    testId: "agent-message-event",
  };
  const asPerson = row(id, `${source}:\n\n${words}`);
  const judge = (drawn: Row, olderWeb: boolean) =>
    styleProblems(card, [words], sent, drawn, { baseline: true, olderWeb });
  // The head's web draws the old plugin's card as an event naming its sender, never as the
  // person's row, and not under another sender.
  const otherSender: Row = { ...asEvent, event: { ...asEvent.event, source: "Envoy message:" } };
  expect(judge(asEvent, false)).toEqual([]);
  expect(judge(asPerson, false)).toContain(wrongShape);
  expect(judge(otherSender, false)).toContain(wrongShape);
  // The older web's own style is the person's row, and an event row there is no baseline of it.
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
  // The head's event frame: its source heading, then each part of its body.
  const heading = frame(id, `${source}:`);
  const parts = [`${source}:`, ...body].map((part) => ({ type: "text", text: part }));
  const sent = { ...heading, message: { ...fields(heading.message), parts } };
  // The older web draws each part as a block of its own.
  const legacy: Row = { ...row(id, ""), text: [`${source}:`, ...body] };
  const asEvent: Row = {
    ...row(id, ""),
    event: { source: `${source}:`, body: body.join("\n"), expanded: null },
    testId: "agent-message-event",
  };
  const judge = (drawn: Row, olderWeb: boolean, frameSent: Fields = sent) =>
    styleProblems(mention, body, frameSent, drawn, { baseline: false, olderWeb });
  // The older web draws it as the person's row, its source heading first.
  expect(judge(legacy, true)).toEqual([]);
  // That web renders the words as markdown, so they are not compared with the frame's raw words.
  const rendered: Row = { ...legacy, text: [`${source}:`, "./conversation-mention.txt"] };
  expect(judge(rendered, true)).toEqual([]);
  // A row whose first line is not the heading, or in the other web's style, is refused.
  expect(judge({ ...legacy, text: body }, true)).toContain(wrongShape);
  expect(judge({ ...legacy, text: [...body, `${source}:`] }, true)).toContain(wrongShape);
  expect(judge({ ...legacy, text: [`${source}: ${body[0]}`] }, true)).toContain(wrongShape);
  expect(judge(asEvent, true)).toContain(wrongShape);
  // The frame itself must still be the head's exact one, its source heading among its parts.
  const unsourced = { ...sent, message: { ...fields(sent.message), parts: parts.slice(1) } };
  expect(judge(legacy, true, unsourced)).toContain(wrongShape);
  // The head's web draws it as an event naming its source, never as the person's row.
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
  // A frame whose last word is not the session's own is no exact frame of it.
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
  // The input's own row drawn twice is two rows of it still.
  const twice = onOlderWeb(frames, [own, quote, own]);
  expect(problems(twice, "shown")).toContain("2 matching rendered rows, expected one");
  // So is a second native person row of its words: another identity, not a quote.
  const doubled = onOlderWeb(
    [...frames, frame("u-copy", words)],
    [own, quote, row("u-copy", words)]
  );
  expect(problems(doubled, "shown")).toContain("2 matching rendered rows, expected one");
  expect(problems(doubled, "shown")).toContain("duplicate wire identities");
});

test("A pending Send binds at the place it was drawn, and a replaced or moved one is refused", () => {
  const sendId = "send:case-3";
  // Claude Code's case 3 as the live run drew it: the Send drawn last at index 30 of 31 rows,
  // bound by a record of its own element at that index, then its own turn's two rows below it.
  const drawn = { record: 0, batch: 0, index: 30, rows: 31 };
  const turn = {
    record: 2,
    batch: 1,
    rowId: sendId,
    sameElement: true,
    from: null,
    to: "dispatch:stored-send",
    index: 30,
    rows: 31,
  };
  const order: SendOrder = { records: 5, batches: 3, drawn, turn };
  // The first poll found it bound after those two rows came: not the last row, the same element.
  const polled: SendBinding = {
    sendId,
    sameElement: true,
    index: 30,
    rows: 33,
    focusKept: true,
    held: true,
  };
  expect(bindingProblems(polled, order)).toEqual([]);
  // Oh My Pi's case 3: a row came above it after it bound, and the poll found it one place down.
  expect(bindingProblems({ ...polled, index: 31, rows: 32 }, order)).toEqual([]);

  const moved = "the Send moved from the place it was drawn at before it bound";
  const replaced = "another element stood for the Send before it bound";
  // A row drawn above it before it bound moved it.
  expect(bindingProblems(polled, { ...order, turn: { ...turn, index: 31, rows: 32 } })).toEqual([
    moved,
  ]);
  // Another element under the Send's id bound in its place, or stood for it at the poll.
  expect(bindingProblems(polled, { ...order, turn: { ...turn, sameElement: false } })).toEqual([
    replaced,
  ]);
  expect(bindingProblems({ ...polled, sameElement: false }, order)).toEqual([replaced]);
  // A replacement drawn already bound leaves no record of the Send's own element binding it.
  expect(bindingProblems({ ...polled, sameElement: false }, { ...order, turn: null })).toEqual([
    replaced,
    "no record of the Send's own element bound it to its stored message",
  ]);
  expect(bindingProblems({ ...polled, focusKept: false }, order)).toEqual([
    "the focus moved before the Send bound",
  ]);
});

test("A reloaded Send stands below each row the session wrote before its take and above each later row", () => {
  // Oh My Pi's case 3 once the pages are in, top to bottom: the held call, the steer and the second
  // held call, which the session wrote before it took the Send, then the Send at its take, its
  // reply and the padding.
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
  // At its stored time, its press, the Send stands above the rows the session wrote between the
  // press and the take, though below the held call it was pressed after.
  const pressed = [
    ["the held call", [0]],
    ["the steer", [2]],
    ["the second held call", [3]],
  ] as const;
  expect(takePlaceInversions(1, pressed, later)).toEqual({
    aboveEarlier: ["the steer", "the second held call"],
    belowLater: [],
  });
  // A Send that waits again stands below every later row.
  const waited = [
    ["its reply", [3]],
    ["a padding row", [4, 5, 6]],
  ] as const;
  expect(takePlaceInversions(7, earlier, waited)).toEqual({
    aboveEarlier: [],
    belowLater: ["its reply", "a padding row"],
  });
  // The replay after the reload holds no earlier row and no reply, so the padding alone places
  // the Send there, and one padding row above it refuses it.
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
  // A Send the observation does not draw stands on neither side of any row.
  expect(takePlaceInversions(-1, pressed, waited)).toEqual({ aboveEarlier: [], belowLater: [] });
});

/**
 * What `assess` finds of `check`, its event body `body`, drawn as `drawn` from the frames `sent`
 * on the web under test, older than event rows with `olderWeb`, from an old plugin with `baseline`.
 */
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
// `main`'s plugins on its own web, the reference, and on the head's (c-old-clients step 1).
const onMain = { baseline: true, olderWeb: true };
const onHead = { baseline: true, olderWeb: false };
const sameStyle = { restyled: false, modelWords: false };
const otherWords = "drawn in other words than main's web draws";

test("Against main's drawing, a case is drawn once in main's style and words", () => {
  const prompt = "CONVERSATION-CC-FG: run the held Bash call, then reply.";
  // The bridge prompt as `main`'s plugin sends it: the person's row of the native words, under a
  // `u:` id that the case's baseline expectation does not name, so that expectation fails both.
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
  // Another run gives the row another id: the case, not the id, joins the two.
  const own = row("u:run-b", prompt);
  const judge = (drawn: Row[]) => {
    const observed = drawnFrom(bridge, [frame("u:run-b", prompt)], drawn, onHead);
    return referenceProblems(observed, recorded, sameStyle);
  };
  expect(judge([own])).toEqual([]);
  expect(judge([])).toContain("0 matching rendered rows, expected one");
  expect(judge([own, own])).toContain("2 matching rendered rows, expected one");
  // A row not the person's that neither decided change covers keeps main's words and style.
  expect(judge([row("u:run-b", prompt.slice(0, -7))])).toContain(otherWords);
  expect(judge([{ ...own, testId: "agent-message-other" }])).toContain(
    "drawn as agent-message-other, where main's web draws agent-message-user"
  );
  // A case main drew no row of must have none, and no frame where main's stack carried none.
  const none = drawnFrom(bridge, [], [], onMain);
  expect(referenceProblems(drawnFrom(bridge, [], [], onHead), none, sameStyle)).toEqual([]);
  const added = drawnFrom(bridge, [frame("u:run-b", prompt)], [own], onHead);
  expect(referenceProblems(added, none, sameStyle)).toEqual([
    "1 matching rendered rows, where main's web draws none",
    "a frame of this row crossed the transport, where main's stack carried none",
  ]);

  // Words that differ from run to run, as a task's id, make the frames differ: the head's row must
  // then hold its own frame's words wherever main's row held its own.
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
  // The head's web draws the old plugin's card as an event row naming its sender on purpose, and
  // that web's own event check judges the row.
  expect(judge(asEvent, true)).toEqual([]);
  expect(judge(asPerson, true)).toContain(wrongShape);
  // Where no decided change restyles a row, an event row is a style main's web does not draw.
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
      // A drawn row without the style it was drawn in, as a report from before that record.
      recordedCase(tool.kind, { ...drawn, style: undefined }),
      // A report the phase adds after its cases is no case.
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
  // Each case of a phase is taken by its kind and operation, in the order the cases come.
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
  // `main`'s web renders each part as markdown: the heading, then the words without their marks.
  const rendered: Row = {
    ...row(id, ""),
    text: [`${source}:`, "Goal: keep the fixture running.", "step one"],
  };
  const stepTwo = { baseline: false, olderWeb: true, body };
  const judge = (drawn: Row[], frames: Fields[] = [sent]) =>
    problems(drawnFrom(summary, frames, drawn, stepTwo), "shown");
  expect(judge([rendered])).toEqual([]);
  expect(judge([rendered, rendered])).toContain("2 matching rendered rows, expected one");
  // A frame under another id is no frame of the event, and a row under another id no row of it.
  const elsewhere = { ...sent, message: { ...fields(sent.message), id: "e:omp:another" } };
  const movedRow: Row = { ...rendered, id: "e:omp:another" };
  expect(judge([movedRow], [elsewhere])).toContain("no matching frame");
  const personRow: Row = { ...rendered, id: "u1796818829283" };
  expect(judge([personRow])).toContain("0 matching rendered rows, expected one");
  // The row's first line must be the source heading, alone.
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
