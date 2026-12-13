/**
 * The handlers and joins both Proof Markdown writers give remark-stringify. `proofMark` and
 * `dispatchMark` write record marks; `hardBreakHandlers` keep breaks before HTML and omit final
 * breaks; `autolinkHandlers` write an autolink's address without escapes;
 * `codeInDefinitionHandlers` keep definition indentation out of whitespace-only code text;
 * `nonInterruptingSublistJoin` keeps a list item's blocks inside it and apart where needed.
 * Strong, emphasis and delete marks containing only spaces or tabs write character references,
 * with neighbouring characters encoded where needed. Around such a strong or emphasis mark, the
 * strong and emphasis siblings are regrouped and their delimiters chosen so that no two delimiter
 * runs merge (`attentionDelimiters`), including touching siblings around a nested space-only mark
 * and the strong and emphasis marks nested in a region's marks: touching marks of one type may
 * become one mark, and a word mark there may take a different delimiter. A word mark whose
 * delimiter cannot open or close where it stands takes the standard handler's flanking encoding;
 * other word marks keep their previous handlers (Milkdown's in the live editor). The transformer
 * keeps spaces inside every space-only mark, including links and record marks, rather than moving
 * them outside it. Sharing these options keeps both writers from drifting.
 * A handler given here replaces the one a remark plugin installs for the same node type as an
 * extension of the writer, since remark-stringify's options win over its extensions: the delete
 * and footnote definition wrappers call remark-gfm's own handlers. No other node type here is one
 * an extension of either writer installs a handler for, so the directive-like-line escape
 * (./directive-like-lines.ts) keeps its `heading` and `paragraph` handlers.
 *
 * A mark of spaces or tabs alone must reach these handlers intact: the @milkdown/transformer patch
 * keeps its spaces and tabs inside the mark while the editor's tree becomes mdast, before remark
 * writes it.
 */
import { gfmStrikethroughToMarkdown } from "mdast-util-gfm-strikethrough";
import {
  defaultHandlers,
  type Handle,
  type Info,
  type Options,
  type State,
} from "mdast-util-to-markdown";
import { unicodePunctuation, unicodeWhitespace } from "micromark-util-character";
import { autolinkHandlers } from "./autolink-address.js";
import { codeInDefinitionHandlers } from "./code-in-definition.js";
import { dispatchMarkHandler } from "./dispatch-marks.js";
import { nonInterruptingSublistJoin } from "./empty-list-paragraph.js";
import { hardBreakHandlers, indexIn } from "./hard-break-before-html.js";
import { proofMarkHandler } from "./proof-mark-writer.js";

const spacesOrTabs = /^[ \t]+$/;

/** The marks written with delimiter runs: strong, emphasis and delete. */
const delimiterMarkTypes: Record<string, true> = { strong: true, emphasis: true, delete: true };

/** Encode a whole astral neighbour before containerPhrasing can encode one UTF-16 unit of it, and
 *  a whole astral first or last character of an encoded word mark before the mark's standard
 *  handler can: that handler encodes the characters beside the mark's delimiter runs, inside it
 *  as well as outside. Its peek sees the reference too, so attention handlers see punctuation on
 *  both sides. */
function spaceTextHandler(
  previous: Handle,
  encodesNeighbours: (node: InlineContent | undefined, state: State) => boolean
): Handle {
  return (node, parent, state, info) => {
    const first = node.value.codePointAt(0) ?? 0;
    const last = node.value.codePointAt(node.value.length - 2) ?? 0;
    const index = first > 0xffff || last > 0xffff ? (parent?.children.indexOf(node) ?? -1) : -1;
    // A first or last child stands beside its parent's own delimiter run.
    const before =
      index >= 0 && encodesNeighbours(index > 0 ? parent?.children[index - 1] : parent, state);
    const after = index >= 0 && encodesNeighbours(parent?.children[index + 1] ?? parent, state);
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
    if (parent && delimiterMarkTypes[parent.type] === true)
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
    delimiterMarkTypes[node.type] === true &&
    (node.children?.length ?? 0) > 0 &&
    (node.children ?? []).every(hasOnlySpaceText)
  );
}

