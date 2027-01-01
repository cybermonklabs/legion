import { expect, onTestFinished, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  entrySection,
  newEntry,
  type ProxyEntry,
  renderEntry,
} from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { insertInDay } from "../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import {
  dailyDraftBatchKey,
  dailyEditKey,
} from "../../../skills/owner-proxy/scripts/lib/learning-daily-batches.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const owner = "owner@example.test";
const writer = { kind: "session", id: "30000000-0000-4000-8000-000000000001", proven: true };
const prior = { kind: "session", id: "30000000-0000-4000-8000-000000000002", proven: true };
const delegated = {
  ...writer,
  act: { session: writer.id, session_proven: true, token_id: "fixture-token" },
};
const wakeSession = "30000000-0000-4000-8000-000000000003";
const originalSummary = "Restore before moving traffic.";

function card(index: number, version: number) {
  const artifact = `10000000-0000-4000-8000-00000000000${index}`;
  const id = `20000000-0000-4000-8000-00000000000${index}`;
  const slug = `spec-service-${index}-md`;
  const name = `spec-service-${index}.md`;
  const document = { artifact_id: artifact, name, version, requested_version: version };
  return {
    artifact,
    slug,
    name,
    ref: `dispatch://CASE/artifact/${artifact}/ask/${id}`,
    ask: {
      id,
      issue_key: null,
      artifact_id: artifact,
      block_id: null,
      kind: "approval",
      state: "open",
      waiting_on: "human",
      waiting_on_person: owner,
      question: `Approve ${name} (version ${version})? ${originalSummary}`,
      approval: { ...document, documents: [document] },
    },
  };
}

const receipt = card(1, 4);
const recovered = card(2, 3);
const unreadable = card(3, 3);
const ordinary = card(4, 3);
const delegatedCard = card(5, 3);

const transport = `
import assert from "node:assert/strict";
const { ownerReads, writerReads } = await Bun.file(process.env.APPROVAL_HOLD_FIXTURE).json();
const spawn = Bun.spawn;
Bun.spawn = (options, ...rest) => {
  const command = options?.cmd;
  if (command?.[0] !== "dispatch" && command?.[0] !== "agent-secrets")
    return Reflect.apply(spawn, Bun, [options, ...rest]);
  const ownerRead = command[0] === "agent-secrets";
  const separator = command.indexOf("--");
  if (ownerRead) {
    assert.equal(command[1], "FIXTURE_DISPATCH=DISPATCH_TOKEN");
    assert.equal(command[separator + 1], "dispatch");
  }
  const args = command.slice(ownerRead ? separator + 2 : 1);
  const path = args.at(-1);
  assert.deepEqual(args.slice(0, -1), ownerRead
    ? ["api", "--expect-owner", ${JSON.stringify(owner)}, "--path"]
    : ["api", "--path"]);
  const reads = ownerRead ? ownerReads : writerReads;
  assert.ok(Object.hasOwn(reads, path), path);
  return {
    exited: Promise.resolve(0),
    stdout: new Response(JSON.stringify(reads[path])).body,
    stderr: new Response("").body,
    kill() {},
  };
};
`;

