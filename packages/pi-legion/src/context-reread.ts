import {
  branchPosition,
  isHandoffPrompt,
  isPerRequestMessage,
  leadingText,
  messageKey,
  sideTurnStart,
  userTextMessage,
} from "@legion/pi-shared/context-request";
import { customEntries } from "@legion/pi-shared/custom-entry";

interface Reread {
  readonly after: string;
  readonly text: string;
  readonly readAt?: string;
}

export interface RereadForm {
  readonly entry: string;
  readonly marker: string;
}

export interface RereadText {
  readonly text: string;
  readonly failed: boolean;
  readonly readAt?: string;
}

export interface RereadRequest {
  readonly messages: readonly unknown[];
  readonly branch: readonly unknown[];
  readonly compacting: boolean;
  readonly read: (since: string) => Promise<RereadText>;
  readonly record: (customType: string, data: unknown) => void;
  readonly now: () => number;
  readonly lookbackMs: number;
}

export interface RereadMemory {
  text: string | undefined;
  due: boolean;
  readAt: string | undefined;
  mainCompacting?: boolean;
}

function isReread(data: unknown, marker: string): data is Reread {
  return (
    typeof data === "object" &&
    data !== null &&
    "after" in data &&
    typeof data.after === "string" &&
    "text" in data &&
    typeof data.text === "string" &&
    data.text.startsWith(marker) &&
    (!("readAt" in data) || data.readAt === undefined || typeof data.readAt === "string")
  );
}

function anchorOf(messages: readonly unknown[]): unknown {
  return messages.findLast((message) => !isPerRequestMessage(message)) ?? messages.at(-1);
}

function placeRecorded(
  messages: readonly unknown[],
  branch: readonly unknown[],
  form: RereadForm
): { rebuilt: unknown[]; newest: Reread | undefined; readAt: string | undefined } {
  const lastAt = new Map<string, number>();
  for (const [index, message] of messages.entries()) {
    if (!isPerRequestMessage(message)) lastAt.set(messageKey(message), index);
  }
  const recorded = customEntries(branch, form.entry).filter((data) => isReread(data, form.marker));
  const placed = new Map<number, Reread[]>();
  let newest: Reread | undefined;
  for (const reread of recorded) {
    let index = lastAt.get(reread.after);
    if (index === undefined) continue;
    while (index + 1 < messages.length && isPerRequestMessage(messages[index + 1])) index += 1;
    const at = placed.get(index);
    if (at === undefined) placed.set(index, [reread]);
    else at.push(reread);
    newest = reread;
  }
  const rebuilt: unknown[] = [];
  for (const [index, message] of messages.entries()) {
    rebuilt.push(message);
    for (const reread of placed.get(index) ?? []) rebuilt.push(userTextMessage(reread.text));
  }
  return {
    rebuilt,
    newest,
    readAt: recorded.findLast((reread) => reread.readAt !== undefined)?.readAt,
  };
}

function ownTurnStart(messages: readonly unknown[]): number | undefined {
  return sideTurnStart(messages) ?? (isHandoffPrompt(messages) ? messages.length - 1 : undefined);
}

export async function withFreshReread(
  { messages, branch, compacting }: Pick<RereadRequest, "messages" | "branch" | "compacting">,
  read: () => Promise<string | undefined>
): Promise<unknown[] | undefined> {
  if (compacting) return undefined;
  const last = messages.findLastIndex((message) => !isPerRequestMessage(message));
  const hostMessages =
    last >= 0 && last < messages.length - 1 ? messages.slice(0, last + 1) : messages;
  if (
    ownTurnStart(hostMessages) !== undefined ||
    branchPosition(hostMessages, branch).at === "before"
  ) {
    return undefined;
  }
  const text = await read();
  return text === undefined ? undefined : [...messages, userTextMessage(text)];
}

export async function rereadMessages(
  request: RereadRequest,
  memory: RereadMemory,
  form: RereadForm
): Promise<unknown[] | undefined> {
  const { messages, branch } = request;
  const own = ownTurnStart(messages);
  if (own !== undefined) {
    if (memory.mainCompacting === true) return undefined;
    const { rebuilt, newest } = placeRecorded(messages.slice(0, own), branch, form);
    return newest === undefined ? undefined : [...rebuilt, ...messages.slice(own)];
  }
  if (branchPosition(messages, branch).at === "before") return undefined;
  memory.mainCompacting = request.compacting;
  if (request.compacting) return undefined;
  if (leadingText(messages.at(-1), "user")?.startsWith(form.marker) === true) return undefined;

  const { rebuilt, newest, readAt } = placeRecorded(messages, branch, form);
  let text = memory.text;
  if (memory.due || text === undefined || newest === undefined) {
    const since =
      memory.readAt ?? readAt ?? new Date(request.now() - request.lookbackMs).toISOString();
    const read = await request.read(since);
    text = read.text;
    memory.text = text;
    memory.due = read.failed;
    if (read.readAt !== undefined) memory.readAt = read.readAt;
  }
  if (newest?.text === text) return rebuilt;
  request.record(form.entry, {
    after: messageKey(anchorOf(messages)),
    text,
    ...(memory.readAt === undefined ? {} : { readAt: memory.readAt }),
  } satisfies Reread);
  return [...rebuilt, userTextMessage(text)];
}
