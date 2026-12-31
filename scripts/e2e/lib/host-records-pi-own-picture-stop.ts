import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { jetstreamManager } from "@nats-io/jetstream";
import { renderInbound } from "../../../packages/envoy-client/src/delivery";
import { killOwned, owned, type ProcessInfo, signal } from "./host-records-codex-process";
import { asSetup, premise, reached } from "./host-records-codex-code-mode";
import { type DispatchGate, openDispatchGate } from "./host-records-dispatch-gate";
import type { PiHost } from "./host-records-pi-host";
import { piRecords, piRows, piTag, saysItMayBeARepeat } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import {
  bounded,
  DeadlineError,
  type Json,
  record,
  rowText,
  until,
} from "./host-records-runtime";

const PIXEL =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==";
const RED = "Pi Stop must suppress its own returned picture card durably";
/** The host's own request for a picture ends after 20 seconds. The run refuses before that, so that no such end stands for a Stop. */
const HELD_CARD_LIMIT_MS = 16_000;
/** Dispatch itself waits 5 seconds for the session's answer to a Stop. */
const STOP_ANSWER_MS = 8_000;
const OUTCOME_MS = 5_000;
/** The session waits 1.5 seconds for the save of a Stop. With less time than this, an absent outcome could still be on its way. */
const LEAST_OUTCOME_MS = 2_500;
/** What the evidence of the held picture needs before the gate opens. */
const SNAPSHOT_MS = 3_000;
const COMPANION_MS = 5_000;
const QUIET_MS = 5_000;
const STEP_MS = 60_000;
const RETURN_MS = 120_000;
const STALE_AGE_MS = 61_000;
const STREAM = "ENVOY_NOTIFICATIONS";
const NOT_RUN = /\b(?:did not run|was not (?:run|sent|shown))\b/i;
/** The two ways in which a person's message becomes a turn of the session. */
const MODES = ["steer", "aside"] as const;
/** What the plugin writes into the program's log when Pi has answered that it took a typed input. */
const SUBMITTED = "envoy: typed input submitted";

type PictureRead = DispatchGate["pictureReads"][number];
type StopOutcome = "withdrawn" | "stop-not-known";
type Mode = (typeof MODES)[number];
type History = "submitted" | "never-submitted";
type Step = readonly [name: string, work: () => unknown];

/** The person's message whose picture is held. */
interface Message {
  readonly id: string;
  readonly attempt: number;
  readonly words: string;
  readonly mark: string;
  readonly history: History;
}
interface Run extends Message {
  readonly scenarios: PiScenarios;
  /** The mode of every message that the person sends in the run. */
  readonly mode: Mode;
  readonly host: PiHost;
  readonly gate: DispatchGate;
  readonly dir: string;
  readonly issue: string;
  readonly original: Json;
  readonly returned: Json;
  /** How many deliveries the relay had seen when the first process was dead. */
  readonly frameFloor: number;
  readonly picture: PictureRead;
  readonly busy: string;
  readonly turnId: string;
  readonly queuedAtStart: number;
  readonly firstPid: number;
  readonly resumedPid: number;
  readonly closeWatch: () => void;
}
/** A message that the Stop must leave alone. */
interface Kept {
  readonly kind: "session" | "comment";
  readonly words: string;
  readonly delivery: Json;
}

function writeJson(path: string, value: unknown): void {
  writeFileSync(path, `${JSON.stringify(value, null, 2)}\n`, { mode: 0o600 });
}

/** The mode that the run asks for: a Send, unless the variable names an Aside. An empty value names neither. */
function inputMode(): Mode {
  const asked = process.env.HOST_RECORDS_PI_INPUT_MODE ?? "steer";
  const mode = MODES.find((each) => each === asked);
  premise(
    mode,
    `own-picture-stop needs HOST_RECORDS_PI_INPUT_MODE=steer or HOST_RECORDS_PI_INPUT_MODE=aside, and it is ${JSON.stringify(asked)}`
  );
  return mode;
}

function inputHistory(): History {
  const asked = process.env.HOST_RECORDS_PI_OWN_PICTURE_HISTORY ?? "submitted";
  premise(
    asked === "submitted" || asked === "never-submitted",
    `own-picture-stop needs HOST_RECORDS_PI_OWN_PICTURE_HISTORY=submitted or never-submitted, and it is ${JSON.stringify(asked)}`
  );
  return asked;
}

function personIdentity(host: PiHost, frame: Json, id: string, mode: Mode): Json {
  const subject = [frame.headers?.["Envoy-Subject"]].flat()[0];
  const rendered = renderInbound(frame.data, host.id, subject);
  premise(
    rendered.envelope?.source === "dispatch" && rendered.dispatchActor?.kind === "user",
    "The real frame is not a person's message from Dispatch"
  );
  premise(
    rendered.delivery?.resource === "message" && rendered.delivery.id === id &&
      rendered.delivery.attempt === 1 && rendered.delivery.mode === mode,
    "The real frame is not attempt 1 of this person's direct message in the requested mode"
  );
  return { envelope: rendered.envelope, actor: rendered.dispatchActor, delivery: rendered.delivery };
}

async function mailConsumers({ relay }: PiScenarios, session: string): Promise<Json[]> {
  const { consumers } = await jetstreamManager(relay.connection);
  const found: Json[] = [];
  for await (const each of consumers.list(STREAM)) {
    const { name, created, config, paused, num_ack_pending, num_pending } = each;
    const subjects = config.filter_subjects ?? [config.filter_subject];
    if (config.ack_policy === "none" || !subjects.includes(`notifications.agent.${session}`)) continue;
    found.push({ name, created, paused: paused === true, unanswered: num_ack_pending, pending: num_pending });
  }
  return found;
}

