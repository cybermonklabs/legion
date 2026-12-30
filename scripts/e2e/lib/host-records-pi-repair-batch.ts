import assert from "node:assert/strict";
import { join } from "node:path";
import { jetstreamManager } from "@nats-io/jetstream";
import { asSetup, premise, reached } from "./host-records-codex-code-mode";
import type { PiHost, SaveHold } from "./host-records-pi-host";
import { untilHeld, whileHeld } from "./host-records-pi-kill-in-save";
import { piTag, saysItMayBeARepeat } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { DeadlineError, type Json, record, rowText, until } from "./host-records-runtime";

const STREAM = "ENVOY_NOTIFICATIONS";
const STEP_MS = 60_000;
const LATER_MAIL_MS = 45_000;
const STREAM_COPY_MS = 180_000;
const QUIET_MS = 5_000;
/** The plugin gives a read of an attempt up after ten seconds. */
const READ_LIMIT_MS = 9_000;

const READ = /^\/api\/v\d+\/messages\/([^/]+)$/;
const ACCEPT = /^\/api\/v\d+\/messages\/([^/]+)\/deliveries\/\d+\/(?:accept|state)$/;
const REPLY = /^\/api\/v\d+\/messages\/([^/]+)\/reply$/;

type Rule = "holds-reads" | "holds-replies" | "refuses-accepts" | "refuses-replies";

/** One request of the host about one message. */
export interface Call {
  readonly at: number;
  readonly kind: "read" | "accept" | "reply";
  readonly message: string;
  readonly method: string;
  readonly path: string;
  readonly sent?: Json;
  held?: true;
  /** What became of it, once that is known: Dispatch's status, that the route refused it, or that the host gave it up while the route held it. */
  end?: number | "refused" | "given up";
}

function kindOf(method: string, path: string): Pick<Call, "kind" | "message"> | undefined {
  const [read, accept, reply] = [READ, ACCEPT, REPLY].map((each) => each.exec(path)?.[1]);
  if (method === "GET" && read !== undefined) return { kind: "read", message: read };
  if (method !== "GET" && accept !== undefined) return { kind: "accept", message: accept };
  if (method === "POST" && reply !== undefined) return { kind: "reply", message: reply };
  return undefined;
}

/** One host's route to Dispatch. Its rules hold at the same time, and each concerns one kind of request alone. */
export class RepairRoute {
  readonly url: string;
  readonly calls: Call[] = [];
  private readonly rules = new Set<Rule>();
  private readsGo = Promise.withResolvers<void>();
  private repliesGo = Promise.withResolvers<void>();
  private readonly stop: () => void;
  constructor(
    private readonly target: string,
    private readonly evidence: string
  ) {
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      idleTimeout: 0,
      fetch: (request) => this.pass(request),
    });
    server.unref();
    this.stop = () => void server.stop(true);
    this.url = `http://127.0.0.1:${server.port}`;
  }
  begin(rule: Rule): void {
    if (rule === "holds-reads") this.readsGo = Promise.withResolvers<void>();
    if (rule === "holds-replies") this.repliesGo = Promise.withResolvers<void>();
    this.rules.add(rule);
    record(this.evidence, { at: Date.now(), begins: rule });
  }
  end(rule: Rule): void {
    this.rules.delete(rule);
    if (rule === "holds-reads") this.readsGo.resolve();
    if (rule === "holds-replies") this.repliesGo.resolve();
    record(this.evidence, { at: Date.now(), ends: rule });
  }
  of(kind: Call["kind"], message: string): Call[] {
    return this.calls.filter((call) => call.kind === kind && call.message === message);
  }
  close(): void {
    this.readsGo.resolve();
    this.repliesGo.resolve();
    this.stop();
  }
  private async pass(request: Request): Promise<Response> {
    const { pathname, search } = new URL(request.url);
    const { method } = request;
    const body = method === "GET" ? undefined : await request.text();
    const named = kindOf(method, pathname);
    const call: Call | undefined =
      named === undefined
        ? undefined
        : {
            at: Date.now(),
            ...named,
            method,
            path: pathname,
            ...(named.kind === "reply" && body ? { sent: JSON.parse(body) as Json } : {}),
          };
    if (call !== undefined) this.calls.push(call);
    const ended = (end: NonNullable<Call["end"]>): void => {
      if (call === undefined) return;
      call.end = end;
      record(this.evidence, { ...call, endedAt: Date.now() });
    };
    const isHeldRead = call?.kind === "read" && this.rules.has("holds-reads");
    const isHeldReply = call?.kind === "reply" && this.rules.has("holds-replies");
    if (call !== undefined && (isHeldRead || isHeldReply)) {
      call.held = true;
      await (isHeldRead ? this.readsGo : this.repliesGo).promise;
      if (request.signal.aborted) {
        ended("given up");
        return new Response(null, { status: 499 });
      }
    }
    if (
      (call?.kind === "accept" && this.rules.has("refuses-accepts")) ||
      (call?.kind === "reply" && this.rules.has("refuses-replies"))
    ) {
      ended("refused");
      const key = request.headers.get("idempotency-key");
      return Response.json(
        { code: "FORBIDDEN", error: "the proof's route to Dispatch refuses this" },
        { status: 403, headers: key === null ? {} : { "idempotency-key": key } }
      );
    }
    const headers = new Headers(request.headers);
    for (const name of ["host", "content-length"]) headers.delete(name);
    headers.set("accept-encoding", "identity");
    const answer = await fetch(`${this.target}${pathname}${search}`, { method, headers, body });
    const whole = answer.status === 204 ? null : await answer.arrayBuffer();
    ended(answer.status);
    const given = new Headers(answer.headers);
    for (const name of ["content-length", "transfer-encoding"]) given.delete(name);
    return new Response(whole, { status: answer.status, headers: given });
  }
}

