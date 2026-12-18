/**
 * The pending records of a move in two transactions, which a page keeps between transactions for
 * the carry of structural edits (./structural-carry.ts), so the paste of a cut carries the page's
 * text the cut took. The page settles each plan `planCarry` returns into them (`settle`). They read
 * the time from the `now` they are given and hold each record for 60 s: the paste of a cut that
 * arrives later is left alone, as at `main`. They hold at most 200 records; a record dropped at
 * that bound, and one that ages out, goes with a `console.warn` line.
 */

import type { CarryPlan, PendingMoveRecord, PendingMoves } from "./structural-carry-types";

/** How long a pending record of a cut waits for its paste. */
export const PENDING_MOVE_WINDOW_MS = 60_000;
/** How many pending records the page keeps. */
export const PENDING_MOVE_BOUND = 200;

/** A pending record and when the page kept it. */
interface Kept {
  readonly record: PendingMoveRecord;
  readonly at: number;
}

/**
 * The page's pending records of moves in two transactions, by the block id of their unit: what
 * a remote cut took from the page, kept until a paste brings the unit back. At most 200, each
 * for 60 s.
 */
export class PendingMoveStore implements PendingMoves {
  /** Oldest first. */
  private readonly records = new Map<string, Kept>();
  private readonly containers = new Map<string, number>();

  constructor(private readonly now: () => number) {}

  get size(): number {
    this.prune();
    return this.records.size;
  }

  hasBlockId(blockId: string): boolean {
    this.prune();
    return this.records.has(blockId) || this.containers.has(blockId);
  }

  record(unitBlockId: string): PendingMoveRecord | undefined {
    this.prune();
    return this.records.get(unitBlockId)?.record;
  }

  /** Drops each record older than 60 s, with a `console.warn` line for each. */
  prune(): void {
    const now = this.now();
    for (const [unitBlockId, { at }] of this.records) {
      if (now - at < PENDING_MOVE_WINDOW_MS) break;
      this.drop(unitBlockId);
      console.warn(
        `structural carry: dropped a pending move record older than ${PENDING_MOVE_WINDOW_MS / 1000} s; a paste of its unit is no longer carried`
      );
    }
  }

  /**
   * Settles what `plan` says of the pending records: drops those its paste took, then keeps the
   * new ones, a record of a unit kept again replacing the older one. Past 200 records it drops
   * the oldest, with a `console.warn` line for each.
   */
  settle(plan: Pick<CarryPlan, "pending" | "taken">): void {
    this.prune();
    for (const unitBlockId of plan.taken) this.drop(unitBlockId);
    const at = this.now();
    for (const record of plan.pending) {
      this.drop(record.unitBlockId);
      this.records.set(record.unitBlockId, { at, record });
      this.containers.set(
        record.containerBlockId,
        (this.containers.get(record.containerBlockId) ?? 0) + 1
      );
    }
    for (const [unitBlockId] of this.records) {
      if (this.records.size <= PENDING_MOVE_BOUND) break;
      this.drop(unitBlockId);
      console.warn(
        `structural carry: dropped the oldest pending move record at the bound of ${PENDING_MOVE_BOUND} records; a paste of its unit is no longer carried`
      );
    }
  }

  private drop(unitBlockId: string): void {
    const kept = this.records.get(unitBlockId);
    if (kept === undefined) return;
    this.records.delete(unitBlockId);
    const { containerBlockId } = kept.record;
    const count = (this.containers.get(containerBlockId) ?? 1) - 1;
    if (count === 0) this.containers.delete(containerBlockId);
    else this.containers.set(containerBlockId, count);
  }
}
