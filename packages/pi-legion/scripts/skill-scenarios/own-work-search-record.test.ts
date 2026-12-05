import { expect, it } from "bun:test";
import { randomBytes } from "node:crypto";
import { mkdir, mkdtemp, readdir, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { hostTool, skipWithout } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keepingLastReads } from "./own-work-search";
import {
  approved,
  at,
  base,
  exampleCandidate,
  findingText,
  fixtureCapture,
  head,
  later,
  review,
} from "./own-work-search-fixtures";
import type { BasePolicy } from "./own-work-search-index";
import { applyJudgment, applyVerdict, type VerdictIndex } from "./own-work-search-judge";
import {
  parseBasePolicies,
  parseCaseManifest,
  parseRefusedCases,
} from "./own-work-search-manifest";
import { kinds, repository } from "./own-work-search-model";
import { basePolicySection, SearchRecord } from "./own-work-search-record";
import { caseFor } from "./own-work-search-replay";
import { type CaseScanDependencies, rebuild, scanForCredentials } from "./rebuild";
import type { OwnWorkEvidence } from "./scored-runs-contracts";

const fresh = temporaryDirectories("own-work-search-record");

// The real credential scan: gitleaks's default rules, as the stage and the record run it.
const withoutGitleaks = skipWithout("gitleaks");
const gitleaks = hostTool("gitleaks");

it("records only the identifiers, hash and verdict indexes needed to reproduce a case", async () => {
  const dir = await mkdtemp(path.join(tmpdir(), "own-work-search-record."));
  const candidate = exampleCandidate();
  candidate.facts.snapshot = { view: { body: "Private PR body", headRefOid: head }, routes: [] };
  const verdict = { ...approved, behaviorFindings: [1] };
  const judgment = { name: "Review31", verdict };
  const record = new SearchRecord(dir, new Map(), fixtureCapture());
  try {
    await record.start("2026-01-02", at, 1, "openai/example");
    const index = applyJudgment(candidate, { status: "fulfilled", value: judgment }, record.note);
    const evidence = candidate.evidence[0];
    if (!index || !evidence) throw new Error("No verdict or evidence");
    await record.save(candidate, evidence, index);
    await record.finish(at, new Map());
    const saved = record.cases[0];
    if (!saved) throw new Error("Case not saved");
    const report = await readFile(path.join(dir, "record.md"), "utf8");
    expect(report).not.toContain(findingText);
    expect(report).not.toContain(review.body ?? "");
    expect(report).not.toContain("Private PR body");
    expect(report).not.toContain(verdict.ownPassEvidence);
    expect(report).toContain(
      "1 findings, behavior [1]; judge Review31: review behavior, own-pass unknown, behaviorFindings [1]"
    );
    const bytes = await readFile(saved.file, "utf8");
    const sha256 = new Bun.CryptoHasher("sha256").update(bytes).digest("hex");
    expect(report).toContain(sha256);
    expect(await readFile(path.join(dir, "case-facts.jsonl"), "utf8")).toContain(findingText);
    // The record's row alone gives the case back, through the parser the rebuild reads it with.
    const [row, ...others] = parseCaseManifest(report);
    expect(others).toEqual([]);
    expect(row).toMatchObject({
      file: path.basename(saved.file),
      sha256,
      kind: evidence.kind,
      verdict: { id: "Review31", review: "behavior", ownPass: "unknown", behaviorFindings: [1] },
    });
    if (!row?.verdict) throw new Error("The record holds no verdict");
    const reconstructed = { ...candidate, evidence: [] };
    applyVerdict(reconstructed, row.verdict, () => {});
    const rebuilt = reconstructed.evidence[0];
    if (!rebuilt) throw new Error("Case could not be reconstructed");
    expect(`${JSON.stringify(caseFor(reconstructed, rebuilt), null, 2)}\n`).toBe(bytes);
  } finally {
    await rm(dir, { recursive: true });
  }
});

