#!/usr/bin/env bun
import { spawn } from "node:child_process";
import { constants } from "node:fs";
import { access, mkdir, mkdtemp, rename, rm, stat } from "node:fs/promises";
import { homedir } from "node:os";
import { basename, dirname, join } from "node:path";

const launcherPath = import.meta.path;
const name = basename(launcherPath);
const platform = `${process.platform}-${process.arch}`;
const packageName = `@sjawhar/legion-cli-${platform}`;

// Look for the platform package as Node resolves a module, without asking Bun to resolve it: with
// no node_modules above the session's directory, Bun would auto-install it from the npm registry.
async function installedBinary(version) {
  let manifest;
  for (let directory = dirname(launcherPath); ; directory = dirname(directory)) {
    if (basename(directory) !== "node_modules") {
      const candidate = join(directory, "node_modules", packageName, "package.json");
      if (await Bun.file(candidate).exists()) {
        manifest = candidate;
        break;
      }
    }
    if (dirname(directory) === directory) return undefined;
  }
  if (version !== undefined && (await Bun.file(manifest).json()).version !== version) return undefined;
  const binary = join(dirname(manifest), "bin", name);
  return (await executable(binary)) ? binary : undefined;
}

async function readStamp() {
  let stamp;
  try {
    stamp = await Bun.file(join(dirname(launcherPath), "legion-cli.json")).json();
  } catch (error) {
    if (error.code === "ENOENT" || error instanceof SyntaxError) return {};
    throw error;
  }
  const version = stamp?.version;
  if (typeof version !== "string" || !/^\d+\.\d+\.\d+(?:[-+][\w.+-]+)?$/.test(version)) return {};
  return { version, asset: stamp?.assets?.[platform] };
}

function releaseAsset({ version, asset }) {
  if (version === undefined) return undefined;
  if (typeof asset?.sha256 !== "string" || !/^[a-f0-9]{64}$/i.test(asset.sha256)) return undefined;
  const url = typeof asset.url === "string" ? URL.parse(asset.url) : null;
  if (url?.protocol !== "https:" && url?.protocol !== "http:") return undefined;
  return { version, url, sha256: asset.sha256.toLowerCase() };
}

async function executable(path) {
  try {
    if (!(await stat(path)).isFile()) return false;
    await access(path, constants.X_OK);
    return true;
  } catch (error) {
    if (error.code === "ENOENT" || error.code === "EACCES") return false;
    throw error;
  }
}

async function cachedBinary({ version, url, sha256 }) {
  const cacheHome = process.env.XDG_CACHE_HOME || join(homedir(), ".cache");
  const directory = join(cacheHome, "legion-cli", version, platform);
  const binary = join(directory, "bin", name);
  if (await executable(binary)) return binary;

  await mkdir(dirname(directory), { recursive: true, mode: 0o700 });
  const staging = await mkdtemp(`${directory}.`);
  try {
    const archive = join(staging, "release.tar.gz");
    const response = await fetch(url);
    if (!response.ok) throw new Error(`download failed with HTTP ${response.status} for ${url}`);
    await Bun.write(archive, response);
    const hash = new Bun.CryptoHasher("sha256");
    for await (const chunk of Bun.file(archive).stream()) hash.update(chunk);
    if (hash.digest("hex") !== sha256) throw new Error(`SHA-256 checksum mismatch for ${url}`);

    const tar = Bun.spawn(["tar", "-xzf", archive, "-C", staging], { stderr: "pipe" });
    const [code, stderr] = await Promise.all([tar.exited, new Response(tar.stderr).text()]);
    if (code !== 0) throw new Error(`could not extract ${url}: ${stderr.trim()}`);
    const unpacked = join(staging, "legion-cli");
    if (!(await executable(join(unpacked, "bin", name)))) {
      throw new Error(`the archive at ${url} has no executable bin/${name}`);
    }
    try {
      await rename(unpacked, directory);
    } catch (error) {
      if (error.code !== "EEXIST" && error.code !== "ENOTEMPTY") throw error;
      if (await executable(binary)) return binary;
      // An earlier run left this directory without its binary: move it aside and install once more.
      await rename(directory, join(staging, "stale")).catch((moveError) => {
        if (moveError.code !== "ENOENT") throw moveError;
      });
      try {
        await rename(unpacked, directory);
      } catch (retryError) {
        const occupied = retryError.code === "EEXIST" || retryError.code === "ENOTEMPTY";
        if (occupied && (await executable(binary))) return binary;
        throw retryError;
      }
    }
    console.error(`${name}: cached Legion CLI ${version} in ${directory}`);
    return binary;
  } finally {
    await rm(staging, { recursive: true, force: true });
  }
}

async function run(binary) {
  const child = spawn(binary, process.argv.slice(2), { stdio: "inherit" });
  const signals = ["SIGINT", "SIGTERM", "SIGHUP"];
  const forward = (signal) => child.kill(signal);
  for (const signal of signals) process.on(signal, forward);
  const { promise, resolve, reject } = Promise.withResolvers();
  child.once("error", reject);
  child.once("exit", (code, signal) => resolve({ code, signal }));
  try {
    return await promise;
  } finally {
    for (const signal of signals) process.off(signal, forward);
  }
}

try {
  const stamp = await readStamp();
  let binary = await installedBinary(stamp.version);
  if (binary === undefined) {
    const asset = releaseAsset(stamp);
    if (asset === undefined) {
      const wanted = stamp.version === undefined ? packageName : `${packageName}@${stamp.version}`;
      console.error(`${name}: ${wanted} is missing; install ${wanted} alongside the plugin.`);
      process.exit(127);
    }
    binary = await cachedBinary(asset);
  }
  const { code, signal } = await run(binary);
  if (signal) process.kill(process.pid, signal);
  else process.exitCode = code;
} catch (error) {
  console.error(`${name}: ${error.message}`);
  process.exitCode = 1;
}
