import { expect, test } from "bun:test";
import {
  bootRecordedHost,
  ConfirmedJournal,
  RECORDED_SESSION,
  sessionMail,
} from "../test/confirmed-host";
import { inRow } from "../test/listener-stand-in";
import { settlement, useRecordedRows } from "../test/recorded-rows";
import { resolveSubagentTopicRelay } from "./envoy-session";

useRecordedRows();

// A subagent that loaded the plugin again refuses with the class of its own copy of the module,
// so this test loads a second copy of it.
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
