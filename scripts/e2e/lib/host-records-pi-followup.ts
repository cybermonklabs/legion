import assert from "node:assert/strict";
import { randomInt } from "node:crypto";
import { readdirSync } from "node:fs";
import { join } from "node:path";
import { asSetup, premise, reached } from "./host-records-codex-code-mode";
import {
  capture,
  childRows,
  childrenOf,
  type Run as ChildRun,
  completedChildAnswer,
  copyOf,
  doneFor,
  exposuresOf,
  holdEvents,
  journalAt,
  type Mail,
  PARK_MS,
  post,
  savedOnce,
  storedTurn,
} from "./host-records-pi-child-save";
import {
  forEvidence,
  orNothing,
  quoted,
  selectedStorage,
  thenEnds,
  thenEvidence,
} from "./host-records-pi-follow-saves";
import type { PiHost } from "./host-records-pi-host";
import {
  attemptsOf,
  type Call,
  endedAsNotKnown,
  giveRetry,
  noteStage,
  onOwnRoute,
  readAndLost,
  type Run,
  saysNotRun,
  stopped,
  theHoldStands,
  theStreamStillHolds,
  type Unsaved,
} from "./host-records-pi-repair-batch";
import { FileAppendGate } from "./host-records-pi-repeat";
import { piRows, piTag, saysItMayBeARepeat, teamTopic } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { DeadlineError, type Json, record, rowText } from "./host-records-runtime";

const STEP_MS = 60_000;
const SHOWS_MS = 120_000;
const TOLD_MS = 20_000;
const QUIET_MS = 5_000;
const CHILD_MS = 180_000;
const STREAM_COPY_MS = 180_000;
/** The plugin's own limit for a subagent that a message must wake. */
const WAKE_LIMIT_MS = 30_000;
/** Longer than the plugin's longest timer and the listener's longest wait, which are both 30 s. */
const LAST_QUIET_MS = 35_000;
/** The plugin's own limit for a Stop's save. An older build has no file to import it from. */
const STOP_LIMIT_MS = 1_500;
/** Within that limit, and longer than the driver needs to read the records. */
const SLOW_SAVE_MS = 800;
/** The plugin logs this once Oh My Pi holds a typed input. Oh My Pi's own count leaves a waiting Aside out. */
const SUBMITTED = "envoy: typed input submitted";
const CARD_ATTEMPT = /^ *attempt: (\d+)$/m;

async function journalPaths(host: PiHost, words: string): Promise<string[]> {
  if (host.storage === "file") {
    const directory = join(host.root, "sessions");
    return readdirSync(directory, { recursive: true })
      .map((name) => join(directory, String(name)))
      .filter((path) => path.endsWith(".jsonl"));
  }
  const holds = `right(path,6)='.jsonl' and position(${quoted(words)} in content) > 0`;
  const rows = await host.sql(
    `select row_to_json(t) from (select path from public.omp_session_files where ${holds} union select path from public.omp_session_files_parts where ${holds}) t`
  );
  return rows.map(({ path }) => path);
}

/** The lines that show a message in any conversation of the program, its subagents' too. */
async function shownAnywhere(host: PiHost, words: string): Promise<Json[]> {
  const found: Json[] = [];
  for (const path of await journalPaths(host, words))
    for (const row of piRows(await journalAt(host, path), path))
      if (rowText(row).includes(words)) found.push(row);
  return found;
}

async function onEitherStore(
  scenarios: PiScenarios,
  dir: string,
  row: string,
  work: (run: Run, gate: FileAppendGate | undefined) => Promise<void>
): Promise<void> {
  const storage = selectedStorage(row);
  let gate: FileAppendGate | undefined;
  await onOwnRoute(scenarios, dir, (run) => work(run, gate), storage, (host) => {
    if (storage === "file") gate = new FileAppendGate(host);
  });
}

/** A step that ends with a done answer to Envoy. Another end is a fault with a sentence of its own. */
async function endsWithDone(step: () => Promise<unknown>, what: string): Promise<void> {
  try {
    await step();
  } catch (error) {
    if (error instanceof DeadlineError) assert.fail(`Envoy got no done answer for ${what}`);
    throw error;
  }
}

const isDone = ({ data }: Json): boolean => data === "done";

