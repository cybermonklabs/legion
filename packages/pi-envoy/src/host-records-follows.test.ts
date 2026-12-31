import { describe, expect, test } from "bun:test";
import { join } from "node:path";
import { FOLLOW_NOT_SAVED } from "@legion/envoy-client/delivery-ledger";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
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
import { rowProbe, settle } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import {
  HOUR,
  passFollowLimit,
  settlement,
  shownByEarlierBuild,
  useRecordedRows,
} from "../test/recorded-rows";
import { followChangesIn, positionsIn } from "../test/stored-records";
import { resolveSubagentTopicRelay, type SubagentTopicTarget } from "./envoy-session";

useRecordedRows();

const workDirectory = temporaryDirectories("follows-");

describe("a start keeps what the session follows", () => {
  const history = () => shownByEarlierBuild(sessionMail("history"), Date.now() - 2 * HOUR);

  test(
    "a post stored before the start shows on a topic only the listener's row names",
    inRow(async () => {
      const topic = "notifications.team.alpha";
      const host = await bootRecordedHost("listener-topic", new ConfirmedJournal(history()), {
        followedAtListener: [RECORDED_AGENT, topic],
      });

      const inbox = host.relay(1, sessionMail("owed post", { topic }), {
        subject: topic,
        storedAt: Date.now() - HOUR,
      });
      await settlement(host, inbox);
      expect(host.settled(inbox)).toEqual(["done"]);
      expect(host.shown("words owed post")).toHaveLength(1);
    })
  );

  test(
    "a role another session took keeps its topic at the listener, so a post stored before the start shows also after later mail came first",
    inRow(async () => {
      const role = "ops-owner";
      const pattern = "notifications.slack.*.C0ALERTS01.message";
      const subject = "notifications.slack.T0ACME0001.C0ALERTS01.message";
      process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ [role]: [pattern] });
      const held = [
        ...history(),
        earlierRow("custom", {
          customType: "envoy-role-claim",
          data: { role, session_id: RECORDED_SESSION, client_instance_id: "earlier-process" },
        }),
        earlierRow("custom", {
          customType: "envoy-consumer-state",
          data: { session_id: RECORDED_SESSION, follows: { [pattern]: Date.now() - 3 * HOUR } },
        }),
      ];
      const host = await bootRecordedHost("moved-role", new ConfirmedJournal(held), {
        followedAtListener: [RECORDED_AGENT, pattern],
        roleHolder: "ses_new_owner",
      });

      expect(host.registrations[0]?.topics).toContain(pattern);
      const alert = (words: string, event: string) =>
        sessionMail(words, {
          source: "slack",
          source_event_id: event,
          source_session: undefined,
          dedupe_key: `slack.${event}`,
          topic: subject,
        });
      const owed = host.relay(1, alert("owed alert", "Ev1"), {
        subject,
        storedAt: Date.now() - HOUR,
      });
      await settlement(host, owed);
      expect(host.settled(owed)).toEqual(["done"]);
      expect(host.shown("words owed alert")).toHaveLength(1);

      const later = host.relay(3, sessionMail("later"), { storedAt: Date.now() + 10_000 });
      await settlement(host, later);
      await host.beat();
      await host.beat();
      expect(host.listed(pattern)).toBe(true);

      const lost = host.relay(2, alert("lost alert", "Ev2"), {
        subject,
        storedAt: Date.now() - 2 * HOUR,
        delivered: 2,
      });
      await settlement(host, lost);
      expect(host.settled(lost)).toEqual(["done"]);
      expect(host.shown("words lost alert")).toHaveLength(1);
    })
  );

  test(
    "a role left just before the process died still shows the posts stored before that, and none stored after it",
    inRow(async () => {
      const topic = "notifications.team.alerts";
      process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ "ops-owner": [topic] });
      const now = Date.now();
      const claim = (role: string, at: number) =>
        earlierRow(
          "custom",
          {
            customType: "envoy-role-claim",
            data: { role, session_id: RECORDED_SESSION, client_instance_id: "earlier-process" },
          },
          at
        );
      const held = [
        ...history(),
        claim("ops-owner", now - 3 * HOUR),
        earlierRow("custom", {
          customType: "envoy-consumer-state",
          data: { session_id: RECORDED_SESSION, follows: { [topic]: now - 3 * HOUR } },
        }),
        claim("ops-second", now - HOUR),
      ];
      const host = await bootRecordedHost("left-role", new ConfirmedJournal(held), {
        followedAtListener: [RECORDED_AGENT, topic],
      });

      expect(host.registrations[0]?.topics).toContain(topic);
      const owed = host.relay(1, sessionMail("owed post", { topic }), {
        subject: topic,
        storedAt: now - 2 * HOUR,
      });
      await settlement(host, owed);
      expect(host.settled(owed)).toEqual(["done"]);
      expect(host.shown("words owed post")).toHaveLength(1);

      const late = host.relay(2, sessionMail("late post", { topic }), {
        subject: topic,
        storedAt: now - HOUR / 2,
      });
      await settlement(host, late);
      expect(host.settled(late)).toEqual(["done"]);
      expect(host.shown("words late post")).toHaveLength(0);
      await host.beat();
      await host.beat();
      expect(host.listed(topic)).toBe(true);
    })
  );

  test(
    "the posts an ended role's topic still owes show after a restart, also while a subagent follows a topic",
    inRow(async () => {
      const topic = "notifications.team.alerts";
      const childTopic = "notifications.team.child";
      process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ "ops-owner": [topic] });
      const now = Date.now();
      const claim = (role: string, at: number) =>
        earlierRow(
          "custom",
          {
            customType: "envoy-role-claim",
            data: { role, session_id: RECORDED_SESSION, client_instance_id: "earlier-process" },
          },
          at
        );
      const held = [
        ...history(),
        claim("ops-owner", now - 3 * HOUR),
        earlierRow("custom", {
          customType: "envoy-consumer-state",
          data: { session_id: RECORDED_SESSION, follows: { [topic]: now - 3 * HOUR } },
        }),
        claim("ops-second", now - HOUR),
      ];
      const options = { followedAtListener: [RECORDED_AGENT, topic] };
      const left = await bootRecordedHost("ended-role", new ConfirmedJournal(held), options);
      await until(
        "the end of the role's topic to be saved",
        rowProbe(() =>
          positionsIn(left.journal().rows).some(
            ({ ended }) => typeof ended === "object" && ended !== null && topic in ended
          )
        )
      );
      const journal = left.journal().reopened();
      await left.kill();

      const host = await bootRecordedHost("ended-role-back", journal, options);
      expect(host.registrations[0]?.topics).toContain(topic);
      await host.beat();
      await host.beat();
      expect(host.listed(topic)).toBe(true);

      const childMail: string[] = [];
      const relay = resolveSubagentTopicRelay(
        `/sessions/${RECORDED_SESSION}/Scout.jsonl`,
        "ses_child"
      );
      if (relay === undefined) throw new Error("the session has no relay for its subagents");
      await relay.subscribe(
        {
          topics: new Map(),
          open: () => true,
          deliver: ({ data }) => {
            childMail.push(data);
          },
        },
        [childTopic]
      );
      const receive = async (seq: number, label: string, subject: string, storedAt: number) => {
        const inbox = host.relay(seq, sessionMail(label, { topic: subject }), {
          subject,
          storedAt,
        });
        await settlement(host, inbox);
        expect(host.settled(inbox)).toEqual(["done"]);
        return host.shown(`words ${label}`).length;
      };
      expect(await receive(1, "owed post", topic, now - 2 * HOUR)).toBe(1);
      expect(await receive(2, "late post", topic, now - HOUR / 2)).toBe(0);
      const personal = `notifications.dispatch.agent.PRIV.${RECORDED_SESSION}`;
      expect(await receive(3, "personal post", personal, now)).toBe(1);
      expect(await receive(4, "child post", childTopic, Date.now())).toBe(0);
      expect(childMail).toHaveLength(1);
    })
  );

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
        const inbox = host.relay(sequence, event, { subject: topic });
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
      const followedAtListener = [RECORDED_AGENT, issue];
      const event = sessionMail("for the holder", { dedupe_key: "dispatch-77" });
      const journal = new ConfirmedJournal(history());
      const stopped = await bootRecordedHost("holder-stopped", journal, {
        followedAtListener,
      });
      await stopped.startTurn();
      stopped.relay(1, event);
      await settle();
      expect(stopped.shown("words for the holder")).toEqual([]);
      const kept = journal.reopened();
      await stopped.kill();
      expect(kept.cards("words for the holder")).toEqual([]);

      const restarted = await bootRecordedHost("holder-restarted", kept, {
        followedAtListener,
      });
      const inboxes = [
        restarted.relay(2, event, { subject: issue }),
        restarted.relay(1, event, { delivered: 2 }),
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
      const topicsOf = (session: string) =>
        host.registrations.findLast((registration) => registration.session === session)?.topics;
      expect(topicsOf(RECORDED_SESSION)).toContain(topic);

      await host.switchTo(new ConfirmedJournal([], "ses_after_new"), "new");
      expect(topicsOf("ses_after_new")).toBeDefined();
      expect(topicsOf("ses_after_new")).not.toContain(topic);

      await host.switchTo(first.reopened(), "resume");
      expect(topicsOf(RECORDED_SESSION)).toContain(topic);
    })
  );
});