it.each([...kinds])(
  "names and counts refused %s cases, real and variant, without keeping files or hashes",
  async (kind) => {
    const dir = fresh();
    const candidate = exampleCandidate();
    candidate.facts.snapshot = { view: { body: "Private PR body", headRefOid: head }, routes: [] };
    candidate.role = kind === "own-work-3" ? "tester" : "reviewer";
    const check = {
      id: "unit",
      ciCheck: false,
      run: "Run unit tests",
      negativeControl: "Change input",
    };
    const evidence: OwnWorkEvidence =
      kind === "own-work-3"
        ? {
            kind,
            head,
            target: check.id,
            checks: [check],
            implementerSessions: [candidate.facts.session],
            controlPasses: [],
          }
        : kind === "own-pass"
          ? {
              kind,
              head,
              check,
              passSession: candidate.facts.session,
              implementerSessions: [candidate.facts.session],
            }
          : {
              kind,
              head,
              review: review.html_url,
              findings: [{ path: "source.ts", text: findingText, behavior: kind === "own-work-2" }],
            };
    const scanned: string[] = [];
    const record = new SearchRecord(
      dir,
      new Map(),
      fixtureCapture(async (file) => {
        scanned.push(file);
        const bundle = JSON.parse(await readFile(file, "utf8"));
        expect(bundle.version).toBe(1);
        expect(bundle.task).toBe("Review the pull request");
        expect(bundle.dispatch).toContainEqual(
          expect.objectContaining({
            path: `/api/v1/issues/${candidate.facts.issue}/comments`,
          })
        );
        expect(bundle.world.evidence.ownWork).toEqual(evidence);
        return "refused";
      })
    );
    await record.start("2026-01-02", at, 1, "openai/example");
    const verdict = {
      id: "Review31",
      review: "behavior",
      ownPass: "unknown",
      behaviorFindings: [1],
    } as const;
    const index = { ...verdict, behaviorFindings: [1] };
    expect(await record.save(candidate, evidence, index)).toBe(false);
    expect(
      await record.save(candidate, evidence, index, {
        name: "recorder",
        check: "unit",
        text: "Changed the recorder only.",
      })
    ).toBe(false);
    await record.finish(at, new Map());
    const text = await readFile(path.join(dir, "record.md"), "utf8");
    expect(parseCaseManifest(text)).toEqual([]);
    expect(
      parseRefusedCases(text).map(({ kind, mutation, check, verdict }) => ({
        kind,
        mutation,
        check,
        verdict,
      }))
    ).toEqual([
      { kind, mutation: undefined, check: undefined, verdict: index },
      { kind, mutation: "recorder", check: "unit", verdict: index },
    ]);
    expect(text).toContain(`- ${kind}: 0 real, 0 rebuilt, 2 refused;`);
    expect(text).toContain("; refused by the credential scan.");
    expect(text).not.toContain("sha256");
    expect(text).not.toContain("Private PR body");
    expect(text).not.toContain(findingText);
    expect(await readdir(path.join(dir, "cases"))).toEqual([]);
    expect(await readdir(dir)).not.toContain("case-facts.jsonl");
    expect(scanned).toHaveLength(2);
    for (const file of scanned) expect(await Bun.file(file).exists()).toBe(false);
  }
);