async function answeredDone(
  { scenarios: { relay } }: Pick<Run, "scenarios">,
  delivery: Json,
  what: string
): Promise<void> {
  const done = await orNothing(
    `Envoy to be answered done for ${what}`,
    () => {
      if (relay.failure) throw relay.failure;
      return relay.answers(delivery).find(isDone);
    },
    SHOWS_MS
  );
  assert(done, `Envoy got no done answer for ${what}`);
}

/** Lets the stream give the session its own copy of each attempt, and waits until the session has settled them all. */
async function streamCopiesSettled(
  { scenarios: { relay }, host }: Run,
  { mail }: Unsaved,
  attempts: readonly Json[]
): Promise<void> {
  const floor = relay.deliveries.length;
  await asSetup(mail.letGo());
  for (const [index, { headers }] of attempts.entries()) {
    const sequence = Number([headers["Envoy-Stream-Seq"]].flat()[0]);
    const copies = (): Json[] => {
      if (relay.failure) throw relay.failure;
      return relay.deliveries
        .slice(floor)
        .filter(
          (row) =>
            row.session === host.id &&
            Number([row.headers["Envoy-Stream-Seq"]].flat()[0]) === sequence
        );
    };
    const what = `the stream's own copy of attempt ${index + 1}`;
    await reached(`the session to get ${what}`, () => copies()[0], STREAM_COPY_MS);
    const settled = await orNothing(
      `Envoy to be answered done for ${what}`,
      () => copies().find((copy) => relay.answers(copy).some(isDone)),
      STREAM_COPY_MS
    );
    assert(settled, `Envoy got no done answer for ${what}`);
  }
}

/** The attempt that a line shows. A card names its own, and Dispatch gives the session only one attempt as the person's own turn. */
const attemptShown = (row: Json, turn: number): number =>
  row.card ? Number(CARD_ATTEMPT.exec(rowText(row))?.[1] ?? Number.NaN) : turn;

/**
 * A kill loses the line of a person's typed message that Dispatch gave the session.
 * The person's Retry then shows once, as a card that says that it may be a repeat.
 * The first attempt has a key of its own, so its late copy is another message to the records and shows once too, with the same words.
 */
export async function piTypedRetryAfterAKill(scenarios: PiScenarios, dir: string): Promise<void> {
  await onEitherStore(scenarios, dir, "repeat/typed-retry-after-a-kill", async (run, gate) => {
    const { host } = run;
    const { relay } = scenarios;
    const lost = await readAndLost(run, "typed", gate);
    theStreamStillHolds(run, lost, []);
    const delivery = await asSetup(giveRetry(run, lost));
    const rows = await orNothing(
      "the Retry to show",
      async () => {
        const found = await scenarios.rows(host, lost.words);
        return found.length > 0 ? found : undefined;
      },
      SHOWS_MS
    );
    assert(rows, "The person's Retry of a message that a kill lost does not show");
    theStreamStillHolds(run, lost, [delivery]);
    const [, retry] = await asSetup(attemptsOf(run, lost.id));
    premise(
      retry?.accepted === false,
      `Dispatch does not refuse a turn for the Retry of an attempt that it had given: ${JSON.stringify(retry)}`
    );
    const shows = async (when: string, attempts: readonly number[]): Promise<void> => {
      await Bun.sleep(QUIET_MS);
      const all = await shownAnywhere(host, lost.words);
      assert.deepEqual(
        all.map((row) => attemptShown(row, 1)).sort(),
        attempts,
        `${when} the conversations do not show each attempt that came exactly once`
      );
      assert(
        all.every((row) => saysItMayBeARepeat(rowText(row))),
        `${when} a line does not say that it may be a repeat`
      );
    };
    await thenEvidence(
      dir,
      async () => {
        assert.equal(
          rows[0]!.card,
          true,
          "The Retry shows as the person's own turn, although Dispatch did not give it to the session"
        );
        assert(
          saysItMayBeARepeat(rowText(rows[0]!)),
          "The Retry of a message that the agent may have had before a kill came without the line that it may be a repeat"
        );
        await answeredDone(run, delivery, "the person's Retry");
        await shows("After the Retry,", [2]);
      },
      () => noteStage(run, "typed-retried", lost)
    );
    await thenEvidence(
      dir,
      async () => {
        await streamCopiesSettled(run, lost, [lost.delivery, delivery]);
        await shows("After the stream's own copies,", [1, 2]);
      },
      () => noteStage(run, "typed-stream-copies", lost)
    );
    await asSetup(scenarios.restart(host));
    await thenEvidence(
      dir,
      async () => {
        for (const each of [lost.delivery, delivery])
          await answeredDone(
            run,
            await asSetup(relay.redeliver(each)),
            "a copy that came again after a restart"
          );
        await shows("After a restart,", [1, 2]);
      },
      () => noteStage(run, "typed-restarted", lost)
    );
  });
}

