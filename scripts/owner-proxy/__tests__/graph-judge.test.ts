import { afterAll, expect, test } from "bun:test";
import { chmodSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  answerOf,
  JUDGE_PROFILE,
  judgeCommand,
  prepareJudgeHome,
  readJudgeStream,
  runJudge,
} from "../graph/judge.ts";

const dir = mkdtempSync(join(tmpdir(), "graph-judge-"));
afterAll(() => rmSync(dir, { recursive: true, force: true }));
const STREAM = readFileSync(join(import.meta.dir, "fixtures", "omp-json-read.jsonl"), "utf8");

test("the judge runs in its own home and profile, with the read tool alone and no other service's credential", () => {
  const saved = { DISPATCH_TOKEN: process.env.DISPATCH_TOKEN, GH_TOKEN: process.env.GH_TOKEN };
  process.env.DISPATCH_TOKEN = "dispatch-secret";
  process.env.GH_TOKEN = "gh-secret";
  try {
    const c = judgeCommand({
      omp: "/bin/omp",
      dir: "/packet",
      home: "/judge-home",
      model: "anthropic/claude-x",
    });
    const flags = c.cmd.join(" ");
    expect(c.cmd[0]).toBe("/bin/omp");
    expect(flags).toContain(`--profile ${JUDGE_PROFILE}`);
    expect(flags).toContain("--tools read");
    expect(flags).toContain("--model anthropic/claude-x");
    for (const flag of [
      "--no-extensions",
      "--no-skills",
      "--no-rules",
      "--no-context-files",
      "--no-session",
      "--mode json",
      "-p",
    ]) {
      expect(flags).toContain(flag);
    }
    expect(c.cwd).toBe("/packet");
    expect(c.env.HOME).toBe("/judge-home");
    expect(
      Object.keys(c.env).every((k) =>
        ["HOME", "PATH", "TMPDIR", "ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY"].includes(k)
      )
    ).toBe(true);
    expect(Object.values(c.env)).not.toContain("dispatch-secret");
    expect(Object.values(c.env)).not.toContain("gh-secret");
  } finally {
    for (const [k, v] of Object.entries(saved)) {
      if (v === undefined) delete process.env[k];
      else process.env[k] = v;
    }
  }
});

test("the judge's home carries the operator's models file and nothing else of the profile", async () => {
  const models = join(dir, "models.yml");
  writeFileSync(models, "providers: {}\n");
  const home = join(dir, "home");
  await prepareJudgeHome(home, models);
  expect(
    readFileSync(join(home, ".omp", "profiles", JUDGE_PROFILE, "agent", "models.yml"), "utf8")
  ).toBe("providers: {}\n");
});

test("the stream gives the session, the tools called, the reads, the final text and the cost", () => {
  const s = readJudgeStream(STREAM);
  expect(s).toMatchObject({
    session: "01930000-0000-7000-8000-0000000000aa",
    tools: ["read"],
    reads: ["record.md"],
    cost: 0.75,
  });
  expect(s.text).toContain("```json");
});

test("a call of any tool but read is named", () => {
  const written = STREAM.replace('"name":"read"', '"name":"write"');
  expect(readJudgeStream(written).tools).toEqual(["write"]);
});

test("the answer is the last fenced JSON object of the final text", () => {
  expect(
    answerOf('x\n```json\n{"verdict": null}\n```\nthen\n```json\n{"verdict": "ask"}\n```')
  ).toEqual({ verdict: "ask" });
  expect(answerOf('{"verdict": "link"}')).toEqual({ verdict: "link" });
  expect(answerOf("no JSON here")).toBeNull();
});

test("a timed-out judge fails promptly even when a descendant keeps its output pipes open", async () => {
  // A real descendant must hold the OS pipe open; a fake clock cannot exercise that condition.
  const bin = join(dir, "hanging-judge");
  writeFileSync(bin, "#!/bin/sh\nsleep 2 &\nwait\n");
  chmodSync(bin, 0o755);
  const started = Date.now();
  const result = await runJudge(
    { omp: bin, dir, home: join(dir, "home"), model: "unused" },
    "Judge the record.",
    50
  );
  expect(result.failure).toContain("ran past");
  expect(Date.now() - started).toBeLessThan(1_000);
});

test("a killed judge is a failure even if it printed a verdict before its process died", async () => {
  const bin = join(dir, "killed-judge");
  writeFileSync(
    bin,
    `#!/bin/sh\nprintf '%s\\n' '${JSON.stringify({
      type: "message_end",
      message: {
        role: "assistant",
        content: [{ type: "text", text: '{"verdict":"close"}' }],
      },
    })}'\nkill -KILL $$\n`
  );
  chmodSync(bin, 0o755);
  const result = await runJudge(
    { omp: bin, dir, home: join(dir, "home"), model: "unused" },
    "Judge the record.",
    1_000
  );
  expect(result.failure).not.toBeNull();
});
