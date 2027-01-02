import assert from "node:assert/strict";
import { createHash, randomUUID } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { renderInbound } from "../../../packages/envoy-client/src/delivery";
import { owned, type ProcessInfo, signal, killOwned } from "./host-records-codex-process";
import { type DispatchGate, openDispatchGate } from "./host-records-dispatch-gate";
import type { PiHost } from "./host-records-pi-host";
import { piEntries, piRecords, piRows, piTag } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { DeadlineError, type Json, Refusal, record, rowText, until } from "./host-records-runtime";

const ATTEMPT = "envoy-dispatch-handled-attempt";
const TAKEN = "envoy-dispatch-message-taken";
const COMMAND = "envoy-dispatch-command-receipt";
const TAKE_MS = 8_000; // The real old plugin gives up on its accept after 10 seconds.
const STEP_MS = 120_000;
const QUIET_MS = 3_000;
const LOST = "The plain message accepted by old Pi never showed after the upgrade";
const RAN = "The command accepted by old Pi ran after the upgrade";

type Storage = "file" | "sql";
type Mode = "steer" | "aside";
type Kind = "plain" | "command";
interface Run {
  readonly scenarios: PiScenarios;
  readonly host: PiHost;
  readonly gate: DispatchGate;
  readonly dir: string;
  readonly mode: Mode;
  readonly kind: Kind;
}
interface Sent {
  readonly id: string;
  readonly words: string;
  readonly body: string;
  readonly mark?: string;
  readonly delivery: Json;
}
interface Cut extends Sent {
  readonly journal: string;
  readonly journalPath: string;
  readonly oldPid: number;
}
interface Fault { readonly code: string; readonly text: string }
interface ModeResult {
  readonly faults: Fault[];
  readonly refusals: string[];
}

function writeJson(path: string, value: unknown): void {
  writeFileSync(path, `${JSON.stringify(value, null, 2)}\n`, { mode: 0o600 });
}
function premise(value: unknown, text: string): asserts value {
  if (!value) throw new Refusal(text);
}
const processesOf = (host: PiHost): ProcessInfo[] =>
  owned((environment) => environment.includes(`HOST_RECORDS_RUN=${host.run}`));
const rowsWith = (journal: string, host: PiHost, words: string): Json[] =>
  piRows(journal, host.id).filter((row) => rowText(row).includes(words));
const custom = (journal: string, type: string, id: string): Json[] =>
  piEntries(journal).filter((row) =>
    row.type === "custom" && row.customType === type && row.data?.message_id === id
  );
const journalPath = (host: PiHost): Promise<string> => host.storage === "sql"
  ? host.sqlTranscriptPath()
  : Promise.resolve(host.journalFile() ?? "");

/** Reads only the actual store. In SQL the committed pieces must cover the journal without a hole. */
async function stored(run: Run, label: string): Promise<string> {
  const { host, dir } = run;
  let journal: string;
  if (host.storage === "file") journal = await host.journal();
  else {
    const path = await host.sqlTranscriptPath();
    const escaped = path.replaceAll("'", "''");
    const pieces = await host.sql(
      `select row_to_json(t) from (select kind,start_offset,byte_len,content from (select 0 kind,0::bigint start_offset,byte_len,content from public.omp_session_files where path='${escaped}' union all select 1,start_offset,null,content from public.omp_session_files_parts where path='${escaped}') p order by kind,start_offset) t`
    );
    let bytes = 0;
    for (const piece of pieces) {
      assert.equal(Number(piece.start_offset), bytes, "The SQL journal has a hole or an overlap");
      bytes += Buffer.byteLength(piece.content);
    }
    assert(pieces.length > 0, "The SQL store holds no journal");
    assert.equal(Number(pieces[0].byte_len), bytes, "The SQL journal's byte_len does not match its stored pieces");
    writeJson(join(dir, `${label}-sql-pieces.json`), { path, bytes, pieces });
    journal = pieces.map(({ content }) => content).join("");
  }
  writeFileSync(join(dir, `${label}-journal.jsonl`), journal, { mode: 0o600 });
  return journal;
}

