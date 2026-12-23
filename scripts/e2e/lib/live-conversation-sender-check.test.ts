import { expect, test } from "bun:test";
import { EventEmitter } from "node:events";
import {
  appendFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { createRequire } from "node:module";
import { createServer } from "node:net";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { until } from "@legion/test-fixtures/wait";
import type { Page } from "@playwright/test";
import {
  ConversationPage,
  type Row,
  type SendBinding,
  type SendOrder,
  type Wire,
} from "./live-conversation-browser";
import {
  assess,
  type Baseline,
  bindingProblems,
  type Check,
  checkPhase,
  dispatchLogRefusals,
  drawnBelowReplay,
  drawnLines,
  earlierTurnsCases,
  earlierTurnsProblems,
  type Failure,
  frameBody,
  type HistoryProbeRecord,
  heldApart,
  heldChange,
  journalOrderInversions,
  literalTagsExposed,
  MAIN_HELD,
  misplacedAmongRows,
  noteWatchedRows,
  pageRecord,
  problems,
  type Report,
  type Result,
  type RowWatch,
  replayedRowIds,
  replaySize,
  rowWatchProblems,
  type SendTake,
  sessionWindows,
  sharedRecordFailures,
  takePlaceInversions,
  transcriptWindow,
  type Web,
  windowReport,
} from "./live-conversation-check";
import {
  codexFixtureFrames,
  codexMergeBase,
  driverMergeBase,
  earlierQueuedRecord,
  OLD_HOST_FRAME_SHAPE,
  oldHostWitness,
  oldPluginRefusals,
  personLiveSocket,
  sessionStartContexts,
  settledOldPluginRefusals,
} from "./live-conversation-codex";
import { contextRecord, inboxItems, removeTaken } from "./live-conversation-codex-inbox";
import {
  judgeEarlier,
  judgeLive,
  type StageFacts,
  stepSixCases,
} from "./live-conversation-codex-stage-cases";
import { installedPluginProblem } from "./live-conversation-codex-stage-install";
import {
  pairContextProblems,
  pairContexts,
  soleCarrier,
} from "./live-conversation-codex-stage-pairs";
import { rolloutLines, typePrompt } from "./live-conversation-codex-stage-thread";
import { stagesDriven } from "./live-conversation-codex-stages";
import { nativeTurnEnd } from "./live-conversation-native-codex";
import { appendixAnswer } from "./live-conversation-native-pi";
import {
  type DrawnTerminal,
  type NativeTerminal,
  parsedRows,
  pasteLanded,
  personInputs,
  Screen,
  servedModelProvider,
  terminalSettings,
} from "./live-conversation-native-terminal";
import { modelWords } from "./live-conversation-pi-terminal";
import {
  displayRecordsWanted,
  mainCompactions,
  PAGE_ROWS,
  referenceProblems,
  reloadChanges,
  unjudgedWords,
} from "./live-conversation-reference";
import { MainReference } from "./live-conversation-reference-fixture";
import {
  blocks,
  type Fields,
  fields,
  Journal,
  readObject,
  type TranscriptRow,
  text,
  WaitTimeout,
  watchPaneInputs,
} from "./live-conversation-runtime";
import {
  bashTitle,
  customBody,
  failedReplyNotice,
  piAssistantId,
  pictureSendRow,
  servesHistoryPages,
  taskReminder,
  words,
} from "./live-conversation-scenarios";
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
import {
  busyPaneFailure,
  countedReports,
  type PaneDelivery,
  paneCardRow,
  paneDelivery,
  paneSendRow,
} from "./live-conversation-sender-origin";
import {
  answerQuestionForm,
  formPage,
  pasteBlock,
  questionCases,
  reached,
  terminalEvidence,
  turnEnded,
  turnOver,
  typedBlockCase,
} from "./live-conversation-terminal-cases";
import {
  mainViewFailures,
  OLD_CLIENTS_STEP2_CONTROLS,
  readStepTwoControl,
  reportLines,
  runVerdict,
} from "./live-conversation-verdict";
import { liveSocketURL } from "./live-socket";

const temporary = temporaryDirectories("live-conversation-sender-check");
// A socket's path holds at most 107 bytes, which a test's TMPDIR can pass on its own.
const sockets = temporaryDirectories("pane-watch", { root: "/tmp" });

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
    pictures: [],
    reasoning: [],
    testId: "agent-message-user",
    text: [body.replaceAll("\n", " ")],
    tools: [],
  };
}

/** The words of the failures a check gives (`problems`, `referenceProblems`). */
function wordsOf(failures: readonly Failure[]): string[] {
  return failures.map(({ text }) => text);
}

/** The web under test: the head's, or, with `older`, one older than the head's that predates event
 *  rows, as `main`'s web at the pinned baseline does. */
function webOf(older: boolean): Web {
  return { olderDispatch: older, predatesEventRows: older };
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
  expected: Baseline = "shown",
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
    webOf(olderWeb)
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
  expect(wordsOf(problems(duplicated, "shown"))).toContain("duplicate wire identities");
  expect(duplicated.count).toBe(2);

  // One native message rendered twice also fails, even though its wire identity is unique.
  const twoRows = inspect(first, [frames[0] as Fields], [rows[0] as Row, rows[0] as Row]);
  expect(wordsOf(problems(twoRows, "shown"))).toContain("2 matching rendered rows, expected one");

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
  expect(wordsOf(problems(omitted, "missing"))).toEqual([
    "the baseline was expected to omit this native event",
  ]);
});

test("A tool card is judged by the header that names its call, the case's kind and then the call's title, or its tool's name on a baseline's older plugins, and main's older card only on a run whose web may be main's", () => {
  const argsText = JSON.stringify({ command: "printf hi" }, null, 2);
  const turn = (kind?: string, title?: string): Fields => ({
    v: 1,
    kind: "message",
    seq: 2,
    publishedAt: 1794614360000,
    message: {
      id: "a1",
      at: 1794614355037,
      order: 2,
      role: "assistant",
      streaming: false,
      model: "anthropic/model-a",
      parts: [
        {
          type: "tool-call",
          toolCallId: "call-1",
          toolName: "bash",
          argsText,
          ...(kind === undefined ? {} : { kind }),
          ...(title === undefined ? {} : { title }),
        },
      ],
    },
  });
  const answered: Fields = {
    v: 1,
    kind: "tool-result",
    seq: 3,
    publishedAt: 1794614360001,
    result: {
      toolCallId: "call-1",
      toolName: "bash",
      at: 1794614355040,
      output: "hi\n",
      isError: false,
    },
  };
  const check: Check = {
    baseline: "shown",
    kind: "tool result",
    operation: "Pi bash",
    testId: "agent-message-assistant",
  };
  // The session's record of the call gives it its title, which no frame decides.
  const tool = {
    command: "printf hi",
    id: "call-1",
    kind: "result" as const,
    name: "bash",
    output: "hi\n",
    title: "Print hi",
    toolKind: "execute" as const,
  };
  const judge = (
    frame: Fields,
    card: Row["tools"][number],
    { baseline = false, olderWeb = false }: { baseline?: boolean; olderWeb?: boolean } = {}
  ) =>
    wordsOf(
      problems(
        assess(
          check,
          { row: { line: 1, type: "message" }, tool },
          [
            {
              ...row("a1", ""),
              model: "anthropic/model-a",
              testId: "agent-message-assistant",
              text: [],
              tools: [card],
            },
          ],
          { messages: new Map([["a1", frame]]), results: new Map([["call-1", answered]]) },
          "shown",
          new Set(),
          baseline,
          webOf(olderWeb)
        ),
        "shown"
      )
    );
  const wrong = ["wrong frame shape, source or rendered content"];
  // This checkout's card of an execute call: its header names the call, calls it Run and then
  // shows the call's title, and its terminal prints the output without its last newline.
  const sent = turn("execute", "Print hi");
  const head = {
    callId: "call-1",
    name: "Run",
    title: "Print hi",
    args: argsText,
    output: "hi",
    form: [],
  };
  expect(judge(sent, head)).toEqual([]);
  expect(judge(sent, { ...head, name: "bash" })).toEqual(wrong);
  expect(judge(sent, { ...head, callId: "call-2" })).toEqual(wrong);
  expect(judge(sent, { ...head, args: "hi" })).toEqual(wrong);
  expect(judge(sent, { ...head, output: "" })).toEqual(wrong);
  // The header shows the call's own title after the kind's words: a header with no title, with the
  // tool's name where the call has a title, or with another title fails.
  for (const title of ["", "bash", "Print bye"]) {
    expect(judge(sent, { ...head, title })).toEqual(wrong);
  }
  // A frame and a card that agree on a title other than the record's fail too, and so does a
  // card headed by the record's title over a frame that carries another.
  expect(judge(turn("execute", "Print bye"), { ...head, title: "Print bye" })).toEqual(wrong);
  expect(judge(turn("execute", "Print bye"), head)).toEqual(wrong);
  // A head run's plugin titles every call, with its tool's name where it has nothing better: a
  // call sent with no title fails, whatever the header shows.
  for (const title of ["", "bash"]) {
    expect(judge(turn("execute"), { ...head, title })).toEqual(wrong);
  }
  // A head run's plugin must send the shell call as the case's kind: sent as `other`, with no kind
  // or with one the web does not know, it fails under the header the web draws for it, and under
  // the case's.
  expect(judge(turn("other", "Print hi"), { ...head, name: "Tool" })).toEqual(wrong);
  for (const frame of [turn(undefined, "Print hi"), turn("shell", "Print hi")]) {
    expect(judge(frame, { ...head, name: "bash" })).toEqual(wrong);
  }
  for (const kind of ["other", undefined, "shell"]) {
    expect(judge(turn(kind, "Print hi"), head)).toEqual(wrong);
  }
  // A baseline runs an older release's plugins, which send no kind and no title: the card heads
  // the call with its tool's name.
  expect(judge(turn(), { ...head, name: "bash", title: "" }, { baseline: true })).toEqual([]);
  expect(judge(turn(), { ...head, title: "" }, { baseline: true })).toEqual(wrong);
  // `main`'s older card names no call and names its tool, with no title: a run on this checkout's
  // web refuses it, and a run on an older web or a baseline's passes it.
  const older = { callId: null, name: "bash", title: "", args: argsText, output: "hi\n", form: [] };
  expect(judge(sent, older)).toEqual(wrong);
  expect(judge(sent, older, { olderWeb: true })).toEqual([]);
  expect(judge(sent, older, { baseline: true })).toEqual([]);
  expect(judge(sent, { ...older, name: "Run" }, { olderWeb: true })).toEqual(wrong);
  // The head's plugins on an older web still send the case's kind and the call's title.
  for (const frame of [turn(undefined, "Print hi"), turn("execute")]) {
    expect(judge(frame, older, { olderWeb: true })).toEqual(wrong);
  }
});

