import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { newEntry, renderEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  type DispatchLedgerDeps,
  LedgerConflictError,
  openLedger,
} from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { DispatchDocuments, slugOf } from "./fixtures/dispatch-documents.ts";

const older = "2026-12-10";
const newer = "2026-12-11";
const arrived = `${older}T23:59:00.000Z`;
const at = `${newer}T00:01:00.000Z`;
const subject = {
  kind: "code_owner_reviews",
  item: "https://github.com/example/service/pull/23",
  revision: "c".repeat(40),
  project: "REC",
  mode: "shadow",
  actor: "fixture-writer",
  session: "fixture-wake",
  at,
};
const first = newEntry({
  ...subject,
  id: "01ARZ3NDEKTSV4RRFFQ69G5FAZ",
  type: "found",
  arrived: null,
  observed_at: at,
  observation_source: "wake_clock",
});
const corrected = newEntry({
  ...subject,
  id: "01ARZ3NDEKTSV4RRFFQ69G5FA1",
  type: "found",
  arrived,
  source_observed_at: at,
});
const claim = newEntry({
  ...subject,
  id: "01ARZ3NDEKTSV4RRFFQ69G5FA0",
  type: "judging",
  arrived: `${newer}T00:00:00.000Z`,
  judge_session: "fixture-judge",
  started: at,
});
const legacyFirst = newEntry({
  id: "01ARZ3NDEKTSV4RRFFQ69G5FAY",
  type: "wake",
  kind: "proxy",
  actor: subject.actor,
  session: subject.session,
  at: arrived,
});
const legacySecond = newEntry({ ...legacyFirst, id: "01ARZ3NDEKTSV4RRFFQ69G5FAX" });
const legacy = `## proxy\n\n${renderEntry(legacyFirst)}\n${renderEntry(legacySecond)}`;
const directories = temporaryDirectories("owner-proxy-cross-document");

function fixture(backend: "file" | "Dispatch project") {
  if (backend === "file") {
    const path = join(directories(), "record.md");
    writeFileSync(path, `# ${older}\n\n${legacy}`);
    return () => openLedger(path);
  }

  const project = `SPLIT${crypto.randomUUID().slice(0, 8).toUpperCase()}`;
  const olderName = `owner-proxy-record-${older}.md`;
  const newerName = `owner-proxy-record-${newer}.md`;
  const docs = new DispatchDocuments();
  docs.put(project, olderName, `# Owner proxy record ${older}\n\n${legacy}`);
  const deps: DispatchLedgerDeps = {
    get: async (path) => {
      if (path === `/api/v1/projects/${project}/artifacts?unlinked=true`) {
        return {
          status: 200,
          body: [olderName, newerName]
            .filter((name) => docs.version(project, slugOf(name)) !== undefined)
            .map((name) => ({ kind: "doc", name })),
        };
      }
      return docs.answer(path) ?? { status: 404, body: {} };
    },
    create: docs.artifact,
    insert: (edit) => docs.docEdit({ ...edit, project: edit.key }),
    insertBatch: (edit) => docs.docEditBatch({ ...edit, project: edit.key }),
  };
  return () => openLedger(`dispatch://${project}`, { dispatch: deps });
}

async function splitChain(backend: "file" | "Dispatch project") {
  const reopen = fixture(backend);
  await reopen().append(first);
  await reopen().append(corrected);
  return reopen;
}

for (const backend of ["file", "Dispatch project"] as const) {
  test(`${backend} reads a same-time corrected arrival after the tentative arrival`, async () => {
    const reopen = await splitChain(backend);
    expect((await reopen().readDays(older, older)).map(({ id }) => id)).toEqual([
      legacyFirst.id,
      legacySecond.id,
      corrected.id,
    ]);
    expect(await reopen().readDays(newer, newer)).toEqual([first]);
    expect((await reopen().readDays()).map(({ id }) => id)).toEqual([
      legacyFirst.id,
      legacySecond.id,
      first.id,
      corrected.id,
    ]);
    expect(await reopen().openEntries(at)).toMatchObject([corrected]);
    const saved = (await reopen().readDays(older, older)).at(-1);
    if (!saved) throw new Error("The corrected arrival did not read back");
    expect(saved).toMatchObject(corrected);
    expect(typeof saved.ledger_append_id).toBe("number");
    expect(await reopen().append(corrected)).toEqual(saved);
    expect(await reopen().appendBatch([corrected])).toEqual([saved]);
    const altered = { ...corrected, session: "different-payload" };
    await expect(reopen().append(altered)).rejects.toBeInstanceOf(LedgerConflictError);
    await expect(reopen().appendBatch([altered])).rejects.toBeInstanceOf(LedgerConflictError);
    expect((await reopen().readDays(older, older)).map(({ id }) => id)).toEqual([
      legacyFirst.id,
      legacySecond.id,
      corrected.id,
    ]);
  });

  test(`${backend} selects the corrected arrival over a tentative day hint for claims`, async () => {
    const reopen = await splitChain(backend);
    await expect(reopen().append(claim, { ifLatest: first.id })).rejects.toBeInstanceOf(
      LedgerConflictError
    );
    const saved = await reopen().append(claim, { ifLatest: corrected.id });
    expect(saved).toMatchObject(claim);
    expect(await reopen().openEntries(at)).toEqual([saved]);
    expect(await reopen().append(claim, { ifLatest: corrected.id })).toEqual(saved);
  });
}

test("file batch and transfer keep the same-time append order across two day headings", async () => {
  const reopen = fixture("file");
  const copy = fixture("file");
  const entries = [first, corrected, claim];
  const staged = await reopen().appendBatch(entries);
  expect(staged.map(({ id }) => id)).toEqual([first.id, corrected.id, claim.id]);
  expect(staged[0]).toEqual(first);
  const correctedOrder = staged[1]?.ledger_append_id;
  const claimOrder = staged[2]?.ledger_append_id;
  expect(typeof correctedOrder).toBe("number");
  expect(typeof claimOrder).toBe("number");
  expect(Number(claimOrder)).toBeGreaterThan(Number(correctedOrder));
  expect(await reopen().appendBatch(entries)).toEqual(staged);

  const source = await reopen().readDays();
  expect(source).toEqual([legacyFirst, legacySecond, ...staged]);
  for (const row of source) {
    await copy().append(row, { preserveAppendOrder: true });
  }
  expect(await copy().readDays()).toEqual(source);
  expect(await copy().openEntries(at)).toEqual([staged[2]]);
});
