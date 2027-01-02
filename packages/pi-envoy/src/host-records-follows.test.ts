import { describe, expect, setSystemTime, test } from "bun:test";
import { join } from "node:path";
import { FOLLOW_NOT_SAVED } from "@legion/envoy-client/host/follow-answers";
import { claimEnvoyRole } from "@legion/pi-shared/role-claim-bridge";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import {
  bootRecordedHost,
  bootSubagent,
  ConfirmedJournal,
  earlierRow,
  type JournalRow,
  RECORDED_AGENT,
  RECORDED_SESSION,
  type RecordedHostOptions,
  sessionMail,
} from "../test/confirmed-host";
import {
  holdPassDeadline,
  rowProbe,
  settle,
  useListenerRetryDelay,
} from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import {
  HOUR,
  MINUTE,
  passFollowLimit,
  type RecordedTestHost,
  settlement,
  shownByEarlierBuild,
  useRecordedRows,
} from "../test/recorded-rows";
import { StandInEnvoy } from "../test/stand-in-envoy";
import { followChangesIn, followsIn, nativeNewsIn, recordEntry } from "../test/stored-records";
import { resolveSubagentTopicRelay, type SubagentTopicTarget } from "./envoy-session";

useRecordedRows();

const workDirectory = temporaryDirectories("follows-");

describe("a start keeps what the session follows", () => {
  const history = () => shownByEarlierBuild(sessionMail("history"), Date.now() - 2 * HOUR);

  test(
    "one event that reaches two sessions of one process shows once in each, and its repeat to the first shows nothing",
    inRow(async () => {
      const topic = "notifications.github.acme.widgets.pull_request.7";
      const event = sessionMail("for both sessions", {
        source: "github",
        source_session: undefined,
        dedupe_key: "github.delivery-7",
        topic,
      });
      const first = new ConfirmedJournal(history());
      const host = await bootRecordedHost("two-sessions", first);
      const receive = async (sequence: number): Promise<readonly string[]> => {
        await host.follow(topic);
        const inbox = host.give(sequence, event, { subject: topic });
        await settlement(host, inbox);
        return host.settled(inbox);
      };
      expect(await receive(1)).toEqual(["done"]);
      expect(host.shown("words for both sessions")).toHaveLength(1);

      const second = new ConfirmedJournal([], "ses_second");
      await host.switchTo(second, "new");
      expect(await receive(2)).toEqual(["done"]);
      expect(host.shown("words for both sessions")).toHaveLength(2);

      const resumed = first.reopened();
      await host.switchTo(resumed, "resume");
      expect(await receive(3)).toEqual(["done"]);
      expect(host.shown("words for both sessions")).toHaveLength(2);
    })
  );

  test(
    "an event for a role's holder that also owns the issue shows once after a stop before its first copy had shown",
    inRow(async () => {
      const issue = "notifications.dispatch.issue.ACME.ACME-7.comment.created";
      const event = sessionMail("for the holder", { dedupe_key: "dispatch-77" });
      const journal = new ConfirmedJournal(history());
      const stopped = await bootRecordedHost("holder-stopped", journal);
      await stopped.startTurn();
      stopped.give(1, event);
      await settle();
      expect(stopped.shown("words for the holder")).toEqual([]);
      const kept = journal.reopened();
      await stopped.kill();
      expect(kept.cards("words for the holder")).toEqual([]);

      const restarted = await bootRecordedHost("holder-restarted", kept);
      const inboxes = [
        restarted.give(2, event, { subject: issue }),
        restarted.give(1, event, { givenAgain: true }),
      ];
      for (const inbox of inboxes) await settlement(restarted, inbox);
      expect(inboxes.map((inbox) => restarted.settled(inbox))).toEqual([["done"], ["done"]]);
      expect(restarted.shown("words for the holder")).toHaveLength(1);
    })
  );

  test(
    "a new session follows none of the topics of the one it replaces, which gets them back on its resume",
    inRow(async () => {
      const topic = "notifications.team.alpha";
      const first = new ConfirmedJournal(history());
      const host = await bootRecordedHost("own-follows", first);
      await host.follow(topic);
      expect(host.listedTopics()).toEqual([topic]);

      await host.switchTo(new ConfirmedJournal([], "ses_after_new"), "new");
      await until(
        "the new session to open its mail",
        rowProbe(() => host.envoy.library.options.session === "ses_after_new")
      );
      expect(host.listedTopics()).toEqual([]);

      await host.switchTo(first.reopened(), "resume");
      await until(
        "the first session to open its mail again",
        rowProbe(() => host.envoy.library.options.session === RECORDED_SESSION)
      );
      expect(host.listedTopics()).toEqual([topic]);
    })
  );
});

