import { Fragment, type Mark, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, TextSelection } from "@milkdown/kit/prose/state";
import { AddMarkStep } from "@milkdown/kit/prose/transform";
import type { NodeSchema } from "@milkdown/kit/transformer";
import { $nodeSchema, $prose } from "@milkdown/kit/utils";
import type { Literal, Root } from "mdast";
import type { Extension as FromMarkdownExtension } from "mdast-util-from-markdown";
import { mathFromMarkdown } from "mdast-util-math";
import { math } from "micromark-extension-math";
import type {
  Code,
  Construct,
  Effects,
  State,
  TokenizeContext,
  Tokenizer,
} from "micromark-util-types";
import type { Processor, Transformer } from "unified";
import { type BlockSchema, creatable } from "./block-schema";
import { withBlockIdSpec } from "./editor/schema/block-ids";

interface MathLiteral extends Literal {
  type: "math_inline" | "math_block";
}

declare module "mdast" {
  interface PhrasingContentMap {
    math_inline: MathLiteral;
  }
  interface RootContentMap {
    math_block: MathLiteral;
  }
}

declare module "micromark-util-types" {
  interface TokenTypeMap {
    dispatchMathInline: "dispatchMathInline";
    dispatchMathBlock: "dispatchMathBlock";
    dispatchMathLine: "dispatchMathLine";
  }
}

// The White_Space characters, which the dollar rules refuse right after an opening `$` and right
// before a closing one, as Go's (unicode.IsSpace) do. Each is one UTF-16 unit.
const whiteSpace = /\p{White_Space}/u;
const whitespace = (code: Code): boolean =>
  code !== null && (code < 0 || whiteSpace.test(String.fromCodePoint(code)));
const ending = (code: Code): boolean => code === null || code === -3 || code === -4 || code === -5;
// A character KaTeX reads into a control word.
const controlWordLetter = /[A-Za-z@]/;

/**
 * Follows pmdoc's CanonicalInlineSource; its testdata/math-canonical-source.json holds the shared
 * rows. The live editor keeps a source as typed.
 */
export function canonicalInlineSource(source: string, cell = false): string {
  const trimmed = oneLineSource(trimInlineSource(withoutComments(source)));
  const dollars = unescapedDollars(trimmed);
  let canonical = "";
  let written = 0;
  let backslashes = 0;
  let paired = 0;
  for (let index = 0; index < trimmed.length; index++) {
    const char = trimmed.charAt(index);
    if (dollars[paired]?.at === index) {
      canonical += `${trimmed.slice(written, index)}\\${dollars[paired].replacement}`;
      paired++;
      written = index + 1;
    } else if (char === "|" && cell && backslashes % 2 === 1) {
      const space = controlWordLetter.test(trimmed.charAt(index + 1)) ? " " : "";
      canonical += `${trimmed.slice(written, index - 1)}\\Vert${space}`;
      written = index + 1;
    }
    backslashes = char === "\\" ? backslashes + 1 : 0;
  }
  return canonical === "" ? trimmed : canonical + trimmed.slice(written);
}

/** Folds each LF or CR, with its surrounding whitespace, into one space. */
function oneLineSource(source: string): string {
  if (!/[\n\r]/.test(source)) return source;
  let line = "";
  let written = 0;
  for (let index = 0; index < source.length; ) {
    if (!whiteSpace.test(source.charAt(index))) {
      index++;
      continue;
    }
    let end = index;
    let breaks = false;
    while (end < source.length && whiteSpace.test(source.charAt(end))) {
      breaks ||= source.charAt(end) === "\n" || source.charAt(end) === "\r";
      end++;
    }
    if (breaks) {
      line += `${source.slice(written, index)} `;
      written = end;
    }
    index = end;
  }
  return line + source.slice(written);
}

/** How many backslashes run right before `text[at]`. */
function backslashesBefore(text: string, at: number): number {
  let run = 0;
  while (text.charCodeAt(at - 1 - run) === 92) run++;
  return run;
}