interface SlowSave {
  readonly isMet: () => Promise<boolean>;
  readonly end: () => Promise<void>;
}

/** PostgreSQL takes its time for the save of this message's Stop, and for no other save. */
async function slowStopSave(host: PiHost, id: string): Promise<SlowSave> {
  const name = `host_records_slow_stop_${randomInt(1, 2 ** 31)}`;
  const met = `public.${name}_met`;
  const path = quoted(await host.sqlTranscriptPath());
  await host.sql(
    `create sequence ${met}; create function public.${name}() returns trigger language plpgsql as $$ begin if new.path = ${path} and position('"stoppedAt"' in new.content) > 0 and position(${quoted(id)} in new.content) > 0 then perform nextval('${met}'); perform pg_sleep(${SLOW_SAVE_MS / 1_000}); end if; return new; end $$; create trigger ${name} before insert or update of content on public.omp_session_files_parts for each row execute function public.${name}()`
  );
  return {
    isMet: async () => {
      const [row] = await host.sql(`select json_build_object('isMet', is_called) from ${met}`);
      return row?.isMet === true;
    },
    end: async () => {
      await host.sql(`drop function public.${name}() cascade; drop sequence ${met}`);
    },
  };
}

interface Told {
  readonly reply: Call;
  /** The records of the Stop that the session's store held once the reply was on its way to Dispatch. */
  readonly stops: readonly Json[];
  readonly readAfterMs: number;
}

async function firstTold({ scenarios, host, route }: Run, id: string, attempt: number): Promise<Told | undefined> {
  const reply = await orNothing(
    "the session to tell Dispatch what became of the stopped message",
    () => route.of("reply", id).find(({ held }) => held === true),
    TOLD_MS
  );
  if (reply === undefined) return undefined;
  const stops = (await scenarios.records(host, "acceptance-attempt")).filter(
    ({ payload }) =>
      payload.stoppedAt !== undefined &&
      payload.identity?.person?.id === id &&
      payload.identity.person.attempt === attempt
  );
  return { reply, stops, readAfterMs: Date.now() - reply.at };
}

/**
 * A Stop meets the Retry of a possibly read message in Oh My Pi's queue, and the program is killed before Dispatch hears of it.
 * So only the session's own records can keep the Retry away and say what became of it.
 * With PostgreSQL the save of the Stop is slow, which shows that the session waits for it before it tells Dispatch.
 */
