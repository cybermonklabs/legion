import { expect, test } from "bun:test";
import { mkdtempSync, readFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry, type ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  createLedger,
  type DispatchLedgerDeps,
  LedgerConflictError,
  openLedger,
} from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { fileBackend } from "../../../skills/owner-proxy/scripts/lib/ledger-file.ts";
import { DispatchDocuments, slugOf } from "./fixtures/dispatch-documents.ts";

const firstDay = "2026-12-10";
const firstArrival = `${firstDay}T20:00:00Z`;
const secondDay = "2026-12-11";
const work = {
  kind: "questions",
  item: "dispatch://REC-1/ask/item",
  revision: { changed: false, responses: [1, 2] },
  mode: "shadow" as const,
  actor: "writer",
  session: "worker",
};
const found = newEntry({
  ...work,
  type: "found",
  at: `${firstDay}T21:00:00Z`,
  arrived: firstArrival,
});
const draw: ProxyEntry = {
  ...work,
  type: "sample_draw",
  id: "01ARZ3NDEKTSV4RRFFQ69G5FAW",
  at: `${secondDay}T00:00:01Z`,
  arrived: firstArrival,
  rate: 0.25,
  sampled: false,
};
const contender = {
  ...draw,
  kind: "approvals",
  revision: { responses: [1, 2], changed: false },
  id: "01ARZ3NDEKTSV4RRFFQ69G5FAX",
  arrived: `${secondDay}T00:00:00Z`,
  sampled: true,
};

function filePath(): string {
  return join(mkdtempSync(join(tmpdir(), "owner-proxy-sample-draw-")), "record.md");
}

function firstWritesTogether() {
  let count = 0;
  const barrier = Promise.withResolvers<void>();
  return async () => {
    count++;
    if (count === 2) barrier.resolve();
    await barrier.promise;
  };
}

test("file sample draw keeps one receipt when two ledgers compete across days and kinds", async () => {
  const path = filePath();
  const together = firstWritesTogether();
  const openRacingLedger = () => {
    const backend = fileBackend(path);
    const insert = backend.insert;
    backend.insert = async (...args) => {
      await together();
      return insert(...args);
    };
    return createLedger(backend);
  };
  const outcomes = await Promise.allSettled([
    openRacingLedger().append(draw),
    openRacingLedger().append(contender),
  ]);
  const winner = outcomes.find((outcome) => outcome.status === "fulfilled")?.value;
  if (!winner) throw new Error("No sample draw reached the ledger");
  expect(outcomes.filter((outcome) => outcome.status === "rejected")).toEqual([
    { status: "rejected", reason: expect.any(LedgerConflictError) },
  ]);
  const reopened = openLedger(path);
  expect(await reopened.readDays()).toEqual([winner]);
  const bytes = readFileSync(path);
  expect(await reopened.append({ ...winner })).toEqual(winner);
  expect(readFileSync(path)).toEqual(bytes);
  await expect(reopened.append({ ...winner, sampled: !winner.sampled })).rejects.toBeInstanceOf(
    LedgerConflictError
  );
  const nextRevision = newEntry({ ...draw, id: undefined, revision: 2 });
  expect(await reopened.append(nextRevision)).toEqual(nextRevision);
  expect(await reopened.readDays()).toHaveLength(2);
});

test("a sample draw stays out of open work and preserves conditional predecessor checks", async () => {
  const ledger = openLedger(filePath());
  await ledger.append(found);
  await ledger.append(draw);
  expect(await ledger.openEntries()).toEqual([found]);
  const judging = newEntry({ ...work, type: "judging", at: `${secondDay}T00:00:02Z` });
  await expect(ledger.append(judging, { ifLatest: draw.id })).rejects.toThrow(
    "Ledger claim conflict"
  );
  expect(await ledger.append(judging, { ifLatest: found.id })).toEqual(judging);
  expect(await ledger.openEntries()).toEqual([judging]);
});

