import { describe, expect, test } from "bun:test";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  readFileSync,
  realpathSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

// Which Oh My Pi install-plugin-profile.sh runs against the profile, and how. The script runs from a
// fake checkout (it finds the checkout from its own path), with a fake pack-plugin.sh that packs a
// manifest alone, and a `mise` first on PATH that records every call, names a fake install for
// `mise where`, and answers `omp plugin list`. An `omp` wrapper sits on PATH beside it, as an
// operator's does: the installer must run the install's own bin/omp by its absolute path instead.
// The --omp-path rows name an Oh My Pi of their own in the run's directory (standInOmp), which
// records each call and answers `omp plugin list` as that mise does.
const dir = temporaryDirectory("install-plugin-profile-test");
const repoPin = "github:sjawhar/oh-my-pi@18.12.2-sami.20261025-144204";

let runs = 0;
// install runs the script with EXTRA after its four required flags; a function gives them from the
// run's own directory, made before it is called.
function install(extra: string[] | ((run: string) => string[])) {
  const run = join(dir, `run-${++runs}`);
  const checkout = join(run, "checkout");
  const lib = join(checkout, "scripts", "e2e", "lib");
  mkdirSync(lib, { recursive: true });
  copyFileSync(
    join(import.meta.dir, "install-plugin-profile.sh"),
    join(lib, "install-plugin-profile.sh")
  );
  // The pin as .github/ci-tools.yaml holds it, the omp row, which the script reads with the
  // manifest's own reader beside it.
  mkdirSync(join(checkout, ".github", "scripts"), { recursive: true });
  copyFileSync(
    join(import.meta.dir, "..", "..", "..", ".github", "scripts", "ci-tools.sh"),
    join(checkout, ".github", "scripts", "ci-tools.sh")
  );
  const [repository, version] = repoPin.replace(/^github:/, "").split("@");
  writeFileSync(
    join(checkout, ".github", "ci-tools.yaml"),
    `tools:\n  - name: omp\n    version: ${version}\n    primary: https://github.com/${repository}/releases/download/v${version}/omp-v${version}-linux-x64.tar.gz\n`
  );
  writeFileSync(
    join(lib, "pack-plugin.sh"),
    `#!/usr/bin/env bash
set -euo pipefail
mkdir -p "$2/package"
printf '{"name":"@sjawhar/%s","version":"0.0.0-test"}\\n' "$1" >"$2/package/package.json"
tar czf "$2/plugin.tgz" -C "$2" package
printf '%s\\n' "$2/plugin.tgz"
`
  );
  const installDir = join(run, "mise-install");
  mkdirSync(join(installDir, "bin"), { recursive: true });
  writeFileSync(join(installDir, "bin", "omp"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  const log = join(run, "mise.log");
  const wrapperRan = join(run, "wrapper-ran");
  const bin = join(run, "bin");
  mkdirSync(bin);
  writeFileSync(
    join(bin, "mise"),
    `#!/usr/bin/env bash
printf '%s\\n' "$*" >>${JSON.stringify(log)}
case $1 in
where) printf '%s\\n' ${JSON.stringify(installDir)} ;;
x)
  # Run the command, as the real mise does, so an installer that named \`omp\` rather than the
  # build's own path would run the wrapper first on PATH and the test would see it.
  cmd=("\${@:4}")
  "\${cmd[@]}" >/dev/null 2>&1 || true
  if [ "\${cmd[1]:-} \${cmd[2]:-}" = "plugin list" ]; then
    printf '{"npm":[{"name":"@sjawhar/pi-envoy","version":"0.0.0-test","enabled":true,"path":"%s"}]}\\n' "$PWD"
  fi
  ;;
esac
`,
    { mode: 0o755 }
  );
  writeFileSync(join(bin, "omp"), `#!/bin/sh\ntouch ${JSON.stringify(wrapperRan)}\n`, {
    mode: 0o755,
  });
  const home = join(run, "omp-home");
  mkdirSync(join(home, ".omp"), { recursive: true });
  const dest = join(run, "pi-envoy");
  const result = Bun.spawnSync(
    [
      "bash",
      join(lib, "install-plugin-profile.sh"),
      "--package",
      "pi-envoy",
      "--profile",
      "legion-e2e-test",
      "--home",
      home,
      "--dest",
      dest,
      ...(typeof extra === "function" ? extra(run) : extra),
    ],
    { env: { PATH: `${bin}:${process.env.PATH ?? ""}`, HOME: join(run, "caller-home") } }
  );
  const ompPathLog = join(run, "omp-path.log");
  return {
    run,
    dest,
    omp: realpathSync(join(installDir, "bin", "omp")),
    calls: existsSync(log) ? readFileSync(log, "utf8").trim().split("\n") : [],
    ompPathCalls: existsSync(ompPathLog) ? readFileSync(ompPathLog, "utf8").trim().split("\n") : [],
    wrapperRan: existsSync(wrapperRan),
    code: result.exitCode,
    stderr: result.stderr.toString(),
  };
}

function standInOmp(run: string): string {
  const bin = join(run, "omp-path");
  mkdirSync(bin);
  const path = join(bin, "omp");
  writeFileSync(
    path,
    `#!/bin/sh
printf '%s\\t%s\\t%s\\t%s\\n' "$*" "$HOME" "$OMP_PROFILE" "$(pwd -P)" >>${JSON.stringify(join(run, "omp-path.log"))}
if [ "$1 $2" = "plugin list" ]; then
  printf '{"npm":[{"name":"@sjawhar/pi-envoy","version":"0.0.0-test","enabled":true,"path":"%s"}]}\\n' "$PWD"
fi
`,
    { mode: 0o755 }
  );
  return path;
}

describe("install-plugin-profile.sh's Oh My Pi", () => {
  test("runs the build --omp names, by its own bin/omp's absolute path, for the install and the verification", () => {
    const spec = "github:sjawhar/oh-my-pi@18.12.2-sami.20261026-004924";
    const r = install(["--omp", spec]);
    expect(r.stderr).toContain("enabled in OMP profile legion-e2e-test");
    expect(r.code).toBe(0);
    expect(r.calls).toEqual([
      `where ${spec}`,
      `where ${spec}`,
      `x ${spec} -- ${r.omp} plugin install ${r.dest}`,
      `x ${spec} -- ${r.omp} plugin list --json`,
    ]);
    // The `omp` on PATH, an operator's wrapper on a devbox, never runs.
    expect(r.wrapperRan).toBe(false);
  });

  test("runs the omp row's build when no --omp is given", () => {
    const r = install([]);
    expect(r.code).toBe(0);
    expect(r.calls).toEqual([
      `where ${repoPin}`,
      `where ${repoPin}`,
      `x ${repoPin} -- ${r.omp} plugin install ${r.dest}`,
      `x ${repoPin} -- ${r.omp} plugin list --json`,
    ]);
  });

  test("refuses an empty --omp, running nothing", () => {
    const r = install(["--omp", ""]);
    expect(r.code).toBe(2);
    expect(r.stderr).toContain("--omp needs a value");
    expect(r.calls).toEqual([]);
  });

  test("runs the binary --omp-path names, by its own path, for the install and the verification, with no mise at all", () => {
    const r = install((run) => ["--omp-path", standInOmp(run)]);
    expect(r.stderr).toContain("enabled in OMP profile legion-e2e-test");
    expect(r.code).toBe(0);
    expect(r.calls).toEqual([]);
    // Under the profile's home and name, from the unpacked plugin's directory, as mise x ran it;
    // the script reads both paths through realpath.
    const home = realpathSync(join(r.run, "omp-home"));
    const dest = realpathSync(r.dest);
    expect(r.ompPathCalls).toEqual([
      `plugin install ${dest}\t${home}\tlegion-e2e-test\t${dest}`,
      `plugin list --json\t${home}\tlegion-e2e-test\t${dest}`,
    ]);
    expect(r.wrapperRan).toBe(false);
  });

  test("refuses --omp beside --omp-path, in either order, running nothing", () => {
    const spec = "github:sjawhar/oh-my-pi@18.12.2-sami.20261026-004924";
    const orders: ((omp: string) => string[])[] = [
      (omp) => ["--omp", spec, "--omp-path", omp],
      (omp) => ["--omp-path", omp, "--omp", spec],
    ];
    for (const order of orders) {
      const r = install((run) => order(standInOmp(run)));
      expect(r.code).toBe(2);
      expect(r.stderr).toContain("--omp and --omp-path both name the Oh My Pi to run; give one");
      expect(r.calls).toEqual([]);
      expect(r.ompPathCalls).toEqual([]);
      expect(existsSync(r.dest)).toBe(false);
    }
  });

  test("refuses an --omp-path that is empty, relative or no executable file, running nothing", () => {
    const cases: [(run: string) => string, string][] = [
      [() => "", "--omp-path needs a value"],
      [() => "omp-path/omp", "--omp-path omp-path/omp is not an absolute path"],
      [(run) => join(run, "missing"), "is not an executable file"],
      [(run) => run, "is not an executable file"],
      [
        (run) => {
          const path = join(run, "not-executable");
          writeFileSync(path, "#!/bin/sh\nexit 0\n", { mode: 0o644 });
          return path;
        },
        "is not an executable file",
      ],
    ];
    for (const [path, refusal] of cases) {
      const r = install((run) => ["--omp-path", path(run)]);
      expect(r.code).toBe(2);
      expect(r.stderr).toContain(refusal);
      expect(r.calls).toEqual([]);
      expect(existsSync(r.dest)).toBe(false);
    }
  });
});
