/**
 * Bazel's models targets (BUILD.bazel's bun_test_models_<host>) run this file once per host
 * through package.json's test:models, with ATTEMPT_ORDERS_MODEL_HOST naming the host. Its name
 * keeps it out of normal Bun discovery, so pi-shared's own test lanes do not run these rows.
 */
import { expect, test } from "bun:test";
import { isDeepStrictEqual } from "node:util";
import {
  type CoverSelection,
  cellCover,
  formatOrder,
  formatSelectedOrder,
  type GeneratedOrders,
  orderCoverage,
  orderSummary,
  ordersFor,
  randomOrder,
  randomOrders,
  runOrder,
  selectionSummary,
  transitionCover,
  witnessOrder,
} from "./attempt-orders";
import { ReferenceDriver } from "./attempt-orders-reference";
import {
  ATTEMPT_HOSTS,
  ATTEMPT_KINDS,
  type AttemptHandoffMode,
  type AttemptKind,
  type AttemptOrder,
  type AttemptState,
  advanceOrderState,
  beginOrderSettlement,
  expectedOutcome,
  formatOrderStep,
  handoffModesFor,
  initialOrderState,
  modelExpectation,
  modelStateName,
  nextOrderSteps,
  ORDER_ATTEMPT_CELLS,
  ORDER_OUTCOMES,
  type OrderModelState,
  type OrderStep,
  type OrderVariant,
  orderArrivals,
  orderStateKey,
  settleOrderState,
  settleOrderStep,
} from "./attempt-table";

const host = ATTEMPT_HOSTS.find((name) => name === process.env.ATTEMPT_ORDERS_MODEL_HOST);
if (host === undefined)
  throw new Error("Set ATTEMPT_ORDERS_MODEL_HOST to claude, codex or pi to run the model rows");

/**
 * An independent walk of the reference machine, not of ordersFor's graph: its own
 * state identities from orderStateKey, each state's allowed steps by label, and the
 * `/order` cells those steps take.
 */
interface ModelWalk {
  readonly next: readonly ReadonlyMap<
    string,
    { readonly step: OrderStep; readonly target: number }
  >[];
  readonly names: readonly AttemptState[];
  readonly transitions: number;
  readonly cells: ReadonlySet<string>;
}
function walkModel(variant: OrderVariant): ModelWalk {
  const ids = new Map<string, number>();
  const pending: (OrderModelState | undefined)[] = [];
  const names: AttemptState[] = [];
  const intern = (state: OrderModelState): number => {
    const key = orderStateKey(state);
    const known = ids.get(key);
    if (known !== undefined) return known;
    ids.set(key, pending.length);
    pending.push(state);
    names.push(modelStateName(state));
    return pending.length - 1;
  };
  intern(initialOrderState());
  const next: Map<string, { step: OrderStep; target: number }>[] = [];
  const cells = new Set<string>();
  let transitions = 0;
  for (let id = 0; id < pending.length; id++) {
    const state = pending[id];
    if (state === undefined) throw new Error(`State ${id} was walked twice`);
    pending[id] = undefined;
    const steps = new Map<string, { step: OrderStep; target: number }>();
    for (const step of nextOrderSteps(state, variant).steps) {
      const target = intern(advanceOrderState(state, step, variant));
      steps.set(formatOrderStep(step), { step, target });
      cells.add(`${names[id]}/${step.event}/order`);
      transitions++;
    }
    next.push(steps);
  }
  return { next, names, transitions, cells };
}
interface Taken {
  readonly transitions: Set<string>;
  readonly states: Set<number>;
  readonly cells: Set<string>;
}
const initialFrame: OrderStep = { event: "frame", generation: 0, occurrence: 1 };
/** Take one order through the independent walk, refusing any step the walk does not allow. */
function replay(walk: ModelWalk, order: AttemptOrder, taken: Taken): void {
  if (!isDeepStrictEqual(order[0], initialFrame))
    throw new Error(`An order must start with the initial frame: [${formatOrder(order)}]`);
  let id = 0;
  taken.states.add(id);
  for (const [position, step] of order.entries()) {
    const label = formatOrderStep(step);
    const allowed = walk.next[id]?.get(label);
    if (allowed === undefined || !isDeepStrictEqual(allowed.step, step))
      throw new Error(
        `${label} is no allowed step after [${formatOrder(order.slice(0, position))}]`
      );
    taken.transitions.add(`${id} ${label}`);
    taken.cells.add(`${walk.names[id]}/${step.event}/order`);
    id = allowed.target;
    taken.states.add(id);
  }
}
const orderCells = new Set(ORDER_ATTEMPT_CELLS.map((cell) => cell.key));
const orderCellHosts = new Map(ORDER_ATTEMPT_CELLS.map((cell) => [cell.key, cell.hosts]));
/** Each kind/mode's cell cover, built at its first use and read by every row below that takes
 *  one: a cover depends on its variant alone, as the covers row checks of a rebuilt graph. */
