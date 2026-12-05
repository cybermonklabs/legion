import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { scriptFunctions } from "./script-functions";

// nats-callout-sessions.sh --real-hosts holds the omp it runs to the build the omp row of
// .github/ci-tools.yaml names: omp --version prints the release alone, so a mise install of the
// pinned tool is held to the build by its directory (omp_install_refusal). mise names that
// directory for the tool, `:` and `/` turned into `-` (measured: github:cybermonklabs/oh-my-pi
// installs under ~/.mise/installs/github-cybermonklabs-oh-my-pi/<build>), so the check reads it
// from the pin. The check it replaces matched */github-sjawhar-oh-my-pi/*/bin/omp, and once the pin
// named github:cybermonklabs/oh-my-pi it held no mise install to any build.
const e2e = join(import.meta.dir, "..");
const fn = scriptFunctions(join(e2e, "nats-callout-sessions.sh"));
// The pin as the script reads it (ci_tools_github_pin): github:<owner>/<repo>@<version> of the omp
// row, the repository its primary names.
const pin = (() => {
  const manifest = readFileSync(join(e2e, "..", "..", ".github", "ci-tools.yaml"), "utf8");
  const row = manifest.split("\n  - name: omp\n")[1]?.split("\n  - name: ")[0] ?? "";
  const version = row.match(/^ {4}version: (\S+)$/m)?.[1];
  const repository = row.match(
    /^ {4}primary: https:\/\/github\.com\/([^/]+\/[^/]+)\/releases\//m
  )?.[1];
  if (!version || !repository)
    throw new Error(".github/ci-tools.yaml holds no omp row with a version and a primary");
  return `github:${repository}@${version}`;
})();

function refusal(pinned: string, omp: string): string {
  const ran = Bun.spawnSync(
    [
      "bash",
      "-c",
      `${fn("omp_install_refusal")}\nomp_install_refusal "$1" "$2"`,
      "harness",
      pinned,
      omp,
    ],
    { stdout: "pipe", stderr: "pipe" }
  );
  expect({ code: ran.exitCode, stderr: ran.stderr.toString() }).toEqual({ code: 0, stderr: "" });
  return ran.stdout.toString();
}

const installs = "/home/someone/.mise/installs";

test("a mise install of today's pinned fork at another build is refused, naming both builds", () => {
  // The fork as the pin named it on the day this was written, spelled as mise spelled it then.
  const today = "github:cybermonklabs/oh-my-pi@18.18.6-sami.20261117-013345";
  const other = `${installs}/github-cybermonklabs-oh-my-pi/18.18.6-sami.20261101-000000/bin/omp`;
  expect(refusal(today, other)).toBe(
    `${other} is the mise install of github:cybermonklabs/oh-my-pi at 18.18.6-sami.20261101-000000; the omp row names 18.18.6-sami.20261117-013345\n`
  );
  expect(
    refusal(today, `${installs}/github-cybermonklabs-oh-my-pi/18.18.6-sami.20261117-013345/bin/omp`)
  ).toBe("");
});

test("the pin the omp row names now holds its own mise install to its build", () => {
  const [tool, build] = [pin.slice(0, pin.lastIndexOf("@")), pin.slice(pin.lastIndexOf("@") + 1)];
  const directory = `${installs}/${tool.replaceAll(":", "-").replaceAll("/", "-")}`;
  expect(refusal(pin, `${directory}/${build}/bin/omp`)).toBe("");
  expect(refusal(pin, `${directory}/0.0.0-elsewhere/bin/omp`)).toContain(
    `the omp row names ${build}`
  );
});

test("the directory follows the pin's owner, so a fork that moves needs no edit here", () => {
  const moved = "github:someone-else/oh-my-pi@19.0.0-sami.20270101-000000";
  expect(
    refusal(moved, `${installs}/github-someone-else-oh-my-pi/18.0.0-sami.20261231-000000/bin/omp`)
  ).toContain("github:someone-else/oh-my-pi at 18.0.0-sami.20261231-000000");
  expect(
    refusal(moved, `${installs}/github-cybermonklabs-oh-my-pi/18.0.0-sami.20261231-000000/bin/omp`)
  ).toBe("");
});

test("an omp that is no mise install is not held to a build by its path", () => {
  expect(refusal(pin, "/opt/omp/bin/omp")).toBe("");
  expect(refusal(pin, "/usr/local/bin/omp")).toBe("");
});