/** The delimiter mark itself, rather than an unmarked whitespace text beside another text. */
function isSpaceOnlyMark(node: InlineContent | undefined): boolean {
  return node?.type !== "text" && hasOnlySpaceText(node);
}

type Delimiter = "*" | "_";

/** A node of the tree remark writes, as the delimiter pass reads and regroups its children. */
interface PhrasingNode {
  type: string;
  value?: string;
  children?: PhrasingNode[];
}

/** Strong and emphasis: a delimiter run of either merges with a neighbour's of one character. */
const attentionTypes: Record<string, true> = { strong: true, emphasis: true };

/** A region also needs delimiter selection when one of its word marks holds the space-only mark:
 *  stored markers can split a continuous outer mark into siblings that the default handler writes
 *  with one delimiter. */
function holdsSpaceOnlyAttention(node: PhrasingNode): boolean {
  return (
    (attentionTypes[node.type] === true && hasOnlySpaceText(node)) ||
    node.children?.some(holdsSpaceOnlyAttention) === true
  );
}

/** An empty text writes nothing, so it separates no two delimiter runs. */
function isEmptyText(node: PhrasingNode): boolean {
  return node.type === "text" && node.value === "";
}

/** The written edge facing a delimiter: non-text nodes supply markup; a break supplies whitespace.
 *  Empty texts supply no character, so look past them as the region pass does. */
function attentionEdge(nodes: readonly PhrasingNode[], index: number, direction: -1 | 1): string {
  while (nodes[index] !== undefined && isEmptyText(nodes[index])) index += direction;
  const node = nodes[index];
  if (node?.type === "text" || node?.type === "html") {
    const value = node.value ?? "";
    return direction === 1
      ? value.slice(0, (value.codePointAt(0) ?? 0) > 0xffff ? 2 : 1)
      : value.slice((value.codePointAt(value.length - 2) ?? 0) > 0xffff ? -2 : -1);
  }
  return node?.type === "break" ? "\n" : "*";
}

/** CommonMark's opening and closing conditions are mirrors: the inner character cannot be
 *  whitespace; beside an outer letter it must be a letter too, and the delimiter must be `*`.
 *  `_` cannot open or close between letters. All non-whitespace, non-punctuation characters
 *  count as letters here, as they do in the standard handlers' flanking encoding. The readers can
 *  disagree on an astral character: punctuation in Go, a letter in the browser. Neither delimiter
 *  fits between one and a letter in both readers. */
function attentionEdgeFits(delimiter: Delimiter, outer: string, inner: string): boolean {
  const outerAstral = (outer.codePointAt(0) ?? 0) > 0xffff;
  const innerAstral = (inner.codePointAt(0) ?? 0) > 0xffff;
  if (
    (outerAstral || innerAstral) &&
    needsAttentionEncoding(outer) &&
    needsAttentionEncoding(inner)
  )
    return false;
  return (
    inner !== "" &&
    !unicodeWhitespace(inner.codePointAt(0) ?? 0) &&
    (!needsAttentionEncoding(outer) || (delimiter === "*" && needsAttentionEncoding(inner)))
  );
}

/** Both delimiter runs of a mark must flank its content at their actual positions. */
function attentionFits(
  mark: PhrasingNode,
  delimiter: Delimiter,
  before: string,
  after: string
): boolean {
  const children = mark.children ?? [];
  return (
    attentionEdgeFits(delimiter, before, attentionEdge(children, 0, 1)) &&
    attentionEdgeFits(delimiter, after, attentionEdge(children, children.length - 1, -1))
  );
}

/** What the delimiter pass keeps for one writing: `toMarkdown` makes a state for each call. */
interface AttentionWriting {
  readonly delimiters: WeakMap<PhrasingNode, Delimiter>;
  /** Word marks that need the standard handler's flanking encoding. */
  readonly encoded: WeakSet<PhrasingNode>;
  /** Parents whose children the pass has regrouped. */
  readonly selected: WeakSet<PhrasingNode>;
  /** Of those, the parents that the first handler call regrouped rather than the root handler. */
  readonly late: WeakSet<PhrasingNode>;
  /** The marks of regions, whose own strong and emphasis children form regions too. */
  readonly regionMarks: WeakSet<PhrasingNode>;
}

