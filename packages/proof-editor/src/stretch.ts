import type { TextCounts } from "@legion/contracts/dispatch-editor-text";
import { Fragment, Mark, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import { firstMisread, withoutUnwrittenMarks } from "./read-back.js";
import type { ServerText } from "./server-text.js";

export type Seat = "line" | "cell" | "item" | "open task" | "done task";

export interface Inside {
  readonly starts: boolean;
  readonly ends: boolean;
  readonly nested: boolean;
  readonly seat: Seat;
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
  readonly links?: boolean;
}

export interface ChangedStretch {
  readonly stored: StoredStretch;
  readonly words: NewWords;
}

export interface StretchCounts {
  readonly before: TextCounts;
  readonly after: TextCounts;
}

export interface WrittenStretch {
  readonly line: ProseMirrorNode;
  readonly markdown: string;
  readonly counts: StretchCounts;
}

const FIRST = "x";

const LAST = "x x";

const SEATS: Readonly<Record<Seat, readonly [string, string]>> = {
  line: ["", ""],
  cell: ["| ", " |\n| --- |\n|  |"],
  item: ["- ", ""],
  "open task": ["- [ ] ", ""],
  "done task": ["- [x] ", ""],
};

const HOLD_A_BORDER = ["strong", "emphasis", "strike_through", "link"];

const MARK_SIGNS: Readonly<Record<string, readonly string[]>> = {
  strong: ["*", "_"],
  emphasis: ["*", "_"],
  strike_through: ["~"],
};

interface Beside {
  readonly text: string;
  readonly words: Fragment;
}

interface Frame {
  readonly seat: ProseMirrorNode;
  readonly before: Beside;
  readonly after: Beside;
}

function withLine(seat: ProseMirrorNode, line: ProseMirrorNode): ProseMirrorNode {
  const { firstChild } = seat;
  if (seat.isTextblock || firstChild === null) return line;
  return seat.copy(seat.content.replaceChild(0, withLine(firstChild, line)));
}

function firstLine(block: ProseMirrorNode): ProseMirrorNode {
  return block.isTextblock || block.firstChild === null ? block : firstLine(block.firstChild);
}

function seatOf(text: ServerText, seat: Seat): ProseMirrorNode {
  const [read] = text.readPieces([
    { markdown: SEATS[seat].join(FIRST), source: "stored", place: "inside" },
  ]);
  if (read.kind !== "answered") throw new Error(`no paragraph stands in ${seat}`);
  return read.blocks[0];
}

function spelledIn(text: ServerText, marks: readonly Mark[]): readonly [string, string] {
  if (marks.length === 0) return [FIRST, LAST];
  const { schema } = text.editor;
  const line = schema.nodes.paragraph.create(null, schema.text(FIRST + LAST, marks));
  const [written] = text.writeRuns([{ blocks: [line], place: "inside" }]);
  if (written.kind !== "written") throw new Error("the words beside a stretch are not written");
  const all = written.markdown.replace(/\n$/, "");
  const at = all.indexOf(FIRST + LAST) + FIRST.length;
  return [all.slice(0, at), all.slice(at)];
}

function frameOf(text: ServerText, { line, inside }: StoredStretch): Frame | undefined {
  const { starts, ends, seat } = inside;
  const marksOf = (open: boolean, node: ProseMirrorNode | null) => (open && node?.marks) || [];
  const first = marksOf(!starts, line.firstChild);
  const last = marksOf(!ends, line.lastChild);
  const holds = (marks: readonly Mark[]) =>
    marks.length <= 1 && marks.every((mark) => HOLD_A_BORDER.includes(mark.type.name));
  if (!holds(first) || !holds(last)) return undefined;
  const { schema } = text.editor;
  const [open, close] = SEATS[seat];
  return {
    seat: seatOf(text, seat),
    before: starts
      ? { text: open, words: Fragment.empty }
      : {
          text: open + spelledIn(text, first)[0],
          words: Fragment.from(schema.text(FIRST, first)),
        },
    after: ends
      ? { text: close, words: Fragment.empty }
      : { text: spelledIn(text, last)[1] + close, words: Fragment.from(schema.text(LAST, last)) },
  };
}

function heldLine(line: ProseMirrorNode, { before, after }: Frame): ProseMirrorNode {
  return line.copy(before.words.append(line.content).append(after.words));
}

function wordsOf(line: ProseMirrorNode, { before, after }: Frame): ProseMirrorNode {
  return line.cut(before.words.size, line.content.size - after.words.size);
}

function holdsItsEnds(line: ProseMirrorNode, { before, after }: Frame): boolean {
  return [
    [line.firstChild, before.words.firstChild],
    [line.lastChild, after.words.lastChild],
  ].every(([node, beside]) => !beside || (node && Mark.sameSet(node.marks, beside.marks)));
}

const firstWord = (text: string) => /^\S*/.exec(text)?.[0];

function beginsAnew(text: string, { line, markdown, inside }: StoredStretch): boolean {
  const { starts, ends, seat } = inside;
  if (!starts || seat === "cell" || line.childCount === 0) return false;
  if (ends) return !/^(?!&#xFEFF;)[^\s:<]/.test(text);
  return firstWord(text) !== firstWord(markdown) && !/^\p{L}/u.test(text);
}

function staysInItsPlace(text: string, stored: StoredStretch): boolean {
  const { starts, ends, nested } = stored.inside;
  return (
    /\S/.test(text) &&
    (starts || /^ \S/.test(text)) &&
    (ends || /\S $/.test(text)) &&
    !(nested && /[\r\n]/.test(text)) &&
    !(!starts && /[\r\n][ \t]*[-:|]/.test(text)) &&
    !beginsAnew(text, stored)
  );
}

interface ReadLine {
  readonly line: ProseMirrorNode;
  readonly links: boolean;
  readonly counts: TextCounts;
}

function lineOf(
  text: ServerText,
  markdown: string,
  stored: StoredStretch,
  frame: Frame,
  source: "sent" | "stored"
): ReadLine | undefined {
  if (!staysInItsPlace(markdown, stored)) return undefined;
  const [read] = text.readPieces([
    {
      markdown: frame.before.text + markdown + frame.after.text,
      source,
      place: "inside",
      footnotes: stored.footnotes,
    },
  ]);
  if (read.kind !== "answered" || read.blocks.length !== 1) return undefined;
  const [block] = read.blocks;
  const line = firstLine(block);
  const stands =
    line.type.name === "paragraph" &&
    withLine(frame.seat, line).eq(block) &&
    holdsItsEnds(line, frame);
  return stands ? { line, links: read.links, counts: read.counts } : undefined;
}

function countsWhereItStands(
  text: ServerText,
  stored: StoredStretch,
  frame: Frame
): TextCounts | undefined {
  const read = lineOf(text, stored.markdown, stored, frame, "stored");
  const line = withoutUnwrittenMarks(heldLine(stored.line, frame));
  return read && firstMisread(line, read.line) === undefined ? read.counts : undefined;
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

interface Sent {
  readonly line: ProseMirrorNode;
  readonly sent: string;
  readonly everyEscape: string;
}

interface Outside {
  readonly signs: readonly string[];
  readonly marks: readonly string[];
}

function pairsOutside({ line, sent, everyEscape }: Sent, { signs, marks }: Outside): boolean {
  const outside = (sign: string) => signs.filter((one) => one[1] === sign);
  const bare = (sign: string) => escapesOf(everyEscape, sign) > escapesOf(sent, sign);
  if (["`", "<", "("].some(bare) || (bare("[") && outside("]").length > 0)) return true;
  if (outside("[").length > 0 && hasMark(line, "link")) return true;
  if (marksThatMayClose(line).some((sign) => outside(sign).some(opens))) return true;
  return signsOf(line).some((own) => {
    const sign = own[1];
    if (!/[*_~]/.test(sign) || !bare(sign) || (!opens(own) && !closes(own))) return false;
    return (
      marks.some((mark) => MARK_SIGNS[mark]?.includes(sign)) ||
      (opens(own) && outside(sign).some(closes)) ||
      (closes(own) && outside(sign).some(opens))
    );
  });
}

function marksOf(line: ProseMirrorNode): string[] {
  return [...new Set(line.children.flatMap((node) => node.marks.map((mark) => mark.type.name)))];
}

function turningSigns(text: string): string[] {
  const signs = text.matchAll(/\\[!-/:-@[-`{-~]|([*_~])\1*/g);
  return [...signs].flatMap(({ 0: run, 1: sign, index }) => {
    if (sign === undefined) return [];
    const [before, after] = [text[index - 1] ?? " ", text[index + run.length] ?? " "];
    const own = sideOf(before) + sign + sideOf(after);
    return opens(own) && closes(own) ? [sign] : [];
  });
}

function mayCloseItsBorder(
  was: ProseMirrorNode,
  line: ProseMirrorNode,
  texts: readonly string[],
  { before, after }: Frame
): boolean {
  const all = (of: ProseMirrorNode, mark: Mark) =>
    of.children.every(({ marks }) => mark.isInSet(marks));
  const beside = [before.words.firstChild, after.words.firstChild];
  return beside
    .flatMap((node) => node?.marks ?? [])
    .some(
      (mark) =>
        (all(was, mark) && !all(line, mark)) ||
        texts.flatMap(turningSigns).some((sign) => MARK_SIGNS[mark.type.name]?.includes(sign))
    );
}

function writtenAlone(
  text: ServerText,
  { stored, words }: ChangedStretch,
  outside: Outside
): WrittenStretch | undefined {
  const frame = frameOf(text, stored);
  if (frame === undefined) return undefined;
  const before = countsWhereItStands(text, stored, frame);
  if (before === undefined) return undefined;
  const { inside, footnotes } = stored;
  const isWhole = inside.starts && inside.ends;
  const line = withoutUnwrittenMarks(words.line);
  if (isWhole && firstMisread(withoutUnwrittenMarks(stored.line), line) === undefined) {
    return { line: words.line, markdown: stored.markdown, counts: { before, after: before } };
  }
  const block = withLine(frame.seat, heldLine(line, frame));
  const [written] = text.writeRuns([
    { blocks: [block], place: "inside", footnotes, everyEscape: !isWhole },
  ]);
  if (written.kind !== "written" || !written.same) return undefined;
  const all = written.markdown.replace(/\n$/, "");
  const markdown = all.slice(frame.before.text.length, all.length - frame.after.text.length);
  if (
    frame.before.text + markdown + frame.after.text !== all ||
    !staysInItsPlace(markdown, stored)
  ) {
    return undefined;
  }
  const { sent } = words;
  const texts = sent === undefined ? [all] : [all, sent];
  if (mayCloseItsBorder(stored.line, line, texts, frame)) return undefined;
  if (!isWhole && sent !== undefined && pairsOutside({ line, sent, everyEscape: all }, outside)) {
    return undefined;
  }
  return { line: words.line, markdown, counts: { before, after: written.counts } };
}

export function readStretch(
  text: ServerText,
  stored: StoredStretch,
  sent: string
): NewWords | undefined {
  const frame = frameOf(text, stored);
  const read = frame && lineOf(text, sent, stored, frame, "sent");
  return read && { line: wordsOf(read.line, frame), sent, links: read.links };
}

export function writeStretches(
  text: ServerText,
  ofOneParagraph: readonly ChangedStretch[]
): readonly WrittenStretch[] | undefined {
  const written: WrittenStretch[] = [];
  for (const [at, changed] of ofOneParagraph.entries()) {
    const others = ofOneParagraph.filter((_, index) => index !== at).map(({ words }) => words.line);
    const own = writtenAlone(text, changed, {
      signs: others.flatMap(signsOf),
      marks: [...changed.stored.inside.marks, ...others.flatMap(marksOf)],
    });
    if (own === undefined) return undefined;
    written.push(own);
  }
  return written;
}
