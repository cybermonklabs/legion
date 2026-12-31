import { parsedJson } from "./json-text";
import { closesFence, fenceOpener } from "./markdown-blocks";
import { type CapturedRead, DocumentText } from "./owner-cases-contracts";

export const BET_992 = "bet-992";

export const DOCUMENT_READ =
  /^\/api\/(?:v1\/(?:artifacts\/[^/?]+|(?:issues|projects|agents)\/[^/?]+\/artifacts\/[^/?]+)\/(?:text|versions\/[^/?]+)(?:\?|$)|v2\/artifacts\/[^/?]+(?:\/versions\/[^/?]+(?:\?|$)|\?(?:[^#]*&)?include=text\b))/;

const POST_READ =
  /^\/api\/v1\/(?:issues\/[^/?]+\/(?:comments|messages(?:\/[^/?]+)?)|(?:comments|messages)\/[^/?]+)(?:\?|$)/;

const EVENTS_READ = /^\/api\/v[12]\/(?:(?:issues|artifacts)\/[^/?]+\/events|events\/log)(?:\?|$)/;

const NOT_UTF8_TEXT = "not UTF-8 text";
const PASTED_RUN = "holds a pasted run";

function postBodies(value: unknown, bodies: string[]): string[] {
  if (Array.isArray(value)) {
    for (const item of value) postBodies(item, bodies);
  } else if (value !== null && typeof value === "object") {
    for (const [key, item] of Object.entries(value)) {
      if (key === "body" && typeof item === "string") bodies.push(item);
      else postBodies(item, bodies);
    }
  }
  return bodies;
}

export function withheldRead(read: CapturedRead): string | undefined {
  const document = DOCUMENT_READ.test(read.path);
  if (!document && !POST_READ.test(read.path) && !EVENTS_READ.test(read.path)) return undefined;
  if (!("body" in read)) return document ? NOT_UTF8_TEXT : undefined;
  const parsed = parsedJson(read.body);
  if (!document) {
    const bodies = postBodies(parsed, []);
    return bodies.some((body) => isPastedRun(body, parsedJson(body))) ? PASTED_RUN : undefined;
  }
  const markdown = DocumentText.safeParse(parsed).data?.markdown;
  const pasted =
    markdown === undefined
      ? isPastedRun(read.body, parsed)
      : isPastedRun(markdown, parsedJson(markdown));
  return pasted ? PASTED_RUN : undefined;
}

export function bet992Refusal(
  answers: readonly CapturedRead[],
  turnReads: readonly string[]
): { path: string; why: string } | undefined {
  for (const read of answers) {
    if (!turnReads.includes(read.path)) continue;
    const reason = withheldRead(read);
    if (reason === undefined) continue;
    const what = DOCUMENT_READ.test(read.path)
      ? "a document"
      : EVENTS_READ.test(read.path)
        ? "a page of events"
        : "a post";
    return {
      path: read.path,
      why: `${what} that ${reason === NOT_UTF8_TEXT ? "is not UTF-8 text" : reason}`,
    };
  }
  return undefined;
}

const TURN_ROLES: Readonly<Record<string, true>> = {
  user: true,
  assistant: true,
  system: true,
  tool: true,
  human: true,
};
const PERSON_TURN = /^(?:Human|User|H):/;
const MODEL_TURN = /^(?:Assistant|A):/;

function isPastedRun(text: string, whole: unknown): boolean {
  const lines = text.split("\n");
  const trimmed = lines.map((line) => line.trimStart());
  const person = trimmed.filter((line) => PERSON_TURN.test(line)).length;
  const model = trimmed.filter((line) => MODEL_TURN.test(line)).length;
  if (person > 0 && model > 0 && person + model >= 3) return true;
  const pasted = (values: readonly unknown[]) => {
    const roles: string[] = [];
    for (const value of values) messageRoles(value, roles);
    return roles.length >= 3 && new Set(roles).size >= 2;
  };
  return (
    pasted(jsonValues(text, whole)) ||
    fencedBodies(lines).some((body) => pasted(jsonValues(body, parsedJson(body))))
  );
}

function jsonValues(source: string, whole: unknown): unknown[] {
  if (whole !== undefined) return [whole];
  const values: unknown[] = [];
  for (const line of source.split("\n")) {
    if (line.trim() === "") continue;
    const value = parsedJson(line);
    if (value === undefined) return [];
    values.push(value);
  }
  return values;
}

function messageRoles(value: unknown, roles: string[]): void {
  if (Array.isArray(value)) {
    for (const item of value) messageRoles(item, roles);
    return;
  }
  if (value === null || typeof value !== "object") return;
  if (
    "role" in value &&
    typeof value.role === "string" &&
    TURN_ROLES[value.role] === true &&
    ("content" in value || "text" in value)
  ) {
    roles.push(value.role);
  }
  for (const item of Object.values(value)) messageRoles(item, roles);
}

function fencedBodies(lines: readonly string[]): string[] {
  const bodies: string[] = [];
  let fence: string | undefined;
  let body: string[] = [];
  for (const line of lines) {
    if (fence === undefined) {
      const opener = fenceOpener(line);
      if (opener !== undefined) [fence, body] = [opener, []];
    } else if (closesFence(line, fence)) {
      bodies.push(body.join("\n"));
      fence = undefined;
    } else body.push(line.trimStart());
  }
  if (fence !== undefined) bodies.push(body.join("\n"));
  return bodies;
}
