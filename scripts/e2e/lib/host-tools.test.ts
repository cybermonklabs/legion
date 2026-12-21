import { describe, expect, test } from "bun:test";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readlinkSync,
  realpathSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

// lib/host-tools.sh as a driver sources it: each row builds a PATH of its own, with mise shims
// (links to a stand-in mise) where it needs them, and reads what host_tool and host_tools answer.
const lib = join(import.meta.dir, "host-tools.sh");
const bash = hostTool("bash") ?? "bash";
// Under the physical tmpdir, since host_tool answers a directory by its physical path, and a
// macOS tmpdir is a link.
const directories = temporaryDirectories("host-tools-test", { root: realpathSync(tmpdir()) });

/** An executable file at path holding a shell script. */
function script(path: string, body: string): string {
  mkdirSync(join(path, ".."), { recursive: true });
  writeFileSync(path, `#!/bin/sh\n${body}\n`);
  chmodSync(path, 0o755);
  return path;
}

/** A stand-in mise under dir: `mise which <name>` prints what `named` gives for name, or fails as
 *  mise does for a name with no version set; run under any other name, it refuses as a shim with
 *  no version and logs that it ran. */
function standInMise(dir: string, named: Record<string, string>): string {
  const cases = Object.entries(named)
    .map(([name, path]) => `    ${name}) echo ${JSON.stringify(path)}; exit 0 ;;`)
    .join("\n");
  return script(
    join(dir, "mise-bin", "mise"),
    [
      'if [ "$(basename "$0")" = mise ] && [ "$1" = which ]; then',
      '  case "$2" in',
      cases,
      "  esac",
      '  echo "mise ERROR No version is set for shim: $2" >&2',
      "  exit 1",
      "fi",
      `echo ran >>${JSON.stringify(join(dir, "shim-ran"))}`,
      'echo "mise ERROR No version is set for shim: $(basename "$0")" >&2',
      "exit 1",
    ].join("\n")
  );
}

/** A mise shim of name in dir: a link named for it to mise. */
function shim(dir: string, name: string, mise: string): string {
  mkdirSync(dir, { recursive: true });
  const path = join(dir, name);
  symlinkSync(mise, path);
  return path;
}

/** Runs body in bash with lib/host-tools.sh sourced, under path as PATH and home as HOME. */
function sourced(body: string, path: string, home: string) {
  const run = Bun.spawnSync([bash, "-c", `set -euo pipefail\n. ${JSON.stringify(lib)}\n${body}`], {
    env: { PATH: path, HOME: home },
    stdout: "pipe",
    stderr: "pipe",
  });
  return { code: run.exitCode, stdout: run.stdout.toString(), stderr: run.stderr.toString() };
}

const systemPath = process.env.PATH ?? "";

