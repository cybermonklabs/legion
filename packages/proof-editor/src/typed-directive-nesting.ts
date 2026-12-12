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
  const prefix = line.slice(0, line.length - text.length);
  if (!/^[\t ]*$/.test(prefix)) return undefined;
  return `a typed block opens inside ${maxDirectiveNesting} typed blocks; a document nests at most ${maxDirectiveNesting} typed blocks`;
}
