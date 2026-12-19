// The decode of an architecture note's depends_on edges that the driver of architecture-kinds.sh
// (scripts/e2e/architecture-kinds.ts) holds Dispatch's answers to. It reads a note's front matter
// itself, with Bun's YAML parser rather than the server's (notes.Parse).

/** What an edge reads as where its note writes no kind for it, or an answer carries none. */
export const noKind = "-";

/** The depends_on edges the front matter of `file` writes, decoded with Bun's YAML parser: a
 *  mapping of each target to its kind, or the list form of the commit before the kinds, each of
 *  whose edges has no kind. A note with no depends_on, or a null one, has no edge. As notes.Parse
 *  does, it passes over one byte order mark the note starts with; a second mark is the first line's
 *  text, so a note behind two opens no front matter. A note that opens with no front matter, has
 *  an unclosed block, holds front matter that is not valid YAML, or whose depends_on is neither
 *  form, throws naming `file`. */
export function edgesOf(file: string, text: string): Map<string, string> {
  if (!/^\uFEFF?---\r?(?:\n|$)/.test(text)) throw new Error(`${file} opens with no front matter`);
  const front = /^\uFEFF?---\r?\n((?:[^\n]*\n)*?)---\r?(?:\n|$)/.exec(text);
  if (front === null) throw new Error(`${file} has unclosed front matter (no closing --- line)`);
  let fields: unknown;
  try {
    fields = Bun.YAML.parse(front[1] ?? "");
  } catch (error) {
    throw new Error(`the front matter of ${file}: ${error}`);
  }
  const written =
    typeof fields === "object" && fields !== null && !Array.isArray(fields)
      ? (fields as Record<string, unknown>).depends_on
      : undefined;
  const edges = new Map<string, string>();
  if (written === undefined || written === null) return edges;
  if (Array.isArray(written)) {
    for (const target of written) edges.set(String(target), noKind);
    return edges;
  }
  if (typeof written === "object") {
    for (const [target, kind] of Object.entries(written)) {
      edges.set(target, kind === null || kind === "" ? noKind : String(kind));
    }
    return edges;
  }
  throw new Error(
    `${file} writes depends_on as ${JSON.stringify(written)}, neither a mapping of each target to its kind nor a list`
  );
}
