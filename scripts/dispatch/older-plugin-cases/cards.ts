/** One row of a transcript in which a plugin may have delivered a message. */
export interface DeliveryRow {
  readonly at: string;
  readonly role: string;
  readonly text: string;
}

/** One card of an Envoy delivery, as the ids in it name it. */
export interface Card {
  readonly at: number;
  readonly eventId: string | undefined;
  readonly commentId: string | undefined;
  readonly askId: string | undefined;
  readonly type: string | undefined;
  readonly author: string | undefined;
  readonly oneLine: boolean;
}

/** The first words of the prompt Claude Code writes for a message that starts a turn. */
export const CLAUDE_PROMPT = "The claude-envoy plugin sent a message:\n";
/** The first words of the context a Codex hook adds for the messages that came during a turn. */
export const CODEX_HOOK = "Messages delivered to this session while it worked";

const CARD = "envoy:\n";
const CHANNEL = /^<channel source="[^"]*envoy[^"]*"[^>]*>\n/;
const ONE_LINE =
  /^You were shown this comment before\. .+ sent it to you as `(?:steer|aside)`: .+\. Its text is not repeated here\.$/;

const EVENT_ID = /^ {2}(?:id|event_id): (.+)$/m;
const REPLIES_TO_ASK = /^ {2}re: .*\/ask\/([0-9a-f-]{36})/m;
const DISPATCH = /^ {2}dispatch:\n((?: {4}.*(?:\n|$))+)/m;
const DISPATCH_AS_TEXT = /^ {2}dispatch: (".+")$/m;
const TYPE = /^ {4}type: (.+)$/m;
const ASK = /^ {4}ask: .*\/ask\/([0-9a-f-]{36})/m;
const REPLY = /^ {4}reply: (.+)$/m;
const ACTOR = /^ {4}actor:\n((?: {6}.*(?:\n|$))+)/m;
const PAYLOAD = /^ {4}payload:\n((?: {6}.*(?:\n|$))+)/m;
const ID = /^ {6}id: (.+)$/m;
const BODY = /^ {6}body: (.+)$/m;

function read(pattern: RegExp, text: string | undefined): string | undefined {
  const value = text === undefined ? undefined : pattern.exec(text)?.[1];
  return value?.startsWith('"') === true ? value.slice(1, -1) : value;
}

function eventWrittenAsText(head: string): unknown {
  const written = DISPATCH_AS_TEXT.exec(head)?.[1];
  if (written === undefined) return undefined;
  try {
    const text: unknown = JSON.parse(written);
    return typeof text === "string" ? JSON.parse(text) : undefined;
  } catch {
    return undefined;
  }
}

function member(value: unknown, name: string): unknown {
  return typeof value === "object" && value !== null
    ? Object.entries(value).find(([key]) => key === name)?.[1]
    : undefined;
}

const words = (value: unknown): string | undefined =>
  typeof value === "string" ? value : undefined;

function cardTexts(format: string, { role, text }: DeliveryRow): string[] {
  switch (`${format} ${role}`) {
    case "omp custom:envoy-message":
    case "codex user":
      return [text];
    case "claude user:meta":
      return CHANNEL.test(text) ? [text.replace(CHANNEL, "")] : [];
    case "claude user":
      return text.startsWith(CLAUDE_PROMPT) ? [text.slice(CLAUDE_PROMPT.length)] : [];
    case "codex developer":
    case "codex developer:harness":
      return text.startsWith(CODEX_HOOK) ? text.split(/\n\n(?=envoy:\n)/).slice(1) : [];
    default:
      return [];
  }
}

function cardOf(text: string, at: number): Card {
  const [head = ""] = text.split("\n\n", 1);
  const event = eventWrittenAsText(head);
  if (event !== undefined) {
    const payload = member(event, "payload");
    return {
      at,
      eventId: read(EVENT_ID, head),
      commentId: words(member(payload, "id")),
      askId: read(REPLIES_TO_ASK, head),
      type: words(member(event, "type")),
      author: words(member(member(event, "actor"), "id")),
      oneLine: ONE_LINE.test(words(member(payload, "body")) ?? ""),
    };
  }
  const dispatch = DISPATCH.exec(head)?.[1];
  const payload = dispatch === undefined ? undefined : PAYLOAD.exec(dispatch)?.[1];
  const actor = dispatch === undefined ? undefined : ACTOR.exec(dispatch)?.[1];
  return {
    at,
    eventId: read(EVENT_ID, head),
    commentId: read(ID, payload),
    askId: read(ASK, dispatch) ?? read(REPLIES_TO_ASK, head),
    type: read(TYPE, dispatch),
    author: read(ID, actor),
    oneLine: ONE_LINE.test(read(BODY, payload) ?? read(REPLY, dispatch) ?? ""),
  };
}

/**
 * The cards that one transcript row holds, for each program in the rows its plugin writes. A row
 * that only quotes a comment, such as the output of `dispatch read`, holds none.
 */
export function cardsOf(format: string, row: DeliveryRow): Card[] {
  return cardTexts(format, row)
    .filter((text) => text.startsWith(CARD))
    .map((text) => cardOf(text, Date.parse(row.at)));
}