export interface Run {
  readonly scenarios: PiScenarios;
  readonly host: PiHost;
  readonly route: RepairRoute;
  /** A delivery that the stream itself gave the session, and that names the stream. */
  readonly ordinary: Json;
}

/** The session's mail, which the stream keeps on these consumers until `letGo`. */
interface MailHold {
  readonly consumers: readonly Json[];
  readonly letGo: () => Promise<void>;
}

/** A message that the agent read in a process which was killed before the message's line was saved. */
export interface Unsaved {
  readonly words: string;
  readonly id: string;
  readonly delivery: Json;
  /** The place in the relay's deliveries at which the second process started. */
  readonly from: number;
  readonly mail: MailHold;
}

export async function attemptsOf({ host }: Run, id: string): Promise<Json[]> {
  premise(/^[0-9a-f-]{36}$/.test(id), `Dispatch gave the message the id ${id}`);
  return host.dispatchSql(
    `select row_to_json(t) from (select attempt,state,error,accepted_at is not null as accepted,withdrawn_at is not null as withdrawn from public.message_deliveries where message_id='${id}' order by attempt) t`
  );
}

export async function noteStage(run: Run, stage: string, { id, words }: Unsaved, more: Json = {}): Promise<void> {
  const { scenarios, host, route } = run;
  const rows = await scenarios.rows(host, words);
  scenarios.note(host, `repair-${stage}`, {
    at: Date.now(),
    session: host.id,
    storage: host.storage,
    id,
    words,
    rows: rows.map((row) => ({
      card: row.card,
      saysItMayBeARepeat: saysItMayBeARepeat(rowText(row)),
      text: rowText(row),
    })),
    attempts: await attemptsOf(run, id),
    replies: await scenarios.relay.repliesTo(id),
    calls: route.calls.filter(({ message }) => message === id),
    ...more,
  });
  await host.capture(`repair-${stage}`);
}

async function mailConsumers({ scenarios, host }: Pick<Run, "scenarios" | "host">): Promise<Json[]> {
  const { consumers } = await jetstreamManager(scenarios.relay.connection);
  const found: Json[] = [];
  for await (const { name, created, config, paused, num_ack_pending } of consumers.list(STREAM)) {
    const subjects = config.filter_subjects ?? [config.filter_subject];
    if (config.ack_policy !== "none" && subjects.includes(`notifications.agent.${host.id}`))
      found.push({ name, created, paused: paused === true, unanswered: num_ack_pending });
  }
  return found.sort((one, other) => one.name.localeCompare(other.name));
}

