import { describe, expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { isDeepStrictEqual } from "node:util";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { DispatchClient } from "@legion/envoy-client/dispatch-http";
import * as ts from "typescript";
import {
  ATTEMPT_MESSAGE_ID,
  FakeDispatch,
  formatOrder,
  labelledOrder,
  randomOrder,
  randomOrders,
  runOrder,
} from "./attempt-orders";
import { actor, fixtureToken, post, ReferenceDriver } from "./attempt-orders-reference";
import {
  ATTEMPT_HOSTS,
  ATTEMPT_KINDS,
  type AttemptHandoffMode,
  type AttemptHost,
  type AttemptKind,
  type AttemptOrder,
  advanceOrderState,
  cellBefore,
  expectedOutcome,
  formatOrderStep,
  handoffModesFor,
  initialOrderState,
  modelAfter,
  modelExpectation,
  nextOrderSteps,
  type OrderEvent,
  type OrderStep,
  type OrderVariant,
  RECOVERY_ATTEMPT_CELLS,
  SOURCE_ATTEMPT_CELLS,
  settleOrderState,
} from "./attempt-table";

/** Build scenario witnesses by selecting real, individually identified model boundaries. */
function scenario(
  events: readonly OrderEvent[],
  host: AttemptHost,
  kind: AttemptKind,
  mode: AttemptHandoffMode = handoffModesFor(host)[0]
): { order: AttemptOrder; variant: OrderVariant } {
  const variant = { host, kind, mode };
  let state = initialOrderState();
  const order: OrderStep[] = [];
  for (const event of events) {
    const step = nextOrderSteps(state, variant).steps.find(
      (step) => step.event === event && step.generation === state.generation
    );
    if (step === undefined)
      throw new Error(`No ${event} after ${order.map(formatOrderStep).join(" → ")}`);
    order.push(step);
    state = advanceOrderState(state, step, variant);
  }
  return { order, variant };
}

/**
 * Each operation the reference makes arrive at Dispatch along `order`, as
 * generation/route/ordinal: every request any prefix's state holds, and the Stop's answer.
 */
function referenceArrivals(order: AttemptOrder, variant: OrderVariant): string[] {
  const arrived = new Set<string>();
  let state = initialOrderState();
  for (const step of order) {
    state = advanceOrderState(state, step, variant);
    for (const { id } of state.requests) arrived.add(`${id.generation}/${id.route}/${id.ordinal}`);
    if (state.stopAnswerPending) arrived.add(`${state.stopGeneration}/stop-answer/1`);
  }
  return [...arrived].sort();
}

const initialFrame: OrderStep = { event: "frame", generation: 0, occurrence: 1 };

const repositoryRoot = join(import.meta.dir, "..", "..", "..");
/** The modifiers of `test` and `it` that take arguments of their own before the test's. */
const testModifiersWithArguments: Readonly<Record<string, true>> = {
  each: true,
  if: true,
  skipIf: true,
  todoIf: true,
  failingIf: true,
  concurrentIf: true,
  serialIf: true,
};
/** Whether `call` declares a test: `test(…)` or `it(…)` through any modifier, `test.each(rows)(…)`
 *  and `test.skipIf(…)(…)` among them, and not the modifier's own call. */
function isTestCall(call: ts.CallExpression): boolean {
  let callee = call.expression;
  if (
    ts.isPropertyAccessExpression(callee) &&
    Object.hasOwn(testModifiersWithArguments, callee.name.text)
  )
    return false;
  while (ts.isPropertyAccessExpression(callee) || ts.isCallExpression(callee))
    callee = callee.expression;
  return ts.isIdentifier(callee) && (callee.text === "test" || callee.text === "it");
}
/** `node` without the `as`, `satisfies` and parentheses around it. */
function bare(node: ts.Expression): ts.Expression {
  let inner = node;
  while (
    ts.isAsExpression(inner) ||
    ts.isSatisfiesExpression(inner) ||
    ts.isParenthesizedExpression(inner)
  )
    inner = inner.expression;
  return inner;
}
/**
 * The titles a test's title argument stands for, as its file writes them: a string, a template
 * with each `${…}` as written (a `test.each` title keeps its `%s`), or a name a `for…of` binds,
 * which stands for each string the loop's literal list hands it.
 */
function writtenTitles(title: ts.Expression): string[] {
  const node = bare(title);
  if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) return [node.text];
  if (ts.isTemplateExpression(node))
    return [
      node.head.text +
        node.templateSpans
          .map((span) => `\${${span.expression.getText()}}${span.literal.text}`)
          .join(""),
    ];
  if (!ts.isIdentifier(node)) return [];
  // The nearest loop that binds the name: as the whole element of its list, or as one position.
  for (let loop: ts.Node | undefined = node.parent; loop !== undefined; loop = loop.parent) {
    if (!ts.isForOfStatement(loop) || !ts.isVariableDeclarationList(loop.initializer)) continue;
    const binding = loop.initializer.declarations[0]?.name;
    let position: number | undefined;
    if (binding !== undefined && ts.isIdentifier(binding)) {
      if (binding.text !== node.text) continue;
    } else if (binding !== undefined && ts.isArrayBindingPattern(binding)) {
      position = binding.elements.findIndex(
        (element) =>
          ts.isBindingElement(element) &&
          ts.isIdentifier(element.name) &&
          element.name.text === node.text
      );
      if (position < 0) continue;
    } else continue;
    const list = bare(loop.expression);
    if (!ts.isArrayLiteralExpression(list)) return [];
    return list.elements.flatMap((element) => {
      const row = bare(element);
      if (position === undefined) return writtenTitles(row);
      const value = ts.isArrayLiteralExpression(row) ? row.elements[position] : undefined;
      return value === undefined ? [] : writtenTitles(value);
    });
  }
  return [];
}
/** Every title the repository's file `file` gives a test, as it writes it, or undefined where the
 *  file does not exist. A Go test file's titles are its `Test…` functions. */
function testTitles(file: string): ReadonlySet<string> | undefined {
  const path = join(repositoryRoot, file);
  if (!existsSync(path)) return undefined;
  const text = readFileSync(path, "utf8");
  if (file.endsWith("_test.go"))
    return new Set(
      Array.from(
        text.matchAll(/^func (Test\w+)\(\w+ \*testing\.T\)/gm),
        (match) => match[1]
      ).filter((title) => title !== undefined)
    );
  const titles = new Set<string>();
  const visit = (node: ts.Node): void => {
    const [title] = ts.isCallExpression(node) && isTestCall(node) ? node.arguments : [];
    if (title !== undefined) for (const written of writtenTitles(title)) titles.add(written);
    ts.forEachChild(node, visit);
  };
  visit(ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true));
  return titles;
}

test("every source or recovery cell of the attempt table names a witness test that its file holds by that title", () => {
  const files = new Map<string, ReadonlySet<string> | undefined>();
  const unresolved: string[] = [];
  for (const cell of [...SOURCE_ATTEMPT_CELLS, ...RECOVERY_ATTEMPT_CELLS]) {
    if (cell.tests.length === 0) unresolved.push(`${cell.key}: names no witness`);
    for (const { file, title } of cell.tests) {
      if (!files.has(file)) files.set(file, testTitles(file));
      const titles = files.get(file);
      if (titles === undefined) unresolved.push(`${cell.key}: ${file} does not exist`);
      else if (!titles.has(title))
        unresolved.push(`${cell.key}: ${file} has no test titled ${JSON.stringify(title)}`);
    }
  }
  expect(unresolved).toEqual([]);
});

test("a random order takes the initial frame, then draws each next step uniformly until the model offers none", () => {
  const variant = { host: "pi", kind: "plain", mode: "not-applicable" } as const;
  const tallies = new Map<number, number[]>();
  const { orders } = randomOrders(variant, { seed: 7, count: 4000 });
  for (const order of orders) {
    const [first] = order;
    expect(first).toEqual(initialFrame);
    if (first === undefined) throw new Error("an order holds no step");
    let state = advanceOrderState(initialOrderState(), first, variant);
    for (const [position, step] of order.entries()) {
      if (position === 0) continue;
      const { steps } = nextOrderSteps(state, variant);
      const choice = steps.findIndex((allowed) => isDeepStrictEqual(allowed, step));
      if (choice < 0) throw new Error(`${formatOrder(order)}: step ${position} is not allowed`);
      const counts = tallies.get(steps.length) ?? Array.from({ length: steps.length }, () => 0);
      counts[choice] = (counts[choice] ?? 0) + 1;
      tallies.set(steps.length, counts);
      state = advanceOrderState(state, step, variant);
    }
    const left = nextOrderSteps(state, variant).steps;
    if (left.length > 0)
      throw new Error(
        `${formatOrder(order)} stops where ${left.map(formatOrderStep).join(", ")} remain`
      );
  }
  // Seeded, so the tallies are fixed; the bound states the property, not a flaky sample.
  let checked = 0;
  for (const [options, counts] of tallies) {
    const draws = counts.reduce((sum, count) => sum + count, 0);
    const expected = draws / options;
    if (options < 2 || expected < 50) continue;
    for (const count of counts)
      expect(Math.abs(count - expected)).toBeLessThan(5 * Math.sqrt(expected));
    checked += draws;
  }
  expect(checked).toBeGreaterThan(0);
  const steps = orders.reduce((sum, order) => sum + order.length, 0);
  console.log(
    `pi/plain random seed 7: ${checked} draws checked for uniform weight; ${orders.length} full orders, mean ${(steps / orders.length).toFixed(2)} steps, longest ${Math.max(...orders.map((order) => order.length))}`
  );
});