/** Drops comments outside verb regions and preserves control-word boundaries. */
function withoutComments(source: string): string {
  if (!source.includes("%")) return source;
  const regions = verbRegions(source);
  let kept = "";
  let written = 0;
  let backslashes = 0;
  let verbEnd = 0;
  let word = false;
  let escaped = false;
  for (let index = 0; index < source.length; index++) {
    verbEnd = regions?.get(index) ?? verbEnd;
    const char = source.charAt(index);
    if (index >= verbEnd && char === "%" && backslashes % 2 === 0) {
      let next = index;
      while (next < source.length && source[next] !== "\n" && source[next] !== "\r") next++;
      if (next === source.length) break;
      next += source.startsWith("\r\n", next) ? 2 : 1;
      kept += source.slice(written, index);
      if (word && controlWordLetter.test(source.charAt(next))) {
        kept += " ";
        word = false;
      }
      written = next;
      index = next - 1;
      backslashes = 0;
      continue;
    }
    // Keep the output's lexer state as it is written, including across dropped comments.
    if (index < verbEnd) {
      word = false;
      escaped = false;
    } else if (char === "\\") {
      word = false;
      escaped = !escaped;
    } else {
      word = controlWordLetter.test(char) && (word || escaped);
      escaped = false;
    }
    backslashes = char === "\\" ? backslashes + 1 : 0;
  }
  return written === 0 ? source : kept + source.slice(written);
}

/** Each verb token's start and exclusive end, measured in UTF-16 units. */
function verbRegions(source: string): Map<number, number> | undefined {
  if (!source.includes("\\verb")) return undefined;
  const regions = new Map<number, number>();
  const last = new Map<string, number>();
  for (let line = 0; line < source.length; ) {
    let end = line;
    while (end < source.length && !/[\n\r\u2028\u2029]/.test(source.charAt(end))) end++;
    if (source.slice(line, end).includes("\\verb")) {
      last.clear();
      let at = line;
      for (const char of source.slice(line, end)) {
        last.set(char, at);
        at += char.length;
      }
      let backslashes = 0;
      let verbEnd = 0;
      for (let index = line; index < end; index++) {
        if (index >= verbEnd && backslashes % 2 === 0 && source.startsWith("\\verb", index)) {
          let at = index + "\\verb".length;
          const star = at < end && source.charAt(at) === "*";
          if (star) at++;
          if (at < end) {
            const code = source.codePointAt(at) as number;
            const width = code > 0xffff ? 2 : 1;
            const delimiter = source.slice(at, at + width);
            if (
              (star || (delimiter !== "*" && !/[A-Za-z]/.test(delimiter))) &&
              (last.get(delimiter) ?? -1) > at
            ) {
              // Failed candidates never search the rest of the line; successful searches cover
              // disjoint regions, so all delimiter searches are linear.
              verbEnd = source.indexOf(delimiter, at + width) + width;
              regions.set(index, verbEnd);
            }
          }
        }
        backslashes = source.charAt(index) === "\\" ? backslashes + 1 : 0;
      }
    }
    line = end + 1;
  }
  return regions;
}

/**
 * Balanced `\text{…}` groups as Pandoc reads them, in UTF-16 units. Verb tokens do not affect
 * this count: backslash runs and their following character alone escape braces.
 */
function heldTextGroups(source: string): Map<number, number> | undefined {
  if (!source.includes("\\text{")) return undefined;
  const groups = new Map<number, number>();
  const pending: number[] = [];
  let escaped = false;
  for (let index = 0; index < source.length; ) {
    const code = source.codePointAt(index) as number;
    const width = code > 0xffff ? 2 : 1;
    if (code === 92) {
      escaped = true;
    } else if (escaped) {
      escaped = false;
    } else if (code === 123) {
      pending.push(index);
    } else if (code === 125 && pending.length > 0) {
      const open = pending.pop() as number;
      if (open >= 5 && source.slice(open - 5, open) === "\\text") {
        groups.set(open - 5, index + 1);
      }
    }
    index += width;
  }
  return groups;
}

interface InlineDollar {
  at: number;
  replacement: string;
}

