import { expect, test } from "bun:test";
import { chmodSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

const dir = temporaryDirectory("graph-shadow-cli");
const ENTRY = resolve(import.meta.dir, "..", "graph-shadow.ts");
const NO_TOOLS = readFileSync(join(import.meta.dir, "fixtures", "omp-json-no-tools.jsonl"), "utf8");

/** A stand-in omp that writes the directory of each of its runs to `<itself>.cwd`. */
function recordingOmp(): string {
  const bin = join(dir, "omp");
  const stream = NO_TOOLS.trim().replaceAll("'", "'\\''");
  writeFileSync(
    bin,
    `#!/bin/sh
pwd >> "${bin}.cwd"
for a in "$@"; do case "$a" in config) mode=config;; path) path=yes;; esac; done
if [ "$mode" = config ] && [ "$path" = yes ]; then printf '${dir}/no-profile\\n'; exit 0; fi
if [ "$mode" = config ]; then
  for a in "$@"; do case "$a" in advisor.enabled) printf '{"key":"advisor.enabled","value":false}';; memory.backend) printf '{"key":"memory.backend","value":"off"}';; esac; done
  exit 0
fi
cat >/dev/null
printf '%s\\n' '${stream}'
`
  );
  chmodSync(bin, 0o755);
  return bin;
}

test("check-judge reads the judge's settings and runs its probe under the judge's own home", async () => {
  const omp = recordingOmp();
  const state = join(dir, "state");
  const config = join(dir, "owner-proxy.yaml");
  writeFileSync(config, "model: acme/judge-model\n");
  const child = Bun.spawn({
    cmd: [
      process.execPath,
      ENTRY,
      "check-judge",
      "--omp",
      omp,
      "--state",
      state,
      "--config",
      config,
    ],
    stdout: "pipe",
    stderr: "pipe",
  });
  const [out, code] = await Promise.all([new Response(child.stdout).text(), child.exited]);
  expect(code).toBe(0);
  expect(out).toContain("model: acme/judge-model");
  const cwds = readFileSync(`${omp}.cwd`, "utf8").trim().split("\n");
  // `config path`, read once for the models file, runs where the command was started.
  const judged = cwds.slice(1);
  expect(judged.length).toBeGreaterThanOrEqual(3);
  for (const cwd of judged) expect(cwd).toBe(join(state, "judge-home", "check-judge"));
});
