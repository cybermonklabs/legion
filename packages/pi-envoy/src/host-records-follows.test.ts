import { describe, expect, setSystemTime, test } from "bun:test";
import { join } from "node:path";
import { FOLLOW_NOT_SAVED } from "@legion/envoy-client/delivery-ledger";
import { projectRefusal } from "@legion/envoy-client/test/subscribe-answer";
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
import { followChangesIn, positionsIn, recordEntry } from "../test/stored-records";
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
    "a saved name without a known ask brings no post from before its follow",
    inRow(async () => {
      const topic = "notifications.team.alpha";
      const before = Date.now() - HOUR;
      const first = await bootRecordedHost("unknown-ask", new ConfirmedJournal());
      await first.follow(topic);
      const kept = first.journal().reopened();
      await first.kill();
      const named = { operation: "change", added: { asked: [topic] }, removed: {} } as const;
      const { data, ...entry } = recordEntry(RECORDED_SESSION, "follow-change", named);
      const records = data.records.map((record) => ({ ...record, recordedAt: 0 }));
      kept.append(entry.type, { ...entry, data: { records } });

      const host = await bootRecordedHost("unknown-ask-again", kept);
      const times = { "before the follow": before, "after the follow": Date.now() };
      for (const [at, [words, storedAt]] of Object.entries(times).entries()) {
        const post = host.relay(at + 1, sessionMail(words, { topic }), {
          subject: topic,
          storedAt,
        });
        await settlement(host, post);
        expect(host.settled(post)).toEqual(["done"]);
      }
      const shown = Object.keys(times).map((words) => host.shown(`words ${words}`).length);
      expect(shown).toEqual([0, 1]);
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
    "a role followed later than the last saved claim still shows the posts stored before the start, and none stored after it",
    inRow(async () => {
      const topic = "notifications.team.alerts";
      process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ "ops-owner": [topic] });
      const now = Date.now();
      const held = [
        ...history(),
        earlierRow(
          "custom",
          {
            customType: "envoy-role-claim",
            data: {
              role: "ops-second",
              session_id: RECORDED_SESSION,
              client_instance_id: "earlier-process",
            },
          },
          now - 3 * HOUR
        ),
        earlierRow("custom", {
          customType: "envoy-consumer-state",
          data: { session_id: RECORDED_SESSION, follows: { [topic]: now - 2 * HOUR } },
        }),
      ];
      const host = await bootRecordedHost("unsaved-claim", new ConfirmedJournal(held), {
        followedAtListener: [RECORDED_AGENT, topic],
      });
      const shows = async (sequence: number, words: string, storedAt: number) => {
        const post = sessionMail(words, { topic });
        const inbox = host.relay(sequence, post, { subject: topic, storedAt });
        await settlement(host, inbox);
        expect(host.settled(inbox)).toEqual(["done"]);
        return host.shown(`words ${words}`).length;
      };
      expect(await shows(1, "owed post", now - HOUR)).toBe(1);
      expect(await shows(2, "late post", Date.now() + MINUTE)).toBe(0);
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
    const followedAtListener = host.listedTopics();
    await host.kill();
    return await bootRecordedHost(label, kept, { followedAtListener });
  }

  async function cardsFor(
    host: Host,
    sequence: number,
    words: string,
    topic = TOPIC
  ): Promise<number> {
    const inbox = host.relay(sequence, sessionMail(words, { topic }), { subject: topic });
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
        expect(second.releases).toEqual([WIDE]);
        expect(second.leftAtListener).toEqual([[RECORDED_AGENT, TOPIC]]);

        const third = await restarted(second, `${label}-third`);
        expect(await cardsFor(third, 1, `${label} kept`)).toBe(1);
        expect((await third.unfollow(TOPIC)).details).toEqual({ removed: [TOPIC], kept: [] });
        expect(third.releases).toEqual([TOPIC]);

        const fourth = await restarted(third, `${label}-fourth`);
        expect(fourth.listed(TOPIC)).toBe(false);
        expect(await cardsFor(fourth, 2, `${label} left`)).toBe(0);
      })()
  );

  test(
    "goes with its wide form where only that was asked for, also after a restart",
    inRow(async () => {
      const first = await bootRecordedHost("asked-wide", new ConfirmedJournal());
      await first.follow(WIDE);
      const second = await restarted(first, "asked-wide-second");
      expect((await second.unfollow(WIDE)).details).toEqual({ removed: [TOPIC, WIDE], kept: [] });
      expect(second.releases).toEqual([TOPIC, WIDE]);
      expect(second.leftAtListener).toEqual([[RECORDED_AGENT]]);
      expect(await cardsFor(second, 1, "asked for the wide form")).toBe(0);
    })
  );

  test(
    "and ended stays off the listener's row while its wide form is followed, and after that ends",
    inRow(async () => {
      const host = await bootRecordedHost("asked-ended", new ConfirmedJournal());
      await host.follow(WIDE);
      expect((await host.unfollow(TOPIC)).details).toEqual({ removed: [TOPIC], kept: [] });
      await host.follow(OTHER);
      expect(host.listed(TOPIC)).toBe(false);
      expect((await host.unfollow(WIDE)).details).toEqual({ removed: [WIDE], kept: [] });
      expect(host.listedTopics()).toEqual([RECORDED_AGENT, OTHER]);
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
        expect(host.releases).toEqual([WIDE]);
        expect(host.listedTopics()).toEqual([RECORDED_AGENT, TOPIC]);
      })()
  );

  test(
    "in two spellings ends in both, here and at the listener, when the agent ends one",
    inRow(async () => {
      const full = "notifications.dispatch.issue.LEGION.LEGION-7";
      const host = await bootRecordedHost("asked-spellings", new ConfirmedJournal());
      await host.follow([ISSUE, full]);
      expect((await host.unfollow(ISSUE)).details).toEqual({ removed: [ISSUE, full], kept: [] });
      expect(host.releases).toEqual([ISSUE, full]);
      expect((await host.unfollow(full)).details).toEqual({ removed: [], kept: [] });
      expect(host.releases).toEqual([ISSUE, full]);
    })
  );

  test(
    "through a task subagent goes with its wide form where the listener did not take the request",
    inRow(async () => {
      const sessionDirectory = workDirectory();
      await Bun.write(join(sessionDirectory, `${RECORDED_SESSION}.jsonl`), "");
      let refuses = false;
      await bootRecordedHost("asked-refused", new ConfirmedJournal(), {
        sessionDirectory,
        refusesRegistrations: () => refuses,
      });
      const child = await bootSubagent("asked-refused", sessionDirectory);
      await child.use("envoy_subscribe", { topics: [WIDE] });
      refuses = true;
      const refused = await child.use("envoy_subscribe", { topics: [TOPIC] });
      expect(refused.isError).toBe(true);
      refuses = false;
      expect((await child.use("envoy_unsubscribe", { topics: [WIDE] })).details).toEqual({
        removed: [TOPIC, WIDE],
        kept: [],
      });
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
        const inbox = first.relay(1, personRemoves(named));
        await settlement(first, inbox);
        expect(first.settled(inbox)).toEqual(["done"]);
        await until(
          "the removal at the listener",
          rowProbe(() => first.leftAtListener.length > 0)
        );
        expect(first.leftAtListener).toEqual([[RECORDED_AGENT, ...left]]);
        expect(await cardsFor(first, 2, `${label} post`, ISSUE)).toBe(left.length);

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
      expect(second.listed(TOPIC)).toBe(true);
      expect((await second.unfollow(WIDE)).details).toEqual({ removed: [TOPIC, WIDE], kept: [] });
    })
  );

  test(
    "stays a task subagent's when that removes the wide form while its follow of both is open",
    inRow(async () => {
      const sessionDirectory = workDirectory();
      await Bun.write(join(sessionDirectory, `${RECORDED_SESSION}.jsonl`), "");
      const registering = Promise.withResolvers<undefined>();
      let reached = 0;
      let isHeld = false;
      const host = await bootRecordedHost("asked-open-child", new ConfirmedJournal(), {
        sessionDirectory,
        meets: (path) => {
          if (!isHeld || path !== "/v1/interests/subscribe") return undefined;
          reached += 1;
          return registering.promise;
        },
      });
      const child = await bootSubagent("asked-open-child", sessionDirectory);
      isHeld = true;
      const following = child.use("envoy_subscribe", { topics: [TOPIC, WIDE] });
      await until(
        "the registration to be on its way",
        rowProbe(() => reached > 0)
      );
      const removing = child.use("envoy_unsubscribe", { topics: [WIDE] });
      await settle();
      registering.resolve(undefined);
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
      const registering = Promise.withResolvers<undefined>();
      let reached = 0;
      let isHeld = false;
      const host = await bootRecordedHost("all-open-child", new ConfirmedJournal(), {
        sessionDirectory,
        meets: (path) => {
          if (!isHeld || path !== "/v1/interests/subscribe") return undefined;
          reached += 1;
          return registering.promise;
        },
      });
      const child = await bootSubagent("all-open-child", sessionDirectory);
      isHeld = true;
      const following = child.use("envoy_subscribe", { topics: [TOPIC] });
      await until(
        "the registration to be on its way",
        rowProbe(() => reached > 0)
      );
      const waiting = child.use("envoy_subscribe", { topics: [TOPIC, WIDE] });
      const removing = child.use("envoy_unsubscribe", {});
      await settle();
      registering.resolve(undefined);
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
        new ConfirmedJournal(JSON.parse(rows.replaceAll(RECORDED_SESSION, "ses_parent")))
      );
      expect((await fork.unfollow(WIDE)).details).toEqual({ removed: [WIDE], kept: [] });
      expect(await cardsFor(fork, 1, "in the fork")).toBe(1);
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

describe("the topics of a role asked for just before a kill", () => {
  useListenerRetryDelay(0);

  const HELD = "ops-owner";
  const ASKED = "ops-reviewer";
  const OTHER = "ses_other";
  const HELD_TOPIC = "notifications.team.owner";
  const ASKED_TOPIC = "notifications.team.reviewer";
  const CLAIM = "/v1/roles/set";
  const REGISTER = "/v1/interests/subscribe";

  const claimedIn = (row: JournalRow): unknown[] =>
    row.customType === "envoy-role-claim" ? [(row.data as { readonly role: unknown }).role] : [];
  const roleOf = (host: RecordedTestHost): unknown => host.journal().rows.flatMap(claimedIn).at(-1);
  const savesStart = (row: JournalRow): boolean =>
    positionsIn([row]).some(
      ({ follows }) => typeof follows === "object" && follows !== null && ASKED_TOPIC in follows
    );
  const heldByOther = () =>
    Response.json({ error: "held", role: ASKED, holder: OTHER }, { status: 409 });
  const unanswered = () => Response.json({ error: "the claims cannot be read" }, { status: 500 });
  const nameTopics = (): void => {
    process.env.ENVOY_ROLE_TOPICS = JSON.stringify({
      [HELD]: [HELD_TOPIC],
      [ASKED]: [ASKED_TOPIC],
    });
  };

  interface KillMoment {
    readonly unanswered?: string;
    readonly unsaved?: (row: JournalRow) => boolean;
  }
  const UNANSWERED: KillMoment = { unanswered: CLAIM };
  const UNSAVED: KillMoment = { unsaved: (row) => claimedIn(row).includes(ASKED) };
  const UNSTARTED: KillMoment = { unsaved: savesStart };
  const UNREGISTERED: KillMoment = { unanswered: REGISTER };

  async function killedWhileAsking(
    label: string,
    { unanswered: waiting, unsaved }: KillMoment = UNANSWERED,
    earlierRoles?: readonly string[]
  ) {
    nameTopics();
    const askedAt = Date.now() - HOUR;
    setSystemTime(new Date(askedAt));
    const arrived = Promise.withResolvers<void>();
    const answer = Promise.withResolvers<Response>();
    const journal = new ConfirmedJournal();
    let isAsking = false;
    const host = await bootRecordedHost(`${label}-killed`, journal, {
      meets: (path, { role, topics }) => {
        if (!isAsking || (role !== ASKED && topics?.includes(ASKED_TOPIC) !== true)) {
          return undefined;
        }
        if (path === CLAIM) setSystemTime(new Date(askedAt + 10 * MINUTE));
        if (path !== waiting) return undefined;
        arrived.resolve();
        return answer.promise;
      },
    });
    for (const role of earlierRoles ?? [HELD]) await host.takeRole(role);
    isAsking = true;
    if (unsaved !== undefined) journal.hold(unsaved);
    const asking = host.takeRole(ASKED);
    if (waiting !== undefined) {
      await settled(`the listener to have the request ${waiting}`, arrived.promise);
    } else {
      await until(
        "a save after the listener's answer to wait",
        rowProbe(() => journal.waiting().length > 0)
      );
    }
    const kept = journal.reopened();
    const killed = host.kill();
    answer.resolve(heldByOther());
    await settled("the killed process to end", Promise.allSettled([asking, killed]));
    setSystemTime();
    return { askedAt, kept };
  }

  async function nextStart(label: string, kept: ConfirmedJournal, options: RecordedHostOptions) {
    const host = await bootRecordedHost(`${label}-next`, kept, options);
    let posted = 0;
    const post = (words: string, topic: string, storedAt: number) => {
      posted += 1;
      const sequence = posted;
      const raw = sessionMail(words, { topic });
      let delivered = 0;
      return async () => {
        delivered += 1;
        const inbox = host.relay(sequence, raw, { subject: topic, storedAt, delivered });
        await settlement(host, inbox);
        expect(host.settled(inbox)).toEqual(["done"]);
        return host.shown(`words ${words}`).length;
      };
    };
    return { host, post };
  }

  async function unansweredStart(
    label: string,
    kill?: KillMoment,
    atListener: readonly string[] = [RECORDED_AGENT, HELD_TOPIC],
    earlierRoles?: readonly string[]
  ) {
    const { askedAt, kept } = await killedWhileAsking(label, kill, earlierRoles);
    let isAnswered = false;
    const { host, post } = await nextStart(label, kept, {
      followedAtListener: atListener,
      meets: async (path, { role }) =>
        path === CLAIM && role === ASKED && !isAnswered ? unanswered() : undefined,
    });
    const grant = async (): Promise<void> => {
      isAnswered = true;
      await host.beat();
      await until(
        "the asked role to be granted",
        rowProbe(() => roleOf(host) === ASKED)
      );
      await settle();
    };
    return { askedAt, host, post, grant };
  }

  for (const { moment, label, kill, atListener } of [
    {
      moment: "before the listener has the claim",
      label: "unclaimed",
      kill: UNANSWERED,
      atListener: [RECORDED_AGENT, HELD_TOPIC],
    },
    {
      moment: "after the listener has the claim and before its answer is saved",
      label: "unsaved",
      kill: UNSAVED,
      atListener: [RECORDED_AGENT, HELD_TOPIC, ASKED_TOPIC],
    },
  ]) {
    test(
      `a kill ${moment} keeps their start time, and the older role with its own until the claim is granted`,
      inRow(async () => {
        const { askedAt, host, post, grant } = await unansweredStart(label, kill, atListener);
        expect(roleOf(host)).toBe(HELD);
        const owed = post("owed post", ASKED_TOPIC, askedAt + MINUTE);
        expect(await owed()).toBe(1);
        expect(await post("post before the ask", ASKED_TOPIC, askedAt - MINUTE)()).toBe(0);
        expect(await post("post of the older role", HELD_TOPIC, Date.now() + MINUTE)()).toBe(1);

        await grant();
        expect(await owed()).toBe(1);
        expect(await post("post after the grant", ASKED_TOPIC, Date.now() + MINUTE)()).toBe(1);
        expect(await post("post of the left role", HELD_TOPIC, Date.now() + MINUTE)()).toBe(0);
      })
    );

    test(
      `a kill ${moment} leaves none of them once another session holds the role, and the older role stays`,
      inRow(async () => {
        const { askedAt, kept } = await killedWhileAsking(`${label}-refused`, kill);
        const { host, post } = await nextStart(`${label}-refused`, kept, {
          followedAtListener: atListener,
          meets: async (path, { role }) =>
            path === CLAIM && role === ASKED ? heldByOther() : undefined,
        });
        await until(
          "the agent to be told who holds the role",
          rowProbe(() => host.shown(`${OTHER} holds it`).length > 0)
        );
        expect(roleOf(host)).toBe(HELD);
        expect(await post("owed post", ASKED_TOPIC, askedAt + MINUTE)()).toBe(1);
        expect(await post("post after the refusal", ASKED_TOPIC, Date.now() + MINUTE)()).toBe(0);
        expect(await post("post of the older role", HELD_TOPIC, Date.now() + MINUTE)()).toBe(1);
      })
    );
  }

  test(
    "a claim that the killed process got keeps their start time and ends the topics of the older role",
    inRow(async () => {
      const { askedAt, kept } = await killedWhileAsking("got", UNSAVED);
      const { host, post } = await nextStart("got", kept, {
        followedAtListener: [RECORDED_AGENT, HELD_TOPIC, ASKED_TOPIC],
        meets: async (path, { role }) =>
          path === CLAIM && role === ASKED
            ? Response.json({ error: "held", role, holder: RECORDED_SESSION }, { status: 409 })
            : undefined,
      });
      expect(roleOf(host)).toBe(ASKED);
      expect(await post("owed post", ASKED_TOPIC, askedAt + MINUTE)()).toBe(1);
      expect(await post("post of the left role", HELD_TOPIC, Date.now() + MINUTE)()).toBe(0);
    })
  );

  for (const { moment, label, kill } of [
    {
      moment: "after the claim is saved and before their start time is",
      label: "unstarted",
      kill: UNSTARTED,
    },
    {
      moment: "while the listener registers them",
      label: "unregistered",
      kill: UNREGISTERED,
    },
  ]) {
    test(
      `a kill ${moment} keeps the time of the ask`,
      inRow(async () => {
        const { askedAt, kept } = await killedWhileAsking(label, kill);
        const { host, post } = await nextStart(label, kept, {
          followedAtListener: [RECORDED_AGENT, HELD_TOPIC],
        });
        expect(roleOf(host)).toBe(ASKED);
        expect(await post("owed post", ASKED_TOPIC, askedAt + MINUTE)()).toBe(1);
        expect(await post("post before the ask", ASKED_TOPIC, askedAt - MINUTE)()).toBe(0);
      })
    );
  }

  test(
    "a role that the session had left before it asked again gets the posts stored since the ask",
    inRow(async () => {
      const atListener = [RECORDED_AGENT, HELD_TOPIC, ASKED_TOPIC];
      const earlierRoles = [ASKED, HELD];
      const { askedAt, post } = await unansweredStart("left", UNANSWERED, atListener, earlierRoles);
      expect(await post("owed post", ASKED_TOPIC, askedAt + MINUTE)()).toBe(1);
    })
  );

  test(
    "their owed posts reach the session also while a subagent follows a topic",
    inRow(async () => {
      const { askedAt, post, grant } = await unansweredStart("with-subagent");
      const relay = resolveSubagentTopicRelay(
        `/sessions/${RECORDED_SESSION}/Scout.jsonl`,
        "ses_child"
      );
      if (relay === undefined) throw new Error("the session has no relay for its subagents");
      const child: SubagentTopicTarget = {
        topics: new Map(),
        open: () => true,
        deliver: () => undefined,
      };
      await relay.subscribe(child, ["notifications.team.child"]);
      expect(await post("owed post", ASKED_TOPIC, askedAt + MINUTE)()).toBe(1);

      await grant();
      expect(await post("second owed post", ASKED_TOPIC, askedAt + 2 * MINUTE)()).toBe(1);
    })
  );

  test(
    "a start that cannot read the branch opens the relay at once and keeps their start time",
    inRow(async () => {
      const { askedAt, kept } = await killedWhileAsking("unreadable-branch");
      kept.failReads(() => {
        kept.failBranch(new Error("the session store is closed"));
        return false;
      });
      const { host, post } = await nextStart("unreadable-branch", kept, {
        followedAtListener: [RECORDED_AGENT, HELD_TOPIC, ASKED_TOPIC],
        meets: async (path, { role }) =>
          path === CLAIM && role === ASKED ? unanswered() : undefined,
      });
      kept.failReads(undefined);
      expect(() => kept.readBranch()).toThrow("the session store is closed");
      expect(await post("post before the ask", ASKED_TOPIC, askedAt - MINUTE)()).toBe(0);

      kept.failBranch(undefined);
      await host.beat();
      const owed = post("owed post", ASKED_TOPIC, askedAt + MINUTE);
      expect(await owed()).toBe(1);
      expect(await owed()).toBe(1);
    })
  );

  test(
    "stay with their session when a claim of the session left before ends after its deadline",
    inRow(async () => {
      const { kept } = await killedWhileAsking("late-end");
      const passDeadline = holdPassDeadline();
      const first = new ConfirmedJournal([], "ses_first");
      const { host, post } = await nextStart("late-end", first, {
        meets: async (path, { role }) =>
          path === CLAIM && role === ASKED ? unanswered() : undefined,
      });
      const save = first.save.bind(first);
      const saving = Promise.withResolvers<void>();
      const disk = Promise.withResolvers<void>();
      first.save = () => {
        first.save = save;
        saving.resolve();
        return disk.promise;
      };
      const late = host.takeRole("ops-third");
      await settled("the first session's request to wait for its save", saving.promise);
      passDeadline();
      expect((await settled("that request to be given up", late)).isError).toBe(true);

      await host.switchTo(kept, "resume");
      expect(roleOf(host)).toBe(HELD);
      disk.resolve();
      await settle();
      expect(await post("late post", ASKED_TOPIC, Date.now() + MINUTE)()).toBe(1);
    })
  );

  test(
    "none of them is left once the conversation goes back to before the ask",
    inRow(async () => {
      const { host, post } = await unansweredStart("left-branch");
      host.journal().leaveBranch();
      await host.beat();
      await host.beat();
      expect(await post("late post", ASKED_TOPIC, Date.now() + MINUTE)()).toBe(0);
    })
  );

  test(
    "a listener that refuses them for this session's projects is not asked for them again",
    inRow(async () => {
      const { kept } = await killedWhileAsking("not-in-project");
      let refusals = 0;
      const { host } = await nextStart("not-in-project", kept, {
        followedAtListener: [RECORDED_AGENT, HELD_TOPIC],
        meets: async (path, { role, topics }) => {
          if (path === CLAIM && role === ASKED) return heldByOther();
          if (path !== REGISTER || topics?.includes(ASKED_TOPIC) !== true) return undefined;
          refusals += 1;
          const refusal = projectRefusal([ASKED_TOPIC], "topic_not_in_project");
          return Response.json(refusal, { status: 403 });
        },
      });
      const registered = host.registrations.length;
      await host.beat();
      await host.beat();
      expect(host.registrations.length).toBeGreaterThan(registered);
      expect(refusals).toBe(1);
    })
  );

  for (const { by, label, takes } of [
    {
      by: "the agent asks for",
      label: "agent",
      takes: async (booting: Promise<RecordedTestHost>) => {
        await (await booting).takeRole(ASKED);
      },
    },
    {
      by: "Legion claims",
      label: "legion",
      takes: async (booting: Promise<RecordedTestHost>) => {
        await booting;
        await claimEnvoyRole(RECORDED_SESSION, ASKED);
      },
    },
    {
      by: "the launch names",
      label: "launch",
      takes: async (booting: Promise<RecordedTestHost>) => {
        await booting;
      },
    },
  ]) {
    test(
      `a registration names the topic of a role that ${by} only once the topic's start time is saved`,
      inRow(async () => {
        nameTopics();
        if (label === "launch") {
          process.env.ENVOY_SESSION_ROLE = ASKED;
          process.env.ENVOY_SESSION_ROLE_SESSION = RECORDED_SESSION;
        }
        const journal = new ConfirmedJournal();
        journal.hold(savesStart);
        let isNamed = false;
        const booting = bootRecordedHost(`named-${label}`, journal, {
          meets: (path, { topics }) => {
            if (path === REGISTER && topics?.includes(ASKED_TOPIC)) isNamed = true;
            return undefined;
          },
        });
        const taking = takes(booting);
        await until(
          "the start time to wait for its save",
          rowProbe(() => journal.waiting().length > 0)
        );
        await settle();
        expect(isNamed).toBe(false);

        journal.release();
        await settled("the role to be taken", taking);
        expect(isNamed).toBe(true);
      })
    );
  }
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
    "a topic of a task subagent that the listener refuses during its save is in the answer",
    inRow(async () => {
      const reason = "topic_not_in_project";
      const { host, journal, answers, change, untilHeld } = await duringAnOutage("save-refused", {
        who: "task subagent",
        followed: false,
        meets: (path, { topics }) =>
          path === "/v1/interests/subscribe" && topics?.includes(TOPIC) === true
            ? Promise.resolve(Response.json(projectRefusal([TOPIC], reason), { status: 403 }))
            : undefined,
      });
      void change("envoy_subscribe");
      await untilHeld();
      const other = host.follow(EARLIER);
      await until(
        "the listener to take the parent's own topic",
        rowProbe(() => host.listed(EARLIER))
      );
      expect(answers).toEqual([]);

      journal.release();
      await other;
      await until(
        "the subagent's answer",
        rowProbe(() => answers.length > 0)
      );
      expect(answers).toEqual([
        expect.objectContaining({
          details: { added: [], already: [], refused: [{ topic: TOPIC, reason }], warnings: [] },
        }),
      ]);
      expect(host.listed(TOPIC)).toBe(false);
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
      host.relay(1, personRemoves([topic]), { storedAt: Date.now() + 10_000 });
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