/** Holds the session's mail at a moment when it owes no answer, since the listener makes a consumer that is owed one again at the next start. */
async function holdMail(run: Run): Promise<MailHold> {
  const { scenarios, host } = run;
  await until(
    "the session to owe the stream no answer",
    async () => {
      const found = await mailConsumers(run);
      return found.length > 0 && found.every(({ unanswered }) => unanswered === 0) ? true : undefined;
    },
    STEP_MS
  );
  const letGo = await scenarios.relay.holdMail(host.id);
  const consumers = await mailConsumers(run);
  premise(
    consumers.length > 0 && consumers.every(({ paused, unanswered }) => paused && unanswered === 0),
    `The stream does not hold the session's mail: ${JSON.stringify(consumers)}`
  );
  return { consumers, letGo };
}

export async function theHoldStands(run: Run, { mail }: Unsaved): Promise<void> {
  const now = await asSetup(mailConsumers(run));
  const named = (consumers: readonly Json[]): string =>
    JSON.stringify(consumers.map(({ name, created }) => [name, created]));
  premise(
    named(now) === named(mail.consumers) && now.every(({ paused }) => paused),
    `The hold of the session's mail did not outlast the new start: ${JSON.stringify({ before: mail.consumers, now })}`
  );
}

const envelopeOf = (data: string): Json => JSON.parse(data) as Json;

function attemptIn(data: string): number {
  const { payload } = envelopeOf(data);
  return (typeof payload === "string" ? envelopeOf(payload) : payload).delivery.attempt;
}

/** Gives the session the attempt that the stream holds, as the stream would: with its own subject, place and time. */
async function giveHeld(
  { scenarios: { relay }, host, ordinary }: Run,
  words: string,
  attempt = 1
): Promise<Json> {
  const subject = `notifications.agent.${host.id}`;
  const { streams } = await jetstreamManager(relay.connection);
  const stored = await until(
    "Envoy to store the person's message",
    async () => {
      const last = await streams.getMessage(STREAM, { last_by_subj: subject });
      return last?.string().includes(words) && attemptIn(last.string()) === attempt
        ? last
        : undefined;
    },
    STEP_MS
  );
  const streamId: unknown = [ordinary.headers["Envoy-Stream-Id"]].flat()[0];
  premise(typeof streamId === "string" && streamId !== "", "An ordinary delivery does not name its stream");
  return relay.deliverDirectly(host.id, stored.string(), {
    subject,
    streamId,
    streamSeq: stored.seq,
    storedAt: stored.time.toISOString(),
  });
}

/**
 * The person sends the lost message again in its other mode, and the session gets what Envoy stored for that.
 * In the same mode a message keeps its key, so Envoy takes the Retry for a duplicate and stores nothing.
 */
export async function giveRetry(run: Run, { id, words, delivery: first }: Unsaved): Promise<Json> {
  const { scenarios: { relay }, host } = run;
  await relay.offers(host.id, "aside");
  const answer = await relay.retryPerson(id, "aside");
  premise(
    answer.attempt === 2 && answer.duplicate !== true,
    `Envoy did not store the Retry as attempt 2: ${JSON.stringify(answer)}`
  );
  const delivery = await giveHeld(run, words, 2);
  const key = envelopeOf(delivery.data).dedupe_key;
  premise(
    typeof key === "string" && key !== envelopeOf(first.data).dedupe_key,
    `The Retry has no key of its own: ${key}`
  );
  return delivery;
}

export function theStreamStillHolds({ scenarios, host }: Run, { words, from }: Unsaved, given: readonly Json[]): void {
  premise(
    scenarios.relay.deliveries
      .slice(from)
      .every((row) => row.session !== host.id || !row.data.includes(words) || given.includes(row)),
    "The stream gave the second process a copy while the session's mail was held"
  );
}

/** Holds a file's own append of one message's line, and the whole program with it. */
export interface LineGate {
  hold(words: string, note: string, isNoted: boolean): Promise<SaveHold>;
}

