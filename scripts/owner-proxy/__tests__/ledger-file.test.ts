import { expect, spyOn, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { open } from "node:fs/promises";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  hashVerdict,
  newEntry,
  registerEntryType,
  renderEntry,
} from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { insertInDay } from "../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import { createLedger, openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { fileBackend } from "../../../skills/owner-proxy/scripts/lib/ledger-file.ts";
import { appendVerdict } from "../../../skills/owner-proxy/scripts/lib/record.ts";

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

const ledgerDirectories = temporaryDirectories("owner-proxy-ledger");

function tempPath(): string {
  return join(ledgerDirectories(), "record.md");
}

test("file ledger reads equal-time appends in write order despite their IDs", async () => {
  const path = tempPath();
  const writer = openLedger(path);
  const first = newEntry({ ...wake, id: "01ARZ3NDEKTSV4RRFFQ69G5FAZ" });
  const second = newEntry({ ...wake, id: "01ARZ3NDEKTSV4RRFFQ69G5FA0" });
  expect(second.at).toBe(first.at);
  expect(second.id.localeCompare(first.id)).toBeLessThan(0);
  await writer.append(first);
  await writer.append(second);
  expect(await openLedger(path).readDays()).toEqual([first, second]);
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

test.each([
  { dimension: "arrival", arrived: "2026-12-10T23:59:00.000001Z", request_seq: 1 },
  { dimension: "sequence", arrived: "2026-12-10T23:59:00.000000Z", request_seq: 2 },
])(
  "a same-version approval with a new $dimension must match the previous claim",
  async (change) => {
    const ledger = openLedger(tempPath());
    const request = {
      ...found,
      kind: "approvals",
      revision: { documents: [{ artifact_id: "fixture-document", version: 1 }] },
      arrived: `${day}T23:59:00.000000Z`,
      request_seq: 1,
    };
    const { arrived, request_seq } = change;
    const later = {
      ...request,
      id: nextVersion.id,
      at: nextVersion.at,
      arrived,
      request_seq,
    };
    await ledger.append(request, { ifLatest: null });
    await expect(ledger.append(later, { ifLatest: null })).rejects.toThrow("Ledger claim conflict");
    await ledger.append(later, { ifLatest: request.id });
    const stale = newEntry({
      ...request,
      id: undefined,
      type: "retry",
      at: `${next}T00:05:00.000Z`,
    });
    await expect(ledger.append(stale, { ifLatest: later.id })).rejects.toThrow(
      "Ledger claim conflict"
    );
    expect(await ledger.readDays()).toEqual([request, later]);
    expect(await ledger.openEntries()).toEqual([later]);
  }
);

test("a numeric question row without an arrival cannot join two dated claims", async () => {
  const ledger = openLedger(tempPath());
  const later = {
    ...nextVersion,
    revision: found.revision,
    arrived: `${day}T23:59:01.000Z`,
    revision_arrived: `${day}T23:59:01.000Z`,
  };
  const undated = newEntry({ ...retry, arrived: undefined, at: `${next}T00:05:00.000Z` });
  await ledger.append(found, { ifLatest: null });
  await ledger.append(later, { ifLatest: found.id });
  await expect(ledger.append(undated, { ifLatest: later.id })).rejects.toThrow(
    "Ledger claim conflict"
  );
  expect(await ledger.readDays()).toEqual([found, later]);
  expect(await ledger.openEntries()).toEqual([later]);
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

test("a file verdict retries its snapshot check after a different day changes authority", async () => {
  const path = tempPath();
  const writer = openLedger(path);
  const verdict = { verdict: "hold", hold_reason: "The owner should decide.", evidence: [] };
  const sealed = newEntry({
    ...found,
    id: undefined,
    type: "verdict_before",
    verdict_before: verdict,
    verdict_before_at: found.at,
    verdict_before_hash: hashVerdict(verdict),
  });
  await writer.append(sealed);
  const hold = newEntry({
    type: "mode_hold",
    kind: sealed.kind,
    at: `${next}T00:03:00.000Z`,
    session: "fixture-owner",
    actor: "fixture-owner",
  });
  const backend = fileBackend(path);
  const insert = backend.insert;
  let writes = 0;
  backend.insert = async (...args) => {
    if (++writes === 1) await writer.append(hold);
    return insert(...args);
  };
  const ledger = createLedger(backend);
  const final = newEntry({
    ...sealed,
    ...verdict,
    id: undefined,
    type: "verdict",
    state: "final",
    at: `${next}T00:04:00.000Z`,
  });
  await expect(appendVerdict(ledger, final, await ledger.readDays())).rejects.toThrow(
    "The owner proxy authority changed before recording the verdict"
  );
  expect(writes).toBe(1);
  expect(await ledger.readDays()).toEqual([sealed, hold]);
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

test("an uncontended file-ledger append starts no subprocess", async () => {
  const ledger = openLedger(tempPath());
  const spawn = spyOn(Bun, "spawn");
  const spawnSync = spyOn(Bun, "spawnSync");
  try {
    expect(await ledger.append(found)).toEqual(found);
    expect(await ledger.readDays()).toEqual([found]);
    expect(spawn).not.toHaveBeenCalled();
    expect(spawnSync).not.toHaveBeenCalled();
  } finally {
    spawn.mockRestore();
    spawnSync.mockRestore();
  }
});

test("a contended file-ledger append waits for release before publishing", async () => {
  const path = tempPath();
  const ledger = openLedger(path);
  await ledger.append(found);
  await using holder = await open(`${path}.lock`, "a");
  expect(
    await Bun.spawn(["flock", "--exclusive", "--nonblock", "0"], { stdin: holder.fd }).exited
  ).toBe(0);
  const waiting = Promise.withResolvers<"waiting">();
  const spawn = Bun.spawn;
  const observer = spyOn(Bun, "spawn").mockImplementation(((...args: Parameters<typeof spawn>) => {
    const child = spawn(...args);
    if (Array.isArray(args[0]) && args[0][0] === "flock") waiting.resolve("waiting");
    return child;
  }) as typeof spawn);
  const append = ledger.append(retry);
  try {
    expect(await Promise.race([waiting.promise, append])).toBe("waiting");
    expect(await ledger.readDays()).toEqual([found]);
    await holder.close();
    expect(await append).toEqual(retry);
    expect(await ledger.readDays()).toEqual([found, retry]);
    expect(observer).toHaveBeenCalledTimes(1);
  } finally {
    observer.mockRestore();
    await holder.close();
    await Promise.allSettled([append]);
  }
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
    let requestedWaitSeconds: number | undefined;
    const spawn = Bun.spawn;
    const fallback = spyOn(Bun, "spawn").mockImplementation(((
      ...args: Parameters<typeof spawn>
    ) => {
      const [command, options] = args;
      if (
        Array.isArray(command) &&
        command[0] === "flock" &&
        command[1] === "--exclusive" &&
        command.at(-1) === "0" &&
        typeof options?.stdin === "number"
      ) {
        const timeout = command.indexOf("--timeout");
        if (timeout >= 0) {
          requestedWaitSeconds = Number(command[timeout + 1]);
          const nonblocking = [...command];
          nonblocking.splice(timeout, 2, "--nonblock");
          return spawn(nonblocking, options);
        }
      }
      return spawn(...args);
    }) as typeof spawn);
    try {
      await expect(ledger.append(retry)).rejects.toThrow("The ledger file lock stayed busy");
      expect(requestedWaitSeconds).toBeGreaterThan(0);
      expect(requestedWaitSeconds).toBeLessThanOrEqual(5);
    } finally {
      fallback.mockRestore();
    }
    expect(readFileSync(path, "utf8")).toBe(before);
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
});

test("a detached ledger reader keeps a cover receipt out of the item's lifecycle", async () => {
  const path = tempPath();
  const ledger = openLedger(path);
  const cover = {
    ...retry,
    type: "cover_act",
    actor: "manual_cover",
    acted_at: retry.at,
    answer: "The owner reviewed the request.",
    link: "dispatch://REC-1/comment/00000000-0000-4000-8000-000000000001",
  };
  await ledger.append(found);
  writeFileSync(path, insertInDay(readFileSync(path, "utf8"), day, cover.kind, renderEntry(cover)));
  const reader = Bun.spawn(
    [
      process.execPath,
      "-e",
      `
    import { openLedger } from ${JSON.stringify(library)};
    const ledger = openLedger(process.argv[1]);
    console.log(JSON.stringify({ all: await ledger.readDays(), open: await ledger.openEntries() }));
  `,
      path,
    ],
    { stdout: "pipe", stderr: "pipe" }
  );
  const [status, stdout, stderr] = await Promise.all([
    reader.exited,
    new Response(reader.stdout).text(),
    new Response(reader.stderr).text(),
  ]);
  expect(status, stderr).toBe(0);
  expect(JSON.parse(stdout)).toEqual({ all: [found, cover], open: [found] });
  expect(() => newEntry({ ...cover, actor: "proxy" })).toThrow("entry.actor needs manual_cover");
  const handled = newEntry({
    ...retry,
    id: undefined,
    type: "handled",
    at: `${next}T00:03:00.000Z`,
  });
  expect(await ledger.append(handled, { ifLatest: found.id })).toEqual(handled);

  registerEntryType("fixture_lifecycle_receipt", () => undefined);
  const control = openLedger(tempPath());
  const lifecycle = { ...cover, type: "fixture_lifecycle_receipt" };
  await control.append(found);
  await control.append(lifecycle);
  expect(await control.openEntries()).toEqual([lifecycle]);
  await expect(control.append(handled, { ifLatest: found.id })).rejects.toThrow(
    "Ledger claim conflict"
  );
  expect(await control.append(handled, { ifLatest: lifecycle.id })).toEqual(handled);
});
