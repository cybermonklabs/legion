import { expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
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
  arrived: found.arrived,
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

const library = new URL("../../../skills/owner-proxy/scripts/lib/ledger.ts", import.meta.url).href;

function separateWriter(path: string, entries: readonly unknown[], wait = false) {
  return Bun.spawn(
    [
      process.execPath,
      "-e",
      `
    import { openLedger } from ${JSON.stringify(library)};
    const ledger = openLedger(process.argv[1]);
    if (process.argv[3] === "wait") {
      console.log("ready");
      await new Response(Bun.stdin.stream()).text();
    }
    const results = await Promise.allSettled(
      JSON.parse(process.argv[2]).map((entry) => ledger.append(entry))
    );
    console.log(JSON.stringify(results.map((result) =>
      result.status === "fulfilled"
        ? { id: result.value.id }
        : { error: result.reason instanceof Error ? result.reason.name : String(result.reason) }
    )));
    if (results.some((result) => result.status === "rejected")) process.exitCode = 1;
  `,
      path,
      JSON.stringify(entries),
      wait ? "wait" : "start",
    ],
    { stderr: "pipe", stdin: "pipe", stdout: "pipe" }
  );
}

test("separate Bun processes preserve all records and refuse a single ID with different contents", async () => {
  const path = tempPath();
  const ledger = openLedger(path);
  const writer = separateWriter(path, [{ ...found, event_id: 80 }, wake], true);
  const output = writer.stdout.getReader();
  const decoder = new TextDecoder();
  try {
    expect(decoder.decode((await output.read()).value)).toBe("ready\n");
  } catch (error) {
    output.releaseLock();
    writer.stdin.end();
    await writer.exited;
    throw error;
  }
  writer.stdin.end();
  async function reply() {
    let stdout = "";
    try {
      while (true) {
        const { done, value } = await output.read();
        if (done) return stdout + decoder.decode();
        stdout += decoder.decode(value, { stream: true });
      }
    } finally {
      output.releaseLock();
    }
  }
  const [local, code, stderr, stdout] = await Promise.all([
    Promise.allSettled([ledger.append(found), ledger.append(nextVersion)]),
    writer.exited,
    new Response(writer.stderr).text(),
    reply(),
  ]);
  expect(code).toBe(local.some((result) => result.status === "rejected") ? 0 : 1);
  expect(stderr).toBe("");
  const outcomes = [
    ...local.map((result) =>
      result.status === "fulfilled"
        ? { id: result.value.id }
        : { error: result.reason instanceof Error ? result.reason.name : String(result.reason) }
    ),
    ...(JSON.parse(stdout) as { id?: string; error?: string }[]),
  ];
  expect(outcomes).toHaveLength(4);
  expect(outcomes.filter((outcome) => outcome.error)).toEqual([{ error: "LedgerConflictError" }]);
  expect(outcomes.flatMap(({ id }) => (id ? [id] : [])).sort()).toEqual(
    [found.id, nextVersion.id, wake.id].sort()
  );
  const records = await ledger.readDays();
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
    const writer = separateWriter(path, [retry]);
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