/**
 * The agent reads a person's message and the program is killed before the message's line is saved.
 * With a gate the session keeps files, and the program stands still at the line, so the agent does not read the message.
 * Dispatch gave the session the attempt for a `typed` message, and refused it for a `card`.
 * The stream holds its own copy from before the message until the run lets it go. Until then only the run gives the session a copy.
 */
export async function readAndLost(
  run: Run,
  as: "typed" | "card",
  gate?: LineGate
): Promise<Unsaved> {
  const { scenarios, host, route } = run;
  const { relay, door } = scenarios;
  const words = piTag(`read-and-lost-as-a-${as}`);
  if (as === "card") route.begin("refuses-accepts");
  const mail = await asSetup(holdMail(run));
  const note = as === "typed" ? "acceptance-attempt" : "hand-over";
  const hold = await asSetup(
    gate === undefined ? host.holdSave([words]) : gate.hold(words, note, true)
  );
  const lost = await whileHeld(hold, async () => {
    const { id } = await asSetup(relay.person(host.id, words, "steer"));
    const delivery = await asSetup(giveHeld(run, words));
    await asSetup(untilHeld(hold));
    if (gate === undefined)
      await reached(
        "the agent to read the message",
        () => (door.requests(words).length > 0 ? true : undefined),
        STEP_MS
      );
    relay.assertHeld(delivery);
    await asSetup(host.kill());
    return { words, id: id as string, delivery, mail };
  });
  if (as === "card") route.end("refuses-accepts");
  premise(
    (await asSetup(scenarios.rows(host, words))).length === 0,
    "The store kept the message's line, so nothing was lost"
  );
  const notes = (kind: string): Promise<boolean> =>
    asSetup(scenarios.records(host, kind)).then((found) =>
      found.some(
        ({ payload }) =>
          payload.identity?.person?.id === lost.id && payload.identity.person.attempt === 1
      )
    );
  premise(await notes("acceptance-attempt"), "The first process did not save that it asked for the turn");
  premise(
    (await notes("hand-over")) === (as === "card"),
    `The first process did not hand the message over as a ${as}`
  );
  const attempts = await asSetup(attemptsOf(run, lost.id));
  premise(
    attempts.length === 1 && attempts[0]!.accepted === (as === "typed") && attempts[0]!.error === null,
    `Dispatch does not hold the first attempt as that of a ${as}: ${JSON.stringify(attempts)}`
  );
  premise(
    as === "typed" || route.of("accept", lost.id).some(({ end }) => end === "refused"),
    "The route did not refuse the first attempt's turn"
  );
  const from = relay.deliveries.length;
  const unsaved = { ...lost, from };
  await asSetup(noteStage(run, "killed", unsaved));
  await asSetup(host.start(true));
  await theHoldStands(run, unsaved);
  return unsaved;
}

/** Presses Stop on the busy turn. The answer must not name a message that the agent may have had. */
export async function stopped(
  { scenarios, host }: Run,
  { busy, turnId }: { readonly busy: string; readonly turnId: string },
  id: string
): Promise<Json> {
  const answer = await scenarios.relay.interrupt(host.id, turnId);
  scenarios.model.release(busy);
  scenarios.note(host, "repair-stop-answer", { id, answer });
  assert.equal(answer.outcome, "stopped", JSON.stringify(answer));
  premise(Array.isArray(answer.withdrawn), `The Stop's answer names no messages: ${JSON.stringify(answer)}`);
  return answer;
}

/** Lets the read of the attempt go, which the session must not have given up while the route held it. */
async function letTheReadGo(route: RepairRoute, read: Call): Promise<void> {
  const heldMs = Date.now() - read.at;
  route.end("holds-reads");
  const end = await reached("the held read to end", () => read.end, STEP_MS);
  premise(
    end === 200 && heldMs < READ_LIMIT_MS,
    `The session's read of the attempt ended with ${end} after the route had held it for ${heldMs} ms`
  );
}

export function saysNotRun(answer: Json, id: string): boolean {
  return answer.withdrawn.includes(id);
}

