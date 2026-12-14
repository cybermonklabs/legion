/**
 * Deployed clients compare a stored text with the server's round trip byte for byte, so a server
 * write spells an image's alt label as the server did before the one engine wrote, `x<y>&z_1.png`
 * unescaped, wherever that label reads back, under this engine, as the escaped one does. A browser
 * write escapes every label as upstream's image handler does.
 *
 * Such a label keeps the escapes of `[`, `]`, `:`, a table cell's `|` and `~`. An alt that holds a
 * line ending keeps every escape, so a label can start no block, close no bracket it did not open
 * and reach no reference definition: it can change the reading of its own textblock alone. An
 * incomplete HTML tag in an alt can still close after the image and consume its `](url)`, so each
 * textblock holding a label that differs is written alone (`standaloneTrial`), as paragraphs of
 * one root, with its labels escaped and plain, and both writings are read back. Its plain labels
 * stand where it reads as it does escaped; the document is then compiled once, with them.
 */
import type { MarkdownNode } from "@milkdown/kit/transformer";
import { defaultHandlers, type Info, type State } from "mdast-util-to-markdown";
import type { Processor } from "unified";
import type { WriterCaller } from "./autolink-address.js";
import { textblocksOf } from "./without-empty-texts.js";
import { standaloneTrial } from "./writing-ceiling.js";

type Image = Parameters<typeof defaultHandlers.image>[0];
type Parent = Parameters<typeof defaultHandlers.image>[1];
type ReadSyntax = (source: string) => Parameters<typeof defaultHandlers.root>[0];

interface Pass {
  /** The images whose label is written escaped. */
  readonly escape: ReadonlySet<object> | "all";
  /** Collects the images whose plain label differs from the escaped one. */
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

/**
 * The image handler and the compiler wrapper that choose each image's label, for the writer whose
 * caller `caller` answers. A server write compiles the document once. Before that it writes its
 * textblocks that hold an image alone, once, and reads nothing where no label differs; where one
 * does, it writes the textblocks holding such labels alone once more and reads both writings, and
 * once more where a changed reading leaves some of a textblock's labels plain. Each of these
 * writings is held to the trial's bound (`writingCeiling`). The plain-address pass, which wraps
 * this writer, can call it three times in one write.
 */
export function imageAltWriter(readSyntax: ReadSyntax, caller: () => WriterCaller) {
  let pass: Pass | undefined;
  const narrowed = new WeakMap<State["unsafe"], State["unsafe"]>();
  const image = (node: Image, parent: Parent, state: State, info: Info): string => {
    if (pass === undefined) return defaultHandlers.image(node, parent, state, info);
    const plain = pass.escape !== "all" && !pass.escape.has(node);
    const differing = pass.differing;
    if (!plain && differing === undefined) return defaultHandlers.image(node, parent, state, info);
    const safe = state.safe;
    const unsafe = state.unsafe;
    let kept = narrowed.get(unsafe);
    if (kept === undefined) {
      // Equal readings do not waive the image-label colon byte contract; tilde escapes preserve
      // spellings stored where readers disagree about unequal runs.
      kept = unsafe.filter(
        ({ character }) =>
          character === "[" ||
          character === "]" ||
          character === ":" ||
          character === "|" ||
          character === "~"
      );
      narrowed.set(unsafe, kept);
    }
    const patterns = kept;
    state.safe = (value, config) => {
      if (state.stack.at(-1) !== "label" || typeof value !== "string" || /[\r\n]/.test(value)) {
        return safe.call(state, value, config);
      }
      state.unsafe = patterns;
      let proposed: string;
      try {
        proposed = safe.call(state, value, config);
      } finally {
        state.unsafe = unsafe;
      }
      if (plain && differing === undefined) return proposed;
      const escaped = safe.call(state, value, config);
      if (proposed !== escaped) differing?.add(node);
      return plain ? proposed : escaped;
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
      const held = textblocksOf(tree as MarkdownNode).filter((block) => imagesOf(block).length > 0);
      if (held.length === 0) return compile(tree, file);
      const outer = pass;
      const write = (node: unknown, next: Pass): string => {
        pass = next;
        return String(compile(node as never, file));
      };
      /** `blocks` written alone, as paragraphs of one root, and read back: one textblock for each,
       *  or undefined where the reading holds another number. */
      const alone = (blocks: readonly MarkdownNode[], next: Pass): MarkdownNode[] | undefined => {
        const writing = standaloneTrial(() =>
          write(
            { type: "root", children: blocks.map((block) => ({ ...block, type: "paragraph" })) },
            next
          )
        );
        if (next.differing !== undefined && next.differing.size === 0) return undefined;
        const read = textblocksOf(readSyntax(writing) as MarkdownNode);
        return read.length === blocks.length ? read : undefined;
      };
      try {
        const differing = new Set<object>();
        const proposedAll = alone(held, { escape: NONE, differing });
        if (differing.size === 0) return write(tree, { escape: NONE });
        const escaped = new Set<object>();
        const blocks: MarkdownNode[] = [];
        const proposed: MarkdownNode[] = [];
        held.forEach((block, index) => {
          if (!imagesOf(block).some((node) => differing.has(node))) return;
          blocks.push(block);
          proposed.push(proposedAll?.[index] as MarkdownNode);
        });
        const reference = proposedAll === undefined ? undefined : alone(blocks, { escape: "all" });
        if (reference === undefined) return write(tree, { escape: differing });
        const partial: number[] = [];
        blocks.forEach((block, index) => {
          const want = reference[index] as MarkdownNode;
          const got = proposed[index] as MarkdownNode;
          if (sameReading(want.children, got.children)) return;
          const all = imagesOf(block);
          const labels = all.filter((node) => differing.has(node));
          const kept = new Set<object>(labels);
          const read = imagesOf(want);
          if (read.length === all.length) {
            withoutChangedImages(
              want,
              got,
              new Map(read.map((node, at) => [node, all[at] as object])),
              kept
            );
          } else {
            kept.clear();
          }
          for (const node of labels) if (!kept.has(node)) escaped.add(node);
          if (kept.size > 0) partial.push(index);
        });
        if (partial.length > 0) {
          const mixed = alone(
            partial.map((index) => blocks[index] as MarkdownNode),
            { escape: escaped }
          );
          partial.forEach((index, at) => {
            if (sameReading(reference[index]?.children, mixed?.[at]?.children)) return;
            for (const node of imagesOf(blocks[index] as MarkdownNode)) {
              if (differing.has(node)) escaped.add(node);
            }
          });
        }
        return write(tree, { escape: escaped });
      } finally {
        pass = outer;
      }
    };
  }
  return { handlers: { image }, remarkImageAlts };
}