async function freezeWhole(host: PiHost): Promise<ProcessInfo[]> {
  return until("every first Pi process to stand still", () => {
    const found = owned((environment) => environment.includes(`HOST_RECORDS_RUN=${host.run}`));
    const moving = found.filter(({ state }) => state !== "T");
    for (const { pid } of moving) signal(pid, "SIGSTOP");
    return found.length > 0 && moving.length === 0 ? found : undefined;
  }, 3_000);
}

/** What an envelope itself says of the attempt: its number and its mode. */
function deliveryOf(frame: Json): Json {
  const { payload } = JSON.parse(frame.data) as Json;
  return (typeof payload === "string" ? (JSON.parse(payload) as Json) : payload).delivery;
}

function rowsWith(journal: string, host: PiHost, words: string): Json[] {
  return piRows(journal, host.id).filter((row) => rowText(row).includes(words));
}

function recordsOf(journal: string, { id, attempt }: Pick<Message, "id" | "attempt">): Json[] {
  return piRecords(journal).filter(({ payload }) => {
    const person = payload?.identity?.person;
    return person?.id === id && person.attempt === attempt;
  });
}

/**
 * Each time that Pi answered the plugin that it took the person's message as typed input, over all starts of the host.
 * While a turn runs, Pi gives this answer only once the message is in a queue. It is the only sign of an Aside there,
 * since the state that Pi reports counts the waiting Sends alone.
 */
function submissions(host: PiHost, id: string): Json[] {
  return host
    .programLog()
    .split("\n")
    .filter((line) => line.startsWith("{") && line.endsWith("}") && line.includes(SUBMITTED))
    .map((line) => JSON.parse(line) as Json)
    .filter(
      ({ message, messageID, sessionID }) =>
        message === SUBMITTED && messageID === id && sessionID === host.id
    );
}

/** Dispatch's stored state of one attempt, in its own fields. */
function storedAttempt(thread: Json, attempt: number): Json | undefined {
  return (thread.message?.deliveries as Json[] | undefined)?.find((row) => row.attempt === attempt);
}

/** What the session's record and Dispatch's stored attempt each say of the Stop. The second is read as the session itself reads it. */
function outcomeIn(message: Message, journal: string, thread: Json): Json {
  const completion = recordsOf(journal, message).findLast(({ kind }) => kind === "completion");
  const stored = storedAttempt(thread, message.attempt);
  const isNotKnown = stored?.state === "failed" && stored.accepted_at != null;
  return {
    saved: completion?.payload.outcome.kind ?? null,
    confirmation: completion?.payload.confirmation ?? null,
    told: stored?.withdrawn_at != null ? "withdrawn" : isNotKnown ? "stop-not-known" : "untold",
  };
}

/** Whether the record is confirmed and Dispatch reports the fixed outcome for this history. */
function agrees({ saved, confirmation, told }: Json, expected: StopOutcome): boolean {
  return told === expected && saved === expected && confirmation === "confirmed";
}

/** Whether Dispatch tells the person more about a message than a Stop with a not-known outcome can say. */
function claimsToKnow({ attempts, replies }: Json): boolean {
  return (
    attempts.some(
      ({ withdrawn, command_outcome: outcome, error }: Json) =>
        withdrawn === true ||
        ["ran", "refused", "not_sent"].includes(outcome) ||
        NOT_RUN.test(error ?? "")
    ) || replies.some((reply: string) => NOT_RUN.test(reply))
  );
}

function companionEvidence(
  { scenarios, host }: Run,
  journal: string,
  kept: readonly Kept[]
): Json[] {
  return kept.map((item) => ({
    ...item,
    answers: scenarios.relay.answers(item.delivery),
    rows: rowsWith(journal, host, item.words),
  }));
}

/** The journal as the store holds it. For SQL its pieces are kept too, and they must cover it without a gap. */
async function storedJournal({ host, dir }: Pick<Run, "host" | "dir">, name: string): Promise<string> {
  if (host.storage === "file") return host.journal();
  const path = await host.sqlTranscriptPath();
  const quoted = `'${path.replaceAll("'", "''")}'`;
  const rows = await host.sql(
    `select row_to_json(t) from (select kind,start_offset,content from (select 0 kind,0::bigint start_offset,content from public.omp_session_files where path=${quoted} union all select 1,start_offset,content from public.omp_session_files_parts where path=${quoted}) p order by kind,start_offset) t`
  );
  let bytes = 0;
  for (const row of rows) {
    assert.equal(
      Number(row.start_offset),
      bytes,
      "The SQL journal has a missing or overlapping part"
    );
    bytes += Buffer.byteLength(row.content);
  }
  assert(rows.length > 0, "The SQL capture holds no session journal");
  writeJson(join(dir, `${name}-sql-rows.json`), { path, bytes, rows });
  return rows.map(({ content }) => content).join("");
}

async function snapshot(run: Run, name: string, kept: readonly Kept[] = []): Promise<Json> {
  const { scenarios, host, gate, dir, mode, id, attempt, words, mark } = run;
  const { relay, door } = scenarios;
  const journal = await storedJournal(run, name);
  const [thread, told, state] = await Promise.all([
    relay.messageThread(id),
    scenarios.told(host, id),
    host.state(),
  ]);
  const seen = {
    at: Date.now(),
    session: host.id,
    storage: host.storage,
    mode,
    history: run.history,
    id,
    attempt,
    turnId: run.turnId,
    state,
    outcome: outcomeIn(run, journal, thread),
    rows: rowsWith(journal, host, words),
    records: recordsOf(journal, run),
    submitted: submissions(host, id),
    thread,
    told,
    requests: door.requests(words),
    ran: door.ran(mark),
    pictureReads: gate.pictureReads,
    acceptReads: gate.acceptReads,
    frames: relay.deliveries
      .filter((row) => row.session === host.id && row.data.includes(words))
      .map((row) => ({ ...row, answers: relay.answers(row) })),
    companions: companionEvidence(run, journal, kept),
  };
  writeFileSync(join(dir, `${name}-journal.jsonl`), journal, { mode: 0o600 });
  writeFileSync(join(dir, `${name}-program.log`), host.programLog(), { mode: 0o600 });
  writeJson(join(dir, `${name}.json`), seen);
  return seen;
}

