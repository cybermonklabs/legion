import { beforeEach, describe, expect, onTestFinished, setSystemTime, spyOn, test } from "bun:test";
import { join } from "node:path";
import type { UnsubscribeRequest } from "@legion/envoy-client/dispatch-http";
import { type FollowPayload, hostRecord } from "@legion/envoy-client/host/records";
import { savedFollows } from "@legion/envoy-client/host/saved-follows";
import { systemClock } from "@legion/envoy-client/native/clock";
import { projectRefusal } from "@legion/envoy-client/test/subscribe-answer";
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
import { start, useNativePath } from "../test/native-rows";
import { MINUTE, settlement, useRecordedRows } from "../test/recorded-rows";
import { StandInEnvoy } from "../test/stand-in-envoy";
import {
  followChangesIn,
  followsIn,
  lastAskIn,
  positionsIn,
  recordEntry,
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
const OWN_ROW = `/v1/interests/${RECORDED_SESSION}`;
const REGISTER = "/v1/interests/subscribe";
const RELEASE = "/v1/interests/unsubscribe";
const AT = { logId: "log-a", listSeq: 1n, write: "write-a" };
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

function useMovedClock(): void {
  beforeEach(() => {
    const clock = spyOn(systemClock, "now").mockImplementation(() => Date.now());
    onTestFinished(() => {
      clock.mockRestore();
      setSystemTime();
    });
  });
}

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

const topicsOf = (host: Host, session = RECORDED_SESSION): readonly string[] =>
  host.registrations.findLast((registration) => registration.session === session)?.topics ?? [];

const keptIn = (host: Host): readonly string[] =>
  FORMS.filter((topic) => followsIn(host.journal().rows)?.topics.includes(topic));

const isRemovalSaved = (host: Host): boolean =>
  removalsIn(host.journal().reopened().rows).length > 0;

async function following(label: string, options: RecordedHostOptions): Promise<Host> {
  const host = await bootRecordedHost(label, new ConfirmedJournal(), options);
  await host.follow(TOPIC);
  expect(FORMS.map(host.listed)).toEqual([true, true]);
  return host;
}

async function reported(host: Host, reports: readonly string[]): Promise<void> {
  await until(
    "the report",
    rowProbe(() => reports.length > 0)
  );
  await settle();
  expect(FORMS.map(host.listed)).toEqual([false, false]);
  expect(topicsOf(host)).not.toContain(TOPIC);
  expect(followsIn(host.journal().rows)?.topics).toEqual([RECORDED_AGENT]);
}

async function killed(host: Host): Promise<ConfirmedJournal> {
  const kept = host.journal().reopened();
  await host.kill();
  return kept;
}

async function cutOff(label: string, holds: (row: JournalRow) => boolean = () => false) {
  const { dispatch, reports } = requestingDispatch();
  let refuses = true;
  const options: RecordedHostOptions = {
    dispatch,
    meets: (path) =>
      refuses && path === RELEASE
        ? Promise.resolve(new Response("{}", { status: 500 }))
        : undefined,
  };
  const host = await following(label, options);
  host.journal().hold(holds);
  host.relay(1, removalNotice());
  await until(
    "the save of the removal",
    rowProbe(() => isRemovalSaved(host))
  );
  await settle();
  const restart = (kept: ConfirmedJournal): Promise<Host> => {
    refuses = false;
    const followedAtListener = [RECORDED_AGENT, ...FORMS];
    return bootRecordedHost(`${label}-next`, kept, { ...options, followedAtListener });
  };
  return { dispatch, host, reports, restart };
}

async function listMadeBeforeTheClaim(label: string) {
  const { dispatch } = requestingDispatch();
  let refusals = 0;
  const host = await following(label, {
    dispatch,
    meets: (path) => {
      if (path !== RELEASE) return undefined;
      refusals += 1;
      return Promise.resolve(new Response("{}", { status: 500 }));
    },
  });
  const journal = host.journal();
  const held = (what: string, isIt: (row: JournalRow) => boolean) =>
    until(
      what,
      rowProbe(() => journal.waiting().find(isIt))
    );
  const isClaim = (row: JournalRow) => removalsIn([row]).length > 0;
  journal.hold((row) => followChangesIn([row]).length > 0);
  host.relay(1, removalNotice());
  const claim = await held("the save of the claim", isClaim);
  const other = host.follow(TEAM);
  await until(
    "a registration with the other topic",
    rowProbe(() => topicsOf(host).includes(TEAM))
  );
  await settle();
  journal.release(claim);
  const list = await held("the save of the list", (row) => !isClaim(row));
  await until(
    "the unsubscribe at the listener",
    rowProbe(() => refusals > 0)
  );
  return { dispatch, host, journal, list, other };
}

async function whileTheStartReads(label: string, options: RecordedHostOptions = {}) {
  const requesting = requestingDispatch();
  const reading = gate();
  let isHeld = false;
  const host = await following(label, {
    ...options,
    dispatch: requesting.dispatch,
    meets: (path) => (isHeld && path === OWN_ROW ? reading.pass() : undefined),
  });
  const left = host.journal();
  await host.switchTo(new ConfirmedJournal([], "ses_other"), "new");
  const resume = async () => {
    isHeld = true;
    const resuming = host.switchTo(left.reopened(), "resume");
    await until("the start to read the listener's row", rowProbe(reading.isReached));
    return { resuming };
  };
  return { ...requesting, host, left, reading, resume };
}

describe("a person's unsubscribe", () => {
  test.each(["in Dispatch's list", "as a message"] as const)(
    "that comes %s before the start has the follows back ends the follow, also after a next start",
    async (how) =>
      await inRow(async () => {
        const label = `before-${how.length}`;
        const { host, dispatch, open, lists, reports, reading, resume } =
          await whileTheStartReads(label);
        if (how === "in Dispatch's list") open.push(requestNow());
        const asked = lists.length;
        const { resuming } = await resume();
        if (how === "as a message") host.relay(1, removalNotice());
        else {
          await until(
            "the question for open requests",
            rowProbe(() => lists.length > asked)
          );
        }
        await settle();
        reading.open();
        await resuming;
        await reported(host, reports);

        const next = await bootRecordedHost(`${label}-next`, await killed(host), { dispatch });
        expect(topicsOf(next)).toContain(RECORDED_AGENT);
        expect(topicsOf(next)).not.toContain(TOPIC);
      })()
  );

  test(
    "that waits for the follows holds up no other message",
    inRow(async () => {
      const { host, reading, resume } = await whileTheStartReads("beside");
      const { resuming } = await resume();
      const removal = host.relay(1, removalNotice());
      host.relay(2, sessionMail("beside"));
      const beside = () => host.shown("words beside").length;
      await until(
        "the message behind it",
        rowProbe(() => beside() > 0)
      );
      expect(beside()).toBe(1);
      expect(host.settled(removal)).toEqual([]);

      reading.open();
      await resuming;
      await settlement(host, removal);
      expect(host.settled(removal)).toEqual(["done"]);
      expect(topicsOf(host)).not.toContain(TOPIC);
    })
  );

  test(
    "is saved with its unfollow, so a kill before the listener's answer does not bring the topic back",
    inRow(async () => {
      const { dispatch, host, reports, restart } = await cutOff(
        "cut-off",
        (row) => followChangesIn([row]).length > 0 && removalsIn([row]).length === 0
      );
      const kept = await killed(host);
      expect(reports).toEqual([]);

      const next = await restart(kept);
      await reported(next, reports);
      expect(next.registrations.flatMap(({ topics }) => topics)).not.toContain(TOPIC);

      const third = await bootRecordedHost("cut-off-third", await killed(next), { dispatch });
      expect(topicsOf(third)).toContain(RECORDED_AGENT);
      expect(topicsOf(third)).not.toContain(TOPIC);
    })
  );

  test(
    "ends a follow in the other spelling of its topic, also after a kill",
    inRow(async () => {
      const { dispatch, reports } = requestingDispatch();
      const host = await bootRecordedHost("spelling", new ConfirmedJournal(), { dispatch });
      await host.follow(OTHER_TOPIC);
      expect(topicsOf(host)).toContain(OTHER_TOPIC);
      host.relay(1, removalNotice());
      await until(
        "the report",
        rowProbe(() => reports.length > 0)
      );
      await settle();
      expect(host.listed(OTHER_TOPIC)).toBe(false);

      const kept = await killed(host);
      expect(followsIn(kept.rows)?.topics).toEqual([RECORDED_AGENT]);
      const next = await bootRecordedHost("spelling-next", kept, { dispatch });
      expect(topicsOf(next)).toContain(RECORDED_AGENT);
      expect(topicsOf(next)).not.toContain(OTHER_TOPIC);
    })
  );

  test(
    "of the wide form in one spelling leaves a topic that the agent asked for in the other, also after a kill",
    inRow(async () => {
      const { dispatch, reports } = requestingDispatch();
      const host = await bootRecordedHost("asked-other", new ConfirmedJournal(), { dispatch });
      await host.follow([OTHER_ISSUE, OTHER_TOPIC]);
      host.relay(1, removalNotice());
      await until(
        "the report",
        rowProbe(() => reports.length > 0)
      );
      await settle();
      expect(host.releases).toEqual([TOPIC, OTHER_TOPIC]);
      expect(host.leftAtListener).toEqual([[RECORDED_AGENT, OTHER_ISSUE]]);

      const followedAtListener = host.listedTopics();
      const kept = await killed(host);
      const next = await bootRecordedHost("asked-other-next", kept, {
        dispatch,
        followedAtListener,
      });
      await settle();
      expect(next.releases).toEqual([]);
      expect(next.listedTopics()).toEqual([RECORDED_AGENT, OTHER_ISSUE]);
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
      const before = host.registrations.length;
      const named = host.follow(ISSUE);
      await until(
        "the registration that follows the name",
        rowProbe(() => host.registrations.length > before)
      );
      await settle();
      host.relay(1, removalNotice());
      await settle();
      journal.release();
      await Promise.all([other, named]);
      await until(
        "the report",
        rowProbe(() => reports.length > 0)
      );
      expect(FORMS.map(host.listed)).toEqual([true, false]);
      expect(followsIn(journal.rows)?.topics).toEqual([RECORDED_AGENT, ISSUE, TEAM]);
    })
  );

  test.each(["before it", "while it is saved", "and gets while it is saved"] as const)(
    "of the wide form leaves a topic that the agent asks for again %s",
    async (when) =>
      await inRow(async () => {
        const { dispatch, reports } = requestingDispatch();
        const registering = gate();
        let isHeld = false;
        const host = await following(`asked-again-${when.length}`, {
          dispatch,
          meets: (path) => (isHeld && path === REGISTER ? registering.pass() : undefined),
        });
        await host.unfollow(ISSUE);
        const journal = host.journal();
        const askAgain = async () => {
          isHeld = true;
          const asked = host.follow(ISSUE);
          await until("the registration to be on its way", rowProbe(registering.isReached));
          return { asked };
        };

        const isRemoval = (row: JournalRow) => removalsIn([row]).length > 0;
        if (when !== "before it") journal.hold(isRemoval);
        const before = when === "before it" ? await askAgain() : undefined;
        host.relay(1, removalNotice());
        await until(
          "the save of the removal",
          rowProbe(() => isRemovalSaved(host) || journal.waiting().some(isRemoval))
        );
        const registered = host.registrations.length;
        const { asked } = before ?? (await askAgain());
        if (when === "and gets while it is saved") {
          registering.open();
          await until(
            "the registration",
            rowProbe(() => host.registrations.length > registered)
          );
          await settle();
        }
        journal.release();
        await until(
          "the removal in the records",
          rowProbe(() => isRemovalSaved(host))
        );
        await settle();
        registering.open();
        expect((await asked).details.added).toEqual([ISSUE]);
        await until(
          "the report",
          rowProbe(() => reports.length > 0)
        );
        await settle();
        expect(host.releases).toEqual([ISSUE, TOPIC, OTHER_TOPIC]);
        expect(FORMS.map(host.listed)).toEqual([true, false]);
        expect(followsIn(journal.rows)).toMatchObject({
          topics: [RECORDED_AGENT, ISSUE],
          asked: [ISSUE],
        });
      })()
  );

  test(
    "that the listener refuses is told once, also where a kill came before that was saved",
    inRow(async () => {
      const { dispatch } = requestingDispatch();
      const options: RecordedHostOptions = {
        dispatch,
        meets: (path) =>
          path === RELEASE
            ? Promise.resolve(Response.json({ error: "the topic is locked" }, { status: 400 }))
            : undefined,
      };
      const isRefused = (row: JournalRow) =>
        removalsIn([row]).some(({ state }) => state === "refused");
      const first = await following("refused", options);
      const journal = first.journal();
      journal.hold(isRefused);
      first.relay(1, removalNotice());
      await until(
        "the save of the refusal",
        rowProbe(() => journal.waiting().some(isRefused))
      );
      await settle();
      expect(first.shown("refused it")).toHaveLength(1);

      const next = await bootRecordedHost("refused-next", await killed(first), options);
      await until(
        "the refusal to be saved",
        rowProbe(() => next.journal().reopened().rows.some(isRefused))
      );
      await settle();
      expect(next.shown("refused it")).toEqual([]);
    })
  );

  test(
    "that a kill cut off leaves a follow made since, in the session and at the listener",
    inRow(async () => {
      const { host, reports, restart } = await cutOff("again");
      await host.follow(TOPIC);
      const next = await restart(await killed(host));
      await until(
        "the report",
        rowProbe(() => reports.length > 0)
      );
      await settle();
      expect(next.releases).toEqual([]);
      expect(topicsOf(next)).toContain(TOPIC);
      expect(FORMS.map(next.listed)).toEqual([true, true]);
    })
  );

  test(
    "is not undone by a list of follows that waited behind its save, also after a kill",
    inRow(async () => {
      const { dispatch, host, journal, list, other } = await listMadeBeforeTheClaim("waiting-list");
      journal.release(list);
      await until(
        "the list to be saved",
        rowProbe(() => followsIn(journal.reopened().rows)?.topics.includes(TEAM))
      );
      await other;
      const kept = await killed(host);
      expect(followsIn(kept.rows)?.topics).toEqual([RECORDED_AGENT, TEAM]);

      const next = await bootRecordedHost("waiting-list-next", kept, {
        dispatch,
        followedAtListener: [RECORDED_AGENT, ...FORMS, TEAM],
      });
      expect(topicsOf(next)).toContain(TEAM);
      expect(next.registrations.flatMap(({ topics }) => topics)).not.toContain(TOPIC);
    })
  );

  test(
    "leaves a follow made again while such a list is in its save, also after a kill",
    inRow(async () => {
      const { dispatch, host, journal, other } = await listMadeBeforeTheClaim("followed-again");
      const before = host.registrations.length;
      const again = host.follow(TOPIC);
      await until(
        "the registration of the follow",
        rowProbe(() => host.registrations.length > before)
      );
      await settle();
      journal.release();
      await Promise.all([other, again]);
      await settle();
      const kept = await killed(host);
      expect(followsIn(kept.rows)?.topics).toEqual(expect.arrayContaining([TEAM, ...FORMS]));

      const next = await bootRecordedHost("followed-again-next", kept, {
        dispatch,
        followedAtListener: [RECORDED_AGENT, ...FORMS, TEAM],
      });
      expect(topicsOf(next)).toEqual(expect.arrayContaining([TEAM, ...FORMS]));
    })
  );

  test(
    "is out of the follows that a fork and an older plugin read in the journal",
    inRow(async () => {
      const { dispatch, reports } = requestingDispatch();
      const parent = await following("parent", { dispatch });
      await parent.follow(TEAM);
      parent.relay(1, removalNotice());
      await until(
        "the report",
        rowProbe(() => reports.length > 0)
      );
      await settle();
      const kept = await killed(parent);

      const binding = { sessionId: RECORDED_SESSION, journalId: RECORDED_SESSION };
      const records = followChangesIn(kept.rows).map((change) => ({
        raw: "",
        record: hostRecord(binding, "follow-change", change as FollowPayload, 0),
      }));
      expect(savedFollows({ records }).state?.topics).toEqual([RECORDED_AGENT, TEAM]);

      const copied: JournalRow[] = JSON.parse(
        JSON.stringify(kept.rows).replaceAll(RECORDED_SESSION, "ses_parent")
      );
      const fork = await bootRecordedHost("fork", new ConfirmedJournal(copied));
      expect(topicsOf(fork)).toContain(TEAM);
      expect(topicsOf(fork)).not.toContain(TOPIC);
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
      expect(topicsOf(host, "ses_other")).toEqual(expect.arrayContaining([TEAM, ...FORMS]));
      expect(host.releases).toEqual([]);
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

      host.relay(1, removalNotice());
      await reported(host, reports);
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
      host.relay(1, removalNotice());
      await until(
        "the report",
        rowProbe(() => reports.length > 0)
      );
      await settle();
      expect(FORMS.map(host.listed)).toEqual([true, false]);
      expect(new Set(host.releases)).toEqual(new Set([TOPIC, OTHER_TOPIC]));
      expect(child.shown(`ended your subscription to ${TOPIC}.`)).toHaveLength(1);
      expect((await child.use("envoy_unsubscribe", { topics: [ISSUE] })).details).toEqual({
        removed: [ISSUE],
        kept: [],
      });
    })
  );

  test(
    "of the wide form takes a topic along whose own request by a task subagent fails after it",
    inRow(async () => {
      const sessionDirectory = workDirectory();
      await Bun.write(join(sessionDirectory, `${RECORDED_SESSION}.jsonl`), "");
      const { dispatch, reports } = requestingDispatch();
      const registering = gate();
      let isHeld = false;
      const host = await bootRecordedHost("child-fails", new ConfirmedJournal(), {
        dispatch,
        sessionDirectory,
        meets: (path) =>
          isHeld && path === REGISTER
            ? registering.pass().then(() => Response.json({ error: "no" }, { status: 400 }))
            : undefined,
      });
      const child = await bootSubagent("child-fails", sessionDirectory);
      await child.use("envoy_subscribe", { topics: [TOPIC] });
      isHeld = true;
      const asked = child.use("envoy_subscribe", { topics: [ISSUE] });
      await until("the registration to be on its way", rowProbe(registering.isReached));
      isHeld = false;
      host.relay(1, removalNotice());
      await until(
        "the notice to the subagent",
        rowProbe(() => child.shown(`ended your subscription to ${TOPIC}.`).length > 0)
      );
      registering.open();
      expect((await asked).isError).toBe(true);
      await until(
        "the report",
        rowProbe(() => reports.length > 0)
      );
      await settle();
      expect((await child.use("envoy_unsubscribe", {})).details).toEqual({ removed: [], kept: [] });
      expect(FORMS.map(host.listed)).toEqual([false, false]);
    })
  );

  test(
    "reaches the listener after a registration that still names the topic",
    inRow(async () => {
      const { dispatch, reports } = requestingDispatch();
      const registering = gate();
      let isHeld = false;
      const host = await following("on-its-way", {
        dispatch,
        meets: (path) => (isHeld && path === REGISTER ? registering.pass() : undefined),
      });
      isHeld = true;
      const other = host.follow(TEAM);
      await until("the registration to be on its way", rowProbe(registering.isReached));
      host.relay(1, removalNotice());
      await until(
        "the save of the removal",
        rowProbe(() => isRemovalSaved(host))
      );
      await settle();
      expect(host.releases).toEqual([]);

      registering.open();
      await other;
      await until(
        "the report",
        rowProbe(() => reports.length > 0)
      );
      await settle();
      expect([...FORMS, TEAM].map(host.listed)).toEqual([false, false, true]);
    })
  );

  test(
    "that is on its way to the listener ends no follow made since",
    inRow(async () => {
      const { dispatch, reports } = requestingDispatch();
      const releasing = gate();
      const host = await following("followed-since", {
        dispatch,
        meets: (path) => (path === RELEASE ? releasing.pass() : undefined),
      });
      host.relay(1, removalNotice());
      await until("the unfollow to be on its way", rowProbe(releasing.isReached));
      const again = host.follow(TOPIC);
      await settle();
      releasing.open();
      await again;
      await until(
        "the report",
        rowProbe(() => reports.length > 0)
      );
      await settle();
      expect(FORMS.map(host.listed)).toEqual([true, true]);
    })
  );

  test(
    "that is still open is asked for after a gap that names no lost message",
    inRow(async () => {
      const { dispatch, lists } = requestingDispatch();
      const host = await bootRecordedHost("gap", new ConfirmedJournal(), { dispatch });
      const asked = (times: number) =>
        until(
          `the host to ask for the open requests, time ${times}`,
          rowProbe(() => lists.length >= times)
        );
      await settlement(host, host.relay(1, sessionMail("before the gap")));
      await asked(1);
      await settle();
      expect(lists).toEqual([RECORDED_SESSION]);

      const after = host.relay(1, sessionMail("after the gap"), { stream: "stream-made-again" });
      await settlement(host, after);
      await asked(2);
      await settle();
      expect(lists).toEqual([RECORDED_SESSION, RECORDED_SESSION]);
    })
  );

  test(
    "without a time that can be read ends the follow of the session and of its task subagent",
    inRow(async () => {
      const sessionDirectory = workDirectory();
      await Bun.write(join(sessionDirectory, `${RECORDED_SESSION}.jsonl`), "");
      const { dispatch, open, reports } = requestingDispatch();
      const host = await following("no-time", { dispatch, sessionDirectory });
      const child = await bootSubagent("no-time", sessionDirectory);
      await child.use("envoy_subscribe", { topics: [TOPIC] });
      await settlement(host, host.relay(1, sessionMail("before the gap")));

      open.push({ ...requestNow(), requested_at: "no time" });
      host.relay(1, sessionMail("after the gap"), { stream: "stream-made-again" });
      await reported(host, reports);
      expect(child.shown(`ended your subscription to ${TOPIC}.`)).toHaveLength(1);
    })
  );
});

test(
  "a resume that is left while it reads the listener's row takes no topic out of it",
  inRow(async () => {
    const { host, reading, resume } = await whileTheStartReads("left-while-reading", {
      followedAtListener: [TEAM],
    });
    const { resuming } = await resume();
    const leaving = host.switchTo(new ConfirmedJournal([], "ses_third"), "new");
    reading.open();
    await Promise.all([resuming, leaving]);
    await settle();
    expect(host.releases).toEqual([]);
  })
);

test(
  "a person's unsubscribe that the session gets after a restart on the relay leaves what the agent followed after it",
  inRow(async () => {
    const { dispatch } = requestingDispatch();
    const host = await bootRecordedHost("followed-later", new ConfirmedJournal(), { dispatch });
    const askedAt = Date.now() - MINUTE;
    await host.follow(TOPIC);
    const options = { dispatch, followedAtListener: [RECORDED_AGENT, ...FORMS] };
    const back = await bootRecordedHost("followed-later-back", await killed(host), options);
    await settlement(back, back.relay(1, removalNotice(askedAt)));
    await settle();
    expect(followsIn(back.journal().rows)?.topics).toEqual([RECORDED_AGENT, ...FORMS]);
  })
);

test(
  "a person's unsubscribe from before the follow leaves the topic after a restart on the relay with a clock that is behind",
  inRow(async () => {
    const { dispatch } = requestingDispatch();
    const host = await bootRecordedHost("clock-behind", new ConfirmedJournal(), { dispatch });
    const followedAt = Date.now();
    await host.follow(TEAM);
    await host.follow(TOPIC);
    await settle();
    const options = { dispatch, followedAtListener: [RECORDED_AGENT, TEAM, ...FORMS] };
    const kept = await killed(host);
    setSystemTime(new Date(followedAt - 30 * MINUTE));
    try {
      const back = await bootRecordedHost("clock-behind-back", kept, options);
      await settlement(back, back.relay(1, removalNotice(followedAt - 10 * MINUTE)));
      await settle();
      expect(followsIn(back.journal().rows)?.topics).toEqual([RECORDED_AGENT, TEAM, ...FORMS]);
    } finally {
      setSystemTime();
    }
  })
);

test(
  "a follow whose save waits for an earlier one is saved with the time of its ask",
  inRow(async () => {
    const { dispatch } = requestingDispatch();
    const host = await bootRecordedHost("saved-late", new ConfirmedJournal(), { dispatch });
    await host.follow(TEAM);
    await settle();
    const journal = host.journal();
    journal.hold((row) => positionsIn([row]).length > 0);
    const askedAt = Date.now() - MINUTE;
    setSystemTime(new Date(askedAt));
    try {
      const asking = host.follow(TOPIC);
      await until(
        "the save of the relay's position before that of the follow",
        rowProbe(() => journal.waiting().length > 0)
      );
      await settle();
      setSystemTime();
      journal.release();
      await asking;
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

test(
  "a person's unsubscribe on the relay from between the agent's follow and a later one of its task subagent ends the agent's alone",
  inRow(async () => {
    const sessionDirectory = workDirectory();
    await Bun.write(join(sessionDirectory, `${RECORDED_SESSION}.jsonl`), "");
    const { dispatch } = requestingDispatch();
    const label = "child-later-relay";
    const askedAt = Date.now() - 2 * MINUTE;
    setSystemTime(new Date(askedAt - MINUTE));
    const host = await following(label, { dispatch, sessionDirectory });
    setSystemTime();
    const child = await bootSubagent(label, sessionDirectory);
    await child.use("envoy_subscribe", { topics: [TOPIC] });
    await settlement(host, host.relay(1, removalNotice(askedAt)));
    await settle();
    expect({
      followed: followsIn(host.journal().rows)?.topics,
      listed: FORMS.map(host.listed),
      told: child.shown("ended your subscription"),
    }).toEqual({ followed: [RECORDED_AGENT], listed: [true, true], told: [] });
  })
);

describe("a task subagent's topic", () => {
  const subagentOf = async (label: string, options: RecordedHostOptions = {}) => {
    const sessionDirectory = workDirectory();
    await Bun.write(join(sessionDirectory, `${RECORDED_SESSION}.jsonl`), "");
    const host = await bootRecordedHost(label, new ConfirmedJournal(), {
      sessionDirectory,
      ...options,
    });
    return { host, child: await bootSubagent(label, sessionDirectory) };
  };
  const owed = (host: Host) => followsIn(host.journal().reopened().rows)?.unfollowed;

  test(
    "is saved as one to take out while it is followed, and no longer once the subagent leaves it, beside an unfollow the session still owes",
    inRow(async () => {
      let refuses = false;
      const { host, child } = await subagentOf("beside-owed", {
        meets: (path) =>
          refuses && path === RELEASE
            ? Promise.resolve(new Response("{}", { status: 500 }))
            : undefined,
      });
      await host.follow(TEAM);
      refuses = true;
      await host.unfollow(TEAM);
      refuses = false;
      await child.use("envoy_subscribe", { topics: [TOPIC] });
      expect(owed(host)?.toSorted()).toEqual([...FORMS, TEAM]);

      await child.use("envoy_unsubscribe", { topics: [TOPIC] });
      expect(owed(host)).toEqual([TEAM]);
    })
  );

  test(
    "is not saved as one to take out once Envoy refused it for the session's projects",
    inRow(async () => {
      const refused = [TOPIC, ISSUE];
      const { host, child } = await subagentOf("refused-topic", {
        meets: (path, { topics = [] }) =>
          path === REGISTER && topics.some((topic) => refused.includes(topic))
            ? Promise.resolve(Response.json(projectRefusal(refused), { status: 403 }))
            : undefined,
      });
      await child.use("envoy_subscribe", { topics: [TOPIC] });
      expect(FORMS.map(host.listed)).toEqual([false, false]);
      await settle();
      expect(owed(host)).toBeUndefined();
    })
  );
});

describe("a person's unsubscribe on the native path", () => {
  useNativePath();

  const asksOf = ({ library }: StandInEnvoy) =>
    library.changes.map(({ kind, topic }) => `${kind} ${topic}`).sort();
  const UNFOLLOWS = FORMS.map((topic) => `unfollow ${topic}`);
  const isVisible = ({ display }: JournalRow): boolean => display === true;

  const followingOnNative = async (label: string, options: RecordedHostOptions) => {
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
      const { host, envoy } = await followingOnNative("unsubscribe", { dispatch });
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
      expect([reports, host.releases, host.registrations]).toEqual([[EVENT], [], []]);
    })
  );

  test(
    "that Dispatch lists at a start is carried out there",
    inRow(async () => {
      const { dispatch, open } = requestingDispatch();
      const { host } = await followingOnNative("unsubscribe-away", { dispatch });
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

  describe("for a topic that the agent did not name", () => {
    const lists = async (
      { library }: StandInEnvoy,
      topics: readonly string[],
      listSeq = AT.listSeq
    ) => {
      const answered = library.changes.splice(0).map(({ id }) => id);
      await library.save({ answered, list: { topics, leavesOut: [], at: { ...AT, listSeq } } });
      await settle();
    };
    const subagentFollows = async (label: string, before?: (host: Host) => Promise<unknown>) => {
      const sessionDirectory = workDirectory();
      await Bun.write(join(sessionDirectory, `${RECORDED_SESSION}.jsonl`), "");
      const { host, envoy } = await start(label, new StandInEnvoy(), { sessionDirectory });
      await before?.(host);
      const child = await bootSubagent(label, sessionDirectory);
      await child.use("envoy_subscribe", { topics: [TOPIC] });
      return { host, envoy, child };
    };

    test.each([
      { asked: "before", offset: -MINUTE, kept: FORMS, told: 0 },
      { asked: "after", offset: MINUTE, kept: [], told: 1 },
    ])("is judged by the ask of the task subagent that follows it, from $asked that ask", (row) =>
      inRow(async () => {
        const { host, envoy, child } = await subagentFollows(`child-${row.asked}`);
        await lists(envoy, FORMS);
        const notice = removalNotice(Date.now() + row.offset);
        expect(await envoy.library.give("m-1", notice)).toBe("handled");
        await settle();
        expect({
          kept: keptIn(host),
          asks: asksOf(envoy),
          told: child.shown(`ended your subscription to ${TOPIC}.`).length,
        }).toEqual({ kept: row.kept, asks: row.told === 0 ? [] : UNFOLLOWS, told: row.told });
      })()
    );

    test(
      "counts the ask of a task subagent, and not the news in which Envoy answers it",
      inRow(async () => {
        const { host, envoy } = await subagentFollows("child-news");
        const askedAt = Date.now() + MINUTE;
        setSystemTime(new Date(Date.now() + 2 * MINUTE));
        try {
          await lists(envoy, FORMS);
          expect(await envoy.library.give("m-1", removalNotice(askedAt))).toBe("handled");
          await settle();
          expect(keptIn(host)).toEqual([]);
        } finally {
          setSystemTime();
        }
      })
    );

    test(
      "leaves the topic to the agent too where its task subagent followed it after the request",
      inRow(async () => {
        const askedAt = Date.now() - 2 * MINUTE;
        const { host, envoy, child } = await subagentFollows("child-later", async (host) => {
          setSystemTime(new Date(askedAt - MINUTE));
          try {
            await host.follow(TOPIC);
          } finally {
            setSystemTime();
          }
        });
        await lists(envoy, FORMS);
        expect(await envoy.library.give("m-1", removalNotice(askedAt))).toBe("handled");
        await settle();
        expect([keptIn(host), asksOf(envoy), child.shown("ended your subscription")]).toEqual([
          FORMS,
          [],
          [],
        ]);
      })
    );

    test(
      "leaves the topic to an ask of the agent that waits meanwhile, where its task subagent followed it after the request",
      inRow(async () => {
        const now = Date.now();
        setSystemTime(new Date(now + 2 * MINUTE));
        try {
          const { host, envoy } = await subagentFollows("child-and-waiting");
          await lists(envoy, FORMS);
          setSystemTime(new Date(now));
          const journal = host.journal();
          journal.hold(() => true);
          const first = host.follow(TOPIC);
          await until(
            "the save of the agent's first follow",
            rowProbe(() => journal.waiting().length > 0)
          );
          const waiting = host.follow(TOPIC);
          await settle();
          setSystemTime(new Date(now + 3 * MINUTE));
          const given = envoy.library.give("m-1", removalNotice(now + MINUTE));
          await settle();
          for (const row of journal.waiting()) journal.release(row);
          await settle();
          journal.release();
          const told = JSON.stringify(await Promise.all([first, waiting]));
          expect(await given).toBe("handled");
          await settle();
          expect(told).not.toContain("not followed");
          expect([keptIn(host), asksOf(envoy)]).toEqual([FORMS, []]);
        } finally {
          setSystemTime();
        }
      })
    );

    test.each([
      { asked: "before", offset: -MINUTE, kept: FORMS },
      { asked: "after", offset: MINUTE, kept: [] },
    ])("is judged by the claim of the role that brought it, from $asked that claim", (row) =>
      inRow(async () => {
        process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ deployer: [TOPIC] });
        const { host, envoy } = await start(`role-${row.asked}`);
        await host.takeRole("deployer");
        await until(
          "the role's topic to be asked for",
          rowProbe(() => envoy.library.changes.length > 0)
        );
        await lists(envoy, FORMS);
        const { rows } = host.journal();
        expect(FORMS.map((topic) => lastAskIn(rows, topic) !== undefined)).toEqual([true, true]);
        expect(followsIn(rows)?.asked).toBeUndefined();
        const notice = removalNotice(Date.now() + row.offset);
        expect(await envoy.library.give("m-1", notice)).toBe("handled");
        await settle();
        expect(keptIn(host)).toEqual(row.kept);
      })()
    );

    test.each([
      { what: "leaves", unfollows: false, kept: FORMS },
      { what: "ends, where the agent unsubscribed meanwhile,", unfollows: true, kept: [] },
    ])("$what one that Envoy's list had lacked since the agent's ask", (row) =>
      inRow(async () => {
        const askedAt = Date.now() - MINUTE;
        const { host, envoy } = await start(`lacked-${row.unfollows}`);
        await host.follow(TOPIC);
        await lists(envoy, FORMS, 1n);
        await lists(envoy, [], 2n);
        await host.follow(TEAM);
        expect(keptIn(host)).toEqual([]);
        if (row.unfollows) await host.unfollow(TOPIC);
        await lists(envoy, [...FORMS, TEAM], 3n);
        expect(keptIn(host)).toEqual(FORMS);
        expect(await envoy.library.give("m-1", removalNotice(askedAt))).toBe("handled");
        await settle();
        expect(keptIn(host)).toEqual(row.kept);
      })()
    );

    test(
      "ends one that only Envoy's list brought, also where the session read that list after the request",
      inRow(async () => {
        const { host, envoy } = await start("only-listed");
        const askedAt = Date.now() - MINUTE;
        await lists(envoy, FORMS);
        await host.follow(TEAM);
        const { rows } = host.journal();
        expect(keptIn(host)).toEqual(FORMS);
        expect(FORMS.map((topic) => lastAskIn(rows, topic))).toEqual([undefined, undefined]);
        expect(await envoy.library.give("m-1", removalNotice(askedAt))).toBe("handled");
        await settle();
        expect(keptIn(host)).toEqual([]);
      })
    );
  });

  test(
    "that Envoy has not answered as the session moves to the relay ends at the listener",
    inRow(async () => {
      const { dispatch, reports } = requestingDispatch();
      const followedAtListener = [RECORDED_AGENT, ...FORMS];
      const { host, envoy } = await followingOnNative("unsubscribe-moved", {
        dispatch,
        followedAtListener,
      });
      expect(await envoy.library.give("m-1", removalNotice())).toBe("handled");
      await envoy.moveToRelay();
      await reporting(reports);
      expect(reports).toEqual([EVENT]);
      expect(FORMS.map(host.listed)).toEqual([false, false]);
    })
  );

  describe("that the session gets after a restart", () => {
    const ROUTES = ["as a message", "in Dispatch's list"] as const;
    useMovedClock();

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
          const { host } = await followingOnNative("followed-after", {});
          expect(await restarted("followed-after", host, route, askedAt)).toEqual(FORMS);
        })()
    );

    test.each(ROUTES)(
      "ends what the agent had followed before it, %s",
      async (route) =>
        await inRow(async () => {
          const { host } = await followingOnNative("followed-before", {});
          const askedAt = Date.now() + MINUTE;
          expect(await restarted("followed-before", host, route, askedAt)).toEqual([]);
        })()
    );

    const followedTwice = async (label: string) => {
      const { host } = await followingOnNative(label, {});
      const between = Date.now() + MINUTE;
      setSystemTime(new Date(Date.now() + 2 * MINUTE));
      await host.follow(TOPIC);
      await settle();
      return { host, between, after: Date.now() + MINUTE };
    };

    test.each(ROUTES)(
      "leaves what the agent followed once more after it, %s",
      async (route) =>
        await inRow(async () => {
          const { host, between } = await followedTwice("twice-after");
          expect(await restarted("twice-after", host, route, between)).toEqual(FORMS);
        })()
    );

    test.each(ROUTES)(
      "ends what the agent had followed twice before it, %s",
      async (route) =>
        await inRow(async () => {
          const { host, after } = await followedTwice("twice-before");
          expect(await restarted("twice-before", host, route, after)).toEqual([]);
        })()
    );

    test.each(["takes no such line yet", "refuses such a line"])(
      "leaves the answer to a repeated follow as it is, where the journal %s",
      async (how) =>
        await inRow(async () => {
          const { host } = await followedTwice("twice-unsaved");
          const usual = await host.follow(TOPIC);
          await settle();
          const journal = host.journal();
          const isRepeat = (row: unknown) => JSON.stringify(row).includes('"added":{"asked"');
          if (how === "refuses such a line") journal.fail(new Error("the disk is full"), isRepeat);
          else journal.hold(isRepeat);
          expect(await host.follow(TOPIC)).toEqual(usual);
          journal.fail(undefined);
          journal.release();
        })()
    );

    test(
      "finds no time of a repeated follow that the agent left while its line was saved",
      inRow(async () => {
        const { host } = await followedTwice("twice-left");
        const journal = host.journal();
        journal.hold((row) => JSON.stringify(row).includes('"added":{"asked"'));
        await host.follow(TOPIC);
        const leaving = host.unfollow(TOPIC);
        await settle();
        journal.release();
        await leaving;
        await settle();
        const binding = { sessionId: RECORDED_SESSION, journalId: RECORDED_SESSION };
        const records = followChangesIn(journal.rows).map((change, at) => ({
          raw: "",
          record: hostRecord(binding, "follow-change", change as FollowPayload, at + 1),
        }));
        const { asked, lastAskAt } = savedFollows({ records });
        expect([asked, lastAskAt.get(TOPIC)]).toEqual([[], undefined]);
      })
    );

    test(
      "leaves a topic whose other spelling the agent followed after it, though Envoy refused that one",
      inRow(async () => {
        const { host, envoy } = await followingOnNative("refused", {});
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
        const { host, envoy } = await followingOnNative("resumed", {});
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
      "leaves what the agent followed after it, where Envoy had given no list and the restart is on the relay",
      inRow(async () => {
        const earlier = new ConfirmedJournal();
        earlier.append("message", { message: { role: "user", content: "earlier words" } });
        const unlisted = earlier.reopened("all");
        const { host, envoy } = await start("unlisted-relay", new StandInEnvoy(), {}, unlisted);
        expect(await envoy.library.options.host.wholeList()).toBe("not-known");
        const askedAt = Date.now() - MINUTE;
        await host.follow(TOPIC);
        await settle();
        const { dispatch } = requestingDispatch();
        const { host: back } = await start(
          "unlisted-relay-back",
          new StandInEnvoy("legacy"),
          { dispatch },
          await killed(host)
        );
        await until(
          "the registration at the listener",
          rowProbe(() => topicsOf(back).includes(TOPIC))
        );
        await settlement(back, back.relay(1, removalNotice(askedAt)));
        await settle();
        expect(keptIn(back)).toEqual(FORMS);
      })
    );

    test.each([
      { request: "that is older than that follow", followed: TOPIC, forms: FORMS, offset: -MINUTE },
      { request: "for another topic", followed: TEAM, forms: [TEAM], offset: MINUTE },
    ])(
      "$request and comes before Envoy's first list leaves a follow waiting for that list",
      (row) =>
        inRow(async () => {
          const label = `before-list-${row.forms.length}`;
          const earlier = new ConfirmedJournal();
          earlier.append("message", { message: { role: "user", content: "earlier words" } });
          const { host, envoy } = await start(
            label,
            new StandInEnvoy(),
            {},
            earlier.reopened("all")
          );
          await host.follow(row.followed);
          const notice = removalNotice(Date.now() + row.offset);
          expect(await envoy.library.give("m-1", notice)).toBe("handled");
          await settle();
          const again = await start(`${label}-back`, new StandInEnvoy(), {}, await killed(host));
          const { start: given, host: asks } = again.envoy.library.options;
          expect(await asks.wholeList()).toBe("not-known");
          expect(
            given.changes.filter(({ kind }) => kind === "follow").map(({ topic }) => topic)
          ).toEqual([...row.forms]);
        })()
    );

    test(
      "ends what the agent followed while the clock ran ahead, where the person asks after the start",
      inRow(async () => {
        const now = Date.now();
        setSystemTime(new Date(now + 60 * MINUTE));
        const { host } = await followingOnNative("clock-ahead", {});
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
      "ends a topic that a role names too after a move to the relay, where the clock went back before that move",
      inRow(async () => {
        process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ deployer: [TOPIC] });
        const now = Date.now();
        setSystemTime(new Date(now + 60 * MINUTE));
        const { host, envoy } = await start("role-clock-ahead");
        await host.takeRole("deployer");
        await host.follow(TOPIC);
        await settle();
        setSystemTime(new Date(now));
        await envoy.moveToRelay();
        await until(
          "the registration at the listener",
          rowProbe(() => topicsOf(host).includes(TOPIC))
        );
        setSystemTime(new Date(now + 5 * MINUTE));
        await settlement(host, host.relay(1, removalNotice(now + 4 * MINUTE)));
        await settle();
        expect(keptIn(host)).toEqual([]);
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

describe.each(["native", "relay"] as const)(
  "a person's unsubscribe from the agent's topic that a role names too, on the %s path",
  (path) => {
    if (path === "native") useNativePath();
    useMovedClock();

    const LOST = { kind: "lost", holder: "ses_other" } as const;
    const LOST_AT_START = "a start finds the role with another session";
    const ENDS = [
      "the agent takes another role",
      "another session takes the role",
      LOST_AT_START,
    ] as const;
    const SPELLINGS = [
      { spelling: "the same", ofRole: TOPIC },
      { spelling: "the other", ofRole: OTHER_TOPIC },
    ] as const;

    type Options = RecordedHostOptions & { roleHolder?: string };
    interface Session {
      readonly host: Host;
      readonly envoy?: StandInEnvoy;
      readonly options: Options;
    }

    const begin = async (
      label: string,
      options: Options = {},
      journal = new ConfirmedJournal()
    ): Promise<Session> => {
      if (path === "relay")
        return { host: await bootRecordedHost(`role-${label}`, journal, options), options };
      const library = new StandInEnvoy();
      if (options.roleHolder !== undefined) library.roleAnswer = LOST;
      return { ...(await start(`role-${label}`, library, options, journal)), options };
    };
    const startAgain = async (
      label: string,
      { host }: Session,
      options: Options,
      changed: (journal: ConfirmedJournal) => ConfirmedJournal = (journal) => journal
    ): Promise<Session> => {
      const kept = changed(host.journal().reopened("all"));
      await host.kill();
      return await begin(`${label}-again`, options, kept);
    };
    const endRole = async (
      end: (typeof ENDS)[number],
      label: string,
      session: Session
    ): Promise<Session> => {
      const { host, envoy, options } = session;
      if (end === LOST_AT_START)
        return await startAgain(label, session, { ...options, roleHolder: LOST.holder });
      if (end === "the agent takes another role") await host.takeRole("another");
      else {
        options.roleHolder = LOST.holder;
        envoy?.library.answerClaim(LOST);
        await settle();
        await host.beat();
      }
      await settle();
      return session;
    };
    const claimed = async (label: string, ofRole: string, options: Options = {}) => {
      process.env.ENVOY_ROLE_TOPICS = JSON.stringify({ deployer: [ofRole, TEAM] });
      const session = await begin(label, options);
      await session.host.takeRole("deployer");
      await settle();
      return session;
    };
    const followsNow = async ({ host }: Session): Promise<unknown> =>
      (await host.callTool("envoy_whoami", {})).details;
    const keptAfter = async (
      { host, envoy }: Session,
      askedAt: number
    ): Promise<readonly string[]> => {
      const notice = removalNotice(askedAt);
      if (envoy === undefined) await settlement(host, host.relay(1, notice));
      else expect(await envoy.library.give("m-1", notice)).toBe("handled");
      await settle();
      return keptIn(host);
    };

    const REQUESTS = [
      { does: "leaves", asked: "before the agent's ask", offset: -2 * MINUTE, kept: FORMS },
      { does: "ends", asked: "a second after it", offset: 1000, kept: [] },
      { does: "ends", asked: "a minute after it", offset: MINUTE, kept: [] },
    ] as const;
    const orders = REQUESTS.flatMap((request) =>
      SPELLINGS.flatMap((spelling) => ENDS.map((end) => ({ ...request, ...spelling, end })))
    );
    test.each(orders)(
      "$does the topic that the role has in $spelling spelling, from $asked, once $end",
      async ({ spelling, ofRole, end, asked, offset, kept }) =>
        await inRow(async () => {
          const now = Date.now();
          const label = [spelling, end, asked].join("-").replaceAll(" ", "-");
          const first = await claimed(label, ofRole);
          const agentAskedAt = now + 5 * MINUTE;
          setSystemTime(new Date(agentAskedAt));
          await first.host.follow(TOPIC);
          await settle();
          expect(await followsNow(first)).toMatchObject({
            topics: expect.arrayContaining([...FORMS, TEAM]),
          });
          setSystemTime(new Date(now + 10 * MINUTE));
          const session = await endRole(end, label, first);
          expect(await followsNow(session)).toMatchObject({
            topics: [RECORDED_AGENT, ...FORMS],
          });
          expect(await keptAfter(session, agentAskedAt + offset)).toEqual([...kept]);
        })()
    );

    const asked = async (label: string, options: Options = {}): Promise<Session> => {
      const session = await claimed(label, TOPIC, options);
      await session.host.follow(TOPIC);
      await settle();
      return session;
    };

    test(
      "ends it also where Dispatch's list names the request at the start that finds the role with another session",
      inRow(async () => {
        const now = Date.now();
        const first = await asked("listed");
        setSystemTime(new Date(now + 10 * MINUTE));
        const { dispatch, open, lists } = requestingDispatch();
        open.push({ ...requestNow(), requested_at: new Date(now + MINUTE).toISOString() });
        const { host } = await startAgain("listed", first, { dispatch, roleHolder: LOST.holder });
        await until(
          "the question for open requests",
          rowProbe(() => lists.length > 0)
        );
        await settle();
        expect(keptIn(host)).toEqual([]);
      })
    );

    test(
      "leaves it where the session still has the role at the start, since the role is claimed there again",
      inRow(async () => {
        const now = Date.now();
        const first = await asked("held");
        setSystemTime(new Date(now + 10 * MINUTE));
        const session = await startAgain("held", first, {});
        expect(await keptAfter(session, now + MINUTE)).toEqual(FORMS);
      })
    );

    test(
      "leaves it, from before the agent's ask, where the clock went back between that ask and the start",
      inRow(async () => {
        const now = Date.now();
        setSystemTime(new Date(now + 60 * MINUTE));
        const first = await asked("clock-back");
        setSystemTime(new Date(now));
        const session = await startAgain("clock-back", first, { roleHolder: LOST.holder });
        expect(await keptAfter(session, now - MINUTE)).toEqual(FORMS);
      })
    );

    const savedByOlderRelease = (kept: ConfirmedJournal): ConfirmedJournal => {
      const { topics = [], asked: names } = followsIn(kept.rows) ?? {};
      const older = new ConfirmedJournal(
        kept.rows.filter((row) => followChangesIn([row]).length === 0)
      );
      const list = { operation: "replace", topics, asked: names } as const;
      const { type, ...fields } = recordEntry(RECORDED_SESSION, "follow-change", list);
      older.append(type, fields);
      expect(followsIn(older.rows)?.topics).toEqual(expect.arrayContaining(FORMS));
      expect(lastAskIn(older.rows, TOPIC)).toBeUndefined();
      return older.reopened("all");
    };

    test.each([
      { had: "still has the role", options: {} },
      { had: "lost the role", options: { roleHolder: LOST.holder } },
    ])(
      "leaves it, as a start always did, where an older release saved no time of the asks and the session $had",
      async ({ had, options }) =>
        await inRow(async () => {
          const now = Date.now();
          const label = `older-${had.replaceAll(" ", "-")}`;
          const first = await claimed(label, TOPIC);
          setSystemTime(new Date(now + 5 * MINUTE));
          await first.host.follow(TOPIC);
          await settle();
          setSystemTime(new Date(now + 10 * MINUTE));
          const session = await startAgain(label, first, options, savedByOlderRelease);
          expect(await keptAfter(session, now + MINUTE)).toEqual(FORMS);
        })()
    );

    test.each([
      { who: "the agent named too", follow: TOPIC },
      { who: "only the role named", follow: TEAM },
    ])(
      "leaves the topic that $who where Dispatch's list names the request at a start that still has the role",
      async ({ follow }) =>
        await inRow(async () => {
          const now = Date.now();
          const label = `held-listed-${follow === TOPIC}`;
          const first = await claimed(label, TOPIC);
          await first.host.follow(follow);
          await settle();
          setSystemTime(new Date(now + 10 * MINUTE));
          const { dispatch, open, lists } = requestingDispatch();
          open.push({ ...requestNow(), requested_at: new Date(now + MINUTE).toISOString() });
          const session = await startAgain(label, first, { dispatch });
          await until(
            "the question for open requests",
            rowProbe(() => lists.length > 0)
          );
          await settle();
          expect(await followsNow(session)).toMatchObject({
            topics: expect.arrayContaining([...FORMS]),
          });
        })()
    );
  }
);