test("random selections refuse a seed, index or count that is not an unsigned 32-bit integer", () => {
  const variant = { host: "codex", kind: "plain", mode: "not-applicable" } as const;
  for (const seed of [-1, 0.5, 2 ** 32, Number.NaN])
    expect(() => randomOrders(variant, { seed, count: 1 })).toThrow(
      `seed ${seed} is not an unsigned 32-bit integer`
    );
  expect(() => randomOrders(variant, { seed: 1, count: -1 })).toThrow("count -1");
  expect(() => randomOrder(variant, 1, 2 ** 32)).toThrow("index 4294967296");
  expect(() => randomOrder({ ...variant, mode: "bridge" }, 1, 0)).toThrow(
    "Invalid handoff mode codex/bridge"
  );
  expect(randomOrders(variant, { seed: 2 ** 32 - 1, count: 0 }).orders).toEqual([]);
});

test("Stop before a host effect stays schedulable, including before the restored process's first pass", () => {
  for (const host of ["claude", "pi"] as const) {
    for (const kind of ATTEMPT_KINDS) {
      const effect = kind === "plain" ? "write" : "command-start";
      const { order, variant } = scenario(
        ["frame", "accept", "answer", "stop", effect, "stop-answer"],
        host,
        kind
      );
      const state = order.reduce(
        (state, step) => advanceOrderState(state, step, variant),
        initialOrderState()
      );
      expect(modelExpectation(settleOrderState(state, variant), variant.kind)).toMatchObject({
        sees: "not-run",
        written: 0,
        commandRuns: 0,
        replyPosts: 0,
      });
    }
    const { order, variant } = scenario(
      ["frame", "accept", "answer", "restart", "stop", "stop-answer", "pass", "pass"],
      host,
      "plain"
    );
    const state = order.reduce(
      (state, step) => advanceOrderState(state, step, variant),
      initialOrderState()
    );
    expect(state.passes).toEqual([0, 2]);
    // Claude Code's bridge may still hold the line it was handed before the restart, so the Stop
    // leaves that Send unknown and a pass posts its cannot-tell reply; Oh My Pi's Stop withdraws it.
    expect(modelExpectation(settleOrderState(state, variant), variant.kind)).toMatchObject(
      host === "pi" ? { sees: "not-run" } : { sees: "stop-failed", replyPosts: 1, written: 0 }
    );
  }
});

test("an unsent Stop answer becomes a Stop error, not a silently recorded withdrawal", () => {
  for (const restart of [false, true]) {
    const events: OrderEvent[] = ["frame", "stop", ...(restart ? ["restart" as const] : [])];
    const { order, variant } = scenario(events, "pi", "plain");
    const state = order.reduce(
      (state, step) => advanceOrderState(state, step, variant),
      initialOrderState()
    );
    expect(modelExpectation(settleOrderState(state, variant), variant.kind)).toMatchObject({
      sees: "stop-failed",
      written: 0,
      replyPosts: 1,
      dispatch: { stored: "stop-error" },
    });
  }
});

// The host writes the tagged row of the Send it holds, and the process dies before the plugin
// saves that write. The restarted process reads the row back from the host's own transcript
// before any Stop can withdraw the Send, so the Send counts as written: the Stop withdraws and
// names nothing, no frame hands the Send over again, and recovery confirms its write. Claude
// Code's recovery asks Dispatch to recover the attempt first: the bridge's row names the attempt,
// but the restore holds that evidence in memory alone until Dispatch authorizes the attempt, and
// never saves it as the attempt's own write. Oh My Pi's startup recovery confirms the attempt its
// saved acceptance names. Where the restore cannot read the write back, the order is not
// enumerated: a Claude Code terminal prompt's row carries no tag, and Codex reads its marked row by
// a rule of its own.
test("a write whose save the process's death interrupts counts as written after the restart: the Stop names it not, and recovery confirms it", () => {
  for (const [host, mode, events, recovered] of [
    ["claude", "bridge", ["pass", "recover"], ["1/recover/1", "1/written/1"]],
    ["pi", "not-applicable", ["pass"], ["1/written/1"]],
  ] as const) {
    const { order, variant } = scenario(
      ["frame", "accept", "answer", "unsaved-write", "stop", "stop-answer", ...events],
      host,
      "plain",
      mode
    );
    const state = order.reduce(
      (state, step) => advanceOrderState(state, step, variant),
      initialOrderState()
    );
    expect({
      host,
      written: state.written,
      withdrawn: state.withdrawn,
      stored: state.stored,
    }).toEqual({ host, written: true, withdrawn: false, stored: "none" });
    expect({
      host,
      recovered: referenceArrivals(order, variant).filter(
        (key) => key.startsWith("1/") && !key.includes("stop-answer")
      ),
    }).toEqual({ host, recovered: [...recovered] });
    expect(modelExpectation(settleOrderState(state, variant), variant.kind)).toMatchObject({
      sees: "delivered",
      written: 1,
      replyPosts: 0,
      dispatch: { writeReceipt: "written", stored: "none" },
    });
  }
  for (const [host, kind, mode] of [
    ["claude", "plain", "mod-prompt"],
    ["claude", "command", "bridge"],
    ["codex", "plain", "not-applicable"],
    ["pi", "command", "not-applicable"],
  ] as const) {
    const { order, variant } = scenario(["frame", "accept", "answer"], host, kind, mode);
    const state = order.reduce(
      (state, step) => advanceOrderState(state, step, variant),
      initialOrderState()
    );
    expect({
      variant,
      unsaved: nextOrderSteps(state, variant).steps.some((step) => step.event === "unsaved-write"),
    }).toEqual({ variant, unsaved: false });
  }
});

test("queued, started and completed commands recover differently, and a started command is not an unstarted Stop candidate", () => {
  for (const host of ["claude", "pi"] as const) {
    for (const [middle, outcome, runs] of [
      [[], "not_sent", 0],
      [["command-start"], null, 1],
      [["command-start", "command-result"], "ran", 1],
    ] as const) {
      const { order, variant } = scenario(
        ["frame", "accept", "answer", ...middle, "restart"],
        host,
        "command"
      );
      const state = order.reduce(
        (state, step) => advanceOrderState(state, step, variant),
        initialOrderState()
      );
      expect(modelExpectation(settleOrderState(state, variant), variant.kind)).toMatchObject({
        written: 0,
        commandRuns: runs,
        dispatch: { commandOutcome: outcome },
      });
    }
    const { order, variant } = scenario(
      ["frame", "accept", "answer", "command-start", "restart", "stop"],
      host,
      "command"
    );
    const state = order.reduce(
      (state, step) => advanceOrderState(state, step, variant),
      initialOrderState()
    );
    expect(state.withdrawn).toBe(false);
    expect(modelExpectation(settleOrderState(state, variant), variant.kind).sees).toBe(
      "result-unknown"
    );
  }
});

test("host handoff completion never commits the broker ACK and live redelivery can read a stale snapshot", () => {
  const { order, variant } = scenario(
    ["frame", "accept", "answer", "handoff-complete", "redeliver"],
    "claude",
    "plain",
    "mod-prompt"
  );
  let state = order.reduce(
    (state, step) => advanceOrderState(state, step, variant),
    initialOrderState()
  );
  expect(state.hostHandoffComplete).toBe(true);
  expect(state.relayAckCommitted).toBe(false);
  expect(state.requests.some((request) => request.id.route === "recover")).toBe(true);
  state = advanceOrderState(state, { event: "restart", generation: 0, occurrence: 1 }, variant);
  expect(state.hostHandoffComplete).toBe(false);
  expect(state.relayAckCommitted).toBe(false);
});

test("settlement recreates a native receipt queued behind a dead recovery owner", () => {
  const { order, variant } = scenario(
    ["frame", "accept", "answer", "handoff-complete", "redeliver", "write", "restart", "pass"],
    "claude",
    "plain",
    "mod-prompt"
  );
  const state = order.reduce(
    (state, step) => advanceOrderState(state, step, variant),
    initialOrderState()
  );
  expect(state.written).toBe(true);
  expect(state.receipt).toBe(false);
  expect(modelExpectation(settleOrderState(state, variant), variant.kind)).toMatchObject({
    written: 1,
    replyPosts: 0,
    dispatch: { writeReceipt: "written" },
  });
});

