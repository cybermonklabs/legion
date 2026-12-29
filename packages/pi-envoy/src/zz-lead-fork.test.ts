import { describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import { bootRecordedHost, ConfirmedJournal, earlierRow, RECORDED_AGENT, RECORDED_SESSION, sessionMail } from "../test/confirmed-host";
import { settle, rowProbe } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { HOUR, settlement, shownByEarlierBuild, useRecordedRows } from "../test/recorded-rows";
useRecordedRows();
const A = "notifications.team.alpha", B = "notifications.team.beta";
const forkOf = (j: ConfirmedJournal, id: string) => new ConfirmedJournal(JSON.parse(JSON.stringify(j.reopened("all").rows)), id);
describe("fork", () => {
  test.each([["no older entries", false, false], ["older entries that follow alpha", true, false], ["new process, no older", false, true], ["new process, older", true, true]] as const)("%s", async (name, older, restart) =>
    await inRow(async () => {
      const now = Date.now();
      const rows = older ? [...shownByEarlierBuild(sessionMail("history"), now - 2 * HOUR), earlierRow("custom", { customType: "envoy-replay-state", data: { topics: [A] } }, now - 2 * HOUR)] : [];
      const journal = new ConfirmedJournal(rows);
      const host: any = await bootRecordedHost(`fork-${older}-${restart}`, journal, { followedAtListener: [RECORDED_AGENT, ...(older ? [A] : [])] });
      const mail = sessionMail("one");
      await settlement(host, host.relay(1, mail));
      await host.follow(B);
      if (older) await host.unfollow(A);
      await settle();
      console.log(name, "| parent", JSON.stringify(host.registrations.at(-1)));
      const id = "ses_the_fork";
      let forked: any = host;
      const fork = forkOf(journal, id);
      if (restart) { await host.kill(); forked = await bootRecordedHost(`fork-b-${older}`, fork, {}); }
      else await host.switchTo(fork, "fork");
      await settle();
      console.log(name, "| fork", JSON.stringify(forked.registrations.filter((r: any) => r.session === id).at(-1)));
      const again = JSON.stringify({ ...JSON.parse(mail), topic: `notifications.agent.${id}` });
      const inbox = forked.relay(2, again);
      await settlement(forked, inbox);
      console.log(name, "| same event again in the fork: shown", forked.shown("words one").length, forked.settled(inbox));
    })()
  );
});
