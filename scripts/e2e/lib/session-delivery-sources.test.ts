import { expect, test } from "bun:test";
import { join } from "node:path";
import { expectNoMissingHelpers, nameMissingHelpers, scriptFunctions } from "./script-functions";

const script = join(import.meta.dir, "..", "envoy-session-delivery.sh");
const fn = scriptFunctions(script);
const tree = "listener-commit (git archive into the run's tree)";

// Run the same source descriptions that table.txt's header and --expect-lost's verdict print.
// No build is needed to distinguish a listener built from another revision beside this checkout's
// Dispatch from a run whose --dispatch-from-build also builds Dispatch at that listener revision.
function sources(dispatch: string, prebuilt: boolean): { table: string; control: string } {
  const run = Bun.spawnSync([
    "bash",
    "-c",
    `${nameMissingHelpers(script)}
set -u
tree_label=$1
plugins_label=$1
dispatch_label=$2
prebuilt_natsd=$3
prebuilt_natsd_sha256=abc123
prebuilt_fixturebuckets= prebuilt_fixturebuckets_sha256=
prebuilt_dispatch= prebuilt_dispatch_sha256=
prebuilt_oidc_issuer= prebuilt_oidc_issuer_sha256=
prebuilt_listener= prebuilt_listener_sha256=
prebuilt_legion= prebuilt_legion_sha256=
prebuilt_web= prebuilt_web_sha256=
serve=
${fn("part_source")}
${fn("set_sources")}
set_sources
printf '%s\n%s\n' "$sources_table" "$sources_control"`,
    "sources",
    tree,
    dispatch,
    prebuilt ? "/caller/natsd" : "",
  ]);
  expectNoMissingHelpers(run.stdout.toString(), run.stderr.toString());
  expect(run.stderr.toString()).toBe("");
  expect(run.exitCode).toBe(0);
  const [table, control] = run.stdout.toString().trimEnd().split("\n");
  if (table === undefined || control === undefined)
    throw new Error(`the sources script printed ${JSON.stringify(run.stdout.toString())}`);
  return { table, control };
}

test("without prebuilt inputs the table and verdict distinguish Dispatch's build source", () => {
  const current = sources("this checkout", false);
  const historical = sources(tree, false);
  expect(current.table).toContain("Dispatch this checkout");
  expect(current.control).toContain("Dispatch this checkout");
  expect(historical.table).toContain(`Dispatch ${tree}`);
  expect(historical.control).toContain(`Dispatch ${tree}`);
  expect(current.table).not.toBe(historical.table);
  expect(current.control).not.toBe(historical.control);
});

test("with a prebuilt input the table and verdict retain Dispatch's source and input hash", () => {
  for (const dispatch of ["this checkout", tree]) {
    const { table, control } = sources(dispatch, true);
    expect(table).toContain(`envoy-dispatch: built from ${dispatch}`);
    expect(table).toContain("natsd: the caller's build /caller/natsd (sha256 abc123)");
    expect(control).toBe(table);
  }
});
