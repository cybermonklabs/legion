/*
 * CommonMark reads `[a]` as a reference unless `[]` or a link label follows it, and brackets that
 * hold only whitespace, or brackets of their own, are no link label. Upstream's construct reads
 * `[a]` as text before any `[`. `labelEndBeforeBrackets` shows it the end of the text there in
 * place of the `[`, and every other reading stays upstream's.
 */
import { labelEnd } from "micromark-core-commonmark";
import { markdownLineEndingOrSpace } from "micromark-util-character";
import { codes, types } from "micromark-util-symbol";
import type {
  Code,
  Construct,
  Effects,
  Extension,
  State,
  TokenizeContext,
} from "micromark-util-types";
import type { Processor } from "unified";

const bracketsOfText: Construct = { partial: true, tokenize: tokenizeBracketsOfText };

const labelEndBeforeBrackets: Construct = {
  ...labelEnd,
  name: "labelEndBeforeBrackets",
  tokenize: tokenizeLabelEnd,
};

export const labelEndSyntax: Extension = {
  text: { [codes.rightSquareBracket]: labelEndBeforeBrackets },
  disable: { null: ["labelEnd"] },
};

export function remarkLabelEnd(this: Processor): void {
  const data = this.data();
  data.micromarkExtensions ??= [];
  data.micromarkExtensions.push(labelEndSyntax);
}

function tokenizeBracketsOfText(effects: Effects, ok: State, nok: State): State {
  let blank = true;
  return (code) => {
    if (code !== codes.leftSquareBracket) return nok(code);
    effects.enter(types.data);
    effects.consume(code);
    return (first) => (first === codes.rightSquareBracket ? nok(first) : inside(first));
  };

  function inside(code: Code): State | undefined {
    const closed = code === codes.rightSquareBracket;
    if (closed && !blank) return nok(code);
    if (closed || code === codes.eof || code === codes.leftSquareBracket) {
      effects.exit(types.data);
      return ok(code);
    }
    blank &&= markdownLineEndingOrSpace(code);
    effects.consume(code);
    return code === codes.backslash ? escaped : inside;
  }

  function escaped(code: Code): State | undefined {
    if (
      code !== codes.leftSquareBracket &&
      code !== codes.backslash &&
      code !== codes.rightSquareBracket
    ) {
      return inside(code);
    }
    effects.consume(code);
    return inside;
  }
}

function tokenizeLabelEnd(this: TokenizeContext, effects: Effects, ok: State, nok: State): State {
  let beforeText = false;
  let refused = false;
  const standing = (code: Code): Code => (beforeText ? codes.leftSquareBracket : code);
  const close = labelEnd.tokenize.call(
    this,
    effects,
    (code) => ok(standing(code)),
    (code) => {
      refused = true;
      return nok(standing(code));
    }
  );
  return (bracket) => {
    const after = close(bracket);
    if (refused || after === undefined) return after;
    return effects.check(
      bracketsOfText,
      () => {
        beforeText = true;
        return after(codes.eof);
      },
      after
    );
  };
}
