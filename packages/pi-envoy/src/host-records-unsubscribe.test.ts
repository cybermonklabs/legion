import { beforeEach, describe, expect, onTestFinished, setSystemTime, spyOn, test } from "bun:test";
import { join } from "node:path";
import type { UnsubscribeRequest } from "@legion/envoy-client/dispatch-http";
import { type FollowPayload, hostRecord } from "@legion/envoy-client/host/records";
import { savedFollows } from "@legion/envoy-client/host/saved-follows";
import { systemClock } from "@legion/envoy-client/native/clock";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import {
  bootRecordedHost,
  bootSubagent,
  ConfirmedJournal,
  type JournalRow,
  RECORDED_AGENT,
  RECORDED_SESSION,
  type RecordedHostOptions,
  sessionMail,
} from "../test/confirmed-host";
import { rowProbe, settle } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { start } from "../test/native-rows";
import { MINUTE, settlement, useRecordedRows } from "../test/recorded-rows";
import { StandInEnvoy } from "../test/stand-in-envoy";
import {
  followChangesIn,
  followsIn,
  lastAskIn,
  positionsIn,
  removalsIn,
} from "../test/stored-records";

useRecordedRows();

const workDirectory = temporaryDirectories("unsubscribe-");
const ISSUE = "notifications.dispatch.issue.ACME-7";
const TOPIC = `${ISSUE}.>`;
const FORMS = [ISSUE, TOPIC];
const OTHER_ISSUE = "notifications.dispatch.issue.ACME.ACME-7";
const OTHER_TOPIC = `${OTHER_ISSUE}.>`;
const TEAM = "notifications.team.alpha";
const EVENT = "dispatch-7";
const requestNow = (): UnsubscribeRequest => ({
  event_id: EVENT,
  topics: [TOPIC],
  requested_at: new Date().toISOString(),
});

const by = { kind: "user", id: "alice" };
const removalNotice = (askedAt = Date.now()) =>
  sessionMail("removal", {
    event_id: EVENT,
    source: "dispatch",
    payload: JSON.stringify({
      issue_key: "ACME-7",
      type: "subscription.removed",
      created_at: new Date(askedAt).toISOString(),
      actor: by,
      notify: true,
      payload: { session_id: RECORDED_SESSION, by, topics: [TOPIC] },
    }),
  });

type Host = Awaited<ReturnType<typeof bootRecordedHost>>;

function gate() {
  const opened = Promise.withResolvers<undefined>();
  let isReached = false;
  return {
    pass: (): Promise<undefined> => {
      isReached = true;
      return opened.promise;
    },
    isReached: () => isReached,
    open: () => opened.resolve(undefined),
  };
}

function requestingDispatch(listed?: () => Promise<undefined>) {
  const dispatch = new RecordedDispatch();
  const answer = dispatch.answer.bind(dispatch);
  const open: UnsubscribeRequest[] = [];
  const reports: string[] = [];
  const lists: string[] = [];
  dispatch.answer = (url, init) => {
    const asked = /\/agents\/([^/]+)\/unsubscribe-requests(?:\/([^/]+)\/report)?$/.exec(
      url.pathname
    );
    const session = asked?.[1];
    if (session === undefined) return answer(url, init);
    const reported = asked?.[2];
    if (reported !== undefined) {
      reports.push(reported);
      open.splice(0);
      const key = new Headers(init?.headers).get("Idempotency-Key") ?? "";
      return new Response(null, { status: 204, headers: { "Idempotency-Key": key } });
    }
    lists.push(session);
    const items = session === RECORDED_SESSION ? [...open] : [];
    const page = () => Response.json({ items, total: items.length, limit: 200, offset: 0 });
    return listed === undefined ? page() : listed().then(page);
  };
  return { dispatch, open, reports, lists };
}

const followedIn = ({ rows }: ConfirmedJournal): readonly string[] =>
  (followsIn(rows)?.topics ?? []).filter((topic) => topic !== RECORDED_AGENT);