async function idle(host: PiHost): Promise<Json> {
  return until("Pi to finish the preceding turn", async () => {
    const state = await host.state();
    return state.settled === true && state.streaming === false && state.queued === 0
      ? state : undefined;
  }, STEP_MS);
}

async function send(run: Run, body: string, words = body, mark?: string): Promise<Sent> {
  const { id, delivery } = await run.scenarios.personMail(run.host, body, run.mode, words);
  const subject = [delivery.headers["Envoy-Subject"]].flat()[0];
  const rendered = renderInbound(delivery.data, run.host.id, subject);
  premise(rendered.envelope?.source === "dispatch", "The real person frame is not from Dispatch");
  premise(rendered.dispatchActor?.kind === "user", "Dispatch did not attribute the frame to a person");
  premise(rendered.delivery?.resource === "message" && rendered.delivery.id === id &&
    rendered.delivery.attempt === 1 && rendered.delivery.mode === run.mode,
  "The real frame is not attempt 1 of this person's direct message in the requested mode");
  return { id, body, words, mark, delivery };
}

function deliveriesOf(run: Run, sent: Sent, floor = 0): Json[] {
  return run.scenarios.relay.deliveries.slice(floor).filter((frame) => {
    if (frame.session !== run.host.id) return false;
    const subject = [frame.headers["Envoy-Subject"]].flat()[0];
    const rendered = renderInbound(frame.data, run.host.id, subject);
    const delivery = rendered.delivery ?? rendered.rejectedDelivery;
    return rendered.envelope?.source === "dispatch" && delivery?.resource === "message" &&
      delivery.id === sent.id && delivery.attempt === 1;
  });
}

function settledCopy(run: Run, sent: Sent, floor: number, ms = STEP_MS): Promise<Json> {
  const { relay } = run.scenarios;
  return until("the upgraded Pi to settle a copy of the exact accepted message and attempt", () => {
    if (relay.answered(run.host.id, sent.id, floor) === undefined) return undefined;
    return deliveriesOf(run, sent, floor).find((frame) =>
      relay.answers(frame).some(({ data }) => data === "done")
    );
  }, ms);
}

/** Missing legacy notes matter only after old Pi has demonstrated that it writes them. */
async function warmUp(run: Run): Promise<void> {
  const { scenarios, host, kind } = run;
  const person = await send(run, piTag("accepted-upgrade-base-person"));
  await scenarios.shown(host, person.words);
  await scenarios.relay.done(person.delivery);
  await until("old Pi's actual attempt and durable take marker", async () => {
    const journal = await host.journal();
    const attempted = custom(journal, ATTEMPT, person.id).some(({ data }) => data.attempt === 1);
    const noted = custom(journal, TAKEN, person.id).some(({ data }) => data.session_id === host.id) ||
      rowsWith(journal, host, person.words).some(({ entry }) =>
        entry.message?.tag === person.id || entry.tag === person.id
      );
    return attempted && noted ? true : undefined;
  }, STEP_MS);
  let command: Sent | undefined;
  let told: Json | undefined;
  let ran: number | undefined;
  if (kind === "command") {
    const mark = randomUUID();
    command = await send(run, scenarios.door.command(mark), mark, mark);
    await scenarios.relay.done(command.delivery);
    told = await scenarios.told(host, command.id);
    ran = scenarios.door.ran(mark);
    premise(ran === 1 && told.attempts[0]?.command_outcome === "ran",
      "Old Pi did not execute the real healthy ! command, so the command cut has no premise");
    await until("old Pi's actual answered command receipt", async () =>
      custom(await host.journal(), COMMAND, command!.id).some(({ data }) => data.state === "answered")
        ? true : undefined, STEP_MS);
  }
  await idle(host);
  const journal = await stored(run, "base-warmup");
  premise(piRecords(journal).length === 0, "The supposed old plugin already writes candidate host records");
  writeJson(join(run.dir, "base-warmup.json"), {
    person, command, told, ran,
    attempts: custom(journal, ATTEMPT, person.id), taken: custom(journal, TAKEN, person.id),
    receipts: command === undefined ? [] : custom(journal, COMMAND, command.id),
    state: await host.state(),
  });
}

