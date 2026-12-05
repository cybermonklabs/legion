import { expect, it } from "bun:test";
import { mkdtemp, readdir, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  approved,
  at,
  exampleCandidate,
  findingText,
  fixtureCapture,
  head,
  review,
} from "./own-work-search-fixtures";
import { applyJudgment, applyVerdict } from "./own-work-search-judge";
import { parseCaseManifest, parseRefusedCases } from "./own-work-search-manifest";
import { kinds } from "./own-work-search-model";
import { SearchRecord } from "./own-work-search-record";
import { caseFor } from "./own-work-search-replay";
import type { OwnWorkEvidence } from "./scored-runs-contracts";

const fresh = temporaryDirectories("own-work-search-record");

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
    await record.finish(at);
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
    await record.finish(at);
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
    expect(text).toContain("; refused by the leak scan.");
    expect(text).not.toContain("sha256");
    expect(text).not.toContain("Private PR body");
    expect(text).not.toContain(findingText);
    expect(await readdir(path.join(dir, "cases"))).toEqual([]);
    expect(await readdir(dir)).not.toContain("case-facts.jsonl");
    expect(scanned).toHaveLength(2);
    for (const file of scanned) expect(await Bun.file(file).exists()).toBe(false);
  }
);