/** Fails unless the attempt ended with a Stop whose result nobody knows, said to its person once, and never showed again. */
export async function endedAsNotKnown(run: Run, { id, words }: Unsaved, attempt: number, when: string): Promise<void> {
  const { scenarios, host } = run;
  const said = async (): Promise<string[]> => {
    const own = (await attemptsOf(run, id)).filter((each) => each.attempt === attempt);
    return [
      ...own.flatMap(({ error }) => (typeof error === "string" && error !== "" ? [error] : [])),
      ...(await scenarios.relay.repliesTo(id)),
    ];
  };
  await until(
    "Dispatch to say what became of the stopped message",
    async () => ((await said()).length > 0 ? true : undefined),
    120_000
  );
  await Bun.sleep(QUIET_MS);
  const all = await said();
  assert.equal(all.length, 1, `${when} the person was told ${all.length} times: ${JSON.stringify(all)}`);
  premise(
    !all[0]!.includes("could not save in time"),
    `${when} the session had not saved the Stop in time, which hides what a saved Stop is told as`
  );
  assert.match(
    all[0]!,
    /already had this message when it was stopped\. Its outcome is not known/i,
    `${when} the person was told something else`
  );
  const own = (await attemptsOf(run, id)).find((each) => each.attempt === attempt);
  assert.equal(own?.withdrawn, false, `${when} Dispatch says that the message was taken back`);
  assert.equal(
    (await scenarios.outcome(host, id, attempt))?.payload.outcome.kind,
    "stop-not-known",
    `${when} the records do not say what the person was told`
  );
  assert.equal(
    (await scenarios.rows(host, words)).length,
    0,
    `${when} a message whose person was told that its outcome is not known shows again`
  );
}

/** Lets the stream give the session its own copy of the message, and waits until the session has settled it. */
async function streamCopySettled({ scenarios, host }: Run, { words, mail }: Unsaved): Promise<void> {
  const floor = scenarios.relay.deliveries.length;
  await asSetup(mail.letGo());
  await scenarios.relay.settled(host.id, words, floor, STREAM_COPY_MS);
  await Bun.sleep(QUIET_MS);
}

async function showsWithin({ scenarios, host }: Run, words: string, ms: number): Promise<boolean> {
  try {
    await until(
      `later mail ${words} to show`,
      async () => ((await scenarios.rows(host, words)).length > 0 ? true : undefined),
      ms
    );
    return true;
  } catch (error) {
    if (error instanceof DeadlineError) return false;
    throw error;
  }
}

export async function onOwnRoute(
  scenarios: PiScenarios,
  dir: string,
  work: (run: Run) => Promise<void>,
  storage: PiHost["storage"] = "sql",
  beforeStart: (host: PiHost) => void = () => {}
): Promise<void> {
  const host = scenarios.pi(dir, { storage });
  beforeStart(host);
  const route = new RepairRoute(scenarios.rig.dispatch, join(dir, "route-to-dispatch.jsonl"));
  host.dispatch = route.url;
  const unwatch = scenarios.relay.watchTurns(host.id);
  try {
    await asSetup(host.start());
    const ordinary = await asSetup(scenarios.take(host, piTag("ordinary"), true));
    await work({ scenarios, host, route, ordinary });
  } finally {
    unwatch();
    route.close();
  }
}

/** The agent had a typed message. After a kill it comes back, and the person presses Stop while the session still reads at Dispatch what became of it. */
export async function piStoppedWhileRead(scenarios: PiScenarios, dir: string): Promise<void> {
  await onOwnRoute(scenarios, dir, async (run) => {
    const { host, route } = run;
    const { relay } = scenarios;
    const lost = await readAndLost(run, "typed");
    const turn = await asSetup(scenarios.busyTurn(host));
    theStreamStillHolds(run, lost, []);
    route.begin("holds-reads");
    const copy = await asSetup(relay.redeliver(lost.delivery));
    const read = await reached(
      "the session to read the attempt at Dispatch",
      () => route.of("read", lost.id).find(({ held }) => held === true),
      STEP_MS
    );
    const answer = await stopped(run, turn, lost.id);
    await letTheReadGo(route, read);
    theStreamStillHolds(run, lost, [copy]);
    await asSetup(noteStage(run, "stopped", lost, { answer }));
    assert(
      !saysNotRun(answer, lost.id),
      "The Stop's answer says that a message which the agent had already read was not run"
    );
    await relay.done(copy);
    await endedAsNotKnown(run, lost, 1, "After the Stop,");
    await streamCopySettled(run, lost);
    await endedAsNotKnown(run, lost, 1, "After the stream's own copy,");
    await scenarios.restart(host);
    await relay.done(await relay.redeliver(lost.delivery));
    await endedAsNotKnown(run, lost, 1, "After a restart,");
    await noteStage(run, "ended", lost);
  });
}

