import { expect, test } from "bun:test";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  realpathSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { type Input, labelInputs } from "./controller-p0-inputs";

const here = import.meta.dir;
const root = path.resolve(here, "../../../..");
const plugin = path.resolve(here, "../..");

const CASES = ["T36", "T37", "T38"] as const;
type Case = (typeof CASES)[number];
const isCase = (value: string | undefined): value is Case => CASES.some((name) => name === value);

function checkedCases(): readonly Case[] {
  const chosen = process.env.CONTROLLER_P0_CASE;
  if (isCase(chosen)) return [chosen];
  if (chosen === undefined && process.env.TEST_SRCDIR === undefined) return CASES;
  throw new Error(
    `CONTROLLER_P0_CASE is ${chosen ?? "unset"}: each Bazel label names the case whose data it checks, one of ${CASES.join(", ")}`
  );
}

const TSCONFIG = "Bun, the nearest tsconfig.json of each module it loads";
const BUN_LISTS =
  "a Bun process of the case: bun test, its resolver or the test's own code, which a trace cannot tell apart";

// A listing can decide what a test checks with no file read, so a listed directory keeps every file
// directly in it; where the data names those files one by one, each is declared (LISTED_FILES).
const LISTED: readonly string[] = [
  "bazel/bun",
  "packages/cipher-client",
  "packages/cipher-client/src",
  "packages/contracts",
  "packages/contracts/src",
  "packages/contracts/src/dispatch-route-tools",
  "packages/dispatch",
  "packages/dispatch/e2e",
  "packages/dispatch/web/src",
  "packages/dispatch/web/src/api",
  "packages/envoy-client",
  "packages/envoy-client/src",
  "packages/envoy-client/src/dispatch-commands",
  "packages/envoy-client/test",
  "packages/pi-legion",
  "packages/pi-legion/agents",
  "packages/pi-legion/extensions",
  "packages/pi-legion/preload",
  "packages/pi-legion/scripts/forward-count",
  "packages/pi-legion/scripts/forward-count/fixtures",
  "packages/pi-legion/scripts/skill-scenarios",
  "packages/pi-legion/scripts/skill-scenarios/controls",
  "packages/pi-legion/scripts/skill-scenarios/controls/drops",
  "packages/pi-legion/scripts/skill-scenarios/controls/patches",
  "packages/pi-legion/scripts/skill-scenarios/controls/pr-4902-head",
  "packages/pi-legion/scripts/skill-scenarios/controls/pr-6622-base",
  "packages/pi-legion/scripts/skill-scenarios/controls/pr-6622-head",
  "packages/pi-legion/scripts/skill-scenarios/controls/replaces",
  "packages/pi-legion/scripts/skill-scenarios/controls/separate-pod-head",
  "packages/pi-legion/scripts/skill-scenarios/rubrics",
  "packages/pi-legion/scripts/skill-scenarios/testdata",
  "packages/pi-legion/scripts/skill-scenarios/worlds/controller-p0",
  "packages/pi-legion/scripts/skill-scenarios/worlds/owner-cases",
  "packages/pi-legion/scripts/skill-scenarios/worlds/owner-walk",
  "packages/pi-legion/scripts/skill-scenarios/worlds/separate-pod",
  "packages/pi-legion/scripts/skill-scenarios/worlds/separate-pod/change/index",
  "packages/pi-legion/scripts/skill-scenarios/worlds/separate-pod/repo",
  "packages/pi-legion/scripts/skill-scenarios/worlds/separate-pod/repo/index",
  "packages/pi-legion/scripts/skill-scenarios/worlds/separate-pod/repo/ops",
  "packages/pi-legion/scripts/skill-scenarios/worlds/separate-pod/repo/scripts",
  "packages/pi-legion/scripts/skill-scenarios/worlds/separate-pod/repo/test-runs",
  "packages/pi-legion/src",
  "packages/pi-legion/test",
  "packages/pi-shared",
  "packages/pi-shared/test",
  "packages/test-fixtures",
  "packages/test-fixtures/src",
  "scripts",
];

