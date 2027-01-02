import { checkDivision, type Division, type DivisionPart, type Facts } from "./model";

export const NOT_PLACED_YET = "not-placed-yet";

export function appendNotPlaced(
  parts: DivisionPart[],
  ids: Iterable<string>,
  names: string[] = []
) {
  const previous = parts.find((part) => part.id === NOT_PLACED_YET);
  const pieces = [...new Set([...(previous?.pieces ?? []), ...ids])].sort();
  const shown = [...new Set(names)].sort();
  const note =
    shown.length === pieces.length &&
    shown.length > 0 &&
    shown.length <= 4 &&
    shown.join(", ").length <= 80
      ? shown.join(", ")
      : pieces.length
        ? `${pieces.length} unplaced ${pieces.length === 1 ? "box" : "boxes"}. Open this box to see all.`
        : "Boxes with no placement in this division.";
  if (previous) {
    previous.pieces = pieces;
    if (shown.length) previous.note = note;
  } else parts.push({ id: NOT_PLACED_YET, name: "Not placed yet", in: null, pieces, note });
}

export function placeUnassigned(facts: Facts, division: Division): Division {
  const reviewed = {
    ...division,
    parts: division.parts.filter((part) => part.id !== NOT_PLACED_YET),
  };
  const { target, emptyPatterns } = checkDivision(facts, reviewed);
  const empty = new Set(emptyPatterns.map(({ part, pattern }) => `${part}\0${pattern}`));
  const pieces = (id: string, paths: string[]) =>
    paths.filter((path) => !empty.has(`${id}\0${path}`));
  const next: Division = {
    ...reviewed,
    parts: reviewed.parts.map((part) => ({ ...part, pieces: pieces(part.id, part.pieces) })),
    not_placed: reviewed.not_placed.map((group, i) => ({
      ...group,
      pieces: pieces(`np:${i}`, group.pieces),
    })),
  };
  const unmatched = new Set(facts.nodes.filter(({ id }) => !target.has(id)).map(({ id }) => id));
  const pending = facts.nodes.filter(
    ({ id, parent }) => unmatched.has(id) && (!parent || !unmatched.has(parent))
  );
  if (pending.length)
    appendNotPlaced(
      next.parts,
      pending.map(({ id }) => id),
      pending.map(({ name }) => name)
    );
  return next;
}
