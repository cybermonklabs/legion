/**
 * The handlers and joins both Proof Markdown writers give remark-stringify. `proofMark` and
 * `dispatchMark` write record marks; `hardBreakHandlers` keep breaks before HTML and omit final
 * breaks; `nonInterruptingSublistJoin` keeps a list item's blocks inside it and apart where needed.
 * Only strong and emphasis marks of spaces or tabs alone use the standard handlers, which encode
 * neighbouring characters where their delimiters would read as text. Other marks keep the writer's
 * existing handlers (Milkdown's in the live editor): their bytes must not change with the space
 * repair. The text handler uses remark's default for a text of U+0020 spaces or U+0009 tabs alone,
 * except for delimiter marks below.
 * Sharing these options keeps the live editor and headless engine from drifting.
 * A handler given here replaces the one a remark plugin installs for the same node type as an
 * extension of the writer, since remark-stringify's options win over its extensions: the delete
 * wrapper writes every delete through the handler remark-gfm installs
 * (`gfmStrikethroughToMarkdown`'s), and no other node type here is one an extension of either
 * writer installs a handler for, so the directive-like-line escape (./directive-like-lines.ts)
 * keeps its `heading` and `paragraph` handlers.
 *
 * This is also the text handler a later inline-writer repair reuses; it adds no second handler.
 * A mark of spaces or tabs alone must reach these handlers intact: the @milkdown/transformer patch
 * keeps its spaces and tabs inside the mark while the editor's tree becomes mdast, before remark
 * writes it.
 */
import { gfmStrikethroughToMarkdown } from "mdast-util-gfm-strikethrough";
import { defaultHandlers, type Handle, type Options } from "mdast-util-to-markdown";
import { unicodePunctuation, unicodeWhitespace } from "micromark-util-character";
import { proofMarkHandler } from "proof-sdk-upstream/src/formats/remark-proof-marks";
import { dispatchMarkHandler } from "./dispatch-marks.js";
import { nonInterruptingSublistJoin } from "./empty-list-paragraph.js";
import { hardBreakHandlers } from "./hard-break-before-html.js";

/** A text of U+0020 spaces or U+0009 tabs alone. */
const spacesOrTabs = /^[ \t]+$/;

/** remark's default encodes a space or a tab at a line's edge, so a text of them alone keeps the
 *  paragraph and a task's box. Inside delimiter marks every character needs a reference, `&#x20;`
 *  or `&#x9;` as remark's default spells one: the standard strong/emphasis handlers otherwise
 *  encode the character before whitespace, turning a preceding hard break's line ending into
 *  `&#xA;`, and the default delete handler encodes no edge spaces at all. Line feeds and every
 *  text that also holds other characters keep the writer's previous handling. */
function spaceTextHandler(previous: Handle): Handle {
  return (node, parent, state, info) => {
    if (!spacesOrTabs.test(node.value)) return previous(node, parent, state, info);
    if (parent?.type === "strong" || parent?.type === "emphasis" || parent?.type === "delete")
      return node.value.replaceAll(" ", "&#x20;").replaceAll("\t", "&#x9;");
    return defaultHandlers.text(node, parent, state, info);
  };
}

type PeekingHandle = Handle & { peek?: Handle };

interface InlineContent {
  readonly type: string;
  readonly value?: string;
  readonly children?: readonly InlineContent[];
}

/** A text of U+0020 spaces or U+0009 tabs alone, or delimiter marks containing only such texts.
 *  Nested marks count too, so a space under both bold and italic keeps both marks. */
function hasOnlySpaceText(node: InlineContent): boolean {
  if (node.type === "text") return spacesOrTabs.test(node.value ?? "");
  return (
    (node.type === "strong" || node.type === "emphasis" || node.type === "delete") &&
    (node.children?.length ?? 0) > 0 &&
    (node.children ?? []).every(hasOnlySpaceText)
  );
}

/** Use the standard attention handler only for content of spaces or tabs alone. Delegating the
 *  peek too keeps every other mark's escaping and side effects identical to its writer's previous
 *  handler. */
function spaceMarkHandler(
  standard: PeekingHandle,
  previous: PeekingHandle = standard
): PeekingHandle {
  const handle: PeekingHandle = (node, parent, state, info) =>
    (hasOnlySpaceText(node) ? standard : previous)(node, parent, state, info);
  handle.peek = (node, parent, state, info) => {
    const selected = hasOnlySpaceText(node) ? standard : previous;
    return (selected.peek ?? selected)(node, parent, state, info);
  };
  return handle;
}

// The extension always supplies this handler; its return type makes every handler optional.
const defaultDelete = gfmStrikethroughToMarkdown().handlers?.delete as PeekingHandle;

/** A non-whitespace, non-punctuation neighbour must be encoded beside a delimiter whose content
 *  starts with `&`. Whitespace, especially a hard break's line ending, must stay unchanged. */
function needsAttentionEncoding(character: string): boolean {
  const code = character.charCodeAt(0);
  return character !== "" && !unicodeWhitespace(code) && !unicodePunctuation(code);
}

/** GFM's delete handler does not encode delimiter neighbours. Only for content of spaces or tabs
 *  alone, ask containerPhrasing to encode neighbouring letters as the standard strong/emphasis
 *  handlers do; otherwise `Zed~~&#x20;~~More` reads as plain text. Every other delete keeps its
 *  default bytes. */
const spaceDeleteHandler: PeekingHandle = (node, parent, state, info) => {
  const written = defaultDelete(node, parent, state, info);
  if (hasOnlySpaceText(node)) {
    state.attentionEncodeSurroundingInfo = {
      before: needsAttentionEncoding(info.before.slice(-1)),
      after: needsAttentionEncoding(info.after.slice(0, 1)),
    };
  }
  return written;
};
spaceDeleteHandler.peek = defaultDelete.peek;

export function markdownWriterOptions(previous: Options = {}) {
  return {
    ...previous,
    handlers: {
      ...previous.handlers,
      proofMark: proofMarkHandler,
      dispatchMark: dispatchMarkHandler,
      ...hardBreakHandlers,
      strong: spaceMarkHandler(defaultHandlers.strong, previous.handlers?.strong),
      emphasis: spaceMarkHandler(defaultHandlers.emphasis, previous.handlers?.emphasis),
      delete: spaceDeleteHandler,
      text: spaceTextHandler(previous.handlers?.text ?? defaultHandlers.text),
    },
    join: [...(previous.join ?? []), nonInterruptingSublistJoin],
  };
}
