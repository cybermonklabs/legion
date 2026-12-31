import { expect, test } from "bun:test";
import { mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry, renderEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { createLedger, openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { fileBackend } from "../../../skills/owner-proxy/scripts/lib/ledger-file.ts";

const day = "2026-12-10";
const next = "2026-12-11";
const ref = "dispatch://REC-1/ask/item";
const found = newEntry({
  type: "found",
  kind: "questions",
  item: ref,
  revision: 1,
  mode: "shadow",
  state: "in_progress",
  id: "01ARZ3NDEKTSV4RRFFQ69G5FAV",
  actor: "proxy-writer",
  session: "parent-1",
  arrived: `${day}T23:59:00.000Z`,
  at: `${next}T00:01:00.000Z`,
  found_by: "event",
  event_id: 19,
});
const retry = newEntry({
  id: "01ARZ3NDEKTSV4RRFFQ69G5FAW",
  type: "retry",
  kind: "questions",
  item: ref,
  revision: 1,
  mode: "shadow",
  actor: "proxy-writer",
  session: "judge-1",
  at: `${next}T00:02:00.000Z`,
});
const nextVersion = {
  ...found,
  id: "01ARZ3NDEKTSV4RRFFQ69G5FAX",
  revision: 2,
  arrived: `${next}T00:03:00.000Z`,
  at: `${next}T00:04:00.000Z`,
};
const wake = newEntry({
  type: "wake",
  kind: "proxy",
  actor: "proxy-writer",
  session: "parent-1",
  at: `${next}T01:00:00.000Z`,
});

function tempPath(): string {
  return join(mkdtempSync(join(tmpdir(), "owner-proxy-ledger-")), "record.md");
}

test("a reopened file ledger reads same-millisecond report posting before its refusal", async () => {
  const path = tempPath();
  const posting = newEntry({
    type: "daily_report",
    kind: "proxy",
    day,
    state: "posting",
    destination: "dispatch://REC-1",
    actor: "agent:reporter",
    session: "reporter",
    at: `${day}T03:00:00.123Z`,
    id: "01ARZ3NDEKZZZZZZZZZZZZZZZZ",
  });
  const refused = { ...posting, id: "01ARZ3NDEK0000000000000000", state: "post_refused" };
  await openLedger(path).append(posting);
  await openLedger(path).append(refused);
  expect(await openLedger(path).readDays()).toEqual([posting, refused]);
});

test("open entries keep the append order of the latest same-millisecond item states", async () => {
  const ledger = openLedger(tempPath());
  const other = {
    ...found,
    item: "dispatch://REC-1/ask/other-item",
    id: "01ARZ3NDEKTSV4RRFFQ69G5FAZ",
  };
  await ledger.append(found);
  await ledger.append(other);
  const latestOther = { ...retry, item: other.item, id: "01ARZ3NDEKZZZZZZZZZZZZZZZZ" };
  const latestFirst = { ...retry, id: "01ARZ3NDEK0000000000000000" };
  await ledger.append(latestOther, { ifLatest: other.id });
  await ledger.append(latestFirst, { ifLatest: found.id });
  expect(await ledger.openEntries()).toEqual([latestOther, latestFirst]);
});

test("a reopened ledger keeps the manual cover's owner and project cutoffs", async () => {
  const path = tempPath();
  const ledger = openLedger(path);
  const owner = newEntry({
    type: "cover_cutoff",
    kind: "approvals",
    actor: "manual_cover",
    session: "cover-session",
    at: `${day}T23:59:01Z`,
    retained_projects: ["REC"],
  });
  const project = newEntry({
    type: "cover_cutoff",
    kind: "questions",
    actor: "manual_cover",
    session: "cover-session",
    at: `${next}T00:00:01Z`,
    project: "REC",
  });
  await ledger.append(owner);
  await ledger.append(project);
  const reopened = openLedger(path);
  expect(await reopened.readDays()).toEqual([owner, project]);
  expect(await reopened.openEntries()).toEqual([]);
});

test.each([
  {
    type: "review_comment",
    item: ref,
    project: "REC",
    revision: 1,
    mode: "shadow" as const,
    state: "final",
    entry_id: found.id,
    review_id: wake.id,
    answer_event_id: "owner-comment",
  },
  {
    type: "review_comment_done",
    state: "confirmed",
    comment_entry_id: found.id,
  },
])("a cold ledger read preserves the $type receipt", async (fields) => {
  const path = tempPath();
  const receipt = {
    ...wake,
    ...fields,
    kind: "questions",
    session: "review-worker",
  };
  const section = receipt.item ? "questions" : "proxy";
  writeFileSync(path, `# ${next}\n\n## ${section}\n\n${renderEntry(receipt)}`);
  expect(await openLedger(path).readDays()).toEqual([receipt]);
});

test("file keeps the arrived day after midnight and returns the latest open state per item revision", async () => {
  const path = tempPath();
  const ledger = openLedger(path);
  await ledger.append(found);
  await ledger.append(wake);
  await ledger.append(nextVersion);
  const before = readFileSync(path, "utf8");
  await ledger.append(retry);
  expect(await ledger.readDays(day, day)).toEqual([found, retry]);
  expect((await ledger.readDays(next, next)).map((entry) => entry.id).sort()).toEqual(
    [nextVersion.id, wake.id].sort()
  );
  expect(readFileSync(path, "utf8")).toBe(
    before.replace(`# ${next}`, `${renderEntry(retry)}\n# ${next}`)
  );
  expect(await ledger.openEntries(`${next}T00:03:00.000Z`)).toEqual([retry]);
  expect(await ledger.openEntries()).toEqual([retry, nextVersion]);
  const closed = {
    ...retry,
    id: "01ARZ3NDEKTSV4RRFFQ69G5FAY",
    type: "cancelled",
    at: `${next}T01:01:00.000Z`,
  };
  await ledger.append(closed);
  expect(await ledger.openEntries()).toEqual([nextVersion]);
});

test("file rejects a stale snapshot before inserting and the public writer rereads before retrying", async () => {
  const path = tempPath();
  const backend = fileBackend(path);
  const insert = backend.insert;
  const ledger = createLedger(backend);
  let once = true;
  backend.insert = async (snapshot, day, section, rendered) => {
    if (once) {
      once = false;
      writeFileSync(path, "A concurrently written note.\n");
      const stale = await insert(snapshot, day, section, rendered);
      expect(stale.status).toBe("stale");
      expect(readFileSync(path, "utf8")).toBe("A concurrently written note.\n");
      return stale;
    }
    return insert(snapshot, day, section, rendered);
  };
  await ledger.append(found);
  expect(readFileSync(path, "utf8")).toContain("A concurrently written note.\n");
  expect(await ledger.readDays()).toEqual([found]);
});

test("a stop written between a judgement's snapshot and insert wins the stale-token retry", async () => {
  const path = tempPath();
  const backend = fileBackend(path);
  const insert = backend.insert;
  const otherWriter = openLedger(path);
  await otherWriter.append(found);
  const stop = newEntry({ ...wake, type: "stop", at: `${next}T00:01:30.000Z` });
  let attempts = 0;
  backend.insert = async (...args) => {
    if (++attempts === 1) await otherWriter.append(stop);
    return insert(...args);
  };
  const ledger = createLedger(backend);
  const judgement = newEntry({ ...retry, type: "judging" });
  await expect(ledger.append(judgement, { ifLatest: found.id, ifRunning: true })).rejects.toThrow(
    "The proxy stopped before recording the judgement"
  );
  expect(attempts).toBe(1);
  expect(await ledger.readDays()).toEqual([found, stop]);
});

test("file append reports ambiguous when a written entry cannot be read back", async () => {
  const path = tempPath();
  const backend = fileBackend(path);
  const insert = backend.insert;
  const read = backend.read;
  let sent = false;
  backend.read = async (day) => {
    if (sent) throw new Error("file temporarily unreadable");
    return read(day);
  };
  backend.insert = async (...args) => {
    const result = await insert(...args);
    sent = true;
    return result;
  };
  await expect(createLedger(backend).append(found)).rejects.toThrow(/ambiguous/i);
  const reopened = openLedger(path);
  expect(await reopened.append(found)).toEqual(found);
  expect(await reopened.readDays()).toEqual([found]);
});

test("an append batch preserves the original arrival day and exact repeat receipts", async () => {
  const path = tempPath();
  const ledger = openLedger(path);
  const batch = [wake, found, retry];
  expect(await ledger.appendBatch(batch)).toEqual(batch);
  expect(await ledger.readDays(day, day)).toEqual([found, retry]);
  expect(await ledger.readDays(next, next)).toEqual([wake]);
  const bytes = readFileSync(path);
  expect(await openLedger(path).appendBatch(batch)).toEqual(batch);
  expect(readFileSync(path)).toEqual(bytes);
});

test("an append batch refuses a conflicting row before writing its valid sibling", async () => {
  const path = tempPath();
  const ledger = openLedger(path);
  await ledger.append(found);
  const bytes = readFileSync(path);
  await expect(ledger.appendBatch([wake, { ...found, event_id: 30 }])).rejects.toThrow(
    /Ledger conflict/
  );
  expect(readFileSync(path)).toEqual(bytes);
  expect(await ledger.readDays()).toEqual([found]);
});

test("an append batch refuses a backend without an atomic writer", async () => {
  const path = tempPath();
  const backend = fileBackend(path);
  delete backend.insertBatch;
  await expect(createLedger(backend).appendBatch([wake, found])).rejects.toThrow(
    "This ledger does not support atomic batches"
  );
  expect(await openLedger(path).readDays()).toEqual([]);
});

const library = new URL("../../../skills/owner-proxy/scripts/lib/ledger.ts", import.meta.url).href;

function separateWriter(path: string, entry: unknown) {
  return Bun.spawn(
    [
      process.execPath,
      "-e",
      `
    import { openLedger } from ${JSON.stringify(library)};
    try {
      await openLedger(process.argv[1]).append(JSON.parse(process.argv[2]));
    } catch (error) {
      console.error(error instanceof Error ? error.name : error);
      process.exit(1);
    }
  `,
      path,
      JSON.stringify(entry),
    ],
    { stderr: "pipe", stdout: "ignore" }
  );
}

test("separate Bun processes preserve all records and refuse a single ID with different contents", async () => {
  const path = tempPath();
  const sameIdDifferentRecord = { ...found, event_id: 80 };
  const writers = [found, sameIdDifferentRecord, nextVersion, wake].map((entry) =>
    separateWriter(path, entry)
  );
  const results = await Promise.all(
    writers.map(async (writer) => ({
      code: await writer.exited,
      stderr: await new Response(writer.stderr).text(),
    }))
  );
  expect(results.filter((result) => result.code === 1)).toEqual([
    { code: 1, stderr: "LedgerConflictError\n" },
  ]);
  expect(results.filter((result) => result.code === 0)).toHaveLength(3);
  const records = await openLedger(path).readDays();
  expect(records.map((entry) => entry.id).sort()).toEqual(
    [found.id, nextVersion.id, wake.id].sort()
  );
});

test("a held file lock rejects a write within its bound and releases when its holder dies", async () => {
  const path = tempPath();
  const ledger = openLedger(path);
  await ledger.append(found);
  const before = readFileSync(path, "utf8");
  const lock = Bun.spawn(
    [
      "flock",
      "--exclusive",
      "--no-fork",
      `${path}.lock`,
      process.execPath,
      "-e",
      `console.log("held"); await new Response(Bun.stdin.stream()).text();`,
    ],
    { stdin: "pipe", stdout: "pipe", stderr: "pipe" }
  );
  const reader = lock.stdout.getReader();
  try {
    expect(new TextDecoder().decode((await reader.read()).value)).toBe("held\n");
    expect(Bun.spawnSync(["flock", "--nonblock", `${path}.lock`, "true"]).exitCode).toBe(1);
    await expect(ledger.append(retry)).rejects.toThrow("The ledger file lock stayed busy");
    expect(await ledger.readDays()).toEqual([found]);
    const writer = separateWriter(path, retry);
    lock.kill("SIGKILL");
    await lock.exited;
    expect(await writer.exited).toBe(0);
    expect(readFileSync(path, "utf8").startsWith(before)).toBe(true);
    expect(await ledger.readDays()).toEqual([found, retry]);
  } finally {
    lock.kill("SIGKILL");
    await lock.exited;
    await reader.cancel();
  }
}, 15_000);
