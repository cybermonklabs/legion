import { describe, expect, test } from "bun:test";
import { join } from "node:path";

// lib/issue-order.sh is dispatch://INFRA-6597's issue-order cases, sourced by a host driver
// (Stage 3's STAGE3_SCENARIO=issue-order). Two of its parts decide what a run touches before any
// case runs: which cases STAGE3_ORDER_CASES selects, and which pull requests on the smoke
// repository are the run's own to close. Each is run here from the file itself, sourced as a host
// sources it, over stubs of the host's fail and of gh.
const lib = join(import.meta.dir, "issue-order.sh");

function run(script: string, env: Record<string, string> = {}) {
  const result = Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -euo pipefail
fail() { printf 'FAIL %s\\n' "$*"; exit 1; }
. ${JSON.stringify(lib)}
${script}`,
    ],
    { env: { PATH: process.env.PATH ?? "", ...env } }
  );
  return { code: result.exitCode, out: result.stdout.toString() };
}

describe("issue_order_parse_cases", () => {
  test("an unset selection is every case, in the order the cases run", () => {
    expect(run(`issue_order_parse_cases; printf '%s\\n' "\${issue_order_cases[@]}"`)).toEqual({
      code: 0,
      out: "listed-order\nreal-prerequisite\norder-unavailable\nstale-sequence\narchitect-start\n",
    });
  });

  test("a comma list selects those cases alone", () => {
    const r = run(
      `issue_order_parse_cases
for c in listed-order real-prerequisite order-unavailable stale-sequence architect-start; do
  if issue_order_selected "$c"; then echo "yes $c"; else echo "no $c"; fi
done`,
      { STAGE3_ORDER_CASES: "order-unavailable,listed-order" }
    );
    expect(r).toEqual({
      code: 0,
      out: "yes listed-order\nno real-prerequisite\nyes order-unavailable\nno stale-sequence\nno architect-start\n",
    });
  });

  test("a name that is no case is refused, naming the cases", () => {
    const r = run("issue_order_parse_cases", { STAGE3_ORDER_CASES: "listed-order,merge-order" });
    expect(r.code).toBe(1);
    expect(r.out).toBe(
      "FAIL STAGE3_ORDER_CASES names 'merge-order', which is no case: listed-order real-prerequisite order-unavailable stale-sequence architect-start\n"
    );
  });
});

// gh answers the open pull requests of the smoke repository: two of this run's range, one just
// past it, one just below it, a Stage 4b LEGSMOKE run's, and one of another project.
const listing = JSON.stringify([
  { number: 11, headRefName: "legion/LEGSMOKE-500000" },
  { number: 12, headRefName: "legion/LEGSMOKE-500059" },
  { number: 13, headRefName: "legion/LEGSMOKE-500060" },
  { number: 14, headRefName: "legion/LEGSMOKE-499999" },
  { number: 15, headRefName: "legion/LEGSMOKE-873" },
  { number: 16, headRefName: "legion/S3123-500001" },
  { number: 17, headRefName: "legion/LEGSMOKE-500001-retry" },
]);
const gh = `gh() {
  local jq_filter= prev=
  for arg in "$@"; do
    [ "$prev" != --jq ] || jq_filter=$arg
    prev=$arg
  done
  printf '%s' "$LISTING" | jq -r "$jq_filter"
}
repo=sjawhar/legion-smoke project=LEGSMOKE`;

describe("issue_order_run_pull_requests", () => {
  test("names the open pull requests of the run's own range alone", () => {
    expect(
      run(`${gh}\nissue_order_base=500000\nissue_order_run_pull_requests`, { LISTING: listing })
    ).toEqual({ code: 0, out: "11\n12\n" });
  });

  test("names none before the run has its range", () => {
    expect(run(`${gh}\nissue_order_run_pull_requests`, { LISTING: listing })).toEqual({
      code: 0,
      out: "",
    });
  });

  // The control: the shared lib's listing by the project's name alone names a Stage 4b run's
  // pull request too, which is why the issue-order host replaces it.
  test("the listing by project name alone would name a Stage 4b run's", () => {
    const r = run(
      `${gh}
. ${JSON.stringify(join(import.meta.dir, "workflow.sh"))}
run_pull_requests`,
      { LISTING: listing }
    );
    expect(r.out.split("\n")).toContain("15");
  });
});
