import { expect, test } from "bun:test";
import { lockCandidates, lockPaths } from "./git-lock";

// All 22 rows (P1–P13 and C1–C9) are adversarial synthetic inputs, not captured git or jj fixtures.
const gitReport = ["Unable to create '", "': File exists"] as const;
const jjReport = ["The lockfile at '", "' might need manual deletion"] as const;

const pathCases = [
  { name: "P1", output: "fatal: not a git repository", report: gitReport, want: [] },
  { name: "P2", output: "fatal: Unable to create '", report: gitReport, want: [] },
  {
    name: "P3",
    output: "fatal: Unable to create '/a': Permission denied",
    report: gitReport,
    want: [],
  },
  { name: "P4", output: "Unable to create '': File exists.", report: gitReport, want: [] },
  {
    name: "P5",
    output: "Unable to create '': File exists.': File exists.",
    report: gitReport,
    want: ["': File exists."],
  },
  {
    name: "P6",
    output: "Unable to create '/a': File exists. Unable to create '/b': File exists.",
    report: gitReport,
    want: ["/a", "/b"],
  },
  {
    name: "P7",
    output: "Unable to create '/a\nb': File exists.",
    report: gitReport,
    want: ["/a\nb"],
  },
  {
    name: "P8",
    output: "Unable to create '/a\r\nb': File exists.\r\n",
    report: gitReport,
    want: ["/a\r\nb"],
  },
  {
    name: "P9",
    output: "fatal: Unable to create '/cut off\nerror: Unable to create '/a': File exists.",
    report: gitReport,
    want: ["/cut off\nerror: Unable to create '/a"],
  },
  {
    name: "P10",
    output: "Unable to create '/a': File exists. Unable to create '/b",
    report: gitReport,
    want: ["/a"],
  },
  {
    name: "P11",
    output: "The lockfile at '/a' might need manual deletion.",
    report: jjReport,
    want: ["/a"],
  },
  {
    name: "P12",
    output: "The lockfile at '/a' might need manual deletion.",
    report: gitReport,
    want: [],
  },
  {
    name: "P13",
    output: "Unable to create '🙂/é': File exists.",
    report: gitReport,
    want: ["🙂/é"],
  },
];
for (const { name, output, report, want } of pathCases) {
  test(`lockPaths: ${name}`, () => {
    expect(lockPaths(output, report)).toEqual(want);
  });
}

const belowLimit = "x".repeat(4095);
const atLimit = "x".repeat(4096);
const candidateCases = [
  { name: "C1", capture: "/a/index.lock", opening: gitReport[0], want: ["/a/index.lock"] },
  {
    name: "C2",
    capture: "/x Unable to create '/y Unable to create '/z",
    opening: gitReport[0],
    want: ["/x Unable to create '/y Unable to create '/z", "/y Unable to create '/z", "/z"],
  },
  {
    name: "C3",
    capture: "/x Unable to create '",
    opening: gitReport[0],
    want: ["/x Unable to create '"],
  },
  { name: "C4", capture: belowLimit, opening: gitReport[0], want: [belowLimit] },
  { name: "C5", capture: atLimit, opening: gitReport[0], want: [] },
  { name: "C6", capture: `${atLimit}${gitReport[0]}/lock`, opening: gitReport[0], want: ["/lock"] },
  {
    name: "C7",
    capture: `${gitReport[0].repeat(10000)}a`,
    opening: gitReport[0],
    want: Array.from({ length: 228 }, (_, index) => `${gitReport[0].repeat(227 - index)}a`),
    firstBytes: 4087,
  },
  {
    name: "C8",
    capture: `${jjReport[0].repeat(10000)}a`,
    opening: jjReport[0],
    want: Array.from({ length: 241 }, (_, index) => `${jjReport[0].repeat(240 - index)}a`),
    firstBytes: 4081,
  },
  { name: "C9", capture: "é".repeat(2048), opening: gitReport[0], want: [] },
];
for (const { name, capture, opening, want, firstBytes } of candidateCases) {
  test(`lockCandidates: ${name}`, () => {
    const candidates = lockCandidates(capture, opening);
    expect(candidates).toEqual(want);
    const byteLengths = candidates.map((candidate) => Buffer.byteLength(candidate, "utf8"));
    if (firstBytes !== undefined) expect(byteLengths[0]).toBe(firstBytes);
    for (const length of byteLengths) expect(length).toBeLessThan(4096);
  });
}
