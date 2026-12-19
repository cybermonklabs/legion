import { describe, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

const library = join(import.meta.dir, "port-range.sh");
const work = temporaryDirectory("port-range");

// guard runs `ports_below_ephemeral_range LABEL PORT...` in a bash that sources the library, with
// E2E_EPHEMERAL_RANGE_FILE naming a file that holds RANGE (the format of
// /proc/sys/net/ipv4/ip_local_port_range: two numbers, tab-separated), or naming no file when RANGE
// is null.
function guard(range: string | null, label: string, ...ports: string[]) {
  const file = join(work, `range-${Math.random().toString(16).slice(2)}`);
  if (range !== null) writeFileSync(file, range);
  const run = Bun.spawnSync(
    [
      "bash",
      "-c",
      '. "$1"; shift; ports_below_ephemeral_range "$@"',
      "guard",
      library,
      label,
      ...ports,
    ],
    { env: { PATH: process.env.PATH ?? "/usr/bin:/bin", E2E_EPHEMERAL_RANGE_FILE: file } }
  );
  return { code: run.exitCode, out: run.stdout.toString(), err: run.stderr.toString() };
}

describe("ports_below_ephemeral_range", () => {
  test("ports below a gVisor pod's range pass silently", () => {
    const run = guard("16000\t65535\n", "github-verified", "15091", "15099");
    expect(run.code).toBe(0);
    expect(run.err).toBe("");
  });

  test("a 19000s port inside a gVisor pod's range fails, naming the port, the range and where it was read", () => {
    const run = guard("16000\t65535\n", "github-verified PostgreSQL", "19091");
    expect(run.code).toBe(1);
    expect(run.err).toContain("github-verified PostgreSQL");
    expect(run.err).toContain("19091");
    expect(run.err).toContain("16000-65535");
    expect(run.err).toContain("range-");
  });

  test("Linux's default range leaves the 19000s outside", () => {
    expect(guard("32768\t60999\n", "two-builds base", "19071").code).toBe(0);
  });

  test("a range set to cover the new port fails it (the control)", () => {
    const run = guard("15000\t65535\n", "github-verified", "15091", "15099");
    expect(run.code).toBe(1);
    expect(run.err).toContain("15091");
    expect(run.err).toContain("15000-65535");
  });

  test("every port is checked, not only the first", () => {
    const run = guard("15095\t65535\n", "github-verified", "15091", "15099");
    expect(run.code).toBe(1);
    expect(run.err).toContain("15099");
    expect(run.err).not.toContain(" 15091 ");
  });

  test("an unreadable range is said, not passed as clean", () => {
    const run = guard(null, "two-builds base", "19071");
    expect(run.code).toBe(0);
    expect(run.err).toContain("could not read");
    expect(run.err).toContain("not checked");
  });

  test("a range file that holds no two numbers is said too", () => {
    const run = guard("garbage\n", "two-builds base", "19071");
    expect(run.code).toBe(0);
    expect(run.err).toContain("not checked");
  });

  test("a word that is no port is refused", () => {
    const run = guard("16000\t65535\n", "two-builds base", "19x71");
    expect(run.code).toBe(2);
    expect(run.err).toContain("19x71");
  });
});