/** Locates dollars outside held text groups and pairs them at their brace depth. */
function unescapedDollars(source: string): InlineDollar[] {
  const dollars: InlineDollar[] = [];
  if (!source.includes("$")) return dollars;
  const regions = verbRegions(source);
  const held = heldTextGroups(source);
  const pending = [-1];
  let backslashes = 0;
  let verbEnd = 0;
  for (let index = 0; index < source.length; index++) {
    verbEnd = regions?.get(index) ?? verbEnd;
    const char = source.charAt(index);
    if (backslashes % 2 === 0) {
      const end = held?.get(index);
      if (index >= verbEnd && end !== undefined) {
        index = end - 1;
        backslashes = 0;
        continue;
      }
      if (char === "$") {
        dollars.push({ at: index, replacement: "$" });
        if (index >= verbEnd) {
          const depth = pending.length - 1;
          const open = pending[depth];
          if (open >= 0) {
            dollars[open].replacement = "(";
            dollars[dollars.length - 1].replacement = ")";
            pending[depth] = -1;
          } else {
            pending[depth] = dollars.length - 1;
          }
        }
      } else if (index >= verbEnd) {
        if (char === "{") pending.push(-1);
        else if (char === "}" && pending.length > 1) pending.pop();
      }
    }
    backslashes = char === "\\" ? backslashes + 1 : 0;
  }
  return dollars;
}

/**
 * `source` without edge whitespace and an ending backslash that escapes nothing, until neither,
 * with an ending control space written `\space`: `x \` is `x`, and `x\ ` is `x\space`.
 */
function trimInlineSource(source: string): string {
  let start = 0;
  while (start < source.length && whiteSpace.test(source.charAt(start))) start++;
  let rest = source.length;
  for (;;) {
    let end = rest;
    while (end > start && whiteSpace.test(source.charAt(end - 1))) end--;
    if (backslashesBefore(source, end) % 2 === 0) return source.slice(start, end);
    if (end < rest && " \t\n\r".includes(source.charAt(end))) {
      return `${source.slice(start, end)}space`;
    }
    rest = end - 1;
  }
}

/**
 * A table cell's canonical inline source (`canonicalInlineSource(source, true)`) with each `|`
 * written `\|`, as GFM writes one in code; the cell's reader takes that one backslash off again.
 * The escape is whole: the canonical form has already written each `|` that ends an odd run of
 * backslashes as `\Vert`, so every `|` left follows an even run, or none, and takes exactly one
 * backslash, and no other character needs one.
 */
function escapeCellPipes(canonical: string): string {
  let escaped = "";
  for (const char of canonical) escaped += char === "|" ? "\\|" : char;
  return escaped;
}

/** Whether `node` is an inline formula whose canonical source is empty, which no writer writes. */
export function emptyInlineFormula(node: ProseMirrorNode): boolean {
  return (
    node.type.name === "math_inline" && trimInlineSource(withoutComments(node.textContent)) === ""
  );
}

export function mathCreatable(schema: BlockSchema | undefined): boolean {
  return (
    schema !== undefined &&
    ["math_inline", "math_block"].every((name) => {
      const node = schema.nodes?.find((node) => node.name === name);
      return node !== undefined && creatable(schema.version, node);
    })
  );
}

/**
 * Omits erased inline formulas, and those whose canonical source is empty, from a Markdown write
 * without changing the live source editor.
 */
export function withoutEmptyInlineMath(doc: ProseMirrorNode): ProseMirrorNode {
  if (doc.isLeaf) return doc;
  let children: ProseMirrorNode[] | undefined;
  for (let index = 0; index < doc.childCount; index++) {
    const child = doc.child(index);
    const next = emptyInlineFormula(child) ? null : withoutEmptyInlineMath(child);
    if (next === child) {
      children?.push(child);
      continue;
    }
    if (children === undefined) {
      children = [];
      for (let earlier = 0; earlier < index; earlier++) children.push(doc.child(earlier));
    }
    if (next !== null) children.push(next);
  }
  return children === undefined ? doc : doc.copy(Fragment.fromArray(children));
}

/**
 * One line's dollar tries share its source and held-group index, measured in UTF-16 units from
 * `from`. A try records the ends of groups it skips. If it fails, a later opener inside a skipped
 * group must still be tried, but fails on reaching that group's end: the remaining scan is the
 * earlier try's. A successful try consumes its groups, so later tries cannot reach their ends.
 * These stops keep nested failed tries linear without hiding formulas such as `$\text{$x$}`.
 */
interface DollarLine {
  from: number;
  text: string;
  held: Map<number, number> | undefined;
  passed: Set<number> | undefined;
}

const dollarLines = new WeakMap<TokenizeContext, DollarLine>();