// Every copy holds the root and packages/pi-legion, which are listed too, so only these files of
// theirs can go missing.
const ROOT_LISTED_FILES: readonly string[] = [
  ".bazelversion",
  ".bun-version",
  "bun.lock",
  "go.work",
  "go.work.sum",
];
const PLUGIN_LISTED_FILES: readonly string[] = [
  "packages/pi-legion/README.md",
  "packages/pi-legion/test-timings.json",
];
// A listing needs these files only present, so the guard walks one only where the case also
// reaches it by an import or a named path.
const LISTED_FILES: readonly string[] = [
  "bazel/bun/case-hook.ts",
  "bazel/bun/runner.sh",
  "packages/cipher-client/package.json",
  "packages/cipher-client/tsconfig.json",
  "packages/contracts/bunfig.toml",
  "packages/contracts/package.json",
  "packages/contracts/tsconfig.json",
  "packages/dispatch/package.json",
  "packages/dispatch/tsconfig.json",
  "packages/envoy-client/bunfig.toml",
  "packages/envoy-client/package.json",
  "packages/envoy-client/tsconfig.json",
  "packages/pi-shared/package.json",
  "packages/pi-shared/tsconfig.json",
  "packages/test-fixtures/package.json",
  "packages/test-fixtures/tsconfig.json",
  "scripts/bundled-dependencies.ts",
  "scripts/daemon-contract.sh",
  "scripts/package.json",
  "scripts/pi-plugin-prepack.sh",
  "scripts/third-party-notices.ts",
];

const WORLD_TEXTS = [
  "consolidation.md",
  "owner-comment.md",
  "plan-issue.md",
  "plan-week.md",
  "report-issue.md",
  "x.md",
  "y.md",
];

// No literal in the case's scripts or modules names these paths: each is read by a computed path or
// listed.
const DECLARED: Readonly<Record<string, string>> = {
  ...Object.fromEntries(LISTED.map((directory) => [directory, BUN_LISTS])),
  "scripts/e2e/lib": `${BUN_LISTS}, and python3`,
  ...Object.fromEntries(ROOT_LISTED_FILES.map((file) => [file, `${BUN_LISTS}, and python3`])),
  ...Object.fromEntries(PLUGIN_LISTED_FILES.map((file) => [file, BUN_LISTS])),
  "package.json": "Bun, the root manifest",
  ".gitignore":
    "git status in the rig's tree key, which would otherwise hash the installed node_modules",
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
  ...Object.fromEntries(
    WORLD_TEXTS.map((name) => [
      `packages/pi-legion/scripts/skill-scenarios/worlds/controller-p0/${name}`,
      "controller-p0-seed.ts, the world's text by its name",
    ])
  ),
  "packages/daemon/internal/prompts/roles/controller.md":
    "the controller's role prompt, by its role",
  "scripts/e2e/lib/subreaper.py": "subreaper.sh, the script beside it by its own name",
  "packages/dispatch/e2e/fake-listener-account-token":
    "the rig's Dispatch, as its listener account token",
  "packages/envoy-client/bin/dispatch.ts": "the Dispatch CLI the case's writes run",
};

const LABEL_TEST = "label-texts.sh, the label's test by its package and file";

const SCORED_RUN_DECLARED: Readonly<Record<string, string>> = {
  "packages/pi-shared/src": BUN_LISTS,
  skills:
    "find in rig.sh profile, which lists the whole tree below it for the skills digest, so skills stands for each directory under it",
  "packages/contracts/fixtures/daemon-api/contracts":
    "daemon-standin.ts, the daemon's contract entries",
  "packages/contracts/fixtures/daemon-api/released-contracts.json":
    "daemon-standin.ts, the released contracts",
  "packages/daemon/internal/api/rig_plan_test.go": LABEL_TEST,
  "packages/daemon/internal/daemon/rig_daemon_live_test.go": LABEL_TEST,
  "packages/daemon/internal/daemon/rig_daemon_test.go": LABEL_TEST,
  "packages/daemon/internal/daemon/rig_launch_test.go": LABEL_TEST,
  "packages/daemon/internal/workflow/rig_world_test.go": LABEL_TEST,
};

const CAPTURE_DECLARED: Readonly<Record<string, string>> = {
  "packages/envoy-client/bin": BUN_LISTS,
};

const CASE_DECLARED: Readonly<Record<Case, Readonly<Record<string, string>>>> = {
  T36: SCORED_RUN_DECLARED,
  T37: CAPTURE_DECLARED,
  T38: SCORED_RUN_DECLARED,
};

const PLANTED_DECLARED: Readonly<Record<Case, string>> = {
  T36: "packages/daemon/internal/daemon/rig_daemon_live_test.go",
  T37: "packages/envoy-client/bin/dispatch.ts",
  T38: "packages/daemon/internal/daemon/rig_daemon_live_test.go",
};

// bazel/bun/runner.sh keeps the case-cap preload out of the copy and passes it to Bun as --preload
// from $TEST_SRCDIR.
const RUNFILES: Readonly<Record<string, string>> = {
  "bazel/bun/case-caps.ts": "the runner's Bun preload, from the runfiles",
};
const runfiles = process.env.TEST_SRCDIR ? path.join(process.env.TEST_SRCDIR, "_main") : root;
const runfilesMissing = (exists: (relative: string) => boolean): Input[] =>
  Object.entries(RUNFILES)
    .filter(([file]) => !exists(file))
    .map(([file, by]) => ({ path: file, by, how: "declared" }));
