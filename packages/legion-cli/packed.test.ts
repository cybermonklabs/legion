import { expect, test } from "bun:test";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { readFileSync } from "node:fs";
import { chmod, copyFile, mkdir, writeFile } from "node:fs/promises";
import { dirname, join, resolve } from "node:path";

const source = join(import.meta.dir, "..", "..");
const scratchRoot = temporaryDirectory("legion-cli-packed");
const version = "1.2.3";
const runfile = process.env.BUN_RUNNER_RUNFILE_ONLY_LEGION_CLI_RELEASE;
const binDirectory = runfile ? dirname(resolve(process.env.TEST_SRCDIR!, runfile)) : "";
const claudeChecker = ".github/scripts/release-claude-envoy-check-packed.sh";

function claudeMembers(): string[] {
  const text = readFileSync(join(source, claudeChecker), "utf8");
  const list = /\nfor member in ([^;]*); do\n/.exec(text)?.[1];
  expect(list).toBeDefined();
  const expanded = Bun.spawnSync(["bash", "-c", `printf '%s\\n' ${list}`]);
  expect(expanded.exitCode).toBe(0);
  return expanded.stdout
    .toString()
    .split("\n")
    .filter((member) => member !== "")
    .map((member) => member.replace(/^package\//, ""));
}

const members = claudeMembers();
const roleMember = members.find((member) => member.startsWith("legion/roles/")) ?? "";
const cases = [
  { host: "claude", situation: "an empty list", named: [], omitted: "", status: 0, message: "" },
  { host: "codex", situation: "an empty list", named: [], omitted: "", status: 0, message: "" },
  { host: "claude", situation: "its plugin named and not carried", named: ["claude-envoy"], omitted: "", status: 1, message: "claude-envoy: the release list names it" },
  { host: "codex", situation: "its plugin named and not carried", named: ["codex-envoy"], omitted: "", status: 1, message: "codex-envoy: the release list names it" },
  { host: "claude", situation: "only the other plugin named", named: ["codex-envoy"], omitted: "", status: 0, message: "" },
  { host: "codex", situation: "only the other plugin named", named: ["claude-envoy"], omitted: "", status: 0, message: "" },
  { host: "codex", situation: "a missing dispatch", named: [], omitted: "", status: 1, message: "bin/dispatch" },
  { host: "claude", situation: "a missing bundle", named: [], omitted: "dist/envoy-channel.js", status: 1, message: "dist/envoy-channel.js" },
  { host: "claude", situation: "a missing role plugin", named: [], omitted: roleMember, status: 1, message: roleMember },
];

async function put(path: string, text: string, mode?: number) {
  await mkdir(dirname(path), { recursive: true });
  await writeFile(path, text, { mode });
}

test("the Claude Code check names role plugins among its members", () => {
  expect(members).toContain("dist/envoy-channel.js");
  expect(roleMember).toMatch(/^legion\/roles\/[^/]+\/[^/]+\/\.claude-plugin\/plugin\.json$/);
});

test.each(cases)(
  "$host pack check with $situation",
  async ({ host, situation, named, omitted, status, message }) => {
    const scratch = join(scratchRoot, `${host}-${situation}`);
    const checker = `.github/scripts/release-${host}-envoy-check-packed.sh`;
    for (const path of [checker, ".github/scripts/repo-paths.sh", "packages/legion-cli/launcher.js"]) {
      const target = join(scratch, path);
      await mkdir(dirname(target), { recursive: true });
      await copyFile(join(source, path), target);
      await chmod(target, 0o755);
    }
    await put(
      join(scratch, ".github", "legion-cli.json"),
      JSON.stringify({
        binaries: named.length
          ? { "example-cli": { package: "fixture/cli", stamp: "fixture.tag", plugins: named, image: false, floating: true } }
          : {},
        targets: { "linux/amd64": "ubuntu-24.04" },
      })
    );
    await put(join(scratch, "packages/claude-envoy/scripts/check-packed-skills.sh"), "#!/bin/sh\nexit 0\n", 0o755);
    const repository = { url: "https://github.com/example/fixture" };
    if (host === "claude") {
      const manifest = await Bun.file(join(source, "packages/claude-envoy/package.json")).json();
      const packageDir = join(scratch, "claude-envoy");
      await put(join(packageDir, "package.json"), JSON.stringify({ name: manifest.name, version, repository, files: manifest.files }));
      for (const name of [".claude-plugin", ".omp-plugin"])
        await put(join(packageDir, name, "plugin.json"), JSON.stringify({ version }));
      for (const member of members)
        if (member !== omitted) await put(join(packageDir, member), member.endsWith(".json") ? "{}" : "");
      const destination = join(scratch, "packages/claude-envoy");
      await mkdir(destination, { recursive: true });
      const packed = Bun.spawnSync([process.execPath, "pm", "pack", "--ignore-scripts", "--quiet", "--destination", destination], {
        cwd: packageDir,
      });
      expect(packed.exitCode, packed.stderr.toString()).toBe(0);
    } else {
      const pack = join(scratch, "build");
      await put(join(pack, "package/package.json"), JSON.stringify({ version, repository, bin: { dispatch: "bin/dispatch" } }));
      await put(join(pack, "package/.codex-plugin/plugin.json"), JSON.stringify({ version }));
      await put(join(pack, "package/dist/envoy-channel.js"), "");
      await put(join(pack, "package/dist/dispatch.js"), "");
      await put(join(pack, "package/hooks/hooks.json"), "{}");
      if (situation !== "a missing dispatch") await put(join(pack, "package/bin/dispatch"), "#!/bin/sh\n", 0o755);
      await mkdir(join(scratch, "codex-envoy-tarball"), { recursive: true });
      expect(Bun.spawnSync(["tar", "-czf", join(scratch, "codex-envoy-tarball/fixture.tgz"), "-C", pack, "package"]).exitCode).toBe(0);
    }
    const child = Bun.spawn(["bash", checker], {
      cwd: scratch,
      stdout: "pipe",
      stderr: "pipe",
      env: {
        ...process.env,
        PATH: binDirectory ? `${binDirectory}:${process.env.PATH ?? ""}` : process.env.PATH,
        GITHUB_REPOSITORY: "example/fixture",
        RUNNER_TEMP: scratch,
        VERSION: version,
      },
    });
    const [exitCode, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    expect(exitCode, `${stdout}${stderr}`).toBe(status);
    if (message !== "") expect(`${stdout}${stderr}`).toContain(message);
  }
);
