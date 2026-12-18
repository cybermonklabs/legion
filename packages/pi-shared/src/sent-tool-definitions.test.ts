import { expect, test } from "bun:test";
import { sentToolDescription, TOOL_DESCRIPTION_CHANGED_MESSAGE } from "./sent-tool-definitions";

// Branch entries as Oh My Pi's session file holds them.
const LOADED = "LEGION-DESCRIPTION-B: the tool this build registers.";
const SENT = "LEGION-DESCRIPTION-A: the tool an earlier build registered.";

/** Oh My Pi's record of the definitions a request sent (`tool-definitions`, session-tools.ts at
 *  the pin): each tool's wire fields. */
function definitions(...tools: readonly { readonly name: string; readonly description: string }[]) {
  return {
    type: "custom",
    customType: "tool-definitions",
    data: tools.map((tool) => ({
      ...tool,
      parameters: { type: "object", properties: { op: { type: "string" } } },
    })),
  };
}
const reply = { type: "message", message: { role: "assistant", content: [] } };
const ask = { type: "message", message: { role: "user", content: [] } };
const compaction = { type: "compaction", summary: "The conversation so far." };
const resetBoundary = { type: "reset_boundary" };
/** The hidden message a process sent to give the model `description` as `tool`'s. */
function given(tool: string, description: string) {
  return {
    type: "custom_message",
    customType: TOOL_DESCRIPTION_CHANGED_MESSAGE,
    content: description,
    display: false,
    details: { tool, description },
  };
}

test("a session whose requests carried another description keeps it and gets this build's once at the tail", () => {
  const kept = sentToolDescription(
    [ask, definitions({ name: "legion", description: SENT }), reply],
    "legion",
    LOADED
  );
  expect(kept.description).toBe(SENT);
  expect(kept.notice).toMatchObject({
    customType: TOOL_DESCRIPTION_CHANGED_MESSAGE,
    display: false,
    details: { tool: "legion", description: LOADED },
  });
  expect(kept.notice?.content).toContain(LOADED);
  expect(kept.notice?.content).not.toContain(SENT);
});

test("a session whose requests carried this build's description, or recorded none, changes nothing", () => {
  const same = [ask, definitions({ name: "legion", description: LOADED }), reply];
  expect(sentToolDescription(same, "legion", LOADED)).toEqual({
    description: LOADED,
    notice: undefined,
  });
  // Oh My Pi records definitions only where the provider keeps the request's tool declaration.
  expect(sentToolDescription([ask, reply], "legion", LOADED)).toEqual({
    description: LOADED,
    notice: undefined,
  });
  expect(sentToolDescription([], "legion", LOADED)).toEqual({
    description: LOADED,
    notice: undefined,
  });
  // Another tool's record says nothing of this one.
  const other = [ask, definitions({ name: "read", description: SENT }), reply];
  expect(sentToolDescription(other, "legion", LOADED)).toEqual({
    description: LOADED,
    notice: undefined,
  });
});

test("the newest record of the tool decides", () => {
  const entries = [
    ask,
    definitions({ name: "legion", description: LOADED }, { name: "read", description: "Reads." }),
    reply,
    ask,
    definitions({ name: "legion", description: SENT }),
    reply,
  ];
  expect(sentToolDescription(entries, "legion", LOADED).description).toBe(SENT);
  const back = [...entries, ask, definitions({ name: "legion", description: LOADED }), reply];
  expect(sentToolDescription(back, "legion", LOADED).description).toBe(LOADED);
});

// Oh My Pi writes a definition once per change over the whole branch, so a request after a cut
// that sent the same tools leaves no record after the cut.
test("a record before the latest cut stands for the requests made after it", () => {
  for (const cut of [compaction, resetBoundary]) {
    const entries = [
      ask,
      definitions({ name: "legion", description: SENT }),
      reply,
      cut,
      ask,
      reply,
    ];
    const kept = sentToolDescription(entries, "legion", LOADED);
    expect(kept.description).toBe(SENT);
    expect(kept.notice?.details).toEqual({ tool: "legion", description: LOADED });
  }
});

// The first request after a cut sends this build's description: the rule the process that made
// the cut kept when it changed the tool back at its compaction.
test("a branch with no request since its latest cut sends this build's description", () => {
  for (const cut of [compaction, resetBoundary]) {
    const entries = [ask, definitions({ name: "legion", description: SENT }), reply, cut];
    expect(sentToolDescription(entries, "legion", LOADED)).toEqual({
      description: LOADED,
      notice: undefined,
    });
  }
});

test("a description given since the latest cut is not given again", () => {
  const told = [
    ask,
    definitions({ name: "legion", description: SENT }),
    reply,
    given("legion", LOADED),
  ];
  expect(sentToolDescription(told, "legion", LOADED)).toEqual({
    description: SENT,
    notice: undefined,
  });
  // A message for another tool, or one before the latest cut, gave the model nothing of this one.
  const otherTool = [
    ask,
    definitions({ name: "legion", description: SENT }),
    reply,
    given("read", LOADED),
  ];
  expect(sentToolDescription(otherTool, "legion", LOADED).notice?.details).toEqual({
    tool: "legion",
    description: LOADED,
  });
  const beforeCut = [
    ask,
    definitions({ name: "legion", description: SENT }),
    given("legion", LOADED),
    reply,
    compaction,
    ask,
    reply,
  ];
  expect(sentToolDescription(beforeCut, "legion", LOADED).notice?.details).toEqual({
    tool: "legion",
    description: LOADED,
  });
});

// A relaunch back onto the build whose description the tools carry, after another build gave the
// model its own, gives the model this one again.
test("a session that was given another description gets this build's, whatever its tools carry", () => {
  const told = [
    ask,
    definitions({ name: "legion", description: LOADED }),
    reply,
    given("legion", SENT),
  ];
  const kept = sentToolDescription(told, "legion", LOADED);
  expect(kept.description).toBe(LOADED);
  expect(kept.notice?.details).toEqual({ tool: "legion", description: LOADED });
});

test("a record this build cannot read is passed over", () => {
  const unreadable = [
    { type: "custom", customType: "tool-definitions", data: { legion: SENT } },
    { type: "custom", customType: "tool-definitions", data: [{ name: "legion", description: 3 }] },
    { type: "custom", customType: "tool-definitions" },
    {
      type: "custom_message",
      customType: TOOL_DESCRIPTION_CHANGED_MESSAGE,
      details: { tool: "legion" },
    },
  ];
  expect(sentToolDescription([ask, ...unreadable, reply], "legion", LOADED)).toEqual({
    description: LOADED,
    notice: undefined,
  });
  const behind = [ask, definitions({ name: "legion", description: SENT }), ...unreadable, reply];
  expect(sentToolDescription(behind, "legion", LOADED).description).toBe(SENT);
});
