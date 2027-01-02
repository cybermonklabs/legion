import { Fragment, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import { BLOCK_ID_ATTR } from "./editor/schema/block-ids.js";

const WRITTEN_MARKS = new Set(["link", "strong", "emphasis", "strike_through", "inlineCode"]);

const WRITTEN_ALIGNMENTS: ReadonlySet<unknown> = new Set(["left", "center", "right"]);

const RESYNC_WINDOW = 8;

interface Aside extends Pick<ReadonlySet<string>, "has"> {
  readonly text?: boolean;
}

const NOTHING: Aside = new Set();

const EVERYTHING: Aside = { has: () => true };

const ALL_BUT_SHAPE: Aside = { ...EVERYTHING, text: true };

export function withoutUnwrittenMarks(node: ProseMirrorNode): ProseMirrorNode {
  const marks = node.marks.filter((mark) => WRITTEN_MARKS.has(mark.type.name));
  const marked = marks.length === node.marks.length ? node : node.mark(marks);
  if (marked.isLeaf) return marked;
  const children = marked.children.map(withoutUnwrittenMarks);
  return children.every((child, index) => child === marked.child(index))
    ? marked
    : marked.copy(Fragment.fromArray(children));
}

function isList({ type: { name } }: ProseMirrorNode): boolean {
  return name === "bullet_list" || name === "ordered_list";
}

export function isEmptyParagraph(node: ProseMirrorNode | null): boolean {
  return node?.type.name === "paragraph" && node.childCount === 0;
}

function opensWithAParagraph({ type }: ProseMirrorNode): boolean {
  return type.name === "list_item" || /^paragraph\b/.test(type.spec.content ?? "");
}

export function writtenChildren(node: ProseMirrorNode): ProseMirrorNode[] {
  const filled =
    opensWithAParagraph(node) &&
    node.childCount > 1 &&
    node.maybeChild(1)?.type.name !== "paragraph";
  return node.children.filter(
    (child, index) => node.childCount === 1 || (index === 0 && filled) || !isEmptyParagraph(child)
  );
}

function spaced({ type: { name } }: ProseMirrorNode): string {
  return name.replaceAll("_", " ");
}

function named(node: ProseMirrorNode): string {
  const noun = node.type.name === "hr" ? "horizontal rule" : spaced(node);
  return `${/^[aeiou]/.test(noun) ? "an" : "a"} ${noun}`;
}

function endOf(node: ProseMirrorNode): string {
  return node.type.name === "doc" ? "the document's end" : `the ${spaced(node)}'s end`;
}

function shown(value: unknown): string {
  if (value === null || value === undefined) return "none";
  return Array.isArray(value) ? `[${value.map(shown).join(" ")}]` : String(value);
}

function sameValue(left: unknown, right: unknown): boolean {
  return left === right || JSON.stringify(left ?? null) === JSON.stringify(right ?? null);
}

function writtenValue(node: ProseMirrorNode, name: string): unknown {
  const value = node.attrs[name];
  return name === "alignment" && !WRITTEN_ALIGNMENTS.has(value) ? null : value;
}

function differingAttributes(
  want: ProseMirrorNode,
  got: ProseMirrorNode,
  pairing: boolean,
  aside: Aside
): string[] {
  const names = new Set([want, got].flatMap(({ type }) => Object.keys(type.spec.attrs ?? {})));
  return [...names].sort().filter((name) => {
    const isAside =
      aside.has(name) ||
      name === BLOCK_ID_ATTR ||
      (!pairing && want.type.name === "heading" && name === "id");
    return !isAside && !sameValue(writtenValue(want, name), got.attrs[name]);
  });
}

function attributeReasons(
  want: ProseMirrorNode,
  got: ProseMirrorNode,
  pairing: boolean,
  aside: Aside = NOTHING
): string[] {
  return differingAttributes(want, got, pairing, aside).map((name) => {
    const read = got.attrs[name];
    if (want.type.name === "list_item" && name === "checked" && read === null) {
      return "a task item reads back as a plain list item";
    }
    const wanted = writtenValue(want, name);
    return `${named(want)} reads back with ${name} ${shown(read)}, not ${shown(wanted)}`;
  });
}

function sameMarks(want: ProseMirrorNode, got: ProseMirrorNode): boolean {
  return (
    want.marks.length === got.marks.length &&
    want.marks.every((mark, index) => {
      const other = got.marks[index];
      if (mark.type !== other.type) return false;
      return Object.keys(mark.type.spec.attrs ?? {}).every(
        (name) => name === "marker" || sameValue(mark.attrs[name], other.attrs[name])
      );
    })
  );
}

function sameInline(want: ProseMirrorNode, got: ProseMirrorNode): boolean {
  return (
    want.childCount === got.childCount &&
    want.children.every((child, index) => {
      const other = got.child(index);
      return (
        child.type === other.type &&
        child.text === other.text &&
        attributeReasons(child, other, false).length === 0 &&
        sameMarks(child, other)
      );
    })
  );
}

function wordsOf(node: ProseMirrorNode): string {
  return node.textBetween(0, node.content.size, undefined, (leaf) =>
    leaf.type.name === "hardbreak" ? "\n" : ""
  );
}

function kindReason(want: ProseMirrorNode, got: ProseMirrorNode): string | undefined {
  return want.type === got.type ? undefined : `${named(want)} reads back as ${named(got)}`;
}

function textReason(want: ProseMirrorNode, got: ProseMirrorNode): string | undefined {
  if (sameInline(want, got)) return undefined;
  const [read, wanted] = [got, want].map((node) => JSON.stringify(wordsOf(node)));
  return `${named(want)} reads back holding ${read}, not ${wanted}`;
}

function difference(
  want: ProseMirrorNode,
  got: ProseMirrorNode,
  pairing: boolean,
  aside?: Aside
): string | undefined {
  const kind = kindReason(want, got);
  if (kind !== undefined) return kind;
  const [attribute] = attributeReasons(want, got, pairing, aside);
  const list = isList(want);
  if (!list && attribute !== undefined) return attribute;
  if (want.isTextblock) return aside?.text ? undefined : textReason(want, got);
  let written = writtenChildren(want);
  if (!pairing && written.length === 0 && got.childCount === 1 && isEmptyParagraph(got.child(0))) {
    written = [...got.children];
  }
  for (let index = 0; index < Math.max(written.length, got.childCount); index++) {
    const wanted = written[index];
    const read = got.maybeChild(index);
    if (wanted === undefined) {
      const beyond = read as ProseMirrorNode;
      return list && beyond.type.name === "list_item"
        ? `${named(want)} beside another of its kind reads back as one list`
        : `${endOf(want)} reads back as ${named(beyond)}`;
    }
    if (read === null) return `${named(wanted)} reads back as nothing`;
    const reason = difference(wanted, read, pairing, aside);
    if (reason !== undefined) return reason;
  }
  return attribute;
}

interface Pairing {
  readonly pairs: readonly (readonly [number, number])[];
  readonly unpaired: ReadonlyMap<number, string>;
}

function resync(
  written: readonly ProseMirrorNode[],
  back: readonly ProseMirrorNode[],
  at: number,
  backAt: number,
  aside: Aside | undefined
): readonly [number, number] | undefined {
  for (let distance = 1; distance <= 2 * RESYNC_WINDOW; distance++) {
    for (let down = 0; down <= distance; down++) {
      const across = distance - down;
      if (down > RESYNC_WINDOW || across > RESYNC_WINDOW) continue;
      const wanted = written[at + down];
      const read = back[backAt + across];
      if (wanted === undefined || read === undefined) continue;
      if (difference(wanted, read, true, aside) === undefined) return [down, across];
    }
  }
  return undefined;
}

export function aligned(
  parent: ProseMirrorNode,
  written: readonly ProseMirrorNode[],
  back: readonly ProseMirrorNode[],
  aside?: Aside
): Pairing {
  if (written.length === back.length) {
    return { pairs: written.map((_, index) => [index, index]), unpaired: new Map() };
  }
  return paired(parent, written, back, aside);
}

function paired(
  parent: ProseMirrorNode,
  written: readonly ProseMirrorNode[],
  back: readonly ProseMirrorNode[],
  aside?: Aside
): Pairing {
  const pairs: [number, number][] = [];
  const unpaired = new Map<number, string>();
  let at = 0;
  let backAt = 0;
  while (at < written.length && backAt < back.length) {
    const reason = difference(written[at], back[backAt], true, aside);
    if (reason === undefined) {
      pairs.push([at++, backAt++]);
      continue;
    }
    const step = resync(written, back, at, backAt, aside);
    if (step === undefined) break;
    const [down, across] = step;
    if (down === 0) unpaired.set(Math.max(at - 1, 0), reason);
    for (let index = at; index < at + down; index++) unpaired.set(index, reason);
    at += down;
    backAt += across;
  }
  const beyond = back[backAt];
  for (let index = at; index < written.length; index++) {
    const reason = beyond && difference(written[index], beyond, true, aside);
    unpaired.set(
      index,
      beyond === undefined ? `${named(written[index])} reads back as nothing` : (reason ?? "")
    );
  }
  if (at === written.length && beyond !== undefined && written.length > 0) {
    unpaired.set(written.length - 1, `${endOf(parent)} reads back as ${named(beyond)}`);
  }
  return { pairs, unpaired };
}

export interface Misread {
  readonly block: ProseMirrorNode;
  readonly reason: string;
  readonly differs: string;
}

function differingWords(want: ProseMirrorNode, got: ProseMirrorNode): string {
  const wanted = [...wordsOf(want)];
  const read = [...wordsOf(got)];
  const shorter = Math.min(wanted.length, read.length);
  let start = 0;
  while (start < shorter && wanted[start] === read[start]) start++;
  let end = 0;
  while (end < shorter - start && wanted.at(-1 - end) === read.at(-1 - end)) end++;
  return JSON.stringify(
    [wanted, read].map((words) => words.slice(start, words.length - end).join(""))
  );
}

export function* misreads(
  want: ProseMirrorNode,
  got: ProseMirrorNode,
  aside?: Aside
): Generator<Misread> {
  const { name } = want.type;
  const kind = kindReason(want, got);
  if (kind !== undefined) {
    yield { block: want, reason: kind, differs: `${name} as ${got.type.name}` };
    return;
  }
  for (const reason of attributeReasons(want, got, false, aside)) {
    yield { block: want, reason, differs: `${name} ${reason}` };
  }
  if (want.isTextblock) {
    const reason = textReason(want, got);
    if (reason === undefined) return;
    yield { block: want, reason, differs: `${name} text ${differingWords(want, got)}` };
    return;
  }
  const written = writtenChildren(want);
  const { pairs, unpaired } = aligned(want, written, got.children, aside);
  for (const [at, backAt] of pairs) yield* misreads(written[at], got.child(backAt), aside);
  for (const at of [...unpaired.keys()].sort((left, right) => left - right)) {
    const block = written[at];
    const reason = unpaired.get(at) as string;
    yield { block, reason, differs: `${block.type.name} unpaired` };
  }
}

export function attributeDrift(want: ProseMirrorNode, got: ProseMirrorNode): ReadonlySet<string> {
  const drift = new Set<string>();
  const collect = (node: ProseMirrorNode, back: ProseMirrorNode) => {
    for (const name of differingAttributes(node, back, true, drift)) drift.add(name);
    if (node.isTextblock) return;
    for (const [index, child] of writtenChildren(node).entries()) {
      const read = back.maybeChild(index);
      if (read !== null) collect(child, read);
    }
  };
  const written = writtenChildren(want);
  for (const [at, backAt] of paired(want, written, got.children, EVERYTHING).pairs) {
    collect(written[at], got.child(backAt));
  }
  drift.delete("checked");
  return drift;
}

export function reshaping(want: ProseMirrorNode, got: ProseMirrorNode): string | undefined {
  return difference(want, got, true, ALL_BUT_SHAPE);
}

export function readsAlike(want: ProseMirrorNode, got: ProseMirrorNode, aside?: Aside): boolean {
  return difference(want, got, false, aside) === undefined;
}

export function firstMisread(want: ProseMirrorNode, got: ProseMirrorNode): Misread | undefined {
  const reason = difference(want, got, false);
  if (reason === undefined) return undefined;
  for (const misread of misreads(want, got)) return misread;
  return { block: want, reason, differs: reason };
}