describe("host_tool", () => {
  test("a mise shim first on PATH is replaced by the program its mise names", () => {
    const dir = directories();
    const real = script(join(dir, "installs", "tmux"), "echo real tmux");
    const mise = standInMise(dir, { tmux: real });
    shim(join(dir, "shims"), "tmux", mise);
    expect(sourced("host_tool tmux", `${join(dir, "shims")}:${systemPath}`, dir)).toEqual({
      code: 0,
      stdout: `${real}\n`,
      stderr: "",
    });
    expect(existsSync(join(dir, "shim-ran"))).toBe(false);
  });

  test("a shim whose mise names nothing gives way to the next one on PATH", () => {
    const dir = directories();
    const mise = standInMise(dir, {});
    shim(join(dir, "shims"), "tmux", mise);
    const next = script(join(dir, "next", "tmux"), "echo next tmux");
    const path = `${join(dir, "shims")}:${join(dir, "next")}:${systemPath}`;
    expect(sourced("host_tool tmux", path, dir)).toEqual({
      code: 0,
      stdout: `${next}\n`,
      stderr: "",
    });
  });

  test("a name with no program of its own on PATH fails naming it", () => {
    const dir = directories();
    const mise = standInMise(dir, {});
    shim(join(dir, "shims"), "no-such-tool", mise);
    const run = sourced("host_tool no-such-tool", `${join(dir, "shims")}:${systemPath}`, dir);
    expect(run.code).not.toBe(0);
    expect(run.stdout).toBe("");
    expect(run.stderr).toContain("no-such-tool");
  });

  test("a stand-in a test puts first on PATH is what runs, since it is no shim", () => {
    const dir = directories();
    const standIn = script(join(dir, "stand-ins", "bun"), 'echo "stand-in bun $*"');
    expect(sourced("host_tool bun", `${join(dir, "stand-ins")}:${systemPath}`, dir)).toEqual({
      code: 0,
      stdout: `${standIn}\n`,
      stderr: "",
    });
  });

  test("a PATH entry through a link and .. names the program the shell runs there", () => {
    const dir = directories();
    const name = "host-tools-parent-probe";
    const physical = script(join(dir, "elsewhere", "bin", name), 'echo "physical parent"');
    script(join(dir, "bin", name), 'echo "textual parent"');
    mkdirSync(join(dir, "elsewhere", "sub"));
    symlinkSync(join(dir, "elsewhere", "sub"), join(dir, "link"));
    // Spelled out, since join would fold the .. by its text.
    const entry = `${join(dir, "link")}/../bin`;
    expect(sourced(`host_tool ${name}\n${name}`, `${entry}:${systemPath}`, dir)).toEqual({
      code: 0,
      stdout: `${physical}\nphysical parent\n`,
      stderr: "",
    });
  });

  test("a path to a mise shim is replaced by what its mise names for the base name", () => {
    const dir = directories();
    const real = script(join(dir, "installs", "tmux"), "echo real tmux");
    const mise = standInMise(dir, { tmux: real });
    const named = shim(join(dir, "shims"), "tmux", mise);
    expect(sourced(`host_tool ${JSON.stringify(named)}`, systemPath, dir)).toEqual({
      code: 0,
      stdout: `${real}\n`,
      stderr: "",
    });
    expect(existsSync(join(dir, "shim-ran"))).toBe(false);
  });

  test("a path to a program of its own is that path", () => {
    const dir = directories();
    const standIn = script(join(dir, "stand-ins", "bun"), 'echo "stand-in bun $*"');
    expect(sourced(`host_tool ${JSON.stringify(standIn)}`, systemPath, dir)).toEqual({
      code: 0,
      stdout: `${standIn}\n`,
      stderr: "",
    });
  });

  test("a relative path to a program of its own is taken against the working directory", () => {
    const dir = directories();
    const standIn = script(join(dir, "stand-ins", "bun"), 'echo "stand-in bun $*"');
    const run = sourced(`cd ${JSON.stringify(dir)}\nhost_tool ./stand-ins/bun`, systemPath, dir);
    expect(run).toEqual({ code: 0, stdout: `${realpathSync(standIn)}\n`, stderr: "" });
  });

  test("a path to no file fails naming it", () => {
    const dir = directories();
    const missing = join(dir, "nowhere", "tmux");
    const run = sourced(`host_tool ${JSON.stringify(missing)}`, systemPath, dir);
    expect(run.code).not.toBe(0);
    expect(run.stdout).toBe("");
    expect(run.stderr).toContain(missing);
  });

  test("a path to a shim whose mise names nothing fails naming it, and walks no PATH", () => {
    const dir = directories();
    const mise = standInMise(dir, {});
    const named = shim(join(dir, "shims"), "tmux", mise);
    script(join(dir, "next", "tmux"), "echo next tmux");
    const path = `${join(dir, "next")}:${systemPath}`;
    const run = sourced(`host_tool ${JSON.stringify(named)}`, path, dir);
    expect(run.code).not.toBe(0);
    expect(run.stdout).toBe("");
    expect(run.stderr).toContain(named);
    expect(existsSync(join(dir, "shim-ran"))).toBe(false);
  });

  test("a shim whose mise answers with another shim fails naming it, and runs neither", () => {
    const dir = directories();
    const name = "host-tools-shim-answer-probe";
    const mise = standInMise(dir, { [name]: join(dir, "answers", name) });
    shim(join(dir, "answers"), name, mise);
    shim(join(dir, "shims"), name, mise);
    const run = sourced(`host_tool ${name}`, `${join(dir, "shims")}:${systemPath}`, dir);
    expect(run.code).not.toBe(0);
    expect(run.stdout).toBe("");
    expect(run.stderr).toContain(name);
    expect(existsSync(join(dir, "shim-ran"))).toBe(false);
  });
});

