/**
 * The attention rules of the two readers a document holding a formula is written for, Goldmark
 * and micromark: the class each gives a character beside a delimiter run, whether a run of `*`,
 * `_` or `~` between two sides can open and close, and whether a numeric reference names its
 * character. They read characters and sides alone, never a tree, and keep no state:
 * `./fused-delimiter-runs` walks the writer's tree and plans its references and markers with them.
 * Go's writer holds the same rules (packages/envoy/internal/dispatch/pmdoc/attention_markers.go).
 */
import {
  markdownLineEndingOrSpace,
  unicodePunctuation,
  unicodeWhitespace,
} from "micromark-util-character";

/** The classes an attention run's flanking reads beside it; Go's attentionClass. */
export const letter = 0;
export const space = 1;
export const punctuation = 2;

/** What stands beside a run: its class to each reader, and whether it is syntax that widens it. */
export interface Side {
  goldmark: number;
  micromark: number;
  marker: boolean;
  known: boolean;
  /** A text's own character, unreferenced. */
  character?: string;
}

// Goldmark's IsPunctRune and IsSpaceRune classify the whole code point, not a UTF-16 unit.
const goldmarkSpace = /\p{White_Space}/u;
const goldmarkPunctuation = /[\p{P}\p{S}]/u;

/** Goldmark's class of the whole code point; Go's goldmarkClass. */
export function goldmarkClass(character: string): number {
  if (goldmarkSpace.test(character)) return space;
  if (goldmarkPunctuation.test(character)) return punctuation;
  return letter;
}

/** micromark's classifyCharacter of one UTF-16 unit, a surrogate a letter; Go's micromarkClass. */
export function micromarkClass(character: string): number {
  const code = character.charCodeAt(0);
  if (markdownLineEndingOrSpace(code) || unicodeWhitespace(code)) return space;
  if (unicodePunctuation(code)) return punctuation;
  return letter;
}

/**
 * Whether a run of `marker` between `beside` and `after` can open where `opens` and close where
 * `closes`, in `reader`'s classes, as micromark's attention judges it: by its flanking, widened by
 * mark syntax of `*`, `_` or `~` on either side for a `*` or `_` run, never for a strikethrough's
 * `~` run, and for `_`, which opens only with no letter before it, or where it cannot close, and
 * closes only with no letter after it, or where it cannot open. Go's attentionRunHolds, which its
 * editorRules reader shares.
 */
export function runHolds(
  marker: string,
  opens: boolean,
  closes: boolean,
  beside: Side,
  after: Side,
  reader: "goldmark" | "micromark"
): boolean {
  const left = beside[reader];
  const right = after[reader];
  const widens = marker !== "~";
  let open =
    (right !== space && (right !== punctuation || left !== letter)) || (widens && after.marker);
  let close =
    (left !== space && (left !== punctuation || right !== letter)) || (widens && beside.marker);
  if (marker === "_") {
    [open, close] = [open && (left !== letter || !close), close && (right !== letter || !open)];
  }
  return (!opens || open) && (!closes || close);
}

/**
 * Whether a numeric reference to `character` reads back as it: Go's numericReferenceCharacter and
 * micromark's decodeNumericCharacterReference both decode a C0 control other than tab, line feed,
 * form feed and carriage return, U+007F to U+009F, a surrogate, a noncharacter and a code past
 * U+10FFFF to U+FFFD. This is that rule, clause for clause.
 */
export function losslessReference(character: string): boolean {
  const code = character.codePointAt(0) ?? 0;
  return !(
    code < 9 ||
    code === 11 ||
    (code > 13 && code < 32) ||
    (code > 126 && code < 160) ||
    (code > 55295 && code < 57344) ||
    (code > 64975 && code < 65008) ||
    (code & 0xffff) === 0xffff ||
    (code & 0xffff) === 0xfffe ||
    code > 0x10ffff
  );
}
