import { describe, expect, test } from "bun:test";
import { join } from "node:path";
import { pullRequestMemoryOf } from "@legion/envoy-client/pull-request-view";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { decode } from "@toon-format/toon";
import {
  bootRecordedHost,
  bootSubagent,
  ConfirmedJournal,
  RECORDED_AGENT,
  RECORDED_SESSION,
  type RecordedHostOptions,
  sessionMail,
} from "../test/confirmed-host";
import { rowProbe, settle } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { start, useNativePath } from "../test/native-rows";
import { type RecordedTestHost, settlement, useRecordedRows } from "../test/recorded-rows";
import { StandInEnvoy } from "../test/stand-in-envoy";
import { followsIn } from "../test/stored-records";

useRecordedRows();

const workDirectory = temporaryDirectories("pull-request-follows-");
const OLD_HEAD = "1".repeat(40);
const NEW_HEAD = "2".repeat(40);
const TEAM = "notifications.team.alpha";
const AT = { logId: "log-a", listSeq: 1n, write: "write-a" };

type Run = { readonly name: string; readonly group: "passed" | "failed" };
const FAILED: readonly Run[] = [
  { name: "lint", group: "passed" },
  { name: "test", group: "failed" },
];
const PASSED: readonly Run[] = [
  { name: "lint", group: "passed" },
  { name: "test", group: "passed" },
];

interface PullRequest {
  readonly number: string;
  readonly base: string;
  readonly wide: string;
  readonly checks: string;
}

let pullRequests = 7100;
function pullRequest(): PullRequest {
  pullRequests += 1;
  const number = String(pullRequests);
  const base = `notifications.github.acme.widgets.pr.${number}`;
  return { number, base, wide: `${base}.>`, checks: `${base}.checks` };
}

interface Mail {
  readonly id: string;
  readonly topic: string;
  readonly raw: string;
}

let events = 0;
function github(topic: string, payload: Readonly<Record<string, unknown>>): Mail {
  events += 1;
  const id = `evt-pull-request-follows-${events}`;
  const raw = JSON.stringify({
    event_id: id,
    source: "github",
    source_event_id: `delivery-${id}`,
    topic,
    dedupe_key: `github.${id}`,
    issued_at: Date.now() + events,
    payload_summary: `GitHub event ${id}`,
    payload: JSON.stringify(payload),
  });
  return { id, topic, raw };
}

const lifecycle = (pr: PullRequest, action: string, head = NEW_HEAD, before?: string): Mail =>
  github(pr.base, {
    kind: "pr",
    action,
    repo: "acme/widgets",
    number: pr.number,
    head_sha: head,
    updated_at: new Date(Date.now() + events).toISOString(),
    ...(before === undefined ? {} : { before }),
    ...(action === "closed" && { merged: true }),
  });

function checks(pr: PullRequest, sha: string, runs: readonly Run[]): Mail {
  const failing = runs.filter(({ group }) => group === "failed");
  return github(pr.checks, {
    kind: "checks",
    repo: "acme/widgets",
    number: pr.number,
    sha,
    check_run_details: runs.map(({ name, group }, index) => ({
      name,
      id: index + 1,
      status: "completed",
      group,
      disposition: "current",
    })),
    failing_checks: failing.map(({ name }) => ({
      name,
      url: `https://example.invalid/runs/${name}`,
    })),
    run_counts: {
      passed: runs.length - failing.length,
      failed: failing.length,
      cancelled: 0,
      skipped: 0,
      running: 0,
      queued: 0,
      unresolved: 0,
    },
  });
}

function removal(pr: PullRequest, topics = [pr.wide], at = Date.now()): Mail {
  const id = `dispatch-removal-${pr.number}`;
  const by = { kind: "user", id: "alice" };
  const raw = sessionMail(id, {
    event_id: id,
    source: "dispatch",
    payload: JSON.stringify({
      issue_key: "ACME-7",
      type: "subscription.removed",
      created_at: new Date(at).toISOString(),
      actor: by,
      notify: true,
      payload: { session_id: RECORDED_SESSION, by, topics },
    }),
  });
  return { id, topic: RECORDED_AGENT, raw };
}

