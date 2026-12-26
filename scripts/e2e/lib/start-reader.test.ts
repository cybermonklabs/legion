import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { controlPlantMark, fetchShfmtIn } from "./source-scan";
import { startsWithSecretArguments, unreadableStarts } from "./start-reader";

const trees = temporaryDirectories("start-reader-control");
const parser = temporaryDirectory("start-reader-parser");
beforeAll(() => fetchShfmtIn(parser));
afterAll(() => fetchShfmtIn(undefined));

function plant(lines: readonly string[]): string {
  const tree = trees();
  mkdirSync(join(tree, "scripts/e2e/lib"), { recursive: true });
  writeFileSync(
    join(tree, "scripts/e2e/entry.sh"),
    `#!/usr/bin/env bash\n${lines.join("\n")}\n${controlPlantMark}\n`,
    { mode: 0o755 }
  );
  return tree;
}

const leakingFunction = 'leak() { start_process service env -i DISPATCH_TOKEN="$token" true; }';

describe("a computed caller cannot hide a secret-bearing function", () => {
  for (const command of [
    'read -r fn; "$fn"',
    'mapfile -t fn; "${fn[0]}"',
    'printf -v fn %s le ak; "$fn"',
    'for fn in leak; do "$fn"; done',
    ': "${fn:=leak}"; "$fn"',
    'declare -n ref=fn; read -r ref; "$fn"',
    'eval "$fn"',
    'trap "$fn" EXIT',
    'mapfile -C "$fn" lines',
    'readarray -C "$fn" lines',
    'bash -c "$fn"',
    '"${x}al" "$fn"',
    'command "$evaluator" "$fn"',
    'builtin "$evaluator" "$fn"',
    'command "${x}al" "$fn"',
  ]) {
    test(command, () => {
      const tree = plant([leakingFunction, command]);
      expect(startsWithSecretArguments(tree)).toContain("scripts/e2e/entry.sh:2: DISPATCH_TOKEN");
    });
  }

  test("an unused function remains unused when every command is literal", () => {
    const tree = plant([leakingFunction, "true"]);
    expect(startsWithSecretArguments(tree)).toEqual([]);
  });
});

describe("one argument-resolution rule governs each forwarder", () => {
  test("a single definition with all literal calls read resolves its arguments", () => {
    const tree = plant(['run() { "$@"; }', "run true"]);
    expect(unreadableStarts(tree)).toEqual([]);
  });

  test("a word naming the function keeps the forwarding command refused", () => {
    const tree = plant(['run() { "$@"; }', "run true", 'fn=run; "$fn" true']);
    expect(unreadableStarts(tree).some((line) => line.startsWith("scripts/e2e/entry.sh:2:"))).toBe(
      true
    );
  });

  test("a second definition keeps each forwarding command refused", () => {
    const tree = plant(['run() { "$@"; }', 'run() { "$@"; }', "run true"]);
    const refused = unreadableStarts(tree);
    expect(refused.some((line) => line.startsWith("scripts/e2e/entry.sh:2:"))).toBe(true);
    expect(refused.some((line) => line.startsWith("scripts/e2e/entry.sh:3:"))).toBe(true);
  });

  test("a literal call in an unread caller cannot resolve an indirect argument", () => {
    const tree = plant(['lookup() { env "${!1}"; }', "lookup safe", "dormant() { lookup other; }"]);
    expect(unreadableStarts(tree).some((line) => line.startsWith("scripts/e2e/entry.sh:2:"))).toBe(
      true
    );
  });

  test("the reader propagates a forwarded caller's secret through the forwarder's own command", () => {
    const tree = plant([
      'run() { "$@"; }',
      'caller() { run env DISPATCH_TOKEN="$token" true; }',
      "run caller",
    ]);
    expect(startsWithSecretArguments(tree)).toEqual([
      "scripts/e2e/entry.sh:2: DISPATCH_TOKEN (through $@)",
      "scripts/e2e/entry.sh:3: DISPATCH_TOKEN",
    ]);
  });
});

describe("source closures belong to each script", () => {
  test("a source inside a computed function contributes its secret-bearing library", () => {
    const tree = plant([
      'root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)',
      'load() { . "$root/private/secret-start.sh"; }',
      'read -r fn; "$fn"',
    ]);
    const path = join(tree, "private/secret-start.sh");
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, 'start_process service env DISPATCH_TOKEN="$token" true\n');
    expect(startsWithSecretArguments(tree)).toContain("private/secret-start.sh:1: DISPATCH_TOKEN");
  });

  for (const command of [
    `bash -c '. "$1"' bash "$root/private/secret-start.sh"`,
    `mapfile -C 'load "$root/private/secret-start.sh"' lines`,
    `readarray -C 'load "$root/private/secret-start.sh"' lines`,
  ]) {
    test(`an evaluator contributes its secret-bearing source: ${command}`, () => {
      const tree = plant([
        'root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)',
        'load() { . "$1"; }',
        command,
      ]);
      const path = join(tree, "private/secret-start.sh");
      mkdirSync(dirname(path), { recursive: true });
      writeFileSync(path, 'start_process service env DISPATCH_TOKEN="$token" true\n');
      expect(startsWithSecretArguments(tree)).toContain(
        "private/secret-start.sh:1: DISPATCH_TOKEN"
      );
    });
  }
});
