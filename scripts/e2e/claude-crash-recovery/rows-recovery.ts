// The rows of claude-crash-recovery that recover a Send after a kill, from unread-own to
// refused-fold-identical, and the helpers the other row modules share with them.
// scripts/e2e/docs/claude-crash-recovery.md says what each row and control claims.
import { AssertionError } from "node:assert";
import { randomUUID } from "node:crypto";
import {
  closeSync,
  constants,
  existsSync,
  mkdirSync,
  openSync,
  readFileSync,
  rmSync,
  statSync,
  unlinkSync,
  writeFileSync,
  writeSync,
} from "node:fs";
import { basename, dirname, join } from "node:path";
import { isDeepStrictEqual } from "node:util";
import {
  type Case,
  copytree,
  coveragePreconditions,
  dump,
  dumps,
  EVIDENCE,
  Gate,
  get,
  glob,
  identity,
  isFile,
  linesDropping,
  linesWithout,
  loads,
  manifest,
  modelAnswers,
  NON_TAKES,
  next,
  peekPipe,
  type Rec,
  records,
  refuted,
  repr,
  require,
  run,
  SECOND_BLOCK,
  SetupError,
  sameProcess,
  setup,
  sha,
  shellQuote,
  sleep,
  splitlines,
  TAKE_UNRECORDED,
  TimeoutError,
  taken,
  truthy,
  userTexts,
  type Wire,
  waitFor,
} from "./harness";

function jsonRows(data: Buffer): Rec[] {
  return splitlines(data).map((line) => loads(line));
}

/** A line bytes.strip() leaves empty: ASCII whitespace alone. */
function blank(line: Buffer): boolean {
  return !/[^\t\n\v\f\r ]/.test(line.toString("latin1"));
}

function count<T>(list: T[], item: T): number {
  return list.filter((x) => x === item).length;
}

/** bytes.count(part): the occurrences of part in data that do not overlap. */
function occurrences(data: Buffer, part: Buffer): number {
  let found = 0;
  for (let at = data.indexOf(part); at >= 0; at = data.indexOf(part, at + part.length)) found++;
  return found;
}

function touch(path: string): void {
  closeSync(openSync(path, "a"));
}

/** The hook script template with each {name} replaced by its value as a JavaScript string literal. */
function fill(template: string, values: Record<string, string>): string {
  return template.replace(/\{(\w+)\}/g, (whole, name: string) =>
    name in values ? JSON.stringify(values[name]) : whole
  );
}

function journalInode(c: Case): bigint {
  return statSync(c.journal, { bigint: true }).ino;
}

/** c.native's pid, which throws before a native runs rather than reading undefined. */
function nativePid(c: Case): number {
  if (c.native === null) throw new TypeError("the case has no native process");
  return c.native.pid;
}

/** identity(pid)'s state, which throws once the process is gone rather than reading undefined. */
function processState(pid: number): string {
  const found = identity(pid);
  if (found === null) throw new TypeError(`process ${pid} has no identity`);
  return found.state;
}

/** unread-own: Claude Code's whole turn waits unread in the bridge's stdout pipe at SIGKILL. */
export async function unread(c: Case): Promise<void> {
  await c.prepare();
  c.responseGate = new Gate();
  // The reader is held before the frame is handed over, so the bridge consumes neither the
  // echo nor the assistant/result lines before SIGKILL.
  await c.control("arm_pipe");
  await c.send();
  await waitFor(
    () => c.requests.some((r) => JSON.stringify(r.body).includes(c.token)),
    "native target model request"
  );
  c.responseGate.set();
  await waitFor(
    () => records(join(c.g, "seams.jsonl")).some((r) => r.event === "pipe_before_syscall"),
    "reader held before syscall"
  );
  const complete = async () => {
    const result = await c.control("snapshot_pipe");
    const data = Buffer.from(result.data ?? "", "base64");
    const rows: Rec[] = splitlines(data, true)
      .filter((line) => line.toString().endsWith("}\n"))
      .map((line) => loads(line));
    if (rows.some((r) => r.type === "assistant") && rows.some((r) => r.type === "result")) {
      require(result.queued === result.queued_after &&
        result.queued_after === data.length, "peek consumed native pipe bytes");
      return { data, rows, pipe: result };
    }
    return false;
  };
  const { data, rows, pipe } = await waitFor(
    complete,
    "complete native assistant/result lines in unread kernel pipe"
  );
  writeFileSync(join(c.d, "unread-native-pipe.bin"), data);
  const types = rows.map((r) => r.type);
  const messageIds = [
    ...new Set(rows.filter((r) => r.type === "assistant").map((r) => r.message.id)),
  ].sort();
  const echoes = rows.filter((r) => r.type === "user" && r.uuid === c.uuid);
  const results = rows.filter(
    (r) => r.type === "result" && (r.user_message_uuids || []).includes(c.uuid)
  );
  require(echoes.length > 0 &&
    results.length > 0, "the unread pipe lacks the echo or the result of the attempt");
  c.event("complete_native_lines_unread", {
    sha256: sha(data),
    bytes: data.length,
    types,
    message_ids: messageIds,
  });
  const durable = beforeRowTake(c, await c.crash());
  coveragePreconditions(c, durable);
  const shim = readFileSync(join(c.d, "g0.stdout"));
  require(!messageIds.some((m) =>
    shim.includes(m)
  ), "the bridge forwarded the unread assistant line to the shim");
  c.fact({
    unread_pipe: {
      bytes: data.length,
      sha256: sha(data),
      types,
      message_ids: messageIds,
      queued_before: pipe.queued,
      queued_after: pipe.queued_after,
      echo_of_attempt: echoes.length,
      result_naming_attempt: results.length,
    },
    unread_message_ids_absent_from_shim: true,
  });
  const authentic = c.snapshots("authentic-own");
  require(c.own(authentic), "authentic native transcript has no own row");
  c.restoreProjects(c.baseline);
  c.restoreJournal(durable);
  await c.start();
  const pending = await c.assertPending();
  const afterPending = await c.crash();
  c.restoreProjects(authentic);
  await c.start();
  const settled = await takenFromTranscript(c);
  await c.crash();
  await c.start();
  // The journal holds the client's durable ack of the settled line, so a redelivery is answered
  // taken from the journal's take and owes no second line, which would settle the Send twice.
  await c.quietReceipts("after-restart");
  const again = await c.answer(await c.send());
  require(again.ok === true, `acked exact ownership did not survive restart: ${repr(again)}`);
  await c.quietReceipts("after-redelivery");
  require(c.appendedHandovers().length === 0, "acked ownership replayed after another restart");
  require(await c.idle(), "the restart after the take started a native turn");
  c.fact({
    absent_context_answer: pending,
    settled,
    after_restart_answer: again,
  });
  await c.crash();

  c.restoreJournal(afterPending);
  c.restoreProjects(authentic);
  await c.start(undefined, "transcript-never-takes");
  await refuted(
    c,
    "transcript-never-takes",
    "a restart takes no attempt from a row of the restored transcript",
    "an attempt whose own row the restored transcript holds is taken from it",
    () => takenFromTranscript(c),
    () => ({ restart_log: c.restartLines(), replay_handovers: c.appendedHandovers().length })
  );
}

/**
 * The claim of a restart that takes the attempt from what the restored transcript holds: its
 * restart line says so, then Case.settleOnce.
 */
export async function takenFromTranscript(c: Case): Promise<Rec> {
  const restart = await firstRestartLine(c, "restart decision of the attempt");
  require(restart.includes("takes attempt") &&
    restart.includes(
      "the restored transcript holds it"
    ), `the restart did not take the attempt from the restored transcript: ${restart}`);
  return c.settleOnce();
}

/**
 * unsynced-effect: a tool effect runs once, the journal cannot write the take, output and
 * failed-write records, and the kill comes while their sync is in flight; the restore keeps the
 * capture's response records and loses the rest.
 */
export async function unsynced(c: Case): Promise<void> {
  await c.prepare();
  c.tool = true;
  c.holdToolResult = true;
  await c.control("fail_evidence");
  const first = await c.send();
  await waitFor(() => c.effects() === 1, "native Bash effect survives outside transcript");
  await waitFor(
    () =>
      records(join(c.g, "seams.jsonl")).some(
        (r) => r.event === "sync_failed" && (r.added || []).some((x: Rec) => x.kind === "output")
      ),
    "output record read and failed its Sync"
  );
  let liveAnswer: Rec | null;
  try {
    liveAnswer = await c.answer(first, 5);
  } catch (error) {
    if (!(error instanceof TimeoutError)) throw error;
    liveAnswer = null;
  }
  setup(
    truthy(liveAnswer) && liveAnswer?.code === TAKE_UNRECORDED,
    `the live delivery was not answered take_unrecorded while its take could not be written: ${repr(liveAnswer)}`
  );
  await c.control("hold_evidence");
  const held = await waitFor(
    () =>
      records(join(c.g, "seams.jsonl")).find(
        (r) =>
          r.event === "sync_held" &&
          (r.added || []).some((x: Rec) => x.kind === "output") &&
          (r.added || []).some((x: Rec) => x.kind === "failed_write")
      ),
    "unsynced output and failed_write physically written while Sync held"
  );
  const physical = readFileSync(c.journal);
  writeFileSync(join(c.d, "uncommitted-at-kill.jsonl"), physical);
  const durable = await c.crash();
  const h = coveragePreconditions(c, durable);
  require(records(join(c.d, "uncommitted-at-kill.jsonl")).some(
    (r) => r.kind === "output"
  ), "output record was not in the file at SIGKILL");
  const restored = jsonRows(durable);
  require(!restored.some(
    (r) => r.seq > h.seq && EVIDENCE.includes(r.kind)
  ), "restore retained an unsynced take, output, failure marker or observed row");
  c.fact({
    live_answer_before_kill: liveAnswer,
    held_kinds: held.added.map((x: Rec) => x.kind),
    physical_at_kill: { bytes: physical.length, sha256: sha(physical) },
    effects_before_restart: c.effects(),
  });
  const authentic = c.snapshots("authentic-effect-context");
  const descendants = c
    .nativeRows(authentic)
    .filter(([, row]) => row.parentUuid === c.uuid)
    .map(([path, row]) => ({ path, row }));
  require(c.own(authentic), "authentic native transcript has no own row");
  c.event("authentic_descendants_observed", { count: descendants.length, rows: descendants });
  c.restoreProjects(c.baseline);
  await c.start();
  const pending = await c.assertPending();
  require(c.effects() === 1, "producer-covered lost output duplicated the native tool effect");
  const obligation = await c.crash();

  c.restoreJournal(linesWithout(durable, "response"));
  c.restoreProjects(c.baseline);
  c.holdToolResult = false;
  await c.start();
  await waitFor(
    () => c.effects() === 2,
    "coverage-removal control must actually duplicate native Bash effect"
  );
  const replays = c.appendedHandovers();

  const lostOutputSafe = async () => {
    require(c.effects() === 1, `native tool effect count is ${c.effects()}, not 1`);
    await c.assertPending();
  };
  await refuted(
    c,
    "remove-producer-responses",
    "the capture's response records removed from the restored journal",
    "lost-output attempt stays undecided and its native effect runs once",
    lostOutputSafe,
    () => ({
      effects: c.effects(),
      replay_handovers: replays.length,
      replay_line_equal: replays.length > 0 && replays[0].line === h.line,
    })
  );
  await c.crash();

  c.restoreJournal(durable);
  c.restoreProjects(c.baseline);
  await c.start(undefined, "false-take-absent-context");
  c.lastAnswer = null;

  const decidedTaken = () =>
    c.committed("decided", undefined, { uuid: c.uuid, outcome: "taken" }).map(([, r]) => r);
  await refuted(
    c,
    "false-take-absent-context",
    "recovery takes an attempt whenever the transcript read succeeds",
    "absent native context leaves the attempt undecided",
    () => c.assertPending(),
    () => ({ answer: c.lastAnswer, own_row: c.own(), decided_taken: decidedTaken() })
  );
  await waitFor(decidedTaken, "the false-take control records the attempt decided taken");
  require(c.lastAnswer !== null &&
    !c.own(), "the false-take control was not answered, or the transcript holds an own row");
  Object.assign(c.result.controls.at(-1), { decided_taken: decidedTaken() });
  await c.crash();

  c.restoreJournal(obligation);
  c.restoreProjects(authentic);
  const beforeSettle = c.effects();
  await c.start();
  const settled = await c.settleOnce();
  require(c.effects() === beforeSettle, "authentic reconciliation reran tool effect");
  c.fact({
    absent_context_answer: pending,
    effects_after_absent_context: 1,
    settled,
    effects_at_settle: beforeSettle,
    authentic_descendant_rows: descendants.length,
  });
}

/**
 * healthy-replay: Claude Code is stopped after the handover, before any model request; the
 * restart replays the exact line once, into a transcript that lacks it.
 */
