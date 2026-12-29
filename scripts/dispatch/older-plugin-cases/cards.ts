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

const CARD = "envoy:\n";
const CHANNEL = /^<channel source="[^"]*envoy[^"]*"[^>]*>\n/;
export const CLAUDE_PROMPT = "The claude-envoy plugin sent a message:\n";
export const CLAUDE_MARK = /^Every label below starts with the mark \[(\w+)\]\./m;
const CLAUDE_LABEL = "An Envoy message delivered to this session, which nobody here typed:\n";
export const CODEX_HOOK = "Messages delivered to this session while it worked";
export const CODEX_PERSON = "\n\nA person wrote to you from Dispatch (message ";

const theRow = (text: string): string[] => [text];

function inAClaudePrompt(text: string): string[] {
  if (!text.startsWith(CLAUDE_PROMPT)) return [];
  const prompt = text.slice(CLAUDE_PROMPT.length);
  if (prompt.startsWith(CARD)) return [prompt];
  const mark = CLAUDE_MARK.exec(prompt)?.[1];
  return mark === undefined ? [] : prompt.split(`\n[${mark}] ${CLAUDE_LABEL}`).slice(1);
}

function inACodexHook(text: string): string[] {
  if (!text.startsWith(CODEX_HOOK)) return [];
  const [beforeAPerson = ""] = text.split(CODEX_PERSON, 1);
  return beforeAPerson.split(/\n\n(?=envoy:\n)/).slice(1);
}

const ROWS_WITH_CARDS: Readonly<
  Record<string, Readonly<Record<string, (text: string) => string[]>>>
> = {
  omp: { "custom:envoy-message": theRow },
  claude: { user: inAClaudePrompt, "user:meta": (text) => [text.replace(CHANNEL, "")] },
  codex: { user: theRow, developer: inACodexHook, "developer:harness": inACodexHook },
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
  const texts = ROWS_WITH_CARDS[format]?.[role]?.(text) ?? [];
  return texts.filter((card) => card.startsWith(CARD)).map((card) => cardOf(card, Date.parse(at)));
}
