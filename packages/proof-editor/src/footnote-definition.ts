/*
 * Upstream continues a footnote definition where the last event is an indentation of four columns.
 * The last event of a definition right inside another can be the outer one's indentation, and the
 * inner one then takes every block after it.
 */
import { blankLine } from "micromark-core-commonmark";
import { gfmFootnote } from "micromark-extension-gfm-footnote";
import { codes } from "micromark-util-symbol";
import type { Construct, Effects, Extension, State, TokenizeContext } from "micromark-util-types";
import type { Processor } from "unified";

const [definition] = [gfmFootnote().document?.[codes.leftSquareBracket] ?? []].flat();

const ownIndentDefinition: Construct = {
  ...definition,
  name: "ownIndentFootnoteDefinition",
  continuation: { ...definition.continuation, tokenize: tokenizeContinuation },
};

const footnoteDefinitionSyntax: Extension = {
  document: { [codes.leftSquareBracket]: ownIndentDefinition },
  disable: { null: ["gfmFootnoteDefinition"] },
};

export function remarkFootnoteDefinition(this: Processor): void {
  const data = this.data();
  data.micromarkExtensions ??= [];
  data.micromarkExtensions.push(footnoteDefinitionSyntax);
}

function tokenizeContinuation(
  this: TokenizeContext,
  effects: Effects,
  ok: State,
  nok: State
): State {
  const entryLength = this.events.length;
  const indented: State = (code) => (this.events.length > entryLength ? ok(code) : nok(code));
  const upstream = definition.continuation?.tokenize.call(this, effects, indented, nok);
  return effects.check(blankLine, ok, upstream);
}
