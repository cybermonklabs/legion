import { describe, expect, test } from "bun:test";
import { join } from "node:path";

// lib/issue-order.sh is dispatch://INFRA-6597's issue-order cases, sourced by a host driver (the
// release run's host drives them through the SMOKE deployment's daemon). One of its parts decides
// what a run touches before any case runs: which cases ISSUE_ORDER_CASES selects. It is run here
// from the file itself, sourced as a host sources it, over a stub of the host's fail.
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
      { ISSUE_ORDER_CASES: "order-unavailable,listed-order" }
    );
    expect(r).toEqual({
      code: 0,
      out: "yes listed-order\nno real-prerequisite\nyes order-unavailable\nno stale-sequence\nno architect-start\n",
    });
  });

  test("a name that is no case is refused, naming the cases", () => {
    const r = run("issue_order_parse_cases", { ISSUE_ORDER_CASES: "listed-order,merge-order" });
    expect(r.code).toBe(1);
    expect(r.out).toBe(
      "FAIL ISSUE_ORDER_CASES names 'merge-order', which is no case: listed-order real-prerequisite order-unavailable stale-sequence architect-start\n"
    );
  });
});
