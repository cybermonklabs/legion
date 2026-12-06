import { expect, it } from "bun:test";
import { readdir, readFile } from "node:fs/promises";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  at,
  author,
  check,
  exampleCandidate,
  fixtureCapture,
  head,
  noStores,
  pass,
  reader,
  step,
} from "./own-work-search-fixtures";
import { SearchIndex } from "./own-work-search-index";
import { parseCaseManifest, parseRefusedCases } from "./own-work-search-manifest";
import { evidenceCiJob } from "./own-work-search-model";
import { SearchRecord } from "./own-work-search-record";
import type { Candidate } from "./own-work-search-replay";
import { Sources } from "./own-work-search-sources";
import {
  alternateRecorder,
  checkRunsAt,
  synthesizeRecorderVariants,
} from "./own-work-search-variants";

const route = `repos/cybermonklabs/legion/commits/${head}/check-runs?filter=all&per_page=100`;
const completed = { status: "completed", started_at: at, completed_at: at, conclusion: "success" };
const docs = { ...check, run: "Read CI results for the build of the docs site." };
const fresh = temporaryDirectories("own-work-variants");

/** Sources whose head has these pages of check runs. */
function pagedRuns(pages: object[][]) {
  class PagedRuns extends Sources {
    override async command(args: string[]) {
      expect(args).toEqual(["gh", "api", "--paginate", "--slurp", route]);
      return JSON.stringify(pages.map((check_runs) => ({ check_runs })));
    }
  }
  return new SearchIndex(new PagedRuns(fresh(), noStores));
}

it("finds a CI job among the check runs of every page", async () => {
  const build = { ...completed, name: "docs / build" };
  const units = Array.from({ length: 100 }, (_, i) => ({ ...completed, name: `unit ${i}` }));
  const runs = await checkRunsAt(pagedRuns([units, [build]]), head, at);
  expect(runs).toHaveLength(101);
  expect(evidenceCiJob(docs, runs)).toBe(build.name);
});

it("finds a CI job only among the check runs started by the cut, each as it stood then", async () => {
  const after = "2026-01-01T12:30:00Z";
  // At the cut the build was running: its cancellation after the cut does not hide it.
  const build = {
    ...completed,
    name: "docs / build",
    completed_at: after,
    conclusion: "cancelled",
  };
  // A second job of the docs site, started after the cut, which the case does not show.
  const site = { ...completed, name: "docs / site", started_at: after, completed_at: after };
  const runs = await checkRunsAt(pagedRuns([[build, site]]), head, at);
  expect(runs).toEqual([{ ...build, status: "in_progress", completed_at: null, conclusion: null }]);
  expect(evidenceCiJob(docs, runs)).toBe(build.name);
});

function nearMiss(role: Candidate["role"], number: number) {
  const candidate = exampleCandidate();
  candidate.role = role;
  candidate.facts.session = `00000000-0000-4000-8000-${String(number).padStart(12, "0")}`;
  candidate.facts.snapshot = { view: { body: "Synthetic PR body", headRefOid: head }, routes: [] };
  candidate.facts.records = [{ ...step, type: "implementation", role: "builder", session: author }];
  candidate.facts.trailers = [{ commit: head, role: "builder", session: author }];
  candidate.facts.checks = [
    {
      ...check,
      run: "Run unit tests",
      negative_control: "Change the input",
      results: [{ ...pass, session: reader }],
    },
  ];
  return candidate;
}

it.each(["reviewer", "tester"] as const)(
  "recorder variants fill the %s kind only after clean scans and use at most one variant per turn",
  async (role) => {
    const dir = fresh();
    let scans = 0;
    const record = new SearchRecord(
      dir,
      new Map(),
      fixtureCapture(async () => {
        scans++;
        return scans === 1 ? "refused" : "clean";
      })
    );
    await record.start("2026-01-02", at, 1, "openai/example");
    const misses = Array.from({ length: 12 }, (_, i) => ({ candidate: nearMiss(role, i + 100) }));
    const first = misses[0];
    if (!first) throw new Error("Expected a near miss");
    await synthesizeRecorderVariants(record, [first, first, ...misses.slice(1)]);
    await record.finish(at, new Map());
    const text = await readFile(path.join(dir, "record.md"), "utf8");
    const kind = role === "tester" ? "own-work-3" : "own-pass";
    expect(scans).toBe(11);
    const rows = parseCaseManifest(text);
    expect(rows).toHaveLength(10);
    expect(rows.every((row) => row.kind === kind && row.mutation === "recorder")).toBe(true);
    expect(new Set(rows.map(({ source }) => source)).size).toBe(10);
    expect(parseRefusedCases(text)).toMatchObject([{ kind, mutation: "recorder" }]);
    expect(await readdir(path.join(dir, "cases"))).toHaveLength(10);
    expect(text).toContain(`${kind}: 0 real, 10 rebuilt, 1 refused;`);
  }
);

it("counts listed rebuilt cases toward ten before choosing another recorder source", async () => {
  const dir = fresh();
  let scans = 0;
  const record = new SearchRecord(
    dir,
    new Map(),
    fixtureCapture(async () => {
      scans++;
      return "clean";
    })
  );
  await record.start("2026-01-02", at, 1, "openai/example");
  for (let i = 0; i < 10; i++) {
    const variant = alternateRecorder(nearMiss("reviewer", i + 100));
    if (!variant) throw new Error("Expected a recorder variant");
    await record.save(
      variant.candidate,
      variant.evidence,
      undefined,
      i === 9
        ? {
            name: "recorder",
            check: variant.check,
            text: variant.change,
          }
        : undefined
    );
  }
  await synthesizeRecorderVariants(record, [{ candidate: nearMiss("reviewer", 200) }]);
  expect(scans).toBe(10);
  await record.finish(at, new Map());
  const text = await readFile(path.join(dir, "record.md"), "utf8");
  expect(parseCaseManifest(text)).toHaveLength(10);
  expect(text).toContain("own-pass: 9 real, 1 rebuilt, 0 refused;");
});
