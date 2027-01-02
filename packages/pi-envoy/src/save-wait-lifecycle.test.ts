import { expect, test } from "bun:test";
import { digestOfWords, type HandledIdentity } from "@legion/envoy-client/host/identity";
import { hostRecordsFromEntry } from "@legion/pi-shared/dispatch-user-turn";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import { until } from "@legion/test-fixtures/wait";
import {
  bootRecordedHost,
  ConfirmedJournal,
  RECORDED_SESSION,
  sessionMail,
} from "../test/confirmed-host";
import { rowProbe, settle, useExtensionHarness } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { completionsIn } from "../test/stored-records";
import { createEntryRecords } from "./host-records";

useExtensionHarness();

for (const end of ["close", "/new"] as const) {
  test(
    `save wait: ${end} before the record is saved leaves the frame open and redelivery finds the saved line`,
    inRow(async () => {
      const journal = new ConfirmedJournal();
      const host = await bootRecordedHost(`save-wait-${end.length}`, journal);
      journal.hold((row) =>
        (hostRecordsFromEntry(row) ?? []).some((record) =>
          Bun.deepMatch({ kind: "completion" }, record)
        )
      );
      const raw = sessionMail("line-before-close");
      const inbox = host.give(1, raw);
      await until(
        "the completion to wait for its store",
        rowProbe(() => journal.waiting().some((row) => row.type === "custom"))
      );
      expect(host.settled(inbox)).toEqual([]);
      expect(host.shown("words line-before-close")).toHaveLength(1);
      const stored = journal.reopened();
      expect(stored.cards("words line-before-close")).toHaveLength(1);
      expect(completionsIn(stored.rows)).toEqual([]);

      if (end === "close") await host.kill();
      else await host.switchTo(new ConfirmedJournal([], "ses_during_new"), "new");
      await until(
        "the old frame to be returned rather than acknowledged",
        rowProbe(() => host.settled(inbox).length > 0)
      );
      expect(host.settled(inbox)).toEqual(["nak"]);

      let resumed = host;
      if (end === "close") {
        resumed = await bootRecordedHost("save-wait-resumed", stored, { dispatch: host.dispatch });
      } else {
        await host.switchTo(stored, "resume");
      }
      const shownBefore = resumed.shown("words line-before-close").length;
      const again = resumed.give(1, raw, { givenAgain: true });
      await until(
        "redelivery to find the saved conversation line",
        rowProbe(() => resumed.settled(again).length > 0)
      );
      expect(resumed.settled(again)).toEqual(["done"]);
      expect(resumed.shown("words line-before-close")).toHaveLength(shownBefore);
      expect(stored.cards("words line-before-close")).toHaveLength(1);
      expect(
        completionsIn(stored.reopened().rows)
          .filter(({ identity }) => identity.eventId === "evt-line-before-close")
          .map(({ outcome }) => outcome.kind)
      ).toEqual(["conversation"]);
    })
  );
}

test(
  "save wait: a yes for a new session does not confirm the old session's copied line",
  inRow(async () => {
    const first = new ConfirmedJournal();
    let journal = first;
    const asked = Promise.withResolvers<void>();
    const answer = Promise.withResolvers<void>();
    const manager: SessionContext["sessionManager"] = {
      ensureOnDisk: async () => undefined,
      getSessionId: () => journal.sessionId,
      getSessionFile: () => `/sessions/${journal.sessionId}.jsonl`,
      getEntries: () => journal.rows,
      getLeafId: () => journal.rows.at(-1)?.id ?? null,
      flushSyncThenConfirm: () => {
        asked.resolve();
        return answer.promise;
      },
    };
    const identity: HandledIdentity = {
      sessionId: RECORDED_SESSION,
      source: "agent",
      sender: "ses_sender",
      eventId: "evt-new-session",
      wordsDigest: digestOfWords("the old session's words"),
    };
    first.append("custom_message", {
      customType: "envoy-message",
      content: "the old session's words",
      display: true,
      details: { envoyIdentity: identity },
    });
    const records = createEntryRecords({ appendEntry: () => undefined }, manager);
    const found = await records.store.findRow(records.binding, identity);
    expect(found.kind).toBe("found");
    if (found.kind !== "found") throw new Error("the old session did not list its line");
    const pending = records.store.confirmRow(records.binding, found.value);
    await asked.promise;
    expect(first.reopened().cards("the old session's words")).toEqual([]);
    journal = new ConfirmedJournal(structuredClone(first.rows), "ses_after_delete");
    answer.resolve();
    expect((await pending).kind).toBe("unavailable");
    expect(first.reopened().cards("the old session's words")).toEqual([]);
    expect(journal.reopened().cards("the old session's words")).toHaveLength(1);
  })
);

test(
  "save wait: a rejected completion is asked again without hiding or failing the message, then answered once",
  inRow(async () => {
    const journal = new ConfirmedJournal();
    const host = await bootRecordedHost("save-wait-refused", journal);
    journal.fail(new Error("PostgreSQL session lease check timed out"), (row) =>
      (hostRecordsFromEntry(row) ?? []).some((record) =>
        Bun.deepMatch({ kind: "completion" }, record)
      )
    );
    const inbox = host.give(1, sessionMail("passing-refusal"));
    await until(
      "the refused save to be asked again",
      rowProbe(() => journal.refusals() >= 2 || host.settled(inbox).length > 0)
    );
    expect(host.settled(inbox)).toEqual([]);
    expect(host.shown("words passing-refusal")).toHaveLength(1);
    expect(journal.cards("words passing-refusal")).toHaveLength(1);
    expect(completionsIn(journal.reopened().rows)).toEqual([]);
    expect(
      completionsIn(journal.rows)
        .filter(({ identity }) => identity.eventId === "evt-passing-refusal")
        .map(({ outcome }) => outcome.kind)
    ).toEqual(["conversation"]);

    journal.fail(undefined);
    await until(
      "a later save to acknowledge the frame",
      rowProbe(() => host.settled(inbox).length > 0)
    );
    await settle();
    expect(host.settled(inbox)).toEqual(["done"]);
    expect(host.shown("words passing-refusal")).toHaveLength(1);
    expect(journal.reopened().cards("words passing-refusal")).toHaveLength(1);
    expect(
      completionsIn(journal.reopened().rows)
        .filter(({ identity }) => identity.eventId === "evt-passing-refusal")
        .map(({ outcome }) => outcome.kind)
    ).toEqual(["conversation"]);
  })
);