/**
 * The strong and emphasis handlers, and the pass that regroups a parent's strong and emphasis
 * children and selects their delimiters before any of them is written.
 *
 * A region is a run of strong and emphasis siblings, empty texts between them dropped, that holds
 * a mark of spaces or tabs alone (a space mark). A nested space mark also puts touching siblings
 * in a region. Siblings outside a region keep their nodes and delimiters. In a region, touching
 * space marks of one type become one mark, since their merged delimiter run could neither close
 * one nor open the other. Word marks joined by space marks form a chain, and a lone word mark is
 * a chain too. When any word mark's own handler writes `*` first (the standard handlers read the
 * writer's option, Milkdown's the node's marker), or `_` cannot
 * open or close one of its word marks at the region's outer text, every word mark of the chain
 * writes `*` and each space mark takes `_`; otherwise the space marks take `*`. Space marks beside
 * no word mark take the writer's option. Two chains meet where two word marks touch. Where those
 * are of two types, the later chain takes the other delimiter than the earlier one, its space
 * marks with it, since one delimiter run between two words cannot both close the first and open
 * the second wherever punctuation stands on one side of it. Where they are of one type and write
 * one delimiter, they become one mark, which keeps every word under the same marks. Only siblings
 * count: nested bold and italic may share one delimiter run. Each run of strong and emphasis
 * children of a region's mark is a region too, whether or not it holds a space mark: a stored `_`
 * there can stand between letters, where it can neither open nor close.
 *
 * A word mark whose selected delimiter still cannot flank its content takes the standard
 * handler's encoding of the flanking characters, including when punctuation faces an outer
 * letter or alternation requires an underscore beside a letter. Other word marks keep their
 * previous handlers and bytes.
 *
 * The root handler runs the pass over the whole tree before anything is written. A tree written
 * from another node runs it for each parent at the first strong or emphasis call or peek under
 * that parent. containerPhrasing may then have peeked the sibling after the region's first node
 * before the pass, so the handlers under such a parent peek their next sibling again. What the
 * pass selected belongs to the one writer state, so options changed between writings take effect.
 */