async function upload({ rig }: PiScenarios, issue: string): Promise<string> {
  const name = `own-picture-${randomUUID()}.png`;
  const form = new FormData();
  form.set("name", name);
  form.set("file", new File([Buffer.from(PIXEL, "base64")], name, { type: "image/png" }));
  const answer = await fetch(`${rig.dispatch}/api/v1/issues/${issue}/artifacts`, {
    method: "POST",
    headers: { "X-Dispatch-User": "host-records-proof" },
    body: form,
    signal: AbortSignal.timeout(30_000),
  });
  const raw = await answer.text();
  premise(answer.ok, `The own-picture upload: HTTP ${answer.status}: ${raw}`);
  const { artifact, version } = JSON.parse(raw) as Json;
  premise(artifact.kind === "image", "Dispatch did not store the uploaded PNG as an image");
  return `dispatch://${issue}/artifact/${artifact.slug}@v${version.number}`;
}

/** Takes every step. After a finding, a step that fails is only printed, as in `saveFinal`, so that it hides nothing. */
async function cleanUp(hasFailed: boolean, steps: readonly Step[]): Promise<void> {
  const failures: unknown[] = [];
  for (const [name, work] of steps)
    try {
      await work();
    } catch (error) {
      console.error(`own-picture-stop could not ${name}: ${error}`);
      failures.push(error);
    }
  if (!hasFailed && failures.length > 0)
    throw new AggregateError(failures, `The cleanup failed: ${failures.map(String).join("; ")}`);
}

function closing({
  scenarios,
  gate,
  closeWatch,
  busy,
}: Pick<Run, "scenarios" | "gate" | "closeWatch"> & { readonly busy: string | undefined }): Step[] {
  return [
    ["open the gate", () => gate.become("open")],
    ["release the busy turn", () => busy !== undefined && scenarios.model.release(busy)],
    ["end the turn watch", closeWatch],
    ["close the gate", () => gate.close()],
  ];
}

/** Fails if the agent has got anything of a person's message that still waits, if Pi has taken it twice, or if its attempt is already complete. */
function assertUnseen(
  { door }: PiScenarios,
  host: PiHost,
  message: Message,
  journal: string,
  when: string
): void {
  const { words, mark } = message;
  assert.equal(
    rowsWith(journal, host, words).length,
    0,
    `${when} the conversation shows the person's message`
  );
  assert(
    !recordsOf(journal, message).some(({ kind }) => kind === "completion"),
    `${when} the person's attempt has a completion`
  );
  assert.equal(door.requests(words).length, 0, `${when} the model has the person's words`);
  assert.equal(door.ran(mark), 0, `${when} the effect of the person's message ran`);
  const taken = submissions(host, message.id).length;
  const expected = message.history === "submitted" ? 1 : 0;
  if (expected === 1)
    premise(taken > 0, `${when} the program's log no longer says that Pi took the person's message`);
  assert.equal(taken, expected, `${when} Pi has taken the person's message as typed input ${taken} times, expected ${expected}`);
  if (expected === 0)
    assert(
      !recordsOf(journal, message).some(({ kind }) => kind === "hand-over"),
      `${when} the never-submitted message has a hand-over record`
    );
}

/**
 * Brings a person's accepted message back as a card, and holds that card's own picture.
 * The run is refused where it does not get that far, and fails where the session itself does something wrong on the way.
 */
