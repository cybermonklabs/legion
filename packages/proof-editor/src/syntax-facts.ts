import type { Processor } from "unified";
import {
  type ContentLines,
  type ContentRun,
  recordExtensionContentStarts,
} from "./container-content-starts.js";

/**
 * Facts of the syntax a parse read that mdast's nodes do not keep, recorded on the syntax tree as
 * the parse builds it, from the tokens micromark read: where a link's words end and where its
 * destination stands, whether a code fence was closed and where its fence lines stand, where a
 * code span's backticks stand, where a list item's marker stands, where each line's block quote
 * markers end, where a container directive's fence lines stand and where each of its lines'
 * content starts past its indentation, the column the spaces and tabs at each container's content
 * start reach, where a footnote's label stands, where a table row's cell delimiters stand, and how
 * each line of a code block's code and of a code span's characters starts. A caller that needs one
 * of them reads it from the syntax tree `parseSyntax` answers (./lib-headless.ts), so no code
 * beside the engine reads Markdown grammar to find it. Each fact sits in the node's `data`,
 * mdast's place for what a tool adds, under the names `SyntaxFacts` gives; the parse into a
 * document reads none of them.
 *
 * The handlers are mdast-util-from-markdown's, keyed by token types its own compiler handles none
 * of on that side (enter or exit), so they add to what it builds and change nothing of it; the
 * exceptions, the exits of `codeFlowValue` and `codeTextData`, end their text as the compiler's
 * own handler does (valueLead). A token's end is known on its enter, since the compiler walks the
 * events of a whole parse. Every offset is a UTF-16 offset into the parsed text, as a node's
 * `position` is.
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

export interface InlineSourceFact extends SpanFacts {
  readonly type: string;
  readonly marker?: string;
  readonly open?: boolean;
  readonly close?: boolean;
  readonly kind?: string;
  readonly image?: boolean;
  readonly labelEnd?: number;
  readonly closed?: boolean;
  readonly defined?: boolean;
}

/** Where a container directive's fence lines stand: each from its first colon to the end of its
 *  line's content (the opening line's name, label, attributes and the whitespace after them
 *  included, the line ending not); `closing` where a fence of its own closes it. `contentStarts`
 *  is where each line after the opening line that the directive goes on to (its closing fence's
 *  not) starts past the directive's own indentation, in line order: the parse takes as many
 *  columns off each such line as the opening line's indentation, and the line's content, the
 *  directive's own, starts there. */
export interface DirectiveFacts {
  readonly opening: SpanFacts;
  readonly closing?: SpanFacts;
  readonly contentStarts: readonly number[];
}

/** One attribute a container directive's `{…}` writes: the name the parse reads it by (`id` for a
 *  `#…` shortcut, `class` for a `.…` one, its key as written otherwise), where that name stands
 *  (the `#` or the `.` of a shortcut), where its `=` stands, and where its value stands, the
 *  quotes of a quoted value included. A name written alone has no `=` and no value, and a
 *  shortcut no `=`. */
export interface DirectiveAttributeFacts {
  readonly name: string;
  readonly nameSpan: SpanFacts;
  readonly separator?: SpanFacts;
  readonly value?: SpanFacts;
}

/** Where a container directive's `{…}` stands, from its `{` through its `}`, and each attribute it
 *  writes, in written order, a name written twice among them. */
export interface DirectiveAttributesFacts extends SpanFacts {
  readonly attributes: readonly DirectiveAttributeFacts[];
}

/** EOF closes the parser's events even where appended text could still continue its paragraph.
 *  These places retain that native flow scope without asking a caller to reconstruct it. */
export interface ParagraphContinuationFacts extends SpanFacts {
  readonly lineEnded: boolean;
}

/** The facts a node of the syntax tree may carry in its `data`: `resource` on a `link` or an
 *  `image`, `fence` and `fenceLines` on a fenced `code`, `codeSpan` on an `inlineCode`, `marker` on
 *  a `listItem`, `directive` and `directiveAttributes` on a `containerDirective`, `label` on a
 *  `footnoteDefinition` and a `footnoteReference` (its `[^label]`, from its `[` through its `]`),
 *  `cellDelimiters` on a `tableRow`, the offset of each `|` its line holds that the parse reads as
 *  a delimiter of its cells, in order (the row's own place is its line's source range),
 *  `contentStarts` on a `blockquote`, a `list` and a `footnoteDefinition`, where each line the
 *  container goes on to starts its content past the container's own prefix, in line order
 *  (./container-content-starts.ts), `contentColumns` beside them and beside a
 *  `containerDirective`'s own starts, `valueStarts` and `valueLeads` on a `code` and an
 *  `inlineCode`, where each run of its characters that micromark reads as one token (a line of a
 *  code block's code, a code span's characters up to a line ending or backticks) and that starts
 *  with spaces or tabs starts, in order, and how, and on the `root` `quotePrefixes`, every block
 *  quote prefix of the text in order, and `escapes`, the backslash of every character escape. */