test("A subagent call's case is judged by the row of the one subagent it started, which names the call and says Subagent and the subagent's title, with the call's result under the row's own control", () => {
  const argsText = JSON.stringify({ description: "Count the files" }, null, 2);
  const sent: Fields = {
    v: 1,
    kind: "message",
    seq: 2,
    publishedAt: 1794614360000,
    message: {
      id: "a1",
      at: 1794614355037,
      order: 2,
      role: "assistant",
      streaming: false,
      model: "anthropic/model-a",
      parts: [
        {
          type: "tool-call",
          toolCallId: "call-1",
          toolName: "Task",
          argsText,
          kind: "subagent",
          title: "Count the files",
        },
      ],
    },
  };
  const started = "Started 1 subagent.";
  const answered: Fields = {
    v: 1,
    kind: "tool-result",
    seq: 3,
    publishedAt: 1794614360001,
    result: { toolCallId: "call-1", toolName: "Task", at: 1794614355040, output: started },
  };
  const tool = {
    id: "call-1",
    kind: "result" as const,
    name: "Task",
    output: started,
    title: "Count the files",
    toolKind: "subagent" as const,
  };
  const judge = (card: Row["tools"][number]) =>
    wordsOf(
      problems(
        assess(
          {
            baseline: "shown",
            kind: "tool result",
            operation: "Task",
            testId: "agent-message-assistant",
          },
          { row: { line: 1, type: "message" }, tool },
          [
            {
              ...row("a1", ""),
              model: "anthropic/model-a",
              testId: "agent-message-assistant",
              text: [],
              tools: [card],
            },
          ],
          { messages: new Map([["a1", sent]]), results: new Map([["call-1", answered]]) },
          "shown",
          new Set(),
          false,
          webOf(false)
        ),
        "shown"
      )
    );
  // As `ConversationPage.rows` reads the subagent's row once its `result` control is open.
  const drawn = {
    callId: "call-1",
    name: "Subagent",
    title: "Count the files",
    args: argsText,
    output: started,
    form: [],
  };
  expect(judge(drawn)).toEqual([]);
  // The word of the old view's card for its subagents' list.
  expect(judge({ ...drawn, name: "Subagents" })).toEqual([wrongShape]);
  expect(judge({ ...drawn, output: "" })).toEqual([wrongShape]);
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
  expect(wordsOf(problems(result, "missing"))).toEqual([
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
  // The card a Send was taken as: its heading, the Send's words, then a note of the card's.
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
  // Another part of the card holding the tags is still exposure.
  const noted: Fields = {
    ...card,
    parts: [...blocks(card.parts), { type: "text", text: "<local-command-stdout>x" }],
  };
  expect(exposed(noted)).toBe(true);
  // A card whose first part is not its sender's heading has no body part.
  expect(
    frameBody({
      ...card,
      parts: [{ type: "text", text: "Envoy message:" }, ...blocks(card.parts).slice(1)],
    })
  ).toBeUndefined();
  // A frame that names no sender: its one text part, and none where it holds two.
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
  expect(
    wordsOf(problems(inspect(send, [taken], [row("dispatch:send-b", body)]), "shown"))
  ).toContain("0 matching rendered rows, expected one");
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
    failures: results.map((result) => wordsOf(problems(result, "shown"))),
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
  // Send a's copy stayed where the opening drew it, above the rows the journal wrote before it.
  // It stands above every replayed row, so its place in the journal is what refuses it.
  const stayed = judgeHistory([sendA, older, p1, p2, sendB, p3, r1, sendC, r2]);
  expect(stayed.failures).toEqual([[], [], []]);
  expect(stayed.below).toEqual([]);
  expect(stayed.reversed).toEqual([["older person row", "Dispatch Send a"]]);
  expect(stayed.misplaced).toEqual([["Dispatch Send a", "native-older"]]);
  // Both copies left where the opening drew them.
  const both = judgeHistory([sendA, sendB, older, p1, p2, p3, r1, sendC, r2]);
  expect(both.reversed).toEqual([
    ["older person row", "Dispatch Send a"],
    ["older person row", "Dispatch Send b"],
  ]);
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

test("Transcript order compares every pair of cases, and a bundle's items on their one line by their place in it", () => {
  // Case A on line 10, the items 0 and 1 of one bundled entry on line 20, case B on line 30.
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
  // Item 0 drawn below case B, which a comparison of neighbours alone never makes.
  expect(reversed(0, 3, 1, 2)).toEqual([
    ["I0", "I1"],
    ["I0", "B"],
  ]);
  // The bundle's items drawn in each other's place.
  expect(reversed(0, 2, 1, 3)).toEqual([["I0", "I1"]]);
  // Case A drawn last stands out of place against every case after it.
  expect(reversed(3, 0, 1, 2)).toEqual([
    ["A", "I0"],
    ["A", "I1"],
    ["A", "B"],
  ]);
  // Two cases of one line that name no item of it have no order between them.
  expect(
    journalOrderInversions(
      [{ row: { line: 10 }, id: "e:card" }, { row: { line: 10 } }],
      [{ index: 1 }, { index: 0 }]
    )
  ).toEqual([]);
});

test("Before any press of Load earlier turns, Dispatch's own copy of a stored Send that no frame of the session's row takes over is no row of the Send, on the head's web and on main's", () => {
  const replayed = replayWires.map(({ frame }) => frame);
  // The Send's case also reads its row by its words, as each Dispatch Send's does.
  const send: Check = { ...sendCase, marker: wordsA };
  const opened = (frames: Fields[], rows: Row[], baseline: boolean, olderWeb: boolean) => {
    const { count, transport } = inspect(
      send,
      frames,
      rows,
      { line: 20, type: "event_msg" },
      "withheld",
      baseline,
      olderWeb
    );
    return { count, transport };
  };
  for (const [baseline, olderWeb] of [
    [false, false],
    [true, true],
  ] as const) {
    // The opening draws Send a's copy above the replay's rows, and no frame of the session's row.
    expect(opened(replayed, opening, baseline, olderWeb)).toEqual({ count: 0, transport: false });
    // The opening replay holds the session's row of the Send, which takes the copy's place.
    const taken = [...replayed, frame("native-a", wordsA, "send-a")];
    expect(opened(taken, opening, baseline, olderWeb)).toEqual({ count: 1, transport: true });
    // A row of the Send's words under a key of its own.
    const another = [row("u-another", wordsA), ...opening];
    expect(opened(replayed, another, baseline, olderWeb)).toEqual({ count: 1, transport: false });
  }
});

test("Load earlier turns requires the session's replay rows of a baseline that answers no page too", () => {
  const observation = (ids: string[], replayed: string[], presses: number, start = false) => ({
    opening: { ids, replayed },
    presses,
    start,
  });
  // A baseline view that drew Dispatch's own copy of a Send and none of the session's replay.
  expect(
    earlierTurnsProblems("opening replay", observation(["dispatch:send-a"], [], 0), false)
  ).toEqual(["opening replay: the thread drew no row of the session's replay"]);
  // One that drew the replay and read no page: only the pages are missing.
  expect(
    earlierTurnsProblems("opening replay", observation(["dispatch:send-a", "r1"], ["r1"], 0), false)
  ).toEqual([]);
  expect(earlierTurnsProblems("reload replay", observation(["r1"], ["r1"], 1), false)).toEqual([
    "reload replay: a press of Load earlier turns read a page",
  ]);
  // The head, which offers pages, is held to the replay as before.
  expect(
    earlierTurnsProblems("reload replay", observation(["dispatch:send-a"], [], 2, true), true)
  ).toEqual(["reload replay: the thread drew no row of the session's replay"]);
});

test("Load earlier turns presses back to the session's start, though every case is drawn before it", () => {
  const observation = (presses: number, start: boolean) => ({
    opening: { ids: ["dispatch:send-a", "r1"], replayed: ["r1"] },
    presses,
    start,
  });
  expect(earlierTurnsProblems("opening replay", observation(2, true), true)).toEqual([]);
  expect(earlierTurnsProblems("opening replay", observation(1, false), true)).toEqual([
    "opening replay: earlier turns were still offered after 1 presses",
  ]);
});

test("Each phase's cases are judged again in the earlier turns from that phase's own rows, a baseline's Send out of order live there in its place", () => {
  const reply = (line: number, said: string): TranscriptRow => ({
    line,
    type: "message",
    message: { role: "assistant", content: [{ type: "text", text: said }] },
  });
  // Two phases of one session reply in the same words; each phase's check read its own rows.
  const rows = [
    reply(1, "CONVERSATION-ACK"),
    reply(2, "CONVERSATION-OTHER"),
    reply(3, "CONVERSATION-ACK"),
    reply(4, "CONVERSATION-ACK"),
  ];
  const acks = (rows: TranscriptRow[]) => rows.filter((row) => row.line !== 2);
  const between =
    (floor: number, ceiling: number) =>
    (rows: TranscriptRow[]): TranscriptRow[] =>
      rows.filter((row) => row.line > floor && row.line <= ceiling);
  const taken = earlierTurnsCases([
    {
      cases: [words("reply", "first prompt", "assistant", "CONVERSATION-ACK")],
      failed: new Map([["first prompt", "the prompt timed out"]]),
      scope: between(0, 2),
    },
    {
      cases: [
        words("reply", "second prompt", "assistant", "CONVERSATION-ACK"),
        {
          ...words("Dispatch Send", "second prompt", "user", "CONVERSATION-SEND"),
          baseline: "wrong order",
          carriers: acks,
        },
      ],
      failed: new Map(),
      scope: between(2, 3),
    },
  ]);
  expect(taken.map(({ check }) => check.select?.(rows)?.line)).toEqual([1, 3, undefined]);
  expect(taken[2]?.check.carriers?.(rows).map(({ line }) => line)).toEqual([3]);
  expect(taken.map(({ check }) => check.baseline)).toEqual(["shown", "shown", "shown"]);
  expect(taken.map(({ failed }) => failed)).toEqual(["the prompt timed out", undefined, undefined]);
});

test("An Oh My Pi reply's case takes its row by the id its stream gives the reply its turn selects, so another reply of the same words is that reply's row, while a copy under an id no reply has still fails it, on the head and on a baseline", async () => {
  const said = "CONVERSATION-PI-REPLY";
  const [first, second] = [1797681596651, 1797681639163];
  const line = (role: "user" | "assistant", body: string, timestamp: number) =>
    JSON.stringify({
      type: "message",
      message: { role, content: [{ type: "text", text: body }], timestamp },
    });
  const journal = join(temporary(), "pi.jsonl");
  writeFileSync(
    journal,
    `${[
      line("user", `Read the file. Reply ${said} only.`, first - 3_000),
      line("assistant", said, first),
      line("user", "Say it again.", second - 3_000),
      line("assistant", said, second),
    ].join("\n")}\n`
  );
  const reply: Check = {
    baseline: "shown",
    id: piAssistantId,
    kind: "assistant response",
    marker: said,
    operation: "Pi @file input",
    role: "assistant",
    select: (rows) => rows.find((taken) => taken.line === 2),
    testId: "agent-message-assistant",
  };
  const drawn = (ids: readonly string[], mode: "frame" | "replay"): Reading => ({
    frames: ids.map((id) => ({
      frame: {
        ...frame(id, said),
        message: { ...fields(frame(id, said).message), role: "assistant", model: "model-a" },
      },
      mode,
    })),
    rows: ids.map((id) => ({
      ...row(id, said),
      model: "model-a",
      testId: "agent-message-assistant",
    })),
  });
  const judged = async (ids: readonly string[], baseline: boolean) => {
    const [report] = await checkPhase({
      baseline,
      cases: [reply],
      journal: new Journal(journal),
      mode: "frame",
      phase: "Oh My Pi, Load earlier turns",
      scope: (rows) => rows,
      view: snapshotView([{ opening: drawn(ids, "frame") }, { opening: drawn(ids, "replay") }]),
    });
    return report?.failures;
  };
  const both = [`a${first}`, `a${second}`];
  // Each judgement waits its bound for the rows it fails, so they wait side by side.
  const [head, base, secondOnly, copied] = await Promise.all([
    judged(both, false),
    judged(both, true),
    judged([`a${second}`], true),
    judged([...both, "a1797681700000"], false),
  ]);
  expect(head).toEqual([]);
  expect(base).toEqual([]);
  // The second reply alone is no row of the case's.
  expect(secondOnly).toContain("live: 0 matching rendered rows, expected one");
  expect(copied).toEqual(
    expect.arrayContaining([
      "live: 2 matching rendered rows, expected one",
      "live: duplicate wire identities",
    ])
  );
}, 90_000);

test("A host that answers no history page draws no case in the earlier turns: each is expected missing there, and a withheld one stays withheld", () => {
  const phase = {
    cases: [
      words("reply", "first prompt", "assistant", "CONVERSATION-ACK"),
      {
        ...words("notice", "first prompt", "user", "CONVERSATION-NOTICE"),
        baseline: "withheld" as const,
      },
    ],
    failed: new Map<string, string>(),
    scope: (rows: TranscriptRow[]) => rows,
  };
  expect(earlierTurnsCases([phase], false).map(({ check }) => check.baseline)).toEqual([
    "missing",
    "withheld",
  ]);
  expect(earlierTurnsCases([phase]).map(({ check }) => check.baseline)).toEqual([
    "shown",
    "withheld",
  ]);
});

test("The replay's size counts the frames and messages the opening replay carried, and their bytes, and no live frame or page", () => {
  const replayed = [frame("r1", "a reply"), { v: 1, kind: "plan", seq: 2, plan: { entries: [] } }];
  const wires: Wire[] = [
    ...replayed.map((sent) => ({ frame: sent, mode: "replay" as const })),
    { frame: frame("live", "a later reply"), mode: "frame" },
    { frame: frame("p1", "an older reply"), mode: "page" },
  ];
  expect(replaySize(wires)).toEqual({
    frames: 2,
    messages: 1,
    bytes: replayed.reduce((sum, sent) => sum + Buffer.byteLength(JSON.stringify(sent)), 0),
  });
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
    webOf(olderWeb)
  );
  return wordsOf(problems(result, "shown"));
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
  expect(wordsOf(problems(twice, "shown"))).toContain("2 matching rendered rows, expected one");
  // So is a second native person row of its words: another identity, not a quote.
  const doubled = onOlderWeb(
    [...frames, frame("u-copy", words)],
    [own, quote, row("u-copy", words)]
  );
  expect(wordsOf(problems(doubled, "shown"))).toContain("2 matching rendered rows, expected one");
  expect(wordsOf(problems(doubled, "shown"))).toContain("duplicate wire identities");
});

test("A case's row is its own by its id and kind, never a compaction whose summary quotes its words", () => {
  const source = "Legion";
  const words = "CONVERSATION-CC-FG: run the held Bash call, then reply.";
  const id = "e:a1a663cc-882a-45ca-8b3e-6cee1e6ad436";
  const prompt: Check = {
    baseline: "shown",
    eventBody: () => [words],
    id,
    kind: "bridge RPC prompt",
    marker: "CONVERSATION-CC-FG",
    operation: "Claude Code native foreground Bash",
    role: "user",
    source,
    testId: "agent-message-user",
  };
  // An event's frame: its source heading, then its body, and a compaction's names its kind.
  const eventFrame = (frameId: string, heading: string, body: string, eventKind?: string) => {
    const sent = frame(frameId, "");
    const parts = [`${heading}:`, body].map((part) => ({ text: part, type: "text" }));
    return {
      ...sent,
      message: { ...fields(sent.message), parts, ...(eventKind && { eventKind }) },
    };
  };
  const eventRow = (rowId: string, heading: string, body: string, olderWeb: boolean): Row =>
    olderWeb
      ? { ...row(rowId, ""), text: [`${heading}:`, body] }
      : {
          ...row(rowId, ""),
          event: { source: `${heading}:`, body, expanded: "true" },
          testId: "agent-message-event",
        };
  const compactionId = "e:b560788c-b772-4f38-849d-c131bd000894";
  const summary = `The person asked: ${words} The session ran the call and replied.`;
  const heading = "Claude Code compaction";
  const judged = (sent: Fields[], drawn: Row[], olderWeb: boolean) =>
    wordsOf(
      problems(
        assess(
          prompt,
          { row: { line: 67, type: "user", uuid: id.slice(2) }, body: [words] },
          drawn,
          {
            messages: new Map(sent.map((value) => [String(fields(value.message).id), value])),
            results: new Map(),
          },
          "shown",
          new Set(),
          false,
          webOf(olderWeb)
        ),
        "shown"
      )
    );
  for (const olderWeb of [false, true]) {
    const own = eventRow(id, source, words, olderWeb);
    // The compaction's opened summary quotes the prompt.
    const compacted = [
      eventFrame(id, source, words),
      eventFrame(compactionId, heading, summary, "compaction"),
    ];
    expect(
      judged(compacted, [own, eventRow(compactionId, heading, summary, olderWeb)], olderWeb)
    ).toEqual([]);
    // Another event of its words is the case drawn twice.
    const again = [eventFrame(id, source, words), eventFrame("e:another", source, words)];
    const twice = judged(again, [own, eventRow("e:another", source, words, olderWeb)], olderWeb);
    expect(twice).toContain("2 matching rendered rows, expected one");
    expect(twice).toContain("duplicate wire identities");
  }
});

/** The record that bound a pending Send to its stored message `to`, by a record of its own
 *  element, while the thread drew rows keyed `ids`, top to bottom. */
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

/** A Send watch's order of a Send pressed after the thread drew rows keyed `shown`, drawn last. */
function watchedOrder(shown: string[], turn: SendOrder["turn"]): SendOrder {
  const drawn = { record: 0, batch: 0, index: shown.length, rows: shown.length + 1 };
  return { records: 4, batches: 3, shown, drawn, turn };
}

// The first poll that found the Send bound: the same element, with the focus kept.
const polled: SendBinding = {
  sendId: "send:pressed",
  sameElement: true,
  index: 11,
  rows: 12,
  focusKept: true,
  held: true,
};
// Oh My Pi's case 3 as a live run drew it. Ten rows were drawn before the press, the earlier case's
// Aside and Send among them, which the session took at journal lines 19 and 27, and the Send was
// drawn last, at index 10 of 11. As the session took it, it wrote a context row
// (`envoy-answers-sent`, line 33) before the Send's own message (line 34). The view drew that row
// above the pending Send in a batch of its own, and the Send bound at index 11 of 12, the same
// element. The session's reply is line 38, and its next input line 50.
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
// Claude Code's case 3 where the Send's own turn came before the record that bound it: the held
// turn's reply (line 30) above it, its own message (line 32), then that message's hook context and
// its reply (lines 33 and 35) below it, and the next input the session took at line 40.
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
  // The Send's reply, written after the take and before the next input, below it.
  const reply = bindingRecord([...piShown, "e:omp:530a95f5", piSend, "a1796822133639"], piSend);
  expect(bindingProblems(polled, watchedOrder(piShown, reply), piTake, piLine)).toEqual([]);
  const own = bindingRecord(
    [...ccShown, "a:held-turn:1", ccSend, "e:send-context", "a:send-turn:0"],
    ccSend
  );
  expect(bindingProblems(polled, watchedOrder(ccShown, own), ccTake, ccLine)).toEqual([]);
  // A Send the session never took, drawn below every row it drew, as case 4's.
  const never: SendTake = { line: null, next: null, journalAtBinding: 40 };
  expect(bindingProblems(polled, watchedOrder(piShown, piBound), never, piLine)).toEqual([]);
});

test("A binding refuses a replaced Send, a later turn above it and an older row below it", () => {
  const order = watchedOrder(piShown, piBound);
  const replaced = "another element stood for the Send before it bound";
  // Another element under the Send's id bound in its place, or stood for it at the poll.
  const other = watchedOrder(piShown, { ...piBound, sameElement: false });
  expect(bindingProblems(polled, other, piTake, piLine)).toEqual([replaced]);
  expect(bindingProblems({ ...polled, sameElement: false }, order, piTake, piLine)).toEqual([
    replaced,
  ]);
  // A replacement drawn already bound leaves no record of the Send's own element binding it.
  const unbound = watchedOrder(piShown, null);
  expect(bindingProblems({ ...polled, sameElement: false }, unbound, piTake, piLine)).toEqual([
    replaced,
    "no record of the Send's own element bound it to its stored message",
  ]);
  // A row of a later turn, written after the session took the Send, above it.
  const later = bindingRecord([...piShown, "e:omp:530a95f5", "a1796822300000", piSend], piSend);
  expect(bindingProblems(polled, watchedOrder(piShown, later), piTake, piLine)).toEqual([
    "a1796822300000, written at line 52 after the Send's take, stood above it when it bound",
  ]);
  // Rows older than the Send below it: one written before its take, one drawn before its press.
  const older = bindingRecord([...piShown, piSend, "e:omp:530a95f5"], piSend);
  expect(bindingProblems(polled, watchedOrder(piShown, older), piTake, piLine)).toEqual([
    "e:omp:530a95f5, written at line 33 before the Send's take, stood below it when it bound",
  ]);
  const pressed = bindingRecord([...piShown.slice(1), piSend, firstShown], piSend);
  expect(bindingProblems(polled, watchedOrder(piShown, pressed), piTake, piLine)).toEqual([
    "e:omp:dispatch-first, drawn before the press, stood below the Send when it bound",
  ]);
  // A row of the turn after the Send's own, below it.
  const next = bindingRecord([...ccShown, "a:held-turn:1", ccSend, "a:next-turn:0"], ccSend);
  expect(bindingProblems(polled, watchedOrder(ccShown, next), ccTake, ccLine)).toEqual([
    "a:next-turn:0, written at line 42 in a later turn, stood below the Send when it bound",
  ]);
  // Any row below a Send the session never took.
  const never: SendTake = { line: null, next: null, journalAtBinding: 40 };
  const reply = bindingRecord([...piShown, piSend, "a1796822133639"], piSend);
  expect(bindingProblems(polled, watchedOrder(piShown, reply), never, piLine)).toEqual([
    "a1796822133639 stood below the Send, which the session never took, when it bound",
  ]);
  // A row whose key names no row of the session's journal, and the Send's own take drawn again.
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
  // Oh My Pi's case 1: the earlier Send, bound and waiting behind the steer, is drawn above the
  // Aside when the Aside binds; the session takes the Aside (line 19) before the Send (line 27).
  const shown = ["u1796822005956", "a1796822006126", "dispatch:case1-send"];
  const aside = "dispatch:case1-aside";
  const lines: Record<string, number> = { "dispatch:case1-send": 27, [aside]: 19 };
  const lineOf = (key: string) => lines[key];
  const waited: SendTake = { line: 19, next: 27, journalAtBinding: 12 };
  const turn = bindingRecord([...shown, aside], aside);
  expect(bindingProblems(polled, watchedOrder(shown, turn), waited, lineOf)).toEqual([]);
  const above =
    "dispatch:case1-send, a Send the session had not taken, stood above the Send when it bound";
  // The Aside taken by the time its binding was found, or the Send not drawn before its press.
  const taken: SendTake = { ...waited, journalAtBinding: 20 };
  expect(bindingProblems(polled, watchedOrder(shown, turn), taken, lineOf)).toEqual([above]);
  const late = watchedOrder(shown.slice(0, 2), turn);
  expect(bindingProblems(polled, late, waited, lineOf)).toEqual([above]);
  const below = bindingRecord([...shown.slice(0, 2), aside, "dispatch:case1-send"], aside);
  expect(bindingProblems(polled, watchedOrder(shown, below), waited, lineOf)).toEqual([
    "dispatch:case1-send, a Send the session had not taken, stood below the Send when it bound",
  ]);
  // A Send of this view whose stored message the page had not named waits as well.
  const unnamed = watchedOrder(["send:earlier"], bindingRecord(["send:earlier", aside], aside));
  expect(bindingProblems(polled, unnamed, waited, lineOf)).toEqual([]);
  expect(bindingProblems(polled, unnamed, taken, lineOf)).toEqual([
    "send:earlier, a Send the session had not taken, stood above the Send when it bound",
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
    webOf(olderWeb)
  );
}
// `main`'s plugins on its own web, the reference, and on the head's (c-old-clients step 1).
const onMain = { baseline: true, olderWeb: true };
const onHead = { baseline: true, olderWeb: false };
// A case's rows as both views draw them from the same sessions' frames.
const sameStyle = { restyled: false, modelWords: false, placed: true };
const otherWords = "drawn in other words than main's web draws";

test("Against main's drawing, a case is drawn once in main's style and words", () => {
  const prompt = "CONVERSATION-CC-FG: run the held Bash call, then reply.";
  // The bridge prompt as `main`'s plugin sends it: the person's row of the native words, under a
  // `u:` id for which this check names no person's id, so that expectation fails both.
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
  expect(wordsOf(problems(recorded, "wrong source"))).toContain(
    "expected the exact native text under the old user attribution"
  );
  const own = row("u:run-a", prompt);
  const judge = (drawn: Row[]) => {
    const observed = drawnFrom(bridge, [frame("u:run-a", prompt)], drawn, onHead);
    return wordsOf(referenceProblems(observed, recorded, sameStyle));
  };
  expect(judge([own])).toEqual([]);
  expect(judge([])).toContain("0 matching rendered rows, where main's web draws 1");
  expect(judge([own, own])).toContain("2 matching rendered rows, where main's web draws 1");
  // A row not the person's that neither decided change covers keeps main's words and style.
  expect(judge([row("u:run-a", prompt.slice(0, -7))])).toContain(otherWords);
  expect(judge([{ ...own, testId: "agent-message-other" }])).toContain(
    "drawn as agent-message-other, where main's web draws agent-message-user"
  );
  // A case main drew no row of must have none, and no frame where main's stack carried none.
  const none = drawnFrom(bridge, [], [], onMain);
  expect(referenceProblems(drawnFrom(bridge, [], [], onHead), none, sameStyle)).toEqual([]);
  const added = drawnFrom(bridge, [frame("u:run-a", prompt)], [own], onHead);
  expect(wordsOf(referenceProblems(added, none, sameStyle))).toEqual([
    "1 matching rendered rows, where main's web draws none",
    "a frame of this row crossed the transport, where main's stack carried none",
  ]);
});

test("On main, a picture is the person's row of its words and `[image]`, under its row's own id", () => {
  const words = "CONVERSATION-CLAUDE-IMAGE: reply with OK only.";
  const uuid = "1834d526-ce6f-4ff2-b63f-9d87eab08fc2";
  const body = `${words}\n[image]`;
  const picture: Check = {
    baseline: "wrong source",
    baselinePersonId: (row) => `u:${text(row.uuid)}`,
    eventBody: () => [body],
    id: (row) => `e:${text(row.uuid)}`,
    kind: "user picture",
    marker: words,
    operation: "Claude Code image input",
    role: "user",
    source:
      "sender not recorded: Claude Code, Legion, a person, another session, Dispatch, a notice or a program the session runs",
    testId: "agent-message-user",
  };
  const judged = (id: string, parts: string[]) => {
    const sent = frame(id, "");
    const message = {
      ...fields(sent.message),
      parts: parts.map((part) => ({ text: part, type: "text" })),
    };
    const observed = assess(
      picture,
      { row: { line: 184, type: "user", uuid }, body: [body] },
      [{ ...row(id, ""), text: parts }],
      { messages: new Map([[id, { ...sent, message }]]), results: new Map() },
      "wrong source",
      new Set(),
      true,
      webOf(true)
    );
    return wordsOf(problems(observed, "wrong source"));
  };
  const unattributed = "expected the exact native text under the old user attribution";
  expect(judged(`u:${uuid}`, [words, "[image]"])).toEqual([]);
  // The words without the picture are another row, and so is the same row under another id.
  expect(judged(`u:${uuid}`, [words])).toContain(unattributed);
  expect(judged(`u1794614355037:${uuid}`, [words, "[image]"])).toContain(unattributed);
});

test("A person's picture Send is the session's row under the Send's stored message, its words alone on a web that draws the picture and with `[image]` on one that does not, never beside Dispatch's own copy", () => {
  const words = "Reply CONVERSATION-CLAUDE-PICTURE-SEND-ACK. Do not call tools.";
  const body = `${words} ![conversation-picture.png](dispatch://agent/0f3c2f4e-5b0a-4d47-9a51-0c6a1c8e7d21/artifact/conversation-picture-png@v1)`;
  const uuid = "6a1f3e2b-8c4d-4e5f-9a0b-1c2d3e4f5a6b";
  const id = `u:${uuid}`;
  const stored = { id: "send-picture", body };
  const picture: Check = {
    baseline: "shown",
    dispatch: stored,
    kind: "user picture (Dispatch Send)",
    marker: "CONVERSATION-CLAUDE-PICTURE-SEND",
    operation: "Dispatch picture Send to Claude Code",
    role: "user",
    testId: "agent-message-user",
  };
  // The row Claude Code wrote of the Send: the stored body as its text, then the picture.
  const crossed = [body, "[image]"];
  const judged = (
    parts: string[],
    drawn: Row[],
    { tag = stored.id, check = picture, olderWeb = false } = {}
  ) => {
    const sent = frame(id, "", tag);
    const message = {
      ...fields(sent.message),
      parts: parts.map((part) => ({ text: part, type: "text" })),
    };
    const observed = assess(
      check,
      { row: { line: 120, type: "user", uuid }, body: crossed },
      drawn,
      { messages: new Map([[id, { ...sent, message }]]), results: new Map() },
      "shown",
      new Set(),
      false,
      webOf(olderWeb)
    );
    return wordsOf(problems(observed, "shown"));
  };
  const drawn = (text: string[], dispatchTurn: string | null = `dispatch:${stored.id}`): Row => ({
    ...row(id, ""),
    dispatchTurn,
    text,
  });
  const wrong = "wrong frame shape, source or rendered content";
  // The head's web draws the picture's line as the picture, which has no words, and the picture
  // again in the place of the `[image]` part the frame keeps for older viewers.
  expect(judged(crossed, [drawn([words])])).toEqual([]);
  expect(judged(crossed, [drawn([words, "[image]"])])).toContain(wrong);
  // An older web draws that part as words.
  expect(judged(crossed, [drawn([words, "[image]"])], { olderWeb: true })).toEqual([]);
  expect(judged(crossed, [drawn([words])], { olderWeb: true })).toContain(wrong);
  // A frame without the `[image]` the picture became, or without the line the row holds.
  expect(judged([body], [drawn([words])])).toContain(wrong);
  expect(judged([words, "[image]"], [drawn([words])])).toContain(wrong);
  // The picture's line drawn as words.
  expect(judged(crossed, [drawn([body])])).toContain(wrong);
  // Under another stored message's key, or from a frame tagged with another message.
  expect(judged(crossed, [drawn([words], "dispatch:send-other")])).toContain(wrong);
  expect(judged(crossed, [drawn([words])], { tag: "send-other" })).toContain(wrong);
  // The session's row drawn on its own beside Dispatch's own copy of the Send.
  const copy: Row = { ...row(`dispatch:${stored.id}`, ""), text: [words] };
  expect(judged(crossed, [copy, drawn([words], null)])).toContain(
    "2 matching rendered rows, expected one"
  );
  // On the head the row must draw the picture's bytes too: its words stand also where the picture
  // drew its failed state.
  const check = { ...picture, picture: true };
  const undrawn = "the row did not draw its picture's bytes";
  const withPictures = (pictures: boolean[]) => [{ ...drawn([words]), pictures }];
  expect(judged(crossed, withPictures([true]), { check })).toEqual([]);
  expect(judged(crossed, withPictures([false]), { check })).toEqual([undrawn]);
  expect(judged(crossed, withPictures([]), { check })).toEqual([undrawn]);
});

test("A person's picture is drawn as its words alone on a web that draws the picture in its `[image]` part's place, and with that part on one that does not", () => {
  const input = "CONVERSATION-PI-IMAGE: describe the picture, then reply OK.";
  const id = "u1797636081431";
  const picture: Check = {
    baseline: "shown",
    exactPart: "[image]",
    kind: "user picture",
    marker: input,
    operation: "Pi image input",
    picture: true,
    role: "user",
    testId: "agent-message-user",
  };
  // The publisher keeps the `[image]` part for older viewers beside the picture itself.
  const sent = frame(id, "");
  const message = {
    ...fields(sent.message),
    parts: [input, "[image]"].map((part) => ({ text: part, type: "text" })),
  };
  const judged = (text: string[], baseline: boolean, olderWeb: boolean) =>
    wordsOf(
      problems(
        inspect(
          picture,
          [{ ...sent, message }],
          [{ ...row(id, ""), text, pictures: [true] }],
          { line: 31, type: "message" },
          "shown",
          baseline,
          olderWeb
        ),
        "shown"
      )
    );
  // The head's plugins on the head's web.
  expect(judged([input], false, false)).toEqual([]);
  expect(judged([input, "[image]"], false, false)).toContain(wrongShape);
  // The head's plugins on main's web, and main's plugins, which send no picture, on either web.
  for (const [baseline, olderWeb] of [
    [false, true],
    [true, true],
    [true, false],
  ] as const) {
    expect(judged([input, "[image]"], baseline, olderWeb)).toEqual([]);
    expect(judged([input], baseline, olderWeb)).toContain(wrongShape);
  }
});

test("A picture Send's row in Claude Code's journal is a person's row whose text says the Send's words and that holds an image block", () => {
  const words = "Reply CONVERSATION-CLAUDE-PICTURE-SEND-ACK. Do not call tools.";
  const body = `${words} ![conversation-picture.png](dispatch://agent/0f3c2f4e-5b0a-4d47-9a51-0c6a1c8e7d21/artifact/conversation-picture-png@v1)`;
  const image = {
    source: { data: "iVBORw0KGgo", media_type: "image/png", type: "base64" },
    type: "image",
  };
  const written = (content: Fields[], role = "user"): TranscriptRow => ({
    line: 1,
    message: { content, role },
    type: role,
  });
  // The body as the person wrote it, and with its picture's line gone, the picture a block of
  // its own.
  expect(pictureSendRow(written([{ text: body, type: "text" }, image]), body)).toBe(true);
  expect(pictureSendRow(written([{ text: words, type: "text" }, image]), body)).toBe(true);
  // No picture crossed, other words, or the model's own row.
  expect(pictureSendRow(written([{ text: body, type: "text" }]), body)).toBe(false);
  expect(pictureSendRow(written([{ text: `${words} And this.`, type: "text" }, image]), body)).toBe(
    false
  );
  expect(pictureSendRow(written([{ text: body, type: "text" }, image], "assistant"), body)).toBe(
    false
  );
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
    return wordsOf(referenceProblems(observed, recorded, { ...sameStyle, restyled }));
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

test("A post-mode case's journal keeps as many display-only mode records as main's view kept, where it records them", () => {
  const drawn = { count: 0, index: -1, source: false, transport: false, wireKeys: [], rows: [] };
  const recorded = { beforeReload: drawn, afterReload: drawn, displayRecords: 3 };
  expect(displayRecordsWanted(true, undefined)).toBe(0);
  expect(displayRecordsWanted(false, undefined)).toBe(3);
  expect(displayRecordsWanted(true, recorded)).toBe(3);
  expect(displayRecordsWanted(true, { ...recorded, displayRecords: 0 })).toBe(0);
  // A reference without such a record leaves the baseline's own expectation.
  expect(displayRecordsWanted(true, { beforeReload: drawn, afterReload: drawn })).toBe(0);
  expect(displayRecordsWanted(true, "main's view recorded no such case")).toBe(0);
});

test("live-conversation.ts refuses --main-web without --baseline --plugins-from --web-dist and main's envoy-dispatch, or beside --older-dispatch, a focused step, a native profile or a Codex step, and --control of a baseline without --main-web, before its stack starts", () => {
  const directory = temporary();
  const revision = "main";
  const mainWeb = join(directory, "web-main");
  const headWeb = join(directory, "web-head");
  const run = (flags: string[], mainDispatch?: string) =>
    Bun.spawnSync(
      [process.execPath, join(import.meta.dir, "..", "live-conversation.ts"), ...flags],
      {
        env: {
          PATH: process.env.PATH ?? "",
          HOME: process.env.HOME ?? "",
          TMPDIR: directory,
          ...(mainDispatch !== undefined && { SESSION_DELIVERY_MAIN_DISPATCH_BIN: mainDispatch }),
        },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
  const refusal =
    "--main-web goes with --baseline --plugins-from --web-dist and SESSION_DELIVERY_MAIN_DISPATCH_BIN alone, the regular cases on the head's web beside main's";
  const regular = ["--baseline", "--plugins-from", revision, "--main-web", mainWeb];
  const both = [...regular, "--web-dist", headWeb];
  const dispatch = join(directory, "envoy-dispatch-main");
  for (const [flags, mainDispatch] of [
    [regular, dispatch],
    [both, undefined],
    [[...both, "--older-dispatch"], dispatch],
    [["--plugins-from", revision, "--main-web", mainWeb, "--web-dist", headWeb], dispatch],
    [["--baseline", "--main-web", mainWeb, "--web-dist", headWeb], dispatch],
    [[...both, "--copied-rows"], dispatch],
    [[...both, "--native-attachments", "normal"], dispatch],
    [[...both, "--codex-history"], dispatch],
  ] as const) {
    const refused = run([...flags], mainDispatch);
    expect(refused.exitCode).toBe(2);
    expect(refused.stderr.toString()).toContain(refusal);
    expect(refused.stdout.toString()).not.toContain("Conversation proof:");
  }
  const control = run([
    ...both.filter((flag) => flag !== "--main-web" && flag !== mainWeb),
    "--control",
    "old-clients-step1-drops-envoy-notice",
  ]);
  expect(control.exitCode).toBe(2);
  expect(control.stderr.toString()).toContain(
    "--control names a control of c-old-clients step 1, which runs with --main-web, or of step 2, which runs with --older-dispatch --web-dist and no --baseline, Codex step, focused step or native profile"
  );
  expect(control.stdout.toString()).not.toContain("Conversation proof:");
  expect(readdirSync(directory)).toEqual([]);
});

/** An older plugin's event frame: its source heading, then its body, each a part. */
function eventFrame(id: string, source: string, body: string): Fields {
  const sent = frame(id, body);
  return {
    ...sent,
    message: {
      ...fields(sent.message),
      parts: [
        { type: "text", text: `${source}:` },
        { type: "text", text: body },
      ],
    },
  };
}

/** That event drawn as an event row naming its source. */
function eventDrawn(id: string, source: string, body: string): Row {
  return {
    ...row(id, body),
    event: { source: `${source}:`, body, expanded: null },
    testId: "agent-message-event",
  };
}

/** The frames `sent` as one observation of `checkPhase` reads them. */
function capturedOf(sent: readonly Fields[]) {
  return {
    messages: new Map(sent.map((value) => [String(fields(value.message).id), value])),
    results: new Map<string, Fields>(),
  };
}

test("Against main's drawing, the rows main drew of a case's heading are drawn as main draws them, row by row", () => {
  const source = "Envoy notice";
  const card = "CONVERSATION-CTX-ENVOY-HIDDEN";
  const notice = "1 Envoy message above arrived with no turn to read it: read it and act on it.";
  // The old plugin's hidden card, which its baseline expects missing: that omission guard takes
  // every row of the card's heading, the runtime's own notice among them, in both views.
  const hidden: Check = {
    baseline: "missing",
    id: "e:omp:c",
    kind: "hidden Envoy card",
    operation: "Pi /conversation-context and @file input",
    role: "user",
    source,
    testId: "agent-message-user",
  };
  const sent = [eventFrame("e:omp:n", source, notice), eventFrame("e:omp:c", source, card)];
  const noticeRow = eventDrawn("e:omp:n", source, notice);
  const cardRow = eventDrawn("e:omp:c", source, card);
  const recorded = drawnFrom(hidden, sent, [noticeRow, cardRow], onMain);
  expect(recorded.count).toBe(2);
  const judge = (drawn: Row[], frames = sent, main = recorded) =>
    wordsOf(referenceProblems(drawnFrom(hidden, frames, drawn, onHead), main, sameStyle));
  expect(judge([noticeRow, cardRow])).toEqual([]);
  // Both views draw the same frames, so each row is drawn from the frame main's row of the same
  // order is: two rows of the heading swapped fail, and so does a row drawn in place of another of
  // the heading, though their places, styles and headings are main's and their words their own
  // frames'.
  expect(judge([cardRow, noticeRow])).toEqual([
    "row 1 of 2: drawn from e:omp:c, where main's web draws it from e:omp:n",
    "row 2 of 2: drawn from e:omp:n, where main's web draws it from e:omp:c",
  ]);
  expect(judge([cardRow, cardRow])).toEqual([
    "row 1 of 2: drawn from e:omp:c, where main's web draws it from e:omp:n",
  ]);
  // A head that drops one of main's rows, or draws one more of the heading, fails.
  expect(judge([cardRow])).toContain("1 matching rendered rows, where main's web draws 2");
  const another = eventFrame("e:omp:x", source, notice);
  expect(
    judge([noticeRow, cardRow, eventDrawn("e:omp:x", source, notice)], [...sent, another])
  ).toContain("3 matching rendered rows, where main's web draws 2");
  // Each row is paired with main's row of the same order, at its place and in its words.
  expect(judge([row("u:other", "an unrelated row"), noticeRow, cardRow])).toContain(
    "row 1 of 2: drawn at 1, where main's web draws it at 0"
  );
  // A Send above them, stored or still under the view's own key, moves no row's place.
  const stored = row("u:s1", "a stored Send", "send-a");
  const pending = row("send:local-1", "a Send Dispatch has not stored yet");
  expect(judge([stored, pending, noticeRow, cardRow])).toEqual([]);
  const reworded: Row = { ...cardRow, event: { ...cardRow.event, body: "CONVERSATION" } };
  expect(judge([noticeRow, reworded])).toContain(
    "row 2 of 2: drawn in other words than main's web draws"
  );
  const unheaded: Row = { ...cardRow, event: { ...cardRow.event, source: "Envoy:" } };
  expect(judge([noticeRow, unheaded])).toContain(
    "row 2 of 2: drawn under Envoy:, where main's web draws it under Envoy notice:"
  );
  // A frame identity beyond those main's stack carried fails, though no row draws it.
  expect(judge([noticeRow, cardRow], [...sent, another])).toEqual(["duplicate wire identities"]);
  const once = drawnFrom(hidden, [sent[1] as Fields], [cardRow], onMain);
  const twice = eventFrame("e:omp:c2", source, card);
  expect(judge([cardRow], [sent[1] as Fields, twice], once)).toEqual(["duplicate wire identities"]);
});

test("Against main's drawing, a compaction's row is its own case's alone, paired there by count and place but not by the words the model wrote", () => {
  const prompt =
    "Use Bash once with `printf CONVERSATION-CC-FG`, then reply. Do not run another tool.";
  const bridge = (id: string): Check => ({
    baseline: "wrong source",
    id,
    kind: "bridge RPC prompt",
    marker: prompt,
    operation: "Claude Code native foreground Bash",
    role: "user",
    source: "Legion",
    testId: "agent-message-user",
  });
  const compaction = (id: string): Check => ({
    baseline: "missing",
    id,
    kind: "compaction",
    operation: "Claude Code local /compact",
    role: "user",
    source: "Claude Code compaction",
    testId: "agent-message-user",
  });
  const heading = "Claude Code compaction";
  // main's row of the summary, which this test reads without main's own compactions, shortens the
  // prompt; the head's quotes it whole.
  const shortened = "The person asked for one foreground Bash call and a reply.";
  const quoted = `The person asked: "${prompt}"`;
  const promptFrame = eventFrame("e:p", "Legion", prompt);
  const promptRow = eventDrawn("e:p", "Legion", prompt);
  const mainFrames = [promptFrame, eventFrame("e:boundary", heading, shortened)];
  const mainRows = [promptRow, eventDrawn("e:boundary", heading, shortened)];
  const mainCompaction = drawnFrom(compaction("e:boundary"), mainFrames, mainRows, onMain);
  const mainBridge = drawnFrom(bridge("e:p"), mainFrames, mainRows, onMain);
  const whole = (drawn: Result) => ({ beforeReload: drawn, afterReload: drawn });
  // The compaction is named from main's own row of the compaction's case, by the id this run's
  // journal gives that case's row.
  const compactions = mainCompactions(
    ["e:boundary", "e:p"],
    [whole(mainCompaction), whole(mainBridge)]
  );
  expect([...compactions]).toEqual(["e:boundary"]);
  // A compaction main drew as a second row of another case names no case's own row a compaction.
  const quotedOnMain = drawnFrom(
    bridge("e:p"),
    [promptFrame, eventFrame("e:boundary", heading, quoted)],
    [promptRow, eventDrawn("e:boundary", heading, quoted)],
    onMain
  );
  expect(quotedOnMain.count).toBe(2);
  expect([...mainCompactions(["e:p"], [whole(quotedOnMain)])]).toEqual([]);

  const headCompaction = eventDrawn("e:boundary", heading, quoted);
  const judged = (check: Check, drawn: Row[], sent: Fields[], recorded: Result) =>
    wordsOf(
      referenceProblems(
        assess(
          check,
          { row: { line: 65, type: "custom_message" } },
          drawn,
          capturedOf(sent),
          check.baseline,
          new Set(),
          true,
          webOf(false),
          compactions
        ),
        recorded,
        sameStyle
      )
    );
  const headFrames = [promptFrame, eventFrame("e:boundary", heading, quoted)];
  const headRows = [promptRow, headCompaction];
  // The head's compaction quotes the prompt whole, and still no row of the prompt's case.
  expect(judged(bridge("e:p"), headRows, headFrames, mainBridge)).toEqual([]);
  // Another row that quotes the prompt, under an identity of its own, counts there.
  const copy = "e:copy";
  expect(
    judged(
      bridge("e:p"),
      [...headRows, eventDrawn(copy, "Claude Code command output", prompt)],
      [...headFrames, eventFrame(copy, "Claude Code command output", prompt)],
      mainBridge
    )
  ).toContain("2 matching rendered rows, where main's web draws 1");
  // In its own case, the compaction's row is paired by its place, its style and its heading, and
  // its summary is not compared.
  const otherwise: Row = {
    ...headCompaction,
    event: { ...headCompaction.event, body: "A summary that holds none of its frame's words." },
  };
  expect(
    judged(compaction("e:boundary"), [promptRow, otherwise], headFrames, mainCompaction)
  ).toEqual([]);
  expect(judged(compaction("e:boundary"), [promptRow], [promptFrame], mainCompaction)).toContain(
    "0 matching rendered rows, where main's web draws 1"
  );
  expect(
    judged(compaction("e:boundary"), [headCompaction, promptRow], headFrames, mainCompaction)
  ).toContain("drawn at 0, where main's web draws it at 1");
  // A head row that only starts with the compaction's heading is compared on its words.
  const prefixed: Row = {
    ...promptRow,
    event: { ...promptRow.event, body: `${heading}: ${prompt}` },
  };
  expect(judged(bridge("e:p"), [prefixed, headCompaction], headFrames, mainBridge)).toContain(
    otherWords
  );
});

/**
 * A reference of `main`'s drawing of `cases`, each read as `main`'s own web read it from `drawn`,
 * live from the frames `live` and after the reload from `replayed`, each case's record holding
 * `recorded` beside, and every row of the page as `drawn` draws it.
 */
function referenceOf(
  phase: string,
  cases: readonly Check[],
  journal: TranscriptRow[],
  drawn: Row[],
  live: readonly Fields[],
  replayed: readonly Fields[],
  recorded: Fields = {}
): MainReference {
  const observed = (sent: readonly Fields[]) =>
    cases.map((check) =>
      assess(
        check,
        { row: check.select?.(journal) },
        drawn,
        capturedOf(sent),
        check.baseline,
        new Set(),
        true,
        webOf(true)
      )
    );
  const [before, after] = [observed(live), observed(replayed)];
  const reports = [
    ...cases.map((check, index) => ({
      afterReload: after[index],
      baseline: check.baseline,
      beforeReload: before[index],
      failures: [],
      kind: check.kind,
      operation: check.operation,
      phase,
      witness: { kind: "journal", line: index + 1, type: "attachment" },
      ...recorded,
    })),
    {
      baseline: "shown",
      failures: [],
      kind: PAGE_ROWS,
      operation: "inspect rendered thread",
      page: {
        beforeReload: pageRecord(drawn, capturedOf(live).messages),
        afterReload: pageRecord(drawn, capturedOf(replayed).messages),
      },
      phase,
    },
  ];
  return new MainReference(JSON.parse(JSON.stringify(reports)));
}

/** A page that draws `drawn` from `live`'s frames and, after its reload, from `replayed`'s. */
function drawnTwice(drawn: Row[], live: readonly Fields[], replayed: readonly Fields[]) {
  return snapshotView([
    {
      opening: {
        rows: drawn,
        frames: live.map((sent) => ({ frame: sent, mode: "frame" as const })),
      },
    },
    {
      opening: {
        rows: drawn,
        frames: replayed.map((sent) => ({ frame: sent, mode: "replay" as const })),
      },
    },
  ]);
}

/**
 * `drawnTwice` on a real `ConversationPage`, whose reload navigates its browser page, as the
 * browser's does, before the new document's replay of `replayed`'s frames arrives: the page's own
 * navigation handler and capture are the driver's.
 */
function navigatingView(drawn: Row[], live: readonly Fields[], replayed: readonly Fields[]) {
  const events = new EventEmitter();
  const mainFrame = {};
  const page = Object.assign(events, { mainFrame: () => mainFrame });
  const view = new ConversationPage(
    page as unknown as Page,
    "http://127.0.0.1:1",
    new AbortController().signal
  );
  view.frames.push(...live.map((frame) => ({ frame, mode: "frame" as const })));
  view.rows = async () => drawn;
  view.reload = async () => {
    events.emit("framenavigated", mainFrame);
    view.frames.push(...replayed.map((frame) => ({ frame, mode: "replay" as const })));
  };
  return view;
}

/** An event case of a Claude Code row, by its line, which its baseline expects missing. */
function claudeEvent(kind: string, source: string, line: number): Check {
  return {
    baseline: "missing",
    id: (taken) => `e:${text(taken.uuid)}`,
    kind,
    operation: "Claude Code startup prompt",
    role: "user",
    select: (rows) => rows.find((taken) => taken.line === line),
    source,
    testId: "agent-message-user",
  };
}

test("Against main's drawing, a case stands where main's rows stand and keeps across the reload what main's rows kept, out of journal order as main drew them", async () => {
  const file = join(temporary(), "claude.jsonl");
  writeFileSync(
    file,
    `${["a1", "h1", "h2"].map((uuid) => JSON.stringify({ type: "attachment", uuid })).join("\n")}\n`
  );
  const journal = new Journal(file);
  const date = "Claude Code date context";
  const tools = "Claude Code tool list change";
  const cases = [
    claudeEvent("model-facing attachment (date)", date, 1),
    claudeEvent("model-facing attachment (tool list)", tools, 3),
  ];
  const dated = eventFrame("e:a1", date, "Today's date is 2026-12-20.");
  const listed = (uuid: string) => eventFrame(`e:${uuid}`, tools, `Tools of ${uuid}`);
  // main drew both tool lists above the date, and live the first list came from the opening
  // replay, with no frame of its own.
  const drawn = [
    eventDrawn("e:h1", tools, "Tools of h1"),
    eventDrawn("e:h2", tools, "Tools of h2"),
    eventDrawn("e:a1", date, "Today's date is 2026-12-20."),
  ];
  const live = [dated, listed("h2")];
  const replayed = [dated, listed("h1"), listed("h2")];
  const phase = "Claude Code, Load earlier turns";
  const reports = await checkPhase({
    baseline: true,
    cases,
    journal,
    mode: "frame",
    phase,
    reference: referenceOf(phase, cases, await journal.read(), drawn, live, replayed),
    scope: (rows) => rows,
    view: drawnTwice(drawn, live, replayed),
  });
  expect(reports.map(({ kind, failures }) => [kind, failures])).toEqual([
    ...cases.map(({ kind }) => [kind, []]),
    [PAGE_ROWS, []],
  ]);
}, 30_000);

test("Against main's drawing, a slash command's output that main draws is no excluded fixture data", async () => {
  const file = join(temporary(), "claude.jsonl");
  const content = "<local-command-stdout>Compacted </local-command-stdout>";
  writeFileSync(
    file,
    `${JSON.stringify({ type: "user", uuid: "c1", message: { role: "user", content } })}\n`
  );
  const journal = new Journal(file);
  const output = claudeEvent("slash command output (/compact)", "Claude Code command output", 1);
  // main's plugin publishes the output's words without its tags, as the head's does.
  const sent = [eventFrame("e:c1", "Claude Code command output", "Compacted")];
  const drawn = [eventDrawn("e:c1", "Claude Code command output", "Compacted")];
  const phase = "Claude Code compaction";
  const reports = await checkPhase({
    baseline: true,
    cases: [output],
    journal,
    mode: "frame",
    phase,
    reference: referenceOf(phase, [output], await journal.read(), drawn, sent, sent),
    scope: (rows) => rows,
    view: drawnTwice(drawn, sent, sent),
  });
  expect(reports.map(({ kind, failures }) => [kind, failures])).toEqual([
    [output.kind, []],
    [PAGE_ROWS, []],
  ]);
}, 30_000);

test("Against main's drawing, a Send stands at its journal place, as at the head, wherever main drew it, and is held to that place against each case's own row", async () => {
  const body = "CONVERSATION-CLAUDE-DISPATCH: reply with OK only.";
  const file = join(temporary(), "claude.jsonl");
  writeFileSync(
    file,
    `${[
      JSON.stringify({ type: "attachment", uuid: "a1" }),
      JSON.stringify({ type: "attachment", uuid: "y1" }),
      JSON.stringify({ type: "user", uuid: "s1", message: { role: "user", content: body } }),
      JSON.stringify({ type: "attachment", uuid: "x1" }),
    ].join("\n")}\n`
  );
  const date = "Claude Code date context";
  const tools = "Claude Code tool list change";
  const send: Check = {
    baseline: "wrong order",
    dispatch: { id: "send-a", body },
    id: (taken) => `u:${text(taken.uuid)}`,
    kind: "Dispatch Send",
    operation: "Dispatch Send to Claude Code",
    role: "user",
    select: (rows) => rows.find((taken) => taken.line === 3),
    testId: "agent-message-user",
  };
  // The later tool list's case also takes the earlier list, which shares its heading and stands
  // above the Send: its own row stands below it.
  const cases = [
    claudeEvent("model-facing attachment (date)", date, 1),
    send,
    claudeEvent("model-facing attachment (tool list)", tools, 4),
  ];
  const sent = [
    eventFrame("e:a1", date, "Today's date is 2026-12-20."),
    eventFrame("e:y1", tools, "Tools at the start"),
    frame("u:s1", body, "send-a"),
    eventFrame("e:x1", tools, "Tools after the Send"),
  ];
  const dated = eventDrawn("e:a1", date, "Today's date is 2026-12-20.");
  const first = eventDrawn("e:y1", tools, "Tools at the start");
  const sendRow = row("u:s1", body, "send-a");
  const later = eventDrawn("e:x1", tools, "Tools after the Send");
  const phase = "Claude Code native inputs";
  // main's older web drew the Send above the rows the session wrote before it.
  const judged = async (drawn: Row[]) => {
    const journal = new Journal(file);
    const rows = await journal.read();
    const reports = await checkPhase({
      baseline: true,
      cases,
      journal,
      mode: "frame",
      phase,
      reference: referenceOf(phase, cases, rows, [sendRow, dated, first, later], sent, sent),
      scope: (taken) => taken,
      view: drawnTwice(drawn, sent, sent),
    });
    return reports.map(({ kind, failures }) => [kind, failures]);
  };
  const [journalPlace, mainPlace] = await Promise.all([
    judged([dated, first, sendRow, later]),
    judged([sendRow, dated, first, later]),
  ]);
  expect(journalPlace).toEqual([...cases.map(({ kind }) => [kind, []]), [PAGE_ROWS, []]]);
  expect(mainPlace).toEqual([
    [cases[0]?.kind, []],
    [
      send.kind,
      [
        "before reload: transcript order reversed against model-facing attachment (date)",
        "after reload: transcript order reversed against model-facing attachment (date)",
      ],
    ],
    [cases[2]?.kind, []],
    [PAGE_ROWS, []],
  ]);
}, 30_000);

test("Against main's drawing, a post-mode case's journal keeps as many display-only mode records as main's run kept", async () => {
  const file = join(temporary(), "claude.jsonl");
  writeFileSync(file, `${JSON.stringify({ type: "attachment", uuid: "a1" })}\n`);
  const journal = new Journal(file);
  const date = "Claude Code date context";
  const witness = {
    kind: "post-mode context hook" as const,
    session: "pi-session",
    turn: "turn-1",
    turnTimestamp: 1797730528640,
    promptDigest: "prompt-digest",
    requests: [],
    displayRecordIds: ["vibe-1", "vibe-2", "prewalk-1"],
    modelJournalEntries: 0,
  };
  const postMode: Check = {
    ...claudeEvent("post-mode user input", date, 1),
    hook: async () => witness,
  };
  const sent = [eventFrame("e:a1", date, "Today's date is 2026-12-20.")];
  const drawn = [eventDrawn("e:a1", date, "Today's date is 2026-12-20.")];
  const phase = "Oh My Pi native Prewalk and Vibe";
  const reports = await checkPhase({
    baseline: true,
    cases: [postMode],
    journal,
    mode: "frame",
    phase,
    reference: referenceOf(phase, [postMode], await journal.read(), drawn, sent, sent, {
      hook: witness,
    }),
    scope: (rows) => rows,
    view: drawnTwice(drawn, sent, sent),
  });
  expect(reports.map(({ kind, failures }) => [kind, failures])).toEqual([
    [postMode.kind, []],
    [PAGE_ROWS, []],
  ]);
}, 30_000);

test("Against main's drawing, each pair whose words are not compared is listed with each view's frame id and drawn words, and a compared pair is not", () => {
  const source = "Envoy Dispatch answers context";
  const answers = (id: string): Check => ({
    baseline: "missing",
    id,
    kind: "Dispatch answers context",
    operation: "Dispatch ask and answer",
    role: "user",
    source,
    testId: "agent-message-user",
  });
  const id = "e:omp:d";
  // The frame of the answers as each view read it, whose words changed between the two reads.
  const frameOf = (run: string) => eventFrame(id, source, `Q: Which run?\nA: run ${run}`);
  // Each web draws the answers otherwise than its frame holds them.
  const reworded = (run: string, on: typeof onMain) =>
    drawnFrom(answers(id), [frameOf(run)], [eventDrawn(id, source, `Which run? run ${run}`)], on);
  const main = reworded("a", onMain);
  const head = reworded("b", onHead);
  expect(referenceProblems(head, main, sameStyle)).toEqual([]);
  const plain = { restyled: false, modelWords: false };
  expect(unjudgedWords("live", head, main, plain)).toEqual([
    {
      when: "live",
      row: 1,
      of: 1,
      main: { frame: id, words: `${source}: Which run? run a` },
      head: { frame: id, words: `${source}: Which run? run b` },
    },
  ]);
  // Frames of the same words compare the drawn words, and a row of main's that held its own
  // frame's words holds the head's row to its own.
  const sameFrame = drawnFrom(
    answers(id),
    [frameOf("a")],
    [eventDrawn(id, source, "Which run? run a")],
    onHead
  );
  expect(unjudgedWords("live", sameFrame, main, plain)).toEqual([]);
  const held = (run: string, on: typeof onMain) =>
    drawnFrom(
      answers(id),
      [frameOf(run)],
      [eventDrawn(id, source, `Q: Which run?\nA: run ${run}`)],
      on
    );
  expect(unjudgedWords("live", held("b", onHead), held("a", onMain), plain)).toEqual([]);
  // A head row that holds its frame's words where main's did not is drawn in other words, as is
  // one that does not where main's did, and both pairs are compared.
  expect(wordsOf(referenceProblems(held("b", onHead), main, sameStyle))).toContain(otherWords);
  expect(wordsOf(referenceProblems(head, held("a", onMain), sameStyle))).toContain(otherWords);
  expect(unjudgedWords("live", held("b", onHead), main, plain)).toEqual([]);
  // A pair whose frame the observation does not hold is compared nowhere in it.
  const unframed = drawnFrom(answers(id), [], [eventDrawn(id, source, "Which run? run b")], onHead);
  expect(unjudgedWords("live", unframed, main, plain)).toEqual([
    {
      when: "live",
      row: 1,
      of: 1,
      main: { frame: id, words: `${source}: Which run? run a` },
      head: { words: `${source}: Which run? run b` },
    },
  ]);
  // A model's words whose frames differ are compared nowhere but by the case's own check.
  expect(
    unjudgedWords("live", held("b", onHead), held("a", onMain), { ...plain, modelWords: true })
  ).toEqual([
    {
      when: "live",
      row: 1,
      of: 1,
      main: { frame: id, words: `${source}: Q: Which run? A: run a` },
      head: { frame: id, words: `${source}: Q: Which run? A: run b` },
    },
  ]);
  // A row the head's web restyles on purpose is judged by its own event check.
  expect(unjudgedWords("live", head, main, { ...plain, restyled: true })).toEqual([]);
  // A row keeps 600 characters of its drawn words, the cut marked.
  const long = "x".repeat(700);
  const longRow = drawnFrom(
    answers("e:omp:d-b"),
    [eventFrame("e:omp:d-b", source, long)],
    [eventDrawn("e:omp:d-b", source, long)],
    onHead
  );
  const said = `${source}: ${long}`;
  expect(longRow.rows[0]?.drawnWords).toBe(
    `${said.slice(0, 600)}… [${said.length - 600} more characters]`
  );
});

test("Against main's drawing, a row keeps across the reload what main's row kept there, and only what main's web changed may change", () => {
  const source = "Envoy Dispatch answers context";
  const id = (run: string) => `e:omp:d-${run}`;
  const sentOf = (run: string) => eventFrame(id(run), source, `Q: Which run?\nA: run ${run}`);
  const observed = (run: string, drawn: Row[], on: typeof onMain, sent = [sentOf(run)]) =>
    drawnFrom(
      {
        baseline: "missing",
        id: id(run),
        kind: "Dispatch answers context",
        operation: "Dispatch ask and answer",
        role: "user",
        source,
        testId: "agent-message-user",
      },
      sent,
      drawn,
      on
    );
  const whole = "Q: Which run?\nA: run";
  const drawnAs = (run: string, words: string) => eventDrawn(id(run), source, words);
  const kept = {
    beforeReload: observed("a", [drawnAs("a", whole)], onMain),
    afterReload: observed("a", [drawnAs("a", whole)], onMain),
  };
  const live = observed("b", [drawnAs("b", whole)], onHead);
  const changed = (drawn: Row[], sent?: Fields[]) =>
    reloadChanges(live, observed("b", drawn, onHead, sent), kept);
  expect(changed([drawnAs("b", whole)])).toEqual([]);
  // An old plugin's row drawn whole live and only in part after the reload.
  expect(changed([drawnAs("b", "A: run")])).toEqual([
    "reload changed its drawn words, which main's web kept across its reload",
  ]);
  expect(changed([row("u:other", "an unrelated row"), drawnAs("b", whole)])).toEqual([
    "reload changed its place, which main's web kept across its reload",
  ]);
  expect(changed([{ ...drawnAs("b", whole), testId: "agent-message-user" }])).toContain(
    "reload changed its style, which main's web kept across its reload"
  );
  const unheaded = drawnAs("b", whole);
  expect(changed([{ ...unheaded, event: { ...unheaded.event, source: "Envoy:" } }])).toContain(
    "reload changed its source heading, which main's web kept across its reload"
  );
  // One more row after the reload than live, where main's count stayed the same.
  const another = eventFrame("e:omp:x-b", source, "Q: Which run?\nA: another run");
  expect(
    changed(
      [drawnAs("b", whole), eventDrawn("e:omp:x-b", source, "Q: Which run?\nA: another run")],
      [sentOf("b"), another]
    )
  ).toEqual(["reload changed its rows from 1 to 2, where main's web kept 1"]);
  // What main's own web changed across its reload may change.
  const redrawn = {
    beforeReload: kept.beforeReload,
    afterReload: observed(
      "a",
      [row("u:other", "an unrelated row"), drawnAs("a", "A: run")],
      onMain
    ),
  };
  expect(
    reloadChanges(
      live,
      observed("b", [row("u:other", "an unrelated row"), drawnAs("b", "A: run")], onHead),
      redrawn
    )
  ).toEqual([]);
});

test("Against main's drawing, every row of the page is paired with main's row of the same order, taken by a case or not, and an extra or missing row fails", async () => {
  const file = join(temporary(), "claude.jsonl");
  writeFileSync(file, `${JSON.stringify({ type: "attachment", uuid: "a1" })}\n`);
  const date = "Claude Code date context";
  const dated = claudeEvent("model-facing attachment (date)", date, 1);
  const sent = [eventFrame("e:a1", date, "Today's date is 2026-12-20.")];
  const reply = (id: string) => ({
    ...row(id, "OK"),
    model: "model-a",
    testId: "agent-message-assistant",
  });
  // main drew the case's row and two replies no case takes.
  const drawn = [eventDrawn("e:a1", date, "Today's date is 2026-12-20."), reply("r1"), reply("r2")];
  const phase = "Claude Code native inputs";
  const judged = async (rows: Row[]) => {
    const journal = new Journal(file);
    const reports = await checkPhase({
      baseline: true,
      cases: [dated],
      journal,
      mode: "frame",
      phase,
      reference: referenceOf(phase, [dated], await journal.read(), drawn, sent, sent),
      scope: (taken) => taken,
      view: drawnTwice(rows, sent, sent),
    });
    return reports.find(({ kind }) => kind === PAGE_ROWS)?.failures;
  };
  const [same, between, lost, below, send] = await Promise.all([
    judged(drawn),
    judged([...drawn.slice(0, 2), eventDrawn("e:x1", "Legion", "an extra row"), reply("r2")]),
    judged(drawn.slice(0, 2)),
    judged([...drawn, reply("r3")]),
    judged([...drawn, row("send:local-1", "a Send Dispatch has not stored yet")]),
  ]);
  expect(same).toEqual([]);
  const both = (...failures: string[]) => [
    ...failures.map((failure) => `live: ${failure}`),
    ...failures.map((failure) => `reload replay: ${failure}`),
  ];
  expect(between).toEqual(
    both(
      'row 3 of the page, e:x1 "Legion: an extra row", is drawn as agent-message-event under Legion:, where main\'s web draws agent-message-assistant and from another frame than main\'s, beside main\'s r2 "OK"',
      'row 4 of the page, r2 "OK", is drawn where main\'s web draws none'
    )
  );
  expect(lost).toEqual(both('row 3 of the page is not drawn, where main\'s web draws r2 "OK"'));
  expect(below).toEqual(both('row 4 of the page, r3 "OK", is drawn where main\'s web draws none'));
  expect(send).toEqual(
    both(
      'Send row 1 of the page, send:local-1 "a Send Dispatch has not stored yet", is drawn where main\'s web draws none'
    )
  );
  // A baseline run that neither records main's drawing nor reads one adds no report of its page,
  // whatever its cases' own expectations make of them, so no other run's reports or counts move;
  // the run that records main's drawing adds it, failing nothing.
  const unreferenced = async (recordsReference: boolean) => {
    const journal = new Journal(file);
    const view = drawnTwice(drawn, sent, sent);
    view.recordsReference = recordsReference;
    const reports = await checkPhase({
      baseline: true,
      cases: [dated],
      journal,
      mode: "frame",
      phase,
      scope: (taken) => taken,
      view,
    });
    return reports.map(({ kind, failures }) => [kind, failures]);
  };
  const [unrecorded, recording] = await Promise.all([unreferenced(false), unreferenced(true)]);
  const pageReports = (reports: unknown[][]) => reports.filter(([kind]) => kind === PAGE_ROWS);
  expect(pageReports(unrecorded)).toEqual([]);
  expect(pageReports(recording)).toEqual([[PAGE_ROWS, []]]);
}, 90_000);

test("Against main's drawing, an observation waits for the head's page to draw main's rows, so a row drawn late fails nothing", async () => {
  const file = join(temporary(), "claude.jsonl");
  writeFileSync(file, `${JSON.stringify({ type: "attachment", uuid: "a1" })}\n`);
  const date = "Claude Code date context";
  // A case drawn as expected settles on two equal reads, with no window for an absence.
  const dated: Check = {
    ...claudeEvent("model-facing attachment (date)", date, 1),
    baseline: "shown",
  };
  const sent = [eventFrame("e:a1", date, "Today's date is 2026-12-20.")];
  const reply = (id: string) => ({
    ...row(id, "OK"),
    model: "model-a",
    testId: "agent-message-assistant",
  });
  const drawn = [eventDrawn("e:a1", date, "Today's date is 2026-12-20."), reply("r1"), reply("r2")];
  const phase = "Claude Code native inputs";
  const journal = new Journal(file);
  const view = drawnTwice(drawn, sent, sent);
  // The head's web draws the second reply from its third read of the page on, after the case's
  // row has stood still for two reads.
  let reads = 0;
  view.rows = async () => (reads++ < 2 ? drawn.slice(0, 2) : drawn);
  const reports = await checkPhase({
    baseline: true,
    cases: [dated],
    journal,
    mode: "frame",
    phase,
    reference: referenceOf(phase, [dated], await journal.read(), drawn, sent, sent),
    scope: (taken) => taken,
    view,
  });
  expect(reports.map(({ kind, failures }) => [kind, failures])).toEqual([
    [dated.kind, []],
    [PAGE_ROWS, []],
  ]);
}, 30_000);

test("Against main's drawing, a row of the page no case takes keeps main's words, so a reworded row fails", async () => {
  const file = join(temporary(), "claude.jsonl");
  writeFileSync(file, `${JSON.stringify({ type: "attachment", uuid: "a1" })}\n`);
  const date = "Claude Code date context";
  const dated = claudeEvent("model-facing attachment (date)", date, 1);
  const notice = "Legion workspace notice";
  const sent = [
    eventFrame("e:a1", date, "Today's date is 2026-12-20."),
    eventFrame("e:n1", notice, "The first notice."),
    eventFrame("e:n2", notice, "The second notice."),
  ];
  const dateRow = eventDrawn("e:a1", date, "Today's date is 2026-12-20.");
  const first = eventDrawn("e:n1", notice, "The first notice.");
  const second = eventDrawn("e:n2", notice, "The second notice.");
  const drawn = [dateRow, first, second];
  const phase = "Claude Code native inputs";
  const judged = async (rows: Row[]) => {
    const journal = new Journal(file);
    const reports = await checkPhase({
      baseline: true,
      cases: [dated],
      journal,
      mode: "frame",
      phase,
      reference: referenceOf(phase, [dated], await journal.read(), drawn, sent, sent),
      scope: (taken) => taken,
      view: drawnTwice(rows, sent, sent),
    });
    return reports.find(({ kind }) => kind === PAGE_ROWS)?.failures;
  };
  const [same, reworded] = await Promise.all([
    judged(drawn),
    judged([dateRow, eventDrawn("e:n1", notice, "The first notice, reworded."), second]),
  ]);
  const line = `row 2 of the page, e:n1 "${notice}: The first notice, reworded.", is drawn in other words than main's web draws, beside main's e:n1 "${notice}: The first notice."`;
  expect(same).toEqual([]);
  expect(reworded).toEqual([`live: ${line}`, `reload replay: ${line}`]);
}, 90_000);

test("Beside main's view, each row of the page is drawn from the frame main's row of the same order is, so a row drawn in another's place, or two rows of one time swapped, fail", async () => {
  const file = join(temporary(), "claude.jsonl");
  writeFileSync(file, `${JSON.stringify({ type: "attachment", uuid: "a1" })}\n`);
  const date = "Claude Code date context";
  const dated = claudeEvent("model-facing attachment (date)", date, 1);
  const notice = "Legion workspace notice";
  // Both notices written in one millisecond, whose order the stream breaks by its own tie.
  const writtenAt = (sent: Fields): Fields => ({
    ...sent,
    message: { ...fields(sent.message), at: 1794614356000 },
  });
  const sent = [
    eventFrame("e:a1", date, "Today's date is 2026-12-20."),
    writtenAt(eventFrame("e:n1", notice, "The first notice.")),
    writtenAt(eventFrame("e:n2", notice, "The second notice.")),
  ];
  const dateRow = eventDrawn("e:a1", date, "Today's date is 2026-12-20.");
  const first = eventDrawn("e:n1", notice, "The first notice.");
  const second = eventDrawn("e:n2", notice, "The second notice.");
  const drawn = [dateRow, first, second];
  const judged = async (head: Row[]) => {
    const view = drawnTwice(head, sent, sent);
    const main = drawnTwice(drawn, sent, sent);
    main.olderDispatch = true;
    main.recordsReference = true;
    view.beside = main;
    const reports = await checkPhase({
      baseline: true,
      cases: [dated],
      journal: new Journal(file),
      mode: "frame",
      phase: "Claude Code native inputs",
      scope: (taken) => taken,
      view,
    });
    return reports.find(({ kind }) => kind === PAGE_ROWS)?.failures;
  };
  const [same, doubled, swapped] = await Promise.all([
    judged(drawn),
    judged([dateRow, second, second]),
    judged([dateRow, second, first]),
  ]);
  const named = ({ id, event }: Row) => `${id} "${notice}: ${event.body}"`;
  const other = (at: number, head: Row, theirs: Row) =>
    `row ${at} of the page, ${named(head)}, is drawn from another frame than main's, beside main's ${named(theirs)}`;
  const both = (...failures: string[]) => [
    ...failures.map((failure) => `live: ${failure}`),
    ...failures.map((failure) => `reload replay: ${failure}`),
  ];
  expect(same).toEqual([]);
  expect(doubled).toEqual(both(other(2, second, first)));
  expect(swapped).toEqual(both(other(2, second, first), other(3, first, second)));
}, 90_000);

test("Beside main's view, a reply of an earlier phase, whose frame the live capture no longer holds, is paired by the frame id its row is drawn under, so a head that moves an untaken reply above it fails", async () => {
  const file = join(temporary(), "claude.jsonl");
  writeFileSync(file, `${JSON.stringify({ type: "attachment", uuid: "a1" })}\n`);
  const date = "Claude Code date context";
  const dated = claudeEvent("model-facing attachment (date)", date, 1);
  const said = (id: string): Fields => {
    const sent = frame(id, `The session's reply ${id}.`);
    return { ...sent, message: { ...fields(sent.message), role: "assistant" } };
  };
  const dateFrame = eventFrame("e:a1", date, "Today's date is 2026-12-20.");
  const dateRow = eventDrawn("e:a1", date, "Today's date is 2026-12-20.");
  // An earlier phase drew a:r1 and a:r2, whose frames the capture dropped at that phase's end;
  // this phase's reply a:q, which no case takes, is the live capture's one reply.
  const [r1, r2, q] = ["a:r1", "a:r2", "a:q"].map(reply);
  const drawn = [dateRow, r1, r2, q];
  const live = [dateFrame, said("a:q")];
  const replayed = [dateFrame, said("a:r1"), said("a:r2"), said("a:q")];
  const judged = async (headLive: Row[]) => {
    const view = snapshotView([
      { opening: { rows: headLive, frames: live.map((frame) => ({ frame, mode: "frame" })) } },
      { opening: { rows: drawn, frames: replayed.map((frame) => ({ frame, mode: "replay" })) } },
    ]);
    const main = drawnTwice(drawn, live, replayed);
    main.olderDispatch = true;
    main.recordsReference = true;
    view.beside = main;
    const reports = await checkPhase({
      baseline: true,
      cases: [dated],
      journal: new Journal(file),
      mode: "frame",
      phase: "Claude Code native inputs",
      scope: (taken) => taken,
      view,
    });
    return reports.find(({ kind }) => kind === PAGE_ROWS)?.failures;
  };
  const [same, moved] = await Promise.all([judged(drawn), judged([dateRow, r1, q, r2])]);
  expect(same).toEqual([]);
  expect(moved).toEqual([
    expect.stringMatching(
      /^live: row 3 of the page, a:q ".*", is drawn from another frame than main's, beside main's a:r2 /
    ),
    expect.stringMatching(
      /^live: row 4 of the page, a:r2 ".*", is drawn from another frame than main's, beside main's a:q /
    ),
  ]);
}, 90_000);

test("Beside main's view, each Send row of an earlier phase, whose frame the live capture no longer holds, is compared by its drawn words, so two Sends of other words swapped fail and two of the same words pass", async () => {
  const file = join(temporary(), "claude.jsonl");
  writeFileSync(file, `${JSON.stringify({ type: "attachment", uuid: "a1" })}\n`);
  const date = "Claude Code date context";
  const dated = claudeEvent("model-facing attachment (date)", date, 1);
  const dateFrame = eventFrame("e:a1", date, "Today's date is 2026-12-20.");
  const dateRow = eventDrawn("e:a1", date, "Today's date is 2026-12-20.");
  // An earlier phase's two stored Sends, whose frames the capture dropped at that phase's end.
  const judged = async (first: string, second: string) => {
    const sends = [row("u:s1", first, "send-1"), row("u:s2", second, "send-2")];
    const drawn = [dateRow, ...sends];
    const replayed = [dateFrame, frame("u:s1", first), frame("u:s2", second)];
    const view = snapshotView([
      {
        opening: {
          rows: [dateRow, ...sends.toReversed()],
          frames: [{ frame: dateFrame, mode: "frame" }],
        },
      },
      { opening: { rows: drawn, frames: replayed.map((frame) => ({ frame, mode: "replay" })) } },
    ]);
    const main = drawnTwice(drawn, [dateFrame], replayed);
    main.olderDispatch = true;
    main.recordsReference = true;
    view.beside = main;
    const reports = await checkPhase({
      baseline: true,
      cases: [dated],
      journal: new Journal(file),
      mode: "frame",
      phase: "Claude Code native inputs",
      scope: (taken) => taken,
      view,
    });
    return reports.find(({ kind }) => kind === PAGE_ROWS)?.failures;
  };
  const [other, same] = await Promise.all([
    judged("The first Send.", "The second Send."),
    judged("The same Send.", "The same Send."),
  ]);
  expect(other).toEqual([
    'live: Send row 1 of the page, u:s2 "The second Send.", is drawn in other words than main\'s web draws, beside main\'s u:s1 "The first Send."',
    'live: Send row 2 of the page, u:s1 "The first Send.", is drawn in other words than main\'s web draws, beside main\'s u:s2 "The second Send."',
  ]);
  // Nothing the pages draw differs.
  expect(same).toEqual([]);
}, 90_000);

test("Against main's drawing, a row the head's web restyles on purpose, an old plugin's Envoy card, keeps its place on the page and is judged by its case's event check alone", async () => {
  const words = "Reply CONVERSATION-PI-ENVOY-ACK. Do not call tools.";
  const source = "Envoy message from conversation-driver";
  const id = "c1796811670648:5d2c2db5-aa48-43f9-8e3a-a20ec2cdd43d";
  const file = join(temporary(), "pi.jsonl");
  writeFileSync(
    file,
    `${JSON.stringify({ type: "custom_message", customType: "envoy-message", id: "e1", display: true, content: words })}\n`
  );
  const card: Check = {
    baseline: "shown",
    eventBody: () => [words],
    id,
    kind: "visible Envoy card",
    marker: "CONVERSATION-PI-ENVOY",
    operation: "Envoy direct send to Pi",
    piCard: true,
    role: "user",
    select: (rows) => rows[0],
    source,
    testId: "agent-message-user",
  };
  const sent = [frame(id, `${source}:\n\n${words}`)];
  // main's web draws the card as the person's row; the head's as an event row naming its sender.
  const asPerson = row(id, `${source}:\n\n${words}`);
  const asEvent: Row = {
    ...row(id, words),
    event: { source: `${source}:`, body: words, expanded: null },
    testId: "agent-message-event",
  };
  const phase = "Oh My Pi native inputs";
  const journal = new Journal(file);
  const reports = await checkPhase({
    baseline: true,
    cases: [card],
    journal,
    mode: "frame",
    phase,
    reference: referenceOf(phase, [card], await journal.read(), [asPerson], sent, sent),
    scope: (taken) => taken,
    view: drawnTwice([asEvent], sent, sent),
  });
  expect(reports.map(({ kind, failures }) => [kind, failures])).toEqual([
    [card.kind, []],
    [PAGE_ROWS, []],
  ]);
}, 30_000);

test("Against main's drawing, a pair of page rows whose words no rule compares, as a reply no case takes, is kept on the page's report and printed for a person to judge", async () => {
  const file = join(temporary(), "claude.jsonl");
  writeFileSync(file, `${JSON.stringify({ type: "attachment", uuid: "a1" })}\n`);
  const date = "Claude Code date context";
  const dated = claudeEvent("model-facing attachment (date)", date, 1);
  const reply = (said: string) => ({
    ...row("r1", said),
    model: "model-a",
    testId: "agent-message-assistant",
  });
  const dateFrame = eventFrame("e:a1", date, "Today's date is 2026-12-20.");
  const dateRow = eventDrawn("e:a1", date, "Today's date is 2026-12-20.");
  // The head's model, or its web, left out the reply's second paragraph.
  const whole = "The first paragraph.\n\nThe second paragraph.";
  const cut = "The first paragraph.";
  const mainSent = [dateFrame, frame("r1", whole)];
  const headSent = [dateFrame, frame("r1", cut)];
  const phase = "Claude Code native inputs";
  const journal = new Journal(file);
  const reports = await checkPhase({
    baseline: true,
    cases: [dated],
    journal,
    mode: "frame",
    phase,
    reference: referenceOf(
      phase,
      [dated],
      await journal.read(),
      [dateRow, reply(whole)],
      mainSent,
      mainSent
    ),
    scope: (taken) => taken,
    view: drawnTwice([dateRow, reply(cut)], headSent, headSent),
  });
  const page = reports.find(({ kind }) => kind === PAGE_ROWS);
  const said = "The first paragraph. The second paragraph.";
  const pair = (when: string) => ({
    when,
    row: 2,
    of: 2,
    main: { frame: "r1", words: said },
    head: { frame: "r1", words: cut },
  });
  expect(page?.failures).toEqual([]);
  expect(page?.wordsNotCompared).toEqual([pair("live"), pair("reload replay")]);
  const line = (when: string) =>
    `Words not compared: ${phase} / ${PAGE_ROWS}, ${when}, row 2 of 2: main r1 "${said}" | head r1 "${cut}"`;
  expect(page && reportLines(page, "")).toEqual([
    `shown ${phase} / ${PAGE_ROWS}`,
    line("live"),
    line("reload replay"),
  ]);
}, 30_000);

test("Beside main's view, each observation reads main's page, then the head's, judged against it, before either page reloads, so every row pairs by order and an unpaired row fails", async () => {
  const file = join(temporary(), "claude.jsonl");
  writeFileSync(
    file,
    `${["a1", "a2"].map((uuid) => JSON.stringify({ type: "attachment", uuid })).join("\n")}\n`
  );
  const date = "Claude Code date context";
  const dated = claudeEvent("model-facing attachment (date)", date, 1);
  const sent = [eventFrame("e:a1", date, "Today's date is 2026-12-20.")];
  const drawn = [eventDrawn("e:a1", date, "Today's date is 2026-12-20.")];
  const phase = "Claude Code native inputs";
  const later = eventDrawn("e:x2", "Legion", "a row the session wrote after main's read");
  // Where `mainDrawsLater`, main's page draws `added` once the head's page has been read, until
  // main's page reloads; where it is "in the gap", the head's page draws it too, before its
  // reload. On the replay ("after the replay", "in the replay's gap") the same holds of the
  // replay's reads. Where it is "a newer frame", main's page draws the same rows once the head's
  // has been read, from a newer frame of its row.
  const judged = async (
    head: Row[],
    mainDrawsLater:
      | false
      | "after"
      | "in the gap"
      | "after the replay"
      | "in the replay's gap"
      | "a newer frame" = false,
    {
      cases = [dated],
      added = later,
      frames = sent,
      base = drawn,
    }: { cases?: Check[]; added?: Row; frames?: Fields[]; base?: Row[] } = {}
  ) => {
    const view = drawnTwice(head, frames, frames);
    const main = drawnTwice(base, frames, frames);
    main.olderDispatch = true;
    main.recordsReference = true;
    view.beside = main;
    const reads: string[] = [];
    let headRead = false;
    let headReplayRead = false;
    let mainReloaded = false;
    let headReloaded = false;
    for (const [name, page] of [
      ["main", main],
      ["head", view],
    ] as const) {
      const { rows, reload } = page;
      page.rows = async (...args: Parameters<ConversationPage["rows"]>) => {
        if (reads.at(-1) !== `${name} reads`) reads.push(`${name} reads`);
        if (page === view) {
          headRead = true;
          headReplayRead ||= headReloaded;
        }
        if (page === main && mainDrawsLater === "a newer frame" && headRead && !mainReloaded) {
          main.frames.splice(0, 1, {
            frame: { ...sent[0], message: { ...fields(sent[0]?.message), at: 1794614399000 } },
            mode: "frame",
          });
        }
        const shown = await rows.apply(page, args);
        const draws =
          page === main
            ? ((mainDrawsLater === "after" || mainDrawsLater === "in the gap") &&
                headRead &&
                !mainReloaded) ||
              ((mainDrawsLater === "after the replay" ||
                mainDrawsLater === "in the replay's gap") &&
                headReplayRead)
            : (mainDrawsLater === "in the gap" && !headReloaded) ||
              (mainDrawsLater === "in the replay's gap" && headReloaded);
        return draws ? [...shown, added] : shown;
      };
      page.reload = async () => {
        reads.push(`${name} reloads`);
        if (page === main) mainReloaded = true;
        else headReloaded = true;
        await reload.apply(page);
      };
    }
    const reports = await checkPhase({
      baseline: true,
      cases,
      journal: new Journal(file),
      mode: "frame",
      phase,
      scope: (taken) => taken,
      view,
    });
    return {
      reports: reports.map(({ kind, failures }) => [kind, failures]),
      main,
      reads,
      full: reports,
    };
  };
  const ofTheDate = eventDrawn("e:x3", date, "a second row of the date's heading");
  const [same, extra, held, gap, replayHeld, replayGap, newer] = await Promise.all([
    judged(drawn),
    judged([...drawn, eventDrawn("e:x1", "Legion", "a row main's view never drew")]),
    judged(drawn, "after"),
    judged(drawn, "in the gap"),
    judged(drawn, "after the replay"),
    // The date's case, which the baseline expects missing, takes every row of its heading, so the
    // row the session wrote in the replays' gap changes its count across the head's reload.
    judged(drawn, "in the replay's gap", {
      cases: [{ ...dated, baseline: "missing" }],
      added: ofTheDate,
    }),
    judged(drawn, "a newer frame"),
  ]);
  // A mode whose message_end the journal ended first, written in the gap and drawn below the
  // other mode by the head alone, which the order check of the live read (`before reload`) names.
  const ended = (kind: string, source: string, line: number, nativeOrder: number): Check => ({
    ...claudeEvent(kind, source, line),
    nativeOrder,
  });
  const vibe = ended("vibe-mode-context", "Vibe mode", 1, 2);
  const input = ended("native mode user input", "Vibe input", 2, 1);
  const vibeRow = eventDrawn("e:a1", "Vibe mode", "the mode's context");
  const order = await judged([vibeRow], "in the gap", {
    cases: [vibe, input],
    added: eventDrawn("e:a2", "Vibe input", "the mode's input"),
    frames: [
      eventFrame("e:a1", "Vibe mode", "the mode's context"),
      eventFrame("e:a2", "Vibe input", "the mode's input"),
    ],
    base: [vibeRow],
  });
  expect(same.reports).toEqual([
    [dated.kind, []],
    [PAGE_ROWS, []],
  ]);
  // After each of the head's reads, main's still-open page is read again.
  expect(same.reads).toEqual([
    "main reads",
    "head reads",
    "main reads",
    "main reloads",
    "head reloads",
    "main reads",
    "head reads",
    "main reads",
  ]);
  // main's view keeps what it recorded, the drawing the head's view was judged against.
  expect(same.main.recorded.map(({ kind, failures }) => [kind, failures])).toEqual([
    [dated.kind, expect.any(Array)],
    [PAGE_ROWS, []],
  ]);
  const extraRow =
    "row 2 of the page, e:x1 \"Legion: a row main's view never drew\", is drawn where main's web draws none";
  expect(extra.reports).toContainEqual([
    PAGE_ROWS,
    [`live: ${extraRow}`, `reload replay: ${extraRow}`],
  ]);
  // A row main's page draws after its read and before it is read again is no head failure.
  const heldLine = (when: string, id = "e:x2") =>
    `${when}: once recorded, main's view drew row 2 of the page, ${id}, which it had not drawn, so the two views were not read as one`;
  expect(held.reports).toEqual([
    [dated.kind, []],
    [PAGE_ROWS, []],
    [MAIN_HELD, [heldLine("live")]],
  ]);
  // Nor is one the session wrote between main's read and the head's, which the head draws: that
  // observation's failures of the head's are kept as not judged, and their report has no verdict.
  expect(gap.full.filter(({ failures }) => failures.length > 0)).toEqual([
    expect.objectContaining({ kind: MAIN_HELD, failures: [heldLine("live")] }),
  ]);
  const gapRow =
    "live: row 2 of the page, e:x2 \"Legion: a row the session wrote after main's read\", is drawn where main's web draws none";
  const gapPage = gap.full.find(({ kind }) => kind === PAGE_ROWS);
  expect(gapPage?.notJudged).toEqual([gapRow]);
  expect(gapPage && reportLines(gapPage, "")).toEqual([
    `FAIL ${phase} / ${PAGE_ROWS}`,
    `  not judged, main's view held still: ${gapRow}`,
  ]);
  // The same holds of the replays' reads.
  expect(replayHeld.reports).toEqual([
    [dated.kind, []],
    [PAGE_ROWS, []],
    [MAIN_HELD, [heldLine("reload replay")]],
  ]);
  expect(replayGap.full.filter(({ failures }) => failures.length > 0)).toEqual([
    expect.objectContaining({ kind: MAIN_HELD, failures: [heldLine("reload replay", "e:x3")] }),
  ]);
  // A change across the head's reload is not judged where either read is held.
  expect(replayGap.full.find(({ kind }) => kind === dated.kind)?.notJudged).toEqual([
    "reload replay: 2 matching rendered rows, where main's web draws 1",
    "reload changed its rows from 1 to 2, where main's web kept 1",
  ]);
  // A newer frame of a row main's page still draws so changes nothing it draws.
  expect(newer.reports).toEqual([
    [dated.kind, []],
    [PAGE_ROWS, []],
  ]);
  // The order failure of a held read is set aside as the failures its name labels are.
  expect(order.full.filter(({ failures }) => failures.length > 0)).toEqual([
    expect.objectContaining({ kind: MAIN_HELD, failures: [heldLine("live", "e:a2")] }),
  ]);
  expect(order.full.find(({ kind }) => kind === vibe.kind)?.notJudged).toContain(
    "before reload: native message_end order reversed against native mode user input, whose journal row a2 ended before a1"
  );
}, 120_000);

test("Beside main's view, main's observation settles only once its page drew the same rows for 900 ms, whatever the baseline expects, so a row its page draws from its third read is in its drawing", async () => {
  const file = join(temporary(), "claude.jsonl");
  writeFileSync(file, `${JSON.stringify({ type: "attachment", uuid: "a1" })}\n`);
  const date = "Claude Code date context";
  const shown: Check = {
    ...claudeEvent("model-facing attachment (date)", date, 1),
    baseline: "shown",
  };
  const sent = [eventFrame("e:a1", date, "Today's date is 2026-12-20.")];
  const drawn = [eventDrawn("e:a1", date, "Today's date is 2026-12-20.")];
  const late = eventDrawn("e:x3", "Legion", "a row main's page draws from its third read");
  const view = drawnTwice([...drawn, late], sent, sent);
  const main = drawnTwice(drawn, sent, sent);
  main.olderDispatch = true;
  main.recordsReference = true;
  view.beside = main;
  const { rows } = main;
  let reads = 0;
  main.rows = async (...args: Parameters<ConversationPage["rows"]>) => {
    reads++;
    const shownRows = await rows.apply(main, args);
    return reads >= 3 ? [...shownRows, late] : shownRows;
  };
  const reports = await checkPhase({
    baseline: true,
    cases: [shown],
    journal: new Journal(file),
    mode: "frame",
    phase: "Claude Code native inputs",
    scope: (taken) => taken,
    view,
  });
  expect(reports.map(({ kind, failures }) => [kind, failures])).toEqual([
    [shown.kind, []],
    [PAGE_ROWS, []],
  ]);
}, 90_000);

test("Beside main's view, main's observation waits for each frame it captured to be drawn, so a row whose frame came before it is in its drawing", async () => {
  const file = join(temporary(), "claude.jsonl");
  writeFileSync(file, `${JSON.stringify({ type: "attachment", uuid: "a1" })}\n`);
  const date = "Claude Code date context";
  const shown: Check = {
    ...claudeEvent("model-facing attachment (date)", date, 1),
    baseline: "shown",
  };
  const dateFrame = eventFrame("e:a1", date, "Today's date is 2026-12-20.");
  const lateFrame = eventFrame("e:x4", "Legion", "a row main's page draws after its frame");
  const drawn = [eventDrawn("e:a1", date, "Today's date is 2026-12-20.")];
  const late = eventDrawn("e:x4", "Legion", "a row main's page draws after its frame");
  const view = drawnTwice([...drawn, late], [dateFrame, lateFrame], [dateFrame, lateFrame]);
  const main = drawnTwice(drawn, [dateFrame], [dateFrame]);
  main.olderDispatch = true;
  main.recordsReference = true;
  view.beside = main;
  // main's view captures the late row's frame 400 ms into its first read, and draws the row only
  // 1200 ms in, after a quiet window that began at its first read.
  const { rows } = main;
  let started: number | undefined;
  main.rows = async (...args: Parameters<ConversationPage["rows"]>) => {
    started ??= performance.now();
    const elapsed = performance.now() - started;
    if (elapsed >= 400 && !main.frames.some(({ frame }) => frame === lateFrame)) {
      main.frames.push({ frame: lateFrame, mode: "frame" });
    }
    const shownRows = await rows.apply(main, args);
    return elapsed >= 1200 ? [...shownRows, late] : shownRows;
  };
  const reports = await checkPhase({
    baseline: true,
    cases: [shown],
    journal: new Journal(file),
    mode: "frame",
    phase: "Claude Code native inputs",
    scope: (taken) => taken,
    view,
  });
  expect(reports.map(({ kind, failures }) => [kind, failures])).toEqual([
    [shown.kind, []],
    [PAGE_ROWS, []],
  ]);
}, 90_000);

test("A held read leaves not judged each failure its check recorded of the observation main's view drew otherwise, whatever its words, and each change across the reload", () => {
  const live: Failure = { text: "a failure of the live read, in any words", observation: "live" };
  const reload: Failure = { text: "a failure of the reload's read", observation: "reload" };
  const across: Failure = { text: "a change across the reload", observation: "across" };
  const worded: Failure = { text: "live: worded as the live read's, but of no observation" };
  const all = [live, reload, across, worded];
  expect(heldApart(all, new Set(["live"]))).toEqual({
    judged: [reload, worded],
    notJudged: [live, across],
  });
  expect(heldApart(all, new Set(["reload"]))).toEqual({
    judged: [live, worded],
    notJudged: [reload, across],
  });
  expect(heldApart(all, new Set())).toEqual({ judged: all, notJudged: [] });
});

test("A held read names the first row main's view drew otherwise by what its page draws, Send rows apart, and not by the frames it reads them against", () => {
  const rowOf = (id: string, words: string, frame?: number) => ({
    id,
    style: "agent-message-event",
    source: "Legion:",
    drawnWords: words,
    model: false,
    words: { drawn: words, ...(frame !== undefined && { frame: `${frame}`, own: true }) },
  });
  const page = { rows: [rowOf("e:a1", "one", 1)], sends: [rowOf("dispatch:s1", "a Send")] };
  // A newer frame of the same row changes nothing the page draws.
  expect(heldChange(page, { ...page, rows: [rowOf("e:a1", "one", 2)] })).toBeUndefined();
  expect(heldChange(page, { ...page, rows: [rowOf("e:a1", "two", 1)] })).toBe(
    "row 1 of the page, e:a1, in other words"
  );
  expect(heldChange(page, { ...page, rows: [rowOf("e:b1", "one", 1)] })).toBe(
    "row 1 of the page as e:b1, which it had drawn as e:a1"
  );
  expect(heldChange(page, { ...page, rows: [] })).toBe(
    "no row 1 of the page, which it had drawn as e:a1"
  );
  expect(heldChange(page, { ...page, sends: [...page.sends, rowOf("dispatch:s2", "b")] })).toBe(
    "Send row 2 of the page, dispatch:s2, which it had not drawn"
  );
});

test("Beside main's view, the head's page reloads after main's, and its navigation leaves main's capture, so main's replay is read from the frames main's own document took", async () => {
  const file = join(temporary(), "claude.jsonl");
  writeFileSync(file, `${JSON.stringify({ type: "attachment", uuid: "a1" })}\n`);
  const date = "Claude Code date context";
  const shown: Check = {
    ...claudeEvent("model-facing attachment (date)", date, 1),
    baseline: "shown",
  };
  const sent = [eventFrame("e:a1", date, "Today's date is 2026-12-20.")];
  const drawn = [eventDrawn("e:a1", date, "Today's date is 2026-12-20.")];
  const main = navigatingView(drawn, sent, sent);
  main.olderDispatch = true;
  main.recordsReference = true;
  const view = navigatingView(drawn, sent, sent);
  view.beside = main;
  const reports = await checkPhase({
    baseline: true,
    cases: [shown],
    journal: new Journal(file),
    mode: "frame",
    phase: "Claude Code native inputs",
    scope: (taken) => taken,
    view,
  });
  expect(reports.map(({ kind, failures }) => [kind, failures])).toEqual([
    [shown.kind, []],
    [PAGE_ROWS, []],
  ]);
  expect(mainViewFailures(main, "")).toEqual([]);
  // The phase's end still clears both views' capture.
  expect([view.frames.length, main.frames.length]).toEqual([0, 0]);
}, 90_000);

test("Beside main's view, a failure of a check the records decide that main's report of the case holds identically is set apart and printed, and any other failure is judged", async () => {
  const endedFirst =
    "before reload: native message_end order reversed against native mode user input, whose journal row u1 ended before u2";
  const shared: Failure = { text: endedFirst, class: "records", observation: "live" };
  const mainOf = (...failures: Failure[]): Pick<Report, "failures" | "failureClasses"> => ({
    failures: failures.map(({ text }) => text),
    failureClasses: Object.fromEntries(
      failures.flatMap(({ text, class: of }) => (of === undefined ? [] : [[text, of]]))
    ),
  });
  expect(sharedRecordFailures([shared], mainOf(shared))).toEqual([shared]);
  // Other journal rows, or none of main's, are the head's.
  const otherRows = { ...shared, text: endedFirst.replace("u1", "u3") };
  expect(sharedRecordFailures([otherRows], mainOf(shared))).toEqual([]);
  expect(sharedRecordFailures([shared], mainOf())).toEqual([]);
  expect(sharedRecordFailures([shared], undefined)).toEqual([]);
  // A page-order or place failure beside main's shared one is never set apart.
  const placed: Failure = { text: "live: drawn at 3, where main's web draws it at 2" };
  const order: Failure = {
    text: "before reload: transcript order reversed against native mode user input",
  };
  expect(sharedRecordFailures([shared, placed, order], mainOf(shared, placed, order))).toEqual([
    shared,
  ]);
  // The class the check recorded decides, not the words: a records failure in other words is set
  // apart, and the same words with no class, on either side, are not.
  const reworded: Failure = { ...shared, text: "before reload: the modes ended in another order" };
  expect(sharedRecordFailures([reworded], mainOf(reworded))).toEqual([reworded]);
  const unclassed: Failure = { text: endedFirst };
  expect(sharedRecordFailures([unclassed], mainOf(shared))).toEqual([]);
  expect(sharedRecordFailures([shared], mainOf(unclassed))).toEqual([]);
  // Beside main's view, a mode whose message_end the journal ended first, drawn second in both
  // views, is set apart under main's own line and the head's; a row drawn above it still fails.
  const file = join(temporary(), "pi.jsonl");
  writeFileSync(
    file,
    `${["m1", "m2"].map((uuid) => JSON.stringify({ type: "attachment", uuid })).join("\n")}\n`
  );
  const ended = (kind: string, source: string, line: number, nativeOrder: number): Check => ({
    ...claudeEvent(kind, source, line),
    nativeOrder,
  });
  const cases = [
    ended("vibe-mode-context", "Vibe mode", 1, 2),
    ended("native mode user input", "Vibe input", 2, 1),
  ];
  const sent = [
    eventFrame("e:m1", "Vibe mode", "the mode's context"),
    eventFrame("e:m2", "Vibe input", "the mode's input"),
  ];
  const drawn = [
    eventDrawn("e:m1", "Vibe mode", "the mode's context"),
    eventDrawn("e:m2", "Vibe input", "the mode's input"),
  ];
  const judged = async (head: Row[]) => {
    const view = drawnTwice(head, sent, sent);
    const main = drawnTwice(drawn, sent, sent);
    main.olderDispatch = true;
    main.recordsReference = true;
    view.beside = main;
    const reports = await checkPhase({
      baseline: true,
      cases,
      journal: new Journal(file),
      mode: "frame",
      phase: "Oh My Pi native Prewalk and Vibe",
      scope: (taken) => taken,
      view,
    });
    return reports.find(({ kind }) => kind === "vibe-mode-context");
  };
  const [same, above] = await Promise.all([
    judged(drawn),
    judged([eventDrawn("e:x9", "Legion", "a row above them"), ...drawn]),
  ]);
  const reversed = (label: string) =>
    `${label}: native message_end order reversed against native mode user input, whose journal row m2 ended before m1`;
  const apart = (label: string) => `main: ${reversed(label)} | head: ${reversed(label)}`;
  expect(same?.failures).toEqual([]);
  const setApart = expect.arrayContaining([apart("before reload"), apart("after reload")]);
  expect(same?.mainFailsToo).toEqual(setApart);
  expect(same && reportLines(same, "")).toContain(
    `  main fails this check too: ${apart("before reload")}`
  );
  expect(above?.failures).toEqual([
    "live: drawn at 1, where main's web draws it at 0",
    "reload replay: drawn at 1, where main's web draws it at 0",
  ]);
  expect(above?.mainFailsToo).toEqual(setApart);
}, 90_000);

test("Against main's drawing, a case's own check that main's row fails too holds the head's row to failing only the conditions main's fails, and both lists are printed", async () => {
  const file = join(temporary(), "pi.jsonl");
  writeFileSync(
    file,
    `${JSON.stringify({ type: "message", id: "p1", message: { role: "user", content: "x" } })}\n`
  );
  const said = "CONVERSATION-OWN-CHECK with words its own check does not expect";
  const typed: Check = {
    baseline: "shown",
    id: "u:p1",
    kind: "typed prompt",
    marker: "CONVERSATION-OWN-CHECK",
    operation: "Pi prompt",
    personText: "CONVERSATION-OWN-CHECK alone",
    role: "user",
    select: (rows) => rows[0],
    testId: "agent-message-user",
  };
  const sent = [frame("u:p1", said)];
  const phase = "Oh My Pi native inputs";
  const judged = async (headSaid: string) => {
    const journal = new Journal(file);
    const reports = await checkPhase({
      baseline: true,
      cases: [typed],
      journal,
      mode: "frame",
      phase,
      reference: referenceOf(phase, [typed], await journal.read(), [row("u:p1", said)], sent, sent),
      scope: (taken) => taken,
      view: drawnTwice([row("u:p1", headSaid)], sent, sent),
    });
    return reports[0];
  };
  const [same, otherwise, unmarked] = await Promise.all([
    judged(said),
    judged("CONVERSATION-OWN-CHECK in words of the head's own"),
    judged("words of the head's own with no marker"),
  ]);
  const both = (when: string) => `${when}: main fails person text | head fails person text`;
  expect(same?.failures).toEqual([]);
  expect(same?.mainFailsToo).toEqual([both("live"), both("reload replay")]);
  expect(same && reportLines(same, "")).toContain(`  main fails this check too: ${both("live")}`);
  expect(otherwise?.failures).toEqual([
    "live: drawn in other words than main's web draws",
    "reload replay: drawn in other words than main's web draws",
  ]);
  expect(otherwise?.mainFailsToo).toEqual([both("live"), both("reload replay")]);
  const marker =
    "the case's own check fails on marker, which main's row passes (main's fails on person text)";
  expect(unmarked?.failures).toEqual([
    `live: ${marker}`,
    "live: drawn in other words than main's web draws",
    `reload replay: ${marker}`,
    "reload replay: drawn in other words than main's web draws",
  ]);
  expect(unmarked?.mainFailsToo).toEqual([
    "live: main fails person text | head fails marker, person text",
    "reload replay: main fails person text | head fails marker, person text",
  ]);
}, 90_000);

test("Against main's drawing, a row both views draw in another style is still held to its case's own content, so a head row without the words main's row holds fails and one in main's words passes", async () => {
  const file = join(temporary(), "pi.jsonl");
  writeFileSync(
    file,
    `${JSON.stringify({ type: "message", id: "p1", message: { role: "user", content: "x" } })}\n`
  );
  const typed: Check = {
    baseline: "shown",
    id: "u:p1",
    kind: "typed prompt",
    marker: "CONVERSATION-OWN-CHECK",
    operation: "Pi prompt",
    personText: "CONVERSATION-OWN-CHECK alone",
    role: "user",
    select: (rows) => rows[0],
    testId: "agent-message-user",
  };
  const otherStyle = (id: string, words: string): Row => ({
    ...row(id, words),
    testId: "agent-message-other",
  });
  const mainSaid = "CONVERSATION-OWN-CHECK in main's words";
  const mainSent = [frame("u:p1", mainSaid)];
  const phase = "Oh My Pi native inputs";
  // Each run's frame holds the words its row draws, so the rows' words are not compared across
  // the runs (`otherWords`) and only the case's own check holds the head's row to them.
  const judged = async (headSaid: string) => {
    const journal = new Journal(file);
    const headSent = [frame("u:p1", headSaid)];
    const reports = await checkPhase({
      baseline: true,
      cases: [typed],
      journal,
      mode: "frame",
      phase,
      reference: referenceOf(
        phase,
        [typed],
        await journal.read(),
        [otherStyle("u:p1", mainSaid)],
        mainSent,
        mainSent
      ),
      scope: (taken) => taken,
      view: drawnTwice([otherStyle("u:p1", headSaid)], headSent, headSent),
    });
    return reports[0];
  };
  const [unmarked, same] = await Promise.all([
    judged("words of the head's own with no marker"),
    judged(mainSaid),
  ]);
  const marker =
    "the case's own check fails on marker, which main's row passes (main's fails on person text, style)";
  expect(unmarked?.failures).toEqual([`live: ${marker}`, `reload replay: ${marker}`]);
  expect(same?.failures).toEqual([]);
}, 90_000);

test("Against main's drawing, a compaction's row is its own case's alone in the run that records main's drawing too, so a summary of main's that quotes a case's words counts there as the head's does not", async () => {
  const prompt = "Use Bash once with `printf CONVERSATION-CC-FG`, then reply.";
  const file = join(temporary(), "claude.jsonl");
  writeFileSync(
    file,
    `${[
      JSON.stringify({ type: "user", uuid: "p1", message: { role: "user", content: prompt } }),
      JSON.stringify({ type: "system", subtype: "compact_boundary", uuid: "b1" }),
    ].join("\n")}\n`
  );
  const event = (kind: string, source: string, marker: string, line: number): Check => ({
    baseline: "shown",
    id: (taken) => `e:${text(taken.uuid)}`,
    kind,
    marker,
    operation: "Claude Code local /compact",
    role: "user",
    select: (rows) => rows.find((taken) => taken.line === line),
    source,
    testId: "agent-message-event",
  });
  const heading = "Claude Code compaction";
  const cases = [
    event("bridge RPC prompt", "Legion", prompt, 1),
    event("compaction", heading, "The person asked", 2),
  ];
  const phase = "Claude Code compaction";
  // Each run's page: the prompt's row and the compaction's, whose summary its model wrote.
  const judged = async (summary: string, reference?: MainReference) => {
    const sent = [eventFrame("e:p1", "Legion", prompt), eventFrame("e:b1", heading, summary)];
    const drawn = [eventDrawn("e:p1", "Legion", prompt), eventDrawn("e:b1", heading, summary)];
    const journal = new Journal(file);
    const view = drawnTwice(drawn, sent, sent);
    // main's view records its drawing; the head's view reads it.
    view.recordsReference = reference === undefined;
    return checkPhase({
      baseline: true,
      cases,
      journal,
      mode: "frame",
      phase,
      ...(reference !== undefined && { reference }),
      scope: (rows) => rows,
      view,
    });
  };
  // main's view, which records its drawing: its summary quotes the prompt whole.
  const recorded = await judged(`The person asked: "${prompt}"`);
  const reference = new MainReference(recorded);
  const reports = await judged("The person asked for one Bash call.", reference);
  expect(reports.map(({ kind, failures }) => [kind, failures])).toEqual([
    ...cases.map(({ kind }) => [kind, []]),
    [PAGE_ROWS, []],
  ]);
}, 90_000);

// One c-old-clients step 1 run's drawing of the phase "Oh My Pi native inputs" by main's view and
// the head's, which read one set of sessions, as `record-step1-native-inputs.ts` beside it reads
// the run's traces: each view's rows live and after its reload, the frames of the cases' rows its
// page's socket carried, and the journal rows of the cases. Rows no case takes keep their id,
// style and heading alone, in both views.
const step1 = JSON.parse(
  readFileSync(join(import.meta.dir, "testdata", "old-clients", "step1-native-inputs.json"), "utf8")
) as {
  phase: string;
  journal: Fields[];
  main: Record<"live" | "reload", Reading>;
  head: Record<"live" | "reload", Reading>;
};

test("Against a recording of main's view beside the head's of one session, the head's drawing passes where the run saw it differ from main's, and a head that drops, rewords or swaps one of main's rows fails", async () => {
  const file = join(temporary(), "pi.jsonl");
  writeFileSync(file, `${step1.journal.map((row) => JSON.stringify(row)).join("\n")}\n`);
  const card: Check = {
    baseline: "missing",
    eventBody: customBody,
    id: (row) => `e:omp:${text(row.id)}`,
    kind: "hidden Envoy card",
    operation: "Pi /conversation-context and @file input",
    select: (rows) =>
      rows.find(
        (row) =>
          row.customType === "envoy-message" &&
          row.display === false &&
          customBody(row).includes("CONVERSATION-CTX-ENVOY-HIDDEN")
      ),
    source: "Envoy notice",
    testId: "agent-message-user",
  };
  const taken = fields(step1.journal[1]?.message);
  const stored = { id: text(taken.tag), body: text(blocks(taken.content)[0]?.text) };
  const send: Check = {
    ...words(
      "Dispatch Send",
      "Dispatch Send to Pi",
      "user",
      "CONVERSATION-PI-DISPATCH",
      (row) => fields(row.message).tag === stored.id
    ),
    dispatch: stored,
  };
  const judged = async (head: typeof step1.head) => {
    const main = snapshotView([{ opening: step1.main.live }, { opening: step1.main.reload }]);
    main.olderDispatch = true;
    main.recordsReference = true;
    const view = snapshotView([{ opening: head.live }, { opening: head.reload }]);
    view.beside = main;
    const reports = await checkPhase({
      baseline: true,
      cases: [card, send],
      journal: new Journal(file),
      mode: "frame",
      phase: step1.phase,
      scope: (rows) => rows,
      view,
    });
    return {
      failures: Object.fromEntries(reports.map(({ kind, failures }) => [kind, failures])),
      reports,
    };
  };
  /** The head's drawing with `change` made to each observation's rows. */
  const drawn = (change: (rows: Row[]) => Row[]) => ({
    live: { ...step1.head.live, rows: change(structuredClone(step1.head.live.rows)) },
    reload: { ...step1.head.reload, rows: change(structuredClone(step1.head.reload.rows)) },
  });
  const notice = "e:omp:e7108839";
  const runtime = "e:omp:a329cd46";
  const [recorded, dropped, reworded, swapped, sendReworded] = await Promise.all([
    judged(step1.head),
    judged(drawn((rows) => rows.filter(({ id }) => id !== notice))),
    judged(
      drawn((rows) =>
        rows.map((shown) =>
          shown.id === notice
            ? { ...shown, event: { ...shown.event, body: "1 Envoy message." } }
            : shown
        )
      )
    ),
    // Each notice drawn in the other's place, each in its own frame's words.
    judged(
      drawn((rows) => {
        const one = rows.find(({ id }) => id === runtime);
        const other = rows.find(({ id }) => id === notice);
        return rows.map((shown) =>
          shown.id === runtime ? (other ?? shown) : shown.id === notice ? (one ?? shown) : shown
        );
      })
    ),
    judged(
      drawn((rows) =>
        rows.map((shown) =>
          shown.id.startsWith("send:") ? { ...shown, text: ["Reply in other words."] } : shown
        )
      )
    ),
  ]);
  // The run drew the live Send under the head's own key, and under its stored message on main's
  // view: neither observation holds a frame of either row, so the two are compared by their words.
  const sendIds = (reading: Reading) =>
    reading.rows.flatMap(({ id }) =>
      id.startsWith("send:") || id.startsWith("dispatch:") ? [id] : []
    );
  const headSend = sendIds(step1.head.live)[0] ?? "";
  expect(headSend.startsWith("send:")).toBe(true);
  expect(sendIds(step1.main.live)).toEqual([`dispatch:${stored.id}`]);
  expect(recorded.failures).toEqual({ [card.kind]: [], [send.kind]: [], [PAGE_ROWS]: [] });
  // Both views fail the card's own check alike, which holds the head's row to failing only the
  // conditions main's fails, and both lists are printed.
  const fails =
    "main fails message id, role, marker, style | head fails message id, role, marker, style";
  expect(recorded.reports.find(({ kind }) => kind === card.kind)?.mainFailsToo).toEqual([
    `live: ${fails}`,
    `reload replay: ${fails}`,
  ]);
  expect(dropped.failures[card.kind]).toEqual([
    "live: 1 matching rendered rows, where main's web draws 2",
    "reload replay: 1 matching rendered rows, where main's web draws 2",
  ]);
  expect(dropped.failures[PAGE_ROWS]).toContain(
    `live: row 10 of the page, e:omp:54b4b3f4 "Legion workspace notice:", is drawn as agent-message-event under Legion workspace notice:, where main's web draws agent-message-event under Envoy notice: and from another frame than main's, beside main's ${notice} "Envoy notice: CONVERSATION-CTX-ENVOY-HIDDEN"`
  );
  expect(dropped.failures["settled conversation"]).toEqual([
    `the live observation did not settle while ${card.kind}, ${PAGE_ROWS} failed`,
    `the reload observation did not settle while ${card.kind}, ${PAGE_ROWS} failed`,
  ]);
  // The head's frame of the notice holds the words main's frame holds, so its row must be drawn in
  // the words main's web drew.
  expect(reworded.failures[card.kind]).toEqual([
    "live: row 2 of 2: drawn in other words than main's web draws",
    "reload replay: row 2 of 2: drawn in other words than main's web draws",
  ]);
  // Each notice in its own frame's words, but in the other's place: only the frames show it.
  expect(swapped.failures[card.kind]).toEqual([
    `live: row 1 of 2: drawn from ${notice}, where main's web draws it from ${runtime}`,
    `live: row 2 of 2: drawn from ${runtime}, where main's web draws it from ${notice}`,
    `reload replay: row 1 of 2: drawn from ${notice}, where main's web draws it from ${runtime}`,
    `reload replay: row 2 of 2: drawn from ${runtime}, where main's web draws it from ${notice}`,
  ]);
  expect(sendReworded.failures[PAGE_ROWS]).toContain(
    `live: Send row 1 of the page, ${headSend} "Reply in other words.", is drawn in other words than main's web draws, beside main's dispatch:${stored.id} "${stored.body}"`
  );
}, 120_000);

test("Against main's drawing, a reply main drew whole live and after its reload is drawn so in both, though the model's words differ between the runs", async () => {
  const said = "CONVERSATION-PI-REPLY";
  const timestamp = 1797681596651;
  const file = join(temporary(), "pi.jsonl");
  const line = (role: "user" | "assistant", body: string, at: number) =>
    JSON.stringify({
      type: "message",
      message: { role, content: [{ type: "text", text: body }], timestamp: at },
    });
  writeFileSync(
    file,
    `${[line("user", `Reply ${said} and a few words.`, timestamp - 3_000), line("assistant", `${said} and a few words.`, timestamp)].join("\n")}\n`
  );
  const reply: Check = {
    baseline: "shown",
    id: piAssistantId,
    kind: "assistant response",
    marker: said,
    operation: "Pi prompt",
    role: "assistant",
    select: (rows) => rows.find((taken) => taken.line === 2),
    testId: "agent-message-assistant",
  };
  const id = `a${timestamp}`;
  const sent = (words: string) => [
    {
      ...frame(id, words),
      message: { ...fields(frame(id, words).message), role: "assistant", model: "model-a" },
    },
  ];
  const drawnAs = (words: string): Row[] => [
    { ...row(id, words), model: "model-a", testId: "agent-message-assistant" },
  ];
  const mainWords = `${said}, as main's model said it.`;
  const headWords = `${said}, as the head's model said it.`;
  const phase = "Oh My Pi native inputs";
  const judged = async (reloaded: string) => {
    const [report] = await checkPhase({
      baseline: true,
      cases: [reply],
      journal: new Journal(file),
      mode: "frame",
      phase,
      reference: referenceOf(
        phase,
        [reply],
        await new Journal(file).read(),
        drawnAs(mainWords),
        sent(mainWords),
        sent(mainWords)
      ),
      scope: (rows) => rows,
      view: snapshotView([
        {
          opening: {
            rows: drawnAs(headWords),
            frames: sent(headWords).map((frame) => ({ frame, mode: "frame" as const })),
          },
        },
        {
          opening: {
            rows: drawnAs(reloaded),
            frames: sent(headWords).map((frame) => ({ frame, mode: "replay" as const })),
          },
        },
      ]),
    });
    return report?.failures;
  };
  // An old plugin's reply drawn whole live and only its marker after the reload.
  const [whole, marker] = await Promise.all([judged(headWords), judged(said)]);
  expect(whole).toEqual([]);
  expect(marker).toEqual([
    "reload changed its drawn words, which main's web kept across its reload",
  ]);
}, 30_000);

test("Against main's drawing, a compaction's pair is kept in its case's report and in a line of the run's log, each run's words beside its frame's id", async () => {
  const file = join(temporary(), "claude.jsonl");
  writeFileSync(
    file,
    `${[
      JSON.stringify({ type: "system", subtype: "compact_boundary", uuid: "b1" }),
      JSON.stringify({ type: "attachment", uuid: "a1" }),
    ].join("\n")}\n`
  );
  const journal = new Journal(file);
  const heading = "Claude Code compaction";
  const compaction: Check = {
    ...claudeEvent("compaction", heading, 1),
    operation: "Claude Code local /compact",
  };
  // The date's row, which no model writes, is drawn in the same words in both runs.
  const dateSource = "Claude Code date context";
  const today = "Today's date is 2026-12-20.";
  const dated: Check = {
    ...claudeEvent("model-facing attachment (date)", dateSource, 2),
    operation: "Claude Code local /compact",
  };
  const sent = (words: string) => [
    eventFrame("e:b1", heading, words),
    eventFrame("e:a1", dateSource, today),
  ];
  const drawn = (words: string) => [
    eventDrawn("e:b1", heading, words),
    eventDrawn("e:a1", dateSource, today),
  ];
  const phase = "Claude Code compaction";
  // Each run's model wrote its own summary.
  const mainWords = "The person asked for one Bash call.";
  const headWords = "The person ran Bash once, then asked for a reply.";
  const reports = await checkPhase({
    baseline: true,
    cases: [compaction, dated],
    journal,
    mode: "frame",
    phase,
    reference: referenceOf(
      phase,
      [compaction, dated],
      await journal.read(),
      drawn(mainWords),
      sent(mainWords),
      sent(mainWords)
    ),
    scope: (rows) => rows,
    view: drawnTwice(drawn(headWords), sent(headWords), sent(headWords)),
  });
  const [report] = reports;
  expect(report?.failures).toEqual([]);
  const pair = (when: string) => ({
    when,
    row: 1,
    of: 1,
    main: { frame: "e:b1", words: `${heading}: ${mainWords}` },
    head: { frame: "e:b1", words: `${heading}: ${headWords}` },
  });
  expect(report?.wordsNotCompared).toEqual([pair("live"), pair("reload replay")]);
  // The run's log prints each pair whose words it did not compare, and none for the date's pair,
  // whose frames hold the same words in both runs, and each case's own check both views fail.
  const line = (when: string) =>
    `Words not compared: ${phase} / compaction, ${when}, row 1 of 1: main e:b1 "${heading}: ${mainWords}" | head e:b1 "${heading}: ${headWords}"`;
  // Both views draw each event row, which the baseline's case expects as the person's, as an event,
  // and an event case names no marker its row holds.
  const both = (when: string) =>
    `  main fails this check too: ${when}: main fails marker, style | head fails marker, style`;
  expect(reports.flatMap((item) => reportLines(item, ""))).toEqual([
    `shown ${phase} / compaction`,
    both("live"),
    both("reload replay"),
    line("live"),
    line("reload replay"),
    `shown ${phase} / ${dated.kind}`,
    both("live"),
    both("reload replay"),
    `shown ${phase} / ${PAGE_ROWS}`,
  ]);
}, 30_000);

test("On a web that predates event rows, a head event is drawn once under its id, heading first", () => {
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
    wordsOf(problems(drawnFrom(summary, frames, drawn, stepTwo), "shown"));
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

test("On a web older than the head's that draws event rows, a head event is held to the event row's conditions, so it passes drawn as an event row and fails drawn as the person's row", () => {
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
  const asEvent: Row = {
    ...row(id, ""),
    event: { source: `${source}:`, body: body.join("\n"), expanded: null },
    testId: "agent-message-event",
    text: [],
  };
  // A web before event rows draws the event as the person's row, its heading first.
  const asPerson: Row = {
    ...row(id, ""),
    text: [`${source}:`, "Goal: keep the fixture running.", "step one"],
  };
  const judge = (drawn: Row, web: Web) =>
    wordsOf(
      problems(
        assess(
          summary,
          { row: { line: 1, type: "custom_message" }, body },
          [drawn],
          capturedOf([sent]),
          "shown",
          new Set(),
          false,
          web
        ),
        "shown"
      )
    );
  // main's web from f048df29 on: older than the head's, with event rows.
  const withEventRows = { olderDispatch: true, predatesEventRows: false };
  expect(judge(asEvent, withEventRows)).toEqual([]);
  expect(judge(asPerson, withEventRows)).toEqual([wrongShape]);
  // A web before f048df29 holds the event to the person's row, as before.
  const beforeEventRows = { olderDispatch: true, predatesEventRows: true };
  expect(judge(asPerson, beforeEventRows)).toEqual([]);
  expect(judge(asEvent, beforeEventRows)).toEqual([wrongShape]);
});

test("A head that drops an event row fails on a web that predates event rows and on one that has them, and beside main's view where main drew it", () => {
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
  // The head's plugins sent the event's frame, and the head's view draws no row of it.
  const dropped = (web: Web) =>
    wordsOf(
      problems(
        assess(
          summary,
          { row: { line: 1, type: "custom_message" }, body },
          [],
          capturedOf([sent]),
          "shown",
          new Set(),
          false,
          web
        ),
        "shown"
      )
    );
  for (const predatesEventRows of [true, false]) {
    expect(dropped({ olderDispatch: true, predatesEventRows })).toEqual([
      "0 matching rendered rows, expected one",
    ]);
  }
  // An old plugin's Oh My Pi Envoy card that main's web, before event rows, drew as the person's
  // row and the head's web draws as an event row on purpose keeps main's count.
  const cardSource = "Envoy message from conversation-driver";
  const words = "Reply CONVERSATION-PI-ENVOY-ACK. Do not call tools.";
  const cardId = "c1796818829283:card-1";
  const card: Check = {
    baseline: "shown",
    id: cardId,
    kind: "visible Envoy card",
    marker: "CONVERSATION-PI-ENVOY",
    operation: "Envoy direct send to Pi",
    piCard: true,
    role: "user",
    source: cardSource,
    testId: "agent-message-user",
  };
  const cardSent = frame(cardId, `${cardSource}:\n\n${words}`);
  const recorded = drawnFrom(card, [cardSent], [row(cardId, `${cardSource}:\n\n${words}`)], {
    ...onMain,
    body: [words],
  });
  const none = drawnFrom(card, [cardSent], [], { ...onHead, body: [words] });
  expect(wordsOf(referenceProblems(none, recorded, { ...sameStyle, restyled: true }))).toEqual([
    "0 matching rendered rows, where main's web draws 1",
  ]);
});

// The turn the proxy cut in c-old-clients step 1's run at 85f52678, as its Oh My Pi session file
// recorded it (lines 108 and 110 to 112, other fields left out and the continued reply's words cut
// after its second line), and the rows `main`'s view drew of it, with the notice the head's plugin
// sends of the failed reply, in the shape of packages/pi-envoy/test/fixtures/failed-reply.frames.json.
const cutOperation = "interrupt Pi provider stream after real text";
const cutPrompt =
  "CONVERSATION-PI-TRANSPORT-INTERRUPT. Count from 1 to 100 in words, one number per line. Do not use tools.";
const cutAt = 1797759644636;
const cutError =
  "ECONNRESET: The socket connection was closed unexpectedly. For more information, pass `verbose: true` in the second argument to fetch()";
const cutReminder =
  "<system-injection>\nThe provider connection dropped mid-response: your last turn was cut off after the text above, possibly mid-sentence. The user already saw that text.\nContinue exactly where it stopped. Do not repeat, restate, or summarize what you already wrote.\nAttempt #1/3\n</system-injection>";
const cutTurn: Fields[] = [
  {
    type: "message",
    id: "a0beb800",
    message: {
      role: "user",
      content: [{ type: "text", text: cutPrompt }],
      timestamp: 1797759644581,
    },
  },
  {
    type: "message",
    id: "1043e91c",
    message: {
      role: "assistant",
      content: [{ type: "text", text: "One" }],
      stopReason: "error",
      timestamp: cutAt,
      errorId: 136192,
      errorMessage: cutError,
    },
  },
  {
    type: "custom_message",
    customType: "continue-reminder",
    content: cutReminder,
    display: false,
    id: "71ca785e",
  },
  {
    type: "message",
    id: "352c5b5f",
    message: {
      role: "assistant",
      content: [{ type: "text", text: "Two\nThree" }],
      stopReason: "stop",
      timestamp: 1797759645358,
    },
  },
];
/** The cut turn's records, the failed reply's changed by `reply`. */
function cutRecords(reply: Fields = {}): Fields[] {
  return cutTurn.map((entry, index) =>
    index === 1 ? { ...entry, message: { ...fields(entry.message), ...reply } } : entry
  );
}
/** Those records as the journal reads them, each with its line. */
function cutJournal(reply: Fields = {}): TranscriptRow[] {
  return cutRecords(reply).map((entry, index) => ({ ...entry, line: index + 1 }));
}
const noticeId = `e:omp:failed:a${cutAt}`;
const reminderId = "e:omp:71ca785e";
const cutReply = (id: string, said: string): [Fields, Row] => {
  const sent = frame(id, said);
  return [
    { ...sent, message: { ...fields(sent.message), role: "assistant", model: "claude-haiku-4-5" } },
    { ...row(id, said), model: "claude-haiku-4-5", testId: "agent-message-assistant" },
  ];
};
const [promptFrame, promptRow] = [
  frame("u1797759644581", cutPrompt),
  row("u1797759644581", cutPrompt),
];
const [replyFrame, replyRow] = cutReply(`a${cutAt}`, "One");
const [laterFrame, laterRow] = cutReply("a1797759645358", "Two\nThree");
const noticeFrame = eventFrame(noticeId, "Oh My Pi", `Error: ${cutError}`);
const noticeRow = eventDrawn(noticeId, "Oh My Pi", `Error: ${cutError}`);
const reminderFrame = eventFrame(reminderId, "Oh My Pi continued-turn reminder", cutReminder);
const reminderRow = eventDrawn(reminderId, "Oh My Pi continued-turn reminder", cutReminder);
const cutFrames = [promptFrame, replyFrame, noticeFrame, reminderFrame, laterFrame];
const cutPage = [promptRow, replyRow, noticeRow, reminderRow, laterRow];
// `main`'s web from f048df29 on: older than the head's, with event rows.
const withEventRows: Web = { olderDispatch: true, predatesEventRows: false };

test("The failed-reply notice's case takes the phase's reply whose record says it ended on an error, names the notice and its place by the reply's own id, and reads the error's words from that record", () => {
  const notice = failedReplyNotice(cutOperation);
  const rows = cutJournal();
  const failed = rows[1];
  if (failed === undefined || typeof notice.id !== "function") throw new Error("no failed reply");
  expect(notice.select?.(rows)).toBe(failed);
  expect(notice.id(failed)).toBe(noticeId);
  expect(notice.replyEnding?.reply(failed)).toBe(`a${cutAt}`);
  expect(notice.replyEnding?.words(failed)).toBe(cutError);
  // Oh My Pi shows an error in the words its record keeps to show it, where it keeps them.
  const shown = cutJournal({ errorDisplayMessage: "ECONNRESET: the connection closed" })[1];
  expect(shown && notice.replyEnding?.words(shown)).toBe("ECONNRESET: the connection closed");
  // A cut that left the reply whole, a reply the person stopped and an error that names no words
  // end on no error the notice says.
  for (const ended of [
    { stopReason: "stop", errorMessage: undefined },
    { stopReason: "aborted", errorMessage: "Request was aborted" },
    { stopReason: "error", errorMessage: "" },
  ]) {
    expect(notice.select?.(cutJournal(ended))).toBeUndefined();
  }
});

test("On main's web a failed reply's notice is an event row under Oh My Pi right after the reply's row, in its frame's words, which say the error the reply's record names, and fails missing, misplaced or reworded", () => {
  const notice = failedReplyNotice(cutOperation);
  const judge = (drawn: Row[], sent: Fields[] = cutFrames, web: Web = withEventRows) =>
    wordsOf(
      problems(
        assess(
          notice,
          { row: notice.select?.(cutJournal()) },
          drawn,
          capturedOf(sent),
          "shown",
          new Set(),
          false,
          web
        ),
        "shown"
      )
    );
  expect(judge(cutPage)).toEqual([]);
  // The head's web draws it so too.
  expect(judge(cutPage, cutFrames, webOf(false))).toEqual([]);
  // Missing: the head's plugin sent no notice, or `main`'s web drew none of the one it sent.
  const unsent = cutPage.filter((drawn) => drawn !== noticeRow);
  expect(
    judge(
      unsent,
      cutFrames.filter((sent) => sent !== noticeFrame)
    )
  ).toEqual(["no matching frame", "0 matching rendered rows, expected one"]);
  expect(judge(unsent)).toEqual(["0 matching rendered rows, expected one"]);
  // Misplaced: below the continued-turn reminder, above the reply, or first.
  const misplaced = (above: string) =>
    `drawn below ${above}, not right after its reply's row a${cutAt}`;
  expect(judge([promptRow, replyRow, reminderRow, noticeRow, laterRow])).toEqual([
    misplaced(reminderId),
  ]);
  expect(judge([promptRow, noticeRow, replyRow, reminderRow, laterRow])).toEqual([
    misplaced("u1797759644581"),
  ]);
  expect(judge([noticeRow, promptRow, replyRow, reminderRow, laterRow])).toEqual([
    misplaced("no row"),
  ]);
  // Reworded: the row in other words than its frame's, a frame that does not say the error the
  // reply's record names, and the notice under another sender.
  const page = (drawn: Row) => cutPage.map((shown) => (shown === noticeRow ? drawn : shown));
  const frames = (sent: Fields) => cutFrames.map((each) => (each === noticeFrame ? sent : each));
  expect(judge(page(eventDrawn(noticeId, "Oh My Pi", "Error: the connection closed")))).toEqual([
    wrongShape,
  ]);
  const otherError = "Error: the provider refused the request";
  expect(
    judge(
      page(eventDrawn(noticeId, "Oh My Pi", otherError)),
      frames(eventFrame(noticeId, "Oh My Pi", otherError))
    )
  ).toEqual([wrongShape]);
  const said = `Error: ${cutError}`;
  expect(
    judge(
      page(eventDrawn(noticeId, "Oh My Pi runtime", said)),
      frames(eventFrame(noticeId, "Oh My Pi runtime", said))
    )
  ).toEqual([wrongShape]);
});

test("A case that starts folded passes opened from a notice's fold, which drew none of its body, or from a long event's preview, and fails where the read never found it folded, it stayed folded, or a fold that is no notice's drew none of the body", () => {
  const notice = { ...failedReplyNotice(cutOperation), foldInitially: true };
  const misses = (drawn: Row, web: Web = webOf(false), sent: Fields[] = cutFrames) =>
    assess(
      notice,
      { row: notice.select?.(cutJournal()) },
      cutPage.map((shown) => (shown === noticeRow ? drawn : shown)),
      capturedOf(sent),
      "shown",
      new Set(),
      false,
      web
    ).misses ?? [];
  const opened: Row = { ...noticeRow, event: { ...noticeRow.event, expanded: "true" } };
  expect(misses({ ...opened, foldedBody: "" })).toEqual([]);
  // `main`'s web folds a long event to a preview of its body, ending in an ellipsis.
  expect(misses({ ...opened, foldedBody: "Error: ECONNRESET…" }, withEventRows)).toEqual([]);
  expect(misses(opened)).toEqual(["opened from folded"]);
  expect(
    misses({ ...opened, event: { ...opened.event, expanded: "false" }, foldedBody: "" })
  ).toEqual(["opened from folded"]);
  // A message a sender delivered folds to a preview of its body, so a fold that drew none of it
  // was never shown folded.
  const delivered = cutFrames.map((sent) =>
    sent === noticeFrame
      ? { ...sent, message: { ...fields(sent.message), sender: "person@example.test" } }
      : sent
  );
  expect(misses({ ...opened, foldedBody: "" }, webOf(false), delivered)).toEqual([
    "opened from folded",
  ]);
  expect(misses({ ...opened, foldedBody: "Error: ECONNRESET…" }, withEventRows, delivered)).toEqual(
    []
  );
});

/** A journal of `records`, one a line, in a file of the test's own. */
function cutJournalFile(name: string, records: readonly Fields[]): Journal {
  const file = join(temporary(), name);
  writeFileSync(file, `${records.map((entry) => JSON.stringify(entry)).join("\n")}\n`);
  return new Journal(file);
}

/** The cut turn's phase judged on `main`'s web as the driver judges it, live and after a reload,
 *  its case the failed-reply notice, on a page that draws `page` from the frames `sent`. */
function judgeCut(journal: Journal, page: Row[] = cutPage, sent: Fields[] = cutFrames) {
  return checkPhase({
    baseline: false,
    cases: [failedReplyNotice(cutOperation)],
    journal,
    mode: "frame",
    phase: "Oh My Pi continuation",
    scope: (rows) => rows,
    view: Object.assign(drawnTwice(page, sent, sent), withEventRows),
  });
}

/** That case judged again in the earlier turns, behind one of the 201 visible cards that push
 *  the turn out of the replay, which the replay draws, the pages drawing `page` from `sent`; with
 *  `reloads` false, the page's reload never draws. */
function judgeCutEarlier(
  journal: Journal,
  page: Row[] = cutPage,
  sent: Fields[] = cutFrames,
  reloads = true
) {
  const padId = "c1797759700000:pad";
  const padding: Reading = {
    rows: [row(padId, "Envoy message from conversation-driver: pad")],
    frames: [{ frame: frame(padId, "pad"), mode: "replay" }],
  };
  const pages = {
    rows: [...page, ...padding.rows],
    frames: sent.map((each) => ({ frame: each, mode: "page" as const })),
  };
  const [check] = earlierTurnsCases([
    { cases: [failedReplyNotice(cutOperation)], scope: (rows) => rows, failed: new Map() },
  ]);
  if (check === undefined) throw new Error("the phase gave no case");
  const view = Object.assign(
    snapshotView([
      { opening: padding, earlier: pages },
      { opening: structuredClone(padding), earlier: structuredClone(pages) },
    ]),
    withEventRows
  );
  if (!reloads) {
    view.reload = async () => {
      throw new WaitTimeout("the reloaded page never drew");
    };
  }
  return checkPhase({
    baseline: false,
    cases: [check.check],
    journal,
    mode: "replay",
    pages: 1,
    phase: "Oh My Pi, Load earlier turns",
    scope: (rows) => rows,
    view,
  });
}

test("The failed-reply notice is judged on main's web live, after a reload and in the earlier turns, where it fails out of its place, and a phase whose cut left no failed reply fails it unseen, naming why", async () => {
  const journal = cutJournalFile("pi.jsonl", cutTurn);
  // Each judgement that fails waits its bound for the rows it fails, so they wait side by side.
  const [shown, paged, misplaced, whole] = await Promise.all([
    judgeCut(journal),
    judgeCutEarlier(journal),
    judgeCutEarlier(journal, [promptRow, replyRow, reminderRow, noticeRow, laterRow]),
    judgeCut(cutJournalFile("pi-whole.jsonl", cutRecords({ stopReason: "stop" }))),
  ]);
  expect(shown.map(({ kind, failures }) => [kind, failures])).toEqual([
    ["failed-reply notice", []],
  ]);
  expect(paged.map(({ kind, failures }) => [kind, failures])).toEqual([
    ["failed-reply notice", []],
    ["earlier turns", []],
  ]);
  const below = `drawn below ${reminderId}, not right after its reply's row a${cutAt}`;
  expect(misplaced.find(({ kind }) => kind === "failed-reply notice")?.failures).toEqual([
    `opening replay and its pages: ${below}`,
    `reload replay and its pages: ${below}`,
  ]);
  const unseen =
    "no native journal witness: the phase holds no reply that ended on an error for the notice to follow";
  const [report] = whole;
  expect(report?.failures).toEqual([unseen]);
  expect(report?.failureClasses).toEqual({ [unseen]: "unseen" });
}, 90_000);

test("The step-2 control's row in its table is what the checker reports of a head whose plugin sends no failed-reply notice, its missing frame unseen and its observations that did not settle unsettled, so that run ends control failed as expected, exit 3", async () => {
  const journal = cutJournalFile("pi.jsonl", cutTurn);
  const page = cutPage.filter((drawn) => drawn !== noticeRow);
  const sent = cutFrames.filter((each) => each !== noticeFrame);
  const reports = (
    await Promise.all([judgeCut(journal, page, sent), judgeCutEarlier(journal, page, sent)])
  ).flat();
  // The classes the verdict reads: beside main's view a missing frame leaves the run invalid
  // rather than drawn otherwise, and main's own unsettled observation keeps it from standing.
  const settle = {
    "the live observation did not settle while failed-reply notice failed": "unsettled",
    "the reload observation did not settle while failed-reply notice failed": "unsettled",
  } as const;
  expect(reports.map(({ phase, kind, failureClasses }) => [phase, kind, failureClasses])).toEqual([
    [
      "Oh My Pi continuation",
      "failed-reply notice",
      { "live: no matching frame": "unseen", "reload replay: no matching frame": "unseen" },
    ],
    ["Oh My Pi continuation", "settled conversation", settle],
    [
      "Oh My Pi, Load earlier turns",
      "failed-reply notice",
      {
        "opening replay and its pages: no matching frame": "unseen",
        "reload replay and its pages: no matching frame": "unseen",
      },
    ],
    ["Oh My Pi, Load earlier turns", "settled conversation", settle],
    ["Oh My Pi, Load earlier turns", "earlier turns", undefined],
  ]);
  const control = await readStepTwoControl(
    OLD_CLIENTS_STEP2_CONTROLS,
    "old-clients-step2-no-failed-reply-notice"
  );
  expect(
    runVerdict({ cases: reports, failures: [], browserErrors: [], proves: "head passed", control })
  ).toEqual({ verdict: "control failed as expected", exitCode: 3, failures: [] });
}, 90_000);

test("A phase whose reload never drew fails its case and its earlier turns unseen, with no observation, and its settle report unsettled", async () => {
  const reports = await judgeCutEarlier(
    cutJournalFile("pi.jsonl", cutTurn),
    cutPage,
    cutFrames,
    false
  );
  expect(
    reports.map(({ kind, failures, failureClasses }) => [kind, failures, failureClasses])
  ).toEqual([
    [
      "failed-reply notice",
      ["reload replay and its pages: no observation"],
      { "reload replay and its pages: no observation": "unseen" },
    ],
    [
      "settled conversation",
      ["the reload observation did not settle"],
      { "the reload observation did not settle": "unsettled" },
    ],
    [
      "earlier turns",
      ["reload replay: no observation"],
      { "reload replay: no observation": "unseen" },
    ],
  ]);
}, 90_000);

test("Beside main's view, a case whose frame never reached the head's page fails unseen, so the run is invalid proof, exit 2, and not drawn otherwise than main", async () => {
  const file = join(temporary(), "claude.jsonl");
  writeFileSync(file, `${JSON.stringify({ type: "attachment", uuid: "a1" })}\n`);
  const date = "Claude Code date context";
  const dated = claudeEvent("model-facing attachment (date)", date, 1);
  const notice = "Legion workspace notice";
  const sent = [
    eventFrame("e:a1", date, "Today's date is 2026-12-20."),
    eventFrame("e:n1", notice, "The notice."),
  ];
  const noticeDrawn = eventDrawn("e:n1", notice, "The notice.");
  const main = Object.assign(
    drawnTwice([eventDrawn("e:a1", date, "Today's date is 2026-12-20."), noticeDrawn], sent, sent),
    { errors: [] }
  );
  main.olderDispatch = true;
  main.recordsReference = true;
  const lacking = sent.slice(1);
  const view = drawnTwice([noticeDrawn], lacking, lacking);
  view.beside = main;
  const reports = await checkPhase({
    baseline: true,
    cases: [dated],
    journal: new Journal(file),
    mode: "frame",
    phase: "Claude Code native inputs",
    scope: (taken) => taken,
    view,
  });
  expect(reports.find(({ kind }) => kind === dated.kind)?.failureClasses).toEqual({
    "live: no matching frame": "unseen",
    "reload replay: no matching frame": "unseen",
  });
  expect(
    runVerdict({
      cases: reports,
      failures: [],
      browserErrors: [],
      main: { view: main, log: "" },
      proves: "drawn as main draws",
    })
  ).toEqual({ verdict: "invalid proof", exitCode: 2, failures: [] });
}, 90_000);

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
  // The merge base's web logs the probe's 409 as a console error at the probe's address.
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
  // Dispatch logs a refusal at INFO, which the head run refuses as dispatchLogRefusals does.
  expect(oldPluginRefusals([answered, frames].join("\n"), false, quiet)).toEqual([frames]);
  expect(oldPluginRefusals(probeAnswer, false, refused)).toEqual([probeAnswer]);
  // A reference run excuses as many of its session's history 409s as the page saw probe 409s.
  expect(oldPluginRefusals([answered, probeAnswer].join("\n"), true, refused)).toEqual([]);
  expect(oldPluginRefusals([probeAnswer, probeAnswer].join("\n"), true, refused)).toEqual([
    probeAnswer,
  ]);
  expect(oldPluginRefusals([probeAnswer, frames].join("\n"), true, refused)).toEqual([frames]);
  const elsewhere = request(history, "/api/v1/agents/another-session/stream/history", 409);
  expect(oldPluginRefusals(elsewhere, true, refused)).toEqual([elsewhere]);
  // No answer is excused where the browser's errors are not all the probe's 409s.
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

/**
 * A `ConversationPage` for `session` on a Playwright page that raises only the events the test
 * raises: a history probe's request, its answer and its console error, and the main frame's
 * navigation to a new document. At each of the step's reads of the probes in flight, the page
 * first takes the next of `arrivals`.
 */
function probedPage(session: string) {
  const origin = "http://127.0.0.1:41867";
  const probe = `${origin}/api/v1/agents/${session}/stream/history?before=probe`;
  const events = new EventEmitter();
  const mainFrame = {};
  const arrivals: (() => void)[] = [];
  class PolledPage extends ConversationPage {
    override historyProbesInFlight(): string[] {
      arrivals.shift()?.();
      return super.historyProbesInFlight();
    }
  }
  const view = new PolledPage(
    Object.assign(events, { mainFrame: () => mainFrame }) as unknown as Page,
    origin,
    new AbortController().signal
  );
  view.session = session;
  return {
    view,
    arrivals,
    probe,
    send: () => {
      const request = { url: () => probe, headers: () => ({}) };
      events.emit("request", request);
      return request;
    },
    navigate: () => events.emit("framenavigated", mainFrame),
    answer: (request: object, status: number) =>
      events.emit("response", { url: () => probe, status: () => status, request: () => request }),
    consoleError: () =>
      events.emit("console", { type: () => "error", location: () => ({ url: probe }) }),
  };
}

test("The older Codex host's step reads Dispatch's log only once the page's document recorded every history probe it sent, and names a probe still owed at its bound", async () => {
  const session = "33966982-53a2-4130-952b-c87843be7ac8";
  const line = (status: number) =>
    `level=INFO msg="dispatch: request" method=GET route=/api/v1/agents/{session_id}/stream/history path=/api/v1/agents/${session}/stream/history caller_kind=user status=${status} elapsed_ms=2002`;
  const signal = new AbortController().signal;
  // The first document sends a probe, which Dispatch logs 200 and the reload abandons with no
  // answer and no failure, and the reloaded document sends its own, which Dispatch answers 409.
  // At the step's reads the page records nothing, then that answer, then its console error, as
  // Dispatch writes a refusal of its own that only a read after the wait finds.
  const early = probedPage(session);
  early.send();
  early.navigate();
  const reloaded = early.send();
  const later = 'level=ERROR msg="dispatch: agent stream relay failed" error="closed"';
  const log = [line(200), line(409)];
  early.arrivals.push(
    () => {},
    () => early.answer(reloaded, 409),
    () => {
      early.consoleError();
      log.push(later);
    }
  );
  expect(
    await settledOldPluginRefusals(async () => log.join("\n"), true, early.view, 5000, signal)
  ).toEqual({ refused: [later], owed: [] });
  // The page recorded both before the step reads the log.
  const late = probedPage(session);
  late.answer(late.send(), 409);
  late.consoleError();
  expect(
    await settledOldPluginRefusals(async () => line(409), true, late.view, 5000, signal)
  ).toEqual({ refused: [], owed: [] });
  // At the bound, here one already past, the step names a probe still unanswered and counts the
  // answers whose console error never came; each fails it, and the 409 it would excuse stays refused.
  const silent = probedPage(session);
  silent.send();
  expect(
    await settledOldPluginRefusals(async () => line(409), true, silent.view, 0, signal)
  ).toEqual({
    refused: [line(409)],
    owed: [`the history probe ${silent.probe} has no answer and no failure`],
  });
  const mute = probedPage(session);
  mute.answer(mute.send(), 409);
  expect(await settledOldPluginRefusals(async () => line(409), true, mute.view, 0, signal)).toEqual(
    {
      refused: [line(409)],
      owed: ["history probe answers of 400 or more with no console error: 1"],
    }
  );
  // The first document's probe is answered 409 once the reloaded document began, so no console
  // error of it ever comes: the step names nothing owed of it, even at its bound, and that answer,
  // with no console error beside it, excuses no line.
  const abandoned = probedPage(session);
  const first = abandoned.send();
  abandoned.navigate();
  const second = abandoned.send();
  abandoned.answer(first, 409);
  abandoned.answer(second, 409);
  abandoned.consoleError();
  const both = [line(409), line(409)];
  expect(
    await settledOldPluginRefusals(async () => both.join("\n"), true, abandoned.view, 0, signal)
  ).toEqual({ refused: both, owed: [] });
});

/**
 * A `ConversationPage` for `session` on a Playwright page whose thread holds an enabled "Load
 * earlier turns" and the routes the view adds. A press of it reads the history page before
 * `cursor` as Chromium did in a run where the page's own response kept no body: a route the view
 * added answers it from `fetched`, the driver's own fetch of it, and the page's `Response` then
 * fails to read. Each fulfilled answer joins `fulfilled`, and the thread draws one row per frame
 * it holds.
 */
function pagedView(
  session: string,
  cursor: string,
  fetched:
    | { body: () => Promise<Buffer>; headers: Record<string, string> }
    | readonly { body: () => Promise<Buffer>; headers: Record<string, string> }[]
) {
  const origin = "http://127.0.0.1:41867";
  const address = `${origin}/api/v1/agents/${session}/stream/history?before=${encodeURIComponent(cursor)}`;
  const events = new EventEmitter();
  const routes: [(url: URL) => boolean, (route: unknown) => Promise<void>][] = [];
  const fulfilled: { body: Buffer; headers: Record<string, string>; status: number }[] = [];
  let rows = 3;
  const answers = "body" in fetched ? [fetched] : fetched;
  let current = answers[0];
  const route = {
    request: () => ({ url: () => address }),
    fetch: async () => {
      const answer = current;
      if (answer === undefined) throw new Error("no fetched answer");
      return { status: () => 200, headers: () => answer.headers, body: answer.body };
    },
    fulfill: async (answer: { body: Buffer; headers: Record<string, string>; status: number }) => {
      fulfilled.push(answer);
      rows += blocks(readObject(answer.body.toString("utf8")).frames).length;
    },
    abort: async () => {},
  };
  const button = {
    isVisible: async () => true,
    isEnabled: async () => true,
    click: async () => {
      for (const fetched of answers) {
        current = fetched;
        for (const [matches, answer] of routes) if (matches(new URL(address))) await answer(route);
        events.emit("response", {
          url: () => address,
          status: () => 200,
          request: () => route.request(),
          json: () => Promise.reject(new Error("No data found for resource with given identifier")),
        });
      }
    },
  };
  const thread = { getByRole: () => button, locator: () => ({ count: async () => rows }) };
  const page = Object.assign(events, {
    mainFrame: () => ({}),
    getByTestId: () => thread,
    route: async (matches: (url: URL) => boolean, answer: (route: unknown) => Promise<void>) => {
      routes.push([matches, answer]);
    },
  });
  const view = new ConversationPage(page as unknown as Page, origin, new AbortController().signal);
  view.session = session;
  return { view, fulfilled, origin, routes };
}

test("A history page whose body the driver cannot read fails the press of Load earlier turns rather than reading as the session's start", async () => {
  const session = "1754ef89-94c2-43ff-a478-bb923d50baa1";
  const lost = pagedView(session, "1797712199929:tie.sig", {
    body: () => Promise.reject(new Error("the fetch's body is gone")),
    headers: { "content-type": "application/json" },
  });
  await lost.view.routeHistoryPages();
  await expect(lost.view.loadEarlier()).rejects.toThrow(
    "Load earlier turns: the page's body could not be read"
  );
  const garbled = pagedView(session, "1797712199929:tie.sig", {
    body: async () => Buffer.from("<html>"),
    headers: { "content-type": "text/html" },
  });
  await garbled.view.routeHistoryPages();
  await expect(garbled.view.loadEarlier()).rejects.toThrow(
    "Load earlier turns: the page's body could not be read"
  );
  expect(garbled.view.pages).toEqual([{ bodyRead: false, earlier: false, frames: 0, status: 200 }]);
  // A 200 body of JSON that is no page of this session's turns names no start either.
  for (const text of [
    "null",
    "[]",
    '{"frames":[]}',
    JSON.stringify({ frames: [], kind: "history", session_id: "another-session", v: 1 }),
  ]) {
    const empty = pagedView(session, "1797712199929:tie.sig", {
      body: async () => Buffer.from(text),
      headers: { "content-type": "application/json" },
    });
    await empty.view.routeHistoryPages();
    await expect(empty.view.loadEarlier()).rejects.toThrow(
      "Load earlier turns: the page's body could not be read"
    );
  }
});

test("The driver captures each history page from the bytes Dispatch sent before the thread gets them, though the page's own response keeps no body, and routes no other request", async () => {
  const session = "1754ef89-94c2-43ff-a478-bb923d50baa1";
  const frames = [
    { kind: "message", message: { at: 1, id: "u:first", parts: [], role: "user" } },
    { kind: "message", message: { at: 2, id: "e:second", parts: [], role: "event" } },
  ];
  const body = Buffer.from(
    JSON.stringify({
      earlier: "1797712170162:tie.sig",
      frames,
      kind: "history",
      session_id: session,
      v: 1,
    })
  );
  const { view, fulfilled, origin, routes } = pagedView(session, "1797712199929:tie.sig", {
    body: async () => body,
    headers: {
      "content-encoding": "gzip",
      "content-type": "application/json",
      "transfer-encoding": "chunked",
      vary: "Accept-Encoding",
    },
  });
  await view.routeHistoryPages();
  expect(await view.loadEarlier()).toBe(true);
  expect(view.pages).toEqual([{ bodyRead: true, earlier: true, frames: 2, status: 200 }]);
  expect(view.frames).toEqual(frames.map((frame) => ({ frame, mode: "page" })));
  // The thread gets the bytes the driver read, without the encoding its fetch already undid.
  expect(fulfilled).toEqual([
    { body, headers: { "content-type": "application/json", vary: "Accept-Encoding" }, status: 200 },
  ]);
  const [matches] = routes[0] ?? [];
  const history = `${origin}/api/v1/agents/${session}/stream/history`;
  expect(
    [
      `${history}?before=probe`,
      `${history}`,
      `http://127.0.0.1:9/api/v1/agents/${session}/stream/history?before=1%3Atie.sig`,
      `${origin}/api/v1/agents/${session}/messages?before=1%3Atie.sig`,
      `${history}?before=1%3Atie.sig`,
    ].map((address) => matches?.(new URL(address)))
  ).toEqual([false, false, false, false, true]);
});

test("An image piece fetched beside a history page is not the page that Load earlier turns read", async () => {
  const session = "1754ef89-94c2-43ff-a478-bb923d50baa1";
  const image = Buffer.from(
    JSON.stringify({
      v: 1,
      kind: "history",
      session_id: session,
      frames: [],
      image: { data: "QUJD" },
    })
  );
  const frame = {
    kind: "message",
    message: { at: 1, id: "u:first", parts: [], role: "user" },
  };
  const page = Buffer.from(
    JSON.stringify({
      v: 1,
      kind: "history",
      session_id: session,
      frames: [frame],
      earlier: "1797712170162:tie.sig",
    })
  );
  const { view, fulfilled } = pagedView(
    session,
    "1797712199929:tie.sig",
    [image, page].map((body) => ({
      body: async () => body,
      headers: { "content-type": "application/json" },
    }))
  );
  await view.routeHistoryPages();
  expect(await view.loadEarlier()).toBe(true);
  expect(view.pages).toEqual([{ bodyRead: true, earlier: true, frames: 1, status: 200 }]);
  expect(view.frames).toEqual([{ frame, mode: "page" }]);
  expect(fulfilled.map(({ body }) => body)).toEqual([image, page]);
});

/** happy-dom, the DOM Dispatch's web tests draw on, from that package's own install. */
const happyDom: {
  Window: new () => {
    document: Document;
    Element: typeof Element;
    HTMLElement: typeof HTMLElement;
    happyDOM: { close: () => Promise<void> };
  };
} = createRequire(new URL("../../../packages/dispatch/package.json", import.meta.url))("happy-dom");

/**
 * The rows `ConversationPage.rows` reads of a thread of three turns whose second, `a2`, stands in
 * its held form, on happy-dom's DOM standing for the page's. Scrolled into view, `a2` is drawn in
 * full with its reasoning folded, in its held form's place or, with `elsewhere`, below the third
 * turn, and a click of its fold opens it. `fold` sets up that fold, and `pointer` answers what
 * the pointer finds at a point: by default a part of the fold. `bound` is the read's bound in
 * ms, which the page function keeps on the page's own clock, so a case that must reach it waits
 * that long.
 */
async function readHeld({
  elsewhere = false,
  fold = () => {},
  pointer = (toggle) => toggle.firstElementChild,
  bound = 5000,
}: {
  elsewhere?: boolean;
  fold?: (toggle: HTMLElement) => void;
  pointer?: (toggle: HTMLElement, document: Document) => Element | null;
  bound?: number;
} = {}): Promise<Row[]> {
  const window = new happyDom.Window();
  const { document } = window;
  // The page function's own globals, which Bun has none of.
  const globals = globalThis as { HTMLElement?: typeof HTMLElement };
  globals.HTMLElement = window.HTMLElement;
  try {
    document.body.innerHTML = [
      '<div data-testid="agent-thread">',
      '<div data-message-id="a1" data-testid="agent-message-assistant"><div class="dispatch-markdown">first</div></div>',
      '<div data-message-id="a2" data-testid="agent-message-assistant" data-turn-held=""><div><p>Reasoning</p><div data-markdown-held="true" data-markdown-pending="true">reasoned</div></div><div data-markdown-pending="true">second</div></div>',
      '<div data-message-id="a3" data-testid="agent-message-assistant"><div class="dispatch-markdown">third</div></div>',
      "</div>",
    ].join("");
    const root = document.querySelector('[data-testid="agent-thread"]') as HTMLElement;
    const heldForm = document.querySelector('[data-message-id="a2"]') as HTMLElement;
    const drawn = document.createElement("div");
    drawn.setAttribute("data-message-id", "a2");
    drawn.setAttribute("data-testid", "agent-message-assistant");
    drawn.innerHTML =
      '<button data-testid="agent-reasoning-toggle" aria-expanded="false"><span>Thinking</span></button><div class="dispatch-markdown">second</div>';
    const toggle = drawn.querySelector("button") as HTMLElement;
    toggle.addEventListener("click", () => {
      toggle.setAttribute("aria-expanded", "true");
      const reasoning = document.createElement("div");
      reasoning.setAttribute("data-testid", "agent-reasoning");
      reasoning.innerHTML = '<div class="dispatch-markdown">reasoned</div>';
      toggle.after(reasoning);
    });
    fold(toggle);
    Object.assign(document, { elementFromPoint: () => pointer(toggle, document) });
    heldForm.scrollIntoView = () => {
      if (!elsewhere) return heldForm.replaceWith(drawn);
      heldForm.remove();
      root.append(drawn);
    };
    const thread = {
      evaluate: (read: (root: Element, arg: unknown) => unknown, arg: unknown) => read(root, arg),
      // No fold of a turn drawn at the opening is closed, so the browser's clicks find none.
      getByTestId: () => ({ and: () => ({ count: async () => 0 }) }),
      locator: () => ({}),
    };
    const view = new ConversationPage(
      Object.assign(new EventEmitter(), { getByTestId: () => thread }) as unknown as Page,
      "http://127.0.0.1:41867",
      new AbortController().signal
    );
    const budget = { signal: new AbortController().signal, remaining: () => bound };
    return await view.rows(budget, false, new Set());
  } finally {
    delete globals.HTMLElement;
    await window.happyDOM.close();
  }
}

test("A turn read from its held form must be drawn in full where its held form stood among the thread's turns, or the read fails naming it", async () => {
  const rows = await readHeld();
  expect(rows.map(({ id }) => id)).toEqual(["a1", "a2", "a3"]);
  expect(rows[1]?.reasoning).toEqual(["reasoned"]);
  await expect(readHeld({ elsewhere: true })).rejects.toThrow(
    "The thread's turn a2 drew away from the place its held form held among the thread's turns"
  );
});

test("A held turn's fold opens only once a person could click it, or the read fails at its bound naming the turn and the check", async () => {
  const refused = (check: string) =>
    `A fold of the thread's turn a2 still failed, at the read's bound, the check Playwright waits on before a click: that it ${check}`;
  await expect(
    readHeld({ bound: 50, fold: (toggle) => Object.assign(toggle, { getClientRects: () => [] }) })
  ).rejects.toThrow(refused("is visible"));
  await expect(
    readHeld({ bound: 50, fold: (toggle) => toggle.setAttribute("disabled", "") })
  ).rejects.toThrow(refused("is enabled"));
  await expect(
    readHeld({ bound: 50, fold: (toggle) => toggle.setAttribute("aria-disabled", "true") })
  ).rejects.toThrow(refused("is enabled"));
  // Another turn covers the fold's centre.
  await expect(
    readHeld({
      bound: 50,
      pointer: (_toggle, document) => document.querySelector('[data-message-id="a3"]'),
    })
  ).rejects.toThrow(refused("takes the pointer"));
  // The fold itself under the pointer, as well as a part of it, takes the click.
  expect((await readHeld({ pointer: (toggle) => toggle }))[1]?.reasoning).toEqual(["reasoned"]);
  // A fold hidden at its first check, as a call's fold is inside a run of calls until the run
  // opens, is waited on, and clicked once it shows.
  const shownLater = (toggle: HTMLElement) => {
    let checks = 0;
    Object.assign(toggle, {
      getClientRects: () => (checks++ === 0 ? [] : [toggle.getBoundingClientRect()]),
    });
  };
  expect((await readHeld({ fold: shownLater }))[1]?.reasoning).toEqual(["reasoned"]);
});

test("A turn drawn in full after the browser's clicks looked, with a fold the read opens still closed, is opened before it is read", async () => {
  const window = new happyDom.Window();
  const { document } = window;
  const globals = globalThis as { HTMLElement?: typeof HTMLElement };
  globals.HTMLElement = window.HTMLElement;
  try {
    // Two long event rows drawn with their folds closed, e:1 a case's: the read opens each, as it
    // opens every event's fold, once it has kept what each closed fold drew.
    const event = (id: string) =>
      `<div data-message-id="${id}" data-testid="agent-message-event"><p data-testid="agent-event-source">Claude Code skill list change:</p><div data-testid="agent-event-body">${id} preview…</div><button data-testid="agent-event-toggle" aria-expanded="false"><span>Show full event</span></button></div>`;
    document.body.innerHTML = `<div data-testid="agent-thread">${event("e:1")}${event("e:2")}</div>`;
    const root = document.querySelector('[data-testid="agent-thread"]') as HTMLElement;
    let pointed: Element | null = null;
    Object.assign(document, { elementFromPoint: () => pointed });
    for (const toggle of root.querySelectorAll<HTMLElement>('[data-testid="agent-event-toggle"]')) {
      toggle.scrollIntoView = () => {
        pointed = toggle.firstElementChild;
      };
      toggle.addEventListener("click", () => {
        toggle.setAttribute("aria-expanded", "true");
        const body = toggle.parentElement?.querySelector('[data-testid="agent-event-body"]');
        if (body)
          body.textContent = `${toggle.parentElement?.getAttribute("data-message-id")} whole body`;
      });
    }
    const thread = {
      evaluate: (read: (root: Element, arg: unknown) => unknown, arg: unknown) => read(root, arg),
      // The browser's clicks found no closed fold: the view drew both rows after they looked.
      getByTestId: () => ({ and: () => ({ count: async () => 0 }) }),
      locator: () => ({}),
    };
    const view = new ConversationPage(
      Object.assign(new EventEmitter(), { getByTestId: () => thread }) as unknown as Page,
      "http://127.0.0.1:41867",
      new AbortController().signal
    );
    const budget = { signal: new AbortController().signal, remaining: () => 5000 };
    const rows = await view.rows(budget, false, new Set(["e:1"]));
    expect(
      rows.map(({ id, event, foldedBody }) => [id, event.body, event.expanded, foldedBody])
    ).toEqual([
      ["e:1", "e:1 whole body", "true", "e:1 preview…"],
      ["e:2", "e:2 whole body", "true", "e:2 preview…"],
    ]);
  } finally {
    delete globals.HTMLElement;
    await window.happyDOM.close();
  }
});

/**
 * The rows `ConversationPage.rows` reads, with `expandTools` and `eventIds`, of a thread drawn as
 * `html` on happy-dom's DOM, with what the page's `hidden` hides drawn as Chromium draws it, with
 * no client rects; the thread as it stands after the read is `after`. A press of a fold does what
 * the view's does: a run's toggle shows the boxes it controls, an event's draws the body its
 * `data-body` holds in the element it controls, a call's `result` control draws its `data-result`
 * and the raw arguments' toggle, whose press draws the control's `data-args`. The pointer finds
 * the fold last scrolled into view, and `bound` is the read's bound in ms.
 */
async function readDrawn(
  html: string,
  expandTools: boolean,
  eventIds: ReadonlySet<string>,
  bound = 5000
): Promise<{ rows: Row[]; after: string }> {
  const window = new happyDom.Window();
  const { document } = window;
  const globals = globalThis as { HTMLElement?: typeof HTMLElement };
  globals.HTMLElement = window.HTMLElement;
  const elements = window.Element.prototype;
  const rects = elements.getClientRects;
  elements.getClientRects = function (this: Element) {
    return this.closest("[hidden]") === null ? rects.call(this) : ([] as unknown as DOMRectList);
  };
  let pointed: Element | null = null;
  elements.scrollIntoView = function (this: Element) {
    pointed = this;
  };
  Object.assign(document, { elementFromPoint: () => pointed });
  try {
    document.body.innerHTML = html;
    const root = document.querySelector('[data-testid="agent-thread"]') as HTMLElement;
    root.addEventListener("click", (event) => {
      const target = event.target;
      const fold = target instanceof window.HTMLElement ? target.closest("button") : null;
      if (fold === null || fold.getAttribute("aria-expanded") !== "false") return;
      fold.setAttribute("aria-expanded", "true");
      const controlled = (fold.getAttribute("aria-controls") ?? "")
        .split(" ")
        .flatMap((id) => document.getElementById(id) ?? []);
      switch (fold.getAttribute("data-testid")) {
        case "agent-tool-group-toggle":
          for (const box of controlled) box.removeAttribute("hidden");
          break;
        case "agent-event-toggle":
          for (const body of controlled) {
            body.setAttribute("data-testid", "agent-event-body");
            body.textContent = fold.getAttribute("data-body");
          }
          break;
        case "agent-tool-result-toggle": {
          const answer = document.createElement("div");
          answer.setAttribute("data-testid", "agent-tool-result");
          answer.textContent = fold.getAttribute("data-result");
          const raw = document.createElement("button");
          raw.setAttribute("aria-expanded", "false");
          raw.setAttribute("data-args", fold.getAttribute("data-args") ?? "");
          raw.setAttribute("data-testid", "agent-tool-raw-toggle");
          raw.textContent = "Show raw arguments";
          const args = document.createElement("div");
          args.setAttribute("data-slot", "tool-fallback-args");
          args.append(raw);
          const opened = document.createElement("div");
          opened.setAttribute("data-slot", "tool-fallback-content");
          opened.append(answer, args);
          fold.closest('[data-testid="agent-tool-call"]')?.append(opened);
          break;
        }
        case "agent-tool-raw-toggle": {
          const args = document.createElement("pre");
          args.textContent = fold.getAttribute("data-args");
          fold.after(args);
          break;
        }
      }
    });
    // The browser's clicks find no closed fold here: the page's own open each.
    const none = { count: async () => 0 };
    const thread = {
      evaluate: (read: (root: Element, arg: unknown) => unknown, arg: unknown) => read(root, arg),
      getByTestId: () => ({ and: () => none, locator: () => none }),
      locator: () => ({}),
    };
    const view = new ConversationPage(
      Object.assign(new EventEmitter(), { getByTestId: () => thread }) as unknown as Page,
      "http://127.0.0.1:41867",
      new AbortController().signal
    );
    const budget = { signal: new AbortController().signal, remaining: () => bound };
    const rows = await view.rows(budget, expandTools, eventIds);
    return { rows, after: root.innerHTML };
  } finally {
    delete globals.HTMLElement;
    await window.happyDOM.close();
  }
}

/** A subagent's row as `activity-rows.tsx` draws it, its words a press that opens its transcript,
 *  and after them `after`. */
const subagentRow = (id: string, title: string, state: string, word: string, after = "") =>
  `<div data-state="${state}" data-subagent-id="${id}" data-testid="agent-subagent-row"><button type="button"><svg aria-hidden="true"></svg><span class="shrink-0 font-semibold">Subagent</span> <span class="truncate" title="${title}">${title}</span> <span data-state="${state}" data-testid="agent-subagent-state"><svg aria-hidden="true"></svg>${word}</span> <span aria-hidden="true">›</span></button>${after}</div>`;

/** A call's own `result` control, which opens `result` and the call's raw arguments `args`. */
const resultControl = (result: string, args: string) =>
  ` <button aria-expanded="false" data-args='${args}' data-result="${result}" data-testid="agent-tool-result-toggle">result<span><svg aria-hidden="true"></svg></span></button>`;

test("A to-do update's row and a subagent start's rows are read by their own test ids, each naming its call, what calls it and what it did, and the result its own control opens", async () => {
  const call = (id: string, kind: string, status: string, row: string) =>
    `<div data-kind="${kind}" data-status="${status}" data-testid="agent-tool-call" data-tool-call-id="${id}">${row}</div>`;
  const planRow = (words: string) =>
    `<div data-testid="agent-plan-row"><svg aria-hidden="true"></svg><span class="shrink-0"><span class="font-semibold">To-do</span> ·</span> ${words}</div>`;
  const html = [
    '<div data-testid="agent-thread"><div data-message-id="a1" data-testid="agent-message-assistant">',
    call(
      "p1",
      "plan",
      "completed",
      planRow('<span class="truncate" title="Read the notes done">"Read the notes" done</span>')
    ),
    call(
      "p2",
      "plan",
      "failed",
      planRow(
        `<span class="shrink-0">failed</span>${resultControl("Error: no such entry", '{"todos":[]}')}`
      )
    ),
    call(
      "s1",
      "subagent",
      "completed",
      subagentRow(
        "c1",
        "Count the files",
        "running",
        "running",
        resultControl("Started 1 subagent.", '{"description":"Count the files"}')
      )
    ),
    call(
      "s2",
      "subagent",
      "completed",
      `<div data-testid="agent-subagent-call"><svg aria-hidden="true"></svg><span class="min-w-0"><span class="font-semibold">task</span> · started 2 subagents</span>${resultControl("Started 2 subagents.", '{"tasks":2}')}</div><div class="flex flex-col pl-6">${subagentRow("c2", "Read the notes", "completed", "done")}${subagentRow("c3", "Count the files", "running", "running")}</div>`
    ),
    "</div></div>",
  ].join("");
  const { rows } = await readDrawn(html, true, new Set());
  expect(rows.map(({ id, tools }) => [id, tools])).toEqual([
    [
      "a1",
      [
        {
          callId: "p1",
          name: "To-do",
          title: '"Read the notes" done',
          args: "",
          output: "",
          form: [],
        },
        {
          callId: "p2",
          name: "To-do",
          title: "failed",
          args: '{"todos":[]}',
          output: "Error: no such entry",
          form: [],
        },
        {
          callId: "s1",
          name: "Subagent",
          title: "Count the files",
          args: '{"description":"Count the files"}',
          output: "Started 1 subagent.",
          form: [],
        },
        {
          callId: "s2",
          name: "task",
          title: "started 2 subagents",
          args: '{"tasks":2}',
          output: "Started 2 subagents.",
          form: [],
        },
      ],
    ],
  ]);
});

/** A thread whose run of two subagent calls, across two turns, holds a notice tied to one of its
 *  children, folded, and a notice outside the run after it, as the view draws them. */
const foldedRun = [
  '<div data-testid="agent-thread">',
  '<div data-message-id="a1" data-testid="agent-message-assistant"><div data-slot="tool-group" data-testid="agent-tool-group"><button aria-controls="run-0 run-1 run-2" aria-expanded="false" data-testid="agent-tool-group-toggle">Started 2 subagents · 1 notice from Oh My Pi background result<span><svg aria-hidden="true"></svg></span></button><span>1 running · 1 done</span></div>',
  `<div data-slot="tool-group-content" hidden id="run-0"><div data-kind="subagent" data-testid="agent-tool-call" data-tool-call-id="s1">${subagentRow("c1", "Count the files", "running", "running")}</div></div></div>`,
  `<div data-message-id="a2" data-testid="agent-message-assistant"><div data-slot="tool-group-content" hidden id="run-1"><div data-kind="subagent" data-testid="agent-tool-call" data-tool-call-id="s2">${subagentRow("c2", "Read the notes", "completed", "done")}</div></div></div>`,
  '<div data-event-kind="notice" data-message-id="e:n1" data-testid="agent-message-event"><div data-slot="tool-group-content" hidden id="run-2"><div><span data-testid="agent-event-source">Oh My Pi background result:</span><span class="truncate">Read the notes: 3 files</span><button aria-controls="b1" aria-expanded="false" data-body="Read the notes: 3 files&#10;notes/a.md" data-testid="agent-event-toggle">Show notice</button></div><div id="b1"></div></div></div>',
  '<div data-event-kind="notice" data-message-id="e:n2" data-testid="agent-message-event"><div><span data-testid="agent-event-source">Oh My Pi runtime:</span><span class="truncate">The system prompt changed.</span><button aria-controls="b2" aria-expanded="false" data-body="The system prompt changed." data-testid="agent-event-toggle">Show notice</button></div><div id="b2"></div></div>',
  "</div>",
].join("");

test("A member of a folded run is read in its place by its id, with its run and its own folds left closed, while the read opens a notice outside it, whose words the view draws only behind its fold", async () => {
  const { rows, after } = await readDrawn(foldedRun, false, new Set(), 2000);
  expect(
    rows.map(({ id, event, foldedBody, tools }) => [
      id,
      event,
      foldedBody,
      tools.map(({ callId, name }) => [callId, name]),
    ])
  ).toEqual([
    ["a1", { source: null, body: null, expanded: null }, undefined, [["s1", ""]]],
    ["a2", { source: null, body: null, expanded: null }, undefined, [["s2", ""]]],
    ["e:n1", { source: null, body: null, expanded: "false" }, undefined, []],
    [
      "e:n2",
      { source: "Oh My Pi runtime:", body: "The system prompt changed.", expanded: "true" },
      "",
      [],
    ],
  ]);
  expect(after).toContain('aria-expanded="false" data-testid="agent-tool-group-toggle"');
});

test("A read of a case's event opens the runs that can hide it first, so a notice a folded run holds is read whole, from a fold that drew none of its body", async () => {
  const { rows } = await readDrawn(foldedRun, false, new Set(["e:n1"]), 2000);
  expect(
    rows.map(({ id, event, foldedBody, tools }) => [
      id,
      event,
      foldedBody,
      tools.map(({ callId, name, title }) => [callId, name, title]),
    ])
  ).toEqual([
    [
      "a1",
      { source: null, body: null, expanded: null },
      undefined,
      [["s1", "Subagent", "Count the files"]],
    ],
    [
      "a2",
      { source: null, body: null, expanded: null },
      undefined,
      [["s2", "Subagent", "Read the notes"]],
    ],
    [
      "e:n1",
      {
        source: "Oh My Pi background result:",
        body: "Read the notes: 3 files\nnotes/a.md",
        expanded: "true",
      },
      "",
      [],
    ],
    [
      "e:n2",
      { source: "Oh My Pi runtime:", body: "The system prompt changed.", expanded: "true" },
      "",
      [],
    ],
  ]);
});

/** A picture's state as the web draws it (`AgentImage`): its `img` still loading, its bytes still
 *  on their way, or its bytes failed. */
type PictureState = "loading" | "fetching" | "failed";
const pictureSlots: Record<PictureState, string> = {
  loading:
    '<div data-slot="image-preview"><div data-slot="image-preview-loading"></div><img alt="PNG"></div>',
  fetching:
    '<div data-slot="image-generating"><span class="sr-only">Loading the image…</span></div>',
  failed:
    '<div data-slot="image-generating"><span class="text-xs">Could not load the image.</span></div>',
};

/**
 * The rows `ConversationPage.rows` reads of a thread of three turns whose second, `a2`, stands in
 * its held form, on happy-dom's DOM standing for the page's. Scrolled into view, `a2` is drawn in
 * full with one picture in state `picture`; `redrawAt` ms later it is drawn again as a new
 * element whose picture loads anew, and `loadAt` ms after the first draw the picture of the
 * element drawn then loads. `bound` is the read's bound in ms. The read waits on real time in
 * the page function, so the picture loads that long after in real time.
 */
async function readHeldPicture({
  picture,
  redrawAt,
  loadAt,
  bound = 5000,
}: {
  picture: PictureState;
  redrawAt?: number;
  loadAt?: number;
  bound?: number;
}): Promise<Row[]> {
  const window = new happyDom.Window();
  const { document } = window;
  const globals = globalThis as { HTMLElement?: typeof HTMLElement };
  globals.HTMLElement = window.HTMLElement;
  const timers: ReturnType<typeof setTimeout>[] = [];
  try {
    document.body.innerHTML = [
      '<div data-testid="agent-thread">',
      '<div data-message-id="a1" data-testid="agent-message-assistant"><div class="dispatch-markdown">first</div></div>',
      '<div data-message-id="a2" data-testid="agent-message-assistant" data-turn-held=""><div data-markdown-pending="true">second</div></div>',
      '<div data-message-id="a3" data-testid="agent-message-assistant"><div class="dispatch-markdown">third</div></div>',
      "</div>",
    ].join("");
    const root = document.querySelector('[data-testid="agent-thread"]') as HTMLElement;
    const turn = (state: PictureState) => {
      const node = document.createElement("div");
      node.setAttribute("data-message-id", "a2");
      node.setAttribute("data-testid", "agent-message-assistant");
      node.innerHTML = `<div class="dispatch-markdown">second</div><div data-testid="agent-image">${pictureSlots[state]}</div>`;
      return node;
    };
    let drawn = turn(picture);
    const heldForm = document.querySelector('[data-message-id="a2"]') as HTMLElement;
    heldForm.scrollIntoView = () => {
      heldForm.replaceWith(drawn);
      if (redrawAt !== undefined) {
        timers.push(
          setTimeout(() => {
            const again = turn("loading");
            drawn.replaceWith(again);
            drawn = again;
          }, redrawAt)
        );
      }
      if (loadAt !== undefined) {
        timers.push(
          setTimeout(() => {
            const holder = drawn.querySelector('[data-testid="agent-image"]') as HTMLElement;
            holder.innerHTML = '<div data-slot="image-preview"><img alt="PNG"></div>';
            Object.defineProperties(holder.querySelector("img"), {
              complete: { value: true },
              naturalWidth: { value: 1 },
            });
          }, loadAt)
        );
      }
    };
    const thread = {
      evaluate: (read: (root: Element, arg: unknown) => unknown, arg: unknown) => read(root, arg),
      getByTestId: () => ({ and: () => ({ count: async () => 0 }) }),
      locator: () => ({}),
    };
    const view = new ConversationPage(
      Object.assign(new EventEmitter(), { getByTestId: () => thread }) as unknown as Page,
      "http://127.0.0.1:41867",
      new AbortController().signal
    );
    const budget = { signal: new AbortController().signal, remaining: () => bound };
    return await view.rows(budget, false, new Set());
  } finally {
    for (const timer of timers) clearTimeout(timer);
    delete globals.HTMLElement;
    await window.happyDOM.close();
  }
}

test("A drawn turn's picture is read once it has loaded, however long that takes, and a turn drawn again as a new element waits on its new element's picture", async () => {
  // Past the 2 s a fixed settle gave the picture from the new element's draw.
  const redrawn = await readHeldPicture({ picture: "loading", redrawAt: 300, loadAt: 2_500 });
  expect(redrawn.map(({ id, pictures }) => [id, pictures])).toEqual([
    ["a1", []],
    ["a2", [true]],
    ["a3", []],
  ]);
  // Bytes still on their way are a picture still loading too.
  expect((await readHeldPicture({ picture: "fetching", loadAt: 200 }))[1]?.pictures).toEqual([
    true,
  ]);
});

test("A drawn turn whose picture failed is read at once in its failed state, and one still loading at the read's bound fails the read naming its turn", async () => {
  expect((await readHeldPicture({ picture: "failed", bound: 500 }))[1]?.pictures).toEqual([false]);
  await expect(readHeldPicture({ picture: "loading", bound: 300 })).rejects.toThrow(
    "Timed out waiting for the pictures of the thread's turn a2 to load"
  );
});

test("The older Codex host's step counts frames with a tool call that names no kind or a result that names no status, which the merge base's host writes and the head's never does, from a host built from the merge base", () => {
  const mergeBase = "41c4cb205bd10c29ca5af3219fbe3de985dc4195";
  const host = { revision: mergeBase, mergeBase };
  // Two frames of the merge base's packages/claude-envoy/tests/fixtures/codex/conversation-kinds.frames.json,
  // copied, since CI's checkout does not hold that commit.
  const olderCall: Fields = {
    kind: "message",
    message: {
      at: 1794614358668,
      id: "fc_20",
      parts: [
        {
          argsText: '{\n  "cmd": "echo step"\n}',
          toolCallId: "call_20",
          toolName: "exec_command",
          type: "tool-call",
        },
      ],
      role: "assistant",
      streaming: false,
    },
    seq: 1794614360000067,
    v: 1,
    publishedAt: 1794614360000,
  };
  const olderResult: Fields = {
    kind: "tool-result",
    result: {
      at: 1794614358858,
      isError: false,
      output:
        "Chunk ID: 26f548\nWall time: 0.0000 seconds\nProcess exited with code 0\nOriginal token count: 2\nOutput:\nstep\n",
      toolCallId: "call_20",
      toolName: "exec_command",
    },
    seq: 1794614360000070,
    v: 1,
    publishedAt: 1794614360000,
  };
  const older = oldHostWitness(
    [{ frame: olderCall, mode: "frame" }],
    [{ frame: olderResult, mode: "replay" }],
    host
  );
  expect(older.failures).toEqual([]);
  expect(older.shaped).toEqual({ live: ["fc_20"], replay: ["call_20"] });
  // The head's host names every call's kind and every result's status in the frames its own test
  // reads, which hold both.
  const headFrames = blocks(JSON.parse(readFileSync(codexFixtureFrames, "utf8")));
  const calls = headFrames.flatMap((frame) =>
    frame.kind === "message"
      ? blocks(fields(frame.message).parts).filter((part) => part.type === "tool-call")
      : []
  );
  expect(calls.length).toBeGreaterThan(0);
  expect(headFrames.filter((frame) => frame.kind === "tool-result").length).toBeGreaterThan(0);
  const head = oldHostWitness(
    headFrames.map((frame): Wire => ({ frame, mode: "frame" })),
    headFrames.map((frame): Wire => ({ frame, mode: "replay" })),
    host
  );
  expect(head.shaped).toEqual({ live: [], replay: [] });
  expect(head.failures).toEqual([
    `no frame in the shape the merge base's Codex host writes and the head's does not (${OLD_HOST_FRAME_SHAPE}) crossed the transport`,
  ]);
  // So does a host the stack built from another revision.
  const other = "bc78528942a7c1f03e2d5b6a4c8e9f0d1a2b3c4d";
  expect(
    oldHostWitness([{ frame: olderCall, mode: "frame" }], [], { revision: other, mergeBase })
      .failures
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

/** A git command in HOME's own environment (versionControlEnvironment(home)), which throws on
 *  failure. */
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

/** The environment git runs in under HOME: none of the pod's git, jj or credential settings. */
function gitEnvironment(home: string): Record<string, string> {
  return { PATH: process.env.PATH ?? "", ...versionControlEnvironment(home) };
}

/** A commit of `repository` holding `words`, made with git's plumbing, on `parent`. */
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
  // main moved on past the commit the issue branch started from.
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
  // A checkout with no origin to fetch main from says the merge base comes from main, and why the
  // fetch failed.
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
  // --plugins-from still skips the fetch for a c-codex-history baseline, so its failure names it.
  await expect(driverMergeBase(run, alone, env)).rejects.toThrow(
    "--plugins-from names the plugins' revision instead and skips the fetch"
  );
  // The older Codex host derives it whatever --plugins-from names.
  const older = driverMergeBase({ ...run, oldPlugin: true, pluginsFrom: "main" }, alone, env);
  await expect(older).rejects.toThrow("the merge base is derived from origin's main");
  await expect(
    driverMergeBase({ ...run, oldPlugin: true, pluginsFrom: "main" }, alone, env)
  ).rejects.not.toThrow("--plugins-from");
  expect(await driverMergeBase({ ...run, pluginsFrom: "main" }, alone, env)).toBeUndefined();
  expect(await driverMergeBase({ ...run, baseline: false }, alone, env)).toBeUndefined();
  expect(await driverMergeBase({ ...run, codexHistory: false }, alone, env)).toBeUndefined();
  // Where the fetch succeeds and origin's main shares no history with HEAD, merge-base refuses, and
  // on the same path the refusal names --plugins-from.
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
  // main then moved on, and the issue branch started from its newer commit.
  const main = commit(home, origin, "main now\n", older);
  const head = commit(home, origin, "the branch's head\n", main);
  git(home, ["-C", origin, "update-ref", "refs/heads/main", main]);
  git(home, ["-C", origin, "update-ref", "refs/heads/legion/LINUX-1", head]);
  git(home, ["-C", clone, "fetch", "--quiet", "origin", "refs/heads/legion/LINUX-1"]);
  git(home, ["-C", clone, "checkout", "--quiet", "--detach", "FETCH_HEAD"]);
  expect(git(home, ["-C", clone, "rev-parse", "refs/remotes/origin/main"])).toBe(older);

  expect(await codexMergeBase(clone, gitEnvironment(home))).toBe(main);
});

test("Plugins answer history pages where they are built from the first revision that does, or a later one, and an unknown revision is refused by name", async () => {
  const directory = temporary();
  const home = join(directory, "home");
  mkdirSync(home);
  const repository = join(directory, "repository");
  git(home, ["init", "--quiet", "--initial-branch=main", repository]);
  const stop = commit(home, repository, "the live view's Stop\n");
  const pages = commit(home, repository, "history pages\n", stop);
  const later = commit(home, repository, "a later main\n", pages);
  const env = gitEnvironment(home);
  expect(await servesHistoryPages(later, pages, repository, env)).toBe(true);
  expect(await servesHistoryPages(pages, pages, repository, env)).toBe(true);
  expect(await servesHistoryPages(stop, pages, repository, env)).toBe(false);
  await expect(servesHistoryPages("no-such-revision", pages, repository, env)).rejects.toThrow(
    "Cannot tell whether no-such-revision answers history pages"
  );
});

test("A pasted card's case reads the pane's row written after the Send, never the card's own row or a row the card's inbox line put in, and no row of the card's words that no inbox line names or while the card's own row has none", () => {
  const event = "019b2c4e-7a10-7d3e-9c55-0d1f2e3a4b5c";
  const card = [
    "Envoy message from conversation-driver",
    `  id: ${event}`,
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
  // The bridge's inputs watch: the inbox line that put each row in.
  const lines: Record<string, string> = {
    "card-row": "card-line",
    "pasted-row": "send-line",
    "redelivered-row": "card-line",
  };
  const owner = { uuid: "card-row", event, line: "card-line" };
  // The journal held 6 lines when the person sent the card's words.
  const select = (
    rows: TranscriptRow[],
    known: { uuid: string; event: string; line: string | undefined } = owner,
    watched: Record<string, string> = lines
  ) => rows.find((row) => paneSendRow(row, card, 6, known, watched[text(row.uuid)]));
  // Before the pane writes the paste, the case has no native witness.
  expect(select([cardRow])).toBeUndefined();
  expect(select([cardRow, pasted])).toBe(pasted);
  // A row of those words written before the Send, the card's own row however late, or a row its
  // inbox line put in again, as the bridge's redelivery of the card does, is no row of the Send.
  expect(select([userRow(5, "earlier-row", card)])).toBeUndefined();
  expect(select([userRow(8, "card-row", card)])).toBeUndefined();
  expect(select([userRow(8, "other-words", `${card} and more`)])).toBeUndefined();
  const redelivered = userRow(8, "redelivered-row", card);
  expect(select([cardRow, redelivered, pasted])).toBe(pasted);
  // That redelivery carries the card, as its own row does, and the person's paste does not.
  const ofCard = (row: TranscriptRow) =>
    paneCardRow(row, event, 6, "card-line", lines[text(row.uuid)]);
  expect([cardRow, redelivered, pasted].filter(ofCard)).toEqual([cardRow, redelivered]);
  // Where the watch mapped the card's own row to no line, no line tells the person's paste from
  // the bridge's redelivery of the card, so no row of the card's words is the Send's: not a
  // redelivery the card's inbox line put in, nor the paste the watch mapped to a line of its own.
  const unmapped = { uuid: "card-row", event, line: undefined };
  const cardUnmapped = { "pasted-row": "send-line", "redelivered-row": "card-line" };
  const pasteOnly = { "pasted-row": "send-line" };
  expect(select([cardRow, redelivered], unmapped, cardUnmapped)).toBeUndefined();
  expect(select([cardRow, redelivered, pasted], unmapped, cardUnmapped)).toBeUndefined();
  expect(select([cardRow, redelivered, pasted], unmapped, pasteOnly)).toBeUndefined();
  expect(select([cardRow, redelivered, pasted], unmapped, {})).toBeUndefined();
});

// A pane Send of a Claude Code block, which main's bridge redelivers, and its two transcript rows.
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
// The journal held 5 lines when the person pressed Send; a meta row of the words is no delivery.
const paneCarriers = [
  paneRow(3, "before-press"),
  paneRow(7, "first-delivery"),
  paneRow(9, "second-delivery"),
  paneRow(10, "meta-row", { isMeta: true }),
].filter((row) => paneSendRow(row, paneSend.body, 5, undefined, undefined));

test("A pane Send's deliveries are counted from the bridge's logs of the plugin's inbox lines that carried it, Dispatch's accepts and the transcript", () => {
  const line = (id: string, form: string) => `[claude-bridge] Envoy delivery ${id} ${form}`;
  // The plugin wrote the Send in two inbox lines, each under an id of its own, which the bridge
  // logs: the launch before the restart started a turn with the first, and the one after it got
  // the second during a turn. Another delivery's line sits between them.
  const [first, second, other] = [
    "0b9e7a52-8c1d-4f6a-9e3b-1d2c3b4a5f60",
    "5a6b7c8d-9e0f-4a1b-8c2d-3e4f5a6b7c8d",
    "c0ffee00-1111-4222-8333-444455556666",
  ];
  const bridge = [
    `${line(first, "starts a turn")}\n${line(other, "starts a turn")}\n`,
    `[claude-bridge] resumed session\n${line(second, "waits for the next step")}\n`,
  ];
  const accept = (id: string, attempt: number, status: number) =>
    `time=2026-12-16T10:00:0${attempt}Z level=INFO msg="dispatch: request" method=POST route=/api/v1/messages/{id}/deliveries/{attempt}/accept path=/api/v1/messages/${id}/deliveries/${attempt}/accept caller_kind=shared-token status=${status} elapsed_ms=3`;
  const dispatch = [
    accept(paneSend.id, 1, 200),
    accept("019b2c4e-0000-7000-8000-000000000001", 1, 200),
    accept(paneSend.id, 2, 409),
  ].join("\n");
  expect(paneCarriers.map(({ uuid }) => uuid)).toEqual(["first-delivery", "second-delivery"]);
  expect(paneDelivery(paneSend.id, [first, second], bridge, dispatch, paneCarriers.length)).toEqual(
    {
      deliveryId: paneSend.id,
      lines: [first, second],
      bridgeDeliveries: 2,
      accepts: [
        [1, 200],
        [2, 409],
      ],
      transcriptRows: 2,
    }
  );
  // A Send the plugin wrote once is one delivery of the bridge's, and a line the bridge logged
  // under the Send's Dispatch message, which no line of the plugin's is written under, is none.
  const once = [`${line(first, "starts a turn")}\n${line(paneSend.id, "starts a turn")}\n`];
  expect(paneDelivery(paneSend.id, [first], once, dispatch, 1).bridgeDeliveries).toBe(1);
  // A row that carried the Send but whose inbox line the watch never mapped leaves the count
  // unknown, never 0 or the other rows' count alone.
  expect(paneDelivery(paneSend.id, [], bridge, dispatch, 1).bridgeDeliveries).toBe("unknown");
  expect(paneDelivery(paneSend.id, [first], bridge, dispatch, 2).bridgeDeliveries).toBe("unknown");
  // A card records no accepts.
  expect(paneDelivery("evt-card", [other], bridge, undefined, 1)).toEqual({
    deliveryId: "evt-card",
    lines: [other],
    bridgeDeliveries: 1,
    transcriptRows: 1,
  });
});

test("Each report of a pane Send whose bridge deliveries are unknown fails, naming the rows that carry it and the lines the watch mapped, and a counted Send's or the card's does not, each keeping its delivery as evidence", () => {
  const id = "0b9e7a52-8c1d-4f6a-9e3b-1d2c3b4a5f60";
  const bridge = [`[claude-bridge] Envoy delivery ${id} starts a turn\n`];
  const report = (operation: string, phase = "Claude Code senders from the delivery"): Report => ({
    baseline: "missing",
    failures: [],
    kind: operation,
    operation,
    phase,
    verdict: "shown",
  });
  const unknownSend = "person's realtime delegation block to the pane";
  const countedSend = "person's Claude Code command-output block to the pane";
  const card = "Envoy card to the Claude Code pane";
  // Two rows carry the first Send, and the watch mapped one of them to the plugin's inbox line.
  const recorded = new Map([
    [unknownSend, paneDelivery(paneSend.id, [id], bridge, "", 2)],
    [countedSend, paneDelivery("019b2c4e-0000-7000-8000-000000000001", [id], bridge, "", 1)],
    [card, paneDelivery("evt-card", [], bridge, undefined, 1)],
  ]);
  const evidence = { listenerEventId: "evt-card", paneCardText: "card", transcript: "pane.jsonl" };
  const reports = countedReports(
    [
      report(unknownSend),
      report(unknownSend, "Claude Code senders from the delivery after a restart"),
      report(countedSend),
      report(card),
    ],
    recorded,
    evidence
  );
  const unknown = `the bridge's deliveries of the Send ${paneSend.id} are unknown: 2 transcript rows carry it, and the inputs watch mapped 1 of them to an inbox line of the plugin's`;
  expect(reports.map(({ failures, verdict }) => [failures, verdict])).toEqual([
    [[unknown], undefined],
    [[unknown], undefined],
    [[], "shown"],
    [[], "shown"],
  ]);
  expect(reports.map((counted) => counted.evidence)).toEqual(
    reports.map(({ operation }) => ({ ...evidence, delivery: recorded.get(operation) }))
  );
});

test("The Send of a card's text fails its reports, naming the card's own row, where the inputs watch mapped that row to no line, though it mapped the bridge's redelivery of the card", () => {
  const event = "019b2c4e-7a10-7d3e-9c55-0d1f2e3a4b5c";
  const card = [
    "Envoy message from conversation-driver",
    `  id: ${event}`,
    "CONVERSATION-ORIGIN-PANE-CARD-1a2b3c4d",
  ].join("\n");
  const userRow = (line: number, uuid: string): TranscriptRow => ({
    line,
    type: "user",
    uuid,
    message: { role: "user", content: [{ type: "text", text: card }] },
  });
  // The card's own row, then, after the person sent the card's words when the journal held 6
  // lines, the bridge's redelivery of the card by its inbox line and the person's paste.
  const rows = [userRow(4, "card-row"), userRow(8, "redelivered-row"), userRow(9, "pasted-row")];
  const bridge = [
    "[claude-bridge] Envoy delivery card-line starts a turn\n[claude-bridge] Envoy delivery send-line waits for the next step\n",
  ];
  const sendId = "019b2c4e-0000-7000-8000-000000000003";
  // What the step's count holds of the Send by the watch's map of each row to its inbox line.
  const counted = (watched: Record<string, string>) => {
    const line = watched["card-row"];
    const carriers = rows.filter((row) =>
      paneSendRow(row, card, 6, { uuid: "card-row", event, line }, watched[text(row.uuid)])
    );
    return paneDelivery(
      sendId,
      carriers.flatMap((row) => watched[text(row.uuid)] ?? []),
      bridge,
      "",
      carriers.length,
      line === undefined ? "card-row" : undefined
    );
  };
  const operation = "person's pasted Envoy card of the card just taken to the pane";
  const judged = (delivery: PaneDelivery) =>
    countedReports(
      [
        {
          baseline: "missing",
          failures: [],
          kind: operation,
          operation,
          phase: "Claude Code senders from the delivery",
          verdict: "shown",
        },
      ],
      new Map([[operation, delivery]]),
      {}
    ).map(({ failures, verdict }) => [failures, verdict]);
  const unmapped = counted({ "redelivered-row": "card-line", "pasted-row": "send-line" });
  expect(unmapped).toEqual({
    deliveryId: sendId,
    lines: [],
    bridgeDeliveries: "unknown",
    unmappedCard: "card-row",
    accepts: [],
    transcriptRows: 0,
  });
  expect(judged(unmapped)).toEqual([
    [
      [
        `the bridge's deliveries of the Send ${sendId} are unknown: the inputs watch mapped the card's own row card-row to no inbox line of the plugin's, so no row of the card's words tells the person's paste from the bridge's redelivery of the card`,
      ],
      undefined,
    ],
  ]);
  // With the card's own row mapped, the paste alone is the Send's, and its count stands.
  const mapped = counted({
    "card-row": "card-line",
    "redelivered-row": "card-line",
    "pasted-row": "send-line",
  });
  expect(mapped).toEqual({
    deliveryId: sendId,
    lines: ["send-line"],
    bridgeDeliveries: 1,
    accepts: [],
    transcriptRows: 1,
  });
  expect(judged(mapped)).toEqual([[[], "shown"]]);
});

test("An inputs watch on the bridge's inbox maps each row an inbox line put in to that line's id", async () => {
  const path = join(sockets(), "inbox");
  const asked: Fields[] = [];
  const server = createServer((socket) => {
    socket.setEncoding("utf8");
    socket.once("data", (chunk: string) => {
      const watch = fields(JSON.parse(chunk));
      asked.push(watch);
      const answer = (line: Fields) => socket.write(`${JSON.stringify(line)}\n`);
      answer({ id: watch.id, ok: true });
      answer({ id: watch.id, uuid: "row-of-a-send", source: "inbox", line: "line-of-the-send" });
      answer({ id: watch.id, uuid: "row-of-a-task", source: "bridge" });
      answer({ id: "another-watch", uuid: "row-elsewhere", source: "inbox", line: "line-other" });
      answer({ id: watch.id, uuid: "row-of-a-card", source: "inbox", line: "line-of-the-card" });
    });
  });
  const listening = Promise.withResolvers<void>();
  server.listen(path, () => listening.resolve());
  await listening.promise;
  try {
    const watch = await watchPaneInputs(path, new AbortController().signal);
    try {
      await until("the watch to read each report", () => watch.lines.size >= 2);
      expect(asked).toEqual([{ id: expect.any(String), kind: "inputs" }]);
      expect([...watch.lines]).toEqual([
        ["row-of-a-send", "line-of-the-send"],
        ["row-of-a-card", "line-of-the-card"],
      ]);
    } finally {
      watch.close();
    }
  } finally {
    server.close();
  }
});

test("An inputs watch the bridge refuses fails, naming the refusal", async () => {
  const path = join(sockets(), "inbox");
  const server = createServer((socket) => {
    socket.setEncoding("utf8");
    socket.once("data", (chunk: string) => {
      const watch = fields(JSON.parse(chunk));
      socket.write(`${JSON.stringify({ id: watch.id, error: "unknown kind" })}\n`);
    });
  });
  const listening = Promise.withResolvers<void>();
  server.listen(path, () => listening.resolve());
  await listening.promise;
  try {
    await expect(watchPaneInputs(path, new AbortController().signal)).rejects.toThrow(
      "The Claude Code bridge refused the inputs watch"
    );
  } finally {
    server.close();
  }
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
  // The session names the Send's stored message on each row that carries it.
  const sent = ["u:first-delivery", "u:second-delivery"].map(
    (id) => [id, frame(id, paneSend.body, paneSend.id)] as const
  );
  const judge = (drawn: Row[]) =>
    wordsOf(
      problems(
        assess(
          send,
          { row: paneCarriers[0], carriers: paneCarriers },
          drawn,
          { messages: new Map(sent), results: new Map() },
          "shown",
          new Set(),
          false,
          webOf(false)
        ),
        "shown"
      )
    );
  const first = row("u:first-delivery", paneSend.body, paneSend.id);
  const second = row("u:second-delivery", paneSend.body, paneSend.id);
  // Two rows carry the Send, and each is drawn once, as the person's own row.
  expect(judge([first, second])).toEqual([]);
  // The Send's own row, under the view's key, draws the first row the session named it on.
  expect(judge([row("send-local-key", paneSend.body, paneSend.id), second])).toEqual([]);
  // A row that carries the Send and is drawn nowhere.
  expect(judge([first])).toContain(
    "a transcript row that carries the Send is not drawn: second-delivery"
  );
  // One carrier drawn by two rows, and one drawn beside Dispatch's own copy of the Send.
  expect(judge([first, second, second])).toContain(
    "a transcript row that carries the Send is drawn twice: second-delivery (u:second-delivery, u:second-delivery)"
  );
  expect(judge([row(`dispatch:${paneSend.id}`, paneSend.body), first, second])).toContain(
    `a transcript row that carries the Send is drawn beside Dispatch's own copy: first-delivery (dispatch:${paneSend.id})`
  );
  // Dispatch's own copy stands in for no carrier but the first that names the Send.
  expect(judge([first, row(`dispatch:${paneSend.id}`, paneSend.body)])).toEqual([
    "a transcript row that carries the Send is drawn beside Dispatch's own copy: first-delivery (dispatch:019b2c4e-7a10-7d3e-9c55-0d1f2e3a4b5c)",
    "a transcript row that carries the Send is not drawn: second-delivery",
  ]);
  // A carrier drawn as an event row is not the person's own.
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
        lines: ["line-1", "line-2", "line-3", "line-4", "line-5", "line-6", "line-7"],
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
        lines: ["line-8"],
        bridgeDeliveries: 1,
        accepts: [[1, 200]] as [number, number][],
        transcriptRows: 1,
      },
    },
  ];
  expect(busyPaneFailure("prompt refused (session_busy)", deliveries)).toBe(
    `the Claude Code pane stayed busy after the bridge's deliveries (prompt refused (session_busy)): pasted Claude Code command-output block (${paneSend.id}): 7 bridge deliveries, 2 accepts, 7 transcript rows`
  );
  // Where the bridge redelivered nothing, every delivery's counts are named.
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
  // The later turn's prompt, another Send's card and the handled attempt are none of the Send.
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

/** Case 2's drawn rows on Oh My Pi: the held turn's prompt, the peer's card, the Send, the model's
 *  reply to the turn that took the card, and the card the driver writes after that turn. */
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
  // The journal lines `nativeLines` gives the drawn rows: the card that took the Send at line 284,
  // and the model's reply at 293. The cards Oh My Pi's extension shows have none, and the peer's,
  // at line 283, is known by its marker.
  const lines = new Map([
    ["u1797413000270", 270],
    [`dispatch:${stored.id}`, 284],
    ["a1797413000293", 293],
  ]);
  const c = {
    stored,
    peer,
    peerLine: 283,
    after: (shown: Row) => shown.id === after.id,
    lines,
    card: 284,
  };
  const judge = (when: string, drawn: Row[], withPeer = true) =>
    namedOrder(when, drawn, cardTakeOrder(withPeer ? c : { ...c, peerLine: undefined })(drawn));
  return { held, card, send, answer, after, c, judge };
}

test("After a reload, case 2's Send stands below the peer's Envoy message, at its card", () => {
  const { held, card, send, answer, after, judge } = caseTwoRows();
  // The Send at its card, which the session took after the peer's message.
  expect(judge("after a reload", [held, card, send, answer, after]).failures).toEqual([]);
  // A Send drawn at its press time stands above the peer's message.
  expect(judge("after a reload", [held, send, card, answer, after]).failures).toEqual([
    "after a reload: the Send is drawn above the peer's Envoy message",
  ]);
});

test("Case 2's Send stands above the first row the session wrote after its card, live and after a reload", () => {
  const { held, card, send, answer, after, judge } = caseTwoRows();
  for (const when of ["live", "after a reload"]) {
    // A Send drawn below the reply to the card's turn is below the card's place, though above the
    // row the driver wrote after that turn.
    expect(judge(when, [held, card, answer, send, after]).failures).toEqual([
      `${when}: the first row the session wrote after the card is drawn above the Send`,
    ]);
    // A Send that still waits stays the last row.
    expect(judge(when, [held, card, answer, after, send]).failures).toEqual([
      `${when}: the first row the session wrote after the card is drawn above the Send`,
    ]);
  }
  // Live, where the peer's landing did not pass, the list holds no peer row.
  expect(judge("live", [held, send, card, answer, after], false).failures).toEqual([]);
  expect(judge("live", [held, answer, send, after], false).failures).toEqual([
    "live: the first row the session wrote after the card is drawn above the Send",
  ]);
});

/** Case 2's drawn rows on Claude Code's pane: the held turn's prompt, the peer's card at line 718,
 *  two event rows and the reply to the peer before the card at 730, the Send as a reload draws it
 *  (`send`) and as the live view draws it under its press's key (`liveSend`), the reply to the
 *  card's turn, and the driver's `/effort` echo, with the journal lines `nativeLines` gives them. */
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
  const liveSend = row("send:6f1c2b9e-3d4a-4e5f-8a7b-9c0d1e2f3a4b", stored.body, stored.id);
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
  const c = {
    stored,
    peer,
    peerLine: 718,
    after: (shown: Row) => shown.id === after.id,
    lines,
    card: 730,
  };
  const judge = (when: string, drawn: Row[]) => [
    ...namedOrder(when, drawn, cardTakeOrder(c)(drawn)).failures,
    ...cardBoundProblems(when, cardBounds(drawn, c)),
  ];
  return { held, peerRow, first, second, peerReply, send, liveSend, cardReply, after, c, judge };
}

test("Case 2's Send stands below the last row the session wrote before its card, live and after a reload", () => {
  const { held, peerRow, first, second, peerReply, send, liveSend, cardReply, after, judge } =
    paneCaseTwoRows();
  for (const [when, sent] of [
    ["live", liveSend],
    ["after a reload", send],
  ] as const) {
    expect(judge(when, [held, peerRow, first, second, peerReply, sent, cardReply, after])).toEqual(
      []
    );
    // Drawn just below the peer's message, the Send is at neither its press time nor its card.
    expect(judge(when, [held, peerRow, sent, first, second, peerReply, cardReply, after])).toEqual([
      `${when}: the Send is drawn above the last row the session wrote before the card`,
    ]);
  }
});

test("Where the driver's row is the first the session wrote after the card, case 2 names it once", () => {
  const { held, peerRow, first, second, peerReply, liveSend, after, judge } = paneCaseTwoRows();
  // With no row of the card's turn drawn, Claude Code's /effort echo is both the first row the
  // session wrote after the card and the driver's row.
  expect(judge("live", [held, peerRow, first, second, peerReply, liveSend, after])).toEqual([]);
  expect(judge("live", [held, peerRow, first, second, peerReply, after, liveSend])).toEqual([
    "live: the row written after the card is drawn above the Send",
  ]);
});

test("Case 2 fails where the thread draws a row near the card that no journal line keys, rather than drop a bound", () => {
  const { held, peerRow, first, second, peerReply, send, liveSend, after, judge } =
    paneCaseTwoRows();
  const unknown = { ...reply("a:0d9b7c11-0000-4000-8000-000000000999:0"), text: ["OK"] };
  const cannot = (when: string) =>
    `${when}: the thread draws ${unknown.id} between the held turn's prompt and the row written after the card under an id no journal line names, so the Send's place at its card cannot be told`;
  for (const [when, sent] of [
    ["live", liveSend],
    ["after a reload", send],
  ] as const) {
    // The reply to the card's turn under an id `nativeLines` does not give: no lower bound is
    // left but the driver's row, so a Send drawn below that reply would pass on order alone.
    expect(judge(when, [held, peerRow, first, second, peerReply, sent, unknown, after])).toEqual([
      cannot(when),
    ]);
    expect(judge(when, [held, peerRow, first, second, peerReply, unknown, sent, after])).toEqual([
      cannot(when),
    ]);
  }
});

test("Case 2 records both of the Send's bounds, naming the peer's message, the held turn's prompt or the driver's row where one bounds it", () => {
  const pi = caseTwoRows();
  // On Oh My Pi the peer's card is the card's upper neighbour, and the reply to the card's turn
  // its lower one.
  expect(cardBounds([pi.held, pi.card, pi.send, pi.answer, pi.after], pi.c)).toEqual({
    above: { by: "the peer's Envoy message", id: pi.card.id, line: 283 },
    below: { id: pi.answer.id, line: 293 },
    unkeyed: [],
  });
  // Where the peer's message landed anywhere but between the press and the card, the held turn's
  // prompt bounds the Send from above; with no row the session wrote after the card drawn, the
  // driver's card, which has no journal line, bounds it from below.
  expect(
    cardBounds([pi.held, pi.card, pi.send, pi.after], { ...pi.c, peerLine: undefined })
  ).toEqual({
    above: { by: "the held turn's prompt", id: pi.held.id, line: 270 },
    below: { by: "the row written after the card", id: pi.after.id },
    unkeyed: [],
  });
  // On the pane the reply to the peer bounds the Send from above and, with no row of the card's
  // turn drawn, the driver's /effort echo from below, at its own line.
  const pane = paneCaseTwoRows();
  const drawn = [pane.held, pane.peerRow, pane.first, pane.second, pane.peerReply, pane.liveSend];
  expect(cardBounds([...drawn, pane.after], pane.c)).toEqual({
    above: { id: pane.peerReply.id, line: 724 },
    below: { by: "the row written after the card", id: pane.after.id, line: 740 },
    unkeyed: [],
  });
});

test("Case 2's peer message must land in the journal between the press and the card, or the run is invalid", () => {
  // The press came after line 10, and the card that took the Send is line 15.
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
  // After the restart (line 280), Oh My Pi takes the peer's message and the Send's card together,
  // wakes itself to read them, and the model answers only the peer's message.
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
  // Until the session writes the Send's card after the restart, the case has no take to judge.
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
  // Case 1's held turn replied to its Send but never gave its own reply; the prompt that asked for
  // it holds the words too, and is no reply.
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
  // The pane's log once the Send was pressed and accepted: claude-envoy hands the bridge one
  // delivery at a time, so the Send waits behind the peer's card, which the held call keeps
  // untaken, and the bridge has logged no line of the Send.
  const pressed = beforePeer + waits(peer);
  const accepted = { accepted_as: "user_turn", accepted_at: "2026-12-16T09:28:56.235Z" };
  expect(paneHolds(pressed, peer, accepted)).toEqual({
    ...accepted,
    bridgeWaiting: [...earlier, peer],
  });
  // Until Dispatch has the accept, or while the peer's card does not wait ahead of the Send, the
  // pane holds nothing the case can restart on.
  expect(paneHolds(pressed, peer, { accepted_as: null })).toBeUndefined();
  expect(paneHolds(beforePeer, peer, accepted)).toBeUndefined();
  // Once the held call ends, Claude Code takes the peer's card and the bridge logs the Send after
  // it; a turn the bridge starts and a line of Claude Code's own stderr name no waiting delivery.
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
  // A journal whose reminders follow an envoy_send result and the compaction, with none between the
  // queued turn's Bash result (173) and its queued input (188).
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
  // A reminder inside the window is the one taken.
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
  // An agent's bearer names no build.
  expect(liveSocketURL("http://127.0.0.1:41000", undefined).href).toBe(
    "ws://127.0.0.1:41000/ws/live"
  );
});

// The plugin of an earlier release kept, for each line it handed `codex queue` with a take, the
// rollout's size before the run and the record's place; it named a row by those, never by the
// row's words alone. A hand-run line of the same words written before the record was kept takes
// none of it, and two records of the same words go to their rows in order.
test("The earlier release's queued record names a line by its position and order, never the earlier line of the same words", () => {
  const rows = [
    { line: 3, start: 100, words: "Words W" },
    { line: 9, start: 300, words: "  Words W  " },
    { line: 12, start: 400, words: "Words W" },
    { line: 15, start: 500, words: "Words W" },
  ];
  const records = [
    { afterByte: 250, argument: "Words W", order: 1, take: { messageId: "send-2" } },
    { afterByte: 200, argument: "Words W", order: 0, take: { messageId: "send-1" } },
  ];
  expect(earlierQueuedRecord(rows, records, 3)).toBeUndefined();
  expect(earlierQueuedRecord(rows, records, 9)?.take).toEqual({ messageId: "send-1" });
  expect(earlierQueuedRecord(rows, records, 12)?.take).toEqual({ messageId: "send-2" });
  expect(earlierQueuedRecord(rows, records, 15)).toBeUndefined();
});

test("A hook context's record is the earliest of its words' records written at or before its first byte that no earlier context of those words named, as the plugin names them", async () => {
  const directory = temporary();
  const inbox = join(directory, "codex-inbox", "a-thread");
  const cardWords = "Messages delivered to this session while it worked:\n\nSO6 MAIN-1 card.";
  const startWords = "Envoy is connected for this session.";
  const context = (id: string, said: string) =>
    JSON.stringify({
      type: "response_item",
      payload: {
        type: "message",
        id,
        role: "developer",
        content: [{ type: "input_text", text: said }],
        internal_chat_message_metadata_passthrough: {
          content_item_kinds: ["hooks.additional_context"],
        },
      },
    });
  const output = (said: string) =>
    JSON.stringify({
      type: "response_item",
      payload: { type: "function_call_output", call_id: "call-1", output: said },
    });
  const lines = [
    JSON.stringify({ type: "session_meta", payload: { id: "a-thread" } }),
    context("ctx-card-1", cardWords),
    // Two-byte characters, so a start counted in characters falls short of the bytes.
    output("café crème"),
    context("ctx-card-2", cardWords),
    output(""),
    context("ctx-start", startWords),
  ];
  const rollout = join(directory, "rollout.jsonl");
  writeFileSync(rollout, `${lines.join("\n")}\n`);
  const startOf = (line: number) =>
    lines.slice(0, line - 1).reduce((sum, earlier) => sum + Buffer.byteLength(earlier) + 1, 0);
  const keep = (words: string, name: string, record: Fields) => {
    const folder = join(
      inbox,
      "contexts",
      new Bun.CryptoHasher("sha256").update(words).digest("hex")
    );
    mkdirSync(folder, { recursive: true });
    writeFileSync(join(folder, name), JSON.stringify(record));
  };
  // Both hooks of the card's words ran before the first context of them was written.
  keep(cardWords, "10-0a1b2c3d.json", {
    items: [{ content: "SO6 MAIN-1 card.", eventId: "first" }],
  });
  keep(cardWords, "20-4e5f6a7b.json", {
    items: [{ content: "SO6 MAIN-1 card.", eventId: "second" }],
  });
  keep(startWords, `${startOf(6)}-11223344.json`, { start: true });
  keep(startWords, `${startOf(6) + 1}-55667788.json`, { start: true, late: true });
  // No plugin of this checkout writes a record beside a digest's folder.
  const digestOf = new Bun.CryptoHasher("sha256").update(cardWords).digest("hex");
  writeFileSync(join(inbox, "contexts", `${digestOf}.json`), JSON.stringify({ eventId: "beside" }));
  const journal = new Journal(rollout);
  await journal.read();
  expect(await contextRecord(inbox, journal, 2, cardWords)).toEqual([{ eventId: "first" }]);
  expect(await contextRecord(inbox, journal, 4, cardWords)).toEqual([{ eventId: "second" }]);
  expect(await contextRecord(inbox, journal, 6, startWords)).toEqual([{ start: true }]);
  expect(await contextRecord(inbox, journal, 3, cardWords)).toEqual([]);
  expect(await contextRecord(inbox, journal, 2, startWords)).toEqual([]);
});

// The stand-in runs the plugin's SessionStart hooks and logs each one's command, exit status and
// output; c-codex-history writes into the rollout each context Codex takes from them.
test("The session's SessionStart contexts are a JSON hook's additionalContext word for word and a plain hook's output trimmed, in their order, and none of a hook that failed or printed nothing", async () => {
  const log = join(temporary(), "hooks.jsonl");
  const ran = (event: string, command: string, code: number, stdout: string) =>
    JSON.stringify({ event, command, code, stdout, stderr: "" });
  const start = "bun dist/codex-hook.js session-start";
  const first = "bun dist/session-hook.js dispatch-first --host codex";
  const answers = "bun dist/session-hook.js answers --host codex";
  const json = (additionalContext: string) =>
    JSON.stringify({ hookSpecificOutput: { hookEventName: "SessionStart", additionalContext } });
  writeFileSync(
    log,
    [
      ran("SessionStart", start, 0, "\nThis Codex session reaches Dispatch.\n\nNo asks.\n"),
      ran("SessionStart", first, 0, json("<dispatch-first-skill>\nwords\n")),
      ran("SessionStart", answers, 0, ""),
      ran("SessionStart", answers, 1, json("printed before it failed")),
      ran("PostToolUse", "bun dist/codex-tool-hook.js", 0, json("a tool call's context")),
      "",
    ].join("\n")
  );
  expect(await sessionStartContexts(log)).toEqual([
    { command: start, context: "This Codex session reaches Dispatch.\n\nNo asks." },
    { command: first, context: "<dispatch-first-skill>\nwords\n" },
  ]);
});

test("The native Oh My Pi appendix's scripted provider answers each padding prompt in turn after its two turns, and refuses any other request", () => {
  const asked = (prompt: string, model = "gpt-6.2-sol") => ({
    model,
    input: [{ role: "user", content: [{ type: "input_text", text: prompt }] }],
  });
  expect(appendixAnswer(3, asked("Native Pi appendix padding prompt 1."))).toEqual({
    reply: "Native Pi appendix padding reply 1.",
  });
  expect(appendixAnswer(103, asked("Native Pi appendix padding prompt 101."))).toEqual({
    reply: "Native Pi appendix padding reply 101.",
  });
  // Another prompt than the turn's, another model, and a request past the padding.
  expect(appendixAnswer(3, asked("Native Pi appendix padding prompt 2."))).toHaveProperty("error");
  expect(appendixAnswer(3, asked("Native Pi appendix padding prompt 1.", "other"))).toHaveProperty(
    "error"
  );
  expect(appendixAnswer(104, asked("Native Pi appendix padding prompt 102."))).toHaveProperty(
    "error"
  );
});

test("A native turn ends at its turn/completed, and at its rollout's task_complete only where the app server never started it", () => {
  const thread = "thread-1";
  const turn = "turn-1";
  const started = { method: "turn/started", params: { threadId: thread, turn: { id: turn } } };
  const finished = (status: string) => ({
    method: "turn/completed",
    params: { threadId: thread, turn: { id: turn, status } },
  });
  const taskComplete = (error: unknown = null) => ({
    type: "event_msg",
    payload: { type: "task_complete", turn_id: turn, error },
  });
  expect(nativeTurnEnd([started, finished("completed")], [], thread, turn)).toBe("completed");
  expect(nativeTurnEnd([started, finished("failed")], [taskComplete()], thread, turn)).toBe(
    "failed"
  );
  // A turn the app server started ends only at its notification, whatever the rollout holds.
  expect(nativeTurnEnd([started], [taskComplete()], thread, turn)).toBeUndefined();
  // A turn the app server never advertised, as the realtime transcript tail of an explicit stop.
  expect(nativeTurnEnd([], [taskComplete()], thread, turn)).toBe("completed");
  expect(nativeTurnEnd([], [taskComplete({ message: "x" })], thread, turn)).toBe("failed");
  expect(nativeTurnEnd([], [], thread, turn)).toBeUndefined();
  const otherThread = {
    method: "turn/started",
    params: { threadId: "thread-2", turn: { id: turn } },
  };
  expect(nativeTurnEnd([otherThread], [taskComplete()], thread, turn)).toBe("completed");
  expect(
    nativeTurnEnd(
      [],
      [{ type: "event_msg", payload: { type: "task_complete", turn_id: "turn-2" } }],
      thread,
      turn
    )
  ).toBeUndefined();
});

test("An inbox directory the plugin has not made yet holds no delivery", async () => {
  const missing = join(temporary(), "codex-inbox", "a-thread");
  expect(await inboxItems(missing, "waiting")).toEqual([]);
  mkdirSync(join(missing, "waiting"), { recursive: true });
  writeFileSync(join(missing, "waiting", "card.json"), JSON.stringify({ eventId: "event-card" }));
  expect(await inboxItems(missing, "waiting")).toEqual([{ eventId: "event-card" }]);
});

test("Each delivery of a step-6 pair lands in a hook context of its own, or fails naming its id, the contexts and its timings", () => {
  const card = {
    path: "card" as const,
    id: "ae2722629f376f55b8be9b274f7fd33c",
    words: "SO6 MAIN-1 card. No reply needed.",
    sent: 1500,
    waited: 14000,
    taken: 30000,
  };
  const message = {
    path: "message" as const,
    id: "3bef1d7a-8259-433e-bf81-02dc48de8784",
    words: "SO6 MAIN-1 person message. No reply needed.",
    sent: 30500,
    waited: 41000,
    taken: 52000,
  };
  const pair = [card, message];
  const context = (offset: number, ...said: string[]) => ({
    offset,
    part: 0,
    words: ["Messages delivered to this session while it worked:", ...said].join("\n\n"),
  });
  // Each in a context of its own: the card's at byte 91186 and the message's at 96040.
  const apart = [context(91186, card.words), context(96040, message.words)];
  expect(pairContextProblems(card, pair, apart)).toEqual([]);
  expect(pairContextProblems(message, pair, apart)).toEqual([]);
  // Both in one context.
  expect(pairContextProblems(card, pair, [context(91186, card.words, message.words)])).toEqual([
    "the card ae2722629f376f55b8be9b274f7fd33c: its hook context, at byte 91186 part 0, also carries the message 3bef1d7a-8259-433e-bf81-02dc48de8784 (made at 1500 ms, waiting at 14000 ms, taken at 30000 ms)",
  ]);
  // In no context, as where the turn ended first, and in two.
  const late = { ...message, taken: undefined };
  expect(pairContextProblems(late, pair, [context(91186, card.words)])).toEqual([
    "the message 3bef1d7a-8259-433e-bf81-02dc48de8784: 0 hook contexts carry it, not one (made at 30500 ms, waiting at 41000 ms, taken at never ms)",
  ]);
  expect(
    pairContextProblems(card, pair, [context(91186, card.words), context(96040, card.words)])
  ).toEqual([
    "the card ae2722629f376f55b8be9b274f7fd33c: 2 hook contexts carry it, not one (made at 1500 ms, waiting at 14000 ms, taken at 30000 ms)",
  ]);
});

test("A pair's hook contexts are counted by part, so a row with two parts that each carry a delivery fails the delivery and builds no case of its sender, as two rows do", () => {
  const card = {
    path: "card" as const,
    id: "ae2722629f376f55b8be9b274f7fd33c",
    words: "SO6 MAIN-1 card. No reply needed.",
    sent: 1500,
    waited: 14000,
    taken: 30000,
  };
  const message = {
    path: "message" as const,
    id: "3bef1d7a-8259-433e-bf81-02dc48de8784",
    words: "SO6 MAIN-1 person message. No reply needed.",
    sent: 30500,
    waited: 41000,
    taken: 52000,
  };
  const developer = (offset: number, line: number, ...said: string[]) => ({
    offset,
    row: {
      line,
      type: "response_item",
      payload: {
        type: "message",
        role: "developer",
        id: `msg_${line}`,
        content: said.map((words) => ({
          type: "input_text",
          text: `Messages delivered to this session while it worked:\n\n${words}`,
        })),
        internal_chat_message_metadata_passthrough: {
          content_item_kinds: said.map(() => "hooks.additional_context"),
        },
      },
    },
  });
  const twice = pairContexts([
    developer(91186, 40, card.words, card.words),
    developer(96040, 52, message.words),
  ]);
  expect(twice.map(({ offset, part }) => [offset, part])).toEqual([
    [91186, 0],
    [91186, 1],
    [96040, 0],
  ]);
  expect(pairContextProblems(card, [card, message], twice)).toEqual([
    "the card ae2722629f376f55b8be9b274f7fd33c: 2 hook contexts carry it, not one (made at 1500 ms, waiting at 14000 ms, taken at 30000 ms)",
  ]);
  expect(soleCarrier(twice, card.words)).toBeUndefined();
  expect(soleCarrier(twice, message.words)).toEqual({ offset: 96040, part: 0 });
  // The card's words in the second part of a row alone are carried there, by that part.
  const once = pairContexts([developer(91186, 40, "an earlier card's words", card.words)]);
  expect(pairContextProblems(card, [card, message], once)).toEqual([]);
  expect(soleCarrier(once, card.words)).toEqual({ offset: 91186, part: 1 });
});

test("A prompt typed at Codex's terminal goes with Return only once the terminal shows it, wrapped and framed as its composer draws it, and never where it never shows", async () => {
  const words = "SO6 H typed line. Do not call a tool. Reply only ACK-HT.";
  const sent: string[][] = [];
  const atReturn: string[] = [];
  let screen = "› Ask Codex to do anything";
  const pane = {
    keys: async (...keys: string[]) => {
      sent.push(keys);
      if (keys[0] === "Enter") atReturn.push(screen);
      // The composer draws the words a second later, past a fixed 800 ms, wrapped in its frame.
      // The driver's wait runs on real timers, so the words come that long after in real time.
      if (keys[0] === "-l") {
        setTimeout(() => {
          screen =
            "╭────╮\n│ › SO6 H typed line. Do not call │\n│   a tool. Reply only ACK-HT. │\n╰────╯";
        }, 1_000);
      }
    },
    capture: async () => screen,
  };
  await typePrompt(pane, words, AbortSignal.timeout(10_000));
  expect(sent).toEqual([["-l", words], ["Enter"]]);
  expect(atReturn[0]).toContain("ACK-HT");
  const silent: string[][] = [];
  await expect(
    typePrompt(
      {
        keys: async (...keys: string[]) => {
          silent.push(keys);
        },
        capture: async () => "› Ask Codex to do anything",
      },
      words,
      AbortSignal.timeout(400)
    )
  ).rejects.toThrow();
  expect(silent).toEqual([["-l", words]]);
});

test("A pair's taken files are removed by its deliveries' ids, never by their words", async () => {
  const inbox = join(temporary(), "inbox");
  mkdirSync(join(inbox, "taken"), { recursive: true });
  const taken = (name: string, item: Fields) =>
    writeFileSync(join(inbox, "taken", `${name}.json`), JSON.stringify(item));
  for (const pair of [1, 2]) {
    taken(`card-${pair}`, { content: `card-${pair} words`, eventId: `event-card-${pair}` });
    taken(`message-${pair}`, {
      content: `message-${pair} words`,
      dispatchMessageId: `dispatch-message-${pair}`,
      eventId: `event-carrying-message-${pair}`,
    });
  }
  // An earlier pair's card that quotes the second pair's words stays.
  taken("quoting", { content: "card-2 words, message-2 words", eventId: "event-card-0" });
  const removed = join(inbox, "..", "removed-taken");
  const moved = await removeTaken(
    inbox,
    { card: "event-card-2", message: "dispatch-message-2" },
    removed
  );
  expect(moved.sort()).toEqual(["card-2.json", "message-2.json"]);
  expect(existsSync(join(inbox, "taken", "quoting.json"))).toBe(true);
  expect(existsSync(join(inbox, "taken", "card-1.json"))).toBe(true);
  expect(existsSync(join(removed, "message-2.json"))).toBe(true);
});

// A recorded step-6 run, whose rows the head drew as the step expects: what its operations
// knew of the lines they made, those lines of its rollout, and its snapshots' rows and frames of
// them, live (the head host's frames alone), in the opening replay after the padding (Dispatch's
// own copies of the Sends and the replay's last two rows), and from the page "Load earlier turns"
// read.
const stagesData = join(import.meta.dir, "testdata", "codex-stages");
type Reading = { rows: Row[]; frames: Wire[] };
const stagesRun = JSON.parse(readFileSync(join(stagesData, "readings.json"), "utf8")) as {
  facts: StageFacts;
  live: Reading;
  opening: Reading;
  earlier: Reading;
};

/**
 * A view of the thread that draws, one document after another, the readings of a run's
 * snapshots: each document opens on `opening` and, at a press of "Load earlier turns", draws
 * `earlier` and takes its page frames, answering that the page names no older one; a document
 * with no `earlier` offers no press.
 */
function snapshotView(
  documents: readonly { opening: Reading; earlier?: Reading }[]
): ConversationPage {
  const frames: Wire[] = [];
  let document = -1;
  let drawn: Row[] = [];
  let pressed = false;
  const open = () => {
    document++;
    const shown = documents[document];
    if (shown === undefined) {
      throw new Error(`the check opened document ${document + 1} of ${documents.length}`);
    }
    frames.splice(0, frames.length, ...shown.opening.frames);
    drawn = shown.opening.rows;
    pressed = false;
  };
  open();
  const view = {
    frames,
    olderDispatch: false,
    recorded: [] as Report[],
    signal: new AbortController().signal,
    clearCapture: () => {
      frames.length = 0;
    },
    rows: async () => drawn,
    reload: async () => open(),
    loadEarlier: async () => {
      const earlier = documents[document]?.earlier;
      if (earlier === undefined || pressed) return undefined;
      pressed = true;
      frames.push(...earlier.frames);
      drawn = earlier.rows;
      return false;
    },
  };
  // checkPhase reads no other member of the page where it guards no private value.
  return view as unknown as ConversationPage;
}

/** Each observation the step's two judgements make, by its reading. */
type StageReadings = Record<
  "live" | "reload" | "opening" | "pages" | "reopening" | "repages",
  Reading
>;

function stagesReadings(): StageReadings {
  const { live, opening, earlier } = structuredClone(stagesRun);
  return {
    live,
    // A reload before the padding draws each line from the replay. The run kept no snapshot of
    // one, so this reload draws the same lines from the page's frames, which the thread draws
    // from as it draws from a replay's.
    reload: { rows: [...earlier.rows], frames: [...opening.frames, ...earlier.frames] },
    opening,
    pages: earlier,
    reopening: structuredClone(opening),
    repages: structuredClone(earlier),
  };
}

/** The run's cases (`stepSixCases`) judged as the driver judges them, on `readings`, after a
 *  report of each case it could not build. */
async function judgeStages(readings: StageReadings): Promise<Report[]> {
  const journal = new Journal(join(stagesData, "rollout.jsonl"));
  const reports: Report[] = [];
  const cases = stepSixCases(stagesRun.facts, await rolloutLines(journal), reports);
  const live = snapshotView([{ opening: readings.live }, { opening: readings.reload }]);
  const earlier = snapshotView([
    { opening: readings.opening, earlier: readings.pages },
    { opening: readings.reopening, earlier: readings.repages },
  ]);
  return [
    ...reports,
    ...(await judgeLive(live, journal, cases)),
    ...(await judgeEarlier(earlier, journal, cases)),
  ];
}

const frameId = ({ frame }: Wire) => text(fields(frame.message).id);

test("Step 6's cases of a recorded run pass on its rows, live, after a reload and in the earlier turns, each line under the sender the step names", async () => {
  const reports = await judgeStages(stagesReadings());
  expect(
    reports
      .filter(({ failures }) => failures.length > 0)
      .map(({ kind, failures }) => [kind, failures])
  ).toEqual([]);
  const live = reports.filter(({ phase }) => phase === "c-sender-origin step 6");
  const senders: Record<string, number> = {};
  for (const { source } of live) {
    const sender = source ?? "the person's own row";
    senders[sender] = (senders[sender] ?? 0) + 1;
  }
  expect(senders).toEqual({
    "sender not recorded: a person, another session, Dispatch or a notice": 4,
    "senders not recorded: a hook, a person, another session, Dispatch or a notice": 2,
    "Codex hook": 3,
    "Envoy message from live-delivery-tester": 3,
    "the person's own row": 9,
  });
  const earlier = reports.filter(({ phase }) => phase.endsWith(", Load earlier turns"));
  expect(earlier.map(({ kind }) => kind)).toEqual([
    ...live.map(({ kind }) => kind),
    "earlier turns",
  ]);
  // A judgement waits 12 s for each observation it fails, of the four, so a failing run names its
  // cases inside this bound.
}, 90_000);

test("Step 6 is driven by its six pair deliveries alone, though its sender cases of a hook context end their kind in the same words", async () => {
  const cases = await judgeStages(stagesReadings());
  expect(cases.filter(({ kind }) => kind.endsWith("hook context")).length).toBeGreaterThan(0);
  const delivery = (label: string, path: string) => ({
    baseline: "shown" as const,
    failures: [],
    kind: `${label} ${path} event-1 hook context`,
    operation: `deliver the ${label} pair while a turn runs`,
    phase: "c-sender-origin step 6",
    verdict: "shown" as const,
  });
  const pairs = ["main", "main second", "head"].flatMap((label) => [
    delivery(label, "card"),
    delivery(label, "message"),
  ]);
  expect(stagesDriven([...pairs, ...cases])).toBe(true);
  expect(stagesDriven([...pairs.slice(1), ...cases])).toBe(false);
  const [first, ...rest] = cases;
  if (first === undefined) throw new Error("no step-6 case");
  expect(
    stagesDriven([...pairs, { ...first, failures: ["drawn under another sender"] }, ...rest])
  ).toBe(false);
}, 90_000);

test("Step 6's cases refuse a fact whose byte starts no line, a hook context's fact at a user message and a line's at a hook context, naming the case", async () => {
  const rows = await rolloutLines(new Journal(join(stagesData, "rollout.jsonl")));
  const { p2, main2 } = stagesRun.facts;
  const context = main2?.card.context;
  if (p2 === undefined || main2 === undefined || context === undefined) {
    throw new Error("the run's facts hold no #6995 stage or no second pair's card context");
  }
  const refusal = (facts: StageFacts) => {
    try {
      stepSixCases(facts, rows, []);
    } catch (error) {
      return error instanceof Error ? error.message : String(error);
    }
    return "built";
  };
  expect(refusal({ p2: { ...p2, handRun: p2.handRun + 1 } })).toBe(
    `#6995's plugin: the hand-run line: the rollout holds no line at byte ${p2.handRun + 1}`
  );
  expect(
    refusal({
      main2: { ...main2, card: { ...main2.card, context: { offset: p2.handRun, part: 0 } } },
    })
  ).toBe(
    `MAIN-2 card ${main2.card.id}'s hook context: byte ${p2.handRun} starts no hook context of part 0`
  );
  expect(refusal({ p2: { ...p2, handRun: context.offset } })).toBe(
    `#6995's plugin: the hand-run line: byte ${context.offset} starts no user message`
  );
});

test("A pair's delivery that no one hook context carries leaves its case unbuilt, and that case's report among the step's reports fails the step", async () => {
  const rows = await rolloutLines(new Journal(join(stagesData, "rollout.jsonl")));
  const { main2 } = stagesRun.facts;
  if (main2 === undefined) throw new Error("the run's facts hold no second pair");
  const pairs = ["MAIN-1", "MAIN-2", "HEAD"].flatMap((label) =>
    (["card", "message"] as const).map((path) => ({
      baseline: "shown" as const,
      failures: [],
      kind: `${label} ${path} event-1 hook context`,
      operation: `deliver the ${label} pair while a turn runs`,
      phase: "c-sender-origin step 6",
      verdict: "shown" as const,
    }))
  );
  const reports: Report[] = [...pairs];
  expect(stagesDriven(reports)).toBe(true);
  const cases = stepSixCases(
    { main2: { ...main2, card: { ...main2.card, context: undefined } } },
    rows,
    reports
  );
  expect(cases.map(({ kind }) => kind)).toEqual([
    `MAIN-2 person's message ${main2.message.stored.id}'s hook context`,
  ]);
  expect(reports.slice(pairs.length)).toEqual([
    {
      baseline: "shown",
      failures: [
        "no one hook context of the pair's turn carries it, so the step built no case of its sender",
      ],
      kind: `MAIN-2 card ${main2.card.id}'s hook context`,
      operation: "main's plugin: the second pair",
      phase: "c-sender-origin step 6",
    },
  ]);
  expect(stagesDriven(reports)).toBe(false);
});

test("Step 6's judgement fails a line drawn under another sender live, one lost after the reload, one drawn twice in the earlier turns and lines the opening replay holds, each under its case's name", async () => {
  const failed = (reports: Report[]) =>
    reports.filter(({ failures }) => failures.length > 0).map(({ kind }) => kind);
  const failuresOf = (reports: Report[], kind: string) =>
    reports.find((report) => report.kind === kind && report.failures.length > 0)?.failures ?? [];

  // The card main's plugin queued, which no record names, drawn under the card's sender.
  const card = "main's plugin: the card 8f7cc71f0492a57bf8512a16a438bd3f it queued";
  const cardId = "e:01a28c1a-5909-73e1-8371-91f78a55cd20";
  const definite = "Envoy message from live-delivery-tester:";
  const relabeled = stagesReadings();
  relabeled.live = {
    rows: relabeled.live.rows.map((row) =>
      row.id === cardId ? { ...row, event: { ...row.event, source: definite } } : row
    ),
    frames: relabeled.live.frames.map((wire) => {
      if (frameId(wire) !== cardId) return wire;
      const message = fields(wire.frame.message);
      const [, ...body] = blocks(message.parts);
      const parts = [{ type: "text", text: definite }, ...body];
      return { ...wire, frame: { ...wire.frame, message: { ...message, parts } } };
    }),
  };

  // The head pair's card, gone from the reload.
  const headCard = "HEAD card b6746e8a4579802c9271a2b3c653e86b's hook context";
  const headCardId = "e:msg_01a28c1f-15b6-7e60-918b-760a961f5ab1:0";
  const lost = stagesReadings();
  lost.reload = {
    rows: lost.reload.rows.filter((row) => row.id !== headCardId),
    frames: lost.reload.frames.filter((wire) => frameId(wire) !== headCardId),
  };

  // The typed line, drawn twice from the page.
  const typed = "the head's plugin: the typed line";
  const doubled = stagesReadings();
  doubled.pages = {
    ...doubled.pages,
    rows: doubled.pages.rows.flatMap((row) =>
      row.id === "01a28c20-cf8e-7772-8f20-2afdb8eb2d2a" ? [row, row] : [row]
    ),
  };

  // The opening replay after the padding still holds the last two lines, the person's message of
  // words X and the hand-run line after it.
  const sameSend = "the person's message 06103408-bd69-4096-a10f-a96c237654f3 of words X";
  const sameAfter = "the hand-run line of words X after the person's message";
  const held = ["01a28c21-0c2b-7692-b080-5e5b1e7649b4", "01a28c21-1759-7f70-b747-0b801c3f7ac1"];
  const replayed = stagesReadings();
  replayed.opening = {
    rows: [...replayed.opening.rows, ...replayed.pages.rows.filter((row) => row.id === held[1])],
    frames: [
      ...replayed.pages.frames
        .filter((wire) => held.includes(frameId(wire)))
        .map((wire) => ({ ...wire, mode: "replay" as const })),
      ...replayed.opening.frames,
    ],
  };

  // Each judgement waits its bound for the rows it fails, so the four wait side by side.
  const [wrongSender, lostReload, twice, inReplay] = await Promise.all(
    [relabeled, lost, doubled, replayed].map(judgeStages)
  );
  expect(failed(wrongSender)).toEqual([card, "settled conversation"]);
  expect(failuresOf(wrongSender, card)).toContain(
    "live: wrong frame shape, source or rendered content"
  );
  expect(failed(lostReload)).toEqual([headCard, "settled conversation"]);
  expect(failuresOf(lostReload, headCard)).toEqual(
    expect.arrayContaining([
      "reload replay: no matching frame",
      "reload replay: 0 matching rendered rows, expected one",
    ])
  );
  expect(failed(twice)).toEqual([typed, "settled conversation"]);
  expect(failuresOf(twice, typed)).toContain(
    "opening replay and its pages: 2 matching rendered rows, expected one"
  );
  expect(failed(inReplay)).toEqual([sameSend, sameAfter]);
  for (const kind of [sameSend, sameAfter]) {
    expect(failuresOf(inReplay, kind)).toContain(
      "opening replay: drawn or sent before Load earlier turns"
    );
  }
}, 90_000);

/**
 * The library's install of the first of `commits`' codex-envoy builds and its move to each next
 * one, in `work`, and the `codex-plugins.json` it wrote after each, by stage. Each build is one
 * version with a manifest, one command hook and the files `files` gives it. Codex's `plugin add`
 * copies the marketplace's plugin into the Codex home's cache, except at stage `add.stage`, where
 * it fails, or exits 0 and leaves the cache as it was (`keeps`); the hook trust answers one hook
 * trusted, and Codex's stop is a no-op.
 */
function codexMoves(
  work: string,
  commits: readonly string[],
  files: (commit: string) => Record<string, string>,
  add: { stage: number; outcome: "fails" | "keeps" }
): Fields[] {
  for (const [stage, commit] of commits.entries()) {
    const plugin = join(work, "codex-plugins", String(stage), "plugin");
    const written = {
      ".codex-plugin/plugin.json": JSON.stringify({ name: "codex-envoy", version: "1.0.0" }),
      "hooks/hooks.json": JSON.stringify({
        hooks: { PostToolUse: [{ hooks: [{ type: "command", command: "true" }] }] },
      }),
      ...files(commit),
    };
    for (const [name, content] of Object.entries(written)) {
      mkdirSync(join(plugin, name, ".."), { recursive: true });
      writeFileSync(join(plugin, name), content);
    }
  }
  const moves = commits
    .slice(1)
    .map((_, index) => {
      const stage = index + 1;
      return `real_codex_running=1
${stage === add.stage ? `touch "$work/add-${add.outcome}"` : ""}
real_codex_next_plugin
cp "$work/codex-plugins.json" "$work/after-${stage}.json"`;
    })
    .join("\n");
  const script = `set -u
. "$LIB"
note() { printf '%s\\n' "$*" >>"$work/notes"; }
isolated_exec() { echo 1; }
instance_id() { echo the-earlier-instance; }
real_codex_stop() { real_codex_running=""; }
real_codex_run() {
  [[ "$1 $2" == "plugin add" ]] || return 0
  [[ ! -e "$work/add-fails" ]] || return 1
  [[ ! -e "$work/add-keeps" ]] || return 0
  local cache=$real_codex_home/plugins/cache/$real_codex_market_name/codex-envoy/1.0.0
  rm -rf -- "$cache" && mkdir -p "$cache" && cp -R -- "$real_codex_market/plugins/codex-envoy/." "$cache"
}
declare -A sid=([codex]=the-thread)
real_codex_market=$work/market real_codex_market_name=legion-plugins real_codex_home=$work/codex-home
real_codex_log=$work/codex.log real_codex_cwd=$work real_codex_base=$work real_codex_bin=codex
real_codex_state=$work/state
for ((stage = 0; stage < ${commits.length}; stage++)); do
  real_codex_stage_dir+=("$work/codex-plugins/$stage")
  real_codex_stage_label+=("plugin $((stage + 1))")
done
real_codex_stage_commit=(${commits.join(" ")})
real_codex_install 0
cp "$work/codex-plugins.json" "$work/after-0.json"
${moves}
`;
  const run = Bun.spawnSync(["bash", "-c", script], {
    env: {
      PATH: process.env.PATH ?? "",
      LIB: join(import.meta.dir, "session-delivery-codex.sh"),
      work,
    },
  });
  expect({ status: run.exitCode, stderr: run.stderr.toString() }).toEqual({
    status: 0,
    stderr: "",
  });
  return commits.map((_, stage) =>
    JSON.parse(readFileSync(join(work, `after-${stage}.json`), "utf8"))
  );
}

test("A move whose plugin install fails leaves the earlier stage's build installed, and the stage fails naming both commits", () => {
  const work = temporary();
  const commits = ["a", "b", "c"].map((digit) => digit.repeat(40));
  // Three builds of one version, each with a channel server of its own.
  const records = codexMoves(
    work,
    commits,
    (commit) => ({ "dist/envoy-channel.js": `// built from ${commit}\n` }),
    { stage: 2, outcome: "fails" }
  );
  expect(installedPluginProblem(records[0] ?? {}, 0)).toBeUndefined();
  expect(installedPluginProblem(records[1] ?? {}, 1)).toBeUndefined();
  const failure = `codex plugin add failed for codex-envoy from plugin 3; see ${join(work, "codex.log")}`;
  expect(records[2]).toEqual({
    installed: commits[1],
    problem: failure,
    stages: commits.map((commit, stage) => ({ commit, label: `plugin ${stage + 1}` })),
  });
  expect(installedPluginProblem(records[2] ?? {}, 2)).toBe(
    `the plugin built from ${commits[1]} is installed, not the one built from ${commits[2]} (plugin 3): ${failure}`
  );
});

test("An installed copy is a stage's build only where it holds every file of it, so a move that leaves an earlier build with the same manifest and channel server fails naming both commits", () => {
  const work = temporary();
  const commits = ["a", "b", "c"].map((digit) => digit.repeat(40));
  // The second and third builds differ only in their hook script.
  const records = codexMoves(
    work,
    commits,
    (commit) => ({
      "dist/envoy-channel.js": `// built from ${commit === commits[0] ? commit : commits[1]}\n`,
      "dist/codex-hook.js": `// built from ${commit}\n`,
    }),
    { stage: 2, outcome: "keeps" }
  );
  expect(installedPluginProblem(records[1] ?? {}, 1)).toBeUndefined();
  const installed = join(work, "codex-home/plugins/cache/legion-plugins/codex-envoy/1.0.0");
  const failure = `codex plugin add installed no copy of codex-envoy from plugin 3 at ${installed}; see ${join(work, "codex.log")}`;
  expect(records[2]).toEqual({
    installed: commits[1],
    problem: failure,
    stages: commits.map((commit, stage) => ({ commit, label: `plugin ${stage + 1}` })),
  });
  expect(installedPluginProblem(records[2] ?? {}, 2)).toBe(
    `the plugin built from ${commits[1]} is installed, not the one built from ${commits[2]} (plugin 3): ${failure}`
  );
});

test("A person's block pasted at a Claude Code or Oh My Pi terminal is judged by its own row only, under the id its plugin gives it, and a Dispatch row of the same words is another input", () => {
  const body =
    "<realtime_delegation>\n  <input>CONVERSATION-TYPED: pasted.</input>\n</realtime_delegation>";
  const claudeRow = {
    line: 7,
    type: "user",
    uuid: "c0ffee",
    message: { role: "user", content: body },
  };
  const piRow = {
    line: 4,
    type: "message",
    id: "p1",
    message: { role: "user", content: [{ type: "text", text: body }], timestamp: 1794614355037 },
  };
  for (const [runtime, typed, id] of [
    ["cc", claudeRow, "u:c0ffee"],
    ["pi", piRow, "u1794614355037"],
  ] as const) {
    const check = typedBlockCase(runtime, "pasted realtime delegation block", "paste", body, 3);
    // The case's row is the session's first row of exactly those words past the line it names.
    const earlier = { ...typed, line: 2 };
    expect(check.select?.([earlier, typed])).toBe(typed);
    expect(
      typedBlockCase(runtime, "block", "paste", body, 7).select?.([earlier, typed])
    ).toBeUndefined();
    const native = frame(id, body);
    expect(problems(inspect(check, [native], [row(id, body)], typed), "shown")).toEqual([]);
    const besideSend = inspect(
      check,
      [native, frame("dispatch-copy", body, "send-x")],
      [row(id, body), row("dispatch-copy", body, "send-x")],
      typed
    );
    expect(problems(besideSend, "shown")).toEqual([]);
    expect(besideSend.wireKeys).toEqual([id]);
    // Drawn under another id, as an event row's or another person's, the block is not shown.
    expect(
      problems(inspect(check, [frame("e:other", body)], [row("e:other", body)], typed), "shown")
    ).not.toEqual([]);
  }
});

test("A terminal session answered an input once a reply after it ends the turn or the person interrupted it, never at a tool call", () => {
  const rows = [
    { line: 1, type: "user", message: { role: "user", content: "words" } },
    { line: 2, type: "assistant", message: { role: "assistant", stop_reason: "tool_use" } },
    { line: 3, type: "message", message: { role: "assistant", stopReason: "toolUse" } },
  ];
  expect(turnEnded(rows, 1)).toBe(false);
  for (const end of [
    { line: 4, type: "assistant", message: { role: "assistant", stop_reason: "end_turn" } },
    { line: 4, type: "assistant", isApiErrorMessage: true, message: { role: "assistant" } },
    { line: 4, type: "message", message: { role: "assistant", stopReason: "stop" } },
    { line: 4, type: "message", message: { role: "assistant", stopReason: "aborted" } },
    // Claude Code's record of the person's Escape, on a reply and on a call.
    {
      line: 4,
      type: "user",
      message: { role: "user", content: [{ type: "text", text: "[Request interrupted by user]" }] },
    },
    {
      line: 4,
      type: "user",
      message: { role: "user", content: "[Request interrupted by user for tool use]" },
    },
  ]) {
    expect(turnEnded([...rows, end], 1)).toBe(true);
    // A reply before the input answers an earlier one.
    expect(turnEnded([...rows, end], 4)).toBe(false);
  }
  // A person's next input, or a tool's result that quotes the interrupt's words, ends no turn.
  for (const row of [
    { line: 4, type: "user", message: { role: "user", content: "next words" } },
    {
      line: 4,
      type: "user",
      message: {
        role: "user",
        content: [
          { type: "tool_result", tool_use_id: "t1", content: "[Request interrupted by user]" },
        ],
      },
    },
  ]) {
    expect(turnEnded([...rows, row], 1)).toBe(false);
  }
});

test("A question case holds the call to the questions and choices the prompt asked, never those of the session's own record, in its frame's form and in the form its opened card draws, and takes its answer from the record", () => {
  const asked = [
    { question: "Which color should Q use?\nPick one.", choices: ["Blue", "Green"] },
    { question: "Which size should Q use?", choices: ["Small", "Large"] },
  ];
  const input = (form: readonly { question: string; choices: readonly string[] }[]) => ({
    questions: form.map(({ question, choices }, index) => ({
      question,
      header: index === 0 ? "Color" : "Size",
      options: choices.map((label) => ({ label })),
      multiSelect: false,
    })),
  });
  const answer = 'User has answered your questions: "Which color should Q use?"="Blue".';
  const callOf = (form: readonly { question: string; choices: readonly string[] }[]) => ({
    line: 10,
    type: "assistant",
    message: {
      role: "assistant",
      content: [{ type: "tool_use", id: "toolu_1", name: "AskUserQuestion", input: input(form) }],
      stop_reason: "tool_use",
    },
  });
  const call = callOf(asked);
  const result = {
    line: 11,
    type: "user",
    message: {
      role: "user",
      content: [{ type: "tool_result", tool_use_id: "toolu_1", content: answer }],
    },
  };
  const rows = [call, result];
  const [callCase, resultCase] = questionCases("ask", 9, asked);
  if (callCase === undefined || resultCase === undefined) throw new Error("two cases expected");
  expect(callCase.select?.(rows)).toBe(call);
  expect(resultCase.select?.(rows)).toBe(result);
  expect(questionCases("ask", 10, asked)[0]?.select?.(rows)).toBeUndefined();
  const expected = {
    form: asked,
    id: "toolu_1",
    name: "AskUserQuestion",
    title: "Which color should Q use?",
    toolKind: "question" as const,
  };
  expect(callCase.tool?.(call, rows)).toEqual({ ...expected, kind: "call" });
  expect(resultCase.tool?.(result, rows)).toEqual({ ...expected, kind: "result", output: answer });
  // A record that asks one question still holds the call to the two the prompt asked.
  const one = callOf(asked.slice(0, 1));
  expect(callCase.tool?.(one, [one, result])).toEqual({ ...expected, kind: "call" });

  const argsText = JSON.stringify(input(asked));
  const turn = (title: string, view: Fields): Fields => ({
    v: 1,
    kind: "message",
    seq: 2,
    publishedAt: 1794614360000,
    message: {
      id: "a1",
      at: 1794614355037,
      order: 2,
      role: "assistant",
      streaming: false,
      model: "anthropic/model-a",
      parts: [
        {
          type: "tool-call",
          toolCallId: "toolu_1",
          toolName: "AskUserQuestion",
          argsText,
          kind: "question",
          title,
          view,
        },
      ],
    },
  });
  const form = (questions: readonly { question: string; choices: readonly string[] }[]): Fields => {
    const [first, ...more] = questions;
    return {
      kind: "question",
      question: first,
      ...(more.length > 0 ? { more } : {}),
    };
  };
  const tool = callCase.tool?.(call, rows);
  const judge = (frame: Fields, card: Row["tools"][number], olderWeb = false) =>
    wordsOf(
      problems(
        assess(
          callCase,
          { row: { line: 1, type: "message" }, tool },
          [
            {
              ...row("a1", ""),
              model: "anthropic/model-a",
              testId: "agent-message-assistant",
              text: [],
              tools: [card],
            },
          ],
          { messages: new Map([["a1", frame]]), results: new Map() },
          "shown",
          new Set(),
          false,
          webOf(olderWeb)
        ),
        "shown"
      )
    );
  // The opened card draws each question's words, its lines joined as the page's text joins them,
  // and its choices.
  const drawn = asked.map(({ question, choices }) => ({
    question: question.replace("\n", " "),
    choices: [...choices],
  }));
  const head = {
    callId: "toolu_1",
    name: "Question from the agent",
    title: "Which color should Q use?",
    args: argsText,
    output: "",
    form: drawn,
  };
  const wrong = ["wrong frame shape, source or rendered content"];
  expect(judge(turn(head.title, form(asked)), head)).toEqual([]);
  // The frame's form holds every question the prompt asked, with its choices, in order.
  expect(judge(turn(head.title, form([...asked].reverse())), head)).toEqual(wrong);
  expect(judge(turn(head.title, form(asked.slice(0, 1))), head)).toEqual(wrong);
  expect(
    judge(turn(head.title, form(asked.map(({ question }) => ({ question, choices: [] })))), head)
  ).toEqual(wrong);
  expect(judge(turn(head.title, { kind: "other" }), head)).toEqual(wrong);
  // So does the form the opened card draws: a page that draws the first question alone, the
  // questions without their choices, or no form at all fails.
  for (const shown of [
    drawn.slice(0, 1),
    drawn.map(({ question }) => ({ question, choices: [] })),
    [],
  ]) {
    expect(judge(turn(head.title, form(asked)), { ...head, form: shown })).toEqual(wrong);
  }
  // A frame and a card that agree on a title other than the asked question's fail.
  expect(judge(turn("Pick one.", form(asked)), { ...head, title: "Pick one." })).toEqual(wrong);
  // An older web draws the call in its generic box, naming its tool and no form: there the frame
  // the head's plugin sent still holds the asked form, and only a frame that does passes.
  const older = {
    callId: null,
    name: "AskUserQuestion",
    title: "",
    args: argsText,
    output: "",
    form: [],
  };
  expect(judge(turn(head.title, form(asked)), older, true)).toEqual([]);
  expect(judge(turn(head.title, form([...asked].reverse())), older, true)).toEqual(wrong);
  expect(judge(turn(head.title, { kind: "other" }), older, true)).toEqual(wrong);
});

test("A shell call's expected title comes from the session's own record: Claude Code's description, else its command's first line, and Oh My Pi's intent, else the tool's name", () => {
  const claude = (input: Fields) => ({
    line: 1,
    type: "assistant",
    message: { role: "assistant", content: [{ type: "tool_use", id: "t1", name: "Bash", input }] },
  });
  expect(bashTitle(claude({ command: "printf hi", description: "Print hi" }), "cc", "t1")).toBe(
    "Print hi"
  );
  expect(bashTitle(claude({ command: "\n  printf hi\nprintf bye" }), "cc", "t1")).toBe("printf hi");
  expect(bashTitle(claude({}), "cc", "t1")).toBe("Bash");
  const pi = (intent?: string) => ({
    line: 1,
    type: "message",
    message: {
      role: "assistant",
      content: [
        { type: "toolCall", id: "t1", name: "bash", arguments: {}, ...(intent ? { intent } : {}) },
      ],
    },
  });
  expect(bashTitle(pi("Print hi"), "pi", "t1")).toBe("Print hi");
  expect(bashTitle(pi(), "pi", "t1")).toBe("bash");
});

test("A person's paste at a terminal is one bracketed paste, and Return follows only once the composer shows the block or its placeholder, each input once", async () => {
  const written: string[] = [];
  let shown = "";
  let echo = (data: string) => data;
  let stopped = false;
  const terminal: DrawnTerminal = {
    tty: {
      write: (data: string) => {
        written.push(data);
        shown += echo(data);
        return data.length;
      },
    } as unknown as Bun.Terminal,
    drawn: () => shown,
    clear: () => {
      shown = "";
    },
    ready: () => true,
    capture: async () => shown,
  };
  const check = () => {
    if (stopped) throw new Error("the test terminal stopped");
  };
  const inputs = personInputs(terminal, check, "the test terminal", AbortSignal.timeout(10_000));
  const block = "<realtime_delegation>\n  <input>pasted</input>\n</realtime_delegation>";
  await inputs.paste(block);
  expect(written).toEqual([`\x1b[200~${block}\x1b[201~`, "\r"]);
  await expect(inputs.paste(block)).rejects.toThrow("already given this input");
  // A long paste stands in the composer as its placeholder.
  echo = () => "[Pasted text #1 +3 lines]";
  written.length = 0;
  await inputs.paste(`${block}\nmore`);
  expect(written.at(-1)).toBe("\r");
  // Oh My Pi 18.18.6 stands a long paste in its composer as an attachment card, with neither the
  // text nor a `[Paste` marker.
  echo = () => "╭── 📄 #1 ───╮\r\n│envoy:     │\r\n╰ +12 lines ─╯";
  written.length = 0;
  const card = `envoy:\n  to: you\n${"  field: value\n".repeat(11)}`;
  const chipped = personInputs(terminal, check, "the test terminal", AbortSignal.timeout(2_000));
  await chipped.paste(card);
  expect(written).toEqual([`\x1b[200~${card}\x1b[201~`, "\r"]);
  // A block the composer never shows is never sent.
  echo = () => "";
  written.length = 0;
  const silent = personInputs(terminal, check, "the test terminal", AbortSignal.timeout(400));
  await expect(silent.paste("never drawn")).rejects.toThrow();
  expect(written).toEqual(["\x1b[200~never drawn\x1b[201~"]);
  stopped = true;
  expect(() => inputs.keys("\r")).toThrow("the test terminal stopped");
});

test("A terminal on the served model takes the stack's base URL, key file and model, and refuses a missing URL or an empty key", async () => {
  const work = temporary();
  const key = join(work, "key");
  const empty = join(work, "empty");
  writeFileSync(key, "gateway-key\n");
  writeFileSync(empty, "\n");
  const url = "http://model-gateway.example:4000";
  expect(
    await servedModelProvider({ ANTHROPIC_BASE_URL: url, SESSION_DELIVERY_MODEL_KEY_FILE: key })
  ).toEqual({ url, key: "gateway-key", model: "claude-haiku-4-5" });
  expect(
    await servedModelProvider({
      ANTHROPIC_BASE_URL: url,
      SESSION_DELIVERY_MODEL_KEY_FILE: key,
      SESSION_DELIVERY_MODEL: "claude-sonnet-4-6",
    })
  ).toEqual({ url, key: "gateway-key", model: "claude-sonnet-4-6" });
  await expect(servedModelProvider({ SESSION_DELIVERY_MODEL_KEY_FILE: key })).rejects.toThrow(
    "ANTHROPIC_BASE_URL"
  );
  await expect(
    servedModelProvider({ ANTHROPIC_BASE_URL: url, SESSION_DELIVERY_MODEL_KEY_FILE: empty })
  ).rejects.toThrow(`The model key file ${empty} is empty`);
  // Oh My Pi's status line names the model by these words once its terminal is ready.
  expect(modelWords("claude-haiku-4-5")).toEqual(["haiku"]);
  expect(modelWords("claude-sonnet-4-6")).toEqual(["sonnet"]);
});

test("A session's window: its largest prompt, and each turn its model refused for the window, named by the turn, in each runtime's own record, never another error", () => {
  const claude = [
    { line: 1, type: "user", message: { role: "user", content: "CC-TURN-ONE please" } },
    {
      line: 2,
      type: "assistant",
      message: {
        role: "assistant",
        stop_reason: "end_turn",
        usage: {
          input_tokens: 10,
          cache_creation_input_tokens: 2_000,
          cache_read_input_tokens: 150_000,
        },
      },
    },
    {
      line: 3,
      type: "user",
      message: { role: "user", content: [{ type: "text", text: "CC-TURN-TWO" }] },
    },
    {
      line: 4,
      type: "assistant",
      isApiErrorMessage: true,
      message: {
        role: "assistant",
        content: [{ type: "text", text: "API Error: 529 Overloaded" }],
      },
    },
    {
      line: 5,
      type: "assistant",
      isApiErrorMessage: true,
      message: { role: "assistant", content: [{ type: "text", text: "Prompt is too long" }] },
    },
  ];
  expect(transcriptWindow(claude)).toEqual({
    largestPrompt: 152_010,
    refusals: [
      "line 5, the turn of line 3 (CC-TURN-TWO): the model refused it for its window: Prompt is too long",
    ],
  });
  const pi = [
    {
      line: 1,
      type: "message",
      message: { role: "user", content: [{ type: "text", text: "PI-TURN" }] },
    },
    {
      line: 2,
      type: "message",
      message: {
        role: "assistant",
        stopReason: "stop",
        usage: { input: 5, cacheRead: 900, cacheWrite: 95 },
      },
    },
    {
      line: 3,
      type: "message",
      message: { role: "assistant", stopReason: "error", errorMessage: "rate limited" },
    },
    {
      line: 4,
      type: "message",
      message: {
        role: "assistant",
        stopReason: "error",
        errorMessage:
          '400 {"type":"error","error":{"message":"prompt is too long: 201234 tokens > 200000 maximum"}}',
      },
    },
  ];
  const piWindow = transcriptWindow(pi);
  expect(piWindow.largestPrompt).toBe(1_000);
  expect(piWindow.refusals).toEqual([
    'line 4, the turn of line 1 (PI-TURN): the model refused it for its window: 400 {"type":"error","error":{"message":"prompt is too long: 201234 tokens > 200000 maximum"}}',
  ]);
  const codex = [
    {
      line: 1,
      type: "event_msg",
      payload: {
        type: "item_completed",
        item: { type: "UserMessage", content: [{ type: "text", text: "CODEX-TURN" }] },
      },
    },
    {
      line: 2,
      type: "event_msg",
      payload: { type: "token_count", info: { last_token_usage: { input_tokens: 33_168 } } },
    },
    { line: 3, type: "event_msg", payload: { type: "task_complete", error: null } },
    {
      line: 4,
      type: "event_msg",
      payload: {
        type: "task_complete",
        error: {
          message: "Codex ran out of room in the model's context window.",
          codex_error_info: "context_window_exceeded",
        },
      },
    },
  ];
  expect(transcriptWindow(codex)).toEqual({
    largestPrompt: 33_168,
    refusals: [
      "line 4, the turn of line 1 (CODEX-TURN): the model refused it for its window: Codex ran out of room in the model's context window. context_window_exceeded",
    ],
  });
  // A refusal fails the session's report; a window the model never refused passes it.
  const refused = windowReport("phase", "cc.jsonl", claude);
  expect(refused.failures).toHaveLength(1);
  expect(refused.verdict).toBeUndefined();
  const kept = windowReport("phase", "cc.jsonl", claude.slice(0, 4));
  expect({ failures: kept.failures, verdict: kept.verdict, evidence: kept.evidence }).toEqual({
    failures: [],
    verdict: "shown",
    evidence: { transcript: "cc.jsonl", largestPrompt: 152_010 },
  });
});

test("The stack's session windows are read from every transcript under its sessions directory that records a model call, and from none where the stack made no such directory", async () => {
  const sessions = join(temporary(), "sessions");
  mkdirSync(join(sessions, "cc", "projects", "cwd"), { recursive: true });
  mkdirSync(join(sessions, "pi"), { recursive: true });
  const refused = join(sessions, "cc", "projects", "cwd", "a.jsonl");
  writeFileSync(
    refused,
    `${[
      { type: "user", message: { role: "user", content: "CC-TURN" } },
      {
        type: "assistant",
        isApiErrorMessage: true,
        message: { role: "assistant", content: [{ type: "text", text: "Prompt is too long" }] },
      },
    ]
      .map((line) => JSON.stringify(line))
      .join("\n")}\n`
  );
  const called = join(sessions, "pi", "b.jsonl");
  writeFileSync(
    called,
    `${JSON.stringify({ type: "message", message: { role: "assistant", stopReason: "stop", usage: { input: 42 } } })}\n`
  );
  writeFileSync(join(sessions, "pi", "c.jsonl"), `${JSON.stringify({ type: "session" })}\n`);
  expect(await sessionWindows(sessions)).toEqual([
    {
      transcript: refused,
      largestPrompt: 0,
      refusals: [
        "line 2, the turn of line 1 (CC-TURN): the model refused it for its window: Prompt is too long",
      ],
    },
    { transcript: called, largestPrompt: 42, refusals: [] },
  ]);
  expect(await sessionWindows(join(sessions, "missing"))).toEqual([]);
});

test("live-conversation.ts --help prints its usage and exits 0, starting nothing", () => {
  const run = Bun.spawnSync(
    [process.execPath, join(import.meta.dir, "..", "live-conversation.ts"), "--help"],
    {
      env: { PATH: process.env.PATH ?? "", HOME: process.env.HOME ?? "" },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  expect({ exit: run.exitCode, stderr: run.stderr.toString() }).toEqual({ exit: 0, stderr: "" });
  expect(run.stdout.toString()).toStartWith("bun scripts/e2e/live-conversation.ts");
});

test("A paste has landed where the terminal drew its whole text or the placeholder it stands in for it, Claude Code's marker or Oh My Pi's attachment card", () => {
  const card = `envoy:\n  to: you\n${"  field: value\n".repeat(11)}`;
  expect(pasteLanded(card.replaceAll("\n", "\n  "), card)).toBe(true);
  expect(pasteLanded("> [Pasted text #1 +12 lines]", card)).toBe(true);
  expect(pasteLanded("╭── 📄 #1 ───╮\n│envoy:     │\n╰ +12 lines ─╯", card)).toBe(true);
  // An empty composer, or one holding other words, holds no paste.
  expect(pasteLanded("╭──────────────╮\n│ >            │\n╰──────────────╯", card)).toBe(false);
  expect(pasteLanded("envoy:\n  to: you", card)).toBe(false);
});

test("A pasted block is confirmed from the session's transcript, its own row of exactly its words, and a paste joined to a block the composer still held fails naming what reached the session", async () => {
  const file = join(temporary(), "session.jsonl");
  const person = (content: string) =>
    `${JSON.stringify({ type: "user", message: { role: "user", content } })}\n`;
  writeFileSync(file, person("earlier words"));
  const journal = new Journal(file);
  const all = (rows: TranscriptRow[]) => rows;
  // The bounds are waitFor's own deadlines on the platform clock, which this test runs out.
  const bounds = { reach: 300, turn: 300, interrupt: 300 };
  const signal = AbortSignal.timeout(10_000);
  const card = "envoy:\n  to: you\n  summary: the person pasted this card.";
  const delegation =
    "<realtime_delegation>\n  <input>the person pasted this block.</input>\n</realtime_delegation>";
  await expect(reached(journal, all, delegation, 1, bounds, signal)).rejects.toThrow(
    "no input reached it"
  );
  appendFileSync(file, person(`${card}\n${delegation}`));
  await expect(reached(journal, all, delegation, 1, bounds, signal)).rejects.toThrow(
    `the inputs that reached it: line 2: ${JSON.stringify(`${card}\n${delegation}`.slice(0, 120))}`
  );
  appendFileSync(file, person(delegation));
  expect((await reached(journal, all, delegation, 1, bounds, signal)).line).toBe(3);
});

test("A terminal takes no input while a turn runs: a turn still running at its bound is interrupted with Escape and fails, naming it", async () => {
  const signal = AbortSignal.timeout(10_000);
  const all = (rows: TranscriptRow[]) => rows;
  // The bounds are waitFor's own deadlines on the platform clock, which this test runs out.
  const bounds = { reach: 300, turn: 300, interrupt: 300 };
  const row = (value: Fields) => `${JSON.stringify(value)}\n`;
  const input = row({ type: "user", message: { role: "user", content: "the block" } });
  const call = row({
    type: "assistant",
    message: { role: "assistant", stop_reason: "tool_use", content: [] },
  });
  const interrupt = row({
    type: "user",
    message: {
      role: "user",
      content: [{ type: "text", text: "[Request interrupted by user for tool use]" }],
    },
  });
  const session = (rows: string) => {
    const file = join(temporary(), "session.jsonl");
    writeFileSync(file, rows);
    return { file, journal: new Journal(file) };
  };
  const pressed: string[] = [];
  const ended = session(
    input + row({ type: "assistant", message: { role: "assistant", stop_reason: "end_turn" } })
  );
  await turnOver({ keys: (keys) => pressed.push(keys) }, ended.journal, all, 1, bounds, signal);
  expect(pressed).toEqual([]);
  // A call that waits on a dialog holds the turn: Escape interrupts it, and Claude Code records so.
  const held = session(input + call);
  const stops = {
    keys: (keys: string) => {
      pressed.push(keys);
      appendFileSync(held.file, interrupt);
    },
  };
  const failure = turnOver(stops, held.journal, all, 1, bounds, signal);
  await expect(failure).rejects.toThrow(
    /^The turn of line 1 did not end within 0\.3 s; Escape interrupted it$/
  );
  expect(pressed).toEqual(["\x1b"]);
  const stuck = session(input + call);
  await expect(
    turnOver({ keys: (keys) => pressed.push(keys) }, stuck.journal, all, 1, bounds, signal)
  ).rejects.toThrow("Escape interrupted it, and it had not ended 0.3 s later");
});

test("A paste step keeps the screen before the paste and after the turn, and returns only once the turn the block opened ended", async () => {
  const file = join(temporary(), "session.jsonl");
  const append = (value: Fields) => appendFileSync(file, `${JSON.stringify(value)}\n`);
  writeFileSync(file, "");
  append({ type: "user", message: { role: "user", content: "start" } });
  const events: string[] = [];
  // The session ends the block's turn only at the third read after the paste: once the step found
  // the block's row and then saw the turn still running.
  let readsAfterPaste: number | undefined;
  class Session extends Journal {
    override read() {
      if (readsAfterPaste !== undefined && ++readsAfterPaste === 3) {
        events.push("turn ends");
        append({ type: "assistant", message: { role: "assistant", stop_reason: "end_turn" } });
      }
      return super.read();
    }
  }
  const journal = new Session(file);
  const all = (rows: TranscriptRow[]) => rows;
  const signal = AbortSignal.timeout(10_000);
  const bounds = { reach: 5_000, turn: 5_000, interrupt: 5_000 };
  const block = "<local-command-stdout>the person pasted this block.</local-command-stdout>";
  const keep = async (moment: string) => {
    events.push(moment);
  };
  const terminal = {
    paste: async (body: string) => {
      events.push("paste");
      append({ type: "user", message: { role: "user", content: body } });
      readsAfterPaste = 0;
    },
    keys: (keys: string) => {
      events.push(`keys ${JSON.stringify(keys)}`);
    },
  };
  const row = await pasteBlock(terminal, journal, all, block, 1, keep, signal, bounds);
  expect(row.line).toBe(2);
  expect(events).toEqual(["before", "paste", "turn ends", "after"]);
  // A paste the terminal never showed keeps the screen after it too, and fails with its reason.
  events.length = 0;
  const unshown = {
    paste: async () => {
      events.push("paste");
      throw new Error("Timed out waiting for the test terminal to show the pasted block");
    },
    keys: terminal.keys,
  };
  await expect(pasteBlock(unshown, journal, all, block, 3, keep, signal, bounds)).rejects.toThrow(
    "Timed out waiting for the test terminal to show the pasted block"
  );
  expect(events).toEqual(["before", "paste", "after"]);
});

test("A terminal phase keeps each screen it captures, numbered in order, and the session's transcript", async () => {
  const directory = join(temporary(), "evidence");
  let screen = "first screen";
  const kept = terminalEvidence(directory, { capture: async () => screen });
  await kept.screen("pasted Envoy card before");
  screen = "second screen";
  await kept.screen("pasted Envoy card after");
  const transcript = join(temporary(), "0e3c.jsonl");
  writeFileSync(transcript, '{"type":"user"}\n');
  await kept.transcript(new Journal(transcript));
  // A session that never wrote its file leaves none to keep.
  await kept.transcript(new Journal(join(temporary(), "never-written.jsonl")));
  expect(readdirSync(directory).sort()).toEqual([
    "01-pasted-Envoy-card-before.txt",
    "02-pasted-Envoy-card-after.txt",
    "0e3c.jsonl",
  ]);
  expect(readFileSync(join(directory, "01-pasted-Envoy-card-before.txt"), "utf8")).toBe(
    "first screen\n"
  );
  expect(readFileSync(join(directory, "0e3c.jsonl"), "utf8")).toBe('{"type":"user"}\n');
});

test("The question form's page is read from the terminal's emulated screen: each question where it offers its choices, then its review page, and never the prompt's words above it", async () => {
  const screen = new Screen({ cols: 120, rows: 44, allowProposedApi: true });
  const questions = ["Which color should Q-7 use?", "Which size should Q-7 use?"];
  const prompt = `> Call AskUserQuestion: first "${questions[0]}", then "${questions[1]}".`;
  screen.write(`\x1b[2J\x1b[H${prompt}\r\n\r\n`);
  expect(formPage(await parsedRows(screen), questions)).toBeUndefined();
  // Claude Code 2.1.310's form, as the terminal drew it in the standard run.
  screen.write(
    [
      "─".repeat(50),
      " ←  ☐ Color  ☐ Size  ✔ Submit  →",
      "",
      questions[0],
      "",
      "❯ 1. Blue",
      "     Blue color option",
      "  2. Green",
      "     Green color option",
      "",
      "Enter to select · Tab/Arrow keys to navigate · Esc to cancel",
    ].join("\r\n")
  );
  expect(formPage(await parsedRows(screen), questions)).toBe(0);
  // The next question is drawn over the first, in place.
  screen.write(`\x1b[6;1H\x1b[2K${questions[1]}`);
  expect(formPage(await parsedRows(screen), questions)).toBe(1);
  screen.write(
    `\x1b[3;1H\x1b[J${[
      "─".repeat(50),
      " ←  ☒ Color  ☒ Size  ✔ Submit  →",
      "",
      "Review your answers",
      "",
      ` ● ${questions[0]}`,
      "   → Blue",
      ` ● ${questions[1]}`,
      "   → Small",
      "",
      "Ready to submit your answers?",
      "",
      "❯ 1. Submit answers",
      "  2. Cancel",
    ].join("\r\n")}`
  );
  expect(formPage(await parsedRows(screen), questions)).toBe("submit");
  // Once submitted, the form is gone.
  screen.write("\x1b[3;1H\x1b[J⏺ CONVERSATION-QUESTION-DONE");
  expect(formPage(await parsedRows(screen), questions)).toBeUndefined();
});

type AskedForm = { question: string; choices: string[] }[];
/** A test terminal of `questionTerminal`, and the page each Return it took found. */
type QuestionTerminal = {
  session: Pick<NativeTerminal, "submit" | "keys" | "capture" | "journal">;
  presses: (number | "submit" | "done" | undefined)[];
};

/**
 * A Claude Code terminal at which the person's prompt draws an AskUserQuestion form of `drawn`'s
 * questions, one page at a time as Claude Code 2.1.310 draws it, and each Return takes the page it
 * shows to the next, the first one `slow` ms later. At Return on the review page it writes, to a
 * transcript of its own in `directory`, the call with `recorded`'s questions, the answer `answer`
 * and the turn's end. `early` writes the call and its answer at the prompt with no form drawn, as a
 * refused call answered at once does, and `noTool` answers the prompt without the tool. `presses`
 * records the page each Return found.
 */
function questionTerminal(
  directory: string,
  drawn: AskedForm,
  {
    recorded = drawn,
    answer = { words: 'User has answered your questions: "Color"="Blue", "Size"="Small".' },
    early = false,
    noTool = false,
    slow = 0,
  }: {
    recorded?: AskedForm;
    answer?: { words: string; error?: boolean };
    early?: boolean;
    noTool?: boolean;
    slow?: number;
  } = {}
): QuestionTerminal {
  const path = join(directory, "question.jsonl");
  writeFileSync(path, "");
  const write = (row: Fields) =>
    appendFileSync(path, `${JSON.stringify({ ...row, timestamp: new Date().toISOString() })}\n`);
  const call = {
    type: "assistant",
    message: {
      role: "assistant",
      content: [
        {
          type: "tool_use",
          id: "toolu_q",
          name: "AskUserQuestion",
          input: {
            questions: recorded.map(({ question, choices }) => ({
              question,
              options: choices.map((label) => ({ label })),
            })),
          },
        },
      ],
      stop_reason: "tool_use",
    },
  };
  const result = {
    type: "user",
    message: {
      role: "user",
      content: [
        {
          type: "tool_result",
          tool_use_id: "toolu_q",
          content: answer.words,
          ...(answer.error === true && { is_error: true }),
        },
      ],
    },
  };
  const reply = {
    type: "assistant",
    message: {
      role: "assistant",
      content: [{ type: "text", text: "CONVERSATION-QUESTION-DONE" }],
      stop_reason: "end_turn",
    },
  };
  let prompt = "";
  let page: number | "submit" | "done" | undefined;
  let moving = false;
  const presses: (number | "submit" | "done" | undefined)[] = [];
  const bar = (answered: boolean) =>
    ` ←  ${answered ? "☒" : "☐"} Color  ${answered ? "☒" : "☐"} Size  ✔ Submit  →`;
  const session = {
    journal: new Journal(path),
    async submit(words: string) {
      prompt = words;
      write({ type: "user", message: { role: "user", content: words } });
      if (noTool) {
        write(reply);
      } else if (early) {
        write(call);
        write(result);
      } else {
        page = 0;
      }
    },
    keys(sequence: string) {
      if (sequence !== "\r") return;
      presses.push(page);
      if (moving || page === undefined || page === "done") return;
      const from = page;
      const next = () => {
        if (from === "submit") {
          page = "done";
          write(call);
          write(result);
          write(reply);
        } else {
          page = from + 1 < drawn.length ? from + 1 : "submit";
        }
      };
      if (slow === 0 || presses.length > 1) return next();
      moving = true;
      setTimeout(() => {
        moving = false;
        next();
      }, slow);
    },
    async capture() {
      const form =
        page === undefined || page === "done"
          ? ["⏺ CONVERSATION-QUESTION-DONE"]
          : page === "submit"
            ? [
                "─".repeat(50),
                bar(true),
                "Review your answers",
                "Ready to submit your answers?",
                "❯ 1. Submit answers",
                "  2. Cancel",
              ]
            : [
                "─".repeat(50),
                bar(false),
                drawn[page]?.question ?? "",
                ...(drawn[page]?.choices.map((choice, index) => `  ${index + 1}. ${choice}`) ?? []),
                "Enter to select · Tab/Arrow keys to navigate · Esc to cancel",
              ];
      return [`> ${prompt}`, "", ...form].join("\n");
    },
  };
  return { session, presses };
}

const questionAsked: AskedForm = [
  { question: "Which color should CONVERSATION-QUESTION-7 use?", choices: ["Blue", "Green"] },
  { question: "Which size should CONVERSATION-QUESTION-7 use?", choices: ["Small", "Large"] },
];

/** `answerQuestionForm` at `terminal`, with every row in scope, the screens it keeps in `kept`. */
function answerAt(terminal: QuestionTerminal, kept: string[] = []) {
  return answerQuestionForm(
    terminal.session,
    (rows) => rows,
    "Call the AskUserQuestion tool once.",
    questionAsked,
    0,
    async (label) => {
      kept.push(label);
    },
    AbortSignal.timeout(20_000),
    15_000
  );
}

test("The question form is answered once on each page as the terminal draws it, and the answer is the result Claude Code wrote after Submit answers", async () => {
  const terminal = questionTerminal(temporary(), questionAsked);
  const kept: string[] = [];
  const result = await answerAt(terminal, kept);
  expect(result.line).toBe(3);
  expect(terminal.presses).toEqual([0, 1, "submit"]);
  expect(kept).toEqual(["form question 1", "form question 2", "form submit"]);
});

test("A question page the form takes a while to leave is pressed once, and its next page only once the terminal draws it", async () => {
  // Past the 3 s at which a fixed wait would press the first page again. The driver's wait runs on
  // real timers, so the page stands that long in real time.
  const terminal = questionTerminal(temporary(), questionAsked, { slow: 3_300 });
  await answerAt(terminal);
  expect(terminal.presses).toEqual([0, 1, "submit"]);
});

test("A question answer fails where Claude Code refused the call, answered it before Submit answers, answered without the tool, asked other questions, or names no choice chosen", async () => {
  const refused =
    "<tool_use_error>AskUserQuestion is not available in this session</tool_use_error>";
  await expect(
    answerAt(
      questionTerminal(temporary(), questionAsked, {
        early: true,
        answer: { words: refused, error: true },
      })
    )
  ).rejects.toThrow(
    `Claude Code answered the AskUserQuestion call with an error: ${JSON.stringify(refused)}`
  );
  const unasked = questionTerminal(temporary(), questionAsked, { early: true });
  await expect(answerAt(unasked)).rejects.toThrow(
    "Claude Code answered the AskUserQuestion call before the driver pressed Submit answers"
  );
  expect(unasked.presses).toEqual([]);
  await expect(
    answerAt(questionTerminal(temporary(), questionAsked, { noTool: true }))
  ).rejects.toThrow(
    'Claude Code offered no AskUserQuestion: asked "Call the AskUserQuestion tool once.", it answered "CONVERSATION-QUESTION-DONE"'
  );
  const first = questionAsked.slice(0, 1);
  await expect(answerAt(questionTerminal(temporary(), first, { recorded: first }))).rejects.toThrow(
    `The session's AskUserQuestion asked ${JSON.stringify(first)}, not ${JSON.stringify(questionAsked)}`
  );
  const choices = questionAsked.map(({ question }) => ({ question, choices: ["Green", "Large"] }));
  await expect(
    answerAt(questionTerminal(temporary(), questionAsked, { recorded: choices }))
  ).rejects.toThrow("The session's AskUserQuestion asked");
  await expect(
    answerAt(
      questionTerminal(temporary(), questionAsked, {
        answer: { words: 'User has answered your questions: "Color"="Blue".' },
      })
    )
  ).rejects.toThrow('The AskUserQuestion answer names no "Small", the choices the driver chose');
});

test("The Claude Code terminal's settings ask the model nothing for a `!` command, and with dontAsk refuse a call that would ask the person's permission", () => {
  expect(terminalSettings("history", "/memory", true)).toEqual({
    respondToBashCommands: false,
    autoMemoryEnabled: false,
    permissions: { defaultMode: "dontAsk" },
  });
  expect(terminalSettings("history", "/memory", false)).toEqual({
    respondToBashCommands: false,
    autoMemoryEnabled: false,
  });
  expect(terminalSettings("resource", "/memory", false)).toEqual({
    respondToBashCommands: false,
    autoMemoryEnabled: true,
    autoMemoryDirectory: "/memory",
  });
});
