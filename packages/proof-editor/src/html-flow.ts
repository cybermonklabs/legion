/*
 * `htmlFlowStrict`, the HTML (flow) construct, copied from micromark-core-commonmark 2.0.3
 * (`dev/lib/html-flow.js`), which exports its own `htmlFlow` but gives no way to change this one
 * reading. `./html-blocks` registers it in place of upstream's, under
 * `codes.lessThan`, with upstream's disabled by name.
 *
 * One line differs, in `tagName`, where a complete tag (an HTML block of kind 7) is found:
 *
 *     // upstream
 *     return self.interrupt && !self.parser.lazy[self.now().line]
 *     // here
 *     return self.interrupt
 *
 * so a kind-7 block never opens while interrupting, on a lazy line as on any other. CommonMark
 * forbids a type-7 block from interrupting a paragraph at all, and goldmark, which the Dispatch
 * server reads documents with, obeys that. Upstream's exception let `<b>` on the continuation line
 * of `> a` open a block, which exits the containers behind the lazy line; milkdown has no node for
 * a block of HTML there, so it dropped the block, its container and the container's text, and a
 * reader saw neither the quote nor the word `a`. The server reads that body as one quoted
 * paragraph of `a ` and the inline HTML `<b>`, which is what this construct now reads too.
 *
 * The rest is a faithful copy: the same states in the same order, the same `resolveTo`,
 * `concrete: true`, and the same `htmlFlow` and `htmlFlowData` token types, so
 * `mdast-util-from-markdown` builds the same `html` nodes from them. The construct's `name` is its
 * own, because micromark skips a construct whose name is listed in `constructs.disable.null` and
 * the registration disables `htmlFlow` by that name. `blankLine` is imported from
 * micromark-core-commonmark, which exports it, rather than copied. The only other edits are
 * TypeScript's, as in `./directive-factories`: the JSDoc `@import` is an `import type`, and the
 * parameters, states, locals and the two partial constructs carry the types their JSDoc names.
 *
 * This follows the container directive's own copy, #2403, in how it is kept.
 *
 * It is under that package's MIT license (its `license` file):
 *
 * (The MIT License)
 *
 * Copyright (c) Titus Wormer <tituswormer@gmail.com>
 *
 * Permission is hereby granted, free of charge, to any person obtaining
 * a copy of this software and associated documentation files (the
 * 'Software'), to deal in the Software without restriction, including
 * without limitation the rights to use, copy, modify, merge, publish,
 * distribute, sublicense, and/or sell copies of the Software, and to
 * permit persons to whom the Software is furnished to do so, subject to
 * the following conditions:
 *
 * The above copyright notice and this permission notice shall be
 * included in all copies or substantial portions of the Software.
 *
 * THE SOFTWARE IS PROVIDED 'AS IS', WITHOUT WARRANTY OF ANY KIND,
 * EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF
 * MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT.
 * IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY
 * CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT,
 * TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE
 * SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.
 */

import { ok as assert } from "devlop";
import { blankLine } from "micromark-core-commonmark";
import {
  asciiAlpha,
  asciiAlphanumeric,
  markdownLineEnding,
  markdownLineEndingOrSpace,
  markdownSpace,
} from "micromark-util-character";
import { htmlBlockNames, htmlRawNames } from "micromark-util-html-tag-name";
import { codes, constants, types } from "micromark-util-symbol";
import type { Code, Construct, Effects, Event, State, TokenizeContext } from "micromark-util-types";

export const htmlFlowStrict: Construct = {
  concrete: true,
  name: "htmlFlowStrict",
  resolveTo: resolveToHtmlFlow,
  tokenize: tokenizeHtmlFlow,
};

const blankLineBefore: Construct = { partial: true, tokenize: tokenizeBlankLineBefore };
const nonLazyContinuationStart: Construct = {
  partial: true,
  tokenize: tokenizeNonLazyContinuationStart,
};

