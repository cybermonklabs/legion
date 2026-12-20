import { expect, test } from "bun:test";
import { rmSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import {
  auditHarness,
  comment,
  E_A,
  E_B,
  EVENTS,
  entry,
  judgeRun,
  RUNNER_SESSION,
  RUNS,
  S_B,
  SHADOW,
  shadowArgs,
  wake,
} from "./fixtures/graph-items-audit.ts";

const { run, writeRuns, writeSnapshot } = auditHarness({ repository: false });

test.each([
  ["called a tool", { tools: ["bash"] }, "the judge called bash"],
  ["was offered a tool", { declared: ["read"] }, "the judge was offered read"],
  ["shows no offered tools", { declared: null }, "the judge's offered tools cannot be read"],
  ["had an advisor beside it", { advisor: 2 }, "2 advisor events ran beside the judge"],
])("check-shadow fails naming a judge run that %s", async (_, over, words) => {
  const runs = { ...RUNS, [`${E_B}-round-2.json`]: judgeRun("questions/b.md", 2, S_B, over) };
  const state = writeRuns(runs);
  const r = await run(shadowArgs(state, writeSnapshot()), { records: SHADOW });
  expect(r.output).toContain(`FAIL: ${join(state, "judgements", `${E_B}-round-2.json`)}: ${words}`);
  expect(r.code).toBe(1);
});

test("a judge run that failed before any model call is counted apart, never a failure of check-shadow", async () => {
  const failed = { declared: null, failure: "the judge ran past 1200000 ms", models: [] };
  const runs = { ...RUNS, [`${E_B}-round-2.json`]: judgeRun("questions/b.md", 2, S_B, failed) };
  const state = writeRuns(runs);
  const r = await run(shadowArgs(state, writeSnapshot()), { records: SHADOW });
  expect(r.output).toContain("failed before any model call: 1");
  expect(r.code).toBe(0);
  // Control: the same run with a model that answered is a judge whose tools cannot be read.
  const answered = { ...failed, models: ["acme-model-1"] };
  const state2 = writeRuns({
    ...RUNS,
    [`${E_B}-round-2.json`]: judgeRun("questions/b.md", 2, S_B, answered),
  });
  const r2 = await run(shadowArgs(state2, writeSnapshot()), { records: SHADOW });
  expect(r2.output).toContain("the judge's offered tools cannot be read");
  expect(r2.code).toBe(1);
});

test("check-shadow reads the judge runs of the window's entries, a second packet's included", async () => {
  const old = "019a0000-0000-7000-8000-000000000e0c";
  const earlier = entry({
    id: old,
    at: "2026-12-08T10:00:00.000Z",
    item: "questions/c.md",
    session: "019a0000-0000-7000-8000-0000000000a9",
    state: "retry",
    reason: "the judge called bash; a judge has no tools, so its answer is not used",
  });
  const tool = { tools: ["bash"] };
  const runs = {
    ...RUNS,
    [`${old}-round-1.json`]: judgeRun("questions/c.md", 1, "x", tool),
    [`${old}-p4r7s1-round-1.json`]: judgeRun("questions/c.md", 1, "x", tool),
  };
  // The runner's own log says those runs belong to an entry two days before the window.
  const before = writeRuns(runs, [earlier, ...SHADOW]);
  const records = [earlier, ...SHADOW];
  expect((await run(shadowArgs(before, writeSnapshot()), { records })).code).toBe(0);

  const second = `${E_B}-k3m9q2-round-1.json`;
  const within = writeRuns({
    ...RUNS,
    [second]: judgeRun("questions/b.md", 1, S_B, tool),
  });
  const r = await run(shadowArgs(within, writeSnapshot()), { records: SHADOW });
  expect(r.output).toContain(`FAIL: ${join(within, "judgements", second)}: the judge called bash`);
  expect(r.code).toBe(1);
});

test("check-shadow is unknown for each final entry of the window with no judge run read", async () => {
  const noRun = (id: string, item: string) => `UNKNOWN: no judge run of entry ${id} on ${item} `;
  const runA = RUNS[`${E_A}-round-1.json`];
  // A run whose name places it with no entry is counted apart: it is no entry's judge.
  const orphan = await run(
    shadowArgs(
      writeRuns({ "orphan-round-1.json": judgeRun("questions/c.md", 1, "x") }),
      writeSnapshot()
    ),
    { records: SHADOW }
  );
  expect(orphan.output).toContain(noRun(E_A, "questions/a.md"));
  expect(orphan.output).toContain(noRun(E_B, "questions/b.md"));
  expect(orphan.output).toContain("judge runs read: 0; failed before any model call: 0");
  expect(orphan.output).toContain("judge runs that name no entry: 1");
  expect(orphan.code).toBe(2);
  // A run that names no entry is still checked: a tool in it is a FAIL.
  const orphanTool = await run(
    shadowArgs(
      writeRuns({
        ...RUNS,
        "orphan-round-1.json": judgeRun("questions/c.md", 1, "x", { tools: ["read"] }),
      }),
      writeSnapshot()
    ),
    { records: SHADOW }
  );
  expect(orphanTool.output).toContain("orphan-round-1.json: the judge called read");
  expect(orphanTool.code).toBe(1);

  const onlyA = await run(
    shadowArgs(writeRuns({ [`${E_A}-round-1.json`]: runA }), writeSnapshot()),
    { records: SHADOW }
  );
  expect(onlyA.output).toContain(noRun(E_B, "questions/b.md"));
  expect(onlyA.output).not.toContain(noRun(E_A, "questions/a.md"));
  expect(onlyA.code).toBe(2);

  // A run that failed before any model call gave no verdict, so it is not the judge of a final entry.
  const failed = { declared: null, failure: "the judge ran past 1200000 ms", models: [] };
  const early = await run(
    shadowArgs(
      writeRuns({
        [`${E_A}-round-1.json`]: runA,
        [`${E_B}-round-1.json`]: judgeRun("questions/b.md", 1, S_B, failed),
      }),
      writeSnapshot()
    ),
    { records: SHADOW }
  );
  expect(early.output).toContain(noRun(E_B, "questions/b.md"));
  expect(early.code).toBe(2);

  // Control: with a run for each entry, the judge that called a tool still fails.
  const tool = await run(
    shadowArgs(
      writeRuns({
        [`${E_A}-round-1.json`]: runA,
        [`${E_B}-round-1.json`]: judgeRun("questions/b.md", 1, S_B, { tools: ["read"] }),
      }),
      writeSnapshot()
    ),
    { records: SHADOW }
  );
  expect(tool.output).toContain("the judge called read");
  expect(tool.output).not.toContain("UNKNOWN: no judge run");
  expect(tool.code).toBe(1);
});

test.each([
  ["no wake at all", [], "no wake in"],
  [
    "a wake that names no Dispatch actor",
    [wake("2026-12-09T23:55:00.000Z", { dispatch_actor: undefined })],
    "names no Dispatch actor",
  ],
  [
    "an actor with no id",
    [wake("2026-12-09T23:55:00.000Z", { dispatch_actor: { kind: "session", id: "" } })],
    "names no Dispatch actor",
  ],
  [
    "a line that is no wake record",
    [wake("2026-12-09T23:55:00.000Z"), '{"at": '],
    "line 2 is no wake record",
  ],
])(
  "check-shadow reads the runner's Dispatch writes as unknown, never pass, with %s",
  async (_, wakes, words) => {
    const file = join(writeRuns(RUNS, [], wakes), "wakes.jsonl");
    const r = await run(shadowArgs(dirname(file), writeSnapshot()), { records: SHADOW });
    expect(r.output).toContain("check-shadow: UNKNOWN");
    const gap = r.output
      .split("\n")
      .find((line) => line.startsWith("UNKNOWN: ") && line.includes(file) && line.includes(words));
    expect(gap).toBeDefined();
    expect(r.code).toBe(2);
  }
);

test("check-shadow reads the runner's Dispatch writes as unknown when wakes.jsonl cannot be read", async () => {
  const state = writeRuns(RUNS);
  rmSync(join(state, "wakes.jsonl"));
  const r = await run(shadowArgs(state, writeSnapshot()), { records: SHADOW });
  expect(r.output).toContain("check-shadow: UNKNOWN");
  expect(r.output).toContain(`UNKNOWN: ${join(state, "wakes.jsonl")} cannot be read`);
  expect(r.code).toBe(2);
});

test("check-shadow reads the judge runs as unknown, never pass, when judgements/ cannot be read", async () => {
  // A file where the folder should be cannot be listed for a reason other than "not found".
  const state = writeRuns(RUNS);
  const dir = join(state, "judgements");
  rmSync(dir, { recursive: true });
  writeFileSync(dir, "");
  const r = await run(shadowArgs(state, writeSnapshot()), { records: SHADOW });
  expect(r.output).toContain("check-shadow: UNKNOWN");
  expect(r.output).toContain(`\nUNKNOWN: ${dir} cannot be read: ENOTDIR`);
  expect(r.code).toBe(2);
});

test("check-shadow reads the actor of each wake from the last one before the window to its end", async () => {
  const second = "019a0000-0000-7000-8000-0000000000e2";
  const wakes = [
    // A wake before the last one that began before the window wrote nothing in it.
    wake("2026-12-09T20:00:00.000Z", { dispatch_actor: undefined }),
    wake("2026-12-09T23:55:00.000Z"),
    wake("2026-12-10T06:00:00.000Z", { dispatch_actor: { kind: "session", id: second } }),
  ];
  const clean = await run(shadowArgs(writeRuns(RUNS, [], wakes), writeSnapshot()), {
    records: SHADOW,
  });
  expect(clean.output).toContain("check-shadow: PASS");
  expect(clean.output).toContain(`session ${RUNNER_SESSION}, session ${second}`);
  expect(clean.code).toBe(0);

  const events = [...EVENTS, comment(55, "2026-12-10T07:00:00.000000Z", second)];
  const r = await run(shadowArgs(writeRuns(RUNS, [], wakes), writeSnapshot()), {
    events: events.sort((a, b) => a.id - b.id),
    records: SHADOW,
  });
  expect(r.output).toMatch(
    new RegExp(`^FAIL: event 55 comment\\.created .*session ${second}$`, "m")
  );
  expect(r.code).toBe(1);
});
