import type { Processor } from "unified";

/**
 * Facts of the syntax a parse read that mdast's nodes do not keep, recorded on the syntax tree as
 * the parse builds it, from the tokens micromark read: where a link's words end and where its
 * destination stands, whether a code fence was closed and where its fence lines stand, where a
 * code span's backticks stand, where a list item's marker stands, where each line's block quote
 * markers end, where a container directive's fence lines stand, and where a footnote's label
 * stands. A caller that needs one of them reads it from the syntax tree `parseSyntax` answers
 * (./lib-headless.ts), so no code beside the engine reads Markdown grammar to find it. Each fact
 * sits in the node's `data`, mdast's place for what a tool adds, under the names `SyntaxFacts`
 * gives; the parse into a document reads none of them.
 *
 * The handlers are mdast-util-from-markdown's, keyed by token types its own compiler handles none
 * of on that side (enter or exit), so they add to what it builds and change nothing of it. A
 * token's end is known on its enter, since the compiler walks the events of a whole parse. Every
 * offset is a UTF-16 offset into the parsed text, as a node's `position` is.
 */

/** Where an inline link's or picture's syntax stands (`[words](destination "title")`): the offset
 *  of the `]` its words end at, and the destination, without the angle brackets it may stand in.
 *  An empty destination stands where the `)` does. A link or picture read from a reference, or
 *  an address that GFM linked by itself, has none. */
export interface ResourceFacts {
  readonly labelEnd: number;
  readonly destination: { readonly start: number; readonly end: number };
}

/** Whether a fenced code block's fence was closed: an open fence runs to the end of the
 *  container it stands in. An indented code block has none. */
export interface FenceFacts {
  readonly closed: boolean;
}

/** One fence line of a fenced code block: `start` at its first backtick or tilde, `end` at the end
 *  of the line's content (its info string and the whitespace after it included, its line ending
 *  not), and `width` the length of its run of backticks or tildes. */
export interface FenceLineFacts {
  readonly start: number;
  readonly end: number;
  readonly width: number;
}

/** Where a fenced code block's fence lines stand: its opening fence's, and its closing fence's
 *  where a fence of its own closes it. An indented code block has none. */
export interface FenceLinesFacts {
  readonly opening: FenceLineFacts;
  readonly closing?: FenceLineFacts;
}

/** Where a code span's backticks stand: `openerEnd` past its opening run and `closerStart` at its
 *  closing one, so what lies between is the span's content as written. */
export interface CodeSpanFacts {
  readonly openerEnd: number;
  readonly closerStart: number;
}

/** Where a list item's marker stands: `start` at its first character (the number of an ordered
 *  item), `end` past the bullet or the `.` or `)`, and `contentStart` past the spaces or tabs
 *  after it that the item's content column counts. */
export interface ListMarkerFacts {
  readonly start: number;
  readonly end: number;
  readonly contentStart: number;
}

/** One line's prefix of one block quote: `start` at its `>`, `markerEnd` past it, and `end` past
 *  the space or tab after it that the prefix takes, where it takes one. */
export interface QuotePrefixFacts {
  readonly start: number;
  readonly markerEnd: number;
  readonly end: number;
}

/** A place `[start, end)` of the parsed text. */
export interface SpanFacts {
  readonly start: number;
  readonly end: number;
}

/** Where a container directive's fence lines stand: each from its first colon to the end of its
 *  line's content (the opening line's name, label, attributes and the whitespace after them
 *  included, the line ending not); `closing` where a fence of its own closes it. */
export interface DirectiveFacts {
  readonly opening: SpanFacts;
  readonly closing?: SpanFacts;
}

/** The facts a node of the syntax tree may carry in its `data`: `resource` on a `link` or an
 *  `image`, `fence` and `fenceLines` on a fenced `code`, `codeSpan` on an `inlineCode`, `marker` on
 *  a `listItem`, `directive` on a `containerDirective`, `label` on a `footnoteDefinition` and a
 *  `footnoteReference` (its `[^label]`, from its `[` through its `]`), and on the `root`
 *  `quotePrefixes`, every block quote prefix of the text in order. */
export interface SyntaxFacts {
  readonly resource?: ResourceFacts;
  readonly fence?: FenceFacts;
  readonly fenceLines?: FenceLinesFacts;
  readonly codeSpan?: CodeSpanFacts;
  readonly marker?: ListMarkerFacts;
  readonly directive?: DirectiveFacts;
  readonly label?: SpanFacts;
  readonly quotePrefixes?: readonly QuotePrefixFacts[];
}

interface FactNode {
  type: string;
  data?: object;
}

interface FactToken {
  readonly start: { readonly offset: number };
  readonly end: { readonly offset: number };
}

/** What one parse's handlers hold between two tokens of one construct, and the root's list of
 *  quote prefixes, which each prefix is pushed onto. */
interface Pending {
  labelEnd?: number;
  resourceOpen?: number;
  destination?: { readonly start: number; readonly end: number };
  markerEnd?: number;
  quoteMarkerEnd?: number;
  quotePrefixes?: QuotePrefixFacts[];
  codeSpanOpenerEnd?: number;
  fenceLine?: SpanFacts;
  footnoteCallStart?: number;
}

/** The part of mdast-util-from-markdown's compile context the handlers read: the stack of the
 *  nodes being built, the root first, and the data one parse's handlers share, where its own
 *  `flowCodeInside` says a fence's code has begun. */
interface FactContext {
  readonly stack: readonly FactNode[];
  readonly data: { flowCodeInside?: boolean; syntaxFacts?: Pending };
}

function pending(context: FactContext): Pending {
  context.data.syntaxFacts ??= {};
  return context.data.syntaxFacts;
}