function attentionDelimiters(handlers: Options["handlers"]) {
  const previous = {
    strong: (handlers?.strong ?? defaultHandlers.strong) as PeekingHandle,
    emphasis: (handlers?.emphasis ?? defaultHandlers.emphasis) as PeekingHandle,
  };
  const writings = new WeakMap<State, AttentionWriting>();
  const writingOf = (state: State): AttentionWriting => {
    let writing = writings.get(state);
    if (writing === undefined) {
      writing = {
        delimiters: new WeakMap(),
        encoded: new WeakSet(),
        selected: new WeakSet(),
        late: new WeakSet(),
        regionMarks: new WeakSet(),
      };
      writings.set(state, writing);
    }
    return writing;
  };

  /** As containerPhrasing peeks a neighbour: the first character that `handle` writes. */
  const peek = (
    handle: PeekingHandle | undefined,
    node: PhrasingNode,
    parent: PhrasingNode,
    state: State,
    info: Info
  ): string =>
    handle
      ? (handle.peek ?? handle)(node, parent as Parameters<Handle>[1], state, {
          ...info,
          before: "",
          after: "",
        }).charAt(0)
      : "";

  /** The region `marks`, regrouped, each mark's delimiter selected. */
  const regroup = (
    marks: readonly PhrasingNode[],
    parent: PhrasingNode,
    before: string,
    after: string,
    state: State,
    info: Info
  ): PhrasingNode[] => {
    const { delimiters, encoded, selected } = writingOf(state);
    const grouped: PhrasingNode[] = [];
    const space: boolean[] = [];
    for (const mark of marks) {
      const last = grouped.at(-1);
      const onlySpace = hasOnlySpaceText(mark);
      if (last?.type === mark.type && space.at(-1) && onlySpace) {
        last.children ??= [];
        if (mark.children !== undefined) last.children.push(...mark.children);
        selected.delete(last);
      } else {
        grouped.push(mark);
        space.push(onlySpace);
      }
    }

    const saved = state.attentionEncodeSurroundingInfo;
    const written = grouped.map((mark, at) =>
      space[at] ? "" : peek(previous[mark.type as "strong" | "emphasis"], mark, parent, state, info)
    );
    state.attentionEncodeSurroundingInfo = saved;

    const fits = (mark: PhrasingNode, at: number, length: number, delimiter: Delimiter) =>
      attentionFits(mark, delimiter, at === 0 ? before : "*", at === length - 1 ? after : "*");

    const chosen: Delimiter[] = [];
    let first = 0;
    while (first < grouped.length) {
      let last = first;
      while (last + 1 < grouped.length && (space[last] || space[last + 1])) last++;
      let wordDelimiter: Delimiter | undefined;
      for (let at = first; at <= last; at++) {
        if (!space[at])
          wordDelimiter =
            wordDelimiter === "*" ||
            written[at] === "*" ||
            !fits(grouped[at], at, grouped.length, "_")
              ? "*"
              : "_";
      }
      // Touching word marks of two types cannot rely on one run both closing and opening.
      // Choose for the whole later chain, keeping its space marks opposite to its word marks.
      if (first > 0 && grouped[first - 1].type !== grouped[first].type)
        wordDelimiter = chosen[first - 1] === "*" ? "_" : "*";
      const spaceDelimiter: Delimiter =
        wordDelimiter === undefined
          ? state.options[grouped[first].type as "strong" | "emphasis"] || "*"
          : wordDelimiter === "*"
            ? "_"
            : "*";
      for (let at = first; at <= last; at++)
        chosen[at] = space[at] ? spaceDelimiter : (wordDelimiter ?? "*");
      first = last + 1;
    }

    const regrouped: PhrasingNode[] = [];
    const keptAt: number[] = [];
    for (const [at, mark] of grouped.entries()) {
      const last = regrouped.at(-1);
      const kept = keptAt[keptAt.length - 1];
      if (last?.type === mark.type && !space[kept] && !space[at] && chosen[kept] === chosen[at]) {
        last.children ??= [];
        if (mark.children !== undefined) last.children.push(...mark.children);
        selected.delete(last);
        continue;
      }
      keptAt.push(at);
      regrouped.push(mark);
    }
    for (const [index, mark] of regrouped.entries()) {
      const at = keptAt[index];
      const needsEncoding = !space[at] && !fits(mark, index, regrouped.length, chosen[at]);
      if (needsEncoding) encoded.add(mark);
      else encoded.delete(mark);
      if (space[at] || needsEncoding || chosen[at] !== written[at])
        delimiters.set(mark, chosen[at]);
      else delimiters.delete(mark);
    }
    return regrouped;
  };

  /** Regroups each region of `parent`'s children in place. */
  const selectChildren = (parent: PhrasingNode, state: State, info: Info): void => {
    const { delimiters, encoded, regionMarks, selected } = writingOf(state);
    selected.add(parent);
    const children = parent.children ?? [];
    const inRegion = regionMarks.has(parent);
    let start = 0;
    while (start < children.length) {
      if (attentionTypes[children[start].type] !== true) {
        start++;
        continue;
      }
      let end = start + 1;
      let spaced = inRegion || hasOnlySpaceText(children[start]);
      for (let at = end; at < children.length; at++) {
        if (attentionTypes[children[at].type] === true) {
          end = at + 1;
          if (hasOnlySpaceText(children[at])) spaced = true;
        } else if (!isEmptyText(children[at])) break;
      }
      if (!spaced && end > start + 1) {
        for (let at = start; at < end; at++) {
          if (holdsSpaceOnlyAttention(children[at])) {
            spaced = true;
            break;
          }
        }
      }
      if (!spaced) {
        for (let at = start; at < end; at++) {
          delimiters.delete(children[at]);
          encoded.delete(children[at]);
          regionMarks.delete(children[at]);
        }
        start = end;
        continue;
      }
      const marks = children.slice(start, end).filter((child) => !isEmptyText(child));
      const before = attentionEdge(children, start - 1, -1);
      const after = attentionEdge(children, end, 1);
      const region = regroup(marks, parent, before, after, state, info);
      children.splice(start, end - start, ...region);
      for (const mark of region) regionMarks.add(mark);
      start += region.length;
    }
  };

  /** The root handler's pass, over every parent of the tree. */
  const select = (node: PhrasingNode, state: State, info: Info): void => {
    if (node.children === undefined) return;
    selectChildren(node, state, info);
    writingOf(state).late.delete(node);
    for (const child of node.children) select(child, state, info);
  };

  const selectLate = (parent: PhrasingNode | undefined, state: State, info: Info): void => {
    const { selected, late } = writingOf(state);
    if (parent === undefined || selected.has(parent)) return;
    selectChildren(parent, state, info);
    late.add(parent);
  };

  /** The first character of the sibling now after `node`, where the pass ran late. */
  const nextCharacter = (
    node: PhrasingNode,
    parent: PhrasingNode,
    state: State,
    info: Info
  ): string => {
    const siblings = parent.children ?? [];
    const index = indexIn(parent, node, state);
    const next = index < 0 ? undefined : siblings[index + 1];
    if (next === undefined) return info.after;
    const handle = (state.handlers as Record<string, PeekingHandle | undefined>)[next.type];
    return peek(handle, next, parent, state, info);
  };

  /** A space-only mark, or a word mark whose delimiter needs flanking encoding, takes the
   *  standard handler. Other word marks keep their previous handler. Where the pass selected a
   *  delimiter, both the writer's option and the node's marker hold it for that one call. */
  const handler = (type: "strong" | "emphasis"): PeekingHandle => {
    const standard = defaultHandlers[type] as PeekingHandle;
    const handle: PeekingHandle = (node, parent, state, info) => {
      const phrasingParent = parent as PhrasingNode | undefined;
      selectLate(phrasingParent, state, info);
      const { delimiters, encoded, late } = writingOf(state);
      const write = hasOnlySpaceText(node) || encoded.has(node) ? standard : previous[type];
      const around =
        phrasingParent !== undefined && late.has(phrasingParent)
          ? { ...info, after: nextCharacter(node, phrasingParent, state, info) }
          : info;
      const delimiter = delimiters.get(node);
      if (delimiter === undefined) return write(node, parent, state, around);
      const savedOption = state.options[type];
      const savedMarker = node.marker;
      state.options[type] = delimiter;
      node.marker = delimiter;
      try {
        return write(node, parent, state, around);
      } finally {
        state.options[type] = savedOption;
        node.marker = savedMarker;
      }
    };
    handle.peek = (node, parent, state, info) => {
      selectLate(parent as PhrasingNode | undefined, state, info);
      const { delimiters, encoded } = writingOf(state);
      const write = hasOnlySpaceText(node) || encoded.has(node) ? standard : previous[type];
      return delimiters.get(node) ?? (write.peek ?? write)(node, parent, state, info);
    };
    return handle;
  };

  const encodesNeighbours = (node: InlineContent | undefined, state: State): boolean =>
    isSpaceOnlyMark(node) ||
    (node !== undefined && writingOf(state).encoded.has(node as PhrasingNode));
  return { select, strong: handler("strong"), emphasis: handler("emphasis"), encodesNeighbours };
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
  const attention = attentionDelimiters(previous.handlers);
  return {
    ...previous,
    handlers: {
      ...previous.handlers,
      // Text under a mark span takes the writer's own escapes (./proof-mark-writer.ts).
      proofMark: proofMarkHandler,
      dispatchMark: dispatchMarkHandler,
      ...hardBreakHandlers,
      // An autolink's address is written without escapes (./autolink-address.ts).
      ...autolinkHandlers,
      ...codeInDefinitionHandlers(previous.handlers?.code ?? defaultHandlers.code),
      root: ((node, parent, state, info) => {
        removeEmptyTextsBeforeSpaceMarks(node);
        attention.select(node, state, info);
        return hardBreakHandlers.root(node, parent, state, info);
      }) satisfies Handle,
      strong: attention.strong,
      emphasis: attention.emphasis,
      delete: spaceDeleteHandler,
      text: spaceTextHandler(
        previous.handlers?.text ?? defaultHandlers.text,
        attention.encodesNeighbours
      ),
    },
    join: [...(previous.join ?? []), nonInterruptingSublistJoin],
  };
}