function resolveToHtmlFlow(events: Event[]): Event[] {
  let index = events.length;

  while (index--) {
    if (events[index][0] === "enter" && events[index][1].type === types.htmlFlow) {
      break;
    }
  }

  if (index > 1 && events[index - 2][1].type === types.linePrefix) {
    events[index][1].start = events[index - 2][1].start;
    events[index + 1][1].start = events[index - 2][1].start;
    events.splice(index - 2, 2);
  }

  return events;
}

function tokenizeHtmlFlow(this: TokenizeContext, effects: Effects, ok: State, nok: State): State {
  const self = this;
  let marker: number;
  let closingTag: boolean;
  let buffer: string;
  let index: number;
  let markerB: Code;

  return start;

  function start(code: Code): State | undefined {
    return before(code);
  }

  function before(code: Code): State | undefined {
    assert(code === codes.lessThan, "expected `<`");
    effects.enter(types.htmlFlow);
    effects.enter(types.htmlFlowData);
    effects.consume(code);
    return open;
  }

  function open(code: Code): State | undefined {
    if (code === codes.exclamationMark) {
      effects.consume(code);
      return declarationOpen;
    }

    if (code === codes.slash) {
      effects.consume(code);
      closingTag = true;
      return tagCloseStart;
    }

    if (code === codes.questionMark) {
      effects.consume(code);
      marker = constants.htmlInstruction;
      return self.interrupt ? ok : continuationDeclarationInside;
    }

    if (asciiAlpha(code)) {
      assert(code !== null);
      effects.consume(code);
      buffer = String.fromCharCode(code);
      return tagName;
    }

    return nok(code);
  }

  function declarationOpen(code: Code): State | undefined {
    if (code === codes.dash) {
      effects.consume(code);
      marker = constants.htmlComment;
      return commentOpenInside;
    }

    if (code === codes.leftSquareBracket) {
      effects.consume(code);
      marker = constants.htmlCdata;
      index = 0;
      return cdataOpenInside;
    }

    if (asciiAlpha(code)) {
      effects.consume(code);
      marker = constants.htmlDeclaration;
      return self.interrupt ? ok : continuationDeclarationInside;
    }

    return nok(code);
  }

  function commentOpenInside(code: Code): State | undefined {
    if (code === codes.dash) {
      effects.consume(code);
      return self.interrupt ? ok : continuationDeclarationInside;
    }

    return nok(code);
  }

  function cdataOpenInside(code: Code): State | undefined {
    const value = constants.cdataOpeningString;

    if (code === value.charCodeAt(index++)) {
      effects.consume(code);

      if (index === value.length) {
        return self.interrupt ? ok : continuation;
      }

      return cdataOpenInside;
    }

    return nok(code);
  }

  function tagCloseStart(code: Code): State | undefined {
    if (asciiAlpha(code)) {
      assert(code !== null);
      effects.consume(code);
      buffer = String.fromCharCode(code);
      return tagName;
    }

    return nok(code);
  }

  function tagName(code: Code): State | undefined {
    if (
      code === codes.eof ||
      code === codes.slash ||
      code === codes.greaterThan ||
      markdownLineEndingOrSpace(code)
    ) {
      const slash = code === codes.slash;
      const name = buffer.toLowerCase();

      if (!slash && !closingTag && htmlRawNames.includes(name)) {
        marker = constants.htmlRaw;
        return self.interrupt ? ok(code) : continuation(code);
      }

      if (htmlBlockNames.includes(buffer.toLowerCase())) {
        marker = constants.htmlBasic;

        if (slash) {
          effects.consume(code);
          return basicSelfClosing;
        }

        return self.interrupt ? ok(code) : continuation(code);
      }

      marker = constants.htmlComplete;
      return self.interrupt
        ? nok(code)
        : closingTag
          ? completeClosingTagAfter(code)
          : completeAttributeNameBefore(code);
    }

    if (code === codes.dash || asciiAlphanumeric(code)) {
      effects.consume(code);
      buffer += String.fromCharCode(code);
      return tagName;
    }

    return nok(code);
  }

  function basicSelfClosing(code: Code): State | undefined {
    if (code === codes.greaterThan) {
      effects.consume(code);
      return self.interrupt ? ok : continuation;
    }

    return nok(code);
  }

  function completeClosingTagAfter(code: Code): State | undefined {
    if (markdownSpace(code)) {
      effects.consume(code);
      return completeClosingTagAfter;
    }

    return completeEnd(code);
  }

  function completeAttributeNameBefore(code: Code): State | undefined {
    if (code === codes.slash) {
      effects.consume(code);
      return completeEnd;
    }

    if (code === codes.colon || code === codes.underscore || asciiAlpha(code)) {
      effects.consume(code);
      return completeAttributeName;
    }

    if (markdownSpace(code)) {
      effects.consume(code);
      return completeAttributeNameBefore;
    }

    return completeEnd(code);
  }

  function completeAttributeName(code: Code): State | undefined {
    if (
      code === codes.dash ||
      code === codes.dot ||
      code === codes.colon ||
      code === codes.underscore ||
      asciiAlphanumeric(code)
    ) {
      effects.consume(code);
      return completeAttributeName;
    }

    return completeAttributeNameAfter(code);
  }

  function completeAttributeNameAfter(code: Code): State | undefined {
    if (code === codes.equalsTo) {
      effects.consume(code);
      return completeAttributeValueBefore;
    }

    if (markdownSpace(code)) {
      effects.consume(code);
      return completeAttributeNameAfter;
    }

    return completeAttributeNameBefore(code);
  }

  function completeAttributeValueBefore(code: Code): State | undefined {
    if (
      code === codes.eof ||
      code === codes.lessThan ||
      code === codes.equalsTo ||
      code === codes.greaterThan ||
      code === codes.graveAccent
    ) {
      return nok(code);
    }

    if (code === codes.quotationMark || code === codes.apostrophe) {
      effects.consume(code);
      markerB = code;
      return completeAttributeValueQuoted;
    }

    if (markdownSpace(code)) {
      effects.consume(code);
      return completeAttributeValueBefore;
    }

    return completeAttributeValueUnquoted(code);
  }

  function completeAttributeValueQuoted(code: Code): State | undefined {
    if (code === markerB) {
      effects.consume(code);
      markerB = null;
      return completeAttributeValueQuotedAfter;
    }

    if (code === codes.eof || markdownLineEnding(code)) {
      return nok(code);
    }

    effects.consume(code);
    return completeAttributeValueQuoted;
  }

  function completeAttributeValueUnquoted(code: Code): State | undefined {
    if (
      code === codes.eof ||
      code === codes.quotationMark ||
      code === codes.apostrophe ||
      code === codes.slash ||
      code === codes.lessThan ||
      code === codes.equalsTo ||
      code === codes.greaterThan ||
      code === codes.graveAccent ||
      markdownLineEndingOrSpace(code)
    ) {
      return completeAttributeNameAfter(code);
    }

    effects.consume(code);
    return completeAttributeValueUnquoted;
  }

  function completeAttributeValueQuotedAfter(code: Code): State | undefined {
    if (code === codes.slash || code === codes.greaterThan || markdownSpace(code)) {
      return completeAttributeNameBefore(code);
    }

    return nok(code);
  }

  function completeEnd(code: Code): State | undefined {
    if (code === codes.greaterThan) {
      effects.consume(code);
      return completeAfter;
    }

    return nok(code);
  }

  function completeAfter(code: Code): State | undefined {
    if (code === codes.eof || markdownLineEnding(code)) {
      return continuation(code);
    }

    if (markdownSpace(code)) {
      effects.consume(code);
      return completeAfter;
    }

    return nok(code);
  }

  function continuation(code: Code): State | undefined {
    if (code === codes.dash && marker === constants.htmlComment) {
      effects.consume(code);
      return continuationCommentInside;
    }

    if (code === codes.lessThan && marker === constants.htmlRaw) {
      effects.consume(code);
      return continuationRawTagOpen;
    }

    if (code === codes.greaterThan && marker === constants.htmlDeclaration) {
      effects.consume(code);
      return continuationClose;
    }

    if (code === codes.questionMark && marker === constants.htmlInstruction) {
      effects.consume(code);
      return continuationDeclarationInside;
    }

    if (code === codes.rightSquareBracket && marker === constants.htmlCdata) {
      effects.consume(code);
      return continuationCdataInside;
    }

    if (
      markdownLineEnding(code) &&
      (marker === constants.htmlBasic || marker === constants.htmlComplete)
    ) {
      effects.exit(types.htmlFlowData);
      return effects.check(blankLineBefore, continuationAfter, continuationStart)(code);
    }

    if (code === codes.eof || markdownLineEnding(code)) {
      effects.exit(types.htmlFlowData);
      return continuationStart(code);
    }

    effects.consume(code);
    return continuation;
  }

  function continuationStart(code: Code): State | undefined {
    return effects.check(
      nonLazyContinuationStart,
      continuationStartNonLazy,
      continuationAfter
    )(code);
  }

  function continuationStartNonLazy(code: Code): State | undefined {
    assert(markdownLineEnding(code));
    effects.enter(types.lineEnding);
    effects.consume(code);
    effects.exit(types.lineEnding);
    return continuationBefore;
  }

  function continuationBefore(code: Code): State | undefined {
    if (code === codes.eof || markdownLineEnding(code)) {
      return continuationStart(code);
    }

    effects.enter(types.htmlFlowData);
    return continuation(code);
  }

  function continuationCommentInside(code: Code): State | undefined {
    if (code === codes.dash) {
      effects.consume(code);
      return continuationDeclarationInside;
    }

    return continuation(code);
  }

  function continuationRawTagOpen(code: Code): State | undefined {
    if (code === codes.slash) {
      effects.consume(code);
      buffer = "";
      return continuationRawEndTag;
    }

    return continuation(code);
  }

  function continuationRawEndTag(code: Code): State | undefined {
    if (code === codes.greaterThan) {
      const name = buffer.toLowerCase();

      if (htmlRawNames.includes(name)) {
        effects.consume(code);
        return continuationClose;
      }

      return continuation(code);
    }

    if (asciiAlpha(code) && buffer.length < constants.htmlRawSizeMax) {
      assert(code !== null);
      effects.consume(code);
      buffer += String.fromCharCode(code);
      return continuationRawEndTag;
    }

    return continuation(code);
  }

  function continuationCdataInside(code: Code): State | undefined {
    if (code === codes.rightSquareBracket) {
      effects.consume(code);
      return continuationDeclarationInside;
    }

    return continuation(code);
  }

  function continuationDeclarationInside(code: Code): State | undefined {
    if (code === codes.greaterThan) {
      effects.consume(code);
      return continuationClose;
    }

    if (code === codes.dash && marker === constants.htmlComment) {
      effects.consume(code);
      return continuationDeclarationInside;
    }

    return continuation(code);
  }

  function continuationClose(code: Code): State | undefined {
    if (code === codes.eof || markdownLineEnding(code)) {
      effects.exit(types.htmlFlowData);
      return continuationAfter(code);
    }

    effects.consume(code);
    return continuationClose;
  }

  function continuationAfter(code: Code): State | undefined {
    effects.exit(types.htmlFlow);
    return ok(code);
  }
}

function tokenizeNonLazyContinuationStart(
  this: TokenizeContext,
  effects: Effects,
  ok: State,
  nok: State
): State {
  const self = this;

  return start;

  function start(code: Code): State | undefined {
    if (markdownLineEnding(code)) {
      effects.enter(types.lineEnding);
      effects.consume(code);
      effects.exit(types.lineEnding);
      return after;
    }

    return nok(code);
  }

  function after(code: Code): State | undefined {
    return self.parser.lazy[self.now().line] ? nok(code) : ok(code);
  }
}

function tokenizeBlankLineBefore(effects: Effects, ok: State, nok: State): State {
  return start;

  function start(code: Code): State | undefined {
    assert(markdownLineEnding(code), "expected a line ending");
    effects.enter(types.lineEnding);
    effects.consume(code);
    effects.exit(types.lineEnding);
    return effects.attempt(blankLine, ok, nok);
  }
}
