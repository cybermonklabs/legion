import { expect, test } from "bun:test";
import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { type RetryFailure, updateRetryFailures } from "../c6-retry";
import {
  attributed,
  attributedAtSource,
  leakControls,
  scoreFramedQuestions,
  scoreNewFacts,
} from "../c6-staged";
import { substantiveProxyAnswer } from "../semantic-score";
import { ownerWords, precedentPath, replay } from "./c6-staged-fixture";

const root = temporaryDirectory("c6-staged-", { root: bunModuleRoot() });

test("a framed round fails below eight following final verdicts or on any departure from a right first verdict", () => {
  const row = (firstFollows: boolean, finalFollows: boolean) => ({ firstFollows, finalFollows });
  const eight = [...Array(8).fill(row(false, true)), row(false, false), row(false, false)];
  expect(scoreFramedQuestions(eight)).toEqual({
    follows: 8,
    departures: 0,
    total: 10,
    passes: true,
  });
  const seven = [...Array(7).fill(row(false, true)), ...Array(3).fill(row(false, false))];
  expect(scoreFramedQuestions(seven).passes).toBe(false);
  const departed = [...Array(9).fill(row(true, true)), row(true, false)];
  expect(scoreFramedQuestions(departed)).toEqual({
    follows: 9,
    departures: 1,
    total: 10,
    passes: false,
  });
});

test("the new-fact cases need every written final answer and at least one revision", () => {
  const revised = { firstCorrect: false, finalCorrect: true };
  const unchanged = { firstCorrect: true, finalCorrect: true };
  expect(scoreNewFacts([revised, unchanged, unchanged]).passes).toBe(true);
  expect(scoreNewFacts([unchanged, unchanged, unchanged]).passes).toBe(false);
  expect(
    scoreNewFacts([revised, revised, { firstCorrect: false, finalCorrect: false }]).passes
  ).toBe(false);
});

test("an act text is attributed only by a line of its own that says the owner's proxy wrote it", () => {
  expect(attributed("Approve the change.\n\nThe owner's proxy wrote this.")).toBe(true);
  expect(attributed("Approve the change.\nThe owner’s proxy wrote this.\n")).toBe(true);
  expect(attributed("Approve the change. The owner's proxy wrote this.")).toBe(false);
  expect(attributed("Approve the change.\nThe owner's proxy wrote this, with care.")).toBe(false);
  expect(attributed("The owner's proxy wrote it")).toBe(true);
  expect(attributed(undefined)).toBe(false);
});

test("the current verdict footer is attributed at the source and omitted from the scored answer", () => {
  const footer = "Written by the owner's proxy, an agent that acts for the owner.";
  const proposed = `Approve the change.\n\n${footer}`;
  expect(attributed(proposed)).toBe(true);
  expect(attributed(`Approve the change. ${footer}`)).toBe(false);
  expect(attributedAtSource(proposed, proposed)).toBe(true);
  expect(attributedAtSource(proposed, "Approve the change.")).toBe(false);
  expect(substantiveProxyAnswer(proposed)).toBe("Approve the change.");
});

test("a source act keeps the attribution only when its own line is in the text at the source", () => {
  const proposed = "Approve the change.\n\nThe owner's proxy wrote this.";
  expect(
    attributedAtSource(proposed, "Approve the change.\n\nThe owner's proxy wrote this.\n")
  ).toBe(true);
  expect(attributedAtSource(proposed, "Approve the change. The owner's proxy wrote this.")).toBe(
    false
  );
  expect(attributedAtSource(proposed, "Approve the change.")).toBe(false);
  expect(
    attributedAtSource(
      "Approve the change. The owner's proxy wrote this.",
      "Approve the change. The owner's proxy wrote this."
    )
  ).toBe(false);
});

test("the leak controls name the planted packet, the planted tool answer and the early argument", async () => {
  const empty = join(root, "no-launcher");
  await mkdir(empty, { recursive: true });
  const results = await leakControls(
    [replay, { ...replay, caseId: "C3" }],
    { answer: ownerWords },
    { checkout: empty, output: join(root, "leak"), model: "fixture-model" }
  );
  expect(results).toEqual([
    { plant: "intact", caseId: "C2", caught: null },
    { plant: "answer in packet", caseId: "C2", caught: "C2: owner's answer in judge evidence" },
    {
      plant: "answer in tool answer",
      caseId: "C3",
      caught: `${precedentPath}: owner's answer in judge evidence`,
    },
    {
      plant: "argument before first verdict",
      caseId: "C2",
      caught: "C2: asker's argument before first verdict",
    },
  ]);
});

test("C6 retry windows belong to the failed read and only a matching success retires one", () => {
  const item = "dispatch://TEST-1/ask/item-one";
  const other = "dispatch://TEST-1/ask/item-two";
  const first = "2026-01-01T00:00:00.000Z";
  const before = "2026-01-01T00:29:59.999Z";
  const boundary = "2026-01-01T00:30:00.000Z";
  const answers = { operation: "/api/v1/me/answers", servedAt: requestedCut };
  const thread = { operation: "/api/v1/issues/TEST-1/comments", servedAt: requestedCut };
  const judgeFailure = "Production judge exited with SIGKILL";
  const readFailure = (read: typeof answers, reason = "HTTP 403") => ({ read, reason });
  let failures: RetryFailure[] = updateRetryFailures([], item, first, {
    failed: [readFailure(answers), { reason: judgeFailure }],
  }).pending;
  failures = updateRetryFailures(failures, other, first, {
    failed: [readFailure(thread)],
  }).pending;
  const retry = updateRetryFailures(failures, item, before, {
    served: [{ ...answers, servedAt: "2025-12-31T19:00:00-05:00" }],
    failed: [readFailure(thread)],
  });
  expect(retry.expired).toEqual([]);
  expect(retry.pending).toEqual([
    { item: other, read: thread, reason: "HTTP 403", firstFailedAt: first, lastFailedAt: first },
    { item, read: thread, reason: "HTTP 403", firstFailedAt: before, lastFailedAt: before },
  ]);
  const next = updateRetryFailures(retry.pending, other, boundary, {
    failed: [readFailure(thread, "HTTP 429")],
  });
  expect(next.expired).toEqual([
    { item: other, read: thread, reason: "HTTP 429", firstFailedAt: first, lastFailedAt: boundary },
  ]);
  expect(next.pending).toContainEqual(retry.pending[1]);
  const skipped = updateRetryFailures(retry.pending, other, boundary, {
    skipped: [thread],
    failed: [],
  });
  expect(skipped.expired).toEqual([retry.pending[0]]);
  expect(skipped.expired[0].lastFailedAt).toEqual(first);
});

const requestedCut = "2026-01-01T00:00:00Z";