const personRemoves = (topics: readonly string[]): string => {
  const by = { kind: "user", id: "alice" };
  return sessionMail("removal", {
    source: "dispatch",
    payload: JSON.stringify({
      issue_key: "LEGION-1",
      type: "subscription.removed",
      created_at: new Date().toISOString(),
      actor: by,
      notify: true,
      payload: { session_id: RECORDED_SESSION, by, topics },
    }),
  });
};

describe("a topic that the agent asked for by its own name", () => {
  const TOPIC = "notifications.team.deploys";
  const OTHER = "notifications.team.reviews";
  const WIDE = `${TOPIC}.>`;
  const ISSUE = "notifications.dispatch.issue.LEGION-7";
  const ISSUE_WIDE = `${ISSUE}.>`;
  type Host = Awaited<ReturnType<typeof bootRecordedHost>>;

  async function restarted(host: Host, label: string): Promise<Host> {
    const kept = host.journal().reopened();
    await host.kill();
    return await bootRecordedHost(label, kept);
  }

  async function cardsFor(
    host: Host,
    sequence: number,
    words: string,
    topic = TOPIC
  ): Promise<number> {
    const inbox = host.give(sequence, sessionMail(words, { topic }), { subject: topic });
    await settlement(host, inbox);
    expect(host.settled(inbox)).toEqual(["done"]);
    return host.shown(`words ${words}`).length;
  }

  test.each([
    ["before", [TOPIC, WIDE]],
    ["after", [WIDE, TOPIC]],
  ] as const)(
    "%s its wide form stays when that is removed, also through restarts",
    async (when, order) =>
      await inRow(async () => {
        const label = `asked-${when}`;
        const first = await bootRecordedHost(label, new ConfirmedJournal());
        for (const topic of order) await first.follow(topic);

        const second = await restarted(first, `${label}-second`);
        expect((await second.unfollow(WIDE)).details).toEqual({ removed: [WIDE], kept: [] });
        expect(second.listedTopics()).toEqual([TOPIC]);

        const third = await restarted(second, `${label}-third`);
        expect(await cardsFor(third, 1, `${label} kept`)).toBe(1);
        expect((await third.unfollow(TOPIC)).details).toEqual({ removed: [TOPIC], kept: [] });
        expect(third.listedTopics()).toEqual([]);

        const fourth = await restarted(third, `${label}-fourth`);
        expect((await fourth.unfollow(TOPIC)).details).toEqual({ removed: [], kept: [] });
      })()
  );

  test(
    "goes with its wide form where only that was asked for, also after a restart",
    inRow(async () => {
      const first = await bootRecordedHost("asked-wide", new ConfirmedJournal());
      await first.follow(WIDE);
      const second = await restarted(first, "asked-wide-second");
      expect((await second.unfollow(WIDE)).details).toEqual({ removed: [TOPIC, WIDE], kept: [] });
      expect(second.listedTopics()).toEqual([]);
    })
  );

  test(
    "and ended stays off Envoy's list while its wide form is followed, and after that ends",
    inRow(async () => {
      const host = await bootRecordedHost("asked-ended", new ConfirmedJournal());
      await host.follow(WIDE);
      expect((await host.unfollow(TOPIC)).details).toEqual({ removed: [TOPIC], kept: [] });
      await host.follow(OTHER);
      expect(host.listed(TOPIC)).toBe(false);
      expect((await host.unfollow(WIDE)).details).toEqual({ removed: [WIDE], kept: [] });
      expect(host.listedTopics()).toEqual([OTHER]);
    })
  );

  test.each(["after", "together with"] as const)(
    "through a task subagent, %s the request for its wide form, stays where that is removed at once",
    async (when) =>
      await inRow(async () => {
        const label = `asked-${when.length}`;
        const sessionDirectory = workDirectory();
        await Bun.write(join(sessionDirectory, `${RECORDED_SESSION}.jsonl`), "");
        const host = await bootRecordedHost(label, new ConfirmedJournal(), { sessionDirectory });
        const child = await bootSubagent(label, sessionDirectory);
        const wide = child.use("envoy_subscribe", { topics: [WIDE] });
        if (when === "after") await wide;
        const answers = await Promise.all([
          child.use("envoy_subscribe", { topics: [TOPIC] }),
          child.use("envoy_unsubscribe", { topics: [WIDE] }),
        ]);
        expect(answers.map(({ details }) => details)).toEqual([
          { added: [], already: [TOPIC], refused: [], warnings: [] },
          { removed: [WIDE], kept: [] },
        ]);
        expect((await wide).details.added).toEqual([TOPIC, WIDE]);
        expect(host.listedTopics()).toEqual([TOPIC]);
      })()
  );

  test(
    "in two spellings ends in both, here and at Envoy, when the agent ends one",
    inRow(async () => {
      const full = "notifications.dispatch.issue.LEGION.LEGION-7";
      const host = await bootRecordedHost("asked-spellings", new ConfirmedJournal());
      await host.follow([ISSUE, full]);
      expect((await host.unfollow(ISSUE)).details).toEqual({ removed: [ISSUE, full], kept: [] });
      expect(host.listedTopics()).toEqual([]);
      expect((await host.unfollow(full)).details).toEqual({ removed: [], kept: [] });
    })
  );

  test.each([
    [
      "wide-1",
      "the wide form alone leaves it",
      [ISSUE, ISSUE_WIDE],
      [ISSUE_WIDE],
      [ISSUE],
      [ISSUE_WIDE],
    ],
    [
      "wide-2",
      "the wide form alone takes it where only that was asked for",
      [ISSUE_WIDE],
      [ISSUE_WIDE],
      [],
      [ISSUE, ISSUE_WIDE],
    ],
    [
      "topic",
      "it alone leaves its wide form",
      [ISSUE, ISSUE_WIDE],
      [ISSUE],
      [ISSUE_WIDE],
      [ISSUE, ISSUE_WIDE],
    ],
    [
      "both",
      "both leaves neither",
      [ISSUE, ISSUE_WIDE],
      [ISSUE, ISSUE_WIDE],
      [],
      [ISSUE, ISSUE_WIDE],
    ],
  ] as const)(
    "%s: a person's removal of %s, also for the names after a restart",
    async (name, _, asked, named, left, endedNext) =>
      await inRow(async () => {
        const label = `person-removes-${name}`;
        const first = await bootRecordedHost(label, new ConfirmedJournal());
        for (const topic of asked) await first.follow(topic);
        const inbox = first.give(1, personRemoves(named));
        await settlement(first, inbox);
        expect(first.settled(inbox)).toEqual(["done"]);
        await until(
          "the removal at Envoy",
          rowProbe(() => first.listedTopics().length === left.length)
        );
        expect(first.listedTopics()).toEqual([...left]);

        const second = await restarted(first, `${label}-second`);
        await second.follow(ISSUE_WIDE);
        expect((await second.unfollow(ISSUE_WIDE)).details).toEqual({
          removed: [...endedNext],
          kept: [],
        });
      })()
  );

  test(
    "goes with its wide form once a build without names removed both and followed them again",
    inRow(async () => {
      const first = await bootRecordedHost("asked-older", new ConfirmedJournal());
      await first.follow(TOPIC);
      await first.follow(WIDE);
      const both = { topics: [TOPIC, WIDE] };
      const changes = [
        { operation: "change", added: {}, removed: both },
        { operation: "change", added: both, removed: {} },
      ] as const;
      const { rows } = first.journal().reopened();
      await first.kill();
      const journal = new ConfirmedJournal([
        ...rows,
        ...changes.map((change) =>
          earlierRow("custom", recordEntry(RECORDED_SESSION, "follow-change", change))
        ),
      ]);
      const second = await bootRecordedHost("asked-older-second", journal);
      expect((await second.unfollow(WIDE)).details).toEqual({ removed: [TOPIC, WIDE], kept: [] });
    })
  );

  test(
    "stays a task subagent's when that removes the wide form while its follow of both is open",
    inRow(async () => {
      const sessionDirectory = workDirectory();
      await Bun.write(join(sessionDirectory, `${RECORDED_SESSION}.jsonl`), "");
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("asked-open-child", journal, { sessionDirectory });
      const child = await bootSubagent("asked-open-child", sessionDirectory);
      journal.hold((row) => followChangesIn([row]).length > 0);
      const following = child.use("envoy_subscribe", { topics: [TOPIC, WIDE] });
      await until(
        "the follow to wait for its save",
        rowProbe(() => journal.waiting().length > 0)
      );
      const removing = child.use("envoy_unsubscribe", { topics: [WIDE] });
      await settle();
      journal.release();
      await following;
      expect((await removing).details).toEqual({ removed: [WIDE], kept: [] });
      expect([TOPIC, WIDE].map(host.listed)).toEqual([true, false]);
    })
  );

  test(
    "goes with everything that its task subagent leaves while its follow is open",
    inRow(async () => {
      const sessionDirectory = workDirectory();
      await Bun.write(join(sessionDirectory, `${RECORDED_SESSION}.jsonl`), "");
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost("all-open-child", journal, { sessionDirectory });
      const child = await bootSubagent("all-open-child", sessionDirectory);
      journal.hold((row) => followChangesIn([row]).length > 0);
      const following = child.use("envoy_subscribe", { topics: [TOPIC] });
      await until(
        "the follow to wait for its save",
        rowProbe(() => journal.waiting().length > 0)
      );
      const waiting = child.use("envoy_subscribe", { topics: [TOPIC, WIDE] });
      const removing = child.use("envoy_unsubscribe", {});
      await settle();
      journal.release();
      await Promise.all([following, waiting, removing]);
      expect([TOPIC, WIDE].map(host.listed)).toEqual([false, false]);
    })
  );

  test(
    "stays in a fork too when its wide form is removed there",
    inRow(async () => {
      const parent = await bootRecordedHost("asked-parent", new ConfirmedJournal());
      await parent.follow(TOPIC);
      await parent.follow(WIDE);
      const rows = JSON.stringify(parent.journal().reopened().rows);
      await parent.kill();
      const fork = await bootRecordedHost(
        "asked-fork",
        new ConfirmedJournal(JSON.parse(rows.replaceAll(RECORDED_SESSION, "ses_parent"))),
        { native: new StandInEnvoy() }
      );
      expect((await fork.unfollow(WIDE)).details).toEqual({ removed: [WIDE], kept: [] });
      expect(fork.listedTopics()).toEqual([TOPIC]);
    })
  );
});

