import { maxDirectiveNesting } from "./directive-container";

/**
 * Refuses a typed opener the tokenizer left as paragraph text at its nesting bound. Only spaces
 * and tabs can indent an opener (./directive-container.ts); other leading whitespace, such as a
 * no-break space, is text, not indentation. Keep the source line here, before trimStart erases
 * that distinction for the other directive refusals.
 */
export function typedDirectiveNestingReason(line: string, directives: number): string | undefined {
  if (directives < maxDirectiveNesting) return undefined;
  const text = line.trimStart();
  if (!/^:::[A-Za-z0-9_-]+\{.*\}$/.test(text)) {
    return undefined;
  }
  // The source guard splits at LF; a CR in its trimmed prefix starts a tokenizer line too.
  const prefix = line.slice(0, line.length - text.length);
  if (!/^[\t ]*$/.test(prefix.slice(prefix.lastIndexOf("\r") + 1))) return undefined;
  return `a typed block opens inside ${maxDirectiveNesting} typed blocks; a document nests at most ${maxDirectiveNesting} typed blocks`;
}
