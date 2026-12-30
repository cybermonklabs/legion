import { afterEach, test } from "bun:test";
import { envoyPluginInterface } from "@legion/pi-shared/interface";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { until } from "@legion/test-fixtures/wait";
import { bootRecordedHost, ConfirmedJournal, personMail, RECORDED_MESSAGE, sessionMail } from "../test/confirmed-host";
import { rowProbe, settle } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { bringTo, comeBack, passStopLimit, recorded, service, typedRows, useRecordedRows, WORDS } from "../test/recorded-rows";
useRecordedRows();
afterEach(() => { envoyPluginInterface().roleClaim.controllerProcess = false; });
const safe = (f: () => unknown) => { try { return f(); } catch (e) { return `(${String(e).slice(0, 70)})`; } };
const say = (...a: unknown[]) => console.log("C8", ...a.map((x) => (typeof x === "string" ? x : JSON.stringify(x))));

async function before(kind: string, label: string) {
  const raw = personMail();
  if (kind === "no earlier attempt") { const d = new RecordedDispatch(); d.stores(raw); return { kept: new ConfirmedJournal(), from: d }; }
  const first = kind === "accepted earlier" ? service() : new RecordedDispatch();
  first.stores(raw);
  if (kind === "accepted earlier") {
    const a = await bootRecordedHost(label, new ConfirmedJournal(), { dispatch: first });
    await a.startTurn();
    await bringTo("queued by Oh My Pi", a as never, 1, raw, RECORDED_MESSAGE);
    const kept = a.journal().reopened();
    await a.kill();
    return { kept, from: first };
  }
  const answer = first.answer.bind(first);
  first.answer = (url, init) => /\/deliveries\/\d+\/(?:accept|state)$/.test(url.pathname) ? Response.json({ code: "FORBIDDEN", error: "not yet" }, { status: 403 }) : answer(url, init);
  const journal = new ConfirmedJournal();
  const a = await bootRecordedHost(label, journal, { dispatch: first });
  journal.hold((row) => row.type === "custom_message");
  a.relay(1, raw);
  await until("card save", rowProbe(() => journal.waiting().length > 0));
  const kept = journal.reopened();
  await a.kill();
  return { kept, from: first };
}

let n = 0;
for (const isController of [true, false])
  for (const kind of ["accepted earlier", "unsaved card", "no earlier attempt"])
    for (const reply of ["refused", "taken"] as const)
      test(`${isController ? "controller" : "other session"} | ${kind} | ${reply}`, inRow(async () => {
        const name = `${isController ? "controller" : "other session"} | ${kind} | ${reply} |`;
        n += 1;
        const { kept, from } = await before(kind, `c8-${n}`);
        const dispatch = new RecordedDispatch(from);
        if (reply === "refused") dispatch.refusesReplies = { status: 403, code: "FORBIDDEN" };
        const reading = Promise.withResolvers<void>();
        dispatch.readsWaitFor = reading.promise;
        const b = await bootRecordedHost(`c8-back-${n}`, kept, { dispatch });
        envoyPluginInterface().roleClaim.controllerProcess = isController;
        await b.startTurn();
        const box = b.relay(1, personMail(), { delivered: 2 });
        for (let i = 0; i < 40 && dispatch.reads.length === 0; i += 1) await settle();
        const asked = dispatch.reads.length;
        const withdrawn = await b.pressStop();
        await b.abortTurn();
        passStopLimit(); await settle(); passStopLimit(); await settle();
        reading.resolve(); await settle();
        const later = b.relay(5, sessionMail("later mail"));
        await settle();
        for (let i = 0; i < 4; i += 1) { await b.beat(); passStopLimit(); await settle(); }
        await b.startTurn(); await b.step(); await b.endTurn(); await settle(); await b.beat(); await settle();
        const state = () => ({ asked, named: withdrawn(), box: b.settled(box), later: b.settled(later), laterShown: b.shown("words later mail").length, rec: safe(() => recorded(b.journal())), told: dispatch.replies.length, shown: b.shown(WORDS).length, typedRows: typedRows(kept).length });
        say(name, "after four beats and a turn", state());
        if (reply === "refused") {
          dispatch.refusesReplies = undefined;
          await b.beat(); await settle(); await b.beat(); await settle();
          say(name, "once Dispatch answers", state());
        }
        envoyPluginInterface().roleClaim.controllerProcess = false;
      }));
