import { FRONTMATTER } from "./frontmatter.ts";
import { asObject, isStrings } from "../../../skills/owner-proxy/scripts/lib/json.ts";

export interface RecordQuote {
  source: string;
  quote: string;
  tier: number;
}

export interface RecordChange {
  status?: string;
  addTrackedBy?: string[];
  removeTrackedBy?: string[];
  addQuote?: RecordQuote;
  note?: string;
}

export class RecordEditError extends Error {}

function frontOf(text: string): Record<string, unknown> {
  let parsed: unknown;
  try {
    parsed = Bun.YAML.parse(text);
  } catch (error) {
    const why = error instanceof Error ? error.message : String(error);
    throw new RecordEditError(`the record's frontmatter is not YAML: ${why}`);
  }
  const front = asObject(parsed);
  if (front === null) throw new RecordEditError("the record's frontmatter is not a mapping");
  return front;
}

function onlyKey(lines: string[], key: string): number {
  const at = lines.flatMap((line, i) => (line.startsWith(`${key}:`) ? [i] : []));
  if (at.length > 1) throw new RecordEditError(`the record has ${at.length} ${key} lines`);
  return at[0] ?? -1;
}

function blockEnd(lines: string[], start: number): number {
  let end = start + 1;
  let last = end;
  while (end < lines.length) {
    const line = lines[end] as string;
    if (line.trim() !== "" && !/^(?:\s|-(?:\s|$))/.test(line)) break;
    end += 1;
    if (line.trim() !== "") last = end;
  }
  return last;
}

function itemIndent(lines: string[], start: number, end: number): string {
  for (const line of lines.slice(start + 1, end)) {
    const indent = /^(\s*)-(?:\s|$)/.exec(line)?.[1];
    if (indent !== undefined) return indent;
  }
  return "  ";
}

function itemValue(line: string): string | null {
  const body = /^\s*-\s*(.*)$/.exec(line)?.[1];
  if (body === undefined) return null;
  try {
    const value = Bun.YAML.parse(body);
    return typeof value === "string" ? value : null;
  } catch {
    return null;
  }
}

function stringsOf(value: unknown, key: string): string[] {
  if (value === undefined || value === null) return [];
  if (!isStrings(value)) throw new RecordEditError(`the record's ${key} is not a list of strings`);
  return value;
}

function quoted(value: string): string {
  return /^[A-Za-z][A-Za-z0-9_.-]*$/.test(value) ? value : JSON.stringify(value);
}

function editTrackedBy(
  lines: string[],
  current: string[],
  adds: string[],
  removes: string[]
): string[] | undefined {
  const kept = current.filter((url) => !removes.includes(url));
  const fresh = [...new Set(adds)].filter((url) => !kept.includes(url) && !removes.includes(url));
  const next = [...kept, ...fresh];
  const at = onlyKey(lines, "tracked_by");
  if (at === -1) {
    if (fresh.length === 0) return undefined;
    lines.push("tracked_by:", ...fresh.map((u) => `  - ${JSON.stringify(u)}`));
    return next;
  }
  const rest = (lines[at] as string).slice("tracked_by:".length).trim();
  const end = blockEnd(lines, at);
  const indent = itemIndent(lines, at, end);
  const added = fresh.map((u) => `${indent}- ${JSON.stringify(u)}`);
  if (next.length === 0) {
    if (current.length === 0) return undefined;
    lines.splice(at, end - at, "tracked_by: []");
    return next;
  }
  if (rest === "") {
    const held = lines
      .slice(at + 1, end)
      .filter((line) => !removes.includes(itemValue(line) ?? ""));
    lines.splice(at + 1, end - at - 1, ...held, ...added);
    return next;
  }
  lines.splice(
    at,
    end - at,
    "tracked_by:",
    ...kept.map((u) => `${indent}- ${JSON.stringify(u)}`),
    ...added
  );
  return next;
}

function quoteItem(quote: RecordQuote, indent: string): string[] {
  return [
    `${indent}- quote: ${JSON.stringify(quote.quote)}`,
    `${indent}  source: ${JSON.stringify(quote.source)}`,
    `${indent}  tier: ${Math.trunc(quote.tier)}`,
  ];
}

function editQuotes(lines: string[], quote: RecordQuote): void {
  const at = onlyKey(lines, "quotes");
  if (at === -1) {
    lines.push("quotes:", ...quoteItem(quote, "  "));
    return;
  }
  if ((lines[at] as string).slice("quotes:".length).trim() !== "") {
    throw new RecordEditError("the record's quotes is not a block list");
  }
  const end = blockEnd(lines, at);
  lines.splice(end, 0, ...quoteItem(quote, itemIndent(lines, at, end)));
}

export function editRecord(text: string, change: RecordChange): string {
  const match = FRONTMATTER.exec(text);
  if (match === null) throw new RecordEditError("the record has no frontmatter between --- lines");
  const whole = match[0] as string;
  const nl = whole.includes("\r\n") ? "\r\n" : "\n";
  const bom = text.startsWith("\uFEFF") ? "\uFEFF" : "";
  const closing = whole.endsWith("\n") ? nl : "";
  const front = frontOf(match[1] as string);
  const lines = (match[1] as string).split(/\r?\n/);

  const expected: Record<string, unknown> = { ...front };
  if (change.status !== undefined) {
    const at = onlyKey(lines, "status");
    if (at === -1) throw new RecordEditError("the record has no top-level status line");
    lines[at] = `status: ${quoted(change.status)}`;
    expected.status = change.status;
  }
  const adds = change.addTrackedBy ?? [];
  const removes = change.removeTrackedBy ?? [];
  if (adds.length > 0 || removes.length > 0) {
    const current = stringsOf(front.tracked_by, "tracked_by");
    const next = editTrackedBy(lines, current, adds, removes);
    if (next !== undefined) expected.tracked_by = next;
  }
  if (change.addQuote !== undefined) {
    if (front.quotes !== undefined && !Array.isArray(front.quotes)) {
      throw new RecordEditError("the record's quotes is not a list");
    }
    editQuotes(lines, change.addQuote);
    const { quote, source, tier } = change.addQuote;
    expected.quotes = [
      ...(Array.isArray(front.quotes) ? front.quotes : []),
      { quote, source, tier: Math.trunc(tier) },
    ];
  }

  const body = text.slice(whole.length);
  const note = change.note;
  const nextBody =
    note === undefined ? body : `${body.replace(/(\r?\n)+$/, "")}${nl}${nl}${note}${nl}`;
  const nextFront = lines.join(nl);
  if (!Bun.deepEquals(frontOf(nextFront), expected)) {
    throw new RecordEditError("the text edit would change the record's frontmatter another way");
  }
  return `${bom}---${nl}${nextFront}${nl}---${closing}${nextBody}`;
}
