import { test } from "bun:test";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { until } from "@legion/test-fixtures/wait";
import { bootRecordedHost, ConfirmedJournal, personMail, RECORDED_MESSAGE } from "../test/confirmed-host";
import { rowProbe, settle } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { passStopLimit, recorded, typedRows, useRecordedRows, WORDS } from "../test/recorded-rows";
import { attemptsIn } from "../test/stored-records";

useRecordedRows();
const safe = (f: () => unknown) => {
  try {
    return f();
  } catch (e) {
    return `(${String(e).slice(0, 80)})`;
  }
};

for (const kind of ["repeat", "first copy"] as const)
  test(
    `Stop of a typed Retry in Pi's queue, tell held, then a kill: ${kind}`,
    inRow(async () => {
      let journal = new ConfirmedJournal();
      if (kind === "repeat") {
        const refusing = new RecordedDispatch();
        const first = personMail();
        refusing.stores(first);
        const answer = refusing.answer.bind(refusing);
        refusing.answer = (url, init) =>
          /\/deliveries\/\d+\/(?:accept|state)$/.test(url.pathname)
            ? Response.json({ code: "FORBIDDEN", error: "not yet" }, { status: 403 })
            : answer(url, init);
        const a = await bootRecordedHost("gap-a", journal, { dispatch: refusing });
        journal.hold((row) => row.type === "custom_message");
        a.relay(1, first);
        await until("card save", rowProbe(() => journal.waiting().length > 0));
        const kept = journal.reopened();
        await a.kill();
        journal = kept;
      }
      const dispatch = new RecordedDispatch();
      const raw = personMail({ attempt: 2 });
      dispatch.stores(raw);
      const answer = dispatch.answer.bind(dispatch);
      let asked = 0;
      dispatch.answer = (url, init) => {
        if (!url.pathname.endsWith("/reply")) return answer(url, init);
        asked += 1;
        return Promise.withResolvers<Response>().promise;
      };
      const b = await bootRecordedHost(`gap-b-${kind.length}`, journal, { dispatch });
      await b.startTurn();
      const box = b.relay(2, raw);
      await until("typed waits", rowProbe(() => b.queued(RECORDED_MESSAGE)));
      const withdrawn = await b.pressStop();
      await b.abortTurn();
      passStopLimit();
      await settle();
      console.log(
        "GAP", kind, "after Stop",
        JSON.stringify({
          named: withdrawn(),
          asked,
          settled: b.settled(box),
          attempts: attemptsIn(journal.rows),
          rec: safe(() => recorded(journal, 2)),
        })
      );
      if (kind === "repeat") await until("the held tell", rowProbe(() => asked > 0));
      const kept = journal.reopened();
      await b.kill();
      const next = new RecordedDispatch(dispatch);
      const c = await bootRecordedHost(`gap-c-${kind.length}`, kept, { dispatch: next });
      const again = c.relay(2, raw, { delivered: 2 });
      await settle();
      await c.beat();
      await settle();
      console.log(
        "GAP", kind, "after restart",
        JSON.stringify({
          settled: c.settled(again),
          shown: c.shown(WORDS),
          typed: c.typed.length,
          typedRows: typedRows(kept).length,
          rec: safe(() => recorded(kept, 2)),
          replies: next.replies.map(({ body }) => body),
        })
      );
    })
  );