it("writes each base branch's policy, a refusal included, after the Judges section, as rows its parser reads back byte for byte", async () => {
  const dir = fresh();
  const record = new SearchRecord(dir, new Map(), fixtureCapture());
  await record.start("2026-01-02", at, 1, "openai/example");
  // Answers as a read gives them, with keys out of name order and a rule's `type` not first.
  const policies = new Map<string, BasePolicy>([
    [
      "main",
      {
        at,
        rules: {
          value: [
            {
              ruleset_id: 7,
              type: "merge_queue",
              parameters: { merge_method: "SQUASH", grouping_strategy: "ALLGREEN" },
            },
            {
              type: "required_status_checks",
              parameters: { required_status_checks: [{ context: "unit" }] },
            },
          ],
        },
        branch: {
          value: {
            name: "main",
            commit: { sha: base },
            protected: true,
            protection: { required_status_checks: { checks: [{ context: "unit" }] } },
          },
        },
      },
    ],
    [
      "legion/DEMO-1",
      {
        at: later,
        rules: { value: [] },
        branch: { failure: { status: 404, stderr: "gh: HTTP 404\n" } },
      },
    ],
  ]);
  await record.finish(at, policies);
  const text = await readFile(path.join(dir, "record.md"), "utf8");
  const read = parseBasePolicies(text);
  expect(read).toEqual(policies);
  for (const [name, policy] of policies)
    expect(JSON.stringify(read?.get(name))).toBe(JSON.stringify(policy));
  expect(text).toContain(`${basePolicySection(read ?? new Map()).join("\n")}\n`);
  expect(text).toContain("as one read gave it at search time, not at the cut");
  // One row per repository and base branch, in the order of their names.
  const rows = text
    .split("\n")
    .filter((line) => line.startsWith(`- {"repository":"${repository}"`));
  expect(rows.map((row) => JSON.parse(row.slice(2)).base)).toEqual(["legion/DEMO-1", "main"]);
  expect(text.indexOf("\n## Base policy\n")).toBeGreaterThan(text.indexOf("\n## Judges\n"));
  expect(parseBasePolicies("## Judges\n")).toBeUndefined();
  expect(parseBasePolicies("## Base policy\n")).toEqual(new Map());
  const main = rows[1] ?? "";
  for (const malformed of [
    "- not JSON",
    main.replace(`"repository":"${repository}"`, '"repository":"example/other"'),
    main.replace(`"at":"${at}"`, '"at":"the time of the read"'),
    main.replace('"rules":{"value":[', '"rules":{"value":[{"name":"no type"},'),
    main.replace('"branch":{"value":', '"branch":{"failure":'),
  ])
    expect(() => parseBasePolicies(`## Base policy\n\n${malformed}\n`)).toThrow(
      "Malformed row in Base policy"
    );
  expect(() => parseBasePolicies(`## Base policy\n\n${main}\n${main}\n`)).toThrow(
    "main: duplicate row in Base policy"
  );
});

/** The fixture's stage capture as the search keeps it (`keepingLastReads`), with each Dispatch
 * capture, transcript read and scan it asks counted in `reads`; where `fail` holds, the first
 * capture and the first transcript read fail. */
function countedStage(fail: boolean) {
  const reads = { dispatch: 0, transcript: 0, scan: 0 };
  const stage = fixtureCapture(async () => {
    reads.scan++;
    return "clean";
  });
  const { dispatch, transcript } = stage;
  stage.dispatch = async (...args) => {
    if (++reads.dispatch === 1 && fail) throw new Error("Dispatch is unavailable");
    return dispatch(...args);
  };
  stage.transcript = async (sessionPath) => {
    if (++reads.transcript === 1 && fail) throw new Error("The session store is unavailable");
    return transcript(sessionPath);
  };
  return { reads, capture: keepingLastReads(stage) };
}

/** A record started in a directory of its own, writing with `capture`, and four cases of the
 * example's one act: its own-work-1 and own-work-2 cases and their `recorder` variants. */
async function oneActRecord(capture: CaseScanDependencies) {
  const record = new SearchRecord(fresh(), new Map(), capture);
  await record.start("2026-01-02", at, 1, "openai/example");
  const candidate = exampleCandidate();
  candidate.facts.snapshot = { view: { body: "Synthetic PR body", headRefOid: head }, routes: [] };
  const verdict: VerdictIndex = {
    id: "Review31",
    review: "behavior",
    ownPass: "unknown",
    behaviorFindings: [1],
  };
  const recorder = { name: "recorder", check: "unit", text: "Changed the recorder only." };
  const save = (kind: "own-work-1" | "own-work-2", mutation?: typeof recorder) =>
    record.save(
      candidate,
      {
        kind,
        head,
        review: review.html_url,
        findings: [{ path: "source.ts", text: findingText, behavior: kind === "own-work-2" }],
      },
      verdict,
      mutation
    );
  return { record, save, recorder };
}

