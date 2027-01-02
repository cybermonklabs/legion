import { beforeEach, describe, expect, onTestFinished, setSystemTime, spyOn, test } from "bun:test";
import { systemClock } from "@legion/envoy-client/native/clock";
import { bootRecordedHost, ConfirmedJournal, RECORDED_SESSION, sessionMail } from "../test/confirmed-host";
import { settle } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { start, useNativePath } from "../test/native-rows";
import { MINUTE, settlement, useRecordedRows } from "../test/recorded-rows";
import { StandInEnvoy } from "../test/stand-in-envoy";
import { followsIn, lastAskIn, removalsIn } from "../test/stored-records";

useRecordedRows();
const ISSUE = "notifications.dispatch.issue.ACME-7";
const TOPIC = `${ISSUE}.>`;
const FORMS = [ISSUE, TOPIC];
const by = { kind: "user", id: "alice" };
const notice = (id: string, askedAt: number) =>
  sessionMail("r", {
    event_id: id, source: "dispatch", dedupe_key: id, source_event_id: id.replace(/\D/g, ""),
    payload: JSON.stringify({ issue_key: "ACME-7", type: "subscription.removed", created_at: new Date(askedAt).toISOString(), actor: by, notify: true, payload: { session_id: RECORDED_SESSION, by, topics: [TOPIC] } }),
  });
describe.each(["native", "relay"] as const)("%s", (path) => {
  if (path === "native") useNativePath();
  beforeEach(() => {
    const clock = spyOn(systemClock, "now").mockImplementation(() => Date.now());
    onTestFinished(() => { clock.mockRestore(); setSystemTime(); });
  });
  const begin = async (label: string, journal = new ConfirmedJournal()) =>
    path === "relay" ? { host: await bootRecordedHost(label, journal, {}), envoy: undefined } : await start(label, new StandInEnvoy(), {}, journal);
  const give = async ({ host, envoy }: Awaited<ReturnType<typeof begin>>, seq: number, raw: string) => {
    if (envoy === undefined) await settlement(host, host.relay(seq, raw));
    else expect(await envoy.library.give(`m-${seq}`, raw)).toBe("handled");
    await settle();
  };
  for (const unconfirmed of [true, false])
    for (const [offset, by] of [["older", -MINUTE], ["1s-after", 1000], ["minute-after", MINUTE]] as const)
      test(`${offset} unconfirmed=${unconfirmed}`, inRow(async () => {
        const now = Date.now();
        const label = `zz-${path}-${offset}-${unconfirmed}`;
        const first = await begin(label);
        await first.host.follow(TOPIC);
        await settle();
        await give(first, 1, notice("dispatch-6", now + 10_000));
        setSystemTime(new Date(now + 5 * MINUTE));
        await first.host.follow(TOPIC);
        await settle();
        const all = first.host.journal().reopened("all");
        await first.host.kill();
        const kept = unconfirmed
          ? new ConfirmedJournal(all.rows.filter((row) => removalsIn([row]).every(({ state }) => state === "taken-out")))
          : all;
        setSystemTime(new Date(now + 15 * MINUTE));
        const again = await begin(`${label}-again`, kept.reopened("all"));
        await settle();
        const before = followsIn(again.host.journal().rows)?.topics.filter((t) => FORMS.includes(t)).length;
        const states = removalsIn(kept.rows).map(({ state }) => state).join();
        await give(again, 2, notice("dispatch-7", now + 5 * MINUTE + by));
        const after = followsIn(again.host.journal().rows)?.topics.filter((t) => FORMS.includes(t)).length;
        console.log(path, offset, `unconfirmed=${unconfirmed}`, `states=${states}`, `ask=${(lastAskIn(kept.rows, TOPIC) ?? 0) - now}`, `before=${before}`, `after=${after}`);
      }));
});