/**
 * Returns the first `$` outside backslash pairs and held text groups, or -1 if that dollar cannot
 * close or the line ends first. Whitespace before it or an ASCII digit after it fails the try;
 * neither permits searching for a later closer. This is pmdoc's closingDollar rule too.
 */
function closingDollar(line: DollarLine, at: number): number {
  const { text, held } = line;
  let end = at + 1;
  while (end < text.length && text.charCodeAt(end) !== 36) {
    const code = text.charCodeAt(end);
    const close = code === 92 ? held?.get(end) : undefined;
    if (close !== undefined) {
      line.passed ??= new Set();
      line.passed.add(close);
      end = close;
    } else if (code === 92) {
      end += 2;
    } else {
      end++;
      if (code === 125 && line.passed?.has(end)) return -1;
    }
  }
  if (end >= text.length || whitespace(text.charCodeAt(end - 1))) return -1;
  const next = text.charCodeAt(end + 1);
  return next >= 48 && next <= 57 ? -1 : end;
}

// The token owns its source. Markdown never interprets escapes, marks or HTML inside it. A `$`
// opens a formula as Pandoc 3.9's tex_math_dollars reads it, as pmdoc's mathInlineParser does:
// where the try from it fails (`closingDollar`), the `$` is text, and a later `$` may open.
const inline: Tokenizer = function (effects, ok, nok) {
  // A `$` written as a backslash escape is text, as one written as a character reference is, and
  // keeps no following `$` from opening a formula, as Pandoc reads it: `a\$$y$` is the text `a$`
  // and the formula `y`. Only a `$` written bare keeps it from opening.
  const last = this.events[this.events.length - 1];
  if (this.previous === 36 && !(last?.[0] === "exit" && last[1].type === "characterEscape"))
    return nok;
  const context = this;
  const from = context.now().offset;
  const known = dollarLines.get(context);
  // How many characters of the formula's source are left to consume.
  let rest = 0;
  if (known !== undefined && from >= known.from && from < known.from + known.text.length)
    return start;
  return effects.check({ partial: true, tokenize: readLine }, start, nok);
  /** Reads the line from this `$` to its end into a new `DollarLine`; the check consumes nothing. */
  function readLine(effects: Effects, done: State): State {
    const token = effects.enter("dispatchMathLine");
    return read;
    function read(code: Code): State | undefined {
      if (!ending(code)) {
        effects.consume(code);
        return read;
      }
      effects.exit("dispatchMathLine");
      const text = context.sliceSerialize(token);
      dollarLines.set(context, { from, text, held: heldTextGroups(text), passed: undefined });
      return done(code);
    }
  }
  function start(code: Code): State | undefined {
    const line = dollarLines.get(context) as DollarLine;
    const at = from - line.from;
    const first = line.text.charCodeAt(at + 1);
    if (at + 1 >= line.text.length || whitespace(first) || first === 36) return nok(code);
    const closer = closingDollar(line, at);
    if (closer < 0) return nok(code);
    rest = closer - at - 1;
    effects.enter("dispatchMathInline");
    effects.consume(code);
    return source;
  }
  function source(code: Code): State | undefined {
    effects.consume(code);
    // A tab's virtual spaces stand for no character of the line's text.
    if (code !== -1) rest--;
    return rest === 0 ? closing : source;
  }
  function closing(code: Code): State | undefined {
    effects.consume(code);
    effects.exit("dispatchMathInline");
    return ok;
  }
};

// The standard flow tokenizer handles container prefixes, lazy lines and interruption.
// A lookahead limits its opener to two or more dollars on a line of their own.
const displayFence: Tokenizer = (effects, ok, nok) => {
  let dollars = 0;
  let spacing = false;
  return start;
  function start(code: Code): State | undefined {
    effects.enter("dispatchMathBlock");
    return fence(code);
  }
  function fence(code: Code): State | undefined {
    if (code === 36 && !spacing) {
      dollars++;
    } else if (dollars >= 2 && (code === 32 || code === -2 || code === -1)) {
      spacing = true;
    } else if (dollars >= 2 && ending(code)) {
      effects.exit("dispatchMathBlock");
      return ok(code);
    } else {
      return nok(code);
    }
    effects.consume(code);
    return fence;
  }
};
const standardFlow = (math().flow as Record<number, Construct>)[36];
const displayFlow: Construct = {
  ...standardFlow,
  tokenize(effects, ok, nok) {
    return effects.check(
      { tokenize: displayFence, partial: true },
      (code) => standardFlow.tokenize.call(this, effects, ok, nok)(code),
      nok
    );
  },
};