function reportingDispatch() {
  const dispatch = new RecordedDispatch();
  const answer = dispatch.answer.bind(dispatch);
  const reports: string[] = [];
  dispatch.answer = (url, init) => {
    const asked = /\/agents\/([^/]+)\/unsubscribe-requests(?:\/([^/]+)\/report)?$/.exec(
      url.pathname
    );
    if (asked === null) return answer(url, init);
    const reported = asked[2];
    if (reported === undefined) {
      return Response.json({ items: [], total: 0, limit: 200, offset: 0 });
    }
    reports.push(reported);
    const key = new Headers(init?.headers).get("Idempotency-Key") ?? "";
    return new Response(null, { status: 204, headers: { "Idempotency-Key": key } });
  };
  return { dispatch, reports };
}

type Card = { readonly message?: Readonly<Record<string, unknown>>; readonly ended?: string };

function cardOf(host: RecordedTestHost, id: string): Card {
  const cards = host.journal().cards(id);
  expect(cards).toHaveLength(1);
  const { envoy } = decode(String(cards[0]?.content)) as { readonly envoy: Card };
  return envoy;
}

interface Way {
  readonly host: RecordedTestHost;
  readonly deliver: (mail: Mail) => Promise<void>;
  readonly ended: () => readonly string[];
  readonly answerEnds: () => Promise<void>;
}

type Begin = (
  label: string,
  topics: readonly string[],
  options?: RecordedHostOptions
) => Promise<Way>;

const onRelay: Begin = async (label, topics, options = {}) => {
  const host = await bootRecordedHost(`pr-follows-${label}`, new ConfirmedJournal(), options);
  await host.follow(topics);
  let sequence = 0;
  return {
    host,
    deliver: async ({ raw, topic }) => {
      sequence += 1;
      await settlement(host, host.relay(sequence, raw, { subject: topic }));
    },
    ended: () => host.releases,
    answerEnds: async () => undefined,
  };
};

const onNative: Begin = async (label, topics, options = {}) => {
  const { host, envoy } = await start(`pr-follows-${label}`, new StandInEnvoy(), options);
  await host.follow(topics);
  const asked = envoy.library.changes.splice(0);
  const listed = asked.map(({ topic }) => topic);
  const answered = asked.map(({ id }) => id);
  await envoy.library.save({ answered, list: { topics: listed, leavesOut: [], at: AT } });
  const ended = () =>
    envoy.library.changes.flatMap(({ kind, topic }) => (kind === "unfollow" ? [topic] : []));
  let given = 0;
  return {
    host,
    deliver: async ({ raw }) => {
      given += 1;
      expect(await envoy.library.give(`m-${given}`, raw)).toBe("handled");
    },
    ended,
    answerEnds: async () => {
      await until(
        "Envoy to be asked to end the follows",
        rowProbe(() => ended().length > 0)
      );
      const gone = new Set(ended());
      await envoy.library.save({
        answered: envoy.library.changes.map(({ id }) => id),
        list: {
          topics: listed.filter((topic) => !gone.has(topic)),
          leavesOut: [],
          at: { ...AT, listSeq: 2n },
        },
      });
    },
  };
};

const savedTopics = (way: Way): readonly string[] =>
  followsIn(way.host.journal().rows)?.topics ?? [];