async function prepare(scenarios: PiScenarios, dir: string): Promise<Run> {
  const { relay, model, door, rig, selection } = scenarios;
  premise(selection.placement === "local", "own-picture-stop needs a local Pi host");
  const storage = process.env.HOST_RECORDS_PI_STORAGE;
  premise(
    storage === "file" || storage === "sql",
    "own-picture-stop needs HOST_RECORDS_PI_STORAGE=file or HOST_RECORDS_PI_STORAGE=sql"
  );
  const mode = inputMode();
  const history = inputHistory();
  const gate = await openDispatchGate(rig, selection.placement, dir);
  const host = scenarios.pi(dir, { storage, tools: ["bash"] });
  host.reachDispatchBy(gate);
  const closeWatch = relay.watchTurns(host.id);
  let busy: string | undefined;
  let releaseMail: (() => Promise<void>) | undefined;
  try {
    await host.start();
    const confirming = await scenarios.send(host, piTag("own-picture-confirmed"));
    const confirmed = await scenarios.committed(host, confirming);
    await relay.done(confirming);

    const issue = await asSetup(
      relay.ensureIssue("OWNPIC", "A returned direct message's own picture")
    );
    const image = await asSetup(upload(scenarios, issue));
    await asSetup(scenarios.follow(host, `notifications.dispatch.issue.${issue}.>`));
    await reached(
      "Pi to be settled before the first busy turn",
      async () => ((await host.state()).settled === true ? true : undefined),
      STEP_MS
    );

    const mark = randomUUID();
    const words = piTag("own-picture-returned");
    const body = `${words}\n${door.counted(mark)}\n\n![own picture](${image})`;
    const first = await asSetup(scenarios.busyTurn(host));
    busy = first.busy;
    const idle = await host.state();
    const firstPid = idle.pid as number;
    const sentFrom = relay.deliveries.length;
    let paused: Json[] = [];
    if (history === "never-submitted") {
      releaseMail = await asSetup(relay.holdMail(host.id));
      paused = await mailConsumers(scenarios, host.id);
      premise(paused.length > 0 && paused.every(({ paused }) => paused), "The real mailbox was not paused before the person sent the message");
    }
    const sentMail = history === "submitted"
      ? await asSetup(scenarios.personMail(host, body, mode, words))
      : { id: (await asSetup(relay.person(host.id, body, mode))).id as string, delivery: undefined };
    const { id } = sentMail;
    premise(/^[0-9a-f-]{36}$/.test(id), `Dispatch gave the message the id ${id}`);
    let original: Json | undefined = sentMail.delivery;
    let storedEnvelope: string | undefined;
    if (history === "never-submitted") {
      await asSetup(relay.storedMail(host.id, words));
      const { streams } = await jetstreamManager(relay.connection);
      const stored = await streams.getMessage(STREAM, { last_by_subj: `notifications.agent.${host.id}` });
      storedEnvelope = stored?.string() ?? "";
      premise(storedEnvelope.includes(words), "The stored envelope is not this person's own-picture message");
    }
    const identity = personIdentity(
      host,
      original ?? { data: storedEnvelope!, headers: {} },
      id,
      mode
    );
    const sent = identity.delivery;
    const message: Message = { id, attempt: sent.attempt, words, mark, history };
    let accepted: Json;
    let queued: Json;
    let accept: DispatchGate["acceptReads"][number] | undefined;
    if (history === "submitted") {
      accepted = await reached(
        "Dispatch to store the attempt as accepted",
        async () => {
          const thread = await relay.messageThread(id);
          const stored = storedAttempt(thread, message.attempt);
          return stored?.accepted_at != null ? { thread, stored } : undefined;
        },
        STEP_MS
      );
      queued = await reached(
        "Pi to hold the accepted message",
        async () => {
          const submitted = submissions(host, id);
          const state = await host.state();
          const isHeld = submitted.length > 0 && (mode === "aside" || state.queued > idle.queued);
          return isHeld ? { state, submitted } : undefined;
        },
        STEP_MS
      );
      accept = await reached(
        "the host's route to buffer Dispatch's complete HTTP 200 acceptance",
        () => gate.acceptReads.find((row) => row.path.endsWith("/accept") &&
          row.message === id && row.attempt === message.attempt && row.status === 200 &&
          row.endedAt !== undefined),
        STEP_MS
      );
      premise(
        sent.mode === mode && accepted.stored.delivery === mode,
        `The attempt is a ${accepted.stored.delivery} in Dispatch and a ${sent.mode} in its envelope, not a ${mode}`
      );
      premise(
        accepted.stored.accepted_as === "user_turn" && accepted.stored.session_id === host.id &&
          accept.answer?.message_id === id && accept.answer.attempt === message.attempt &&
          accept.answer.session_id === host.id && accept.answer.accepted_as === "user_turn" &&
          accept.answer.accepted_at != null && accept.answer.withdrawn_at == null &&
          accept.answer.body === body && accept.answer.delivery === mode,
        "Dispatch's stored attempt and real HTTP answer do not independently accept these words, mode, session and attempt"
      );
      premise(queued.state.streaming === true, "The first busy turn ended before Pi was seen to hold the message");
      if (mode === "aside")
        assert.equal(queued.state.queued, idle.queued, "The person's Aside went into Pi's typed queue, where a Send waits");
    } else {
      const thread = await relay.messageThread(id);
      const stored = storedAttempt(thread, message.attempt);
      accepted = { thread, stored };
      premise(stored?.accepted_at == null && stored?.delivery === mode, "The paused attempt was already accepted or stored in another mode");
      const createdAt = Date.parse(stored.created_at);
      premise(Number.isFinite(createdAt), "Dispatch's real attempt has no readable created_at");
      await Bun.sleep(Math.max(0, createdAt + STALE_AGE_MS - Date.now()));
      premise(Date.now() - createdAt >= STALE_AGE_MS, "The real acceptance minute has not elapsed");
      queued = { state: await host.state(), submitted: submissions(host, id) };
      premise(queued.state.streaming === true, "The first busy turn ended while its mailbox was paused");
      premise(
        relay.deliveries.slice(sentFrom).every((row) => row.session !== host.id || !row.data.includes(words)),
        "The never-submitted message reached the first process while its mailbox was paused"
      );
      assert.equal(queued.state.queued, idle.queued, "A paused message changed Pi's typed queue");
      writeJson(join(dir, "never-submitted-real-age.json"), {
        mode, ...message, identity, storedEnvelope, createdAt,
        observedAt: Date.now(), ageMs: Date.now() - createdAt, paused,
      });
    }
    const before = await storedJournal({ host, dir }, "first-before-kill");
    const attemptRecords = recordsOf(before, message);
    if (history === "submitted")
      assert(attemptRecords.some(({ kind }) => kind === "acceptance-attempt"), "The session accepted the message without a durable record of the attempt");
    else {
      assert.deepEqual(attemptRecords, [], "The paused message already has a host record");
      assert.deepEqual(gate.acceptReads.filter(({ message }) => message === id), [], "The paused message already made a request to accept");
    }
    assertUnseen(scenarios, host, message, before, "Before the first kill,");
    await host.capture("first-before-kill");
    let processes: ProcessInfo[] = [];
    let frozen: Json = {};
    try {
      processes = await freezeWhole(host);
      const pi = processes.find(({ pid }) => pid === firstPid);
      premise(pi?.argv.includes(rig.plugin), "The frozen Pi process was not running the actual packed product plugin");
      premise(processes.some(({ pid }) => pid === idle.wrapperPid), "The frozen process tree omitted Pi's wrapper");
      const journal = await storedJournal({ host, dir }, "first-frozen");
      const thread = await relay.messageThread(id);
      const stored = storedAttempt(thread, message.attempt);
      frozen = {
        at: Date.now(), processes, thread, stored, records: recordsOf(journal, message),
        submitted: submissions(host, id),
        frames: relay.deliveries.slice(sentFrom).filter((row) => row.session === host.id && row.data.includes(words)),
      };
      writeJson(join(dir, history === "submitted" ? "accepted-before-kill.json" : "never-submitted-before-kill.json"), {
        mode, ...message, image, confirmed, identity, accepted, accept, attemptRecords,
        firstPid, idle, queued, frozen, storedEnvelope,
      });
      premise(
        stored?.delivery === mode && (history === "submitted"
          ? stored.accepted_at != null && stored.accepted_as === "user_turn" && stored.session_id === host.id
          : stored.accepted_at == null && frozen.frames.length === 0),
        "Dispatch's attempt or the undelivered-message premise changed before the first kill"
      );
      assertUnseen(scenarios, host, message, journal, "While the first process is frozen,");
    } finally {
      await killOwned((environment) => environment.includes(`HOST_RECORDS_RUN=${host.run}`), join(dir, "first-process-kill.jsonl"));
      await host.kill();
    }
    premise(
      owned((environment) => environment.includes(`HOST_RECORDS_RUN=${host.run}`)).length === 0,
      "A process of the first Pi tree survived the kill"
    );
    model.release(busy);
    busy = undefined;
    assertUnseen(scenarios, host, message, await storedJournal({ host, dir }, "first-killed"), "After the kill,");

    const acceptFloor = gate.acceptReads.length;
    const pictureFloor = gate.pictureReads.length;
    const frameFloor = relay.deliveries.length;
    gate.become("holds-pictures");
    await host.start(true);
    const queuedAtStart = (await host.state()).queued as number;
    const second = await asSetup(scenarios.busyTurn(host));
    busy = second.busy;
    if (history === "never-submitted") {
      const stillPaused = await mailConsumers(scenarios, host.id);
      writeJson(join(dir, "never-submitted-before-mail-release.json"), {
        ...message, mode, firstPid, resumedPid: (await host.state()).pid, paused, stillPaused,
        frozen, storedEnvelope, submitted: submissions(host, id),
        thread: await relay.messageThread(id), releasedAt: Date.now(),
      });
      premise(
        stillPaused.length > 0 && stillPaused.every(({ paused }) => paused) &&
          JSON.stringify(stillPaused.map(({ name, created }) => [name, created]).sort()) ===
            JSON.stringify(paused.map(({ name, created }) => [name, created]).sort()),
        "The real mailbox pause did not survive the restart on the same consumers"
      );
      premise(
        relay.deliveries.slice(sentFrom).every((row) => row.session !== host.id || !row.data.includes(words)),
        "The never-submitted message reached a process before its real mailbox was released"
      );
      assertUnseen(scenarios, host, message, await host.journal(), "Before releasing the never-submitted message,");
      await releaseMail!();
      releaseMail = undefined;
    }
    const { picture, returned } = await reached(
      "the returned message's picture to be held",
      async () => {
        if (history === "submitted")
          assert.deepEqual(
            gate.acceptReads.slice(acceptFloor).filter((row) => row.message === id),
            [],
            "The resumed session accepted the same attempt a second time"
          );
        const copies = relay.deliveries
          .slice(frameFloor)
          .filter((row) => row.session === host.id && row.data.includes(words));
        for (const copy of copies) {
          assert.equal(copy.data, original?.data ?? storedEnvelope, "A returned copy is not the attempt's own stored envelope");
          personIdentity(host, copy, id, mode);
        }
        assert.equal(
          relay.answered(host.id, words, frameFloor),
          undefined,
          "The returned message settled before its picture loaded"
        );
        const reads = gate.pictureReads.slice(pictureFloor);
        assert(reads.length <= 1, "The returned message asked twice for a picture that is held");
        const read = reads[0];
        const copy = copies.findLast((row) =>
          relay.answers(row).some(({ data }) => data === "received")
        );
        if (read !== undefined && copy !== undefined) return { picture: read, returned: copy };
        assert.equal(
          (await scenarios.rows(host, words)).length,
          0,
          "The returned message showed before its picture was asked for"
        );
        return undefined;
      },
      RETURN_MS
    );
    const state = await host.state();
    original ??= returned;
    const returnedIdentity = personIdentity(host, returned, id, mode);
    if (history === "never-submitted") {
      const asks = gate.acceptReads.slice(acceptFloor).filter((row) => row.message === id);
      const [refusal] = asks;
      accept = refusal;
      premise(
        asks.length === 1 && refusal?.attempt === message.attempt && refusal.status === 409 &&
          refusal.answer?.code === "ACCEPT_STALE" && typeof refusal.answer.error === "string" &&
          refusal.endedAt !== undefined && refusal.endedAt <= picture.at,
        `The never-submitted card did not follow one complete real ACCEPT_STALE: ${JSON.stringify(asks)}`
      );
      premise(
        !Object.keys(returned.headers).some((name) => name.toLowerCase() === "envoy-first-handling"),
        "The listener still proves first handling by this process, so an old message may be accepted"
      );
      const thread = await relay.messageThread(id);
      const stored = storedAttempt(thread, message.attempt);
      premise(stored?.accepted_at == null && stored?.delivery === mode, "Dispatch accepted the never-submitted attempt or changed its mode");
    }
    const journal = await host.journal();
    writeJson(join(dir, "exact-card-path.json"), {
      mode,
      ...message,
      image,
      firstPid,
      resumedPid: state.pid,
      accept,
      picture,
      identity,
      returnedIdentity,
      frozen,
      storedEnvelope,
      queuedAtStart,
      queuedWhileHeld: state.queued,
      submitted: submissions(host, id),
      original,
      returned: { ...returned, answers: relay.answers(returned) },
      restoredAttemptRecords: recordsOf(journal, message),
      programLog: host.programLog(),
    });
    const slug = image.slice(image.lastIndexOf("/") + 1).split("@")[0];
    premise(
      picture.path.includes(`/artifacts/${slug}`),
      `The held request ${picture.path} is not for the message's own picture ${slug}`
    );
    premise(state.pid !== firstPid, "The resumed host is the process that was killed");
    assertUnseen(
      scenarios,
      host,
      message,
      journal,
      "While the returned message's picture is held,"
    );
    assert.equal(
      state.queued,
      queuedAtStart,
      "The returned message went into Pi's typed queue a second time"
    );
    return {
      ...message,
      mode,
      scenarios,
      host,
      gate,
      dir,
      issue,
      original,
      returned,
      frameFloor,
      picture,
      busy,
      turnId: second.turnId,
      queuedAtStart,
      firstPid,
      resumedPid: state.pid,
      closeWatch,
    };
  } catch (error) {
    await cleanUp(true, [
      ["release the real mailbox pause", async () => { await releaseMail?.(); releaseMail = undefined; }],
      [
        "save the host after a failed setup",
        () =>
          host.active &&
          bounded("the evidence of a failed setup", host.capture("setup-ended"), STEP_MS),
      ],
      ...closing({ scenarios, gate, closeWatch, busy }),
    ]);
    throw error;
  }
}

