/**
 * Deployed clients compare a stored text with the server's round trip byte for byte, so a server
 * write spells an image's alt label as the server did before the one engine wrote, `x<y>&z_1.png`
 * unescaped, wherever that label reads back, under this engine, as the escaped one does. A browser
 * write escapes every label as upstream's image handler does.
 *
 * An incomplete HTML tag in an alt can close after the image and consume its `](url)`, so a label
 * is chosen by reading its completed textblock: the escaped writing and the plain one are read
 * back, and each textblock's plain labels stand where it reads as it does escaped. Where the
 * escaped writing of the document passed the write's ceiling, or the plain one reads as other
 * textblocks or changes a textblock that holds no such label, the textblocks are written alone
 * instead (`standaloneTrial`), as paragraphs of one root. Every chosen writing is read once more,
 * and each textblock must read as it does escaped.
 */
import type { MarkdownNode } from "@milkdown/kit/transformer";
import { defaultHandlers, type Info, type State } from "mdast-util-to-markdown";
import type { Processor } from "unified";
import type { WriterCaller } from "./autolink-address.js";
import { textblocksOf } from "./without-empty-texts.js";
import { fitsTheCap, PastTheCeiling, standaloneTrial } from "./writing-ceiling.js";

type Image = Parameters<typeof defaultHandlers.image>[0];
type Parent = Parameters<typeof defaultHandlers.image>[1];
type ReadSyntax = (source: string) => Parameters<typeof defaultHandlers.root>[0];

interface Pass {
  readonly plain: ReadonlySet<object>;
  readonly differing?: Set<object>;
}

const NONE: ReadonlySet<object> = new Set();

/** Positions and syntax facts describe the spelling, not its reading. Undefined properties are
 *  absent in the syntax tree's JSON; compare in place rather than allocating that JSON. */
function sameReading(left: unknown, right: unknown, own = false): boolean {
  if (left === right) return true;
  if (left === null || right === null || typeof left !== "object" || typeof right !== "object") {
    return false;
  }
  if (Array.isArray(left)) {
    if (!Array.isArray(right) || left.length !== right.length) return false;
    for (let index = 0; index < left.length; index++) {
      if (!sameReading(left[index], right[index])) return false;
    }
    return true;
  }
  if (Array.isArray(right)) return false;
  const one = left as Record<string, unknown>;
  const other = right as Record<string, unknown>;
  let count = 0;
  for (const key in one) {
    if (
      key === "position" ||
      key === "data" ||
      (own && key === "children") ||
      one[key] === undefined
    )
      continue;
    if (!sameReading(one[key], other[key])) return false;
    count++;
  }
  for (const key in other) {
    if (
      key === "position" ||
      key === "data" ||
      (own && key === "children") ||
      other[key] === undefined
    )
      continue;
    count--;
  }
  return count === 0;
}

function imagesOf(node: MarkdownNode, found: MarkdownNode[] = []): MarkdownNode[] {
  if (node.type === "image") found.push(node);
  for (const child of node.children ?? []) imagesOf(child, found);
  return found;
}

/** Takes out of `plain` each image whose label changed the reading of `escaped` into `proposed`.
 *  A changed label can split or join its siblings, so both ends are matched before the unmatched
 *  region between them is rejected: an independently matching image can stand after it. */
function withoutChangedImages(
  escaped: MarkdownNode,
  proposed: MarkdownNode,
  written: ReadonlyMap<MarkdownNode, object>,
  plain: Set<object>
): void {
  const drop = (node: MarkdownNode): void => {
    for (const image of imagesOf(node)) plain.delete(written.get(image) as object);
  };
  if (!sameReading(escaped, proposed, true)) {
    drop(escaped);
    return;
  }
  const children = escaped.children ?? [];
  const others = proposed.children ?? [];
  const keep = (index: number, other: number): void =>
    withoutChangedImages(
      children[index] as MarkdownNode,
      others[other] as MarkdownNode,
      written,
      plain
    );
  if (children.length === others.length) {
    for (let index = 0; index < children.length; index++) keep(index, index);
    return;
  }
  const alike = (index: number, other: number): boolean =>
    sameReading(children[index], others[other], true);
  let start = 0;
  while (start < Math.min(children.length, others.length) && alike(start, start)) {
    keep(start, start);
    start++;
  }
  let end = 0;
  while (
    start + end < Math.min(children.length, others.length) &&
    alike(children.length - 1 - end, others.length - 1 - end)
  ) {
    keep(children.length - 1 - end, others.length - 1 - end);
    end++;
  }
  for (let index = start; index < children.length - end; index++)
    drop(children[index] as MarkdownNode);
}

