import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

// lib/controller-rig.sh's controller_rig_prebuilt, sourced as the architect checks source it, in a
// shell whose PATH starts with a nats-server stand-in. A box's own nats-server may be the stock
// release, so the prebuilt run names none on its own: require_nats_server then builds the one
// packages/envoy links for the run. A LEGION_E2E_NATS_BIN the caller exported stays as it is.
const rig = join(import.meta.dir, "controller-rig.sh");
const scratch = temporaryDirectories("controller-rig-test");

/** controller_rig_prebuilt's LEGION_E2E_NATS_BIN, or `unset`, with `callerBin` as the caller's
 *  own, or none where it is null. */
function prebuiltNatsBin(callerBin: string | null) {
  const dir = scratch();
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "nats-server"), '#!/bin/sh\necho "nats-server: v2.15.4"\n', {
    mode: 0o755,
  });
  const env: Record<string, string> = {};
  for (const [name, value] of Object.entries(process.env)) {
    if (value !== undefined && name !== "LEGION_E2E_NATS_BIN") env[name] = value;
  }
  env.PATH = `${bin}:${process.env.PATH ?? ""}`;
  if (callerBin !== null) env.LEGION_E2E_NATS_BIN = callerBin;
  const run = Bun.spawnSync(
    [
      "bash",
      "-c",
      'set -euo pipefail; . "$1"; controller_rig_prebuilt "$2/prebuilt" "$2/checkout"; printf "%s\\n" "${LEGION_E2E_NATS_BIN-unset}"',
      "_",
      rig,
      dir,
    ],
    { env }
  );
  return { code: run.exitCode, out: run.stdout.toString(), err: run.stderr.toString() };
}

test("a prebuilt run names no nats-server of its own where the caller named none", () => {
  expect(prebuiltNatsBin(null)).toEqual({ code: 0, out: "unset\n", err: "" });
});

test("a prebuilt run keeps the nats-server the caller named", () => {
  expect(prebuiltNatsBin("/x")).toEqual({ code: 0, out: "/x\n", err: "" });
});