test("settlement finishes a Codex recovery handoff before confirming its queued native write", () => {
  const { order, variant } = scenario(
    ["frame", "restart", "pass", "recover", "accept", "answer"],
    "codex",
    "plain"
  );
  const state = order.reduce(
    (state, step) => advanceOrderState(state, step, variant),
    initialOrderState()
  );
  expect(state.ready).toBe(true);
  expect(state.owner).toBe(true);
  expect(modelExpectation(settleOrderState(state, variant), variant.kind)).toMatchObject({
    written: 1,
    cards: 0,
    replyPosts: 0,
    dispatch: { writeReceipt: "written" },
  });
});

test("a live queued command's withdrawal still recovers after taking the no-acceptance path", () => {
  const { order, variant } = scenario(
    [
      "frame",
      "command-start",
      "restart",
      "redeliver",
      "recover",
      "accept",
      "answer",
      "stop",
      "pass",
      "pass",
    ],
    "pi",
    "command"
  );
  const state = order.reduce(
    (state, step) => advanceOrderState(state, step, variant),
    initialOrderState()
  );
  expect(state.unacceptedPathTaken).toBe(true);
  expect(state.command).toBe("queued");
  expect(modelExpectation(settleOrderState(state, variant), variant.kind)).toMatchObject({
    sees: "stop-failed",
    written: 0,
    commandRuns: 0,
    replyPosts: 1,
  });
});

test("a pass while an earlier pass still runs the step it started is coalesced, and a pass after that step recovers again", () => {
  for (const host of ATTEMPT_HOSTS) {
    for (const kind of ATTEMPT_KINDS) {
      for (const mode of handoffModesFor(host)) {
        const variant = { host, kind, mode };
        // An Oh My Pi pass walks no restored accepted Send, so its passes coalesce into the step
        // its restart's startup recovery starts at once for a restored withdrawal.
        const coalesced = [
          "frame@0.1",
          host === "pi" ? "stop@0.1" : "accept(0/accept/1)",
          "restart@0.1",
          "pass@1.1",
          "pass@1.2",
          "recover(1/recover/1)",
        ];
        // A Codex recovery hands the Send over inside the first pass's step.
        if (host === "codex" && kind === "plain") coalesced.push("handoff-complete@1.1");
        const cases: [readonly string[], string[]][] = [[coalesced, ["1/recover/1"]]];
        // Each step of an Oh My Pi pass settles what the pass walked, so no later pass of this
        // model recovers the attempt again.
        if (host === "claude")
          cases.push([
            [
              "frame@0.1",
              "accept(0/accept/1)",
              "restart@0.1",
              "pass@1.1",
              "recover(1/recover/1)",
              "pass@1.2",
            ],
            ["1/recover/1", "1/recover/2"],
          ]);
        for (const [labels, recovers] of cases) {
          const steps = labelledOrder(variant, labels);
          const order = `${host}/${kind}/${mode} ${formatOrder(steps)}`;
          expect({
            order,
            recovers: referenceArrivals(steps, variant).filter((key) =>
              key.startsWith("1/recover/")
            ),
          }).toEqual({ order, recovers });
        }
      }
    }
  }
});

test("a recovery answer captured before the dead process's /written committed makes the new process confirm its saved write, holding the attempt meanwhile", () => {
  for (const host of ATTEMPT_HOSTS) {
    for (const mode of handoffModesFor(host)) {
      const variant = { host, kind: "plain", mode } as const;
      // Oh My Pi's startup recovery confirms its saved write at the restart, with no recovery
      // read, although the dead process's `/written` has committed.
      const order = labelledOrder(
        variant,
        host === "pi"
          ? [
              "frame@0.1",
              "accept(0/accept/1)",
              "answer(0/accept/1)",
              "write@0.1",
              "reply(0/written/1)",
              "restart@0.1",
              "redeliver@1.1",
            ]
          : [
              "frame@0.1",
              "accept(0/accept/1)",
              "answer(0/accept/1)",
              ...(mode === "mod-prompt" ? ["handoff-complete@0.1"] : []),
              "write@0.1",
              "restart@0.1",
              "pass@1.1",
              "reply(0/written/1)",
              "recover(1/recover/1)",
              "redeliver@1.1",
            ]
      );
      // The redelivered frame waits behind the new confirmation and makes no request of its own.
      expect({ variant, arrivals: referenceArrivals(order, variant) }).toEqual({
        variant,
        arrivals:
          host === "pi"
            ? ["0/accept/1", "0/written/1", "1/written/1"]
            : ["0/accept/1", "0/written/1", "1/recover/1", "1/written/1"],
      });
      expect(
        nextOrderSteps(modelAfter(order, host, "plain", mode), variant).steps.map(formatOrderStep)
      ).toContain("reply(1/written/1)");
      expect(expectedOutcome(order, host, "plain", mode).key).toBe(`${host}/plain/${mode}/none/0`);
    }
  }
});

test("a Claude Code restart answers a command whose result it never saved as interrupted, and Oh My Pi answers its saved result, whichever reply commits first", () => {
  const started = [
    "frame@0.1",
    "accept(0/accept/1)",
    "answer(0/accept/1)",
    "command-start@0.1",
    "command-result@0.1",
    "restart@0.1",
    "pass@1.1",
  ];
  for (const [host, mode] of [
    ["claude", "bridge"],
    ["claude", "mod-prompt"],
    ["pi", "not-applicable"],
  ] as const) {
    const variant = { host, kind: "command", mode } as const;
    for (const newFirst of [true, false]) {
      const order = labelledOrder(variant, [
        ...started,
        ...(newFirst
          ? ["reply(1/reply/1)", "reply(0/reply/1)"]
          : ["reply(0/reply/1)", "reply(1/reply/1)"]),
      ]);
      // The old process's result can still commit first; the new process holds no saved result.
      const stored = host === "claude" && newFirst ? "unknown" : "ran";
      const outcome = expectedOutcome(order, host, "command", mode);
      expect({ order: formatOrder(order), key: outcome.key }).toEqual({
        order: formatOrder(order),
        key: `${host}/command/${mode}/${stored}/2`,
      });
      expect(outcome.expect).toMatchObject({
        sees: stored === "ran" ? "command-answered" : "result-unknown",
        dispatch: { stored: "reply", commandOutcome: stored === "ran" ? "ran" : null },
        replyPosts: 2,
        commandRuns: 1,
      });
    }
  }
});

test("Dispatch's record of the Stop's answer is no host knowledge: the restarted host, and Claude Code's live host at its next frame, ask Dispatch what it holds", () => {
  const stopped = ["frame@0.1", "stop@0.1", "stop-answer@0.1"];
  const restarted = ["0/accept/1", "0/stop-answer/1", "1/recover/1"];
  for (const host of ["claude", "pi"] as const) {
    for (const kind of ATTEMPT_KINDS) {
      for (const mode of handoffModesFor(host)) {
        const variant = { host, kind, mode };
        // Claude Code's frame or pass asks; Oh My Pi's startup recovery asks at the restart, and
        // its frame or pass then waits behind that step.
        const cases: [readonly string[], readonly string[]][] = [
          [[...stopped, "restart@0.1", "redeliver@1.1"], restarted],
          [[...stopped, "restart@0.1", "pass@1.1"], restarted],
        ];
        // The accept's answer was computed before the Stop's answer was recorded, so the live
        // host learns of that record only from the recovery its redelivered frame asks for. Oh My
        // Pi's frame reads its saved withdrawal instead, while no answer is owed (its case is in
        // the test of the frame of an attempt a Stop withdrew).
        if (host === "claude")
          cases.push([
            [
              "frame@0.1",
              "accept(0/accept/1)",
              "stop@0.1",
              "stop-answer@0.1",
              "answer(0/accept/1)",
              "redeliver@0.1",
            ],
            ["0/accept/1", "0/recover/1", "0/stop-answer/1"],
          ]);
        for (const [labels, arrivals] of cases) {
          const steps = labelledOrder(variant, labels);
          const order = `${host}/${kind}/${mode} ${formatOrder(steps)}`;
          expect({ order, arrivals: referenceArrivals(steps, variant) }).toEqual({
            order,
            arrivals: [...arrivals],
          });
          expect(expectedOutcome(steps, host, kind, mode).key).toBe(
            `${host}/${kind}/${mode}/withdrawn/0`
          );
        }
      }
    }
  }
});