test(
  "a topic post that a subagent still saves goes back, also when that subagent loaded the plugin again",
  inRow(async () => {
    const topic = "notifications.team.alpha";
    const label = "loaded-again";
    const { ChildRefusedError }: typeof import("./ended-subagent-mail") = await import(
      `./ended-subagent-mail.ts?${label}`
    );
    const host = await bootRecordedHost(label, new ConfirmedJournal());
    const relay = resolveSubagentTopicRelay(
      `/sessions/${RECORDED_SESSION}/Scout.jsonl`,
      "ses_child"
    );
    if (relay === undefined) throw new Error("the session has no relay for its subagents");
    let isSaving = true;
    await relay.subscribe(
      {
        topics: new Map(),
        open: () => true,
        deliver: async () => {
          if (isSaving) throw new ChildRefusedError("at-work");
        },
      },
      [topic]
    );
    const post = async (delivered: number) => {
      const inbox = host.give(1, sessionMail("saving", { topic }), {
        givenAgain: delivered > 1,
        subject: topic,
        storedAt: Date.now(),
      });
      await settlement(host, inbox);
      return host.settled(inbox);
    };
    expect(await post(1)).toEqual(["nak"]);
    isSaving = false;
    expect(await post(2)).toEqual(["done"]);
  })
);