/** The node of `type` nearest the top of the stack. */
function nearest(context: FactContext, type: string): FactNode | undefined {
  for (let at = context.stack.length - 1; at >= 0; at -= 1) {
    if (context.stack[at]?.type === type) return context.stack[at];
  }
  return undefined;
}

function record(node: FactNode | undefined, facts: SyntaxFacts): void {
  if (node === undefined) return;
  node.data = { ...node.data, ...facts };
}

type FactHandler = (this: FactContext, token: FactToken) => undefined;

/** The facts a node carries already. */
function factsOf(node: FactNode | undefined): SyntaxFacts {
  return (node?.data ?? {}) as SyntaxFacts;
}

/** The handlers that record the facts, by the token type each one enters. */
const enter: Record<string, FactHandler> = {
  // A fence line of a fenced code block, from its run to the end of the line's content: the
  // sequence inside it says which fence it is and how wide.
  codeFencedFence(token) {
    pending(this).fenceLine = { end: token.end.offset, start: token.start.offset };
  },
};

/** The handlers that record the facts, by the token type each one exits. */
const exit: Record<string, FactHandler> = {
  // A label's `[` and its `]`, the last before the resource that follows being the `]`.
  labelMarker(token) {
    pending(this).labelEnd = token.start.offset;
  },
  resourceDestinationRaw(token) {
    pending(this).destination = { end: token.end.offset, start: token.start.offset };
  },
  resourceDestinationLiteral(token) {
    pending(this).destination = { end: token.end.offset - 1, start: token.start.offset + 1 };
  },
  // A resource's `(` and its `)`: the link or picture it closes is the node being built then, its
  // words and destination read already.
  resourceMarker(token) {
    const held = pending(this);
    if (held.resourceOpen === undefined) {
      held.resourceOpen = token.start.offset;
      held.destination = undefined;
      return;
    }
    const node = this.stack[this.stack.length - 1];
    if ((node?.type === "link" || node?.type === "image") && held.labelEnd !== undefined) {
      const at = token.start.offset;
      record(node, {
        resource: {
          destination: held.destination ?? { end: at, start: at },
          labelEnd: held.labelEnd,
        },
      });
    }
    held.resourceOpen = undefined;
  },
  // A fence's run of backticks or tildes: the opening one before the code begins, the closing one
  // after it, each in the fence line entered last.
  codeFencedFenceSequence(token) {
    const node = nearest(this, "code");
    const closing = this.data.flowCodeInside === true;
    record(node, { fence: { closed: closing } });
    const line = pending(this).fenceLine;
    if (line === undefined) return;
    const fenceLine = { ...line, width: token.end.offset - token.start.offset };
    const opening = factsOf(node).fenceLines?.opening;
    if (!closing) record(node, { fenceLines: { opening: fenceLine } });
    else if (opening !== undefined) record(node, { fenceLines: { closing: fenceLine, opening } });
  },
  codeTextSequence(token) {
    const held = pending(this);
    if (held.codeSpanOpenerEnd === undefined) {
      held.codeSpanOpenerEnd = token.end.offset;
      return;
    }
    record(nearest(this, "inlineCode"), {
      codeSpan: { closerStart: token.start.offset, openerEnd: held.codeSpanOpenerEnd },
    });
    held.codeSpanOpenerEnd = undefined;
  },
  listItemMarker(token) {
    pending(this).markerEnd = token.end.offset;
  },
  listItemPrefix(token) {
    const end = pending(this).markerEnd ?? token.end.offset;
    record(nearest(this, "listItem"), {
      marker: { contentStart: token.end.offset, end, start: token.start.offset },
    });
  },
  blockQuoteMarker(token) {
    pending(this).quoteMarkerEnd = token.end.offset;
  },
  // Each line's prefix of each quote around it, in the order micromark reads them, onto the one
  // list the root holds.
  blockQuotePrefix(token) {
    const held = pending(this);
    if (held.quotePrefixes === undefined) {
      held.quotePrefixes = [];
      record(this.stack[0], { quotePrefixes: held.quotePrefixes });
    }
    held.quotePrefixes.push({
      end: token.end.offset,
      markerEnd: held.quoteMarkerEnd ?? token.end.offset,
      start: token.start.offset,
    });
  },
  // A container directive's fence line: its opening one, entered with the directive, and the
  // closing one of the innermost directive still open.
  directiveContainerFence(token) {
    const node = nearest(this, "containerDirective");
    const line = { end: token.end.offset, start: token.start.offset };
    const opening = factsOf(node).directive?.opening;
    record(node, {
      directive: opening === undefined ? { opening: line } : { closing: line, opening },
    });
  },
  // A footnote definition's `[^label]`.
  gfmFootnoteDefinitionLabel(token) {
    record(nearest(this, "footnoteDefinition"), {
      label: { end: token.end.offset, start: token.start.offset },
    });
  },
  // A footnote call's `[` and its `]`.
  gfmFootnoteCallLabelMarker(token) {
    const held = pending(this);
    if (held.footnoteCallStart === undefined) {
      held.footnoteCallStart = token.start.offset;
      return;
    }
    record(nearest(this, "footnoteReference"), {
      label: { end: token.end.offset, start: held.footnoteCallStart },
    });
    held.footnoteCallStart = undefined;
  },
};

/** unified plugin: records the facts on the syntax tree of every parse that registers it, a
 *  plugin of the parse list (./remark-plugins.ts). It reads nothing the parse does not read. */
export function remarkSyntaxFacts(this: Processor): void {
  const data = this.data();
  if (!data.fromMarkdownExtensions) data.fromMarkdownExtensions = [];
  data.fromMarkdownExtensions.push({ enter, exit } as NonNullable<
    typeof data.fromMarkdownExtensions
  >[number]);
}
