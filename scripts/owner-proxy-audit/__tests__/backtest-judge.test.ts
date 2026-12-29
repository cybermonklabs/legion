import { afterEach, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  JUDGE_PROFILE,
  judgeCommand,
} from "../../../skills/owner-proxy/scripts/lib/graph-judge.ts";
import { readJudgeStream } from "../../../skills/owner-proxy/scripts/lib/graph-judge-output.ts";
import { caseJudgeRequest, judgeAnswerOf } from "../backtest-judge.ts";
import { scoreBacktest } from "../score.ts";

const directories = temporaryDirectories("backtest-judge");
const FIXTURE = join(import.meta.dir, "fixtures", "graph-agreement", "omp-json-no-tools.jsonl");

const savedEnv = { ...process.env };
afterEach(() => {
  for (const name of ["DISPATCH_TOKEN", "GH_TOKEN"]) {
    if (savedEnv[name] === undefined) delete process.env[name];
    else process.env[name] = savedEnv[name];
  }
});

test("the judge runs with the case's own HOME and the judge profile", async () => {
  const root = directories("judge");
  process.env.DISPATCH_TOKEN = "dispatch-secret";
  process.env.GH_TOKEN = "gh-secret";
  const home = join(root, "home");
  const request = await caseJudgeRequest({
    omp: "/opt/omp/bin/omp",
    dir: join(home, "packets", "case"),
    home,
    model: "acme-model-1",
    modelsFile: null,
  });
  const command = judgeCommand(request);

  expect(request.home).toBe(home);
  expect(request.home).not.toBe(savedEnv.HOME);
  expect(command.env.HOME).toBe(home);
  expect(request.settings.startsWith(home)).toBe(true);
  expect(command.cmd).toContain("--no-tools");
  const after = (flag: string) => command.cmd[command.cmd.indexOf(flag) + 1];
  expect(after("--profile")).toBe(JUDGE_PROFILE);
  expect(after("--config")).toBe(request.settings);
  const allowed = ["HOME", "PATH", "TMPDIR", "ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY"];
  expect(Object.keys(command.env).filter((name) => !allowed.includes(name))).toEqual([]);
  expect(Object.values(command.env)).not.toContain("dispatch-secret");
  expect(Object.values(command.env)).not.toContain("gh-secret");
});

test("a judge run that called, or was offered, any tool is excluded as contaminated, never scored", () => {
  const clean = readFileSync(FIXTURE, "utf8");
  const called = clean.replace(
    '"content":[{"type":"text","text":"The pull',
    '"content":[{"type":"toolCall","name":"read","arguments":{"path":"/etc/hosts"}},{"type":"text","text":"The pull'
  );
  const offered = clean.replace('"declared":[]', '"declared":["read"]');
  expect([called, offered]).not.toContain(clean);

  const answers = [clean, called, offered].map((stream) =>
    judgeAnswerOf({ ...readJudgeStream(stream), failure: null })
  );
  expect(answers.map((a) => a.excluded?.as ?? null)).toEqual([
    null,
    "contaminated",
    "contaminated",
  ]);
  const score = scoreBacktest(
    answers.map((answer, i) => ({ expected: "close", answer, dir: `case-${i}` }))
  );
  expect(score.excluded.contaminated).toBe(2);
  expect(score.overall).toMatchObject({ agreed: 1, total: 1 });
});
