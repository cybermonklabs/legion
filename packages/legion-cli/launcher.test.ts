import { beforeAll, beforeEach, expect, test } from "bun:test";
import { temporaryDirectories, temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { spawn } from "node:child_process";
import {
  chmod,
  copyFile,
  mkdir,
  readdir,
  readFile,
  rm,
  symlink,
  writeFile,
} from "node:fs/promises";
import { dirname, join, resolve } from "node:path";

const source = join(import.meta.dir, "..", "..");
const producerRepo = temporaryDirectory("legion-cli-producer");
const launcherScratch = temporaryDirectories("legion-cli-launcher");
let platform: string;
let packageName: string;

beforeAll(async () => {
  const repo = producerRepo;
  const list = JSON.parse(await readFile(join(source, ".github/legion-cli.json"), "utf8"));
  list.binaries = {
    envoy: {
      package: "packages/fixture/cmd/envoy",
      stamp: "main.version",
      plugins: [],
      image: false,
      floating: false,
    },
  };
  await mkdir(join(repo, ".github"));
  await writeFile(join(repo, ".github/legion-cli.json"), JSON.stringify(list));
  await mkdir(join(repo, "packages/fixture/cmd/envoy"), { recursive: true });
  await writeFile(
    join(repo, "packages/fixture/go.mod"),
    "module example.com/fixture\n\ngo 1.22\n"
  );
  await writeFile(
    join(repo, "packages/fixture/cmd/envoy/main.go"),
    "package main\n\nfunc main() {}\n"
  );
  await copyFile(join(source, "LICENSE"), join(repo, "LICENSE"));
  const runfile = process.env.BUN_RUNNER_RUNFILE_ONLY_LEGION_CLI_RELEASE;
  const producer = runfile ? resolve(process.env.TEST_SRCDIR!, runfile) : "legion-cli-release";
  const fakeGo = process.env.BUN_RUNNER_RUNFILE_ONLY_LEGION_CLI_GO;
  const env = fakeGo
    ? { ...process.env, PATH: `${dirname(resolve(process.env.TEST_SRCDIR!, fakeGo))}:${process.env.PATH ?? ""}` }
    : process.env;
  const build = Bun.spawnSync(
    [producer, "build", "--version", "", "--out", "out", "--no-notices", "--no-pack"],
    { cwd: repo, env }
  );
  expect(build.exitCode, build.stderr.toString()).toBe(0);
  const names: string[] = [];
  for (const directory of await readdir(join(repo, "out/npm"))) {
    const manifest = JSON.parse(
      await readFile(join(repo, "out/npm", directory, "package.json"), "utf8")
    );
    if (manifest.os.includes(process.platform) && manifest.cpu.includes(process.arch))
      names.push(manifest.name);
  }
  expect(names).toHaveLength(1);
  packageName = names[0];
  platform = packageName.replace("@sjawhar/legion-cli-", "");
});

const version = "0.0.0-test";
const base = join(import.meta.dir, "launcher.js");
let scratch: string;
let plugin: string;
let launcher: string;
let env: NodeJS.ProcessEnv;

beforeEach(async () => {
  scratch = await launcherScratch();
  plugin = join(scratch, "node_modules", "@sjawhar", "fixture-plugin");
  launcher = join(plugin, "bin", "envoy");
  env = {
    PATH: `${dirname(process.execPath)}:${process.env.PATH ?? ""}`,
    HOME: scratch,
    XDG_CACHE_HOME: join(scratch, "cache"),
    LAUNCHER_TEST_VALUE: "from the launcher environment",
    BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
  };
  await mkdir(dirname(launcher), { recursive: true });
});

async function installLauncher() {
  await copyFile(base, launcher);
  await chmod(launcher, 0o755);
}

async function installBinary(root: string, source = 'console.log("envoy 0.0.0-test")') {
  const pkg = join(root, "node_modules", packageName);
  await mkdir(join(pkg, "bin"), { recursive: true });
  await writeFile(join(pkg, "package.json"), JSON.stringify({ name: packageName, version }));
  await writeFile(join(pkg, "bin", "envoy"), `#!/usr/bin/env bun\n${source}\n`, { mode: 0o755 });
}

async function run(path = launcher, args: string[] = [], input = "") {
  const child = Bun.spawn([path, ...args], {
    cwd: scratch,
    env,
    stdin: new TextEncoder().encode(input),
    stdout: "pipe",
    stderr: "pipe",
  });
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  return { code, stdout, stderr };
}

const success = { code: 0, stdout: "envoy 0.0.0-test\n", stderr: "" };

test("uses the command name behind a node_modules/.bin symlink", async () => {
  await installLauncher();
  await installBinary(scratch);
  const link = join(scratch, "node_modules", ".bin", "alias");
  await mkdir(dirname(link));
  await symlink("../@sjawhar/fixture-plugin/bin/envoy", link);
  expect(await run(link)).toEqual(success);
});

test("resolves a hoisted platform package", async () => {
  await installLauncher();
  await installBinary(scratch);
  expect(await run()).toEqual(success);
});

test("resolves a nested platform package beside the plugin's own modules", async () => {
  await installLauncher();
  await installBinary(plugin);
  expect(await run()).toEqual(success);
});

test("passes stdin, arguments and environment through and preserves stdout, stderr and exit code", async () => {
  await installLauncher();
  await installBinary(
    scratch,
    `
console.log(JSON.stringify({ input: await Bun.stdin.text(), args: process.argv.slice(2), value: process.env.LAUNCHER_TEST_VALUE }))
console.error("sent to stderr")
process.exit(23)
`
  );
  expect(await run(launcher, ["--flag", "two words"], "from stdin\n")).toEqual({
    code: 23,
    stdout:
      '{"input":"from stdin\\n","args":["--flag","two words"],"value":"from the launcher environment"}\n',
    stderr: "sent to stderr\n",
  });
});

test.each([
  {
    signal: "SIGTERM",
    exit: 'process.kill(process.pid, "SIGUSR2")',
    code: null,
    resultSignal: "SIGUSR2",
  },
  { signal: "SIGINT", exit: "process.exit(21)", code: 21, resultSignal: null },
  { signal: "SIGHUP", exit: "process.exit(22)", code: 22, resultSignal: null },
])(
  "forwards $signal and ends with the child's status",
  async ({ signal, exit, code, resultSignal }) => {
    await installLauncher();
    await installBinary(
      scratch,
      `
process.on(${JSON.stringify(signal)}, () => {
  console.log("child received ${signal}")
  ${exit}
})
console.log("ready")
await Bun.stdin.text()
`
    );
    const child = spawn(launcher, { cwd: scratch, env, stdio: ["pipe", "pipe", "pipe"] });
    const { promise, resolve, reject } = Promise.withResolvers<{
      code: number | null;
      signal: string | null;
    }>();
    child.once("error", reject);
    child.once("close", (code, signal) => resolve({ code, signal }));
    try {
      let stdout = "";
      let stderr = "";
      child.stdout.setEncoding("utf8").on("data", (data) => {
        stdout += data;
        if (stdout === "ready\n") child.kill(signal as NodeJS.Signals);
      });
      child.stderr.setEncoding("utf8").on("data", (data) => {
        stderr += data;
      });
      const status = await promise;
      expect({ status, stdout, stderr }).toEqual({
        status: { code, signal: resultSignal },
        stdout: `ready\nchild received ${signal}\n`,
        stderr: "",
      });
    } finally {
      child.stdin.end();
      if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL");
    }
  }
);

async function serveAsset({ badChecksum = false, waitForRequests = 1 } = {}) {
  const archiveRoot = join(scratch, "release");
  const bin = join(archiveRoot, "legion-cli", "bin");
  await mkdir(bin, { recursive: true });
  await writeFile(join(bin, "envoy"), '#!/bin/sh\necho "envoy 0.0.0-test"\n', { mode: 0o755 });
  const packed = Bun.spawnSync(["tar", "-czf", "-", "-C", archiveRoot, "legion-cli"]);
  expect(packed.exitCode).toBe(0);
  const sha256 = new Bun.CryptoHasher("sha256").update(packed.stdout).digest("hex");
  const requests: string[] = [];
  const { promise, resolve } = Promise.withResolvers<void>();
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      requests.push(new URL(request.url).pathname);
      if (requests.length >= waitForRequests) resolve();
      await promise;
      return new Response(packed.stdout);
    },
  });
  await writeFile(
    join(plugin, "bin", "legion-cli.json"),
    JSON.stringify({
      version,
      assets: {
        [platform]: {
          url: new URL("/legion-cli.tar.gz", server.url).href,
          sha256: badChecksum ? "0".repeat(64) : sha256,
        },
      },
    })
  );
  const cache = join(scratch, "cache", "legion-cli", version, platform);
  return { server, requests, cache };
}

