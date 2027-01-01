import { expect, test } from "bun:test";
import { mkdtemp, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry, type ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const session = "11111111-1111-4111-8111-111111111111";
const program = new URL("fixtures/notice-worker.ts", import.meta.url).pathname;
const dispatch = new URL("fixtures/notice-dispatch.ts", import.meta.url).pathname;

async function readReports(path: string) {
  const file = Bun.file(path);
  if (!(await file.exists())) return [];
  return (await file.text())
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line));
}

async function fixture(reportTo?: string, dispatchOrigin?: string) {
  const directory = await mkdtemp(join(tmpdir(), "act-notice-"));
  const output = join(directory, "owner-reports.jsonl");
  const journal = join(directory, "legion", "owner-proxy", "reports.jsonl");
  const config = join(directory, "proxy.json");
  const path = join(directory, "ledger.md");
  const ledger = openLedger(path);
  await Bun.write(
    config,
    JSON.stringify({
      owner: { email: "owner@example.com", github: "example-owner" },
      ledger: path,
      report_to: reportTo ?? `file:${output}`,
      model: "fixture",
      kinds: { approvals: "off", questions: "off", deployments: "off", code_owner_reviews: "off" },
    })
  );
  await ledger.append(newEntry({ type: "start", kind: "proxy", session, actor: session }));

  const attestation = join(directory, "isolated-dispatch-origin");
  if (dispatchOrigin) {
    await writeFile(attestation, dispatchOrigin, { mode: 0o600 });
    await writeFile(
      join(directory, "dispatch"),
      `#!/bin/sh\nexec '${process.execPath}' '${dispatch}' "$@"\n`,
      { mode: 0o700 }
    );
  }
  function start(mode: string, row?: ProxyEntry) {
    return Bun.spawn([process.execPath, program, config, mode, row?.id ?? ""], {
      env: {
        PATH: `${directory}:/usr/bin:/bin`,
        OMP_SESSION_ID: session,
        XDG_STATE_HOME: directory,
        ...(dispatchOrigin && {
          DISPATCH_URL: dispatchOrigin,
          DISPATCH_TOKEN_BROKER: "1",
          NOTICE_FIXTURE_ORIGIN: dispatchOrigin,
          OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION: attestation,
        }),
      },
      stdout: "pipe",
      stderr: "pipe",
    });
  }

  return {
    reports: () => readReports(output),
    journal: async (row: ProxyEntry) => {
      const records = await readReports(journal);
      return records.filter((entry) => entry.failure?.item === row.item);
    },
    rows: () => ledger.readDays(),
    row(fields: Record<string, unknown> = {}) {
      return ledger.append(
        newEntry({
          type: "unknown",
          kind: "questions",
          state: "final",
          mode: "decide",
          revision: null,
          project: "ITEM",
          actor: session,
          session,
          judge_session: session,
          item: `dispatch://ITEM-1/ask/${crypto.randomUUID()}`,
          reason: "The act's read-back was unavailable",
          ...fields,
        })
      );
    },
    legacyReport(row: ProxyEntry, fields: Record<string, unknown>) {
      const key = `unknown_write:${row.id}`;
      return ledger.append(
        newEntry({
          type: "report",
          kind: "proxy",
          state: "delivery_failed",
          actor: session,
          session,
          attempted_key: key,
          failure_type: "unknown_write",
          failure_at: row.at,
          failure_item: row.item,
          failure_kind: row.kind,
          failure_session: row.judge_session,
          message: row.reason,
          owner_delivered: false,
          delivery_pending: ["owner"],
          ...fields,
        })
      );
    },
    async invoke(mode: string, row?: ProxyEntry) {
      const child = start(mode, row);
      const [code, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      if (code !== 0) throw new Error(`Notice ${mode} exited ${code}: ${stdout}${stderr}`);
    },
    start,
  };
}

function notice(row: ProxyEntry, type = "unknown_write") {
  return { failure: { type, item: row.item, message: row.reason } };
}

test("a standalone act queues durable evidence for the next wake", async () => {
  const f = await fixture();
  const row = await f.row();
  await f.invoke("act", row);
  expect(await f.reports()).toEqual([]);
  expect(await f.journal(row)).toMatchObject([
    { failure: { key: `unknown_write:${row.id}`, item: row.item, message: row.reason } },
  ]);
  await f.invoke("wake");
  expect(await f.reports()).toMatchObject([notice(row)]);
});

test("a cold wake recovers a terminal act written before its report checkpoint", async () => {
  const f = await fixture();
  const row = await f.row();
  expect(await f.journal(row)).toEqual([]);
  await f.invoke("wake");
  expect(await f.reports()).toMatchObject([notice(row)]);
  await f.invoke("wake");
  expect(await f.reports()).toMatchObject([notice(row)]);
});

test("concurrent direct callers leave one durable checkpoint and one notice", async () => {
  const f = await fixture();
  const row = await f.row();
  await Promise.all([f.invoke("act", row), f.invoke("act", row)]);
  expect(await f.journal(row)).toHaveLength(1);
  await f.invoke("wake");
  expect(await f.reports()).toMatchObject([notice(row)]);
});

test("a rejected Dispatch route still checkpoints a terminal act for a later wake", async () => {
  const f = await fixture("dispatch://REPORT-1");
  const row = await f.row();
  await expect(f.invoke("wake")).rejects.toThrow(/requires the attested isolated Dispatch origin/);
  expect(await f.journal(row)).toMatchObject([notice(row)]);
});

test("a previous comment or Inbox receipt survives later pending rows during migration", async () => {
  const f = await fixture();
  const comment = await f.row();
  const inbox = await f.row();
  for (const [row, route] of [
    [comment, "comment"],
    [inbox, "inbox"],
  ] as const) {
    await f.legacyReport(row, {
      state: "reported",
      failure_key: `unknown_write:${row.id}`,
      delivery_route: route,
      owner_delivered: true,
      owner_receipt: crypto.randomUUID(),
      ...(route === "inbox" && { owner_event_id: 42 }),
      delivery_pending: ["session"],
    });
    await f.legacyReport(row, {});
  }
  const fresh = await f.row();
  await f.invoke("act", comment);
  await f.invoke("wake");
  expect(await f.reports()).toMatchObject([notice(fresh)]);
  expect(await f.journal(comment)).toEqual([]);
  expect(await f.journal(inbox)).toEqual([]);
});

test("a prior local-only report with no delivery attempt reaches the configured file", async () => {
  const f = await fixture();
  const row = await f.row({ at: new Date(Date.now() - 2 * 24 * 60 * 60 * 1000).toISOString() });
  await f.legacyReport(row, { locally_recorded: true, delivery_route: "local" });
  await f.invoke("wake");
  expect(await f.reports()).toMatchObject([notice(row)]);
});

test("legacy transport checkpoints stay in the ledger without sending a second notice", async () => {
  const f = await fixture();
  const uncertain = await f.row();
  const committed = await f.row();
  const malformed = await f.row();
  const source = {
    author: { kind: "session", id: session, owner: "owner@example.com", proven: true },
    path: "/api/v1/issues/REPORT-1/comments",
    recipient: "owner@example.com",
    keyed: true,
  };
  const prior = [
    await f.legacyReport(uncertain, { notice_source: source }),
    await f.legacyReport(committed, { notice_source: { ...source, committed: true } }),
    await f.legacyReport(malformed, { notice_source: { keyed: true } }),
  ];
  const fresh = await f.row();
  await f.invoke("wake");
  expect(await f.reports()).toMatchObject([notice(fresh)]);
  const records = await f.rows();
  for (const row of prior) expect(records.find(({ id }) => id === row.id)).toEqual(row);
});

test("the default wake ceiling includes every distinct act failure", async () => {
  const f = await fixture();
  const rows: ProxyEntry[] = [];
  for (let index = 0; index < 5; index++) rows.push(await f.row());
  await f.invoke("wake");
  const reports = await f.reports();
  expect(reports).toHaveLength(3);
  const output = JSON.stringify(reports);
  for (const { item } of rows) expect(output).toContain(String(item));
});

test("a cold wake finds the committed act notice without posting it again", async () => {
  const path = "/api/v1/issues/REPORT-1/comments";
  const actor = { kind: "session", id: session, proven: true };
  const posts: {
    key: string;
    receipt: {
      id: string;
      body: string;
      author: typeof actor;
      issue_key: string;
      artifact_id: null;
    };
  }[] = [];
  let killWake: (() => void) | undefined;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      if (new URL(request.url).pathname !== path) return new Response(null, { status: 404 });
      if (request.method === "GET") {
        return Response.json(
          posts.flatMap(({ receipt }) => [
            {
              ...receipt,
              id: "foreign-comment",
              author: { ...actor, id: "22222222-2222-4222-8222-222222222222" },
            },
            {
              ...receipt,
              id: "delegated-comment",
              author: { ...actor, act: { token_id: "33333333-3333-4333-8333-333333333333" } },
            },
            { ...receipt, id: "different-comment", body: `${receipt.body}\nUnrelated text` },
            receipt,
          ])
        );
      }
      const key = request.headers.get("Idempotency-Key");
      if (request.method !== "POST" || !key) return new Response(null, { status: 400 });
      const { body } = await request.json();
      const receipt = {
        id: `comment-${posts.length + 1}`,
        body,
        author: actor,
        issue_key: "REPORT-1",
        artifact_id: null,
      };
      posts.push({ key, receipt });
      killWake?.();
      killWake = undefined;
      return Response.json(receipt, {
        status: 201,
        headers: { "Idempotency-Key": key },
      });
    },
  });
  try {
    const f = await fixture("dispatch://REPORT-1", server.url.origin);
    const row = await f.row();
    const first = f.start("wake");
    killWake = () => first.kill("SIGKILL");
    const [, stderr] = await Promise.all([first.exited, new Response(first.stderr).text()]);
    expect(first.signalCode, stderr).toBe("SIGKILL");
    expect(posts).toHaveLength(1);
    expect(posts[0]?.receipt.body).toContain(String(row.reason));
    expect(posts[0]?.key).toBeTruthy();
    expect((await f.rows()).some(({ owner_receipt }) => owner_receipt === "comment-1")).toBe(false);

    await f.invoke("wake");
    expect(posts).toHaveLength(1);
    const receipts = (await f.rows()).filter(({ owner_delivered }) => owner_delivered === true);
    expect(receipts).toMatchObject([{ owner_receipt: "comment-1", delivery_key: posts[0]?.key }]);
  } finally {
    server.stop(true);
  }
});