const cellCovers = new Map<string, CoverSelection>();
/** The cell cover of `kind`/`mode`, built from `generated` where the row holds the graph. */
const sharedCellCover = (
  kind: AttemptKind,
  mode: AttemptHandoffMode,
  generated?: GeneratedOrders
): CoverSelection => {
  const key = `${kind}/${mode}`;
  const shared = cellCovers.get(key);
  if (shared !== undefined) return shared;
  const cover = cellCover(generated ?? ordersFor(host, kind, mode));
  cellCovers.set(key, cover);
  return cover;
};

for (const kind of ATTEMPT_KINDS) {
  for (const mode of handoffModesFor(host)) {
    test(`${host}/${kind}/${mode}: all bounded order paths are unique, covered and have one outcome`, () => {
      const generated = ordersFor(host, kind, mode);
      const variant = { host, kind, mode };
      const rows = ORDER_OUTCOMES.filter(
        (row) => row.hosts.includes(host) && row.kinds.includes(kind) && row.modes.includes(mode)
      );
      const reachedOutcomes = new Set<string>();
      const reachedCells = new Set<string>();
      // Induction over the DAG checks the complete path tree, not a sample of it:
      // unique outgoing identities give unique orders; every allowed edge is present;
      // each node's exact path count includes itself and every outgoing suffix.
      for (const node of generated.graph) {
        const choices = nextOrderSteps(node.state, variant);
        const labels = node.edges.map((edge) => formatOrderStep(edge.step));
        if (new Set(labels).size !== labels.length)
          throw new Error(`Duplicate next boundary at ${orderStateKey(node.state)}`);
        if (!isDeepStrictEqual(labels, choices.steps.map(formatOrderStep)))
          throw new Error("A causal extension was dropped");
        const count =
          (node.state.framed ? 1n : 0n) +
          node.edges.reduce((sum, edge) => sum + edge.target.paths, 0n);
        if (count !== node.paths) throw new Error(`Path count mismatch: ${count} != ${node.paths}`);
        for (const edge of node.edges)
          reachedCells.add(`${modelStateName(node.state)}/${edge.step.event}/order`);
        if (!node.state.framed) continue;
        const final = settleOrderState(node.state, variant);
        const observed = modelExpectation(final, kind);
        const matches = rows.filter((row) => isDeepStrictEqual(row.expect, observed));
        const [match] = matches;
        if (match === undefined || matches.length !== 1)
          throw new Error(
            `${host}/${kind}/${mode}: ${matches.length} outcomes for ${JSON.stringify(observed)} after ${witnessOrder(node).map(formatOrderStep).join(" → ")}`
          );
        if (!reachedOutcomes.has(match.key)) {
          expect(rows.filter((row) => row.when(final)).map((row) => row.key)).toEqual([match.key]);
          reachedOutcomes.add(match.key);
        }
      }
      // Behavioral coverage obligations prevent loss of the live frame/pass races.
      expect(reachedCells.has("accept-open/redeliver/order")).toBe(true);
      expect(reachedCells.has("accept-open/pass/order")).toBe(true);
      expect(reachedCells.has("restored-unwritten-no-live-hold/pass/order")).toBe(true);
      if (host !== "codex")
        expect(reachedCells.has("restored-unwritten-no-live-hold/stop/order")).toBe(true);
      if (kind === "command" && host !== "codex") {
        expect(reachedCells.has("command-started/restart/order")).toBe(true);
        expect(reachedCells.has("command-interrupted/pass/order")).toBe(true);
      }
      // Each reached cell names this host among those it applies to.
      expect([...reachedCells].filter((cell) => !orderCellHosts.get(cell)?.includes(host))).toEqual(
        []
      );
      // Also exercise the iterator itself. The DAG proof above covers ALL paths;
      // this finite window detects an iterator that repeats or mutates yielded arrays.
      const seen = new Set<string>();
      for (const order of generated.orders) {
        const key = order.map(formatOrderStep).join(" → ");
        if (seen.has(key)) throw new Error(`Iterator repeated ${key}`);
        seen.add(key);
        if (seen.size === 128) break;
      }
      expect(BigInt(seen.size) <= generated.count).toBe(true);
      console.log(orderSummary(generated));
      console.log(
        `${host}/${kind}/${mode}: ${reachedCells.size} state/event cells reached; ${reachedOutcomes.size} disjoint outcome rows reached`
      );
    });
  }
}

