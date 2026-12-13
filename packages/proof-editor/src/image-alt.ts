/**
 * Deployed clients compare a stored text with its round trip byte for byte, so an image's alt
 * keeps the spelling the server builds before the one engine wrote, `x<y>&z_1.png` unescaped,
 * wherever this reader reads it as it reads upstream's escaped spelling.
 *
 * An incomplete HTML tag in an alt can close after the image and consume its `](url)`, so alt
 * proposals must be checked in completed output. All images share at most three whole-output
 * reads and four compilations, rather than recompiling and reading a parent for every image.
 */
import type { MarkdownNode } from "@milkdown/kit/transformer";
import { defaultHandlers, type Info, type State } from "mdast-util-to-markdown";
import type { Processor } from "unified";

type Image = Parameters<typeof defaultHandlers.image>[0];
type Parent = Parameters<typeof defaultHandlers.image>[1];
type ReadSyntax = (source: string) => Parameters<typeof defaultHandlers.root>[0];

interface Pass {
  readonly plain: ReadonlySet<object>;
  readonly differing?: Set<object>;
}

/** Positions and syntax facts describe the spelling, not its reading. */
function shape(node: unknown): string {
  return JSON.stringify(node, (key, value: unknown) =>
    key === "position" || key === "data" ? undefined : value
  );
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
  const children = escaped.children ?? [];
  const others = proposed.children ?? [];
  if (
    shape({ ...escaped, children: undefined }) !== shape({ ...proposed, children: undefined }) ||
    children.length !== others.length
  ) {
    for (const image of imagesOf(escaped)) plain.delete(written.get(image) as object);
    return;
  }
  for (const [index, child] of children.entries()) {
    withoutChangedImages(child, others[index] as MarkdownNode, written, plain);
  }
}

function plainImage(node: Image, parent: Parent, state: State, info: Info): string {
  const safe = state.safe;
  const unsafe = state.unsafe;
  // Tilde escapes also preserve stored alt spellings where readers disagree about unequal runs.
  const kept = unsafe.filter(
    ({ character }) =>
      character === "]" || character === "\r" || character === "|" || character === "~"
  );
  state.safe = (value, config) => {
    if (state.stack.at(-1) !== "label") return safe.call(state, value, config);
    state.unsafe = kept;
    try {
      return safe.call(state, value, config);
    } finally {
      state.unsafe = unsafe;
    }
  };
  try {
    return defaultHandlers.image(node, parent, state, info);
  } finally {
    state.safe = safe;
  }
}

export function imageAltWriter(readSyntax: ReadSyntax) {
  let pass: Pass | undefined;
  const image = (node: Image, parent: Parent, state: State, info: Info): string => {
    if (pass?.plain.has(node)) return plainImage(node, parent, state, info);
    const escaped = defaultHandlers.image(node, parent, state, info);
    if (pass?.differing !== undefined && plainImage(node, parent, state, info) !== escaped) {
      pass.differing.add(node);
    }
    return escaped;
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
      const none = new Set<object>();
      try {
        const differing = new Set<object>();
        const escaped = write({ plain: none, differing });
        if (differing.size === 0) return escaped;
        const held = imagesOf(tree as MarkdownNode);
        const read = readSyntax(escaped) as MarkdownNode;
        const readImages = imagesOf(read);
        if (readImages.length !== held.length) return escaped;
        const want = shape(read);
        const proposed = write({ plain: differing });
        const proposedRead = readSyntax(proposed) as MarkdownNode;
        if (shape(proposedRead) === want) return proposed;
        const plain = new Set(differing);
        const written = new Map(readImages.map((node, index) => [node, held[index] as object]));
        withoutChangedImages(read, proposedRead, written, plain);
        if (plain.size > 0 && plain.size < differing.size) {
          const mixed = write({ plain });
          if (shape(readSyntax(mixed)) === want) return mixed;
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
