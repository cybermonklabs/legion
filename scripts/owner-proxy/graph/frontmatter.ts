import { createHash } from "node:crypto";
import { asObject, field, isStrings, listField } from "./json.ts";

export class RecordTextError extends Error {}

/** The lowercase hex SHA-256 of the text's UTF-8 bytes, which ctx gives as a record's `sha256`. */
export function sha256Hex(text: string): string {
  return createHash("sha256").update(text, "utf8").digest("hex");
}

export interface RecordFacts {
  front: Record<string, unknown>;
  /** Each cited source that is a ctx pointer (`gmail:…`, `slack:…`, `github:…`), not a URL. */
  pointers: string[];
  /**
   * Each GitHub issue or pull request the record names, as `owner/repo#n`: those its claims and
   * `tracked_by` cite first, then those its text names.
   */
  github: string[];
  /** Each Dispatch key the text names, in a link or alone; a key of no project is the reader's to drop. */
  dispatch: string[];
  /** Each Dispatch ask the text names by reference or link, by its id. */
  asks: string[];
}

/** A record's frontmatter between its two `---` lines, its text in group 1. */
export const FRONTMATTER = /^\uFEFF?---\r?\n([\s\S]*?)\r?\n---(?:\r?\n|$)/;
const GITHUB_POINTER = /^github:([A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+)#(\d+)/;
const GITHUB_URL =
  /^https:\/\/github\.com\/([A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+)\/(?:pull|issues)\/(\d+)/;
const DISPATCH_KEY = /\b[A-Z][A-Z0-9]{1,9}-\d+\b/g;
const GITHUB_URL_IN_TEXT =
  /https:\/\/github\.com\/([A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+)\/(?:pull|issues)\/(\d+)/g;
const GITHUB_REF_IN_TEXT = /(?<![\w/.-])([A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+)#(\d+)\b/g;
/** A repository in a code span followed by its number, as records often write it: `` `o/r` #12 ``. */
const GITHUB_QUOTED_REF_IN_TEXT = /`([A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+)`\s*#(\d+)\b/g;
const ASK_ID_IN_TEXT = /\/asks?\/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\b/g;

function unique(values: string[]): string[] {
  return [...new Set(values)];
}

/** What a judge reads first of a record: its frontmatter and what it cites. */
export function recordFacts(text: string): RecordFacts {
  const match = FRONTMATTER.exec(text);
  if (match === null) throw new RecordTextError("the record has no frontmatter between --- lines");
  let parsed: unknown;
  try {
    parsed = Bun.YAML.parse(match[1] as string);
  } catch (error) {
    const why = error instanceof Error ? error.message : String(error);
    throw new RecordTextError(`the record's frontmatter is not YAML: ${why}`);
  }
  const front = asObject(parsed);
  if (front === null) throw new RecordTextError("the record's frontmatter is not a mapping");
  if (front.quotes !== undefined && !Array.isArray(front.quotes)) {
    throw new RecordTextError("the record's quotes is not a list");
  }
  if (
    listField(front, "quotes").some(
      (quote) => asObject(quote) === null || typeof field(quote, "source") !== "string"
    ) ||
    (front.source !== undefined && typeof front.source !== "string")
  ) {
    throw new RecordTextError("the record has a claim with no source string");
  }
  if (front.tracked_by !== undefined && !isStrings(front.tracked_by)) {
    throw new RecordTextError("the record's tracked_by is not a list of strings");
  }

  const claims = [
    field(front, "source"),
    ...listField(front, "quotes").map((q) => field(q, "source")),
  ].filter((s): s is string => typeof s === "string");
  const github: string[] = [];
  for (const source of [...claims, ...listField(front, "tracked_by")]) {
    const m =
      typeof source === "string" ? (GITHUB_POINTER.exec(source) ?? GITHUB_URL.exec(source)) : null;
    if (m !== null) github.push(`${m[1]}#${m[2]}`);
  }
  for (const m of text.matchAll(GITHUB_URL_IN_TEXT)) github.push(`${m[1]}#${m[2]}`);
  for (const m of text.matchAll(GITHUB_REF_IN_TEXT)) github.push(`${m[1]}#${m[2]}`);
  for (const m of text.matchAll(GITHUB_QUOTED_REF_IN_TEXT)) github.push(`${m[1]}#${m[2]}`);
  return {
    front,
    pointers: unique(claims.filter((s) => !/^https?:\/\//.test(s))),
    github: unique(github),
    dispatch: unique(text.match(DISPATCH_KEY) ?? []),
    asks: unique([...text.matchAll(ASK_ID_IN_TEXT)].map((m) => m[1] as string)),
  };
}