for (const kind of ATTEMPT_KINDS) {
  for (const mode of handoffModesFor(host)) {
    test(`${host}/${kind}/${mode}: the covers take every edge and cell, seeded random orders replay, and every selected order is legal`, async () => {
      const variant = { host, kind, mode };
      const generated = ordersFor(host, kind, mode);
      const walk = walkModel(variant);
      const transitions = transitionCover(generated);
      const cells = sharedCellCover(kind, mode, generated);
      for (const cover of [transitions, cells]) {
        const taken: Taken = {
          transitions: new Set(),
          states: new Set(),
          cells: new Set(),
        };
        const targets = cover.selection === "transition-cover" ? taken.transitions : taken.cells;
        for (const [index, order] of cover.orders.entries()) {
          const before = targets.size;
          replay(walk, order, taken);
          if (targets.size === before)
            throw new Error(`${formatSelectedOrder(cover, index)}\ntakes nothing new`);
        }
        // Complete against the independent walk; the counts themselves are measurements.
        if (cover.selection === "transition-cover") {
          expect(taken.transitions.size).toBe(walk.transitions);
          expect(taken.states.size).toBe(walk.names.length);
        }
        expect([...taken.cells].sort()).toEqual([...walk.cells].sort());
        expect([...taken.cells].filter((cell) => !orderCells.has(cell))).toEqual([]);
        expect(orderCoverage(generated, cover.orders)).toEqual({
          orders: cover.orders.length,
          steps: cover.orders.reduce((sum, order) => sum + order.length, 0),
          longest: cover.orders.reduce((longest, order) => Math.max(longest, order.length), 0),
          transitions: { covered: taken.transitions.size, total: walk.transitions },
          states: { covered: taken.states.size, total: walk.names.length },
          cells: { covered: taken.cells.size, total: walk.cells.size },
        });
        console.log(selectionSummary(generated, cover));
      }
      // runOrder's expectation lookup finds exactly one outcome row for each cell-cover order,
      // and a stand-in host that does what the reference does passes each of them, its every
      // request arriving at the step after which the reference makes it.
      for (const order of cells.orders) {
        expectedOutcome(order, host, kind, mode);
        await runOrder(order, new ReferenceDriver(variant));
      }
      // A graph built afresh selects the same orders in the same sequence.
      const rebuilt = ordersFor(host, kind, mode);
      expect(isDeepStrictEqual(transitionCover(rebuilt).orders, transitions.orders)).toBe(true);
      expect(isDeepStrictEqual(cellCover(rebuilt).orders, cells.orders)).toBe(true);

      const seed = 0x5eed;
      const count = 64;
      const drawn = randomOrders(variant, { seed, count });
      expect(drawn.orders).toHaveLength(count);
      expect(isDeepStrictEqual(randomOrders(variant, { seed, count }).orders, drawn.orders)).toBe(
        true
      );
      expect(
        isDeepStrictEqual(randomOrders(variant, { seed: seed + 1, count }).orders, drawn.orders)
      ).toBe(false);
      for (const [index, order] of drawn.orders.entries()) {
        expect(randomOrder(variant, seed, index)).toEqual(order);
        expect(order[0]).toEqual(initialFrame);
        let state = initialOrderState();
        for (const [position, step] of order.entries()) {
          if (
            !nextOrderSteps(state, variant).steps.some((allowed) =>
              isDeepStrictEqual(allowed, step)
            )
          )
            throw new Error(
              `${formatSelectedOrder(drawn, index)}\nstep ${position} is not allowed`
            );
          state = advanceOrderState(state, step, variant);
        }
        if (nextOrderSteps(state, variant).steps.length > 0)
          throw new Error(`${formatSelectedOrder(drawn, index)}\nstops before the model's end`);
        expectedOutcome(order, host, kind, mode);
      }
      const label = formatSelectedOrder(drawn, count - 1);
      expect(label).toContain(`random seed ${seed} order ${count - 1} of ${count}`);
      expect(label).toContain(`randomOrder(${JSON.stringify(variant)}, ${seed}, ${count - 1})`);
      const last = drawn.orders[count - 1];
      if (last === undefined) throw new Error(`the draw holds no order ${count - 1}`);
      expect(label).toContain(formatOrder(last));
      console.log(selectionSummary(generated, drawn));
    });
  }
}