export async function healthy(c: Case): Promise<void> {
  await c.prepare();
  c.tool = true;
  c.frame.blocks = [
    { type: "text", text: c.token },
    { type: "text", text: SECOND_BLOCK },
  ];
  process.kill(nativePid(c), "SIGSTOP");
  await waitFor(() => processState(nativePid(c)) === "T", "native stopped before handover");
  require(peekPipe(`/proc/${nativePid(c)}/fd/1`)[1] ===
    0, "native output present before healthy handover");
  const requestsBefore = c.requests.length;
  await c.send();
  await waitFor(() => c.appendedHandovers().length === 1, "healthy durable handover");
  const line = Buffer.from(c.appendedHandovers()[0].line, "base64");

  const stdinWritten = () => {
    const [raw, before, after] = peekPipe(`/proc/${nativePid(c)}/fd/0`);
    if (!raw.equals(line)) return false;
    require(before === after && after === line.length, "stdin peek changed exact handed frame");
    writeFileSync(join(c.d, "native-stdin-unread.bin"), raw);
    c.event("healthy_stopped_native_stdin", {
      sha256: sha(raw),
      bytes: raw.length,
      identity: identity(nativePid(c)),
      output_pipe: peekPipe(`/proc/${nativePid(c)}/fd/1`)[1],
    });
    return true;
  };
  await waitFor(stdinWritten, "exact recorded frame in stopped actual native stdin");
  require(c.requests.length === requestsBefore &&
    !c.own(), "native processed healthy frame before kill");
  const durable = await c.crash();
  coveragePreconditions(c, durable, false);
  const clean = c.snapshots("healthy-cut");
  require(!c.own(clean), "cut transcript already holds the frame");
  const cutRows = c
    .nativeRows(clean)
    .map(([, r]) => r)
    .filter((r) => r.uuid && !r.isSidechain);
  const leaf = cutRows[cutRows.length - 1].uuid;
  await c.start();
  const answer = await c.answer(await c.send());
  require(taken(answer), `capture-covered healthy frame not replayed and taken: ${repr(answer)}`);
  await waitFor(() => c.effects() === 1, "healthy replay executes native tool once");
  await waitFor(() => c.idle(), "healthy replay native turn ends");
  const replays = c.appendedHandovers();
  require(replays.length === 1 &&
    Buffer.from(replays[0].line, "base64").equals(
      line
    ), "replay changed exact frame bytes or repeated it");
  const rows = c.ownRows();
  require(rows.length ===
    1, `resumed actual native transcript holds ${rows.length} own rows, not 1`);
  const content = get(get(rows[0], "message", {}), "content");
  require(isDeepStrictEqual(
    content,
    c.frame.blocks
  ), `native changed replayed blocks or order: ${dumps(content)}`);
  const parents = new Map<unknown, unknown>();
  for (const [, r] of c.nativeRows()) if (r.uuid) parents.set(r.uuid, r.parentUuid);
  const chain: unknown[] = [];
  let at = rows[0].parentUuid;
  while (at && !chain.includes(at)) {
    chain.push(at);
    at = parents.get(at);
  }
  require(chain.includes(leaf), "replay left the authentic resumed parent branch");
  const target = c.requests.filter(
    (r) => r.generation === c.gen && userTexts(r.body).includes(c.token)
  );
  require(target.length > 0, "actual resumed model request omitted replayed content");
  const texts = userTexts(target[0].body);
  require(count(texts, c.token) === 1 &&
    count(texts, SECOND_BLOCK) === 1 &&
    texts.indexOf(SECOND_BLOCK) ===
      texts.indexOf(c.token) +
        1, `first resumed model request changed content/block order or duplicated frame: ${dumps(texts)}`);
  const nextFrame = { id: "next", uuid: randomUUID(), content: "CF_NEXT_REQUEST" };
  require((await c.answer(await c.send(nextFrame))).ok, "next native frame not taken");
  await waitFor(() => c.idle(), "next native model request ends");
  const following = c.requests.filter(
    (r) => r.generation === c.gen && userTexts(r.body).includes("CF_NEXT_REQUEST")
  );
  require(following.length > 0, "NEXT model request omitted follow-up delivery");
  const later = userTexts(following[0].body);
  require(count(later, c.token) === 1 &&
    count(later, SECOND_BLOCK) === 1 &&
    later.indexOf(c.token) < later.indexOf(SECOND_BLOCK) &&
    later.indexOf(SECOND_BLOCK) <
      later.indexOf(
        "CF_NEXT_REQUEST"
      ), `NEXT model request did not preserve replayed frame once and in order: ${dumps(later)}`);
  require(c.effects() === 1, "NEXT model request reran recovered effect");
  c.fact({
    stopped_stdin: { bytes: line.length, sha256: sha(line) },
    replay_answer: answer,
    replay_line_sha256: sha(Buffer.from(replays[0].line, "base64")),
    own_row_uuid: rows[0].uuid,
    own_row_content: rows[0].message.content,
    own_row_parent: rows[0].parentUuid ?? null,
    cut_leaf: leaf,
    parent_chain: chain,
    first_request: {
      number: target[0].number,
      sha256: target[0].request_sha256,
      user_texts: texts,
    },
    next_request: {
      number: following[0].number,
      sha256: following[0].request_sha256,
      user_texts: later,
    },
    effects_after_replay: c.effects(),
  });
  c.snapshots("after-replay");
  await c.crash();

  c.restoreJournal(linesWithout(durable, "capture_start"));
  c.restoreProjects(clean);
  await c.start();

  const replayClaim = async () => {
    const got = await c.answer(await c.send());
    c.lastAnswer = got;
    require(taken(
      got
    ), `healthy frame was not replayed and taken; actual inbox answer ${repr(got)}`);
    require(c.appendedHandovers().length === 1, "no replay handover");
  };
  await refuted(
    c,
    "remove-capture-start",
    "the capture's start record removed from the restored journal",
    "healthy cut is replayed once and taken",
    replayClaim
  );
  require(c.lastAnswer?.code ===
    "undecided", `witness-less cut was not left undecided: ${repr(c.lastAnswer)}`);
  require(c.appendedHandovers().length === 0 &&
    !c.own() &&
    c.effects() === 1, "witness-less cut delivered the frame or reran the effect");
  Object.assign(c.result.controls.at(-1), {
    answer: c.lastAnswer,
    replay_handovers: 0,
    effects: c.effects(),
    own_row: false,
    restart_log: c.restartLines(),
  });
}

/**
 * native-read-failure: the restored transcript cannot be read; the restart keeps the attempt
 * owed and hands nothing over until a read succeeds.
 *
 * The cut needs a hand-over with no evidence of the frame in the journal while Claude Code's row of
 * it exists. The read the capture's first model request starts would take the frame from that row
 * while its step is open (seekRow), so every read of the transcript fails from before that request
 * until the kill, which comes long before the frame's 30 s bound.
 */
export async function failedRead(c: Case): Promise<void> {
  await c.prepare();
  c.responseGate = new Gate();
  await c.control("arm_pipe");
  // Found before the fault: its directory, named as a transcript file, would be a second match
  // when the kill waits for the keeper's save.
  c.transcriptPath();
  await handOverStopped(c);
  const unblock = await blockReads(c, "unread");
  process.kill(nativePid(c), "SIGCONT");
  await waitFor(
    () => c.requests.some((r) => JSON.stringify(r.body).includes(c.token)),
    "native request before response"
  );
  await waitFor(() => c.own(), "authentic native own row before model response");
  await waitFor(
    () => c.stderr().includes("the read of the native transcript failed"),
    "a failed read of the transcript after the model request",
    30
  );
  setup(
    c.committed("take", undefined, { uuid: c.uuid }).length === 0,
    "the frame was taken while its reads were blocked"
  );
  const durable = await c.crash();
  // Ended before the snapshot, which would otherwise hold the fault as a second main transcript.
  unblock();
  coveragePreconditions(c, durable, false);
  const authentic = c.snapshots("authentic-before-response");
  poison(c);
  await c.start();

  const keepsOwed = async () => {
    const first = await firstRestartLine(c, "restart decision of the attempt");
    // Checked before the redelivery, which waits while a frame the restart queued cannot be
    // written for want of a native read.
    require(first.includes("keeps attempt") &&
      first.includes(
        "read of the restored transcript failed"
      ), `the restart did not keep the attempt owed on its failed read: ${first}`);
    const answer = await c.answer(await c.send());
    c.lastAnswer = answer;
    require(answer.code === "transcript_unread" &&
      !answer.ok, `failed native read did not retain obligation: ${repr(answer)}`);
    await waitFor(
      () => records(c.journal).some((r) => r.kind === "owed" && r.uuid === c.uuid),
      "durable owed record"
    );
    require(c.appendedHandovers().length === 0, "read failure replayed native frame");
    require(!records(c.journal).some(
      (r) => (r.kind === "take" || r.kind === "decided") && r.uuid === c.uuid
    ), "read failure decided the attempt");
    return answer;
  };
  const answer = await keepsOwed();
  await c.crash();
  c.restoreProjects(authentic);
  await c.start();
  const settled = await c.settleOnce();
  require(c.effects() === 0, "read reconciliation created a tool effect");
  c.fact({
    read_failure_answer: answer,
    restart_log: c.result.generations.at(-2).restart_log,
    settled,
  });
  await c.crash();

  c.restoreJournal(durable);
  c.restoreProjects(authentic);
  poison(c);
  await c.start(undefined, "failed-read-as-empty");
  c.lastAnswer = null;
  await refuted(
    c,
    "failed-read-as-empty",
    "a restart whose read failed decides the attempt on that read as on the files it read before",
    "a restart whose read of the transcript fails keeps the attempt owed and hands nothing over",
    keepsOwed,
    () => ({
      answer: c.lastAnswer,
      replay_handovers: c.appendedHandovers().length,
      restart_log: c.restartLines(),
    })
  );
}

/**
 * fold-attachment: the frame is folded into Claude Code's own running turn while the bridge's
 * reader is held; the restart takes it from the queued_command attachment that names it.
 */
export async function fold(c: Case): Promise<void> {
  await c.prepare();
  c.background = true;
  const bg = { id: "bg-start", uuid: randomUUID(), content: "CF_START_BG" };
  require((await c.answer(await c.send(bg))).ok, "background starter not taken");
  await waitFor(() => c.idle(), "background starter turn end");
  c.background = false;
  const beforeTarget = c.snapshots("before-target");
  const before = c.requests.length;
  c.responseGate = new Gate();
  c.foldTool = 1;
  c.holdToolResult = true;
  await c.control("arm_pipe");
  await waitFor(
    () => c.requests.length > before,
    "native self-started background completion request"
  );
  await c.send();
  await waitFor(
    () => c.appendedHandovers().length === 1,
    "target durable handover during self-started native turn"
  );
  c.responseGate.set();
  const found = await waitFor(
    () => c.foldOf(),
    "authentic native fold attachment or mergedSendUuids row",
    30
  );
  require(!c.own(), "native wrote an own row instead of folding target into running turn");
  c.event("authentic_native_fold", { fold: found });
  const durable = beforeRowTake(c, await c.crash());
  coveragePreconditions(c, durable);
  const authentic = c.snapshots("authentic-fold");
  require(c.foldOf(authentic) &&
    !c.own(authentic), "fold snapshot lost the fold or holds an own row");
  c.restoreProjects(beforeTarget);
  c.restoreJournal(durable);
  await c.start();
  const pending = await c.assertPending();
  const afterPending = await c.crash();
  c.restoreProjects(authentic);
  await c.start();
  const settled = await takenFromTranscript(c);
  c.fact({ fold_row: found.row, absent_context_answer: pending, settled });
  await c.crash();

  c.restoreJournal(afterPending);
  c.restoreProjects(authentic);
  await c.start(undefined, "fold-unread");
  await refuted(
    c,
    "fold-unread",
    "a restart's read of the transcript counts no queued_command attachment as a row of its source",
    "an attempt folded into another turn is taken from the attachment that names it",
    () => takenFromTranscript(c),
    () => ({ restart_log: c.restartLines(), replay_handovers: c.appendedHandovers().length })
  );
}

/**
 * background-response: a model response of Claude Code's own background turn is released after
 * the handover, and the kill comes before Claude Code took the Send; the restart leaves it
 * undecided.
 */
export async function backgroundResponse(c: Case): Promise<void> {
  await c.prepare();
  c.background = true;
  const bg = { id: "bg-start", uuid: randomUUID(), content: "CF_START_BG" };
  require((await c.answer(await c.send(bg))).ok, "background starter not taken");
  await waitFor(() => c.idle(), "background starter turn end");
  c.background = false;
  const before = c.requests.length;
  c.responseGate = new Gate();
  c.bgHold = true;
  // As in the fold row, the held reader keeps the bridge from seeing the native's own turn
  // begin, so it hands the Send over while that turn waits for its model.
  await c.control("arm_pipe");
  const own = await waitFor(
    () => c.requests.slice(before).find((r) => truthy(r.body.tools)),
    "native self-started background turn request"
  );
  require(!JSON.stringify(own.body).includes(c.token), "background turn request carries the Send");
  await c.send();
  await waitFor(
    () => c.appendedHandovers().length === 1,
    "durable handover during the background turn"
  );
  const handover = c.appendedHandovers()[0];
  const line = Buffer.from(handover.line, "base64");
  require(!c.own() &&
    !c.requests.some((r) =>
      JSON.stringify(r.body).includes(c.token)
    ), "native took the Send before the background response");
  c.responseGate.set();
  const begin = await waitFor(
    () => c.responses.find((e) => e.number === own.number),
    "provider released the background turn response"
  );
  require(begin.kind === "background_hold", `background turn got ${begin.kind}`);
  const mid = begin.message_id;
  const recorded = await waitFor(
    () => c.committed("response", undefined, { message_id: mid }),
    "durable capture record of the background response"
  );
  require(recorded.every(
    ([, r]) => r.seq > handover.seq && (r.capture_id ?? null) === (handover.capture_id ?? null)
  ), "background response record precedes the handover or names another capture");

  const forwarded = () => {
    const after = modelAnswers(
      c.committed("response").map(([, r]) => r),
      handover.seq
    );
    return (
      after.length > 0 &&
      after.every((r) => after.some((x) => x.request === r.request && truthy(x.final)))
    );
  };
  await waitFor(
    forwarded,
    "capture forwarded every model answer it recorded after the handover to its end"
  );

  const readByNative = async () => {
    const rows = await c.unreadStdout();
    return truthy(rows) &&
      rows?.some((r) => r.type === "assistant" && get(get(r, "message", {}), "id") === mid)
      ? rows
      : null;
  };
  const unreadRows = await waitFor(
    readByNative,
    "native wrote the background response on its stdout"
  );
  writeFileSync(
    join(c.d, "unread-native-stdout.jsonl"),
    unreadRows.map((r) => `${dumps(r)}\n`).join("")
  );
  const toolId = `toolu_${own.number}`;
  require(!unreadRows.some(
    (r) =>
      r.type === "user" &&
      Array.isArray(get(get(r, "message", {}), "content")) &&
      r.message.content.some((b: Rec) => b.tool_use_id === toolId)
  ), "the background turn left its tool call before the kill");
  require(!unreadRows.some(
    (r) => r.type === "user" && r.uuid === c.uuid
  ), "native echoed the Send before the kill");
  require(!c.own() && !c.foldOf(), "native wrote the Send or a fold of it before the kill");
  require(!c.requests.some((r) =>
    JSON.stringify(r.body).includes(c.token)
  ), "native sent the Send to its model before the kill");
  const [stdin] = peekPipe(`/proc/${nativePid(c)}/fd/0`);
  const durable = await c.crash(true);
  const h = coveragePreconditions(c, durable);
  const kept = jsonRows(durable);
  const after = modelAnswers(kept, h.seq);
  require(after.every(
    (r) => (r.capture_id ?? null) === (h.capture_id ?? null)
  ), "a response after the handover names another capture");
  const ids = new Map<unknown, Set<unknown>>();
  for (const r of after) {
    if (r.message_id) {
      const messages = ids.get(r.request) ?? new Set();
      messages.add(r.message_id);
      ids.set(r.request, messages);
    }
  }
  const allIds = new Set([...ids.values()].flatMap((messages) => [...messages]));
  const origins = new Map(c.responses.map((e) => [e.message_id, e.number]));
  const bodies = new Map(c.requests.map((r) => [r.number, r.body]));
  require(after.every((r) => ids.has(r.request)) &&
    allIds.has(mid), "a response record after the handover is not tied to its model message");
  require([...allIds].every(
    (m) => origins.has(m) && !JSON.stringify(bodies.get(origins.get(m))).includes(c.token)
  ), "a response after the handover answers a request carrying the Send");
  require(!kept.some(
    (r) => r.uuid === c.uuid && ["take", "decided", ...NON_TAKES].includes(r.kind)
  ), "the bridge decided or marked the Send before the kill");
  const authentic = c.snapshots("authentic-at-kill");
  require(!c.own(authentic) && !c.foldOf(authentic), "transcript at the kill holds the Send");
  c.restoreProjects(authentic);
  await c.start();
  const pending = await c.assertPending();
  const restart = c.restartLines();
  require(restart.length > 0 &&
    restart[0].includes(
      "a model response of its capture after its handover"
    ), `undecided for another reason than the released response: ${repr(restart)}`);
  await c.crash();

  c.restoreJournal(linesDropping(durable, (r) => r.kind === "response" && r.seq > h.seq));
  c.restoreProjects(authentic);
  await c.start();
  c.lastAnswer = null;
  await refuted(
    c,
    "remove-background-response",
    "the background turn's released response records removed from the restored journal",
    "a Send killed before its take, after another turn released a response, stays undecided with no replay",
    () => c.assertPending(),
    () => ({
      answer: c.lastAnswer,
      replay_handovers: c.appendedHandovers().length,
      restart_log: c.restartLines(),
    })
  );
  const replays = c.appendedHandovers();
  require(replays.length === 1 &&
    replays[0].line === h.line, "control did not replay the exact frame once");
  const controlRestart = c.restartLines();
  require(controlRestart.length > 0 &&
    controlRestart[0].includes(
      "over once more"
    ), `control restart did not replay: ${repr(controlRestart)}`);
  await waitFor(() => c.own(), "own row of the frame the control replayed");
  Object.assign(c.result.controls.at(-1), {
    replay_line_equal: true,
    own_rows: c.ownRows().length,
  });
  c.fact({
    background_request: { number: own.number, user_texts: userTexts(own.body).slice(-1) },
    background_response: { number: own.number, message_id: mid, kind: begin.kind },
    response_records_after_handover: after.map((r) => ({
      seq: r.seq,
      request: r.request,
      message_id: r.message_id ?? null,
      final: r.final ?? null,
      tool_use: r.tool_use ?? null,
    })),
    unread_stdout_types: unreadRows.map((r) => r.type),
    send_unread_in_stdin_at_kill: stdin.equals(line),
    restart_log: restart[0],
    absent_context_answer: pending,
  });
}