test(
  "an empty topic in a subscribe is refused by name, and the session still gets its mail",
  inRow(async () => {
    const topic = "notifications.team.alpha";
    const history = shownByEarlierBuild(sessionMail("history"), Date.now() - 2 * HOUR);
    const host = await bootRecordedHost("empty-topic", new ConfirmedJournal(history));
    const [answer] = (await host.follow(["", topic])).content;
    expect(answer?.text).toContain('Envoy refused the empty topic ""');
    expect([host.listed(topic), host.listed("")]).toEqual([true, false]);

    const inbox = host.give(1, sessionMail("after", { topic }), {
      subject: topic,
      storedAt: Date.now() + 1_000,
    });
    await settlement(host, inbox);
    expect(host.settled(inbox)).toEqual(["done"]);
    expect(host.shown("words after")).toHaveLength(1);
  })
);

describe("a change of what is followed while the records do not answer", () => {
  const TOPIC = "notifications.team.alpha";
  const EARLIER = "notifications.team.earlier";
  const CHANGES = ["envoy_subscribe", "envoy_unsubscribe"] as const;
  const WHO = ["session", "task subagent"] as const;
  const NOT_SAVED = expect.objectContaining({
    content: [expect.objectContaining({ text: expect.stringContaining(FOLLOW_NOT_SAVED) })],
    details: expect.objectContaining({ saved: false }),
  });
  const changesFollows = (row: JournalRow): boolean =>
    followChangesIn([row]).length > 0 ||
    nativeNewsIn([row]).some(({ changes = [] }) => changes.length > 0);

  async function duringAnOutage(
    label: string,
    {
      who = "session",
      followed,
      topic = TOPIC,
      ...options
    }: RecordedHostOptions & {
      readonly who?: (typeof WHO)[number];
      readonly followed: boolean;
      readonly topic?: string;
    }
  ) {
    const history = shownByEarlierBuild(sessionMail("history"), Date.now() - 2 * HOUR);
    const journal = new ConfirmedJournal(history);
    const sessionDirectory = workDirectory();
    await Bun.write(join(sessionDirectory, `${RECORDED_SESSION}.jsonl`), "");
    const host = await bootRecordedHost(label, journal, { ...options, sessionDirectory });
    const subagent =
      who === "session" ? undefined : (await bootSubagent(label, sessionDirectory)).use;
    const answers: unknown[] = [];
    const change = (name: (typeof CHANGES)[number], signal?: AbortSignal) => {
      const own = name === "envoy_subscribe" ? host.follow : host.unfollow;
      const parameters = { topics: [topic] };
      return (subagent?.(name, parameters, signal) ?? own(topic, signal)).then((answer) => {
        answers.push(answer);
      });
    };
    if (followed) {
      await change("envoy_subscribe");
      answers.length = 0;
    }
    journal.hold(changesFollows);
    const untilHeld = async () => {
      await until(
        "the change to wait for its save",
        rowProbe(() => journal.waiting().length > 0)
      );
      await settle();
    };
    const restarted = async () => {
      journal.release();
      await until(
        "the records to hold each change",
        rowProbe(
          () =>
            journal.waiting().length === 0 && journal.reopened().rows.length === journal.rows.length
        )
      );
      await settle();
      const kept = journal.reopened();
      await host.kill();
      return await bootRecordedHost(`${label}-back`, kept);
    };
    return { host, journal, subagent, answers, change, untilHeld, restarted };
  }

  test.each(WHO.flatMap((who) => CHANGES.map((name) => ({ who, name }))))(
    "$name of a $who is answered at its limit, and counts at once",
    async ({ who, name }) =>
      await inRow(async () => {
        const followed = name === "envoy_unsubscribe";
        const label = `unsaved-${who.length}-${followed}`;
        const { host, journal, answers, change, untilHeld } = await duringAnOutage(label, {
          who,
          followed,
        });
        expect(host.listed(TOPIC)).toBe(followed);
        void change(name);
        await untilHeld();
        expect(answers).toEqual([]);

        passFollowLimit();
        await settle();
        expect(answers).toEqual([NOT_SAVED]);
        expect(host.listed(TOPIC)).toBe(!followed);
        expect(journal.waiting()).toHaveLength(1);
      })()
  );

  test.each(WHO.flatMap((who) => CHANGES.map((name) => ({ who, name }))))(
    "a Stop ends the wait of $name of a $who at once",
    async ({ who, name }) =>
      await inRow(async () => {
        const followed = name === "envoy_unsubscribe";
        const label = `unsaved-stop-${who.length}-${followed}`;
        const { host, answers, change, untilHeld } = await duringAnOutage(label, {
          who,
          followed,
        });
        const stop = new AbortController();
        void change(name, stop.signal);
        await untilHeld();
        expect(answers).toEqual([]);

        stop.abort();
        await settle();
        expect(answers).toEqual([NOT_SAVED]);
        expect(host.listed(TOPIC)).toBe(!followed);
      })()
  );

  test.each([
    { who: "session", second: "envoy_subscribe" },
    { who: "task subagent", second: "envoy_unsubscribe" },
  ] as const)(
    "a Stop ends the wait of $second of a $who for the change before it, and nothing changes",
    async ({ who, second }) =>
      await inRow(async () => {
        const { host, answers, change, untilHeld } = await duringAnOutage(
          `unsaved-turn-${who.length}`,
          { who, followed: false }
        );
        void change("envoy_subscribe");
        await untilHeld();
        const stop = new AbortController();
        void change(second, stop.signal);
        await settle();
        expect(answers).toEqual([]);

        stop.abort();
        await settle();
        expect(answers).toEqual([expect.objectContaining({ isError: true })]);
        passFollowLimit();
        await settle();
        expect(answers.slice(1)).toEqual([NOT_SAVED]);
        expect(host.listed(TOPIC)).toBe(true);
      })()
  );

  test.each(
    (["switch of the session", "end of the process"] as const).flatMap((end) =>
      CHANGES.map((name) => ({ end, name }))
    )
  )(
    "$name that waits behind a running save as the $end comes holds at the next start",
    async ({ end, name }) =>
      await inRow(async () => {
        const isFollow = name === "envoy_subscribe";
        const isSwitch = end === "switch of the session";
        const label = `unsaved-left-${isSwitch}-${isFollow}`;
        const { host, journal, change, untilHeld } = await duringAnOutage(label, {
          followed: !isFollow,
        });
        void host.follow(EARLIER);
        await untilHeld();
        void change(name);
        await until(
          "Envoy to hold the topic",
          rowProbe(() => host.listed(TOPIC))
        );
        await settle();
        const ended = isSwitch ? host.announceSwitch("new") : host.shutDown();
        journal.release();
        await ended;
        if (isSwitch) await host.switchTo(new ConfirmedJournal([], "ses_after_new"), "new");
        const kept = journal.reopened();
        await host.kill();

        const back = await bootRecordedHost(`${label}-back`, kept);
        const topics = followsIn(back.journal().rows)?.topics ?? [];
        expect([EARLIER, TOPIC].filter((topic) => topics.includes(topic))).toEqual(
          isFollow ? [EARLIER, TOPIC] : [EARLIER]
        );
      })()
  );

  test.each(CHANGES)(
    "%s whose save the end of the process cuts off is told as not saved",
    async (name) =>
      await inRow(async () => {
        const followed = name === "envoy_unsubscribe";
        const label = `unsaved-end-${followed}`;
        const { host, answers, change, untilHeld } = await duringAnOutage(label, { followed });
        void change(name);
        await untilHeld();
        expect(answers).toEqual([]);

        await host.shutDown();
        await until(
          "the answer to the change",
          rowProbe(() => answers.length > 0)
        );
        expect(answers).toEqual([NOT_SAVED]);
      })()
  );

  test(
    "a change in a session whose records never opened is told as not saved",
    inRow(async () => {
      const journal = new ConfirmedJournal(
        shownByEarlierBuild(sessionMail("history"), Date.now() - 2 * HOUR)
      );
      journal.fail(new Error("the journal's store did not answer"));
      const host = await bootRecordedHost("records-shut", journal);
      expect(await host.follow(TOPIC)).toEqual(NOT_SAVED);
      expect(await host.unfollow(TOPIC)).toEqual(NOT_SAVED);
    })
  );

  test.each([
    { names: ["envoy_subscribe"], followed: false },
    { names: ["envoy_unsubscribe"], followed: true },
    { names: ["envoy_subscribe", "envoy_unsubscribe"], followed: false },
    { names: ["envoy_unsubscribe", "envoy_subscribe"], followed: true },
  ] as const)(
    "a restart after the records answered again has the last of $names",
    async ({ names, followed }) =>
      await inRow(async () => {
        const label = `unsaved-order-${names.length}-${followed}`;
        const { answers, change, untilHeld, restarted } = await duringAnOutage(label, {
          followed,
        });
        for (const name of names) {
          void change(name);
          await untilHeld();
          passFollowLimit();
          await settle();
        }
        expect(answers).toEqual(names.map(() => NOT_SAVED));

        const back = await restarted();
        const topics = followsIn(back.journal().rows)?.topics ?? [];
        expect(topics.includes(TOPIC)).toBe(names.at(-1) === "envoy_subscribe");
      })()
  );

  test.each(["its limit", "a Stop"] as const)(
    "the private address of a task subagent is there after %s",
    async (end) =>
      await inRow(async () => {
        const { subagent, answers, untilHeld } = await duringAnOutage(`unsaved-${end.length}`, {
          who: "task subagent",
          followed: false,
        });
        const stop = new AbortController();
        void subagent?.("envoy_whoami", {}, stop.signal).then(({ content }) => {
          answers.push(...content.map(({ text }) => JSON.parse(text).session_id));
        });
        await untilHeld();
        expect(answers).toEqual([]);

        if (end === "a Stop") stop.abort();
        else passFollowLimit();
        await settle();
        expect(answers).toEqual([expect.stringMatching(/^subagent~/)]);
      })()
  );

  test(
    "a topic that Dispatch took away holds up no later change of it",
    inRow(async () => {
      const topic = "notifications.dispatch.issue.LEGION-1.message";
      const { host, answers, change, untilHeld } = await duringAnOutage("unsaved-removal", {
        followed: true,
        topic,
      });
      host.give(1, personRemoves([topic]), { storedAt: Date.now() + 10_000 });
      await untilHeld();
      void change("envoy_unsubscribe");
      await settle();
      passFollowLimit();
      await settle();
      expect(host.listed(topic)).toBe(false);
      expect(answers).toHaveLength(1);
    })
  );
});
