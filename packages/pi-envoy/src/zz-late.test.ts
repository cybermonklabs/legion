import { test } from "bun:test";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { bootRecordedHost, ConfirmedJournal, personMail, RECORDED_MESSAGE } from "../test/confirmed-host";
import { rowProbe, settle } from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { commandWaits, holdRequest, passStopLimit, pictured, recorded, RUNLINE, runsIn, service, typedRows, useRecordedRows, WORDS } from "../test/recorded-rows";
useRecordedRows();
const workDirectory = temporaryDirectories("zz-late-");
const MAY = "This may be a repeat";
const safe = (f: () => unknown) => { try { return f(); } catch (e) { return `(${String(e).slice(0, 70)})`; } };
const say = (...a: unknown[]) => console.log("L9", ...a.map((x) => (typeof x === "string" ? x : JSON.stringify(x))));
let n = 0;

async function accepted(body: string, label: string, cwd: string) {
  const raw = personMail({ body });
  const first = service();
  const a = await bootRecordedHost(label, new ConfirmedJournal(), { cwd, dispatch: first });
  await a.startTurn();
  if (body === RUNLINE) {
    const picture = holdRequest(first, "first-shot");
    a.relay(9, pictured("first-shot"));
    await until("the picture", rowProbe(picture.isAsked));
    a.relay(1, raw);
    await until("the command to wait", rowProbe(() => commandWaits(a.journal())));
  } else {
    a.relay(1, raw);
    await until("the queue", rowProbe(() => a.queued(RECORDED_MESSAGE)));
  }
  const kept = a.journal().reopened();
  const typed = a.typed.length;
  await a.kill();
  return { kept, from: first, raw, typed };
}

for (const body of [WORDS, RUNLINE])
  for (const order of ["mail first", "word first", "word stays refused"] as const)
    test(`L1 ${body} ${order}`, inRow(async () => {
      n += 1;
      const cwd = workDirectory();
      const { kept, from, raw } = await accepted(body, `l1-${n}`, cwd);
      const dispatch = new RecordedDispatch(from);
      dispatch.refusesReplies = { status: 503, code: "UNAVAILABLE" };
      dispatch.silent = true;
      const reading = Promise.withResolvers<void>();
      dispatch.readsWaitFor = reading.promise;
      const b = await bootRecordedHost(`l1b-${n}`, kept, { cwd, dispatch });
      await b.startTurn();
      const box = b.relay(1, raw, { delivered: 2 });
      await until("the read", rowProbe(() => dispatch.reads.length > 0));
      const withdrawn = await b.pressStop();
      await b.abortTurn();
      passStopLimit(); await settle(); passStopLimit(); await settle();
      const stops = b.stopAnswers();
      reading.resolve(); await settle();
      const state = (at: string, inbox: string) => say("L1", body, "|", order, "|", at, { settled: b.settled(inbox), named: withdrawn(), stops: stops.length, runs: runsIn(cwd), typed: b.typed.length, typedRows: typedRows(kept).length, shown: b.shown(body).length, withLine: b.shown(MAY).length, rec: safe(() => recorded(b.journal())), told: dispatch.replies.map(({ body: { error } }) => String(error).slice(0, 60)) });
      state("the read failed", box);
      dispatch.silent = false;
      if (order !== "word stays refused") dispatch.refusesReplies = undefined;
      if (order === "word first") { await b.beat(); await settle(); await b.beat(); await settle(); }
      const again = b.relay(1, raw, { delivered: 3 });
      await settle(); await settle();
      state("sent again", again);
      for (let i = 0; i < 4; i += 1) { await b.beat(); passStopLimit(); await settle(); }
      await b.startTurn(); await b.step(); await b.endTurn(); await settle(); await b.beat(); await settle();
      state("beats and a turn later", again);
    }));

async function unsavedCard(label: string, raw: string, cwd: string) {
  const refusing = new RecordedDispatch();
  refusing.stores(raw);
  const answer = refusing.answer.bind(refusing);
  refusing.answer = (url, init) => /\/deliveries\/\d+\/(?:accept|state)$/.test(url.pathname) ? Response.json({ code: "FORBIDDEN", error: "not yet" }, { status: 403 }) : answer(url, init);
  const journal = new ConfirmedJournal();
  const a = await bootRecordedHost(label, journal, { cwd, dispatch: refusing });
  journal.hold((row) => row.type === "custom_message");
  a.relay(1, raw);
  await until("card save", rowProbe(() => journal.waiting().length > 0));
  const kept = journal.reopened();
  await a.kill();
  return { kept, refusing };
}

for (const body of [WORDS, RUNLINE])
  for (const mode of ["aside", "steer"] as const)
    for (const before of ["an unsaved card", "nothing"])
      test(`L3 ${body} ${mode} ${before}`, inRow(async () => {
        n += 1;
        const cwd = workDirectory();
        const kept = before === "nothing" ? new ConfirmedJournal() : (await unsavedCard(`l3-${n}`, personMail({ body }), cwd)).kept;
        const raw = personMail({ attempt: 2, mode, body });
        const asked = new RecordedDispatch();
        asked.stores(raw);
        const accept = holdRequest(asked, "/deliveries/2/");
        const b = await bootRecordedHost(`l3b-${n}`, kept, { cwd, dispatch: asked });
        b.relay(2, raw);
        await until("the take to be asked", rowProbe(accept.isAsked));
        const left = b.journal().reopened();
        const later = new RecordedDispatch(asked);
        await b.kill();
        const c = await bootRecordedHost(`l3c-${n}`, left, { cwd, dispatch: later });
        const box = c.relay(2, raw, { delivered: 2 });
        await settle(); await c.beat(); await settle();
        say("L3", body, "|", mode, "| after", before, { settled: c.settled(box), accepts: later.accepts, typed: c.typed.map((t: any) => t.text?.slice(0, 60) ?? t), shown: c.shown(body).length, withLine: c.shown(MAY).length, runs: runsIn(cwd) });
      }));

for (const mode of ["aside", "steer"] as const)
  for (const order of [[2, 1], [1, 2]] as const)
    test(`L4 ${mode} ${order}`, inRow(async () => {
      n += 1;
      const cwd = workDirectory();
      const { kept, from, raw, typed } = await accepted(WORDS, `l4-${n}`, cwd);
      const dispatch = new RecordedDispatch(from);
      const retry = personMail({ attempt: 2, mode });
      dispatch.stores(retry);
      const b = await bootRecordedHost(`l4b-${n}`, kept, { cwd, dispatch });
      for (const attempt of order) {
        const box = b.relay(attempt, attempt === 1 ? raw : retry, { delivered: attempt === 1 ? 2 : 1 });
        await settle(); await b.beat(); await settle();
        say("L4", mode, "| order", order.join(","), "| after attempt", String(attempt), { typedBefore: typed, settled: b.settled(box), typed: b.typed.length, shown: b.shown(WORDS).length, withLine: b.shown(MAY).length, accepts: dispatch.accepts });
      }
    }));
