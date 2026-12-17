// The rows of claude-crash-recovery that judge how the bridge takes, gives back and decides a
// live Send, from taken-before-answer to lost-write-probe, and the lost-write fixtures the owned
// rows run. scripts/e2e/docs/claude-crash-recovery.md says what each row and control claims.
import { AssertionError } from "node:assert";
import { randomUUID } from "node:crypto";
import {
  closeSync,
  constants,
  existsSync,
  linkSync,
  mkdirSync,
  openSync,
  readFileSync,
  renameSync,
  rmSync,
  type StatsFs,
  statfsSync,
  symlinkSync,
  writeFileSync,
  writeSync,
} from "node:fs";
import { constants as osConstants } from "node:os";
import { dirname, join } from "node:path";
import {
  type Case,
  dump,
  dumps,
  Gate,
  type Identity,
  identity,
  loads,
  modelAnswers,
  monotonic,
  OSError,
  PAGE,
  peekPipe,
  READ_CALLS,
  type Rec,
  records,
  refuted,
  repr,
  require,
  SetupError,
  SHM,
  StopIteration,
  sameProcess,
  setup,
  sha,
  shellQuote,
  shmCopy,
  sleep,
  splitlines,
  straceCalls,
  TimeoutError,
  taken,
  tasksOf,
  time,
  transcriptAt,
  userTexts,
  Wire,
  WRITE_CALLS,
  waitFor,
} from "./harness";
import { firstRestartLine, instant } from "./rows-recovery";

function hex(): string {
  return randomUUID().replaceAll("-", "");
}

/** round(value, digits) for the evidence's figures. */
function round(value: number, digits: number): number {
  const scale = 10 ** digits;
  return Math.round(value * scale) / scale;
}

function count<T>(list: T[], item: T): number {
  return list.filter((x) => x === item).length;
}

function touch(path: string): void {
  closeSync(openSync(path, "a"));
}

