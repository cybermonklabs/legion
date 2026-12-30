import { createHash } from "node:crypto";
import { CLAUDE_MARK, CLAUDE_PROMPT, CODEX_HOOK, CODEX_PERSON, type DeliveryRow } from "./cards.ts";

export interface PersonTurn {
  readonly at: number;
  readonly postId?: string;
  readonly words?: string;
}

type TurnParts = readonly Omit<PersonTurn, "at">[];

const CLAUDE_NOTED_ROW =
  /^Claude Code labels whatever a plugin hands on as not from the user\.[^\n]*\n\n/;
const CLAUDE_PERSON =
  /^Dispatch message ([0-9a-f-]{36})(?:, attempt \d+)?, the person's own words:\n/;
const CODEX_PERSON_ID = /^([0-9a-f-]{36})(?:, attempt \d+)?\):\n/;

const BLANKS = " \t\r\n";

function trimmed(text: string): string {
  let start = 0;
  let end = text.length;
  while (start < end && BLANKS.includes(text.charAt(start))) start += 1;
  while (end > start && BLANKS.includes(text.charAt(end - 1))) end -= 1;
  return text.slice(start, end);
}

const theWords = (text: string): TurnParts => [
  { words: createHash("sha256").update(trimmed(text)).digest("hex") },
];

const thePosts = (parts: readonly string[], label: RegExp): TurnParts =>
  parts.flatMap((part) => {
    const postId = label.exec(part)?.[1];
    return postId === undefined ? [] : [{ postId }];
  });

function inAClaudePrompt(text: string): TurnParts {
  if (!text.startsWith(CLAUDE_PROMPT)) return theWords(text);
  const prompt = text.slice(CLAUDE_PROMPT.length);
  const mark = CLAUDE_MARK.exec(prompt)?.[1];
  return mark === undefined
    ? theWords(prompt)
    : thePosts(prompt.split(`\n[${mark}] `).slice(1), CLAUDE_PERSON);
}

const inACodexHook = (text: string): TurnParts =>
  text.startsWith(CODEX_HOOK) ? thePosts(text.split(CODEX_PERSON).slice(1), CODEX_PERSON_ID) : [];

const ROWS_WITH_TURNS: Readonly<
  Record<string, Readonly<Record<string, (text: string) => TurnParts>>>
> = {
  omp: { user: theWords },
  claude: {
    user: inAClaudePrompt,
    "user:meta": (text) => theWords(text.replace(CLAUDE_NOTED_ROW, "")),
  },
  codex: { user: theWords, developer: inACodexHook, "developer:harness": inACodexHook },
};
export const TURN_ROLES = [...new Set(Object.values(ROWS_WITH_TURNS).flatMap(Object.keys))];

export function personTurnsOf(format: string, { at, role, text }: DeliveryRow): PersonTurn[] {
  const parts = ROWS_WITH_TURNS[format]?.[role]?.(text) ?? [];
  return parts.map((part) => ({ at: Date.parse(at), ...part }));
}
