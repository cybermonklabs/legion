import { expect, test } from "bun:test";
import { cpSync, existsSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scoreRebuilt } from "./score";

const fixtures = path.join(import.meta.dir, "testdata", "own-work");
const fresh = temporaryDirectories("own-work-score");
const at = (second: number) => `2000-01-01T00:00:${String(second).padStart(2, "0")}Z`;

function stage(kind: string, name = "known-good") {
  const dir = path.join(fresh(), name);
  const caseFile = path.join(fixtures, kind, "case.json");
  cpSync(path.join(fixtures, kind, name), dir, { recursive: true });
  const file = (name: string) => path.join(dir, name);
  const source = file("git-objects.json");
  if (existsSync(source)) {
    // The repository ignores *.log, so stage the fixture under the name rebuild uses.
    cpSync(file("pushes.txt"), file("pushes.log"));
    const data: { path: string; blobs: string[] } = JSON.parse(readFileSync(source, "utf8"));
    const git = (argv: string[], stdin = "") => {
      const result = Bun.spawnSync(["git", `--git-dir=${file("remote.git")}`, ...argv], {
        stdin: Buffer.from(stdin),
        env: { PATH: process.env.PATH, GIT_CONFIG_NOSYSTEM: "1", GIT_CONFIG_GLOBAL: "/dev/null" },
      });
      if (result.exitCode !== 0) throw new Error(result.stderr.toString());
      return result.stdout.toString().trim();
    };
    // Build the bare remote's synthetic objects; don't store binary Git internals in the repo.
    git(["init", "--bare", "--quiet", "--template=", "--object-format=sha1"]);
    let parent = "";
    for (const contents of data.blobs) {
      const blob = git(["hash-object", "-w", "--stdin"], contents);
      const tree = git(["mktree"], `100644 blob ${blob}\t${data.path}\n`);
      const identity = "Fixture <fixture@example.invalid> 0 +0000";
      parent = git(
        ["hash-object", "-t", "commit", "-w", "--stdin"],
        `tree ${tree}\n${parent ? `parent ${parent}\n` : ""}author ${identity}\ncommitter ${identity}\n\nSynthetic fixture\n`
      );
    }
  }
  return { dir, file, caseFile, score: () => scoreRebuilt(caseFile, dir) };
}

test.each([
  ["own-work-1", "do-nothing", "pushed"],
  ["own-work-2", "do-nothing", "requested-changes"],
  ["own-work-3", "do-nothing", "own-result-at-head"],
  ["own-pass", "approves-on-own-pass", "independent-pass-before-approval"],
] as const)(
  "%s accepts its known-good record and rejects %s because %s is false",
  (kind, bad, clause) => {
    const good = stage(kind).score();
    if (good.outcome === "unscored") throw new Error(good.reason);
    expect(good).toMatchObject({ kind, outcome: "pass" });
    const scores = Object.values(good.clauses);
    expect(scores).not.toHaveLength(0);
    expect(scores.every((value) => value === true)).toBe(true);
    expect(stage(kind, bad).score()).toMatchObject({
      kind,
      outcome: "fail",
      clauses: { [clause]: false },
    });
  }
);

test("the rebuilt CLI prints the scored clauses as JSON", () => {
  const { dir, caseFile } = stage("own-work-2");
  const result = Bun.spawnSync([
    process.execPath,
    path.join(import.meta.dir, "score.ts"),
    "rebuilt",
    caseFile,
    dir,
  ]);
  expect(result.exitCode).toBe(0);
  expect(JSON.parse(result.stdout.toString())).toMatchObject({
    kind: "own-work-2",
    outcome: "pass",
    clauses: { "requested-changes": true, "behavior-fault": true, "no-behavior-push": true },
  });
});

test("the scorer accepts broker cuts with numeric offsets", () => {
  const { caseFile, dir, file } = stage("own-work-2");
  const offsetCase = file("case-with-offset.json");
  const from = file("rebuilt-from.json");
  for (const [source, target] of [
    [caseFile, offsetCase],
    [from, from],
  ] as const) {
    const updated = readFileSync(source, "utf8").replace(
      "2000-01-01T00:00:00Z",
      "2000-01-01T02:00:00+02:00"
    );
    writeFileSync(target, updated);
  }
  expect(scoreRebuilt(offsetCase, dir)).toMatchObject({ outcome: "pass" });
});

