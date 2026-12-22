import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { COMMAND_GUARD_MS } from "./command-guard";

// The rows that take the command's guard in a bare `bun test` read it from test/command-guard.ts; a
// script whose --timeout changed alone would leave those rows a guard below their command's.
test("test/command-guard.ts holds the guard each test command passes", () => {
  const { scripts } = JSON.parse(
    readFileSync(join(import.meta.dir, "..", "package.json"), "utf8")
  ) as {
    scripts: Record<string, string>;
  };
  const commands = Object.entries(scripts).filter(([, script]) => script.startsWith("bun test "));
  expect(commands.map(([name]) => name)).toEqual([
    "test:main",
    "test:answers-omp",
    "test:delivery-omp",
    "test:lifecycle-model",
  ]);
  for (const [name, script] of commands) {
    // Bun takes the last --timeout a command line gives.
    const timeouts = [...script.matchAll(/--timeout(?:=|\s+)(\d+)/g)].map((match) =>
      Number(match[1])
    );
    expect(timeouts.at(-1), name).toBe(COMMAND_GUARD_MS);
  }
});