test("finishing without sending attribution records the terminal reason for a cold wake", async () => {
  const f = await fixture();
  const opening = await f.row({ type: "sending", state: "sending", judge_session: undefined });
  await f.invoke("finish-missing-attribution", opening);
  const terminal = (await f.rows()).findLast(({ type }) => type === "unknown");
  expect(terminal).toMatchObject({ reason: "No sending attribution was recorded" });
  await f.invoke("wake");
  expect(await f.reports()).toMatchObject([
    { failure: { type: "unknown_write", item: opening.item, message: terminal?.reason } },
  ]);
});

test("a final reversal refusal keeps its durable explanation and produces one notice", async () => {
  const f = await fixture();
  const row = await f.row({
    type: "stale_caught",
    state: "final",
    undo_state: "not_sent",
    undo_write: { path: "/release", method: "POST", body: {} },
    undo_reason: "The original attempt changed before the reversal",
    reason: "The approval was made after supersession",
  });
  await f.invoke("finish-stale", row);
  await f.invoke("wake");
  const recorded = await f.rows();
  expect(recorded.filter(({ type }) => type === "stale_caught").map(({ id }) => id)).toEqual([
    row.id,
  ]);
  const reports = await f.reports();
  expect(reports).toMatchObject([{ failure: { type: "stale_caught", item: row.item } }]);
  expect(reports[0]?.failure.message).toContain(String(row.reason));
  expect(reports[0]?.failure.message).toContain(String(row.undo_reason));
});

