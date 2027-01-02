import { mkdirSync, readdirSync, rmSync, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { ContentBlock } from "@legion/pi-shared/pi-types";

export const CARD_MAX_BYTES = 65_536;
export const STUB_BYTES = 2_048;
export const WHOLE_CARDS_BYTES = 65_536;
export const UNWRITTEN_CARDS_MAX_BYTES = 131_072;
export const KEPT_CARDS_PER_SESSION = 512;
const PRUNE_SLACK = 64;

export type CardContent = string | readonly ContentBlock[];

export type CardForm =
  | { readonly kind: "whole" }
  | { readonly kind: "stub"; readonly reason: string };

const WHOLE: CardForm = { kind: "whole" };
const TOO_LARGE: CardForm = {
  kind: "stub",
  reason: `one card shows at most ${CARD_MAX_BYTES} bytes`,
};
const BURST: CardForm = { kind: "stub", reason: "many Envoy cards arrived at once" };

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
  if (isAlone || unwritten + Math.min(bytes, STUB_BYTES) <= UNWRITTEN_CARDS_MAX_BYTES) {
    return bytes > CARD_MAX_BYTES ? TOO_LARGE : BURST;
  }
  return undefined;
}

function cutAtLine(text: string, max: number): string {
  const bytes = Buffer.from(text);
  if (bytes.length <= max) return text;
  if (max <= 0) return "";
  const line = bytes.lastIndexOf(0x0a, max - 1);
  if (line >= max / 2) return bytes.subarray(0, line + 1).toString();
  let end = max - 1;
  while (end > 0 && ((bytes[end] ?? 0) & 0xc0) === 0x80) end -= 1;
  return `${bytes.subarray(0, end).toString()}\n`;
}

export function fitCard(
  content: CardContent,
  form: CardForm,
  keepWhole: (text: string) => string | undefined
): CardContent {
  if (form.kind === "whole") return content;
  const whole = cardBytes(content);
  if (whole <= STUB_BYTES) return content;
  const text =
    typeof content === "string"
      ? content
      : content.flatMap((block) => (block.type === "text" ? [block.text] : [])).join("\n");
  const where = keepWhole(text);
  const footer = (shown: number): string =>
    `[envoy: card cut to ${shown} of ${whole} bytes because ${form.reason}; ${
      where === undefined ? "the whole card could not be saved" : `the whole card is in ${where}`
    }]`;
  let left = STUB_BYTES - Buffer.byteLength(footer(whole));
  if (typeof content === "string") {
    const head = cutAtLine(content, left);
    return `${head}${footer(Buffer.byteLength(head))}`;
  }
  const blocks: ContentBlock[] = [];
  let shown = 0;
  for (const block of content) {
    if (block.type !== "text") {
      blocks.push(block);
      continue;
    }
    const head = cutAtLine(block.text, left);
    if (head === "") continue;
    const bytes = Buffer.byteLength(head);
    blocks.push({ ...block, text: head });
    shown += bytes;
    left -= bytes;
  }
  blocks.push({ type: "text", text: footer(shown) });
  return blocks;
}

const fileName = (name: string): string =>
  name
    .replace(/[^A-Za-z0-9._-]/g, "_")
    .replace(/^\.+/, "_")
    .slice(0, 120) || "card";

export function saveWholeCard(
  root: string,
  sessionID: string,
  eventID: string,
  text: string,
  keep = KEPT_CARDS_PER_SESSION
): string {
  const directory = join(root, fileName(sessionID));
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  const file = join(directory, `${fileName(eventID)}.txt`);
  writeFileSync(file, text, { mode: 0o600 });
  const names = readdirSync(directory);
  if (names.length > keep + PRUNE_SLACK) {
    const aged = names
      .map((name) => ({
        name,
        at: statSync(join(directory, name), { throwIfNoEntry: false })?.mtimeMs ?? 0,
      }))
      .sort((a, b) => b.at - a.at);
    for (const { name } of aged.slice(keep)) rmSync(join(directory, name), { force: true });
  }
  return file;
}