test("a wake leaves receipts and recovered daily approvals with the owner while learning is off", async () => {
  const dir = await mkdtemp(join(tmpdir(), "t7-daily-approval-holds-"));
  onTestFinished(() => rm(dir, { recursive: true, force: true }));
  const ledgerPath = join(dir, "records.md");
  const config = join(dir, "proxy.yaml");
  const fixture = join(dir, "fixture.json");
  const clock = Date.now();
  const at = (offset: number) => new Date(clock + offset).toISOString();
  const day = at(-3_000).slice(0, 10);
  const seed: ProxyEntry[] = [];
  function record(fields: Record<string, unknown>) {
    seed.push(
      newEntry({ kind: "proxy", session: writer.id, actor: `agent:${writer.id}`, ...fields })
    );
  }
  record({ type: "start", state: "running", at: at(-4_000), event_cursor: 400 });
  const drafts = [receipt, recovered, unreadable, delegatedCard].map(
    ({ artifact, slug, name }) => ({
      artifact,
      slug,
      document: name,
      project: "CASE",
      block: null,
      old: null,
      text: originalSummary,
      source: "dispatch://CASE-24/comment/20000000-0000-4000-8000-000000000008",
      words: `owner-proxy:${"a".repeat(64)}`,
    })
  );
  record({
    type: "learning_day",
    state: "final",
    at: at(-3_000),
    arrived: at(-3_000),
    item: "dispatch://owner-proxy/daily-learning",
    revision: day,
    mode: "shadow",
    day,
    learning_owner: owner,
    learning_issue: "CASE-88",
    edits: [],
    draft_edits: drafts,
  });
  const batchKey = dailyDraftBatchKey(owner, day);
  for (const [index, key] of [
    "b26ec54cd16547cd78717cf63145d9933cac01ca4987d697402dca02fa6b97b9",
    "1236e2c02a08f04a4edf6c36164d1328a636d501ed1161b4455ebda189e45a01",
    "2591da0a7c57ec76c3dfc29f0128d3a6fb2f8482dc08c6d0ef96583465a43c09",
    "01711c3b80c3127269c6348e4d3c8849b37b84d42b2dac56ca8694b7e9d057c6",
  ].entries()) {
    record({
      type: "learning_edit",
      state: "applied",
      at: at(-2_000),
      batch_key: batchKey,
      edit_key: dailyEditKey(batchKey, index),
      version: 3,
      block: "40000000-0000-4000-8000-000000000001",
    });
    record({
      type: "learning_spec_followup",
      state: "sending",
      at: at(-1_800),
      followup_key: `owner-proxy:${key}`,
      after_seq: 17,
      message: originalSummary,
    });
    if (index === 0) {
      record({
        type: "learning_spec_followup",
        state: "receipt",
        at: at(-1_500),
        followup_key: `owner-proxy:${key}`,
        write_operation: "learning_daily_approval",
        artifact_id: receipt.artifact,
        approval_version: 3,
        receipt_id: receipt.ask.id,
        opened_event_id: 370,
      });
    }
  }
  const writerReads: Record<string, unknown> = {};
  for (const [{ artifact, ask }, id, type, actor, author, question] of [
    [recovered, 391, "ask.handed_back", writer, prior, "Approve the revised specification?"],
    [delegatedCard, 392, "ask.opened", delegated, delegated, delegatedCard.ask.question],
    [unreadable, 393, "ask.opened", writer, writer, unreadable.ask.question],
  ] as const) {
    const root = `/api/v1/artifacts/${artifact}/events`;
    const event = {
      id,
      seq: 18,
      project: "CASE",
      issue_key: null,
      artifact_id: artifact,
      type,
      actor,
      notify: true,
      created_at: `${at(-900).slice(0, -1)}123Z`,
      payload: { ...ask, author, question },
    };
    writerReads[`${root}?order=desc&limit=1`] = [event];
    writerReads[`${root}?after=17&order=asc&limit=100`] =
      artifact === unreadable.artifact ? [] : [event];
  }
  const rows = [receipt, recovered, unreadable, ordinary, delegatedCard].map((entry, index) => ({
    ...entry.ask,
    document: { id: entry.artifact, slug: entry.slug, name: entry.name, project: "CASE" },
    author: entry === delegatedCard ? delegated : prior,
    created_at: `${at(-1_400 + index).slice(0, -1)}123Z`,
  }));
  const keys = rows.map(({ id, kind, artifact_id, approval, created_at, document }) => ({
    id,
    kind,
    artifact_id,
    approval,
    created_at,
    revision: 1,
    project: document.project,
    document,
  }));
  const ownerReads = {
    "/auth/whoami": { kind: "person", email: owner, event_head: "400" },
    "/api/v1/events/log?view=ids&after=400&limit=1000": [],
    "/api/v1/inbox?assignee=me&kind=approval&waiting_on=human&view=keys&confirm_empty=true": keys,
    "/api/v1/inbox?assignee=me&kind=approval&waiting_on=human&confirm_empty=true": rows,
  };
  await Promise.all([
    writeFile(
      ledgerPath,
      seed.reduce(
        (markdown, row) =>
          insertInDay(markdown, row.at.slice(0, 10), entrySection(row), renderEntry(row)),
        ""
      ),
      { mode: 0o600 }
    ),
    writeFile(
      config,
      JSON.stringify({
        owner: { email: owner, github: "fixture-owner" },
        model: "example/model",
        ledger: ledgerPath,
        report_to: `file:${join(dir, "reports.jsonl")}`,
        credentials: { dispatch: "FIXTURE_DISPATCH" },
        kinds: {
          approvals: "shadow",
          questions: "off",
          code_owner_reviews: "off",
          deployments: "off",
        },
        learning: "off",
        always_ask: [ordinary.ref],
      })
    ),
    writeFile(fixture, JSON.stringify({ ownerReads, writerReads })),
    writeFile(join(dir, "dispatch-preload.mjs"), transport),
    writeFile(join(dir, "dispatch"), "#!/bin/sh\nexit 97\n", { mode: 0o700 }),
    writeFile(join(dir, "agent-secrets"), "#!/bin/sh\nexit 97\n", { mode: 0o700 }),
  ]);
  const child = Bun.spawn(
    [
      process.execPath,
      "--preload",
      join(dir, "dispatch-preload.mjs"),
      cli,
      "wake",
      "--config",
      config,
    ],
    {
      env: {
        ...process.env,
        ...attestDispatchFixture(dir, "http://127.0.0.1:1"),
        PATH: `${dir}:${process.env.PATH}`,
        XDG_STATE_HOME: dir,
        OMP_SESSION_ID: wakeSession,
        APPROVAL_HOLD_FIXTURE: fixture,
      },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  if (code !== 0) throw new Error(`Wake fixture ${dir} failed (${code}): ${stderr || stdout}`);
  const wake = JSON.parse(stdout);
  expect(wake.sources.approvals).toMatchObject({ ok: true, count: 5 });
  const records = await openLedger(ledgerPath).readDays();
  expect(
    records.filter(({ type }) => type === "verdict").map(({ item, verdict }) => ({ item, verdict }))
  ).toEqual([{ item: ordinary.ref, verdict: "hold" }]);
  expect(wake.work.map(({ item }: { item: string }) => item)).toEqual([delegatedCard.ref]);
  expect(
    wake.reports.filter(({ type }: { type: string }) => type === "source_unreadable")
  ).toMatchObject([{ kind: "approvals", item: "dispatch://CASE/artifact/spec-service-3-md" }]);
});
