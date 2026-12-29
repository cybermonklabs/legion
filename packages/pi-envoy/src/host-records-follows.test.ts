import { describe, expect, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import {
  bootRecordedHost,
  ConfirmedJournal,
  earlierRow,
  RECORDED_AGENT,
  RECORDED_SESSION,
  sessionMail,
} from "../test/confirmed-host";
import { rowProbe, settle } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { HOUR, settlement, shownByEarlierBuild, useRecordedRows } from "../test/recorded-rows";
import { positionsIn } from "../test/stored-records";
import { resolveSubagentTopicRelay, type SubagentTopicTarget } from "./envoy-session";

useRecordedRows();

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
    "a role another session took keeps its topic until the posts stored before the start have shown",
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
      const alert = sessionMail("owed alert", {
        source: "slack",
        source_event_id: "Ev1",
        source_session: undefined,
        dedupe_key: "slack.Ev1",
        topic: subject,
      });
      const owed = host.relay(1, alert, { subject, storedAt: Date.now() - HOUR });
      await settlement(host, owed);
      expect(host.settled(owed)).toEqual(["done"]);
      expect(host.shown("words owed alert")).toHaveLength(1);

      const later = host.relay(2, sessionMail("later"), { storedAt: Date.now() + 10_000 });
      await settlement(host, later);
      await until("the role's topic to leave the listener's row", async () => {
        await host.beat();
        return !host.listed(pattern);
      });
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
      await until("the role's topic to leave the listener's row", async () => {
        await host.beat();
        return !host.listed(topic);
      });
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

  test.each([
    ["that confirms its entries", true],
    ["that confirms nothing", false],
  ] as const)(
    "on an Oh My Pi %s, one event that reaches two sessions of one process shows once in each, and its repeat to the first shows nothing",
    async (_host, confirms) =>
      await inRow(async () => {
        const topic = "notifications.github.acme.widgets.pull_request.7";
        const event = sessionMail("for both sessions", {
          source: "github",
          source_session: undefined,
          dedupe_key: "github.delivery-7",
          topic,
        });
        const first = new ConfirmedJournal(history());
        const host = await bootRecordedHost(`two-sessions-${confirms}`, first, { confirms });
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

        const resumed = first.reopened(confirms ? "confirmed" : "all");
        await host.switchTo(resumed, "resume");
        expect(await receive(3)).toEqual(["done"]);
        expect(host.shown("words for both sessions")).toHaveLength(2);
      })()
  );

  test.each([
    ["that confirms its entries", true],
    ["that confirms nothing", false],
  ] as const)(
    "on an Oh My Pi %s, an event for a role's holder that also owns the issue shows once after a stop before its first copy had shown",
    async (_host, confirms) =>
      await inRow(async () => {
        const issue = "notifications.dispatch.issue.ACME.ACME-7.comment.created";
        const followedAtListener = [RECORDED_AGENT, issue];
        const event = sessionMail("for the holder", { dedupe_key: "dispatch-77" });
        const journal = new ConfirmedJournal(history());
        const stopped = await bootRecordedHost(`holder-stopped-${confirms}`, journal, {
          confirms,
          followedAtListener,
        });
        await stopped.startTurn();
        if (confirms) journal.hold((row) => row.type === "custom_message");
        stopped.relay(1, event);
        await settle();
        expect(stopped.shown("words for the holder")).toEqual([]);
        const kept = journal.reopened(confirms ? "confirmed" : "all");
        await stopped.kill();
        expect(kept.cards("words for the holder")).toEqual([]);

        const restarted = await bootRecordedHost(`holder-restarted-${confirms}`, kept, {
          confirms,
          followedAtListener,
        });
        const inboxes = [
          restarted.relay(2, event, { subject: issue }),
          restarted.relay(1, event, { delivered: 2 }),
        ];
        for (const inbox of inboxes) await settlement(restarted, inbox);
        expect(inboxes.map((inbox) => restarted.settled(inbox))).toEqual([["done"], ["done"]]);
        expect(restarted.shown("words for the holder")).toHaveLength(1);
      })()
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