const fromMarkdown: FromMarkdownExtension = {
  enter: {
    dispatchMathInline(token) {
      this.enter({ type: "math_inline", value: "" }, token);
    },
  },
  exit: {
    dispatchMathInline(token) {
      const node = this.stack[this.stack.length - 1] as MathLiteral;
      const value = this.sliceSerialize(token).slice(1, -1);
      // A cell's reader takes one backslash off each `\|` of a formula's source, as
      // mdast-util-gfm-table's exitCodeText does for code and GFM does for a cell's content.
      node.value = this.data.inTable
        ? value.replace(/\\([\\|])/g, (pair, char: string) => (char === "|" ? char : pair))
        : value;
      this.exit(token);
    },
  },
};

export function remarkMath(this: Processor, { enabled = true } = {}): Transformer<Root, Root> {
  const data = this.data();
  if (enabled) {
    data.micromarkExtensions ??= [];
    data.micromarkExtensions.push({
      text: { 36: { name: "dispatchMathInline", tokenize: inline } },
      flow: { 36: displayFlow },
    });
    data.fromMarkdownExtensions ??= [];
    data.fromMarkdownExtensions.push(mathFromMarkdown(), fromMarkdown);
  }
  data.toMarkdownExtensions ??= [];
  data.toMarkdownExtensions.push({
    handlers: {
      math_inline: (node, _parent, state) => {
        // The canonical source reads back as itself; the live editor keeps the source as typed.
        const cell = state.stack.includes("tableCell");
        const value = canonicalInlineSource((node as MathLiteral).value ?? "", cell);
        return value === "" ? "" : `$${cell ? escapeCellPipes(value) : value}$`;
      },
      math_block: (node) => {
        const value = (node as MathLiteral).value ?? "";
        let width = 2;
        for (const run of value.matchAll(/\$+/g)) width = Math.max(width, run[0].length + 1);
        const fence = "$".repeat(width);
        return value === "" ? `${fence}\n${fence}` : `${fence}\n${value}\n${fence}`;
      },
    },
    unsafe: enabled ? [{ character: "$", inConstruct: "phrasing" }] : [],
  });
  return function transform(tree: Root): void {
    if (!enabled) return;
    function walk(node: { type: string; lang?: string | null; children?: unknown[] }): void {
      if (node.type === "math" || (node.type === "code" && node.lang === "math"))
        node.type = "math_block";
      for (const child of node.children ?? []) walk(child as typeof node);
    }
    walk(tree);
  };
}

function mathSchema(name: "math_inline" | "math_block") {
  const inline = name === "math_inline";
  return $nodeSchema(name, () => {
    const spec: NodeSchema = {
      group: inline ? "inline" : "block",
      inline,
      // No atom: the caret enters an inline formula's source. `mathInputPlugin` gives it marks.
      content: "text*",
      // Raw formula text takes no marks; surrounding marks belong to the inline node itself.
      marks: "",
      code: true,
      defining: true,
      parseDOM: [
        { tag: `${inline ? "span" : "div"}[data-math]`, contentElement: "[data-math-source]" },
      ],
      toDOM: () => [
        inline ? "span" : "div",
        { "data-math": inline ? "inline" : "block" },
        ["span", { "data-math-source": "" }, 0],
      ],
      parseMarkdown: {
        match: (node: { type: string }) => node.type === name,
        runner: (state, node, type) => {
          const source = (node as unknown as MathLiteral).value;
          state.addNode(type, undefined, source ? [type.schema.text(source)] : []);
        },
      },
      toMarkdown: {
        match: (node: { type: { name: string } }) => node.type.name === name,
        runner: (state, node) => {
          if (inline && emptyInlineFormula(node)) return;
          state.addNode(name, undefined, node.textContent);
        },
      },
    };
    return inline ? spec : withBlockIdSpec(spec);
  });
}

export const mathSchemas = [mathSchema("math_inline"), mathSchema("math_block")].flat();

