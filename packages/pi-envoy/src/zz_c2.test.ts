import { describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { bootRecordedHost, ConfirmedJournal, earlierRow, personMail, RECORDED_AGENT, RECORDED_MESSAGE, RECORDED_SESSION, sessionMail } from "../test/confirmed-host";
import { rowProbe, settle } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { commandWaits, holdRequest, HOUR, passStopLimit, pictured, recorded, RUNLINE, service, settlement, shownByEarlierBuild, useRecordedRows, WORDS } from "../test/recorded-rows";

useRecordedRows();
const workDirectory = temporaryDirectories("host-records-");
const unfollow = async (host: any, topic: string) => await host.unfollow(topic);

describe("ZZ-D1 a command whose words were corrected while it waited", () => {
  test.each([
    ["CONTROL the same words twice", false],
    ["a corrected copy", true],
  ] as const)("%s runs once", async (_, corrected) =>
    await inRow(async () => {
      const cwd = workDirectory();
      const ran = () =>
        existsSync(join(cwd, "runs")) ? readFileSync(join(cwd, "runs"), "utf8") : "";
      const host = await bootRecordedHost(`zz-d1-${corrected}`, new ConfirmedJournal(), { cwd });
      const one = holdRequest(host.dispatch, "first-shot");
      const two = holdRequest(host.dispatch, "second-shot");
      host.relay(1, pictured("first-shot"));
      await until("the first picture", rowProbe(one.isAsked));
      const first = host.relay(2, personMail({ post: true, body: RUNLINE, event: "cmd-1" }));
      await until("the command to wait", rowProbe(() => commandWaits(host.journal())));
      host.relay(3, pictured("second-shot"));
      await settle();
      const answer = host.dispatch.answer.bind(host.dispatch);
      let reads = 0;
      host.dispatch.answer = (url, init) => {
        if ((init?.method ?? "GET") === "GET" && url.pathname.includes(RECORDED_MESSAGE)) reads += 1;
        return answer(url, init);
      };
      const copy = host.relay(
        4,
        personMail({
          post: true,
          body: RUNLINE,
          event: corrected ? "cmd-1-corrected" : "cmd-1",
          ...(corrected && { editedAt: new Date().toISOString() }),
        })
      );
      if (corrected) await until("the copy to read its attempt", rowProbe(() => reads > 0));
      for (let n = 0; n < 40; n += 1) await settle();
      one.letGo();
      await until("the command to run", rowProbe(() => ran() !== ""));
      await settlement(host, first);
      for (let n = 0; n < 10; n += 1) await settle();
      two.letGo();
      await settlement(host, copy);
      console.log("D1", corrected, "reads", reads, JSON.stringify(ran()), JSON.stringify(host.dispatch.replies.map(({ body }) => body.command_outcome ?? body.body)));
      expect(ran()).toBe("run\n");
    })()
  );
});

describe("ZZ-D2 a Stop while a message waits behind another one's picture", () => {
  test.each([
    ["CONTROL words", "Where is it?"],
    ["a shell command", RUNLINE],
  ] as const)("%s does not go on after the Stop", async (kind, body) =>
    await inRow(async () => {
      const cwd = workDirectory();
      const host = await bootRecordedHost(`zz-d2-${body.length}`, new ConfirmedJournal(), { cwd });
      await host.startTurn();
      const one = holdRequest(host.dispatch, "first-shot");
      host.relay(1, pictured("first-shot"));
      await until("the first picture", rowProbe(one.isAsked));
      const waiting = host.relay(2, personMail({ body }));
      if (kind === "a shell command")
        await until("the command to wait", rowProbe(() => commandWaits(host.journal())));
      for (let n = 0; n < 10; n += 1) await settle();
      const withdrawn = await host.pressStop();
      await host.abortTurn();
      one.letGo();
      for (let n = 0; n < 10; n += 1) await settle();
      passStopLimit();
      await until("the message to end", rowProbe(() => host.settled(waiting).length > 0));
      const ran = existsSync(join(cwd, "runs"));
      console.log("D2", kind, "ran", ran, "typed", JSON.stringify(host.typed), "withdrawn", JSON.stringify(withdrawn()), "told", JSON.stringify(host.dispatch.replies.map(({ body: told }) => told.command_outcome ?? told.error ?? told.body)), "record", recorded(host.journal()));
      expect(ran).toBe(false);
      expect(host.typed).toEqual([]);
    })()
  );
});

describe("ZZ-D3 a message a Stop found nowhere, whose session is left at once", () => {
  test.each([
    ["CONTROL after a heartbeat", true],
    ["before the next heartbeat", false],
  ] as const)("%s stays away on the return", async (_, beats) =>
    await inRow(async () => {
      const raw = personMail();
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost(`zz-d3-${beats}`, journal, { dispatch: service() });
      await host.startTurn();
      const inbox = host.relay(1, raw);
      await until("the host to queue it", rowProbe(() => host.queued(RECORDED_MESSAGE)));
      host.loseQueued(RECORDED_MESSAGE);
      await host.pressStop();
      if (beats) {
        await host.abortTurn();
        await until("the host to settle", async () => {
          await host.beat();
          return host.settled(inbox).length > 0;
        });
      }
      await host.switchTo(new ConfirmedJournal([], "ses_after_new"), "new");
      await host.abortTurn();
      await host.switchTo(journal.reopened(), "resume");
      const again = host.relay(1, raw, { delivered: 2 });
      await settlement(host, again);
      console.log("D3", beats, "first", host.settled(inbox), "again", host.settled(again), "shown", host.shown(WORDS).length, "told", JSON.stringify(host.dispatch.replies.map(({ body }) => body.error ?? body.body)), "record", recorded(host.journal()));
      expect(host.shown(WORDS)).toEqual([]);
    })()
  );
});

describe("ZZ-S1 a copy of a started command that names another recipient", () => {
  test.each([
    ["CONTROL this session", `session:${RECORDED_SESSION}`],
    ["another session", "session:ses_elsewhere"],
  ] as const)("%s: the command runs once", async (_, target) =>
    await inRow(async () => {
      const cwd = workDirectory();
      const ran = () =>
        existsSync(join(cwd, "runs")) ? readFileSync(join(cwd, "runs"), "utf8") : "";
      const journal = new ConfirmedJournal();
      const label = `zz-s1-${target.length}`;
      const first = await bootRecordedHost(label, journal, { cwd });
      first.dispatch.oncePerMessage = true;
      const body = "!echo run >> runs; sleep 30";
      first.relay(1, personMail({ post: true, body }));
      await until("the command to run", rowProbe(() => ran() === "run\n"));
      const kept = journal.reopened();
      const dispatch = new RecordedDispatch(first.dispatch);
      journal.leave();
      const back = await bootRecordedHost(`${label}-again`, kept, { cwd, dispatch });
      const copy = JSON.parse(personMail({ post: true, body, event: "forged-copy" }));
      const payload = JSON.parse(copy.payload);
      payload.delivery.target = target;
      copy.dedupe_key = `agent.${RECORDED_SESSION}.forged:steer`;
      const stores = back.dispatch.stores.bind(back.dispatch);
      back.dispatch.stores = () => undefined;
      const inbox = back.relay(2, JSON.stringify({ ...copy, payload: JSON.stringify(payload) }));
      back.dispatch.stores = stores;
      await until(
        "the copy to end, or the command to run again",
        rowProbe(() => back.settled(inbox).length > 0 || ran() !== "run\n")
      );
      console.log("S1", target, JSON.stringify(ran()), back.settled(inbox), JSON.stringify(back.dispatch.replies.map(({ body: told }) => told.error ?? told.body)), "shown", back.shown("echo run").length);
      expect(ran()).toBe("run\n");
    })()
  );
});

describe("ZZ-S3 a Retry that today's release noted and never took", () => {
  test.each([
    ["CONTROL no earlier line", false],
    ["an earlier attempt's line, 73 hours old", true],
  ] as const)("%s: it shows", async (_, line) =>
    await inRow(async () => {
      const old = Date.now() - 73 * HOUR;
      const note = (attempt: number, at: number) =>
        earlierRow(
          "custom",
          { customType: "envoy-dispatch-handled-attempt", data: { attempt, message_id: RECORDED_MESSAGE } },
          at
        );
      const rows = [
        ...(line
          ? [
              note(1, old),
              earlierRow(
                "message",
                {
                  message: {
                    role: "user",
                    content: [{ type: "text", text: WORDS }],
                    tag: RECORDED_MESSAGE,
                    timestamp: old,
                  },
                },
                old
              ),
            ]
          : []),
        note(2, Date.now() - 5_000),
      ];
      const host = await bootRecordedHost(`zz-s3-${line}`, new ConfirmedJournal(rows));
      const inbox = host.relay(1, personMail({ attempt: 2 }));
      await settlement(host, inbox);
      const reachedAgent = host.shown(WORDS).length + host.typed.length;
      console.log("S3", line, host.settled(inbox), "reached", reachedAgent, "told", JSON.stringify(host.dispatch.replies.map(({ body }) => body.error ?? body.body)));
      expect(reachedAgent).toBe(1);
    })()
  );
});

describe("ZZ-S4 follows changed on a host that confirms nothing", () => {
  test.each([
    ["CONTROL the same host again", false],
    ["a host that confirms", true],
  ] as const)("then %s: they stay changed", async (_, confirms) =>
    await inRow(async () => {
      const [a, b] = ["notifications.team.alpha", "notifications.team.beta"] as const;
      const now = Date.now();
      const rows = [
        ...shownByEarlierBuild(sessionMail("history"), now - 2 * HOUR),
        earlierRow("custom", { customType: "envoy-replay-state", data: { topics: [a] } }, now - 2 * HOUR),
      ];
      const journal = new ConfirmedJournal(rows);
      const first = await bootRecordedHost(`zz-s4-${confirms}`, journal, {
        tellsSaves: false,
        followedAtListener: [RECORDED_AGENT, a],
      });
      const before = first.registrations.at(-1)?.topics;
      await first.follow(b);
      await unfollow(first, a);
      await settle();
      const kept = journal.reopened("all").rows;
      await first.kill();
      const next = new ConfirmedJournal(
        kept
      );
      const back = await bootRecordedHost(`zz-s4-back-${confirms}`, next, {
        tellsSaves: confirms,
        followedAtListener: [RECORDED_AGENT],
      });
      await settle();
      const topics = back.registrations.at(-1)?.topics ?? [];
      console.log("S4", confirms, "before", JSON.stringify(before), "back", JSON.stringify(topics));
      expect(topics).toContain(b);
      expect(topics).not.toContain(a);
    })()
  );
});
