import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  type GraphEntry,
  parseGraphEntry,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/entry.ts";
import { sha256Hex } from "../../../skills/owner-proxy/scripts/kinds/graph-items/frontmatter.ts";
import { readStateEntries } from "../../../skills/owner-proxy/scripts/kinds/graph-items/state.ts";

const dir = temporaryDirectory("graph-state");

const ENTRY: GraphEntry = parseGraphEntry({
  kind: "graph_items",
  id: "01930000-0000-7000-8000-000000000001",
  at: "2026-12-10T12:00:00.000Z",
  session: "01930000-0000-7000-8000-0000000000ff",
  item: "questions/a.md",
  revision: sha256Hex("questions/a.md"),
  roles: ["waiting_on"],
  mode: "shadow",
  state: "in_progress",
  verdict: null,
  act: null,
  evidence: [],
  reason: "listed: new",
  sha_after: null,
  sha_expected: null,
  reverse: null,
});

test("a state directory with no entries.jsonl holds no entry", async () => {
  const state = join(dir, "no-log");
  mkdirSync(state);
  expect(await readStateEntries(state)).toEqual([]);
});

test("entries.jsonl is read one entry per line, blank lines left out", async () => {
  const state = join(dir, "log");
  mkdirSync(state);
  writeFileSync(join(state, "entries.jsonl"), `${JSON.stringify(ENTRY)}\n\n`);
  expect(await readStateEntries(state)).toEqual([ENTRY]);
});

test("an entries.jsonl that cannot be read for another reason than its absence throws", async () => {
  const state = join(dir, "unreadable");
  mkdirSync(join(state, "entries.jsonl"), { recursive: true });
  await expect(readStateEntries(state)).rejects.toThrow();
});