test("downloads, verifies and extracts once, then runs the cache with the server gone", async () => {
  await installLauncher();
  const { server, requests, cache } = await serveAsset();
  try {
    const result = await run();
    expect({ ...result, stderr: "" }).toEqual(success);
    expect(result.stderr.trim().split("\n")).toHaveLength(1);
    expect(result.stderr).toContain(version);
    expect(result.stderr).toContain(cache);
    expect(requests).toEqual(["/legion-cli.tar.gz"]);
    expect(await readdir(join(cache, "bin"))).toEqual(["envoy"]);
  } finally {
    server.stop(true);
  }
  expect(await run()).toEqual(success);
});

test("exits 1 on the wrong SHA-256 and leaves no downloaded or installed copy", async () => {
  await installLauncher();
  const { server, requests, cache } = await serveAsset({ badChecksum: true });
  try {
    const result = await run();
    expect(result.code).toBe(1);
    expect(result.stdout).toBe("");
    expect(result.stderr).toMatch(/checksum|SHA-?256/i);
    expect(requests).toEqual(["/legion-cli.tar.gz"]);
    expect(await readdir(dirname(cache))).toEqual([]);
  } finally {
    server.stop(true);
  }
});

test("two concurrent first runs both run the binary and leave one complete cache", async () => {
  await installLauncher();
  const { server, requests, cache } = await serveAsset({ waitForRequests: 2 });
  try {
    const results = await Promise.all([run(), run()]);
    expect(results.map((result) => ({ ...result, stderr: "" }))).toEqual([success, success]);
    expect(results.filter((result) => result.stderr.includes(cache))).toHaveLength(1);
    expect(requests).toEqual(["/legion-cli.tar.gz", "/legion-cli.tar.gz"]);
    expect(await readdir(dirname(cache))).toEqual([platform]);
  } finally {
    server.stop(true);
  }
});

