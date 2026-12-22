#!/usr/bin/env bun
import { evidenceFiles, read } from "./staging-check-files";
import { observe } from "./staging-check-observe";
import { State } from "./staging-check-state";

if (import.meta.main) {
  try {
    const args = Bun.argv.slice(2);
    const [first, one, second, two] = args;
    const dir = first === "--run-dir" ? one : second === "--run-dir" ? two : undefined;
    const kind = first === "--case" ? one : second === "--case" ? two : undefined;
    if (args.length !== 4 || !dir || !kind || dir.startsWith("--") || kind.startsWith("--")) {
      throw new Error(
        "usage: staging-check-read.ts --run-dir DIR --case outside|regression|ordinary|merge"
      );
    }
    const source = await evidenceFiles(dir);
    const state = await read(source, "staging-check.json", State);
    if (state.kind !== kind) throw new Error("case does not match staging-check.json");
    await observe(source, state);
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exitCode = 1;
  }
}