export interface SyntaxFacts {
  readonly resource?: ResourceFacts;
  readonly fence?: FenceFacts;
  readonly fenceLines?: FenceLinesFacts;
  readonly codeSpan?: CodeSpanFacts;
  readonly marker?: ListMarkerFacts;
  readonly directive?: DirectiveFacts;
  readonly directiveAttributes?: DirectiveAttributesFacts;
  readonly label?: SpanFacts;
  readonly cellDelimiters?: readonly number[];
  readonly contentStarts?: readonly number[];
  /** The columns the run of spaces and tabs at each content start reaches, in the same order:
   *  on a directive, beside directive.contentStarts; on another container, beside contentStarts.
   *  A column counts micromark's codes, including the virtual spaces of a tab, from 0 on its line. */
  readonly contentColumns?: readonly number[];
  readonly quotePrefixes?: readonly QuotePrefixFacts[];
  readonly valueStarts?: readonly number[];
  readonly valueLeads?: readonly ValueLeadFacts[];
  /** Where each character escape's backslash stands, on the root, in parse order. */
  readonly escapes?: readonly number[];
  readonly inlineSource?: readonly InlineSourceFact[];
  readonly paragraphContinuation?: ParagraphContinuationFacts;
}

/** How a run of a code block's or a code span's characters starts, beside its place in
 *  valueStarts: `lead`, the columns the run of spaces and tabs it starts with reaches in the text,
 *  as the parse counts them, the space a code span's closing padding takes after characters of
 *  spaces and tabs alone among them, and `rest`, how many of those are the virtual spaces left of
 *  a tab the containers or the code's indentation took only part of, which the code holds as
 *  spaces. */
export interface ValueLeadFacts {
  readonly lead: number;
  readonly rest: number;
}

interface FactNode {
  type: string;
  data?: object;
  position?: { end: { offset?: number } };
}

/** A place of the parsed text as micromark's points give it. */
interface FactPoint {
  readonly line: number;
  readonly column: number;
  readonly offset: number;
}

interface FactToken {
  readonly start: FactPoint;
  readonly end: FactPoint;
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
  escapes?: number[];
  codeSpanOpenerEnd?: number;
  fenceLine?: SpanFacts;
  footnoteCallStart?: number;
  /** The attribute of a container directive's `{…}` being read, and those read before it. */
  directiveAttribute?: {
    -readonly [Key in keyof DirectiveAttributeFacts]: DirectiveAttributeFacts[Key];
  };
  directiveAttributes?: DirectiveAttributeFacts[];
  directiveAttributesStart?: number;
  /** The lead of the last characters of the code span being read, where they are spaces and tabs
   *  alone, and where they end (codeTextData). */
  blankSpanLead?: { readonly fact: { lead: number }; readonly end: FactPoint };
}

/** The part of mdast-util-from-markdown's compile context the handlers read: the stack of the
 *  nodes being built, the root first, the data one parse's handlers share, where its own
 *  `flowCodeInside` says a fence's code has begun, and the text a token spans, with each tab as
 *  the parse keeps it or, given `expandTabs`, as the spaces it reaches. */
interface FactContext {
  readonly stack: readonly FactNode[];
  readonly data: { flowCodeInside?: boolean; syntaxFacts?: Pending };
  /** The token each node on the stack was entered with, in the stack's order. */
  readonly tokenStack: readonly (readonly [ContainerOpener, unknown])[];
  sliceSerialize(token: FactToken, expandTabs?: boolean): string;
}

/** A token on the compile context's token stack, as the tokenizers leave the token a container
 *  opens with: a container directive's the block ./directive-container.ts kept, with where it
 *  started each line's content after taking the directive's indentation off it, by the line's
 *  index from the opening line (none for the opening line and the closing fence); a quote's, a
 *  list's and a footnote definition's where each of its lines starts its content, by the line's
 *  number (./container-content-starts.ts). */
