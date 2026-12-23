import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdirSync, symlinkSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { printOmpExecutable } from "./omp-executable-digest";

const THIS_FILE = "packages/pi-legion/test/omp-executable-digest.test.ts";

const fresh = temporaryDirectories("omp-executable-digest");

const ROW = `github:example/oh-my-pi@1.2.3-test.1 1.2.3-test.1 ${"0a".repeat(32)}`;

function standIn(row: string): {
  readonly link: string;
  readonly executable: string;
  readonly rowFile: string;
  readonly sha256: string;
} {
  const root = fresh();
  const bin = path.join(root, "the build");
  mkdirSync(bin);
  const executable = path.join(bin, "omp");
  const bytes = "#!/bin/sh\necho stand-in omp\n";
  writeFileSync(executable, bytes, { mode: 0o755 });
  const link = path.join(root, "omp-link");
  symlinkSync(executable, link);
  const rowFile = path.join(root, "omp_row");
  writeFileSync(rowFile, `\n${row}\n`);
  return { link, executable, rowFile, sha256: createHash("sha256").update(bytes).digest("hex") };
}

function capture(env: Record<string, string | undefined>): {
  readonly answer: string;
  readonly printed: readonly string[];
} {
  const printed: string[] = [];
  const answer = printOmpExecutable(env, THIS_FILE, (line) => printed.push(line));
  return { answer, printed };
}

test("the line names the caller, the digest and the row of the executable the variable names, links followed, path last", () => {
  const { link, executable, rowFile, sha256 } = standIn(ROW);
  const { answer, printed } = capture({ LEGION_TEST_OMP: link, LEGION_TEST_OMP_ROW: rowFile });
  const line = `omp executable: caller=${THIS_FILE} sha256=${sha256} row=${ROW} path=${executable}`;
  expect(printed).toEqual([line]);
  expect(answer).toBe(line);
  expect(answer.slice(answer.indexOf(" path=") + " path=".length)).toBe(executable);
});

test("a run with no row file, or an empty variable for it, prints row=none", () => {
  const { link, executable, sha256 } = standIn(ROW);
  const none = `omp executable: caller=${THIS_FILE} sha256=${sha256} row=none path=${executable}`;
  expect(capture({ LEGION_TEST_OMP: link }).printed).toEqual([none]);
  expect(capture({ LEGION_TEST_OMP: link, LEGION_TEST_OMP_ROW: "" }).printed).toEqual([none]);
});

test("no executable, an unreadable one, or an unreadable or malformed row file prints nothing and throws", () => {
  const { link } = standIn(ROW);
  const refused = (env: Record<string, string | undefined>, words: string): void => {
    const printed: string[] = [];
    expect(() => printOmpExecutable(env, THIS_FILE, (line) => printed.push(line))).toThrow(words);
    expect(printed).toEqual([]);
  };
  refused({}, "LEGION_TEST_OMP is unset");
  refused({ LEGION_TEST_OMP: "" }, "LEGION_TEST_OMP is unset");
  refused({ LEGION_TEST_OMP: path.join(fresh(), "missing") }, "cannot be read");
  refused(
    { LEGION_TEST_OMP: link, LEGION_TEST_OMP_ROW: path.join(fresh(), "missing") },
    "LEGION_TEST_OMP_ROW names"
  );
  const hex = "0a".repeat(32);
  for (const row of [
    "",
    `github:example/oh-my-pi@1.2.3 1.2.4 ${hex}`,
    `github:example/oh-my-pi@1.2.3 1.2.3 ${hex.toUpperCase()}`,
    `github:example/oh-my-pi@1.2.3 1.2.3 ${hex.slice(2)}`,
    `github:example/oh-my-pi@1..2 1..2 ${hex}`,
    `github:example/oh-my-pi@1.2.3 1.2.3 ${hex} extra`,
    `example/oh-my-pi@1.2.3 1.2.3 ${hex}`,
  ]) {
    refused({ LEGION_TEST_OMP: link, LEGION_TEST_OMP_ROW: standIn(row).rowFile }, "not github:");
  }
});

const omp = process.env.LEGION_TEST_OMP;
test.skipIf((omp === undefined || omp === "") && process.env.GITHUB_ACTIONS !== "true")(
  "the line for the executable the omp tool names reaches the run's output",
  () => {
    expect(printOmpExecutable(process.env, THIS_FILE)).toStartWith(
      `omp executable: caller=${THIS_FILE} sha256=`
    );
  }
);
