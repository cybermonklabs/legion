export interface DeliveryRow {
  readonly at: string;
  readonly role: string;
  readonly text: string;
}

export interface Card {
  readonly at: number;
  readonly eventId: string | undefined;
  readonly commentId: string | undefined;
  readonly askId: string | undefined;
  readonly type: string | undefined;
  readonly author: string | undefined;
  readonly oneLine: boolean;
}

const CARD = /^envoy:\n/;
const CODEX_HOOK = /^Messages delivered to this session while it worked/;
const ROWS_WITH_CARDS: Readonly<Record<string, Readonly<Record<string, RegExp>>>> = {
  omp: { "custom:envoy-message": CARD },
  claude: {
    user: /^The claude-envoy plugin sent a message:\n/,
    "user:meta": /^(?:<channel source="[^"]*envoy[^"]*"[^>]*>\n)?envoy:\n/,
  },
  codex: { user: CARD, developer: CODEX_HOOK, "developer:harness": CODEX_HOOK },
};
export const CARD_ROLES = [...new Set(Object.values(ROWS_WITH_CARDS).flatMap(Object.keys))];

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

export function cardsOf(format: string, { at, role, text }: DeliveryRow): Card[] {
  if (ROWS_WITH_CARDS[format]?.[role]?.test(text) !== true) return [];
  return text
    .split(/^(?=envoy:\n)/m)
    .filter((part) => CARD.test(part))
    .map((part) => cardOf(part, Date.parse(at)));
}
