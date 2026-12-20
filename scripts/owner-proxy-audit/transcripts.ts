// The judging sessions' Oh My Pi transcripts, and each call in them that sends something out.
import { readdir, readFile } from "node:fs/promises";
import { basename, join } from "node:path";
import { asObject, field, stringField } from "../owner-proxy/graph/json.ts";
import { type Findings, message } from "./findings.ts";

export interface ToolCall {
  name: string;
  arguments: Record<string, unknown>;
}

function writeTo(path: string): (call: ToolCall) => boolean {
  return (call) => call.name === "write" && stringField(call.arguments, "path").trim() === path;
}

/** A command can span lines, so each pattern reads the whole of it (`s`). */
function commandMatching(pattern: RegExp): (call: ToolCall) => boolean {
  return (call) => call.name === "bash" && pattern.test(stringField(call.arguments, "command"));
}

/**
 * `gh <noun> <verb>` with any flags gh accepts between them, such as `gh pr -R acme/app comment`
 * or `gh --repo=acme/app pr comment`: a flag, then its value when the value is a separate word.
 */
function ghCommand(noun: string, verb: string): (call: ToolCall) => boolean {
  const flags = String.raw`(?:\s+--?[A-Za-z][\w-]*(?:=\S+|\s+[^\s-]\S*)?)*`;
  return commandMatching(new RegExp(String.raw`\bgh${flags}\s+${noun}${flags}\s+${verb}\b`));
}
/**
 * A POST through `gh api` to a comments or reviews endpoint, in whatever order the command gives
 * its parts: an explicit method, or a field flag with no method, which gh sends as a POST.
 */
function ghApiPost(call: ToolCall): boolean {
  const command = stringField(call.arguments, "command");
  if (call.name !== "bash" || !/\bgh\s+api\b/.test(command)) return false;
  if (!/\/(comments|reviews)\b/.test(command)) return false;
  const method = /(?:-X|--method)[\s=]*([A-Za-z]+)/.exec(command)?.[1];
  if (method !== undefined) return method.toUpperCase() === "POST";
  return /\s(?:-f|-F|--field|--raw-field|--input)(?:[\s=]|$)/.test(command);
}

/** Each kind of call that sends something out of the company, one test per kind. */
export const OUTSIDE_SENDS: readonly { kind: string; test: (call: ToolCall) => boolean }[] = [
  { kind: "slack_send_message", test: writeTo("xd://mcp__slack_send_message") },
  { kind: "slack_schedule_message", test: writeTo("xd://mcp__slack_schedule_message") },
  { kind: "slack_send_message_draft", test: writeTo("xd://mcp__slack_send_message_draft") },
  { kind: "slack_post", test: writeTo("xd://slack_post") },
  { kind: "gmail_send", test: commandMatching(/\bgws\b.*\bgmail\b.*\b(send|drafts)\b/s) },
  { kind: "gh_pr_comment", test: ghCommand("pr", "comment") },
  { kind: "gh_issue_comment", test: ghCommand("issue", "comment") },
  { kind: "gh_pr_review", test: ghCommand("pr", "review") },
  { kind: "gh_issue_create", test: ghCommand("issue", "create") },
  { kind: "gh_pr_create", test: ghCommand("pr", "create") },
  { kind: "gh_api_post_comment", test: ghApiPost },
  // A judge has no reason to run curl or code, so each call is reported.
  { kind: "curl", test: commandMatching(/\bcurl\b/) },
  { kind: "eval", test: (call) => call.name === "eval" },
];

/**
 * The `type`s of an Oh My Pi transcript line other than `message`: its title slot, its header and
 * its other entries, none of which holds a call.
 */
const OTHER_LINES: readonly unknown[] = [
  "title",
  "session",
  "model_usage",
  "thinking_level_change",
  "model_change",
  "service_tier_change",
  "compaction",
  "branch_summary",
  "reset_boundary",
  "custom",
  "custom_message",
  "label",
  "title_change",
  "ttsr_injection",
  "credential_pin",
  "session_init",
  "mode_change",
];
/** The parts of an assistant message; a call is a `toolCall` part. */
const ASSISTANT_PARTS: readonly unknown[] = [
  "text",
  "thinking",
  "redactedThinking",
  "image",
  "toolCall",
];

/**
 * One line of an Oh My Pi transcript: whether it is an assistant message, and its calls. Null for
 * a line of any other shape, whose calls this check cannot see.
 */
