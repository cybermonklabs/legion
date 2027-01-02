import type { Node as ProseMirrorNode, Schema } from "@milkdown/prose/model";
import { blockIdOf } from "../editor/schema/block-ids.js";
import type { ServerText } from "../server-text.js";
import { givenDocument } from "./given.js";
import type { Range } from "./matches.js";
import type {
  BlockPath,
  Cause,
  Change,
  EditRequest,
  Guard,
  Need,
  Place,
  Put,
  Refusal,
  Span,
  Step,
} from "./messages.js";
import {
  Gap,
  givenThrough,
  movedSeats,
  notGivenIn,
  type PlacedNodes,
  replacedBlocks,
  type Seats,
} from "./seats.js";

export class EditRefused extends Error {
  readonly refusal: Refusal;

  constructor(refusal: Refusal) {
    super(refusal.kind);
    this.refusal = refusal;
  }
}

export class Lacking extends Error {
  readonly needs: readonly [Need, ...Need[]];

  constructor(...needs: readonly [Need, ...Need[]]) {
    super("the edit lacks a part of the document");
    this.needs = needs;
  }
}

export type Rule<C extends Change> = (run: Run, change: C) => Step;

export function invalidOp(field: string, reason = "", cause?: Cause): EditRefused {
  return new EditRefused({ kind: "invalid op", field, reason, ...(cause && { cause }) });
}

export interface HeldBlock {
  readonly node: ProseMirrorNode;
  readonly pos: number;
}

function timesHeld(doc: ProseMirrorNode, id: string): number {
  let times = 0;
  doc.descendants((node) => {
    if (blockIdOf(node) === id) times++;
    return !node.isTextblock;
  });
  return times;
}

export function putOf({ where, nodes }: PlacedNodes): Put {
  return { where, nodes: nodes.map((node) => node.toJSON()) };
}

export class Run {
  readonly request: EditRequest;
  readonly text: ServerText;
  readonly schema: Schema;
  readonly start: ProseMirrorNode;
  readonly markdown: ReadonlyMap<ProseMirrorNode, string>;
  readonly whole: boolean;
  readonly wrote = new Set<string>();
  readonly spent = { elements: 0, cells: 0, tables: 0 };
  guard: Guard = {};
  read: readonly ProseMirrorNode[] | undefined;
  labels: readonly string[] = [];
  deferred: (() => void) | undefined;
  #doc: ProseMirrorNode;
  #seats: Seats;
  readonly #startSeats: Seats;
  #minted = 0;

  constructor(text: ServerText, request: EditRequest) {
    this.text = text;
    this.request = request;
    this.schema = text.editor.schema;
    const given = givenDocument(this.schema, request);
    this.start = given.doc;
    this.markdown = given.markdown;
    this.whole = given.whole;
    this.#doc = given.doc;
    this.#seats = given.seats;
    this.#startSeats = given.seats;
  }

  get doc(): ProseMirrorNode {
    return this.#doc;
  }

