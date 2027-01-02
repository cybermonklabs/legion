import { beforeEach, expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { markRow } from "@legion/test-fixtures/deadline";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { settled } from "@legion/test-fixtures/wait";

const probe = join(import.meta.dir, "fixtures/t2-dispatch-claim.ts");
const runner = new URL("../../../skills/owner-proxy/scripts/lib/judge-run.ts", import.meta.url);

beforeEach(markRow);

const kinds = ["approvals", "questions"] as const;
type Scenario =
  | "bound"
  | "unreadable"
  | "transport"
  | "deadline"
  | "owner-wait"
  | "resume-owner-wait"
  | "stale-owner-wait";

async function runProbe(kind: (typeof kinds)[number], scenario: Scenario) {
  const directory = await mkdtemp(join(memoryRoot(), "owner-proxy-dispatch-claim-"));
  try {
    const model = join(directory, "model");
    await writeFile(model, '#!/bin/sh\n: > "$0.started"\nexit 1\n', { mode: 0o700 });
    const child = Bun.spawn([process.execPath, "--no-env-file", probe, kind, directory, scenario], {
      cwd: directory,
      env: {
        PATH: "/usr/bin:/bin",
        LANG: "C.UTF-8",
        HOME: directory,
        TMPDIR: directory,
        XDG_STATE_HOME: directory,
        OWNER_PROXY_OMP: model,
      },
      stdout: "pipe",
      stderr: "pipe",
    });
    const [exit, out, err] = await settled(
      `the ${kind} ${scenario} claim probe to exit`,
      Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ])
    ).finally(async () => {
      if (child.exitCode === null) child.kill("SIGKILL");
      await child.exited;
    });
    expect(exit, err || out).toBe(0);
    expect(await Bun.file(`${model}.started`).exists()).toBe(false);
    const row = JSON.parse(out);
    expect(row).toMatchObject({ kind });
    console.log(out.trimEnd());
    return row;
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}

test.each([...kinds])(
  "a renewed %s request reaches the strict judge with both packets bound",
  async (kind) => {
    const row = await runProbe(kind, "bound");
    expect(row).toMatchObject({
      found: expect.any(String),
      claim: expect.any(String),
      judge: expect.any(String),
      refusedWithout: kind === "approvals" ? "request_seq" : "revision_arrived",
    });
    expect(row.claim).not.toBe(row.found);
  }
);

test.each(["owner-wait", "resume-owner-wait"] as const)(
  "the %s prelaunch hook records only the bound owner hold",
  async (scenario) => {
    expect(await runProbe("approvals", scenario)).toMatchObject({ ownerWait: expect.any(String) });
  }
);

test("a newer approval claim prevents a prelaunch owner hold", async () => {
  expect(await runProbe("approvals", "stale-owner-wait")).toMatchObject({ stale: true });
});

test.each([...kinds])(
  "a renewed %s request with unreadable dated wording reaches a final cannot_judge",
  async (kind) => {
    const row = await runProbe(kind, "unreadable");
    expect(row).toMatchObject({
      found: expect.any(String),
      claim: expect.any(String),
      judge: expect.any(String),
      verdict: expect.any(String),
    });
  }
);

test.each(["transport", "deadline"] as const)(
  "pre-claim %s evidence failures keep the first free time and reach a final cannot_judge",
  async (scenario) => {
    const row = await runProbe("questions", scenario);
    expect(row).toMatchObject({
      slotNotice: expect.any(String),
      verdict: expect.any(String),
      verdictNotice: expect.any(String),
    });
  }
);

test.each([
  {
    name: "a newer same-version approval has one claim and refuses old request sequences",
    draw: false,
  },
  { name: "an approval claims its found row across an intervening sample draw", draw: true },
])("$name", async ({ draw }) => {
  const directory = await mkdtemp(join(memoryRoot(), "owner-proxy-approval-claim-"));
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