test("runs an installed platform package at the stamped version without a download", async () => {
  await installLauncher();
  await installBinary(scratch);
  const { server, requests } = await serveAsset();
  try {
    expect(await run()).toEqual(success);
    expect(requests).toEqual([]);
  } finally {
    server.stop(true);
  }
});

test("takes the release asset over an installed platform package of another version", async () => {
  await installLauncher();
  await installBinary(scratch, 'console.log("the stale package ran")');
  await writeFile(
    join(scratch, "node_modules", packageName, "package.json"),
    JSON.stringify({ name: packageName, version: "0.0.0-stale" })
  );
  const { server, requests } = await serveAsset();
  try {
    const result = await run();
    expect({ ...result, stderr: "" }).toEqual(success);
    expect(requests).toEqual(["/legion-cli.tar.gz"]);
  } finally {
    server.stop(true);
  }
});

test("takes the release asset over an installed platform package that has no binary", async () => {
  await installLauncher();
  await installBinary(scratch);
  await rm(join(scratch, "node_modules", packageName, "bin", "envoy"));
  const { server, requests } = await serveAsset();
  try {
    const result = await run();
    expect({ ...result, stderr: "" }).toEqual(success);
    expect(requests).toEqual(["/legion-cli.tar.gz"]);
  } finally {
    server.stop(true);
  }
});

test("replaces a cache directory that holds no executable binary", async () => {
  await installLauncher();
  const { server, requests, cache } = await serveAsset();
  await mkdir(join(cache, "bin"), { recursive: true });
  await writeFile(join(cache, "bin", "envoy"), "interrupted\n", { mode: 0o644 });
  try {
    const result = await run();
    expect({ ...result, stderr: "" }).toEqual(success);
    expect(requests).toEqual(["/legion-cli.tar.gz"]);
  } finally {
    server.stop(true);
  }
  expect(await readdir(dirname(cache))).toEqual([platform]);
  expect(await run()).toEqual(success);
});

test.each([
  ["runs the release asset", false],
  ["fails on a wrong release checksum", true],
])("a plugin outside node_modules %s and never asks the npm registry", async (_, badChecksum) => {
  // Claude Code and Codex install a plugin with no node_modules above it or the session's
  // directory. Bun would then auto-install a module it cannot resolve, from the npm registry.
  const host = await launcherScratch();
  const bin = join(host, "plugin", "bin");
  await mkdir(bin, { recursive: true });
  const hosted = join(bin, "envoy");
  await copyFile(base, hosted);
  await chmod(hosted, 0o755);
  const registryRequests: string[] = [];
  const registry = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      registryRequests.push(new URL(request.url).pathname);
      return Response.json({ error: "Not found" }, { status: 404 });
    },
  });
  const { server, requests, cache } = await serveAsset({ badChecksum });
  await copyFile(join(plugin, "bin", "legion-cli.json"), join(bin, "legion-cli.json"));
  try {
    const child = Bun.spawn([hosted, "--version"], {
      cwd: host,
      env: {
        ...env,
        BUN_CONFIG_REGISTRY: registry.url.href,
        NPM_CONFIG_REGISTRY: registry.url.href,
        BUN_INSTALL_CACHE_DIR: join(host, "bun-cache"),
      },
      stdout: "pipe",
      stderr: "pipe",
    });
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    if (badChecksum) {
      expect({ code, stdout }).toEqual({ code: 1, stdout: "" });
      expect(stderr).toMatch(/checksum|SHA-?256/i);
      expect(await readdir(dirname(cache))).toEqual([]);
    } else {
      expect({ code, stdout }).toEqual({ code: 0, stdout: success.stdout });
    }
    expect(requests).toEqual(["/legion-cli.tar.gz"]);
    expect(registryRequests).toEqual([]);
  } finally {
    server.stop(true);
    registry.stop(true);
  }
});

test("exits 127 with one install instruction when neither a package nor a stamp is available", async () => {
  await installLauncher();
  const result = await run();
  expect(result.code).toBe(127);
  expect(result.stdout).toBe("");
  expect(result.stderr.trim().split("\n")).toHaveLength(1);
  expect(result.stderr).toContain(packageName);
  expect(result.stderr).toContain("install");
});
