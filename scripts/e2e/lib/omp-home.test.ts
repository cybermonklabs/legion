import { describe, expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

const lib = import.meta.dir;
const dir = temporaryDirectory("omp-home-test");

function sourced(body: string) {
  const result = Bun.spawnSync(
    ["bash", "-c", `set -euo pipefail\n. ${JSON.stringify(join(lib, "omp-home.sh"))}\n${body}`],
    { env: { PATH: process.env.PATH ?? "" } }
  );
  return { code: result.exitCode, stderr: result.stderr.toString() };
}

describe("omp_setup_wizard_off", () => {
  test("adds startup.setupWizard: false after the mapping a profile writer already wrote", () => {
    const config = join(dir, "after-a-mapping.yml");
    writeFileSync(config, "modelRoles:\n  default: offline/m1\n");
    expect(sourced(`omp_setup_wizard_off ${JSON.stringify(config)}`)).toEqual({
      code: 0,
      stderr: "",
    });
    expect(Bun.YAML.parse(readFileSync(config, "utf8"))).toEqual({
      modelRoles: { default: "offline/m1" },
      startup: { setupWizard: false },
    });
  });
});

describe("omp_natives_dir", () => {
  const cases = [
    { name: "an existing $XDG_CACHE_HOME/omp", cache: "set", made: ["cache"], to: "cache" },
    { name: "an XDG_CACHE_HOME with no omp directory", cache: "set", made: [], to: "home" },
    {
      name: "an unset XDG_CACHE_HOME beside an existing ~/.cache/omp",
      cache: "unset",
      made: ["default-cache"],
      to: "home",
    },
    { name: "an existing $XDG_DATA_HOME/omp", cache: "unset", made: ["data"], to: "home" },
  ] as const;
  for (const [index, { name, cache, made, to }] of cases.entries()) {
    test(`names the natives directory Oh My Pi reads for ${name}`, () => {
      const home = join(dir, `home-${index}`);
      const places = {
        cache: join(home, "xdg-cache", "omp"),
        "default-cache": join(home, ".cache", "omp"),
        data: join(home, "xdg-data", "omp"),
      };
      for (const place of made) mkdirSync(places[place], { recursive: true });
      const result = Bun.spawnSync(
        [
          "bash",
          "-c",
          `set -euo pipefail\n. ${JSON.stringify(join(lib, "omp-home.sh"))}\nomp_natives_dir`,
        ],
        {
          env: {
            PATH: process.env.PATH ?? "",
            HOME: home,
            XDG_DATA_HOME: join(home, "xdg-data"),
            ...(cache === "set" ? { XDG_CACHE_HOME: join(home, "xdg-cache") } : {}),
          },
        }
      );
      expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
        code: 0,
        stderr: "",
      });
      expect(result.stdout.toString()).toBe(
        `${to === "cache" ? join(places.cache, "natives") : join(home, ".omp", "natives")}\n`
      );
    });
  }
});