/** How many replies to attempt 1 have arrived at Dispatch: `orderArrivals` marks the retry's
 *  requests `#2`, so a reply of attempt 1 reads `<generation>/reply/<ordinal>`. */
function primaryReplyPosts(state: OrderModelState): number {
  return orderArrivals(state).filter((arrival) => /^\d+\/reply\/\d+$/.test(arrival)).length;
}
/** The most settlement steps one window witness may take. Its few held requests settle in far
 *  fewer, and a settlement that never posts the owed Stop error recovers the attempt forever. */
const WINDOW_SETTLEMENT_STEPS = 256;

// Claude Code's saved window keeps the Stop's error reply of a withdrawal that a process before
// the restart made out of every step of an order: only settlement posts it, once
// `beginOrderSettlement` has expired the window. The cell cover takes no settlement step as a
// cell, so this check of it stands in for `withdrawn-stop-answer-lost/reply/order` and
// `withdrawn-stop-answer-lost/reply-answer/order`, which only Oh My Pi's orders reach.
if (host === "claude") {
  for (const kind of ATTEMPT_KINDS) {
    for (const mode of handoffModesFor(host)) {
      test(`claude/${kind}/${mode}: the cell cover ends an order inside a named withdrawal's Stop answer window, and only settlement posts its one Stop error`, () => {
        const variant = { host, kind, mode };
        const cover = sharedCellCover(kind, mode);
        let witnesses = 0;
        for (const [index, order] of cover.orders.entries()) {
          let state = initialOrderState();
          let firstPostAfter: string | null = null;
          for (const step of order) {
            state = advanceOrderState(state, step, variant);
            if (firstPostAfter === null && primaryReplyPosts(state) > 0)
              firstPostAfter = formatOrderStep(step);
          }
          // Attempt 1, which a Stop of the process before the restart withdrew and named, still
          // waits out the saved window of that Stop's answer: Dispatch recorded no answer of that
          // Stop, the Stop's error reply is not owed yet, and the message has no retry.
          if (
            state.retry !== null ||
            !state.withdrawn ||
            state.stopGeneration >= state.generation ||
            state.stopDue ||
            state.stored !== "none"
          )
            continue;
          witnesses++;
          const label = formatSelectedOrder(cover, index);
          // No reply of attempt 1, the Stop's error among them, posts along the order.
          expect({ label, firstPostAfter }).toEqual({ label, firstPostAfter: null });
          // Settlement as `settleOrderState` runs it, one step at a time: the window expires
          // first (`beginOrderSettlement`), and then exactly one reply of attempt 1 posts, the
          // Stop's error.
          let settling = beginOrderSettlement(state, variant);
          for (let steps = 1; ; steps++) {
            if (steps > WINDOW_SETTLEMENT_STEPS)
              throw new Error(
                `${label}\nsettlement did not end in ${WINDOW_SETTLEMENT_STEPS} steps: attempt 1 posted ${primaryReplyPosts(settling)} replies and stores ${settling.stored}`
              );
            const next = settleOrderStep(settling, variant);
            settling = next.state;
            if (primaryReplyPosts(settling) > 1)
              throw new Error(
                `${label}\nsettlement posted a second reply of attempt 1 at its step ${steps}`
              );
            if (next.settled) break;
          }
          expect({
            label,
            posts: primaryReplyPosts(settling),
            replyPosts: settling.replyPosts,
            stored: settling.stored,
          }).toEqual({ label, posts: 1, replyPosts: 1, stored: "stop-error" });
        }
        if (witnesses === 0)
          throw new Error(
            `no cell-cover order of claude/${kind}/${mode} ends inside a named withdrawal's Stop answer window`
          );
      });
    }
  }
}

test(`${host}: every /order cell of the attempt table has a cell-cover order`, () => {
  const covered = new Set<string>();
  for (const kind of ATTEMPT_KINDS) {
    for (const mode of handoffModesFor(host)) {
      const variant = { host, kind, mode };
      for (const order of sharedCellCover(kind, mode).orders) {
        let state = initialOrderState();
        for (const step of order) {
          covered.add(`${modelStateName(state)}/${step.event}/order`);
          state = advanceOrderState(state, step, variant);
        }
      }
    }
  }
  const unresolved: string[] = [];
  for (const cell of ORDER_ATTEMPT_CELLS) {
    if (!cell.hosts.includes(host)) continue;
    if (!covered.has(cell.key))
      unresolved.push(`${cell.key}: no cell-cover order of ${host} takes it`);
  }
  expect(unresolved).toEqual([]);
});