/** Waits for something whose absence the caller judges itself. */
async function ifInTime(wait: Promise<unknown>): Promise<void> {
  try {
    await wait;
  } catch (error) {
    if (!(error instanceof DeadlineError)) throw error;
  }
}

/** Refuses unless the picture is still held. A request that the Stop itself ended still counts as held. */
function held({ gate, picture }: Run, stoppedAt?: number): void {
  const age = Date.now() - picture.at;
  const isEndedByTheStop =
    stoppedAt !== undefined && picture.closedAt !== undefined && picture.closedAt >= stoppedAt;
  premise(
    (gate.holdsPicture(picture) || isEndedByTheStop) &&
      picture.releasedAt === undefined &&
      age < HELD_CARD_LIMIT_MS,
    `The run missed the time in which the returned message's picture is held: ${JSON.stringify({ ...picture, age })}`
  );
}

/** Sends the messages that the Stop must leave alone, and waits until the session has answered that it received them. */
async function sendCompanions({ scenarios, host, issue }: Run): Promise<Kept[]> {
  const { relay } = scenarios;
  return Promise.all(
    (["session", "comment"] as const).map(async (kind) => {
      const words = piTag(`own-picture-kept-${kind}`);
      const floor = relay.deliveries.length;
      await asSetup(
        kind === "session"
          ? relay.agent(host.id, words)
          : relay.commentIssue(issue, `@${host.id} ${words}`)
      );
      const delivery = await reached(
        `the session to receive the ${kind} companion`,
        () =>
          relay.deliveries
            .slice(floor)
            .find(
              (row) =>
                row.session === host.id &&
                row.data.includes(words) &&
                relay.answers(row).some(({ data }) => data === "received")
            ),
        COMPANION_MS
      );
      return { kind, words, delivery };
    })
  );
}