const listedFilesMissing = (exists: (relative: string) => boolean): Input[] =>
  LISTED_FILES.filter((file) => !exists(file)).map((file) => ({
    path: file,
    by: `${BUN_LISTS}, listing ${path.dirname(file)}`,
    how: "declared",
  }));

// The rig names these paths and reads neither on a case's path: it builds the Dispatch binary at the
// first when no prebuilt one is given, and scripts/e2e/lib/rig.sh sources the second only for a start
// with settings (read_exec_env), which no case makes.
const UNREAD = new Set(["packages/envoy/dispatch-e2e", "packages/envoy/scripts/lib/exec-env.sh"]);

const bunfig = Bun.TOML.parse(readFileSync(path.join(plugin, "bunfig.toml"), "utf8")) as {
  test?: { preload?: string[] };
};
const roots = [
  path.join(here, "controller-p0-run.test.ts"),
  ...(bunfig.test?.preload ?? []).map((entry) => realpathSync(Bun.resolveSync(entry, plugin))),
].map((file) => path.relative(root, file));
const read = (inputs: readonly Input[]) => inputs.filter((input) => !UNREAD.has(input.path));

for (const label of checkedCases()) {
  const declared = { ...DECLARED, ...CASE_DECLARED[label] };
  const inputs = labelInputs(root, roots, declared);
  const missing = [
    ...read(inputs.missing),
    ...runfilesMissing((file) => existsSync(path.join(runfiles, file))),
    ...listedFilesMissing((file) => existsSync(path.join(root, file))),
  ];

  test(`controller-p0 ${label}: every file the case reaches is in its data`, () => {
    expect(missing.map((input) => `${input.path} (${input.how} by ${input.by})`)).toEqual([]);
  });

  if (missing.length > 0) {
    test.each(missing.map((input) => [input.path, input.how, input.by]))(
      `controller-p0 ${label}: %s is in the case's data (%s by %s)`,
      (file) => {
        throw new Error(
          `${file} is not in the case's data: add it to the case's data in packages/pi-legion/BUILD.bazel`
        );
      }
    );
  }

  const planted: readonly (readonly [Input["how"], string])[] = [
    ["import", "packages/cipher-client/src/dpop.ts"],
    ["named", "packages/envoy/scripts/lib/pg-url.sh"],
    ["declared", PLANTED_DECLARED[label]],
    ["declared", "packages/pi-legion/src"],
  ];

  test.each(planted)(
    `controller-p0 ${label}: a planted removal of a path the case reaches by %s, %s, fails by its name`,
    (how, removedPath) => {
      expect(inputs.found.find((input) => input.path === removedPath)?.how).toBe(how);
      const removed = labelInputs(
        root,
        roots,
        declared,
        (relative) =>
          relative !== removedPath &&
          !relative.startsWith(`${removedPath}/`) &&
          existsSync(path.join(root, relative))
      );
      expect(
        read(removed.missing)
          .map((input) => input.path)
          .sort()
      ).toEqual([...read(inputs.missing).map((input) => input.path), removedPath].sort());
    }
  );
}

test("a planted removal of the runner's preload from the runfiles fails by its name", () => {
  const planted = "bazel/bun/case-caps.ts";
  expect(
    runfilesMissing((file) => file !== planted && existsSync(path.join(runfiles, file))).map(
      (input) => input.path
    )
  ).toEqual([planted]);
});

test("a planted removal of a file the data names one by one in a listed directory fails by its name", () => {
  const planted = "scripts/third-party-notices.ts";
  expect(
    listedFilesMissing((file) => file !== planted && existsSync(path.join(root, file))).map(
      (input) => input.path
    )
  ).toEqual([planted]);
});

test("an unresolved import of any workspace package the repository declares is missing by its name", () => {
  const probe = mkdtempSync(path.join(tmpdir(), "controller-p0-inputs-"));
  try {
    copyFileSync(path.join(root, "bun.lock"), path.join(probe, "bun.lock"));
    // An empty node_modules keeps Bun from installing what the probe imports.
    mkdirSync(path.join(probe, "node_modules"));
    const workspaceImports = [
      "@sjawhar/pi-envoy",
      "@sjawhar/pi-legion/extensions/legion",
      "@legion/contracts",
      "pmdoc-fixtures",
    ];
    writeFileSync(
      path.join(probe, "probe.ts"),
      [...workspaceImports, "no-such-install-package"]
        .map((specifier) => `import "${specifier}";\n`)
        .join("")
    );
    expect(
      labelInputs(probe, ["probe.ts"], {})
        .missing.map((input) => `${input.path} (${input.how} by ${input.by})`)
        .sort()
    ).toEqual(workspaceImports.map((specifier) => `${specifier} (import by probe.ts)`).sort());
  } finally {
    rmSync(probe, { recursive: true, force: true });
  }
});