  settledTo(doc: ProseMirrorNode): readonly PlacedNodes[] {
    return replacedBlocks([this.start, this.#startSeats], [doc, this.#seats]);
  }

  get idsLacking(): number | undefined {
    return this.#minted > this.request.freshIds.length ? this.#minted : undefined;
  }

  freshId(): string {
    const id = this.request.freshIds[this.#minted] ?? `a fresh id ${this.#minted}`;
    this.#minted++;
    return id;
  }

  begin(): void {
    this.guard = {};
    this.read = undefined;
    this.deferred = undefined;
  }

  #timesNotGiven(id: string): number {
    if (this.whole) return 0;
    const held = Object.hasOwn(this.request.heldIds, id) ? this.request.heldIds[id] : undefined;
    if (held === undefined) throw new Lacking({ is: "count of ids", ids: [id] });
    return held - timesHeld(this.start, id);
  }

  holds(id: string): boolean {
    return this.#timesNotGiven(id) > 0 || timesHeld(this.#doc, id) > 0;
  }

  edge(side: "start" | "end"): number {
    const { at, count = 0 } = this.#seats;
    const seat = side === "start" ? 0 : count - 1;
    if (count > 0 && !at.includes(seat)) throw this.#lacksSeat(seat);
    return side === "start" ? 0 : this.#doc.content.size;
  }

  block(id: string): HeldBlock | undefined {
    if (this.#timesNotGiven(id) > 0) throw new Lacking({ is: "document" });
    let found: HeldBlock | undefined;
    this.#doc.descendants((node, pos) => {
      if (found === undefined && blockIdOf(node) === id) found = { node, pos };
      return found === undefined && !node.isTextblock;
    });
    return found;
  }

  seatsAt(pos: number): Seats | undefined {
    const $pos = this.#doc.resolve(pos);
    let seats: Seats | undefined = this.#seats;
    for (let depth = 0; depth <= $pos.depth; depth++) seats = seats?.inside.get($pos.index(depth));
    return seats;
  }

  pathTo(pos: number): BlockPath {
    const $pos = this.#doc.resolve(pos);
    const path: number[] = [];
    let seats: Seats | undefined = this.#seats;
    for (let depth = 0; depth <= $pos.depth; depth++) {
      const index = $pos.index(depth);
      path.push(seats?.at[index] ?? index);
      seats = seats?.inside.get(index);
    }
    return path as unknown as BlockPath;
  }

  spanOf(from: number, to: number): Span {
    const $from = this.#doc.resolve(from);
    const path: number[] = [];
    let start = 0;
    let seats: Seats | undefined = this.#seats;
    for (let depth = 0; seats !== undefined && depth <= $from.depth; depth++) {
      const index = $from.index(depth);
      path.push(seats.at[index]);
      start = $from.posAtIndex(index, depth);
      seats = seats.inside.get(index);
    }
    const block = path as unknown as BlockPath;
    return { from: { block, offset: from - start }, to: { block, offset: to - start } };
  }

  rangesOf(spans: readonly Span[]): readonly Range[] {
    const given = new Set(this.#startSeats.at);
    const lacking = new Set<number>();
    for (const { from, to } of spans) {
      for (let [seat] = from.block; seat <= to.block[0]; seat++) {
        if (!given.has(seat) || !this.givenWhole(seat)) lacking.add(seat);
      }
    }
    if (lacking.size > 0) {
      throw new Lacking({ is: "blocks", at: [...lacking].sort((one, other) => one - other) });
    }
    return spans.map(({ from, to }) => ({
      from: this.#positionOf(from),
      to: this.#positionOf(to),
    }));
  }

  #positionOf({ block: [seat, ...path], offset }: Place): number {
    let $at = this.#doc.resolve(0);
    for (const index of [this.#seats.at.indexOf(seat), ...path]) {
      $at = this.#doc.resolve($at.posAtIndex(index) + 1);
    }
    return $at.pos - 1 + offset;
  }

  givenThrough(from: number, to: number): boolean {
    return this.whole || givenThrough(this.#doc, this.#seats, from, to);
  }

  childCount(pos: number | undefined): number {
    const seats = pos === undefined ? this.#seats : this.seatsAt(pos);
    if (seats === undefined) return (this.#doc.nodeAt(pos as number) as ProseMirrorNode).childCount;
    if (seats.count !== undefined) return seats.count;
    throw this.lacksBlockAt(pos as number);
  }

  get holdsEachBlock(): boolean {
    return this.childCount(undefined) === this.#doc.childCount;
  }

  lacksBlockAt(pos: number): Lacking {
    return this.#lacksSeat(this.#seats.at[this.#doc.resolve(pos).index(0)]);
  }

  requireNoGapAt(index: number): void {
    const { at } = this.#seats;
    const isInside = index > 0 && index < at.length;
    if (isInside && at[index] !== at[index - 1] + 1) throw this.#lacksSeat(at[index - 1] + 1);
  }

  #lacksSeat(seat: number): Lacking {
    const { at, was } = this.#seats;
    const index = at.indexOf(seat);
    const before = at.filter((own) => own < seat).length;
    const block = index === -1 ? notGivenIn(this.#startSeats)[seat - before] : was[index];
    return new Lacking(block === undefined ? { is: "document" } : { is: "blocks", at: [block] });
  }

  step(next: ProseMirrorNode, deleted?: Step["deleted"]): Step {
    const { puts, seats } = this.#given(() => movedSeats(this.#doc, next, { seats: this.#seats }));
    this.#doc = next;
    this.#seats = seats;
    const read = this.read?.map((node) => node.toJSON());
    return {
      guard: this.guard,
      ...(deleted && { deleted }),
      ...(read && { read }),
      put: puts.map(putOf),
    };
  }

  givenWhole(seat: number): boolean {
    return !this.#startSeats.inside.has(this.#startSeats.at.indexOf(seat));
  }

  givenAt(seat: number): ProseMirrorNode {
    return this.start.child(this.#startSeats.at.indexOf(seat));
  }

  #given<T>(compare: () => T): T {
    try {
      return compare();
    } catch (error) {
      if (error instanceof Gap) throw this.#lacksSeat(error.seat);
      throw error;
    }
  }
}