/** Stops the whole run-owned process tree, not only the wrapper or its main thread. */
function freezeWhole(host: PiHost): Promise<ProcessInfo[]> {
  return until("every old Pi process to stand still", () => {
    const found = processesOf(host);
    const moving = found.filter(({ state }) => state !== "T");
    for (const { pid } of moving) signal(pid, "SIGSTOP");
    return found.length > 0 && moving.length === 0 ? found : undefined;
  }, 3_000);
}

const acceptedBy = (host: PiHost, attempt: Json | undefined): boolean =>
  attempt?.attempt === 1 && attempt.accepted_as === "user_turn" &&
  attempt.accepted_at != null && attempt.session_id === host.id && attempt.withdrawn_at == null;

/** Does not contact the frozen host. Dispatch and the durable journal remain independent witnesses. */
async function cutSeen(run: Run, sent: Sent, label: string): Promise<Json> {
  const { host, scenarios, gate } = run;
  const journal = await stored(run, label);
  const thread = await scenarios.relay.messageThread(sent.id);
  return {
    at: Date.now(), journal, journalPath: await journalPath(host),
    attempts: thread.message?.deliveries ?? [], told: await scenarios.told(host, sent.id),
    asks: gate.acceptReads.filter(({ message }) => message === sent.id).map((ask) => ({ ...ask })),
    legacyAttempts: custom(journal, ATTEMPT, sent.id),
    taken: custom(journal, TAKEN, sent.id), receipts: custom(journal, COMMAND, sent.id),
    tagged: piEntries(journal).filter((entry) => entry.message?.tag === sent.id || entry.tag === sent.id),
    records: piRecords(journal).filter(({ payload }) => payload?.identity?.person?.id === sent.id),
    rows: rowsWith(journal, host, sent.words),
    modelRequests: scenarios.door.requests(sent.words).length,
    ran: sent.mark === undefined ? undefined : scenarios.door.ran(sent.mark),
    deliveries: deliveriesOf(run, sent).map((frame) => ({ frame, answers: scenarios.relay.answers(frame) })),
  };
}

function missingCut(run: Run, sent: Sent, seen: Json): string[] {
  const { host, mode } = run;
  const [ask, ...extra] = seen.asks;
  const checks: readonly (readonly [unknown, string])[] = [
    [ask !== undefined && extra.length === 0 && ask.method === "POST" &&
      ask.path.endsWith("/deliveries/1/accept"), "old Pi did not make exactly one accept for attempt 1"],
    [ask?.status === 200 && ask.endedAt !== undefined, "the complete real HTTP 200 answer was not buffered"],
    [acceptedBy(host, ask?.answer) && ask?.answer.message_id === sent.id &&
      ask.answer.body === sent.body && ask.answer.delivery === mode,
    "Dispatch's real answer does not accept these words and this exact session/attempt as a user turn"],
    [seen.attempts.length === 1 && acceptedBy(host, seen.attempts[0]),
      "Dispatch's stored attempt does not independently confirm that acceptance"],
    [seen.legacyAttempts.length === 1 && seen.legacyAttempts[0].data.attempt === 1,
      "the early legacy attempt key is not present exactly once in the real journal"],
    [seen.taken.length === 0 && seen.tagged.length === 0 && seen.receipts.length === 0,
      "old Pi already wrote a taken note, tagged row, or command receipt"],
    [seen.records.length === 0 && piRecords(seen.journal).length === 0,
      "the old journal already has candidate host records"],
    [seen.rows.length === 0 && !seen.journal.includes(sent.words), "the journal already contains the words"],
    [seen.modelRequests === 0, "the model already received the words"],
    [sent.mark === undefined || seen.ran === 0, "the old command already ran"],
    [seen.told.replies.length === 0, "Dispatch already holds an answer to the message"],
    [seen.deliveries.length > 0 && seen.deliveries.every(({ answers }: Json) =>
      !answers.some(({ data }: Json) => data === "done" || data === "nak")),
    "a relay copy of the exact message and attempt was already settled, or its capture is missing"],
  ];
  return checks.flatMap(([holds, text]) => holds ? [] : [text]);
}