/** (record, its exact line) of each record of the journal image data that keep accepts. */
export function recordLines(data: Buffer, keep: (record: Rec) => boolean): [Rec, Buffer][] {
  const found: [Rec, Buffer][] = [];
  for (const line of splitlines(data, true)) {
    if (blank(line)) continue;
    const record = loads(line);
    if (keep(record)) found.push([record, line]);
  }
  return found;
}

/** Seconds since the epoch of an RFC 3339 time, as the journal and Claude Code write them. */
export function instant(text: string): number {
  const found = /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(\.\d+)?(Z|[+-]\d\d:\d\d)$/.exec(text);
  if (found === null) throw new AssertionError({ message: `not an RFC 3339 time: ${repr(text)}` });
  const zone = found[3] === "Z" ? "+00:00" : found[3];
  return Date.parse(found[1] + zone) / 1000 + Number(`0${found[2] ?? ".0"}`);
}

/**
 * The records after seq after that say Claude Code did not take the attempt: a refusal or a
 * not-taken decision. An owed or undecided mark only makes a later take owe its client a line
 * (Journal.Receipts) and leaves the take standing.
 */
export function nonTakes(c: Case, rows: Rec[], after = 0): Rec[] {
  return rows.filter(
    (r) =>
      r.uuid === c.uuid &&
      r.seq > after &&
      (r.kind === "refused" || (r.kind === "decided" && r.outcome === "not_taken"))
  );
}

export async function firstRestartLine(c: Case, label: string): Promise<string> {
  return waitFor(() => c.restartLines()[0] ?? null, label);
}

export function sidechainRows(c: Case, root: string | null = null): [string, Rec][] {
  const base = root ?? c.config;
  return glob(join(base, "projects"), `*/${c.sid}/subagents/*.jsonl`)
    .filter((path) => isFile(path))
    .flatMap((path) =>
      records(path)
        .filter((row) => row.uuid)
        .map((row): [string, Rec] => [path, row])
    );
}

/**
 * Makes the next restart's read of the transcript fail, placed after the launcher's restore and
 * before the bridge starts. A directory where a transcript file would be fails every read; a file
 * where a project's subagents directory would be fails only the read of the main and subagent files
 * a restart makes, so the read that lets frames go on succeeds.
 */
export function poison(c: Case, subagents = false): void {
  const place = () => {
    const project = join(c.config, "projects", "unreadable");
    let path: string;
    if (subagents) {
      path = join(project, c.sid, "subagents");
      mkdirSync(dirname(dirname(path)), { recursive: true });
      mkdirSync(dirname(path));
      writeFileSync(path, "not a directory\n");
    } else {
      path = join(project, `${c.sid}.jsonl`);
      mkdirSync(dirname(path), { recursive: true });
      mkdirSync(path);
    }
    c.event("native_read_poison", { path, subagents });
    return { read_fault: path };
  };
  c.afterRestore.push(place);
}

/**
 * Removes the attempt's own row from each main transcript file of snapshot, keeping every row
 * that descends from it.
 */
export function dropOwnRows(c: Case, snapshot: string): void {
  for (const path of glob(join(snapshot, "projects"), `*/${c.sid}.jsonl`)) {
    const kept = splitlines(readFileSync(path), true).filter((line) => {
      if (blank(line)) return true;
      const row = loads(line);
      return !(row.type === "user" && row.uuid === c.uuid);
    });
    writeFileSync(path, Buffer.concat(kept));
  }
  c.event("own_rows_dropped", { files: manifest(snapshot) });
}

export function captureUrl(c: Case): string {
  const name = "ANTHROPIC_BASE_URL=";
  for (const item of readFileSync(`/proc/${nativePid(c)}/environ`)
    .toString()
    .split("\0")) {
    if (item.startsWith(name)) return item.slice(name.length);
  }
  throw new SetupError("the native has no ANTHROPIC_BASE_URL");
}

/**
 * Sends one request to the capture's listener, as Claude Code sends one of that kind: the
 * capture records its answer by method and path alone.
 */
export async function throughCapture(
  c: Case,
  method: string,
  path: string,
  body: unknown = null
): Promise<number> {
  const reply = await fetch(captureUrl(c) + path, {
    method,
    body: body === null ? undefined : dumps(body),
    headers: {
      "content-type": "application/json",
      "x-api-key": "DUMMY_LOCAL_ONLY",
      "anthropic-version": "2023-06-01",
    },
    signal: AbortSignal.timeout(30_000),
  });
  // urlopen raises on an error status, so such an answer ends the row as an error, not a setup
  // fault.
  if (reply.status >= 400) throw new Error(`HTTP Error ${reply.status}: ${reply.statusText}`);
  const payload = Buffer.from(await reply.arrayBuffer());
  const status = reply.status;
  c.event("through_capture", { method, path, status, bytes: payload.length });
  setup(status === 200, `${method} ${path} through the capture answered ${status}`);
  return status;
}

/**
 * Stops the native and hands the frame over: answers the delivery's connection and the exact
 * handed line once that line waits unread in the stopped native's stdin.
 */
export async function handOverStopped(c: Case, frame: Rec | null = null): Promise<[Wire, Buffer]> {
  process.kill(nativePid(c), "SIGSTOP");
  await waitFor(() => processState(nativePid(c)) === "T", "native stopped before handover");
  const wire = await c.send(frame);
  await waitFor(() => c.appendedHandovers().length === 1, "durable handover");
  const line = Buffer.from(c.appendedHandovers()[0].line, "base64");

  const stdinWritten = () => {
    const [raw, before, after] = peekPipe(`/proc/${nativePid(c)}/fd/0`);
    if (!raw.equals(line)) return false;
    setup(before === after && after === line.length, "stdin peek changed exact handed frame");
    return true;
  };
  await waitFor(stdinWritten, "exact recorded frame in stopped native stdin");
  writeFileSync(join(c.d, "native-stdin-original.bin"), line);
  c.event("original_stdin_line", { sha256: sha(line), bytes: line.length });
  return [wire, line];
}

/**
 * healthy-replay's cut up to the kill: the frame, of two blocks, waits unread in the stopped
 * native's stdin. Answers its exact line.
 */
export async function stoppedCut(c: Case): Promise<Buffer> {
  c.frame.blocks = [
    { type: "text", text: c.token },
    { type: "text", text: SECOND_BLOCK },
  ];
  return (await handOverStopped(c))[1];
}

export async function replayClaim(c: Case, line: Buffer): Promise<[string, Rec]> {
  const restart = await firstRestartLine(c, "restart decision of the attempt");
  // The redelivery goes only once the restart has decided, so it cannot be queued as a new frame.
  c.lastAnswer = await c.answer(await c.send());
  try {
    await waitFor(() => c.appendedHandovers(), "replay handover", 20);
  } catch (error) {
    if (!(error instanceof TimeoutError)) throw error;
    throw new AssertionError({
      message: `the frame was not handed over again; the restart logged: ${restart}`,
    });
  }
  const replays = c.appendedHandovers();
  require(replays.length === 1 &&
    Buffer.from(replays[0].line, "base64").equals(
      line
    ), "replay changed the exact frame bytes or repeated it");
  require(taken(
    c.lastAnswer
  ), `redelivery of the replayed frame was not answered taken: ${repr(c.lastAnswer)}`);
  return [restart, replays[0]];
}

export function namesThisGeneration(c: Case, replay: Rec): boolean {
  return (
    replay.claude_pid === nativePid(c) &&
    (replay.capture_id ?? null) === (c.result.generations.at(-1).capture_id ?? null)
  );
}

/** A replay generation writes no decided record of the attempt. */
export function noReplayDecision(c: Case): void {
  const decided = c.committed("decided", undefined, { uuid: c.uuid }).map(([, r]) => r);
  require(decided.length === 0, `the replay generation wrote a decided record: ${dumps(decided)}`);
}

export function oneOwnRow(c: Case, leaf: string | null = null): [Rec, unknown[]] {
  const rows = c.ownRows();
  require(rows.length === 1, `native transcript holds ${rows.length} own rows, not 1`);
  // The bridge's line carries a frame of plain content as one text block.
  const want = truthy(c.frame.blocks) ? c.frame.blocks : [{ type: "text", text: c.frame.content }];
  const content = get(get(rows[0], "message", {}), "content");
  require(isDeepStrictEqual(
    content,
    want
  ), `native changed replayed blocks or order: ${dumps(content)}`);
  const chain: unknown[] = [];
  if (leaf) {
    const parents = new Map<unknown, unknown>();
    for (const [, r] of c.nativeRows()) if (r.uuid) parents.set(r.uuid, r.parentUuid);
    let at = rows[0].parentUuid;
    while (at && !chain.includes(at)) {
      chain.push(at);
      at = parents.get(at);
    }
    require(chain.includes(leaf), "replay left the restored parent branch");
  }
  return [rows[0], chain];
}

/**
 * The claim of failed-read-replay, failed-read-take, failed-read-subagent and replay-crash: this
 * restart hands the exact frame over once and writes no decided record, its turn ends with one
 * own row of the original blocks, a restart that keeps that transcript hands nothing over, and
 * the original take line, where there is one, stays.
 */
export async function replayOnceMore(
  c: Case,
  line: Buffer,
  label: string,
  takeLine: Buffer | null = null
): Promise<void> {
  const [restart, replay] = await replayClaim(c, line);
  require(restart.includes(
    "over once more"
  ), `the restart did not hand the frame over once more: ${restart}`);
  require(namesThisGeneration(
    c,
    replay
  ), "replay handover does not name this generation native and capture");
  c.responseGate?.set();
  await waitFor(() => c.ownRows(), "own row of the frame handed over once more");
  await waitFor(
    () =>
      c.responses.some((r) => r.generation === c.gen && r.kind !== "side" && r.kind !== "title"),
    "model answer of the replayed turn"
  );
  await waitFor(() => c.idle(), "replayed turn ends");
  const [row] = oneOwnRow(c);
  noReplayDecision(c);
  await c.crash(true);
  await c.start();
  const after = await firstRestartLine(c, "restart after the replayed turn");
  require(!after.includes(
    "over once more"
  ), `a restart after the replayed turn handed the frame over again: ${after}`);
  const answer = await c.answer(await c.send());
  await waitFor(() => c.idle(), "bridge idle after the restart");
  require(c.appendedHandovers().length ===
    0, "a restart after the replayed turn handed the frame over again");
  oneOwnRow(c);
  if (takeLine !== null) {
    require(splitlines(readFileSync(c.journal), true).some((l) =>
      l.equals(takeLine)
    ), "the original take line was rewritten or dropped");
  }
  c.fact({
    [label]: {
      restart_log: restart,
      replay_seq: replay.seq,
      own_row_uuid: row.uuid,
      answer: c.lastAnswer,
      later_restart_log: after,
      later_answer: answer,
    },
  });
}

/**
 * A restart whose Claude Code dies before any model request of the replayed frame's turn. The
 * restarted native is stopped before it answers the bridge's initialize request, so the bridge
 * writes the replay only at its 30 s initialize bound, into the stopped native's stdin, which
 * Claude Code never reads. Answers the replay's handover, the transcript at the kill and the
 * committed image.
 */
export async function replayIntoStopped(c: Case, line: Buffer): Promise<[Rec, string, Buffer]> {
  await c.start(undefined, undefined, undefined, undefined, false);
  process.kill(nativePid(c), "SIGSTOP");
  await waitFor(() => processState(nativePid(c)) === "T", "restarted native stopped");
  const replays = await waitFor(
    () => c.appendedHandovers(),
    "replay handover into the stopped native",
    60
  );
  setup(
    replays.length === 1 && Buffer.from(replays[0].line, "base64").equals(line),
    "replay changed the exact frame bytes or repeated it"
  );

  const unread = () => {
    const [raw] = peekPipe(`/proc/${nativePid(c)}/fd/0`);
    return raw.length >= line.length && raw.subarray(raw.length - line.length).equals(line)
      ? raw
      : null;
  };
  const raw = await waitFor(
    unread,
    "replayed frame unread at the end of the stopped native stdin",
    10
  );
  setup(
    occurrences(raw, line) === 1,
    "stopped native stdin holds the replayed frame more than once"
  );
  setup(
    !c.own() &&
      !c.requests.some((r) => r.generation === c.gen && userTexts(r.body).includes(c.token)),
    "the restarted native took the replayed frame before it was stopped"
  );
  setup(
    namesThisGeneration(c, replays[0]),
    "replay handover does not name this generation native and capture"
  );
  const decided = c.committed("decided", undefined, { uuid: c.uuid }).map(([, r]) => r);
  const restart = c.restartLines();
  setup(
    restart.length > 0 && restart[0].includes("over once more"),
    `the restart did not replay: ${repr(restart)}`
  );
  const durable = await c.crash(true);
  setup(
    !jsonRows(durable).some((r) => r.kind === "response" && r.seq > replays[0].seq),
    "a response record followed the replay handover"
  );
  const atKill = c.snapshots(`at-kill-g${c.gen}`);
  setup(!c.own(atKill), "the dead native wrote an own row");
  c.restoreProjects(atKill);
  c.fact({
    lost_replay: {
      restart_log: restart[0],
      seq: replays[0].seq,
      decided,
      stdin_bytes: raw.length,
      initialize_bound: c.stderr(c.gen).includes("no response to initialize"),
    },
  });
  return [replays[0], atKill, durable];
}

/** A cut that kept a take from the own row, as lostTake answers it. */
interface TakeCut {
  line: Buffer;
  h: Rec;
  takeLine: Buffer;
  takeSeq: number;
  leaf: string;
  released: number;
  durable: Buffer;
}

/**
 * The end of a cut that kept a take from the own row: checks the committed image, then
 * restores the baseline transcript, which lacks the own row.
 */
export function lostTake(c: Case, durable: Buffer, line: Buffer, released: number): TakeCut {
  const h = coveragePreconditions(c, durable, false, "row");
  const [take, takeLine] = recordLines(durable, (r) => r.kind === "take" && r.uuid === c.uuid)[0];
  const authentic = c.snapshots("authentic-take");
  setup(c.own(authentic), "authentic native transcript has no own row");
  c.restoreProjects(c.baseline);
  setup(!c.own(c.baseline), "the baseline transcript holds the own row");
  const baselineRows = c
    .nativeRows(c.baseline)
    .map(([, r]) => r)
    .filter((r) => r.uuid && !r.isSidechain);
  const leaf = baselineRows[baselineRows.length - 1].uuid;
  c.fact({
    original_stdin: { bytes: line.length, sha256: sha(line) },
    live_take: take,
    take_line_sha256: sha(takeLine),
    cut_leaf: leaf,
  });
  return { line, h, takeLine, takeSeq: take.seq, leaf, released, durable };
}

/**
 * How takeFromRow keeps the transcript's reads from deciding the frame while its step is open:
 * every read fails (`unread`: a directory where a project's transcript file would be), or the
 * first read stalls in its open and the reads behind it wait (`stalled`: a FIFO there).
 */
export type ReadFault = "unread" | "stalled";

// The seconds every read keeps failing after the undecided mark: past the read the frame's last
// read before its bound left armed rereadDelay (1 s) ahead, so the read that takes the frame is
// one the bridge starts on a clock of its own.
const UNREAD_PAST_MARK = 5;

// decideOwed's line as it reads the transcript for a Send an owed mark keeps (rereadOwed).
const OWED_REREAD = "the native transcript is read again for a Send an owed mark keeps";

/**
 * Puts fault in place, as a project's transcript file the bridge's reads open after the real
 * project's, and answers the act that ends it: the directory removed, or the FIFO opened for
 * writing, unlinked and closed, so the stalled read ends at its end of file and no later read
 * meets it.
 */
