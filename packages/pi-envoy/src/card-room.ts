import { createHash, randomUUID } from "node:crypto";
import {
  lstatSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  renameSync,
  rmdirSync,
  rmSync,
  utimesSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { type HandledIdentity, REPEAT_LINES } from "@legion/envoy-client/host/identity";
import type { ContentBlock } from "@legion/pi-shared/pi-types";
import { encode, escapeString } from "@toon-format/toon";

export const CARD_MAX_BYTES = 65_536;
export const STUB_BYTES = 2_048;
export const WHOLE_CARDS_BYTES = 65_536;
export const UNWRITTEN_CARDS_MAX_BYTES = 131_072;
export const KEPT_CARDS_PER_SESSION = 512;
const KEEP_BYTES_PER_SESSION = 64 * 1024 * 1024;
const MOST_CARDS_PER_SESSION = 2_048;
const MOST_CARD_BYTES_PER_SESSION = 256 * 1024 * 1024;
const UUID = "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}";
const COPY_ENDINGS = {
  event: new RegExp(`^~${UUID}\\.txt$`),
  message: new RegExp(`^~${UUID}\\.message\\.txt$`),
} as const;
const MESSAGE_ENDING = ".message.txt";
const DAY_MS = 24 * 60 * 60_000;
const SESSION_AGE_MS = 7 * DAY_MS;
const SWEEP_PERIOD_MS = 60 * 60_000;
const lastSweep = new Map<string, number>();

export type CardContent = string | readonly ContentBlock[];

export interface CardReference {
  readonly eventId?: string | undefined;
  readonly topic?: string | undefined;
  readonly sender?: string | undefined;
}

export type CardForm =
  | { readonly kind: "whole" }
  | { readonly kind: "stub"; readonly reason: string };

const WHOLE: CardForm = { kind: "whole" };
const TOO_LARGE: CardForm = {
  kind: "stub",
  reason: `one card shows at most ${CARD_MAX_BYTES} bytes`,
};
const BURST: CardForm = { kind: "stub", reason: "many Envoy cards arrived at once" };

export class CardStoreFullError extends Error {
  override readonly name = "CardStoreFullError";

  constructor(readonly eventId: string) {
    super(
      `the Envoy card store of this session is full, so the whole card of event ${eventId} was not saved`
    );
  }
}

const EVENT_SOURCES: readonly string[] = ["github", "program", "dispatch-repair", "dispatch"];
const PERSON_SOURCES: readonly string[] = ["human", "slack", "whatsapp", "ghostwispr"];

export function isPersonCardIdentity(identity: HandledIdentity, byPerson = false): boolean {
  if (identity.source === "dispatch") return byPerson;
  return identity.person !== undefined || PERSON_SOURCES.includes(identity.source);
}

export function dispatchByPerson(rendered: {
  readonly dispatchActor?: { readonly kind: string } | undefined;
  readonly dispatchNoticeActor?: { readonly kind: string } | undefined;
}): boolean {
  const actor = rendered.dispatchActor ?? rendered.dispatchNoticeActor;
  return actor === undefined || actor.kind === "user";
}

export function cardStoreRoot(): string {
  return join(tmpdir(), `envoy-cards-${process.getuid?.() ?? "nouid"}`);
}

export function isEventCardIdentity(identity: HandledIdentity, byPerson = false): boolean {
  return (
    !isPersonCardIdentity(identity, byPerson) &&
    identity.sessionMail !== true &&
    EVENT_SOURCES.includes(identity.source)
  );
}

export function cardBytes(content: CardContent): number {
  if (typeof content === "string") return Buffer.byteLength(content);
  let bytes = 0;
  for (const block of content) if (block.type === "text") bytes += Buffer.byteLength(block.text);
  return bytes;
}

export function cardForm(bytes: number): CardForm {
  return bytes > CARD_MAX_BYTES ? TOO_LARGE : WHOLE;
}

export function eventCardForm(bytes: number, unwritten: number): CardForm | undefined {
  const isAlone = unwritten === 0;
  if (bytes <= CARD_MAX_BYTES && (isAlone || unwritten + bytes <= WHOLE_CARDS_BYTES)) return WHOLE;
  if (unwritten + Math.min(bytes, STUB_BYTES) <= UNWRITTEN_CARDS_MAX_BYTES) {
    return bytes > CARD_MAX_BYTES ? TOO_LARGE : BURST;
  }
  return undefined;
}

function cutAtLine(text: string, max: number): string {
  if (max <= 0) return "";
  const bytes = Buffer.from(text.slice(0, max + 1));
  if (bytes.length <= max) return text;
  const line = bytes.lastIndexOf(0x0a, max - 1);
  if (line >= max / 2) return bytes.subarray(0, line + 1).toString();
  let end = max - 1;
  while (end > 0 && ((bytes[end] ?? 0) & 0xc0) === 0x80) end -= 1;
  return `${bytes.subarray(0, end).toString()}\n`;
}

const REPEAT_ENDINGS = REPEAT_LINES.map((line) => `\n${line}`);

function referenceField(input: string | undefined, max = 192): string {
  if (!input) return "unknown";
  if (Buffer.byteLength(escapeString(input.slice(0, max + 1))) <= max) return input;
  let bytes = max - 3;
  for (;;) {
    if (bytes <= 0) return "…";
    const value = `${cutAtLine(input, bytes).trimEnd()}…`;
    const excess = Buffer.byteLength(escapeString(value)) - max;
    if (excess <= 0) return value;
    bytes -= excess;
  }
}

function largestFitting(fits: (max: number) => boolean, limit: number): number {
  let low = 0;
  let high = limit;
  while (low < high) {
    const middle = Math.ceil((low + high) / 2);
    if (fits(middle)) low = middle;
    else high = middle - 1;
  }
  return low;
}

function referencedStub(
  reference: CardReference,
  body: string,
  footer: (shown: number) => string,
  limit: number
): string {
  const sender = reference.sender || undefined;
  const fieldsWithin = (exact: number, from: number): Readonly<Record<string, string>> => ({
    id: referenceField(reference.eventId, exact),
    topic: referenceField(reference.topic, exact),
    ...(sender === undefined ? {} : { from: referenceField(sender, from) }),
  });
  const render = (fields: Readonly<Record<string, string>>, preview: string): string =>
    encode({ envoy: { ...fields, preview, note: footer(Buffer.byteLength(preview)) } });
  const fits = (exact: number, from: number): boolean =>
    Buffer.byteLength(render(fieldsWithin(exact, from), "")) <= limit;
  const exact = largestFitting((max) => fits(max, 0), limit);
  const fields = fieldsWithin(
    exact,
    largestFitting((max) => fits(exact, max), limit)
  );
  let bytes = limit - Buffer.byteLength(render(fields, ""));
  for (;;) {
    const preview = cutAtLine(body, bytes).trimEnd();
    const stub = render(fields, preview);
    const excess = Buffer.byteLength(stub) - limit;
    if (excess <= 0 || bytes <= 0) return stub;
    bytes -= excess;
  }
}

export function fitCard(
  content: string,
  form: CardForm,
  keepWhole: (text: string) => string | undefined,
  reference?: CardReference
): string;
export function fitCard(
  content: CardContent,
  form: CardForm,
  keepWhole: (text: string) => string | undefined,
  reference?: CardReference
): CardContent;

export function fitCard(
  content: CardContent,
  form: CardForm,
  keepWhole: (text: string) => string | undefined,
  reference?: CardReference
): CardContent {
  if (form.kind === "whole") return content;
  const whole = cardBytes(content);
  if (whole <= STUB_BYTES) return content;
  const text =
    typeof content === "string"
      ? content
      : content.flatMap((block) => (block.type === "text" ? [block.text] : [])).join("\n");
  let where: string | undefined;
  let full: CardStoreFullError | undefined;
  try {
    where = keepWhole(text);
  } catch (error) {
    if (!(error instanceof CardStoreFullError)) throw error;
    full = error;
  }
  const saved =
    full !== undefined
      ? `the whole card of event ${referenceField(full.eventId)} was not saved because the Envoy card store of this session is full`
      : where === undefined
        ? "the whole card could not be saved"
        : Buffer.byteLength(where) > STUB_BYTES / 2 ||
            Buffer.byteLength(escapeString(where)) > STUB_BYTES / 2
          ? "the whole card was saved, but its path is too long to show"
          : `the whole card is in ${where}`;
  const footer = (shown: number): string =>
    `[envoy: card cut to ${shown} of ${whole} bytes because ${form.reason}; ${saved}]`;
  let left = STUB_BYTES - Buffer.byteLength(footer(whole));
  if (typeof content === "string") {
    const ending = REPEAT_ENDINGS.find((line) => content.endsWith(line)) ?? "";
    const body = content.slice(0, content.length - ending.length);
    if (reference !== undefined) {
      return (
        referencedStub(reference, body, footer, STUB_BYTES - Buffer.byteLength(ending)) + ending
      );
    }
    const head = cutAtLine(body, left - Buffer.byteLength(ending));
    return `${head}${footer(Buffer.byteLength(head))}${ending}`;
  }
  const last = content.at(-1);
  const ending = last?.type === "text" && REPEAT_LINES.includes(last.text) ? [last] : [];
  if (reference !== undefined) {
    const blocks = content.slice(0, content.length - ending.length);
    const body = blocks.flatMap((block) => (block.type === "text" ? [block.text] : [])).join("\n");
    const preview = referencedStub(reference, body, footer, STUB_BYTES - cardBytes(ending));
    return [
      { type: "text", text: preview },
      ...blocks.filter((block) => block.type !== "text"),
      ...ending,
    ];
  }
  left -= cardBytes(ending);
  const blocks: ContentBlock[] = [];
  let shown = 0;
  let cut = false;
  for (const block of content.slice(0, content.length - ending.length)) {
    if (block.type !== "text") {
      blocks.push(block);
      continue;
    }
    if (cut) continue;
    const head = cutAtLine(block.text, left);
    cut = head !== block.text;
    if (head === "") continue;
    const bytes = Buffer.byteLength(head);
    blocks.push({ ...block, text: head });
    shown += bytes;
    left -= bytes;
  }
  blocks.push({ type: "text", text: footer(shown) }, ...ending);
  return blocks;
}

function fileName(name: string): string {
  const safe = name.replace(/[^A-Za-z0-9._-]/g, "_").replace(/^\.+/, "_");
  if (safe === name && safe.length > 0 && safe.length <= 120) return safe;
  const digest = createHash("sha256").update(JSON.stringify(name)).digest("hex");
  return `${safe.slice(0, 55) || "card"}~${digest}`;
}

function ensurePrivateDirectory(directory: string): void {
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  const info = lstatSync(directory);
  if (!info.isDirectory() || (info.mode & 0o077) !== 0 || process.getuid?.() !== info.uid) {
    throw new Error("Envoy card storage is not a private directory");
  }
}

function storedCards(
  directory: string
): { name: string; path: string; at: number; bytes: number }[] {
  return readdirSync(directory, { withFileTypes: true }).flatMap((entry) => {
    if (!entry.isFile() || !entry.name.endsWith(".txt")) return [];
    const path = join(directory, entry.name);
    const info = lstatSync(path, { throwIfNoEntry: false });
    return info?.isFile() === true
      ? [{ name: entry.name, path, at: info.mtimeMs, bytes: info.size }]
      : [];
  });
}

function removeExpiredSessions(root: string, current: string, now: number): void {
  const swept = lastSweep.get(root);
  if (swept !== undefined && now - swept < SWEEP_PERIOD_MS) return;
  const oldest = now - SESSION_AGE_MS;
  for (const entry of readdirSync(root, { withFileTypes: true })) {
    if (!entry.isDirectory()) continue;
    const directory = join(root, entry.name);
    if (directory === current) continue;
    const info = lstatSync(directory, { throwIfNoEntry: false });
    if (
      info?.isDirectory() !== true ||
      (info.mode & 0o077) !== 0 ||
      process.getuid?.() !== info.uid
    ) {
      continue;
    }
    try {
      const cards = storedCards(directory);
      if (cards.length === 0 && info.mtimeMs >= oldest) continue;
      if (cards.some(({ at }) => at >= oldest)) continue;
      for (const { path } of cards) rmSync(path, { force: true });
      rmdirSync(directory);
    } catch (error) {
      if (
        typeof error !== "object" ||
        error === null ||
        !("code" in error) ||
        (error.code !== "ENOENT" && error.code !== "ENOTEMPTY")
      ) {
        throw error;
      }
    }
  }
  lastSweep.set(root, now);
}

export function saveWholeCard(
  root: string,
  sessionID: string,
  eventID: string,
  text: string,
  keep = KEPT_CARDS_PER_SESSION,
  kind: "event" | "message" = "event"
): string {
  ensurePrivateDirectory(root);
  const directory = join(root, fileName(sessionID));
  ensurePrivateDirectory(directory);
  const now = Date.now();
  const words = Buffer.from(text);
  const name = fileName(eventID);
  const cards = storedCards(directory);
  const copy = cards.find(
    (card) =>
      card.bytes === words.length &&
      card.name.startsWith(name) &&
      COPY_ENDINGS[kind].test(card.name.slice(name.length)) &&
      readFileSync(card.path).equals(words)
  );
  if (copy !== undefined) {
    utimesSync(copy.path, new Date(now), new Date(now));
    removeExpiredSessions(root, directory, now);
    return copy.path;
  }
  let bytes = cards.reduce((total, card) => total + card.bytes, 0);
  let count = cards.length;
  const removed = new Set<string>();
  const trim = (candidates: readonly { path: string; bytes: number }[], roomy: () => boolean) => {
    for (const card of candidates) {
      if (roomy()) return;
      rmSync(card.path, { force: true });
      removed.add(card.path);
      bytes -= card.bytes;
      count -= 1;
    }
  };
  const fitsStore = () =>
    count < MOST_CARDS_PER_SESSION && bytes + words.length <= MOST_CARD_BYTES_PER_SESSION;
  cards.sort((a, b) => a.at - b.at || a.path.localeCompare(b.path));
  const events = cards.filter((card) => !card.name.endsWith(MESSAGE_ENDING));
  trim(
    [
      ...events.filter((card) => card.at < now - DAY_MS),
      ...cards.filter(
        (card) => card.name.endsWith(MESSAGE_ENDING) && card.at < now - SESSION_AGE_MS
      ),
    ],
    () => count < keep && bytes + words.length <= KEEP_BYTES_PER_SESSION
  );
  const evictable = events.filter((card) => !removed.has(card.path));
  const freed = evictable.reduce((total, card) => total + card.bytes, 0);
  if (
    kind === "message" &&
    count - evictable.length < MOST_CARDS_PER_SESSION &&
    bytes - freed + words.length <= MOST_CARD_BYTES_PER_SESSION
  ) {
    trim(evictable, fitsStore);
  }
  removeExpiredSessions(root, directory, now);
  if (!fitsStore()) throw new CardStoreFullError(eventID);
  const write = randomUUID();
  const file = join(directory, `${name}~${write}${kind === "message" ? MESSAGE_ENDING : ".txt"}`);
  const pending = join(directory, `.incoming-${write}`);
  try {
    try {
      writeFileSync(pending, text, { flag: "wx", mode: 0o600 });
    } catch (error) {
      if (
        typeof error !== "object" ||
        error === null ||
        !("code" in error) ||
        error.code !== "ENOENT"
      )
        throw error;
      ensurePrivateDirectory(directory);
      writeFileSync(pending, text, { flag: "wx", mode: 0o600 });
    }
    renameSync(pending, file);
  } finally {
    rmSync(pending, { force: true });
  }
  return file;
}
