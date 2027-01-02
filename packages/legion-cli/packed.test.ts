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
const pluginRoot = "${CLAUDE_PLUGIN_ROOT}/";

function claudeMembers(): string[] {
  const rows = JSON.parse(readFileSync(join(source, "packages/pi-shared/src/role-skills.json"), "utf8")) as Record<string, object>;
  const roles = Object.entries(rows)
    .filter(([row]) => row !== "//")
    .flatMap(([row, sources]) => Object.keys(sources).map((name) => `legion/roles/${row}/${name}/.claude-plugin/plugin.json`));
  const mcp = JSON.parse(readFileSync(join(source, "packages/claude-envoy/.mcp.json"), "utf8")) as {
    mcpServers: Record<string, { args: string[] }>;
  };
  const servers = Object.values(mcp.mcpServers).flatMap(({ args }) =>
    args.filter((arg) => arg.startsWith(pluginRoot)).map((arg) => arg.slice(pluginRoot.length))
  );
  return [...servers, codexRoleEntry(), ...roles];
}

function codexRoleEntry(): string {
  const daemon = readFileSync(join(source, "packages/daemon/internal/runtime/codex.go"), "utf8");
  const entries = [...daemon.matchAll(/^\s*CodexRoleEntry\s*=\s*"([^"\n]+)"\s*$/gmu)].map(([, entry]) => entry);
  if (entries.length !== 1) {
    throw new Error(`packages/daemon/internal/runtime/codex.go: want one CodexRoleEntry constant, found ${entries.length}`);
  }
  return entries[0]!;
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
  ...members.map((member) => ({ host: "claude", situation: `no ${member}`, named: [], omitted: member, status: 1, message: member })),
];

async function put(path: string, text: string, mode?: number) {
  await mkdir(dirname(path), { recursive: true });
  await writeFile(path, text, { mode });
}

test("the Claude Code plugin's members hold its channel server and its role plugins", () => {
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

const typescriptDispatch = ".github/scripts/release-check-packed-dispatch.sh";

test.each([
  { situation: "a TypeScript dispatch", extra: ["dist/dispatch.js"], status: 1, message: "holds package/dist/dispatch.js, the TypeScript dispatch, which the Legion CLI launcher at bin/dispatch replaces" },
  { situation: "only the launcher", extra: [], status: 0, message: "" },
  { situation: "a dispatch.js in another directory", extra: ["lib/dist/dispatch.js"], status: 0, message: "" },
])("the carrier pack check with $situation", async ({ situation, extra, status, message }) => {
  const scratch = join(scratchRoot, `dispatch-${situation}`);
  const pack = join(scratch, "build");
  for (const member of ["package.json", "bin/dispatch", "bin/legion-cli.json", "dist/extension.js", ...extra])
    await put(join(pack, "package", member), "");
  const tarball = join(scratch, "fixture.tgz");
  expect(Bun.spawnSync(["tar", "-czf", tarball, "-C", pack, "package"]).exitCode).toBe(0);
  const child = Bun.spawnSync(["bash", join(source, typescriptDispatch), tarball], { cwd: scratch });
  const output = `${child.stdout.toString()}${child.stderr.toString()}`;
  expect({ exitCode: child.exitCode, refused: message !== "" && output.includes(message) }).toEqual({
    exitCode: status,
    refused: message !== "",
  });
});