/** re.escape(text), for a pattern of JavaScript's flavour. */
function escapeRegExp(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/** c.native, which throws before a native runs rather than reading null. */
function native(c: Case): Identity {
  if (c.native === null) throw new TypeError("the case has no native process");
  return c.native;
}

/** identity(pid)'s state, which throws once the process is gone rather than reading undefined. */
function processState(pid: number): string {
  const found = identity(pid);
  if (found === null) throw new TypeError(`process ${pid} has no identity`);
  return found.state;
}

/** sign without its open line, as the evidence keeps it. */
function withoutWire(sign: Rec): Rec {
  const { wire: _, ...rest } = sign;
  return rest;
}

// Bodies Claude Code 2.1.310 and 2.1.311 write no echo of: such a delivery is taken on its own row or
// on a result that names it alone.
export const TAG_BODIES: Record<string, string> = {
  "local-command-stdout":
    "<local-command-stdout>{token}: the person pasted this block. Reply OK only and call no tools.</local-command-stdout>",
  "bash-stdout":
    "<bash-stdout>{token}: the person pasted this output. Reply OK only and call no tools.</bash-stdout>",
};

export function seamEvents(c: Case, kind: string): Rec[] {
  return records(join(c.g, "seams.jsonl")).filter((e) => e.event === kind);
}

/**
 * The cut of both taken-* rows: an agent's message whose body Claude Code writes no echo of is
 * taken on a result that names it alone, after its turn reached the model. hold is the helper's
 * fault: hold_after_take holds the bridge once the store holds the take, before its answer, and the
 * kill comes there; hold_take holds the take's sync, and with atAnswer the kill comes at once when
 * the answer reaches the fixture. Answers the journal's row at the kill, the handover and the
 * takes it holds; label names the cut's facts.
 */
export async function takeCut(
  c: Case,
  atAnswer: boolean,
  hold: string | null,
  label: string
): Promise<[durable: Buffer, handover: Rec, takes: Rec[]]> {
  c.newAttempt(false, TAG_BODIES["local-command-stdout"]);
  if (hold) await c.control(hold);
  const wire = await c.send();
  let durable: Buffer;
  if (atAnswer) {
    const answer = await c.answer(wire, 90);
    setup(answer.ok === true, `the message was not answered taken: ${repr(answer)}`);
    durable = await c.crash(undefined, undefined, true);
  } else {
    const held = () =>
      seamEvents(c, "append_held").find((e) =>
        (e.added || []).some((r: Rec) => r.kind === "take" && r.uuid === c.uuid)
      ) ?? null;
    const event = await waitFor(
      held,
      "the store's append of the take, the bridge held before its answer",
      90
    );
    let early: Buffer;
    try {
      early = await wire.readline(0.5);
    } catch (error) {
      if (!(error instanceof TimeoutError)) throw error;
      early = Buffer.alloc(0);
    }
    setup(early.length === 0, `the bridge answered before the hold: ${repr(early)}`);
    c.event("take_append_held", { added: event.added });
    durable = await c.crash(undefined, undefined, true);
  }
  // bytes.strip() leaves a line of ASCII whitespace empty.
  const rows: Rec[] = splitlines(durable)
    .filter((line) => /[^\t\n\v\f\r ]/.test(line.toString("latin1")))
    .map((line) => loads(line));
  const handover = rows.find((r) => r.kind === "handover" && r.uuid === c.uuid) as Rec;
  setup(handover, "the journal's row holds no handover of the message");
  setup(
    modelAnswers(rows, handover.seq).length > 0,
    "no model answer reached Claude Code after the handover"
  );
  setup(!c.own(c.baseline), "the baseline transcript holds the message");
  const takes = rows.filter((r) => r.kind === "take" && r.uuid === c.uuid);
  c.fact({
    [label]: {
      attempt: c.uuid,
      hold,
      at_answer: atAnswer,
      handover_seq: handover.seq,
      line_sha256: sha(Buffer.from(handover.line, "base64")),
      takes,
    },
  });
  c.restoreProjects(c.baseline);
  return [durable, handover, takes];
}

/**
 * The claim of both taken-* rows: before any replay or repair, the restart lists the message
 * taken with its row missing, answers its redelivery taken, hands nothing over and starts no turn,
 * and keeps its exact frame and a decision that its row is missing.
 */
export async function listedTaken(c: Case, handover: Rec): Promise<Rec> {
  const restart = await firstRestartLine(c, "restart decision of the message");
  require(restart.includes("takes attempt") &&
    restart.includes("with its turn incomplete") &&
    restart.includes(
      "the journal holds a take of it"
    ), `the restart did not list the message taken with its row missing: ${restart}`);
  const log = splitlines(c.stderr());
  const first = log.findIndex((l) => l.includes(restart));
  if (first < 0) throw new StopIteration("");
  const earlier = log
    .slice(0, first)
    .filter((l) => l.includes(c.uuid) && (l.includes("over once") || l.includes("repair")));
  require(earlier.length ===
    0, `the restart replayed or repaired the message before it listed it: ${dumps(earlier)}`);
  const answer = await c.answer(await c.send());
  c.lastAnswer = answer;
  require(answer.ok === true, `the redelivery was not answered taken: ${repr(answer)}`);
  require(c.appendedHandovers().length === 0, "the restart handed the message over again");
  require(await c.idle(), "the restart started a turn");
  const decided = c
    .committed("decided", undefined, { uuid: c.uuid, outcome: "taken" })
    .map(([, r]) => r);
  require(decided.length > 0 &&
    !decided.some(
      (r) => r.row_found
    ), `no decision that the taken row is missing: ${dumps(decided)}`);
  const kept = records(c.journal).filter((r) => r.kind === "handover" && r.uuid === c.uuid);
  require(kept.length > 0 &&
    Buffer.from(kept[kept.length - 1].line, "base64").equals(
      Buffer.from(handover.line, "base64")
    ), "the journal lost the message's exact frame");
  return {
    restart,
    redelivery: answer,
    decided: decided[decided.length - 1],
    own_rows_after: c.ownRows().length,
  };
}

/**
 * taken-before-answer and taken-at-answer: a take on a result alone, a kill between the take's
 * record and its answer or as the answer arrives, a restart from the journal the store kept with the
 * message's row absent; then the same under answer-before-take, whose take is answered before its
 * record and whose late record the helper holds, killed at the answer.
 */
export async function takenRows(c: Case, atAnswer: boolean): Promise<void> {
  await c.prepare();
  let [, handover, takes] = await takeCut(c, atAnswer, atAnswer ? null : "hold_after_take", "cut");
  setup(
    takes.length === 1 && takes[0].evidence === "result",
    `the store does not hold one take from the result: ${dumps(takes)}`
  );
  await c.start();
  c.fact({ listed: await listedTaken(c, handover) });
  await c.crash();
  Object.assign(c.result, {
    control_seam: "hold_take",
    control_why_no_release_path:
      "the control's take record, which it writes after its answer, must stay unwritten until the kill at that answer, and a " +
      "release bridge's sync of it ends long before any outside kill can be placed in it",
  });
  await c.start(undefined, "answer-before-take", undefined, undefined, undefined, "seam");
  [, handover, takes] = await takeCut(c, true, "hold_take", "control_cut");
  await c.start();
  c.lastAnswer = null;
  await refuted(
    c,
    "answer-before-take",
    "the bridge answers a take before its record is durable",
    "the restart lists the message taken with its row missing",
    () => listedTaken(c, handover),
    () => ({
      restart_log: c.restartLines(),
      replay_handovers: c.appendedHandovers().length,
      answer: c.lastAnswer,
    })
  );
}

/**
 * A receipts connection as claude-envoy opens one, reading transcript_unread and rehand lines.
 * It acknowledges each line as the plugin does: a rehand line at once, as the plugin does once it
 * has saved the row, and every other line once read. lines keeps them all.
 */
export class Receipts {
  readonly lines: Rec[] = [];

  private constructor(
    readonly c: Case,
    readonly wire: Wire
  ) {}

  static async open(c: Case, label: string): Promise<Receipts> {
    const wire = await Wire.open(c.inbox, {
      kind: "receipts",
      id: label,
      reads: ["transcript_unread", "rehand"],
    });
    const receipts = new Receipts(c, wire);
    await waitFor(
      () => c.stderr().includes(`receipts connection ${label} opened`),
      "receipts connection registered"
    );
    c.daemon(() => receipts.run());
    return receipts;
  }

  async run(): Promise<void> {
    for (;;) {
      let line: Rec;
      try {
        line = await this.wire.read(3600);
      } catch {
        return;
      }
      this.c.event("receipt", { line });
      this.lines.push(line);
      const ack: Rec = {
        kind: "ack",
        id: line.id ?? null,
        uuid: line.uuid ?? null,
        of: line.kind ?? null,
      };
      if (line.kind === "refused") ack.count = line.count ?? null;
      try {
        await this.wire.send(ack);
      } catch {
        return;
      }
    }
  }

  of(kind: string, attempt: string): Rec[] {
    return this.lines.filter((line) => line.kind === kind && line.uuid === attempt);
  }
}

/** The bridge's turns watch: the turn the bridge runs, as its inbox reports it. */
export class Turns {
  turn: unknown = null;

  private constructor(readonly wire: Wire) {}

  static async open(c: Case): Promise<Turns> {
    const turns = new Turns(await Wire.open(c.inbox, { kind: "turns", id: "fixture-turns" }));
    c.daemon(() => turns.run());
    return turns;
  }

  async run(): Promise<void> {
    for (;;) {
      let state: Rec;
      try {
        state = await this.wire.read(3600);
      } catch {
        return;
      }
      this.turn = state.running ? (state.turn ?? null) : null;
    }
  }
}

/** Sends a person's Stop of turn, as the plugin writes it, and answers the bridge's answer. */
export async function stop(c: Case, turn: unknown, waitMs: number): Promise<Rec> {
  const line = { kind: "stop", id: `fixture-stop-${hex().slice(0, 8)}`, turn, wait_ms: waitMs };
  c.event("stop_request", { line });
  const wire = await Wire.open(c.inbox, line);
  let answer: Rec;
  try {
    answer = await wire.read(waitMs / 1000 + 30);
  } finally {
    wire.close();
  }
  c.event("stop_answer", { answer });
  return answer;
}

/**
 * How many inputs wait in Claude Code's queue, by its transcript's queue-operation rows: the
 * enqueues less the dequeues and removals. An enqueue row of a frame carries no content.
 */
export function enqueued(c: Case): number {
  const ops = c
    .nativeRows()
    .filter(([, r]) => r.type === "queue-operation")
    .map(([, r]) => r.operation);
  return count(ops, "enqueue") - count(ops, "dequeue") - count(ops, "remove");
}

export async function stopNative(c: Case): Promise<void> {
  process.kill(native(c).pid, "SIGSTOP");
  await waitFor(() => processState(native(c).pid) === "T", "Claude Code stopped");
  c.event("native_sigstop", { identity: identity(native(c).pid) });
}

export function continueNative(c: Case): void {
  process.kill(native(c).pid, "SIGCONT");
  c.event("native_sigcont", { identity: identity(native(c).pid) });
}

/**
 * Hands the target over as the next step of a Send A whose model answer takes 2.5 s while a 3 s
 * background task ends: the task's notice waits for A's turn, which has no tool call to fold it
 * into, so Claude Code starts the turn of its own for it as A's turn ends; the bridge hands the
 * target over at A's result, and the target waits in Claude Code's queue behind that turn, whose
 * model request the provider holds until releaseProvider. A release bridge sees Claude Code's
 * own turn begin and hands nothing over while it runs, so only a step's end reaches that window.
 * Answers the target's open line.
 */
export async function behindOwnTurn(c: Case): Promise<Wire> {
  c.background = true;
  const bg = { id: `bg-${hex().slice(0, 8)}`, uuid: randomUUID(), content: "CF_START_BG" };
  setup(taken(await c.answer(await c.send(bg))), "background starter not taken");
  await waitFor(() => c.idle(), "background starter turn end");
  c.background = false;
  await sleep(1);
  const a = laterFrame();
  c.slow = [a.content, 2.5];
  c.ownGate = new Gate();
  const aWire = await c.send(a);
  await waitFor(
    () =>
      records(join(c.d, "timeline.jsonl"))
        .slice(-50)
        .some((e) => e.event === "provider_slow"),
    "A's model request",
    30
  );
  const wire = await c.send();
  setup(taken(await c.answer(aWire, 60)), "A was not taken");
  await waitFor(() => c.appendedHandovers(), "the target's handover at A's end", 30);
  c.slow = null;
  await waitFor(
    () =>
      records(join(c.d, "timeline.jsonl"))
        .slice(-400)
        .some((e) => e.event === "provider_own_turn_waiting"),
    "Claude Code's own turn for its task asks its model",
    30
  );
  await waitFor(() => enqueued(c) > 0, "Claude Code queues the target behind its own turn", 30);
  return wire;
}

export function releaseProvider(c: Case): void {
  for (const name of ["responseGate", "ownGate"] as const) {
    const gate = c[name];
    c[name] = null;
    gate?.set();
  }
}

// A UserPromptSubmit hook of the person's own settings, run by bun: it logs each run, refuses once a
// prompt that holds the words of a file refuse-<words> in {dir}, removing that file, and holds a
// prompt that holds the words of a file hold-<words> while that file exists. installRefusingHook
// gives each {name} its value as a string literal.
export const REOFFER_HOOK = `import { appendFileSync, readdirSync, unlinkSync, writeSync } from "node:fs";
import { join } from "node:path";
const event = JSON.parse(await Bun.stdin.text());
const prompt = event.prompt || "";
appendFileSync({runs}, JSON.stringify({ prompt: prompt.slice(0, 300), pid: process.pid, at: Date.now() / 1000 }) + "\\n");
for (const name of readdirSync({dir})) {
  if (name.startsWith("refuse-") && prompt.includes(name.slice("refuse-".length))) {
    unlinkSync(join({dir}, name));
    writeSync(2, "CF_REFUSED_BY_HOOK\\n");
    process.exit(2);
  }
}
const deadline = performance.now() + 60_000;
while (readdirSync({dir}).some((n) => n.startsWith("hold-") && prompt.includes(n.slice("hold-".length))) && performance.now() < deadline) {
  await Bun.sleep(50);
}
`;

/**
 * A UserPromptSubmit hook of the person's own settings that refuses, once, a prompt holding the
 * words of a file refuse-<words> in its directory, and removes that file; and holds a prompt holding
 * the words of a file hold-<words> while that file exists.
 */
export function installRefusingHook(c: Case): string {
  const hooks = join(c.d, "hooks");
  mkdirSync(hooks);
  const script = join(c.d, "reoffer-hook.js");
  writeFileSync(
    script,
    REOFFER_HOOK.replaceAll("{runs}", JSON.stringify(join(c.d, "hook-runs.jsonl"))).replaceAll(
      "{dir}",
      JSON.stringify(hooks)
    )
  );
  dump(join(c.config, "settings.json"), {
    hooks: {
      UserPromptSubmit: [
        {
          hooks: [{ type: "command", command: `${shellQuote(c.args.bun)} ${shellQuote(script)}` }],
        },
      ],
    },
  });
  return hooks;
}

/**
 * The first line's answer where Claude Code showed it left its queue unrun: not taken, or, for a
 * marked line answered undecided first, its refused receipt line. Answers the drop it names.
 */
export async function notTakenFirst(c: Case, wire: Wire, receipts: Receipts): Promise<Rec> {
  const first = await c.answer(wire, 90);
  if (first.code === "undecided") {
    const refused = (
      await waitFor(
        () => receipts.of("refused", c.uuid),
        "the refused line of the undecided Send",
        90
      )
    )[0];
    return { answer: first, refused, drop: refused.drop };
  }
  setup(!first.ok && !first.code, `the first line was not answered not taken: ${repr(first)}`);
  return { answer: first, drop: first.drop };
}

/** A UserPromptSubmit hook blocks the frame at its own turn's start. */
export async function signHookBlock(c: Case, receipts: Receipts, hooks: string): Promise<Rec> {
  const refuse = join(hooks, `refuse-${c.token}`);
  touch(refuse);
  const sign = await notTakenFirst(c, await c.send(), receipts);
  setup(!existsSync(refuse), "the hook did not refuse the frame");
  return sign;
}

/**
 * The frame waits in Claude Code's queue behind its own turn (behindOwnTurn), and a
 * UserPromptSubmit hook drops it at that turn's fold point: a queue-operation removal,
 * dropped_by_hook, names it.
 */
export async function signHookDrop(c: Case, receipts: Receipts, hooks: string): Promise<Rec> {
  const refuse = join(hooks, `refuse-${c.token}`);
  touch(refuse);
  const wire = await behindOwnTurn(c);
  c.foldTool = 1;
  releaseProvider(c);
  const sign = await notTakenFirst(c, wire, receipts);
  const removal = c
    .nativeRows()
    .map(([, r]) => r)
    .filter(
      (r) => r.type === "queue-operation" && r.operation === "remove" && r.commandUuid === c.uuid
    );
  setup(
    removal.length > 0 && removal[0].reason === "dropped_by_hook",
    `the transcript holds no hook's removal of the frame: ${dumps(removal)}`
  );
  await waitFor(() => c.idle(), "Claude Code's own turn ends", 60);
  return { ...sign, removal: removal[0] };
}

/**
 * The frame waits in Claude Code's queue behind its own turn (behindOwnTurn); a Stop's cancel
 * and interrupt reach a Claude Code stopped with SIGSTOP, so the Stop answers not_taken at its bound
 * and gives back what it took; then Claude Code reads the cancel and drops the frame unrun,
 * cancelled true.
 */
export async function signStopCancel(c: Case, _receipts: Receipts, _hooks: string): Promise<Rec> {
  const turns = await Turns.open(c);
  const wire = await behindOwnTurn(c);
  const turn = await waitFor(() => turns.turn, "the bridge's turn of the frame");
  await stopNative(c);
  const answer = await stop(c, turn, 1500);
  continueNative(c);
  releaseProvider(c);
  setup(
    answer.outcome === "not_taken",
    `the Stop did not answer not_taken at its bound: ${repr(answer)}`
  );
  const cancelled = await waitFor(
    () => splitlines(c.stderr()).filter((l) => l.includes(c.uuid) && l.includes("cancelled true")),
    "Claude Code drops the frame at the cancel"
  );
  turns.wire.close();
  return { stop: answer, cancel: cancelled[0], wire };
}

/**
 * An agent's message whose UserPromptSubmit hook the person's settings hold; a Stop during that
 * hook ends the message's turn before its prompt is checked, which Claude Code reports with a
 * result that names it with no turn and a prompt_check error.
 */
export async function signStopPromptCheck(
  c: Case,
  receipts: Receipts,
  hooks: string
): Promise<Rec> {
  const turns = await Turns.open(c);
  const hold = join(hooks, `hold-${c.token}`);
  touch(hold);
  const wire = await c.send();
  await waitFor(() => c.appendedHandovers(), "the message's handover");
  await waitFor(
    () => records(join(c.d, "hook-runs.jsonl")).some((r) => (r.prompt || "").includes(c.token)),
    "the hook holds the message",
    30
  );
  const turn = await waitFor(() => turns.turn, "the bridge's turn of the message");
  const answers: Rec[] = [];
  c.daemon(async () => {
    answers.push(await stop(c, turn, 4000));
  });
  let sign: Rec;
  try {
    sign = await notTakenFirst(c, wire, receipts);
  } finally {
    rmSync(hold, { force: true });
  }
  await waitFor(() => answers, "the Stop answer", 30);
  await waitFor(() => c.idle(), "the stopped turn ends", 60);
  turns.wire.close();
  return { ...sign, stop: answers[0] };
}

/**
 * The claim of every reoffer- row: after Claude Code's sign that the frame left its queue unrun,
 * the frame goes to it once more under a row id of the bridge's own, after its client acknowledged
 * that row where the line is marked, and runs once, under that row; its take keeps the attempt's own
 * id and uuid, and the frame's own uuid is never written to that Claude Code again. redeliver is
 * whether Envoy delivers the line again, as after a not-taken answer, or the bridge gives it back.
 */
export async function reofferedOnce(
  c: Case,
  receipts: Receipts,
  sign: Rec,
  redeliver: boolean
): Promise<Rec> {
  const wire: Wire = redeliver ? await c.send() : sign.wire;
  try {
    await waitFor(() => c.appendedHandovers().length >= 2, "the frame handed over once more", 60);
  } catch (error) {
    if (!(error instanceof TimeoutError)) throw error;
    throw new AssertionError({
      message: `the frame was not handed over once more after the sign: ${dumps(withoutWire(sign))}`,
    });
  }
  const [first, again] = c.appendedHandovers().slice(0, 2);
  const firstUuid = loads(Buffer.from(first.line, "base64")).uuid;
  const againUuid = loads(Buffer.from(again.line, "base64")).uuid;
  require(firstUuid === c.uuid &&
    !first.row_uuid, `the first handover was not under the attempt uuid: ${firstUuid}`);
  const row = again.row_uuid;
  require(row &&
    row !== c.uuid &&
    againUuid ===
      row, `the frame went again under ${againUuid}, not under a row id of the bridge own`);
  let answer: Rec;
  try {
    answer = await c.answer(wire, 90);
  } catch (error) {
    if (!(error instanceof TimeoutError)) throw error;
    throw new AssertionError({ message: "the frame handed over again was never answered" });
  }
  c.lastAnswer = answer;
  require(taken(answer) &&
    answer.id ===
      c.frame.id, `the frame handed over again was not answered taken: ${repr(answer)}`);
  if (c.frame.take_receipts) {
    const rehand = receipts.of("rehand", c.uuid);
    require(rehand.length > 0 &&
      rehand[0].row_uuid === row, `no rehand line announced the row: ${dumps(rehand)}`);
    if (!answer.ok) {
      await waitFor(() => receipts.of("settled", c.uuid), "the settled line of the take", 60);
    }
  } else {
    // An agent's message names no Dispatch message, and its row id is told to no client, so its
    // answer names its own uuid alone (namedRow).
    require(!answer.row_uuid, `the agent's message's take names a row no client was told of: ${repr(answer)}`);
  }
  await waitFor(() => c.idle(), "the frame's turn ends", 90);
  const rows = c
    .nativeRows()
    .map(([, r]) => r)
    .filter((r) => r.type === "user" && (r.uuid === c.uuid || r.uuid === row));
  require(rows.length === 1 &&
    rows[0].uuid === row &&
    JSON.stringify(rows[0].message ?? null).includes(
      c.token
    ), `the transcript does not hold one row of the frame under the row id alone: ${dumps(rows.map((r) => r.uuid))}`);
  // A hook's block notice may quote the words in another block; the frame's message is its own text block.
  const counts = c.requests
    .filter((r) => r.generation === c.gen)
    .map((r) => count(userTexts(r.body), c.frame.content));
  require(counts.length > 0 &&
    Math.max(...counts) ===
      1, `a model request holds the frame ${Math.max(...(counts.length > 0 ? counts : [0]))} times, not once`);
  require(c.appendedHandovers().length ===
    2, `the frame was handed over ${c.appendedHandovers().length} times, not twice`);
  return {
    sign: withoutWire(sign),
    row,
    answer,
    settled: receipts.of("settled", c.uuid),
    handover_seqs: [first.seq, again.seq],
  };
}

type Sign = (c: Case, receipts: Receipts, hooks: string) => Promise<Rec>;

export const REOFFER_SIGNS: Record<string, [make: Sign, marked: boolean, redeliver: boolean]> = {
  "hook-block": [signHookBlock, true, true],
  "hook-drop": [signHookDrop, true, true],
  "stop-cancel": [signStopCancel, true, false],
  "stop-prompt-check": [signStopPromptCheck, false, true],
};
export const REOFFER_REPEATS = 3;
// The longest a row runs: steady-traffic's 60 s of Sends, its drain and its control's are the
// longest, about 15 minutes.
export const ROW_SECONDS = 1800;

/**
 * reoffer-<kind>: on real Claude Code, a sign that the frame left Claude Code's queue unrun, three
 * times in one session; each time the frame runs once more under a row id of the bridge's own and
 * never again under its own uuid. Then the same under rehand-same-uuid, which writes the frame again
 * under the uuid Claude Code read.
 */
export async function reoffer(c: Case, kind: string): Promise<void> {
  const [makeSign, marked, redeliver] = REOFFER_SIGNS[kind];
  const hooks = installRefusingHook(c);
  await c.prepare();
  let receipts = await Receipts.open(c, "fixture-reoffer");
  const repeats: Rec[] = [];
  for (let i = 0; i < REOFFER_REPEATS; i++) {
    c.newAttempt(marked, undefined, marked);
    const sign = await makeSign(c, receipts, hooks);
    const attempt = c.uuid;
    repeats.push({ attempt, ...(await reofferedOnce(c, receipts, sign, redeliver)) });
  }
  c.fact({ repeats });
  await c.crash();
  await c.start(undefined, "rehand-same-uuid");
  receipts = await Receipts.open(c, "fixture-reoffer-control");
  c.newAttempt(marked, undefined, marked);
  const sign = await makeSign(c, receipts, hooks);
  c.lastAnswer = null;
  await refuted(
    c,
    "rehand-same-uuid",
    "the bridge writes a frame Claude Code dropped again under the uuid it read",
    "the frame runs once more under a row id of its own",
    () => reofferedOnce(c, receipts, sign, redeliver),
    () => ({
      sign: withoutWire(sign),
      answer: c.lastAnswer,
      handovers: c.appendedHandovers().length,
      own_rows: c.ownRows().length,
    })
  );
}

/** The newest handover of the attempt in the generation's journal file. */
export function journalHandover(c: Case, attempt?: string | null): Rec | null {
  const found = records(c.journal).filter(
    (r) => r.kind === "handover" && r.uuid === (attempt || c.uuid)
  );
  return found.at(-1) ?? null;
}

/**
 * Makes every later read of the transcript fail in the live session, after its first read
 * succeeded: a directory where a transcript file of the session would be.
 */
export function placeReadFault(c: Case): void {
  c.transcriptPath();
  const path = join(c.config, "projects", "unreadable", `${c.sid}.jsonl`);
  mkdirSync(dirname(path), { recursive: true });
  mkdirSync(path);
  c.event("native_read_poison", { path, live: true });
}

/** Lets the live session's reads of the transcript succeed again: takes away the directory
 * placeReadFault put where a transcript file of the session would be. */
export function clearReadFault(c: Case): void {
  const path = join(c.config, "projects", "unreadable", `${c.sid}.jsonl`);
  rmSync(path, { recursive: true });
  c.event("native_read_poison_removed", { path, live: true });
}

/**
 * What a line's answer says the bridge decided: taken (a take answer, or transcript_unread on a
 * take that stands), withdrawn, not_taken, or undecided (undecided, or transcript_unread that claims
 * no take).
 */
export function decisionOf(answer: Rec): string {
  const code = answer.code;
  if (
    taken(answer) ||
    (code === "transcript_unread" && (answer.error || "").includes("Claude Code took this"))
  ) {
    return "taken";
  }
  if (code === "withdrawn") return "withdrawn";
  if (code === "undecided" || code === "transcript_unread") return "undecided";
  if (!answer.ok && !code) return "not_taken";
  return `other ${code ?? "None"}`;
}

/** The first model request after the before-th that holds words as a user text block. */
export async function nextRequest(c: Case, before: number, words: string): Promise<Rec> {
  return waitFor(
    () => c.requests.slice(before).find((r) => userTexts(r.body).includes(words)) ?? null,
    "the next model request",
    60
  );
}

export function laterFrame(): Rec {
  const tag = hex();
  return {
    id: `later-${tag.slice(0, 12)}`,
    uuid: randomUUID(),
    message: randomUUID(),
    content: `CF_LATER_${tag}`,
    take_receipts: true,
    rehand_uuid: true,
  };
}

/**
 * A later person's Send, answered taken and run within seconds; answers its model request,
 * the next one.
 */
export async function probe(c: Case, label: string, seconds = 90): Promise<Rec> {
  const frame = laterFrame();
  const before = c.requests.length;
  const answer = await c.answer(await c.send(frame), seconds);
  require(taken(answer), `the later Send after ${label} was not answered taken: ${repr(answer)}`);
  const request = await nextRequest(c, before, frame.content);
  await waitFor(() => c.idle(), "the later Send's turn ends", 60);
  return request;
}

/**
 * How many user text blocks of a model request are words: an input Claude Code ran as a prompt
 * of its own.
 */
export function heldBlocks(body: Rec, words: string): number {
  return userTexts(body).filter((text) => text.trim() === words.trim()).length;
}

/**
 * One case of stop-window: a person's Send of kind, stopped ms after its handover, or not
 * stopped where ms is null, its decision compared with the next model request, a later Send's. A
 * Send answered taken is in that request once, with a take record of positive evidence, one
 * transcript row of its uuid and one handover; one withdrawn, not taken or undecided is not in it;
 * one not taken goes to Claude Code once more when Envoy delivers it again, and the next request
 * after that holds it once. Answers the case's facts and what of them breaks those rules.
 */
export async function stopCase(
  c: Case,
  turns: Turns,
  kind: string,
  ms: number | null
): Promise<Rec> {
  c.newAttempt(true, kind === "plain" ? undefined : TAG_BODIES[kind], true);
  const content = c.frame.content;
  const wire = await c.send();
  const handover = await waitFor(() => journalHandover(c), "the Send's handover", 30);
  let stopAnswer: Rec | null = null;
  let stopAfter: number | null = null;
  const answers: Rec[] = [];
  if (ms !== null) {
    const turn = await waitFor(() => turns.turn, "the bridge's turn of the Send", 10);
    const delay = instant(handover.at) + ms / 1000 - time();
    if (delay > 0) await sleep(delay);
    stopAfter = round(time() - instant(handover.at), 4);
    c.daemon(async () => {
      answers.push(await stop(c, turn, 4000));
    });
  }
  const answer = await c.answer(wire, 90);
  if (ms !== null) stopAnswer = await waitFor(() => answers[0], "the Stop answer", 30);
  await waitFor(() => c.idle(), "the Send's turn ends", 60);
  const decision = decisionOf(answer);
  const request = await probe(c, `${kind} stopped at ${ms ?? "None"} ms`);
  // A stopped Send's block reaches the next request merged into the next user message, with a
  // newline added (heldBlocks).
  const held = heldBlocks(request.body, content);
  const transcript = c.nativeRows().map(([, r]) => r);
  const rows = transcript.filter((r) => r.type === "user" && r.uuid === c.uuid);
  const queue = transcript
    .filter(
      (r) =>
        r.type === "queue-operation" &&
        (r.commandUuid === c.uuid || JSON.stringify(r).includes(c.token))
    )
    .map((r) => ({ operation: r.operation, reason: r.reason }));
  const takes = records(c.journal).filter((r) => r.kind === "take" && r.uuid === c.uuid);
  const handovers = records(c.journal).filter((r) => r.kind === "handover" && r.uuid === c.uuid);
  const facts: Rec = {
    kind,
    stop_ms: ms,
    stop_after_s: stopAfter,
    attempt: c.uuid,
    answer,
    decision,
    stop: stopAnswer,
    next_request: request.number,
    held_in_next_request: held,
    own_rows: rows.length,
    queue_rows: queue,
    takes: takes.map((r) => ({ seq: r.seq, evidence: r.evidence })),
    handovers: handovers.length,
    log: splitlines(c.stderr())
      .filter((l) => l.includes(c.uuid) || l.includes(c.frame.id))
      .map((l) => l.slice(-240))
      .slice(-12),
  };
  const problems: string[] = [];
  if (decision === "taken") {
    if (held !== 1)
      problems.push(`answered taken, and the next model request holds it ${held} times`);
    if (
      takes.length === 0 ||
      !["echo", "row", "result", "fold"].includes(takes[takes.length - 1].evidence)
    ) {
      problems.push("answered taken with no take record of positive evidence");
    }
    if (rows.length !== 1 || handovers.length !== 1) {
      problems.push(
        `answered taken with ${rows.length} transcript rows and ${handovers.length} handovers`
      );
    }
  } else if (decision === "not_taken") {
    if (held)
      problems.push(`answered not taken, and the next model request holds it ${held} times`);
    const again = await c.answer(await c.send(), 90);
    await waitFor(() => c.idle(), "the Send's turn ends", 60);
    const after = heldBlocks((await probe(c, `${kind} delivered again`)).body, content);
    Object.assign(facts, { redelivery: again, held_after_redelivery: after });
    if (!taken(again) || after !== 1) {
      problems.push(
        `delivered again, it was answered ${repr(again)} and the next request holds it ${after} times`
      );
    }
  } else if (held) {
    problems.push(`answered ${decision}, and the next model request holds it ${held} times`);
  }
  c.event("stop_case", { problems, ...facts });
  return { ...facts, problems };
}

export const STOP_KINDS: readonly string[] = ["plain", "local-command-stdout", "bash-stdout"];
export const STOP_OFFSETS_MS: readonly number[] = [0, 50, 200];

export function stopCasesHold(cases: Rec[]): void {
  const broken = cases
    .filter((x) => x.problems.length > 0)
    .map((x) => `${x.kind} at ${x.stop_ms ?? "None"} ms: ${x.problems.join("; ")}`);
  require(broken.length ===
    0, `decisions the next model request contradicts: ${broken.join(" | ")}`);
}

/**
 * stop-window: person's Sends of plain text and of each tag-shaped body, stopped 0, 50 and 200 ms
 * after their handover, each decision compared with the next model request (stopCase). One case
 * runs with the transcript's reads working; for the rest every read fails, so only Claude Code's
 * stdout decides, and a Send of each kind that is not stopped shows its positive evidence first.
 * Then the same comparison under result-never-takes, where a result that names the Send alone
 * takes nothing.
 */
export async function stopWindow(c: Case): Promise<void> {
  await c.prepare();
  let receipts = await Receipts.open(c, "fixture-stop-window");
  let turns = await Turns.open(c);
  const cases: Rec[] = [{ ...(await stopCase(c, turns, "plain", 50)), reads: "working" }];
  placeReadFault(c);
  for (const kind of STOP_KINDS) {
    cases.push({ ...(await stopCase(c, turns, kind, null)), reads: "failing" });
  }
  for (const kind of STOP_KINDS) {
    for (const ms of STOP_OFFSETS_MS) {
      cases.push({ ...(await stopCase(c, turns, kind, ms)), reads: "failing" });
    }
  }
  const decisions = [
    ...new Set(cases.filter((x) => x.stop_ms !== null).map((x) => x.decision as string)),
  ].sort();
  c.fact({
    stop_cases: cases,
    stopped_decisions: decisions,
    unrun: ["taken", "withdrawn", "not_taken", "undecided"].filter((d) => !decisions.includes(d)),
    receipts: receipts.lines.length,
  });
  stopCasesHold(cases);
  await c.crash();
  await c.start(undefined, "result-never-takes");
  receipts = await Receipts.open(c, "fixture-stop-window-control");
  turns = await Turns.open(c);
  await probe(c, "the restart");
  placeReadFault(c);
  const controlCases: Rec[] = [];

  const compared = async () => {
    controlCases.push(await stopCase(c, turns, "local-command-stdout", null));
    stopCasesHold(controlCases);
  };
  await refuted(
    c,
    "result-never-takes",
    "a result that names a Send alone with a turn takes nothing",
    "each decision agrees with the next model request",
    compared,
    () => ({ cases: controlCases })
  );
}

// The bridge's own slack between the end of the earlier Send's 30 s evidence bound and the handover
// record of the later Send: the loop's turn on that bound's end, then the later frame's write and
// its record's append, both timed by the bridge's clock as the records' at fields are. It was 6 ms
// in the 60.006 s gap of the head that adds a second 30 s; 1 s keeps the window clear of the
// control's 3 s gap and of that head's 60 s.
export const PASS_SLACK = 1.0;
// The measurement error of a gap between two handovers: both times are the at fields of the
// bridge's own handover records, nanosecond RFC 3339 times of one clock, each taken as the bridge
// writes its frame, so the gap can read short of the bound by a few milliseconds of that write.
export const PASS_EPSILON = 0.01;

/**
 * undecided-pass: the earlier Send goes into the stdin of a Claude Code stopped with SIGSTOP, so it
 * reports no state of it; a later Send 3 s after is answered undecided and saved, unwritten, until
 * the earlier one's 30 s evidence bound, counted from its handover, ends; then it goes past it,
 * behind it in the stdin, no earlier than that bound (less PASS_EPSILON, the measurement error)
 * and within PASS_SLACK after it, and the earlier one is never handed over
 * again. Once Claude Code continues, the request that carries the later Send holds it once. Then
 * the same under frame-bounds-one-second, whose 1 s bounds hand the later Send over below that
 * window.
 */
export async function undecidedPass(c: Case): Promise<void> {
  await c.prepare();
  let receipts = await Receipts.open(c, "fixture-undecided-pass");

  const claim = async (): Promise<Rec> => {
    await stopNative(c);
    c.newAttempt(true, undefined, true);
    const earlier = { ...c.frame };
    const wire = await c.send();
    const first = await waitFor(() => journalHandover(c), "the earlier Send's handover", 30);
    const line = Buffer.from(first.line, "base64");
    // A Claude Code stopped soon after its start may hold the bridge's opening lines unread too.
    await waitFor(
      () =>
        peekPipe(`/proc/${native(c).pid}/fd/0`)[0]
          .subarray(-line.length)
          .equals(line),
      "the earlier Send waits in the stopped Claude Code's stdin"
    );
    await sleep(3);
    const later = laterFrame();
    const laterWire = await c.send(later);
    const answer = await c.answer(wire, 45);
    require(answer.code ===
      "undecided", `the earlier Send was not answered undecided at its bound: ${repr(answer)}`);
    // The later Send waits for the next step until the earlier one is undecided; it is then saved
    // behind it and answered undecided.
    const laterFirst = await c.answer(laterWire, 30);
    require(laterFirst.code ===
      "undecided", `the later Send was not answered undecided while it waited: ${repr(laterFirst)}`);
    const second = await waitFor(
      () => journalHandover(c, later.uuid),
      "the later Send's handover",
      80
    );
    const gap = instant(second.at) - instant(first.at);
    require(gap >=
      30 -
        PASS_EPSILON, `the later Send was handed over ${gap.toFixed(3)} s after the earlier one, before its 30 s bound`);
    // toFixed(1) keeps PASS_SLACK's ".0", which String() drops: the docs, the controls and
    // summarize read the reasons word for word.
    require(gap <=
      30 +
        PASS_SLACK, `the later Send was handed over ${gap.toFixed(3)} s after the earlier one, not within ${PASS_SLACK.toFixed(1)} s of its 30 s bound`);
    const both = Buffer.concat([line, Buffer.from(second.line, "base64")]);
    const stdin = await waitFor(
      () => {
        const raw = peekPipe(`/proc/${native(c).pid}/fd/0`)[0];
        return raw.subarray(-both.length).equals(both) ? raw : null;
      },
      "both Sends in order in the stopped Claude Code's stdin",
      10
    );
    const before = c.requests.length;
    continueNative(c);
    const request = await nextRequest(c, before, later.content);
    await waitFor(() => c.idle(), "the turns end", 90);
    const settled = await waitFor(
      () => receipts.of("settled", later.uuid),
      "the later Send's settled line",
      60
    );
    const texts = userTexts(request.body);
    require(count(texts, later.content) === 1 &&
      count(texts, earlier.content) <=
        1, `the request that carries the later Send holds it or the earlier one twice: ${dumps(texts)}`);
    const earlierHandovers = records(c.journal).filter(
      (r) => r.kind === "handover" && r.uuid === earlier.uuid
    );
    require(earlierHandovers.length ===
      1, `the earlier Send was handed over ${earlierHandovers.length} times`);
    return {
      earlier: earlier.uuid,
      later: later.uuid,
      later_first: laterFirst,
      earlier_answer: answer,
      gap_s: round(gap, 3),
      stdin_sha256: sha(stdin),
      request: request.number,
      earlier_in_request: count(texts, earlier.content),
      later_settled: settled,
      earlier_receipts: receipts.lines.filter((l) => l.uuid === earlier.uuid),
    };
  };
  c.fact({ passed: await claim() });
  await c.crash();
  // Under 1 s bounds a frame of a Claude Code still starting may be undecided before it reports a
  // state, so the control's generation starts with the claim's own Send.
  await c.start(undefined, "frame-bounds-one-second");
  receipts = await Receipts.open(c, "fixture-undecided-pass-control");
  c.lastAnswer = null;
  await refuted(
    c,
    "frame-bounds-one-second",
    "a frame's evidence and pass bounds are 1 s, so later frames go past it before its 30 s bound",
    "the later Send waits for the earlier one 30 s at least",
    claim,
    () => ({ handovers: c.appendedHandovers().length })
  );
  continueNative(c);
}

/**
 * running-turn: the earlier Send's turn runs a 100 s tool, a running turn: a later Send 3 s after
 * waits, unrefused and unwritten, for 70 s, past the 30 s bound and its pass; a Stop then stops the
 * turn, the earlier Send is taken, and the later one, unless the Stop withdrew it, goes after the
 * turn's end, the next request holding the earlier one once. Then the same under
 * release-during-turn, which hands queued frames over while a turn runs.
 */
export async function runningTurn(c: Case): Promise<void> {
  await c.prepare();
  let receipts = await Receipts.open(c, "fixture-running-turn");
  let turns = await Turns.open(c);

  const claim = async (): Promise<Rec> => {
    c.newAttempt(true, undefined, true);
    const earlier = { ...c.frame };
    c.longTool = [c.token, 100];
    const wire = await c.send();
    const first = await waitFor(() => journalHandover(c), "the earlier Send's handover", 30);
    await waitFor(
      () => c.responses.some((r) => r.kind === "long_tool"),
      "the earlier Send's turn runs its long tool",
      60
    );
    await sleep(3);
    const later = laterFrame();
    const laterWire = await c.send(later);
    await sleep(Math.max(0, instant(first.at) + 70 - time()));
    const written = journalHandover(c, later.uuid);
    require(!written, written
      ? `the later Send was handed over during the running turn, ${(instant(written.at) - instant(first.at)).toFixed(1)} s after the earlier one`
      : "");
    let early: Rec | null = null;
    if (await laterWire.ready(0.2)) {
      const raw = await laterWire.readline();
      early = loads(raw.length > 0 ? raw : "null");
    }
    require(early === null ||
      early.code === "undecided", `the later Send was refused while it waited: ${repr(early)}`);
    const turn = await waitFor(() => turns.turn, "the bridge's turn", 10);
    const stopped = await stop(c, turn, 4000);
    require(stopped.outcome ===
      "stopped", `the Stop of the running turn did not stop it: ${repr(stopped)}`);
    const stoppedAt = time();
    const answer = await c.answer(wire, 30);
    require(decisionOf(answer) ===
      "taken", `the earlier Send, whose turn ran, was not answered taken: ${repr(answer)}`);
    // The Stop withdraws a person's Send queued behind the turn it stops; one it did not withdraw
    // goes once that turn has ended. A Send answered undecided while it waited hears of either on
    // its receipts line.
    let laterAnswer: Rec;
    let withdrawn: boolean;
    if (early) {
      const line = (
        await waitFor(
          () =>
            [...receipts.of("refused", later.uuid), ...receipts.of("settled", later.uuid)].slice(
              0,
              1
            ),
          "the later Send's receipt line",
          60
        )
      )[0];
      laterAnswer = { early, receipt: line };
      withdrawn = line.kind === "refused" && Boolean(line.withdrawn);
    } else {
      laterAnswer = await c.answer(laterWire, 60);
      withdrawn = decisionOf(laterAnswer) === "withdrawn";
    }
    const before = c.requests.length;
    let request: Rec;
    let gap: number | null;
    if (withdrawn) {
      require(!journalHandover(
        c,
        later.uuid
      ), "the Stop withdrew the later Send, which was handed over");
      request = await probe(c, "the stopped turn");
      const texts = userTexts(request.body);
      require(count(texts, earlier.content) === 1 &&
        count(texts, later.content) ===
          0, `the next request after the stopped turn does not hold the earlier Send once and the withdrawn one not: ${dumps(texts)}`);
      gap = null;
    } else {
      const second = await waitFor(
        () => journalHandover(c, later.uuid),
        "the later Send's handover",
        30
      );
      require(instant(second.at) >=
        stoppedAt - 1, "the later Send was handed over before the stopped turn ended");
      request = await nextRequest(c, before, later.content);
      await waitFor(() => c.idle(), "the later Send's turn ends", 60);
      const texts = userTexts(request.body);
      require(count(texts, earlier.content) === 1 &&
        count(texts, later.content) ===
          1, `the request that carries the later Send does not hold each Send once: ${dumps(texts)}`);
      gap = round(instant(second.at) - instant(first.at), 3);
    }
    c.longTool = null;
    return {
      earlier: earlier.uuid,
      later: later.uuid,
      stop: stopped,
      earlier_answer: answer,
      later_answer: laterAnswer,
      later_withdrawn: withdrawn,
      later_gap_s: gap,
      request: request.number,
    };
  };
  c.fact({ waited: await claim() });
  await c.crash();
  await c.start(undefined, "release-during-turn");
  receipts = await Receipts.open(c, "fixture-running-turn-control");
  turns = await Turns.open(c);
  await probe(c, "the restart");
  await refuted(
    c,
    "release-during-turn",
    "the bridge hands a queued frame over while a turn runs",
    "the later Send waits for the running turn",
    claim,
    () => ({ handovers: c.appendedHandovers().length })
  );
}

export const TRAFFIC_SECONDS = 60;

/**
 * steady-traffic: a person's Send every 1.5 s for 60 s, every fourth starting a background task,
 * so Claude Code runs turns of its own for the finished tasks while Sends wait in its queue, and
 * their results, which name no Send, come before those Sends' takes. No Send Claude Code takes is
 * answered not taken, or refused on a receipts line; each is answered taken, at once or on its
 * settled line; and none has two rows. Then the same under foreign-result-ends-step.
 */
export async function traffic(c: Case): Promise<void> {
  await c.prepare();

  const claim = async (): Promise<[facts: Rec[], broken: string[]]> => {
    const receipts = await Receipts.open(c, `fixture-traffic-${hex().slice(0, 6)}`);
    c.background = true;
    c.answerDelay = 1.0;
    c.ownTurnDelay = 4.0;
    const sends: Rec[] = [];
    const answers = new Map<string, Rec>();

    const deliver = async (frame: Rec) => {
      const wire = await c.send(frame);
      c.daemon(async () => {
        try {
          answers.set(frame.id, await c.answer(wire, 240));
        } catch (error) {
          // Only these are caught: an answer that is no JSON leaves the Send unanswered, and the
          // wait for every answer below runs out.
          const caught =
            error instanceof AssertionError ||
            error instanceof TimeoutError ||
            error instanceof OSError ||
            (error instanceof Error && typeof (error as NodeJS.ErrnoException).code === "string");
          if (!caught) throw error;
          answers.set(frame.id, { fixture_wait: `${error.name}(${repr(error.message)})` });
        }
      });
    };
    const start = monotonic();
    while (monotonic() - start < TRAFFIC_SECONDS) {
      const frame = laterFrame();
      if (sends.length % 4 === 0) frame.content = `CF_START_BG ${frame.content}`;
      sends.push(frame);
      await deliver(frame);
      await sleep(1.5);
    }
    await waitFor(() => answers.size === sends.length, "an answer to every Send", 240);
    // Each Send's turn starts after the role plugins' hooks, about 5 s, so the queue drains well
    // after the last Send; a bridge whose turn never ends is judged on what Claude Code did by then.
    let idle: boolean;
    try {
      await waitFor(() => c.idle(), "the last turn ends", 240);
      idle = true;
    } catch (error) {
      if (!(error instanceof TimeoutError)) throw error;
      idle = false;
    }
    c.event("traffic_drained", { idle });
    await sleep(10);
    const rows = c.nativeRows().map(([, r]) => r);
    const log = splitlines(c.stderr());
    const broken: string[] = [];
    const facts: Rec[] = [];
    for (const frame of sends) {
      const handed = records(c.journal).filter(
        (r) => r.kind === "handover" && r.uuid === frame.uuid
      );
      const ids = new Set<unknown>([
        frame.uuid,
        ...handed.filter((r) => r.row_uuid).map((r) => r.row_uuid),
      ]);
      const own = rows.filter((r) => r.type === "user" && ids.has(r.uuid));
      const folded = rows.filter(
        (r) =>
          ids.has(r.attachment?.source_uuid) ||
          (r.mergedSendUuids || []).some((u: unknown) => ids.has(u))
      );
      const took = own.length > 0 || folded.length > 0;
      const answer = answers.get(frame.id) as Rec;
      const refused = receipts.of("refused", frame.uuid);
      const settled = receipts.of("settled", frame.uuid);
      const notTaken =
        (!("fixture_wait" in answer) && decisionOf(answer) === "not_taken") || refused.length > 0;
      const foreign = log.some(
        (l) => l.includes("another turn's result") && l.includes(frame.uuid)
      );
      facts.push({
        uuid: frame.uuid,
        background: frame.content.startsWith("CF_START_BG"),
        took,
        rows: own.length,
        folds: folded.length,
        answer,
        settled: settled.length > 0,
        refused,
        handovers: handed.length,
        another_turns_result_first: foreign,
      });
      if (took && notTaken) {
        broken.push(
          `${frame.uuid} was taken by Claude Code and answered not taken: ${repr(answer)} ${repr(refused)}`
        );
      } else if (took && !(taken(answer) || settled.length > 0)) {
        broken.push(
          `${frame.uuid} was taken by Claude Code and never answered taken: ${repr(answer)}`
        );
      }
      if (own.length > 1) broken.push(`${frame.uuid} has ${own.length} rows`);
    }
    c.background = false;
    c.answerDelay = 0;
    c.ownTurnDelay = 0;
    return [facts, broken];
  };
  const [facts, broken] = await claim();
  c.fact({
    traffic: facts,
    sends: facts.length,
    taken_by_claude: facts.filter((f) => f.took).length,
    another_turns_result_first: facts.filter((f) => f.another_turns_result_first).length,
  });
  setup(
    facts.some((f) => f.another_turns_result_first),
    "no Send waited while another turn's result came"
  );
  require(broken.length ===
    0, `Sends answered against what Claude Code did: ${broken.join(" | ")}`);
  await c.crash();
  await c.start(undefined, "foreign-result-ends-step");

  const underControl = async () => {
    const [controlFacts, controlBroken] = await claim();
    if (!("control_traffic" in c.result)) c.result.control_traffic = controlFacts;
    require(controlBroken.length ===
      0, `Sends answered against what Claude Code did: ${controlBroken.join(" | ")}`);
  };
  await refuted(
    c,
    "foreign-result-ends-step",
    "another turn's result ends a queued Send's step, and a read that finds no row of it answers it not taken",
    "no Send that Claude Code takes is answered not taken",
    underControl
  );
}

/** Writes zeros to a new file at path until its filesystem has no page left; the bytes written. */
export function fill(path: string): number {
  let written = 0;
  const fd = openSync(path, constants.O_WRONLY | constants.O_CREAT | constants.O_EXCL, 0o600);
  try {
    for (const size of [1 << 20, PAGE, 1]) {
      const block = Buffer.alloc(size);
      for (;;) {
        try {
          written += writeSync(fd, block);
        } catch (error) {
          if ((error as NodeJS.ErrnoException).code !== "ENOSPC") throw error;
          break;
        }
      }
    }
  } finally {
    closeSync(fd);
  }
  return written;
}

/**
 * Fails every append Claude Code makes to the session's transcript, while it runs, until
 * keptWrites. Claude Code 2.1.310 and 2.1.311 open the transcript's path with O_APPEND for each
 * batch of rows they write, so the path is made a symlink, atomically, with the file kept under a
 * second name, and put back the same way: each batch between fails, and the next one appends to
 * the file, which then lacks the lost batches as a file whose writes failed lacks them.
 *
 * devfull points the path at /dev/full, whose every write fails with ENOSPC. shm points it at a copy
 * of the transcript on /dev/shm, a tmpfs of a bounded size, padded to a whole page and the tmpfs
 * then filled, so a write fails with ENOSPC as on a full disk while a reader of the path reads the
 * copy. The launcher's keeper saves no symlink (rolefile.OpenRegular), so it saves nothing of the
 * transcript until the file is back.
 */
export function loseWrites(c: Case, method: string): Rec {
  const path = c.transcriptPath();
  const aside = `${path}.cf-aside`;
  const link = `${path}.cf-link`;
  const data = readFileSync(path);
  const lost: Rec = {
    method,
    path,
    aside,
    before_bytes: data.length,
    before_sha256: sha(data),
  };
  let target: string;
  if (method === "devfull") {
    target = "/dev/full";
  } else {
    // Bun's statfs carries f_frsize, the unit of f_blocks that os.statvfs gives, which node's
    // types leave out.
    const stat = statfsSync(SHM) as StatsFs & { frsize: number };
    const total = stat.blocks * stat.frsize;
    setup(total > 0 && total <= 1 << 30, `${SHM} is no tmpfs of a bounded size: ${total} bytes`);
    target = shmCopy(c);
    const filler = join(SHM, `cf-${c.sid}.fill`);
    try {
      writeFileSync(
        target,
        Buffer.concat([data, Buffer.alloc((PAGE - (data.length % PAGE)) % PAGE, "\n")])
      );
      Object.assign(lost, { shm_bytes: total, filler, filler_bytes: fill(filler) });
      const fd = openSync(target, constants.O_WRONLY | constants.O_APPEND);
      let refused: number | null;
      try {
        writeSync(fd, "\n");
        refused = null;
      } catch (error) {
        refused = Math.abs((error as NodeJS.ErrnoException).errno as number);
      } finally {
        closeSync(fd);
      }
      setup(
        refused === osConstants.errno.ENOSPC,
        `the copy on the filled ${SHM} answered a write with ${refused ?? "None"}, not ENOSPC`
      );
    } catch (error) {
      rmSync(filler, { force: true });
      rmSync(target, { force: true });
      throw error;
    }
  }
  linkSync(path, aside);
  symlinkSync(target, link);
  renameSync(link, path);
  Object.assign(lost, { target, began: time(), tasks: tasksOf(native(c).pid) });
  c.event("lost_write_begun", lost);
  return lost;
}

/**
 * Puts the transcript's file back at its path, atomically, so Claude Code's next append reaches
 * it, and frees what loseWrites filled.
 */
export function keptWrites(c: Case, lost: Rec): void {
  renameSync(lost.aside, lost.path);
  if (lost.method === "shm") {
    rmSync(lost.filler, { force: true });
    rmSync(shmCopy(c), { force: true });
  }
  Object.assign(lost, {
    ended: time(),
    tasks: [...new Set<number>([...lost.tasks, ...tasksOf(native(c).pid)])].sort((a, b) => a - b),
  });
  c.event("lost_write_ended", lost);
}

/**
 * What the generation's strace saw while loseWrites held the transcript's path: each open of
 * the path that reached the target, each write and read of the target, and the failed writes that
 * are Claude Code's own: made by one of its threads, on a descriptor naming the target, answered
 * with an error, and holding words.
 */
export function witnessed(c: Case, lost: Rec, words: string): Rec {
  const target = escapeRegExp(lost.target);
  const window = straceCalls(c.traceFile as string).filter(
    (x) => lost.began <= x.time && x.time <= lost.ended
  );
  const onTarget = (call: Rec) => new RegExp(`^\\d+<${target}[<>]`).test(call.args);
  const brief = (call: Rec) => ({
    tid: call.tid,
    time: call.time,
    call: call.name,
    fd: call.args.split(",", 1)[0],
    result: call.result,
    holds_words: call.args.includes(words),
    args_head: call.args.slice(0, 400),
  });
  const opens = window.filter(
    (x) => ["openat", "open", "creat"].includes(x.name) && x.args.includes(dumps(lost.path))
  );
  const writes = window.filter((x) => WRITE_CALLS.includes(x.name) && onTarget(x));
  const failed = writes.filter((x) => x.result.startsWith("-1 "));
  const tasks = new Set(lost.tasks);
  return {
    opens_reaching_target: opens
      .filter((x) => new RegExp(`<${target}[<>]`).test(x.result))
      .map((x) => brief(x)),
    writes: writes.length,
    failed: failed.map((x) => brief(x)),
    reads_of_target: window
      .filter((x) => READ_CALLS.includes(x.name) && onTarget(x))
      .map((x) => brief(x)),
    native_failed: failed
      .filter((x) => tasks.has(x.tid) && x.args.includes(words))
      .map((x) => brief(x)),
  };
}

/**
 * lost-write-probe: whether each method of loseWrites fails Claude Code's own transcript write
 * while it lives, on the released bridge with strace as the witness: a Send whose whole turn runs
 * while the method holds the path, then a later Send once it is back, which Claude Code takes and
 * whose row reaches the transcript.
 */
export async function lostWriteProbe(c: Case): Promise<void> {
  await c.prepare(true);
  setup(
    c.transcriptPath() === transcriptAt(c),
    `the transcript is at ${c.transcriptPath()}, not at ${transcriptAt(c)}`
  );
  const methods: Record<string, Rec> = {};
  // shm first: a reader of the path meanwhile reads a regular file, where /dev/full reads as zeros
  // without end.
  for (const method of ["shm", "devfull"]) {
    c.newAttempt();
    let lost: Rec;
    try {
      lost = loseWrites(c, method);
    } catch (error) {
      if (!(error instanceof SetupError)) throw error;
      methods[method] = { refused: error.message };
      continue;
    }
    let answer: Rec | null = null;
    let error: string | null = null;
    try {
      answer = await c.answer(await c.send());
      await waitFor(
        () => c.requests.some((r) => JSON.stringify(r.body).includes(c.token)),
        "the lost turn's model request",
        60
      );
      await waitFor(() => c.idle(), "the end of the turn whose rows are lost", 90);
      // Claude Code writes a turn's last rows on its own flush clock, after the turn's result.
      await sleep(3);
    } catch (thrown) {
      error = thrown instanceof Error ? (thrown.stack ?? String(thrown)) : String(thrown);
    } finally {
      keptWrites(c, lost);
    }
    methods[method] = {
      answer,
      error,
      lost,
      witness: witnessed(c, lost, c.token),
      native_lives: sameProcess(native(c)),
      own_row: c.own(),
      rows_naming_words: c.nativeRows().filter(([, row]) => JSON.stringify(row).includes(c.token))
        .length,
    };
  }
  c.newAttempt();
  const later = await c.answer(await c.send());
  await waitFor(() => c.own(), "the later Send's row in the transcript", 60);
  await waitFor(() => c.idle(), "the end of the later turn", 90);
  const works = Object.entries(methods)
    .filter(([, v]) => (v.witness?.native_failed ?? []).length > 0 && v.native_lives && !v.own_row)
    .map(([m]) => m)
    .sort();
  c.fact({
    methods,
    later: { answer: later, own_row: c.own(), native_lives: sameProcess(native(c)) },
    methods_that_work: works,
  });
  require(works.length >
    0, `no method failed Claude Code's own transcript write while it lived: ${dumps(
    Object.fromEntries(
      Object.entries(methods).map(([m, v]) => [
        m,
        v.refused || {
          failed: v.witness.failed.length,
          native_failed: v.witness.native_failed.length,
          lives: v.native_lives,
          own_row: v.own_row,
        },
      ])
    )
  )}`);
  require(taken(later) &&
    sameProcess(native(c)), `Claude Code did not go on after the lost write: ${repr(later)}`);
}

// The rows of a Legion-owned recovery record: each loses a write of Claude Code's while it lives
// (loseWrites, in a traced generation of the released bridge), lets the session go on, restarts it
// as a new pod would (a kill, then the launcher's restore from the session table), and judges the
// repair that start makes through each consumer the rig reaches. A variant repeats the recovery
// after a kill during the repair (interrupted) or after the session table kept the repair's record
// and answered it with an error (unanswered); each runs that start on the helper with the seam
// OWNED_SEAMS names.
export const OWNED_SEAMS: Record<string, [seam: string, why: string]> = {
  interrupted: [
    "hold_repair",
    "a start writes the repair's record within microseconds of its rows, before Claude Code starts, so " +
      "no outside kill lands between the rows and the record",
  ],
  unanswered: [
    "fail_repair_store",
    "no outside act makes the session table keep the repair's record and answer it with an error",
  ],
};
// The consumers the rig cannot reach, and what each needs.
export const OWNED_UNREACHED: Record<string, string> = {
  "live view and its reload":
    "Dispatch's served live view and a browser; the rig runs no Dispatch. The view reads the agent stream the " +
    "claude-envoy server publishes from the transcript (claude-transcript.ts, which reads legion.repair and " +
    "legion.display_id); its unit carrier there is no real consumer",
  "earlier history": "the same served view's history read, from the same reader",
  "Dispatch's transcript read":
    "a served Dispatch that asks the session's claude-envoy server for its transcript",
};

// The byte each one-character C escape in an strace buffer stands for, by that character.
const BYTE_ESCAPES: Record<string, number> = {
  "\\": 0x5c,
  "'": 0x27,
  '"': 0x22,
  a: 0x07,
  b: 0x08,
  f: 0x0c,
  n: 0x0a,
  r: 0x0d,
  t: 0x09,
  v: 0x0b,
};

/** The bytes an strace buffer's escapes stand for: one-character C escapes, octal and \x, with a
 * backslash and newline standing for nothing; a backslash before any other byte stays as it is. */
function escapeDecode(data: Buffer): Buffer {
  const out = Buffer.alloc(data.length);
  let n = 0;
  for (let i = 0; i < data.length; i++) {
    if (data[i] !== 0x5c) {
      out[n++] = data[i];
      continue;
    }
    const at = i++;
    if (i >= data.length) throw new Error("Trailing \\ in string");
    const next = data[i];
    if (next === 0x0a) continue;
    const letter = String.fromCharCode(next);
    if (Object.hasOwn(BYTE_ESCAPES, letter)) {
      out[n++] = BYTE_ESCAPES[letter];
    } else if (next >= 0x30 && next <= 0x37) {
      let value = next - 0x30;
      for (let digits = 1; digits < 3 && data[i + 1] >= 0x30 && data[i + 1] <= 0x37; digits++) {
        value = value * 8 + data[++i] - 0x30;
      }
      out[n++] = value & 0xff;
    } else if (next === 0x78) {
      const digits = data.subarray(i + 1, i + 3).toString("latin1");
      if (!/^[0-9a-fA-F]{2}$/.test(digits)) throw new Error(`invalid \\x escape at position ${at}`);
      out[n++] = Number.parseInt(digits, 16);
      i += 2;
    } else {
      out[n++] = 0x5c;
      out[n++] = next;
    }
  }
  return out.subarray(0, n);
}

/**
 * The bytes of the buffer an strace write call shows (-s bounds them), and whether strace cut
 * it short.
 */
export function straceBuffer(args: string): [data: Buffer, cut: boolean] {
  const found = /^\d+<(?:[^<>]|<[^<>]*>)*>, "(.*)"(\.\.\.)?, \d+$/s.exec(args);
  if (!found) return [Buffer.alloc(0), true];
  return [escapeDecode(Buffer.from(found[1])), Boolean(found[2])];
}

function splitBytes(data: Buffer): Buffer[] {
  const parts: Buffer[] = [];
  let start = 0;
  for (let at = data.indexOf(0x0a); at >= 0; at = data.indexOf(0x0a, start)) {
    parts.push(data.subarray(start, at));
    start = at + 1;
  }
  parts.push(data.subarray(start));
  return parts;
}

/**
 * The rows of each failed write Claude Code's own threads made while loseWrites held the
 * path, once each, in order: its own record of each row, with the parent and branch it gave it,
 * an independent source of what the repair writes back.
 */
export function failedRows(c: Case, lost: Rec): Rec[] {
  const tasks = new Set(lost.tasks);
  const onTarget = new RegExp(`^\\d+<${escapeRegExp(lost.target)}[<>]`);
  const rows: Rec[] = [];
  const seen = new Set<string>();
  for (const call of straceCalls(c.traceFile as string)) {
    if (
      !(
        lost.began <= call.time &&
        call.time <= lost.ended &&
        tasks.has(call.tid) &&
        WRITE_CALLS.includes(call.name) &&
        onTarget.test(call.args) &&
        call.result.startsWith("-1 ")
      )
    ) {
      continue;
    }
    const [data, cut] = straceBuffer(call.args);
    const lines = splitBytes(data);
    for (const [i, line] of lines.entries()) {
      if (cut && i === lines.length - 1) break;
      let row: Rec;
      try {
        row = loads(line);
      } catch {
        continue;
      }
      const key = row.uuid || dumps(row, null, true);
      if (!seen.has(key)) {
        seen.add(key);
        rows.push(row);
      }
    }
  }
  return rows;
}

/**
 * Waits for the turn of a frame of words: its model request, a closing text answer after it,
 * the bridge's word that no turn runs, and Claude Code's flush of the turn's last rows; answers
 * the turn's first model request's number.
 */
export async function turnEnds(c: Case, words: string, seconds = 90): Promise<number> {
  const first: number = await waitFor(
    () => c.requests.find((r) => JSON.stringify(r.body).includes(words))?.number ?? null,
    "the turn's model request",
    60
  );
  await waitFor(
    () => c.responses.some((x) => x.number >= first && x.kind === "text"),
    "the turn's closing answer",
    seconds
  );
  await waitFor(() => c.idle(), "the end of the turn", seconds);
  await sleep(3);
  return first;
}

/** A person's Send of words, marked for receipts. */
export function frameOf(words: string): Rec {
  const attempt = randomUUID();
  return {
    id: `delivery-${attempt}`,
    uuid: attempt,
    message: randomUUID(),
    content: words,
    take_receipts: true,
  };
}

/**
 * A person's Send that starts a turn whose answer calls a tool: the Send's row, the call, the
 * tool's result and the closing answer, which names a message id, go in the lost write.
 */
export async function lostTurnStart(c: Case): Promise<Rec> {
  c.tool = true;
  c.newAttempt();
  const lost = loseWrites(c, "shm");
  let answer: Rec;
  try {
    answer = await c.answer(await c.send());
    await turnEnds(c, c.token);
  } finally {
    keptWrites(c, lost);
    c.tool = false;
  }
  return { frames: [c.frame], lost, answers: [answer] };
}

/**
 * A person's Send whose closing answer names no message id, as Claude Code shows an answer the
 * provider gave none: the Send's row and that answer go in the lost write.
 */
export async function lostUnnamed(c: Case): Promise<Rec> {
  c.newAttempt();
  c.unnamed = c.token;
  const lost = loseWrites(c, "shm");
  let answer: Rec;
  try {
    answer = await c.answer(await c.send());
    await turnEnds(c, c.token);
  } finally {
    keptWrites(c, lost);
    c.unnamed = null;
  }
  return { frames: [c.frame], lost, answers: [answer] };
}

/**
 * Person's Sends folded into the turn Claude Code runs for its own finished background task: a
 * Send A with a slow answer lets the task end during A's turn, the targets go to the bridge
 * during A, and the bridge hands them over at A's result, where they wait in Claude Code's queue
 * behind its own turn; that turn answers first with a tool call, so at the tool's result Claude
 * Code folds each queued target in as a queued_command attachment. Claude Code's notice of the
 * task, the call, the tool's result, each fold and the closing answer go in the lost write.
 */
export async function lostFold(c: Case, count = 1, mixed = false): Promise<Rec> {
  c.newAttempt();
  const frames = [
    c.frame,
    ...Array.from({ length: Math.max(0, count - 1) }, () => frameOf(`CF_FOLD_${hex()}`)),
  ];
  const wires = [await behindOwnTurn(c)];
  for (const f of frames.slice(1)) wires.push(await c.send(f));
  await sleep(1);
  const handed = frames
    .filter((f) => records(c.journal).some((r) => r.kind === "handover" && r.uuid === f.uuid))
    .map((f) => f.uuid);
  c.fact({ fold_setup: { queued: enqueued(c), handed } });
  setup(
    handed.length === count,
    `${handed.length} of ${count} Sends were handed over before the turn they could fold into began: the released ` +
      `bridge hands one queued frame at a turn's end and none while a turn runs (bridge.go startQueued, b.turn == "")`
  );
  c.foldTool = 1;
  const lost = loseWrites(c, "shm");
  const answers: Rec[] = [];
  try {
    releaseProvider(c);
    for (const w of wires) answers.push(await c.answer(w, 60));
    await turnEnds(c, frames[0].content);
  } finally {
    keptWrites(c, lost);
    c.foldTool = 0;
  }
  if (mixed) {
    const folds = failedRows(c, lost).filter((r) => r.attachment?.type === "queued_command");
    c.fact({
      mixed_folds: folds.map((r) => ({
        uuid: r.uuid,
        source: r.attachment.source_uuid,
        mode: r.attachment.commandMode,
      })),
    });
    setup(
      folds.length >= 2,
      `${folds.length} queued_command folds reached the lost write: the second task's notice did not fold beside the Send`
    );
  }
  return { frames, lost, answers };
}

/**
 * Several folds lost in one write: the Send folded at the tool's result of Claude Code's own
 * turn, and, at that same result, the notice of a second background task that ended while the tool
 * ran, Claude Code's own input, folded beside it (the released bridge hands one Send per turn end,
 * so two Sends cannot both wait in Claude Code's queue for one turn).
 */
export async function lostMixedFolds(c: Case): Promise<Rec> {
  c.secondBg = true;
  c.foldSleep = 8;
  try {
    return await lostFold(c, 1, true);
  } finally {
    c.secondBg = false;
    c.foldSleep = 1;
  }
}

/**
 * A turn a kill cut during its tool call, then, after the restart, the next Send: the rows
 * Claude Code writes as it resumes, which close the cut call, and the next Send's rows go in one
 * lost write.
 */
export async function lostKilledTurn(c: Case): Promise<Rec> {
  const killed = frameOf(`CF_KILLED_${hex()}`);
  c.longTool = [killed.content, 100];
  await c.answer(await c.send(killed));
  await waitFor(
    () => c.responses.some((x) => x.kind === "long_tool"),
    "the killed turn's tool call",
    60
  );
  await sleep(3);
  await c.crash();
  c.longTool = null;
  await c.start(undefined, undefined, undefined, undefined, undefined, undefined, true);
  c.fact({ killed });
  c.newAttempt();
  const lost = loseWrites(c, "shm");
  let answer: Rec;
  try {
    answer = await c.answer(await c.send());
    await turnEnds(c, c.token);
  } finally {
    keptWrites(c, lost);
  }
  return { frames: [c.frame], lost, answers: [answer] };
}

/**
 * Claude Code's own turn for a background task that ended, a turn with no hand-over: its notice
 * and its answer go in the lost write.
 */
export async function lostTaskNotice(c: Case): Promise<Rec> {
  c.background = true;
  const starter = frameOf(`CF_START_BG ${hex()}`);
  setup(taken(await c.answer(await c.send(starter))), "background starter not taken");
  c.ownGate = new Gate();
  await waitFor(() => c.idle(), "background starter turn end");
  c.background = false;
  await waitFor(
    () =>
      records(join(c.d, "timeline.jsonl"))
        .slice(-400)
        .some((e) => e.event === "provider_own_turn_waiting"),
    "Claude Code's own turn for its task asks its model",
    60
  );
  const lost = loseWrites(c, "shm");
  try {
    releaseProvider(c);
    await turnEnds(c, "task-notification");
  } finally {
    keptWrites(c, lost);
  }
  return { frames: [], lost, answers: [], words: "task-notification" };
}

/**
 * An agent's message sent to the session through the Envoy listener, which the claude-envoy
 * server writes into the session: in a terminal session the plugin's mod submits it as a prompt
 * without asUser, a turn with no hand-over. Its rows go in the lost write.
 */
export async function lostPluginPrompt(c: Case): Promise<Rec> {
  const words = `CF_CARD_${hex()}`;
  const lost = loseWrites(c, "shm");
  try {
    const reply = await fetch(`${c.args.envoyUrl}/v1/messages/send`, {
      method: "POST",
      body: dumps({
        target_session: c.sid,
        message: words,
        source: "agent",
        idempotency_key: words,
      }),
      headers: {
        Authorization: `Bearer ${readFileSync(c.args.envoyTokenFile, "utf8").trim()}`,
        "Content-Type": "application/json",
      },
      signal: AbortSignal.timeout(30_000),
    });
    if (reply.status < 200 || reply.status >= 300) {
      throw new SetupError(
        `the listener refused the send: ${reply.status} ${(await reply.text()).slice(0, 500)}`
      );
    }
    const sent = { status: reply.status, body: (await reply.text()).slice(0, 500) };
    c.fact({ card: { words, sent } });
    await turnEnds(c, words);
  } finally {
    keptWrites(c, lost);
  }
  const handed = records(c.journal).filter(
    (r) => r.kind === "handover" && (r.line || "").includes(words)
  );
  setup(
    handed.length === 0,
    "in a Legion launch the claude-envoy server writes an agent's message into the bridge's inbox " +
      "(envoy-channel-server.ts, notifier = inbox ?? claude.show), so the bridge hands it over and records it, and no plugin " +
      `prompt without asUser runs: handover ${handed.length > 0 ? (handed[0].uuid ?? "None") : "None"}`
  );
  return { frames: [], lost, answers: [], words };
}
