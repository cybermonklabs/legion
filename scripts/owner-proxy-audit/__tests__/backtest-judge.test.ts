import { afterEach, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { graphAskLine } from "../../owner-proxy/graph/ask-marker.ts";
import { JUDGE_PROFILE, judgeCommand, readJudgeStream } from "../../owner-proxy/graph/judge.ts";
import { caseJudgeRequest, judgeAnswerOf, refusalOf } from "../backtest-judge.ts";
import { scoreBacktest } from "../score.ts";
import { askAnswer, CLOSE_ANSWER, ITEM, judgedAs } from "./agreement-fixtures.ts";

const directories = temporaryDirectories("backtest-judge");
const FIXTURE = join(import.meta.dir, "fixtures", "graph-agreement", "omp-json-no-tools.jsonl");

const savedEnv = { ...process.env };
afterEach(() => {
  for (const name of ["DISPATCH_TOKEN", "GH_TOKEN"]) {
    if (savedEnv[name] === undefined) delete process.env[name];
    else process.env[name] = savedEnv[name];
  }
});

test("an answer the judge's caller would refuse is never scored: a bad act, an empty or marker-only question, a verdict with needs, malformed needs, an entry too large, no JSON", () => {
  const refused = [
    { ...CLOSE_ANSWER, act: undefined },
    { ...CLOSE_ANSWER, act: { ...CLOSE_ANSWER.act, status: "finished" } },
    { ...CLOSE_ANSWER, act: { type: "link", urls: ["https://dispatch.example/issues/ACME-3"] } },
    askAnswer(""),
    askAnswer(`\n${graphAskLine(ITEM)}\n`),
    { ...CLOSE_ANSWER, needs: { search: ["acme renewal"], issues: [] } },
    { verdict: null, act: null, needs: { search: "acme renewal" } },
    // A reason under 2,000 characters whose entry passes 16 KiB in 3-byte characters.
    { ...CLOSE_ANSWER, reason: "\u2603".repeat(1_999), evidence: ["\u2603".repeat(2_000)] },
  ];
  for (const json of refused) expect(refusalOf(judgedAs(json), ITEM, "ACME")).not.toBeNull();
  const prose = { verdict: null, text: "Done.", excluded: null, models: [] };
  expect(refusalOf(prose, ITEM, "ACME")).not.toBeNull();
  // Controls: the judge's caller takes each of these.
  const taken = [
    CLOSE_ANSWER,
    askAnswer(`Does Ada review acme/graph#4?\n\n${graphAskLine(ITEM)}`),
    { verdict: null, act: null, reason: "Nothing settles it yet." },
    { ...CLOSE_ANSWER, needs: { search: [], issues: [] } },
  ];
  for (const json of taken) expect(refusalOf(judgedAs(json), ITEM, "ACME")).toBeNull();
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

test("a judge run with a model call that carried no price is left out as unpriced, never as contaminated", () => {
  const clean = readFileSync(FIXTURE, "utf8");
  const unpriced = clean.replace('"usage":{"cost":{"total":0.25}},', "");
  expect(unpriced).not.toBe(clean);

  const answer = judgeAnswerOf({ ...readJudgeStream(unpriced), failure: null });
  expect(answer.excluded?.as).toBe("unpriced");
  const score = scoreBacktest([{ expected: "close", answer, dir: "case-0" }]);
  expect(score.excluded).toMatchObject({ contaminated: 0, unpriced: 1 });
  expect(score.overall.total).toBe(0);
});
