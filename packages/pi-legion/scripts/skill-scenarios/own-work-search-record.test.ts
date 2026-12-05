import { expect, it } from "bun:test";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import {
  approved,
  at,
  exampleCandidate,
  findingText,
  head,
  review,
} from "./own-work-search-fixtures";
import { applyJudgment, applyVerdict } from "./own-work-search-judge";
import { parseCaseManifest } from "./own-work-search-manifest";
import { SearchRecord } from "./own-work-search-record";
import { caseFor } from "./own-work-search-replay";

it("records only the identifiers, hash and verdict indexes needed to reproduce a case", async () => {
  const dir = await mkdtemp(path.join(tmpdir(), "own-work-search-record."));
  const candidate = exampleCandidate();
  candidate.facts.snapshot = { view: { body: "Private PR body", headRefOid: head }, routes: [] };
  const verdict = { ...approved, behaviorFindings: [1] };
  const judgment = { name: "Review31", verdict };
  const record = new SearchRecord(dir);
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
