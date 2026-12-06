import { expect, spyOn, test } from "bun:test";
import { mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { search } from "./own-work-search";
import {
  at,
  author,
  base,
  type Example,
  example,
  FixtureSources,
  fixtureCapture,
  head,
  later,
  requiredFixture,
} from "./own-work-search-fixtures";
import { Judge, JudgeFailure } from "./own-work-search-judge";
import {
  parseBasePolicies,
  parseCaseManifest,
  parseLeftRecord,
  parseRecordedJudges,
  parseRefusedCases,
  type RecordedCase,
  type RecordedJudge,
  type RecordedRow,
} from "./own-work-search-manifest";
import { type Case, caseId, type Kind, repository } from "./own-work-search-model";
import {
  type HashCheck,
  pickRecorderVariants,
  readBasePolicies,
  rebuildFromRecord,
  type VariantLine,
} from "./own-work-search-rebuild";
import { basePolicySection, encodeCase, withBasePolicy } from "./own-work-search-record";
import { Replay } from "./own-work-search-replay";
import { DispatchRefusal, scanForCredentials } from "./rebuild";

const date = "2026-01-02";
const fresh = temporaryDirectories("own-work-record");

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

/** The record's `## Base policy` section, which every record the search writes holds. */
function policiesOf(text: string) {
  const policies = parseBasePolicies(text);
  if (!policies) throw new Error("Expected a Base policy section");
  return policies;
}

async function initialRecord(dir: string, fixtures: Example[], ownPass?: "no" | "unknown") {
  const calls: string[] = [];
  await search(dir, date, {
    previous: [],
    capture: fixtureCapture(),
    sources: new FixtureSources(dir, fixtures),
    judge: fixtureJudge(dir, 1, calls, ownPass),
  });
  expect(calls.sort()).toEqual(fixtures.map(({ issue }) => issue).sort());
  const text = await readFile(path.join(dir, "record.md"), "utf8");
  const rows = parseCaseManifest(text);
  await expectCaseHashes(
    dir,
    rows,
    fixtures.map(({ pull }) => {
      const expected = searchHashes.get(pull.number);
      if (!expected) throw new Error(`No pre-change hash for pull ${pull.number}`);
      return expected;
    })
  );
  return { rows, policies: policiesOf(text) };
}

test("strict rebuild uses the original case and verdict lists, serves the record's base policy and releases only matching hashes", async () => {
  const input = await mkdtemp(path.join(tmpdir(), "own-work-record-input."));
  const output = await mkdtemp(path.join(tmpdir(), "own-work-record-output."));
  try {
    const fixtures = [example(12), example(13), example(14)];
    const { rows, policies } = await initialRecord(input, fixtures);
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
    const { results } = await rebuildFromRecord(output, sources, legacy, {
      capture: fixtureCapture(),
      policies,
    });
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
    // The base branch's policy is the record's: the rebuild reads none.
    for (const route of ["rules/branches/main?per_page=100", "branches/main"])
      expect(
        githubCalls.filter((args) => args.at(-1) === `repos/${repository}/${route}`)
      ).toHaveLength(0);
    for (const route of [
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
    const { rows: previous, policies } = await initialRecord(input, [example(12), example(14)]);
    const calls: string[] = [];
    const sources = new FixtureSources(output, [
      example(12, "Synthetic new case format"),
      example(13),
    ]);
    await search(output, date, {
      previous,
      policies,
      sources,
      capture: fixtureCapture(),
      judge: fixtureJudge(output, 2, calls),
    });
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
      const { rows: previous, policies } = await initialRecord(input, [example(12)], ownPass);
      const sources = new FixtureSources(output, [
        example(12, "Synthetic pull request body", true),
      ]);
      const calls: string[] = [];
      await search(output, date, {
        previous,
        policies,
        sources,
        capture: fixtureCapture(),
        judge: fixtureJudge(output, 1, calls),
      });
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
      capture: fixtureCapture(),
      judges: parseRecordedJudges(text),
      left,
      policies: policiesOf(text),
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
    const { rows: previous, policies } = await initialRecord(input, [example(12)]);
    // A line without finding indexes.
    const listed: RecordedJudge = { id: "Review13", review: "cleanup", ownPass: "no" };
    const calls: string[] = [];
    await search(output, date, {
      previous,
      policies,
      capture: fixtureCapture(),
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
      capture: fixtureCapture(),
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
      capture: fixtureCapture(),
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

/** A stand-in for gitleaks that writes a diagnostic to stdout and stderr, as gitleaks can quote
 * what matched there, and exits `exit`, or 3 where its input holds `marker` and 0 where not. */
async function scannerScript(dir: string, exit: number, marker?: string) {
  const file = path.join(dir, "gitleaks");
  await writeFile(
    file,
    `#!${process.execPath}
const text = await Bun.stdin.text();
console.error("Private scanner diagnostic and matched text");
console.log("Private scanner stdout");
process.exit(${marker === undefined ? exit : `text.includes(${JSON.stringify(marker)}) ? 3 : 0`});
`,
    { mode: 0o700 }
  );
  return file;
}

test.each(["dispatch", "task"] as const)(
  "the record scans %s text from the stage bundle, not just the case file",
  async (part) => {
    const output = fresh();
    const marker = "Private bundle-only text";
    const gitleaks = await scannerScript(output, 0, marker);
    const capture = fixtureCapture(
      (file) => scanForCredentials(file, gitleaks),
      part === "task" ? marker : undefined
    );
    if (part === "dispatch") {
      const dispatch = capture.dispatch;
      capture.dispatch = async (...args) =>
        (await dispatch(...args)).map((read) =>
          read.path.endsWith("/comments") ? { ...read, body: marker } : read
        );
    }
    await search(output, date, {
      previous: [],
      capture,
      sources: new FixtureSources(output, [example(12)]),
      judge: fixtureJudge(output, 1, []),
    });
    const text = await readFile(path.join(output, "record.md"), "utf8");
    expect(parseCaseManifest(text)).toEqual([]);
    expect(parseRefusedCases(text)).toMatchObject([
      {
        pull: 12,
        reason: "refused by the credential scan",
      },
    ]);
    expect(text).toContain("own-work-2: 0 real, 0 rebuilt, 1 refused;");
    expect(text).not.toContain(marker);
    expect(text).not.toContain("Private scanner");
    expect(await readdir(path.join(output, "cases"))).toEqual([]);
    expect((await readdir(output)).some((name) => name.startsWith("scan-"))).toBe(false);
  }
);

test("refresh rescans a refused row, carries its refusal and restores it when the scan passes", async () => {
  let previousText = "";
  for (const [i, result] of (["refused", "refused", "clean"] as const).entries()) {
    const output = fresh();
    const calls: string[] = [];
    let scans = 0;
    await search(output, date, {
      previous: i === 0 ? [] : parseCaseManifest(previousText),
      refused: i === 0 ? [] : parseRefusedCases(previousText),
      judges: i === 0 ? new Map() : parseRecordedJudges(previousText),
      policies: i === 0 ? undefined : policiesOf(previousText),
      sources: new FixtureSources(output, [example(12)]),
      judge: fixtureJudge(output, 1, calls),
      capture: fixtureCapture(async () => {
        scans++;
        return result;
      }),
    });
    expect(scans).toBe(1);
    expect(calls).toEqual(i === 0 ? ["DEMO-12"] : []);
    previousText = await readFile(path.join(output, "record.md"), "utf8");
    const rows = parseCaseManifest(previousText);
    const refused = parseRefusedCases(previousText);
    expect(rows).toHaveLength(result === "clean" ? 1 : 0);
    expect(refused).toHaveLength(result === "clean" ? 0 : 1);
    expect(await readdir(path.join(output, "cases"))).toEqual(rows.map(({ file }) => file));
    expect(previousText).not.toContain("## Listed cases not rebuilt");
    if (result === "clean") {
      const hash = searchHashes.get(12);
      if (!hash) throw new Error("Expected the original case hash");
      expect(rows[0]?.sha256).toBe(hash);
    } else expect(refused[0]).toMatchObject({ pull: 12, verdict: { id: "Review12" } });
  }
});

test.each([1, 2, 7])(
  "scanner exit %s stops a refresh, even while rebuilding a listed row",
  async (exit) => {
    const input = fresh();
    const { rows: previous, policies } = await initialRecord(input, [example(12)]);
    const output = fresh();
    const gitleaks = await scannerScript(output, exit);
    const failure = await search(output, date, {
      previous,
      policies,
      sources: new FixtureSources(output, [example(12)]),
      judge: fixtureJudge(output, 1, []),
      capture: fixtureCapture((file) => scanForCredentials(file, gitleaks)),
    }).catch((error: unknown) => error);
    expect(failure).toEqual(new Error("gitleaks could not scan the rebuilt case"));
    expect(String(failure)).not.toContain("Private scanner");
    const text = await readFile(path.join(output, "record.md"), "utf8");
    expect(text).toContain("Search stopped before completion.");
    expect(text).not.toContain("Private scanner");
    expect(parseCaseManifest(text)).toEqual([]);
    expect(parseRefusedCases(text)).toEqual([]);
    expect(await readdir(path.join(output, "cases"))).toEqual([]);
    expect((await readdir(output)).some((name) => name.startsWith("scan-"))).toBe(false);
  }
);

test.each(["dispatch-refused", "dispatch-unavailable", "transcript-unavailable"] as const)(
  "refresh records %s per case and continues without counting an unscanned case",
  async (failure) => {
    const input = fresh();
    const { rows: previous, policies } = await initialRecord(input, [example(12), example(13)]);
    const output = fresh();
    let scans = 0;
    const capture = fixtureCapture(async () => {
      scans++;
      return "clean";
    });
    if (failure === "transcript-unavailable") {
      const transcript = capture.transcript;
      capture.transcript = async (file) => {
        if (file.includes(example(12).session)) throw new Error("Private transcript diagnostic");
        return transcript(file);
      };
    } else {
      const dispatch = capture.dispatch;
      capture.dispatch = async (...args) => {
        if (args[1].includes("/api/v1/issues/DEMO-12")) {
          if (failure === "dispatch-refused")
            throw new DispatchRefusal("Dispatch GET /api/v1/issues/DEMO-12 answered 404");
          throw new Error("Private capture diagnostic");
        }
        return dispatch(...args);
      };
    }
    await search(output, date, {
      previous,
      policies,
      capture,
      sources: new FixtureSources(output, [example(12), example(13)]),
      judge: fixtureJudge(output, 1, []),
    });
    expect(scans).toBe(1);
    const text = await readFile(path.join(output, "record.md"), "utf8");
    expect(parseCaseManifest(text).map(({ pull }) => pull)).toEqual([13]);
    expect(text).not.toContain("Private");
    if (failure === "dispatch-refused") {
      expect(parseRefusedCases(text)).toMatchObject([
        {
          pull: 12,
          reason:
            "the stage's Dispatch capture refuses it: Dispatch GET /api/v1/issues/DEMO-12 answered 404",
        },
      ]);
      expect(text).toContain("own-work-2: 1 real, 0 rebuilt, 1 refused;");
    } else {
      expect(parseRefusedCases(text)).toEqual([]);
      expect(text).toContain(`- \`${previous[0]?.file}\`: not to run.`);
      expect(text).toContain("own-work-2: 1 real, 0 rebuilt, 0 refused;");
    }
  }
);

class NearMissSources extends FixtureSources {
  override async command(args: string[]) {
    const response = await super.command(args);
    if (args[0] !== "dispatch" || !args.at(-1)?.includes("/results")) return response;
    const answer = JSON.parse(response);
    for (const check of answer.checks) for (const result of check.results) result.session = author;
    return JSON.stringify(answer);
  }
}

test("refresh fills a short kind in record row order, tries the next near miss after a refused variant and skips Left the record acts", async () => {
  const input = fresh();
  const fixtures = Array.from({ length: 11 }, (_, i) => example(i + 12));
  await search(input, date, {
    previous: [],
    capture: fixtureCapture(),
    sources: new FixtureSources(input, fixtures),
    judge: fixtureJudge(input, 1, []),
  });
  const inputText = await readFile(path.join(input, "record.md"), "utf8");
  const previous = parseCaseManifest(inputText);
  const output = fresh();
  const scans: number[] = [];
  const calls: string[] = [];
  const sources = new NearMissSources(output, [
    example(23, undefined, true),
    ...fixtures.toReversed().map(({ pull }) => example(pull.number, undefined, true)),
  ]);
  await search(output, date, {
    previous,
    left: new Map([["Review23", "its judge input differs"]]),
    policies: policiesOf(inputText),
    sources,
    judge: fixtureJudge(output, 1, calls),
    capture: fixtureCapture(async (file) => {
      const bundle = JSON.parse(await readFile(file, "utf8"));
      if (!bundle.id.endsWith("-recorder")) return "clean";
      scans.push(bundle.world.pull.number);
      return bundle.world.pull.number === 12 ? "refused" : "clean";
    }),
  });
  expect(calls).toEqual([]);
  expect(scans).toEqual(fixtures.map(({ pull }) => pull.number));
  const text = await readFile(path.join(output, "record.md"), "utf8");
  const rows = parseCaseManifest(text);
  expect(
    rows.filter(({ kind }) => kind === "own-pass").map(({ pull, mutation }) => [pull, mutation])
  ).toEqual(fixtures.slice(1).map(({ pull }) => [pull.number, "recorder"]));
  expect(rows.some(({ pull }) => pull === 23)).toBe(false);
  expect(parseRefusedCases(text)).toMatchObject([
    { pull: 12, kind: "own-pass", mutation: "recorder" },
  ]);
  expect(text).toContain("own-pass: 0 real, 10 rebuilt, 1 refused;");
  expect(await readdir(path.join(output, "cases"))).toHaveLength(21);
  expect(text).toContain("- Review23: its judge input differs.");
});

test("refresh rebuilds and keeps a listed recorder variant instead of replacing its source", async () => {
  const input = fresh();
  const { rows: seed, policies } = await initialRecord(input, [
    example(12),
    example(13),
    example(14),
  ]);
  const first = fresh();
  await search(first, date, {
    previous: seed,
    policies,
    capture: fixtureCapture(),
    sources: new NearMissSources(first, [example(12), example(13), example(14, undefined, true)]),
    judge: fixtureJudge(first, 1, []),
  });
  const firstText = await readFile(path.join(first, "record.md"), "utf8");
  const previous = parseCaseManifest(firstText);
  const listed = previous.find(({ mutation }) => mutation === "recorder");
  expect(listed?.pull).toBe(14);
  const output = fresh();
  const scans: string[] = [];
  await search(output, date, {
    previous,
    judges: parseRecordedJudges(firstText),
    policies: policiesOf(firstText),
    sources: new NearMissSources(
      output,
      [12, 13, 14].map((n) => example(n, undefined, true))
    ),
    judge: fixtureJudge(output, 1, []),
    capture: fixtureCapture(async (file) => {
      scans.push(JSON.parse(await readFile(file, "utf8")).id);
      return "clean";
    }),
  });
  const text = await readFile(path.join(output, "record.md"), "utf8");
  const rows = parseCaseManifest(text);
  expect(rows.find(({ file }) => file === listed?.file)).toEqual(listed);
  expect(scans.filter((id) => `${id}.json` === listed?.file)).toHaveLength(1);
  expect(rows.filter(({ mutation }) => mutation === "recorder").map(({ pull }) => pull)).toEqual([
    14, 12, 13,
  ]);
  expect(text).toContain("own-pass: 0 real, 3 rebuilt, 0 refused;");
});

async function jsonl<T>(file: string): Promise<T[]> {
  const text = await readFile(file, "utf8");
  return text.trim()
    ? text
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line) as T)
    : [];
}

/** A capture whose credential scan refuses each bundle that `refuse` names. */
function refusing(refuse: (bundle: { id: string; issue: { key: string } }) => boolean) {
  return fixtureCapture(async (file) =>
    refuse(JSON.parse(await readFile(file, "utf8"))) ? "refused" : "clean"
  );
}

test("refresh takes no near miss from an act the record does not list", async () => {
  const input = fresh();
  const { rows: previous, policies } = await initialRecord(input, [example(12)]);
  const output = fresh();
  const calls: string[] = [];
  await search(output, date, {
    previous,
    policies,
    capture: fixtureCapture(),
    sources: new NearMissSources(
      output,
      [12, 13].map((n) => example(n, undefined, true))
    ),
    judge: fixtureJudge(output, 1, calls),
  });
  // The unlisted act is judged and made a case, but gives no variant.
  expect(calls).toEqual(["DEMO-13"]);
  const rows = parseCaseManifest(await readFile(path.join(output, "record.md"), "utf8"));
  expect(rows.map(({ pull, mutation }) => [pull, mutation])).toEqual([
    [12, undefined],
    [13, undefined],
    [12, "recorder"],
  ]);
});

test("a record rebuild scans each matching case and each refused row, keeps only clean ones, and reports refusals and unavailable reads", async () => {
  const input = fresh();
  const fixtures = [12, 13, 14, 15, 16].map((n) => example(n));
  await search(input, date, {
    previous: [],
    capture: refusing((bundle) => bundle.issue.key === "DEMO-16"),
    sources: new FixtureSources(input, fixtures),
    judge: fixtureJudge(input, 1, []),
  });
  const text = await readFile(path.join(input, "record.md"), "utf8");
  const rows = parseCaseManifest(text);
  const refused = parseRefusedCases(text);
  expect(rows.map(({ pull }) => pull)).toEqual([12, 13, 14, 15]);
  expect(refused.map(({ pull }) => pull)).toEqual([16]);
  const output = fresh();
  const capture = refusing((bundle) => bundle.issue.key === "DEMO-13");
  const dispatch = capture.dispatch;
  capture.dispatch = async (...args) => {
    if (args[1].includes("/api/v1/issues/DEMO-14"))
      throw new DispatchRefusal("Dispatch GET /api/v1/issues/DEMO-14 answered 404");
    return dispatch(...args);
  };
  const transcript = capture.transcript;
  capture.transcript = async (file) => {
    if (file.includes(example(15).session)) throw new Error("Private transcript diagnostic");
    return transcript(file);
  };
  const { results, variants } = await rebuildFromRecord(
    output,
    new FixtureSources(output, fixtures),
    rows,
    { capture, policies: policiesOf(text), refused, left: parseLeftRecord(text) }
  );
  const report = await jsonl<HashCheck>(path.join(output, "rebuild-check.jsonl"));
  expect(report).toEqual(results);
  expect(report.map(({ file, status, reason, run }) => ({ file, status, reason, run }))).toEqual([
    { file: rows[0]?.file, status: "match", reason: undefined, run: true },
    {
      file: rows[1]?.file,
      status: "refused",
      reason: "refused by the credential scan",
      run: false,
    },
    {
      file: rows[2]?.file,
      status: "refused",
      reason:
        "the stage's Dispatch capture refuses it: Dispatch GET /api/v1/issues/DEMO-14 answered 404",
      run: false,
    },
    { file: rows[3]?.file, status: "unavailable", reason: undefined, run: false },
    { file: refused[0]?.file, status: "clean", reason: undefined, run: true },
  ]);
  expect(report[0]?.rebuiltSha256).toBe(rows[0]?.sha256);
  expect(report[4]?.recordedSha256).toBeUndefined();
  const restored = refused[0]?.file ?? "";
  expect(report[4]?.rebuiltSha256).toBe(await fileHash(output, "cases", restored));
  expect((await readdir(path.join(output, "cases"))).sort()).toEqual(
    [rows[0]?.file, restored].sort()
  );
  expect(await readdir(path.join(output, "not-to-run"))).toEqual([]);
  expect(variants).toEqual([]);
  expect(await readFile(path.join(output, "variants.jsonl"), "utf8")).toBe("");
  expect(await readFile(path.join(output, "rebuild-check.jsonl"), "utf8")).not.toContain("Private");
  expect((await readdir(output)).some((name) => name.startsWith("scan-"))).toBe(false);
});

test.each([1, 2])("scanner exit %s stops a record rebuild, with no case kept", async (exit) => {
  const input = fresh();
  const { rows: previous, policies } = await initialRecord(input, [example(12)]);
  const output = fresh();
  const gitleaks = await scannerScript(output, exit);
  const failure = await rebuildFromRecord(
    output,
    new FixtureSources(output, [example(12)]),
    previous,
    {
      capture: fixtureCapture((file) => scanForCredentials(file, gitleaks)),
      policies,
    }
  ).catch((error: unknown) => error);
  expect(failure).toEqual(new Error("gitleaks could not scan the rebuilt case"));
  expect(String(failure)).not.toContain("Private scanner");
  expect(await readdir(path.join(output, "cases"))).toEqual([]);
  expect(await readFile(path.join(output, "rebuild-check.jsonl"), "utf8")).toBe("");
  expect((await readdir(output)).some((name) => name.startsWith("scan-"))).toBe(false);
});

test("a record rebuild writes each listed near miss's recorder variant to variants.jsonl, adds no case for it, and its picked row rebuilds to its own hash", async () => {
  const input = fresh();
  const fixtures = [12, 13, 14, 15].map((n) => example(n, undefined, true));
  await search(input, date, {
    previous: [],
    capture: fixtureCapture(),
    sources: new NearMissSources(input, fixtures),
    judge: fixtureJudge(input, 1, []),
  });
  const text = await readFile(path.join(input, "record.md"), "utf8");
  const rows = parseCaseManifest(text);
  expect(rows.map(({ pull, mutation }) => [pull, mutation])).toEqual([
    [12, undefined],
    [13, undefined],
    [14, undefined],
    [15, undefined],
  ]);
  const variantName = (n: number) => `${caseId(example(n).session, at)}-own-pass-recorder.json`;
  const lines: VariantLine[] = [];
  const checks: HashCheck[] = [];
  // Two chunks of whole source turns; the review of act 13 is listed as having left the record.
  for (const chunk of [rows.slice(0, 2), rows.slice(2)]) {
    const output = fresh();
    const { results, variants } = await rebuildFromRecord(
      output,
      new NearMissSources(output, fixtures),
      chunk,
      {
        capture: refusing(
          (bundle) => bundle.id.endsWith("-recorder") && bundle.issue.key === "DEMO-14"
        ),
        policies: policiesOf(text),
        left: new Map([["Review13", "its judge input differs"]]),
      }
    );
    expect(await jsonl<VariantLine>(path.join(output, "variants.jsonl"))).toEqual(variants);
    expect(results.map(({ status }) => status)).toEqual(chunk.map(() => "match"));
    expect((await readdir(path.join(output, "cases"))).sort()).toEqual(
      chunk.map(({ file }) => file).sort()
    );
    const clean = variants.filter(({ scan }) => scan === "clean");
    expect((await readdir(path.join(output, "variants"))).sort()).toEqual(
      clean.map(({ file }) => file).sort()
    );
    for (const { file, sha256 } of clean)
      expect(await fileHash(output, "variants", file)).toBe(sha256 ?? "");
    lines.push(...variants);
    checks.push(...results);
  }
  expect(lines.map(({ file, kind, scan, position }) => [file, kind, scan, position])).toEqual([
    [variantName(12), "own-pass", "clean", 0],
    [variantName(14), "own-pass", "refused", 0],
    [variantName(15), "own-pass", "clean", 1],
  ]);
  // Each line is the record row, as the record's parsers read it.
  const [first, refusedLine, last] = lines;
  expect(parseCaseManifest(`## Case files and their verdicts\n\n${first?.line}\n`)).toMatchObject([
    {
      file: variantName(12),
      kind: "own-pass",
      mutation: "recorder",
      sha256: first?.sha256,
      pull: 12,
    },
  ]);
  expect(refusedLine?.sha256).toBeUndefined();
  expect(
    parseRefusedCases(`## Refused by the credential scan\n\n${refusedLine?.line}\n`)
  ).toMatchObject([
    { file: variantName(14), mutation: "recorder", reason: "refused by the credential scan" },
  ]);
  // Over all chunks the picker takes the clean variants, in record row order.
  const picked = pickRecorderVariants(rows, checks, lines);
  if (first?.line === undefined || last?.line === undefined)
    throw new Error("Expected record rows on the clean variants");
  expect(picked).toEqual([first.line, last.line]);
  // A picked row in the record rebuilds to its hash, and its act then gives no new variant.
  const withVariant = text.replace("\n\n## Judges\n", `\n${picked[0]}\n\n## Judges\n`);
  const chunk = parseCaseManifest(withVariant).filter(({ pull }) => pull === 12);
  expect(chunk.map(({ mutation }) => mutation)).toEqual([undefined, "recorder"]);
  const output = fresh();
  const { results, variants } = await rebuildFromRecord(
    output,
    new NearMissSources(output, fixtures),
    chunk,
    { capture: fixtureCapture(), policies: policiesOf(withVariant) }
  );
  expect(results.map(({ file, status }) => [file, status])).toEqual([
    [chunk[0]?.file, "match"],
    [variantName(12), "match"],
  ]);
  expect(variants).toEqual([]);
});

function pickerRow(n: number, kind: Kind, mutation?: string): RecordedRow {
  const { issue, pull, session } = example(n);
  const source = caseId(session, at);
  return {
    issue,
    pull: pull.number,
    head,
    role: kind === "own-work-3" ? "tester" : "reviewer",
    session,
    at,
    source,
    kind,
    mutation,
    file: `${source}-${kind}${mutation ? `-${mutation}` : ""}.json`,
  };
}

function pickerVariant(n: number, kind: Kind, scan: VariantLine["scan"]): VariantLine {
  const source = caseId(example(n).session, at);
  return {
    file: `${source}-${kind}-recorder.json`,
    kind,
    source,
    position: 0,
    scan,
    ...(scan !== "unavailable" && { line: `row of ${n}` }),
  };
}

test("the picker fills each kind to ten from clean variants in record row order, one per source turn", () => {
  const rows = [
    ...[1, 2, 3, 4, 5, 6, 7, 8].map((n) => pickerRow(n, "own-pass")),
    pickerRow(9, "own-pass", "recorder"),
    ...Array.from({ length: 10 }, (_, i) => pickerRow(20 + i, "own-work-3")),
  ];
  // Act 8's case is refused, so own-pass counts seven real cases and one listed variant.
  const checks: HashCheck[] = rows.map(({ file, source }) =>
    source === caseId(example(8).session, at)
      ? { file, status: "refused", reason: "refused by the credential scan", run: false }
      : { file, status: "match", run: true }
  );
  const variants = [
    pickerVariant(50, "own-pass", "clean"), // a turn the record does not order
    pickerVariant(9, "own-pass", "clean"), // its turn already has a listed variant
    pickerVariant(6, "own-pass", "clean"),
    pickerVariant(3, "own-pass", "refused"),
    pickerVariant(5, "own-pass", "clean"),
    pickerVariant(4, "own-pass", "unavailable"),
    pickerVariant(2, "own-pass", "clean"),
    pickerVariant(21, "own-work-3", "clean"), // the kind has ten
  ];
  expect(pickRecorderVariants(rows, checks, variants)).toEqual(["row of 2", "row of 5"]);
  // With act 8 running too, own-pass needs one.
  const allRun = checks.map((check) => ({ ...check, status: "match" as const, run: true }));
  expect(pickRecorderVariants(rows, allRun, variants)).toEqual(["row of 2"]);
});

/** Sources whose base branch's rulesets hold a merge queue that groups pull requests by
 * `grouping`. With `refusePolicy`, each read of a base branch's policy fails, as a rebuild makes
 * none; `policyReads` lists each such read asked for. */
class MergeQueueSources extends FixtureSources {
  grouping = "ALLGREEN";
  refusePolicy = false;
  readonly policyReads: string[] = [];

  override async command(argv: string[]) {
    const route = argv.at(-1)?.replace(`repos/${repository}/`, "") ?? "";
    if (argv[0] !== "gh" || !/^(?:rules\/)?branches\//.test(route)) return super.command(argv);
    this.policyReads.push(route);
    if (this.refusePolicy) throw new Error(`A read of the base branch's policy: ${route}`);
    if (!route.startsWith("rules/")) return super.command(argv);
    const parameters = { grouping_strategy: this.grouping, merge_method: "SQUASH" };
    return JSON.stringify([[{ type: "merge_queue", parameters }]]);
  }
}

/** A search of `fixtures` whose base branch's merge queue groups by `grouping`: its directory,
 * the sources it read through and its record's text. */
async function mergeQueueRecord(fixtures: Example[], grouping: string) {
  const dir = fresh();
  const sources = new MergeQueueSources(dir, fixtures);
  sources.grouping = grouping;
  await search(dir, date, {
    previous: [],
    capture: fixtureCapture(),
    sources,
    judge: fixtureJudge(dir, 1, []),
  });
  return { dir, sources, text: await readFile(path.join(dir, "record.md"), "utf8") };
}

test("a record rebuild serves each base branch's policy from the record and reads none, so a ruleset changed since leaves each case's bytes and sha256 as recorded", async () => {
  const fixtures = [example(12), example(13)];
  const recorded = await mergeQueueRecord(fixtures, "ALLGREEN");
  // The search read the base branch's policy once, and both acts' cases serve that read.
  expect(recorded.sources.policyReads.toSorted()).toEqual([
    "branches/main",
    "rules/branches/main?per_page=100",
  ]);
  const rows = parseCaseManifest(recorded.text);
  const policies = policiesOf(recorded.text);
  expect(rows.map(({ pull }) => pull)).toEqual([12, 13]);
  expect([...policies.keys()]).toEqual(["main"]);
  expect(policies.get("main")?.rules).toMatchObject({
    value: [{ type: "merge_queue", parameters: { grouping_strategy: "ALLGREEN" } }],
  });
  // GitHub's merge queue groups by HEADGREEN since: a search now gives other bytes.
  const changed = parseCaseManifest((await mergeQueueRecord(fixtures, "HEADGREEN")).text);
  expect(changed).toHaveLength(2);
  expect(changed.filter(({ sha256 }) => rows.some((row) => row.sha256 === sha256))).toEqual([]);
  // The rebuild, where any read of a base branch's policy fails.
  const output = fresh();
  const sources = new MergeQueueSources(output, fixtures);
  sources.grouping = "HEADGREEN";
  sources.refusePolicy = true;
  const { results } = await rebuildFromRecord(output, sources, rows, {
    capture: fixtureCapture(),
    policies,
  });
  expect(results.map(({ file, status, rebuiltSha256 }) => [file, status, rebuiltSha256])).toEqual(
    rows.map(({ file, sha256 }) => [file, "match", sha256])
  );
  for (const { file } of rows)
    expect(await readFile(path.join(output, "cases", file), "utf8")).toBe(
      await readFile(path.join(recorded.dir, "cases", file), "utf8")
    );
  expect(sources.policyReads).toEqual([]);
});

test("a refresh serves each base branch's policy from the record and reads none, and its next record holds the section as read", async () => {
  const fixtures = [example(12), example(13)];
  const recorded = await mergeQueueRecord(fixtures, "ALLGREEN");
  const rows = parseCaseManifest(recorded.text);
  const policies = policiesOf(recorded.text);
  const output = fresh();
  const sources = new MergeQueueSources(output, fixtures);
  sources.grouping = "HEADGREEN";
  sources.refusePolicy = true;
  const calls: string[] = [];
  await search(output, date, {
    previous: rows,
    judges: parseRecordedJudges(recorded.text),
    policies,
    capture: fixtureCapture(),
    sources,
    judge: fixtureJudge(output, 1, calls),
  });
  expect(calls).toEqual([]);
  const text = await readFile(path.join(output, "record.md"), "utf8");
  await expectCaseHashes(
    output,
    parseCaseManifest(text),
    rows.map(({ sha256 }) => sha256)
  );
  expect(text).toContain(`${basePolicySection(policies).join("\n")}\n`);
  expect(sources.policyReads).toEqual([]);
});

test("a record rebuild and a refresh name a listed case whose base branch the record holds no policy of, rebuild it in neither and read no policy", async () => {
  const { rows, policies } = await initialRecord(fresh(), [example(12)]);
  const main = policies.get("main");
  if (!main) throw new Error("Expected the policy of main");
  // The record holds the policy of another base branch alone.
  const elsewhere = new Map([["release", main]]);
  const reason = "the record holds no policy of its base branch `main`";
  const output = fresh();
  const sources = new MergeQueueSources(output, [example(12)]);
  sources.refusePolicy = true;
  const { results } = await rebuildFromRecord(output, sources, rows, {
    capture: fixtureCapture(),
    policies: elsewhere,
  });
  expect(results).toEqual([
    {
      file: rows[0]?.file,
      recordedSha256: rows[0]?.sha256,
      status: "unavailable",
      reason,
      run: false,
    },
  ]);
  expect(await jsonl<HashCheck>(path.join(output, "rebuild-check.jsonl"))).toEqual(results);
  expect(await readdir(path.join(output, "cases"))).toEqual([]);
  expect(await readdir(path.join(output, "not-to-run"))).toEqual([]);
  expect(sources.policyReads).toEqual([]);
  const next = fresh();
  const refreshed = new MergeQueueSources(next, [example(12)]);
  refreshed.refusePolicy = true;
  await search(next, date, {
    previous: rows,
    policies: elsewhere,
    capture: fixtureCapture(),
    sources: refreshed,
    judge: fixtureJudge(next, 1, []),
  });
  const text = await readFile(path.join(next, "record.md"), "utf8");
  expect(parseCaseManifest(text)).toEqual([]);
  expect(await readdir(path.join(next, "cases"))).toEqual([]);
  expect(text).toContain(`\n- \`${rows[0]?.file}\`: not to run; ${reason}.\n`);
  expect(policiesOf(text)).toEqual(elsewhere);
  expect(refreshed.policyReads).toEqual([]);
});

test("a record without a Base policy section gets one from one read of each base branch its rows' pull requests had at their cuts, where a search writes it, and then rebuilds to its hashes", async () => {
  const fixtures = [example(12), example(13)];
  const input = fresh();
  const { rows } = await initialRecord(input, fixtures);
  const text = await readFile(path.join(input, "record.md"), "utf8");
  // The record as written before the section was.
  const without = text.replace(/\n## Base policy\n[\s\S]*?\n(?=\n## )/, "");
  expect(parseBasePolicies(without)).toBeUndefined();
  const sources = new FixtureSources(fresh(), fixtures);
  const { policies, unknown } = await readBasePolicies(sources, rows);
  expect(unknown).toEqual([]);
  expect([...policies.keys()]).toEqual(["main"]);
  for (const route of ["rules/branches/main?per_page=100", "branches/main"])
    expect(
      sources.commands.filter((args) => args.at(-1) === `repos/${repository}/${route}`)
    ).toHaveLength(1);
  // The answers the search read, read again at another time, in the place the search wrote them.
  const added = withBasePolicy(without, policies);
  const [read, searched] = [policies, policiesOf(text)].map((held) => held.get("main")?.at);
  expect(added.replace(`"at":"${read}"`, `"at":"${searched}"`)).toBe(text);
  expect(() => withBasePolicy(added, policies)).toThrow(
    "The record has a Base policy section already"
  );
  const output = fresh();
  const rebuilt = new MergeQueueSources(output, fixtures);
  rebuilt.refusePolicy = true;
  const { results } = await rebuildFromRecord(output, rebuilt, parseCaseManifest(added), {
    capture: fixtureCapture(),
    policies: policiesOf(added),
  });
  expect(results.map(({ status, rebuiltSha256 }) => [status, rebuiltSha256])).toEqual(
    rows.map(({ sha256 }) => ["match", sha256])
  );
  expect(rebuilt.policyReads).toEqual([]);
});

test("the base branch a record's row needs is the one its pull request changed from after the cut, and a row whose change names none is named", async () => {
  const fixtures = [example(12), example(13), example(14)];
  const { rows } = await initialRecord(fresh(), fixtures);
  // After the cuts, pull request 13's base changed from release, and 14's changed with no base
  // named that it changed from.
  class Retargeted extends FixtureSources {
    override async command(argv: string[]) {
      switch (argv.at(-1)?.replace(`repos/${repository}/`, "")) {
        case "issues/13/events?per_page=100":
          return JSON.stringify([
            [{ event: "base_ref_changed", created_at: later, from: "release" }],
          ]);
        case "issues/14/events?per_page=100":
          return JSON.stringify([[{ event: "base_ref_changed", created_at: later }]]);
        case "branches/release":
          return JSON.stringify({ name: "release", commit: this.baseTip, protected: true });
        default:
          return super.command(argv);
      }
    }
  }
  const sources = new Retargeted(fresh(), fixtures);
  const { policies, unknown } = await readBasePolicies(sources, rows);
  expect([...policies.keys()].sort()).toEqual(["main", "release"]);
  // The branch answer keeps only the sha of the branch's tip at the read.
  expect(policies.get("release")?.branch).toEqual({
    value: { name: "release", commit: { sha: sources.baseTip.sha }, protected: true },
  });
  expect(unknown).toEqual(rows.filter(({ pull }) => pull === 14).map(({ file }) => file));
});

class HistoricalRebuildSources extends FixtureSources {
  conclusion = "success";
  actionReads = 0;
  changedLegacyDiff = false;

  override async command(argv: string[]) {
    if (argv.at(-1) === `repos/${repository}/actions/runs?head_sha=${head}&per_page=100`) {
      this.actionReads++;
      return JSON.stringify([
        {
          workflow_runs: [
            {
              id: 51,
              created_at: "2026-01-01T11:00:00Z",
              run_started_at: "2026-01-01T11:00:00Z",
              updated_at: "2026-01-01T11:30:00Z",
              status: "completed",
              conclusion: this.conclusion,
              run_attempt: 1,
              head_sha: head,
            },
          ],
        },
      ]);
    }
    if (
      this.changedLegacyDiff &&
      argv.includes("Accept: application/vnd.github.diff") &&
      argv.at(-1) === `repos/${repository}/compare/${base}...${head}`
    ) {
      this.commands.push(argv);
      return "diff --git a/src/one.ts b/src/one.ts\n+ changed previously recorded data\n";
    }
    return super.command(argv);
  }
}

test("historical capture migrates only added read kinds, retains the v8 full hash, and lists the actual new hash", async () => {
  const input = fresh();
  const { rows, policies } = await initialRecord(input, [example(12)]);
  const row = requiredFixture(rows[0]);
  const defaultOutput = fresh();
  const defaultSources = new HistoricalRebuildSources(defaultOutput, [example(12)]);
  defaultSources.conclusion = "failure";
  const unchanged = await rebuildFromRecord(defaultOutput, defaultSources, rows, {
    capture: fixtureCapture(),
    policies,
  });
  expect(unchanged.results[0]).toMatchObject({
    status: "match",
    run: true,
    rebuiltSha256: row.sha256,
  });
  expect(defaultSources.actionReads).toBe(0);
  expect(await fileHash(defaultOutput, "cases", row.file)).toBe(row.sha256);
  const emitted: string[] = [];
  for (const conclusion of ["success", "failure"]) {
    const output = fresh();
    const sources = new HistoricalRebuildSources(output, [example(12)]);
    sources.conclusion = conclusion;
    const { results } = await rebuildFromRecord(output, sources, rows, {
      capture: fixtureCapture(),
      policies,
      historicalReads: true,
    });
    const result = requiredFixture(results[0]);
    expect(result).toMatchObject({
      status: "match",
      run: true,
      recordedSha256: row.sha256,
      legacySha256: row.sha256,
      normalizedSha256: row.sha256,
      comparison: "historical-reads",
    });
    const actual = JSON.parse(await readFile(path.join(output, "cases", row.file), "utf8")) as Case;
    expect(result.rebuiltSha256).toBe(encodeCase(actual).sha256);
    expect(result.rebuiltSha256).not.toBe(row.sha256);
    const normalized = {
      ...actual,
      world: {
        ...actual.world,
        github: actual.world.github.filter(({ historicalRead }) => !historicalRead),
      },
    };
    expect(encodeCase(normalized).sha256).toBe(row.sha256);
    const listed = parseCaseManifest(`## Case files and their verdicts\n\n${result.line}\n`);
    expect(listed[0]?.sha256).toBe(requiredFixture(result.rebuiltSha256));
    expect(await readdir(path.join(output, "not-to-run"))).toEqual([]);
    expect(sources.actionReads).toBe(1);
    for (const route of [`commits/${base}`, `commits/${head}/check-runs?filter=all&per_page=100`])
      expect(
        sources.commands.filter((args) => args.at(-1) === `repos/${repository}/${route}`)
      ).toHaveLength(1);
    emitted.push(requiredFixture(result.rebuiltSha256));
  }
  expect(emitted[0]).not.toBe(emitted[1]);
});

test("a record that already contains historical reads uses a normal exact full-hash match", async () => {
  const input = fresh();
  const { rows, policies } = await initialRecord(input, [example(12)]);
  const firstOutput = fresh();
  const first = await rebuildFromRecord(
    firstOutput,
    new HistoricalRebuildSources(firstOutput, [example(12)]),
    rows,
    {
      capture: fixtureCapture(),
      policies,
      historicalReads: true,
    }
  );
  const sha256 = requiredFixture(first.results[0]?.rebuiltSha256);
  const version9 = rows.map((row) => ({ ...row, sha256 }));
  const secondOutput = fresh();
  const second = await rebuildFromRecord(
    secondOutput,
    new HistoricalRebuildSources(secondOutput, [example(12)]),
    version9,
    {
      capture: fixtureCapture(),
      policies,
      historicalReads: true,
    }
  );
  expect(second.results[0]).toMatchObject({
    status: "match",
    run: true,
    recordedSha256: sha256,
    rebuiltSha256: sha256,
    comparison: "exact",
  });
  expect(second.results[0]?.normalizedSha256).toBeUndefined();
  expect(await fileHash(secondOutput, "cases", requiredFixture(rows[0]).file)).toBe(sha256);
});

test("historical capture rejects changed legacy GitHub data rather than broadly excluding world.github", async () => {
  const input = fresh();
  const { rows, policies } = await initialRecord(input, [example(12)]);
  const output = fresh();
  const sources = new HistoricalRebuildSources(output, [example(12)]);
  sources.changedLegacyDiff = true;
  let scans = 0;
  const { results } = await rebuildFromRecord(output, sources, rows, {
    capture: fixtureCapture(async () => {
      scans++;
      return "clean";
    }),
    policies,
    historicalReads: true,
  });
  expect(results[0]).toMatchObject({ status: "mismatch", run: false });
  expect(results[0]?.legacySha256).not.toBe(rows[0]?.sha256);
  expect(results[0]?.comparison).toBeUndefined();
  expect(await readdir(path.join(output, "cases"))).toEqual([]);
  expect(scans).toBe(0);
});

test("an off-build hash match cannot conceal enrichment changing a previously held route field", async () => {
  const input = fresh();
  const { rows, policies } = await initialRecord(input, [example(12)]);
  const original = Replay.prototype.captureHistorical;
  const broken = spyOn(Replay.prototype, "captureHistorical").mockImplementation(async function (
    this: Replay,
    facts
  ) {
    await original.call(this, facts);
    requiredFixture(facts.snapshot).view.body = "Enrichment changed a previously held field";
  });
  try {
    const output = fresh();
    let scans = 0;
    const { results } = await rebuildFromRecord(
      output,
      new HistoricalRebuildSources(output, [example(12)]),
      rows,
      {
        capture: fixtureCapture(async () => {
          scans++;
          return "clean";
        }),
        policies,
        historicalReads: true,
      }
    );
    expect(results[0]?.legacySha256).toBe(rows[0]?.sha256);
    expect(results[0]).toMatchObject({ status: "mismatch", run: false });
    expect(results[0]?.normalizedSha256).not.toBe(rows[0]?.sha256);
    expect(results[0]?.line).toBeUndefined();
    expect(await readdir(path.join(output, "cases"))).toEqual([]);
    expect(scans).toBe(0);
  } finally {
    broken.mockRestore();
  }
});

test("a held field that eligible reads now disagree on is a mismatch, even where the isolated v8 baseline matches", async () => {
  const input = fresh();
  const { rows, policies } = await initialRecord(input, [example(12)]);
  const source = example(12);
  // The v8 capture never took a pull request GraphQL answer, so its baseline is unchanged.
  requiredFixture(source.transcript.turns[0]).commands.splice(1, 0, {
    at: "2026-01-01T12:00:01.000Z",
    outputAt: "2026-01-01T12:00:01.100Z",
    command: `gh api graphql -f 'query=query { repository(owner:"cybermonklabs",name:"legion") { pullRequest(number:12) { body } } }'`,
    output: '{"data":{"repository":{"pullRequest":{"body":"A different body"}}}}',
  });
  const output = fresh();
  const { results } = await rebuildFromRecord(
    output,
    new HistoricalRebuildSources(output, [source]),
    rows,
    {
      capture: fixtureCapture(),
      policies,
      historicalReads: true,
    }
  );
  expect(results[0]?.legacySha256).toBe(rows[0]?.sha256);
  expect(results[0]).toMatchObject({ status: "mismatch", run: false });
  expect(results[0]?.comparison).toBeUndefined();
  expect(results[0]?.writeDiscovery?.reads[0]?.readAt).toBe("2026-01-02T12:00:00.000Z");
  expect(await readdir(path.join(output, "cases"))).toEqual([]);
});

test("printed non-executing gh text cannot establish a review and is reported as a listed case not rebuilt", async () => {
  const input = fresh();
  const { rows, policies } = await initialRecord(input, [example(12)]);
  const source = example(12);
  const turn = requiredFixture(source.transcript.turns[0]);
  turn.commands.splice(1, 1, {
    at: "2026-01-01T12:00:10.000Z",
    command: "printf 'gh pr view 12 --json body,headRefOid'",
    output: source.review.html_url,
  });
  const output = fresh();
  const { results } = await rebuildFromRecord(
    output,
    new HistoricalRebuildSources(output, [source]),
    rows,
    {
      capture: fixtureCapture(),
      policies,
      historicalReads: true,
    }
  );
  expect(results[0]).toMatchObject({ status: "unavailable", run: false });
  expect(results[0]?.reason).toBe("the recorded act is not found at its cut");
  expect(await readdir(path.join(output, "cases"))).toEqual([]);
});
