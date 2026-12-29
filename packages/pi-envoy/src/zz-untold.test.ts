import { test } from "bun:test";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { until } from "@legion/test-fixtures/wait";
import { bootRecordedHost, ConfirmedJournal, personMail, sessionMail } from "../test/confirmed-host";
import { rowProbe, settle } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { passStopLimit, recorded, useRecordedRows } from "../test/recorded-rows";
useRecordedRows();
const safe = (f: () => unknown) => { try { return f() ?? null; } catch (e) { return `(${String(e).slice(0, 70)})`; } };
for (const later of ["later mail", "no later mail"] as const) for (const reading of ["read ends after the Stop", "read ends after Dispatch answers"] as const)
  test(`untold ${later}, ${reading}`, inRow(async () => {
    const raw = personMail();
    const refusing = new RecordedDispatch();
    refusing.stores(raw);
    const answer = refusing.answer.bind(refusing);
    refusing.answer = (url, init) => /\/deliveries\/\d+\/(?:accept|state)$/.test(url.pathname) ? Response.json({ code: "FORBIDDEN", error: "not yet" }, { status: 403 }) : answer(url, init);
    const journal = new ConfirmedJournal();
    const a = await bootRecordedHost(`u-${later}-${reading.length}`, journal, { dispatch: refusing });
    journal.hold((row) => row.type === "custom_message");
    a.relay(1, raw);
    await until("card save", rowProbe(() => journal.waiting().length > 0));
    const kept = journal.reopened();
    await a.kill();
    const dispatch = new RecordedDispatch(refusing);
    let refused = 0;
    const real = dispatch.answer.bind(dispatch);
    let isRefusing = true;
    dispatch.answer = (url, init) => {
      if (isRefusing && url.pathname.endsWith("/reply")) { refused += 1; return Response.json({ code: "FORBIDDEN", error: "no" }, { status: 403 }); }
      return real(url, init);
    };
    const read = Promise.withResolvers<void>();
    dispatch.readsWaitFor = read.promise;
    const b = await bootRecordedHost(`ub-${later}-${reading.length}`, kept, { dispatch });
    await b.startTurn();
    const box = b.relay(1, raw, { delivered: 2 });
    await until("the read", rowProbe(() => dispatch.reads.length > 0));
    await b.pressStop(); await b.abortTurn(); passStopLimit(); await settle();
    if (reading === "read ends after the Stop") { read.resolve(); await settle(); }
    const say = (at: string) => console.log("U7", later, "|", reading, "|", at, JSON.stringify({ refused, replies: dispatch.replies.length, box: b.settled(box), rec: safe(() => recorded(b.journal())), stop: b.stopAnswers().length, inPi: b.queuedCards() }));
    say("after the Stop");
    if (later === "later mail") { b.relay(5, sessionMail("later mail")); await settle(); }
    for (let i = 0; i < 3; i++) { await b.beat(); passStopLimit(); await settle(); }
    say("three beats, Dispatch refuses");
    isRefusing = false; read.resolve(); await settle();
    for (let i = 0; i < 3; i++) { await b.beat(); passStopLimit(); await settle(); say(`beat ${i + 1}, Dispatch answers`); }
    await b.startTurn(); await b.endTurn(); await settle(); await b.beat(); await settle();
    say("after a whole turn and a beat");
    const again = b.relay(1, raw, { delivered: 3 });
    await settle(); await b.beat(); passStopLimit(); await settle();
    say("the relay sends it again"); console.log("U7 again", JSON.stringify(b.settled(again)), "shown", b.shown("Where is the dashboard").length);
  }));