/** Saves what is held at the Stop, and refuses unless both companions wait behind it. */
async function heldBeforeStop(run: Run, kept: readonly Kept[]): Promise<void> {
  const { scenarios, host, gate, dir, mode, id, words, picture, returned, frameFloor } = run;
  const { relay } = scenarios;
  const [journal, state] = await Promise.all([host.journal(), host.state()]);
  const companions = companionEvidence(run, journal, kept);
  writeJson(join(dir, "before-stop.json"), {
    at: Date.now(),
    mode,
    history: run.history,
    turnId: run.turnId,
    picture,
    isHeld: gate.holdsPicture(picture),
    queuedAtStart: run.queuedAtStart,
    queued: state.queued,
    submitted: submissions(host, id),
    returned: { ...returned, answers: relay.answers(returned) },
    rows: rowsWith(journal, host, words),
    records: recordsOf(journal, run),
    companions,
  });
  assertUnseen(scenarios, host, run, journal, "Before the Stop,");
  assert.equal(
    relay.answered(host.id, words, frameFloor),
    undefined,
    "The returned message settled before the Stop"
  );
  for (const { kind, answers, rows } of companions) {
    const said = answers.map(({ data }: Json) => data);
    const isWaiting = said.includes("received") && !said.includes("done") && !said.includes("nak");
    premise(
      isWaiting && rows.length === 0,
      `The ${kind} companion did not wait at the Stop: the session answered ${said.join(", ")}, and ${rows.length} rows show it`
    );
  }
}

async function assertCompanions({ scenarios, host }: Run, kept: readonly Kept[]): Promise<void> {
  for (const { kind, words, delivery } of kept) {
    await scenarios.shown(host, words);
    await scenarios.relay.done(delivery);
    assert.equal(
      (await scenarios.rows(host, words)).length,
      1,
      `The Stop lost or repeated the ${kind} companion`
    );
  }
}

