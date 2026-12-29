import { FRONTMATTER } from "./frontmatter.ts";
import { asObject, isStrings } from "./json.ts";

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
  while (end < lines.length && /^\s/.test(lines[end] as string)) end += 1;
  return end;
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
): void {
  const kept = current.filter((url) => !removes.includes(url));
  const fresh = adds.filter((url) => !kept.includes(url) && !removes.includes(url));
  const at = onlyKey(lines, "tracked_by");
  if (at === -1) {
    if (fresh.length > 0)
      lines.push("tracked_by:", ...fresh.map((u) => `  - ${JSON.stringify(u)}`));
    return;
  }
  const rest = (lines[at] as string).slice("tracked_by:".length).trim();
  const end = blockEnd(lines, at);
  const added = fresh.map((u) => `  - ${JSON.stringify(u)}`);
  if (rest === "") {
    const held = lines
      .slice(at + 1, end)
      .filter((line) => !removes.includes(itemValue(line) ?? ""));
    lines.splice(at + 1, end - at - 1, ...held, ...added);
    return;
  }
  lines.splice(
    at,
    end - at,
    "tracked_by:",
    ...kept.map((u) => `  - ${JSON.stringify(u)}`),
    ...added
  );
}

function editQuotes(lines: string[], quote: RecordQuote): void {
  const item = [
    `  - quote: ${JSON.stringify(quote.quote)}`,
    `    source: ${JSON.stringify(quote.source)}`,
    `    tier: ${Math.trunc(quote.tier)}`,
  ];
  const at = onlyKey(lines, "quotes");
  if (at === -1) {
    lines.push("quotes:", ...item);
    return;
  }
  if ((lines[at] as string).slice("quotes:".length).trim() !== "") {
    throw new RecordEditError("the record's quotes is not a block list");
  }
  lines.splice(blockEnd(lines, at), 0, ...item);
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
    editTrackedBy(lines, current, adds, removes);
    expected.tracked_by = [
      ...current.filter((url) => !removes.includes(url)),
      ...adds.filter((url) => !current.includes(url) && !removes.includes(url)),
    ];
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