export async function piStopSavedBeforeNotKnown(scenarios: PiScenarios, dir: string): Promise<void> {
  await onEitherStore(scenarios, dir, "stop/saved-before-not-known", async (run, gate) => {
    const { host, route } = run;
    const { relay } = scenarios;
    const lost = await readAndLost(run, "card", gate);
    const turn = await asSetup(scenarios.busyTurn(host));
    theStreamStillHolds(run, lost, []);
    const delivery = await asSetup(giveRetry(run, lost));
    await reached(
      "Oh My Pi to hold the Retry",
      () =>
        host
          .programLog()
          .split("\n")
          .some((line) => line.includes(SUBMITTED) && line.includes(lost.id))
          ? true
          : undefined,
      STEP_MS
    );
    const dispatchWaits = async (when: string): Promise<void> => {
      const [, retry] = await asSetup(attemptsOf(run, lost.id));
      premise(
        retry?.accepted === true && retry.error === null && retry.withdrawn === false,
        `${when} Dispatch does not wait for the end of the Retry that it gave: ${JSON.stringify(retry)}`
      );
    };
    await dispatchWaits("Before the Stop,");
    const slow = host.storage === "sql" ? await asSetup(slowStopSave(host, lost.id)) : undefined;
    await thenEnds(
      dir,
      async () => {
        route.begin("holds-replies");
        const telling = firstTold(run, lost.id, 2);
        telling.catch(() => undefined);
        const pressedAt = Date.now();
        const answer = await stopped(run, turn, lost.id);
        assert(
          !saysNotRun(answer, lost.id),
          "The Stop's answer says that a Retry of a message which the agent may have had before a kill was not run"
        );
        const told = await telling;
        assert(told, "The person is not told what became of the Retry that the Stop met");
        const toldAfterMs = told.reply.at - pressedAt;
        await thenEvidence(
          dir,
          async () => {
            const words = String(told.reply.sent?.error ?? "");
            premise(
              !words.includes("could not save in time"),
              "The session had not saved the Stop in time, which hides what a saved Stop is told as"
            );
            assert.match(
              words,
              /already had this message when it was stopped\. Its outcome is not known/i,
              "The person is told something else than that the outcome of the stopped Retry is not known"
            );
            const isHeld = told.stops.length > 0;
            const isSlowed = slow !== undefined && (await asSetup(slow.isMet()));
            premise(
              isHeld || !isSlowed || toldAfterMs < STOP_LIMIT_MS,
              `The session gave up its wait for the slow save of the Stop, and told Dispatch after ${toldAfterMs} ms`
            );
            premise(
              slow === undefined || !isHeld || isSlowed,
              "PostgreSQL did not slow down the save of the Stop"
            );
            assert(
              isHeld && (slow === undefined || toldAfterMs >= SLOW_SAVE_MS),
              "Dispatch was told that the outcome is not known before the session's own records held the Stop"
            );
            premise(
              slow === undefined || told.readAfterMs < SLOW_SAVE_MS,
              `The records were read ${told.readAfterMs} ms after the answer, which is too late to say what they held before it`
            );
          },
          async () => scenarios.note(host, "stop-told", { answer, pressedAt, toldAfterMs, ...told })
        );
        await asSetup(host.kill());
        await dispatchWaits("After the kill,");
        route.end("holds-replies");
        const end = await reached("the held answer to end", () => told.reply.end, STEP_MS);
        premise(end === "given up", `The answer about the Retry ended with ${end}, not with the kill`);
      },
      async () => slow?.end()
    );
    await forEvidence(dir, () => noteStage(run, "stopped-and-killed", lost));
    await asSetup(host.start(true));
    await theHoldStands(run, lost);
    theStreamStillHolds(run, lost, [delivery]);
    const again = await asSetup(relay.redeliver(delivery));
    await answeredDone(run, again, "the stopped Retry's copy after the kill");
    await Bun.sleep(QUIET_MS);
    theStreamStillHolds(run, lost, [delivery, again]);
    await thenEvidence(
      dir,
      async () => {
        assert.equal(
          (await shownAnywhere(host, lost.words)).length,
          0,
          "A Retry that the Stop took back shows after a kill"
        );
        await endedAsNotKnown(run, lost, 2, "After the kill,");
      },
      () => noteStage(run, "came-back", lost)
    );
    await thenEvidence(
      dir,
      async () => {
        await streamCopiesSettled(run, lost, [lost.delivery, delivery]);
        await Bun.sleep(QUIET_MS);
        const rows = await shownAnywhere(host, lost.words);
        assert(
          rows.every((row) => attemptShown(row, 2) === 1),
          "A Retry that the Stop took back shows once the stream gives its own copies"
        );
        assert(rows.length <= 1, `The first attempt shows ${rows.length} times`);
        assert(
          rows.every((row) => saysItMayBeARepeat(rowText(row))),
          "The first attempt, which the agent may have had before a kill, comes without the line that it may be a repeat"
        );
      },
      () => noteStage(run, "stream-copies", lost)
    );
  });
}

/** Whether the subagent's model gave any output that ended by itself after one of the message's lines. */
async function isAnswered(run: ChildRun, words: string): Promise<boolean> {
  for (let copy = 0; ; copy += 1) {
    const turn = await storedTurn(run, words, copy);
    if (turn === undefined) return false;
    if (turn.answers.some(({ message }) => !["error", "aborted"].includes(message.stopReason)))
      return true;
  }
}

/** When a line was written into its conversation. */
function writtenAt({ entry }: Json): number {
  const at = Date.parse(entry.timestamp);
  premise(Number.isFinite(at), `A line names no time: ${JSON.stringify(entry)}`);
  return at;
}

