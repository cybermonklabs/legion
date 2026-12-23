// The policy of the sleep rule's Bun list, bun-sleep-allowlist.json, as the Bazel test
// //packages/test-fixtures/sleep-rule:policy runs it. It reads the list and the list at the change
// base, and no test file. Each of these is a problem, named by its file:
// - an entry is out of order, names no test file of a suffix the rule reads or one it leaves out,
//   lies outside the fixed boundary below, has the wrong category, or has no reason of eight
//   words, or a pending entry's reason does not name its pull request;
// - a key of the list that the list at the change base does not hold.
// The sleep_rule test of each package (check-package.ts, sleep_rule.bzl) checks the rest: the
// sleeps the plugin reports, its canary, the files Biome reads, the keys of the package that name
// none of its test files, the listed files it reports no sleep in, and the suppressions.
//
// The list is compared with the list at the change base, which the repository @sleep_rule_base
// (bazel/change_base.bzl, keyed on LEGION_BASE_SHA) holds, and whose state file CHANGE_BASE_STATE
// names as a runfiles path. Under the state none (CI_COMPARISON_KIND=none), and under unset (no
// LEGION_BASE_SHA) where LEGION_BASE_REQUIRED is not 1, only the fixed boundary below holds.
//
// Prints each problem as "check-biome-sleeps: <where>: <what>", then one line with the count of
// problems, or that the policy is clean, and what the list was compared with: under the state
// base, the path of the list it read at the change base and the sha256 of that file's bytes, the
// sha256 of `git show <base>:<path>`. Exits 0 when the policy holds, 1 when it breaks a rule,
// naming each, and 2 when it cannot read the policy, naming why.
import { createHash } from "node:crypto";
import { existsSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import {
  isObject,
  type Json,
  LEFT_OUT,
  LIST,
  message,
  readList,
  runfile,
  SUFFIXES,
  Unreadable,
} from "./list";

const ROOT = join(import.meta.dir, "..", "..", "..");
// Where a change base older than LIST keeps the list. The change-base repository reads both paths,
// and the list at the base is the one at LIST, or, where the base holds none there, at OLD_LIST.
const OLD_LIST = ".github/biome/bun-sleep-allowlist.json";
const CATEGORIES = ["outside-process-or-server", "timing-as-subject"];
// The category of a PENDING entry, and of no other.
const PENDING_CATEGORY = "converted-by-pull-request";
const LEAST_REASON_WORDS = 8;
// The fixed boundary of the list: the keys of SEED, ADDED and PENDING. It is fixed here: no run
// reads it from the list, from a scan or from a commit, and no flag turns it off. Every run refuses
// a key outside it, so a test file that is not here, a new or a renamed one too, converts its
// sleeps rather than joining the list. A file that leaves the list stays here: the list at the
// base keeps it from coming back.
//
// SEED: the 26 test files of the initial seed (INFRA-7799 R12).
const SEED: ReadonlySet<string> = new Set([
  "packages/claude-envoy/tests/answers-hook.test.ts",
  "packages/claude-envoy/tests/channel-fatal-exit.test.ts",
  "packages/claude-envoy/tests/codex-real.test.ts",
  "packages/claude-envoy/tests/codex-reopen.test.ts",
  "packages/claude-envoy/tests/codex-session.test.ts",
  "packages/claude-envoy/tests/codex-shared-real.test.ts",
  "packages/claude-envoy/tests/envoy-channel-reopen.test.ts",
  "packages/claude-envoy/tests/envoy-channel-start-reopen.test.ts",
  "packages/claude-envoy/tests/open-asks-hook.test.ts",
  "packages/claude-envoy/tests/process-exit.test.ts",
  "packages/envoy-client/src/__tests__/ci-results.live.test.ts",
  "packages/envoy-client/src/__tests__/dispatch-proxy-process.test.ts",
  "packages/envoy-client/src/__tests__/dispatch-proxy.test.ts",
  "packages/envoy-client/src/__tests__/dispatch-token-files.test.ts",
  "packages/envoy-client/src/__tests__/envoy-config.test.ts",
  "packages/envoy-client/src/__tests__/nats-credential.test.ts",
  "packages/envoy-client/src/__tests__/nats-redial.test.ts",
  "packages/envoy-client/src/__tests__/session-reply-grant.test.ts",
  "packages/pi-envoy/extensions/envoy.test.ts",
  "packages/pi-legion/extensions/legion-phase-stall-omp.test.ts",
  "packages/pi-legion/scripts/skill-scenarios/rig.test.ts",
  "packages/test-fixtures/src/fake-clock.test.ts",
  "packages/test-fixtures/src/process-end.test.ts",
  "scripts/e2e/lib/dispatch-thread-pages.test.ts",
  "scripts/e2e/lib/install-model-gateway.test.ts",
  "scripts/sessions/__tests__/message-wait.test.ts",
]);
// ADDED: each test file R12 adds to the boundary after the seed, with the one category its entry
// takes.
const ADDED: ReadonlyMap<string, string> = new Map([
  // Its row tests that the spawned server still answers 11 s after the request, past Bun's
  // default idle timeout of 10 s: the span is the subject, and no fake clock reaches that process.
  ["packages/pi-legion/scripts/skill-scenarios/model-standin.test.ts", "timing-as-subject"],
]);
// PENDING: each test file whose sleeps an open pull request converts, by that pull request's
// number. Its entry takes PENDING_CATEGORY and a reason that names the pull request. The pull
// request removes its own entries, here and in the list, in the change that converts them.
const PENDING: ReadonlyMap<string, string> = new Map([
  ["packages/claude-envoy/tests/codex-delivery.test.ts", "#8671"],
  ["packages/claude-envoy/tests/mod-link.test.ts", "#8671"],
  ["packages/claude-envoy/tests/mod.test.ts", "#8671"],
]);
const BOUNDARY = `the fixed boundary (${SEED.size} seed paths, ${ADDED.size} added, ${PENDING.size} pending)`;

const problems: string[] = [];

function problem(where: string, what: string): void {
  problems.push(`${where}: ${what}`);
}

/** Each entry's problems, a key outside the fixed boundary among them. Whether a key names a
 *  tracked test file, the sleep_rule test of its package checks. */
function checkEntries(entries: Json): void {
  const keys = Object.keys(entries);
  keys.forEach((key, i) => {
    const before = keys[i - 1];
    if (before !== undefined && !(before < key)) {
      problem(LIST, `${key}: listed after ${before}, so the keys are not sorted`);
    }
    if (!SUFFIXES.some((suffix) => key.endsWith(suffix))) {
      problem(LIST, `${key}: no test file of a suffix the rule reads (${SUFFIXES.join(", ")})`);
    } else if (LEFT_OUT.some((dir) => key.startsWith(`${dir}/`))) {
      problem(LIST, `${key}: under ${LEFT_OUT.join(" or ")}, which this rule leaves out`);
    }
    const pending = PENDING.get(key);
    if (!SEED.has(key) && !ADDED.has(key) && pending === undefined) {
      problem(LIST, `${key}: outside ${BOUNDARY}, so the list cannot hold it; convert its sleeps`);
    }
    const entry = entries[key];
    if (!isObject(entry)) {
      problem(LIST, `${key}: its entry is not an object`);
      return;
    }
    const given = entry["category"];
    const category = given === undefined ? "none" : JSON.stringify(given);
    const fixed = ADDED.get(key);
    if (pending !== undefined) {
      if (given !== PENDING_CATEGORY) {
        problem(
          LIST,
          `${key}: category ${category}, where ${pending} converts it: it takes ${PENDING_CATEGORY}`
        );
      }
    } else if (fixed !== undefined) {
      if (given !== fixed) {
        problem(LIST, `${key}: category ${category}, where R12 adds it as ${fixed}`);
      }
    } else if (typeof given !== "string" || !CATEGORIES.includes(given)) {
      problem(LIST, `${key}: category ${category} is neither ${CATEGORIES.join(" nor ")}`);
    }
    const reason = entry["reason"];
    if (typeof reason !== "string" || reason.trim() === "") {
      problem(LIST, `${key}: no reason`);
      return;
    }
    const words = reason.trim().split(/\s+/).length;
    if (words < LEAST_REASON_WORDS) {
      problem(
        LIST,
        `${key}: a reason of ${words} words, under the ${LEAST_REASON_WORDS} a reason takes`
      );
    }
    if (pending !== undefined && !new RegExp(`${pending}(?!\\d)`).test(reason)) {
      problem(
        LIST,
        `${key}: its reason does not name ${pending}, the pull request that converts it`
      );
    }
  });
}

type Base = { readonly state: string; readonly dir: string };

/** The change base the list is compared with: the state of @sleep_rule_base
 *  (bazel/change_base.bzl), base, none or unset, and the repository's directory, whose files/
 *  holds the base's bytes at each path it reads that the base holds. */
function changeBase(): Base {
  const path = runfile("CHANGE_BASE_STATE");
  if (!existsSync(path)) {
    throw new Unreadable(`the change-base repository's state file ${path} is missing`);
  }
  const dir = dirname(path);
  const read = readFileSync(join(dir, "paths"), "utf8").trim().split("\n").join(" ");
  if (read !== `${LIST} ${OLD_LIST}`) {
    throw new Unreadable(
      `the change-base repository reads ${read} at the base, and this check reads ${LIST} and then ${OLD_LIST}: name those paths in MODULE.bazel's sleep_rule_base`
    );
  }
  return { state: readFileSync(path, "utf8").trim(), dir };
}

/** Each key of the list that the list at the change base lacks; returns what the list was compared
 *  with, by the change base's state, and under base the path and sha256 of the base's list it read.
 *  checkEntries holds every key to the fixed boundary on every run, so under none, and under unset
 *  where LEGION_BASE_REQUIRED is not 1, the boundary is the only limit, and the run proves no
 *  shrink-only result. A base that holds the list neither at LIST nor at OLD_LIST cannot be read:
 *  it has no list to shrink from. */
function checkBase(entries: Json): string {
  const base = changeBase();
  switch (base.state) {
    case "none":
      return `bound by ${BOUNDARY} alone, with no base (the change base's state is none: CI_COMPARISON_KIND=none), so this run proves no shrink-only result`;
    case "unset":
      if (process.env["LEGION_BASE_REQUIRED"] === "1") {
        throw new Unreadable(
          "no change base: LEGION_BASE_SHA is unset in Bazel's environment, which @sleep_rule_base reads, and LEGION_BASE_REQUIRED=1 requires a base; pass --repo_env=LEGION_BASE_SHA=<commit>, or --repo_env=CI_COMPARISON_KIND=none for a run with no base"
        );
      }
      return `bound by ${BOUNDARY} alone, with no base (the change base's state is unset: no LEGION_BASE_SHA), so this run proves no shrink-only result`;
    case "base": {
      const path = [LIST, OLD_LIST].find((each) => existsSync(join(base.dir, "files", each)));
      if (path === undefined) {
        throw new Unreadable(
          `the change base (LEGION_BASE_SHA) holds neither ${LIST} nor ${OLD_LIST}, so the list has no base to shrink from`
        );
      }
      const at = `the change base's ${path}`;
      const bytes = readFileSync(join(base.dir, "files", path));
      const sha256 = createHash("sha256").update(bytes).digest("hex");
      const before = readList(bytes.toString("utf8"), at);
      for (const key of Object.keys(entries)) {
        if (!Object.hasOwn(before, key)) {
          problem(LIST, `${key}: not on the list at ${at}; the list only gets shorter`);
        }
      }
      return `compared with ${BOUNDARY} and with the list at the change base (state base), read from ${path}, whose sha256 is ${sha256}`;
    }
    default:
      throw new Unreadable(
        `the change-base repository's state file holds "${base.state}", not base, none or unset`
      );
  }
}

function printProblems(): void {
  for (const found of problems) {
    console.log(`check-biome-sleeps: ${found}`);
  }
}

function main(): number {
  let listText: string;
  try {
    listText = readFileSync(join(ROOT, LIST), "utf8");
  } catch {
    throw new Unreadable(`${LIST} is missing`);
  }
  const entries = readList(listText, LIST);
  checkEntries(entries);
  const compared = checkBase(entries);
  printProblems();
  if (problems.length > 0) {
    console.log(
      `check-biome-sleeps: the sleep policy found ${problems.length} problem(s); ${compared}`
    );
    return 1;
  }
  console.log(
    `check-biome-sleeps: sleep policy clean: ${Object.keys(entries).length} listed; ${compared}`
  );
  return 0;
}

try {
  process.exitCode = main();
} catch (error) {
  printProblems();
  const what =
    error instanceof Unreadable
      ? message(error)
      : `${error instanceof Error ? error.stack : error}`;
  console.error(`check-biome-sleeps: the sleep policy cannot be read: ${what}`);
  process.exitCode = 2;
}
