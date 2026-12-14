import { describe, expect, test } from "bun:test";
import {
  chmodSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "./script-functions";

// The worker image's tar sources (packages/daemon/docker/tar/): apply-patches.sh's header check
// and its application of Ubuntu's series, and tar-check.sh's ELF and jail checks.
const root = join(import.meta.dir, "..", "..", "..");
const tarTree = join(root, "packages", "daemon", "docker", "tar");
const applyPatches = join(tarTree, "apply-patches.sh");
const tarCheck = join(tarTree, "tar-check.sh");
const addedPatches = join(tarTree, "patches");
const testdata = join(import.meta.dir, "testdata", "worker-tar");
const fn = scriptFunctions(applyPatches);
const scratch = temporaryDirectories("worker-tar");

type Run = { code: number; stdout: string; stderr: string };

function run(argv: string[], env: Record<string, string> = {}): Run {
  const result = Bun.spawnSync(argv, { env: { PATH: process.env.PATH ?? "", ...env } });
  return {
    code: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
}

// check_header FILE, as apply-patches.sh defines it, under sh.
function checkHeader(file: string): Run {
  return run([
    "sh",
    "-c",
    `${fn("patch_header")}\n${fn("check_header")}\ncheck_header "$1"`,
    "sh",
    file,
  ]);
}

describe("apply-patches.sh's header check", () => {
  test("passes every file under packages/daemon/docker/tar/patches/, each a .patch the build applies", () => {
    const names = readdirSync(addedPatches)
      .filter((name) => statSync(join(addedPatches, name)).isFile())
      .sort();
    expect(names).toEqual(
      expect.arrayContaining([
        "0001-openat2-declaration.patch",
        "0002-tests-delete06-strerror.patch",
        "0003-tests-extrac31-strerror.patch",
        "0004-openat2-eagain-retry.patch",
      ])
    );
    for (const name of names) {
      expect({
        name,
        endsInPatch: name.endsWith(".patch"),
        ...checkHeader(join(addedPatches, name)),
      }).toEqual({
        name,
        endsInPatch: true,
        code: 0,
        stdout: "",
        stderr: "",
      });
    }
  });

  test("passes a header with an Origin: upstream, https://… line", () => {
    expect(checkHeader(join(testdata, "origin-upstream.patch"))).toEqual({
      code: 0,
      stdout: "",
      stderr: "",
    });
  });

  test("passes a header with a CVE- id", () => {
    expect(checkHeader(join(testdata, "cve.patch"))).toEqual({ code: 0, stdout: "", stderr: "" });
  });

  test("passes a header with a Bug-Ubuntu: https://… line", () => {
    expect(checkHeader(join(testdata, "bug-ubuntu.patch"))).toEqual({
      code: 0,
      stdout: "",
      stderr: "",
    });
  });

  test("refuses a patch with no header, naming the file and the rule", () => {
    const file = join(testdata, "no-header.patch");
    const got = checkHeader(file);
    expect(got.code).toBe(1);
    expect(got.stderr).toContain(
      `apply-patches: ${file}: the header has no Description: or Subject: line with text`
    );
    expect(got.stderr).toContain(
      "a header needs a Description: or Subject: line with text, and an 'Origin: upstream"
    );
  });

  test("refuses a header with a source line and no Description: text", () => {
    const got = checkHeader(join(testdata, "no-description.patch"));
    expect(got.code).toBe(1);
    expect(got.stderr).toContain("the header has no Description: or Subject: line with text");
  });

  test("refuses a header with a Description: and no source line above the diff", () => {
    const got = checkHeader(join(testdata, "no-source.patch"));
    expect(got.code).toBe(1);
    expect(got.stderr).toContain("the header names no upstream commit, CVE or upstream report");
  });
});

// Ubuntu's debian/patches/series of 1.35+dfsg-4ubuntu0.4, the 28 lines that
// tar_1.35+dfsg-4ubuntu0.4.debian.tar.xz (SHA-256
// 25d8e50e31629e85baef5da32b3030e5ad0c9148ab3ee6b1428212a10e307e4d) holds, copied byte for byte
// (SHA-256 7bd5f6a223aacd698ed1ac6f71a4c8c7f1cdf809c76629bc622693b8c3805f47).
const series = readFileSync(join(testdata, "series"), "utf8");
const seriesNames = series.split("\n").filter((line) => line !== "");

// The first line of each of the build's added patches, in name order.
const addedFirstLines = readdirSync(addedPatches)
  .filter((name) => name.endsWith(".patch"))
  .sort()
  .map((name) => readFileSync(join(addedPatches, name), "utf8").split("\n")[0]);

// A source tree whose debian/patches holds seriesText and one small patch for each name of the
// 0.4 series above, and a stand-in for GNU patch first on PATH that records, one line a call, its
// arguments and the first line of the patch it read.
function patchRun(seriesText: string, added: string, env: Record<string, string> = {}) {
  const dir = scratch();
  const src = join(dir, "src");
  const patches = join(src, "debian", "patches");
  mkdirSync(patches, { recursive: true });
  writeFileSync(join(patches, "series"), seriesText);
  for (const name of seriesNames) {
    writeFileSync(
      join(patches, name),
      `Description: Ubuntu's ${name}\n--- a/${name}\n+++ b/${name}\n`
    );
  }
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(
    join(bin, "patch"),
    `#!/bin/sh
# Read the first line in the shell to avoid one subprocess per patch.
IFS= read -r first
printf '%s|%s\\n' "$*" "$first" >> "$PATCH_LOG"
[ "$first" != "\${PATCH_FAIL:-}" ]
`
  );
  chmodSync(join(bin, "patch"), 0o755);
  const log = join(dir, "patch.log");
  const got = run(["sh", applyPatches, src, added], {
    PATH: `${bin}:${process.env.PATH ?? ""}`,
    PATCH_LOG: log,
    ...env,
  });
  const calls = existsSync(log)
    ? readFileSync(log, "utf8")
        .split("\n")
        .filter((line) => line !== "")
    : [];
  return { ...got, src, calls };
}

const seriesCall = (src: string, name: string, level = 1) =>
  `-d ${src} -s -t -F 0 -N -p${level}|Description: Ubuntu's ${name}`;
const addedCall = (src: string, firstLine: string) => `-d ${src} -s -t -F 0 -N -p1|${firstLine}`;

describe("apply-patches.sh applies Ubuntu's series", () => {
  test("applies the series whole and in its order with -p1, then the added patches in name order", () => {
    const got = patchRun(series, addedPatches);
    expect({ code: got.code, stderr: got.stderr }).toEqual({ code: 0, stderr: "" });
    expect(got.calls).toEqual([
      ...seriesNames.map((name) => seriesCall(got.src, name)),
      ...addedFirstLines.map((line) => addedCall(got.src, line)),
    ]);
    const lines = got.stdout.split("\n");
    expect(lines.filter((line) => line.startsWith("apply-patches: series patch "))).toEqual(
      seriesNames.map((name, index) => `apply-patches: series patch ${index + 1}: ${name} (-p1)`)
    );
    expect(lines).toContain(`    Description: Ubuntu's ${seriesNames[0]}`);
    expect(lines).toContain("apply-patches: applied Ubuntu's series whole: 28 of 28 entries");
    expect(lines).toContain(`apply-patches: applied ${addedFirstLines.length} added patches`);
  });

  test("honours a line's -p0, and skips a blank line and a comment", () => {
    const changed = seriesNames.map((name) =>
      name === "exclude17.patch"
        ? `${name} -p0`
        : name === "exclude18.patch"
          ? `${name} -p1 # a comment after the entry`
          : name
    );
    const got = patchRun(`# a comment line\n\n${changed.join("\n")}\n\n`, addedPatches);
    expect({ code: got.code, stderr: got.stderr }).toEqual({ code: 0, stderr: "" });
    expect(got.calls.slice(0, 28)).toEqual(
      seriesNames.map((name) => seriesCall(got.src, name, name === "exclude17.patch" ? 0 : 1))
    );
    expect(got.stdout).toContain("apply-patches: series patch 5: exclude17.patch (-p0)");
    expect(got.stdout).toContain("apply-patches: applied Ubuntu's series whole: 28 of 28 entries");
  });

  test("refuses a series line with any option other than -pN, naming it", () => {
    const at = seriesNames.indexOf("exclude18.patch");
    const changed = seriesNames.map((name, index) => (index === at ? `${name} -R` : name));
    const got = patchRun(`${changed.join("\n")}\n`, addedPatches);
    expect(got.code).toBe(1);
    expect(got.stderr).toContain(
      `line ${at + 1}: exclude18.patch carries the option -R, and only -pN is applied`
    );
    expect(got.calls).toEqual(seriesNames.slice(0, at).map((name) => seriesCall(got.src, name)));
  });

  test("stops at a series patch that does not apply, naming it", () => {
    const at = seriesNames.indexOf("CVE-2025-45582-1.patch");
    const got = patchRun(series, addedPatches, {
      PATCH_FAIL: "Description: Ubuntu's CVE-2025-45582-1.patch",
    });
    expect(got.code).toBe(1);
    expect(got.stderr).toContain("CVE-2025-45582-1.patch did not apply (patch -p1 -F 0)");
    expect(got.calls).toHaveLength(at + 1);
  });

  test("refuses a headerless added patch before applying it, naming the file and the rule", () => {
    const added = join(scratch(), "added");
    mkdirSync(added);
    for (const name of readdirSync(addedPatches)) {
      copyFileSync(join(addedPatches, name), join(added, name));
    }
    copyFileSync(join(testdata, "no-header.patch"), join(added, "9999-headerless.patch"));
    const got = patchRun(series, added);
    expect(got.code).toBe(1);
    expect(got.stderr).toContain(
      `apply-patches: ${added}/9999-headerless.patch: the header has no Description: or Subject: line with text (a header needs`
    );
    expect(got.stdout).toContain(
      `apply-patches: added patch ${addedFirstLines.length + 1}: 9999-headerless.patch`
    );
    expect(got.calls).toEqual([
      ...seriesNames.map((name) => seriesCall(got.src, name)),
      ...addedFirstLines.map((line) => addedCall(got.src, line)),
    ]);
  });
});

const readelfHost = hostGate({ programs: ["readelf"] });
const tarHost = hostGate({ programs: ["tar"] });
const systemTar = hostTool("tar");

describe("tar-check.sh", () => {
  function stub(dir: string, name: string, body: string): string {
    const path = join(dir, name);
    writeFileSync(path, `#!/bin/sh\n${body}\n`, { mode: 0o755 });
    return path;
  }

  test("--imports exits without a verdict when readelf fails", () => {
    const dir = scratch();
    stub(dir, "readelf", "echo 'readelf: cannot read program headers' >&2\nexit 1");
    stub(dir, "nm", "exit 99");
    const got = run(["sh", tarCheck, "--imports", "/bin/sh"], {
      PATH: `${dir}:${process.env.PATH ?? ""}`,
    });
    expect(got.stdout + got.stderr).toContain("readelf: cannot read program headers");
    expect(got.stdout + got.stderr).not.toMatch(/^tar-check: imports (PASS|FAIL)$/m);
    expect(got.code).toBe(2);
  });

  readelfHost.test("--imports exits without a verdict when nm fails on a dynamic ELF", () => {
    const dir = scratch();
    stub(dir, "nm", "echo 'nm: cannot read undefined symbols' >&2\nexit 1");
    const got = run(["sh", tarCheck, "--imports", "/bin/sh"], {
      PATH: `${dir}:${process.env.PATH ?? ""}`,
    });
    expect(got.stdout).toContain("PT_INTERP:");
    expect(got.stdout + got.stderr).not.toMatch(/^tar-check: imports (PASS|FAIL)$/m);
    expect(got.stdout + got.stderr).toContain("nm: cannot read undefined symbols");
    expect(got.code).toBe(2);
  });

  tarHost.describe("jail cases", () => {
    test.each([
      { status: 1, verdict: "fail", code: 1 },
      { status: 2, verdict: "pass", code: 0 },
    ])("second extraction exit $status makes both cases $verdict", ({ status, verdict, code }) => {
      if (systemTar === null) throw new Error("tar is not on PATH");
      const dir = scratch();
      const probe = stub(
        dir,
        "openat2-enosys",
        `[ "$1" = probe ] || exit 1
echo 'openat2(AT_FDCWD, ".", O_RDONLY|O_DIRECTORY) = a file descriptor'`
      );
      const tar = stub(
        dir,
        "tar",
        `case "$1 \${2-}" in
  "-xf "*/a2.tar) exit "$SECOND_STATUS" ;;
esac
exec "$SYSTEM_TAR" "$@"`
      );
      const got = run(["sh", tarCheck, tar, "any", "L"], {
        PATH: `${dir}:${process.env.PATH ?? ""}`,
        TMPDIR: dir,
        OPENAT2_ENOSYS: probe,
        SYSTEM_TAR: systemTar,
        SECOND_STATUS: String(status),
      });
      for (const kind of ["rel", "abs"]) {
        expect(got.stdout).toContain(`-xf ${kind}/a2.tar -C ${kind}/ext -> exit ${status}`);
        expect(got.stdout).toContain(`tar-check: L jail-${kind} ${verdict}\n`);
      }
      expect(got.code).toBe(code);
    });
  });
});