for (const [path, begin, isNative] of [
  ["the relay", onRelay, false],
  ["the native path", onNative, true],
] as const) {
  describe(`a pull request that the session follows on ${path}`, () => {
    if (isNative) useNativePath();

    test(
      "shows its checks as a short card, and in full where the session names the checks topic",
      inRow(async () => {
        const pr = pullRequest();
        const wide = await begin("short-checks", [pr.wide]);
        const short = checks(pr, NEW_HEAD, FAILED);
        await wide.deliver(short);
        expect(cardOf(wide.host, short.id).message).toEqual({
          repo: "acme/widgets",
          number: pr.number,
          sha: NEW_HEAD,
          result: "failed",
          counts: {
            passed: 1,
            failed: 1,
            cancelled: 0,
            skipped: 0,
            running: 0,
            queued: 0,
            unresolved: 0,
          },
          failing_checks: [{ name: "test", url: "https://example.invalid/runs/test" }],
          every_run: `to see each run of every settlement, envoy_subscribe ${pr.checks}`,
        });
        await wide.host.kill();

        const named = await begin("full-checks", [pr.wide, pr.checks]);
        const full = checks(pr, NEW_HEAD, FAILED);
        await named.deliver(full);
        const message = cardOf(named.host, full.id).message;
        expect(message?.check_run_details).toHaveLength(2);
        expect(message?.result).toBeUndefined();
      })
    );

    test(
      "shows no synchronize, labeled or opened event, and shows reopened",
      inRow(async () => {
        const pr = pullRequest();
        const way = await begin("hidden-actions", [pr.wide]);
        for (const action of ["synchronize", "labeled", "opened"]) {
          const event = lifecycle(pr, action);
          await way.deliver(event);
          expect(way.host.journal().cards(event.id)).toHaveLength(0);
        }
        const reopened = lifecycle(pr, "reopened");
        await way.deliver(reopened);
        expect(way.host.journal().cards(reopened.id)).toHaveLength(1);
      })
    );

    test(
      "shows the failed and then the passed checks of the head that the agent pushed",
      inRow(async () => {
        const pr = pullRequest();
        const way = await begin("own-checks", [pr.wide]);
        await way.deliver(lifecycle(pr, "opened", OLD_HEAD));
        const pushed = lifecycle(pr, "synchronize", NEW_HEAD, OLD_HEAD);
        await way.deliver(pushed);
        const stale = checks(pr, OLD_HEAD, PASSED);
        await way.deliver(stale);
        const failed = checks(pr, NEW_HEAD, FAILED);
        await way.deliver(failed);
        const passed = checks(pr, NEW_HEAD, PASSED);
        await way.deliver(passed);

        expect([pushed, stale].map(({ id }) => way.host.journal().cards(id).length)).toEqual([
          0, 0,
        ]);
        expect(cardOf(way.host, failed.id).message).toMatchObject({
          sha: NEW_HEAD,
          result: "failed",
          failing_checks: [{ name: "test" }],
        });
        expect(cardOf(way.host, passed.id).message).toMatchObject({
          sha: NEW_HEAD,
          result: "passed",
        });
      })
    );

    test(
      "ends the session's follows of it once its closed card is shown, and keeps the other follows",
      inRow(async () => {
        const pr = pullRequest();
        const way = await begin("closed", [pr.wide, TEAM]);
        const closed = lifecycle(pr, "closed");
        await way.deliver(closed);
        expect(cardOf(way.host, closed.id).ended).toContain(
          `This session will end its follows of pull request acme/widgets#${pr.number}.`
        );
        await until(
          "the follows of the pull request to end",
          rowProbe(() => [pr.base, pr.wide].every((topic) => way.ended().includes(topic)))
        );
        await settle();
        expect(way.ended()).not.toContain(TEAM);
        expect(savedTopics(way)).toContain(TEAM);
        expect(savedTopics(way)).not.toContain(pr.base);
        expect(savedTopics(way)).not.toContain(pr.wide);
      })
    );

    test.each(["older", "newer"] as const)(
      "restores retained follows after a close and a Dispatch removal that is %s than the original ask",
      (order) =>
        inRow(async () => {
          const { dispatch, reports } = reportingDispatch();
          const pr = pullRequest();
          const before = Date.now() - 30_000;
          const way = await begin(`restore-${order}`, [pr.checks], { dispatch });
          const at = Date.now();
          await way.deliver(
            github(pr.base, {
              kind: "pr",
              action: "closed",
              updated_at: new Date(at).toISOString(),
              head_sha: NEW_HEAD,
              merged: false,
            })
          );
          await way.answerEnds();
          await until(
            "the closed follow to leave the saved list",
            rowProbe(() => !savedTopics(way).includes(pr.checks))
          );
          const asked = removal(pr, [pr.base], order === "older" ? before : at + 1_000);
          await way.deliver(asked);
          await until(
            "the exact removal to be reported",
            rowProbe(() => reports.includes(asked.id))
          );
          await way.deliver(
            github(pr.base, {
              kind: "pr",
              action: "reopened",
              updated_at: new Date(at + 2_000).toISOString(),
              head_sha: NEW_HEAD,
            })
          );
          await until(
            "the checks follow to return",
            rowProbe(() => savedTopics(way).includes(pr.checks))
          );
          expect(savedTopics(way).filter((topic) => topic.startsWith(pr.base))).toEqual(
            expect.arrayContaining(order === "older" ? [pr.base, pr.checks] : [pr.checks])
          );
          expect(savedTopics(way).includes(pr.base)).toBe(order === "older");
        })()
    );

    test(
      "keeps a follow asked for after an older close was published",
      inRow(async () => {
        const pr = pullRequest();
        const closed = lifecycle(pr, "closed");
        const envelope = JSON.parse(closed.raw) as object;
        const late = {
          ...closed,
          raw: JSON.stringify({ ...envelope, issued_at: Date.now() - 60_000 }),
        };
        const way = await begin("close-before-follow", [pr.wide]);
        await way.deliver(late);
        await settle();
        expect(cardOf(way.host, closed.id).ended).toBeUndefined();
        expect(way.ended()).toEqual([]);
        expect(savedTopics(way)).toEqual(expect.arrayContaining([pr.base, pr.wide]));
      })
    );

    test(
      "ends the follows that a person's unsubscribe names, and Dispatch hears of it",
      inRow(async () => {
        const { dispatch, reports } = reportingDispatch();
        const pr = pullRequest();
        const way = await begin("person-unsubscribe", [pr.wide, TEAM], { dispatch });
        const asked = removal(pr);
        await way.deliver(asked);
        await way.answerEnds();
        await until(
          "the report",
          rowProbe(() => reports.length > 0)
        );
        await settle();
        expect(way.host.shown(`GitHub pull request: acme/widgets#${pr.number}`)).toEqual([
          expect.objectContaining({ options: expect.objectContaining({ triggerTurn: false }) }),
        ]);
        expect(reports).toEqual([asked.id]);
        expect(way.ended()).toEqual(expect.arrayContaining([pr.base, pr.wide]));
        expect(savedTopics(way)).toContain(TEAM);
        expect(savedTopics(way)).not.toContain(pr.wide);
      })
    );
  });
}

