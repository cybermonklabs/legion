import { expect, it } from "bun:test";
import { at, check, head, noStores } from "./own-work-search-fixtures";
import { SearchIndex } from "./own-work-search-index";
import { evidenceCiJob } from "./own-work-search-model";
import { Sources } from "./own-work-search-sources";
import { checkRunsAt } from "./own-work-search-variants";

const route = `repos/cybermonklabs/legion/commits/${head}/check-runs?filter=all&per_page=100`;
const completed = { status: "completed", started_at: at, completed_at: at, conclusion: "success" };
const docs = { ...check, run: "Read CI results for the build of the docs site." };

/** Sources whose head has these pages of check runs. */
function pagedRuns(pages: object[][]) {
  class PagedRuns extends Sources {
    override async command(args: string[]) {
      expect(args).toEqual(["gh", "api", "--paginate", "--slurp", route]);
      return JSON.stringify(pages.map((check_runs) => ({ check_runs })));
    }
  }
  return new SearchIndex(new PagedRuns("", noStores));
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