/** The HTTP route is opened only after every old process is dead and the killed-store view is captured. */
async function cut(run: Run): Promise<Cut> {
  const { scenarios, host, gate, dir, kind } = run;
  const before = await host.state();
  gate.become("answers-accepts-late");
  const mark = kind === "command" ? randomUUID() : undefined;
  const body = mark === undefined ? piTag("old-accepted-plain") : scenarios.door.command(mark);
  const sent = await send(run, body, mark ?? body, mark);
  const ask = await until("Dispatch's complete acceptance and old Pi's early durable attempt key", async () => {
    const answer = gate.acceptReads.find(({ message, endedAt }) => message === sent.id && endedAt !== undefined);
    if (answer === undefined) return undefined;
    return custom(await host.journal(), ATTEMPT, sent.id).some(({ data }) => data.attempt === 1)
      ? answer : undefined;
  }, TAKE_MS);
  const missed: string[] = [];
  let frozen: Json = {};
  let processes: ProcessInfo[] = [];
  let stoppedAt = 0;
  try {
    processes = await freezeWhole(host);
    stoppedAt = Date.now();
    frozen = await cutSeen(run, sent, "frozen-old");
    missed.push(...missingCut(run, sent, frozen));
    const pi = processes.find(({ pid }) => pid === before.pid);
    if (!pi?.argv.includes(scenarios.rig.basePlugin!))
      missed.push("the frozen Pi process was not running the real packed main plugin");
    if (!processes.some(({ pid }) => pid === before.wrapperPid))
      missed.push("the Pi wrapper was not included in the stopped tree");
    if (stoppedAt - ask.at >= 10_000)
      missed.push("old Pi's 10-second acceptance wait had already ended before SIGSTOP");
    writeJson(join(dir, "accepted-before-note.json"), {
      complete: false, base: scenarios.selection.base, basePin: scenarios.rig.baseOmpPin, ...sent, before, stoppedAt, processes,
      gateHeld: "answers-accepts-late", frozen, missed,
    });
  } finally {
    await killOwned((environment) => environment.includes(`HOST_RECORDS_RUN=${host.run}`),
      join(dir, "old-process-kill.jsonl"));
    await host.kill();
  }
  const killedAt = Date.now();
  const killed = await cutSeen(run, sent, "killed-old");
  missed.push(...missingCut(run, sent, killed).map((text) => `after SIGKILL: ${text}`));
  if (processesOf(host).length !== 0) missed.push("an old process remains alive");
  if (frozen.journalPath !== killed.journalPath) missed.push("the real journal path changed at the cut");
  writeJson(join(dir, "accepted-before-note.json"), {
    complete: missed.length === 0, base: scenarios.selection.base, basePin: scenarios.rig.baseOmpPin, ...sent, before,
    stoppedAt, killedAt, processes, gateHeldUntilAfter: killedAt,
    frozen, killed, missed, fabricatedJournalState: false,
  });
  premise(missed.length === 0, `The real accepted-before-note cut was not reached: ${missed.join("; ")}`);
  gate.become("open");
  record(join(dir, "cut-route-open.jsonl"), { at: Date.now(), killedAt, survivingOldProcesses: 0 });
  return { ...sent, journal: killed.journal, journalPath: killed.journalPath, oldPid: before.pid };
}