/** One writing and the textblocks it reads as, one for each textblock it was written from. */
interface Reading {
  readonly writing: string;
  readonly blocks: readonly MarkdownNode[];
}

/** Whether each textblock of `writing` reads as `reference` reads it. */
function readsAs(reference: readonly MarkdownNode[], writing: Reading | undefined): boolean {
  return (
    writing !== undefined &&
    reference.every((block, index) => sameReading(block.children, writing.blocks[index]?.children))
  );
}

/**
 * The images of `differing` in `blocks` that keep a plain label: those in a textblock whose plain
 * writing reads as `reference` reads it, and, in a textblock that does not, those that the
 * changed region of its reading leaves alone, where the writing with them all then reads as
 * `reference`. `write` writes the textblocks with the given labels plain; undefined where it
 * reads as other textblocks. Undefined where no label can be blamed: the plain writing reads as
 * other textblocks, or changes a textblock that holds no such image.
 */
function chosenLabels(
  blocks: readonly MarkdownNode[],
  reference: readonly MarkdownNode[],
  differing: ReadonlySet<object>,
  write: (plain: ReadonlySet<object>) => Reading | undefined
): { readonly plain: ReadonlySet<object>; readonly writing?: Reading } | undefined {
  const proposed = write(differing);
  if (proposed === undefined) return undefined;
  const plain = new Set<object>();
  let partial = false;
  for (const [index, block] of blocks.entries()) {
    const all = imagesOf(block);
    const images = all.filter((node) => differing.has(node));
    const want = reference[index] as MarkdownNode;
    const got = proposed.blocks[index] as MarkdownNode;
    if (sameReading(want.children, got.children)) {
      for (const node of images) plain.add(node);
      continue;
    }
    if (images.length === 0) return undefined;
    partial = true;
    const read = imagesOf(want);
    if (read.length !== all.length) continue;
    const kept = new Set<object>(images);
    withoutChangedImages(
      want,
      got,
      new Map(read.map((node, at) => [node, all[at] as object])),
      kept
    );
    for (const node of kept) plain.add(node);
  }
  if (!partial) return { plain, writing: proposed };
  if (plain.size === 0) return { plain };
  const mixed = write(plain);
  return mixed !== undefined && readsAs(reference, mixed)
    ? { plain, writing: mixed }
    : { plain: NONE };
}

/**
 * The image handler and the compiler wrapper that choose each image's label, for the writer whose
 * caller `caller` answers. A server write compiles the document at most four times and reads it
 * at most three times, whatever the number of images. Where its escaped writing passed the
 * write's ceiling, or no label can be blamed for a changed reading, it also writes the textblocks
 * alone, twice or three times, each writing held to the trial's bound (`writingCeiling`), and
 * reads each; where even those cannot tell the textblocks apart, every label stays escaped. The
 * plain-address pass, which wraps this writer, can call it three times in one write.
 */