async function blockReads(c: Case, fault: ReadFault): Promise<() => void> {
  const project = join(c.config, "projects", fault);
  const path = join(project, `${c.sid}.jsonl`);
  mkdirSync(project, { recursive: true });
  if (fault === "unread") {
    mkdirSync(path);
  } else {
    const made = await run(["mkfifo", path]);
    setup(made.returncode === 0, `mkfifo ${path} failed: ${made.stderr.toString()}`);
  }
  c.event("native_read_blocked", { path, fault });
  return () => {
    if (fault === "unread") {
      rmSync(project, { recursive: true });
    } else {
      let writer: number;
      try {
        writer = openSync(path, constants.O_WRONLY | constants.O_NONBLOCK);
      } catch (error) {
        // ENXIO: no reader holds the FIFO open, so no read of the transcript stalls on it.
        if (!(error instanceof Error && "code" in error && error.code === "ENXIO")) throw error;
        throw new SetupError(`no read of the transcript stalls on ${path}`);
      }
      unlinkSync(path);
      rmSync(project, { recursive: true });
      closeSync(writer);
    }
    c.event("native_read_unblocked", { path, fault });
  };
}

/** What takeFromRow answers: the live delivery's connection, its exact line, the model answers
 * released before the hand-over, the undecided marks and takes of the frame, and the bridge's log
 * from the end of the reads' fault on. */
interface RowTake {
  wire: Wire;
  line: Buffer;
  released: number;
  marks: [number, Rec][];
  takes: [number, Rec][];
  afterFault: string;
}

/**
 * Hands the frame over in the running generation with the bridge's reader held, and waits for
 * the take of it from the own row Claude Code writes with its model request, whose answer the
 * provider holds. The held stdout reader stands for a hand-over record that waits for its sync
 * (bridge.go's recording): while one waits, the loop acts on none of Claude Code's lines, yet
 * frame bounds and transcript reads still run, and the records they queue become durable once
 * that sync ends. The capture's first model request after the hand-over starts a read for the
 * frame's row while its step is open (seekRow), and that read takes it.
 *
 * With fault, no read decides the frame while its step is open, so with no state of it read its
 * bound marks it undecided after 30 s. A `stalled` fault ends once that mark is durable, and the
 * stalled read, or the one queued behind it, takes the frame. An `unread` fault goes on failing
 * every read UNREAD_PAST_MARK s more, with nothing taking the frame, and then ends with no later
 * frame or other act, so only a read the bridge starts on its own clock can take it.
 */
export async function takeFromRow(c: Case, fault: ReadFault | null): Promise<RowTake> {
  c.responseGate = new Gate();
  const released = c.responses.length;
  await c.control("arm_pipe");
  const [wire, line] = await handOverStopped(c);
  // In place while Claude Code is stopped, before its model request starts the first read.
  const unblock = fault === null ? null : await blockReads(c, fault);
  process.kill(nativePid(c), "SIGCONT");
  await waitFor(() => c.own(), "native own row of the live delivery");
  await waitFor(
    () => c.requests.some((r) => r.generation === c.gen && userTexts(r.body).includes(c.token)),
    "native model request carrying the delivery"
  );
  if (unblock === null) {
    const takes = await waitFor(
      () => c.committed("take", undefined, { uuid: c.uuid }),
      "durable take from the own row",
      30
    );
    setup(
      takes.length === 1 && takes[0][1].evidence === "row",
      `the read did not take the frame once from its own row: ${dumps(takes)}`
    );
    return { wire, line, released, marks: [], takes, afterFault: "" };
  }
  const marks = await waitFor(
    () => c.committed("undecided", undefined, { uuid: c.uuid }),
    "durable undecided mark at the frame bound",
    60
  );
  setup(
    c.committed("take", undefined, { uuid: c.uuid }).length === 0,
    "the frame was taken while its reads were blocked"
  );
  setup(
    fault === "stalled" || c.stderr().includes("the read of the native transcript failed"),
    "no read of the transcript failed while the frame's step was open"
  );
  if (fault === "unread") {
    await sleep(UNREAD_PAST_MARK);
    require(c.committed("take", undefined, { uuid: c.uuid }).length ===
      0, `the bridge took the undecided frame while every read of the transcript failed: ${dumps(c.committed("take", undefined, { uuid: c.uuid }))}`);
  }
  const atUnblock = c.stderr().length;
  unblock();
  // A read after the fault ends decides the frame by itself: a missing take is the bridge's.
  let takes: [number, Rec][];
  try {
    takes = await waitFor(
      () => c.committed("take", undefined, { uuid: c.uuid }),
      "durable take from the own row once the reads recover",
      60
    );
  } catch (error) {
    if (!(error instanceof TimeoutError)) throw error;
    throw new AssertionError({
      message:
        "no read took the undecided frame from its own row within 60 s of the end of its reads' fault",
    });
  }
  require(takes.length === 1 &&
    takes[0][1].evidence === "row" &&
    takes[0][1].seq >
      marks[0][1]
        .seq, `the reads after the bound did not take the undecided frame once from its own row: ${dumps([marks, takes])}`);
  return { wire, line, released, marks, takes, afterFault: c.stderr().slice(atUnblock) };
}

/**
 * durable-take-unread's claim on its cut: once the reads recover, the read that takes the
 * undecided Send is the one decideOwed starts for the owed mark its pass bound wrote
 * (recordUntold), on rereadOwed's clock: decideOwed's line comes after the fault's end and before
 * the take.
 */
function takenByOwedReread(c: Case, cut: RowTake): void {
  const lines = splitlines(cut.afterFault);
  const reread = lines.findIndex((l) => l.includes(OWED_REREAD));
  const take = lines.findIndex((l) => l.includes(`Envoy delivery ${c.frame.id} is taken`));
  require(reread >= 0 &&
    reread <
      take, `the undecided Send was not taken by the owed mark's re-read once reads recovered: ${dumps(lines)}`);
}

/**
 * The cut of a durable take with whole-context loss: the Send, of two blocks, handed over and
 * taken from its row (takeFromRow), then the kill. Claude Code writes a frame's echo only after
 * the model's response, which the capture records first, so no take from an echo can come before
 * every response record. With the `unread` fault the take must be the owed mark's re-read
 * (takenByOwedReread).
 */
export async function durableTakeRowCut(c: Case, fault: ReadFault | null = null): Promise<TakeCut> {
  await c.prepare();
  c.frame.blocks = [
    { type: "text", text: c.token },
    { type: "text", text: SECOND_BLOCK },
  ];
  const cut = await takeFromRow(c, fault);
  if (fault === "unread") takenByOwedReread(c, cut);
  const answer = await c.answer(cut.wire);
  setup(
    answer.code === "undecided" || taken(answer),
    `live delivery got neither an undecided nor a take answer: ${repr(answer)}`
  );
  setup(c.responses.length === cut.released, "a model response was released after the handover");
  const durable = await c.crash(true);
  c.fact({
    live_answer: answer,
    read_fault: fault,
    undecided_mark: cut.marks.length > 0 ? cut.marks[0][1] : null,
    take_log: splitlines(c.stderr(c.gen)).filter(
      (l) =>
        l.includes("is undecided") ||
        l.includes("is taken") ||
        l.includes("while its step is open") ||
        l.includes("is read again") ||
        l.includes("the read of the native transcript failed")
    ),
  });
  return lostTake(c, durable, cut.line, cut.released);
}

/**
 * durable-take-loss: a take, then whole-context loss before any model response; the restart
 * hands the exact frame over once, keeps the take, and a second restart hands nothing over.
 * durable-take-unread and durable-take-stalled reach the same take through fault
 * (durableTakeRowCut) and make the same claim after it.
 */
export async function durableTakeLoss(c: Case, fault: ReadFault | null = null): Promise<void> {
  const cut = await durableTakeRowCut(c, fault);
  await c.start();
  const [restart, replay] = await replayClaim(c, cut.line);
  require(restart.includes(
    "over once more, though the journal holds a take of it"
  ), `restart did not replay the take: ${restart}`);
  require(namesThisGeneration(
    c,
    replay
  ), "replay handover does not name this generation native and capture");
  await waitFor(() => c.ownRows(), "own row of the replayed frame");
  const target = await waitFor(
    () => c.requests.filter((r) => r.generation === c.gen && userTexts(r.body).includes(c.token)),
    "resumed model request carrying the replayed frame"
  );
  const [row, chain] = oneOwnRow(c, cut.leaf);
  const texts = userTexts(target[0].body);
  require(count(texts, c.token) === 1 &&
    count(texts, SECOND_BLOCK) === 1 &&
    texts.indexOf(SECOND_BLOCK) ===
      texts.indexOf(c.token) +
        1, `resumed model request changed content/block order or duplicated frame: ${dumps(texts)}`);
  require(c.responses.length ===
    cut.released, "a model response was released in the replay generation");
  noReplayDecision(c);
  const durable = await c.crash(true);
  const kept = jsonRows(durable);
  require(!kept.some(
    (r) => r.kind === "decided" && r.uuid === c.uuid
  ), "the committed image holds a decided record of the attempt");
  require(!kept.some(
    (r) => r.kind === "response" && r.seq > replay.seq
  ), "a response record followed the replay handover");
  require(splitlines(durable, true).some((l) =>
    l.equals(cut.takeLine)
  ), "old take record was rewritten or dropped in the replay generation");
  require(nonTakes(c, kept, cut.takeSeq).length ===
    0, `a non-take of the attempt was recorded after its take: ${dumps(nonTakes(c, kept, cut.takeSeq))}`);
  await c.start();
  const second = await firstRestartLine(c, "second restart decision of the attempt");
  require(!second.includes(
    "over once more"
  ), `second restart handed the frame over again: ${second}`);
  const again = await c.answer(await c.send());
  require(taken(again), `second restart did not answer the take: ${repr(again)}`);
  await waitFor(
    () => c.committed("decided", undefined, { uuid: c.uuid, outcome: "taken" }),
    "durable decided taken of the second restart"
  );
  await waitFor(() => c.idle(), "bridge idle after the second restart");
  require(c.appendedHandovers().length === 0, "second restart handed the frame over again");
  require(c.ownRows().length === 1, `second restart left ${c.ownRows().length} own rows`);
  require(!c.requests.some(
    (r) => r.generation === c.gen && userTexts(r.body).includes(c.token)
  ), "second restart native received the frame");
  const final = readFileSync(c.journal);
  const finalRows = jsonRows(final);
  require(splitlines(final, true).some((l) =>
    l.equals(cut.takeLine)
  ), "old take record was rewritten or dropped after the second restart");
  require(nonTakes(c, finalRows, cut.takeSeq).length ===
    0, "a non-take of the attempt was recorded after the second restart");
  c.fact({
    replay_restart_log: restart,
    replay_answer: c.lastAnswer,
    replay_line_sha256: sha(Buffer.from(replay.line, "base64")),
    replay_handover: {
      seq: replay.seq,
      claude_pid: replay.claude_pid,
      capture_id: replay.capture_id ?? null,
    },
    own_row_uuid: row.uuid,
    own_row_content: row.message.content,
    own_row_parent: row.parentUuid ?? null,
    parent_chain: chain,
    replay_request: {
      number: target[0].number,
      sha256: target[0].request_sha256,
      user_texts: texts,
    },
    second_restart_log: second,
    second_answer: again,
    attempt_records: finalRows
      .filter((r) => r.uuid === c.uuid)
      .map((r) => ({
        seq: r.seq,
        kind: r.kind,
        outcome: r.outcome ?? null,
        evidence: r.evidence ?? null,
      })),
  });
  await c.crash(true);

  if (fault === "unread") {
    // The cut's claim again, on a new Send in a generation of the control binary that resumes
    // the second restart's session, whose owed marks and settled lines have all been decided:
    // take-bars-replay's generation leaves a take whose row is lost, whose reads would keep
    // running and could take the new Send for it.
    await c.start(undefined, "untold-owed-no-reread");
    await baselineTurn(c);
    const { uuid, message, token, frame } = c;
    c.newAttempt();
    await refuted(
      c,
      "untold-owed-no-reread",
      "the owed mark of a Send its pass bound told nothing keeps no re-read of the transcript",
      "a marked Send undecided with every read failing is taken from its row by the owed mark's re-read once reads recover",
      async () => takenByOwedReread(c, await takeFromRow(c, "unread")),
      () => ({
        undecided: c.committed("undecided", undefined, { uuid: c.uuid }).map(([, r]) => r),
        takes: c.committed("take", undefined, { uuid: c.uuid }).map(([, r]) => r),
        reads: splitlines(c.stderr()).filter(
          (l) => l.includes("is read again") || l.includes("is taken")
        ),
      })
    );
    await c.crash(true);
    // take-bars-replay and the restart lines it reads name the cut's attempt.
    Object.assign(c, { uuid, message, token, frame });
  }

  c.restoreJournal(cut.durable);
  c.restoreProjects(c.baseline);
  await c.start(undefined, "take-bars-replay");
  c.lastAnswer = null;
  await refuted(
    c,
    "take-bars-replay",
    "a take the journal holds bars a replay on complete context loss",
    "a durable take with whole-context loss is handed over once more",
    () => replayClaim(c, cut.line),
    () => ({
      answer: c.lastAnswer,
      replay_handovers: c.appendedHandovers().length,
      own_row: c.own(),
      restart_log: c.restartLines(),
    })
  );
  const controlRestart = c.restartLines();
  require(controlRestart.length > 0 &&
    controlRestart[0].includes(
      "with its turn incomplete"
    ), `the control did not take the attempt: ${repr(controlRestart)}`);
  require(c.appendedHandovers().length === 0 && !c.own(), "the control delivered the frame");
}

/**
 * A turn of a restarted Claude Code before a cut in that generation, as prepare's baseline is the
 * first generation's: the bridge hands a resumed Claude Code no frame until it answers the
 * bridge's initialize request, so one stopped before then holds the cut's frame behind that
 * request until the bridge's 30 s initialize bound.
 */
async function baselineTurn(c: Case): Promise<void> {
  c.responseGate = null;
  const prime = { id: `prime-g${c.gen}`, uuid: randomUUID(), content: "CRASH_FIXTURE_BASELINE" };
  setup(
    (await c.answer(await c.send(prime))).ok,
    "the restarted native did not take its baseline turn"
  );
  await waitFor(() => c.idle(), "the restarted native's baseline turn end");
}

/**
 * An agent's message handed over with every read failing until UNREAD_PAST_MARK s after its
 * bound (takeFromRow): no owed mark keeps it, since its pass bound tells no person anything
 * (tellUntold), so only a read the bridge keeps for an undecided frame takes it. Claims: it is
 * undecided at its bound, nothing takes it while reads fail, a read on the bridge's own clock
 * takes it from its row once they recover, the take is answered once, and it is written once.
 */
async function agentTakenOnItsClock(c: Case): Promise<Rec> {
  const cut = await takeFromRow(c, "unread");
  const answer = await c.answer(cut.wire);
  require(answer.ok === true, `the agent's message its row took was answered ${repr(answer)}`);
  const takeLines = splitlines(c.stderr()).filter((l) =>
    l.includes(`Envoy delivery ${c.frame.id} is taken`)
  );
  require(takeLines.length ===
    1, `the bridge took the agent's message ${takeLines.length} times, not once`);
  const refusals = nonTakes(c, records(c.journal));
  require(refusals.length ===
    0, `the bridge refused the agent's message it took: ${dumps(refusals)}`);
  const handovers = c.appendedHandovers().length;
  require(handovers ===
    1, `the bridge handed the agent's message over ${handovers} times, not once`);
  const rows = c.ownRows().length;
  require(rows === 1, `the transcript holds ${rows} rows of the agent's message, not 1`);
  return {
    answer,
    undecided_mark: cut.marks[0][1],
    take: cut.takes[0][1],
    reads_after_fault: splitlines(cut.afterFault),
  };
}