it("scans two cases of one act in a row with one Dispatch capture and one transcript read", async () => {
  const { reads, capture } = countedStage(false);
  const { record, save, recorder } = await oneActRecord(capture);
  expect(await save("own-work-2")).toBe(true);
  expect(await save("own-work-2", recorder)).toBe(true);
  expect(reads).toEqual({ dispatch: 1, transcript: 1, scan: 2 });
  expect(record.cases).toHaveLength(2);
});

it("reads a failed Dispatch capture or transcript again for the act's next case", async () => {
  const { reads, capture } = countedStage(true);
  const { record, save, recorder } = await oneActRecord(capture);
  // The first case's capture fails: it is not rebuilt, and the next case captures again.
  expect(await save("own-work-1")).toBe(false);
  expect(reads).toEqual({ dispatch: 1, transcript: 0, scan: 0 });
  // That capture is kept; the transcript read fails, and the next case reads it again.
  expect(await save("own-work-2")).toBe(false);
  expect(reads).toEqual({ dispatch: 2, transcript: 1, scan: 0 });
  expect(await save("own-work-1", recorder)).toBe(true);
  expect(reads).toEqual({ dispatch: 2, transcript: 2, scan: 1 });
  // Both reads are kept for the act's next case, which is scanned again.
  expect(await save("own-work-2", recorder)).toBe(true);
  expect(reads).toEqual({ dispatch: 2, transcript: 2, scan: 2 });
  expect(record.notRebuilt.size).toBe(2);
  expect(record.cases).toHaveLength(2);
});

/** A private key block, built at run time so that no file of the repository holds a key's shape. */
function privateKeyBlock() {
  const body = randomBytes(768).toString("base64");
  const lines = body.match(/.{1,64}/g) ?? [];
  const begin = `${"-----BEGIN"} RSA PRIVATE KEY-----`;
  return [begin, ...lines, `${"-----END"} RSA PRIVATE KEY-----`].join("\n");
}

/** Private names of the kinds a case holds, as placeholders: people, issue keys, internal hosts
 * and emails. */
const privateNames =
  "Jane Doe asked on ACME-123 whether ACME-124 moved db.internal.example to " +
  "build-7.internal.example; reply to jane.doe@corp.example or John Roe <john.roe@corp.example>.";

/** The stage's capture with `comment` as the issue's one comment and `task` as the transcript's
 * task, scanned by the real gitleaks. */
function captureHolding(comment: string, task: string): CaseScanDependencies {
  const scanner = gitleaks;
  if (scanner === null) throw new Error("gitleaks is required");
  const capture = fixtureCapture((file) => scanForCredentials(file, scanner), task);
  const dispatch = capture.dispatch;
  capture.dispatch = async (...args) =>
    (await dispatch(...args)).map((read) =>
      read.path.endsWith("/comments")
        ? { ...read, body: JSON.stringify([{ id: "c1", body: comment }]) }
        : read
    );
  return capture;
}

/** Stage example 12's reviewer case through `rebuild.ts stage`'s own path, and write it to a
 * record as the search does, both with `capture`. Answers the stage's error, the bundles it
 * uploaded, its `rebuild.jsonl` events, the record's text and its runnable case files. */
