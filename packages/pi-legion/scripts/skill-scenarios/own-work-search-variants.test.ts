import { expect, it } from "bun:test";
import { at, check, head, noStores } from "./own-work-search-fixtures";
import { SearchIndex } from "./own-work-search-index";
import { evidenceCiJob } from "./own-work-search-model";
import { Sources } from "./own-work-search-sources";
import { checkRunsAt } from "./own-work-search-variants";

it("finds a CI job among the check runs of every page", async () => {
  const route = `repos/cybermonklabs/legion/commits/${head}/check-runs?filter=all&per_page=100`;
  const build = { name: "docs / build", started_at: at, conclusion: "success" };
  class PagedRuns extends Sources {
    override async command(args: string[]) {
      expect(args).toEqual(["gh", "api", "--paginate", "--slurp", route]);
      return JSON.stringify([
        {
          check_runs: Array.from({ length: 100 }, (_, i) => ({
            name: `unit ${i}`,
            started_at: at,
            conclusion: "success",
          })),
        },
        { check_runs: [build] },
      ]);
    }
  }
  const runs = await checkRunsAt(new SearchIndex(new PagedRuns("", noStores)), head);
  expect(runs).toHaveLength(101);
  const docs = { ...check, run: "Read CI results for the build of the docs site." };
  expect(evidenceCiJob(docs, runs)).toBe(build.name);
});
