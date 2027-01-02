import { expect, test } from "bun:test";
import {
  cpSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  renameSync,
  statSync,
  symlinkSync,
} from "node:fs";
import { join, resolve } from "node:path";
import { hostAbiPointerFilename, startHostAbiServer } from "@legion/host-abi";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js";

const source = resolve(import.meta.dir, "..");
const repo = resolve(source, "../..");
const work = temporaryDirectory("codex-dispatch-pack");

test("an unpacked Codex plugin supplies the terminal command, hooks, skills and one Dispatch tool", async () => {
  const root = join(work, "source");
  const plugin = join(root, "plugins/codex-dispatch");
  const home = join(work, "home");
  mkdirSync(home);
  mkdirSync(join(plugin, "skills"), { recursive: true });
  await Bun.write(
    join(root, "package.json"),
    JSON.stringify({ private: true, workspaces: ["packages/*", "plugins/*"] })
  );
  symlinkSync(join(repo, "plugins/host-abi"), join(root, "plugins/host-abi"), "dir");
  for (const path of [
    ".codex-plugin",
    "bin",
    "hooks",
    "package.json",
    "README.md",
    "skills/.gitkeep",
    "src",
  ]) {
    cpSync(join(source, path), join(plugin, path), { recursive: true, dereference: true });
  }
  for (const path of ["scripts", "packages", "node_modules"]) {
    symlinkSync(join(repo, path), join(root, path), "dir");
  }
  if (existsSync(join(source, "node_modules")))
    symlinkSync(join(source, "node_modules"), join(plugin, "node_modules"), "dir");
  const env = {
    HOME: home,
    PATH: process.env["PATH"] ?? "",
    BUN_CONFIG_REGISTRY: "http://127.0.0.1:9",
  };
  function run(args: string[], cwd = plugin, exit = 0) {
    const result = Bun.spawnSync(args, { cwd, env, stderr: "pipe", stdout: "pipe" });
    expect({
      args,
      exit: result.exitCode,
      error: result.exitCode === exit ? "" : result.stderr.toString(),
    }).toEqual({ args, exit, error: "" });
    return result.stdout.toString();
  }
  run([process.execPath, "run", "build"]);
  run([process.execPath, "pm", "pack", "--destination", work]);
  const archives = readdirSync(work).filter((f) => f.endsWith(".tgz"));
  expect(archives).toHaveLength(1);
  const [archive] = archives;
  if (!archive) throw new Error("bun pm pack made no archive");
  run(["tar", "xzf", join(work, archive), "-C", work]);
  const installed = join(work, "package");
  const bin = join(installed, "bin/dispatch");
  expect(statSync(bin).mode & 0o111).toBe(0o111);
  expect(run([bin, "--help"], home)).toContain("Usage: dispatch ");
  for (const file of ["dispatch-hook.js", "session-hook.js", "dispatch-server.js", "dispatch.js"]) {
    expect(statSync(join(installed, "dist", file)).isFile()).toBe(true);
  }
  const expected = [
    "asd-ste100",
    "asking-well",
    "dispatch-decision-support",
    "dispatch-first",
    "dispatch-writing-specs",
    "plain-words",
    "spec-statement-review",
    "using-dispatch",
  ];
  const skills = join(installed, "skills");
  expect(readdirSync(skills).sort()).toEqual(expected);
  for (const skill of expected) {
    expect(readFileSync(join(skills, skill, "SKILL.md"))).toEqual(
      readFileSync(join(repo, "skills", skill, "SKILL.md"))
    );
  }
  const manifest = await Bun.file(join(installed, ".codex-plugin/plugin.json")).json();
  const pkg = await Bun.file(join(installed, "package.json")).json();
  expect(manifest.version).toBe(pkg.version);
  const entry = manifest.mcpServers.dispatch;
  const unpaired = Bun.spawn([entry.command, ...entry.args], {
    cwd: resolve(installed, entry.cwd),
    env,
    stdin: "pipe",
    stdout: "pipe",
    stderr: "pipe",
  });
  const error = new Response(unpaired.stderr).text();
  expect(await unpaired.exited).toBe(1);
  expect(await error).toContain(
    "Dispatch requires @sjawhar/codex-envoy to be installed and running"
  );
  expect(await new Response(unpaired.stdout).text()).toBe("");
  const data = join(home, "dispatch");
  mkdirSync(data);
  const host = await startHostAbiServer({
    hostPid: process.pid,
    pointerFile: join(home, "envoy", hostAbiPointerFilename(process.pid)),
  });
  const client = new Client({ name: "pack-test", version: "1" });
  try {
    await client.connect(
      new StdioClientTransport({
        command: entry.command,
        args: entry.args,
        cwd: resolve(installed, entry.cwd),
        env: { ...env, PLUGIN_DATA: data },
        stderr: "pipe",
      })
    );
    expect(client.getServerVersion()).toEqual({ name: "codex-dispatch", version: pkg.version });
    expect((await client.listTools()).tools.map((tool) => tool.name)).toEqual(["dispatch"]);
    const denied = await client.callTool({
      name: "dispatch",
      arguments: { args: ["whoami"] },
      _meta: { threadId: "unregistered" },
    });
    expect(denied.isError).toBe(true);
    expect(JSON.stringify(denied.content)).toContain("@sjawhar/codex-envoy");
  } finally {
    try {
      await client.close();
    } finally {
      await host.stop();
    }
  }
  renameSync(join(installed, "dist/dispatch.js"), join(work, "missing.js"));
  run([bin, "--help"], home, 2);
});