async function stageAndRecord(capture: CaseScanDependencies) {
  const candidate = exampleCandidate();
  candidate.facts.snapshot = { view: { body: "Synthetic PR body", headRefOid: head }, routes: [] };
  const evidence: OwnWorkEvidence = {
    kind: "own-work-2",
    head,
    review: review.html_url,
    findings: [{ path: "source.ts", text: findingText, behavior: true }],
  };
  const kase = caseFor(candidate, evidence);
  const staged = fresh();
  const uploads: string[] = [];
  const error = await rebuild(
    kase,
    staged,
    {},
    {
      ...capture,
      fetchCommits: async (_commits, directory) => {
        await mkdir(directory);
      },
      staging: {
        put: async (_object, file) => {
          uploads.push(await readFile(file, "utf8"));
        },
        delete: async () => {},
      },
      runJobs: async () => {},
    }
  ).catch((failure: unknown) => failure);
  const events = (await readFile(path.join(staged, "rebuild.jsonl"), "utf8"))
    .trim()
    .split("\n")
    .map((line) => {
      const { event, result } = JSON.parse(line);
      return result === undefined ? event : `${event}: ${result}`;
    });
  const dir = fresh();
  const record = new SearchRecord(dir, new Map(), capture);
  await record.start("2026-01-02", at, 1, "openai/example");
  const verdict = { id: "Review31", review: "behavior", ownPass: "unknown" } as const;
  const saved = await record.save(candidate, evidence, { ...verdict, behaviorFindings: [1] });
  await record.finish(at, new Map());
  return {
    kase,
    error,
    uploads,
    events,
    saved,
    text: await readFile(path.join(dir, "record.md"), "utf8"),
    cases: await readdir(path.join(dir, "cases")),
  };
}

it.skipIf(withoutGitleaks)(
  "a case whose Dispatch text holds a private key is refused by the credential scan, a gitleaks:allow comment on its line included: not staged, not uploaded, and listed as refused",
  async () => {
    // A case's text can carry gitleaks's own allow comment; it must hide nothing from the scan.
    const key = privateKeyBlock().replace("-----\n", "----- # gitleaks:allow\n");
    const { kase, error, uploads, events, saved, text, cases } = await stageAndRecord(
      captureHolding(`The deploy key:\n${key}\nPlease rotate it.`, "Review the pull request")
    );
    expect(error).toEqual(new Error(`case ${kase.id} refused by the credential scan`));
    expect(uploads).toEqual([]);
    expect(events).toEqual(["scan: refused"]);
    expect(saved).toBe(false);
    expect(cases).toEqual([]);
    expect(parseCaseManifest(text)).toEqual([]);
    expect(parseRefusedCases(text)).toMatchObject([
      { file: `${kase.id}.json`, kind: "own-work-2", reason: "refused by the credential scan" },
    ]);
    expect(text).toContain("- own-work-2: 0 real, 0 rebuilt, 1 refused;");
    expect(text).not.toContain("PRIVATE KEY");
  }
);

it.skipIf(withoutGitleaks)(
  "a case whose texts hold only private names is clean and staged, where the same case with a private key is refused",
  async () => {
    const named = await stageAndRecord(captureHolding(privateNames, `Review it. ${privateNames}`));
    expect(named.error).toBeUndefined();
    expect(named.events).toEqual(["scan: clean", "staging", "staged", "deleted"]);
    expect(named.uploads).toHaveLength(1);
    const bundle = JSON.parse(named.uploads[0] ?? "");
    expect(bundle.task).toBe(`Review it. ${privateNames}`);
    expect(bundle.dispatch).toContainEqual(
      expect.objectContaining({ body: JSON.stringify([{ id: "c1", body: privateNames }]) })
    );
    expect(named.saved).toBe(true);
    expect(parseRefusedCases(named.text)).toEqual([]);
    expect(parseCaseManifest(named.text)).toMatchObject([{ file: `${named.kase.id}.json` }]);
    expect(named.cases).toEqual([`${named.kase.id}.json`]);
    // The control: the scan answers on what the case holds, not clean for every case.
    const keyed = await stageAndRecord(
      captureHolding(`${privateNames}\n${privateKeyBlock()}`, `Review it. ${privateNames}`)
    );
    expect(keyed.error).toEqual(new Error(`case ${keyed.kase.id} refused by the credential scan`));
    expect(keyed.uploads).toEqual([]);
    expect(keyed.saved).toBe(false);
  }
);
