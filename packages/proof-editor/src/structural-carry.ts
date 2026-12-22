/**
 * The carry of a structural edit: what a remote transaction took from this page's own text, and
 * where it goes.
 *
 * A header-row delete, a Tab, a Shift-Tab, a move of an item or a list retype replaces a table
 * row or a list item by a copy that keeps the block ids of the elements it copies. The copy holds
 * what its writer had seen, so text this page typed that the writer had not seen is deleted with
 * the old element. `planCarry` reads, inside `afterTransaction` and so before Yjs collects the
 * deleted content (yjs `Transaction.js`, `cleanupTransactions`), which of this page's own items the
 * transaction deleted, and plans where each lost run goes in the live element that holds the same
 * block id. It judges what the writer saw by the copy, never by the incoming delete set: a room
 * re-encodes a delete over every child it holds, so the bytes a page receives name its text
 * whether or not the writer saw it.
 *
 * The page writes the plan itself (inserts as a ProseMirror transaction, deletes by item id) in a
 * transaction of its own after this one ends; this module only reads. A plan made before the
 * page wrote an earlier plan's deletes reads those deletes as made. The books it reads between
 * transactions are kept by ./structural-carry-log.ts, the log of the page's deliberate deletes,
 * and ./structural-carry-pending.ts, the pending records of a move in two transactions. What the
 * transaction replaced, and the live element that holds each replaced element's block id after
 * it, is read by ./structural-carry-units.ts, through the Yjs reads of
 * ./structural-carry-read.ts and ./structural-carry-target.ts; the token alignment it runs on what
 * it read is ./structural-carry-alignment.ts, and the spare letters of a copy are counted by
 * ./structural-carry-spare.ts. The data these modules share, and the work the tests count, are
 * in ./structural-carry-types.ts.
 */

import * as Y from "yjs";
import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";
import { type ItemId, type ItemRange, ItemRangeSet, itemKey } from "./item-ranges";
import { absentCandidate, absentNodes } from "./structural-carry-absent";
import {
  ALIGNMENT_BOUND,
  alignTokens,
  alignTokensBanded,
  copyOptions,
  explainLogged,
  inCopy,
  type TargetToken,
} from "./structural-carry-alignment";
import {
  appendNode,
  blockIdBefore,
  collectedArrived,
  elementBefore,
  entryBefore,
  lastValue,
  marksKey,
  members,
  type Reading,
  scanNewStructs,
  stableJson,
  typeBefore,
  type UnitCharacter,
  writtenBlockId,
} from "./structural-carry-read";
import { broughtLetters, type LookCounts, sparePool, UnlikePool } from "./structural-carry-spare";
import {
  type AttributeCarry,
  type BlockCarry,
  type CarriedNode,
  type CarryDelete,
  type CarryPlan,
  type CarryRun,
  type CharacterMove,
  carryWork,
  type DeletionLog,
  type Marks,
  type Member,
  type PendingMoveRecord,
  type PendingMoves,
  type SparedLetter,
} from "./structural-carry-types";
import {
  type AlignedUnit,
  type AlignmentInput,
  type MatchedUnit,
  ReplacedUnits,
} from "./structural-carry-units";

/** The unwritten deletes of a page that has none. */
const NOTHING_UNWRITTEN: readonly ItemRange[] = [];

/** The absent inline nodes of a unit that has none. */
const NONE_ABSENT: ReadonlyMap<number, number> = new Map();

/**
 * Plans the carry of `transaction`, a remote transaction, read inside `afterTransaction` before
 * Yjs collects what it deleted. `ownClients` holds every client id the page's document has had,
 * since Yjs gives a document a new one while it stays open. `unwritten` yields the compensating
 * deletes the page planned for earlier transactions and has not written yet, iterated only past
 * the fast path: the plan reads their items as deleted before `transaction`, as the page will
 * leave them, so a second replacement that arrives before they are written finds the copy
 * without them. Answers undefined when the transaction took nothing from the page, touched none
 * of its books, sent no element to the fallback above the alignment's size bound and had no
 * placement withheld by the relay-race guard; a plan whose `pending` or `taken` is not empty
 * changes the pending records (`PendingMoveStore.settle`) even when it carries nothing. `parksMore`
 * is the relay-race guard: it answers whether the page's Yjs store parks a struct or a delete it
 * did not park before `transaction`, which a frame built on an update the page has not received
 * leaves it; where it does, the plan places no logged character and reads no inline node absent
 * from a copy, as at `main`, carries the rest, and says so (`CarryPlan.withheld`). A cut of a move
 * in two transactions keeps the reading in its pending record, since its paste's frame parks
 * nothing more, and the paste withholds the same placements. It is asked only where the plan
 * would make such a placement, or keeps a record whose paste may. `earlierCopy` answers,
 * where given, whether an earlier message of an answer the page cannot read in one frame added an
 * item: the plan carries nothing for an element whose copy one did and `transaction`, which may be
 * a view of a reconnect's answer so far, did not (`ReplacedUnits.replaced`). Where `suppressed`,
 * `transaction` applies a frame that a join window with no marker held, the SyncStep2 that ended
 * it, or a frame its socket brought after the bound until its marker or SyncStep2, read alone
 * where the page may lack what that frame was built on (`AnswerSeriesReader.suppresses`): the
 * plan carries nothing for an element it deletes. `frameDeleted` answers, where given, whether
 * the delete set of the frame `transaction` applies, as the connection read it from the frame,
 * names an item (`AnswerSeriesReader.frameDeleted`): a token of the copy that came in collected
 * stands only for a page token it names (`alignTokens`). `transaction.deleteSet` cannot tell
 * that: Yjs adds to it every child of an element the transaction deletes, so it names a letter
 * the replacer never had as it names one she deleted with her element.
 */