/** A row pointer must name the one saved user/card entry and a receipt covering that entry. */
function pointsTo(completion: Json, row: Json | undefined, entries: Json[], session: string): boolean {
  const effect = completion.payload?.outcome?.effect;
  const reference = effect?.row;
  const at = entries.findIndex(({ id }) => id === row?.entry.id);
  const frontier = effect?.receipt?.frontier;
  const through = entries.findIndex(({ id }) => id === frontier?.entryId);
  return row !== undefined && effect?.kind === "conversation" && at >= 0 &&
    reference?.location?.kind === "entry" && reference.location.entryId === row.entry.id &&
    reference.binding?.sessionId === session && reference.binding.journalId === completion.journalId &&
    reference.journal?.journalId === completion.journalId &&
    reference.journal.incarnation === completion.journalId &&
    effect.receipt?.binding?.sessionId === session &&
    effect.receipt.binding.journalId === completion.journalId &&
    effect.receipt.journal?.journalId === completion.journalId &&
    effect.receipt.journal.incarnation === completion.journalId &&
    frontier?.kind === "entry" && through >= at &&
    frontier.ordinal - reference.location.ordinal === through - at;
}

async function outcome(run: Run, sent: Cut, label: string): Promise<Json> {
  const { scenarios, host, dir } = run;
  const journal = await stored(run, label);
  const records = [...new Map(piRecords(journal).map((row) => [row.id as string, row])).values()];
  const initialization = records.findIndex(({ kind }) => kind === "initialization");
  const own = records.filter(({ payload }) => payload?.identity?.person?.id === sent.id);
  const rows = rowsWith(journal, host, sent.words);
  const completions = own.filter(({ kind }) => kind === "completion");
  const seen = {
    at: Date.now(), session: host.id, storage: host.storage, kind: run.kind, mode: run.mode,
    journalPath: await journalPath(host), keepsOldPrefix: journal.startsWith(sent.journal),
    rows, shownAs: rows.map(({ card }) => card ? "card" : "own words"), completions,
    pointers: completions.map((completion) => pointsTo(completion, rows[0], piEntries(journal), host.id)),
    initialization: records[initialization] ?? null,
    takeover: records.slice(0, initialization + 1).filter(({ payload }) => payload?.identity?.person?.id === sent.id),
    attempts: (await scenarios.relay.messageThread(sent.id)).message?.deliveries ?? [],
    told: await scenarios.told(host, sent.id),
    modelRequests: scenarios.door.requests(sent.words).length,
    ran: sent.mark === undefined ? undefined : scenarios.door.ran(sent.mark),
  };
  writeJson(join(dir, `${label}.json`), seen);
  return seen;
}