test("a Stop withdraws no prompt the Claude mod holds, from the router's handoff after the accept's answer on, but withdraws a Send the router or the bridge still holds", () => {
  const handed = ["frame@0.1", "accept(0/accept/1)", "answer(0/accept/1)"];
  const cases: [AttemptHandoffMode, readonly string[], "none" | "withdrawn"][] = [
    ["mod-prompt", [...handed, "stop@0.1", "stop-answer@0.1", "handoff-complete@0.1"], "none"],
    [
      "mod-prompt",
      [...handed, "redeliver@0.1", "pass@0.1", "stop@0.1", "handoff-complete@0.1"],
      "none",
    ],
    [
      "mod-prompt",
      ["frame@0.1", "accept(0/accept/1)", "stop@0.1", "stop-answer@0.1", "answer(0/accept/1)"],
      "withdrawn",
    ],
    ["bridge", [...handed, "stop@0.1", "stop-answer@0.1", "handoff-complete@0.1"], "withdrawn"],
  ];
  for (const [mode, labels, stored] of cases) {
    const steps = labelledOrder({ host: "claude", kind: "plain", mode }, labels);
    const order = `${mode} ${formatOrder(steps)}`;
    const afterStop = modelAfter(
      steps.slice(0, labels.indexOf("stop@0.1") + 1),
      "claude",
      "plain",
      mode
    );
    expect({
      order,
      withdrawn: afterStop.withdrawn,
      key: expectedOutcome(steps, "claude", "plain", mode).key,
    }).toEqual({
      order,
      withdrawn: stored === "withdrawn",
      key: `claude/plain/${mode}/${stored}/0`,
    });
  }
  // The table's cell for the Stop's answer of a prompt the Stop left to the mod is Claude's.
  const prefix = labelledOrder({ host: "claude", kind: "plain", mode: "mod-prompt" }, [
    ...handed,
    "stop@0.1",
  ]);
  const cell = cellBefore(
    prefix,
    { event: "stop-answer", generation: 0, occurrence: 1 },
    "claude",
    "plain",
    "mod-prompt"
  );
  expect({ key: cell.key, hosts: cell.hosts }).toEqual({
    key: "accepted/stop-answer/order",
    hosts: ["claude"],
  });
});

test("a recovering frame posts its own confirmation of a saved write before it releases the attempt, so a pass queued behind it asks nothing", () => {
  const saved = [
    "frame@0.1",
    "accept(0/accept/1)",
    "answer(0/accept/1)",
    "write@0.1",
    "restart@0.1",
    "redeliver@1.1",
    "pass@1.1",
  ];
  for (const host of ATTEMPT_HOSTS) {
    for (const mode of handoffModesFor(host)) {
      const variant = { host, kind: "plain", mode } as const;
      const prefix =
        mode === "mod-prompt"
          ? [...saved.slice(0, 3), "handoff-complete@0.1", ...saved.slice(3)]
          : saved;
      // Oh My Pi's startup recovery confirms the saved write at the restart, before the frame's
      // turn comes: its frame recovers nothing, and the frame and the pass both wait behind that
      // confirmation.
      const recovered = host === "pi" ? [] : ["recover(1/recover/1)"];
      const recovery = host === "pi" ? [] : ["1/recover/1"];
      const cases: [readonly string[], readonly string[]][] = [
        [
          [...prefix, ...recovered],
          ["0/accept/1", "0/written/1", ...recovery, "1/written/1"],
        ],
      ];
      // The Claude Code report's witness: the dead process's /written commits meanwhile.
      if (host !== "codex")
        cases.push([
          [
            ...prefix,
            "stop@1.1",
            "stop-answer@1.1",
            "reply(0/written/1)",
            "reply-answer(0/written/1)",
            ...recovered,
          ],
          ["0/accept/1", "0/written/1", ...recovery, "1/stop-answer/1", "1/written/1"],
        ]);
      for (const [labels, arrivals] of cases) {
        const answered = labelledOrder(variant, labels);
        const order = `${host}/plain/${mode} ${formatOrder(answered)}`;
        expect({ order, arrivals: referenceArrivals(answered, variant) }).toEqual({
          order,
          arrivals: [...arrivals],
        });
        // Once the frame's confirmation is answered, the queued pass finds it and asks nothing.
        const steps = labelledOrder(variant, [
          ...labels,
          "reply(1/written/1)",
          "reply-answer(1/written/1)",
        ]);
        expect({
          order,
          arrivals: referenceArrivals(steps, variant),
          key: expectedOutcome(steps, host, "plain", mode).key,
        }).toEqual({ order, arrivals: [...arrivals], key: `${host}/plain/${mode}/none/0` });
      }
    }
  }
});

test("a Claude Stop settles frames queued behind its unanswered frame request without another recovery", () => {
  for (const kind of ATTEMPT_KINDS) {
    for (const mode of handoffModesFor("claude")) {
      const variant = { host: "claude", kind, mode } as const;
      const steps = labelledOrder(variant, [
        "frame@0.1",
        "redeliver@0.1",
        "stop@0.1",
        "accept(0/accept/1)",
        "answer(0/accept/1)",
      ]);
      const order = `${kind}/${mode} ${formatOrder(steps)}`;
      expect({ order, arrivals: referenceArrivals(steps, variant) }).toEqual({
        order,
        arrivals: ["0/accept/1", "0/stop-answer/1"],
      });
      expect(expectedOutcome(steps, "claude", kind, mode).key).toBe(
        `claude/${kind}/${mode}/stop-error/1`
      );
    }
  }
});

test("a recovery pass confirms a saved write inside its own step before it releases the attempt, so a frame queued behind it asks nothing", () => {
  const saved = [
    "frame@0.1",
    "accept(0/accept/1)",
    "answer(0/accept/1)",
    "write@0.1",
    "restart@0.1",
    "pass@1.1",
    "redeliver@1.1",
  ];
  for (const host of ATTEMPT_HOSTS) {
    for (const mode of handoffModesFor(host)) {
      const variant = { host, kind: "plain", mode } as const;
      const prefix =
        mode === "mod-prompt"
          ? [...saved.slice(0, 3), "handoff-complete@0.1", ...saved.slice(3)]
          : saved;
      // Oh My Pi's restart confirms the saved write in its startup recovery's step, which the
      // pass coalesces into: no recovery read, and the frame waits behind that confirmation.
      const labels = host === "pi" ? saved : [...prefix, "recover(1/recover/1)"];
      const arrivals =
        host === "pi"
          ? ["0/accept/1", "0/written/1", "1/written/1"]
          : ["0/accept/1", "0/written/1", "1/recover/1", "1/written/1"];
      const answered = labelledOrder(variant, labels);
      const order = `${host}/plain/${mode} ${formatOrder(answered)}`;
      expect({ order, arrivals: referenceArrivals(answered, variant) }).toEqual({
        order,
        arrivals,
      });
      // Once the pass's confirmation is answered, the queued frame finds it and asks nothing.
      const steps = labelledOrder(variant, [
        ...labels,
        "reply(1/written/1)",
        "reply-answer(1/written/1)",
      ]);
      expect({
        order,
        arrivals: referenceArrivals(steps, variant),
        key: expectedOutcome(steps, host, "plain", mode).key,
      }).toEqual({ order, arrivals, key: `${host}/plain/${mode}/none/0` });
    }
  }
});

test("a frame recovering an already handed-off Send claims the handoff for its step and drops queued passes", () => {
  for (const variant of [
    { host: "claude", kind: "plain", mode: "mod-prompt" },
    { host: "codex", kind: "plain", mode: "not-applicable" },
  ] as const) {
    const { host, mode } = variant;
    const labels = [
      "frame@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      "handoff-complete@0.1",
      "redeliver@0.1",
      "pass@0.1",
      "recover(0/recover/1)",
    ];
    const steps = labelledOrder(variant, labels);
    expect({
      order: `${host}/${mode} ${formatOrder(steps)}`,
      arrivals: referenceArrivals(steps, variant),
      key: expectedOutcome(steps, host, "plain", mode).key,
    }).toEqual({
      order: `${host}/${mode} ${formatOrder(steps)}`,
      arrivals: ["0/accept/1", "0/recover/1"],
      key: `${host}/plain/${mode}/none/0`,
    });
    // The claim ends with that frame's step, not with another handoff event.
    expect(modelAfter(steps, host, "plain", mode).frameHolds).toBe(false);
  }
});