/** The main agent has the message although its subagent did not stop twice. Where a message has to wake the subagent since `since`, that may be the machine's fault. */
function cameTooEarly(row: Json, since: number): never {
  premise(
    writtenAt(row) - since < WAKE_LIMIT_MS,
    "The subagent was not awake within the plugin's 30 s, after which the main agent gets its message"
  );
  return assert.fail(
    "The main agent got the message before its subagent had stopped twice without an answer"
  );
}

/** One message to a subagent whose model answers it in no copy. */
class UnansweredMail {
  private constructor(
    readonly run: ChildRun,
    readonly mail: Mail,
    readonly sentAt: number,
    private readonly floor: number,
    private readonly pid: number
  ) {}
  static async sent(run: ChildRun): Promise<UnansweredMail> {
    const words = piTag("subagent-never-answers");
    const { pid } = await run.host.state();
    const floor = holdEvents(run.host).length;
    run.script.unanswered.add(words);
    const sentAt = Date.now();
    const mail = await post(run, `notifications.agent.${run.child.address}`, words);
    return new UnansweredMail(run, mail, sentAt, floor, pid);
  }
  shown(): Json[] {
    return exposuresOf(this.run, this.mail.words, this.floor);
  }
  toldToTheMainAgent(): Promise<Json[]> {
    return this.run.scenarios.rows(this.run.host, this.mail.words);
  }
  /** Fails where the message is settled and nobody has it, or where the subagent gets it a third time. */
  async standsWell(): Promise<void> {
    const { run, mail } = this;
    assert(this.shown().length <= 2, "The subagent got the message more than twice");
    if (doneFor(run, mail) === undefined || (await this.toldToTheMainAgent()).length > 0) return;
    premise(!(await isAnswered(run, mail.words)), "The subagent's model answered the message");
    assert.fail(
      "Envoy was answered done for a message that the subagent's model had not answered and that the main agent had not got"
    );
  }
  /** The subagent has one more copy on its line, its model gives no answer, and the idle subagent stops. Answers when it stopped. */
  async stoppedAfter(copy: 0 | 1, since: number): Promise<number> {
    const { run, mail } = this;
    const { host, child } = run;
    const nth = copy === 0 ? "first" : "second";
    const shown = await orNothing(
      `the ${nth} copy to reach the subagent`,
      async () => {
        await this.standsWell();
        const came = this.shown()[copy];
        if (came !== undefined) return came;
        const [early] = await this.toldToTheMainAgent();
        return early === undefined ? undefined : cameTooEarly(early, since);
      },
      CHILD_MS
    );
    assert(
      shown,
      copy === 0
        ? "The subagent did not get the message"
        : "The subagent did not get the message again after it had stopped without an answer"
    );
    const closed = await reached(
      `the idle subagent to stop after the ${nth} copy`,
      async () => {
        await this.standsWell();
        return holdEvents(host)
          .slice(this.floor)
          .find(
            ({ step, session, pid, at }) =>
              step === "closed" && session === child.session && pid === this.pid && at >= shown.at
          );
      },
      CHILD_MS
    );
    const turn = await reached(
      `the subagent's journal to hold the ${nth} line and a failed turn after it`,
      async () => {
        const stored = await storedTurn(run, mail.words, copy);
        return stored !== undefined && stored.answers.length > 0 ? stored : undefined;
      },
      STEP_MS
    );
    premise(
      turn.answers.every(({ message }) => message.stopReason === "error"),
      `The subagent's model gave output after the ${nth} line: ${JSON.stringify(turn.answers)}`
    );
    premise(
      turn.row.entry.details?.subagentIdentity?.eventId === mail.envelope.event_id,
      `The ${nth} line does not name its message`
    );
    await forEvidence(run.dir, () => this.note(`stopped-after-the-${nth}-copy`));
    return closed.at;
  }
  async note(stage: string): Promise<void> {
    const { run, mail } = this;
    const { scenarios, host, child, sibling, dir } = run;
    const { relay } = scenarios;
    record(join(dir, "child-answers-late.jsonl"), {
      at: Date.now(),
      stage,
      storage: host.storage,
      child,
      mail,
      course: holdEvents(host)
        .slice(this.floor)
        .filter(({ session }) => session === child.session)
        .map(({ at, pid, step }) => ({ at, pid, step })),
      rows: {
        subagent: await childRows(run, mail.words),
        otherSubagent: await childRows({ host, child: sibling.child }, mail.words),
        mainAgent: await this.toldToTheMainAgent(),
      },
      copies: relay.deliveries
        .slice(mail.floor)
        .filter(({ session, data }) => session === host.id && data.includes(mail.words))
        .map((delivery) => ({ at: delivery.at, answers: relay.answers(delivery) })),
    });
  }
  async standsOnceMore(when: string, quietMs = 3 * QUIET_MS): Promise<void> {
    const { run, mail } = this;
    await Bun.sleep(quietMs);
    const own = await childRows(run, mail.words);
    const main = await this.toldToTheMainAgent();
    const all = await shownAnywhere(run.host, mail.words);
    assert.equal(own.length, 2, `${when} the subagent has the message ${own.length} times, not twice`);
    assert.equal(main.length, 1, `${when} the main agent has the message ${main.length} times, not once`);
    assert.equal(
      all.length,
      own.length + main.length,
      `${when} a conversation that the message does not concern shows it`
    );
  }
}

