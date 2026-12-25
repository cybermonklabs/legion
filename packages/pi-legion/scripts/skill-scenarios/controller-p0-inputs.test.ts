import { expect, test } from "bun:test";
import { existsSync, readFileSync, realpathSync } from "node:fs";
import path from "node:path";
import { type Input, labelInputs } from "./controller-p0-inputs";

const here = import.meta.dir;
const root = path.resolve(here, "../../../..");
const plugin = path.resolve(here, "../..");
const label = process.env.CONTROLLER_P0_CASE;
if (label !== "T36" && label !== "T37")
  throw new Error(
    `CONTROLLER_P0_CASE is ${label ?? "unset"}: name the case whose data this checks, T36 or T37`
  );

const TSCONFIG = "Bun, the nearest tsconfig.json of each module it loads";

// Files a case reads by a computed path, which no literal in its scripts or modules names.
const DECLARED: Readonly<Record<string, string>> = {
  "package.json": "Bun, the root manifest",
  ".gitignore":
    "git status in the rig's tree key, which would otherwise hash the installed node_modules",
  "bazel/bun/case-caps.ts": "the runner's Bun preload",
  "bazel/bun/case-hook.ts": "the runner's Bun preload",
  "packages/pi-legion/.env.test": "Bun in packages/pi-legion",
  "packages/pi-legion/bunfig.toml": "Bun in packages/pi-legion",
  "packages/cipher-client/tsconfig.json": TSCONFIG,
  "packages/contracts/tsconfig.json": TSCONFIG,
  "packages/dispatch/e2e/tsconfig.json": TSCONFIG,
  "packages/dispatch/tsconfig.json": TSCONFIG,
  "packages/envoy-client/tsconfig.json": TSCONFIG,
  "packages/pi-legion/tsconfig.json": TSCONFIG,
  "packages/pi-shared/tsconfig.json": TSCONFIG,
  "packages/test-fixtures/tsconfig.json": TSCONFIG,
  "scripts/e2e/lib/tsconfig.json": TSCONFIG,
  "packages/pi-legion/scripts/skill-scenarios/worlds/controller-p0":
    "the rig, the scenario's world by the scenario's name",
  "packages/daemon/internal/prompts/roles/controller.md":
    "the controller's role prompt, by its role",
  "scripts/e2e/lib/subreaper.py": "subreaper.sh, the script beside it by its own name",
  "packages/dispatch/e2e/fake-listener-account-token":
    "the rig's Dispatch, as its listener account token",
  "packages/envoy-client/bin/dispatch.ts": "the Dispatch CLI the case's writes run",
};

const T36_DECLARED: Readonly<Record<string, string>> = {
  skills: "rig.sh profile, the digest of the whole skills tree",
  "packages/contracts/fixtures/daemon-api/contracts":
    "daemon-standin.ts, the daemon's contract entries",
  "packages/contracts/fixtures/daemon-api/released-contracts.json":
    "daemon-standin.ts, the released contracts",
  "packages/daemon/internal/api/rig_plan_test.go":
    "label-texts.sh, the label's test by its package and file",
  "packages/daemon/internal/daemon/rig_daemon_live_test.go":
    "label-texts.sh, the label's test by its package and file",
  "packages/daemon/internal/daemon/rig_daemon_test.go":
    "label-texts.sh, the label's test by its package and file",
  "packages/daemon/internal/daemon/rig_launch_test.go":
    "label-texts.sh, the label's test by its package and file",
  "packages/daemon/internal/workflow/rig_world_test.go":
    "label-texts.sh, the label's test by its package and file",
};

// Named paths the rig writes and never reads: it builds the Dispatch binary there when no prebuilt
// one is given.
const WRITTEN = new Set(["packages/envoy/dispatch-e2e"]);

const bunfig = Bun.TOML.parse(readFileSync(path.join(plugin, "bunfig.toml"), "utf8")) as {
  test?: { preload?: string[] };
};
const roots = [
  path.join(here, "controller-p0-run.test.ts"),
  ...(bunfig.test?.preload ?? []).map((entry) => realpathSync(Bun.resolveSync(entry, plugin))),
].map((file) => path.relative(root, file));
const declared = label === "T36" ? { ...DECLARED, ...T36_DECLARED } : DECLARED;
const unwritten = (inputs: readonly Input[]) => inputs.filter((input) => !WRITTEN.has(input.path));
const inputs = labelInputs(root, roots, declared);
const missing = unwritten(inputs.missing);

test(`controller-p0 ${label}: every file the case reaches is in its data`, () => {
  expect(missing.map((input) => `${input.path} (${input.how} by ${input.by})`)).toEqual([]);
});

if (missing.length > 0) {
  test.each(missing.map((input) => [input.path, input.how, input.by]))(
    "%s is in the case's data (%s by %s)",
    (file) => {
      throw new Error(
        `${file} is not in the case's data: add it to the case's data in packages/pi-legion/BUILD.bazel`
      );
    }
  );
}

const PLANTED: readonly (readonly [Input["how"], string])[] = [
  ["import", "packages/cipher-client/src/dpop.ts"],
  ["named", "packages/envoy/scripts/lib/pg-url.sh"],
  [
    "declared",
    label === "T36"
      ? "packages/daemon/internal/daemon/rig_daemon_live_test.go"
      : "packages/envoy-client/bin/dispatch.ts",
  ],
];

test.each(PLANTED)(
  "a planted removal of a file the case reaches by %s, %s, fails by its name",
  (how, planted) => {
    expect(inputs.found.find((input) => input.path === planted)?.how).toBe(how);
    const removed = labelInputs(
      root,
      roots,
      declared,
      (relative) => relative !== planted && existsSync(path.join(root, relative))
    );
    expect(unwritten(removed.missing).map((input) => input.path).sort()).toEqual(
      [...missing.map((input) => input.path), planted].sort()
    );
  }
);