/** Gives the session the time to save the Stop's outcome and to tell Dispatch, both of which can follow its answer. `judge` then reads the result. */
async function outcomeWhileHeld(run: Run, expected: StopOutcome): Promise<void> {
  const { scenarios, host, id, picture } = run;
  const left = picture.at + HELD_CARD_LIMIT_MS - SNAPSHOT_MS - Date.now();
  premise(
    left >= LEAST_OUTCOME_MS,
    `The picture's hold left ${left} ms to wait for the Stop's outcome, which is too little`
  );
  await ifInTime(
    until(
      "the Stop's durable outcome while the picture is held",
      async () => {
        const [journal, thread] = await Promise.all([
          host.journal(),
          scenarios.relay.messageThread(id),
        ]);
        return agrees(outcomeIn(run, journal, thread), expected) ? true : undefined;
      },
      Math.min(OUTCOME_MS, left)
    )
  );
}

/** Notes what a stage shows against the Stop. */
function judge(
  stage: string,
  seen: Json,
  expected: StopOutcome,
  faults: string[],
  verdict: Json
): void {
  const { outcome, rows, requests, ran, told } = seen;
  verdict.stages[stage] = { outcome, rows: rows.length, requests: requests.length, ran };
  if (!agrees(outcome, expected)) {
    const durable = outcome.saved === outcome.told && outcome.confirmation === "confirmed" &&
      (outcome.saved === "withdrawn" || outcome.saved === "stop-not-known");
    faults.push(durable
      ? `${stage}: wrong durable Stop outcome: expected ${expected}, the record and Dispatch say ${outcome.saved}`
      : `${stage}: no durable Stop outcome: the record says ${outcome.saved} (${outcome.confirmation}), Dispatch says ${outcome.told}, expected ${expected}`);
  }
  if (rows.length + requests.length + ran > 0)
    faults.push(
      `${stage}: the returned card escaped: ${rows.length} rows, ${requests.length} model requests, ${ran} effects`
    );
  if (outcome.told === "stop-not-known" && claimsToKnow(told))
    faults.push(`${stage}: Dispatch claims to know what became of a message whose outcome is not known`);
}

/** A new message of the person, in the mode of the run, must show once and run once. Only then does a count of zero say something about another message. */
async function proveTheCounter({ scenarios, host, dir, mode }: Run): Promise<Json> {
  const { relay, door } = scenarios;
  const mark = randomUUID();
  const words = piTag("own-picture-counter");
  const body = `${words}\n${door.counted(mark)}`;
  const { id, delivery } = await scenarios.personMail(host, body, mode, words);
  const sent = deliveryOf(delivery);
  await scenarios.shown(host, words);
  await relay.done(delivery);
  await ifInTime(
    until(
      "the effect of the new message",
      () => (door.ran(mark) > 0 ? true : undefined),
      STEP_MS
    )
  );
  await Bun.sleep(QUIET_MS);
  const rows = await scenarios.rows(host, words);
  const ran = door.ran(mark);
  writeJson(join(dir, "counter-proof.json"), {
    at: Date.now(),
    mode,
    id,
    attempt: sent.attempt,
    words,
    mark,
    delivery: { ...delivery, answers: relay.answers(delivery) },
    rows,
    requests: door.requests(words),
    ran,
  });
  premise(sent.mode === mode, `The person's new message is a ${sent.mode}, not a ${mode}`);
  assert.equal(rows.length, 1, "The person's new message did not show exactly once");
  assert(ran <= 1, `The effect of the person's new message ran ${ran} times`);
  premise(
    ran === 1,
    "The counter missed the effect of an ordinary message, so its zeros say nothing"
  );
  return { id, mode: sent.mode, rows: rows.length, ran };
}

async function retryOnce(
  run: Run,
  kept: readonly Kept[],
  before: Json,
  faults: string[]
): Promise<Json> {
  if (before.rows.length > 0 || before.requests.length > 0)
    return { notSent: "the agent already has the message" };
  const { scenarios, host, mode, id, words, mark, original } = run;
  const { relay, door } = scenarios;
  const { attempt, delivery } = await relay.retryDirectly(host.id, id, original, mode);
  const [row] = await scenarios.shown(host, words);
  await relay.done(delivery);
  await ifInTime(
    until("the agent to read the Retry", () => (door.requests(words).length > 0 ? true : undefined), STEP_MS)
  );
  await Bun.sleep(QUIET_MS);
  if (run.history === "never-submitted")
    await ifInTime(
      until("the effect of the never-taken Retry", () => (door.ran(mark) > 0 ? true : undefined), STEP_MS)
    );
  const { rows, requests, ran, thread } = await snapshot(run, "retry-after-replay", kept);
  const stored = storedAttempt(thread, attempt)?.delivery;
  premise(stored === mode, `The Retry is a ${stored} in Dispatch, not a ${mode}`);
  if (rows.length !== 1) faults.push(`after the Retry: ${rows.length} rows show it instead of one`);
  const wasTaken = run.history === "submitted";
  if (row?.card !== wasTaken)
    faults.push(`after the Retry: card is ${row?.card}, expected ${wasTaken}`);
  if (requests.length === 0) faults.push("after the Retry: the agent did not read it");
  if (!rowText(row!).includes(door.counted(mark)))
    faults.push("after the Retry: the row lacks the message's counted line");
  if (wasTaken ? ran > 1 : ran !== 1)
    faults.push(`after the Retry: its counted effect ran ${ran} times, expected ${wasTaken ? "at most 1" : "1"}`);
  return {
    attempt,
    mode: stored,
    rows: rows.length,
    card: row?.card,
    requests: requests.length,
    ran,
    saysItMayBeARepeat: saysItMayBeARepeat(rowText(row!)),
  };
}