test("recovery retires a pending deployment reversal without invoking the write callback", async () => {
  const f = await fixture();
  const row = await f.row({
    type: "stale_caught",
    state: "undo_pending",
    kind: "deployments",
    item: "https://github.com/example/service/actions/runs/42#environment-8",
    intent_id: "previous-release",
    undo_state: "pending",
    undo_write: { path: "/release", method: "POST", body: {} },
    source_id: "original-approval",
  });
  await f.invoke("wake");
  expect(await f.reports()).toEqual([]);
  await f.invoke("recover-pending-reversal", row);
  await f.invoke("wake");
  const observed = (await f.rows()).findLast(({ intent_id }) => intent_id === row.intent_id);
  expect(observed).toMatchObject({
    state: "final",
    undo_state: "not_sent",
    source_id: row.source_id,
  });
  expect(await f.reports()).toMatchObject([{ failure: { type: "stale_caught", item: row.item } }]);
});

test("a cold wake reports a confirmed attempt discrepancy and preserves its native receipt", async () => {
  const f = await fixture();
  const row = await f.row({
    type: "confirmed",
    state: "confirmed",
    kind: "deployments",
    item: "https://github.com/example/service/actions/runs/12345",
    act_failure: "act_receipt_notice",
    reason: "The approval landed on attempt 2 instead of attempt 1",
    source_id: "native-deployment-receipt",
  });
  await f.invoke("wake");
  await f.invoke("act", row);
  expect(await f.reports()).toMatchObject([notice(row, "act_receipt_notice")]);
  expect((await f.rows()).find(({ id }) => id === row.id)).toEqual(row);
});

test("a cold wake recovers a terminal pre-send failure", async () => {
  const f = await fixture();
  const row = await f.row({ type: "cancelled", act_failure: "pre_send_failure" });
  await f.invoke("wake");
  expect(await f.reports()).toMatchObject([notice(row, "pre_send_failure")]);
});