/**
 * durable-take-unread-agent: durable-take-unread's cut on an agent's message, the line with no
 * mark the plugin writes for a card (agentTakenOnItsClock), then the same claim on another agent's
 * message in a generation of the build with no re-read for an undecided frame.
 */
export async function durableTakeUnreadAgent(c: Case): Promise<void> {
  await c.prepare();
  c.newAttempt(false);
  c.fact({ agent_message: await agentTakenOnItsClock(c) });
  await c.crash(true);

  await c.start(undefined, "no-undecided-reread");
  await baselineTurn(c);
  c.newAttempt(false);
  await refuted(
    c,
    "no-undecided-reread",
    "the bridge keeps no re-read of the transcript for an undecided frame",
    "an agent's message undecided with every read failing is taken from its row by a read on the bridge's own clock once reads recover",
    () => agentTakenOnItsClock(c),
    () => ({
      undecided: c.committed("undecided", undefined, { uuid: c.uuid }).map(([, r]) => r),
      takes: c.committed("take", undefined, { uuid: c.uuid }).map(([, r]) => r),
      reads: splitlines(c.stderr()).filter(
        (l) => l.includes("is read again") || l.includes("the read of the native transcript failed")
      ),
    })
  );
}

/**
 * failed-read-replay: a healthy cut, a first restart whose read fails, then a restart that reads
 * a transcript without the Send and every descendant.
 */
export async function failedReadReplay(c: Case): Promise<void> {
  await c.prepare();
  const line = await stoppedCut(c);
  const durable = await c.crash(true);
  coveragePreconditions(c, durable, false);
  const cut = c.snapshots("healthy-cut");
  setup(!c.own(cut), "cut transcript already holds the frame");

  const readFails = async () => {
    const first = await firstRestartLine(c, "first restart decision of the attempt");
    // Checked before the redelivery, which waits while a frame the restart queued cannot be
    // written for want of a native read.
    require(first.includes(
      "read of the restored transcript failed"
    ), `the first restart did not keep the attempt owed on its failed read: ${first}`);
    c.lastAnswer = await c.answer(await c.send());
    require(c.lastAnswer.code ===
      "transcript_unread", `a restart whose read failed did not answer transcript_unread: ${repr(c.lastAnswer)}`);
    require(c.appendedHandovers().length === 0 &&
      !c.own(), "a restart whose read failed handed the frame over");
    return first;
  };
  c.restoreProjects(cut);
  poison(c);
  await c.start();
  const first = await readFails();
  c.fact({ failed_read_restart_log: first, failed_read_answer: c.lastAnswer });
  await c.crash(true);
  c.restoreProjects(cut);
  await c.start();
  await replayOnceMore(c, line, "after_failed_read");
  await c.crash(true);

  c.restoreJournal(durable);
  c.restoreProjects(cut);
  poison(c);
  await c.start(undefined, "failed-read-as-empty");
  c.lastAnswer = null;
  await refuted(
    c,
    "failed-read-as-empty",
    "a restart whose read failed decides the attempt on that read as on an empty transcript",
    "a restart whose read failed hands nothing over and keeps the attempt owed",
    readFails,
    () => ({
      answer: c.lastAnswer,
      replay_handovers: c.appendedHandovers().length,
      restart_log: c.restartLines(),
    })
  );
  // The read keeps failing, so the frame the control queued is never written: its restart line is
  // the outcome.
  const controlRestart = c.restartLines();
  require(controlRestart.length > 0 &&
    controlRestart[0].includes(
      "over once more"
    ), `the control did not hand the frame over: ${repr(controlRestart)}`);
}

/**
 * failed-read-take: a durable take with whole-context loss (durableTakeRowCut), a first
 * restart whose read fails, then a restart that reads the transcript without the Send.
 */
export async function failedReadTake(c: Case): Promise<void> {
  const cut = await durableTakeRowCut(c);
  poison(c);
  await c.start();
  const first = await firstRestartLine(c, "first restart decision of the attempt");
  require(first.includes(
    "read of the restored transcript failed"
  ), `first restart did not decide on its failed read: ${first}`);
  const firstAnswer = await c.answer(await c.send());
  require(c.appendedHandovers().length === 0 &&
    !c.own(), "a restart whose read failed handed the frame over");
  await c.crash(true);
  c.restoreProjects(c.baseline);
  await c.start();
  c.fact({ failed_read_restart_log: first, failed_read_answer: firstAnswer });
  await replayOnceMore(c, cut.line, "after_failed_read", cut.takeLine);
  await c.crash(true);

  c.restoreJournal(cut.durable);
  c.restoreProjects(c.baseline);
  poison(c);
  await c.start(undefined, "failed-read-decides-take");
  const decided = await waitFor(
    () => c.committed("decided", undefined, { uuid: c.uuid, outcome: "taken" }),
    "the control decides the take during the failed read"
  );
  const controlFirst = await firstRestartLine(c, "the control restart decision");
  await c.crash(true);
  c.restoreProjects(c.baseline);
  await c.start(undefined, "failed-read-decides-take");
  c.lastAnswer = null;
  await refuted(
    c,
    "failed-read-decides-take",
    "a restart whose read failed decides a take the journal holds, which bars every later replay",
    "after a failed read, a durable take with whole-context loss is handed over once more",
    () => replayClaim(c, cut.line),
    () => ({
      answer: c.lastAnswer,
      replay_handovers: c.appendedHandovers().length,
      restart_log: c.restartLines(),
      failed_read_log: controlFirst,
      decided: decided[0][1],
    })
  );
  const restart = c.restartLines();
  require(restart.length > 0 &&
    restart[0].includes(
      "a restart decided it taken"
    ), `the control restart did not bar the replay on the decision: ${repr(restart)}`);
}

/**
 * failed-read-subagent: a healthy cut, a first restart whose read of the main and subagent files
 * fails, a later frame that restart hands over whose turn starts a subagent, then a restart that
 * reads a transcript without the Send. Only subagent rows written before the first capture start
 * after the Send's handover may be of a turn it began, so the Send is handed over once more. With
 * agent, the frame is an agent's message, which names no Dispatch message.
 */
export async function failedReadSubagent(c: Case, agent = false): Promise<void> {
  if (agent) {
    const { message: _, ...frame } = c.frame;
    c.frame = frame;
  }
  await c.prepare();
  const line = await stoppedCut(c);
  const durable = await c.crash(true);
  const h = coveragePreconditions(c, durable, false);
  const cut = c.snapshots("healthy-cut");
  setup(!c.own(cut), "cut transcript already holds the frame");
  c.restoreProjects(cut);
  poison(c, true);
  c.spawn = "CF_SPAWN";
  await c.start();
  const first = await firstRestartLine(c, "first restart decision of the attempt");
  setup(
    first.includes("read of the restored transcript failed"),
    `the first restart did not keep the attempt owed on its failed read: ${first}`
  );
  const unreadAnswer = await c.answer(await c.send());
  const later = {
    id: `later-${randomUUID()}`,
    uuid: randomUUID(),
    message: randomUUID(),
    content: "CF_SPAWN a later frame",
    take_receipts: true,
  };
  const laterAnswer = await c.answer(await c.send(later));
  setup(taken(laterAnswer), `the later frame was not taken: ${repr(laterAnswer)}`);
  const rows = await waitFor(
    () => {
      const found = sidechainRows(c);
      return found.length >= 2 ? found : null;
    },
    "the later turn subagent rows",
    60
  );
  await waitFor(() => c.idle(), "the later turn ends");
  const starts = c.committed("capture_start").map(([, r]) => r);
  setup(starts.length > 0, "the restart committed no capture start");
  const bound = instant(starts[0].at);
  const times = sidechainRows(c)
    .filter(([, r]) => r.timestamp)
    .map(([, r]) => instant(r.timestamp));
  setup(
    times.length > 0 && Math.min(...times) >= bound,
    "a subagent row precedes the restart capture start"
  );
  setup(Math.min(...times) >= instant(h.at), "a subagent row precedes the handover");
  setup(
    c.appendedHandovers().length === 0 &&
      c.committed("take", undefined, { uuid: c.uuid }).length === 0 &&
      c.committed("decided", undefined, { uuid: c.uuid }).length === 0,
    "the restart whose read failed decided or handed over the Send"
  );
  const owedAtKill = await c.crash(true);
  rmSync(join(c.config, "projects", "unreadable"), { recursive: true });
  const atKill = c.snapshots("after-later-turn");
  c.fact({
    failed_read_restart_log: first,
    unread_answer: unreadAnswer,
    later_frame: later,
    later_answer: laterAnswer,
    subagent_rows: rows.length,
    subagent_first_row: Math.min(...times),
    capture_start_after_handover: bound,
    handover_at: instant(h.at),
    subagent_files: [...new Set(sidechainRows(c).map(([path]) => path))].sort(),
  });
  c.restoreProjects(atKill, true);
  await c.start();
  await replayOnceMore(c, line, "after_subagent_turn");
  await c.crash(true);

  c.restoreJournal(owedAtKill);
  c.restoreProjects(atKill, true);
  await c.start(undefined, "every-subagent-row");
  c.lastAnswer = null;
  await refuted(
    c,
    "every-subagent-row",
    "every subagent row written at or after the handover counts as possible descent",
    "the Send a failed read left owed is handed over once more after a later turn started a subagent",
    () => replayClaim(c, line),
    () => ({
      answer: c.lastAnswer,
      replay_handovers: c.appendedHandovers().length,
      restart_log: c.restartLines(),
    })
  );
  const restart = c.restartLines();
  require(restart.length > 0 &&
    restart[0].includes(
      "a sidechain file of the session holds a row"
    ), `the control left the Send for another reason: ${repr(restart)}`);
}

/**
 * replay-crash: a healthy cut, a replay whose Claude Code dies before any model request, then a
 * restart.
 */
export async function replayCrash(c: Case): Promise<void> {
  await c.prepare();
  const line = await stoppedCut(c);
  const durable = await c.crash(true);
  coveragePreconditions(c, durable, false);
  const cut = c.snapshots("healthy-cut");
  setup(!c.own(cut), "cut transcript already holds the frame");
  c.restoreProjects(cut);
  const [, atKill, lost] = await replayIntoStopped(c, line);
  await c.start();
  await replayOnceMore(c, line, "after_lost_replay");
  await c.crash(true);

  c.restoreJournal(lost);
  c.restoreProjects(atKill);
  await c.start(undefined, "lost-replay-bars");
  c.lastAnswer = null;
  await refuted(
    c,
    "lost-replay-bars",
    "an earlier replay bars every later one",
    "a replay lost before any model request is handed over once more",
    () => replayClaim(c, line),
    () => ({
      answer: c.lastAnswer,
      replay_handovers: c.appendedHandovers().length,
      restart_log: c.restartLines(),
    })
  );
  const restart = c.restartLines();
  require(restart.length > 0 &&
    restart[0].includes(
      "a restart handed it over once more already"
    ), `the control left the frame for another reason: ${repr(restart)}`);
}

/**
 * Hands the frame over with the bridge's reader held and lets its turn end, so the bridge acts on
 * none of its lines; answers the turn's result line.
 */
export async function unreadTurn(c: Case): Promise<Rec> {
  await c.prepare();
  c.responseGate = new Gate();
  await c.control("arm_pipe");
  await c.send();
  await waitFor(
    () => c.requests.some((r) => JSON.stringify(r.body).includes(c.token)),
    "native target model request"
  );
  c.responseGate.set();
  return waitFor(
    async () => ((await c.unreadStdout()) ?? []).find((r) => r.type === "result"),
    "the turn result unread in the stdout pipe",
    60
  );
}

/**
 * The committed image less every response record after the handover: the capture's witness
 * then says no model answer reached Claude Code, so only what the transcript holds can bar.
 */
export function withoutAnswers(durable: Buffer, h: Rec): Buffer {
  return linesDropping(durable, (r) => r.kind === "response" && r.seq > h.seq);
}

/**
 * The committed image as a kill before the append of the batch that holds the target's take from
 * its transcript row leaves it, or durable itself where no such take was committed. The held
 * reader keeps the bridge from acting on Claude Code's stdout, but not from reading the transcript
 * for a started frame's row while its step is open, which takes the frame, so that take can commit
 * before the kill; a kill between the row's write and that append leaves the store without it.
 */
export function beforeRowTake(c: Case, durable: Buffer): Buffer {
  const batch = c
    .commits()
    .map((event) => (event.added || []) as Rec[])
    .find((added) =>
      added.some((r) => r.kind === "take" && r.uuid === c.uuid && r.evidence === "row")
    );
  if (batch === undefined) {
    c.fact({ row_take_at_kill: null });
    return durable;
  }
  const first = Math.min(...batch.map((r) => r.seq));
  c.fact({ row_take_at_kill: { batch, journal_cut_before_seq: first } });
  return linesDropping(durable, (r) => r.seq >= first);
}

/**
 * surviving-descendant: the restored main transcript holds a row that descends from the Send
 * and no row of it; the restart takes it from that descendant and hands nothing over.
 */
export async function survivingDescendant(c: Case): Promise<void> {
  await unreadTurn(c);
  const durable = beforeRowTake(c, await c.crash());
  const h = coveragePreconditions(c, durable);
  const authentic = c.snapshots("authentic-own");
  const descendants = c
    .nativeRows(authentic)
    .map(([, r]) => r)
    .filter((r) => r.parentUuid === c.uuid);
  setup(
    c.own(authentic) && descendants.length > 0,
    "the transcript at the kill holds no own row or no row descending from it"
  );
  const cut = c.snapshots("descendant-only");
  dropOwnRows(c, cut);
  setup(
    !c.own(cut) && c.nativeRows(cut).some(([, r]) => r.parentUuid === c.uuid),
    "the cut lost the descendant or kept the own row"
  );
  const kept = withoutAnswers(durable, h);

  const takenFromDescendant = async () => {
    const restart = await firstRestartLine(c, "restart decision of the attempt");
    c.lastAnswer = await c.answer(await c.send());
    require(restart.includes("takes attempt") &&
      restart.includes(
        "the restored transcript holds it or a turn it began"
      ), `the restart did not take the attempt from its descendant: ${restart}`);
    // A take that rests on a descendant has no row a sync could cover, so its line is answered
    // transcript_unread, naming the take, rather than taken.
    require(taken(c.lastAnswer) ||
      (c.lastAnswer.code === "transcript_unread" &&
        (c.lastAnswer.error ?? "").includes(
          "took this Send"
        )), `the redelivery was not answered as taken: ${repr(c.lastAnswer)}`);
    require(c.appendedHandovers().length === 0 &&
      !c.own(), "the restart handed the frame over again");
    return restart;
  };
  c.restoreJournal(kept);
  c.restoreProjects(cut);
  await c.start();
  const restart = await takenFromDescendant();
  const decided = await waitFor(
    () => c.committed("decided", undefined, { uuid: c.uuid, outcome: "taken" }),
    "durable decided taken"
  );
  c.fact({
    descendant_rows: descendants.map((r) => ({ uuid: r.uuid ?? null, type: r.type ?? null })),
    restart_log: restart,
    answer: c.lastAnswer,
    decided: decided[0][1],
    takes: c.committed("take", undefined, { uuid: c.uuid }).map(([, r]) => r),
  });
  await c.crash();

  c.restoreJournal(kept);
  c.restoreProjects(cut);
  await c.start(undefined, "own-row-only");
  c.lastAnswer = null;
  await refuted(
    c,
    "own-row-only",
    "a restart reads only the Send's own row and fold, not a row descending from it",
    "a surviving descendant decides the Send taken, with no replay",
    takenFromDescendant,
    () => ({
      answer: c.lastAnswer,
      replay_handovers: c.appendedHandovers().length,
      restart_log: c.restartLines(),
    })
  );
  await waitFor(() => c.appendedHandovers(), "the control hands the frame over", 20);
}