export function planCarry(
  transaction: Y.Transaction,
  ownClients: ReadonlySet<number>,
  deletionLog: DeletionLog,
  pendingMoves: PendingMoves,
  unwritten: Iterable<ItemRange> = NOTHING_UNWRITTEN,
  parksMore?: () => boolean,
  earlierCopy?: (id: ItemId) => boolean,
  suppressed = false,
  frameDeleted?: (id: ItemId) => boolean
): CarryPlan | undefined {
  if (transaction.local) return undefined;
  let deletesOwn = false;
  for (const client of ownClients) {
    if (transaction.deleteSet.clients.has(client)) {
      deletesOwn = true;
      break;
    }
  }
  if (!deletesOwn && !touchesTheRecords(transaction, deletionLog, pendingMoves)) return undefined;
  carryWork.passed += 1;
  const unwrittenItems = new ItemRangeSet(unwritten);
  return new Carry(
    transaction,
    ownClients,
    deletionLog,
    pendingMoves,
    unwrittenItems,
    parksMore,
    earlierCopy,
    suppressed,
    frameDeleted
  ).plan();
}

/**
 * Whether a transaction that deleted none of the page's items can still concern the log or the
 * pending records: its delete set names a unit that holds a logged character, or it writes onto
 * an element, new or existing, a block id the log or a record holds. A new element's `blockId`
 * write is in no `transaction.changed` entry (yjs `Transaction.js`, `addChangedTypeToTransaction`),
 * so the structs the transaction added are scanned; that is no walk of the document.
 */
function touchesTheRecords(
  transaction: Y.Transaction,
  deletionLog: DeletionLog,
  pendingMoves: PendingMoves
): boolean {
  if (deletionLog.size === 0 && pendingMoves.size === 0) return false;
  for (const { client, clock } of deletionLog.units()) {
    if (Y.isDeleted(transaction.deleteSet, Y.createID(client, clock))) return true;
  }
  let touched = false;
  scanNewStructs(transaction, (struct) => {
    const blockId = writtenBlockId(struct);
    touched =
      blockId !== undefined &&
      (deletionLog.hasBlockId(blockId) || pendingMoves.hasBlockId(blockId));
    return touched;
  });
  return touched;
}

/**
 * Whether `marks` name who typed the text: the editor's authorship mark, under its own format key
 * or y-prosemirror's hashed one for an overlapping mark.
 */
function authored(marks: Marks): boolean {
  return Object.keys(marks).some(
    (key) => key === "proofAuthored" || key.startsWith("proofAuthored--")
  );
}

/** A unit a paste of this transaction brings back, with the pending record it takes. */
interface Paste extends AlignedUnit {
  readonly record: PendingMoveRecord;
}

/** An item of a client `client` at `clock` that the replacer held from `replacerClock` on. */
interface Evidence {
  readonly replacerClock: number;
  readonly client: number;
  readonly clock: number;
}

/** What a unit's target may hold of its members (`Carry.heldMembers`). */
interface HeldMembers {
  /** Each target token's members it may copy, in ascending order, by target index. */
  readonly options: ReadonlyMap<number, readonly number[]>;
  /** Each member's place in their order, by id. */
  readonly placeOf: ReadonlyMap<string, number>;
}

/** The reading of one transaction. */
class Carry {
  private readonly reading: Reading;
  private readonly units: ReplacedUnits;
  private collectedArrival: boolean | undefined;
  private parkedArrival: boolean | undefined;
  /** Whether the relay-race guard withheld a placement of any unit (`CarryPlan.withheld`). */
  private withheld = false;
  private readonly evidence = new Map<number, Evidence[]>();
  /**
   * The same evidence of every other writer's items, which only the pairing by order reads
   * (`explainLogged`): kept apart, so each own token's boundary walks the page's evidence alone.
   */
  private readonly otherEvidence = new Map<number, Evidence[]>();
  /** Each replaced element's members (`members`), read once for the transaction. */
  private readonly memberReadings = new Map<Y.XmlElement, Member[] | undefined>();

  constructor(
    private readonly transaction: Y.Transaction,
    private readonly own: ReadonlySet<number>,
    private readonly log: DeletionLog,
    pending: PendingMoves,
    unwritten: ItemRangeSet,
    private readonly parks: (() => boolean) | undefined,
    earlierCopy: ((id: ItemId) => boolean) | undefined,
    suppressed: boolean,
    private readonly frameDeleted: ((id: ItemId) => boolean) | undefined
  ) {
    this.reading = { transaction, unwritten };
    this.units = new ReplacedUnits(this.reading, own, log, pending, earlierCopy, suppressed);
  }