/** The agent read a card whose line a kill lost. The person's Retry of it is then taken as their own turn, and may be a repeat. */
export async function piRetryAfterAnUnsavedCard(scenarios: PiScenarios, dir: string): Promise<void> {
  await onOwnRoute(scenarios, dir, async (run) => {
    const { host } = run;
    const { relay } = scenarios;
    const lost = await readAndLost(run, "card");
    theStreamStillHolds(run, lost, []);
    const { attempt, delivery } = await asSetup(relay.retryDirectly(host.id, lost.id, lost.delivery));
    premise(attempt === 2, `The Retry is attempt ${attempt}`);
    const rows = await scenarios.shown(host, lost.words);
    await relay.done(delivery);
    theStreamStillHolds(run, lost, [delivery]);
    await asSetup(noteStage(run, "retried", lost));
    const [, retry] = await asSetup(attemptsOf(run, lost.id));
    premise(retry?.accepted === true, `Dispatch did not give the session the Retry: ${JSON.stringify(retry)}`);
    assert.equal(
      rows[0]!.card,
      false,
      "A Retry that Dispatch gave the session shows as a card, not as the person's own turn"
    );
    const shown = rowText(rows[0]!);
    assert(shown.startsWith(lost.words), "The Retry does not begin with the person's own words");
    assert(
      saysItMayBeARepeat(shown),
      "The Retry of a card that the agent had read came without the line that it may be a repeat"
    );
    await streamCopySettled(run, lost);
    const all = await scenarios.rows(host, lost.words);
    await noteStage(run, "stream-copy", lost);
    assert(
      all.every((row) => saysItMayBeARepeat(rowText(row))),
      "A further copy of the message came without the line that it may be a repeat"
    );
    await scenarios.restart(host);
    await relay.done(await relay.redeliver(delivery));
    await Bun.sleep(QUIET_MS);
    assert.equal(
      (await scenarios.rows(host, lost.words)).length,
      all.length,
      "The Retry showed again after a restart"
    );
    await noteStage(run, "ended", lost);
  });
}