test("a file batch rejects competing sample draws without inserting a sibling", async () => {
  const ledger = openLedger(filePath());
  await expect(ledger.appendBatch([found, draw, contender])).rejects.toBeInstanceOf(
    LedgerConflictError
  );
  expect(await ledger.readDays()).toEqual([]);
  expect(await ledger.appendBatch([found, draw, { ...draw }])).toEqual([found, draw, draw]);
  expect(await ledger.readDays()).toEqual([found, draw]);
});

function projectLedger() {
  const docs = new DispatchDocuments();
  const days = [firstDay, secondDay].map((day) => {
    const name = `owner-proxy-record-${day}.md`;
    docs.put("REC", name, `# Owner proxy record ${day}\n`);
    return { name, slug: slugOf(name), kind: "doc" };
  });
  const deps: DispatchLedgerDeps = {
    get: async (path) => {
      if (path === "/api/v1/projects/REC/artifacts?unlinked=true") {
        return { status: 200, body: days };
      }
      return docs.answer(path) ?? { status: 404, body: { error: "NOT_FOUND: test route missing" } };
    },
    create: docs.artifact,
    insert: (edit) => docs.docEdit({ ...edit, project: edit.key }),
    insertBatch: (edit) => docs.docEditBatch({ ...edit, project: edit.key }),
  };
  return { docs, deps, open: () => openLedger("dispatch://REC", { dispatch: deps }) };
}

test("a Dispatch project batch and single writer use the same found document for a sample draw", async () => {
  const { docs, deps, open } = projectLedger();
  await open().append(found);
  const duplicateFound = newEntry({ ...found, id: undefined, at: `${firstDay}T22:00:00Z` });
  await open().append(duplicateFound);
  const together = firstWritesTogether();
  const single = deps.insert;
  deps.insert = async (edit) => {
    await together();
    return single(edit);
  };
  deps.insertBatch = async (edit) => {
    await together();
    return docs.docEditBatch({ ...edit, project: edit.key });
  };
  const outcomes = await Promise.allSettled([open().appendBatch([draw]), open().append(contender)]);
  expect(outcomes.filter((outcome) => outcome.status === "fulfilled")).toHaveLength(1);
  expect(outcomes.filter((outcome) => outcome.status === "rejected")).toEqual([
    { status: "rejected", reason: expect.any(LedgerConflictError) },
  ]);
  const saved = (await open().readDays(firstDay, firstDay)).filter(
    ({ type }) => type === "sample_draw"
  );
  expect(saved).toHaveLength(1);
  expect(await open().readDays(secondDay, secondDay)).toEqual([]);
});

test("a Dispatch project replays an existing draw after a later found row for the same revision", async () => {
  const { docs, open } = projectLedger();
  await open().append(found);
  await open().append(draw);
  const laterFound = newEntry({
    ...found,
    id: undefined,
    at: contender.at,
    arrived: contender.arrived,
  });
  await open().append(laterFound);
  const calls = docs.calls.length;
  expect(await open().append(draw)).toEqual(draw);
  expect(await open().appendBatch([draw])).toEqual([draw]);
  await expect(open().append(contender)).rejects.toThrow(/sample draw/i);
  expect(docs.calls).toHaveLength(calls);
  expect(await open().readDays(secondDay, secondDay)).toEqual([laterFound]);
});

test("a Dispatch project rejects a first sample when matching found rows span documents", async () => {
  const { docs, open } = projectLedger();
  const laterFound = newEntry({
    ...found,
    id: undefined,
    at: contender.at,
    arrived: contender.arrived,
  });
  await open().append(found);
  await open().append(laterFound);
  const calls = docs.calls.length;
  await expect(open().append(draw)).rejects.toThrow(/multiple.*found/i);
  expect(docs.calls).toHaveLength(calls);
  expect(await open().readDays()).toEqual([found, laterFound]);
});