/** A typed closing dollar can finish an inline formula. Never interpret text inside code or math. */
export const mathInputPlugin = (schema: BlockSchema | undefined) =>
  $prose(() => {
    const enabled = mathCreatable(schema);
    return new Plugin({
      // ProseMirror's AddMarkStep marks only atoms among inline nodes, so each mark a step adds
      // also goes on the formulas wholly inside the step's range, as it would on an atom.
      // RemoveMarkStep already takes a mark off every inline node it covers. The preset's code
      // command still formats prose, but cannot turn a formula into code.
      appendTransaction(transactions, _oldState, state) {
        // Each added mark's range, in the coordinates of the final document.
        const added: { from: number; to: number; mark: Mark }[] = [];
        for (const transaction of transactions) {
          for (const range of added) {
            range.from = transaction.mapping.map(range.from, 1);
            range.to = transaction.mapping.map(range.to, -1);
          }
          for (const [index, step] of transaction.steps.entries()) {
            if (!(step instanceof AddMarkStep) || step.mark.type.name === "inlineCode") continue;
            const after = transaction.mapping.slice(index + 1);
            added.push({
              from: after.map(step.from, 1),
              to: after.map(step.to, -1),
              mark: step.mark,
            });
          }
        }
        if (added.length === 0) return null;
        const tr = state.tr;
        for (const { from, to, mark } of added) {
          tr.doc.nodesBetween(from, to, (node, pos, parent) => {
            if (node.type.name !== "math_inline") return true;
            if (
              pos >= from &&
              pos + node.nodeSize <= to &&
              parent?.type.allowsMarkType(mark.type) &&
              !mark.isInSet(node.marks)
            )
              tr.addNodeMark(pos, mark);
            return false;
          });
        }
        return tr.docChanged ? tr : null;
      },
      props: {
        handleTextInput(view, from, to, text) {
          if (!enabled || text !== "$" || !view.editable) return false;
          const $from = view.state.doc.resolve(from);
          const parent = $from.parent;
          if (
            !parent.isTextblock ||
            parent.type.spec.code ||
            (view.state.storedMarks ?? $from.marks()).some(
              (mark) => mark.type.name === "inlineCode"
            )
          )
            return false;
          const before = parent.textBetween(0, $from.parentOffset, "\ufffc", "\ufffc");
          // A single closing dollar can finish an inline formula, never a display fence.
          // Backslash belongs only to the escape arm, so a failed suffix has no ambiguous
          // partitions. Each attempt stops at the next unescaped dollar or line ending.
          const match = /(?:^|[^\\$])(\$(?:\\.|[^\\$\n])+)$/.exec(before);
          if (!match) return false;
          const raw = match[1].slice(1);
          if (
            whitespace(raw.charCodeAt(0)) ||
            whitespace(raw.charCodeAt(raw.length - 1)) ||
            /^\d/.test(
              parent.textBetween(
                $from.parentOffset,
                Math.min($from.parentOffset + 1, parent.content.size)
              )
            )
          )
            return false;
          const start = from - match[1].length;
          let code = false;
          view.state.doc.nodesBetween(start, to, (node) => {
            if (
              node.isInline &&
              (!node.isText || node.marks.some((mark) => mark.type.name === "inlineCode"))
            )
              code = true;
            return !code;
          });
          if (code) return false;
          const node = view.state.schema.nodes.math_inline.create(
            null,
            view.state.schema.text(raw),
            view.state.storedMarks ?? $from.marks()
          );
          const tr = view.state.tr.replaceWith(start, to, node);
          tr.setSelection(TextSelection.create(tr.doc, start + node.nodeSize));
          view.dispatch(tr);
          return true;
        },
        handleKeyDown(view, event) {
          if (
            !enabled ||
            event.key !== "Enter" ||
            event.shiftKey ||
            event.ctrlKey ||
            event.metaKey ||
            event.altKey ||
            !view.editable
          )
            return false;
          const { $from, empty } = view.state.selection;
          if (
            !empty ||
            $from.parent.type.name !== "paragraph" ||
            !/^(?:\$\$|```math)\s*$/.test($from.parent.textContent)
          )
            return false;
          const tr = view.state.tr.setBlockType(
            $from.before(),
            $from.after(),
            view.state.schema.nodes.math_block
          );
          tr.delete($from.start(), $from.end());
          view.dispatch(tr);
          return true;
        },
      },
    });
  });
