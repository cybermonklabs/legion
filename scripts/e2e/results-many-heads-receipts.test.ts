import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const driver = join(import.meta.dir, "results-many-heads.ts");
const doc = join(import.meta.dir, "docs/results-many-heads.md");
const scratch = temporaryDirectories("results-many-heads-receipts");

function declaredCases(): string[] {
  const fields = readFileSync(doc, "utf8")
    .split("\n")
    .filter((line) => line.startsWith("Cases:"));
  expect(fields).toHaveLength(1);
  return [...(fields[0] ?? "").matchAll(/`([^`]+)`/g)].map((match) => match[1] ?? "").sort();
}

function cellIds(): string[] {
  const run = Bun.spawnSync(["bun", driver, "cells"]);
  expect(run.stderr.toString()).toBe("");
  expect(run.exitCode).toBe(0);
  return run.stdout
    .toString()
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => line.split(" ")[0] ?? "");
}

const unreadableRead = {
  access: [],
  answers: [],
  client: { integrity: "sha512-none", label: "head", source: "checkout", version: "0.0.0" },
  code: 0,
  command: "results --issue K-1 --json",
  form: "json",
  github: {
    after_release: 0,
    fetches: 0,
    file: "read.github-requests.json",
    gate_fired_key: null,
    peak_commit_pulls_in_flight: 0,
    peak_in_flight: 0,
    repeated_keys: [],
    requests: 0,
  },
  issue: "main",
  stderr_file: "read.stderr",
  stdout_file: "read.stdout",
  wall_ms: 1,
};

function storedCell(id: string, reads: unknown[]): unknown {
  return {
    cpus: 1,
    credentials: [],
    delay_ms: 0,
    fault: null,
    faults_set: [],
    gate_set: null,
    id,
    judge: { kind: "equal" },
    notes: [],
    ok: true,
    plan: "1",
    problems: [],
    reads,
    server: { commit: "0".repeat(40), label: "base", sha256: "0".repeat(64) },
  };
}

test("a run that judged every cell and cannot read what cell 8 holds still reports each case", () => {
  const dir = scratch();
  const work = join(dir, "work");
  const evidence = join(dir, "evidence");
  const receipts = join(dir, "receipts.txt");
  mkdirSync(work, { recursive: true });
  mkdirSync(evidence, { recursive: true });
  writeFileSync(join(work, "manifest.json"), JSON.stringify({ open_heads: [] }));
  writeFileSync(
    join(work, "provenance.json"),
    JSON.stringify({ clients: {}, cpus: 1, servers: {} })
  );
  writeFileSync(receipts, "");
  const ids = cellIds();
  expect(ids.length).toBeGreaterThan(0);
  for (const id of ids) {
    const cellDir = join(evidence, "cells", id);
    mkdirSync(cellDir, { recursive: true });
    const reads = id === "c1-json" ? [unreadableRead] : [];
    writeFileSync(join(cellDir, "cell.json"), JSON.stringify(storedCell(id, reads)));
  }

  const run = Bun.spawnSync(["bun", driver, "report"], {
    env: {
      ...process.env,
      LEGION_E2E_CASE_RECEIPTS: receipts,
      RESULTS_MANY_HEADS_AGENT_TOKEN: "a-token",
      RESULTS_MANY_HEADS_DATABASE_URL: "postgres://nobody@127.0.0.1:1/none?sslmode=disable",
      RESULTS_MANY_HEADS_EVIDENCE: evidence,
      RESULTS_MANY_HEADS_WEBHOOK_SECRET: "a-secret",
      RESULTS_MANY_HEADS_WORK: work,
    },
  });

  const stderr = run.stderr.toString();
  expect(stderr).toContain("c1-json");
  expect(stderr).toContain("ENOENT");
  expect(run.exitCode).not.toBe(0);
  const reported = [
    ...new Set(
      readFileSync(receipts, "utf8")
        .split("\n")
        .filter((line) => line !== "")
    ),
  ].sort();
  expect(reported).toEqual(declaredCases());

  writeFileSync(receipts, "");
  const partial = Bun.spawnSync(["bun", driver, "report"], {
    env: {
      ...process.env,
      LEGION_E2E_CASE_RECEIPTS: receipts,
      RESULTS_MANY_HEADS_AGENT_TOKEN: "a-token",
      RESULTS_MANY_HEADS_CELLS: "c1-json",
      RESULTS_MANY_HEADS_DATABASE_URL: "postgres://nobody@127.0.0.1:1/none?sslmode=disable",
      RESULTS_MANY_HEADS_EVIDENCE: evidence,
      RESULTS_MANY_HEADS_WEBHOOK_SECRET: "a-secret",
      RESULTS_MANY_HEADS_WORK: work,
    },
  });
  expect(partial.stderr.toString()).toContain("ENOENT");
  expect(partial.exitCode).not.toBe(0);
  expect(readFileSync(receipts, "utf8")).toBe("");
});
