// With `ledger: dispatch://REC`, the engine's ledger and the graph kind's records share one
// day document: the engine's entries in `## graph_items`, the kind's in `## graph_records`.
// Each reader must read its own entries there and pass over the other's.
import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { sha256Hex } from "../../../skills/owner-proxy/scripts/kinds/graph-items/frontmatter.ts";
import { graphItemUrl } from "../../../skills/owner-proxy/scripts/kinds/graph-items/keys.ts";
import {
  appendGraphRecord,
  readGraphRecords,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/records.ts";
import {
  newEntry,
  type ProxyEntry,
  renderEntry,
} from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  createLedger,
  type LedgerBackend,
} from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { recordName, recordSlug } from "../../../skills/owner-proxy/scripts/lib/record-doc.ts";
import { entry } from "./fixtures/graph-kind.ts";
import { A, current, poll, usePolls } from "./fixtures/graph-poll-harness.ts";

usePolls();

const SHARED_DAY =
  "lib/ledger.ts entriesOf reads the graph kind's ## graph_records section with parseEntry. " +
  'This test needs the engine owner\'s change in entriesOf: skip "graph_records".';

// The engine's Dispatch ledger reads one document per day: this backend reads the same
// document the kind writes, from the same stub Dispatch.
function sharedBackend(day: string): LedgerBackend {
  return {
    dated: false,
    days: async () => [day],
    read: async () => {
      const markdown = current.docs.markdown("REC", recordSlug(day)) ?? "";
      return { markdown, token: createHash("sha256").update(markdown).digest("hex") };
    },
    insert: async () => ({ status: "rejected", reason: "this test only reads" }),
  };
}

test("the engine and the kind each read their own entries from one shared day document", async () => {
  poll("shadow", {});
  const at = new Date().toISOString();
  const day = at.slice(0, 10);
  const found = newEntry({
    type: "found",
    kind: "graph_items",
    item: graphItemUrl("acme/graph", A),
    project: "REC",
    revision: { sha256: sha256Hex("record"), work: "new" },
    mode: "shadow",
    state: "waiting",
    arrived: at,
    session: "proxy",
    actor: "proxy",
  });
  current.docs.put(
    "REC",
    recordName(day),
    `# Owner proxy record ${day}\n\n## graph_items\n\n${renderEntry(found)}\n`
  );
  const record = entry({ item: A, at, revision: sha256Hex("record"), reason: "listed: new" });
  await appendGraphRecord(current.deps, "REC", record);

  let engine: ProxyEntry[];
  try {
    engine = await createLedger(sharedBackend(day)).readDays();
  } catch (error) {
    // Fails, never skips, until the engine passes over the kind's own section.
    throw new Error(`${SHARED_DAY} The engine said: ${String(error)}`);
  }
  expect(engine.map((e) => [e.type, e.item])).toEqual([["found", found.item]]);
  const kind = await readGraphRecords(current.deps.dispatchGet, "REC");
  expect(kind.map((e) => [e.id, e.item])).toEqual([[record.id, A]]);
});