test(
  "a close ends an adopted checks follow and its lifecycle base",
  inRow(async () => {
    const pr = pullRequest();
    const journal = new ConfirmedJournal();
    journal.append("message", {
      message: { role: "assistant", content: [{ type: "text", text: "previous turn" }] },
    });
    const host = await bootRecordedHost("adopted-pr-part", journal, {
      followedAtListener: [pr.checks],
    });
    const closed = lifecycle(pr, "closed");
    await settlement(host, host.relay(1, closed.raw, { subject: closed.topic }));
    expect(
      cardOf(host, closed.id)
        .ended?.split("\n")
        .filter((line) => line.startsWith("envoy_subscribe "))
    ).toEqual([`envoy_subscribe ${pr.checks}`]);
    await settle();
    expect(host.releases).toEqual(expect.arrayContaining([pr.base, pr.checks]));
  })
);

for (const form of ["base", "wide"] as const)
  test(
    `a Dispatch removal of the ${form} restores its unremoved checks follow`,
    inRow(async () => {
      const { dispatch, reports } = reportingDispatch();
      const pr = pullRequest();
      const way = await onRelay("removed-implicit-base", [pr.checks], { dispatch });
      const asked = removal(pr, [pr[form]]);
      await way.deliver(asked);
      await until(
        "the removal to be reported",
        rowProbe(() => reports.includes(asked.id))
      );
      await way.host.follow([TEAM]);
      const topics = way.host.registrations.at(-1)?.topics ?? [];
      expect(topics).toContain(pr.checks);
      expect(topics.includes(pr.base)).toBe(form === "wide");
      const journal = way.host.journal();
      await way.host.shutDown();
      const restarted = await bootRecordedHost("removed-base-restart", journal, {
        dispatch,
        followedAtListener: [pr.checks, TEAM],
      });
      expect(restarted.registrations.at(-1)?.topics).toContain(pr.checks);
      expect(restarted.registrations.at(-1)?.topics?.includes(pr.base)).toBe(form === "wide");
      await restarted.follow([pr.base]);
      expect(restarted.registrations.at(-1)?.topics).toContain(pr.base);
    })
  );

