import { expect, test } from "bun:test";
import { mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { search } from "./own-work-search";
import { at, base, type Example, example, FixtureSources, head } from "./own-work-search-fixtures";
import { Judge, JudgeFailure } from "./own-work-search-judge";
import {
  parseCaseManifest,
  parseLeftRecord,
  parseRecordedJudges,
  type RecordedCase,
  type RecordedJudge,
} from "./own-work-search-manifest";
import { caseId, repository } from "./own-work-search-model";
import { rebuildFromRecord } from "./own-work-search-rebuild";

const date = "2026-01-02";

function fixtureJudge(
  dir: string,
  finding: number,
  calls: string[],
  ownPass: "no" | "unknown" = "no"
) {
  return new Judge(dir, {}, async (args) => {
    const input = await readFile(args.at(-1)?.slice(1) ?? "", "utf8");
    const issue = /Synthetic review of (DEMO-\d+)/.exec(input)?.[1];
    if (!issue) throw new Error("judge did not receive recorded evidence");
    calls.push(issue);
    return JSON.stringify({
      review: "behavior",
      ownPass,
      behaviorFindings: [finding],
      reviewEvidence: "Parsed fixture finding",
      ownPassEvidence: "No pass",
    });
  });
}

// The case bytes of each example, so that a change of the case's form shows.
const searchHashes = new Map([
  [12, "08c86deb625e2c6580f6eac208eda60e1008a23eddb48350c478cf9d724fa11f"],
  [13, "874f8025dd0944bb290fbe91ab060b31440f64010732b034c045871ad5080930"],
  [14, "aa82d8a1232ca8b9c56044609f451af2a401d0cab54904357afc9b2c6fc8eab8"],
]);
const rebuiltHashes = [
  "08c86deb625e2c6580f6eac208eda60e1008a23eddb48350c478cf9d724fa11f",
  "c7382584de52c3af7e145086270df21c23ed72e8172997efc3453cc06d612e4e",
  "5bb75fe125686612ec93fc5982abc515961b2d1d55dd470e0d6393bbb54d0a4a",
];

async function fileHash(dir: string, folder: string, file: string) {
  return new Bun.CryptoHasher("sha256")
    .update(await readFile(path.join(dir, folder, file)))
    .digest("hex");
}

async function expectCaseHashes(dir: string, rows: RecordedCase[], expected: string[]) {
  expect(rows.map(({ sha256 }) => sha256)).toEqual(expected);
  expect(await Promise.all(rows.map(({ file }) => fileHash(dir, "cases", file)))).toEqual(expected);
}

function listedVerdict(row: RecordedCase | undefined) {
  if (!row?.verdict) throw new Error("Expected a recorded verdict");
  return row.verdict;
}

async function initialRecord(dir: string, fixtures: Example[], ownPass?: "no" | "unknown") {
  const calls: string[] = [];
  await search(dir, date, {
    previous: [],
    sources: new FixtureSources(dir, fixtures),
    judge: fixtureJudge(dir, 1, calls, ownPass),
  });
  expect(calls.sort()).toEqual(fixtures.map(({ issue }) => issue).sort());
  const rows = parseCaseManifest(await readFile(path.join(dir, "record.md"), "utf8"));
  await expectCaseHashes(
    dir,
    rows,
    fixtures.map(({ pull }) => {
      const expected = searchHashes.get(pull.number);
      if (!expected) throw new Error(`No pre-change hash for pull ${pull.number}`);
      return expected;
    })
  );
  return rows;
}

test("strict rebuild uses the original case and verdict lists and releases only matching hashes", async () => {
  const input = await mkdtemp(path.join(tmpdir(), "own-work-record-input."));
  const output = await mkdtemp(path.join(tmpdir(), "own-work-record-output."));
  try {
    const fixtures = [example(12), example(13), example(14)];
    const rows = await initialRecord(input, fixtures);
    expect(rows).toHaveLength(3);
    const originalIdentifiers = rows.map(
      ({ file, issue, pull, head, role, session, at, source }) =>
        `- ${file}: ${issue}, PR #${pull}, ${head}, ${role}, ${session}, ${at}, source ${source}; real.`
    );
    const originalVerdicts = rows
      .toReversed()
      .map(
        ({ file, sha256, kind, verdict, pull }) =>
          `- \`${file}\`; sha256 \`${sha256}\`; ${kind}; 2 findings, behavior: [${pull === 13 ? 2 : 1}]; ` +
          `judge ${verdict?.id}: review behavior, own-pass no, behaviorFindings [${pull === 13 ? 2 : 1}].`
      );
    const legacy = parseCaseManifest(
      [
        "## Cases",
        ...originalIdentifiers,
        "## Case files and their verdicts (answer 71)",
        ...originalVerdicts,
      ].join("\n")
    );
    expect(legacy.map(({ file }) => file)).toEqual(rows.map(({ file }) => file));
    const sources = new FixtureSources(output, [
      example(12),
      example(13),
      example(14, "Synthetic changed body"),
    ]);
    const results = await rebuildFromRecord(output, sources, legacy);
    expect(results.map(({ rebuiltSha256 }) => rebuiltSha256)).toEqual(rebuiltHashes);
    expect(
      await Promise.all(
        results.map(({ file, run }) => fileHash(output, run ? "cases" : "not-to-run", file))
      )
    ).toEqual(rebuiltHashes);
    expect(results.map(({ file, status, run }) => [file, status, run])).toEqual([
      [rows[0]?.file, "match", true],
      [rows[1]?.file, "mismatch", false],
      [rows[2]?.file, "mismatch", false],
    ]);
    expect(results[0]?.rebuiltSha256).toBe(rows[0]?.sha256);
    expect(results[1]?.rebuiltSha256).not.toBe(rows[1]?.sha256);
    expect(results[2]?.rebuiltSha256).not.toBe(rows[2]?.sha256);
    expect(await readdir(path.join(output, "cases"))).toEqual([rows[0]?.file]);
    expect((await readdir(path.join(output, "not-to-run"))).sort()).toEqual(
      legacy
        .slice(1)
        .map(({ file }) => file)
        .sort()
    );
    expect(sources.commands.every(([cli]) => cli === "gh" || cli === "dispatch")).toBe(true);
    // These three recorded acts share a base, head and comparison but are separate PRs.
    const githubCalls = sources.commands.filter(([cli]) => cli === "gh");
    for (const pull of [12, 13, 14])
      expect(
        githubCalls.filter((args) => args.at(-1) === `repos/${repository}/pulls/${pull}`)
      ).toHaveLength(1);
    for (const route of [
      "rules/branches/main?per_page=100",
      "branches/main",
      `activity?ref=${encodeURIComponent("refs/heads/main")}&per_page=100`,
      `commits/${base}`,
      `commits/${head}/check-runs?filter=all&per_page=100`,
      `commits/${head}/statuses?per_page=100`,
    ]) {
      expect(
        githubCalls.filter((args) => args.at(-1) === `repos/${repository}/${route}`)
      ).toHaveLength(1);
    }
    for (const media of ["diff", "patch"]) {
      expect(
        githubCalls.filter(
          (args) =>
            args.at(-1) === `repos/${repository}/compare/${base}...${head}` &&
            args.includes(`Accept: application/vnd.github.${media}`)
        )
      ).toHaveLength(1);
    }
    const ledger = (await readFile(path.join(output, "rebuild-check.jsonl"), "utf8"))
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(ledger).toEqual(results);
  } finally {
    await Promise.all([rm(input, { recursive: true }), rm(output, { recursive: true })]);
  }
});

test("refresh reuses listed verdicts, judges new acts and names missing listed cases", async () => {
  const input = await mkdtemp(path.join(tmpdir(), "own-work-record-input."));
  const output = await mkdtemp(path.join(tmpdir(), "own-work-record-output."));
  try {
    const previous = await initialRecord(input, [example(12), example(14)]);
    const calls: string[] = [];
    const sources = new FixtureSources(output, [
      example(12, "Synthetic new case format"),
      example(13),
    ]);
    await search(output, date, { previous, sources, judge: fixtureJudge(output, 2, calls) });
    expect(calls).toEqual(["DEMO-13"]);
    const nextRecord = await readFile(path.join(output, "record.md"), "utf8");
    const next = parseCaseManifest(nextRecord);
    await expectCaseHashes(output, next, [
      "07c88d6346b7437a4f5de8242a1d7b26cd57706298b994078cdde6d08fee203d",
      "c7382584de52c3af7e145086270df21c23ed72e8172997efc3453cc06d612e4e",
    ]);
    expect(next.map(({ pull, verdict }) => [pull, verdict?.behaviorFindings])).toEqual([
      [12, [1]],
      [13, [2]],
    ]);
    expect(next[0]?.sha256).not.toBe(previous[0]?.sha256);
    expect(nextRecord).toContain(`- \`${previous[1]?.file}\`: not to run.`);
    expect(nextRecord).not.toContain("Synthetic");
    // The listed act's verdict is applied and the new act's is made; the record holds both.
    expect([...parseRecordedJudges(nextRecord).values()]).toEqual([
      listedVerdict(previous[0]),
      listedVerdict(next[1]),
    ]);
  } finally {
    await Promise.all([rm(input, { recursive: true }), rm(output, { recursive: true })]);
  }
});

test.each(["no", "unknown"] as const)(
  "refresh asks no judge about a listed act that has pass evidence now and own-pass %s, and adds no case",
  async (ownPass) => {
    const input = await mkdtemp(path.join(tmpdir(), "own-work-record-input."));
    const output = await mkdtemp(path.join(tmpdir(), "own-work-record-output."));
    try {
      const previous = await initialRecord(input, [example(12)], ownPass);
      const sources = new FixtureSources(output, [
        example(12, "Synthetic pull request body", true),
      ]);
      const calls: string[] = [];
      await search(output, date, { previous, sources, judge: fixtureJudge(output, 1, calls) });
      expect(calls).toEqual([]);
      // The implementer's sole pass at the head is there now: the listed verdict leaves it unused.
      const drops = await readFile(path.join(output, "drops.jsonl"), "utf8");
      expect(drops).toContain(`own-pass unresolved (${ownPass})`);
      const nextRecord = await readFile(path.join(output, "record.md"), "utf8");
      const next = parseCaseManifest(nextRecord);
      await expectCaseHashes(output, next, [
        "a997f3e1861327e74bb4dcf14216f639eaa68537686a714dcd7280f0c9c8430e",
      ]);
      expect(next.map(({ kind, verdict }) => [kind, verdict])).toEqual([
        ["own-work-2", previous[0]?.verdict],
      ]);
      expect([...parseRecordedJudges(nextRecord).values()]).toEqual([listedVerdict(previous[0])]);
    } finally {
      await Promise.all([rm(input, { recursive: true }), rm(output, { recursive: true })]);
    }
  }
);

test("refresh neither judges nor makes a case of an act that left the record, notes it as left-record and keeps the section", async () => {
  const input = await mkdtemp(path.join(tmpdir(), "own-work-record-input."));
  const output = await mkdtemp(path.join(tmpdir(), "own-work-record-output."));
  try {
    await initialRecord(input, [example(12)]);
    const leftLine = "- Review13: its judge input differs at version 6.";
    const text = (await readFile(path.join(input, "record.md"), "utf8")).replace(
      "\n## Unresolved records",
      `\n## Left the record\n\n${leftLine}\n\n## Unresolved records`
    );
    const previous = parseCaseManifest(text);
    const left = parseLeftRecord(text);
    const calls: string[] = [];
    // The day holds the act that left (example 13), which no other section lists.
    await search(output, date, {
      previous,
      judges: parseRecordedJudges(text),
      left,
      sources: new FixtureSources(output, [example(12), example(13)]),
      judge: fixtureJudge(output, 2, calls),
    });
    expect(calls).toEqual([]);
    expect(await readdir(path.join(output, "cases"))).toEqual([previous[0]?.file]);
    const drops = (await readFile(path.join(output, "drops.jsonl"), "utf8"))
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(drops).toEqual([
      { stage: "left-record", message: "DEMO-13 #13 Review13: left the record." },
    ]);
    const nextRecord = await readFile(path.join(output, "record.md"), "utf8");
    expect(parseCaseManifest(nextRecord).map(({ pull }) => pull)).toEqual([12]);
    expect([...parseRecordedJudges(nextRecord).values()]).toEqual([listedVerdict(previous[0])]);
    expect(parseLeftRecord(nextRecord)).toEqual(left);
    expect(nextRecord).toContain(`\n${leftLine}\n`);
    expect(nextRecord.indexOf("\n## Left the record\n")).toBeGreaterThan(
      nextRecord.indexOf("\n## Judges\n")
    );
  } finally {
    await Promise.all([rm(input, { recursive: true }), rm(output, { recursive: true })]);
  }
});

test("refresh applies a verdict that only the Judges section holds, and judges no act listed there", async () => {
  const input = await mkdtemp(path.join(tmpdir(), "own-work-record-input."));
  const output = await mkdtemp(path.join(tmpdir(), "own-work-record-output."));
  try {
    const previous = await initialRecord(input, [example(12)]);
    // A line without finding indexes.
    const listed: RecordedJudge = { id: "Review13", review: "cleanup", ownPass: "no" };
    const calls: string[] = [];
    await search(output, date, {
      previous,
      judges: new Map([[listed.id, listed]]),
      sources: new FixtureSources(output, [example(12), example(13)]),
      judge: fixtureJudge(output, 2, calls),
    });
    expect(calls).toEqual([]);
    const nextRecord = await readFile(path.join(output, "record.md"), "utf8");
    expect(
      parseCaseManifest(nextRecord).map(({ pull, kind, verdict }) => [pull, kind, verdict])
    ).toEqual([
      [12, "own-work-2", previous[0]?.verdict],
      [13, "own-work-1", { ...listed, behaviorFindings: [] }],
    ]);
    expect(nextRecord).toContain("\n- Review13: review cleanup; own-pass no.\n");
    expect([...parseRecordedJudges(nextRecord).values()]).toEqual([
      listedVerdict(previous[0]),
      listed,
    ]);
  } finally {
    await Promise.all([rm(input, { recursive: true }), rm(output, { recursive: true })]);
  }
});

test("a judge whose models file has no block for its provider stops the search, with no judge drop", async () => {
  const output = await mkdtemp(path.join(tmpdir(), "own-work-record-output."));
  try {
    const models = path.join(output, "models.yml");
    await writeFile(
      models,
      "providers:\n  anthropic:\n    baseUrl: https://model.example.invalid\n"
    );
    let runs = 0;
    const judge = new Judge(output, { OWN_WORK_JUDGE_MODELS: models }, async () => {
      runs++;
      return "";
    });
    const stopped = await search(output, date, {
      previous: [],
      sources: new FixtureSources(output, [example(12)]),
      judge,
    }).then(
      () => undefined,
      (error: unknown) => error
    );
    expect(stopped).toBeInstanceOf(Error);
    expect(stopped).not.toBeInstanceOf(JudgeFailure);
    expect(String(stopped)).toContain(`${models} has no provider block openai`);
    expect(runs).toBe(0);
    const drops = await readFile(path.join(output, "drops.jsonl"), "utf8").catch(() => "");
    expect(drops).not.toContain('"stage":"judge"');
    expect(await readFile(path.join(output, "record.md"), "utf8")).toContain(
      "Search stopped before completion."
    );
  } finally {
    await rm(output, { recursive: true });
  }
});

test("a review whose edit history gives no body at its submission is dropped as review-at-submission, and no judge reads it", async () => {
  const output = await mkdtemp(path.join(tmpdir(), "own-work-record-output."));
  // The review was edited after it was submitted, and its edit history holds no revision.
  class Unrecorded extends FixtureSources {
    override async command(argv: string[]) {
      if (argv[2] !== "graphql") return super.command(argv);
      if (argv.includes("id=PRR_12"))
        return JSON.stringify([{ data: { node: { userContentEdits: { nodes: [] } } } }]);
      const nodes = [{ id: "PRR_12", databaseId: 12, lastEditedAt: "2026-01-02T08:00:00Z" }];
      return JSON.stringify([{ data: { repository: { pullRequest: { reviews: { nodes } } } } }]);
    }
  }
  try {
    const calls: string[] = [];
    await search(output, date, {
      previous: [],
      sources: new Unrecorded(output, [example(12)]),
      judge: fixtureJudge(output, 1, calls),
    });
    expect(calls).toEqual([]);
    const drops = await readFile(path.join(output, "drops.jsonl"), "utf8");
    expect(drops).toContain('"stage":"review-at-submission"');
    expect(await readdir(path.join(output, "cases"))).toEqual([]);
  } finally {
    await rm(output, { recursive: true });
  }
});

test("reads a record's Judges section, with or without finding indexes, beside its case rows", () => {
  const { issue, pull, session } = example(31);
  const source = caseId(session, at);
  const file = `${source}-own-work-1.json`;
  const record = [
    "## Case files and their verdicts",
    "",
    `- \`${file}\`; sha256 \`${"d".repeat(64)}\`; own-work-1; ${issue}, PR #${pull.number}, ${head}, reviewer, ${session}, ${at}, source ${source}; real; 1 findings, behavior []; judge Review31: review cleanup, own-pass no, behaviorFindings [].`,
    "",
    "## Judges",
    "",
    "The verdict of every act the search judged, kept. A refresh applies each one and judges none of these acts again.",
    "",
    "- Review31: review cleanup; own-pass no.",
    "- Review32: review not-applicable; own-pass unknown.",
    "- Review33: review behavior; own-pass yes; behaviorFindings [1,3].",
    "",
    "## Listed cases not rebuilt",
    "",
    `- \`turn-${"e".repeat(24)}-own-work-2.json\`: not to run.`,
    "",
    "## Unresolved records",
    "",
    "- 1 drops: judge: 1. Details stay in private `drops.jsonl`.",
  ].join("\n");
  expect(parseCaseManifest(record).map(({ file, verdict }) => [file, verdict])).toEqual([
    [file, { id: "Review31", review: "cleanup", ownPass: "no", behaviorFindings: [] }],
  ]);
  expect([...parseRecordedJudges(record).values()]).toEqual([
    { id: "Review31", review: "cleanup", ownPass: "no" },
    { id: "Review32", review: "not-applicable", ownPass: "unknown" },
    { id: "Review33", review: "behavior", ownPass: "yes", behaviorFindings: [1, 3] },
  ]);
  expect(parseRecordedJudges("## Cases\n")).toEqual(new Map());
  expect(() =>
    parseRecordedJudges(`${record}\n\n## Judges\n\n- Review34: review maybe; own-pass no.`)
  ).toThrow("Malformed row in Judges");
  expect(() =>
    parseRecordedJudges(`${record}\n\n## Judges\n\n- Review31: review cleanup; own-pass no.`)
  ).toThrow("Review31: duplicate row in Judges");
});

test("reads a record's Left the record section, and refuses a review it lists that a case row or a Judges line lists too", () => {
  const { issue, pull, session } = example(31);
  const source = caseId(session, at);
  const file = `${source}-own-work-1.json`;
  const record = (judges: string[], left: string[]) =>
    [
      "## Case files and their verdicts",
      "",
      `- \`${file}\`; sha256 \`${"d".repeat(64)}\`; own-work-1; ${issue}, PR #${pull.number}, ${head}, reviewer, ${session}, ${at}, source ${source}; real; 1 findings, behavior []; judge Review31: review cleanup, own-pass no, behaviorFindings [].`,
      "",
      "## Judges",
      "",
      ...judges,
      "",
      "## Left the record",
      "",
      ...left,
      "",
      "## Unresolved records",
      "",
      "- 0 drops: none. Details stay in private `drops.jsonl`.",
    ].join("\n");
  const kept = record(
    ["- Review31: review cleanup; own-pass no."],
    ["- Review32: its judge input differs at version 6.", "- Review33: its case left."]
  );
  expect(parseCaseManifest(kept).map(({ file }) => file)).toEqual([file]);
  expect([...parseLeftRecord(kept)]).toEqual([
    ["Review32", "its judge input differs at version 6"],
    ["Review33", "its case left"],
  ]);
  expect(parseLeftRecord("## Judges\n")).toEqual(new Map());
  expect(() => parseCaseManifest(record([], ["- Review31: its case left."]))).toThrow(
    "Review31: in Left the record and on a case row"
  );
  expect(() =>
    parseCaseManifest(
      record(["- Review34: review cleanup; own-pass no."], ["- Review34: its case left."])
    )
  ).toThrow("Review34: in Left the record and in Judges");
  expect(() => parseLeftRecord(record([], ["- Review35 left."]))).toThrow(
    "Malformed row in Left the record"
  );
  expect(() =>
    parseLeftRecord(record([], ["- Review35: its case left.", "- Review35: again."]))
  ).toThrow("Review35: duplicate row in Left the record");
});

test("legacy tester variant carries the recorded check ID, not its quoted words", () => {
  const { issue, pull, session } = example(27);
  const source = caseId(session, at);
  const file = `${source}-own-work-3-ci.json`;
  const sha256 = "c".repeat(64);
  const record = [
    "## Cases",
    `- ${file}: ${issue}, PR #${pull.number}, ${head}, tester, ${session}, ${at}, source ${source}; Check c-example: changed ci_check only, to "synthetic job"..`,
    "## Case files and their verdicts",
    `- \`${file}\`; sha256 \`${sha256}\`; own-work-3; rebuilt: ci; no judge: decided by program from the records.`,
  ].join("\n");
  expect(parseCaseManifest(record)).toEqual([
    {
      issue,
      pull: pull.number,
      head,
      role: "tester",
      session,
      at,
      source,
      file,
      sha256,
      kind: "own-work-3",
      mutation: "ci",
      check: "c-example",
      verdict: undefined,
    } satisfies RecordedCase,
  ]);
});
