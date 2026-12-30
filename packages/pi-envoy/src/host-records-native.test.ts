import { beforeEach, describe, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { AGENT_STREAM_INTERRUPT_ANSWER_MS, AGENT_STREAM_PROTOCOL } from "@legion/contracts";
import { OMP_STOP_NOT_KNOWN, STOP_NOT_SAVED, STOP_WITHDREW } from "@legion/pi-shared/stop-told";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { until } from "@legion/test-fixtures/wait";
import {
  bootRecordedHost,
  ConfirmedJournal,
  NO_HOLDER,
  personMail,
  RECORDED_MESSAGE,
  RECORDED_SESSION,
  type RecordedHostOptions,
  sessionMail,
} from "../test/confirmed-host";
import {
  configDirectory,
  onPassClock,
  rowLogSink,
  rowProbe,
  settle,
} from "../test/extension-harness";
import { inRow, natsState, pushNatsStatus } from "../test/listener-stand-in";
import {
  reached,
  recorded,
  type RecordedTestHost,
  settlement,
  useRecordedRows,
} from "../test/recorded-rows";
import { StandInEnvoy } from "../test/stand-in-envoy";
import { withdrawnIn } from "../test/stored-records";
import { resolveSubagentTopicRelay, type SubagentTopicTarget } from "./envoy-session";

useRecordedRows();

const TOPIC = "notifications.team.alpha";
const NEXT_SESSION = "ses_next";

beforeEach(() => {
  const tokenFile = join(configDirectory, "projected-token");
  writeFileSync(tokenFile, `${fixtureSecret("machine")}\n`);
  process.env.NATS_AUTH = "broker";
  process.env.AGENT_SECRETS_URL = "http://broker.test";
  process.env.AGENT_SECRETS_MACHINE_IDENTITY = "kubernetes";
  process.env.AGENT_SECRETS_MACHINE_TOKEN_FILE = tokenFile;
  process.env.ENVOY_TOKEN = fixtureSecret("envoy");
});

async function start(
  label: string,
  envoy = new StandInEnvoy(),
  options: RecordedHostOptions = {},
  journal = new ConfirmedJournal()
) {
  const host = await bootRecordedHost(`native-${label}`, journal, { ...options, native: envoy });
  await until(
    "the session to ask for a path",
    rowProbe(() => envoy.requests.length > 0)
  );
  await settle();
  return { host, envoy };
}

async function startAgain(label: string, host: RecordedTestHost, envoy = new StandInEnvoy()) {
  const journal = host.journal().reopened();
  const dispatch = new RecordedDispatch(host.dispatch);
  await host.kill();
  return await start(label, envoy, { dispatch }, journal);
}

async function queuedInATurn(
  label: string,
  options: RecordedHostOptions = {},
  envoy = new StandInEnvoy()
) {
  const raw = personMail();
  const { host } = await start(label, envoy, options);
  await host.startTurn();
  host.dispatch.stores(raw);
  void envoy.library.give("m-1", raw);
  await until(
    "Oh My Pi to queue the message",
    rowProbe(() => host.queued(RECORDED_MESSAGE))
  );
  return { host, envoy, raw };
}

const told = (host: RecordedTestHost) =>
  host.dispatch.replies.map(({ body: { attempt, error } }) => [attempt, error]);

describe("which paths the session names", () => {
  test(
    "a program that can take a queued card back names both",
    inRow(async () => {
      const { envoy } = await start("both-paths");
      expect(envoy.requests.map(({ paths }) => paths)).toEqual([["legacy", "native"]]);
      expect(envoy.libraries.map(({ options }) => options.session)).toEqual([RECORDED_SESSION]);
    })
  );

  test(
    "a program without tags on its cards names only the relay",
    inRow(async () => {
      const envoy = new StandInEnvoy("legacy");
      await start("no-tags", envoy, { dropsCardTags: true });
      expect(envoy.requests.map(({ paths }) => paths)).toEqual([["legacy"]]);
      expect(envoy.libraries).toEqual([]);
    })
  );

  test(
    "a build that carries out no removal of a topic names only the relay",
    inRow(async () => {
      const envoy = new StandInEnvoy("legacy", false);
      await start("no-removals", envoy);
      expect(envoy.requests.map(({ paths }) => paths)).toEqual([["legacy"]]);
    })
  );
});

describe("mail on the native path", () => {
  test(
    "an agent's message shows once, and Envoy hears that it is handled",
    inRow(async () => {
      const { host, envoy } = await start("card");
      const word = envoy.library.give("m-1", sessionMail("hello"));
      expect(await word).toBe("handled");
      expect(host.shown("words hello")).toHaveLength(1);
      expect(host.registrations).toEqual([]);
    })
  );

  test(
    "a person's message is typed once",
    inRow(async () => {
      const { host, envoy } = await start("typed");
      const raw = personMail({ body: "Where is the dashboard?" });
      host.dispatch.stores(raw);
      expect(await envoy.library.give("m-1", raw)).toBe("handled");
      expect(host.typed.map(({ text }) => text)).toEqual(["Where is the dashboard?"]);
      expect(host.shown("Where is the dashboard?")).toEqual([]);
    })
  );
});

describe("a CI event", () => {
  test(
    "each is a card of its own, and one without its text says which event it is and why",
    inRow(async () => {
      const { host, envoy } = await start("ci-events");
      const event = (label: string) =>
        sessionMail(label, { source: "envoy", source_session: undefined, topic: TOPIC });
      const ciWithoutText = {
        reason: "too_large",
        kind: "check_run",
        action: "completed",
        id: 4711,
        repository: "acme/widgets",
        commit: "abc1234",
      } as const;
      const words = [
        envoy.library.give("m-1", event("of the build")),
        envoy.library.give("m-2", event("of the reference"), { ciWithoutText }),
      ];
      expect(await Promise.all(words)).toEqual(["handled", "handled"]);
      expect(host.shown("words of the build")).toHaveLength(1);
      expect(host.shown("words of the reference")).toEqual([]);
      const [card, ...more] = host.shown("4711");
      expect(more).toEqual([]);
      expect(card?.content).toContain("acme/widgets at commit abc1234");
      expect(card?.content).not.toContain("words of the build");
    })
  );
});

describe("a role's address", () => {
  test(
    "a card names the role of its sender with the role's project",
    inRow(async () => {
      const { host, envoy } = await start("role-address");
      const roles = { reviewer: "_.reviewer", "TEAM.reviewer": "TEAM.reviewer" };
      for (const [label, [held, named]] of Object.entries(roles).entries()) {
        const sender = { session_id: "ses_sender", roles: [held] };
        const raw = sessionMail(`from-${label}`, { sender });
        expect(await envoy.library.give(`m-${label}`, raw)).toBe("handled");
        const cards = host.shown(`words from-${label}`).map(({ content }) => content);
        expect(cards.flatMap((card) => card.match(/notifications\.role\.[\w.]+/g) ?? [])).toEqual([
          `notifications.role.${named}`,
        ]);
      }
    })
  );

  test(
    "one that the agent types without a project reaches Envoy, and the agent reads the refusal",
    inRow(async () => {
      const { host } = await start("typed-role-address");
      expect(await host.publish("notifications.role.reviewer")).toMatchObject({
        isError: true,
        content: [{ type: "text", text: expect.stringContaining(NO_HOLDER) }],
      });
      expect(host.publishedTo).toEqual(["notifications.role.reviewer"]);
    })
  );
});

describe("a role of the session", () => {
  test(
    "a session that comes back asks for its role, and takes it from nobody",
    inRow(async () => {
      const { host, envoy } = await start("role-taken");
      await host.setRole("deployer");
      expect(envoy.library.taken).toEqual(["deployer"]);

      const { host: back, envoy: later } = await startAgain("role-asked-for", host);
      await until(
        "the session to ask for its role",
        rowProbe(() => later.library.wanted.length > 0)
      );
      expect(later.library.wanted).toEqual([{ role: "deployer", previous: undefined }]);
      expect(later.library.taken).toEqual([]);
      expect((await back.getRole("deployer")).details).toMatchObject({ holder: RECORDED_SESSION });
    })
  );

  test(
    "a session that comes back to a role of another one asks once and leaves it there",
    inRow(async () => {
      const { host } = await start("role-lost");
      await host.setRole("deployer");

      const envoy = new StandInEnvoy();
      envoy.roleAnswer = { kind: "lost", holder: "ses_other" };
      const { host: back } = await startAgain("role-refused-again", host, envoy);
      await until(
        "the session to give its claim back",
        rowProbe(() => envoy.library.released.length > 0)
      );
      await back.beat();
      expect(envoy.library.wanted.map(({ role }) => role)).toEqual(["deployer"]);
      expect(envoy.library.taken).toEqual([]);
    })
  );

  test(
    "a refused claim names the session that holds the role, and is given back",
    inRow(async () => {
      const envoy = new StandInEnvoy();
      envoy.roleAnswer = { kind: "lost", holder: "ses_other" };
      const { host } = await start("role-refused", envoy, { roleHolder: "ses_other" });
      const { isError, content } = await host.setRole("deployer");
      expect(isError).toBe(true);
      expect(content.map(({ text }) => text)).toEqual([expect.stringContaining("ses_other")]);
      expect(envoy.library.released).toEqual(["deployer"]);
    })
  );

  test(
    "a claim that Envoy does not allow names no holder",
    inRow(async () => {
      const envoy = new StandInEnvoy();
      envoy.roleAnswer = { kind: "not-allowed" };
      const { host } = await start("role-not-allowed", envoy);
      const { isError, content } = await host.setRole("deployer");
      expect(isError).toBe(true);
      expect(content.map(({ text }) => text)).toEqual([
        expect.not.stringContaining("held by session"),
      ]);
    })
  );
});

describe("one list of topics", () => {
  test(
    "a follow and an unfollow go to Envoy, and none to the listener",
    inRow(async () => {
      const { host, envoy } = await start("follow");
      await host.follow(TOPIC);
      await host.unfollow(TOPIC);
      expect(envoy.library.changes.map(({ topic, kind }) => ({ topic, kind }))).toEqual([
        { topic: TOPIC, kind: "follow" },
        { topic: TOPIC, kind: "unfollow" },
      ]);
      expect(host.registrations).toEqual([]);
    })
  );

  test(
    "a topic followed on the native path is registered when the session moves to the relay",
    inRow(async () => {
      const { host, envoy } = await start("to-the-relay");
      await host.follow(TOPIC);
      await envoy.moveToRelay();
      await until(
        "the registration at the listener",
        rowProbe(() => host.registrations.length > 0)
      );
      expect(host.registrations.at(-1)?.session).toBe(RECORDED_SESSION);
      expect(host.registrations.at(-1)?.topics).toContain(TOPIC);
      expect(envoy.library.isClosed).toBe(true);
    })
  );
});

describe("a move from the relay to the native path", () => {
  test(
    "the list moves whole, a message that was handled does not come back, and a new one shows",
    inRow(async () => {
      const envoy = new StandInEnvoy("legacy");
      const { host } = await start("from-the-relay", envoy);
      await host.follow(TOPIC);
      const raw = sessionMail("on the relay");
      const inbox = host.relay(1, raw);
      await settlement(host, inbox);
      expect(host.settled(inbox)).toEqual(["done"]);
      const registrations = host.registrations.length;

      await envoy.moveToNative();
      await until(
        "the session to open its mail",
        rowProbe(() => envoy.libraries.length > 0)
      );
      await settle();
      const { library } = envoy;
      const list = await library.options.host.wholeList();
      expect(list === "not-known" ? list : list.map(({ topic }) => topic)).toEqual([TOPIC]);
      expect(await library.give("m-1", raw)).toBe("handled-before");
      expect(host.shown("words on the relay")).toHaveLength(1);
      expect(await library.give("m-2", sessionMail("on the native path"))).toBe("handled");
      expect(host.shown("words on the native path")).toHaveLength(1);
      expect(host.registrations).toHaveLength(registrations);
    })
  );
});

const FIRST_LIST = {
  topics: [],
  leavesOut: [],
  at: { logId: "log-a", listSeq: 1n, cameBy: 0 },
};

function subagentOf(
  session: string,
  answer: SubagentTopicTarget["deliver"] = () => undefined
) {
  const relay = resolveSubagentTopicRelay(`/sessions/${session}/Scout.jsonl`, "ses_child");
  if (relay === undefined) throw new Error("the session has no relay for its subagents");
  const mail: string[] = [];
  const child: SubagentTopicTarget = {
    topics: new Map(),
    open: () => true,
    deliver: (frame, direct, writtenLate) => {
      mail.push(frame.data);
      return answer(frame, direct, writtenLate);
    },
  };
  return { relay, child, mail };
}

describe("task subagents on the native path", () => {
  test(
    "a subagent has an address of its own once Envoy has answered with the list",
    inRow(async () => {
      const { host, envoy } = await start("subagent-address");
      const { relay, child, mail } = subagentOf(RECORDED_SESSION);
      const asked = relay.directAddress(child, "ses_child");
      await envoy.library.save({ list: FIRST_LIST });
      const address = await asked;
      expect(address).not.toBe(RECORDED_SESSION);
      const raw = sessionMail("for the child", { topic: `notifications.agent.${address}` });
      expect(await envoy.library.give("m-1", raw)).toBe("handled");
      expect(mail).toEqual([raw]);
      expect(host.shown("words for the child")).toEqual([]);
      expect(envoy.library.changes).toEqual([]);
    })
  );

  test(
    "the mail of an ended subagent goes to the agent, once",
    inRow(async () => {
      const { host, envoy } = await start("subagent-ended");
      const { relay, child, mail } = subagentOf(RECORDED_SESSION);
      const asked = relay.directAddress(child, "ses_child");
      await envoy.library.save({ list: FIRST_LIST });
      const topic = `notifications.agent.${await asked}`;
      await relay.detachDirect(child, "ses_child");
      const raw = sessionMail("for the ended child", { topic });
      const word = await onPassClock((clock) =>
        clock.stepping(
          "the agent to take its subagent's mail",
          envoy.library.give("m-1", raw),
          60_000,
          1_000
        )
      );
      expect(word).toBe("handled");
      expect(mail).toEqual([]);
      expect(host.shown("words for the ended child")).toHaveLength(1);
      expect(await envoy.library.give("m-1", raw)).toBe("handled-before");
      expect(host.shown("words for the ended child")).toHaveLength(1);
    })
  );

  test(
    "a new conversation takes the mail of a subagent of the one before it",
    inRow(async () => {
      const { host, envoy } = await start("subagent-replaced");
      const { relay, child, mail } = subagentOf(RECORDED_SESSION);
      const asked = relay.directAddress(child, "ses_child");
      await envoy.library.save({ list: FIRST_LIST });
      const topic = `notifications.agent.${await asked}`;
      await host.switchTo(new ConfirmedJournal([], NEXT_SESSION), "new");
      await until(
        "the next session to open its mail",
        rowProbe(() => envoy.libraries.length === 2)
      );
      await settle();
      const raw = sessionMail("for the earlier child", { topic });
      const word = await onPassClock((clock) =>
        clock.stepping(
          "the next conversation to take the mail",
          envoy.library.give("m-1", raw, { from: RECORDED_SESSION }),
          60_000,
          1_000
        )
      );
      expect(word).toBe("handled");
      expect(mail).toEqual([]);
      expect(host.shown("words for the earlier child")).toHaveLength(1);
    })
  );

  test(
    "a subagent that may have had a message before a restart gets it marked as a possible repeat",
    inRow(async () => {
      const { host, envoy } = await start("subagent-unfinished");
      const first = subagentOf(RECORDED_SESSION, () => Promise.withResolvers<void>().promise);
      const asked = first.relay.directAddress(first.child, "ses_child");
      await envoy.library.save({ list: FIRST_LIST });
      const raw = sessionMail("begun", { topic: `notifications.agent.${await asked}` });
      void envoy.library.give("m-1", raw);
      await until(
        "the subagent to be given the message",
        rowProbe(() => first.mail.length > 0)
      );

      const { envoy: later } = await startAgain("subagent-repeat", host);
      const marks: (boolean | undefined)[] = [];
      const again = subagentOf(RECORDED_SESSION, (_frame, direct) => {
        marks.push(direct?.mayBeRepeat);
      });
      const askedAgain = again.relay.directAddress(again.child, "ses_child");
      await later.library.save({ list: FIRST_LIST });
      await askedAgain;
      expect(await later.library.give("m-1", raw)).toBe("handled");
      expect(marks).toEqual([true]);
    })
  );

  test(
    "a topic that only a subagent follows is not the session's own, also after a move to the relay",
    inRow(async () => {
      const { host, envoy } = await start("subagent-topic", undefined, { subagentDirect: true });
      const { relay, child, mail } = subagentOf(RECORDED_SESSION);
      await relay.subscribe(child, [TOPIC]);
      expect(envoy.library.changes.map(({ topic, kind }) => ({ topic, kind }))).toEqual([
        { topic: TOPIC, kind: "follow" },
      ]);
      const first = sessionMail("on the native path", { topic: TOPIC });
      expect(await envoy.library.give("m-1", first)).toBe("handled");
      await envoy.moveToRelay();
      await until(
        "the registration at the listener",
        rowProbe(() => host.registrations.length > 0)
      );
      const inbox = host.relay(1, sessionMail("on the relay", { topic: TOPIC }), {
        subject: TOPIC,
      });
      await until(
        "the relay's frame to be answered",
        rowProbe(() => host.settled(inbox).length > 0)
      );
      expect(mail).toHaveLength(2);
      expect(host.shown("words on the")).toEqual([]);
    })
  );
});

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
      await until(
        "the person to be told",
        rowProbe(() => back.dispatch.replies.length > 0)
      );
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
          "the Stop's answer and the word to the person",
          () => host.stopAnswers().length > 0 && host.dispatch.replies.length > 0,
          AGENT_STREAM_INTERRUPT_ANSWER_MS - 1,
          100
        );
      });
      expect(host.stopAnswers()).toEqual([
        expect.objectContaining({ outcome: "stopped", withdrawn: [] }),
      ]);
      expect(told(host)).toEqual([[1, OMP_STOP_NOT_KNOWN]]);
      ended.resolve();
      expect(await word).toBe("handled");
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
      await until(
        "the person to be told",
        rowProbe(() => host.dispatch.replies.length > 0)
      );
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
      await host.announceSwitch();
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
    "a new conversation names the old session and ends it",
    inRow(async () => {
      const { host, envoy } = await start("new");
      const [old] = envoy.libraries;
      await host.switchTo(new ConfirmedJournal([], NEXT_SESSION), "new");
      await until(
        "the old session to end",
        rowProbe(() => old?.hasEnded === true)
      );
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