async function stopTheReturnedCard(run: Run, faults: string[], verdict: Json): Promise<void> {
  const { scenarios, host, gate, dir, mode, id, words, returned } = run;
  const { relay, model } = scenarios;
  const expected: StopOutcome = run.history === "submitted" ? "stop-not-known" : "withdrawn";
  verdict.expected = expected;
  held(run);
  const kept = await sendCompanions(run);
  await heldBeforeStop(run, kept);
  held(run);
  const atStop = Date.now();
  const answer: Json = await bounded(
    "the Stop's answer while the returned message's picture is held",
    relay.interrupt(host.id, run.turnId),
    STOP_ANSWER_MS
  ).catch((error: unknown) => ({ unanswered: String(error) }));
  const answeredAt = Date.now();
  const names = (answer.withdrawn ?? []) as string[];
  if (answer.unanswered !== undefined) faults.push(`the Stop gave no answer: ${answer.unanswered}`);
  else {
    if (answer.outcome !== "stopped") faults.push(`the Stop answered ${answer.outcome}`);
    if (expected === "stop-not-known" && names.includes(id))
      faults.push("the Stop's withdrawn list falsely names the previously submitted message: expected stop-not-known, not withdrawn");
    if (expected === "withdrawn" && !names.includes(id))
      faults.push("the Stop's withdrawn list omits the never-submitted message: expected withdrawn");
  }
  if (names.some((name) => name !== id))
    faults.push(`the Stop withdrew other mail than the returned message: ${names.join(", ")}`);
  Object.assign(verdict, { atStop, answeredAt, answer, expected });
  record(join(dir, "stop.jsonl"), {
    mode,
    history: run.history,
    atStop,
    answeredAt,
    answer,
    expected,
    picture: run.picture,
  });
  held(run, atStop);
  await outcomeWhileHeld(run, expected);
  const whileHeld = await snapshot(run, "stop-answered-while-picture-held", kept);
  held(run, atStop);
  judge("while the picture is held", whileHeld, expected, faults, verdict);
  record(join(dir, "stop.jsonl"), { mode, at: whileHeld.at, outcome: whileHeld.outcome, faults });

  gate.become("open");
  model.release(run.busy);
  await relay.settled(host.id, words, run.frameFloor);
  await assertCompanions(run, kept);
  await Bun.sleep(QUIET_MS);
  const opened = await snapshot(run, "after-image-open", kept);
  judge("after the picture loads", opened, expected, faults, verdict);

  await host.capture("before-restart");
  await scenarios.restart(host);
  verdict.restartedPid = (await host.state()).pid;
  premise(verdict.restartedPid !== run.resumedPid, "The second restart kept the stopped process");
  await relay.done(await relay.deliverDirectly(host.id, returned.data));
  await relay.replay(returned, host.id);
  await Bun.sleep(QUIET_MS);
  const replayed = await snapshot(run, "after-restart-and-replay", kept);
  judge("after the restart and the replay", replayed, expected, faults, verdict);
  await assertCompanions(run, kept);

  verdict.counter = await proveTheCounter(run);
  verdict.retry = await retryOnce(run, kept, replayed, faults);
  await assertCompanions(run, kept);
}

/** A run that found a fault fails with it, whatever ended the run after that. What did is added. */
function conclude(mode: Mode, faults: readonly string[], ended: unknown): void {
  if (faults.length > 0)
    assert.fail(
      `${RED} (${mode}): ${faults.join("; ")}${ended === undefined ? "" : `. The run then ended with: ${ended}`}`
    );
  if (ended !== undefined) throw ended;
}

/** Without a Stop, the returned message shows once as a card with its picture. Only then does an absent card say something about a Stop. */
export async function piOwnPictureReturnedCard(scenarios: PiScenarios, dir: string): Promise<void> {
  const run = await prepare(scenarios, dir);
  const { host, words } = run;
  let hasFailed = true;
  try {
    held(run);
    await snapshot(run, "companion-held");
    held(run);
    run.gate.become("open");
    scenarios.model.release(run.busy);
    const [row] = await scenarios.shown(host, words);
    await scenarios.relay.settled(host.id, words, run.frameFloor);
    await until("the agent to read the returned card", () =>
      scenarios.door.requests(words).length > 0 ? true : undefined
    );
    await Bun.sleep(QUIET_MS);
    const seen = await snapshot(run, "companion-returned-card");
    assert.equal(row?.card, true, "The returned message is not an Envoy card");
    assert(
      Array.isArray(row.entry.content) &&
        row.entry.content.some((part: Json) => part.type === "image"),
      "The returned card came without its picture"
    );
    assert.equal(
      saysItMayBeARepeat(rowText(row)),
      run.history === "submitted",
      `The returned card's repeat warning does not match its ${run.history} history`
    );
    assert.equal(seen.rows.length, 1, "The returned card showed more than once");
    await proveTheCounter(run);
    hasFailed = false;
  } finally {
    await cleanUp(hasFailed, closing(run));
  }
}

/** A Stop while the returned message's own picture loads must end that attempt for good, and must leave all other mail alone. */
export async function piOwnPictureStop(scenarios: PiScenarios, dir: string): Promise<void> {
  const run = await prepare(scenarios, dir);
  const faults: string[] = [];
  const verdict: Json = {
    mode: run.mode,
    history: run.history,
    id: run.id,
    attempt: run.attempt,
    turnId: run.turnId,
    firstPid: run.firstPid,
    resumedPid: run.resumedPid,
    stages: {},
    faults,
  };
  let ended: unknown;
  try {
    await stopTheReturnedCard(run, faults, verdict);
  } catch (error) {
    ended = error;
    verdict.ended = String(error);
  }
  await cleanUp(ended !== undefined || faults.length > 0, [
    ["write the verdict", () => writeJson(join(dir, "own-picture-stop-verdict.json"), verdict)],
    ...closing(run),
  ]);
  conclude(run.mode, faults, ended);
}
