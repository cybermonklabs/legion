import { expect, test } from "bun:test";
import type { Row } from "./live-conversation-browser";
import { assess, type Check, literalTagsExposed, problems } from "./live-conversation-check";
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
  baseline = false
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
    baseline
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
