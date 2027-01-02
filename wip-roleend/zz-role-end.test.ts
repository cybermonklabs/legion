import { beforeEach, describe, expect, onTestFinished, setSystemTime, spyOn, test } from "bun:test";
import { appendFileSync } from "node:fs";
import { systemClock } from "@legion/envoy-client/native/clock";
import { until } from "@legion/test-fixtures/wait";
import {
  bootRecordedHost,
  ConfirmedJournal,
  RECORDED_AGENT,
  RECORDED_SESSION,
  sessionMail,
} from "../test/confirmed-host";
import { rowProbe, settle } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { start, useNativePath } from "../test/native-rows";
import { MINUTE, settlement, useRecordedRows } from "../test/recorded-rows";
import { StandInEnvoy } from "../test/stand-in-envoy";
import { followsIn, lastAskIn } from "../test/stored-records";

useRecordedRows();
const native = process.env.PROBE_PATH !== "relay";
if (native) useNativePath();

const OUT = process.env.PROBE_OUT ?? "/dev/stderr";
const ISSUE = "notifications.dispatch.issue.ACME-7";
const TOPIC = `${ISSUE}.>`;
const OTHER_ISSUE = "notifications.dispatch.issue.ACME.ACME-7";
const OTHER = `${OTHER_ISSUE}.>`;
const by = { kind: "user", id: "alice" };
const removal = (askedAt: number, id = "dispatch-7") =>
  sessionMail(`removal-${id}`, {
    event_id: id,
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

beforeEach(() => {
  const clock = spyOn(systemClock, "now").mockImplementation(() => Date.now());
  onTestFinished(() => {
    clock.mockRestore();
    setSystemTime();
  });
});

const paths = native ? (["native"] as const) : (["relay"] as const);
const whos = ["same-before", "same-after", "other-before", "other-after", "agent-only", "same-roleonly"] as const;
const ends = ["another-role", "another-role-same-topic", "taken-by-other", "lost-at-start", "held-at-start"] as const;
const offsets = { old: -MINUTE, "1s-after": 1000, newer: MINUTE, unsubscribe: 0 } as const;

const short = (topics: readonly string[] | undefined) =>
  (topics ?? [])
    .filter((topic) => topic !== RECORDED_AGENT)
    .map((topic) =>
      topic.replace("notifications.dispatch.issue.", "").replace("ACME.ACME-7", "OTHER").replace("ACME-7", "T")
    )
    .sort()
    .join(",");

describe("probe", () => {
  const rows = paths.flatMap((path) =>
    whos.flatMap((who) =>
      ends.flatMap((end) =>
        (Object.keys(offsets) as (keyof typeof offsets)[]).map((offset) => ({ path, who, end, offset }))
      )
    )
  );
  test.each(rows)("$path $who $end $offset", ({ path, who, end, offset }) =>
    inRow(async () => {
      const label = `zz-${path}-${who}-${end}-${offset}`;
      const roleTopic = who.startsWith("same") ? TOPIC : OTHER;
      if (who === "agent-only") delete process.env.ENVOY_ROLE_TOPICS;
      else
        process.env.ENVOY_ROLE_TOPICS = JSON.stringify({
          deployer: [roleTopic],
          ...(end === "another-role-same-topic" ? { another: [roleTopic] } : {}),
        });
      let holder: string | undefined;
      const options = {
        get roleHolder() {
          return holder;
        },
      } as { roleHolder?: string };
      let envoy = new StandInEnvoy();
      let host =
        path === "native"
          ? (await start(label, envoy)).host
          : await bootRecordedHost(label, new ConfirmedJournal(), options);
      const t0 = Date.now();
      const at = (minutes: number) => setSystemTime(new Date(t0 + minutes * MINUTE));
      at(1);
      let askedAt = 0;
      const agentAsks = async () => {
        askedAt = Date.now();
        await host.follow(TOPIC);
        await settle();
      };
      const takes = async () => {
        if (who === "same-roleonly") askedAt = Date.now();
        await host.takeRole("deployer");
        await settle();
      };
      if (who.endsWith("before")) {
        await agentAsks();
        at(1.2);
        await takes();
      } else {
        await takes();
        at(5);
        if (who !== "same-roleonly") await agentAsks();
      }
      const list = async () => {
        if (path !== "native") return;
        const library = envoy.library;
        const answered = library.changes.splice(0).map(({ id }) => id);
        const topics = (followsIn(host.journal().rows)?.topics ?? []).filter((t) => t !== RECORDED_AGENT);
        await library.save({
          answered,
          list: { topics, leavesOut: [], at: { logId: "log-a", listSeq: 1n, write: "write-a" } },
        });
        await settle();
      };
      await list();
      const before = short(followsIn(host.journal().rows)?.topics);
      at(10);
      if (end.startsWith("another-role")) await host.takeRole("another");
      else if (end === "taken-by-other") {
        if (path === "native") {
          envoy.roleAnswer = { kind: "lost", holder: "ses_other" };
          envoy.library.answerClaim({ kind: "lost", holder: "ses_other" });
        } else holder = "ses_other";
        await settle();
        await host.beat();
        await host.beat();
      } else {
        const kept = host.journal().reopened("all");
        await host.kill();
        if (path === "native") {
          envoy = new StandInEnvoy();
          if (end === "lost-at-start") envoy.roleAnswer = { kind: "lost", holder: "ses_other" };
          host = (await start(`${label}-next`, envoy, {}, kept)).host;
        } else {
          host = await bootRecordedHost(`${label}-next`, kept, end === "lost-at-start" ? { roleHolder: "ses_other" } : {});
        }
        await settle();
        await host.beat();
      }
      await settle();
      const afterEnd = short(followsIn(host.journal().rows)?.topics);
      const endChanges = path === "native" ? envoy.library.changes.map(({ kind, topic }) => `${kind} ${short([topic])}`) : host.releases.map((t) => short([t]));
      const live = async () => short((await host.callTool("envoy_whoami", {})).details?.topics as string[]);
      const liveAfterEnd = await live();
      at(11);
      const seen = host.shown("").length;
      let answer = "";
      if (offset === "unsubscribe") {
        const said = await host.unfollow(TOPIC);
        answer = JSON.stringify(said.details).replaceAll("notifications.dispatch.issue.", "");
      } else {
        const notice = removal(askedAt + offsets[offset]);
        if (path === "native") await envoy.library.give("m-1", notice);
        else await settlement(host, host.relay(1, notice));
      }
      await settle();
      const told = [answer, ...host.shown("").slice(seen).map(({ content }) => content.slice(0, 200))];
      const late = path === "native" ? envoy.library.changes.map(({ kind, topic }) => `${kind} ${short([topic])}`) : host.releases.map((t) => short([t]));
      const listed = path === "native" ? undefined : short(host.listedTopics());
      appendFileSync(
        OUT,
        `${JSON.stringify({ path, who, end, offset, before, afterEnd, liveAfterEnd, endChanges, left: short(followsIn(host.journal().rows)?.topics), live: await live(), ask: [TOPIC, OTHER].map((t) => { const a = lastAskIn(host.journal().rows, t); return a === undefined ? null : (a - askedAt) / MINUTE; }), late, listed, told })}\n`
      );
      expect(true).toBe(true);
    })()
  );
});