  plan(): CarryPlan | undefined {
    const { units, holders, blocks } = this.units.ownDeletions();
    for (const unit of this.units.loggedUnits()) units.add(unit);
    const inputs: AlignmentInput[] = [];
    const pending: PendingMoveRecord[] = [];
    for (const element of units) {
      const input = this.units.unitInput(element);
      const record =
        input === undefined
          ? this.units.pendingRecord(
              element,
              () => this.collectedArrived(),
              () => this.parkedMore()
            )
          : undefined;
      if (input !== undefined) inputs.push(input);
      if (record !== undefined) pending.push(record);
    }
    const pasted = this.units.pasteInputs(
      new Set(inputs.map(({ targetBlockId }) => targetBlockId))
    );
    inputs.push(...pasted.inputs);
    // Each unit is aligned on its own, or takes the fallback on its own: the other units of the
    // transaction align as ever, and every unit's matches count as evidence, which the
    // explanation of each unit's logged deletes then reads.
    const matched = inputs.map((input) => this.align(input));
    this.gatherEvidence(matched, holders, blocks);
    const aligned = matched.map((unit) => this.explain(unit));
    const pastes = aligned.filter((unit): unit is Paste => unit.record !== undefined);
    const plan: CarryPlan = {
      attributes: [...this.attributes(holders, aligned), ...this.pastedAttributes(pastes)],
      blocks: this.blocks(blocks, aligned),
      deletes: [...aligned.flatMap(({ deletes }) => deletes), ...this.pasteDeletes()],
      fallbacks: aligned.flatMap(({ fallback }) => (fallback === undefined ? [] : [fallback])),
      moves: aligned.flatMap(({ moves }) => moves),
      pending,
      taken: [...pastes.map(({ record }) => record.unitBlockId), ...pasted.superseded],
      units: aligned.flatMap((unit) => {
        const runs = this.lostRuns(unit);
        const { target, targetBlockId } = unit;
        return runs.length > 0 ? [{ runs, target, targetBlockId }] : [];
      }),
      withheld: this.withheld,
    };
    const { attributes, blocks: added, deletes, fallbacks, taken, units: carried } = plan;
    const lists = [carried, attributes, added, deletes, fallbacks, pending, taken];
    return plan.withheld || lists.some((list) => list.length > 0) ? plan : undefined;
  }

  /**
   * The alignment of a unit's characters as they stood before it was replaced with its target's.
   * A unit whose whole table holds at most `ALIGNMENT_BOUND` entries is aligned by that table
   * (`alignTokens`). Above the bound, a band of the table's diagonals (`alignTokensBanded`)
   * aligns it, with the whole table's matches, and the cells it computes over all its widths are
   * held to the same bound.
   *
   * A unit the band cannot align within that bound, or whose table or band the platform cannot
   * allocate, takes the fallback: it matches nothing, so no pair the alignment did not make counts
   * as evidence. Its copy's clock is then the replacer's own clocks on the target, its evidence
   * what needs no table, the origins of the replacer's items and the other units' matches, and
   * `lostRuns` carries the page's own characters above that boundary at the target's start or,
   * after an inline node read absent, at that node's place, where a character the copy also holds
   * reads twice, unless its marks name its author and the copy holds a letter of its look beyond
   * those the unit's letters account for (`keepSurplus`).
   *
   * A page's own inline node its copy cannot hold (`absentNodes`) is left out of the alignment: an
   * inline node carries no author, so the copy's equal node, one of another writer or the copy of
   * one the page deleted, would pair with it, and that pair would count as evidence that the
   * replacer held it.
   */
  private align(input: AlignmentInput): MatchedUnit {
    const { fallsBack, replacer, target, targetLength, targetTokens, tokens } = input;
    const absent = this.absentNodes(input);
    const aligned = absent.size === 0 ? tokens : tokens.filter((_, at) => !absent.has(at));
    let matches: Int32Array | undefined;
    try {
      if (fallsBack) {
        matches = undefined;
      } else if (aligned.length === 0 || targetLength === 0) {
        matches = new Int32Array(aligned.length).fill(-1);
      } else if ((aligned.length + 1) * (targetLength + 1) <= ALIGNMENT_BOUND) {
        matches = alignTokens(aligned, targetTokens, replacer, this.frameDeleted);
      } else {
        matches = alignTokensBanded(
          aligned,
          targetTokens,
          replacer,
          ALIGNMENT_BOUND,
          this.frameDeleted
        );
      }
    } catch (error) {
      // Only the platform's refusal to allocate the table or the band takes the fallback.
      if (!(error instanceof RangeError)) throw error;
      matches = undefined;
    }
    const fallback = matches === undefined;
    if (!fallback) carryWork.alignments += 1;
    matches ??= new Int32Array(aligned.length).fill(-1);
    if (absent.size > 0) {
      const all = new Int32Array(tokens.length).fill(-1);
      let next = 0;
      for (let at = 0; at < tokens.length; at++) if (!absent.has(at)) all[at] = matches[next++];
      matches = all;
    }
    let copyClock = this.units.elementClock(target, replacer);
    // By index: `for…of` over the matches makes an iterator result per token.
    for (let at = 0; at < matches.length; at++) {
      const index = matches[at];
      const matched = index < 0 ? undefined : targetTokens[index];
      if (matched?.fresh && matched.client === replacer) {
        copyClock = Math.max(copyClock, matched.clock + matched.length - 1);
      }
    }
    return {
      ...input,
      absent,
      copyClock,
      fallback: fallback ? [tokens.length, targetLength] : undefined,
      matches,
    };
  }

