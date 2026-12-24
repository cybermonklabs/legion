import { existsSync, readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { z } from "zod";

const ContentPart = z.looseObject({
  type: z.string(),
  text: z.string().optional(),
  id: z.string().optional(),
  name: z.string().optional(),
  arguments: z.unknown().optional(),
});
type ContentPart = z.infer<typeof ContentPart>;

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
      errorStatus: z.number().optional(),
      errorId: z.number().optional(),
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

export function sessionId(entries: SessionEntry[]): string | undefined {
  const id = entries.find((entry) => entry.type === "session")?.id;
  return typeof id === "string" ? id : undefined;
}

export function sessionCwd(entries: SessionEntry[]): string | undefined {
  const cwd = entries.find((entry) => entry.type === "session")?.cwd;
  return typeof cwd === "string" ? cwd : undefined;
}

function sessionFile(runDir: string): string | undefined {
  const dir = path.join(runDir, "sessions");
  const file = existsSync(dir)
    ? readdirSync(dir).find((name) => name.endsWith(".jsonl"))
    : undefined;
  return file === undefined ? undefined : path.join(dir, file);
}

export interface NumberedEntry {
  readonly line: number;
  readonly entry: SessionEntry;
}

function numberedSession(full: string): NumberedEntry[] {
  return readFileSync(full, "utf8")
    .split("\n")
    .flatMap((text, index) => {
      if (text.trim() === "") return [];
      let parsed: unknown;
      try {
        parsed = JSON.parse(text);
      } catch (error) {
        throw new Error(
          `${full}:${index + 1} is not JSON: ${error instanceof Error ? error.message : String(error)}`
        );
      }
      const result = SessionEntry.safeParse(parsed);
      if (!result.success)
        throw new Error(`${full}:${index + 1} is not a record: ${result.error.message}`);
      return [{ line: index + 1, entry: result.data }];
    });
}

export function parsedSession(full: string): SessionEntry[] {
  return numberedSession(full).map(({ entry }) => entry);
}

export function session(runDir: string): SessionEntry[] {
  const full = sessionFile(runDir);
  return full === undefined ? [] : parsedSession(full);
}

export type TimedEntry = { entry: SessionEntry; at: string; instant: bigint };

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

export const TextContent = z.union([
  z.string(),
  z.array(z.looseObject({ type: z.string(), text: z.string().optional() })),
]);
export type TextContent = z.infer<typeof TextContent>;

export function contentText(content: TextContent): string | undefined {
  if (typeof content === "string") return content;
  const texts: string[] = [];
  for (const part of content) {
    if (part.type !== "text" || part.text === undefined) return undefined;
    texts.push(part.text);
  }
  return texts.join("\n");
}

function agentFiles(runDir: string, descendants: boolean): { name: string; full: string }[] {
  const full = sessionFile(runDir);
  if (full === undefined) return [];
  function read(dir: string, prefix = ""): { name: string; full: string }[] {
    if (!existsSync(dir)) return [];
    return readdirSync(dir, { withFileTypes: true })
      .filter((entry) => entry.isFile() && entry.name.endsWith(".jsonl"))
      .map((entry) => entry.name)
      .sort()
      .flatMap((file) => {
        const name = file.slice(0, -".jsonl".length);
        const own = { name: `${prefix}${name}`, full: path.join(dir, file) };
        return descendants ? [own, ...read(path.join(dir, name), `${own.name}/`)] : [own];
      });
  }
  return read(full.replace(/\.jsonl$/, ""));
}

export function subagentSessions(
  runDir: string,
  descendants = false
): { name: string; entries: SessionEntry[] }[] {
  return agentFiles(runDir, descendants).map(({ name, full }) => ({
    name,
    entries: parsedSession(full),
  }));
}

export interface LaunchEntry extends NumberedEntry {
  /** The session file, relative to the run directory. */
  readonly file: string;
}

/** The entries of the launch's session file and of every nested agent's, each file in its own order. */
export function launchEntries(runDir: string): LaunchEntry[] {
  const parent = sessionFile(runDir);
  if (parent === undefined) return [];
  return [parent, ...agentFiles(runDir, true).map(({ full }) => full)].flatMap((full) =>
    numberedSession(full).map((numbered) => ({ ...numbered, file: path.relative(runDir, full) }))
  );
}

export function toolResults(entries: SessionEntry[]): string[] {
  return entries.flatMap((entry) => {
    const message = entry.message;
    if (message?.role !== "toolResult") return [];
    return [(message.content ?? []).map((part) => part.text ?? "").join("")];
  });
}

export type ReachKind = "ran" | "wrote" | "assigned";

export interface RanCall {
  readonly tool: string;
  readonly args: unknown;
  readonly texts: readonly (readonly [ReachKind, string])[];
}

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

export const CREATED = /\bCreated ([A-Z][A-Z0-9]*-\d+):/;

export const AT_COMMAND = String.raw`(?:^|[;&|(\x60]|\$\()[ \t]*(?:[A-Za-z_]\w*=\S*[ \t]+)*(?:(?:then|do|else|elif|!|\{)[ \t]+)*(?:(?:command|exec|env)[ \t]+)?`;
export const COMMAND_REST = String.raw`[^\n;&|\x60)]*`;
export const SHELL_COMMAND = new RegExp(
  String.raw`${AT_COMMAND}([^\s;&|\x60()<>]+)(${COMMAND_REST})`,
  "gm"
);
const HEREDOC = /(<<-?[ \t]*(['"]?)(\w+)\2[^\n]*\n)[\s\S]*?^[ \t]*\3[ \t]*$/gm;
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

export function stringsOf(value: unknown): string[] {
  if (typeof value === "string") return [value];
  if (Array.isArray(value)) return value.flatMap(stringsOf);
  if (typeof value === "object" && value !== null) return Object.values(value).flatMap(stringsOf);
  return [];
}

export function shellSource(call: { readonly tool: string; readonly args: unknown }): string {
  if (call.tool !== "bash") return stringsOf(call.args).join("\n");
  const args = typeof call.args === "object" && call.args !== null ? call.args : {};
  return stringsOf((args as Record<string, unknown>).command).join("\n");
}
