import { describe, expect, test } from "bun:test";
import { AGENT_STREAM_INTERRUPT_ANSWER_MS, AGENT_STREAM_PROTOCOL } from "@legion/contracts";
import { OMP_STOP_NOT_KNOWN, STOP_NOT_SAVED, STOP_WITHDREW } from "@legion/pi-shared/stop-told";
import { until } from "@legion/test-fixtures/wait";
import {
  ConfirmedJournal,
  personMail,
  RECORDED_MESSAGE,
  RECORDED_SESSION,
  sessionMail,
} from "../test/confirmed-host";
import { onPassClock, rowLogSink, rowProbe, settle, settleUntil } from "../test/extension-harness";
import { inRow, natsState, pushNatsStatus } from "../test/listener-stand-in";
import {
  NEXT_SESSION,
  queuedInATurn,
  start,
  startAgain,
  told,
  useNativeRows,
} from "../test/native-rows";
import { reached, recorded, settlement } from "../test/recorded-rows";
import { StandInEnvoy } from "../test/stand-in-envoy";
import { withdrawnIn } from "../test/stored-records";

useNativeRows();

describe("the live view on the native path", () => {
  test(
    "a Stop is carried out and answered over the library",
    inRow(async () => {
      const { host } = await start("stop");
      await host.startTurn();
      await host.pressStop();
      expect(host.aborts()).toBe(1);
      await host.abortTurn();
      expect(host.stopAnswers().map(({ outcome }) => outcome)).toEqual(["stopped"]);
      expect(natsState.published).toEqual([]);
    })
  );

  test(
    "a Stop answers on the connection that stands when the turn ends",
    inRow(async () => {
      const { host, envoy } = await start("stop-reconnected");
      await host.startTurn();
      await host.pressStop();
      envoy.library.isConnected = false;
      pushNatsStatus("disconnect");
      await settle();
      envoy.library.isConnected = true;
      pushNatsStatus("reconnect");
      await host.abortTurn();
      expect(host.stopAnswers().map(({ outcome }) => outcome)).toEqual(["stopped"]);
    })
  );

  test(
    "an answer that no connection can carry falls away, and one line says so",
    inRow(async () => {
      const { host, envoy } = await start("stop-disconnected");
      await host.startTurn();
      await host.pressStop();
      envoy.library.isConnected = false;
      const lines: string[] = [];
      const stopSink = rowLogSink(({ level }) => {
        if (level !== "debug") lines.push(level);
      });
      try {
        await host.abortTurn();
      } finally {
        stopSink();
      }
      expect(host.stopAnswers()).toEqual([]);
      expect(lines).toEqual(["info"]);
    })
  );

  test(
    "a Stop that wants no answer ends the turn",
    inRow(async () => {
      const { host, envoy } = await start("silent-stop");
      await host.startTurn();
      const turnId = envoy.library.frames
        .map((frame) => JSON.parse(frame))
        .findLast(({ running }) => running === true)?.turnId;
      envoy.order(JSON.stringify({ type: "interrupt", turnId, v: AGENT_STREAM_PROTOCOL }));
      await settle();
      expect(host.aborts()).toBe(1);
    })
  );
});

