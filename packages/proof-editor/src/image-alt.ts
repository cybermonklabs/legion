/**
 * Deployed clients compare a stored text with its round trip byte for byte, so an image's alt
 * keeps the spelling the server builds before the one engine wrote, `x<y>&z_1.png` unescaped,
 * wherever this reader reads it as it reads upstream's escaped spelling.
 *
 * An incomplete HTML tag in an alt can close after the image and consume its `](url)`, so alt
 * proposals must be checked in completed output. Each call of the wrapped compiler reads at most
 * three whole writings and compiles at most five, whatever the number of images; the plain-address
 * pass can call it three times in one write.
 */
import type { MarkdownNode } from "@milkdown/kit/transformer";
import { defaultHandlers, type Info, type State } from "mdast-util-to-markdown";
import type { Processor } from "unified";
import { fitsTheCap, PastTheCeiling, referenceTrial } from "./writing-ceiling.js";

type Image = Parameters<typeof defaultHandlers.image>[0];
type Parent = Parameters<typeof defaultHandlers.image>[1];
type ReadSyntax = (source: string) => Parameters<typeof defaultHandlers.root>[0];

interface Pass {
  readonly plain: ReadonlySet<object> | "all";
  readonly differing?: Set<object>;
}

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
  // A changed label can split or join its siblings. Match both ends before rejecting its
  // unmatched region; an independently matching image can stand after that region too.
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

export function imageAltWriter(readSyntax: ReadSyntax) {
  let pass: Pass | undefined;
  const narrowed = new WeakMap<State["unsafe"], State["unsafe"]>();
  const image = (node: Image, parent: Parent, state: State, info: Info): string => {
    const plain = pass !== undefined && (pass.plain === "all" || pass.plain.has(node));
    const differing = pass?.differing;
    if (!plain && differing === undefined) return defaultHandlers.image(node, parent, state, info);
    const safe = state.safe;
    const unsafe = state.unsafe;
    let kept = narrowed.get(unsafe);
    if (kept === undefined) {
      // Tilde escapes preserve stored alt spellings where readers disagree about unequal runs.
      kept = unsafe.filter(
        ({ character }) =>
          character === "]" || character === "\r" || character === "|" || character === "~"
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
      const outer = pass;
      const write = (next: Pass): string => {
        pass = next;
        return String(compile(tree, file));
      };
      const fitting = (next: Pass): string | undefined => {
        try {
          const writing = write(next);
          return fitsTheCap(writing) ? writing : undefined;
        } catch (error) {
          if (error instanceof PastTheCeiling) return undefined;
          throw error;
        }
      };
      const none = new Set<object>();
      try {
        let differing = new Set<object>();
        let escaped: string | undefined;
        let overflow: PastTheCeiling | undefined;
        try {
          escaped = write({ plain: none, differing });
        } catch (error) {
          if (!(error instanceof PastTheCeiling)) throw error;
          overflow = error;
        }
        if (escaped !== undefined && differing.size === 0) return escaped;
        let proposed: string | undefined;
        let reference = escaped;
        if (reference === undefined) {
          // The escaped writing stopped at the ceiling before every image was visited, so the
          // plain proposal collects which labels differ while it is written.
          differing = new Set();
          proposed = fitting({ plain: "all", differing });
          if (proposed === undefined || differing.size === 0) throw overflow;
          const units = proposed.length;
          try {
            reference = referenceTrial(units, () => write({ plain: none }));
          } catch (error) {
            if (!(error instanceof PastTheCeiling)) throw error;
            throw overflow;
          }
        }
        const held = imagesOf(tree as MarkdownNode);
        const read = readSyntax(reference) as MarkdownNode;
        const readImages = imagesOf(read);
        if (readImages.length !== held.length) return escaped ?? write({ plain: none });
        const compiledBeforeReference = proposed !== undefined;
        proposed ??= fitting({ plain: differing });
        const proposedRead =
          proposed === undefined ? undefined : (readSyntax(proposed) as MarkdownNode);
        if (proposedRead !== undefined && sameReading(read, proposedRead)) {
          return compiledBeforeReference ? write({ plain: differing }) : (proposed as string);
        }
        const plain = new Set(differing);
        const written = new Map(readImages.map((node, index) => [node, held[index] as object]));
        if (proposedRead === undefined) plain.clear();
        else withoutChangedImages(read, proposedRead, written, plain);
        if (plain.size > 0 && plain.size < differing.size) {
          const mixed = fitting({ plain });
          if (mixed !== undefined && sameReading(readSyntax(mixed), read)) return mixed;
        }
        // The host's block spans belong to the last compilation, including after a rejected trial.
        return write({ plain: none });
      } finally {
        pass = outer;
      }
    };
  }
  return { handlers: { image }, remarkImageAlts };
}