test("an Oh My Pi restart runs its startup recovery at once, one pass's walk that is no bounded pass, while a Claude Code or Codex restart restores only", () => {
  const accepted = ["frame@0.1", "accept(0/accept/1)", "answer(0/accept/1)"];
  // Each order ends at the restart: what Oh My Pi's restarted process asks at once, and the
  // outcome the order keeps.
  const cases: [AttemptKind, readonly string[], readonly string[], string][] = [
    // A withdrawal an earlier process saved is owed its Stop answer at once.
    ["plain", ["frame@0.1", "stop@0.1", "restart@0.1"], ["1/recover/1"], "stop-error/1"],
    ["command", ["frame@0.1", "stop@0.1", "restart@0.1"], ["1/recover/1"], "stop-error/1"],
    [
      "plain",
      ["frame@0.1", "stop@0.1", "stop-answer@0.1", "restart@0.1"],
      ["1/recover/1"],
      "withdrawn/0",
    ],
    // A saved write not yet confirmed is confirmed directly, with no recovery read.
    ["plain", [...accepted, "write@0.1", "restart@0.1"], ["1/written/1"], "none/0"],
    // A restored command gets its reply: not sent, interrupted, or the result Oh My Pi saved.
    ["command", [...accepted, "restart@0.1"], ["1/reply/1"], "not-sent/1"],
    ["command", [...accepted, "command-start@0.1", "restart@0.1"], ["1/reply/1"], "unknown/1"],
    [
      "command",
      [...accepted, "command-start@0.1", "command-result@0.1", "restart@0.1"],
      ["1/reply/1"],
      "ran/2",
    ],
  ];
  for (const host of ATTEMPT_HOSTS) {
    for (const [kind, labels, restarted, outcome] of cases) {
      // Codex has no Stop and starts no command.
      if (
        host === "codex" &&
        labels.some((label) => label.startsWith("stop") || label.startsWith("command-"))
      )
        continue;
      for (const mode of handoffModesFor(host)) {
        const variant = { host, kind, mode };
        const steps = labelledOrder(variant, labels);
        const order = `${host}/${kind}/${mode} ${formatOrder(steps)}`;
        expect({
          order,
          restarted: referenceArrivals(steps, variant).filter((key) => key.startsWith("1/")),
        }).toEqual({ order, restarted: host === "pi" ? [...restarted] : [] });
        if (host !== "pi") continue;
        // The restart's own effect: both bounded passes of the restarted process remain, and the
        // order keeps its outcome.
        const state = modelAfter(steps, host, kind, mode);
        expect({
          order,
          passes: state.passes,
          pass: nextOrderSteps(state, variant).steps.some(
            (step) => formatOrderStep(step) === "pass@1.1"
          ),
          key: expectedOutcome(steps, host, kind, mode).key,
        }).toEqual({ order, passes: [0, 0], pass: true, key: `pi/${kind}/${mode}/${outcome}` });
      }
    }
  }
  // The startup step holds the attempt as a pass that started its step at once does, so the
  // restarted process's passes meanwhile are coalesced into it.
  for (const kind of ATTEMPT_KINDS) {
    const variant = { host: "pi", kind, mode: "not-applicable" } as const;
    const steps = labelledOrder(variant, [
      "frame@0.1",
      "stop@0.1",
      "restart@0.1",
      "pass@1.1",
      "pass@1.2",
    ]);
    const order = `pi/${kind} ${formatOrder(steps)}`;
    expect({ order, arrivals: referenceArrivals(steps, variant) }).toEqual({
      order,
      arrivals: ["0/accept/1", "0/stop-answer/1", "1/recover/1"],
    });
  }
});

test("an Oh My Pi pass walks only what its heartbeat walks: nothing for an accepted or reserved Send with no saved write, owed withdrawal or command record, or for a withdrawal whose answer is not owed yet", () => {
  const accepted = ["frame@0.1", "accept(0/accept/1)", "answer(0/accept/1)"];
  const reserved = ["frame@0.1", "accept(0/accept/1)", "restart@0.1", "pass@1.1", "pass@1.2"];
  const withdrawn = ["frame@0.1", "stop@0.1", "accept(0/accept/1)", "answer(0/accept/1)"];
  const cases: [AttemptKind, readonly string[], readonly string[], string][] = [
    // The Pi report's witness: a restored accepted Send that was never written.
    ["plain", [...accepted, "restart@0.1", "pass@1.1"], ["0/accept/1"], "none/0"],
    // A restored reservation whose accept committed unanswered, before any command record.
    ["plain", reserved, ["0/accept/1"], "none/0"],
    ["command", reserved, ["0/accept/1"], "ran/1"],
    // The live process's accepted Send, once its handoff returned.
    ["plain", [...accepted, "handoff-complete@0.1", "pass@0.1"], ["0/accept/1"], "none/0"],
    // A withdrawal whose Stop answer is not owed yet.
    ["plain", [...withdrawn, "pass@0.1"], ["0/accept/1", "0/stop-answer/1"], "stop-error/1"],
    ["command", [...withdrawn, "pass@0.1"], ["0/accept/1", "0/stop-answer/1"], "stop-error/1"],
  ];
  for (const [kind, labels, arrivals, outcome] of cases) {
    const variant = { host: "pi", kind, mode: "not-applicable" } as const;
    const steps = labelledOrder(variant, labels);
    const order = `pi/${kind} ${formatOrder(steps)}`;
    expect({
      order,
      arrivals: referenceArrivals(steps, variant),
      key: expectedOutcome(steps, "pi", kind).key,
    }).toEqual({ order, arrivals: [...arrivals], key: `pi/${kind}/not-applicable/${outcome}` });
  }
  // A Claude Code or Codex pass still asks Dispatch to recover the restored Send.
  for (const host of ["claude", "codex"] as const) {
    for (const mode of handoffModesFor(host)) {
      const variant = { host, kind: "plain", mode } as const;
      const steps = labelledOrder(variant, [...accepted, "restart@0.1", "pass@1.1"]);
      const order = `${host}/plain/${mode} ${formatOrder(steps)}`;
      expect({ order, arrivals: referenceArrivals(steps, variant) }).toEqual({
        order,
        arrivals: ["0/accept/1", "1/recover/1"],
      });
    }
  }
});

test("an Oh My Pi frame's claim on a plain Send's handoff ends when its handoff work returns: a redelivery that waited behind that work asks nothing, one while Pi's queue holds the input recovers, and its answer hands nothing over again", () => {
  const redelivered = ["frame@0.1", "accept(0/accept/1)", "answer(0/accept/1)", "redeliver@0.1"];
  for (const host of ATTEMPT_HOSTS) {
    for (const kind of ATTEMPT_KINDS) {
      // Codex refuses a slash Send at its accept's answer.
      if (host === "codex" && kind === "command") continue;
      for (const mode of handoffModesFor(host)) {
        const variant = { host, kind, mode };
        const steps = labelledOrder(variant, redelivered);
        const order = `${host}/${kind}/${mode} ${formatOrder(steps)}`;
        // Only Oh My Pi leaves the typed input to its queue; its slash command's handoff work
        // returns at the command's start, so that frame holds the attempt until then.
        expect({ order, arrivals: referenceArrivals(steps, variant) }).toEqual({
          order,
          arrivals:
            host === "pi" && kind === "plain" ? ["0/accept/1", "0/recover/1"] : ["0/accept/1"],
        });
      }
    }
  }
  const variant = { host: "pi", kind: "plain", mode: "not-applicable" } as const;
  // A redelivery that waited behind the first frame's accept takes its turn while that frame's
  // handoff work still runs: it finds the frame's claim and asks nothing.
  const queued = labelledOrder(variant, [
    "frame@0.1",
    "redeliver@0.1",
    "accept(0/accept/1)",
    "answer(0/accept/1)",
  ]);
  expect({ order: formatOrder(queued), arrivals: referenceArrivals(queued, variant) }).toEqual({
    order: formatOrder(queued),
    arrivals: ["0/accept/1"],
  });
  // The Pi report's plain order 7.
  const seven = labelledOrder(variant, [
    ...redelivered,
    "pass@0.1",
    "stop@0.1",
    "handoff-complete@0.1",
  ]);
  expect({
    order: formatOrder(seven),
    arrivals: referenceArrivals(seven, variant),
    key: expectedOutcome(seven, "pi", "plain").key,
  }).toEqual({
    order: formatOrder(seven),
    arrivals: ["0/accept/1", "0/recover/1", "0/stop-answer/1"],
    key: "pi/plain/not-applicable/stop-error/1",
  });
  // The recovery's answer hands nothing over again: the queue's handoff returns, Oh My Pi writes
  // the Send once, and the write's receipt is the only request after the recovery.
  const written = labelledOrder(variant, [
    ...redelivered,
    "recover(0/recover/1)",
    "handoff-complete@0.1",
    "write@0.1",
    "reply(0/written/1)",
    "reply-answer(0/written/1)",
  ]);
  expect({
    order: formatOrder(written),
    arrivals: referenceArrivals(written, variant),
    key: expectedOutcome(written, "pi", "plain").key,
  }).toEqual({
    order: formatOrder(written),
    arrivals: ["0/accept/1", "0/recover/1", "0/written/1"],
    key: "pi/plain/not-applicable/none/0",
  });
});