/** A host_tools row's own programs: a bun in <dir>/bin, a tmux shim in <dir>/shims whose stand-in
 *  mise names the row's own tmux, and the directory the row links into. */
function linkRig() {
  const dir = directories();
  const bun = script(join(dir, "bin", "bun"), 'echo "stand-in bun"');
  const real = script(join(dir, "installs", "tmux"), "echo real tmux");
  shim(join(dir, "shims"), "tmux", standInMise(dir, { tmux: real }));
  return { dir, bun, real, dest: join(dir, "host-bin") };
}

describe("host_tools", () => {
  test("links each name in the directory to the program itself and prints the directory", () => {
    const { dir, bun, real, dest } = linkRig();
    const run = sourced(
      `host_tools ${JSON.stringify(dest)} bun tmux`,
      `${join(dir, "bin")}:${join(dir, "shims")}:${systemPath}`,
      dir
    );
    expect(run).toEqual({ code: 0, stdout: `${dest}\n`, stderr: "" });
    expect(readlinkSync(join(dest, "bun"))).toBe(bun);
    expect(readlinkSync(join(dest, "tmux"))).toBe(real);
  });

  test("a second run into the directory while it leads PATH links each name to the program", () => {
    const { dir, bun, real, dest } = linkRig();
    const link = `host_tools ${JSON.stringify(dest)} bun tmux`;
    const path = `${dest}:${join(dir, "bin")}:${join(dir, "shims")}:${systemPath}`;
    expect(sourced(`${link}\n${link}\nbun\ntmux`, path, dir)).toEqual({
      code: 0,
      stdout: `${dest}\n${dest}\nstand-in bun\nreal tmux\n`,
      stderr: "",
    });
    expect(readlinkSync(join(dest, "bun"))).toBe(bun);
    expect(readlinkSync(join(dest, "tmux"))).toBe(real);
  });

  test("a second run passes over a link into the directory and a mise answer inside it", () => {
    const { dir, bun, real, dest } = linkRig();
    mkdirSync(join(dir, "aliases"));
    symlinkSync(join(dest, "bun"), join(dir, "aliases", "bun"));
    const innerMise = standInMise(join(dir, "inner"), { tmux: join(dest, "tmux") });
    shim(join(dir, "inner-shims"), "tmux", innerMise);
    const link = `host_tools ${JSON.stringify(dest)} bun tmux`;
    const path = [
      dest,
      join(dir, "aliases"),
      join(dir, "bin"),
      join(dir, "inner-shims"),
      join(dir, "shims"),
      systemPath,
    ].join(":");
    expect(sourced(`${link}\n${link}\nbun\ntmux`, path, dir)).toEqual({
      code: 0,
      stdout: `${dest}\n${dest}\nstand-in bun\nreal tmux\n`,
      stderr: "",
    });
    expect(readlinkSync(join(dest, "bun"))).toBe(bun);
    expect(readlinkSync(join(dest, "tmux"))).toBe(real);
  });

  test("a directory in the place of a name's link fails naming it, and gets no link inside", () => {
    const dir = directories();
    script(join(dir, "bin", "bun"), 'echo "stand-in bun"');
    const dest = join(dir, "host-bin");
    mkdirSync(join(dest, "bun"), { recursive: true });
    const run = sourced(
      `host_tools ${JSON.stringify(dest)} bun`,
      `${join(dir, "bin")}:${systemPath}`,
      dir
    );
    expect(run.code).not.toBe(0);
    expect(run.stdout).toBe("");
    expect(run.stderr).toContain(join(dest, "bun"));
    expect(readdirSync(join(dest, "bun"))).toEqual([]);
  });

  test("a name that holds a / fails naming it, and links nothing", () => {
    const dir = directories();
    script(join(dir, "bun"), 'echo "stand-in bun"');
    const dest = join(dir, "host-bin");
    const run = sourced(
      `cd ${JSON.stringify(dir)}\nhost_tools ${JSON.stringify(dest)} ./bun`,
      systemPath,
      dir
    );
    expect(run.code).not.toBe(0);
    expect(run.stdout).toBe("");
    expect(run.stderr).toContain("./bun");
    expect(existsSync(join(dest, "bun"))).toBe(false);
  });

  test("a bare name on a relative PATH stays executable after cwd and HOME change", () => {
    const dir = directories();
    const name = "host-tools-relative-path-probe";
    const program = script(join(dir, "relative-bin", name), 'echo "relative PATH probe $HOME"');
    const absolute = realpathSync(program);
    const dest = join(dir, "host-bin");
    const linked = sourced(
      `cd ${JSON.stringify(dir)}\nhost_tool ${name}\nhost_tools ${JSON.stringify(dest)} ${name}`,
      `relative-bin:${systemPath}`,
      dir
    );
    expect(linked.code).toBe(0);
    const otherCwd = join(dir, "other-cwd");
    const otherHome = join(dir, "other-home");
    mkdirSync(otherCwd);
    mkdirSync(otherHome);
    const run = Bun.spawnSync([bash, "-c", `exec ${JSON.stringify(join(dest, name))}`], {
      cwd: otherCwd,
      env: { PATH: systemPath, HOME: otherHome },
      stdout: "pipe",
      stderr: "pipe",
    });
    expect(run.exitCode).toBe(0);
    expect(run.stdout.toString()).toBe(`relative PATH probe ${otherHome}\n`);
    expect(run.stderr.toString()).toBe("");
    expect(linked).toEqual({ code: 0, stdout: `${absolute}\n${dest}\n`, stderr: "" });
    expect(readlinkSync(join(dest, name))).toBe(absolute);
  });

  test("a linked program runs under another HOME, where its shim refused", () => {
    const dir = directories();
    const real = script(join(dir, "installs", "tmux"), 'echo "real tmux $HOME"');
    const mise = standInMise(dir, { tmux: real });
    shim(join(dir, "shims"), "tmux", mise);
    const dest = join(dir, "host-bin");
    expect(
      sourced(`host_tools ${JSON.stringify(dest)} tmux`, `${join(dir, "shims")}:${systemPath}`, dir)
        .code
    ).toBe(0);
    const other = join(dir, "other-home");
    const run = Bun.spawnSync(["tmux"], {
      env: { PATH: `${dest}:${join(dir, "shims")}:${systemPath}`, HOME: other },
      stdout: "pipe",
      stderr: "pipe",
    });
    expect(run.stdout.toString()).toBe(`real tmux ${other}\n`);
    expect(existsSync(join(dir, "shim-ran"))).toBe(false);
  });

  test("stops at a name it cannot resolve, naming it, and prints no directory", () => {
    const dir = directories();
    const dest = join(dir, "host-bin");
    const run = sourced(`host_tools ${JSON.stringify(dest)} no-such-tool`, systemPath, dir);
    expect(run.code).not.toBe(0);
    expect(run.stdout).toBe("");
    expect(run.stderr).toContain("no-such-tool");
    expect(existsSync(join(dest, "no-such-tool"))).toBe(false);
  });
});
