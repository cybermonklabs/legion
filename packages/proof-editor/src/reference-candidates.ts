import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import {
  type OfferedReference,
  type ReferenceTitles,
  readsReferences,
  type TextblockCandidate,
  textblockCandidates,
} from "./reference-titles";

export function candidatesBetween(
  doc: ProseMirrorNode,
  from: number,
  to: number,
  scan: ReferenceTitles["scan"]
): TextblockCandidate[] {
  const found: TextblockCandidate[] = [];
  doc.nodesBetween(from, to, (node, pos) => {
    if (!node.isTextblock) return true;
    if (readsReferences(node)) {
      for (const candidate of textblockCandidates(node, scan)) {
        found.push({ ...candidate, end: pos + 1 + candidate.end, start: pos + 1 + candidate.start });
      }
    }
    return false;
  });
  return found;
}

export function offeredKeys(
  found: Iterable<OfferedReference>,
  previous: readonly OfferedReference[]
): readonly OfferedReference[] {
  const seen = new Set<string>();
  const keys: OfferedReference[] = [];
  for (const { key, mention } of found) {
    const id = `${mention ? 1 : 0}${key}`;
    if (seen.has(id)) continue;
    seen.add(id);
    keys.push({ key, mention });
  }
  keys.sort((left, right) =>
    left.key === right.key
      ? Number(left.mention) - Number(right.mention)
      : left.key < right.key
        ? -1
        : 1
  );
  const same =
    keys.length === previous.length &&
    keys.every(
      (offered, index) =>
        offered.key === previous[index]?.key && offered.mention === previous[index]?.mention
    );
  return same ? previous : keys;
}