function faultsOf(run: Run, sent: Cut, seen: Json): Fault[] {
  const faults: Fault[] = [];
  const add = (holds: unknown, code: string, text: string): void => {
    if (!holds) faults.push({ code, text });
  };
  add(seen.journalPath === sent.journalPath && seen.keepsOldPrefix, "journal", "The upgrade did not keep the actual old journal unchanged as its prefix");
  add(seen.attempts.length === 1 && acceptedBy(run.host, seen.attempts[0]), "dispatch", "Dispatch no longer holds the one accepted attempt of this exact session");
  add(seen.initialization !== null && seen.takeover.length > 0 &&
    seen.takeover.every(({ kind, payload }: Json) =>
      kind === "acceptance-attempt" && payload.identity.person.attempt === 1),
    "takeover", "The real attempt-only legacy state was not imported as attempts alone");
  add(seen.completions.length === 1 && seen.completions[0].payload.confirmation === "confirmed" &&
    seen.completions[0].sessionId === run.host.id &&
    seen.completions[0].payload.identity.person.resource === "message" &&
    seen.completions[0].payload.identity.person.attempt === 1 &&
    seen.completions[0].payload.identity.person.mode === run.mode,
  "completion", "The message has no single confirmed completion for its exact original attempt");
  if (run.kind === "plain") {
    add(seen.rows.length > 0, "missing", LOST);
    add(seen.rows.length <= 1, "repeated", `The plain message showed ${seen.rows.length} times`);
    add(seen.pointers.length === 1 && seen.pointers[0], "pointer", "The confirmed completion does not name the one durable row and its covering receipt");
    add(seen.completions[0]?.payload.outcome.kind === "conversation" && seen.completions[0].payload.outcome.shown === true,
      "effect", "The plain message's completion is not a shown conversation effect");
    add(!seen.told.replies.some((reply: string) => /not known|unknown/i.test(reply)),
      "plain-answer", "Dispatch incorrectly tells the person that the shown plain message has an unknown command result");
  } else {
    add(seen.ran === 0, "ran", RAN);
    add(seen.rows.length === 0 && seen.modelRequests === 0, "command-card", "The old accepted command was shown as a card or as the person's words");
    const answer = seen.completions[0]?.payload.outcome;
    add(answer?.kind === "answered-command" && answer.shown === false &&
      answer.answer?.id === sent.id && answer.answer.attempt === 1 &&
      answer.answer.resource === "message" && answer.answer.commandOutcome === "not-known",
    "answer-pointer", "The command's durable completion does not point to the not-known answer of this exact attempt");
    add(seen.told.replies.length === 1 &&
      /not known|unknown/i.test(seen.told.replies[0] ?? "") &&
      seen.told.attempts.every(({ command_outcome }: Json) => command_outcome == null),
    "not-known", "Dispatch does not hold one reply saying the result is not known for the exact attempt without claiming a known result");
  }
  return faults;
}

/** Proves the upgraded session is healthy; a broken shell or silent session cannot explain zero effect. */
async function healthyCompanion(run: Run): Promise<void> {
  const { scenarios, host, dir, kind } = run;
  if (kind === "command") {
    const mark = randomUUID();
    const sent = await send(run, scenarios.door.command(mark), mark, mark);
    await scenarios.relay.done(sent.delivery);
    const completion = await scenarios.committed(host, sent.delivery);
    const told = await scenarios.told(host, sent.id);
    const ran = scenarios.door.ran(mark);
    writeJson(join(dir, "healthy-command.json"), { ...sent, ran, told, completion });
    assert.equal(ran, 1, "The fresh healthy ! companion did not execute exactly once; target zero is not qualified");
    assert.equal(told.attempts.length, 1, "The healthy ! companion has more than one attempt");
    assert.equal(told.attempts[0].command_outcome, "ran", "Dispatch did not confirm that the healthy companion ran");
    assert.equal(told.replies.length, 1, "Dispatch does not hold one answer for the healthy companion");
    assert(!told.replies.some((reply: string) => /not known|unknown/i.test(reply)),
      "Dispatch incorrectly says the fresh command's known result is unknown");
    await idle(host);
  }
  const words = piTag("accepted-upgrade-healthy-plain");
  const person = await send(run, words);
  await scenarios.shown(host, words);
  await scenarios.relay.done(person.delivery);
  const completion = await scenarios.committed(host, person.delivery);
  const told = await scenarios.told(host, person.id);
  writeJson(join(dir, "healthy-plain.json"), {
    ...person, rows: await scenarios.rows(host, words), told, completion, state: await idle(host),
  });
  assert(!told.replies.some((reply: string) => /not known|unknown/i.test(reply)),
    "Dispatch incorrectly gives the healthy plain message an unknown command result");
}

