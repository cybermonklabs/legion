// run.sh's roll mode: the release before holds the outbox while this build serves beside it and
// writes records, and once the release before stops this build holds it and is announced.
import { frames, framesOf } from "../driver/bus";
import { iso, sleep } from "../driver/clock";
import { outboxHolder, recordRows, sql, sqlJson } from "../driver/db";
import { asDaemon, type Json, req, signIn } from "../driver/http";
import { recordSubject, recordTypes } from "../driver/records";
import { check, note } from "../driver/report";
import { loadState, saveState, sessions } from "../driver/state";
import { identity, makeProject, newIssue } from "../driver/writes";

export async function rollSeed(): Promise<void> {
  sessions.alice = await signIn("alice");
  await makeProject("A roll");
  const key = await newIssue("Written while the release before publishes");
  const holder = await outboxHolder();
  check("the release before, serving alone, holds the outbox", holder !== "", holder);
  saveState({ key, prev_holder: holder });
}

export async function rollOld(): Promise<void> {
  sessions.alice = await signIn("alice");
  sessions.bob = await signIn("bob");
  const state = loadState();
  const key = state.key;
  const holder = await outboxHolder();
  check(
    "while both serve, the release before still holds the outbox",
    holder === state.prev_holder,
    { holder, prev: state.prev_holder }
  );
  const cursor = Number(await sql("select coalesce(max(id), 0) from events"));
  const planId = crypto.randomUUID();
  const writes = [
    await asDaemon("PUT", `/api/v1/issues/${key}/plans/${planId}`, {
      generation: 1,
      source: "default",
      tasks: [{ id: "default", needs: [], steps: ["implementer"] }],
    }),
    await asDaemon("PUT", `/api/v1/issues/${key}/steps/${crypto.randomUUID()}`, {
      ...identity(1, "implementer", "implementation"),
      agent: "a",
      started_at: iso(),
    }),
  ];
  const message = await req(
    "POST",
    `/api/v1/issues/${key}/messages`,
    { cookie: sessions.bob },
    { body: "bob, while the release before publishes" }
  );
  await sleep(6000);
  const rows = await recordRows(cursor);
  const published = rows.filter((row) => frames().some((frame) => frame.event.id === row.id));
  const settled = rows.filter((row) => row.published_at != null);
  const messageId = message.json?.event?.id ?? message.json?.event_id;
  const messageFrames = frames().filter(
    (frame) => frame.event.type === "message.created" && frame.subject.includes(`.${key}.`)
  );
  note(
    `record rows written through this build: ${rows.map((row) => `${row.id}:${row.type} published_at=${row.published_at ? "set" : "null"} destinations=${JSON.stringify(row.published_destinations)}`).join("; ")}`
  );
  check(
    "the record writes, made through this build, land",
    writes.every((write) => write.status === 200) && rows.length === 2,
    { rows: rows.length, statuses: writes.map((write) => write.status) }
  );
  check(
    "the release before's outbox settles the record rows and publishes none of them",
    rows.length > 0 && settled.length === rows.length && published.length === 0,
    {
      published: published.map((row) => row.id),
      rows: rows.length,
      settled: settled.length,
    }
  );
  check(
    "other events keep publishing: bob's message reaches the bus",
    message.status < 300 && messageFrames.length > 0,
    { frames: messageFrames.length, message: message.status, messageId }
  );
  state.settled_unpublished = rows
    .filter((row) => row.published_at != null && !published.includes(row))
    .map((row) => ({ created_at: row.created_at, id: row.id }));
  saveState(state);
}

export async function rollNew(): Promise<void> {
  sessions.alice = await signIn("alice");
  const state = loadState();
  const key = state.key;
  let holder = "";
  for (let i = 0; i < 60 && (holder === "" || holder === state.prev_holder); i++) {
    await sleep(500);
    holder = await outboxHolder();
  }
  check(
    "once the release before stops, this build holds the outbox",
    holder !== "" && holder !== state.prev_holder,
    { holder, prev: state.prev_holder }
  );
  const cursor = Number(await sql("select coalesce(max(id), 0) from events"));
  const write = await asDaemon("PUT", `/api/v1/issues/${key}/steps/${crypto.randomUUID()}`, {
    ...identity(2, "tester", "testing"),
    agent: "t",
    started_at: iso(),
  });
  const rows = await recordRows(cursor);
  const copies = rows.length ? await framesOf(rows[0].id, 1) : [];
  check(
    "a later record publishes on the record family",
    write.status === 200 &&
      rows.length === 1 &&
      copies.length === 1 &&
      copies[0].subject === recordSubject(key, "step.recorded"),
    {
      rows: rows.length,
      status: write.status,
      subjects: copies.map((frame) => frame.subject),
    }
  );
  // This build announces only once the release before has left the live set, and every record
  // the release before settled was written before that announcement.
  let announced: Json | undefined;
  for (let i = 0; i < 90 && announced?.published_at == null; i++) {
    const rowsNow = await sqlJson(`select * from server_build_announcements order by seq`);
    announced = rowsNow
      .filter(
        (row) => Array.isArray(row.emits) && recordTypes.every((type) => row.emits.includes(type))
      )
      .pop();
    if (announced?.published_at != null) break;
    await sleep(1000);
  }
  const announcedAt = Date.parse(announced?.announced_at ?? announced?.created_at ?? "");
  const stoppedAt = Date.parse(state.prev_stopped_at ?? "");
  note(
    `announcement ${JSON.stringify({ announced_at: announced?.announced_at, commit: announced?.commit, emits: announced?.emits, seq: announced?.seq })}; the release before stopped at ${state.prev_stopped_at}`
  );
  check(
    "this build's announcement comes after the release before stopped, within the live window",
    Number.isFinite(announcedAt) &&
      Number.isFinite(stoppedAt) &&
      announcedAt >= stoppedAt - 1000 &&
      announcedAt - stoppedAt <= 60_000,
    {
      announced_at: announced?.announced_at,
      stopped_at: state.prev_stopped_at,
    }
  );
  const late = (state.settled_unpublished ?? []).filter(
    (row: Json) => Date.parse(row.created_at) >= announcedAt
  );
  check(
    "every record row the release before settled unpublished was written before the announcement",
    (state.settled_unpublished ?? []).length > 0 && late.length === 0,
    {
      late,
      settled: (state.settled_unpublished ?? []).length,
    }
  );
}