/**
 * surviving-subagent: the Send's turn starts a subagent; the restored main transcript lacks the
 * Send and its turn, while the subagent file it began survives; the restart leaves it undecided.
 */
export async function survivingSubagent(c: Case): Promise<void> {
  c.spawn = "CF_SPAWN";
  c.frame.content = `CF_SPAWN ${c.token}`;
  await c.prepare();
  await c.control("arm_pipe");
  await c.send();
  await waitFor(() => sidechainRows(c).length >= 2, "the subagent rows", 60);
  const durable = beforeRowTake(c, await c.crash());
  const h = coveragePreconditions(c, durable);
  const atKill = c.snapshots("at-kill");
  const times = sidechainRows(c, atKill)
    .filter(([, r]) => r.timestamp)
    .map(([, r]) => instant(r.timestamp));
  setup(
    times.length > 0 && Math.min(...times) >= instant(h.at),
    "no subagent row written after the handover survived"
  );
  const cut = c.snapshots("subagent-only");
  rmSync(join(cut, "projects"), { recursive: true });
  copytree(join(c.baseline, "projects"), join(cut, "projects"));
  for (const sessions of glob(join(atKill, "projects"), `*/${c.sid}`)) {
    copytree(sessions, join(cut, "projects", basename(dirname(sessions)), c.sid), null, true);
  }
  setup(
    !c.own(cut) && !c.foldOf(cut) && sidechainRows(c, cut).length > 0,
    "the cut holds the Send or lost the subagent file"
  );
  const kept = withoutAnswers(durable, h);

  const subagentBars = async () => {
    await c.assertPending();
    const restart = c.restartLines();
    require(restart.length > 0 &&
      restart[0].includes(
        "a sidechain file of the session holds a row"
      ), `undecided for another reason: ${repr(restart)}`);
    return restart;
  };
  c.restoreJournal(kept);
  c.restoreProjects(cut, true);
  await c.start();
  const restart = await subagentBars();
  c.fact({
    subagent_rows: times.length,
    subagent_first_row: Math.min(...times),
    handover_at: instant(h.at),
    restart_log: restart[0],
    absent_context_answer: c.lastAnswer,
  });
  await c.crash();

  c.restoreJournal(kept);
  c.restoreProjects(cut, true);
  await c.start(undefined, "main-file-only");
  c.lastAnswer = null;
  await refuted(
    c,
    "main-file-only",
    "a restart reads only the main transcript file",
    "a surviving subagent row of the Send keeps it undecided, with no replay",
    subagentBars,
    () => ({
      answer: c.lastAnswer,
      replay_handovers: c.appendedHandovers().length,
      restart_log: c.restartLines(),
    })
  );
  await waitFor(() => c.appendedHandovers(), "the control hands the frame over", 20);
}

/**
 * failed-read-pending: a healthy cut whose restored transcript cannot be read; the Send stays
 * owed, answered transcript_unread each time, across later reads and another restart.
 */
export async function failedReadPending(c: Case): Promise<void> {
  await c.prepare();
  await stoppedCut(c);
  const durable = await c.crash(true);
  coveragePreconditions(c, durable, false);
  const cut = c.snapshots("healthy-cut");
  setup(!c.own(cut), "cut transcript already holds the frame");

  const staysPending = async () => {
    const first = await firstRestartLine(c, "restart decision of the attempt");
    require(first.includes("keeps attempt") &&
      first.includes(
        "read of the restored transcript failed"
      ), `the restart did not keep the attempt owed on its failed read: ${first}`);
    const answers = [await c.answer(await c.send())];
    c.lastAnswer = answers[0];
    require(answers[0].code ===
      "transcript_unread", `the redelivery was not answered transcript_unread: ${repr(answers[0])}`);
    require(c.appendedHandovers().length === 0 &&
      !c.own(), "a restart whose read failed handed the frame over");
    await waitFor(
      () => c.stderr().includes("the read of the restored transcript failed again"),
      "a later read of the restored transcript",
      20
    );
    answers.push(await c.answer(await c.send()));
    require(answers[1].code ===
      "transcript_unread", `a later redelivery was not answered transcript_unread: ${repr(answers[1])}`);
    require(c.appendedHandovers().length === 0 &&
      !c.own(), "the restart handed the frame over after a later failed read");
    require(c.committed("owed", undefined, { uuid: c.uuid }).length > 0, "no durable owed mark");
    require(!records(c.journal).some(
      (r) => (r.kind === "take" || r.kind === "decided") && r.uuid === c.uuid
    ), "a failed read decided the attempt");
    return { restart_log: first, answers };
  };
  c.restoreProjects(cut);
  poison(c);
  await c.start();
  const first = await staysPending();
  await c.crash(true);
  c.restoreProjects(cut);
  poison(c);
  await c.start();
  const second = await staysPending();
  c.fact({ first_restart: first, second_restart: second });
  await c.crash(true);

  c.restoreJournal(durable);
  c.restoreProjects(cut);
  poison(c);
  await c.start(undefined, "failed-read-as-empty");
  c.lastAnswer = null;
  await refuted(
    c,
    "failed-read-as-empty",
    "a restart whose read failed decides the attempt on that read as on an empty transcript",
    "a Send whose restored transcript cannot be read stays owed, answered transcript_unread",
    staysPending,
    () => ({
      answer: c.lastAnswer,
      replay_handovers: c.appendedHandovers().length,
      restart_log: c.restartLines(),
    })
  );
  const controlRestart = c.restartLines();
  require(controlRestart.length > 0 &&
    controlRestart[0].includes(
      "over once more"
    ), `the control did not hand the frame over: ${repr(controlRestart)}`);
}

/**
 * capture-off-managed and capture-off-provider: a launch where no capture starts, managed
 * settings that set ANTHROPIC_BASE_URL or a provider switch; a healthy cut stays undecided with
 * no replay.
 */
export async function captureOff(c: Case, how: "managed" | "provider"): Promise<void> {
  c.capture = false;
  let why: string;
  if (how === "managed") {
    // The account that runs the fixture cannot write /etc/claude-code, where Claude Code reads
    // managed settings, so the helper points the bridge at the case's own; Claude Code calls the
    // provider that its environment names, as it would the one managed settings name.
    const managed = join(c.d, "managed");
    mkdirSync(managed);
    dump(join(managed, "managed-settings.json"), { env: { ANTHROPIC_BASE_URL: c.providerUrl } });
    c.env = { CF_MANAGED_DIR: managed };
    why = `${join(managed, "managed-settings.json")} sets ANTHROPIC_BASE_URL`;
  } else {
    // Vertex's endpoint is the provider's, and Claude Code skips Google's sign-in for it.
    c.env = {
      CLAUDE_CODE_USE_VERTEX: "1",
      CLAUDE_CODE_SKIP_VERTEX_AUTH: "1",
      ANTHROPIC_VERTEX_BASE_URL: `${c.providerUrl}/v1`,
      ANTHROPIC_VERTEX_PROJECT_ID: "cf-project",
      CLOUD_ML_REGION: "us-east5",
    };
    why = "CLAUDE_CODE_USE_VERTEX in the bridge's environment";
  }
  await c.prepare();
  const direct: string[] = c.result.generations[0].capture_off;
  setup(
    direct.some((l) => l.includes(why)),
    `the bridge gave another reason for the capture off: ${repr(direct)}`
  );
  const line = await stoppedCut(c);
  const durable = await c.crash(true);
  coveragePreconditions(c, durable, false);
  const cut = c.snapshots("healthy-cut");
  setup(!c.own(cut), "cut transcript already holds the frame");

  const staysClosed = async () => {
    await c.assertPending();
    const restart = c.restartLines();
    require(restart.length > 0 &&
      restart[0].includes(
        "its handover names no capture"
      ), `undecided for another reason: ${repr(restart)}`);
    return restart;
  };
  c.restoreProjects(cut);
  await c.start();
  const restart = await staysClosed();
  c.fact({
    capture_off: direct,
    restart_log: restart[0],
    absent_context_answer: c.lastAnswer,
    provider_paths: [...new Set(c.requests.map((r) => r.path))].sort(),
  });
  await c.crash(true);

  c.restoreJournal(durable);
  c.restoreProjects(cut);
  await c.start(undefined, "replay-without-capture");
  c.lastAnswer = null;
  await refuted(
    c,
    "replay-without-capture",
    "a handover that names no capture bars nothing",
    "a healthy cut with the capture off stays undecided, with no replay",
    staysClosed,
    () => ({
      answer: c.lastAnswer,
      replay_handovers: c.appendedHandovers().length,
      restart_log: c.restartLines(),
    })
  );
  const replays = await waitFor(
    () => c.appendedHandovers(),
    "the control hands the frame over",
    20
  );
  require(Buffer.from(replays[0].line, "base64").equals(line), "the control replayed another line");
}

/** The cut both abandoned-response rows share, as abandonedCut answers it. */
interface AbandonedCut {
  h: Rec;
  durable: Buffer;
  physical: Buffer;
  answer: string;
}

/**
 * The cut of both abandoned-response rows: the model's answer to the Send's request is recorded
 * in the journal's file after Claude Code died. The helper holds the sync of that answer's record
 * until the native is gone, the window in which a slow sync meets Claude Code's exit; once the sync
 * commits, the bridge, stopping after that exit, cancels the batch's store append, and the capture
 * holds the answer. So the record is in the file alone, and the session table's row lacks it.
 */
export async function abandonedCut(c: Case): Promise<AbandonedCut> {
  await c.prepare();
  c.responseGate = new Gate();
  await c.send();
  await waitFor(() => c.appendedHandovers().length === 1, "durable handover");
  const h = c.appendedHandovers()[0];
  await waitFor(() => c.own(), "native own row of the live delivery");
  const request = await waitFor(
    () => c.requests.find((r) => r.generation === c.gen && userTexts(r.body).includes(c.token)),
    "native model request carrying the delivery"
  );
  await c.control("hold_response");
  c.responseGate.set();
  const held = await waitFor(
    () =>
      records(join(c.g, "seams.jsonl")).find(
        (e) =>
          e.event === "sync_held" &&
          (e.added || []).some((r: Rec) => r.kind === "response" && !r.auxiliary)
      ),
    "the sync of the model answer's record held"
  );
  const current = c.native;
  if (current === null) throw new TypeError("the case has no native process");
  const native = { ...current };
  process.kill(native.pid, "SIGKILL");
  c.event("native_sigkill", { identity: native });
  await waitFor(
    () => !sameProcess(native),
    "the native reaped while its answer record waits for its sync",
    15
  );
  c.event("native_gone_before_record", { identity: native });
  await c.control("release_response");
  const recorded = await waitFor(
    () =>
      c
        .committed("response")
        .map(([, r]) => r)
        .filter(
          (r) => r.seq > h.seq && !r.auxiliary && (r.capture_id ?? null) === (h.capture_id ?? null)
        ),
    "durable record of the abandoned model answer"
  );
  const holding = await waitFor(
    () =>
      splitlines(c.stderr()).find((l) =>
        l.includes("holding the answer, since the journal did not record its batch")
      ),
    "the capture holding the abandoned answer"
  );
  const durable = await c.crash(undefined, false);
  const physical = readFileSync(c.journal);
  coveragePreconditions(c, physical);
  setup(
    modelAnswers(jsonRows(durable), h.seq).length === 0,
    "the session table's row holds the abandoned answer's record"
  );
  setup(c.own(), "the transcript at the kill holds no own row");
  const answer = next(c.responses.filter((e) => e.number === request.number)).message_id;
  c.fact({
    held_records: held.added
      .filter((r: Rec) => r.kind === "response")
      .map((r: Rec) => ({
        seq: r.seq ?? null,
        request: r.request ?? null,
        bytes: r.bytes ?? null,
      })),
    abandoned_records: recorded.map((r) => ({
      seq: r.seq,
      request: r.request,
      final: r.final ?? null,
      bytes: r.bytes ?? null,
    })),
    capture_log: holding,
    abandoned_message_id: answer,
  });
  return { h, durable, physical, answer };
}

/**
 * abandoned-response-relaunch: abandonedCut, then a relaunch into the same pod, whose disk keeps
 * the journal's file with the abandoned answer's record, which the bridge's open sends the session
 * table, and a transcript without the Send, as Claude Code's dropped append of its row leaves it;
 * the restart leaves the Send undecided and logs the model response of its capture after the
 * handover as why.
 */
export async function abandonedResponseRelaunch(c: Case): Promise<void> {
  const cut = await abandonedCut(c);
  const h = cut.h;
  c.restoreProjects(c.baseline);

  const staysUndecided = async () => {
    await c.assertPending();
    const restart = c.restartLines();
    require(restart.length > 0 &&
      restart[0].includes(
        "a model response of its capture after its handover"
      ), `undecided for another reason: ${repr(restart)}`);
    return restart;
  };
  await c.start(undefined, undefined, undefined, true);
  const restart = await staysUndecided();
  c.fact({ restart_log: restart[0], absent_context_answer: c.lastAnswer });
  await c.crash();

  c.restoreJournal(withoutAnswers(cut.physical, h));
  c.restoreProjects(c.baseline);
  await c.start(undefined, undefined, undefined, true);
  c.lastAnswer = null;
  await refuted(
    c,
    "remove-abandoned-response",
    "the abandoned answer's records removed from the journal's file and row",
    "a Send whose answer was recorded and never reached Claude Code stays undecided, with no replay",
    staysUndecided,
    () => ({
      answer: c.lastAnswer,
      replay_handovers: c.appendedHandovers().length,
      restart_log: c.restartLines(),
    })
  );
  const replays = await waitFor(
    () => c.appendedHandovers(),
    "the control hands the frame over",
    20
  );
  require(replays[0].line === h.line, "the control replayed another line");
}

/**
 * abandoned-response-fresh: abandonedCut, then the fresh workspace a replacement pod starts in,
 * whose restore of the journal from the session table lacks the abandoned answer's record, with a
 * transcript without the Send; the restart hands the Send over once more, its turn writes one row
 * of it, and the abandoned answer reaches no Claude Code.
 */
export async function abandonedResponseFresh(c: Case): Promise<void> {
  const cut = await abandonedCut(c);
  const h = cut.h;
  const line = Buffer.from(h.line, "base64");
  c.restoreProjects(c.baseline);

  const oneSafeHandover = async () => {
    const [restart, replay] = await replayClaim(c, line);
    require(restart.includes(
      "over once more"
    ), `the restart did not hand the frame over once more: ${restart}`);
    require(namesThisGeneration(
      c,
      replay
    ), "replay handover does not name this generation native and capture");
    await waitFor(() => c.ownRows(), "own row of the frame handed over once more");
    await waitFor(() => c.idle(), "the replayed turn ends");
    oneOwnRow(c);
    const forwarded = c
      .nativeRows()
      .map(([, r]) => r)
      .filter((r) => r.type === "assistant" && r.message?.id === cut.answer);
    require(forwarded.length ===
      0, `the abandoned answer reached Claude Code: ${dumps(forwarded).slice(0, 1000)}`);
    return [restart, replay] as const;
  };
  const restored = sha(readFileSync(next(glob(join(c.baseline, "projects"), `*/${c.sid}.jsonl`))));
  await c.start();
  const files = c.result.generations.at(-1).launcher_restore.files.map((f: Rec) => f.sha256);
  require(files.includes(restored) &&
    !c.own(
      c.baseline
    ), "the launcher's restore did not bring back a transcript that lacks the Send");
  const [restart, replay] = await oneSafeHandover();
  c.fact({
    restart_log: restart,
    replay_seq: replay.seq,
    replay_answer: c.lastAnswer,
    own_rows: c.ownRows().length,
  });
  await c.crash();

  c.restoreJournal(cut.durable);
  c.restoreProjects(c.baseline);
  await c.start(undefined, "false-take-absent-context");
  c.lastAnswer = null;
  await refuted(
    c,
    "false-take-absent-context",
    "a restart reads the held answer's absence as a take",
    "a Send whose answer's record never reached the session table is handed over once more",
    oneSafeHandover,
    () => ({
      answer: c.lastAnswer,
      replay_handovers: c.appendedHandovers().length,
      restart_log: c.restartLines(),
    })
  );
  const controlRestart = c.restartLines();
  require(controlRestart.length > 0 &&
    controlRestart[0].includes(
      "takes attempt"
    ), `the control did not take the Send: ${repr(controlRestart)}`);
}

