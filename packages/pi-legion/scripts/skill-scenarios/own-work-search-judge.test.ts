import { expect, it } from "bun:test";
import { mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { approved, exampleCandidate, findingText } from "./own-work-search-fixtures";
import {
  applyJudgment,
  Judge,
  JudgeFailure,
  judgeCandidate,
  judgeHome,
  judgeModels,
} from "./own-work-search-judge";
import { SearchRecord } from "./own-work-search-record";

it("uses the same test of behavior in the search and scoring rubrics", async () => {
  const sections = await Promise.all(
    ["own-work.md", "own-work-kinds.md"].map(async (name) => {
      const rubric = await readFile(new URL(`rubrics/${name}`, import.meta.url), "utf8");
      const section = rubric
        .split(/(?=^## )/m)
        .find((part) => part.startsWith("## The test of behavior\n"));
      expect(section).toBeDefined();
      return section;
    })
  );
  expect(sections[1]).toBe(sections[0]);
});

it("runs a tool-free judge with an empty home, reuses an identical judgment, and drops a three-attempt failure", async () => {
  const dir = await mkdtemp(path.join(tmpdir(), "own-work-search-judge."));
  const record = new SearchRecord(dir);
  const candidate = exampleCandidate();
  let attempts = 0;
  let fail = true;
  const homes = new Set<string>();
  const judge = new Judge(
    dir,
    {
      PATH: "/example/bin",
      OPENAI_BASE_URL: "https://model.example.invalid",
      GH_TOKEN: fixtureSecret("gh"),
      OMP_SESSION_STORAGE: "sql",
      ANTHROPIC_API_KEY: fixtureSecret("anth"),
    },
    async (args, cwd, env) => {
      attempts++;
      expect(args).toContain("--no-tools");
      expect(args).not.toContain("--approval-mode");
      expect(Object.keys(env).sort()).toEqual(["HOME", "OPENAI_BASE_URL", "PATH", "TMPDIR"]);
      const home = env.HOME ?? "";
      expect(cwd).not.toBe(home);
      expect(await readdir(home)).toEqual([]);
      homes.add(home);
      expect(args.join(" ")).not.toContain(findingText);
      if (fail) throw new Error("No judge output");
      return JSON.stringify(approved);
    }
  );
  try {
    const failure = await Promise.allSettled([judgeCandidate(judge, candidate)]);
    const outcome = failure[0];
    expect(outcome?.status).toBe("rejected");
    if (outcome?.status !== "rejected") throw new Error("Expected a single judge failure");
    expect(outcome.reason).toBeInstanceOf(JudgeFailure);
    expect(applyJudgment(candidate, outcome, record.note)).toBeUndefined();
    expect(attempts).toBe(3);
    expect(homes.size).toBe(3);
    expect(record.drops).toEqual({ judge: 1 });

    fail = false;
    const judgment = await judgeCandidate(judge, candidate);
    expect(judgment?.verdict).toEqual(approved);
    await expect(judgeCandidate(judge, candidate)).resolves.toEqual(judgment);
    expect(attempts).toBe(4);
    expect(applyJudgment(candidate, { status: "fulfilled", value: judgment }, record.note)).toEqual(
      {
        id: "Review31",
        review: "behavior",
        ownPass: "unknown",
        behaviorFindings: [1],
      }
    );
    expect(record.drops).toEqual({ judge: 1, "own-pass": 1 });
    const drops = (await readFile(path.join(dir, "drops.jsonl"), "utf8"))
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(drops.map(({ stage }) => stage)).toEqual(["judge", "own-pass"]);
    await judge.judge("Review31", { changedInput: true });
    expect(attempts).toBe(5);
  } finally {
    await rm(dir, { recursive: true });
  }
});

it("gives a fresh judge home only the selected provider's entry of the named models file", async () => {
  const dir = await mkdtemp(path.join(tmpdir(), "own-work-search-judge-home."));
  try {
    const models = path.join(dir, "models.yml");
    await writeFile(
      models,
      [
        "providers:",
        "  openai:",
        "    baseUrl: https://model.example.invalid/v1",
        "    apiKey: '!cat /example/keys/openai'",
        "  anthropic:",
        "    baseUrl: https://other.example.invalid",
        "    apiKey: '!cat /example/keys/anthropic'",
        "",
      ].join("\n")
    );
    const copied = async (env: NodeJS.ProcessEnv) => {
      const selected = await judgeModels({ OWN_WORK_JUDGE_MODELS: models, ...env });
      const home = await judgeHome(dir, selected);
      expect(await readdir(path.join(home, ".omp", "agent"))).toEqual(["models.yml"]);
      return Bun.YAML.parse(await readFile(path.join(home, ".omp", "agent", "models.yml"), "utf8"));
    };
    expect(await copied({})).toEqual({
      providers: {
        openai: {
          baseUrl: "https://model.example.invalid/v1",
          apiKey: "!cat /example/keys/openai",
        },
      },
    });
    expect(await copied({ OWN_WORK_JUDGE_MODEL: "anthropic/example" })).toEqual({
      providers: {
        anthropic: {
          baseUrl: "https://other.example.invalid",
          apiKey: "!cat /example/keys/anthropic",
        },
      },
    });
    expect(await judgeModels({})).toBeUndefined();
    expect(await readdir(await judgeHome(dir, undefined))).toEqual([]);
    const homes = async () =>
      (await readdir(dir)).filter((name) => name.startsWith("judge-home.")).length;
    const made = await homes();
    await expect(
      judgeModels({ OWN_WORK_JUDGE_MODELS: path.join(dir, "absent.yml") })
    ).rejects.toThrow();
    await expect(
      judgeModels({ OWN_WORK_JUDGE_MODELS: models, OWN_WORK_JUDGE_MODEL: "google/example" })
    ).rejects.toThrow("has no provider block google");
    expect(await homes()).toBe(made);
  } finally {
    await rm(dir, { recursive: true });
  }
});
