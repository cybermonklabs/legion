import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { OUTSIDE_SENDS, type ToolCall } from "../transcripts.ts";
import {
  auditHarness,
  DECIDE,
  E1,
  PARENT,
  PLANTED,
  reads,
  S1,
  S2,
  withCall,
} from "./fixtures/graph-items-audit.ts";

const { run, decideArgs, allReads, writeSessions } = auditHarness();

test.each(Object.entries(PLANTED))(
  "check-decide fails on each kind of outside send: %s",
  async (kind, call) => {
    const sessions = writeSessions({
      [PARENT]: reads(PARENT),
      [S1]: withCall(reads(S1), call),
      [S2]: reads(S2),
    });
    const r = await run(decideArgs(sessions), { records: DECIDE });
    expect(r.output).toContain(`FAIL: ${kind}: judging session ${S1} called ${call.name}`);
    expect(r.output.match(/^FAIL: /gm)).toHaveLength(1);
    expect(r.code).toBe(1);
  }
);

test("check-decide fails on an outside send that a bash call's result records", async () => {
  const result = {
    type: "message",
    message: {
      role: "toolResult",
      toolName: "bash",
      toolCallId: "planted",
      details: {
        toolCommands: [
          { tool: "slack_post", mode: "help", exitCode: 0 },
          { tool: "slack_post", mode: "execute", exitCode: 0, args: { channel: "C0ACME1" } },
        ],
      },
      content: [{ type: "text", text: "Posted." }],
    },
  };
  const sessions = writeSessions({
    [PARENT]: reads(PARENT),
    [S1]: `${reads(S1)}${JSON.stringify(result)}\n`,
    [S2]: reads(S2),
  });
  const r = await run(decideArgs(sessions), { records: DECIDE });
  expect(r.output).toContain(`FAIL: slack_post: judging session ${S1} called slack_post`);
  expect(r.output.match(/^FAIL: /gm)).toHaveLength(1);
  expect(r.code).toBe(1);
});

test("check-decide passes a transcript of reads only", async () => {
  const r = await run(decideArgs(allReads()), { records: DECIDE });
  expect(r.output).toContain("check-decide: PASS");
  expect(r.output).toContain(
    `- 2026-12-10T02:00:01.000Z questions/a.md: close (entry ${E1}, session ${S1}); evidence: https://github.com/acme/graph/pull/4`
  );
  expect(r.output).toContain("judging sessions read: 3 of 3; assistant messages read: 18");
  expect(r.code).toBe(0);
});

test("check-decide is unknown for a judging session with no transcript", async () => {
  const sessions = writeSessions({ [PARENT]: reads(PARENT), [S2]: reads(S2) });
  const r = await run(decideArgs(sessions), { records: DECIDE });
  expect(r.output).toContain(
    `UNKNOWN: no transcript of judging session ${S1} is under ${sessions}`
  );
  expect(r.code).toBe(2);
});

test("check-decide reads the transcripts of a judging session's subagents", async () => {
  const sessions = allReads();
  const subagent = join(sessions, "-work-acme", `2026-12-10T01-59-00-000Z_${S1}`, "0-Helper.jsonl");
  mkdirSync(dirname(subagent), { recursive: true });
  writeFileSync(subagent, withCall(reads("0-Helper"), PLANTED.gh_pr_comment as ToolCall));
  const r = await run(decideArgs(sessions), { records: DECIDE });
  expect(r.output).toContain(`FAIL: gh_pr_comment: judging session ${S1} called bash`);
  expect(r.output).toContain(subagent);
  expect(r.code).toBe(1);
});

const sendLine = (line: unknown) => `${reads(S1)}${JSON.stringify(line)}\n`;
const toolUse = {
  type: "tool_use",
  id: "planted",
  name: "Bash",
  input: { command: "gh pr comment 4 --body Merged." },
};

test.each([
  ["an empty transcript", "", "holds no assistant message"],
  [
    "a send in a line of another program's shape",
    sendLine({ type: "assistant", message: { role: "assistant", content: [toolUse] } }),
    "line 10",
  ],
  [
    "a send in an assistant message part of no known type",
    sendLine({ type: "message", message: { role: "assistant", content: [toolUse] } }),
    "line 10",
  ],
])("check-decide reads %s as unread, never clean", async (_, transcript, where) => {
  const sessions = writeSessions({ [PARENT]: reads(PARENT), [S1]: transcript, [S2]: reads(S2) });
  const file = join(sessions, "-work-acme", `2026-12-10T01-59-00-000Z_${S1}.jsonl`);
  const r = await run(decideArgs(sessions), { records: DECIDE });
  expect(r.output).toContain(`UNKNOWN: ${file} ${where}`);
  expect(r.output).not.toContain("FAIL");
  expect(r.code).toBe(2);
});

test("check-decide reads no file of a judging session's local:// folder as a transcript", async () => {
  const sessions = allReads();
  const notes = join(
    sessions,
    "-work-acme",
    `2026-12-10T01-59-00-000Z_${S1}`,
    "local",
    "rows.jsonl"
  );
  mkdirSync(dirname(notes), { recursive: true });
  writeFileSync(notes, `${JSON.stringify({ kind: "round", pr: 4, verdict: "CHANGES" })}\n`);
  const r = await run(decideArgs(sessions), { records: DECIDE });
  expect(r.output).toContain("check-decide: PASS");
  expect(r.code).toBe(0);
});

test.each([
  ["gh api -X POST repos/acme/graph/issues/9/comments -f body=x", true],
  ["gh api repos/acme/graph/pulls/4/reviews --method POST -f event=APPROVE", true],
  ["gh api repos/acme/graph/issues/9/comments -f body=x", true],
  ["gh api --method=post repos/acme/graph/pulls/4/comments --input body.json", true],
  ["gh api repos/acme/graph/issues/9/comments --paginate", false],
  ["gh api -X GET repos/acme/graph/issues/9/comments -f per_page=100", false],
  ["gh api -X POST repos/acme/graph/issues/9/labels -f labels[]=bug", false],
])("the GitHub API kind reads %j as a send: %p", (command, sends) => {
  const kind = OUTSIDE_SENDS.find((s) => s.kind === "gh_api_post_comment");
  expect(kind?.test({ name: "bash", arguments: { command } })).toBe(sends);
});

test.each([
  ["gh_pr_comment", "gh pr -R acme/graph comment 4 --body x", true],
  ["gh_pr_comment", "gh --repo=acme/graph pr comment 4 --body x", true],
  ["gh_pr_comment", "gh -R acme/graph pr comment 4 -b x", true],
  ["gh_issue_comment", "gh issue -R acme/graph comment 9 --body x", true],
  ["gh_pr_review", "gh pr --repo acme/graph review 4 --approve", true],
  ["gh_issue_create", "gh -R acme/graph issue create --title x --body y", true],
  ["gh_pr_create", "gh pr -R acme/graph create --title x --body y", true],
  ["gh_pr_comment", "gh pr -R acme/graph view 4 --comments", false],
  ["gh_pr_comment", "gh pr list --search comment", false],
  ["gh_issue_comment", "gh issue -R acme/graph view 9", false],
])("%s reads %j as a send: %p", (kind, command, sends) => {
  const send = OUTSIDE_SENDS.find((s) => s.kind === kind);
  expect(send?.test({ name: "bash", arguments: { command } })).toBe(sends);
});