/** Dispatch refuses the answer to a Stop. The session's later mail must not wait for it, and the person is still told once Dispatch takes answers again. */
export async function piRefusedStopAnswer(scenarios: PiScenarios, dir: string): Promise<void> {
  await onOwnRoute(scenarios, dir, async (run) => {
    const { host, route } = run;
    const { relay } = scenarios;
    const lost = await readAndLost(run, "card");
    const turn = await asSetup(scenarios.busyTurn(host));
    theStreamStillHolds(run, lost, []);
    route.begin("holds-reads");
    route.begin("refuses-replies");
    const copy = await asSetup(relay.redeliver(lost.delivery));
    const read = await reached(
      "the session to read the attempt at Dispatch",
      () => route.of("read", lost.id).find(({ held }) => held === true),
      STEP_MS
    );
    const answer = await stopped(run, turn, lost.id);
    assert(
      !saysNotRun(answer, lost.id),
      "The Stop's answer says that a card which the agent had already read was not run"
    );
    await reached(
      "the route to refuse the answer about the stopped message",
      () => route.of("reply", lost.id).find(({ end }) => end === "refused"),
      STEP_MS
    );
    await letTheReadGo(route, read);
    theStreamStillHolds(run, lost, [copy]);

    const first = piTag("behind-the-refused-answer");
    const { envelope } = await asSetup(relay.publish(host.id, first));
    await asSetup(relay.deliverDirectly(host.id, JSON.stringify(envelope)));
    const isFirstShown = await showsWithin(run, first, LATER_MAIL_MS);
    await asSetup(noteStage(run, "later-mail", lost, { answer, first, isFirstShown }));
    assert(isFirstShown, "Later mail waits for as long as Dispatch refuses the answer to a Stop");
    const second = piTag("behind-it-from-the-stream");
    await asSetup(lost.mail.letGo());
    await asSetup(relay.publish(host.id, second));
    assert(
      await showsWithin(run, second, STREAM_COPY_MS),
      "Later mail from the stream waits for as long as Dispatch refuses the answer to a Stop"
    );
    premise(
      route.of("reply", lost.id).every(({ end }) => end === "refused"),
      "Dispatch took an answer about the stopped message while the route refused it"
    );

    route.end("refuses-replies");
    await asSetup(host.prompt(piTag("a-turn-that-ends")));
    await relay.done(copy);
    await endedAsNotKnown(run, lost, 1, "Once Dispatch took answers again,");
    await scenarios.restart(host);
    await relay.done(await relay.redeliver(lost.delivery));
    await endedAsNotKnown(run, lost, 1, "After a restart,");
    for (const words of [first, second])
      assert.equal((await scenarios.rows(host, words)).length, 1, "Later mail does not show once");
    await noteStage(run, "ended", lost);
  });
}

/** A Stop takes a typed Retry out of Oh My Pi's queue, Dispatch refuses the answer about it, and the program is killed. The Retry must not come back. */
export async function piStoppedRetryKilled(scenarios: PiScenarios, dir: string): Promise<void> {
  await onOwnRoute(scenarios, dir, async (run) => {
    const { host, route } = run;
    const { relay } = scenarios;
    const lost = await readAndLost(run, "card");
    const turn = await asSetup(scenarios.busyTurn(host));
    theStreamStillHolds(run, lost, []);
    const queued = (await asSetup(host.state())).queued as number;
    const { attempt, delivery } = await asSetup(relay.retryDirectly(host.id, lost.id, lost.delivery));
    premise(attempt === 2, `The Retry is attempt ${attempt}`);
    await reached(
      "Oh My Pi to queue the Retry",
      async () => ((await host.state()).queued > queued ? true : undefined),
      STEP_MS
    );
    route.begin("refuses-replies");
    const answer = await stopped(run, turn, lost.id);
    assert(
      !saysNotRun(answer, lost.id),
      "The Stop's answer says that a Retry of a card which the agent had already read was not run"
    );
    await reached(
      "the route to refuse the answer about the stopped Retry",
      () => route.of("reply", lost.id).find(({ end }) => end === "refused"),
      STEP_MS
    );
    assert.equal(
      (await scenarios.rows(host, lost.words)).length,
      0,
      "A Retry that the Stop met in Oh My Pi's queue shows after the Stop's answer"
    );
    await asSetup(host.kill());
    const [, retry] = await asSetup(attemptsOf(run, lost.id));
    premise(
      retry?.accepted === true && retry.error === null && retry.withdrawn === false,
      `Dispatch already knows how the Retry ended: ${JSON.stringify(retry)}`
    );
    await asSetup(noteStage(run, "stopped-and-killed", lost, { answer }));
    route.end("refuses-replies");
    await asSetup(host.start(true));
    await theHoldStands(run, lost);
    theStreamStillHolds(run, lost, [delivery]);
    const again = await asSetup(relay.redeliver(delivery));
    await relay.done(again);
    await Bun.sleep(QUIET_MS);
    theStreamStillHolds(run, lost, [delivery, again]);
    await asSetup(noteStage(run, "came-back", lost));
    assert.equal(
      (await scenarios.rows(host, lost.words)).length,
      0,
      "A Retry that a Stop had taken back shows again after a kill"
    );
    await endedAsNotKnown(run, lost, 2, "After the kill,");
    await streamCopySettled(run, lost);
    await noteStage(run, "first-attempt-came-back", lost);
  });
}
