import { defaultHandlers, type Handle, type Options, type State } from "mdast-util-to-markdown";
import type { Processor } from "unified";
import { unsupportedDirectiveReason } from "./block-schema.js";

function readsAsDirective(read: string): boolean {
  return unsupportedDirectiveReason(read, 0) !== undefined;
}

function blockParserRead(line: string): string {
  return line.replace(/^ {0,3}/, "");
}

export function paragraphLineReadsAsDirective(line: string, quoted: boolean): boolean {
  return readsAsDirective(quoted ? blockParserRead(line) : line.trimStart());
}

interface BlockParent {
  readonly type: string;
  readonly checked?: boolean | null;
  readonly children: readonly unknown[];
}

function opensWithCheckbox(paragraph: unknown, parent: BlockParent | undefined): boolean {
  return (
    parent?.type === "listItem" &&
    typeof parent.checked === "boolean" &&
    parent.children[0] === paragraph
  );
}

export function lastLineOf(
  written: string,
  paragraph: unknown,
  parent: BlockParent | undefined
): string {
  const line = written.slice(Math.max(written.lastIndexOf("\n"), written.lastIndexOf("\r")) + 1);
  return line === written && opensWithCheckbox(paragraph, parent) ? `[x] ${line}` : line;
}

function refusedParagraphLines(
  lines: readonly string[],
  state: State,
  paragraph: unknown,
  parent: BlockParent | undefined
): boolean[] {
  const quoted = state.stack.includes("blockquote");
  const underCheckbox = opensWithCheckbox(paragraph, parent);
  return lines.map(
    (line, index) =>
      !(index === 0 && underCheckbox) &&
      paragraphLineReadsAsDirective(line, index > 0 && quoted)
  );
}

function refusedHeadingLines(lines: readonly string[]): boolean[] {
  return lines.map((line) => readsAsDirective(blockParserRead(line)));
}

const LINE_OPENING_COLON = /(^|\n)([^\S\n]*):/g;

function escapeLineOpeningColons(written: string, before: string): string {
  const opensLine = before.endsWith("\n");
  return written.replace(LINE_OPENING_COLON, (match, lineEnd: string, space: string) =>
    lineEnd === "" && !opensLine ? match : `${lineEnd}${space}\\:`
  );
}

function escapingRefusedLines(
  handle: Handle,
  refused: (
    lines: readonly string[],
    state: State,
    node: unknown,
    parent: BlockParent | undefined
  ) => boolean[]
): Handle {
  return (node, parent, state, info) => {
    const written = handle(node, parent, state, info);
    if (!written.includes(":")) return written;
    const lines = written.split("\n");
    const refusals = refused(lines, state, node, parent);
    if (!refusals.includes(true)) return written;
    const text = state.handlers.text;
    state.handlers.text = (child, childParent, childState, childInfo) =>
      escapeLineOpeningColons(text(child, childParent, childState, childInfo), childInfo.before);
    let escaped: string[];
    try {
      escaped = handle(node, parent, state, info).split("\n");
    } finally {
      state.handlers.text = text;
    }
    return lines.map((line, index) => (refusals[index] ? escaped[index] : line)).join("\n");
  };
}

export const directiveLikeLineHandlers = {
  heading: escapingRefusedLines(defaultHandlers.heading, refusedHeadingLines),
  paragraph: escapingRefusedLines(defaultHandlers.paragraph, refusedParagraphLines),
};

const toMarkdownExtension: Options = { handlers: directiveLikeLineHandlers };

export function remarkEscapeDirectiveLikeLines(this: Processor): void {
  const data = this.data();
  if (!data.toMarkdownExtensions) data.toMarkdownExtensions = [];
  data.toMarkdownExtensions.push(toMarkdownExtension);
}