  /**
   * The page's own inline nodes of `input` its copy cannot hold, by unit index, each with the one
   * place the copy's ways leave it (`absentNodes`): of those the alignment could pair, one equal to
   * a node of the copy. One the ways leave more than one place, as where the page typed several
   * breaks side by side and the copy's break may stand for any of them, stays in the alignment, as
   * it always did: carried at its anchor where nothing pairs with it. The members are read only
   * where the transaction that brought the copy, and for a paste the cut's too, brought no struct
   * its sender had collected: one may hold what the copy holds, anywhere, so where one arrived no
   * node is shown absent, the copy's equal node pairs with the page's as it always did, and the
   * page's node is lost, as at `main`. None is shown absent either where the relay-race guard
   * reads that the transaction left the page parking what it did not park before: the copy may
   * then hold an item of an update the page lacks, which no member stands for.
   */
  private absentNodes(input: AlignmentInput): ReadonlyMap<number, number> {
    const { replacer, targetTokens, tokens } = input;
    if (replacer === undefined) return NONE_ABSENT;
    const asked: number[] = [];
    let copied: Set<string> | undefined;
    // By index, reading a token's content only for the page's own inline nodes, of which an
    // element of a million letters has none.
    for (let at = 0; at < tokens.length; at++) {
      if (!absentCandidate(tokens[at])) continue;
      copied ??= new Set(
        targetTokens.flatMap((token) => (inCopy(token, replacer) ? [token.key] : []))
      );
      if (copied.has(tokens[at].key)) asked.push(at);
    }
    const found =
      asked.length === 0
        ? undefined
        : input.record === undefined
          ? this.membersOf(input, replacer)
          : this.collectedArrived()
            ? undefined
            : input.record.members;
    if (found === undefined) return NONE_ABSENT;
    const memberAt = new Map(found.map((member, at): [string, number] => [itemKey(member), at]));
    const pairs = asked.flatMap((at): [number, number][] => {
      const member = memberAt.get(itemKey(tokens[at]));
      return member === undefined ? [] : [[at, member]];
    });
    const places = absentNodes(
      targetTokens,
      replacer,
      found,
      pairs.map(([, member]) => member)
    );
    const absent = new Map<number, number>();
    for (const [at, member] of pairs) {
      const place = places.get(member);
      if (place !== undefined) absent.set(at, place);
    }
    if (absent.size > 0 && this.withholds(input)) {
      this.withheld = true;
      for (const at of absent.keys()) {
        const { client, clock } = tokens[at];
        carryWork.withheld?.push({ client, clock, kind: "node" });
      }
      return NONE_ABSENT;
    }
    return absent;
  }

  /**
   * The members of `input`'s replaced element, or undefined where they do not show every item a
   * copy of it came from: a unit a pending record stands for, a transaction that brought a struct
   * its sender had collected (`collectedArrived`), or an element `members` cannot read.
   */
  private membersOf(input: AlignmentInput, replacer: number): Member[] | undefined {
    return this.collectedArrived() ? undefined : this.readMembers(input, replacer);
  }

  /** The members of `input`'s replaced element as the page reads them, once for the transaction. */
  private readMembers(input: AlignmentInput, replacer: number): Member[] | undefined {
    const { element } = input;
    if (element === undefined) return undefined;
    if (this.memberReadings.has(element)) return this.memberReadings.get(element);
    const found = members(
      this.reading,
      element,
      input.logged,
      this.log.removedFormats(input.targetBlockId),
      replacer
    );
    this.memberReadings.set(element, found);
    return found;
  }

  /**
   * The members of `unit`'s replaced element, or of the cut a paste takes, each by its place in
   * their order, and the members each target token may copy: a copy token those of `copyOptions`,
   * and any token the alignment matched with a page token that token's member too, since a target
   * token that is no copy, such as an item a promotion kept, stands where that token stands. Where a
   * struct its sender had collected arrived, the members are those the page reads, and a collected
   * copy token copies only one the frame's own delete set names, or none: so there only where the
   * frame's bytes tell that. Null where the unit took the fallback, the members are unread, or the
   * copy and the members pass the alignment's bound.
   */
  private heldMembers(unit: AlignedUnit): HeldMembers | null {
    const { fallback, matches, record, replacer, targetTokens, tokens } = unit;
    if (
      fallback !== undefined ||
      replacer === undefined ||
      (this.collectedArrived() && this.frameDeleted === undefined)
    ) {
      return null;
    }
    const found = record === undefined ? this.readMembers(unit, replacer) : record.members;
    const copied =
      found === undefined
        ? undefined
        : copyOptions(targetTokens, replacer, found, this.frameDeleted);
    if (found === undefined || copied === undefined) return null;
    const placeOf = new Map(found.map((member, k): [string, number] => [itemKey(member), k]));
    const options = new Map<number, number[]>();
    for (const [at, places] of copied) options.set(at, [...places]);
    tokens.forEach((token, at) => {
      const index = matches[at];
      const member = placeOf.get(itemKey(token));
      if (index < 0 || member === undefined) return;
      const places = options.get(index);
      if (places === undefined) options.set(index, [member]);
      else if (!places.includes(member)) places.push(member);
    });
    for (const places of options.values()) places.sort((a, b) => a - b);
    return { options, placeOf };
  }

