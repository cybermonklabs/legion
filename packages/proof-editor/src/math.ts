import { Fragment, type Mark, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, TextSelection } from "@milkdown/kit/prose/state";
import { AddMarkStep } from "@milkdown/kit/prose/transform";
import type { NodeSchema } from "@milkdown/kit/transformer";
import { $nodeSchema, $prose } from "@milkdown/kit/utils";
import type { Literal, Root } from "mdast";
import type { Extension as FromMarkdownExtension } from "mdast-util-from-markdown";
import { mathFromMarkdown } from "mdast-util-math";
import { math } from "micromark-extension-math";
import type { Code, Construct, State, TokenizeContext, Tokenizer } from "micromark-util-types";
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
 * The one form of an inline formula's source: what the Markdown writer writes between its
 * dollars, and what Go's read of a document gives (pmdoc's CanonicalInlineSource holds the same
 * rule, and its testdata/math-canonical-source.json the rows both are held to); `cell` is whether
 * the formula stands in a table cell.
 *
 * A `%` no backslash escapes, after an even run of them or none, on a line that a line ending
 * follows inside the source, is dropped with the rest of that line and that line ending (a CRLF is
 * one), as TeX reads a comment: the next line's leading whitespace stays, and one space is written
 * where a control word (a backslash ending an odd run, then letters or `@`) would otherwise run
 * into a letter or `@` the next line starts with. A `%` on the last line, and so every `%` of a
 * source on one line, is kept. Then White_Space at either end is dropped, which the dollar rules
 * refuse beside a dollar; a control space that ends the source, a backslash ending an odd run and
 * then a space, a tab or a line ending, is written `\space`, which KaTeX draws as it draws that
 * control space; any other backslash that ends the source and escapes nothing, the last of an odd
 * run, is dropped, since it would escape the closing `$`; each other line ending inside it, LF or
 * CR (a CRLF is both), the line endings both parsers read, is written with the whitespace around
 * it as one space, since an inline formula's dollars hold one line; and the `$` signs no
 * backslash escapes, which would close the formula, are paired from left to right, each pair
 * written `\(` and `\)`, which KaTeX reads as it reads a pair of dollars inside `\text{…}`, and
 * the last, where their number is odd, written `\$`. In a table cell a `|` that ends an odd run of
 * backslashes is written, with that last backslash, `\Vert`, and a space after it where a letter
 * or `@` follows, which KaTeX reads into a control word: a cell writes each `|` of a source `\|`
 * and reads one backslash off each again, and `\\|` ends the cell in both parsers, so `\|` has no
 * other spelling there, and KaTeX draws `\Vert` as it draws `\|`. The rule is its own fixed point,
 * and a source whose canonical form is empty is an empty formula. The live editor keeps a source
 * as typed.
 */
export function canonicalInlineSource(source: string, cell = false): string {
  const trimmed = trimInlineSource(withoutComments(source));
  const dollars = unescapedDollars(trimmed);
  // One pass, so that no run of backslashes or of whitespace is read twice.
  let canonical = "";
  let written = 0;
  let backslashes = 0;
  let paired = 0;
  for (let index = 0; index < trimmed.length; ) {
    const char = trimmed.charAt(index);
    if (whiteSpace.test(char)) {
      let end = index;
      let breaks = false;
      while (end < trimmed.length && whiteSpace.test(trimmed.charAt(end))) {
        breaks ||= trimmed.charAt(end) === "\n" || trimmed.charAt(end) === "\r";
        end++;
      }
      if (breaks) {
        canonical += `${trimmed.slice(written, index)} `;
        written = end;
      }
      backslashes = 0;
      index = end;
      continue;
    }
    if (char === "$" && backslashes % 2 === 0) {
      const dollar = paired % 2 === 1 ? "\\)" : paired + 1 < dollars ? "\\(" : "\\$";
      canonical += `${trimmed.slice(written, index)}${dollar}`;
      paired++;
      written = index + 1;
    } else if (char === "|" && cell && backslashes % 2 === 1) {
      const space = controlWordLetter.test(trimmed.charAt(index + 1)) ? " " : "";
      canonical += `${trimmed.slice(written, index - 1)}\\Vert${space}`;
      written = index + 1;
    }
    backslashes = char === "\\" ? backslashes + 1 : 0;
    index++;
  }
  return canonical === "" ? trimmed : canonical + trimmed.slice(written);
}

