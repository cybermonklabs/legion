import type { NodeSchema } from "@milkdown/kit/transformer";
import { $nodeSchema, $remark } from "@milkdown/kit/utils";
import type { Literal, Root } from "mdast";
import type { Extension as FromMarkdownExtension } from "mdast-util-from-markdown";
import { mathFromMarkdown } from "mdast-util-math";
import { math } from "micromark-extension-math";
import type { Code, Construct, State, Tokenizer } from "micromark-util-types";
import type { Processor, Transformer } from "unified";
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

const whitespace = (code: Code): boolean =>
  code !== null && (code < 0 || /\p{White_Space}/u.test(String.fromCodePoint(code)));
const ending = (code: Code): boolean => code === null || code === -3 || code === -4 || code === -5;

// The token owns its source. Markdown never interprets escapes, marks or HTML inside it.
const inline: Tokenizer = function (effects, ok, nok) {
  if (this.previous === 36) return nok;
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
    if (ending(code)) return nok(code);
    if (code === 36 && !whitespace(previous)) {
      effects.consume(code);
      return after;
    }
    previous = code;
    effects.consume(code);
    return code === 92 ? escaped : body;
  }
  function escaped(code: Code): State | undefined {
    if (ending(code)) return nok(code);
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
};

// The standard flow tokenizer handles container prefixes, lazy lines and interruption.
// A lookahead limits its opener to two dollars on a line of their own.
const displayFence: Tokenizer = (effects, ok, nok) => {
  let dollars = 0;
  let spacing = false;
  return start;
  function start(code: Code): State | undefined {
    effects.enter("dispatchMathBlock");
    return fence(code);
  }
  function fence(code: Code): State | undefined {
    if (code === 36 && dollars < 2 && !spacing) {
      dollars++;
    } else if (dollars === 2 && (code === 32 || code === -2 || code === -1)) {
      spacing = true;
    } else if (dollars === 2 && ending(code)) {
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
      node.value = this.sliceSerialize(token).slice(1, -1);
      this.exit(token);
    },
  },
};

export function remarkMath(this: Processor): Transformer<Root, Root> {
  const data = this.data();
  data.micromarkExtensions ??= [];
  data.micromarkExtensions.push({
    text: { 36: { name: "dispatchMathInline", tokenize: inline } },
    flow: { 36: displayFlow },
  });
  data.fromMarkdownExtensions ??= [];
  data.fromMarkdownExtensions.push(mathFromMarkdown(), fromMarkdown);
  data.toMarkdownExtensions ??= [];
  data.toMarkdownExtensions.push({
    handlers: {
      math_inline: (node) => `$${(node as MathLiteral).value}$`,
      math_block: (node) => {
        const value = (node as MathLiteral).value;
        let width = 3;
        for (const run of value.matchAll(/`+/g)) width = Math.max(width, run[0].length + 1);
        const fence = "`".repeat(width);
        return `${fence}math\n${value}\n${fence}`;
      },
    },
    unsafe: [{ character: "$", inConstruct: "phrasing" }],
  });
  return function transform(tree: Root): void {
    function walk(node: { type: string; lang?: string | null; children?: unknown[] }): void {
      if (node.type === "math" || (node.type === "code" && node.lang === "math"))
        node.type = "math_block";
      for (const child of node.children ?? []) walk(child as typeof node);
    }
    walk(tree);
  };
}

export const mathRemarkPlugin = $remark("dispatchMath", () => remarkMath);

function mathSchema(name: "math_inline" | "math_block") {
  const inline = name === "math_inline";
  return $nodeSchema(name, () => {
    const spec: NodeSchema = {
      group: inline ? "inline" : "block",
      inline,
      content: "text*",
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
          state.addNode(name, undefined, node.textContent);
        },
      },
    };
    return inline ? spec : withBlockIdSpec(spec);
  });
}

export const mathSchemas = [mathSchema("math_inline"), mathSchema("math_block")].flat();