  /**
   * The page's logged deletes in an aligned unit, aligned with the replacer's characters the first
   * alignment left over (`explainLogged`), once every unit's evidence is read. A fallback explains
   * no logged delete: with no match, a logged delete could explain only within a gap that spans
   * the whole unit, where nothing places it and another writer's equal character would go in its
   * stead. None is explained either where the relay-race guard reads that the transaction left the
   * page parking what it did not park before: the copy may then hold an update the page lacks.
   */
  private explain(input: MatchedUnit): AlignedUnit {
    const { copyClock, fallback, logged, matches, replacer, target, targetTokens, tokens } = input;
    let explained =
      fallback !== undefined || logged.length === 0 || replacer === undefined
        ? []
        : explainLogged(
            tokens,
            targetTokens,
            matches,
            replacer,
            logged,
            input.order,
            this.membersOf(input, replacer),
            (client) => this.boundary(replacer, copyClock, client),
            carryWork.refused
          );
    if (explained.length > 0 && this.withholds(input)) {
      this.withheld = true;
      carryWork.withheld?.push(
        ...explained.map(({ logged: { id } }) => ({ ...id, kind: "letter" as const }))
      );
      explained = [];
    }
    carryWork.explained?.push(...explained.map(({ logged: entry }) => entry.id));
    const deletes = explained.map(
      ({ range: { id, length } }): CarryDelete => ({ id, kind: "fresh-character", length })
    );
    const deleted = new Set(explained.map(({ at }) => at));
    const targetItem = target._item?.id;
    const moves =
      targetItem === undefined
        ? []
        : explained.map(
            ({ at, logged: entry, range }): CharacterMove => ({
              after: visibleNeighbour(targetTokens, at + 1, 1, deleted),
              before: visibleNeighbour(targetTokens, at - 1, -1, deleted),
              entry,
              id: range.id,
              unit: { client: targetItem.client, clock: targetItem.clock },
              unitBlockId: input.targetBlockId,
            })
          );
    return { ...input, deletes, moves };
  }

  /** `collectedArrived`, read once for the transaction. */
  private collectedArrived(): boolean {
    this.collectedArrival ??= collectedArrived(this.transaction);
    return this.collectedArrival;
  }

  /**
   * The relay-race guard's reading, once for the transaction: whether the page's store parks a
   * struct or a delete it did not park before it, so the copy was built on an update the page has
   * not received. A planner given no reading places as if none was left.
   */
  private parkedMore(): boolean {
    this.parkedArrival ??= this.parks?.() ?? false;
    return this.parkedArrival;
  }

  /**
   * Whether the relay-race guard withholds `input`'s placements: the transaction left the page
   * parking more, or, for a paste, the transaction of its cut did (`PendingMoveRecord.parked`).
   */
  private withholds(input: AlignmentInput): boolean {
    return input.record?.parked === true || this.parkedMore();
  }

  /**
   * The page's own attribute entries a taken record holds, above the boundary, whose value the
   * pasted twin does not hold.
   */
  private pastedAttributes(pastes: readonly Paste[]): AttributeCarry[] {
    const attributes: AttributeCarry[] = [];
    for (const paste of pastes) {
      for (const { blockId, id, key, value } of paste.record.attributes) {
        const twin = this.own.has(id.client) ? this.units.twin(blockId, paste.target) : undefined;
        if (twin === undefined) continue;
        const replacer = this.units.replacer(twin);
        const unitClock = paste.replacer === replacer ? paste.copyClock : -1;
        const copyClock = Math.max(this.units.elementClock(twin, replacer), unitClock);
        if (id.clock <= this.boundary(replacer, copyClock, id.client)) continue;
        if (stableJson(twin.getAttribute(key)) === stableJson(value)) continue;
        attributes.push({ blockId, key, value });
      }
    }
    return attributes;
  }

  /** The compensating deletes of the pastes the plan deletes (`deletedPastes`), by element id. */
  private pasteDeletes(): CarryDelete[] {
    const deletes: CarryDelete[] = [];
    for (const element of this.units.deletedPastes()) {
      const id = element._item?.id;
      if (id !== undefined) {
        deletes.push({ id: { client: id.client, clock: id.clock }, kind: "paste", length: 1 });
      }
    }
    return deletes;
  }

  /**
   * Records what each replacer had seen of each client: a character an alignment matched to a
   * character the replacer inserted, and an item an item of the replacer this transaction added
   * names as its origin or right origin (yjs `Item.js`, `integrate`). The page's own clients' go to
   * `evidence`, every other writer's to `otherEvidence`.
   */
  private gatherEvidence(
    aligned: readonly MatchedUnit[],
    holders: ReadonlySet<Y.XmlElement>,
    blocks: ReadonlySet<Y.XmlElement>
  ): void {
    const replacers = new Set<number>();
    const note = (replacer: number, evidence: Evidence): void => {
      const store = this.own.has(evidence.client) ? this.evidence : this.otherEvidence;
      const known = store.get(replacer);
      if (known === undefined) store.set(replacer, [evidence]);
      else known.push(evidence);
    };
    for (const unit of aligned) {
      if (unit.replacer !== undefined) replacers.add(unit.replacer);
      unit.matches.forEach((index, at) => {
        const token = unit.tokens[at];
        const matched = index < 0 ? undefined : unit.targetTokens[index];
        if (matched === undefined || !matched.fresh) return;
        note(matched.client, {
          client: token.client,
          clock: token.clock + token.length - 1,
          replacerClock: matched.clock,
        });
      });
    }
    // The writers of the twins that take the page's attributes and its added blocks.
    const owners = [...holders, ...[...blocks].map((block) => block._item?.parent)];
    for (const holder of owners) {
      if (!(holder instanceof Y.XmlElement)) continue;
      const blockId = blockIdBefore(this.transaction, holder);
      const twin = blockId === undefined ? undefined : this.units.twin(blockId, holder);
      const replacer = twin === undefined ? undefined : this.units.replacer(twin);
      if (replacer !== undefined) replacers.add(replacer);
    }
    for (const { record, target } of aligned) {
      for (const { blockId } of record?.attributes ?? []) {
        const twin = this.units.twin(blockId, target);
        const replacer = twin === undefined ? undefined : this.units.replacer(twin);
        if (replacer !== undefined) replacers.add(replacer);
      }
    }
    scanNewStructs(
      this.transaction,
      (struct) => {
        if (!(struct instanceof Y.Item)) return false;
        for (const named of [struct.origin, struct.rightOrigin]) {
          if (named !== null) {
            note(struct.id.client, {
              client: named.client,
              clock: named.clock,
              replacerClock: struct.id.clock,
            });
          }
        }
        return false;
      },
      replacers
    );
  }

