import { test } from "bun:test";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { until } from "@legion/test-fixtures/wait";
import { bootRecordedHost, ConfirmedJournal, earlierRow, personMail, RECORDED_AGENT, RECORDED_MESSAGE, RECORDED_SESSION, sessionMail } from "../test/confirmed-host";
import { rowProbe, settle } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { bringTo, comeBack, HOUR, passStopLimit, PICTURED, reached, recorded, service, settlement, shownByEarlierBuild, typedRows, useRecordedRows, WORDS } from "../test/recorded-rows";
useRecordedRows();
const MAY = "This may be a repeat";
const safe = (f: () => unknown) => { try { return f(); } catch (e) { return `(${String(e).slice(0, 70)})`; } };
const say = (...a: unknown[]) => console.log("D7", ...a.map((x) => (typeof x === "string" ? x : JSON.stringify(x))));

for (const place of ["queued by Oh My Pi", "not yet handed to Oh My Pi"] as const)
  test(`D1 Stop while the earlier attempt is read, first process: ${place}`, inRow(async () => {
    const raw = place === "queued by Oh My Pi" ? personMail() : personMail({ body: PICTURED });
    const first = await bootRecordedHost(`d1-${place.length}`, new ConfirmedJournal(), { dispatch: service() });
    await first.startTurn();
    const { letGo } = await bringTo(place, first, 1, raw, RECORDED_MESSAGE);
    say("D1", place, "typed in the first process", first.typed.length);
    const host = await comeBack("the process is killed", first, `d1-back-${place.length}`, letGo);
    const asking = Promise.withResolvers<void>();
    host.dispatch.readsWaitFor = asking.promise;
    await host.startTurn();
    const inbox = host.relay(1, raw, { delivered: 2 });
    await until("Dispatch to be asked", rowProbe(() => host.dispatch.reads.length > 0));
    const withdrawn = await host.pressStop();
    await host.abortTurn();
    passStopLimit(); await settle();
    say("D1", place, "during the read", { named: withdrawn(), rec: safe(() => recorded(host.journal())), replies: host.dispatch.replies.map(({ body }) => body), settled: host.settled(inbox) });
    asking.resolve(); await settle(); await host.beat(); await settle();
    say("D1", place, "after the read", { named: withdrawn(), rec: safe(() => recorded(host.journal())), replies: host.dispatch.replies.map(({ body }) => body), settled: host.settled(inbox), reached: reached(host) });
  }));

async function unsavedCard(label: string, raw: string) {
  const refusing = new RecordedDispatch();
  refusing.stores(raw);
  const answer = refusing.answer.bind(refusing);
  refusing.answer = (url, init) => /\/deliveries\/\d+\/(?:accept|state)$/.test(url.pathname) ? Response.json({ code: "FORBIDDEN", error: "not yet" }, { status: 403 }) : answer(url, init);
  const journal = new ConfirmedJournal();
  const a = await bootRecordedHost(label, journal, { dispatch: refusing });
  journal.hold((row) => row.type === "custom_message");
  a.relay(1, raw);
  await until("card save", rowProbe(() => journal.waiting().length > 0));
  const kept = journal.reopened();
  await a.kill();
  return { kept, refusing };
}

for (const mode of ["steer", "aside"] as const)
  test(`D2 a Retry in mode ${mode} after a card that was not saved`, inRow(async () => {
    const { kept } = await unsavedCard(`d2-${mode}`, personMail());
    const dispatch = new RecordedDispatch();
    const raw = personMail({ attempt: 2, mode });
    dispatch.stores(raw);
    const b: any = await bootRecordedHost(`d2b-${mode}`, kept, { dispatch });
    const box = b.relay(2, raw);
    await settle(); await b.beat(); await settle();
    say("D2", mode, { settled: b.settled(box), typed: b.typed, typedRows: typedRows(kept).length, shown: b.shown(WORDS).length, withLine: b.shown(MAY).length, typedWithLine: JSON.stringify(b.typed).includes(MAY), rowsWithLine: JSON.stringify(kept.rows).includes(MAY) });
  }));

for (const reply of ["refused", "taken"] as const)
  test(`D3 a Stop whose word is ${reply}, then other mail`, inRow(async () => {
    const { kept, refusing } = await unsavedCard(`d3-${reply}`, personMail());
    const dispatch = new RecordedDispatch(refusing);
    if (reply === "refused") dispatch.refusesReplies = { status: 403, code: "FORBIDDEN" };
    const reading = Promise.withResolvers<void>();
    dispatch.readsWaitFor = reading.promise;
    const b = await bootRecordedHost(`d3b-${reply}`, kept, { dispatch });
    await b.startTurn();
    const box = b.relay(1, personMail(), { delivered: 2 });
    await until("the read", rowProbe(() => dispatch.reads.length > 0));
    const withdrawn = await b.pressStop();
    await b.abortTurn();
    passStopLimit(); await settle();
    reading.resolve(); await settle();
    const later = b.relay(5, sessionMail("later mail"));
    await settle();
    say("D3", reply, "after later mail", { named: withdrawn(), stoppedReplies: dispatch.replies.length, box: b.settled(box), later: b.settled(later), laterShown: b.shown("words later mail").length, inPi: b.queuedCards() });
    for (let i = 0; i < 4; i++) { await b.beat(); passStopLimit(); await settle(); }
    await b.startTurn(); await b.step(); await b.endTurn(); await settle(); await b.beat(); await settle();
    say("D3", reply, "four beats and a turn later", { box: b.settled(box), later: b.settled(later), laterShown: b.shown("words later mail").length, rec: safe(() => recorded(b.journal())) });
    if (reply === "refused") {
      dispatch.refusesReplies = undefined;
      await b.beat(); await settle(); await b.beat(); await settle();
      say("D3", reply, "once Dispatch answers", { box: b.settled(box), later: b.settled(later), laterShown: b.shown("words later mail").length, rec: safe(() => recorded(b.journal())) });
    }
  }));

for (const kind of ["fork with this build's parent", "no foreign records"] as const)
  test(`D6 a card that the older release wrote in the fork: ${kind}`, inRow(async () => {
    const rows: any[] = [];
    if (kind === "fork with this build's parent") {
      const parent = new ConfirmedJournal([], "ses_the_parent");
      const p = await bootRecordedHost("d6-parent", new ConfirmedJournal(), {});
      await settlement(p, p.relay(1, sessionMail("in the parent")));
      const text = JSON.stringify(p.journal().reopened("all").rows).replaceAll(RECORDED_SESSION, "ses_the_parent");
      rows.push(...JSON.parse(text));
      await p.kill();
      void parent;
    }
    const mail = sessionMail("in the fork by the older release");
    rows.push(earlierRow("custom", { customType: "envoy-consumer-state", data: { session_id: RECORDED_SESSION, follows: {} } }, Date.now() - HOUR));
    rows.push(...shownByEarlierBuild(mail, Date.now() - HOUR));
    const b = await bootRecordedHost(`d6-${kind.length}`, new ConfirmedJournal(rows), { followedAtListener: [RECORDED_AGENT] });
    const box = b.relay(7, mail, { delivered: 2 });
    await settlement(b, box);
    say("D6", kind, { settled: b.settled(box), shownAgain: b.shown("in the fork by the older").length });
  }));