// A UserPromptSubmit hook of the person's own settings, run by bun: it logs each run and, while
// {hold} exists, holds the prompt for up to 90 s. fill() gives each {name} its value.
export const HOOK = `import { appendFileSync, existsSync } from "node:fs";
const event = JSON.parse(await Bun.stdin.text());
appendFileSync({runs}, JSON.stringify({ prompt: event.prompt ?? null, session: event.session_id ?? null, pid: process.pid, at: Date.now() / 1000 }) + "\\n");
const deadline = performance.now() + 90_000;
while (existsSync({hold}) && performance.now() < deadline) await Bun.sleep(50);
`;

/**
 * foreign-hook: the person's own settings install a UserPromptSubmit hook; it runs on the Send,
 * and the kill comes while it runs, before any model request; the restart hands the frame over
 * once, its handover record states the hook's second run, and the hook runs again.
 */
export async function foreignHook(c: Case): Promise<void> {
  const runs = join(c.d, "hook-runs.jsonl");
  const hold = join(c.d, "hook-hold");
  writeFileSync(join(c.d, "hook.js"), fill(HOOK, { runs, hold }));
  const settings = join(c.config, "settings.json");
  dump(settings, {
    hooks: {
      UserPromptSubmit: [
        {
          hooks: [
            {
              type: "command",
              command: `${shellQuote(c.args.bun)} ${shellQuote(join(c.d, "hook.js"))}`,
              timeout: 120,
            },
          ],
        },
      ],
    },
  });
  const rerun = `${settings} names a UserPromptSubmit hook`;

  const hookRuns = () => records(runs).filter((r) => (r.prompt || "").includes(c.token));
  await c.prepare();
  c.tool = true;
  c.frame.blocks = [
    { type: "text", text: c.token },
    { type: "text", text: SECOND_BLOCK },
  ];
  touch(hold);
  await c.send();
  await waitFor(() => c.appendedHandovers().length === 1, "durable handover");
  const line = Buffer.from(c.appendedHandovers()[0].line, "base64");
  await waitFor(hookRuns, "the hook runs on the Send");
  setup(
    !c.requests.some((r) => userTexts(r.body).includes(c.token)),
    "the Send reached the model before the kill"
  );
  const durable = await c.crash(true);
  unlinkSync(hold);
  coveragePreconditions(c, durable, false);
  const atKill = c.snapshots("at-kill");
  const cut = !c.own(atKill) ? atKill : c.baseline;
  const firstRuns = hookRuns();
  setup(
    firstRuns.length === 1,
    `the hook ran ${firstRuns.length} times on the Send before the kill`
  );

  const replaysWithRerun = async () => {
    const [restart, replay] = await replayClaim(c, line);
    require(replay.reason ===
      rerun, `the replay's handover record does not state the hook's second run: ${repr(replay.reason ?? null)}`);
    return [restart, replay] as const;
  };
  c.restoreProjects(cut);
  await c.start();
  const [restart, replay] = await replaysWithRerun();
  await waitFor(() => c.effects() === 1, "the replayed turn runs its tool once");
  await waitFor(() => c.idle(), "the replayed turn ends");
  const [row] = oneOwnRow(c);
  const secondRuns = hookRuns();
  require(secondRuns.length ===
    2, `the hook ran ${secondRuns.length} times on the Send, not twice`);
  const logged = splitlines(c.stderr()).filter(
    (l) =>
      l.includes("runs a UserPromptSubmit hook Legion does not own a second time") &&
      l.includes(c.uuid)
  );
  require(logged.length > 0, "the bridge did not log the hook's second run");
  c.fact({
    hook_runs: secondRuns,
    own_row_at_kill: c.own(atKill),
    restart_log: restart,
    replay_reason: replay.reason ?? null,
    rerun_log: logged[0],
    replay_answer: c.lastAnswer,
    own_row_uuid: row.uuid,
    effects: c.effects(),
  });
  await c.crash(true);

  c.restoreJournal(durable);
  c.restoreProjects(cut);
  await c.start(undefined, "hook-rerun-unrecorded");
  c.lastAnswer = null;
  await refuted(
    c,
    "hook-rerun-unrecorded",
    "a replay's handover record leaves out the hook Legion does not own",
    "the replay of a Send under another's UserPromptSubmit hook states the hook's second run",
    replaysWithRerun,
    () => ({
      answer: c.lastAnswer,
      replay_handovers: c.appendedHandovers().length,
      restart_log: c.restartLines(),
    })
  );
}

type Call = readonly [method: string, path: string, body: Rec | null];

// The requests Claude Code sends through the capture whose answers carry no model output, which
// the capture tells apart by method and path, and a model call for comparison.
export const AUXILIARY: Record<string, Call> = {
  "count-tokens": [
    "POST",
    "/v1/messages/count_tokens",
    { model: "claude-sonnet-4-5", messages: [{ role: "user", content: "CF_COUNT" }] },
  ],
  models: ["GET", "/v1/models", null],
  me: ["GET", "/v1/me", null],
  oauth: ["POST", "/v1/oauth/token", {}],
};
export const MODEL_CALL: Call = [
  "POST",
  "/v1/messages",
  {
    model: "claude-sonnet-4-5",
    max_tokens: 16,
    messages: [{ role: "user", content: "CF_SIDE_CALL" }],
  },
];

/** Sends call through the capture and waits for its answer's records after seq after. */
export async function answeredThroughCapture(
  c: Case,
  call: Call,
  after: number,
  auxiliary: boolean
): Promise<Rec[]> {
  const seen = new Set(c.committed("response").map(([, r]) => r.seq));
  await throughCapture(c, ...call);
  return waitFor(
    () =>
      c
        .committed("response")
        .map(([, r]) => r)
        .filter((r) => r.seq > after && !seen.has(r.seq) && Boolean(r.auxiliary) === auxiliary),
    "durable record of the answer through the capture"
  );
}

/**
 * auxiliary-<kind>: a healthy cut after which one answer goes through the capture before the
 * kill: an auxiliary one is replayed once, a model answer bars the replay.
 */
export async function auxiliary(c: Case, kind: string): Promise<void> {
  const model = kind === "model-answer";
  await c.prepare();
  c.tool = true;
  const line = await stoppedCut(c);
  const hSeq = c.appendedHandovers()[0].seq;
  const recorded = await answeredThroughCapture(
    c,
    model ? MODEL_CALL : AUXILIARY[kind],
    hSeq,
    !model
  );
  const durable = await c.crash(true);
  const h = coveragePreconditions(c, durable, model);
  const cut = c.snapshots("cut");
  setup(!c.own(cut), "cut transcript already holds the frame");
  c.restoreProjects(cut);
  await c.start();
  if (model) {
    const bars = async () => {
      await c.assertPending();
      const restart = c.restartLines();
      require(restart.length > 0 &&
        restart[0].includes(
          "a model response of its capture after its handover"
        ), `undecided for another reason: ${repr(restart)}`);
      return restart;
    };
    const restart = await bars();
    c.fact({
      recorded: recorded.map((r) => ({
        seq: r.seq,
        request: r.request,
        auxiliary: r.auxiliary ?? null,
      })),
      restart_log: restart[0],
      absent_context_answer: c.lastAnswer,
    });
    await c.crash(true);
    c.restoreJournal(withoutAnswers(durable, h));
    c.restoreProjects(cut);
    await c.start();
    c.lastAnswer = null;
    await refuted(
      c,
      "remove-model-answer",
      "the model answer's records removed from the restored journal",
      "a model answer after the handover bars the replay",
      bars,
      () => ({
        answer: c.lastAnswer,
        replay_handovers: c.appendedHandovers().length,
        restart_log: c.restartLines(),
      })
    );
    await waitFor(() => c.appendedHandovers(), "the control hands the frame over", 20);
    return;
  }
  const [restart] = await replayClaim(c, line);
  require(restart.includes(
    "over once more"
  ), `the restart did not hand the frame over once more: ${restart}`);
  await waitFor(() => c.effects() === 1, "the replayed turn runs its tool once");
  await waitFor(() => c.idle(), "the replayed turn ends");
  const [row] = oneOwnRow(c);
  c.fact({
    recorded: recorded.map((r) => ({
      seq: r.seq,
      request: r.request,
      auxiliary: r.auxiliary ?? null,
    })),
    restart_log: restart,
    replay_answer: c.lastAnswer,
    own_row_uuid: row.uuid,
    effects: c.effects(),
  });
  await c.crash(true);
  c.restoreJournal(durable);
  c.restoreProjects(cut);
  await c.start(undefined, "auxiliary-counted");
  c.lastAnswer = null;
  await refuted(
    c,
    "auxiliary-counted",
    "recovery's witness counts an auxiliary answer's record as a model answer's",
    `a healthy cut after a ${kind} answer is handed over once`,
    () => replayClaim(c, line),
    () => ({
      answer: c.lastAnswer,
      replay_handovers: c.appendedHandovers().length,
      restart_log: c.restartLines(),
    })
  );
  const controlRestart = c.restartLines();
  require(controlRestart.length > 0 &&
    controlRestart[0].includes(
      "a model response of its capture after its handover"
    ), `the control left the frame for another reason: ${repr(controlRestart)}`);
}

/**
 * Sends filler frames until the journal's own rewrite, after every 256 appends, replaces its file
 * of inode, and answers the records of the file it renamed in place, which hold what it kept. Each
 * start replaces the file too, keeping every record, so only a rewrite of a later file counts.
 */
export async function rewritten(c: Case, inode: bigint): Promise<Rec[]> {
  for (let n = 0; n < 120; n++) {
    if (journalInode(c) !== inode) break;
    const filler = {
      id: `filler-${n}`,
      uuid: randomUUID(),
      message: randomUUID(),
      content: `CF_FILLER_${n}`,
      take_receipts: true,
    };
    setup(taken(await c.answer(await c.send(filler))), `filler ${n} not taken`);
    await waitFor(() => c.idle(), `filler ${n} turn end`);
  }
  setup(journalInode(c) !== inode, "no journal rewrite after 120 filler frames");
  return records(c.journal);
}

/**
 * auxiliary-rewrite: a healthy cut after which an auxiliary answer and then a model answer go
 * through the capture; the restart leaves the Send undecided, the journal's own rewrite keeps the
 * model answer's record, and a restart after it still hands nothing over.
 */
export async function auxiliaryRewrite(c: Case): Promise<void> {
  await c.prepare();
  await stoppedCut(c);
  const hSeq = c.appendedHandovers()[0].seq;
  const aux = await answeredThroughCapture(c, AUXILIARY["count-tokens"], hSeq, true);
  const model = await answeredThroughCapture(c, MODEL_CALL, hSeq, false);
  const durable = await c.crash(true);
  const h = coveragePreconditions(c, durable);
  const firstModel = Math.min(...model.map((r) => r.seq));
  setup(
    Math.max(...aux.map((r) => r.seq)) < firstModel,
    "the auxiliary record does not come before the model answer"
  );
  const cut = c.snapshots("cut");
  setup(!c.own(cut), "cut transcript already holds the frame");

  const bars = async () => {
    await c.assertPending();
    const restart = c.restartLines();
    require(restart.length > 0 &&
      restart[0].includes(
        "a model response of its capture after its handover"
      ), `undecided for another reason: ${repr(restart)}`);
    return restart;
  };

  const acrossRewrite = async (control: string | null = null) => {
    c.restoreJournal(durable);
    c.restoreProjects(cut);
    await c.start(undefined, control);
    const first = await bars();
    const kept = await rewritten(c, journalInode(c));
    await c.crash(true);
    await c.start(undefined, control);
    return [first, kept] as const;
  };
  const [first, kept] = await acrossRewrite();
  const responses = kept.filter(
    (r) =>
      r.kind === "response" && (r.capture_id ?? null) === (h.capture_id ?? null) && r.seq > h.seq
  );
  require(isDeepStrictEqual(
    responses.map((r) => r.seq),
    [firstModel]
  ), `the rewrite did not keep exactly the model answer's first record: ${dumps(
    responses.map((r) => ({ seq: r.seq, auxiliary: r.auxiliary ?? null }))
  )}`);
  const second = await bars();
  c.fact({
    auxiliary_seqs: aux.map((r) => r.seq),
    model_seqs: model.map((r) => r.seq),
    first_restart_log: first[0],
    kept_after_rewrite: responses.map((r) => r.seq),
    second_restart_log: second[0],
  });
  await c.crash(true);

  c.lastAnswer = null;

  const underControl = async () => {
    await acrossRewrite("first-response-kept");
    await bars();
  };
  await refuted(
    c,
    "first-response-kept",
    "the journal's rewrite keeps the first response record after a handover, whatever its kind",
    "an auxiliary record first and a model answer after keep the Send closed across a rewrite and a restart",
    underControl,
    () => ({
      answer: c.lastAnswer,
      replay_handovers: c.appendedHandovers().length,
      restart_log: c.restartLines(),
    })
  );
  await waitFor(
    () => c.appendedHandovers(),
    "the control hands the frame over after the rewrite",
    20
  );
}

export const AUX_FIRST_HANDOFFS = 20;

/**
 * aux-first: many handoffs in one session under a launch's own environment, each classified
 * by the response records that follow it before its turn's first model answer: what a healthy
 * cut in that window finds. A model answer there (a title call, any path the capture does not
 * know) bars the replay; an auxiliary one does not.
 */
export async function auxFirst(c: Case): Promise<void> {
  // A Legion launch leaves Claude Code's nonessential traffic on, which is what the row counts.
  c.env = { CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC: null };
  await c.prepare();
  const frames: Rec[] = [];
  for (let n = 0; n < AUX_FIRST_HANDOFFS; n++) {
    const frame = {
      id: `aux-first-${n}`,
      uuid: randomUUID(),
      message: randomUUID(),
      content: `CF_AUX_FIRST_${n}`,
      take_receipts: true,
    };
    setup(taken(await c.answer(await c.send(frame))), `handoff ${n} not taken`);

    const ended = () => {
      // The journal rewrites itself after 256 appends, dropping a settled handoff's records;
      // reading its file while the turn runs keeps each of them.
      c.commits();
      return c.idle();
    };
    await waitFor(ended, `handoff ${n} turn end`);
    frames.push(frame);
  }
  const appended: Rec[] = c.commits().flatMap((e) => e.added || []);
  const byNumber: Record<number, Rec> = Object.fromEntries(c.requests.map((r) => [r.number, r]));
  const kinds = new Map<string, string>(c.responses.map((e) => [e.message_id, e.kind]));
  const requests = new Map<unknown, { first: number; auxiliary: boolean; messages: Set<string> }>();
  for (const r of appended) {
    if (r.kind === "response") {
      let item = requests.get(r.request);
      if (item === undefined) {
        item = { first: r.seq, auxiliary: Boolean(r.auxiliary), messages: new Set() };
        requests.set(r.request, item);
      }
      if (r.message_id) item.messages.add(r.message_id);
    }
  }

  const kindOf = (item: { auxiliary: boolean; messages: Set<string> }) => {
    if (item.auxiliary) return "auxiliary";
    for (const m of item.messages) {
      const kind = kinds.get(m);
      if (kind !== undefined) return kind;
    }
    return "model-unknown-path";
  };
  const handoffs: Rec[] = [];
  for (const frame of frames) {
    const h = next(appended.filter((r) => r.kind === "handover" && r.uuid === frame.uuid));
    const mains = [...requests.values()].filter((item) =>
      [...item.messages].some((m) => {
        if (!m.startsWith("msg_fixture_")) return false;
        const request = byNumber[Number(m.slice(m.lastIndexOf("_") + 1))];
        return userTexts(request.body).includes(frame.content) && truthy(request.body.tools);
      })
    );
    setup(mains.length > 0, `no model answer of handoff ${frame.id}'s turn was recorded`);
    const turnFirst = Math.min(...mains.map((item) => item.first));
    const window = [...requests.values()]
      .filter((item) => h.seq < item.first && item.first < turnFirst)
      .map((item): [number, string] => [item.first, kindOf(item)])
      .sort(([a, x], [b, y]) => a - b || (x < y ? -1 : x > y ? 1 : 0));
    handoffs.push({
      id: frame.id,
      handover_seq: h.seq,
      turn_first_answer_seq: turnFirst,
      before_turn: window.map(([, k]) => k),
    });
  }
  const barred = handoffs.filter((x) => x.before_turn.some((k: string) => k !== "auxiliary"));
  const auxiliaryOnly = handoffs.filter(
    (x) => x.before_turn.length > 0 && x.before_turn.every((k: string) => k === "auxiliary")
  );
  const others = new Map<string, [string, string]>();
  for (const o of c.others) others.set(JSON.stringify([o.method, o.path]), [o.method, o.path]);
  c.fact({
    handoffs,
    count: handoffs.length,
    barred_by_a_model_answer: barred.length,
    auxiliary_only: auxiliaryOnly.length,
    clear: handoffs.length - barred.length - auxiliaryOnly.length,
    title_calls: handoffs.reduce(
      (sum, x) => sum + x.before_turn.filter((k: string) => k === "title").length,
      0
    ),
    other_requests: [...others.values()].sort(([a, x], [b, y]) =>
      a < b ? -1 : a > b ? 1 : x < y ? -1 : x > y ? 1 : 0
    ),
  });
}