describe("a person's message at a Stop on the native path", () => {
  test.each(["queued", "taken by the run"] as const)(
    "one that is %s and not shown comes back, and the Stop names it",
    async (place) =>
      await inRow(async () => {
        const { host, envoy, raw } = await queuedInATurn(`stop-names-${place.length}`);
        if (place !== "queued") host.takeIntoRun(RECORDED_MESSAGE);
        const withdrawn = await host.pressStop();
        await host.abortTurn();
        await until(
          "the Stop's answer",
          rowProbe(() => host.stopAnswers().length > 0)
        );
        expect(withdrawn()).toEqual([RECORDED_MESSAGE]);
        expect(recorded(host.journal())).toBe("withdrawn");
        expect(told(host)).toEqual([]);

        host.dispatch.takesStop(withdrawn());
        const { host: back, envoy: later } = await startAgain(`stop-named-${place.length}`, host);
        expect(await later.library.give("m-1", raw)).toBe("handled-before");
        expect(reached(back)).toBe(0);
        expect(told(back)).toEqual([]);
        expect(envoy.library.isClosed).toBe(true);
      })()
  );

  test(
    "one that the run had taken when the process was killed is told as not known by a Stop in the next process",
    inRow(async () => {
      const { host, raw } = await queuedInATurn("stop-after-kill");
      host.takeIntoRun(RECORDED_MESSAGE);
      const { host: back, envoy: later } = await startAgain("stop-after-kill-back", host);
      await back.startTurn();
      const given = later.library.give("m-1", raw);
      await until(
        "Oh My Pi to queue the message again",
        rowProbe(() => back.queued(RECORDED_MESSAGE))
      );
      const withdrawn = await back.pressStop();
      await back.abortTurn();
      await until(
        "the Stop's answer",
        rowProbe(() => back.stopAnswers().length > 0)
      );
      await back.beat();
      expect(withdrawn()).toEqual([]);
      expect(await given).toBe("handled");
      expect(recorded(back.journal())).toBe("stop-not-known");
      expect(told(back)).toEqual([[1, OMP_STOP_NOT_KNOWN]]);
    })
  );

  test(
    "one that the run had taken when the process was killed says in its Retry that it may be a repeat",
    inRow(async () => {
      const { host } = await queuedInATurn("retry-after-kill");
      host.takeIntoRun(RECORDED_MESSAGE);
      const { host: back, envoy: later } = await startAgain("retry-after-kill-back", host);
      const retry = personMail({ attempt: 2 });
      back.dispatch.stores(retry);
      expect(await later.library.give("m-2", retry)).toBe("handled");
      expect(back.typed.map(({ text }) => text)).toEqual([
        expect.stringContaining("This may be a repeat"),
      ]);
    })
  );

  test(
    "a slash command that Oh My Pi has queued is taken back, named and ended, and only its Retry is typed",
    inRow(async () => {
      const body = "/review the plan";
      const { host, envoy } = await start("stop-slash");
      await host.startTurn();
      const raw = personMail({ body });
      host.dispatch.stores(raw);
      const given = envoy.library.give("m-1", raw);
      await until(
        "Oh My Pi to queue the command",
        rowProbe(() => host.queued(RECORDED_MESSAGE))
      );
      const withdrawn = await host.pressStop();
      await host.abortTurn();
      await until(
        "the Stop's answer",
        rowProbe(() => host.stopAnswers().length > 0)
      );
      expect(withdrawn()).toEqual([RECORDED_MESSAGE]);
      expect(await given).toBe("handled");
      expect(host.queued(RECORDED_MESSAGE)).toBe(false);
      expect(recorded(host.journal())).toBe("withdrawn");

      const retry = personMail({ attempt: 2, body });
      host.dispatch.stores(retry);
      await envoy.library.give("m-2", retry);
      expect(host.typed.map(({ text }) => text)).toEqual([body, body]);
    })
  );

  test(
    "a slash command sent in two modes leaves the queue at a Stop, and its person hears of both as not known",
    inRow(async () => {
      const body = "/review the plan";
      const { host, envoy } = await start("stop-slash-twice");
      await host.startTurn();
      const given: Promise<unknown>[] = [];
      for (const [at, mode] of (["steer", "aside"] as const).entries()) {
        const mail = personMail({ attempt: at + 1, body, mode });
        host.dispatch.stores(mail);
        given.push(envoy.library.give(`m-${at + 1}`, mail));
        await until(
          `Oh My Pi to queue attempt ${at + 1}`,
          rowProbe(() => host.typed.length === at + 1)
        );
      }
      const withdrawn = await host.pressStop();
      await host.abortTurn();
      await until(
        "the Stop's answer",
        rowProbe(() => host.stopAnswers().length > 0)
      );
      await host.beat();
      expect(withdrawn()).toEqual([]);
      expect(await Promise.all(given)).toEqual(["handled", "handled"]);
      expect(host.queued(RECORDED_MESSAGE)).toBe(false);
      expect(told(host)).toEqual([
        [1, OMP_STOP_NOT_KNOWN],
        [2, OMP_STOP_NOT_KNOWN],
      ]);
    })
  );

  test(
    "one that Oh My Pi lost is told once as not known, and does not come back",
    inRow(async () => {
      const { host, raw } = await queuedInATurn("stop-lost");
      host.loseQueued(RECORDED_MESSAGE);
      const withdrawn = await host.pressStop();
      await host.abortTurn();
      await until(
        "the person to be told",
        rowProbe(() => host.dispatch.replies.length > 0)
      );
      await host.beat();
      expect(withdrawn()).toEqual([]);
      expect(recorded(host.journal())).toBe("stop-not-known");
      expect(told(host)).toEqual([[1, OMP_STOP_NOT_KNOWN]]);

      const { host: back, envoy: later } = await startAgain("stop-lost-again", host);
      expect(await later.library.give("m-1", raw)).toBe("handled-before");
      expect(reached(back)).toBe(0);
      expect(told(back)).toEqual([]);
    })
  );

  test(
    "one that comes after the press and is lost with the turn comes again, and nobody hears of a Stop",
    inRow(async () => {
      const { host, envoy } = await start("stop-late");
      await host.startTurn();
      const withdrawn = await host.pressStop();
      const raw = personMail();
      host.dispatch.stores(raw);
      const words: unknown[] = [];
      const give = (): void => {
        void envoy.library.give("m-1", raw).then((word) => words.push(word));
      };
      give();
      await until(
        "Oh My Pi to queue the message",
        rowProbe(() => host.queued(RECORDED_MESSAGE))
      );
      host.loseQueued(RECORDED_MESSAGE);
      await host.abortTurn();
      await host.beat();
      await settleUntil(() => words.length > 0);
      expect(words).toEqual(["not-now"]);

      give();
      await settleUntil(() => words.length > 1);
      expect(words).toEqual(["not-now", "handled"]);
      expect(recorded(host.journal())).toBe("conversation");
      expect(reached(host)).toBe(1);
      expect(withdrawn()).toEqual([]);
      expect(told(host)).toEqual([]);
    })
  );

  test(
    "one whose end is not known is told at the next start where Dispatch gave no answer",
    inRow(async () => {
      const { host } = await queuedInATurn("stop-dispatch-silent");
      host.loseQueued(RECORDED_MESSAGE);
      host.dispatch.silent = true;
      await host.pressStop();
      await host.abortTurn();
      await until(
        "the Stop to be saved",
        rowProbe(() => recorded(host.journal()) === "stop-not-known")
      );
      expect(told(host)).toEqual([]);

      const { host: back } = await startAgain("stop-dispatch-answers", host);
      await settleUntil(() => back.dispatch.replies.length > 0);
      expect(told(back)).toEqual([[1, OMP_STOP_NOT_KNOWN]]);
      await back.beat();
      expect(told(back)).toEqual([[1, OMP_STOP_NOT_KNOWN]]);
    })
  );

  test(
    "one whose fate waits for the end of the session before is told in time as not known",
    inRow(async () => {
      const { host, envoy } = await start("stop-after-new");
      const ended = Promise.withResolvers<void>();
      envoy.library.endsAfter = ended.promise;
      await host.switchTo(new ConfirmedJournal([], NEXT_SESSION), "new");
      await until(
        "the next session to open its mail",
        rowProbe(() => envoy.libraries.length === 2)
      );
      await settle();
      await host.startTurn();
      const raw = personMail({ session: NEXT_SESSION });
      host.dispatch.stores(raw);
      const word = envoy.library.give("m-1", raw);
      await settle();
      await onPassClock(async (clock) => {
        await host.pressStop();
        await host.abortTurn();
        await clock.steppingUntil(
          "the Stop's answer",
          () => host.stopAnswers().length > 0,
          AGENT_STREAM_INTERRUPT_ANSWER_MS - 1,
          100
        );
        await settleUntil(() => host.dispatch.replies.length > 0);
      });
      expect(host.stopAnswers()).toEqual([
        expect.objectContaining({ outcome: "stopped", withdrawn: [] }),
      ]);
      expect(told(host)).toEqual([[1, OMP_STOP_NOT_KNOWN]]);
      ended.resolve();
      expect(await word).toMatch(/^handled/);
      expect(reached(host)).toBe(0);
    })
  );

  test(
    "one to the session before a new one is told to its sender in the new one's name, and not listed",
    inRow(async () => {
      const { host, envoy } = await start("stop-for-the-one-before");
      await host.switchTo(new ConfirmedJournal([], NEXT_SESSION), "new");
      await until(
        "the old session to end",
        rowProbe(() => envoy.libraries[0]?.hasEnded === true)
      );
      await settle();
      await host.startTurn();
      const word = envoy.library.give("m-1", personMail(), { from: RECORDED_SESSION });
      await until(
        "Oh My Pi to queue the message",
        rowProbe(() => host.queuedCards() > 0)
      );
      await host.pressStop();
      await host.abortTurn();
      await until(
        "the person to be told",
        rowProbe(() => host.dispatch.replies.length > 0)
      );
      await host.beat();
      expect(host.stopAnswers()).toEqual([
        expect.objectContaining({ outcome: "stopped", withdrawn: [] }),
      ]);
      expect(host.dispatch.replies).toEqual([
        {
          path: `/api/v1/messages/${RECORDED_MESSAGE}/reply`,
          body: expect.objectContaining({
            actor: { kind: "session", id: NEXT_SESSION },
            attempt: 1,
            error: OMP_STOP_NOT_KNOWN,
          }),
        },
      ]);
      expect(await word).toBe("handled");
      expect(reached(host)).toBe(0);
    })
  );

  test(
    "one whose withdrawal is saved after the Stop's answer is told at a later heartbeat",
    inRow(async () => {
      const { host } = await queuedInATurn("stop-saved-late");
      const journal = host.journal();
      journal.hold((row) => withdrawnIn([row]).length > 0);
      await onPassClock(async (clock) => {
        await host.pressStop();
        await host.abortTurn();
        await clock.steppingUntil(
          "the Stop's answer",
          () => host.stopAnswers().length > 0,
          AGENT_STREAM_INTERRUPT_ANSWER_MS - 1,
          100
        );
      });
      expect(host.stopAnswers()).toEqual([
        expect.objectContaining({ outcome: "stopped", withdrawn: [] }),
      ]);
      expect(told(host)).toEqual([]);

      journal.release();
      await settleUntil(() => host.dispatch.replies.length > 0, host.beat);
      await host.beat();
      expect(told(host)).toEqual([[1, STOP_NOT_SAVED]]);
      expect(reached(host)).toBe(0);
    })
  );

  test(
    "one that a Stop took back is told as withdrawn where the turn could not be ended",
    inRow(async () => {
      const { host } = await queuedInATurn("stop-abort-fails", {
        abort: () => {
          throw new Error("the turn does not end");
        },
      });
      await host.pressStop();
      expect(host.stopAnswers().map(({ outcome }) => outcome)).toEqual(["cannot_stop"]);
      await host.endTurn();
      await settleUntil(() => host.dispatch.replies.length > 0);
      expect(told(host)).toEqual([[1, STOP_WITHDREW]]);
      expect(reached(host)).toBe(0);
    })
  );

  test(
    "one that is taken back while the session moves to the relay stays away, and its person is told once",
    inRow(async () => {
      const { host, envoy, raw } = await queuedInATurn("stop-to-the-relay");
      const journal = host.journal();
      journal.hold((row) => withdrawnIn([row]).length > 0);
      await host.pressStop();
      const moved = envoy.moveToRelay();
      await settle();
      journal.release();
      await moved;
      await host.abortTurn();
      await until(
        "the registration at the listener",
        rowProbe(() => host.registrations.length > 0)
      );
      const inbox = host.relay(1, raw);
      await settlement(host, inbox);
      await until("the person to be told", async () => {
        await host.beat();
        return host.dispatch.replies.length > 0;
      });
      await host.beat();
      expect(host.settled(inbox)).toEqual(["done"]);
      expect(reached(host)).toBe(0);
      expect(told(host)).toEqual([[1, STOP_NOT_SAVED]]);
    })
  );

  test(
    "one that the run had taken as the session moved to the relay is taken back by a later Stop",
    inRow(async () => {
      const { host, envoy, raw } = await queuedInATurn("stop-after-the-move");
      host.takeIntoRun(RECORDED_MESSAGE);
      await envoy.moveToRelay();
      await until(
        "the registration at the listener",
        rowProbe(() => host.registrations.length > 0)
      );
      const inbox = host.relay(1, raw);
      await settle();
      const withdrawn = await host.pressStop();
      await host.abortTurn();
      await until(
        "the Stop's answer",
        rowProbe(() => host.stopAnswers().length > 0)
      );
      await settlement(host, inbox);
      expect(withdrawn()).toEqual([RECORDED_MESSAGE]);
      expect(recorded(host.journal())).toBe("withdrawn");
      expect(host.settled(inbox)).toEqual(["done"]);
      expect(reached(host)).toBe(0);
      expect(told(host)).toEqual([]);
    })
  );

  const MODES = ["steer", "aside", "btw"] as const;
  test.each(MODES.flatMap((first) => MODES.map((second) => [first, second] as const)))(
    "one sent as %s and again as %s is named by a Stop only where neither sending still runs",
    async (first, second) =>
      await inRow(async () => {
        const modes = [first, second] as const;
        const asking = Promise.withResolvers<void>();
        let asked = 0;
        const { host, envoy } = await start(`stop-${modes.join("-")}`, undefined, {
          runEphemeralTurn: async () => {
            asked += 1;
            await asking.promise;
            return { replyText: "the side answer" };
          },
        });
        await host.startTurn();
        const begun = (): number => asked + host.typed.length + host.queuedCards();
        const words: Promise<unknown>[] = [];
        for (const [at, mode] of modes.entries()) {
          const mail = personMail({ attempt: at + 1, mode });
          host.dispatch.stores(mail);
          const before = begun();
          words.push(envoy.library.give(`m-${at + 1}`, mail));
          if (at === 0 || first !== second)
            await until(
              `Oh My Pi to have the ${mode}`,
              rowProbe(() => begun() > before)
            );
          await settle();
        }

        const isAsked = modes.some((mode) => mode === "btw");
        const ends = (answer: string | undefined) =>
          modes.flatMap((mode, at) => {
            const waits = at === 1 && first === second;
            if (mode === "btw" && !waits) return answer === undefined ? [] : [[at + 1, answer]];
            return isAsked || at === 0 ? [[at + 1, STOP_WITHDREW]] : [];
          });
        const replies = () =>
          host.dispatch.replies
            .map(({ body }) => [body.attempt, body.error ?? body["body"]])
            .sort(([one], [other]) => Number(one) - Number(other));
        const withdrawn = await host.pressStop();
        await host.abortTurn();
        await until(
          "the Stop's answer",
          rowProbe(
            () => host.stopAnswers().length > 0 && replies().length >= ends(undefined).length
          )
        );
        await settle();
        expect(withdrawn()).toEqual(isAsked ? [] : [RECORDED_MESSAGE]);
        expect(replies()).toEqual(ends(undefined));

        asking.resolve();
        const isLate = first === "btw" && second === "btw";
        expect(await Promise.all(words)).toEqual([
          "handled",
          isLate ? "handled-before" : "handled",
        ]);
        const answered = ends("the side answer");
        await until(
          "the answers",
          rowProbe(() => replies().length >= answered.length)
        );
        expect({ reached: reached(host), told: replies() }).toEqual({ reached: 0, told: answered });
      })()
  );

  test.each(["the relay", "the native path"] as const)(
    "one whose Retry the agent has had on %s is not named by a Stop, and its person is told",
    async (path) =>
      await inRow(async () => {
        const { host, envoy, raw } = await queuedInATurn(`stop-retry-${path.length}`, {
          runEphemeralTurn: async () => ({ replyText: "the side answer" }),
        });
        const retry = personMail({ attempt: 2, mode: "btw" });
        host.dispatch.stores(retry);
        host.takeIntoRun(RECORDED_MESSAGE);
        if (path === "the relay") {
          await envoy.moveToRelay();
          await until(
            "the registration at the listener",
            rowProbe(() => host.registrations.length > 0)
          );
          host.relay(1, raw);
          host.relay(2, retry);
        } else void envoy.library.give("m-2", retry);
        await until(
          "the answer to the Retry",
          rowProbe(() => host.dispatch.replies.length > 0)
        );
        const withdrawn = await host.pressStop();
        await host.abortTurn();
        await until(
          "the person to be told",
          rowProbe(() => host.stopAnswers().length > 0 && host.dispatch.replies.length > 1)
        );
        expect(withdrawn()).toEqual([]);
        expect(recorded(host.journal())).toBe("withdrawn");
        expect(told(host)).toEqual([
          [2, undefined],
          [1, STOP_WITHDREW],
        ]);
      })()
  );

  test(
    "one that a later Stop takes back too late for its answer has its person told once",
    inRow(async () => {
      const { host, envoy, raw } = await queuedInATurn("stop-slow-after-the-move");
      host.takeIntoRun(RECORDED_MESSAGE);
      await envoy.moveToRelay();
      await until(
        "the registration at the listener",
        rowProbe(() => host.registrations.length > 0)
      );
      const inbox = host.relay(1, raw);
      await settle();
      const journal = host.journal();
      journal.hold((row) => withdrawnIn([row]).length > 0);
      const withdrawn = await onPassClock(async (clock) => {
        const named = await host.pressStop();
        await host.abortTurn();
        await clock.steppingUntil(
          "the Stop's answer",
          () => host.stopAnswers().length > 0,
          30_000,
          500
        );
        return named;
      });
      expect(withdrawn()).toEqual([]);
      journal.release();
      await settlement(host, inbox);
      await until("the person to be told", async () => {
        await host.beat();
        return host.dispatch.replies.length > 0;
      });
      await host.beat();
      expect(reached(host)).toBe(0);
      expect(told(host)).toEqual([[1, STOP_NOT_SAVED]]);
    })
  );

  test(
    "one that is taken back while the session moves to the native path stays away, and its person is told once",
    inRow(async () => {
      const envoy = new StandInEnvoy("legacy");
      const { host } = await start("stop-from-the-relay", envoy);
      const raw = personMail();
      await host.startTurn();
      host.relay(1, raw);
      await until(
        "Oh My Pi to queue the message",
        rowProbe(() => host.queued(RECORDED_MESSAGE))
      );
      const journal = host.journal();
      journal.hold((row) => withdrawnIn([row]).length > 0);
      await host.pressStop();
      const moved = envoy.moveToNative();
      await settle();
      journal.release();
      await moved;
      await host.abortTurn();
      await until(
        "the session to open its mail",
        rowProbe(() => envoy.libraries.length > 0)
      );
      await until("the person to be told", async () => {
        await host.beat();
        return host.dispatch.replies.length > 0;
      });
      await host.beat();
      expect(await envoy.library.give("m-1", raw)).toBe("handled-before");
      expect(reached(host)).toBe(0);
      expect(told(host)).toEqual([[1, STOP_NOT_SAVED]]);
    })
  );
});