const removedAtEnvoy = (host: Host, topic = TOPIC) =>
  until(
    "the removal at Envoy",
    rowProbe(() => !host.listed(topic))
  );

const isRemovalSaved = (host: Host): boolean =>
  removalsIn(host.journal().reopened().rows).length > 0;

async function following(label: string, options: RecordedHostOptions): Promise<Host> {
  const host = await bootRecordedHost(label, new ConfirmedJournal(), options);
  await host.follow(TOPIC);
  expect(FORMS.map(host.listed)).toEqual([true, true]);
  return host;
}

async function killed(host: Host): Promise<ConfirmedJournal> {
  const kept = host.journal().reopened();
  await host.kill();
  return kept;
}

describe("a person's unsubscribe", () => {
  test(
    "ends a follow in the other spelling of its topic, also after a kill",
    inRow(async () => {
      const { dispatch, reports } = requestingDispatch();
      const host = await bootRecordedHost("spelling", new ConfirmedJournal(), { dispatch });
      await host.follow(OTHER_TOPIC);
      expect(host.listed(OTHER_TOPIC)).toBe(true);
      host.give(1, removalNotice());
      await removedAtEnvoy(host, OTHER_TOPIC);
      expect(host.listedTopics()).toEqual([]);

      const kept = await killed(host);
      expect(followedIn(kept)).toEqual([]);
      const next = await bootRecordedHost("spelling-next", kept, { dispatch });
      expect(followedIn(next.journal())).toEqual([]);
      expect(next.listedTopics()).toEqual([]);
    })
  );

  test(
    "of the wide form in one spelling leaves a topic that the agent asked for in the other, also after a kill",
    inRow(async () => {
      const { dispatch, reports } = requestingDispatch();
      const host = await bootRecordedHost("asked-other", new ConfirmedJournal(), { dispatch });
      await host.follow([OTHER_ISSUE, OTHER_TOPIC]);
      host.give(1, removalNotice());
      await removedAtEnvoy(host, OTHER_TOPIC);
      expect(host.listedTopics()).toEqual([OTHER_ISSUE]);

      const kept = await killed(host);
      const next = await bootRecordedHost("asked-other-next", kept, { dispatch });
      await settle();
      expect(next.listedTopics()).toEqual([OTHER_ISSUE]);
      expect((await next.unfollow(OTHER_ISSUE)).details).toEqual({
        removed: [OTHER_ISSUE],
        kept: [],
      });
    })
  );

  test(
    "of the wide form leaves a topic whose own name waits behind another save",
    inRow(async () => {
      const { dispatch, reports } = requestingDispatch();
      const host = await following("name-waits", { dispatch });
      const journal = host.journal();
      journal.hold((row) => followChangesIn([row]).length > 0);
      const other = host.follow(TEAM);
      await until(
        "the save of the other follow",
        rowProbe(() => journal.waiting().length > 0)
      );
      const named = host.follow(ISSUE);
      await settle();
      host.give(1, removalNotice());
      await settle();
      journal.release();
      await Promise.all([other, named]);
      await removedAtEnvoy(host);
      expect(host.listedTopics().toSorted()).toEqual([ISSUE, TEAM]);
      expect(followedIn(journal).toSorted()).toEqual([ISSUE, TEAM]);
    })
  );

  test(
    "of the wide form leaves a topic that the agent asks for again while the removal is saved",
    inRow(async () => {
      const { dispatch } = requestingDispatch();
      const host = await following("asked-again", { dispatch });
      await host.unfollow(ISSUE);
      const journal = host.journal();
      const isRemoval = (row: JournalRow) => removalsIn([row]).length > 0;
      journal.hold(isRemoval);
      host.give(1, removalNotice());
      await until(
        "the save of the removal",
        rowProbe(() => journal.waiting().some(isRemoval))
      );
      const asked = host.follow(ISSUE);
      await settle();
      journal.release();
      expect((await asked).details.added).toEqual([ISSUE]);
      await removedAtEnvoy(host);
      expect(host.listedTopics()).toEqual([ISSUE]);
      expect(followedIn(journal)).toEqual([ISSUE]);
    })
  );

  test(
    "that a kill cut off leaves a follow made since, in the session and at Envoy",
    inRow(async () => {
      const { dispatch } = requestingDispatch();
      const host = await following("again", { dispatch });
      host.give(1, removalNotice());
      await removedAtEnvoy(host);
      await host.follow(TOPIC);
      expect(FORMS.map(host.listed)).toEqual([true, true]);
      const next = await bootRecordedHost("again-next", await killed(host), { dispatch });
      await settle();
      expect(FORMS.map(next.listed)).toEqual([true, true]);
      expect(followedIn(next.journal()).toSorted()).toEqual(FORMS);
    })
  );

  test(
    "is not undone by a follow that waits behind its save, also after a kill",
    inRow(async () => {
      const { dispatch } = requestingDispatch();
      const host = await following("waiting-follow", { dispatch });
      const journal = host.journal();
      journal.hold((row) => removalsIn([row]).length > 0 || followChangesIn([row]).length > 0);
      host.give(1, removalNotice());
      await until(
        "the save of the removal",
        rowProbe(() => journal.waiting().length > 0)
      );
      const other = host.follow(TEAM);
      await settle();
      journal.release();
      await other;
      await removedAtEnvoy(host);
      const kept = await killed(host);
      expect(followedIn(kept)).toEqual([TEAM]);
      const next = await bootRecordedHost("waiting-follow-next", kept, { dispatch });
      expect(next.listedTopics()).toEqual([TEAM]);
    })
  );

  test(
    "is out of the follows that a fork and an older plugin read in the journal",
    inRow(async () => {
      const { dispatch, reports } = requestingDispatch();
      const parent = await following("parent", { dispatch });
      await parent.follow(TEAM);
      parent.give(1, removalNotice());
      await removedAtEnvoy(parent);
      const kept = await killed(parent);

      const binding = { sessionId: RECORDED_SESSION, journalId: RECORDED_SESSION };
      const records = followChangesIn(kept.rows).map((change) => ({
        raw: "",
        record: hostRecord(binding, "follow-change", change as FollowPayload, 0),
      }));
      const older = savedFollows({ records }).state?.topics ?? [];
      expect([older.includes(TEAM), older.includes(TOPIC)]).toEqual([true, false]);

      const copied: JournalRow[] = JSON.parse(
        JSON.stringify(kept.rows).replaceAll(RECORDED_SESSION, "ses_parent")
      );
      const fork = await bootRecordedHost("fork", new ConfirmedJournal(copied), {
        native: new StandInEnvoy(),
      });
      await settle();
      expect(followedIn(fork.journal())).toEqual([TEAM]);
    })
  );

  test(
    "that Dispatch names only after the session was left ends no follow of the next one",
    inRow(async () => {
      const listing = gate();
      const { dispatch, open, lists } = requestingDispatch(listing.pass);
      open.push(requestNow());
      const host = await bootRecordedHost("left", new ConfirmedJournal(), { dispatch });
      await until(
        "the question for open requests",
        rowProbe(() => lists.length > 0)
      );
      await host.switchTo(new ConfirmedJournal([], "ses_other"), "resume");
      await host.follow(TOPIC);
      listing.open();
      await settle();
      await host.follow(TEAM);
      expect(host.listedTopics().toSorted()).toEqual([...FORMS, TEAM]);
    })
  );

  test(
    "is told to the task subagent whose follow it ends",
    inRow(async () => {
      const sessionDirectory = workDirectory();
      await Bun.write(join(sessionDirectory, `${RECORDED_SESSION}.jsonl`), "");
      const { dispatch, reports } = requestingDispatch();
      const host = await bootRecordedHost("told", new ConfirmedJournal(), {
        dispatch,
        sessionDirectory,
      });
      const child = await bootSubagent("told", sessionDirectory);
      await child.use("envoy_subscribe", { topics: [TOPIC] });
      expect(FORMS.map(host.listed)).toEqual([true, true]);

      host.give(1, removalNotice());
      await removedAtEnvoy(host);
      await settle();
      expect(child.shown(ISSUE)).toHaveLength(1);
    })
  );

  test(
    "leaves a topic that a task subagent asked for by its own name, and tells it of the wide form",
    inRow(async () => {
      const sessionDirectory = workDirectory();
      await Bun.write(join(sessionDirectory, `${RECORDED_SESSION}.jsonl`), "");
      const { dispatch, reports } = requestingDispatch();
      const host = await bootRecordedHost("asked-child", new ConfirmedJournal(), {
        dispatch,
        sessionDirectory,
      });
      const child = await bootSubagent("asked-child", sessionDirectory);
      await child.use("envoy_subscribe", { topics: FORMS });
      host.give(1, removalNotice());
      await removedAtEnvoy(host);
      await settle();
      expect(FORMS.map(host.listed)).toEqual([true, false]);
      expect(child.shown(`ended your subscription to ${TOPIC}.`)).toHaveLength(1);
      expect((await child.use("envoy_unsubscribe", { topics: [ISSUE] })).details).toEqual({
        removed: [ISSUE],
        kept: [],
      });
    })
  );
});

