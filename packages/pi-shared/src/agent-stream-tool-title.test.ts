import { describe, expect, test } from "bun:test";

import {
  AGENT_STREAM_LIMITS,
  type AgentStreamFrame,
  type AgentStreamPart,
} from "@legion/contracts";
import { AgentStreamPublisher } from "./agent-stream";

const SUBJECT = "agentstream.s1.frames";

const TITLE_KEYS = [
  "i",
  "title",
  "subject",
  "description",
  "summary",
  "command",
  "cmd",
  "pattern",
  "path",
  "file_path",
  "notebook_path",
  "query",
  "url",
  "name",
  "skill",
  "to",
  "prompt",
] as const;

function publishedCall(args: unknown): Extract<AgentStreamPart, { type: "tool-call" }> {
  const frames: AgentStreamFrame[] = [];
  const publisher = new AgentStreamPublisher({
    now: () => 1_000,
    publish: (_subject, payload) => void frames.push(JSON.parse(payload) as AgentStreamFrame),
    transcriptSources: () => ({ kind: "none" }),
  });
  publisher.noteViewer();
  publisher.record(
    SUBJECT,
    {
      content: [{ arguments: args, id: "call-1", name: "tool", type: "toolCall" }],
      role: "assistant",
      timestamp: 50,
    },
    false
  );
  const frame = frames.at(-1);
  const part = frame?.kind === "message" ? frame.message.parts[0] : undefined;
  if (part?.type !== "tool-call") throw new Error("the publisher sent no tool call");
  return part;
}

function titleOf(args: unknown): string | undefined {
  return publishedCall(args).title;
}

describe("a tool call's title", () => {
  test.each(TITLE_KEYS.map((key, index) => [key, index] as const))(
    "%s wins over every key after it",
    (key, index) => {
      const args = Object.fromEntries(
        TITLE_KEYS.slice(index).map((later) => [later, `the ${later}`])
      );
      expect(titleOf(args)).toBe(`the ${key}`);
    }
  );

  test("a key whose value is only white space or not a string gives way to the next", () => {
    expect(
      titleOf({ command: ["sh", "-c", "ls"], description: " \n\t ", i: 3, path: "notes.md" })
    ).toBe("notes.md");
  });

  test.each([
    [
      "Claude Code Bash",
      { command: "bun test", description: "Run the unit tests" },
      "Run the unit tests",
    ],
    ["Claude Code Read", { file_path: "/work/notes.md", limit: 20 }, "/work/notes.md"],
    [
      "Claude Code Edit",
      { file_path: "/work/notes.md", new_string: "b", old_string: "a" },
      "/work/notes.md",
    ],
    ["Claude Code Skill", { args: "--fast", skill: "code-review" }, "code-review"],
    [
      "Claude Code TaskCreate",
      { activeForm: "Reading the notes", description: "Every file", subject: "Read the notes" },
      "Read the notes",
    ],
    [
      "Claude Code TaskUpdate with a subject",
      { subject: "Count the files", taskId: "2" },
      "Count the files",
    ],
    [
      "Claude Code SendMessage",
      {
        message: "Check the relay too.",
        summary: "Ask for the relay check",
        to: "a653ec4b9c392e659",
      },
      "Ask for the relay check",
    ],
    [
      "Claude Code NotebookEdit",
      { cell_id: "c1", new_source: "print(1)", notebook_path: "/work/run.ipynb" },
      "/work/run.ipynb",
    ],
    ["Oh My Pi bash", { command: "bun test", i: "run the unit tests" }, "run the unit tests"],
    ["Oh My Pi read", { i: "read the notes", path: "notes.md" }, "read the notes"],
    [
      "Oh My Pi edit",
      { i: "fix the typo", input: "[notes.md#1A2B]\nPUT 1.=1:\n+fixed" },
      "fix the typo",
    ],
    [
      "Oh My Pi task",
      { context: "# Goal", i: "review both halves", tasks: [{ name: "Reviewer" }] },
      "review both halves",
    ],
    ["Oh My Pi todo", { i: "close the first step", ops: [{ op: "done" }] }, "close the first step"],
    [
      "Oh My Pi grep",
      { i: "find the callers", path: "src", pattern: "toolTitle" },
      "find the callers",
    ],
    ["Codex exec_command", { cmd: "echo step", yield_time_ms: 1000 }, "echo step"],
  ] as const)("%s reads as the call's own words", (_runtime, args, title) => {
    expect(titleOf(args)).toBe(title);
  });

  test.each([
    ["Claude Code TaskUpdate of a status alone", { status: "completed", taskId: "1" }],
    ["Claude Code TodoWrite", { todos: [{ content: "Read the notes", status: "pending" }] }],
    [
      "an Oh My Pi task batch whose children have names and descriptions",
      {
        context: "# Goal",
        tasks: [{ description: "Review the relay", name: "RelayReviewer" }],
      },
    ],
    [
      "Codex tool_search, whose query is nested",
      { arguments: { query: "find the tool" }, execution: "client" },
    ],
    [
      "a Codex code-mode exec, whose argument is a script",
      'text(await tools.exec_command({cmd:"pwd"}))',
    ],
    ["a list", ["description", "path"]],
    ["no arguments", undefined],
  ] as const)("%s has no title", (_case, args) => {
    expect(publishedCall(args)).not.toHaveProperty("title");
  });

  test("white space folds to one line", () => {
    expect(titleOf({ description: "  Run\n\tthe   unit\r\n tests \u2028" })).toBe(
      "Run the unit tests"
    );
  });

  test("a title past the cap ends in an ellipsis at the cap", () => {
    const cap = AGENT_STREAM_LIMITS.toolTitleChars;
    expect(titleOf({ description: "d".repeat(cap) })).toBe("d".repeat(cap));
    expect(titleOf({ description: "d".repeat(cap + 1) })).toBe(`${"d".repeat(cap - 1)}…`);
    expect(titleOf({ description: `${"d".repeat(cap - 2)}\u{1f989}tail` })).toBe(
      `${"d".repeat(cap - 2)}…`
    );
  });

  test("the title comes from the whole arguments, past the cut of their text", () => {
    const call = publishedCall({
      old_string: "x".repeat(AGENT_STREAM_LIMITS.toolChars + 10),
      file_path: "/work/notes.md",
    });
    expect(call.argsText).not.toContain("file_path");
    expect(call.title).toBe("/work/notes.md");
  });
});