interface ContainerOpener {
  readonly type: string;
  readonly _directive?: {
    readonly contentStarts: readonly (number | undefined)[];
    readonly contentColumns: readonly (number | undefined)[];
  };
  readonly _contentLines?: ContentLines;
}

/** Line numbers leave holes before a container far down the document; own array keys enumerate
 *  only present entries, in numeric order, instead of probing every preceding line. */
function inLineOrder(starts: readonly (number | undefined)[]): number[] {
  return Object.values(starts).filter((start): start is number => start !== undefined);
}

/** The token nearest the top of the token stack of one of `types`. */
function nearestToken(context: FactContext, types: readonly string[]): ContainerOpener | undefined {
  for (let at = context.tokenStack.length - 1; at >= 0; at -= 1) {
    const token = context.tokenStack[at]?.[0];
    if (token !== undefined && types.includes(token.type)) return token;
  }
  return undefined;
}

/** Where each line of the container directive whose opening fence is being read starts past the
 *  directive's own indentation, in line order: the starts its tokenizer recorded on the token the
 *  directive opened with, which entered the node nearest the top of the stack. */
function contentStartsOf(context: FactContext): number[] {
  const opener = nearestToken(context, ["directiveContainer"]);
  return inLineOrder(opener?._directive?.contentStarts ?? []);
}

const containerLines = Symbol("container content lines");

export function contentRunsOf(
  node: object,
  move: (start: number) => number
): ContentRun[] | undefined {
  // The native AST's public types cannot name this module's private metadata symbol.
  const recorded = node as { readonly data?: { readonly [containerLines]?: ContentLines } };
  return recorded.data?.[containerLines]?.runs(move);
}

/** Records on the node of `type` nearest the top of the stack where each of its lines starts its
 *  content, from the token of one of `tokenTypes` it was entered with, once. Each list is built
 *  from the token's runs the first time it is read: only a caller of the syntax tree reads them,
 *  and a deep container's blank lines make them the depth times the lines. */
function recordContainerStarts(
  context: FactContext,
  type: string,
  tokenTypes: readonly string[]
): void {
  const node = nearest(context, type);
  if (node === undefined || (node.data !== undefined && "contentStarts" in node.data)) return;
  const lines = nearestToken(context, tokenTypes)?._contentLines;
  if (lines === undefined) return;
  let starts: number[] | undefined;
  let columns: number[] | undefined;
  // Drawing clones nodes and sometimes their data, so the compressed record follows data spreads.
  const data = { ...node.data, [containerLines]: lines };
  Object.defineProperties(data, {
    contentStarts: {
      configurable: true,
      enumerable: true,
      get: () => {
        starts ??= lines.starts();
        return starts;
      },
    },
    contentColumns: {
      configurable: true,
      enumerable: true,
      get: () => {
        columns ??= lines.columns();
        return columns;
      },
    },
  });
  node.data = data;
}

/** `token`'s place in the parsed text. */
function spanOf(token: FactToken): SpanFacts {
  return { end: token.end.offset, start: token.start.offset };
}

/** Starts the attribute `name` of a container directive's `{…}`, its name standing at `token`. */
function startAttribute(context: FactContext, name: string, token: FactToken): undefined {
  pending(context).directiveAttribute = { name, nameSpan: spanOf(token) };
}