describe("the life of a session on the native path", () => {
  test(
    "a session whose switch did not happen opens its mail again, and nothing is lost or ended",
    inRow(async () => {
      const { host, envoy } = await start("switch-cancelled");
      const [old] = envoy.libraries;
      const raw = sessionMail("during the switch");
      await host.announceSwitch("new");
      expect(await envoy.library.give("m-1", raw)).toBe("not-now");
      expect(host.shown("words during the switch")).toEqual([]);
      await host.beat();
      await until(
        "the session to open its mail again",
        rowProbe(() => envoy.libraries.length === 2)
      );
      await settle();
      expect(await envoy.library.give("m-1", raw)).toBe("handled");
      expect(host.shown("words during the switch")).toHaveLength(1);
      expect(envoy.library.options.session).toBe(RECORDED_SESSION);
      expect(envoy.requests.at(-1)?.replaces ?? []).toEqual([]);
      expect(old?.isClosed).toBe(true);
      expect(old?.hasEnded).toBe(false);
      expect(old?.released).toEqual([]);
    })
  );

  test(
    "a new conversation ends the old session also where a heartbeat came during the switch",
    inRow(async () => {
      const { host, envoy } = await start("beat-in-switch");
      await host.announceSwitch("new");
      await host.beat();
      await until(
        "the session to open its mail again",
        rowProbe(() => envoy.libraries.length === 2)
      );
      await settle();
      const old = envoy.library;
      await host.finishSwitch(new ConfirmedJournal([], NEXT_SESSION), "new");
      await until(
        "the next session to open its mail",
        rowProbe(() => envoy.libraries.length === 3)
      );
      await settleUntil(() => old.hasEnded);
      expect(old.hasEnded).toBe(true);
      expect(envoy.requests.at(-1)?.replaces).toEqual([RECORDED_SESSION]);
      expect(envoy.library.options.session).toBe(NEXT_SESSION);
    })
  );

  test(
    "a new conversation names the old session and ends it",
    inRow(async () => {
      const { host, envoy } = await start("new");
      const [old] = envoy.libraries;
      await host.switchTo(new ConfirmedJournal([], NEXT_SESSION), "new");
      await until(
        "the next session to open its mail",
        rowProbe(() => envoy.libraries.length === 2)
      );
      await settleUntil(() => old?.hasEnded === true);
      expect(old?.hasEnded).toBe(true);
      expect(envoy.requests.at(-1)?.replaces).toEqual([RECORDED_SESSION]);
      expect(envoy.library.options.session).toBe(NEXT_SESSION);
      expect(old?.isClosed).toBe(true);
      expect(await envoy.library.give("m-1", sessionMail("after"))).toBe("handled");
      expect(host.shown("words after")).toHaveLength(1);
    })
  );

  test(
    "a resumed conversation names no session before it, and the one it leaves stays",
    inRow(async () => {
      const { host, envoy } = await start("resume");
      const [old] = envoy.libraries;
      await host.switchTo(new ConfirmedJournal([], NEXT_SESSION), "resume");
      await until(
        "the next session to open its mail",
        rowProbe(() => envoy.libraries.length === 2)
      );
      expect(envoy.requests.at(-1)?.replaces ?? []).toEqual([]);
      expect(old?.isClosed).toBe(true);
      expect(old?.hasEnded).toBe(false);
    })
  );

  test(
    "the end of the program closes the mail and keeps the session's role",
    inRow(async () => {
      process.env.ENVOY_SESSION_ROLE = "deployer";
      process.env.ENVOY_SESSION_ROLE_SESSION = RECORDED_SESSION;
      const { host, envoy } = await start("shutdown");
      await until(
        "the session to take its role",
        rowProbe(() => envoy.library.taken.length > 0)
      );
      await host.shutDown();
      expect(envoy.library.taken).toEqual(["deployer"]);
      expect(envoy.library.released).toEqual([]);
      expect(envoy.library.isClosed).toBe(true);
    })
  );
});
