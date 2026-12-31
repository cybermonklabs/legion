import { expect, test } from "bun:test";
import { readdir } from "node:fs/promises";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { runC8 } from "../c8";
import { archivedC8Fixture, item } from "./c8-archived-fixture";

const fixture = archivedC8Fixture(temporaryDirectory("c8-archived-requests-"));

test("C8 retries an UNKNOWN without a code notice and retains only request-valid cached votes", async () => {
  const run = await fixture("unknown", [
    {
      ...item("plain", "Keep the cache?"),
      decisionRequestedAt: "2026-01-03T00:00:00.000001Z",
      answeredAt: "2026-01-03T00:00:00.000002Z",
    },
    item("code", "Review src/cache.ts?"),
  ]);
  expect(await runC8(run.args, run.transport, run.inputs)).toBe(1);
  const report = await Bun.file(join(run.out, "c8.json")).json();
  const packets = await Bun.file(join(run.out, "packets.json")).json();
  expect(packets).toHaveLength(2);
  expect(
    packets.every(
      (one: { packet: string }) =>
        one.packet.includes("Pre-answer issue title") && !one.packet.includes("POST_CUT_")
    )
  ).toBe(true);
  const plain = report.votes.filter((vote: { caseId: string }) => vote.caseId === "sealed:plain");
  expect(plain).toHaveLength(9);
  expect(plain.every((vote: { unknown?: boolean }) => !vote.unknown)).toBe(true);
  expect(report.unknownByKindAndArm.question).toEqual({ skill: 3, none: 3, previous: 3 });
  const caches = await readdir(join(run.out, "judgements"));
  const answers = await Promise.all(
    caches.map((name) => Bun.file(join(run.out, "judgements", name, "answer.json")).json())
  );
  expect(
    answers
      .filter((answer) => answer.text.includes("VERDICT: ACT"))
      .map((answer) => answer.attempts)
  ).toEqual(Array(9).fill(2));
  const markdown = await Bun.file(join(run.out, "c8.md")).text();
  expect(markdown).toContain(
    "Common scored report cases: skill 1/1 = 1.000 (dropped 0) | none 1/1 = 1.000 (dropped 0) | previous 1/1 = 1.000 (dropped 0)"
  );
});

test("C8 records missing and unreadable question documents per case and still judges the readable case", async () => {
  const run = await fixture("documents", [
    item("missing", "Read dispatch://ACME-2/spec and choose."),
    item("unreadable", "Read dispatch://ACME-3/spec and choose."),
    item("image", "See dispatch://ACME-4/artifact/before@v1 and keep the cache?"),
    item("readable", "Keep the cache?"),
  ]);
  await run.source("/api/v1/issues/ACME-2/artifacts", []);
  await run.source("/api/v1/issues/ACME-3/artifacts", [
    { id: "doc", name: "spec.md", primary: true },
  ]);
  await run.source("/api/v1/artifacts/doc", {
    id: "doc",
    name: "spec.md",
    versions: [{ number: 1, created_at: "2026-01-01T00:00:00Z" }],
  });
  await run.source("/api/v1/artifacts/doc/versions/1", {
    markdown: "Unreadable timestamp",
    created_at: "not-a-date",
  });
  await run.source("/api/v1/issues/ACME-4/artifacts/before", {
    id: "image",
    kind: "image",
    name: "before.png",
    versions: [{ number: 1, created_at: "2026-01-01T00:00:00Z" }],
  });
  expect(await runC8(run.args, run.transport, run.inputs)).toBe(2);
  const report = await Bun.file(join(run.out, "c8.json")).json();
  expect(report.caseFaults).toHaveLength(2);
  expect(report.caseFaults.map((fault: { caseId: string }) => fault.caseId).sort()).toEqual([
    "sealed:missing",
    "sealed:unreadable",
  ]);
  expect(report.caseFaults.every((fault: { fault: string }) => /document/.test(fault.fault))).toBe(
    true
  );
  expect(report.votes).toHaveLength(18);
  expect(
    report.votes.filter((vote: { caseId: string }) => vote.caseId === "sealed:readable")
  ).toHaveLength(9);
  expect(
    report.votes.filter((vote: { caseId: string }) => vote.caseId === "sealed:image")
  ).toHaveLength(9);
  expect(report.passes).toBe(false);
  expect(report.kinds.question.arms.skill.cases).toBe(2);
  const markdown = await Bun.file(join(run.out, "c8.md")).text();
  expect(markdown).toContain("packet faults 2");
  expect(markdown).toContain("sealed:missing");
  expect(markdown).toContain("sealed:unreadable");
});