export function imageAltWriter(readSyntax: ReadSyntax, caller: () => WriterCaller) {
  let pass: Pass | undefined;
  const narrowed = new WeakMap<State["unsafe"], State["unsafe"]>();
  const image = (node: Image, parent: Parent, state: State, info: Info): string => {
    const plain = pass?.plain.has(node) === true;
    const differing = pass?.differing;
    if (!plain && differing === undefined) return defaultHandlers.image(node, parent, state, info);
    const safe = state.safe;
    const unsafe = state.unsafe;
    let kept = narrowed.get(unsafe);
    if (kept === undefined) {
      // The server's earlier writer escaped these in a label, and a tilde escape keeps alt
      // spellings stored where readers disagree about unequal runs.
      kept = unsafe.filter(
        ({ character }) =>
          character === "]" ||
          character === "\r" ||
          character === "\n" ||
          character === "|" ||
          character === "~"
      );
      narrowed.set(unsafe, kept);
    }
    const patterns = kept;
    state.safe = (value, config) => {
      if (state.stack.at(-1) !== "label") return safe.call(state, value, config);
      const escaped = differing === undefined ? undefined : safe.call(state, value, config);
      state.unsafe = patterns;
      let proposed: string;
      try {
        proposed = safe.call(state, value, config);
      } finally {
        state.unsafe = unsafe;
      }
      if (escaped !== undefined && proposed !== escaped) differing?.add(node);
      return plain || escaped === undefined ? proposed : escaped;
    };
    try {
      return defaultHandlers.image(node, parent, state, info);
    } finally {
      state.safe = safe;
    }
  };
  image.peek = defaultHandlers.image.peek;

  function remarkImageAlts(this: Processor): void {
    const compile = this.compiler;
    if (compile === undefined) {
      throw new Error("remarkImageAlts wraps the compiler remark-stringify sets");
    }
    this.compiler = (tree, file) => {
      if (caller() !== "server") return compile(tree, file);
      const outer = pass;
      const write = (node: unknown, next: Pass): string => {
        pass = next;
        return String(compile(node as never, file));
      };
      const readBlocks = (writing: string): MarkdownNode[] =>
        textblocksOf(readSyntax(writing) as MarkdownNode);
      try {
        const differing = new Set<object>();
        let escaped: string | undefined;
        let overflow: PastTheCeiling | undefined;
        try {
          escaped = write(tree, { plain: NONE, differing });
        } catch (error) {
          if (!(error instanceof PastTheCeiling)) throw error;
          overflow = error;
        }
        if (escaped !== undefined && differing.size === 0) return escaped;
        const held = textblocksOf(tree as MarkdownNode);
        const whole = (plain: ReadonlySet<object>): Reading | undefined => {
          let writing: string;
          try {
            writing = write(tree, { plain });
          } catch (error) {
            if (error instanceof PastTheCeiling) return undefined;
            throw error;
          }
          if (!fitsTheCap(writing)) return undefined;
          const blocks = readBlocks(writing);
          return blocks.length === held.length ? { writing, blocks } : undefined;
        };
        let guard: readonly MarkdownNode[] | undefined;
        if (escaped !== undefined) {
          guard = readBlocks(escaped);
          if (guard.length !== held.length) return escaped;
          const chosen = chosenLabels(held, guard, differing, whole);
          if (chosen?.writing !== undefined) return chosen.writing.writing;
          // The host's block spans belong to the last compilation.
          if (chosen !== undefined) return write(tree, { plain: NONE });
        }
        // Where the escaped writing did not fit, it did not visit every image, and the textblocks
        // written alone are each one's escaped reading for the check of the chosen writing.
        const blocks =
          escaped === undefined
            ? held
            : held.filter((block) => imagesOf(block).some((node) => differing.has(node)));
        const alone = (next: Pass): Reading | undefined => {
          const writing = standaloneTrial(() =>
            write(
              { type: "root", children: blocks.map((block) => ({ ...block, type: "paragraph" })) },
              next
            )
          );
          const read = readBlocks(writing);
          return read.length === blocks.length ? { writing, blocks: read } : undefined;
        };
        const differs = new Set<object>();
        const reference = alone({ plain: NONE, differing: differs });
        const chosen =
          reference === undefined
            ? undefined
            : chosenLabels(blocks, reference.blocks, differs, (plain) => alone({ plain }));
        if (chosen !== undefined && chosen.plain.size > 0) {
          const writing = whole(chosen.plain);
          if (writing !== undefined && readsAs(guard ?? reference?.blocks ?? [], writing)) {
            return writing.writing;
          }
        }
        if (overflow !== undefined) throw overflow;
        return write(tree, { plain: NONE });
      } finally {
        pass = outer;
      }
    };
  }
  return { handlers: { image }, remarkImageAlts };
}
