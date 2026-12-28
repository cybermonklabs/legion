import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const ROOT = join(import.meta.dir, "..", "..", "..");
const PLANTED = "packages/test-fixtures/sleep-rule/planted";
const CLEAN = "no-sleep";

// One file for each form, so a file that check-package.ts keeps from Biome shows as a form nobody reported.
const FORMS: Readonly<Record<string, string>> = {
  "bun-member": "await Bun.sleep(1);",
  "bun-member-sync": "Bun.sleepSync(1);",
  "bun-computed-member": 'await Bun["sleep"](1);',
  "bun-of-global": "await globalThis.Bun.sleep(1);",
  "bun-of-require": 'await require("bun").sleep(1);',
  "bun-sleep-renamed": "const nap = Bun.sleep;\nawait nap(1);",
  "bun-sleep-assigned": "let nap;\nnap = Bun.sleep;\nawait nap(1);",
  "bun-sleep-destructured": "const { sleep } = Bun;\nawait sleep(1);",
  "bun-sleep-destructured-renamed": "const { sleep: nap } = Bun;\nawait nap(1);",
  "bun-renamed": "const runtime = Bun;\nawait runtime.sleep(1);",
  "bun-destructured-renamed": "const { Bun: runtime } = globalThis;\nawait runtime.sleep(1);",
  "bun-import": 'import { sleep } from "bun";\nawait sleep(1);',
  "bun-import-renamed": 'import { sleep as nap } from "bun";\nawait nap(1);',
  "bun-import-default": 'import runtime from "bun";\nawait runtime.sleep(1);',
  "bun-import-namespace": 'import * as runtime from "bun";\nawait runtime.sleep(1);',
  "bun-import-equals": 'import runtime = require("bun");\nawait runtime.sleep(1);',
  "timers-import": 'import { setTimeout } from "node:timers/promises";\nawait setTimeout(1);',
  "timers-import-renamed":
    'import { setTimeout as nap } from "node:timers/promises";\nawait nap(1);',
  "timers-import-without-node":
    'import { setTimeout as nap } from "timers/promises";\nawait nap(1);',
  "timers-import-default":
    'import timers from "node:timers/promises";\nawait timers.setTimeout(1);',
  "timers-import-namespace":
    'import * as timers from "node:timers/promises";\nawait timers.setTimeout(1);',
  "timers-import-equals":
    'import timers = require("node:timers/promises");\nawait timers.setTimeout(1);',
  "timers-import-promises":
    'import { promises } from "node:timers";\nawait promises.setTimeout(1);',
  "timers-import-promises-renamed":
    'import { promises as timers } from "node:timers";\nawait timers.setTimeout(1);',
  "timers-destructured-renamed":
    'const { setTimeout: nap } = await import("node:timers/promises");\nawait nap(1);',
  "timers-of-require": 'await require("node:timers").promises.setTimeout(1);',
  "fake-clock-import":
    'import { realTime } from "@legion/test-fixtures/fake-clock";\nawait realTime(1);',
  "fake-clock-import-renamed":
    'import { realTime as nap } from "@legion/test-fixtures/fake-clock";\nawait nap(1);',
  "fake-clock-import-namespace":
    'import * as clock from "@legion/test-fixtures/fake-clock";\nawait clock.realTime(1);',
  "fake-clock-import-beside": 'import { realTime as nap } from "./fake-clock";\nawait nap(1);',
  "promise-of-timer": "await new Promise((resolve) => setTimeout(resolve, 1));",
  "promise-of-timer-callback":
    "await new Promise<void>((resolve) => {\n  globalThis.setTimeout(() => resolve(), 1);\n});",
  "resolver-to-timer":
    "const { promise, resolve } = Promise.withResolvers<void>();\nsetTimeout(resolve, 1);\nawait promise;",
  "resolver-renamed-to-timer":
    "const { promise, resolve: open } = Promise.withResolvers<void>();\nsetTimeout(() => open(), 1);\nawait promise;",
  "resolver-of-holder-to-timer":
    "const gate = Promise.withResolvers<void>();\nsetTimeout(gate.resolve, 1);\nawait gate.promise;",
  "page-timeout": "await page.waitForTimeout(1);",
  "page-timeout-optional": "await page?.waitForTimeout(1);",
  "page-timeout-computed": 'await page["waitForTimeout"](1);',
  "page-timeout-destructured": "const { waitForTimeout } = page;\nawait waitForTimeout(1);",
};

function planted(name: string): string {
  return `${PLANTED}/${name}.test.ts`;
}

const lists = mkdtempSync(join(tmpdir(), "sleep-forms-"));
const names = [...Object.keys(FORMS), CLEAN];
let output: string;
try {
  mkdirSync(join(ROOT, PLANTED));
  for (const name of names) {
    writeFileSync(join(ROOT, planted(name)), `${FORMS[name] ?? "expect(1).toBe(1);"}\n`);
  }
  writeFileSync(join(lists, "files"), names.map((name) => `${planted(name)}\n`).join(""));
  writeFileSync(join(lists, "listed"), "");
  const done = Bun.spawnSync(
    [process.execPath, "packages/test-fixtures/sleep-rule/check-package.ts"],
    {
      cwd: ROOT,
      env: {
        ...process.env,
        SLEEP_RULE_FILES: "files",
        SLEEP_RULE_LISTED: "listed",
        TEST_SRCDIR: lists,
      },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  output = `${done.stdout}${done.stderr}`;
} finally {
  rmSync(join(ROOT, PLANTED), { recursive: true, force: true });
  rmSync(lists, { recursive: true, force: true });
}

const reported = (name: string): boolean => output.includes(`${planted(name)}:`);
const missed = Object.keys(FORMS).filter((name) => !reported(name));
if (missed.length > 0 || reported(CLEAN)) {
  console.log(output);
  if (missed.length > 0) console.log(`check-forms: not reported: ${missed.join(", ")}`);
  if (reported(CLEAN)) console.log(`check-forms: ${CLEAN} holds no sleep and was reported`);
  process.exitCode = 1;
} else {
  console.log(`check-forms: each of the ${Object.keys(FORMS).length} planted forms was reported`);
}
