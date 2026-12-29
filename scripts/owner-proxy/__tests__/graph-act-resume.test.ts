// A graph write that landed while its final row was lost, through the engine's wake, the
// registered judge, the real graph.ts writer and the day document's text.
import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { unknownWritesLine } from "../../../skills/owner-proxy/scripts/kinds/graph-items/daily-counts.ts";
import type { GraphEntry } from "../../../skills/owner-proxy/scripts/kinds/graph-items/entry.ts";
import {
  recordFacts,
  sha256Hex,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/frontmatter.ts";
import {
  claimGraphJudge,
  runGraphJudge,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/kind-judge.ts";
import {
  GRAPH_JUDGE_LIMIT_MS,
  graphCandidates,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/listing.ts";
import { readGraphRecords } from "../../../skills/owner-proxy/scripts/kinds/graph-items/records.ts";
import type { WorkItem } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { recordSlug } from "../../../skills/owner-proxy/scripts/lib/record-doc.ts";
import { cli, fakeCtx } from "./fixtures/graph-cli.ts";
import { CLOSE, fenced, ok, openItem, recordText } from "./fixtures/graph-kind.ts";
import {
  A,
  current,
  graphWork,
  judge,
  needEngineLedger,
  poll,
  usePolls,
  wake,
} from "./fixtures/graph-poll-harness.ts";

usePolls();

const OPEN = ["open", "deferred", "proposed"];
const LINK_4 = {
  verdict: "link",
  act: { type: "link", urls: ["https://dispatch.example/issues/ACME-4"] },
  evidence: [],
  reason: "ACME-4 tracks the renewal.",
};
const LATER = () => new Date(Date.now() + GRAPH_JUDGE_LIMIT_MS + 60_000);
const ofA = async () =>
  (await readGraphRecords(current.deps.dispatchGet, "REC")).filter((e) => e.item === A);

// The graph source and the real graph.ts read one record, so a put lands in the next
// wake's listing; a record that is no longer open is no longer listed. Every send of a
// final row is refused while `held.final` holds.
async function landedWithNoFinal(answer: Record<string, unknown>) {
  poll("decide", { owner: [] });
  await needEngineLedger();
  const store = fakeCtx({ [A]: recordText(A) });
  const run = current.deps.run;
  current.deps.run = async (args, options) => {
    const text = store.text(A);
    const front = recordFacts(text).front;
    if (args[1] === "open") {
      const listed = args[2] === "--owner" && OPEN.includes(String(front.status));
      const open = { ...openItem(A, "2026-11-01"), sha256: sha256Hex(text), status: front.status };
      const data = { items: listed ? [open] : [] };
      return ok(JSON.stringify({ version: 1, command: "open", data }));
    }
    if (args[1] === "record" && args[2] === "show") {
      const data = { path: A, sha256: sha256Hex(text), text, frontmatter: front };
      return ok(JSON.stringify({ version: 1, command: "record show", data }));
    }
    return run(args, options);
  };
  current.deps.graphCommand = async (argv) => {
    current.calls.push(`graph.ts ${argv[0]}`);
    const { code, json } = await cli(argv, store);
    return { code, json };
  };
  const held = { final: true };
  const docEdit = current.deps.dispatchDocEdit;
  current.deps.dispatchDocEdit = async (edit) =>
    held.final && edit.markdown.includes('"state":"final"')
      ? { ok: false, text: "refused for the test" }
      : docEdit(edit);
  current.answers.push(fenced(answer));
  const [work] = graphWork(await wake());
  // As the launched judge process runs it: the failed append ends the run with a retry.
  const config = loadConfig(current.configPath);
  const ledger = openLedger(config.ledger);
  const job = await claimGraphJudge(work as WorkItem, config, ledger, randomUUID(), new Date());
  const judging = runGraphJudge(job, config, current.deps, ledger);
  await expect(judging).rejects.toThrow("was not recorded: 3 sends were refused");
  expect(store.puts).toHaveLength(1);
  const plan = (await ofA()).at(-1) as GraphEntry;
  expect(plan).toMatchObject({ state: "in_progress", sha_expected: sha256Hex(store.text(A)) });
  expect(plan.reverse).toContain(`--expect-sha256 ${plan.sha_expected}`);
  held.final = false;
  return { store, plan };
}

test("the next wake resumes a link whose final row was lost after its write: no second put, and the day document's final row holds the plan's reverse", async () => {
  const { store, plan } = await landedWithNoFinal(LINK_4);
  const later = LATER();
  current.deps.now = () => later;
  const [again] = graphWork(await wake());
  expect(again).toBeDefined();
  await judge(again as WorkItem);
  expect(store.puts).toHaveLength(1);
  expect(current.calls.filter((c) => c === "judge")).toHaveLength(1);
  const text = current.docs.markdown("REC", recordSlug(later.toISOString().slice(0, 10))) ?? "";
  const rows = [...text.matchAll(/```json\n(.*)\n```/g)]
    .map((m) => JSON.parse(m[1] as string) as GraphEntry)
    .filter((row) => row.item === A);
  expect(rows.at(-1)).toMatchObject({
    state: "final",
    revision: plan.revision,
    sha_after: plan.sha_expected,
    reverse: plan.reverse,
    reason: LINK_4.reason,
  });
  expect(text).toContain(`· reverse: \`${plan.reverse}\``);
});

test("a close whose final row was lost leaves the listing, so no judge resumes it; its plan row stops counting as a running judge after the judge limit, the daily report names it, and settle-unknown confirms it", async () => {
  const { store, plan } = await landedWithNoFinal(CLOSE);
  expect(recordFacts(store.text(A)).front.status).toBe("answered");
  const later = LATER();
  current.deps.now = () => later;
  // The engine offers its retry again; the judge finds the record no longer open and closes
  // the work, with no row and no write.
  for (const work of graphWork(await wake())) await judge(work as WorkItem);
  const engine = (await openLedger(current.ledgerPath).readDays()).filter(
    (e) => e.kind === "graph_items" && String(e.item).endsWith(A)
  );
  expect(engine.at(-1)).toMatchObject({ type: "handled", reason: "the record is no longer open" });
  expect(graphWork(await wake())).toEqual([]);
  expect(store.puts).toHaveLength(1);
  const entries = await ofA();
  expect(entries.at(-1)).toEqual(plan);
  const running = (now: Date) =>
    graphCandidates({ items: [], entries, asks: new Map(), now }).running;
  expect([running(new Date()), running(later)]).toEqual([1, 0]);
  expect(unknownWritesLine(entries)).toContain(`${A} (entry ${plan.id})`);
  const settle = fakeCtx({ [A]: store.text(A) }, {}, { entries });
  settle.deps.now = () => later;
  expect(await cli(["settle-unknown", "--entry", plan.id], settle)).toMatchObject({
    code: 0,
    json: { result: "confirmed" },
  });
  expect(settle.appended[0]).toMatchObject({
    state: "final",
    sha_after: plan.sha_expected,
    reverse: plan.reverse,
    reason: CLOSE.reason,
  });
  expect(unknownWritesLine([...entries, settle.appended[0] as GraphEntry])).toBeNull();
});
