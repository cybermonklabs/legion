import { describe, expect, test } from "bun:test";
import { dispatchOperations } from "./score";

type Entries = Parameters<typeof dispatchOperations>[0];

function bashRun(command: string, output: string, exitCode: number): Entries {
  return [
    {
      timestamp: "2027-01-02T00:00:00.000Z",
      message: {
        role: "assistant",
        content: [{ type: "toolCall", id: "call-1", name: "bash", arguments: { command } }],
      },
    },
    {
      timestamp: "2027-01-02T00:00:01.000Z",
      message: {
        role: "toolResult",
        toolCallId: "call-1",
        isError: exitCode !== 0,
        content: [{ type: "text", text: `${output}\n\nCommand exited with code ${exitCode}` }],
        details: { exitCode },
      },
    },
  ] as Entries;
}

const problem = JSON.stringify({
  type: "urn:legion:cli:problem:SERVER_REFUSED_FLAG",
  title: "Command failed",
  status: 422,
  detail: "the server refused --due-date",
  code: "SERVER_REFUSED_FLAG",
});

describe("dispatchOperations", () => {
  test("reads the Go dispatch's RFC 9457 problem as the refusal of a grouped command", () => {
    const command = "dispatch issue update DSP-1 --due-date 2027-01-09; dispatch read DSP-1";
    expect(dispatchOperations(bashRun(command, `${problem}\nDSP-1 Sample issue`, 0))).toEqual([
      { command: "issue-update", tool: "dispatch_issue_update", refusal: problem },
      { command: "read", tool: "dispatch_read", refusal: undefined },
    ]);
  });

  test("reads a usage problem, which names no command, as the refusal of the call before it", () => {
    const usage = JSON.stringify({
      type: "urn:legion:cli:problem:USAGE",
      title: "Usage",
      detail: "dispatch issue-update is retired. Use dispatch issue update KEY.",
      code: "USAGE",
    });
    const command = "dispatch issue-update --issue DSP-1; dispatch read DSP-1";
    expect(dispatchOperations(bashRun(command, `${usage}\nDSP-1 Sample issue`, 0))).toEqual([
      { command: "issue-update", tool: "dispatch_issue_update", refusal: usage },
      { command: "read", tool: "dispatch_read", refusal: undefined },
    ]);
  });

  test("takes no refusal from output that is not a problem", () => {
    const answer = JSON.stringify({ key: "DSP-1", title: "Sample", status: "in_progress" });
    expect(dispatchOperations(bashRun("dispatch read DSP-1 --json", answer, 0))).toEqual([
      { command: "read", tool: "dispatch_read", refusal: undefined },
    ]);
  });

  test("still reads the TypeScript command's refusal in a recorded run", () => {
    const text = "dispatch comment was not called: 1 problem\n- --body is required (string)";
    const command = "dispatch comment --issue DSP-1; dispatch read DSP-1";
    expect(dispatchOperations(bashRun(command, `${text}\nDSP-1 Sample issue`, 0))).toEqual([
      { command: "comment", tool: "dispatch_comment", refusal: text },
      { command: "read", tool: "dispatch_read", refusal: undefined },
    ]);
  });
});
