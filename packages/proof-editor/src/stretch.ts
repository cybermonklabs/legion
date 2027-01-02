import { Fragment, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import { firstMisread, withoutUnwrittenMarks } from "./read-back.js";
import type { ServerText } from "./server-text.js";

export interface Inside {
  readonly starts: boolean;
  readonly ends: boolean;
  readonly nested: boolean;
  readonly cell: boolean;
  readonly signs: readonly string[];
  readonly marks: readonly string[];
}

export interface StoredStretch {
  readonly line: ProseMirrorNode;
  readonly markdown: string;
  readonly inside: Inside;
  readonly footnotes?: readonly string[];
}

export interface NewWords {
  readonly line: ProseMirrorNode;
  readonly sent?: string;
}

export interface ChangedStretch {
  readonly stored: StoredStretch;
  readonly words: NewWords;
}

export interface WrittenStretch {
  readonly line: ProseMirrorNode;
  readonly markdown: string;
}

type Ends = Pick<Inside, "starts" | "ends">;

const END = "x";

const MARK_SIGNS: Readonly<Record<string, readonly string[]>> = {
  strong: ["*", "_"],
  emphasis: ["*", "_"],
  strike_through: ["~"],
};

function held(text: string, { starts, ends }: Ends): string {
  return `${starts ? "" : END}${text}${ends ? "" : END}`;
}

function heldLine(line: ProseMirrorNode, { starts, ends }: Ends): ProseMirrorNode {
  const end = (open: boolean) =>
    open ? Fragment.from(line.type.schema.text(END)) : Fragment.empty;
  return line.copy(end(!starts).append(line.content).append(end(!ends)));
}

function wordsOf(line: ProseMirrorNode, { starts, ends }: Ends): ProseMirrorNode {
  return line.cut(starts ? 0 : END.length, line.content.size - (ends ? 0 : END.length));
}

function staysInItsPlace(text: string, { starts, ends, nested, cell }: Inside): boolean {
  return (
    /\S/.test(text) &&
    (starts || /^ \S/.test(text)) &&
    (ends || /\S $/.test(text)) &&
    !(nested && /[\r\n]/.test(text)) &&
    !(cell && text.includes("|")) &&
    !(nested && starts && /^\[[ \txX]\]/.test(text)) &&
    !(!starts && /[\r\n][ \t]*[-:|]/.test(text))
  );
}

function lineOf(
  text: ServerText,
  markdown: string,
  { inside, footnotes }: Pick<StoredStretch, "inside" | "footnotes">,
  source: "sent" | "stored"
): ProseMirrorNode | undefined {
  if (!staysInItsPlace(markdown, inside)) return undefined;
  const [read] = text.readPieces([
    { markdown: held(markdown, inside), source, place: "inside", footnotes },
  ]);
  if (read.kind !== "answered" || read.blocks.length !== 1) return undefined;
  const [block] = read.blocks;
  return block.type.name === "paragraph" ? block : undefined;
}

function stands(text: ServerText, stored: StoredStretch): boolean {
  const read = lineOf(text, stored.markdown, stored, "stored");
  const line = withoutUnwrittenMarks(heldLine(stored.line, stored.inside));
  return read !== undefined && firstMisread(line, read) === undefined;
}

function isCode(node: ProseMirrorNode): boolean {
  return node.marks.some((mark) => mark.type.name === "inlineCode");
}

function hasMark(line: ProseMirrorNode, name: string): boolean {
  return line.children.some((node) => node.marks.some((mark) => mark.type.name === name));
}

type Side = "a" | "0" | " " | ".";

function sideOf(char: string): Side {
  if (/\s/.test(char)) return " ";
  if (/\d/.test(char)) return "0";
  return char === "" || /[\p{P}\p{S}]/u.test(char) ? "." : "a";
}

const SIGN = /(?<=(^|.))([!-/:-@[-`{-~])(?=(.|$))/gsu;

function signsIn(text: string): string[] {
  return [...text.matchAll(SIGN)].map(
    ([, before = "", sign = "", after = ""]) => sideOf(before) + sign + sideOf(after)
  );
}

function signsOf(line: ProseMirrorNode): string[] {
  return line.children.flatMap((node) =>
    node.isText && !isCode(node) ? signsIn(node.text ?? "") : []
  );
}

function isWord(side: string): boolean {
  return side === "a" || side === "0";
}

function reaches(near: string, far: string): boolean {
  return isWord(near) || (near === "." && !isWord(far));
}

function standsInAWord([before, sign, after]: string): boolean {
  return sign === "_" && isWord(before) && isWord(after);
}

function opens(sign: string): boolean {
  return !standsInAWord(sign) && reaches(sign[2], sign[0]);
}

function closes(sign: string): boolean {
  return !standsInAWord(sign) && reaches(sign[0], sign[2]);
}

function marksThatMayClose(line: ProseMirrorNode): string[] {
  return line.children.flatMap((node, at) => {
    const last = line.maybeChild(at - 1);
    const before = last && !isCode(last) ? sideOf((last.text ?? "").slice(-1)) : ".";
    const after = isCode(node) ? "." : sideOf((node.text ?? "").slice(0, 1));
    return node.marks
      .filter((mark) => !last || !mark.isInSet(last.marks))
      .flatMap((mark) => MARK_SIGNS[mark.type.name] ?? [])
      .filter((sign) => closes(before + sign + after));
  });
}

function escapesOf(text: string, sign: string): number {
  return (text.match(/\\[!-/:-@[-`{-~]/g) ?? []).filter((escaped) => escaped[1] === sign).length;
}

interface Words {
  readonly was: ProseMirrorNode;
  readonly line: ProseMirrorNode;
  readonly texts: readonly string[];
  readonly everyEscape: string;
}

function pairsOutside({ was, line, texts, everyEscape }: Words, { signs, marks }: Inside): boolean {
  const outside = (sign: string) => signs.filter((one) => one[1] === sign);
  const holds = (sign: string) => texts.some((text) => text.includes(sign));
  if (outside("`").length > 0 && holds("`")) return true;
  if (
    outside("<").some((sign) => /[a.]$/.test(sign)) &&
    (holds(">") || outside(">").length > 0)
  ) {
    return true;
  }
  if (outside("[").length > 0 && [was, line].some((one) => hasMark(one, "link"))) return true;
  if (marksThatMayClose(line).some((sign) => outside(sign).some(opens))) return true;
  return texts.some((text) => {
    const bare = (sign: string) => escapesOf(everyEscape, sign) > escapesOf(text, sign);
    if (["`", "<", "("].some(bare) || (bare("[") && outside("]").length > 0)) return true;
    return signsOf(line).some((own) => {
      const sign = own[1];
      if (!/[*_~]/.test(sign) || !bare(sign) || (!opens(own) && !closes(own))) return false;
      return (
        marks.some((mark) => MARK_SIGNS[mark]?.includes(sign)) ||
        (opens(own) && outside(sign).some(closes)) ||
        (closes(own) && outside(sign).some(opens))
      );
    });
  });
}

function marksOf(line: ProseMirrorNode): string[] {
  return [...new Set(line.children.flatMap((node) => node.marks.map((mark) => mark.type.name)))];
}

function writtenAlone(
  text: ServerText,
  { stored, words }: ChangedStretch,
  inside: Inside
): WrittenStretch | undefined {
  const line = withoutUnwrittenMarks(words.line);
  const run = {
    blocks: [heldLine(line, inside)],
    place: "inside" as const,
    footnotes: stored.footnotes,
  };
  const [written, escaped] = text.writeRuns([run, { ...run, everyEscape: true }]);
  if (written.kind !== "written" || !written.same || escaped.kind !== "written") return undefined;
  const whole = written.markdown.replace(/\n$/, "");
  const own = whole.slice(
    inside.starts ? 0 : END.length,
    whole.length - (inside.ends ? 0 : END.length)
  );
  const texts = words.sent === undefined ? [own] : [own, words.sent];
  const given = { was: stored.line, line, texts, everyEscape: escaped.markdown };
  if (!staysInItsPlace(own, inside) || pairsOutside(given, inside)) return undefined;
  return { line: words.line, markdown: own };
}

export function readStretch(
  text: ServerText,
  stored: StoredStretch,
  sent: string
): NewWords | undefined {
  const line = lineOf(text, sent, stored, "sent");
  return line && { line: wordsOf(line, stored.inside), sent };
}

export function writeStretches(
  text: ServerText,
  ofOneParagraph: readonly ChangedStretch[]
): readonly WrittenStretch[] | undefined {
  const brought = ofOneParagraph.map(({ words: { line } }) => ({
    signs: signsOf(line),
    marks: marksOf(line),
  }));
  const written: WrittenStretch[] = [];
  for (const [at, changed] of ofOneParagraph.entries()) {
    const { inside } = changed.stored;
    const others = brought.filter((_, index) => index !== at);
    const own = stands(text, changed.stored)
      ? writtenAlone(text, changed, {
          ...inside,
          signs: [...inside.signs, ...others.flatMap(({ signs }) => signs)],
          marks: [...inside.marks, ...others.flatMap(({ marks }) => marks)],
        })
      : undefined;
    if (own === undefined) return undefined;
    written.push(own);
  }
  return written;
}