test("an Oh My Pi frame of an attempt a Stop withdrew reads the saved withdrawal and settles with no request while the Stop's answer is not owed", () => {
  const cases: [readonly string[], readonly string[], string][] = [
    // The Pi report's order 4 of each kind: the redelivered frame waits for the first frame's
    // accept, then reads the withdrawal.
    [
      ["frame@0.1", "stop@0.1", "redeliver@0.1", "accept(0/accept/1)", "answer(0/accept/1)"],
      ["0/accept/1", "0/stop-answer/1"],
      "stop-error/1",
    ],
    // The Stop's answer reached Dispatch before the accept's answer: the live process's next
    // frame still owes nothing.
    [
      [
        "frame@0.1",
        "accept(0/accept/1)",
        "stop@0.1",
        "stop-answer@0.1",
        "answer(0/accept/1)",
        "redeliver@0.1",
      ],
      ["0/accept/1", "0/stop-answer/1"],
      "withdrawn/0",
    ],
  ];
  for (const host of ["claude", "pi"] as const) {
    for (const kind of ATTEMPT_KINDS) {
      for (const mode of handoffModesFor(host)) {
        const variant = { host, kind, mode };
        for (const [labels, arrivals, outcome] of cases) {
          const steps = labelledOrder(variant, labels);
          const order = `${host}/${kind}/${mode} ${formatOrder(steps)}`;
          // Claude Code's frame asks Dispatch what it holds.
          expect({
            order,
            arrivals: referenceArrivals(steps, variant),
            key: expectedOutcome(steps, host, kind, mode).key,
          }).toEqual({
            order,
            arrivals: host === "pi" ? [...arrivals] : [...arrivals, "0/recover/1"].sort(),
            key: `${host}/${kind}/${mode}/${outcome}`,
          });
        }
      }
    }
  }
});

async function acceptedDispatch(body = "A person's Send"): Promise<FakeDispatch> {
  const dispatch = new FakeDispatch({ body });
  const accepting = post(dispatch, "accept");
  await dispatch.arrived("accept");
  dispatch.commitAccept();
  dispatch.answerAccept();
  await accepting;
  return dispatch;
}