/**
 * A subagent stops two times with no answer of its model to a message at its own address.
 * It gets the message at most twice. Then the main agent gets it once, and nobody gets it again, also after a restart.
 */
export async function piChildAnswersLate(scenarios: PiScenarios, dir: string): Promise<void> {
  const { relay } = scenarios;
  const host = scenarios.pi(dir, {
    storage: selectedStorage("lost-record/pi-child-answers-late"),
    tools: ["task"],
    environment: { OMP_SESSION_EXCLUSIVE: "1" },
  });
  const run = await childrenOf(scenarios, host, dir, teamTopic("subagent-answers-late"), PARK_MS);
  const course = async (): Promise<void> => {
    const before = await asSetup(
      post(run, `notifications.agent.${run.child.address}`, piTag("subagent-answers"))
    );
    await endsWithDone(() => savedOnce(run, before), "a message that the subagent answers");
    await completedChildAnswer(run, before);
    const sent = await asSetup(UnansweredMail.sent(run));
    const { mail } = sent;
    const firstStop = await sent.stoppedAfter(0, sent.sentAt);
    const secondStop = await sent.stoppedAfter(1, firstStop);
    assert.deepEqual(
      (await childRows(run, mail.words)).map((row) => saysItMayBeARepeat(rowText(row))),
      [false, true],
      "The subagent did not get the message once without, and once with the line that it may be a repeat"
    );
    await thenEvidence(
      dir,
      async () => {
        const told = await orNothing(
          "the main agent to get the message",
          async () => {
            await sent.standsWell();
            return (await sent.toldToTheMainAgent())[0];
          },
          CHILD_MS
        );
        assert(
          told,
          "The main agent did not get the message that its subagent had twice and did not answer"
        );
        if (writtenAt(told) < secondStop) cameTooEarly(told, firstStop);
        const notice = rowText(told);
        assert(
          notice.includes("mail that a subagent did not take"),
          "The main agent is not told that the message was for its subagent"
        );
        assert(
          saysItMayBeARepeat(notice),
          "The main agent is not told that the message may be a repeat, although its subagent had it"
        );
        const settled = await orNothing(
          "Envoy to be answered done for the message",
          () => doneFor(run, mail),
          CHILD_MS
        );
        assert(settled, "Envoy got no done answer for the message after the main agent had it");
        assert(
          relay.answers(settled).find(isDone)!.at >= writtenAt(told),
          "Envoy was answered done for the message before the main agent had it"
        );
        await sent.standsOnceMore("After the main agent had it,");
      },
      () => sent.note("told")
    );
    const comesAgain = (when: string, quietMs?: number): Promise<void> =>
      thenEvidence(
        dir,
        async () => {
          const copy = await asSetup(copyOf(run, mail));
          const done = await orNothing(
            "Envoy to be answered done for a further copy",
            () => doneFor(run, copy),
            CHILD_MS
          );
          assert(done, `${when} Envoy got no done answer for a further copy of the message`);
          await sent.standsOnceMore(when, quietMs);
        },
        () => sent.note(when)
      );
    await comesAgain("After a further copy,");
    const original = await asSetup(relay.delivery(host.id, mail.words, mail.floor));
    await asSetup(scenarios.restart(host));
    await answeredDone(
      run,
      await asSetup(relay.redeliver(original)),
      "the message's own delivery after a restart"
    );
    await comesAgain("After a restart,", LAST_QUIET_MS);
  };
  await thenEvidence(dir, course, () => capture(run));
}
