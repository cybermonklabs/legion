import { expect, test } from "bun:test";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { chmod, copyFile, mkdir, writeFile } from "node:fs/promises";
import { dirname, join, resolve } from "node:path";

const source = join(import.meta.dir, "..", "..");
const scratchRoot = temporaryDirectory("legion-cli-packed");
const version = "1.2.3";
const roles = ["architect", "planner", "implementer", "tester", "reviewer", "merger", "controller"];
const rolePlugins = ["legion", "superpowers", "compound-engineering"];
const cases = [
  { host: "claude", situation: "an empty list", named: [], status: 0, message: "" },
  { host: "codex", situation: "an empty list", named: [], status: 0, message: "" },
  { host: "claude", situation: "its plugin named and not carried", named: ["claude-envoy"], status: 1, message: "claude-envoy: the release list names it" },
  { host: "codex", situation: "its plugin named and not carried", named: ["codex-envoy"], status: 1, message: "codex-envoy: the release list names it" },
  { host: "claude", situation: "only the other plugin named", named: ["codex-envoy"], status: 0, message: "" },
  { host: "codex", situation: "only the other plugin named", named: ["claude-envoy"], status: 0, message: "" },
  { host: "codex", situation: "a missing dispatch", named: [], status: 1, message: "bin/dispatch" },
  { host: "claude", situation: "a missing bundle", named: [], status: 1, message: "dist/envoy-channel.js" },
];

test.each(cases)(
  "$host pack check with $situation",
  async ({ host, situation, named, status, message }) => {
    const scratch = join(scratchRoot, `${host}-${situation}`);
    const plugin = `${host}-envoy`;
    const checker = `.github/scripts/release-${plugin}-check-packed.sh`;
    const archiveDir = host === "claude" ? "packages/claude-envoy" : "codex-envoy-tarball";
    const pack = join(scratch, "build");
    async function put(path: string, text: string, mode?: number) {
      await mkdir(dirname(path), { recursive: true });
      await writeFile(path, text, { mode });
    }
    for (const path of [
      checker,
      ".github/scripts/repo-paths.sh",
      "packages/legion-cli/launcher.js",
    ]) {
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
    await put(
      join(scratch, "packages/claude-envoy/scripts/check-packed-skills.sh"),
      "#!/bin/sh\nexit 0\n",
      0o755
    );
    await put(
      join(pack, "package", "package.json"),
      JSON.stringify({
        version,
        repository: { url: "https://github.com/example/fixture" },
        ...(host === "codex" && { bin: { dispatch: "bin/dispatch" } }),
      })
    );
    const manifests = host === "claude" ? [".claude-plugin", ".omp-plugin"] : [".codex-plugin"];
    for (const name of manifests)
      await put(join(pack, "package", name, "plugin.json"), JSON.stringify({ version }));
    if (situation !== "a missing bundle")
      await put(join(pack, "package/dist/envoy-channel.js"), "");
    if (host === "claude") {
      await put(join(pack, "package/legion/codex-role-server.js"), "");
      for (const role of roles) {
        for (const plugin of rolePlugins)
          await put(
            join(pack, "package/legion/roles", role, plugin, ".claude-plugin/plugin.json"),
            "{}"
          );
      }
    } else {
      await put(join(pack, "package/dist/dispatch.js"), "");
      await put(join(pack, "package/hooks/hooks.json"), "{}");
      if (situation !== "a missing dispatch")
        await put(join(pack, "package/bin/dispatch"), "#!/bin/sh\n", 0o755);
    }
    await mkdir(join(scratch, archiveDir), { recursive: true });
    expect(
      Bun.spawnSync([
        "tar",
        "-czf",
        join(scratch, archiveDir, "fixture.tgz"),
        "-C",
        pack,
        "package",
      ]).exitCode
    ).toBe(0);
    const runfile = process.env.BUN_RUNNER_RUNFILE_ONLY_LEGION_CLI_RELEASE;
    const binDirectory = runfile ? dirname(resolve(process.env.TEST_SRCDIR!, runfile)) : "";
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