// A UserPromptSubmit hook of the person's own settings, run by bun: while {once} exists it
// refuses the first prompt that holds {token}, and while {hold} exists it holds each later one.
export const REFUSE = `import { appendFileSync, existsSync, unlinkSync, writeSync } from "node:fs";
const event = JSON.parse(await Bun.stdin.text());
const prompt = event.prompt || "";
appendFileSync({runs}, JSON.stringify({ prompt, pid: process.pid, at: Date.now() / 1000 }) + "\\n");
if (prompt.includes({token}) && existsSync({once})) {
  unlinkSync({once});
  writeSync(2, "CF_REFUSED_BY_HOOK\\n");
  process.exit(2);
}
const deadline = performance.now() + 90_000;
while (prompt.includes({token}) && existsSync({hold}) && performance.now() < deadline) await Bun.sleep(50);
`;

/**
 * Installs REFUSE as a UserPromptSubmit hook of the person's own settings: while hook-refuse-once
 * exists, it refuses the first input of the target's words, and while hook-hold exists, it holds
 * every later one. Then starts Claude Code's own turn P1, the turn after a background task, whose
 * first folds answers keep it in a tool call, with the bridge's reader held. Answers the hook's
 * files and P1's first model request, which waits at the provider's gate.
 */
export async function ownTurnWithHook(
  c: Case,
  folds: number,
  timeout: number | null = null
): Promise<[runs: string, once: string, hold: string, before: number, own: Rec]> {
  const runs = join(c.d, "hook-runs.jsonl");
  const once = join(c.d, "hook-refuse-once");
  const hold = join(c.d, "hook-hold");
  writeFileSync(join(c.d, "refuse.js"), fill(REFUSE, { runs, token: c.token, once, hold }));
  const hook: Rec = {
    type: "command",
    command: `${shellQuote(c.args.bun)} ${shellQuote(join(c.d, "refuse.js"))}`,
  };
  if (timeout) hook.timeout = timeout;
  dump(join(c.config, "settings.json"), { hooks: { UserPromptSubmit: [{ hooks: [hook] }] } });
  await c.prepare();
  c.background = true;
  const bg = { id: "bg-start", uuid: randomUUID(), content: "CF_START_BG" };
  setup(taken(await c.answer(await c.send(bg))), "background starter not taken");
  await waitFor(() => c.idle(), "background starter turn end");
  c.background = false;
  const before = c.requests.length;
  c.responseGate = new Gate();
  c.foldTool = folds;
  await c.control("arm_pipe");
  const own = await waitFor(
    () => c.requests.slice(before).find((r) => truthy(r.body.tools)),
    "Claude Code's own turn P1 asks its model"
  );
  return [runs, once, hold, before, own];
}

/** The chain of ancestors of a transcript row, by parentUuid, from the row itself up. */
export function descent(rows: Rec[]): (at: unknown) => unknown[] {
  const parents = new Map<unknown, unknown>();
  for (const r of rows) if (r.uuid) parents.set(r.uuid, r.parentUuid);
  return (from) => {
    const seen: unknown[] = [];
    let at = from;
    while (at && !seen.includes(at)) {
      seen.push(at);
      at = parents.get(at);
    }
    return seen;
  };
}

/**
 * refused-fold: the Send D2 is handed over into Claude Code's own running turn P1, the turn
 * after a background task, with the bridge's reader held as in fold-attachment; a UserPromptSubmit
 * hook of the person's own settings refuses D2 once, P1's output follows D2's handover, and
 * nothing descends from D2. With the transcript as Claude Code left it, which holds the hook's
 * drop of D2, the restart does not take D2 from P1's output, and D2 gets one safe handoff: it is
 * handed over once and its turn writes one row of it.
 */
export async function refusedFold(c: Case): Promise<void> {
  const [runs, once, , , own] = await ownTurnWithHook(c, 1);
  touch(once);
  await c.send();
  await waitFor(() => c.appendedHandovers().length === 1, "D2's durable handover during P1");
  const h = c.appendedHandovers()[0];
  c.responseGate?.set();
  await waitFor(() => !existsSync(once), "the hook refuses D2", 30);
  const result = await waitFor(
    async () => ((await c.unreadStdout()) ?? []).find((r) => r.type === "result"),
    "P1's result unread in the stdout pipe",
    60
  );
  const durable = await c.crash();
  coveragePreconditions(c, durable);
  const authentic = c.snapshots("authentic-at-kill");
  const rows = c.nativeRows(authentic).map(([, row]) => row);
  const chain = descent(rows);
  const drops = rows.filter((r) => r.type === "queue-operation" && r.commandUuid === c.uuid);
  const after = rows.filter(
    (r) => r.type === "assistant" && r.timestamp && instant(r.timestamp) > instant(h.at)
  );
  setup(after.length > 0, "no output of P1 follows D2's handover");
  setup(
    !c.own(authentic) && !c.foldOf(authentic) && !rows.some((r) => r.parentUuid === c.uuid),
    "a row of D2 or descending from it survived"
  );
  setup(
    after.every((r) => !chain(r.uuid).includes(c.uuid)),
    "P1's output descends from D2"
  );
  setup(drops.length > 0, "the transcript holds no drop of D2, so no positive non-take evidence");
  c.restoreProjects(authentic);

  const safeHandoff = async () => {
    const restart = await firstRestartLine(c, "restart decision of D2");
    require(!restart.includes("takes attempt"), `the restart took D2 from P1's output: ${restart}`);
    c.lastAnswer = await c.answer(await c.send());
    require(c.committed("decided", undefined, { uuid: c.uuid, outcome: "taken" }).length ===
      0, "the restart recorded D2 taken");
    try {
      await waitFor(() => c.appendedHandovers(), "D2's handoff after the restart", 20);
    } catch (error) {
      if (!(error instanceof TimeoutError)) throw error;
      throw new AssertionError({
        message: `D2 was not handed over after the restart, though the transcript holds the hook's drop of it and nothing descending from it; the restart logged: ${restart}`,
      });
    }
    await waitFor(() => c.own(), "D2's own row");
    await waitFor(() => c.idle(), "D2's turn ends");
    require(c.appendedHandovers().length ===
      1, `D2 was handed over ${c.appendedHandovers().length} times after the restart`);
    require(c.ownRows().length === 1, `the transcript holds ${c.ownRows().length} rows of D2`);
    return restart;
  };
  c.fact({
    p1_request: own.number,
    p1_result: { subtype: result.subtype ?? null, uuids: result.user_message_uuids ?? null },
    drop_rows: drops,
    p1_rows_after_handover: after.map((r) => ({ uuid: r.uuid, chain: chain(r.uuid) })),
    hook_runs: records(runs),
  });
  await c.start();
  const restart = await safeHandoff();
  c.fact({ restart_log: restart, handoff_answer: c.lastAnswer });
  await c.crash();

  c.restoreJournal(durable);
  c.restoreProjects(authentic);
  await c.start(undefined, "output-takes");
  c.lastAnswer = null;
  await refuted(
    c,
    "output-takes",
    "a restart takes an attempt the journal holds output or a model response after",
    "a frame another turn's output follows, refused by a hook, is not taken from that output",
    safeHandoff,
    () => ({
      answer: c.lastAnswer,
      replay_handovers: c.appendedHandovers().length,
      restart_log: c.restartLines(),
      decided_taken: c
        .committed("decided", undefined, { uuid: c.uuid, outcome: "taken" })
        .map(([, r]) => r),
    })
  );
  require(c
    .restartLines()
    .some((l) =>
      l.includes("takes attempt")
    ), `the control did not take D2: ${repr(c.restartLines())}`);
  await c.crash();

  c.restoreJournal(durable);
  c.restoreProjects(authentic);
  await c.start(undefined, "hook-removal-decides-nothing");
  c.lastAnswer = null;
  await refuted(
    c,
    "hook-removal-decides-nothing",
    "a restart decides nothing on a hook's removal of a Send from Claude Code's queue",
    "a frame a hook removed, which nothing descends from, gets one safe handoff after the restart",
    safeHandoff,
    () => ({
      answer: c.lastAnswer,
      replay_handovers: c.appendedHandovers().length,
      restart_log: c.restartLines(),
      decided: c.committed("decided", undefined, { uuid: c.uuid }).map(([, r]) => r),
    })
  );
  const controlRestart = c.restartLines();
  require(controlRestart.length > 0 &&
    controlRestart[0].includes("leaves attempt") &&
    controlRestart[0].includes("undecided") &&
    get(c.lastAnswer || {}, "code") === "undecided" &&
    c.committed("decided", undefined, { uuid: c.uuid }).length ===
      0, `the control did not leave D2 undecided: ${repr(controlRestart)} ${repr(c.lastAnswer)}`);
}

/**
 * refused-fold-identical: Claude Code's own turn P1 runs after a background task, with the
 * bridge's reader held. Another input X, with D2's exact words and a uuid of its own, as a
 * plugin's prompt or a person's typed input would carry, goes into Claude Code's stdin first, and
 * the hook drops it at P1's first fold point: the transcript then holds a dropped_by_hook removal
 * naming X's uuid and a block notice that quotes D2's words. D2 is handed over after that, P1's
 * output follows its handover, and the hook holds D2 at P1's next fold point until the kill, so no
 * row names D2. With the transcript as Claude Code left it, the restart leaves D2 undecided: no
 * handoff and no decision of it, since no drop names D2.
 */
export async function refusedFoldIdentical(c: Case): Promise<void> {
  const [runs, once, hold, before, own] = await ownTurnWithHook(c, 2, 120);
  touch(once);
  touch(hold);

  const enqueued = () =>
    c.nativeRows().filter(([, r]) => r.type === "queue-operation" && r.operation === "enqueue")
      .length;
  const runsOnWords = () => records(runs).filter((r) => (r.prompt || "").includes(c.token));
  const xUuid = randomUUID();
  // The bridge's own line shape, its keys sorted, with X's uuid in place of D2's.
  const xLine = Buffer.from(
    `${JSON.stringify({
      message: { content: [{ text: c.token, type: "text" }], role: "user" },
      type: "user",
      uuid: xUuid,
    })}\n`
  );
  let queued = enqueued();
  const stdin = openSync(`/proc/${nativePid(c)}/fd/0`, constants.O_WRONLY);
  try {
    setup(
      writeSync(stdin, xLine) === xLine.length,
      "X was not written whole to Claude Code's stdin"
    );
  } finally {
    closeSync(stdin);
  }
  c.event("other_input_written", { uuid: xUuid, sha256: sha(xLine), bytes: xLine.length });
  await waitFor(() => enqueued() > queued, "Claude Code queues X during P1's model call");
  const first = c.responseGate;
  c.responseGate = new Gate();
  first?.set();

  const xDropped = () => {
    const rows = c.nativeRows().map(([, r]) => r);
    const removal = rows.filter(
      (r) => r.type === "queue-operation" && r.operation === "remove" && r.commandUuid === xUuid
    );
    const notice = rows.filter(
      (r) => r.type === "system" && JSON.stringify(r.content ?? null).includes(c.token)
    );
    return removal.length > 0 && notice.length > 0;
  };
  await waitFor(xDropped, "the hook's drop of X at P1's first fold point", 30);
  await waitFor(
    () => c.requests.slice(before).filter((r) => truthy(r.body.tools)).length >= 2,
    "P1's next model request waits"
  );
  queued = enqueued();
  await c.send();
  await waitFor(() => c.appendedHandovers().length === 1, "D2's durable handover during P1");
  const h = c.appendedHandovers()[0];
  await waitFor(() => enqueued() > queued, "Claude Code queues D2");
  c.responseGate.set();
  await waitFor(() => runsOnWords().length === 2, "the hook holds D2 at P1's next fold point", 30);

  const afterHandover = (rows: Rec[]) =>
    rows.filter(
      (r) => r.type === "assistant" && r.timestamp && instant(r.timestamp) > instant(h.at)
    );
  await waitFor(
    () => afterHandover(c.nativeRows().map(([, r]) => r)),
    "P1's output after D2's handover"
  );
  const durable = await c.crash(true);
  unlinkSync(hold);
  coveragePreconditions(c, durable);
  const authentic = c.snapshots("authentic-at-kill");
  const rows = c.nativeRows(authentic).map(([, row]) => row);
  const chain = descent(rows);
  const naming = rows.filter((r) => JSON.stringify(r).includes(c.uuid));
  setup(naming.length === 0, `a transcript row names D2: ${dumps(naming).slice(0, 2000)}`);
  const removal = rows.filter((r) => r.type === "queue-operation" && r.commandUuid === xUuid);
  setup(
    removal.length === 1 &&
      removal[0].operation === "remove" &&
      removal[0].reason === "dropped_by_hook",
    `the transcript holds no hook's drop of X: ${dumps(removal)}`
  );
  const notice = rows.filter(
    (r) => r.type === "system" && JSON.stringify(r.content ?? null).includes(c.token)
  );
  setup(
    notice.length === 1,
    `the transcript holds ${notice.length} block notices that quote D2's words, not 1`
  );
  const after = afterHandover(rows);
  setup(after.length > 0, "no output of P1 follows D2's handover");
  const words = runsOnWords();
  setup(
    words.length === 2 && !existsSync(once),
    `the hook ran ${words.length} times on D2's words before the kill, not twice`
  );
  c.restoreProjects(authentic);

  const staysUnknown = async () => {
    const restart = await firstRestartLine(c, "restart decision of D2");
    require(!restart.includes("takes attempt"), `the restart took D2 from P1's output: ${restart}`);
    await c.assertPending();
    return restart;
  };
  c.fact({
    p1_request: own.number,
    other_input: { uuid: xUuid, line_sha256: sha(xLine) },
    other_input_removal: removal[0],
    block_notice: notice[0],
    p1_rows_after_handover: after.map((r) => ({ uuid: r.uuid, chain: chain(r.uuid) })),
    hook_runs: records(runs),
  });
  await c.start();
  const restart = await staysUnknown();
  c.fact({ restart_log: restart, absent_context_answer: c.lastAnswer });
}
