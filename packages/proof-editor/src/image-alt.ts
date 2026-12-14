/**
 * Deployed clients compare a stored text with the server's round trip byte for byte, so a server
 * write spells an image's alt label as the server did before the one engine wrote, `x<y>&z_1.png`
 * unescaped, wherever that label reads back, under this engine, as the escaped one does. A browser
 * write escapes every label as upstream's image handler does.
 *
 * An incomplete HTML tag in an alt can close after the image and consume its `](url)`, so a label
 * is chosen in its completed textblock: the textblock is written alone (`standaloneTrial`), with
 * its labels plain and with them escaped, and both writings are read back. The chosen writing of
 * the whole document is then read once, and each such textblock must read there as its escaped
 * writing read alone; otherwise every label stays escaped.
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

/**
 * The image handler and the compiler wrapper that choose each image's label, for the writer whose
 * caller `caller` answers. A write gives each textblock that holds an image whose plain label
 * differs at most three standalone writings and reads, and the whole document at most three
 * compilations and one read, whatever the number of images; the plain-address pass, which wraps
 * this writer, can call it three times in one write.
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
      /** The one textblock `writing`, a textblock written alone, reads as. */
      const readAlone = (writing: string): MarkdownNode | undefined => {
        const [block, ...rest] = textblocksOf(readSyntax(writing) as MarkdownNode);
        return rest.length === 0 ? block : undefined;
      };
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
        const chosen = new Set<object>();
        const readings = new Map<number, MarkdownNode>();
        held.forEach((block, index) => {
          const images = imagesOf(block);
          // Where the whole escaped writing stopped at the ceiling, it did not visit every image.
          if (images.length === 0) return;
          if (escaped !== undefined && !images.some((node) => differing.has(node))) return;
          const alone = (next: Pass): string =>
            standaloneTrial(() =>
              write({ type: "root", children: [{ ...block, type: "paragraph" }] }, next)
            );
          const differs = new Set<object>();
          const reading = readAlone(alone({ plain: NONE, differing: differs }));
          if (reading === undefined || differs.size === 0) return;
          const proposed = readAlone(alone({ plain: differs }));
          if (proposed === undefined) return;
          const plain = new Set(differs);
          if (!sameReading(reading, proposed)) {
            const read = imagesOf(reading);
            if (read.length !== images.length) return;
            const written = new Map(read.map((node, at) => [node, images[at] as object]));
            withoutChangedImages(reading, proposed, written, plain);
            if (plain.size === 0) return;
            const mixed = readAlone(alone({ plain }));
            if (mixed === undefined || !sameReading(reading, mixed)) return;
          }
          for (const node of plain) chosen.add(node);
          readings.set(index, reading);
        });
        if (chosen.size > 0) {
          let writing: string | undefined;
          try {
            writing = write(tree, { plain: chosen });
          } catch (error) {
            if (!(error instanceof PastTheCeiling)) throw error;
          }
          if (writing !== undefined && fitsTheCap(writing)) {
            const read = textblocksOf(readSyntax(writing) as MarkdownNode);
            if (
              read.length === held.length &&
              [...readings].every(([index, reading]) =>
                sameReading(read[index]?.children, reading.children)
              )
            ) {
              return writing;
            }
          }
        }
        if (overflow !== undefined) throw overflow;
        // The host's block spans belong to the last compilation, so the escaped writing is
        // compiled again after any trial.
        return write(tree, { plain: NONE });
      } finally {
        pass = outer;
      }
    };
  }
  return { handlers: { image }, remarkImageAlts };
}