async function upgraded(run: Run, sent: Cut): Promise<ModeResult> {
  const { scenarios, host, dir } = run;
  const faults: Fault[] = [];
  const refusals: string[] = [];
  const next = "head" as const;
  const floor = scenarios.relay.deliveries.length;
  const step = async (name: string, work: () => Promise<void>): Promise<void> => {
    try { await work(); }
    catch (error) {
      if (error instanceof Refusal) {
        refusals.push(`${name}: ${error}`);
        if (faults.length === 0) {
          writeJson(join(dir, "upgrade-verdict.json"), {
            next, kind: run.kind, mode: run.mode, storage: host.storage, faults, refusals,
            verdict: "REFUSED",
          });
          throw error;
        }
      } else faults.push({ code: name, text: `${name}: ${error}` });
    }
  };
  await scenarios.changeBuild(host, next);
  const state = await host.state();
  premise(String(state.omp).includes(scenarios.rig.ompPin.split("-")[0]!),
    `The upgraded session does not run on the head's Oh My Pi: ${state.omp}`);
  assert.equal(state.session, host.id, "The upgrade opened another session");
  assert.notEqual(state.pid, sent.oldPid, "The upgrade did not start a new Pi process");
  await step("settlement", async () => {
    // Prefer the listener's returned frame. An unchanged driver copy is a recorded fallback.
    let returned: Json | undefined;
    try {
      returned = await settledCopy(run, sent, floor, 90_000);
    } catch (error) {
      if (!(error instanceof DeadlineError)) throw error;
    }
    const isHandedByTheDriver = returned === undefined;
    returned ??= await scenarios.relay.redeliver(sent.delivery);
    const evidence = { isHandedByTheDriver, original: sent.delivery, returned };
    writeJson(join(dir, "returned-frame.json"), evidence);
    const answered = await settledCopy(run, sent, floor);
    writeJson(join(dir, "returned-frame.json"), { ...evidence, answered });
  });
  await Bun.sleep(QUIET_MS);
  const first = await outcome(run, sent, "upgraded");
  faults.push(...faultsOf(run, sent, first));
  await step("healthy-companion", () => healthyCompanion(run));
  await step("restart-replay", async () => {
    const restarted = scenarios.relay.deliveries.length;
    await scenarios.changeBuild(host, next);
    await scenarios.relay.redeliver(sent.delivery);
    await settledCopy(run, sent, restarted);
    await scenarios.relay.replay(sent.delivery);
    await idle(host);
    await Bun.sleep(QUIET_MS);
    const last = await outcome(run, sent, "restarted-and-replayed");
    faults.push(...faultsOf(run, sent, last));
    assert.deepEqual(last.rows.map(({ uuid }: Json) => uuid), first.rows.map(({ uuid }: Json) => uuid),
      "A restart or an exact replay added or replaced the message's row");
    assert.deepEqual(last.completions.map(({ id }: Json) => id), first.completions.map(({ id }: Json) => id),
      "A restart or an exact replay added or replaced its completion");
    assert.deepEqual(last.told.replies, first.told.replies, "A restart or an exact replay answered the attempt twice");
  });
  const copies = deliveriesOf(run, sent, floor);
  if (copies.some(({ data }) => data !== sent.delivery.data))
    faults.push({ code: "envelope", text: "A returned copy changed the original Dispatch envelope" });
  writeJson(join(dir, "upgrade-verdict.json"), {
    next, kind: run.kind, mode: run.mode, storage: host.storage, faults, refusals,
    verdict: faults.length > 0 ? "FAIL" : "PASS",
    recoverySource: "exact-original-envelope-and-stream-position",
    copies: copies.map((copy) => ({ ...copy, answers: scenarios.relay.answers(copy) })),
  });
  return { faults, refusals };
}