describe("Dispatch at the held HTTP and agent-stream boundaries", () => {
  test("the real client receives held no-acceptance snapshots, idempotent accepts, a written receipt, and first-reply replays", async () => {
    const dispatch = new FakeDispatch({ body: "/model example" });
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential(fixtureToken),
      dispatch.fetch
    );
    const recovery = client
      .recoverMessageDelivery(ATTEMPT_MESSAGE_ID, 1, { actor })
      .catch((error: unknown) => error);
    await dispatch.arrived("recover");
    const accepting = client.acceptMessageDelivery(
      ATTEMPT_MESSAGE_ID,
      1,
      { actor },
      { writeReceipt: "required" }
    );
    await dispatch.arrived("accept");
    expect(dispatch.observation().accepted).toBe(false);
    dispatch.commitAccept();
    dispatch.answerRecover();
    expect(await recovery).toMatchObject({ code: "RECOVER_NO_ACCEPTANCE", status: 409 });
    dispatch.answerAccept();
    expect(await accepting).toMatchObject({
      accepted_as: "user_turn",
      body: "/model example",
      write_receipt: "pending",
    });
    const repeat = client.acceptMessageDelivery(
      ATTEMPT_MESSAGE_ID,
      1,
      { actor },
      { writeReceipt: "required" }
    );
    await dispatch.arrived("accept", 2);
    dispatch.commitAccept();
    dispatch.answerAccept();
    expect(await repeat).toMatchObject({ write_receipt: "pending" });
    const recovered = client.recoverMessageDelivery(ATTEMPT_MESSAGE_ID, 1, { actor });
    await dispatch.arrived("recover", 2);
    dispatch.answerRecover();
    expect(await recovered).toMatchObject({ accepted_as: "user_turn", write_receipt: "pending" });
    const writing = client.confirmMessageDeliveryWritten(ATTEMPT_MESSAGE_ID, 1, { actor });
    await dispatch.arrived("written");
    expect(dispatch.observation().writeReceipt).toBe("none");
    dispatch.commitReplies();
    expect(await writing).toMatchObject({
      write_receipt: "written",
      written_at: "2026-09-30T00:00:00Z",
    });
    const first = client.deliveryReply("message", ATTEMPT_MESSAGE_ID, {
      actor,
      attempt: 1,
      body: "first result",
      command_outcome: "ran",
    });
    await dispatch.arrived("reply");
    const second = client.deliveryReply("message", ATTEMPT_MESSAGE_ID, {
      actor,
      attempt: 1,
      body: "second result",
      command_outcome: "refused",
    });
    await dispatch.arrived("reply", 2);
    dispatch.commitReplies();
    await first;
    await second;
    expect(
      dispatch.posts.filter((post) => post.route === "reply").map((post) => post.body.body)
    ).toEqual(["first result", "second result"]);
    expect(dispatch.observation()).toEqual({
      accepted: true,
      writeReceipt: "written",
      stored: "reply",
      commandOutcome: "ran",
      commandResult: "first result",
    });
  });

  test("a new accept can commit before an old accept, whose answer must never wake a dead process", async () => {
    const dispatch = new FakeDispatch();
    const oldFetch = dispatch.fetch;
    let oldWoke = false;
    void post(dispatch, "accept", {}, oldFetch).then(() => {
      oldWoke = true;
    });
    await dispatch.arrived("accept");
    const oldID = dispatch.posts[0]?.sequence;
    expect(oldID).toBeDefined();
    dispatch.restartProcess();
    const recovering = post(dispatch, "recover");
    await dispatch.arrived("recover");
    dispatch.answerRecover();
    expect((await recovering).status).toBe(409);
    const accepting = post(dispatch, "accept");
    await dispatch.arrived("accept", 2);
    const newID = dispatch.posts.at(-1)?.sequence;
    expect(newID).toBeDefined();
    dispatch.commitAccept(newID);
    dispatch.answerAccept(newID);
    expect(await (await accepting).json()).toMatchObject({ accepted_as: "user_turn" });
    dispatch.commitAccept(oldID);
    dispatch.answerAccept(oldID);
    expect(oldWoke).toBe(false);
    expect(dispatch.observation().accepted).toBe(true);
    await expect(post(dispatch, "recover", {}, oldFetch)).rejects.toThrow("Dead generation 0");
    expect(dispatch.failure?.message).toContain("Dead generation 0");
  });

  test("reply commits and answers are separately targeted and can race in either commit order", async () => {
    const dispatch = await acceptedDispatch("/example");
    let firstAnswered = false;
    const first = post(dispatch, "reply", { body: "first" }).then((response) => {
      firstAnswered = true;
      return response;
    });
    await dispatch.arrived("reply");
    const firstID = dispatch.posts.at(-1)?.sequence;
    const second = post(dispatch, "reply", { body: "second", command_outcome: "ran" });
    await dispatch.arrived("reply", 2);
    const secondID = dispatch.posts.at(-1)?.sequence;
    if (firstID === undefined || secondID === undefined)
      throw new Error("Reply arrival lost its identity");
    dispatch.commitReply(secondID);
    dispatch.commitReply(firstID);
    expect(firstAnswered).toBe(false);
    expect(dispatch.replyPosts).toBe(2);
    dispatch.answerReply(firstID);
    dispatch.answerReply(secondID);
    expect(await (await first).json()).toMatchObject({ body: "second", duplicate: true });
    expect(await (await second).json()).toMatchObject({ body: "second" });
    expect(dispatch.observation().commandOutcome).toBe("ran");
  });

  test("error, positive write, body replacement, and intentional follow-up retain their different server semantics", async () => {
    const dispatch = await acceptedDispatch("/example");
    const written = post(dispatch, "written");
    await dispatch.arrived("written");
    dispatch.commitReplies();
    expect(await (await written).json()).toMatchObject({ written_at: "2026-09-30T00:00:00Z" });
    const error = post(dispatch, "reply", { error: "host failed" });
    await dispatch.arrived("reply");
    dispatch.commitReplies();
    expect(await (await error).json()).toMatchObject({
      state: "failed",
      written_at: "2026-09-30T00:00:00Z",
    });
    const body = post(dispatch, "reply", { body: "still waiting" });
    await dispatch.arrived("reply", 2);
    dispatch.commitReplies();
    expect((await body).status).toBe(201);
    const follow = post(
      dispatch,
      "reply",
      { body: "known output", command_outcome: "ran" },
      dispatch.fetch,
      true
    );
    await dispatch.arrived("reply", 3);
    dispatch.commitReplies();
    expect((await follow).status).toBe(201);
    expect(dispatch.observation()).toMatchObject({
      stored: "reply",
      writeReceipt: "written",
      commandOutcome: "ran",
    });
    const repeat = post(
      dispatch,
      "reply",
      { body: "known output", command_outcome: "refused" },
      dispatch.fetch,
      true
    );
    await dispatch.arrived("reply", 4);
    dispatch.commitReplies();
    expect(await (await repeat).json()).toMatchObject({ body: "known output", duplicate: true });
    expect(dispatch.observation().commandOutcome).toBe("ran");
  });

  test("a stale recovery stays stale across Stop; Stop's stream answer is not a reply HTTP post", async () => {
    const dispatch = await acceptedDispatch();
    const recovery = post(dispatch, "recover");
    await dispatch.arrived("recover");
    const stopID = dispatch.holdStopAnswer({
      v: 1,
      outcome: "stopped",
      withdrawn: [ATTEMPT_MESSAGE_ID],
    });
    expect(dispatch.commitReplies()).toBe(0);
    expect(dispatch.withdrawn).toBe(false);
    dispatch.answerStop(stopID);
    dispatch.answerRecover();
    expect(await (await recovery).json()).not.toHaveProperty("answered");
    const writing = post(dispatch, "written");
    await dispatch.arrived("written");
    dispatch.commitReplies();
    expect(await (await writing).json()).toMatchObject({
      answered: true,
      write_receipt: "written",
      withdrawn_at: "2026-09-30T00:00:00Z",
    });
    expect(dispatch.observation()).toMatchObject({ stored: "withdrawn", writeReceipt: "written" });
  });

  test("an unsent Stop answer is lost without restart, and an arrived HTTP reply survives restart", async () => {
    const dispatch = await acceptedDispatch("/example");
    dispatch.holdStopAnswer({ v: 1, outcome: "stopped", withdrawn: [ATTEMPT_MESSAGE_ID] });
    dispatch.loseStopAnswers();
    expect(dispatch.answerStop()).toBe(false);
    void post(dispatch, "reply", { body: "known refusal", command_outcome: "refused" });
    await dispatch.arrived("reply");
    const id = dispatch.posts.at(-1)?.sequence;
    if (id === undefined) throw new Error("No reply identity");
    dispatch.restartProcess();
    dispatch.commitReply(id);
    dispatch.answerReply(id);
    expect(dispatch.observation()).toMatchObject({ stored: "refusal", commandOutcome: "refused" });
    expect(dispatch.withdrawn).toBe(false);
  });

  test("the first committed command result or withdrawal wins in both server commit orders", async () => {
    for (const stopFirst of [false, true]) {
      const dispatch = await acceptedDispatch("/prompt-producing-example");
      const result = post(dispatch, "reply", { body: "produced a prompt", command_outcome: "ran" });
      await dispatch.arrived("reply");
      const id = dispatch.posts.at(-1)?.sequence;
      if (id === undefined) throw new Error("No command reply identity");
      const stop = dispatch.holdStopAnswer({
        v: 1,
        outcome: "stopped",
        withdrawn: [ATTEMPT_MESSAGE_ID],
      });
      if (stopFirst) dispatch.answerStop(stop);
      dispatch.commitReply(id);
      dispatch.answerReply(id);
      await result;
      if (!stopFirst) dispatch.answerStop(stop);
      expect(dispatch.observation()).toMatchObject(
        stopFirst
          ? { stored: "withdrawn", commandOutcome: null }
          : { stored: "reply", commandOutcome: "ran" }
      );
    }
  });

  test("written without acceptance is forbidden; recovery of a Stop error is answered without inventing a write", async () => {
    const dispatch = new FakeDispatch();
    const forbidden = post(dispatch, "written");
    await dispatch.arrived("written");
    dispatch.commitReplies();
    expect(await (await forbidden).json()).toMatchObject({ code: "ACCEPT_FORBIDDEN" });
    const accepting = post(dispatch, "accept");
    await dispatch.arrived("accept");
    dispatch.commitAccept();
    dispatch.answerAccept();
    await accepting;
    const error = post(dispatch, "reply", { error: "The Stop withdrew this Send." });
    await dispatch.arrived("reply");
    dispatch.commitReplies();
    await error;
    const recovered = post(dispatch, "recover");
    await dispatch.arrived("recover");
    dispatch.answerRecover();
    expect(await (await recovered).json()).toMatchObject({
      answered: true,
      state: "failed",
      write_receipt: "pending",
    });
    expect(dispatch.observation()).toEqual({
      accepted: true,
      writeReceipt: "none",
      stored: "stop-error",
      commandOutcome: null,
      commandResult: null,
    });
  });

  test("a stopped answer withdraws the attempt each entry names, and for a null entry alone the newest attempt at the press", async () => {
    const dispatch = new FakeDispatch();
    dispatch.openRetry();
    dispatch.pressStop();
    dispatch.openRetry();
    dispatch.answerStop(
      dispatch.holdStopAnswer({
        v: 1,
        outcome: "stopped",
        withdrawn: [ATTEMPT_MESSAGE_ID, ATTEMPT_MESSAGE_ID],
        withdrawn_attempts: [1, null],
      })
    );
    // Attempt 3 opened after the press, so the null entry withdraws attempt 2.
    expect(dispatch.withdrawnAttempts).toEqual([1, 2]);

    const answered = new FakeDispatch();
    answered.openRetry();
    const retryReply = await post(answered, "reply", { body: "done" }, answered.fetch, false, 2);
    expect(retryReply.status).toBe(201);
    answered.pressStop();
    answered.answerStop(
      answered.holdStopAnswer({
        v: 1,
        outcome: "stopped",
        withdrawn: [ATTEMPT_MESSAGE_ID, ATTEMPT_MESSAGE_ID],
        withdrawn_attempts: [null, 1],
      })
    );
    // The null entry chooses attempt 2, which the session already answered, so the Stop skips it.
    expect(answered.withdrawnAttempts).toEqual([1]);
  });

  test("only a body follow-up naming attempt 1, with no command outcome, moves off an attempt the session cannot answer", async () => {
    const dispatch = new FakeDispatch({ body: "/example" });
    dispatch.openRetry();
    dispatch.openRetry();
    dispatch.pressStop();
    dispatch.answerStop(
      dispatch.holdStopAnswer({
        v: 1,
        outcome: "stopped",
        withdrawn: [ATTEMPT_MESSAGE_ID, ATTEMPT_MESSAGE_ID],
        withdrawn_attempts: [1, 2],
      })
    );
    const reply = (body: Record<string, unknown>, followUp: boolean, attempt = 1) =>
      post(dispatch, "reply", body, dispatch.agentFetch, followUp, attempt);
    const stored = () => [1, 2, 3].map((attempt) => dispatch.observation(attempt).stored);
    const kept: [Record<string, unknown>, boolean, number][] = [
      [{ error: "The Stop withdrew this Send." }, true, 1],
      [{ body: "a first answer" }, false, 1],
      [{ body: "a later answer" }, true, 2],
    ];
    // Each is judged on the withdrawn attempt it names, though attempt 3 is open: Dispatch stores
    // nothing and answers that attempt as it stands.
    for (const [body, followUp, attempt] of kept) {
      const response = await reply(body, followUp, attempt);
      expect(response.status).toBe(200);
      expect(await response.json()).toMatchObject({
        attempt,
        withdrawn_at: "2026-09-30T00:00:00Z",
      });
    }
    // A command outcome is refused on attempt 1, which this session never accepted, and is not
    // moved either.
    const outcome = await reply({ body: "the command ran", command_outcome: "ran" }, true);
    expect(outcome.status).toBe(403);
    expect(await outcome.json()).toMatchObject({ code: "REPLY_FORBIDDEN" });
    expect(dispatch.observation(1)).toMatchObject({ stored: "withdrawn", commandOutcome: null });
    expect(stored()).toEqual(["withdrawn", "withdrawn", "none"]);
    // The earlier CLI's request moves to attempt 3, the session's one attempt no Stop withdrew.
    expect((await reply({ body: "The agent's answer." }, true)).status).toBe(201);
    expect(stored()).toEqual(["withdrawn", "withdrawn", "reply"]);
  });

  test("a moved follow-up lands on the session's accepted attempt no Stop withdrew, else its highest such attempt, else its highest", async () => {
    const cases = [
      // Attempt 2 is the accepted turn: it takes the reply, though attempt 3 is higher.
      {
        withdrawn: [1],
        accepted: true,
        answer: { body: "The agent's answer." },
        stored: ["withdrawn", "reply", "none"],
      },
      // No attempt is accepted: the highest attempt no Stop withdrew, attempt 2, takes it.
      {
        withdrawn: [1, 3],
        accepted: false,
        answer: { body: "The agent's answer." },
        stored: ["withdrawn", "reply", "withdrawn"],
      },
      // Every later attempt is withdrawn: the reply lands on the highest, attempt 3, which stores
      // nothing and answers as it stands.
      {
        withdrawn: [1, 2, 3],
        accepted: false,
        answer: { attempt: 3, withdrawn_at: "2026-09-30T00:00:00Z" },
        stored: ["withdrawn", "withdrawn", "withdrawn"],
      },
    ] satisfies {
      withdrawn: number[];
      accepted: boolean;
      answer: Record<string, string | number>;
      stored: ReturnType<FakeDispatch["observation"]>["stored"][];
    }[];
    for (const { withdrawn, accepted, answer, stored } of cases) {
      const dispatch = new FakeDispatch();
      dispatch.openRetry();
      if (accepted) {
        const accept = await post(dispatch, "accept", {}, dispatch.fetch, false, 2);
        expect(accept.status).toBe(200);
      }
      dispatch.openRetry();
      dispatch.pressStop();
      dispatch.answerStop(
        dispatch.holdStopAnswer({
          v: 1,
          outcome: "stopped",
          withdrawn: withdrawn.map(() => ATTEMPT_MESSAGE_ID),
          withdrawn_attempts: withdrawn,
        })
      );
      const moved = await post(
        dispatch,
        "reply",
        { body: "The agent's answer." },
        dispatch.agentFetch,
        true
      );
      expect(await moved.json()).toMatchObject(answer);
      expect([1, 2, 3].map((attempt) => dispatch.observation(attempt).stored)).toEqual(stored);
    }
  });

  test("the conversation read shows each attempt as Dispatch holds it, to a session in the conversation only", async () => {
    const dispatch = new FakeDispatch();
    dispatch.openRetry();
    dispatch.pressStop();
    dispatch.answerStop(
      dispatch.holdStopAnswer({
        v: 1,
        outcome: "stopped",
        withdrawn: [ATTEMPT_MESSAGE_ID],
        withdrawn_attempts: [2],
      })
    );
    const answered = await post(dispatch, "reply", { body: "the answer" }, dispatch.agentFetch);
    expect(answered.status).toBe(201);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential(fixtureToken),
      dispatch.fetch
    );
    const thread = await client.getMessageThread(ATTEMPT_MESSAGE_ID, actor.id);
    expect(
      thread.message.deliveries?.map((delivery) => [
        delivery.attempt,
        delivery.session_id,
        delivery.withdrawn_at ?? null,
      ])
    ).toEqual([
      [1, actor.id, null],
      [2, actor.id, "2026-09-30T00:00:00Z"],
    ]);
    expect(thread.replies?.map((reply) => [reply.body, reply.in_reply_to])).toEqual([
      ["the answer", ATTEMPT_MESSAGE_ID],
    ]);
    await expect(client.getMessageThread(ATTEMPT_MESSAGE_ID)).rejects.toMatchObject({
      status: 400,
      code: "SESSION_REQUIRED",
    });
    await expect(client.getMessageThread(ATTEMPT_MESSAGE_ID, "ses_other")).rejects.toMatchObject({
      status: 403,
      code: "THREAD_FORBIDDEN",
    });
  });
});

