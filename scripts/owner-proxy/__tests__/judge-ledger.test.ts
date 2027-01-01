import { expect, mock, test } from "bun:test";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry, renderEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { insertInDay } from "../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import { startJudge } from "../../../skills/owner-proxy/scripts/lib/judge-runtime.ts";
import { LedgerConflictError, openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const runner = new URL("../../../skills/owner-proxy/scripts/lib/judge-run.ts", import.meta.url);
const fixture = new URL("./fixtures/shared-producer-ledger.md", import.meta.url);

async function runJudge(
  ledgerHistory: string,
  useLedger: "configured" | "moved" | "override" = "configured"
) {
  const scratch = await mkdtemp(join(tmpdir(), "owner-proxy-mixed-ledger-"));
  try {
    const session = crypto.randomUUID();
    const job = join(scratch, "legion", "owner-proxy", "judges", session);
    const ledger = join(scratch, "ledger.md");
    const configPath = join(scratch, "config.yaml");
    const activeLedger = useLedger === "configured" ? ledger : join(scratch, "active.md");
    await writeFile(
      configPath,
      JSON.stringify({
        owner: { email: "owner@example.org", github: "example-owner" },
        model: "fixture/model",
        ledger: activeLedger,
        report_to: "dispatch://EXAMPLE-43",
        kinds: {
          approvals: "off",
          questions: "shadow",
          code_owner_reviews: "off",
          deployments: "off",
        },
      })
    );
    const at = new Date().toISOString();
    const work = {
      kind: "questions",
      item: "dispatch://EXAMPLE-43/ask/a7d0960f-f18b-4124-b16d-be7b886dd402",
      entry_id: null,
      project: "EXAMPLE",
      revision: null,
      mode: "shadow",
      arrived: at,
      free_at: null,
    };
    const claim = newEntry({
      ...work,
      type: "judging",
      state: "judging",
      judge_session: session,
      session,
      actor: session,
      at,
    });
    const stop = newEntry({ type: "stop", kind: "proxy", session, actor: session, at });
    const day = at.slice(0, 10);
    const withClaim = insertInDay(ledgerHistory, day, "questions", renderEntry(claim));
    const original = insertInDay(withClaim, day, "proxy", renderEntry(stop));
    await writeFile(ledger, original);
    await mkdir(job, { recursive: true });
    await writeFile(
      join(job, "job.json"),
      JSON.stringify({
        configPath,
        ledger,
        session,
        work,
        started: at,
        ...(useLedger === "override"
          ? { standalone: true, standaloneLedgerBase: activeLedger }
          : {}),
      })
    );

    const { exitCode, stderr } = Bun.spawnSync([process.execPath, runner.pathname, session], {
      env: { ...process.env, XDG_STATE_HOME: scratch },
      stderr: "pipe",
    });
    return {
      exitCode,
      stderr: stderr.toString(),
      original,
      persisted: await Bun.file(ledger).text(),
    };
  } finally {
    await rm(scratch, { recursive: true });
  }
}

test("a fresh judge reads producer records before cancelling its stopped claim", async () => {
  const history = await Bun.file(fixture).text();
  const result = await runJudge(history);
  expect(result.exitCode, result.stderr).toBe(0);
  expect(result.persisted).toContain('"type":"cancelled"');
});

test("the fresh judge rejects an unknown record type in the same ledger", async () => {
  const history = await Bun.file(fixture).text();
  const badHistory = history.replace('"type":"principle_update"', '"type":"unregistered_receipt"');
  expect(badHistory).not.toBe(history);
  const result = await runJudge(badHistory);
  expect(result.exitCode).toBe(1);
  expect(result.stderr).toContain("Unknown entry type: unregistered_receipt");
  expect(result.persisted).not.toContain('"type":"cancelled"');
});

test("a saved judge process cannot write to the previous ledger after config moves", async () => {
  const history = await Bun.file(fixture).text();
  const result = await runJudge(history, "moved");
  expect(result.persisted).toBe(result.original);
});

test("an explicitly configured standalone ledger remains the worker's destination", async () => {
  const result = await runJudge(await Bun.file(fixture).text(), "override");
  expect(result.exitCode, result.stderr).toBe(0);
  expect(result.persisted).toContain('"type":"cancelled"');
});

test.each([
  {
    name: "a newer same-version approval has one claim and refuses old request sequences",
    draw: false,
  },
  { name: "an approval claims its found row across an intervening sample draw", draw: true },
])("$name", async ({ draw }) => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-approval-claim-"));
  try {
    const configPath = join(directory, "owner-proxy.json");
    await writeFile(
      configPath,
      JSON.stringify({
        owner: { email: "owner@example.test", github: "fixture" },
        model: "fixture",
        ledger: join(directory, "ledger.md"),
        report_to: `file:${join(directory, "reports.jsonl")}`,
        kinds: {
          approvals: "shadow",
          questions: "off",
          code_owner_reviews: "off",
          deployments: "off",
        },
      })
    );
    const lib = new URL("./", runner);
    const script = `
import { loadConfig } from ${JSON.stringify(new URL("config.ts", lib).href)};
import { writeDispatchPackets } from ${JSON.stringify(new URL("dispatch-packets.ts", lib).href)};
import { newEntry } from ${JSON.stringify(new URL("entry.ts", lib).href)};
import { startJudge } from ${JSON.stringify(new URL("judge-runtime.ts", lib).href)};
import { openLedger } from ${JSON.stringify(new URL("ledger.ts", lib).href)};
const spawn = Bun.spawn;
Bun.spawn = (...args) => {
  const [command, options] = args;
  if (
    Array.isArray(command) &&
    command.length === 3 &&
    command[0] === process.execPath &&
    command[1] === ${JSON.stringify(fileURLToPath(runner))} &&
    typeof options?.stdin === "number"
  ) {
    return spawn([command[0], "--eval", "void 0"], options);
  }
  return Reflect.apply(spawn, Bun, args);
};
const config = loadConfig(${JSON.stringify(configPath)});
const ledger = openLedger(config.ledger);
const id = "a7d0960f-f18b-4124-b16d-be7b886dd402";
const issue = "EXAMPLE-43";
const project = "EXAMPLE";
const revision = { documents: [{ artifact_id: "01222222-1111-4222-8333-aaaaaaaaaaaa", version: 2 }] };
const work = {
  kind: "approvals", item: "dispatch://" + issue + "/ask/" + id, project, revision,
  arrived: "2026-01-02T00:00:00.000Z", entry_id: null, free_at: null, mode: "shadow",
};
const session = crypto.randomUUID();
const withDraw = ${JSON.stringify(draw)};
const previous = await ledger.append(newEntry({
  ...work, session, actor: session, at: work.arrived,
  ...(withDraw
    ? { type: "found", state: "waiting", request_seq: 3 }
    : {
        type: "verdict", state: "final", verdict: "hold", hold_reason: "outside-account",
        evidence: [], judge_session: session, request_seq: 2,
      }),
}));
const refused = [];
if (withDraw) {
  await ledger.append(newEntry({
    kind: work.kind, item: work.item, revision: work.revision, mode: work.mode,
    type: "sample_draw", rate: 0.1, sampled: true, session, actor: session,
    at: "2026-01-02T00:00:01.000Z",
  }));
} else {
  for (const request_seq of [2, 1]) {
    try { await startJudge({ ...work, request_seq }, config); }
    catch (error) { refused.push({ name: error.constructor.name, message: error.message }); }
  }
}
const next = {
  ...work,
  arrived: withDraw ? work.arrived : "2026-01-02T00:00:00.000001Z",
  entry_id: withDraw ? previous.id : null,
  request_seq: 3,
};
const item = { ...next, id, issue, documents: revision.documents };
const packet = await writeDispatchPackets(
  ${JSON.stringify(directory)}, item, { subject: "Assess the approval.", evidence: [] }, {}, []
);
const barrier = Promise.withResolvers();
let readers = 0;
const prepare = async () => {
  if (++readers === 2) barrier.resolve();
  await barrier.promise;
  return packet;
};
const outcomes = await Promise.allSettled([startJudge(next, config, prepare), startJudge(next, config, prepare)]);
for (const outcome of outcomes) if (outcome.status === "fulfilled") await outcome.value.completion;
console.log(JSON.stringify({
  previous: previous.id, refused, readers,
  outcomes: outcomes.map((row) => row.status === "fulfilled" ? row.status : {
    name: row.reason.constructor.name, message: row.reason.message,
  }),
  records: (await ledger.readDays()).map(({ type, id, request_seq }) => ({ type, id, request_seq })),
}));
`;
    const child = Bun.spawnSync([process.execPath, "--eval", script], {
      env: { ...process.env, XDG_STATE_HOME: directory },
    });
    expect(child.exitCode, child.stderr.toString()).toBe(0);
    const { previous, refused, readers, outcomes, records } = JSON.parse(child.stdout.toString());
    expect(refused).toEqual(
      draw
        ? []
        : Array.from({ length: 2 }, () => ({
            name: "LedgerConflictError",
            message: expect.stringContaining("already has a judge or verdict"),
          }))
    );
    expect(readers).toBe(2);
    expect(outcomes).toContain("fulfilled");
    expect(outcomes).toContainEqual({
      name: "LedgerConflictError",
      message: expect.stringContaining("Ledger claim conflict"),
    });
    expect(records).toEqual([
      ...(draw
        ? [
            { type: "found", id: previous, request_seq: 3 },
            { type: "sample_draw", id: expect.any(String) },
          ]
        : [{ type: "verdict", id: previous, request_seq: 2 }]),
      { type: "judging", id: expect.any(String), request_seq: 3 },
    ]);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test.each([
  {
    name: "a newer request time",
    newerBinding: { revision_arrived: "2026-04-01T01:00:00.000003Z" },
  },
  { name: "a newer request sequence", newerBinding: { request_seq: 43 } },
])("queued approval with $name", async ({ newerBinding }) => {
  const scratch = await mkdtemp(join(tmpdir(), "owner-proxy-queued-approval-"));
  try {
    const configPath = join(scratch, "config.json");
    const ledgerPath = join(scratch, "ledger.md");
    await writeFile(
      configPath,
      JSON.stringify({
        owner: { email: "owner@example.org", github: "example-owner" },
        model: "fixture/model",
        ledger: ledgerPath,
        report_to: "file:./notice.log",
        kinds: {
          approvals: "shadow",
          questions: "off",
          code_owner_reviews: "off",
          deployments: "off",
        },
      })
    );
    const bound = {
      kind: "approvals",
      project: "EXAMPLE",
      item: "dispatch://EXAMPLE-12/ask/843b4aec-2804-42a5-9459-c60603000001",
      arrived: "2026-04-01T01:00:00.000001Z",
      revision_arrived: "2026-04-01T01:00:00.000002Z",
      request_seq: 42,
      revision: {
        documents: [{ artifact_id: "843b4aec-2804-42a5-9459-c60603000003", version: 2 }],
      },
      mode: "shadow",
    };
    const ledger = openLedger(ledgerPath);
    const found = await ledger.append(
      newEntry({ ...bound, type: "found", state: "open", session: "fixture", actor: "fixture" })
    );
    const work = { ...bound, ...newerBinding, entry_id: found.id, free_at: null };
    const prepare = mock(() => Promise.reject(new Error("Unexpected judge packet preparation")));
    const result = await startJudge(work, loadConfig(configPath), prepare).catch(
      (error: unknown) => error
    );

    expect(result).toBeInstanceOf(LedgerConflictError);
    expect(result).toHaveProperty("message", `The work item is no longer current: ${work.item}`);
    expect(prepare).not.toHaveBeenCalled();
    expect(await ledger.readDays()).toEqual([found]);
  } finally {
    await rm(scratch, { recursive: true });
  }
});
