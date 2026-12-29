import { createHash } from "node:crypto";
import { copyFileSync, existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { tag } from "./host-records-claude-handled";
import { owned, type ProcessInfo, signal } from "./host-records-codex-process";
import { type DispatchGate, openDispatchGate } from "./host-records-dispatch-gate";
import type { Host } from "./host-records-host";
import {
  DeadlineError,
  endHost,
  hostRecords,
  type Json,
  matching,
  present,
  Refusal,
  record,
  rowText,
  until,
} from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

/** How long the base waits for the answer to its take before it shows the message as a card instead. */
const TAKE_TIMEOUT_MS = 10_000;
const NOTE_MS = 10_000;
const RETURN_MS = 90_000;
const QUIET_MS = 5_000;
const CARD = /^envoy:$/m;
/** The one failure that a control has to show. */
const LOST = "The message that the base had accepted never showed after the upgrade";

type Mode = "steer" | "aside";
interface Run {
  readonly scenarios: Scenarios;
  readonly host: Host;
  readonly gate: DispatchGate;
  readonly dir: string;
  readonly mode: Mode;
}
interface Sent {
  readonly id: string;
  readonly words: string;
  readonly delivery: Json;
}
interface Fault {
  readonly code:
    | "missing"
    | "repeated"
    | "not-a-card"
    | "not-confirmed"
    | "takeover"
    | "unsettled"
    | "session"
    | "envelope"
    | "dispatch"
    | "changed";
  readonly text: string;
}
interface Outcome {
  readonly faults: readonly Fault[];
  /** The form of each row in which the message showed after the upgrade. */
  readonly shownAs: readonly ("card" | "own words")[];
}
interface Verdict extends Partial<Outcome> {
  readonly mode: Mode;
  readonly error?: unknown;
}

function writeJson(path: string, value: unknown): void {
  writeFileSync(path, JSON.stringify(value, null, 2), { mode: 0o600 });
}

async function send({ scenarios, host, mode }: Run, words: string): Promise<Sent> {
  const floor = scenarios.relay.deliveries.length;
  const { id } = await scenarios.relay.person(host.id, words, mode);
  return { id, words, delivery: await scenarios.relay.delivery(host.id, words, floor) };
}

const baseData = (host: Host, name: string): string =>
  join(host.root, "config", host.pluginData, name);
const turnsFile = (host: Host): string =>
  baseData(host, join("turns", `${encodeURIComponent(host.id)}.json`));

/** What the base's own files say of the first attempt of a message. */
function baseNotes(host: Host, id: string): Json {
  const raw = present(turnsFile(host));
  const { handled = [], rows, waiting, commands } = (raw === "" ? {} : JSON.parse(raw)) as Json;
  return {
    taken: existsSync(
      baseData(
        host,
        join("turns", `${encodeURIComponent(host.id)}.taken`, `${encodeURIComponent(id)}.taken`)
      )
    ),
    asked: handled.includes(`${id}#1`),
    namedElsewhere: JSON.stringify([rows, waiting, commands]).includes(id),
  };
}

/** Shows that the base keeps its own notes, so that a missing note says something later. */
async function warmUp(run: Run): Promise<void> {
  const { scenarios, host } = run;
  const mail = await scenarios.take(host, tag("base-session"));
  const person = await send(run, tag(`base-${run.mode}`));
  await scenarios.shown(host, person.words);
  await scenarios.relay.done(person.delivery);
  await until(
    "the base's own note of an ordinary message of a person",
    () => {
      const { taken, asked } = baseNotes(host, person.id);
      return taken && asked ? true : undefined;
    },
    NOTE_MS
  );
  const { event_id: eventId } = JSON.parse(mail.data) as Json;
  await until(
    "the base's own list to name an ordinary message of a session",
    () => {
      const raw = present(baseData(host, `replay-${encodeURIComponent(host.id)}.json`));
      const { ledger = [] } = (raw === "" ? {} : JSON.parse(raw)) as Json;
      return ledger.some((entry: Json) => entry.event_id === eventId) ? true : undefined;
    },
    NOTE_MS
  );
}

/** Stops every process of the host where it stands. */
function stopWhole(host: Host): Promise<ProcessInfo[]> {
  return until(
    "every process of the base to stand still",
    () => {
      const found = owned((environment) => environment.includes(`HOST_RECORDS_RUN=${host.run}`));
      const running = found.filter(({ state }) => state !== "T");
      for (const { pid } of running) signal(pid, "SIGSTOP");
      return found.length > 0 && running.length === 0 ? found : undefined;
    },
    5_000
  );
}

const requestsWith = ({ model }: Scenarios, words: string): number =>
  model.requests.filter(({ input }) => JSON.stringify(input.messages).includes(words)).length;

/** The cut as the disk, Dispatch, the relay, the route and the model show it. It asks a stopped host for nothing. */
async function observed(run: Run, { id, words, delivery }: Sent): Promise<Json> {
  const { scenarios, host, gate } = run;
  const { message } = await scenarios.relay.messageThread(id);
  return {
    at: Date.now(),
    notes: baseNotes(host, id),
    isInTheConversation: readFileSync(host.localTranscript(), "utf8").includes(words),
    modelRequests: requestsWith(scenarios, words),
    relayAnswers: scenarios.relay.answers(delivery).map(({ data }) => data),
    takes: gate.acceptReads.filter((take) => take.message === id).map((take) => ({ ...take })),
    attempts: message?.deliveries ?? [],
  };
}

const isAccepted = (host: Host, attempt: Json | undefined): boolean =>
  attempt?.attempt === 1 &&
  attempt.accepted_as === "user_turn" &&
  attempt.accepted_at != null &&
  attempt.session_id === host.id &&
  attempt.withdrawn_at == null;

/** What keeps an observation from being the cut: accepted by Dispatch, asked for by the base, and seen or noted by nobody. */
function missedBy(host: Host, id: string, seen: Json): string[] {
  const { notes, takes, attempts } = seen;
  const rules: readonly (readonly [boolean, string])[] = [
    [
      takes.length === 1 && takes[0].path.endsWith("/accept"),
      `the base asked ${takes.length} times for the turn`,
    ],
    [takes[0]?.status === 200, `Dispatch answered the take with HTTP ${takes[0]?.status}`],
    [
      isAccepted(host, takes[0]?.answer) && takes[0].answer.message_id === id,
      "Dispatch's answer does not accept this attempt as a turn of this session",
    ],
    [
      attempts.length === 1 && isAccepted(host, attempts[0]),
      "Dispatch does not hold one attempt, accepted as a turn of this session",
    ],
    [notes.asked, "the base's list of attempts that it asked for does not name this one"],
    [!notes.taken, "the base's own note of the message was there"],
    [!notes.namedElsewhere, "the base's file already names the message as a row or a waiting one"],
    [!seen.isInTheConversation, "the conversation file already holds the words"],
    [seen.modelRequests === 0, "the model already got the words"],
    [
      !seen.relayAnswers.some((answer: string) => answer === "done" || answer === "nak"),
      "the relay already had its answer",
    ],
  ];
  return rules.flatMap(([holds, text]) => (holds ? [] : [text]));
}

/** Kills the base while the route still holds Dispatch's acceptance back, and opens the route only when the base is gone. */
async function killAfterTheAcceptance(run: Run): Promise<Sent> {
  const { scenarios, host, gate, dir, mode } = run;
  const { rig, selection } = scenarios;
  gate.become("answers-accepts-late");
  const sent = await send(run, tag(`accepted-${mode}`));
  const take = await until("Dispatch's answer to the base's take", () =>
    gate.acceptReads.find(({ message, endedAt }) => message === sent.id && endedAt !== undefined)
  );
  const file = join(dir, "accepted-before-note.json");
  const missed: string[] = [];
  let proof: Json = {};
  try {
    const processes = await stopWhole(host);
    const stoppedAt = Date.now();
    const stopped = await observed(run, sent);
    const plugins = processes.flatMap(({ argv }) =>
      argv[1]?.endsWith("envoy-channel.js") ? [argv[1]] : []
    );
    missed.push(...missedBy(host, sent.id, stopped));
    if (plugins.length !== 1 || plugins[0] !== join(rig.basePlugin!, "dist", "envoy-channel.js"))
      missed.push(`the plugin that ran was not the base's alone: ${plugins.join(", ") || "none"}`);
    if (stoppedAt - take.at >= TAKE_TIMEOUT_MS)
      missed.push("the base had already given up on its take");
    proof = {
      complete: false,
      mode,
      session: host.id,
      base: selection.base,
      ...sent,
      stoppedAt,
      plugins,
      processes: processes.map(({ pid, started, exe }) => ({ pid, started, exe })),
      stopped,
    };
    writeJson(file, { ...proof, missed });
  } finally {
    await host.kill();
  }
  const killedAt = Date.now();
  const killed = await observed(run, sent);
  missed.push(...missedBy(host, sent.id, killed).map((text) => `after the kill, ${text}`));
  const records = readdirSync(join(host.root, "config"), { recursive: true })
    .map(String)
    .filter((name) => name.includes("envoy-host-records"));
  if (records.length > 0) missed.push(`the base kept host records: ${records.join(", ")}`);
  copyFileSync(host.localTranscript(), join(dir, "killed-transcript.jsonl"));
  if (existsSync(turnsFile(host))) copyFileSync(turnsFile(host), join(dir, "killed-turns.json"));
  writeJson(file, { ...proof, killedAt, killed, records, missed, complete: missed.length === 0 });
  if (missed.length > 0)
    throw new Refusal(
      `The base was not killed between Dispatch's acceptance and its own note: ${missed.join("; ")}`
    );
  gate.become("open");
  return sent;
}

/** The conversation row that a completion names by its bytes, where those bytes still have the recorded digest. */
function rowNamedBy({ payload }: Json, conversation: Buffer): string | undefined {
  const location =
    payload.outcome.kind === "conversation" ? payload.outcome.effect?.row?.location : undefined;
  if (location?.kind !== "bytes") return undefined;
  const line = conversation.subarray(location.startByte, location.endByteExclusive);
  return createHash("sha256").update(line).digest("hex") === location.digest
    ? JSON.parse(line.toString("utf8")).uuid
    : undefined;
}

/** What the session, its records and Dispatch hold of the message after the upgrade. */
async function outcomeOf({ scenarios, host }: Run, { id, words }: Sent): Promise<Json> {
  const conversation = readFileSync(host.localTranscript());
  const records = hostRecords(await host.stored("records"));
  const isOwn = ({ payload }: Json): boolean => payload?.identity?.person?.id === id;
  const imported = records.findIndex(({ kind }) => kind === "initialization");
  const { message } = await scenarios.relay.messageThread(id);
  return {
    at: Date.now(),
    rows: matching(conversation.toString("utf8"), host.id, words).map((row) => ({
      uuid: row.uuid,
      form: CARD.test(rowText(row)) ? "card" : "own words",
      text: rowText(row),
    })),
    takeover: records.slice(0, imported + 1).filter(isOwn),
    completions: records
      .filter((row) => row.kind === "completion" && isOwn(row))
      .map((row) => ({ ...row, names: rowNamedBy(row, conversation) ?? null })),
    attempts: message?.deliveries ?? [],
    modelRequests: requestsWith(scenarios, words),
  };
}

function faultsOf(host: Host, seen: Json): Fault[] {
  const { rows, takeover, completions, attempts } = seen;
  const faults: Fault[] = [];
  if (rows.length === 0) faults.push({ code: "missing", text: LOST });
  if (rows.length > 1)
    faults.push({ code: "repeated", text: `The message showed ${rows.length} times` });
  if (rows.length === 1 && rows[0].form !== "card" && !host.terminal)
    faults.push({
      code: "not-a-card",
      text: "The message showed once in the bridge, but as the person's own words and not as a card",
    });
  const [completion, ...more] = completions;
  const isConfirmed =
    more.length === 0 &&
    completion?.payload.confirmation === "confirmed" &&
    completion.payload.identity.person.attempt === 1 &&
    completion.names === rows[0]?.uuid;
  if (rows.length === 1 && !isConfirmed)
    faults.push({
      code: "not-confirmed",
      text: `The message has ${completions.length} completions, and not one confirmed one that names its row`,
    });
  const isAttemptAlone = ({ kind, payload }: Json): boolean =>
    kind === "acceptance-attempt" &&
    payload.identity.person.attempt === 1 &&
    payload.takenAt === undefined;
  if (takeover.length === 0 || !takeover.every(isAttemptAlone))
    faults.push({
      code: "takeover",
      text: "The upgrade did not take the message over as an attempt alone",
    });
  if (attempts.length !== 1 || !isAccepted(host, attempts[0]))
    faults.push({
      code: "dispatch",
      text: "Dispatch no longer holds the one accepted attempt",
    });
  return faults;
}

/** Starts the next build on the same session, and judges what becomes of the message, also after a restart and more copies. */
async function upgrade(run: Run, sent: Sent): Promise<Outcome> {
  const { scenarios, host, gate, dir } = run;
  const { relay } = scenarios;
  const { words, delivery } = sent;
  // On the base again the session keeps no host records, so such a run cannot pass and is no control of a loss.
  const next = process.env.HOST_RECORDS_STAYS_ON_BASE === "1" ? "base" : "head";
  const floor = relay.deliveries.length;
  const takesBefore = gate.acceptReads.length;
  const copies = (): Json[] =>
    relay.deliveries
      .slice(floor)
      .filter((row) => row.session === host.id && row.data.includes(words));
  const save = (name: string, seen: Json, faults: readonly Fault[], more: Json = {}): void =>
    writeJson(join(dir, `${name}.json`), {
      ...more,
      next,
      faults,
      seen,
      takes: gate.acceptReads.slice(takesBefore).filter(({ message }) => message === sent.id),
      copies: copies().map((copy) => ({
        at: copy.at,
        sequence: copy.headers["Envoy-Stream-Seq"],
        isTheOriginal: copy.data === delivery.data,
        answers: relay.answers(copy).map(({ data }) => data),
      })),
    });

  await scenarios.changeBuild(host, next);
  const unlessLate = (error: unknown): undefined => {
    if (error instanceof DeadlineError) return undefined;
    throw error;
  };
  const returned = await until(
    "the original message to come to the upgraded session",
    () => copies().find((copy) => relay.answers(copy).length > 0),
    RETURN_MS
  ).catch(unlessLate);
  if (returned === undefined) await relay.redeliver(delivery);
  const settled = await relay.settled(host.id, words, floor).catch(unlessLate);
  await Bun.sleep(QUIET_MS);
  const first = await outcomeOf(run, sent);
  const faults = faultsOf(host, first);
  const dones =
    settled === undefined
      ? 0
      : relay.answers(settled).filter(({ data }) => data === "done").length;
  if (dones !== 1)
    faults.push({ code: "unsettled", text: `The relay got ${dones} done answers for the message` });
  // Without this message a session that shows nothing at all would look like one that lost the other.
  await scenarios.take(host, tag("after-the-upgrade")).catch((error: unknown) => {
    faults.push({ code: "session", text: `An ordinary message after it failed: ${error}` });
  });
  save("upgraded", first, faults, { isHandedByTheDriver: returned === undefined });
  await host.capture("upgraded");

  // The message is only brought again where it settled once. A step that fails here must not hide the faults from before.
  if (settled !== undefined)
    try {
      await scenarios.changeBuild(host, next);
      await relay.done(await relay.redeliver(delivery));
      await relay.replay(delivery);
      await Bun.sleep(QUIET_MS);
      const last = await outcomeOf(run, sent);
      const held = ({ rows, completions }: Json): string =>
        JSON.stringify([rows.map(({ uuid }: Json) => uuid), completions.map(({ id }: Json) => id)]);
      if (held(last) !== held(first))
        faults.push({
          code: "changed",
          text: `A restart and two more copies left ${last.rows.length} rows and ${last.completions.length} completions, not the ones from before`,
        });
      save("restarted", last, faults);
    } catch (error) {
      faults.push({ code: "session", text: `The restart and two more copies failed: ${error}` });
    }
  if (copies().some(({ data }) => data !== delivery.data))
    faults.push({ code: "envelope", text: "A copy was not the original envelope" });
  return { faults, shownAs: first.rows.map(({ form }: Json) => form) };
}

async function inMode(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean,
  mode: Mode
): Promise<Outcome> {
  const { rig, selection } = scenarios;
  const host = scenarios.host(dir, isAtTerminal);
  const gate = await openDispatchGate(rig, selection.placement, dir);
  const run: Run = { scenarios, host, gate, dir, mode };
  let hasFailed = true;
  try {
    let sent: Sent;
    try {
      host.reachDispatchBy(gate);
      await host.start(false, rig.basePlugin);
      await warmUp(run);
      sent = await killAfterTheAcceptance(run);
    } catch (error) {
      // Up to the kill only the base runs, so nothing that goes wrong there says anything of the upgrade.
      if (error instanceof Refusal) throw error;
      throw new Refusal(`The run did not reach the cut: ${error}`, { cause: error });
    }
    const outcome = await upgrade(run, sent);
    hasFailed = outcome.faults.length > 0;
    return outcome;
  } finally {
    try {
      await endHost(host, hasFailed);
    } finally {
      gate.close();
    }
  }
}

/**
 * The base release is killed after Dispatch accepted a person's message as its turn, and before the base noted that it had it.
 * Nobody has seen the message then, and Dispatch gives the attempt to no one again. So the upgraded session has to show it once:
 * in the bridge as a card, and at a terminal as the person's own words or as a card.
 */
export async function claudeKilledAfterAcceptBeforeNote(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean
): Promise<void> {
  const { rig, selection } = scenarios;
  if (selection.placement !== "local" || !rig.basePlugin)
    throw new Refusal(
      "upgrade/killed-after-accept-before-note is local and requires --base <40-hex commit>"
    );
  const verdicts: Verdict[] = [];
  for (const mode of ["steer", "aside"] as const) {
    let verdict: Verdict;
    try {
      verdict = { mode, ...(await inMode(scenarios, join(dir, mode), isAtTerminal, mode)) };
    } catch (error) {
      verdict = { mode, error };
    }
    verdicts.push(verdict);
    record(join(dir, "accepted-before-note-verdict.jsonl"), {
      ...verdict,
      error: verdict.error === undefined ? undefined : String(verdict.error),
      isRefused: verdict.error instanceof Refusal,
    });
  }
  const problems = verdicts.flatMap(({ mode, faults = [], error }) => [
    ...faults.map(({ text }) => `${mode}: ${text}`),
    ...(error === undefined ? [] : [`${mode}: ${error}`]),
  ]);
  if (problems.length === 0) return;
  const isRefused = verdicts.every(
    ({ faults = [], error }) =>
      faults.length === 0 && (error === undefined || error instanceof Refusal)
  );
  const text = problems.join(" ## ");
  const cause = verdicts.find(({ error }) => error !== undefined)?.error;
  throw isRefused ? new Refusal(text, { cause }) : new Error(text, { cause });
}
