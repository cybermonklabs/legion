// run.sh's rollback mode: the release before serves again on the migrated database, alone and
// beside this build, and settles this build's record rows unpublished inside a window the
// announcements open (rbWindow). await-holder waits for another process to take the outbox, which
// run.sh arranges between the phases.
import { frames } from "../driver/bus";
import { iso, sleep } from "../driver/clock";
import { outboxHolder, recordRows, sql, sqlJson } from "../driver/db";
import { asDaemon, type Json, signIn } from "../driver/http";
import { options } from "../driver/options";
import { recordTypes } from "../driver/records";
import { check, note } from "../driver/report";
import { loadState, saveState, sessions } from "../driver/state";
import { identity, makeProject, newIssue } from "../driver/writes";

export async function rbSeed(): Promise<void> {
  sessions.alice = await signIn("alice");
  await makeProject("A rollback");
  const key = await newIssue("Written across a rollback");
  const write = await asDaemon("PUT", `/api/v1/issues/${key}/steps/${crypto.randomUUID()}`, {
    ...identity(1, "implementer", "implementation"),
    agent: "a",
    started_at: iso(),
  });
  check("this build, serving alone, takes a step write", write.status === 200, write.status);
  saveState({ key });
}

export async function rbOld(): Promise<void> {
  sessions.alice = await signIn("alice");
  const state = loadState();
  const cursor = Number(await sql("select coalesce(max(id), 0) from events"));
  const write = await asDaemon("PUT", `/api/v1/issues/${state.key}/steps/${crypto.randomUUID()}`, {
    ...identity(2, "tester", "testing"),
    agent: "t",
    started_at: iso(),
  });
  const rows = await recordRows(cursor);
  check(
    "the release before starts on the migrated database and writes a step with no record",
    write.status === 200 && rows.length === 0,
    { rows: rows.length, status: write.status }
  );
  state.prev_holder_b3 = await outboxHolder();
  saveState(state);
}

export async function awaitHolder(): Promise<void> {
  const not = options.not;
  let holder = "";
  for (let i = 0; i < 60; i++) {
    holder = await outboxHolder();
    if (holder !== "" && holder !== not) break;
    await sleep(500);
  }
  const state = loadState();
  state.holder = holder;
  saveState(state);
  check(
    `another process takes the outbox from ${not || "nobody"}`,
    holder !== "" && holder !== not,
    holder
  );
}

export async function rbBoth(): Promise<void> {
  sessions.alice = await signIn("alice");
  const state = loadState();
  const cursor = Number(await sql("select coalesce(max(id), 0) from events"));
  for (let i = 0; i < 3; i++) {
    const write = await asDaemon(
      "PUT",
      `/api/v1/issues/${state.key}/steps/${crypto.randomUUID()}`,
      { ...identity(3 + i, "reviewer", "review"), agent: "r", started_at: iso() }
    );
    check(
      `step write ${i + 1} through this build, while the release before holds the outbox, lands`,
      write.status === 200,
      write.status
    );
  }
  await sleep(6000);
  const rows = await recordRows(cursor);
  const unpublished = rows.filter(
    (row) => row.published_at != null && !frames().some((frame) => frame.event.id === row.id)
  );
  note(
    `record rows: ${rows.map((row) => `${row.id} created ${row.created_at} published_at=${row.published_at ? "set" : "null"}`).join("; ")}`
  );
  check(
    "the release before settles this build's record rows unpublished",
    rows.length === 3 && unpublished.length === 3,
    { rows: rows.length, unpublished: unpublished.length }
  );
  state.unpublished = unpublished.map((row) => ({ created_at: row.created_at, id: row.id }));
  state.announcements_before_b4 = Number(
    await sql("select coalesce(max(seq), 0) from server_build_announcements")
  );
  saveState(state);
}

// rbWindow holds each record row the release before settled unpublished to the windows the rows of
// server_build_announcements open, which a reader that copies the records reads to know which
// writes have no event: each announcement of a build that publishes neither event opens a window
// at the announced_at of the announcement before it, less 10 minutes, and the next announcement
// whose emits holds both closes it, at the later of its announced_at and published_at, plus 10
// minutes; a window no such announcement closes stays open. It waits first for the release before,
// now serving alone, to be announced.
export async function rbWindow(): Promise<void> {
  const state = loadState();
  const margin = 600_000;
  const both = (row: Json) =>
    Array.isArray(row.emits) && recordTypes.every((type) => row.emits.includes(type));
  const neither = (row: Json) =>
    !Array.isArray(row.emits) || !recordTypes.some((type) => row.emits.includes(type));
  const time = (value: unknown) => Date.parse(String(value ?? ""));
  const seenBefore = Number(state.announcements_before_b4 ?? 0);
  let announcements: Json[] = [];
  for (let i = 0; i < 90; i++) {
    announcements = await sqlJson(`select * from server_build_announcements order by seq`);
    if (
      announcements.some(
        (row) => Number(row.seq) > seenBefore && neither(row) && row.published_at != null
      )
    )
      break;
    await sleep(1000);
  }
  note(
    `announcements: ${announcements.map((row) => `#${row.seq} ${String(row.commit).slice(0, 11)} emits=${JSON.stringify(row.emits)} at ${row.announced_at}`).join("; ")}`
  );
  check(
    "the release before, serving alone after the rollback, is announced",
    announcements.some(
      (row) => Number(row.seq) > seenBefore && neither(row) && row.published_at != null
    ),
    {
      after_seq: seenBefore,
    }
  );
  const windows: { opens: number; closes: number; by: number }[] = [];
  announcements.forEach((row, index) => {
    if (!neither(row) || index === 0) return;
    const opens = time(announcements[index - 1].announced_at) - margin;
    const closing = announcements.slice(index + 1).find(both);
    const closes = closing
      ? Math.max(time(closing.announced_at), time(closing.published_at)) + margin
      : Number.POSITIVE_INFINITY;
    windows.push({ by: Number(row.seq), closes, opens });
  });
  note(
    `windows: ${windows.map((window) => `#${window.by}: ${new Date(window.opens).toISOString()} to ${Number.isFinite(window.closes) ? new Date(window.closes).toISOString() : "open"}`).join("; ")}`
  );
  const outside = (state.unpublished ?? []).filter(
    (row: Json) =>
      !windows.some(
        (window) => window.opens <= time(row.created_at) && time(row.created_at) < window.closes
      )
  );
  check(
    "every record row the release before settled unpublished falls inside one of the announcements' windows",
    (state.unpublished ?? []).length > 0 && outside.length === 0,
    {
      outside,
      rows: (state.unpublished ?? []).length,
      windows: windows.length,
    }
  );
}