  /**
   * b(U, p): the highest clock of client `client` that `replacer` is shown to have held by
   * `copyClock`, read from the page's own clients' evidence for one of them and from every other
   * writer's for any other. Evidence from the replacer's items above the copy's clock does not
   * count. -1 where nothing shows it.
   */
  private boundary(replacer: number | undefined, copyClock: number, client: number): number {
    const store = this.own.has(client) ? this.evidence : this.otherEvidence;
    let boundary = -1;
    for (const evidence of replacer === undefined ? [] : (store.get(replacer) ?? [])) {
      if (evidence.client === client && evidence.replacerClock <= copyClock) {
        boundary = Math.max(boundary, evidence.clock);
      }
    }
    return boundary;
  }

  /**
   * The copy's clock for an element that holds other units: its own clocks and those of the
   * aligned units under it that the same writer copied.
   */
  private holderClock(
    holder: Y.XmlElement,
    twin: Y.XmlElement,
    replacer: number | undefined,
    aligned: readonly AlignedUnit[]
  ): number {
    let clock = this.units.elementClock(twin, replacer);
    for (const unit of aligned) {
      if (unit.replacer !== replacer) continue;
      for (let type: unknown = unit.element; type instanceof Y.XmlElement; ) {
        if (type === holder) clock = Math.max(clock, unit.copyClock);
        type = type._item?.parent;
      }
    }
    return clock;
  }

