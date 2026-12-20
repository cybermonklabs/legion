// Apply over the rows a tab keeps in memory, where the browser cannot open IndexedDB
// (`memoryPendingEdits`): `applyKeptRows` copies them, as it copies stored rows, at the document's
// current count of deletes, and removes the sources.
import { expect, test } from "bun:test";
import * as Y from "yjs";

import { applyKeptRows, listKeptDocuments } from "../src/pending-edits";
import { memoryPendingEdits } from "../src/pending-memory";
import type { RowWriter } from "../src/pending-rows";
import { withFakeIndexedDB } from "./fake-indexeddb";
import { artifactId, serverWith, typeInto } from "./pending-fixture";

withFakeIndexedDB();

const alice: RowWriter = {
  document: { issue: "INFRA-1", name: "Alice's notes", slug: "alices-notes-md" },
  login: "alice",
};

test("Apply copies rows a tab keeps in memory at the current count, in order, under one new client, and removes the sources", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const browser = new Y.Doc();
  Y.applyUpdate(browser, Y.encodeStateAsUpdate(server));
  const updates: Uint8Array[] = [];
  browser.on("update", (update: Uint8Array) => updates.push(update));
  typeInto(browser, " a");
  typeInto(browser, " b");
  const before = memoryPendingEdits(artifact, browser.clientID, 0, alice);
  for (const update of updates) await before.record(update).written;
  // A store at count 1 restores none of the rows kept at count 0.
  const atCount = memoryPendingEdits(artifact, 9, 1, alice);
  expect(await atCount.restoreRows()).toEqual([]);
  const [listed] = (await listKeptDocuments("alice")).filter(
    (document) => document.artifactId === artifact
  );
  const keys = (listed?.rows ?? []).map((row) => row.key);
  expect(keys).toHaveLength(2);

  await applyKeptRows(keys, { deleteCount: 1, login: "alice" });

  const restored = await memoryPendingEdits(artifact, 10, 1, alice).restoreRows();
  expect(restored.map((row) => row.update)).toEqual(updates);
  expect(new Set(restored.map((row) => row.key[1])).size).toBe(1);
  expect(restored.every((row) => row.key[1] !== browser.clientID)).toBe(true);
  const after = (await listKeptDocuments("alice")).find(
    (document) => document.artifactId === artifact
  );
  const afterKeys = (after?.rows ?? []).map((row) => JSON.stringify(row.key));
  expect(afterKeys.filter((key) => keys.some((source) => JSON.stringify(source) === key))).toEqual(
    []
  );
  expect(afterKeys).toHaveLength(2);
});
