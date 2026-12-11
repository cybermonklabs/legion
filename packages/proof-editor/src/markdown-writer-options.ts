/**
 * The handlers and joins both Proof Markdown writers give remark-stringify. `proofMark` and
 * `dispatchMark` write record marks; `hardBreakHandlers` keep breaks before HTML and omit final
 * breaks; `nonInterruptingSublistJoin` keeps a list item's blocks inside it and apart where needed.
 * Strong, emphasis and delete marks containing only spaces or tabs write character references,
 * with neighbouring characters encoded where needed and underscores beside another asterisk mark.
 * Other content keeps its previous handlers (Milkdown's in the live editor). The transformer
 * keeps spaces inside every space-only mark, including links and record marks, rather than moving
 * them outside it. Sharing these options keeps both writers from drifting.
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

/** Encode a whole astral neighbour before containerPhrasing can encode one UTF-16 unit of it.
 *  Its peek sees the reference too, so attention handlers see punctuation on both sides. */
function spaceTextHandler(previous: Handle): Handle {
  return (node, parent, state, info) => {
    const first = node.value.codePointAt(0) ?? 0;
    const last = node.value.codePointAt(node.value.length - 2) ?? 0;
    const index = first > 0xffff || last > 0xffff ? (parent?.children.indexOf(node) ?? -1) : -1;
    const before = index > 0 && isSpaceOnlyMark(parent?.children[index - 1]);
    const after = index >= 0 && isSpaceOnlyMark(parent?.children[index + 1]);
    const encodeFirst = before && first > 0xffff;
    const encodeLast = after && last > 0xffff;
    if (encodeFirst || encodeLast) {
      const start = encodeFirst ? 2 : 0;
      const end = encodeLast ? node.value.length - 2 : node.value.length;
      const head = encodeFirst ? `&#x${first.toString(16).toUpperCase()};` : "";
      const tail = encodeLast && end >= start ? `&#x${last.toString(16).toUpperCase()};` : "";
      const middle =
        end > start
          ? previous({ ...node, value: node.value.slice(start, end) }, parent, state, {
              ...info,
              before: head ? ";" : info.before,
              after: tail ? "&" : info.after,
            })
          : "";
      return head + middle + tail;
    }
    if (!spacesOrTabs.test(node.value)) return previous(node, parent, state, info);
    if (parent && hasOnlySpaceText(parent))
      return node.value.replaceAll(" ", "&#x20;").replaceAll("\t", "&#x9;");
    if (parent?.type === "strong" || parent?.type === "emphasis" || parent?.type === "delete")
      return previous(node, parent, state, info);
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
function hasOnlySpaceText(node: InlineContent | undefined): boolean {
  if (!node) return false;
  if (node.type === "text") return spacesOrTabs.test(node.value ?? "");
  return (
    (node.type === "strong" || node.type === "emphasis" || node.type === "delete") &&
    (node.children?.length ?? 0) > 0 &&
    (node.children ?? []).every(hasOnlySpaceText)
  );
}

/** The delimiter mark itself, rather than an unmarked whitespace text beside another text. */
function isSpaceOnlyMark(node: InlineContent | undefined): boolean {
  return node?.type !== "text" && hasOnlySpaceText(node);
}

/** A space-only attention mark uses underscores beside another mark's asterisk run, so the runs
 *  cannot merge. Only siblings count: nested bold and italic may share one attention run. */
function spaceMarkHandler(
  standard: PeekingHandle,
  previous: PeekingHandle = standard
): PeekingHandle {
  const marker: Handle = (node, parent, state) => {
    const index = parent?.children.indexOf(node) ?? -1;
    const besideAsterisks = (sibling: InlineContent | undefined) =>
      sibling !== undefined &&
      (sibling.type === "strong" || sibling.type === "emphasis") &&
      ((sibling as InlineContent & { marker?: string }).marker ??
        state.options[sibling.type] ??
        "*") === "*";
    return index >= 0 &&
      (besideAsterisks(parent?.children[index - 1]) || besideAsterisks(parent?.children[index + 1]))
      ? "_"
      : state.options[node.type === "strong" ? "strong" : "emphasis"] || "*";
  };
  const handle: PeekingHandle = (node, parent, state, info) => {
    if (!hasOnlySpaceText(node)) return previous(node, parent, state, info);
    const key = node.type === "strong" ? "strong" : "emphasis";
    const saved = state.options[key];
    state.options[key] = marker(node, parent, state, info) as "*" | "_";
    try {
      return standard(node, parent, state, info);
    } finally {
      state.options[key] = saved;
    }
  };
  handle.peek = (node, parent, state, info) =>
    hasOnlySpaceText(node)
      ? marker(node, parent, state, info)
      : (previous.peek ?? previous)(node, parent, state, info);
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

/** Milkdown can leave an empty text immediately before a space-only mark when it moves an outer
 *  mark's edge space. containerPhrasing must see the real preceding character, not encode NaN. */
function removeEmptyTextsBeforeSpaceMarks(node: Parameters<Handle>[0]): void {
  if (!("children" in node) || node.children === undefined) return;
  for (let index = node.children.length - 2; index >= 0; index--) {
    const child = node.children[index];
    if (child.type === "text" && child.value === "" && isSpaceOnlyMark(node.children[index + 1]))
      node.children.splice(index, 1);
  }
  for (const child of node.children) removeEmptyTextsBeforeSpaceMarks(child);
}

export function markdownWriterOptions(previous: Options = {}) {
  return {
    ...previous,
    handlers: {
      ...previous.handlers,
      proofMark: proofMarkHandler,
      dispatchMark: dispatchMarkHandler,
      ...hardBreakHandlers,
      root: ((node, parent, state, info) => {
        removeEmptyTextsBeforeSpaceMarks(node);
        return hardBreakHandlers.root(node, parent, state, info);
      }) satisfies Handle,
      strong: spaceMarkHandler(defaultHandlers.strong, previous.handlers?.strong),
      emphasis: spaceMarkHandler(defaultHandlers.emphasis, previous.handlers?.emphasis),
      delete: spaceDeleteHandler,
      text: spaceTextHandler(previous.handlers?.text ?? defaultHandlers.text),
    },
    join: [...(previous.join ?? []), nonInterruptingSublistJoin],
  };
}