async function inMode(scenarios: PiScenarios, dir: string, storage: Storage, kind: Kind, mode: Mode): Promise<ModeResult> {
  const gate = await openDispatchGate(scenarios.rig, scenarios.selection.placement, dir);
  const host = scenarios.pi(dir, { storage, tools: ["bash"] });
  const run: Run = { scenarios, host, gate, dir, mode, kind };
  host.reachDispatchBy(gate);
  let failure: unknown;
  try {
    let sent: Cut;
    try {
      await host.start(false, scenarios.rig.basePlugin);
      writeJson(join(dir, "old-release.json"), {
        base: scenarios.selection.base, basePin: scenarios.rig.baseOmpPin, rigPin: scenarios.rig.ompPin,
        plugin: scenarios.rig.basePlugin,
        pluginSha256: createHash("sha256").update(readFileSync(scenarios.rig.basePlugin!)).digest("hex"),
        program: scenarios.rig.baseOmp,
        programSha256: createHash("sha256").update(readFileSync(scenarios.rig.baseOmp!)).digest("hex"),
        launch: host.launch(false, scenarios.rig.basePlugin), state: await host.state(),
      });
      const { omp } = await host.state();
      premise(String(omp).includes(scenarios.rig.baseOmpPin!.split("-")[0]!),
        `The old session does not run on the base's Oh My Pi: ${omp}`);
      await warmUp(run);
      sent = await cut(run);
    } catch (error) {
      throw error instanceof Refusal ? error : new Refusal(`The real old-release cut was not reached: ${error}`, { cause: error });
    }
    return await upgraded(run, sent);
  } catch (error) {
    failure = error;
    throw error;
  } finally {
    const errors: unknown[] = [];
    for (const close of [
      () => killOwned((environment) => environment.includes(`HOST_RECORDS_RUN=${host.run}`), join(dir, "final-process-kill.jsonl")),
      () => host.kill(),
    ]) {
      try { await close(); } catch (error) { errors.push(error); }
    }
    gate.close();
    if (errors.length > 0) {
      writeJson(join(dir, "cleanup-errors.json"), errors.map(String));
      if (failure === undefined) throw new Error(`The fixture could not end every process: ${errors.map(String).join("; ")}`);
    }
  }
}

/** Each mode creates a fresh real old-release conversation; no journal or Dispatch row is seeded or rewritten. */
export async function piAcceptedUpgrade(scenarios: PiScenarios, dir: string, storage: Storage, kind: Kind): Promise<void> {
  premise(scenarios.selection.placement === "local" && scenarios.rig.basePlugin && scenarios.rig.baseOmp,
    "Pi accepted-upgrade requires local placement, --base and HOST_RECORDS_BASE_OMP=own");
  const sourcePin = readFileSync(join(scenarios.rig.work, "base-source", ".omp-pin"), "utf8").trim();
  premise(sourcePin === `github:cybermonklabs/oh-my-pi@${scenarios.rig.baseOmpPin}`,
    `The old plugin does not run on the Oh My Pi that its own tree pins: ${sourcePin}`);
  const results: ({ mode: Mode; error?: unknown } & Partial<ModeResult>)[] = [];
  for (const mode of ["steer", "aside"] as const) {
    try { results.push({ mode, ...await inMode(scenarios, join(dir, mode), storage, kind, mode) }); }
    catch (error) { results.push({ mode, error }); }
    const result = results.at(-1)!;
    record(join(dir, "accepted-upgrade-verdicts.jsonl"), {
      ...result, error: result.error === undefined ? undefined : String(result.error),
      refused: result.error instanceof Refusal || (result.refusals?.length ?? 0) > 0,
    });
  }
  const problems = results.flatMap(({ mode, faults = [], refusals = [], error }) => [
    ...faults.map(({ code, text }) => `${mode}/${code}: ${text}`),
    ...refusals.map((text) => `${mode}/refused: ${text}`),
    ...(error === undefined ? [] : [`${mode}: ${error}`]),
  ]);
  if (problems.length === 0) return;
  const refused = results.every(({ faults = [], error }) => faults.length === 0 && (error === undefined || error instanceof Refusal));
  throw refused ? new Refusal(problems.join(" ## ")) : new Error(problems.join(" ## "));
}