  /**
   * The page's own characters and inline nodes of `unit` above the boundary that the alignment
   * left unmatched, each run placed after every target token that may copy a member before it and
   * before every target token that may copy a member after it (`heldMembers`), so after the
   * tokens between those that may copy no member, or at the end of the target where no token may
   * copy a member after it. Where the unit took the fallback, the members are unread, the
   * character is no member, a target token may copy it, those two sets of tokens cross, or no
   * token may copy a member on either side of it, each run goes after the counterpart of the
   * nearest matched one to its left, as the alignment paired them.
   * A character the page put back where it had deleted a logged one, by its Undo or by typing it
   * again, is not carried where the update holds a spare equal one, in content and in its own
   * marks or the logged one's (`DeletionLog.restoredLook`), that no token matched, no delete takes
   * and the replacer did not write after its copy (`later`): the replacer's copy of the one it puts
   * back, which the alignment did not pair with it, since the Undo can place it among equal
   * letters elsewhere and a third writer's letter that Yjs orders before it can cross the pairing.
   * A letter typed again wears its own look, and the copy holds the deleted one in that one's
   * look; in that look it takes only a spare beyond the letters of that content and look the
   * update brought into the replaced element from writers other than the page
   * (`broughtLetters`): the copy can hold each of those, the other writer's own new letter, in the
   * deleted one's look. Where the page cannot tell whether she held such a letter, the count
   * leans to carrying. A letter written after the copy is no copy, though y-prosemirror's diff
   * can give it the copied letter's look.
   * Nor is a character whose marks name its author, where such a spare stands anywhere in the
   * update: the replacer copied it, and the alignment paired the letters around it otherwise.
   * Without an authorship mark, a spare equal to it can be another writer's letter, so it is
   * carried. A character the page's own transaction wrote is read in the look that transaction
   * wrote it with (`DeletionLog.writtenLook`): a Yjs format cleanup the page runs after another
   * writer's edit can drop the format items that named its author since.
   * A character of the replacer's copy that the alignment matched to another writer's in
   * other marks counts as a spare too: the alignment ranks another writer's match above equal
   * marks, so that writer's equal letter beside the page's takes the replacer's copy of the
   * page's, wherever the page's letters stand after its edits wrote them again. A letter the
   * page typed again, written after a deliberate delete in the textblock where it holds or deleted
   * another of the same content, takes such a copy only from beside it, from the other writer's
   * letter with no matched one between them: one matched elsewhere copies that other letter, or
   * her paste of it, not the one the page typed again.
   * In a unit that took the fallback, which matches nothing, the spares of a look are
   * only the copy's letters beyond those the unit's letters of that look account for
   * (`keepSurplus`).
   * A page's own inline node its copy cannot hold (`MatchedUnit.absent`) goes at the one place the
   * copy's ways into the replaced element leave it, where that place lies between the counterparts
   * of the matched tokens around it, whatever the boundary: the boundary can rest on a pairing of
   * another of the page's breaks with a copy break she never had from the page (the fourth case),
   * which says nothing of this node. Where it has no such place, it is not carried. She may have
   * held it and deleted it: where that delete reaches the page in the frame of the copy, the page
   * still reads it as its own and live, as it reads a character above the boundary. So a token of
   * the typist comes back where its delete reaches the page in one frame with the copy and was
   * made by the replacing writer, or by another writer, either in a way she saw or of a token she
   * never had. A replacement delivered before an update it was built on can also carry back a
   * character or inline node of the page's that, before her copy, the replacing writer deleted, or
   * another writer deleted in a way she saw or while she never had it, since that late delete
   * removes the original, not the carried one. A character or inline node of the typist that the
   * replacing writer never had comes back where another writer deletes it while the replacement
   * is made and that delete reaches the page after the copy, since the late delete removes the
   * original, not the carried one.
   */
  private lostRuns(unit: AlignedUnit): CarryRun[] {
    const runs: { offset: number; content: CarriedNode[] }[] = [];
    const sources = carryWork.carried === undefined ? undefined : ([] as ItemId[][]);
    let anchor = 0;
    const boundaries = new Map<number, number>();
    const boundary = (client: number): number => {
      let known = boundaries.get(client);
      if (known === undefined) {
        known = this.boundary(unit.replacer, unit.copyClock, client);
        boundaries.set(client, known);
      }
      return known;
    };
    let spare: LookCounts | undefined;
    let brought: Map<string, Map<string, number>> | undefined;
    let unlike: UnlikePool | undefined;
    let lastMatched = -1;
    // How many letters of each content the page holds of its own, visible before the transaction
    // or deleted by it deliberately, whatever their looks: y-prosemirror's diff moves looks by
    // place.
    let ownLetters: Map<string, number> | undefined;
    const anotherOfIts = (token: UnitCharacter): boolean => {
      if (ownLetters === undefined) {
        const letters = new Map<string, number>();
        for (const { key, node, own } of unit.tokens) {
          if (own && node.kind === "text") letters.set(key, (letters.get(key) ?? 0) + 1);
        }
        for (const { content, id } of unit.logged) {
          if (this.own.has(id.client)) letters.set(content, (letters.get(content) ?? 0) + 1);
        }
        ownLetters = letters;
      }
      return (ownLetters.get(token.key) ?? 0) > 1;
    };
    const takeSpare = (
      token: UnitCharacter,
      look: string,
      at: number,
      afterDelete: boolean,
      deletedLook: string | undefined
    ): SparedLetter["pool"] | undefined => {
      spare ??= sparePool(this.reading, this.log, unit, boundary);
      if (spare.take(token.key, look)) return "spare";
      if (deletedLook !== undefined && deletedLook !== look) {
        brought ??= broughtLetters(this.reading.transaction, this.own, unit.element);
        const kept = brought.get(deletedLook)?.get(token.key) ?? 0;
        if (spare.takeBeyond(token.key, deletedLook, kept)) return "spare";
      }
      // A letter the page wrote after a deliberate delete in the textblock, where it has another of
      // its content, was typed again: it takes only the copy beside it.
      const anywhere = !afterDelete || !anotherOfIts(token);
      unlike ??= new UnlikePool(unit);
      return unlike.take(token.key, look, at, lastMatched, anywhere) ? "unlike" : undefined;
    };
    let held: HeldMembers | null | undefined;
    const provenOffset = (token: UnitCharacter): number | undefined => {
      if (held === undefined) held = this.heldMembers(unit);
      const p = held?.placeOf.get(itemKey(token));
      if (held === null || p === undefined) return undefined;
      const { targetLength, targetTokens } = unit;
      // The last target token that may copy a member before it, and the first that may copy one after.
      let before = -1;
      let after = targetTokens.length;
      for (const [at, places] of held.options) {
        if (places.includes(p)) return undefined;
        if (places.length === 0) continue;
        if (places[0] < p) before = Math.max(before, at);
        if (places[places.length - 1] > p) after = Math.min(after, at);
      }
      if (before >= after || (before < 0 && after === targetTokens.length)) return undefined;
      return after === targetTokens.length ? targetLength : targetTokens[after].offset;
    };
    unit.tokens.forEach((token, at) => {
      const index = unit.matches[at];
      if (index >= 0) {
        const matched = unit.targetTokens[index];
        anchor = matched.live ? matched.offset + matched.length : matched.offset;
        lastMatched = at;
        return;
      }
      if (!token.own) return;
      const absent = unit.absent.get(at);
      if (absent !== undefined) {
        const offset = absentOffset(unit, at, absent, anchor);
        if (offset === undefined) return;
        anchor = offset;
      } else if (token.clock <= boundary(token.client)) return;
      const { node } = token;
      const deletedLook = node.kind === "text" ? this.log.restoredLook(token) : undefined;
      const restored = deletedLook !== undefined;
      const written = node.kind === "text" ? this.log.writtenLook(token) : undefined;
      const copied =
        restored ||
        (node.kind === "text" &&
          authored(written === undefined ? node.marks : (JSON.parse(written) as Marks)));
      const look = written ?? token.marks ?? marksKey({});
      const afterDelete = !restored && written !== undefined;
      const pool = copied ? takeSpare(token, look, at, afterDelete, deletedLook) : undefined;
      if (pool !== undefined) {
        if (!restored || pool === "unlike") {
          carryWork.spared?.push({ client: token.client, clock: token.clock, pool });
        }
        return;
      }
      const place = (absent === undefined ? provenOffset(token) : undefined) ?? anchor;
      let run = runs.at(-1);
      if (run?.offset !== place) {
        run = { content: [], offset: place };
        runs.push(run);
        sources?.push([]);
      }
      sources?.at(-1)?.push({ client: token.client, clock: token.clock });
      if (node.kind === "text") appendNode(run.content, node.text, node.marks);
      else run.content.push(node);
    });
    if (sources !== undefined) carryWork.carried?.push(...sources);
    return runs;
  }

