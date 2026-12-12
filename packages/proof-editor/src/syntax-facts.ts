import type { Processor } from "unified";

/**
 * Facts of the syntax a parse read that mdast's nodes do not keep, recorded on the syntax tree as
 * the parse builds it, from the tokens micromark read: where a link's words end and where its
 * destination stands, whether a code fence was closed, where a code span's backticks stand, where
 * a list item's marker stands, and where each line's block quote markers end. A caller that needs
 * one of them reads it from the syntax tree `parseSyntax` answers (./lib-headless.ts), so no code
 * beside the engine reads Markdown grammar to find it. Each fact sits in the node's `data`, mdast's
 * place for what a tool adds, under the names `SyntaxFacts` gives; the parse into a document reads
 * none of them.
 *
 * The handlers are mdast-util-from-markdown's, keyed by token types its own compiler handles none
 * of, so they add to what it builds and change nothing of it. Every offset is a UTF-16 offset into
 * the parsed text, as a node's `position` is.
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

/** The facts a node of the syntax tree may carry in its `data`: `resource` on a `link` or an
 *  `image`, `fence` on a `code`, `codeSpan` on an `inlineCode`, `marker` on a `listItem`, and on
 *  the `root` `quotePrefixes`, every block quote prefix of the text in order. */
export interface SyntaxFacts {
  readonly resource?: ResourceFacts;
  readonly fence?: FenceFacts;
  readonly codeSpan?: CodeSpanFacts;
  readonly marker?: ListMarkerFacts;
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
  // after it.
  codeFencedFenceSequence() {
    record(nearest(this, "code"), { fence: { closed: this.data.flowCodeInside === true } });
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
};

/** unified plugin: records the facts on the syntax tree of every parse that registers it, a
 *  plugin of the parse list (./remark-plugins.ts). It reads nothing the parse does not read. */
export function remarkSyntaxFacts(this: Processor): void {
  const data = this.data();
  if (!data.fromMarkdownExtensions) data.fromMarkdownExtensions = [];
  data.fromMarkdownExtensions.push({ exit } as NonNullable<
    typeof data.fromMarkdownExtensions
  >[number]);
}
