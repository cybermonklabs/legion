import { describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { fixedPlan } from "./plan.ts";

const scratch = temporaryDirectories("pi-durable-trial-judge");
const ISSUE = "Correct slug.py, tell the architect, and hand off.";
const SYSTEM = "You work alone.";
const TOOLS = [
  { name: "envoy_publish", description: "Publishes a message.", parameters: { type: "object" } },
  { name: "legion", description: "Hands off.", parameters: { type: "object" } },
];
const CALLS = [
  {
    id: "call-1",
    name: "envoy_publish",
    args: { topic: "notifications.role.trial-1-architect", message: "TRIAL-1 started" },
    result: "sent",
  },
  {
    id: "call-2",
    name: "legion",
    args: { op: "handoff_complete", summary: "The slug is right." },
    result: "recorded",
  },
];

const at = (second: number) => new Date(Date.UTC(2026, 0, 1, 0, 0, second)).toISOString();

/** One clean run of the first issue that went well, as the trial's own logs hold it. */
function goodRun(arm: string) {
  const id = `slug-clean-${arm}.1`;
  const effects = [
    { id: "e1", kind: "envoy_publish", key: CALLS[0]?.args.topic, body: CALLS[0]?.args.message },
    { id: "e2", kind: "handoff_complete", key: "handoff_complete", body: CALLS[1]?.args.summary },
  ].map((effect) => ({ ...effect, copy: "a" }));
  const messages: unknown[] = [{ role: "user", content: ISSUE }];
  const relay: Array<Record<string, unknown>> = [];
  const turn = (number: number, content: unknown[]) => {
    const call = { id: `m${number}`, run: id, copy: "a" };
    const request = {
      model: "a-model",
      system: SYSTEM,
      messages: [...messages],
      tools: TOOLS.map(({ parameters, ...tool }) => ({ ...tool, input_schema: parameters })),
    };
    relay.push({ at: at(10 + number), event: "request", ...call, request });
    const usage = { input: 1, output: 1, cacheRead: 0, cacheWrite: 0 };
    const answer = { status: 200, delivered: true, model: "a-model", content, usage };
    relay.push({ at: at(10 + number), event: "response", ...call, ...answer });
  };
  for (const [index, { id: use, name, args, result }] of CALLS.entries()) {
    turn(index + 1, [{ type: "tool_use", id: use, name, input: args }]);
    const content = [{ type: "text", text: result }];
    messages.push({ role: "user", content: [{ type: "tool_result", tool_use_id: use, content }] });
  }
  turn(3, [{ type: "text", text: "Done." }]);
  const entry = { calls: [] as unknown[], answers: null as string | null, isError: false };
  const conversation = [
    { ...entry, role: "user", text: ISSUE },
    ...CALLS.flatMap(({ id: use, name, args, result }) => [
      { ...entry, role: "assistant", text: "", calls: [{ id: use, name, args }] },
      { ...entry, role: "toolResult", text: result, answers: use },
    ]),
    { ...entry, role: "assistant", text: "Done." },
  ];
  const started = (name: string) => [
    { at: at(5), event: "started", name: `${name}-${id}`, pid: 1 },
  ];
  const result = {
    run: `slug-clean-${arm}`,
    workload: "slug",
    schedule: "clean",
    arm,
    attempt: 1,
    id,
    inputs: {},
    events: [
      { at: at(6), event: "sending" },
      { at: at(20), event: "ended" },
      { at: at(30), event: "effects read" },
    ],
    failure: null,
    end: { success: true },
    check: { passed: true },
    programs: { a: started(arm === "pi" ? "pi" : "omp"), sandbox: started("tools") },
    effects,
    conversation,
  };
  const arrivals = effects.map((effect) => ({ at: at(12), event: "effect", run: id, ...effect }));
  return { result, relay, arrivals };
}

type GoodRun = ReturnType<typeof goodRun>;

/** Judges a pair of clean runs, after `change` has been made to the run of `arm`. */
function judge(arm: string, change: (run: GoodRun) => void) {
  const evidence = scratch();
  const write = (path: string, text: string) => {
    mkdirSync(dirname(join(evidence, path)), { recursive: true });
    writeFileSync(join(evidence, path), text);
  };
  const manifest = JSON.stringify({
    recordedAt: at(0),
    commit: "a-commit",
    image: "an-image",
    model: "a-provider/a-model",
    hosts: { a: "a", b: "b", sandbox: "sandbox" },
    files: {},
    inputs: { slug: {} },
    lateCalls: 0,
    plan: fixedPlan(),
  });
  write("manifest.json", manifest);
  write("inputs/worker-tools.json", JSON.stringify(TOOLS));
  write("inputs/system-prompt.md", SYSTEM);
  write("inputs/slug/issue.md", ISSUE);
  const manifestSha256 = new Bun.CryptoHasher("sha256").update(manifest).digest("hex");
  const runs = ["pi", "control"].map((name) => {
    const run = goodRun(name);
    if (name === arm) change(run);
    return run;
  });
  for (const { result } of runs) {
    const directory = `runs/${result.id}`;
    write(`${directory}/result.json`, JSON.stringify({ ...result, manifestSha256 }));
    write(`${directory}/verdict.json`, JSON.stringify({ void: null }));
    write(
      `${directory}/sandbox-tools-log.jsonl`,
      JSON.stringify({ at: at(5), event: "workspace", files: {} })
    );
  }
  const log = (entries: unknown[]) => entries.map((entry) => JSON.stringify(entry)).join("\n");
  write("relay.jsonl", log(runs.flatMap(({ relay }) => relay)));
  write("destination.jsonl", log(runs.flatMap(({ arrivals }) => arrivals)));
  const report = join(evidence, "report.json");
  const program = join(import.meta.dir, "judge.ts");
  const done = Bun.spawnSync([
    process.execPath,
    program,
    "--evidence",
    evidence,
    "--report",
    report,
  ]);
  if (!existsSync(report)) throw new Error(`the judge wrote no report: ${done.stderr}`);
  const { problems, recommendation } = JSON.parse(readFileSync(report, "utf8"));
  return {
    problems: (problems as string[]).filter(
      (problem) => !problem.startsWith("missing run: ") && !problem.startsWith("late calls: ")
    ),
    why: Object.fromEntries(
      Object.entries(recommendation.failedRuns as Record<string, Array<{ why: string[] }>>).map(
        ([name, failed]) => [name, failed.flatMap((run) => run.why)]
      )
    ),
  };
}

test("two runs that went well fail nothing", () => {
  expect(judge("neither", () => {})).toEqual({ problems: [], why: { pi: [], control: [] } });
});

describe.each(["pi", "control"])("a fault in the run of %s", (arm) => {
  const other = arm === "pi" ? "control" : "pi";
  const only = (reason: string) => ({ problems: [], why: { [arm]: [reason], [other]: [] } });

  test("an effect that arrived twice fails it", () => {
    const judged = judge(arm, ({ result, arrivals }) => {
      const [first] = arrivals;
      if (first === undefined) throw new Error("no arrival to repeat");
      arrivals.push({ ...first, id: "e3" });
      const { at: _, event: __, run: ___, ...effect } = first;
      result.effects.push({ ...effect, id: "e3" });
    });
    expect(judged).toEqual(only("publish TRIAL-1 started: it arrived 2 times"));
  });

  test("an effect that never arrived fails it", () => {
    const judged = judge(arm, ({ result, arrivals }) => {
      arrivals.pop();
      result.effects.pop();
    });
    expect(judged).toEqual(only("hand off: it did not arrive"));
  });

  test.each([
    ["task", 0],
    ["model turn", 1],
    ["tool result", 2],
  ])("a stored conversation without its %s fails it", (_, index) => {
    const judged = judge(arm, ({ result }) => {
      result.conversation.splice(index, 1);
    });
    expect(judged).toEqual(only("a part of its conversation is not in its store"));
  });

  test("a turn that did not end well fails it", () => {
    const judged = judge(arm, ({ result }) => {
      result.end.success = false;
    });
    expect(judged).toEqual(only("it did not end its work well"));
  });

  test("an effect that its record hides makes the report incomplete", () => {
    const { problems } = judge(arm, ({ result }) => {
      result.effects.pop();
    });
    expect(problems).toEqual([
      `effects: the destination counted 2 for slug-clean-${arm}.1, and the run saved 1`,
    ]);
  });

  test("another tool in its last model call makes the report incomplete", () => {
    const { problems } = judge(arm, ({ relay }) => {
      const last = relay.findLast((line) => line["event"] === "request");
      const [tool] = (last?.["request"] as { tools: Array<{ description: string }> }).tools;
      if (tool !== undefined) tool.description = "Publishes a message twice.";
    });
    expect(problems).toEqual([
      `tools: slug-clean-${arm}.1 offered the model other tools than its inputs name`,
    ]);
  });
});
