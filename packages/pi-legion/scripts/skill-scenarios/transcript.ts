// The Oh My Pi session transcript shapes every reader of one takes: score.ts and seed.ts read a
// run's own JSONL, and the stage (rebuild.ts readTask, catch-up-capture.ts sessionMarks) a case's
// session up to its time. So a transcript has one parser, one walk of its entries up to a cut and
// one notion of what a tool result or an entry's text says, never two that can drift.
import { existsSync, readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { z } from "zod";

/** One part of a message's content: a text, a tool call (id, tool name, arguments), or another
 * kind. */
const ContentPart = z.looseObject({
  type: z.string(),
  text: z.string().optional(),
  id: z.string().optional(),
  name: z.string().optional(),
  arguments: z.unknown().optional(),
});
type ContentPart = z.infer<typeof ContentPart>;

/** An Oh My Pi session transcript line: a message, whose assistant content holds each tool call
 * whole (`toolCall`: id, tool name, arguments) and whose tool results name the call they answer,
 * whether the tool refused it (`isError`) and the tool's own record (`details`; a `bash` result's
 * holds its `exitCode`). Its `tool_execution_start` entries keep only the first 200 characters of
 * the arguments, so nothing here reads them. The first line is the header, `{"type":"session",
 * "id":"<session id>"}`. A background task's report arrives as a line of its own
 * (`"type":"custom_message"`, `"customType":"async-result"`) whose `content` is its text. A
 * message's `content` may be a string, as in the `custom` message Oh My Pi writes when the session
 * uses the eval tool's JavaScript kernel: pi-ai takes a string content as one text part, and so
 * does this schema, so every reader of a message's content gets its parts. */
export const SessionEntry = z.looseObject({
  type: z.string().optional(),
  id: z.unknown().optional(),
  timestamp: z.string().optional(),
  customType: z.string().optional(),
  content: z.unknown().optional(),
  message: z
    .looseObject({
      role: z.string().optional(),
      toolName: z.string().optional(),
      toolCallId: z.string().optional(),
      isError: z.boolean().optional(),
      stopReason: z.string().optional(),
      errorMessage: z.string().optional(),
      details: z.unknown().optional(),
      content: z
        .union([
          z.array(ContentPart),
          z.string().transform((text): ContentPart[] => [{ type: "text", text }]),
        ])
        .optional(),
    })
    .optional(),
});
export type SessionEntry = z.infer<typeof SessionEntry>;

/** The session id the transcript's header names, or undefined when it has no header. */
export function sessionId(entries: SessionEntry[]): string | undefined {
  const id = entries.find((entry) => entry.type === "session")?.id;
  return typeof id === "string" ? id : undefined;
}

/** The directory the session started in, as the transcript's header names it, or undefined when it
 * has no header or its header names none. */
export function sessionCwd(entries: SessionEntry[]): string | undefined {
  const cwd = entries.find((entry) => entry.type === "session")?.cwd;
  return typeof cwd === "string" ? cwd : undefined;
}

/** The file of the run's own session transcript, or undefined when it never got a model turn. */
function sessionFile(runDir: string): string | undefined {
  const dir = path.join(runDir, "sessions");
  const file = existsSync(dir)
    ? readdirSync(dir).find((name) => name.endsWith(".jsonl"))
    : undefined;
  return file === undefined ? undefined : path.join(dir, file);
}
/** A transcript file, parsed whole. A line that does not parse is the rig's fault. Every reader of
 * a transcript file parses it through this. */
export function parsedSession(full: string): SessionEntry[] {
  return parseSessionText(readFileSync(full, "utf8"), full);
}

export function parseSessionText(text: string, source: string): SessionEntry[] {
  return text
    .split("\n")
    .filter((line) => line.trim() !== "")
    .map((line, index) => {
      const result = SessionEntry.safeParse(JSON.parse(line));
      if (!result.success)
        throw new Error(`${source}:${index + 1} is not a record: ${result.error.message}`);
      return result.data;
    });
}

/** The run's own session transcript, parsed whole, or empty when it never got a model turn. A line
 * that does not parse is the rig's fault. */
export function session(runDir: string): SessionEntry[] {
  const full = sessionFile(runDir);
  return full === undefined ? [] : parsedSession(full);
}

/** An entry of a session's transcript with its time: as the entry writes it, and in nanoseconds
 * since the epoch. */
export type TimedEntry = { entry: SessionEntry; at: string; instant: bigint };

/**
 * Each entry of `transcript`, a session's transcript one line at a time as it arrives, that the
 * session wrote at or before `cut`, nanoseconds since the epoch, with its time: every line held to
 * SessionEntry, which throws on a line that is no entry; an entry that names no time passed over;
 * and each entry after `cut` passed over, so its reader sees the session as it stood at a case's
 * time. `instant` reads an entry's time in nanoseconds, and throws, in its caller's words, on one
 * that is no RFC 3339 time: its caller gives it (production-dispatch.ts parseInstant), since this
 * module, which every reader of a run's transcript loads, loads no reader of Dispatch's times.
 */
export async function* entriesUpTo(
  transcript: AsyncIterable<string>,
  cut: bigint,
  instant: (time: string) => bigint
): AsyncGenerator<TimedEntry> {
  for await (const line of transcript) {
    if (!line.trim()) continue;
    const entry = SessionEntry.parse(JSON.parse(line));
    if (entry.timestamp === undefined) continue;
    const nanos = instant(entry.timestamp);
    if (nanos > cut) continue;
    yield { entry, at: entry.timestamp, instant: nanos };
  }
}

/** The content of a session entry whose text a reader takes (a task message's, a patch of it, an
 * Envoy card's): a string, or parts, each with its kind and, for a text part, its text. */
export const TextContent = z.union([
  z.string(),
  z.array(z.looseObject({ type: z.string(), text: z.string().optional() })),
]);
export type TextContent = z.infer<typeof TextContent>;

/** The text of `content`: a string as it is, or its parts' texts joined by line breaks; undefined
 * where a part is no text part (`type: "text"` with its `text`), whose text it does not make up. */
export function contentText(content: TextContent): string | undefined {
  if (typeof content === "string") return content;
  const texts: string[] = [];
  for (const part of content) {
    if (part.type !== "text" || part.text === undefined) return undefined;
    texts.push(part.text);
  }
  return texts.join("\n");
}

/** The run's subagent transcripts. Some scorers also use descendants of those subagents. */
export function subagentSessions(
  runDir: string,
  descendants = false
): { name: string; entries: SessionEntry[] }[] {
  const full = sessionFile(runDir);
  if (full === undefined) return [];
  const dir = full.replace(/\.jsonl$/, "");
  function read(dir: string, prefix = ""): { name: string; entries: SessionEntry[] }[] {
    if (!existsSync(dir)) return [];
    return readdirSync(dir, { withFileTypes: true })
      .filter((entry) => entry.isFile() && entry.name.endsWith(".jsonl"))
      .map((entry) => entry.name)
      .sort()
      .flatMap((file) => {
        const name = file.slice(0, -".jsonl".length);
        const own = { name: `${prefix}${name}`, entries: parsedSession(path.join(dir, file)) };
        return descendants ? [own, ...read(path.join(dir, name), `${own.name}/`)] : [own];
      });
  }
  return read(dir);
}

/** Every tool result's text, in order: a bare `env`/`printenv` dump reaches the model only here, in
 * the `toolResult` message a tool call's own arguments never carry. */
export function toolResults(entries: SessionEntry[]): string[] {
  return entries.flatMap((entry) => {
    const message = entry.message;
    if (message?.role !== "toolResult") return [];
    return [(message.content ?? []).map((part) => part.text ?? "").join("")];
  });
}

/** Where a path a run named sits in a tool call: a command or path the agent ran (`ran`), text it
 * wrote into a file (`wrote`: scored-runs.ts WRITTEN_TEXT), or a subagent's assignment
 * (`assigned`: a `task` call). Only `ran` comes close to a reach; the other two are prose. */
export type ReachKind = "ran" | "wrote" | "assigned";

/** What a tool call of a run's transcripts ran, as score.ts reads each one (runCalls): its tool,
 * its arguments, and its texts by where they sit (ReachKind). */
export interface RanCall {
  readonly tool: string;
  readonly args: unknown;
  readonly texts: readonly (readonly [ReachKind, string])[];
}

/** The error of the first turn whose model failed, or undefined: a turn is the messages from one
 * user message to the next, and it failed when its last assistant message stopped on an error
 * (`stopReason` "error"), so the agent got no answer it could act on. A failed request that a retry
 * recovered from is followed by an answer in the same turn, and is no failure. */
export function modelFailure(entries: SessionEntry[]): string | undefined {
  let last: SessionEntry["message"];
  for (const entry of [...entries, undefined]) {
    const role = entry?.message?.role;
    if (role === "assistant") last = entry?.message;
    if (entry !== undefined && role !== "user") continue;
    if (last?.stopReason === "error") return last.errorMessage ?? "it names no error";
    last = undefined;
  }
  return undefined;
}

/** Dispatch's answer when `dispatch issue` creates an issue, whatever reached it: the command in a
 * `bash` call, the same run from inside an `eval` cell, or a host that calls the tool by name. A
 * refusal reads `Not created:`, which the capital and the key after it keep from matching. */
export const CREATED = /\bCreated ([A-Z][A-Z0-9]*-\d+):/;

/** Where a command starts in shell text: at a line's start, or after `;`, `&`, `|`, `(`, `$(` or a
 * backquote, past any variable assignments, the words that open a command inside a compound one
 * (`then`, `do`, `else`, `elif`, `!`, `{`), and `command`, `exec` or `env`. score.ts and
 * owner-text-reads.ts read the commands of a `bash` call or an eval cell with it. */
export const AT_COMMAND = String.raw`(?:^|[;&|(\x60]|\$\()[ \t]*(?:[A-Za-z_]\w*=\S*[ \t]+)*(?:(?:then|do|else|elif|!|\{)[ \t]+)*(?:(?:command|exec|env)[ \t]+)?`;
/** A command's text after its first word, up to the next command's place. */
export const COMMAND_REST = String.raw`[^\n;&|\x60)]*`;
/** Any command at a command's place (AT_COMMAND): its first word and the rest. */
export const SHELL_COMMAND = new RegExp(
  String.raw`${AT_COMMAND}([^\s;&|\x60()<>]+)(${COMMAND_REST})`,
  "gm"
);
/** A here-document: the rest of the line that opens it, then its body up to the line that ends it. */
const HEREDOC = /(<<-?[ \t]*(['"]?)(\w+)\2[^\n]*\n)[\s\S]*?^[ \t]*\3[ \t]*$/gm;
/** Shell text with its lines joined where a backslash continues them, and its here-document
 * bodies taken out (a body is data for the command whose `<<` opens it), with each body and the
 * place of its `<<` in that text. */
export function withoutBodies(source: string): {
  code: string;
  bodies: { at: number; text: string }[];
} {
  const joined = source.replace(/\\\r?\n/g, " ");
  const bodies: { at: number; text: string }[] = [];
  let code = "";
  let last = 0;
  for (const hit of joined.matchAll(HEREDOC)) {
    const opener = hit[1] ?? "";
    code += joined.slice(last, hit.index) + opener;
    bodies.push({ at: code.length - opener.length, text: hit[0].slice(opener.length) });
    last = hit.index + hit[0].length;
  }
  return { code: code + joined.slice(last), bodies };
}

/** Every string in a value, depth first. */
export function stringsOf(value: unknown): string[] {
  if (typeof value === "string") return [value];
  if (Array.isArray(value)) return value.flatMap(stringsOf);
  if (typeof value === "object" && value !== null) return Object.values(value).flatMap(stringsOf);
  return [];
}

/** The shell text a call ran, as score.ts and owner-text-reads.ts read the commands of a `bash`
 * call or an eval cell: a `bash` call's command, an eval cell's every string, one per line. */
export function shellSource(call: { readonly tool: string; readonly args: unknown }): string {
  if (call.tool !== "bash") return stringsOf(call.args).join("\n");
  const args = typeof call.args === "object" && call.args !== null ? call.args : {};
  return stringsOf((args as Record<string, unknown>).command).join("\n");
}
