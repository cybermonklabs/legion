import { describe, expect, test } from "bun:test";
import { type RehearsalProcess, type RehearsalRun, rehearsalProblems } from "./rehearsal-judge";

const b = "b".repeat(40);
const enforcement = "e".repeat(40);
const run: RehearsalRun = {
  recoveryImage: `ghcr.io/example/envoy@sha256:${"1".repeat(64)}`,
  recoveryIndexDigest: `sha256:${"2".repeat(64)}`,
  recoveryCommit: b,
  baseCommit: b,
  enforcementCommit: enforcement,
  podUID: "pod-1",
};
const inventory = {
  entries: [
    { id: "r01-a", class: "refuses" },
    { id: "r01-b", class: "refuses", unreachable: true },
    { id: "r01-c", class: "accepts" },
  ],
};
const processes: RehearsalProcess[] = [
  { name: "processes/1.json", record: { executable: "/usr/local/bin/envoy-dispatch", executable_sha256: "3".repeat(64) } },
];

// The record of a drive whose image is B's own, standing in before any T exists: its census ran
// over the three trees and found no kept lonecr call.
function report(): Record<string, unknown> {
  return {
    role: "Rehearsal",
    source_only: false,
    passed: true,
    image: {
      image: run.recoveryImage,
      platform_digest: run.recoveryImage.split("@")[1],
      index_digest: run.recoveryIndexDigest,
      source_commit: b,
      container: "rehearsal",
      pod_uid: "pod-1",
    },
    history: { b_commit: b, image_commit: b },
    rows: [{ verdict: "pass" }],
    kept_code: {
      b_commit: b,
      h_commit: enforcement,
      image_commit: b,
      search: "each call of the lonecr package",
      files_read: { b: 3125, h: 3140, image: 3125 },
      kept_code: [],
      later_writes: [],
    },
  };
}

describe("rehearsalProblems", () => {
  test("an empty kept-code list with the census's proof passes", () => {
    expect(rehearsalProblems(report(), inventory, processes, run)).toEqual([]);
  });

  test("an empty kept-code list without the census's proof fails by name", () => {
    const record = report();
    record.kept_code = { kept_code: [], later_writes: [] };
    const problems = rehearsalProblems(record, inventory, processes, run);
    expect(problems).toHaveLength(1);
    expect(problems[0]).toStartWith("the kept-code census holds no proof that it ran:");
    for (const named of ["b_commit is null", "h_commit is null", "image_commit is null", "it names no search", "it read no file of image"]) {
      expect(problems[0]).toContain(named);
    }
  });

  test("each part of the proof is required on its own", () => {
    const cases: [string, (kept: Record<string, unknown>) => void, string][] = [
      ["no search", (kept) => delete kept.search, "it names no search"],
      ["a tree read no file", (kept) => (kept.files_read = { b: 3125, h: 3140, image: 0 }), "it read no file of image"],
      ["another image commit searched", (kept) => (kept.image_commit = enforcement), `image_commit is "${enforcement}", not ${b}`],
      ["another H searched", (kept) => (kept.h_commit = b), `h_commit is "${b}", not ${enforcement}`],
    ];
    for (const [name, mutate, named] of cases) {
      const record = report();
      mutate(record.kept_code as Record<string, unknown>);
      const problems = rehearsalProblems(record, inventory, processes, run);
      expect(problems, name).toEqual([`the kept-code census holds no proof that it ran: ${named}`]);
    }
  });

  test("a census with no kept-code list is missing", () => {
    const record = report();
    (record.kept_code as Record<string, unknown>).kept_code = null;
    expect(rehearsalProblems(record, inventory, processes, run)).toEqual(["the kept-code record is missing"]);
  });

  test("a binding of another pod and a process of another executable are named", () => {
    const record = report();
    (record.image as Record<string, unknown>).pod_uid = "pod-2";
    const other: RehearsalProcess[] = [{ name: "processes/2.json", record: { executable: "/work/rehearsal/dispatch.test", executable_sha256: "4".repeat(64) } }];
    expect(rehearsalProblems(record, inventory, other, run)).toEqual([
      "the image binding does not name this run",
      "processes/2.json ran another executable",
    ]);
  });
});