describe("a topic that a role left and a subagent follows", () => {
  const TOPIC = "notifications.team.alerts";

  async function afterRole(label: string) {
    process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ "ops-owner": [TOPIC] });
    const now = Date.now();
    const claim = (role: string, at: number) =>
      earlierRow(
        "custom",
        {
          customType: "envoy-role-claim",
          data: { role, session_id: RECORDED_SESSION, client_instance_id: "earlier-process" },
        },
        at
      );
    const held = [
      ...shownByEarlierBuild(sessionMail("history"), now - 2 * HOUR),
      claim("ops-owner", now - 3 * HOUR),
      earlierRow("custom", {
        customType: "envoy-consumer-state",
        data: { session_id: RECORDED_SESSION, follows: { [TOPIC]: now - 3 * HOUR } },
      }),
      claim("ops-second", now - HOUR),
    ];
    const host = await bootRecordedHost(label, new ConfirmedJournal(held), {
      followedAtListener: [RECORDED_AGENT, TOPIC],
    });
    await until(
      "the end of the role's topic to be saved",
      rowProbe(() =>
        positionsIn(host.journal().rows).some(
          ({ ended }) => typeof ended === "object" && ended !== null && TOPIC in ended
        )
      )
    );
    const relay = resolveSubagentTopicRelay(
      `/sessions/${RECORDED_SESSION}/Scout.jsonl`,
      "ses_child"
    );
    if (relay === undefined) throw new Error("the session has no relay for its subagents");
    const childMail: string[] = [];
    const child: SubagentTopicTarget = {
      topics: new Map(),
      open: () => true,
      deliver: ({ data }) => {
        childMail.push(data);
      },
    };
    await relay.subscribe(child, [TOPIC]);
    let sequence = 0;
    const shows = async (words: string, storedAt: number) => {
      sequence += 1;
      const inbox = host.relay(sequence, sessionMail(words, { topic: TOPIC }), {
        subject: TOPIC,
        storedAt,
      });
      await settlement(host, inbox);
      expect(host.settled(inbox)).toEqual(["done"]);
      return {
        session: host.shown(`words ${words}`).length,
        subagent: childMail.filter((data) => data.includes(`words ${words}`)).length,
      };
    };
    return { host, now, relay, child, shows };
  }

  test(
    "brings the subagent each new post, and the session what the role was owed",
    inRow(async () => {
      const { now, shows } = await afterRole("shared-end");
      expect(await shows("owed post", now - 2 * HOUR)).toEqual({ session: 1, subagent: 0 });
      expect(await shows("new post", Date.now())).toEqual({ session: 0, subagent: 1 });
    })
  );

  test(
    "still brings the session what the role was owed once the subagent has left it",
    inRow(async () => {
      const { host, now, relay, child, shows } = await afterRole("shared-left");
      await relay.unsubscribe(child, [TOPIC]);
      expect(host.listed(TOPIC)).toBe(true);
      expect(await shows("owed post", now - 2 * HOUR)).toEqual({ session: 1, subagent: 0 });
    })
  );

  test(
    "brings the session each new post again once it follows the topic itself",
    inRow(async () => {
      const { host, shows } = await afterRole("shared-again");
      await shows("new post", Date.now());
      await host.beat();
      await host.beat();
      await host.follow(TOPIC);
      expect(await shows("later post", Date.now())).toEqual({ session: 1, subagent: 1 });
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
      const inbox = host.relay(1, sessionMail("saving", { topic }), {
        delivered,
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

for (const [when, isRefusedFirst] of [
  ["before", true],
  ["after", false],
] as const) {
  test(
    `a post refused ${when} its subagent left the topic no longer holds the saved point back`,
    inRow(async () => {
      const topic = "notifications.team.alpha";
      const label = `left-${when}`;
      const { ChildRefusedError }: typeof import("./ended-subagent-mail") = await import(
        `./ended-subagent-mail.ts?${label}`
      );
      const host = await bootRecordedHost(label, new ConfirmedJournal());
      const relay = resolveSubagentTopicRelay(
        `/sessions/${RECORDED_SESSION}/Scout.jsonl`,
        "ses_child"
      );
      if (relay === undefined) throw new Error("the session has no relay for its subagents");
      const saving = Promise.withResolvers<void>();
      const child: SubagentTopicTarget = {
        topics: new Map(),
        open: () => true,
        deliver: () => saving.promise,
      };
      await relay.subscribe(child, [topic]);
      const post = host.relay(10, sessionMail("saving", { topic }), {
        subject: topic,
        storedAt: Date.now(),
      });
      const refuse = async () => {
        saving.reject(new ChildRefusedError("at-work"));
        await settlement(host, post);
        expect(host.settled(post)).toEqual(["nak"]);
      };
      if (isRefusedFirst) await refuse();
      await settlement(host, host.relay(11, sessionMail("next")));
      await settle();
      const saved = () => positionsIn(host.journal().rows).at(-1)?.sequence;
      expect(saved()).toBe(9);

      await relay.unsubscribe(child, [topic]);
      if (!isRefusedFirst) {
        await settle();
        expect(saved()).toBe(9);
        await refuse();
      }
      await settle();
      expect(saved()).toBe(11);
    })
  );
}

test(
  "an empty topic in a subscribe is refused by name, and the session still gets its mail",
  inRow(async () => {
    const topic = "notifications.team.alpha";
    const history = shownByEarlierBuild(sessionMail("history"), Date.now() - 2 * HOUR);
    const host = await bootRecordedHost("empty-topic", new ConfirmedJournal(history));
    const [answer] = (await host.follow(["", topic])).content;
    expect(answer?.text).toContain('Envoy refused the empty topic ""');
    expect([host.listed(topic), host.listed("")]).toEqual([true, false]);

    const inbox = host.relay(1, sessionMail("after", { topic }), {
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
  const changesFollows = (row: JournalRow): boolean => followChangesIn([row]).length > 0;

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
    "$name of a $who is answered at its limit and has reached the listener",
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
          "the listener to hold the topic",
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
        const topics = back.registrations.flatMap((registration) => registration.topics);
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
    "a follow of a task subagent that the listener refuses waits for one limit only",
    inRow(async () => {
      let refuses = false;
      const { answers, change, untilHeld } = await duringAnOutage("unsaved-refused", {
        who: "task subagent",
        followed: false,
        refusesRegistrations: () => refuses,
      });
      refuses = true;
      void change("envoy_subscribe");
      await untilHeld();
      expect(answers).toEqual([]);

      passFollowLimit();
      await settle();
      expect(answers).toEqual([expect.objectContaining({ isError: true })]);
    })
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
        expect(back.registrations.length).toBeGreaterThan(0);
        expect(back.listed(TOPIC)).toBe(names.at(-1) === "envoy_subscribe");
      })()
  );

  test.each(["its limit", "a Stop"] as const)(
    "the private address of a task subagent is there after %s",
    async (end) =>
      await inRow(async () => {
        const { subagent, answers, untilHeld } = await duringAnOutage(`unsaved-${end.length}`, {
          who: "task subagent",
          followed: false,
          subagentDirect: true,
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
      const by = { kind: "user", id: "alice" };
      const removed = sessionMail("removal", {
        source: "dispatch",
        payload: JSON.stringify({
          issue_key: "LEGION-1",
          type: "subscription.removed",
          actor: by,
          notify: true,
          payload: { session_id: RECORDED_SESSION, by, topics: [topic] },
        }),
      });
      host.relay(1, removed, { storedAt: Date.now() + 10_000 });
      await untilHeld();
      void change("envoy_unsubscribe");
      await settle();
      passFollowLimit();
      await settle();
      expect(host.listed(topic)).toBe(false);
      expect(answers).toHaveLength(1);
    })
  );

  test(
    "a resume that releases a topic at the listener goes on without the save of that",
    inRow(async () => {
      const { host, journal, change } = await duringAnOutage("unsaved-release", {
        followed: true,
      });
      journal.hold((row) =>
        followChangesIn([row]).some((payload) =>
          Bun.deepMatch({ removed: { unfollowed: [TOPIC] } }, payload)
        )
      );
      void change("envoy_unsubscribe");
      await until(
        "the listener's answer to wait for its save",
        rowProbe(() => journal.waiting().length > 0)
      );
      const kept = journal.reopened();
      await host.kill();
      passFollowLimit();
      kept.hold(changesFollows);
      const booted: Awaited<ReturnType<typeof bootRecordedHost>>[] = [];
      void bootRecordedHost("unsaved-release-back", kept, {
        followedAtListener: [RECORDED_AGENT, TOPIC],
      }).then((back) => booted.push(back));
      await until(
        "the release to wait for its save",
        rowProbe(() => kept.waiting().length > 0)
      );
      await settle();
      expect(booted).toEqual([]);
      expect(passFollowLimit()).toBe(1);
      await until(
        "the start to go on",
        rowProbe(() => booted.length > 0)
      );
      expect(booted.map((back) => back.listed(TOPIC))).toEqual([false]);
    })
  );
});