test(
  "a follow whose save waits for an earlier one is saved with the time of its ask",
  inRow(async () => {
    const { dispatch } = requestingDispatch();
    const host = await bootRecordedHost("saved-late", new ConfirmedJournal(), { dispatch });
    const journal = host.journal();
    journal.hold((row) => followChangesIn([row]).length > 0);
    const earlier = host.follow(TEAM);
    await until(
      "the save of the earlier follow",
      rowProbe(() => journal.waiting().length > 0)
    );
    const askedAt = Date.now() - MINUTE;
    setSystemTime(new Date(askedAt));
    try {
      const asking = host.follow(TOPIC);
      await settle();
      setSystemTime();
      journal.release();
      await Promise.all([earlier, asking]);
      await until(
        "the save of the follow",
        rowProbe(() => lastAskIn(journal.rows, TOPIC) !== undefined)
      );
      expect(lastAskIn(journal.rows, TOPIC)).toBe(askedAt);
    } finally {
      setSystemTime();
    }
  })
);

describe("a person's unsubscribe at Envoy", () => {
  const AT = { logId: "log-a", listSeq: 1n, write: "write-a" };
  const asksOf = ({ library }: StandInEnvoy) =>
    library.changes.map(({ kind, topic }) => `${kind} ${topic}`).sort();
  const UNFOLLOWS = FORMS.map((topic) => `unfollow ${topic}`);
  const isVisible = ({ display }: JournalRow): boolean => display === true;

  const followingAtEnvoy = async (label: string, options: RecordedHostOptions) => {
    const { host, envoy } = await start(label, new StandInEnvoy(), options);
    await host.follow(TOPIC);
    expect(asksOf(envoy)).toEqual(FORMS.map((topic) => `follow ${topic}`));
    const answered = envoy.library.changes.splice(0).map(({ id }) => id);
    await envoy.library.save({ answered, list: { topics: FORMS, leavesOut: [], at: AT } });
    return { host, envoy };
  };
  const reporting = (reports: readonly string[]) =>
    until(
      "the report",
      rowProbe(() => reports.length > 0)
    );

  test(
    "takes the topic off Envoy's list, and Dispatch hears of it once Envoy has answered",
    inRow(async () => {
      const { dispatch, reports } = requestingDispatch();
      const { host, envoy } = await followingAtEnvoy("unsubscribe", { dispatch });
      expect(await envoy.library.give("m-1", removalNotice())).toBe("handled");
      expect(host.journal().cards("").filter(isVisible)).toHaveLength(1);
      await settle();
      expect([asksOf(envoy), reports]).toEqual([UNFOLLOWS, []]);
      expect(followsIn(host.journal().rows)?.topics).not.toContain(TOPIC);

      const answered = envoy.library.changes.map(({ id }) => id);
      await envoy.library.save({
        answered,
        list: { topics: [], leavesOut: [], at: { ...AT, listSeq: 2n } },
      });
      await reporting(reports);
      expect(reports).toEqual([EVENT]);
    })
  );

  test(
    "that Dispatch lists at a start is carried out there",
    inRow(async () => {
      const { dispatch, open } = requestingDispatch();
      const { host } = await followingAtEnvoy("unsubscribe-away", { dispatch });
      const kept = await killed(host);
      open.push(requestNow());
      const { envoy } = await start("unsubscribe-start", new StandInEnvoy(), { dispatch }, kept);
      await until(
        "the unfollow",
        rowProbe(() => envoy.library.changes.length > 0)
      );
      expect(asksOf(envoy)).toEqual(UNFOLLOWS);
    })
  );

  test(
    "without a time that can be read ends the follow, where Dispatch lists it at a start",
    inRow(async () => {
      const { dispatch, open } = requestingDispatch();
      const { host } = await followingAtEnvoy("no-time", { dispatch });
      const kept = await killed(host);
      open.push({ ...requestNow(), requested_at: "no time" });
      const { envoy } = await start("no-time-next", new StandInEnvoy(), { dispatch }, kept);
      await until(
        "the unfollow",
        rowProbe(() => envoy.library.changes.length > 0)
      );
      expect(asksOf(envoy)).toEqual(UNFOLLOWS);
    })
  );

  test(
    "is saved with its unfollow, so a kill before Envoy's answer does not bring the topic back",
    inRow(async () => {
      const { dispatch } = requestingDispatch();
      const { host, envoy } = await followingAtEnvoy("cut-off", { dispatch });
      expect(await envoy.library.give("m-1", removalNotice())).toBe("handled");
      const kept = await killed(host);
      const next = await start("cut-off-next", new StandInEnvoy(), { dispatch }, kept);
      await until(
        "the unfollow to be asked for again",
        rowProbe(() => next.envoy.library.changes.length > 0)
      );
      expect(asksOf(next.envoy)).toEqual(UNFOLLOWS);
      expect(followedIn(next.host.journal())).toEqual([]);
    })
  );

  describe("that the session gets after a restart", () => {
    const ROUTES = ["as a message", "in Dispatch's list"] as const;
    beforeEach(() => {
      const clock = spyOn(systemClock, "now").mockImplementation(() => Date.now());
      onTestFinished(() => {
        clock.mockRestore();
        setSystemTime();
      });
    });

    const keptIn = (host: Host): readonly string[] =>
      FORMS.filter((topic) => followsIn(host.journal().rows)?.topics.includes(topic));
    const restarted = async (
      label: string,
      first: Host,
      route: (typeof ROUTES)[number],
      askedAt: number
    ): Promise<readonly string[]> => {
      const kept = await killed(first);
      setSystemTime(new Date(Date.now() + 10 * MINUTE));
      const { dispatch, open, reports } = requestingDispatch();
      if (route === "in Dispatch's list")
        open.push({ ...requestNow(), requested_at: new Date(askedAt).toISOString() });
      const { host, envoy } = await start(
        `${label}-restarted`,
        new StandInEnvoy(),
        { dispatch },
        kept
      );
      const { library } = envoy;
      if (route === "as a message")
        expect(await library.give("m-1", removalNotice(askedAt))).toBe("handled");
      else
        await until(
          "the request to be settled",
          rowProbe(() => reports.length + library.changes.length > 0)
        );
      await settle();
      return keptIn(host);
    };

    test.each(ROUTES)(
      "leaves what the agent followed after it, %s",
      async (route) =>
        await inRow(async () => {
          const askedAt = Date.now() - MINUTE;
          const { host } = await followingAtEnvoy("followed-after", {});
          expect(await restarted("followed-after", host, route, askedAt)).toEqual(FORMS);
        })()
    );

    test.each(ROUTES)(
      "ends what the agent had followed before it, %s",
      async (route) =>
        await inRow(async () => {
          const { host } = await followingAtEnvoy("followed-before", {});
          const askedAt = Date.now() + MINUTE;
          expect(await restarted("followed-before", host, route, askedAt)).toEqual([]);
        })()
    );

    test(
      "leaves a topic whose other spelling the agent followed after it, though Envoy refused that one",
      inRow(async () => {
        const { host, envoy } = await followingAtEnvoy("refused", {});
        const askedAt = Date.now() + MINUTE;
        setSystemTime(new Date(Date.now() + 2 * MINUTE));
        await host.follow(OTHER_TOPIC);
        const asked = envoy.library.changes.splice(0);
        await envoy.library.save({
          answered: asked.map(({ id }) => id),
          refused: asked.map(({ topic }) => ({ topic, reason: "not_allowed" })),
        });
        await host.follow(TEAM);
        expect(followsIn(host.journal().rows)?.topics).not.toContain(OTHER_TOPIC);
        expect(await restarted("refused", host, "as a message", askedAt)).toEqual(FORMS);
      })
    );

    test(
      "leaves what the agent followed after it, where the same program went to another session and back",
      inRow(async () => {
        const { host, envoy } = await followingAtEnvoy("resumed", {});
        await settle();
        const left = host.journal();
        for (const journal of [new ConfirmedJournal([], "ses_other"), left.reopened()]) {
          const { library } = envoy;
          await host.switchTo(journal, "resume");
          await until(
            "the session's path to open",
            rowProbe(() => envoy.library !== library)
          );
        }
        await settle();
        const notice = removalNotice(Date.now() - MINUTE);
        expect(await envoy.library.give("m-1", notice)).toBe("handled");
        await settle();
        expect(keptIn(host)).toEqual(FORMS);
      })
    );

    test(
      "leaves what the agent followed after it, where Envoy had given no list before the restart",
      inRow(async () => {
        const { host } = await start("unlisted", new StandInEnvoy(), {});
        const askedAt = Date.now() - MINUTE;
        await host.follow(TOPIC);
        await settle();
        expect(await restarted("unlisted", host, "as a message", askedAt)).toEqual(FORMS);
      })
    );

    test(
      "ends what the agent followed while the clock ran ahead, where the person asks after the start",
      inRow(async () => {
        const now = Date.now();
        setSystemTime(new Date(now + 60 * MINUTE));
        const { host } = await followingAtEnvoy("clock-ahead", {});
        setSystemTime(new Date(now));
        const { dispatch } = requestingDispatch();
        const back = await start(
          "clock-ahead-restarted",
          new StandInEnvoy(),
          { dispatch },
          await killed(host)
        );
        expect(keptIn(back.host)).toEqual(FORMS);
        setSystemTime(new Date(now + 5 * MINUTE));
        expect(await back.envoy.library.give("m-1", removalNotice(Date.now()))).toBe("handled");
        await settle();
        expect(keptIn(back.host)).toEqual([]);
      })
    );

    test(
      "ends a topic that came with Envoy's list after it",
      inRow(async () => {
        const { host, envoy } = await start("brought", new StandInEnvoy(), {});
        await envoy.library.save({ list: { topics: FORMS, leavesOut: [], at: AT } });
        const askedAt = Date.now() - MINUTE;
        expect(await restarted("brought", host, "as a message", askedAt)).toEqual([]);
      })
    );
  });
});