/** How many backslashes run right before `text[at]`. */
function backslashesBefore(text: string, at: number): number {
  let run = 0;
  while (text.charCodeAt(at - 1 - run) === 92) run++;
  return run;
}

/**
 * `source` with each `%` no backslash escapes, on a line that a line ending (LF, CR or CRLF)
 * follows, dropped with the rest of that line and that line ending, and a space written where a
 * control word would otherwise run into a letter the next line starts with. A `%` on the last line
 * is kept.
 */
function withoutComments(source: string): string {
  let kept = "";
  let written = 0;
  for (let index = source.indexOf("%"); index >= 0; index = source.indexOf("%", index + 1)) {
    if (backslashesBefore(source, index) % 2 === 1) continue;
    let next = index;
    while (next < source.length && source[next] !== "\n" && source[next] !== "\r") next++;
    if (next === source.length) break;
    next += source.startsWith("\r\n", next) ? 2 : 1;
    kept += source.slice(written, index);
    if (controlWordLetter.test(source.charAt(next)) && endsInControlWord(kept)) kept += " ";
    written = next;
    index = next - 1;
  }
  return written === 0 ? source : kept + source.slice(written);
}

/** Whether `text` ends in a control word: a backslash ending an odd run, then letters or `@`. */
function endsInControlWord(text: string): boolean {
  let start = text.length;
  while (start > 0 && controlWordLetter.test(text.charAt(start - 1))) start--;
  return start < text.length && backslashesBefore(text, start) % 2 === 1;
}

/** How many `$` of `source` no backslash escapes: those after an even run of them, or none. */
function unescapedDollars(source: string): number {
  let count = 0;
  let backslashes = 0;
  for (const char of source) {
    if (char === "$" && backslashes % 2 === 0) count++;
    backslashes = char === "\\" ? backslashes + 1 : 0;
  }
  return count;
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

const unclosedMathInline = new WeakMap<TokenizeContext, { from: number; to: number }>();

// The token owns its source. Markdown never interprets escapes, marks or HTML inside it.
const inline: Tokenizer = function (effects, ok, nok) {
  // A `$` written as a backslash escape is text, as one written as a character reference is, and
  // keeps no following `$` from opening a formula, as Pandoc reads it: `a\$$y$` is the text `a$`
  // and the formula `y`. Only a `$` written bare keeps it from opening.
  const last = this.events[this.events.length - 1];
  if (this.previous === 36 && !(last?.[0] === "exit" && last[1].type === "characterEscape"))
    return nok;
  const context = this;
  const from = context.now().offset;
  const failed = unclosedMathInline.get(context);
  if (failed !== undefined && from >= failed.from && from < failed.to) return nok;
  let previous: Code = null;
  return start;
  function start(code: Code): State | undefined {
    effects.enter("dispatchMathInline");
    effects.consume(code);
    return first;
  }
  function first(code: Code): State | undefined {
    if (ending(code) || whitespace(code) || code === 36) return nok(code);
    return body(code);
  }
  function body(code: Code): State | undefined {
    if (ending(code)) return unclosed(code);
    if (code === 36 && !whitespace(previous)) {
      effects.consume(code);
      return after;
    }
    previous = code;
    effects.consume(code);
    return code === 92 ? escaped : body;
  }
  function escaped(code: Code): State | undefined {
    if (ending(code)) return unclosed(code);
    previous = code;
    effects.consume(code);
    return body;
  }
  function after(code: Code): State | undefined {
    if (code !== null && code >= 48 && code <= 57) {
      previous = 36;
      return body(code);
    }
    effects.exit("dispatchMathInline");
    return ok(code);
  }
  function unclosed(code: Code): State | undefined {
    // Attempts rewind on failure. Retain only the suffix proved to have no closer.
    const to = context.now().offset;
    if (failed === undefined) unclosedMathInline.set(context, { from, to });
    else {
      failed.from = from;
      failed.to = to;
    }
    return nok(code);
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

/** Typing uses the same dollar grammar as imports. Never interpret text inside code or math. */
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
