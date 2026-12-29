import { expect, test } from "bun:test";
import { chmodSync, mkdirSync, writeFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { asRoot, runIn, search } from "./visible-world-fixtures";

const works = {
  unread: temporaryDirectory("visible-world-unread", { real: true }),
};

if (asRoot)
  console.warn(
    "Skipped the unreadable-file row of visible-world-unread.test.ts: root reads a file whose mode is 000."
  );

test.skipIf(asRoot)(
  "a file the walk cannot read, a directory it cannot list, a log it cannot read and the Dispatch database are UNKNOWN",
  () => {
    const run = runIn(works.unread, { "cwd/locked.txt": "x\n" });
    const locked = path.join(run, "cwd", "locked.txt");
    chmodSync(locked, 0o000);
    const sealed = path.join(run, "cwd", "sealed");
    mkdirSync(sealed);
    chmodSync(sealed, 0o000);
    const broken = path.join(run, "cwd", "broken");
    mkdirSync(path.join(broken, "objects"), { recursive: true });
    mkdirSync(path.join(broken, "refs", "heads"), { recursive: true });
    writeFileSync(path.join(broken, "HEAD"), `${"1234567890".repeat(4)}\n`);
    const { code, out } = search(run);
    expect(out).toContain(`UNKNOWN tree: cannot read ${locked}`);
    expect(out).toContain(`UNKNOWN tree: cannot list ${sealed}`);
    expect(out).toContain(`UNKNOWN git: cannot read the log or the refs of ${broken}`);
    expect(out).toContain(
      "UNKNOWN dispatch: the run's Dispatch database is read only with --live: run --live while its agent runs"
    );
    expect(code).toBe(3);
  }
);
