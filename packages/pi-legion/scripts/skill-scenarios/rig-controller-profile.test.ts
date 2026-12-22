import { expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, realpathSync, writeFileSync } from "node:fs";
import path from "node:path";
import { linkOmpNatives } from "@legion/pi-shared/test/omp-natives";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fileLimit, spawnWithin, type Wait } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { rowWaits } from "../../../../scripts/e2e/lib/row-waits";
import { scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { readPluginBinDirs } from "./controller-p0-world-check";
import { useRigChildren } from "./rig-test-fixtures";
import { RIG_STEP, rowLimit, SCRIPT_RUN } from "./test-limit";

rowWaits(fileLimit(rowLimit(RIG_STEP, RIG_STEP, RIG_STEP, RIG_STEP)));
const scenarios = import.meta.dir;
const root = path.resolve(scenarios, "../../../..");
const fn = scriptFunctions(path.join(scenarios, "rig.sh"));
const { workRoot, operatorHome, miseData, developerHome } = useRigChildren(import.meta.file);

const profileOmp = process.env.LEGION_TEST_OMP;
const controllerProfileWork = temporaryDirectories("rig-controller-profile", { root: workRoot });
const pluginCommands: Wait = {
  part: "read plugin inventories before and after disabling Envoy",
  // One script bound each for setup, the first list, disable, and the second list.
  boundMs: 4 * SCRIPT_RUN.boundMs,
};
const skipProfileOmp = profileOmp === undefined && process.env.GITHUB_ACTIONS !== "true";
if (skipProfileOmp)
  console.error(
    "UNKNOWN: the controller profile inventory needs pinned Oh My Pi (LEGION_TEST_OMP)"
  );

test.skipIf(skipProfileOmp)(
  "T47: reads the bin directories of a real controller profile before and after disabling Envoy",
  async () => {
    if (profileOmp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    const rigWork = controllerProfileWork();
    // The rig links the profile's native modules to those in its operator home.
    await linkOmpNatives(profileOmp, operatorHome);
    // rig.sh holds SKILL_SCENARIOS_OMP to bin/omp of the release archive whose sha256 is the
    // worker image's ARG OMP_SHA256; under bazel test it reads that from the declared omp's
    // release row (LEGION_TEST_OMP_ROW, which env passes on) rather than fetching the archive
    // (rig.sh pinned_omp_sha256).
    const label = "controller-plugins";
    const run = path.join(rigWork, "run");
    const env = {
      ...process.env,
      HOME: operatorHome,
      MISE_DATA_DIR: miseData ?? path.join(developerHome, ".local/share/mise"),
      BASH_ENV: undefined,
      ENV: undefined,
      OMP_CONFIG_ROOT: undefined,
      OMP_CONFIG_DIR: undefined,
      PI_CONFIG_DIR: undefined,
      OMP_CODING_AGENT_DIR: undefined,
      PI_CODING_AGENT_DIR: undefined,
      OMP_PROFILE: undefined,
      PI_PROFILE: undefined,
      PI_CONFIG_FILES: undefined,
      XDG_DATA_HOME: undefined,
      XDG_STATE_HOME: undefined,
      XDG_CONFIG_HOME: undefined,
      XDG_CACHE_HOME: undefined,
      SKILL_SCENARIOS_WORK: rigWork,
      SKILL_SCENARIOS_OMP: profileOmp,
      SKILL_SCENARIOS_MODEL: "standin",
      SKILL_SCENARIOS_SUPERPOWERS: undefined,
    };
    const installLog = path.join(rigWork, "maps/profiles", label, "install.log");
    const profileStep = (wait: Wait, argv: string[], cwd: string) => {
      const { exitCode, stdout, stderr } = spawnWithin(wait, argv, { cwd, env });
      if (exitCode === 0) return;
      const log = existsSync(installLog) ? readFileSync(installLog, "utf8") : "(none)";
      throw new Error(
        `${wait.part} failed (exit ${exitCode})\nstdout:\n${stdout}\nstderr:\n${stderr}\ninstall.log:\n${log}`
      );
    };
    profileStep(
      { ...RIG_STEP, part: "rig.sh profile" },
      ["bash", path.join(scenarios, "rig.sh"), "profile", label, root],
      root
    );
    profileStep(
      pluginCommands,
      [
        "bash",
        "-c",
        [
          "set -euo pipefail",
          [
            "fail",
            "label_dir",
            "load_label",
            "owner_only",
            "base_env",
            "pinned_omp",
            "pinned_omp_sha256",
            "rig_omp",
            "controller_profile_plugin",
            "controller_plugin_inventory",
          ]
            .map(fn)
            .join("\n"),
          `
work=$SKILL_SCENARIOS_WORK maps=$SKILL_SCENARIOS_WORK/maps R=$1 bound=$3
load_label "$2"
mkdir -p "$R/cwd"
base_env
controller_plugin_inventory "$bound" "$R/tmp/enabled.json"
controller_profile_plugin "$bound" disable @sjawhar/pi-envoy >/dev/null
controller_plugin_inventory "$bound" "$R/tmp/disabled.json"
`,
        ].join("\n"),
        "-",
        run,
        label,
        String(SCRIPT_RUN.boundMs / 1000),
      ],
      rigWork
    );

    const enabled = path.join(run, "tmp/enabled.json");
    const disabled = path.join(run, "tmp/disabled.json");
    const labelDir = realpathSync(path.join(rigWork, "maps/profiles", label));
    const envoyBin = path.join(labelDir, "pi-envoy/bin");
    const legionEnabled = (inventory: string) =>
      (
        JSON.parse(readFileSync(inventory, "utf8")).npm as { name: string; enabled: boolean }[]
      ).some((plugin) => plugin.name === "@sjawhar/pi-legion" && plugin.enabled === true);
    expect(readPluginBinDirs(enabled)).toEqual([envoyBin]);
    expect(legionEnabled(enabled)).toBe(true);
    expect(readPluginBinDirs(disabled)).toEqual([]);
    expect(legionEnabled(disabled)).toBe(true);

    // Give the plugin-bin check a client only the enabled listing can reach.
    const shim = path.join(run, "bin");
    mkdirSync(shim);
    writeFileSync(path.join(shim, "agent-secrets"), "#!/bin/sh\nexit 1\n", { mode: 0o700 });
    writeFileSync(path.join(envoyBin, "agent-secrets"), "#!/bin/sh\nexit 1\n", {
      flag: "wx",
      mode: 0o700,
    });
    for (const inventory of [enabled, disabled]) {
      const result = spawnWithin(
        { ...SCRIPT_RUN, part: "controller-p0-world-check.ts" },
        [
          process.execPath,
          "--no-env-file",
          path.join(scenarios, "controller-p0-world-check.ts"),
          "--plugin-bins",
          shim,
          inventory,
        ],
        { cwd: run, env: { ...bunCacheOff } }
      );
      expect({
        code: result.exitCode,
        stdout: result.stdout.toString(),
        stderr: result.stderr.toString(),
      }).toEqual({
        code: inventory === enabled ? 1 : 0,
        stdout: "",
        stderr:
          inventory === enabled
            ? "another agent-secrets executable in a plugin bin directory\n"
            : "",
      });
    }
  }
);