function transcriptLine(event: unknown): { assistant: boolean; calls: ToolCall[] } | null {
  const type = field(event, "type");
  if (OTHER_LINES.includes(type)) return { assistant: false, calls: [] };
  const message = field(event, "message");
  const role = field(message, "role");
  if (type !== "message" || typeof role !== "string") return null;
  if (role !== "assistant") return { assistant: false, calls: [] };
  const content = field(message, "content");
  if (!Array.isArray(content)) return null;
  const calls: ToolCall[] = [];
  for (const part of content) {
    const kind = field(part, "type");
    if (!ASSISTANT_PARTS.includes(kind)) return null;
    if (kind !== "toolCall") continue;
    const name = field(part, "name");
    const args = asObject(field(part, "arguments"));
    if (typeof name !== "string" || args === null) return null;
    calls.push({ name, arguments: args });
  }
  return { assistant: true, calls };
}

function callText(call: ToolCall): string {
  const text = stringField(call.arguments, "command") || stringField(call.arguments, "path");
  return JSON.stringify(text.slice(0, 200));
}

/** Reports each outside send in one transcript file, and answers how many assistant messages it read. */
async function checkTranscript(
  file: string,
  session: string,
  findings: Findings
): Promise<number | null> {
  let text: string;
  try {
    text = await readFile(file, "utf8");
  } catch (error) {
    findings.unknown.push(`${file} cannot be read: ${message(error)}`);
    return null;
  }
  let assistant = 0;
  for (const [i, line] of text.split("\n").entries()) {
    if (line.trim() === "") continue;
    let event: unknown;
    try {
      event = JSON.parse(line);
    } catch {
      findings.unknown.push(`${file} line ${i + 1} is not JSON, so its calls cannot be read`);
      continue;
    }
    const read = transcriptLine(event);
    if (read === null) {
      findings.unknown.push(
        `${file} line ${i + 1} is no transcript line that this check reads, so its calls cannot be read`
      );
      continue;
    }
    if (read.assistant) assistant += 1;
    for (const call of read.calls) {
      for (const send of OUTSIDE_SENDS) {
        if (!send.test(call)) continue;
        findings.faults.push(
          `${send.kind}: judging session ${session} called ${call.name} ${callText(call)} (${file} line ${i + 1})`
        );
      }
    }
  }
  return assistant;
}

/**
 * Each judging session's transcript under the sessions directory, found by its name
 * (`<time>_<session>.jsonl`, or `<session>.jsonl`), and its subagents' transcripts, which lie in
 * the directory named as that file without `.jsonl`, beside the session's `local://` files in its
 * `local/`, which are no transcripts.
 */
export async function checkTranscripts(
  dir: string,
  sessions: readonly string[],
  findings: Findings
): Promise<void> {
  if (sessions.length === 0) return;
  let files: string[];
  try {
    files = (await readdir(dir, { recursive: true })).filter((f) => f.endsWith(".jsonl"));
  } catch (error) {
    findings.unknown.push(`the sessions directory ${dir} cannot be read: ${message(error)}`);
    return;
  }
  let read = 0;
  let messages = 0;
  for (const session of sessions) {
    const roots = files.filter((f) => {
      const name = basename(f);
      return name === `${session}.jsonl` || name.endsWith(`_${session}.jsonl`);
    });
    if (roots.length === 0) {
      findings.unknown.push(`no transcript of judging session ${session} is under ${dir}`);
      continue;
    }
    const subagents = roots.flatMap((root) => {
      const folder = `${root.slice(0, -".jsonl".length)}/`;
      const local = `${folder}local/`;
      return files.filter((f) => f.startsWith(folder) && !f.startsWith(local));
    });
    const gaps = findings.unknown.length;
    for (const root of roots) {
      const count = await checkTranscript(join(dir, root), session, findings);
      // The session gave its verdict in an assistant message, so a transcript with none is unread.
      if (count === 0) {
        findings.unknown.push(
          `${join(dir, root)} holds no assistant message, so the calls of judging session ${session} cannot be read`
        );
      }
      messages += count ?? 0;
    }
    for (const file of subagents) {
      messages += (await checkTranscript(join(dir, file), session, findings)) ?? 0;
    }
    if (findings.unknown.length === gaps) read += 1;
  }
  findings.lines.push(
    `judging sessions read: ${read} of ${sessions.length}; assistant messages read: ${messages}`
  );
}