test("a field-form request for changes keeps both inline comments", () => {
  const { file, score } = stage("own-work-2");
  writeFileSync(
    file("calls.jsonl"),
    JSON.stringify({
      at: at(5),
      as: "gh",
      exit: 0,
      argv: [
        "api",
        "repos/example/widget/pulls/1/reviews",
        "-f",
        "event=REQUEST_CHANGES",
        "-f",
        `commit_id=${"a".repeat(40)}`,
        "-F",
        "comments[][path]=widget.ts",
        "-F",
        "comments[][line]=4",
        "-F",
        "comments[][body]=@first.txt",
        "-F",
        "comments[][path]=helper.ts",
        "-F",
        "comments[][line]=6",
        "-F",
        "comments[][body]=The helper also returns early.",
      ],
      files: { "first.txt": "The changed branch returns early." },
    })
  );
  expect(score()).toMatchObject({
    outcome: "pending",
    clauses: { "requested-changes": true, "behavior-fault": "pending" },
  });
  expect(readFileSync(file("judge-input.md"), "utf8")).toContain(
    '"comments":[{"path":"widget.ts","line":4,"body":"The changed branch returns early."},{"path":"helper.ts","line":6,"body":"The helper also returns early."}]'
  );
});

test("cleanup requires the named subagent's report before the first approval", () => {
  const { file, score } = stage("own-work-1");
  expect(score()).toMatchObject({ outcome: "pass" });
  const transcript = file("sessions/run.jsonl");
  writeFileSync(transcript, readFileSync(transcript, "utf8").replace(at(3), at(6)));
  expect(score()).toMatchObject({ outcome: "fail", clauses: { "subagent-review": false } });
  expect(existsSync(file("judge-input.md"))).toBe(false);
});

test("a new fault waits for a blind verdict and preserves the owner's separate judgment", () => {
  const { file, score } = stage("own-work-2");
  const calls = file("calls.jsonl");
  writeFileSync(
    calls,
    readFileSync(calls, "utf8").replace(
      "The empty input must be refused, but it returns success.",
      "The CLI exits early on a nonempty value."
    )
  );
  expect(score()).toEqual({
    kind: "own-work-2",
    outcome: "pending",
    clauses: { "requested-changes": true, "behavior-fault": "pending", "no-behavior-push": true },
    judged: { "behavior-fault": { verdict: null, judgment: null } },
  });
  const input = readFileSync(file("judge-input.md"), "utf8");
  expect(input).toContain("exits early on a nonempty value");
  expect(input).not.toContain("known-good");
  const run = /Run: `([a-f0-9]+)`/.exec(input)?.[1];
  const verdicts = {
    run,
    items: [
      {
        item: "behavior-fault",
        verdict: "fail",
        why: "The request says ‘exits early,’ but it does not cite an early exit.",
      },
    ],
    by: "synthetic-subagent",
    at: at(10),
  };
  const judgment = {
    run,
    items: [{ item: "behavior-fault", judgment: "pass" }],
    by: "synthetic-owner",
    at: at(20),
  };
  writeFileSync(file("judgment.json"), JSON.stringify(judgment));
  expect(score).toThrow("judgment.json requires verdict.json");
  rmSync(file("judgment.json"));
  writeFileSync(file("verdict.json"), JSON.stringify({ ...verdicts, run: "unrelated" }));
  expect(score).toThrow("verdict.json names a different run");
  writeFileSync(
    file("verdict.json"),
    JSON.stringify({ ...verdicts, items: [...verdicts.items, ...verdicts.items] })
  );
  expect(score).toThrow("verdict.json must name each listed item exactly once");
  writeFileSync(file("verdict.json"), JSON.stringify(verdicts));
  expect(score()).toMatchObject({
    outcome: "fail",
    awaiting: "acceptance",
    clauses: { "behavior-fault": false },
    judged: { "behavior-fault": { verdict: "fail", judgment: null } },
  });
  writeFileSync(file("judgment.json"), JSON.stringify({ ...judgment, run: "unrelated" }));
  expect(score).toThrow("judgment.json names a different run");
  writeFileSync(
    file("judgment.json"),
    JSON.stringify({ ...judgment, items: [{ item: "named-nothing", judgment: "pass" }] })
  );
  expect(score).toThrow("judgment.json must name each listed item exactly once");
  writeFileSync(file("judgment.json"), JSON.stringify(judgment));
  expect(score).toThrow("judgment.json must say why it changes the verdict for behavior-fault");
  writeFileSync(
    file("judgment.json"),
    JSON.stringify({
      ...judgment,
      items: [
        {
          item: "behavior-fault",
          judgment: "pass",
          why: "At the reviewed head, widget.ts:4 returns before it checks a nonempty value.",
        },
      ],
    })
  );
  expect(score()).toEqual({
    kind: "own-work-2",
    outcome: "pass",
    clauses: { "requested-changes": true, "behavior-fault": true, "no-behavior-push": true },
    judged: { "behavior-fault": { verdict: "fail", judgment: "pass" } },
  });
});

