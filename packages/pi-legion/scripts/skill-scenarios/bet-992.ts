/**
 * The rule bet-992, which the stage holds every case to (rebuild.ts `rebuild`): the raw content of
 * the company's data platforms (run downloads, saved transcripts and submissions, regrade inputs
 * and kits) may stay outside those platforms for at most 7 days, and a staged case lives on in the
 * build bucket's object versions and in its runs' records. The records Legion wrote itself are no
 * such content, and neither is a text that names a platform, so no case is refused for a name.
 *
 * The stage holds a case to the rule by what the documents, the posts (comments and messages) and
 * the pages of events it captured hold; each `comment.*` and `message.*` event carries its post's
 * body, whole or its first part. A read of a document whose answer is not UTF-8 text, as a raw
 * run's archive is, and a read of a document, of posts or of a page of events whose text is a
 * pasted run (`isPastedRun`), stay out of the bundle (`withheldRead`): the run's read of it is
 * answered 404 `REBUILD_NOT_CAPTURED`, as a read the capture holds no answer of, and logged with
 * `withheld: true` (dispatch-replay.ts). Where the case's own turn made such a read, the case is
 * not staged (`bet992Refusal`), since the case would not be the turn without it.
 */
import { parsedJson } from "./json-text";
import { closesFence, fenceOpener } from "./markdown-blocks";
import { type CapturedRead, DocumentText } from "./owner-cases-contracts";

/** The rule's name, which the stage's record names a refusal by (rebuild.ts CaseEvent). */
export const BET_992 = "bet-992";

/** Each read of a document's text or of one of its versions: by the document's id, or by its slug
 * under its issue, its project or an agent's conversation, as the Dispatch API routes them. */
export const DOCUMENT_READ =
  /^\/api\/v1\/(?:artifacts\/[^/?]+|(?:issues|projects|agents)\/[^/?]+\/artifacts\/[^/?]+)\/(?:text|versions\/[^/?]+)(?:\?|$)/;

/** Each read of posts, as the Dispatch API routes them: an issue's comments, one comment with its
 * thread, and one of an issue's messages with its replies. */
const POST_READ =
  /^\/api\/v1\/(?:issues\/[^/?]+\/(?:comments|messages\/[^/?]+)|comments\/[^/?]+)(?:\?|$)/;

/** Each read of a page of events, as the Dispatch API routes them: an issue's (the page the
 * planning capture follows, planning-capture.ts planningReads), a document's, and the log of every
 * event. Each `comment.*` and `message.*` event of it carries its post's `body`. */
const EVENTS_READ = /^\/api\/v1\/(?:(?:issues|artifacts)\/[^/?]+\/events|events\/log)(?:\?|$)/;

/** The reasons of a `withheld` row of the stage's record. */
const NOT_UTF8_TEXT = "not UTF-8 text";
const PASTED_RUN = "holds a pasted run";

/** The text of each post a read of posts or of a page of events answers: the `body` of each object
 * it holds, at any depth (a list of comments, a comment or a message with its replies, or the
 * payload of an event). */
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

/** Why the stage holds `read` out of the bundle under the rule, or undefined where it keeps it: a
 * read of a document's text or version whose answer is not UTF-8 text, which the capture keeps in
 * base64 (NOT_UTF8_TEXT), and a read of a document, of posts or of a page of events whose text is
 * a pasted run (PASTED_RUN): the `markdown` of a document's text or version as Dispatch answers it
 * in JSON, else the answer itself, a file's bytes; and each post's `body`, an event's among them.
 * A page of events is held out whole. */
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

/** The read that refuses a case under the rule, and why, or undefined: the first of `answers`, in
 * their order, that the case's own turn made (`turnReads`, the case's `dispatchReads`) and that the
 * stage would hold out of the bundle (`withheldRead`). */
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

/** The roles of a pasted run's message records (`isPastedRun`). */
const TURN_ROLES: Readonly<Record<string, true>> = {
  user: true,
  assistant: true,
  system: true,
  tool: true,
  human: true,
};
/** A line of plain-text dialogue that starts a turn of the person's side, and one of the model's. */
const PERSON_TURN = /^(?:Human|User|H):/;
const MODEL_TURN = /^(?:Assistant|A):/;

/**
 * Whether `text`, a document's text, a version of it or a post's body, is a pasted run: a
 * transcript in a format of its own, told by its shape, not a record that quotes a line of one.
 * `whole` is `text` parsed (parsedJson). It is one when
 * - JSON in it holds at least 3 message records of at least 2 distinct roles, a record being an
 *   object whose `role` is user, assistant, system, tool or human and that has a `content` or a
 *   `text` member, at any depth, so that a record an entry holds counts as an Oh My Pi or Claude
 *   Code session entry holds one (`{"type": "message", "message": {"role": …}}`). The JSON is the
 *   whole text, or each line of it where the text is JSON Lines, or likewise the body of one
 *   fenced code block;
 * - or at least 3 of its lines start with a turn marker (`Human:`, `User:` or `H:` of the person's
 *   side, `Assistant:` or `A:` of the model's), at least one from each side.
 * A record that quotes one message or one line of a run holds fewer than 3, and passes.
 */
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

/** The JSON `source` holds, `whole` being `source` parsed (parsedJson): that one value where it is
 * JSON, else the value of each of its lines where every line that is not blank is JSON (JSON
 * Lines), else none. */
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

/** Pushes onto `roles` the role of each message record `value` holds, at any depth (`isPastedRun`). */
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

/** The body of each fenced code block of a text's `lines`, each body line's leading spaces cut:
 * between an opening fence (markdown-blocks.ts `fenceOpener`) and the fence that closes it
 * (`closesFence`), or the text's end. */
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