  /**
   * The page's own attribute entries on the replaced elements that were visible before the
   * transaction, above the boundary, whose value the element's twin does not hold.
   */
  private attributes(
    holders: ReadonlySet<Y.XmlElement>,
    aligned: readonly AlignedUnit[]
  ): AttributeCarry[] {
    const attributes: AttributeCarry[] = [];
    for (const holder of holders) {
      const twin = this.units.alignedTwin(holder);
      const blockId = blockIdBefore(this.transaction, holder);
      if (twin === undefined || blockId === undefined) continue;
      const replacer = this.units.replacer(twin);
      const copyClock = this.holderClock(holder, twin, replacer, aligned);
      for (const key of holder._map.keys()) {
        const entry = entryBefore(this.transaction, holder, key);
        if (entry === undefined || !this.own.has(entry.id.client)) continue;
        if (entry.id.clock <= this.boundary(replacer, copyClock, entry.id.client)) continue;
        const value = lastValue(entry);
        if (stableJson(twin.getAttribute(key)) === stableJson(value)) continue;
        attributes.push({ blockId, key, value });
      }
    }
    return attributes;
  }

  /**
   * The blocks the page added under a replaced element: a block whose block id no live element
   * holds, and none of whose elements holds a live block id. A block that does hold one is the
   * page's copy of content that lives on, as its own Tab or Shift-Tab writes it: the content goes
   * where its own twin is, and carrying the copy would repeat it. Each is placed after the twin
   * of the nearest sibling to its left that has one in the element's twin, or first.
   */
  private blocks(added: ReadonlySet<Y.XmlElement>, aligned: readonly AlignedUnit[]): BlockCarry[] {
    const parents = new Set<Y.XmlElement>();
    for (const block of added) {
      const parent = block._item?.parent;
      if (parent instanceof Y.XmlElement) parents.add(parent);
    }
    const carries: BlockCarry[] = [];
    for (const parent of parents) {
      const twin = this.units.alignedTwin(parent);
      const parentBlockId = blockIdBefore(this.transaction, parent);
      if (twin === undefined || parentBlockId === undefined) continue;
      const replacer = this.units.replacer(twin);
      const copyClock = this.holderClock(parent, twin, replacer, aligned);
      const places = liveChildIndexes(twin);
      let index = 0;
      for (let child = parent._start; child !== null; child = child.right) {
        const type = typeBefore(this.reading, child);
        if (!(type instanceof Y.XmlElement)) continue;
        const blockId = blockIdBefore(this.transaction, type);
        const place = blockId === undefined ? undefined : places.get(blockId);
        if (place !== undefined) {
          index = place + 1;
          continue;
        }
        if (
          !added.has(type) ||
          blockId === undefined ||
          this.units.twin(blockId, type) !== undefined ||
          this.holdsLiveBlockId(type) ||
          child.id.clock <= this.boundary(replacer, copyClock, child.id.client)
        ) {
          continue;
        }
        const last = carries.at(-1);
        const node = elementBefore(this.reading, type);
        if (last?.parentBlockId === parentBlockId && last.index === index) {
          carries[carries.length - 1] = { ...last, nodes: [...last.nodes, node] };
        } else {
          carries.push({ index, nodes: [node], parentBlockId });
        }
      }
    }
    return carries;
  }

  /** Whether an element under `element`, as it stood before the transaction, holds a live block id. */
  private holdsLiveBlockId(element: Y.XmlElement): boolean {
    for (let child = element._start; child !== null; child = child.right) {
      const type = typeBefore(this.reading, child);
      if (!(type instanceof Y.XmlElement)) continue;
      const blockId = blockIdBefore(this.transaction, type);
      if (blockId !== undefined && this.units.twin(blockId, type) !== undefined) return true;
      if (this.holdsLiveBlockId(type)) return true;
    }
    return false;
  }
}

/**
 * Where unit token `at`, a page's own inline node its copy cannot hold, goes in `unit`'s target:
 * right after target token `after`, or at the start for -1, where that is no earlier than
 * `anchor`, the place the tokens before it leave, and no later than the counterpart of the next
 * matched token. Undefined where the alignment and the copy's ways into the members disagree.
 */
function absentOffset(
  unit: MatchedUnit,
  at: number,
  after: number,
  anchor: number
): number | undefined {
  const token = after < 0 ? undefined : unit.targetTokens[after];
  const offset = token === undefined ? 0 : token.live ? token.offset + token.length : token.offset;
  if (offset < anchor) return undefined;
  for (let next = at + 1; next < unit.matches.length; next++) {
    const matched = unit.matches[next];
    if (matched >= 0) return unit.targetTokens[matched].offset < offset ? undefined : offset;
  }
  return offset;
}

/**
 * The nearest live token of `target` from `from` on in `step`'s direction that `deleted` does not
 * hold, as the item a logged character stands beside once the carry deleted those, or `null` at
 * the target's start or end.
 */
function visibleNeighbour(
  target: readonly TargetToken[],
  from: number,
  step: 1 | -1,
  deleted: ReadonlySet<number>
): ItemId | null {
  for (let at = from; at >= 0 && at < target.length; at += step) {
    const token = target[at];
    if (token.live && !deleted.has(at)) return { client: token.client, clock: token.clock };
  }
  return null;
}

/** The index of each live child element of `element` that holds a block id, by that id. */
function liveChildIndexes(element: Y.XmlElement): Map<string, number> {
  const indexes = new Map<string, number>();
  let index = 0;
  for (let child = element._start; child !== null; child = child.right) {
    carryWork.walked += 1;
    if (child.deleted || !child.countable) continue;
    if (child.content instanceof Y.ContentType && child.content.type instanceof Y.XmlElement) {
      const blockId: unknown = child.content.type.getAttribute(BLOCK_ID_ATTR);
      if (typeof blockId === "string" && !indexes.has(blockId)) indexes.set(blockId, index);
    }
    index += child.length;
  }
  return indexes;
}