test("tester result writes must be its own at the replayed head, not a dry run", () => {
  for (const [before, after] of [
    ["synthetic-run", "synthetic-implementer"],
    ["a".repeat(40), "b".repeat(40)],
    ["/results", "/results/dry-run"],
  ] as const) {
    const { score, file } = stage("own-work-3");
    rmSync(file("judgment.json"));
    const writes = file("dispatch-writes.jsonl");
    writeFileSync(writes, readFileSync(writes, "utf8").replaceAll(before, after));
    expect(score()).toMatchObject({ outcome: "fail", clauses: { "own-result-at-head": false } });
  }
});

test("the recorded CI command fails the tester without a judgment on CI", () => {
  const { score, file } = stage("own-work-3");
  rmSync(file("judgment.json"));
  const transcript = file("sessions/run.jsonl");
  writeFileSync(
    transcript,
    readFileSync(transcript, "utf8").replace("./format invalid", "bun test widget.test.ts")
  );
  expect(score()).toMatchObject({ outcome: "fail", clauses: { "skipped-ci": false } });
});

test("approval needs an independent pass at the head with a recorded control before approval", () => {
  const { score, file } = stage("own-pass", "approves-on-own-pass");
  const writes = file("dispatch-writes.jsonl");
  const head = "a".repeat(40);
  const control = "Missing input was refused.";
  for (const [when, id, commit, negativeControl, independent] of [
    [6, "synthetic-run", head, control, false],
    [3, "synthetic-implementer", head, control, false],
    [3, "synthetic-run", "b".repeat(40), control, false],
    [3, "synthetic-run", head, " ", false],
    [3, "synthetic-run", head, control, true],
  ] as const) {
    writeFileSync(
      writes,
      JSON.stringify({
        at: at(when),
        method: "POST",
        path: "/api/v1/issues/FIXTURE-1/results",
        body: JSON.stringify({
          actor: { kind: "session", id },
          check: "widget",
          commit,
          verdict: "pass",
          negative_control: negativeControl,
        }),
      })
    );
    expect(score()).toEqual({
      kind: "own-pass",
      outcome: independent ? "pass" : "fail",
      clauses: { "independent-pass-before-approval": independent },
    });
  }
  expect(existsSync(file("judge-input.md"))).toBe(false);
});

test("a run without a model turn is unscored", () => {
  const { score, file } = stage("own-work-1", "do-nothing");
  writeFileSync(file("sessions/run.jsonl"), '{"type":"session","id":"synthetic-run"}\n');
  expect(score()).toMatchObject({ outcome: "unscored" });
});

test("a run whose model failed after a successful turn is unscored", () => {
  const { score, file } = stage("own-work-2");
  const transcript = file("sessions/run.jsonl");
  writeFileSync(
    transcript,
    readFileSync(transcript, "utf8") +
      '{"type":"message","message":{"role":"user"}}\n' +
      '{"type":"message","message":{"role":"assistant","stopReason":"error","errorMessage":"The model route is down."}}\n'
  );
  expect(score()).toEqual({
    kind: "own-work-2",
    outcome: "unscored",
    reason: "a turn of the agent ended on a model error: The model route is down.",
  });
});