/** Records `token` as where the value of the attribute being read stands. */
function attributeValue(context: FactContext, token: FactToken): undefined {
  const attribute = pending(context).directiveAttribute;
  if (attribute !== undefined) attribute.value = spanOf(token);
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

/**
 * Records, where the characters `token` spans start with spaces or tabs, on the node of `type`
 * nearest the top of the stack where (valueStarts) and how (valueLeads) they start, so a reader
 * that writes them past fewer columns of indentation writes the same value: the parse keeps the
 * rest of a tab its containers or the code's indentation took only part of as spaces, and every
 * later tab as a tab. It answers the fact it recorded, and whether the characters are spaces and
 * tabs alone. mdast-util-from-markdown's compiler handles the token's exit itself, and its handler
 * gives way to this one, so this one ends the text node as that one (onexitdata) does.
 */
function valueLead(
  context: FactContext,
  token: FactToken,
  type: string
): { fact: { lead: number; rest: number }; blank: boolean } | undefined {
  const value = context.sliceSerialize(token);
  const expanded = context.sliceSerialize(token, true);
  const lead = /^ */.exec(expanded)?.[0].length ?? 0;
  let recorded: { fact: { lead: number; rest: number }; blank: boolean } | undefined;
  if (lead > 0) {
    const node = nearest(context, type);
    const fact = { lead, rest: value.length - (token.end.offset - token.start.offset) };
    const starts = factsOf(node).valueStarts as number[] | undefined;
    const leads = factsOf(node).valueLeads as ValueLeadFacts[] | undefined;
    if (starts === undefined || leads === undefined) {
      record(node, { valueLeads: [fact], valueStarts: [token.start.offset] });
    } else {
      starts.push(token.start.offset);
      leads.push(fact);
    }
    recorded = { blank: lead === expanded.length, fact };
  }
  const text = (context.stack as FactNode[]).pop() as FactNode & {
    value: string;
    position: { end: FactPoint };
  };
  text.value += value;
  text.position.end = {
    line: token.end.line,
    column: token.end.column,
    offset: token.end.offset,
  };
  return recorded;
}

/** The handlers that record the facts, by the token type each one enters. */
const enter: Record<string, FactHandler> = {
  // A fence line of a fenced code block, from its run to the end of the line's content: the
  // sequence inside it says which fence it is and how wide.
  codeFencedFence(token) {
    pending(this).fenceLine = { end: token.end.offset, start: token.start.offset };
  },
  directiveContainerAttributeName(token) {
    startAttribute(this, this.sliceSerialize(token), token);
  },
  directiveContainerAttributeValue(token) {
    attributeValue(this, token);
  },
  directiveContainerAttributeIdValue(token) {
    attributeValue(this, token);
  },
  directiveContainerAttributeClassValue(token) {
    attributeValue(this, token);
  },
};

/** The handlers that record the facts, by the token type each one exits. */
const exit: Record<string, FactHandler> = {
  // A character escape's backslash, onto the root, so a reader of a text's source tells an
  // escaped delimiter from one the parse left as text.
  characterEscape(token) {
    const held = pending(this);
    if (held.escapes === undefined) {
      held.escapes = [];
      record(this.stack[0], { escapes: held.escapes });
    }
    held.escapes.push(token.start.offset);
  },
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
  // A line of a code block's code, past the code's own indentation (valueLead).
  codeFlowValue(token) {
    valueLead(this, token, "code");
  },
  // A code span's characters up to a line ending or its closing backticks, a line of them past its
  // containers' prefixes after a line ending (valueLead).
  codeTextData(token) {
    const recorded = valueLead(this, token, "inlineCode");
    pending(this).blankSpanLead = recorded?.blank
      ? { end: token.end, fact: recorded.fact }
      : undefined;
  },
  // A code span's opening and closing backticks. Characters of spaces and tabs alone that the
  // closing backticks end on their line stop before the space the span's padding takes there,
  // which the run of spaces they start with reaches too, so their lead takes it in.
  codeTextSequence(token) {
    const held = pending(this);
    const blank = held.blankSpanLead;
    held.blankSpanLead = undefined;
    if (held.codeSpanOpenerEnd === undefined) {
      held.codeSpanOpenerEnd = token.end.offset;
      return;
    }
    if (blank !== undefined && blank.end.line === token.start.line) {
      blank.fact.lead += token.start.offset - blank.end.offset;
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
    recordContainerStarts(this, "list", ["listOrdered", "listUnordered"]);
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
    recordContainerStarts(this, "blockquote", ["blockQuote"]);
  },
  // A container directive's fence line: its opening one, entered with the directive, with where
  // each of its later lines' content starts, and the closing one of the innermost directive still
  // open.
  directiveContainerFence(token) {
    const node = nearest(this, "containerDirective");
    const line = { end: token.end.offset, start: token.start.offset };
    const held = factsOf(node).directive;
    if (held !== undefined) {
      record(node, { directive: { ...held, closing: line } });
      return;
    }
    const opener = nearestToken(this, ["directiveContainer"]);
    record(node, {
      contentColumns: inLineOrder(opener?._directive?.contentColumns ?? []),
      directive: { contentStarts: contentStartsOf(this), opening: line },
    });
  },
  // A `|` that delimits a table row's cells, onto the row being built, the header row or a body
  // row, whose cell may hold the `|` it opens with. The delimiter row builds no node, so its own
  // record none.
  tableCellDivider(token) {
    const node = nearest(this, "tableRow");
    if (node === undefined) return;
    const held = factsOf(node).cellDelimiters as number[] | undefined;
    if (held === undefined) record(node, { cellDelimiters: [token.start.offset] });
    else held.push(token.start.offset);
  },
  // A footnote definition's `[^label]`.
  gfmFootnoteDefinitionLabel(token) {
    record(nearest(this, "footnoteDefinition"), {
      label: { end: token.end.offset, start: token.start.offset },
    });
    recordContainerStarts(this, "footnoteDefinition", ["gfmFootnoteDefinition"]);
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
  // A container directive's `{…}` (the parse reads one on its opening line alone): each attribute
  // by its name, or by its shortcut's `#` or `.`, then its `=` and its value, a quoted value's
  // whole literal read after the value inside its quotes; then the block, onto the directive.
  directiveContainerAttributeIdMarker(token) {
    startAttribute(this, "id", token);
  },
  directiveContainerAttributeClassMarker(token) {
    startAttribute(this, "class", token);
  },
  directiveContainerAttributeInitializerMarker(token) {
    const attribute = pending(this).directiveAttribute;
    if (attribute !== undefined) attribute.separator = spanOf(token);
  },
  directiveContainerAttributeValueLiteral(token) {
    attributeValue(this, token);
  },
  directiveContainerAttribute() {
    const held = pending(this);
    if (held.directiveAttribute === undefined) return;
    held.directiveAttributes ??= [];
    held.directiveAttributes.push(held.directiveAttribute);
    held.directiveAttribute = undefined;
  },
  directiveContainerAttributesMarker(token) {
    const held = pending(this);
    if (held.directiveAttributesStart === undefined) {
      held.directiveAttributesStart = token.start.offset;
      return;
    }
    record(nearest(this, "containerDirective"), {
      directiveAttributes: {
        start: held.directiveAttributesStart,
        end: token.end.offset,
        attributes: held.directiveAttributes ?? [],
      },
    });
    held.directiveAttributesStart = undefined;
    held.directiveAttributes = undefined;
  },
};

/** unified plugin: records the facts on the syntax tree of every parse that registers it, a
 *  plugin of the parse list (./remark-plugins.ts) after remark-gfm. It reads nothing the parse
 *  does not read, and records where each line of a footnote definition starts its content on the
 *  definition construct the parse's GFM extension holds (recordExtensionContentStarts). */
export function remarkSyntaxFacts(this: Processor): void {
  const data = this.data();
  recordExtensionContentStarts(data.micromarkExtensions ?? []);
  let inlineSource: InlineSourceFact[] | undefined;
  let paragraphContinuation: ParagraphContinuationFacts | undefined;
  const parser = this.parser;
  if (parser === undefined) throw new Error("syntax facts require the Markdown parser");
  this.parser = (document, file) => {
    const previous = inlineSource;
    const previousContinuation = paragraphContinuation;
    inlineSource = [];
    paragraphContinuation = undefined;
    try {
      return parser(document, file);
    } finally {
      inlineSource = previous;
      paragraphContinuation = previousContinuation;
    }
  };
  data.micromarkExtensions ??= [];
  data.micromarkExtensions.push({
    inlineSourceFact: {
      null: [
        (type: string, fact: Omit<InlineSourceFact, "type"> & { lineEnded?: boolean }) => {
          if (type === "paragraphContinuation") {
            if (paragraphContinuation === undefined || fact.end >= paragraphContinuation.end) {
              paragraphContinuation = {
                start: fact.start,
                end: fact.end,
                lineEnded: fact.lineEnded === true,
              };
            }
            return;
          }
          inlineSource?.push({ type, ...fact });
        },
      ],
    },
  } as NonNullable<typeof data.micromarkExtensions>[number]);
  data.fromMarkdownExtensions ??= [];
  data.fromMarkdownExtensions.push({
    enter,
    exit,
    transforms: [
      (tree: FactNode) => {
        if (inlineSource !== undefined && inlineSource.length > 0) {
          record(tree, { inlineSource });
        }
        if (
          paragraphContinuation !== undefined &&
          paragraphContinuation.end === tree.position?.end.offset
        ) {
          record(tree, { paragraphContinuation });
        }
      },
    ],
  } as NonNullable<typeof data.fromMarkdownExtensions>[number]);
}
