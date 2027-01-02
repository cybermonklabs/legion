import type { DocumentJSON } from "@legion/contracts/dispatch-editor-text";
import { Fragment, type Node as ProseMirrorNode, type Schema } from "@milkdown/prose/model";
import { documentFromJSON } from "../document-json.js";
import type { EditRequest, GivenPart, Unit } from "./messages.js";
import type { Seats } from "./seats.js";

interface Seat {
  readonly at: number;
  readonly node: ProseMirrorNode;
  readonly held?: HeldUnits;
}

interface HeldUnits {
  count: number | undefined;
  readonly seats: Seat[];
}

export interface GivenDocument {
  readonly doc: ProseMirrorNode;
  readonly seats: Seats;
  readonly markdown: ReadonlyMap<ProseMirrorNode, string>;
  readonly whole: boolean;
}

function add(held: HeldUnits, seat: Seat): void {
  const last = held.seats.at(-1);
  const end = held.count ?? Number.POSITIVE_INFINITY;
  if (!Number.isInteger(seat.at) || seat.at <= (last?.at ?? -1) || seat.at >= end) {
    throw new RangeError("the given blocks do not stand in the order of their document");
  }
  held.seats.push(seat);
}

function filled({ node, held }: Seat): { readonly node: ProseMirrorNode; readonly seats?: Seats } {
  if (held === undefined) return { node };
  const inside = new Map<number, Seats>();
  const children = held.seats.map((seat, index) => {
    const own = filled(seat);
    if (own.seats !== undefined) inside.set(index, own.seats);
    return own.node;
  });
  const at = held.seats.map((seat) => seat.at);
  return {
    node: node.copy(Fragment.fromArray(children)),
    seats: { at, was: at, count: held.count, inside },
  };
}

export function givenDocument(schema: Schema, request: EditRequest): GivenDocument {
  const markdown = new Map<ProseMirrorNode, string>();
  const nodeOf = (json: DocumentJSON) => documentFromJSON(schema, json);
  const unitOf = (unit: Unit): Seat => {
    const node = nodeOf(unit.node);
    if (unit.markdown !== undefined) markdown.set(node, unit.markdown);
    return { at: unit.at, node };
  };
  const top: HeldUnits = { count: request.blockCount, seats: [] };
  const addPart = ({ of, count, children }: GivenPart) => {
    let held = top;
    for (const { at, around } of of) {
      const last = held.seats.at(-1);
      if (last?.at === at && last.held !== undefined) {
        held = last.held;
        continue;
      }
      const inside: HeldUnits = { count: undefined, seats: [] };
      add(held, { at, node: nodeOf(around), held: inside });
      held = inside;
    }
    held.count = count;
    for (const unit of children) add(held, unitOf(unit));
  };
  for (const given of request.given) {
    if (given.is === "block") add(top, unitOf(given.unit));
    else if (given.is === "part") addPart(given);
    else throw new TypeError("no rule takes some words of a paragraph yet");
  }
  const { node: doc, seats } = filled({ at: 0, node: schema.topNodeType.create(), held: top });
  return {
    doc,
    seats: seats as Seats,
    markdown,
    whole:
      request.given.length === request.blockCount &&
      request.given.every(({ is }) => is === "block"),
  };
}