test(
  "the registry can restore a wildcard without the base Dispatch removed",
  inRow(async () => {
    const { dispatch, reports } = reportingDispatch();
    const pr = pullRequest();
    const way = await onRelay("removed-base-keeps-registry-wildcard", [pr.checks], { dispatch });
    const asked = removal(pr, [pr.base]);
    await way.deliver(asked);
    await until(
      "the removal to be reported",
      rowProbe(() => reports.includes(asked.id))
    );
    const journal = way.host.journal();
    await way.host.shutDown();
    const restarted = await bootRecordedHost("restored-wildcard", journal, {
      dispatch,
      followedAtListener: [pr.checks, pr.wide],
    });
    await restarted.follow([TEAM]);
    const topics = restarted.registrations.at(-1)?.topics ?? [];
    expect(topics).toContain(pr.wide);
    expect(topics).not.toContain(pr.base);
  })
);

describe("a pull request that a task subagent follows", () => {
  test(
    "a parent's Dispatch pull request removal tells the task subagent without waking it",
    inRow(async () => {
      const pr = pullRequest();
      const directory = workDirectory();
      await Bun.write(join(directory, `${RECORDED_SESSION}.jsonl`), "");
      const { dispatch, reports } = reportingDispatch();
      const host = await bootRecordedHost("pr-removal-child", new ConfirmedJournal(), {
        sessionDirectory: directory,
        dispatch,
      });
      const child = await bootSubagent("pr-removal-child", directory);
      await child.use("envoy_subscribe", { topics: [pr.wide] });
      const asked = removal(pr);
      await settlement(host, host.relay(1, asked.raw, { subject: asked.topic }));
      await until(
        "the parent's report",
        rowProbe(() => reports.includes(asked.id))
      );

      expect(child.shown("A person ended your subscription")).toEqual([
        expect.objectContaining({ options: expect.objectContaining({ triggerTurn: false }) }),
      ]);
      expect(host.listed(pr.wide)).toBe(false);
    })
  );

  test(
    "a queued close unsubscribe preserves a newer task subagent follow",
    inRow(async () => {
      const pr = pullRequest();
      const directory = workDirectory();
      await Bun.write(join(directory, `${RECORDED_SESSION}.jsonl`), "");
      const registered = Promise.withResolvers<void>();
      const release = Promise.withResolvers<undefined>();
      let holdRegistration = false;
      const host = await bootRecordedHost("pr-follows-child-race", new ConfirmedJournal(), {
        sessionDirectory: directory,
        meets: (path, request) => {
          if (
            !holdRegistration ||
            path !== "/v1/interests/subscribe" ||
            !request.topics?.includes(pr.wide)
          )
            return undefined;
          holdRegistration = false;
          registered.resolve();
          return release.promise;
        },
      });
      const child = await bootSubagent(
        "pr-follows-child-race",
        directory,
        new ConfirmedJournal([], "ses_pr_follows_race_child")
      );
      const topics = { topics: [pr.wide] };
      await child.use("envoy_subscribe", topics);
      holdRegistration = true;
      const holding = child.use("envoy_subscribe", topics);
      await registered.promise;
      const closed = lifecycle(pr, "closed");
      const envelope = JSON.parse(closed.raw) as { issued_at: number };
      await until(
        "the newer follow to be after the close",
        rowProbe(() => Date.now() > envelope.issued_at)
      );
      const newer = child.use("envoy_subscribe", topics);
      await settle();
      const delivery = host.relay(1, closed.raw, { subject: closed.topic });
      try {
        await until(
          "the child to see the close",
          rowProbe(() => child.shown(closed.id).length === 1)
        );
        expect(child.shown(closed.id)[0]?.content).toContain("This session will end its follows");
        await settle();
      } finally {
        release.resolve(undefined);
      }
      await Promise.all([holding, newer]);
      await settlement(host, delivery);
      await settle();
      expect((await child.use("envoy_list", {})).details).toMatchObject({
        interests: expect.arrayContaining([expect.objectContaining({ topic: pr.wide })]),
      });
      expect(host.listed(pr.wide)).toBe(true);
    })
  );

  test(
    "a resumed task subagent keeps the checks evidence saved with its receipts",
    inRow(async () => {
      const pr = pullRequest();
      const directory = workDirectory();
      await Bun.write(join(directory, `${RECORDED_SESSION}.jsonl`), "");
      const host = await bootRecordedHost("pr-follows-child-resume", new ConfirmedJournal(), {
        sessionDirectory: directory,
      });
      const journal = new ConfirmedJournal([], "ses_pr_follows_resumed_child");
      const child = await bootSubagent("pr-follows-child-original", directory, journal);
      await child.use("envoy_subscribe", { topics: [pr.wide] });
      let sequence = 0;
      const deliver = async ({ raw, topic }: Mail) => {
        sequence += 1;
        await settlement(host, host.relay(sequence, raw, { subject: topic }));
      };
      const pass = checks(pr, NEW_HEAD, PASSED);
      const delayedFailure = checks(pr, NEW_HEAD, FAILED);
      const repeatedPass = checks(pr, NEW_HEAD, PASSED);
      await deliver(pass);
      await deliver(repeatedPass);
      expect(child.shown(pass.id)).toHaveLength(1);
      expect(child.shown(repeatedPass.id)).toHaveLength(0);
      await child.stop();
      const memory = pullRequestMemoryOf(journal.sessionId);
      memory.shown.clear();
      memory.confirmedAt.clear();
      memory.confirmedCards.clear();
      const resumed = await bootSubagent("pr-follows-child-resumed", directory, journal.reopened());
      await resumed.use("envoy_subscribe", { topics: [pr.wide] });
      await deliver(delayedFailure);
      expect(resumed.shown(delayedFailure.id)).toHaveLength(0);
      const same = checks(pr, NEW_HEAD, PASSED);
      await deliver(same);
      expect(resumed.shown(same.id)).toHaveLength(0);
      const current = checks(pr, NEW_HEAD, FAILED);
      await deliver(current);
      expect(resumed.shown(current.id)).toHaveLength(1);
    })
  );

  test(
    "retries releasing a task subagent's follows after the close card is shown",
    inRow(async () => {
      const pr = pullRequest();
      const attempts: (readonly string[])[] = [];
      const sessionDirectory = workDirectory();
      await Bun.write(join(sessionDirectory, `${RECORDED_SESSION}.jsonl`), "");
      const host = await bootRecordedHost("pr-follows-subagent", new ConfirmedJournal(), {
        sessionDirectory,
        meets: (path, request) => {
          if (path !== "/v1/interests/unsubscribe" || !request.topics?.includes(pr.base))
            return undefined;
          attempts.push([...request.topics]);
          return attempts.length === 1
            ? Promise.resolve(Response.json({ error: "try again" }, { status: 400 }))
            : undefined;
        },
      });
      const child = await bootSubagent(
        "pr-follows-subagent",
        sessionDirectory,
        new ConfirmedJournal([], "ses_pr_follows_subagent")
      );
      await child.use("envoy_subscribe", { topics: [pr.wide] });
      expect([pr.base, pr.wide].map(host.listed)).toEqual([true, true]);

      const closed = lifecycle(pr, "closed");
      host.relay(1, closed.raw, { subject: closed.topic });
      await until(
        "the subagent's follows to end at the listener",
        rowProbe(() => [pr.base, pr.wide].every((topic) => host.releases.includes(topic)))
      );
      expect(attempts).toEqual([
        [pr.base, pr.wide],
        [pr.base, pr.wide],
      ]);
      expect(child.shown(closed.id)).toHaveLength(1);
      expect(child.shown(closed.id)[0]?.content).toContain(
        `This session will end its follows of pull request acme/widgets#${pr.number}.`
      );
      expect((await child.use("envoy_list", {})).details).toEqual({ interests: [] });
    })
  );
});
