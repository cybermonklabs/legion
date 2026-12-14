/**
 * Writes the empty link, `[]()`, right after an html node of value `<?>` where its paragraph,
 * heading or table cell writes a `?>` after it, as the Go renderer writes it
 * (`separateInstructionAtoms` in packages/envoy/internal/dispatch/pmdoc/render_inline.go). Both
 * readers read `<?>` as one html node right before an empty link or where no `?>` follows it, and
 * as a processing instruction running to that `?>` otherwise (`instructionAtom` in pmdoc's
 * raw_html.go; the micromark-core-commonmark patch's html-text), so `<?>` and then the text `?>`
 * would read back as the one html node `<?>?>`.
 *
 * Whether a `?>` follows is read off the writing itself, since text, code, HTML and a link's or an
 * image's syntax can each write one. A textblock holding such a node is written once with a mark
 * right after each such node, a private-use character that no string of the textblock holds, so
 * the writing holds it nowhere else; each node a `?>` follows its mark in that writing gets the
 * empty link, and the textblock is written again with them. The pass runs where a phrasing
 * container is written (`state.containerPhrasing`), the one place that writes a table cell's
 * content as well as a paragraph's and a heading's.
 */

import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";

// mdast's node types as the handlers take them; this package does not depend on @types/mdast.
type Parent = NonNullable<Parameters<Handle>[1]>;
type Html = Parameters<typeof defaultHandlers.html>[0];
/** The writer's `html` handler. */
type HtmlHandle = (node: Html, parent: Parent | undefined, state: State, info: Info) => string;

/** The node both readers read as one html node right before an empty link or with no `?>` after it. */
const INSTRUCTION_ATOM = "<?>";
const EMPTY_LINK = "[]()";
const INSTRUCTION_CLOSER = "?>";

/** An mdast node as this module reads one. */
interface AtomNode {
  readonly type: string;
  readonly value?: unknown;
  readonly children?: readonly AtomNode[];
}

/** What one writing of a tree knows of its atoms. */
interface Writing {
  /** Each paragraph, heading and table cell of the tree holding an html node of value `<?>`. */
  readonly textblocks: ReadonlySet<unknown>;
  /** The atoms written with the empty link after them. */
  readonly separated: WeakSet<object>;
  /** While a textblock is written with its marks: the mark, and its atoms in writing order. */
  marking?: { readonly mark: string; readonly atoms: Set<object> };
}

const writings = new WeakMap<State, Writing>();

/** Each paragraph, heading and table cell of `root` that holds an html node of value `<?>`. */
function atomTextblocks(root: AtomNode): Set<unknown> {
  const found = new Set<unknown>();
  const holdsAtom = (node: AtomNode): boolean =>
    (node.type === "html" && node.value === INSTRUCTION_ATOM) ||
    (node.children ?? []).some(holdsAtom);
  const visit = (node: AtomNode): void => {
    if (node.type === "paragraph" || node.type === "heading" || node.type === "tableCell") {
      if (holdsAtom(node)) found.add(node);
      return;
    }
    for (const child of node.children ?? []) visit(child);
  };
  visit(root);
  return found;
}

/** A private-use character no string of `node` holds: the writer adds only syntax, escapes and
 *  character references, all ASCII, to the strings a tree holds. */
function unusedMark(node: unknown): string {
  const held = JSON.stringify(node);
  for (let point = 0xe000; point <= 0xf8ff; point++) {
    const mark = String.fromCharCode(point);
    if (!held.includes(mark)) return mark;
  }
  throw new Error("a textblock holds every private-use character");
}

/** Installs the writing of the atoms of `root` on `state`, before the tree is written; `forget`
 *  drops what the writer remembers of a textblock's first writing (each html node's writing). */
function install(root: AtomNode, state: State, forget: () => void): void {
  const installed = writings.has(state);
  writings.set(state, { textblocks: atomTextblocks(root), separated: new WeakSet() });
  if (installed) return;
  const write = state.containerPhrasing;
  state.containerPhrasing = (parent, info) => {
    const writing = writings.get(state);
    if (writing === undefined || writing.marking !== undefined || !writing.textblocks.has(parent))
      return write.call(state, parent, info);
    const marking = { mark: unusedMark(parent), atoms: new Set<object>() };
    writing.marking = marking;
    let marked: string;
    try {
      marked = write.call(state, parent, info);
    } finally {
      writing.marking = undefined;
      forget();
    }
    const lastCloser = marked.lastIndexOf(INSTRUCTION_CLOSER);
    let at = -1;
    for (const atom of marking.atoms) {
      at = marked.indexOf(marking.mark, at + 1);
      if (at === -1) break;
      if (at < lastCloser) writing.separated.add(atom);
    }
    return write.call(state, parent, info);
  };
}

/** `write`, the writer's `html` handler, writing the empty link after each atom a `?>` follows
 *  (`separated`), and the mark after each atom while its textblock's first writing runs. Its peek
 *  is the default's, the `<` every html node's writing opens with. */
function separating(write: HtmlHandle): HtmlHandle & { peek: typeof defaultHandlers.html.peek } {
  function handle(node: Html, parent: Parent | undefined, state: State, info: Info): string {
    const written = write(node, parent, state, info);
    if (node.value !== INSTRUCTION_ATOM) return written;
    const writing = writings.get(state);
    if (writing?.marking !== undefined) {
      writing.marking.atoms.add(node);
      return written + writing.marking.mark;
    }
    return writing?.separated.has(node) === true ? written + EMPTY_LINK : written;
  }
  handle.peek = defaultHandlers.html.peek;
  return handle;
}

/** The writing of the instruction atom: `install` from the writer's `root` handler, and the
 *  writer's `html` handler wrapped by `separating`. */
export const instructionAtoms = { install, separating };
