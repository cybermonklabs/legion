import { delimiter, dirname } from "node:path";

/**
 * The key a test puts in the environment of each Bun process it starts under a HOME of the test's
 * own. Bun keeps its runtime transpiler cache under that HOME (`$HOME/.bun/install/cache/@t@`, or
 * `$XDG_CACHE_HOME/bun/@t@` where that is set), and a HOME the test made starts empty: the child
 * transpiles each module larger than 4 KB cold and writes it into the test's directory (149 files
 * for the dispatch entry), which the test's removal then deletes. That file work is no part of what
 * a test checks, and stalling it on purpose times out a row that starts two such children. "0"
 * turns the cache off (https://bun.com/docs/runtime/environment-variables), so the child writes
 * nothing there and transpiles as much as it did before.
 *
 * Put any inherited `BUN_RUNTIME_TRANSPILER_CACHE_PATH` value before `bunCacheOff` so it cannot
 * override the "0": `env: { ...environment, ...bunCacheOff, HOME: home }`. A subprocess that
 * inherits the child's environment, such as a shell that starts `bun`, inherits the key with it.
 */
export const bunCacheOff = { BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0" } as const;

/**
 * `path`, this process's PATH unless given, behind the running Bun's own directory: the PATH of a
 * child that starts `bun` by name under a HOME of the test's own (docs/testing/bun-tests.md).
 */
export function runningBunFirst(path: string = process.env["PATH"] ?? ""): string {
  return `${dirname(process.execPath)}${delimiter}${path}`;
}

/**
 * The bash line that sets `bun_bin` to `bun`, the running Bun unless given. The skill-scenario rig
 * and the Claude Code backend proof start their Bun as `$bun_bin`, which pinned_bun
 * (scripts/e2e/lib/rig.sh) sets at the script's top; a test that runs such a script's functions
 * without that top puts this line above them. It sets a shell variable, not an environment
 * variable, so a stand-in that records its environment records nothing of it.
 */
export function bunBinLine(bun: string = process.execPath): string {
  return `bun_bin='${bun.replaceAll("'", "'\\''")}'`;
}