test("runOrder rejects an early or extra HTTP request at the step after which it arrives", async () => {
  const variant = { host: "claude", kind: "plain", mode: "mod-prompt" } as const;
  const order = labelledOrder(variant, [
    "frame@0.1",
    "accept(0/accept/1)",
    "answer(0/accept/1)",
    "handoff-complete@0.1",
    "redeliver@0.1",
    "write@0.1",
    "recover(0/recover/1)",
    "reply(0/written/1)",
    "reply-answer(0/written/1)",
  ]);
  expect((await runOrder(order, new ReferenceDriver(variant))).key).toBe(
    "claude/plain/mod-prompt/none/0"
  );
  // The receipt posts at the write, while the redelivered frame's /recover holds the attempt.
  await expect(runOrder(order, new ReferenceDriver(variant, "early-written"))).rejects.toThrow(
    /event write@0\.1;[\s\S]*arrived/
  );
  await expect(runOrder(order, new ReferenceDriver(variant, "extra-recover"))).rejects.toThrow(
    /event handoff-complete@0\.1;[\s\S]*arrived/
  );
});

describe("Claude Code's refusal of a retry a Stop withdrew before its frame's prepare", () => {
  // The retry's error reply posts only where Dispatch never recorded the Stop's answer naming
  // it. The witness orders distinguish each first-attempt outcome and each Stop-answer outcome.
  for (const kind of ATTEMPT_KINDS) {
    const handed = ["frame@0.1", "restart@0.1", "redeliver@1.1", "pass@1.1", "pass@1.2"];
    const effect = kind === "plain" ? "write@1.1" : "command-start@1.1";
    const written = [
      "frame@0.1",
      "redeliver@0.1",
      "pass@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      "write@0.1",
      ...handed.slice(1),
    ];
    // Each group's prefix before the retry and its Stop, the outcome where the Stop's answer is
    // lost, and the outcome where Dispatch recorded it.
    const groups: [string[], string, string][] = [
      [
        [...handed, effect],
        "none-false/stop-error-false/0/1",
        "withdrawn-false/withdrawn-false/0/0",
      ],
      [
        [...handed, effect, "accept(0/accept/1)"],
        "stop-error-true/stop-error-false/0/2",
        "withdrawn-true/withdrawn-false/0/0",
      ],
    ];
    if (kind === "plain")
      groups.push([written, "none-true/stop-error-false/0/1", "none-true/withdrawn-false/0/0"]);
    test(`the witness orders settle on their exact ORDER_OUTCOMES rows (${kind})`, async () => {
      const variant = { host: "claude", kind, mode: "bridge" } as const;
      for (const [prefix, lost, recorded] of groups) {
        for (const [answer, outcome] of [
          [[], lost],
          [["stop-answer@1.1"], recorded],
        ] as const) {
          const order = labelledOrder(variant, [...prefix, "retry@1.1", "stop@1.1", ...answer]);
          expect((await runOrder(order, new ReferenceDriver(variant))).key).toBe(
            `claude/${kind}/bridge/retry/${outcome}`
          );
        }
      }
    });

    for (const mode of handoffModesFor("claude")) {
      const variant = { host: "claude", kind, mode } as const;
      test(`a restarted process waits out the Stop's answer window and posts the error reply only where Dispatch recorded no withdrawal (${kind}/${mode})`, () => {
        for (const recorded of [false, true]) {
          const order = labelledOrder(variant, [
            "frame@0.1",
            "retry@0.1",
            "stop@0.1",
            ...(recorded ? ["stop-answer@0.1"] : []),
            "restart@0.1",
            "pass@1.1",
          ]);
          const restarted = modelAfter(order, "claude", kind, mode);
          expect(restarted.retry).toMatchObject({
            withdrawn: true,
            stopDue: false,
            confirmed: false,
          });
          // Attempt 1, which the same Stop withdrew and named, waits out that same window.
          expect(restarted).toMatchObject({ withdrawn: true, stopDue: false });
          expect(restarted.replyPosts).toBe(0);
          const settled = settleOrderState(restarted, variant);
          expect(settled.retry).toMatchObject({
            stored: recorded ? "withdrawn" : "stop-error",
            accepted: false,
            confirmed: true,
          });
          expect(settled.replyPosts).toBe(recorded ? 0 : 1);
        }
      });
    }
  }
});

describe("attempt-order oracle negative controls", () => {
  test("requires a final broker ACK even after delivery and its write receipt", async () => {
    const variant = { host: "pi", kind: "plain", mode: "not-applicable" } as const;
    await expect(runOrder([initialFrame], new ReferenceDriver(variant, "no-ack"))).rejects.toThrow(
      "No final broker-observed relay ACK"
    );
  });

  for (const kind of ATTEMPT_KINDS) {
    test(`rejects the forwarded frame ${kind === "plain" ? "body" : "command"}`, async () => {
      const variant = { host: "pi", kind, mode: "not-applicable" } as const;
      await expect(
        runOrder(
          [initialFrame],
          new ReferenceDriver(variant, kind === "plain" ? "wrong-body" : "wrong-command")
        )
      ).rejects.toThrow("native host input");
    });
  }

  test("rejects corrupt known command output with unchanged outcome categories", async () => {
    const variant = { host: "pi", kind: "command", mode: "not-applicable" } as const;
    await expect(
      runOrder([initialFrame], new ReferenceDriver(variant, "corrupt-result"))
    ).rejects.toThrow("commandResult");
  });
});

test("labelledOrder preserves rejection of the first disallowed label and its prefix", () => {
  const variant = { host: "pi", kind: "plain", mode: "not-applicable" } as const;
  expect(() => labelledOrder(variant, ["write@0.1"])).toThrow(
    "write@0.1 is no allowed step after []"
  );
  expect(() => labelledOrder(variant, ["frame@0.1", "frame@0.1"])).toThrow(
    "frame@0.1 is no allowed step after [frame@0.1]"
  );
});
