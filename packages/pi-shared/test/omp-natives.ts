import {
  chmod,
  copyFile,
  link,
  lstat,
  mkdir,
  mkdtemp,
  readdir,
  readFile,
  realpath,
  rename,
  rm,
  stat,
  symlink,
  writeFile,
} from "node:fs/promises";
import * as path from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { deadlineFor } from "@legion/test-fixtures/deadline";
import { timeLeft } from "@legion/test-fixtures/wait";

const caches = new Map<string, Promise<string>>();

export async function linkOmpNatives(binary: string, home: string): Promise<void> {
  await linkTree(await nativesCache(binary), path.join(home, ".omp", "natives"));
}

export function nativesCache(binary: string): Promise<string> {
  let cache = caches.get(binary);
  if (cache === undefined) {
    const root = nativesCacheRoot();
    const built = builtCacheRoot();
    cache =
      built === undefined
        ? fillNativesCache(root, binary)
        : takeBuiltCache(built, path.join(root, "built"), binary);
    caches.set(binary, cache);
    cache.catch(() => caches.delete(binary));
  }
  return cache;
}

function nativesCacheRoot(): string {
  const { XDG_CACHE_HOME: xdg } = process.env;
  if (xdg) {
    if (!path.isAbsolute(xdg)) throw new Error(`XDG_CACHE_HOME ${xdg} is relative`);
    return path.join(xdg, "legion", "test-omp-natives");
  }
  const { HOME: home } = process.env;
  if (!home)
    throw new Error("neither XDG_CACHE_HOME nor HOME is set, so the natives have no cache");
  return path.join(home, ".cache", "legion", "test-omp-natives");
}

async function fillNativesCache(root: string, binary: string): Promise<string> {
  const { digest, embedded } = await readBinary(binary);
  const cache = path.join(root, digest);
  const release = await lockCache(root, digest);
  try {
    if (await exists(cache)) return cache;
    for (const name of await readdir(root)) {
      if (name.startsWith(`${digest}.fill-`)) await rm(path.join(root, name), { recursive: true });
    }
    return await populateNatives(cache, binary, embedded);
  } finally {
    await release();
  }
}

/** Populates one Bazel action's exclusively owned output, not a shared runtime cache. */
export async function populatePrivateBuildNatives(root: string, binary: string): Promise<string> {
  const { digest, embedded } = await readBinary(binary);
  await mkdir(root, { recursive: true, mode: 0o700 });
  const cache = path.join(root, digest);
  if (await exists(cache)) return cache;
  return populateNatives(cache, binary, embedded);
}

async function populateNatives(
  cache: string,
  binary: string,
  embedded: ReadonlyMap<string, number>
): Promise<string> {
  const staging = await mkdtemp(`${cache}.fill-`);
  try {
    const home = path.join(staging, "home");
    const extract = Bun.spawn([binary, "config", "get", "compaction.remoteEndpoint", "--json"], {
      cwd: staging,
      env: { ...bunCacheOff, HOME: home, PATH: "/usr/bin:/bin" },
      stdout: "pipe",
      stderr: "pipe",
    });
    const [out, err, code] = await Promise.all([
      new Response(extract.stdout).text(),
      new Response(extract.stderr).text(),
      extract.exited,
    ]);
    if (code !== 0) {
      throw new Error(
        `${binary} config get under the fresh HOME ${home} exited ${code}\n${out}${err}`
      );
    }
    const natives = path.join(home, ".omp", "natives");
    const extracted = new Map<string, number>();
    for (const relative of await readdir(natives, { recursive: true })) {
      const file = path.join(natives, relative);
      const info = await lstat(file);
      if (info.isDirectory()) continue;
      if (!info.isFile()) {
        throw new Error(`${file} is not a regular file, so nothing is cached`);
      }
      extracted.set(path.basename(file), info.size);
      await chmod(file, 0o500);
    }
    if (extracted.size === 0) {
      throw new Error(
        `${binary} extracted no native under ${natives} (its write failed), so nothing is cached`
      );
    }
    for (const name of [...extracted.keys()].sort()) {
      const size = embedded.get(name);
      if (size === undefined) {
        throw new Error(
          `${binary} extracted ${name} under ${natives}, which it embeds no native of that name for, so nothing is cached`
        );
      }
      if (size !== extracted.get(name)) {
        throw new Error(
          `${binary} embeds ${name} at ${size} bytes, but extracted it at ${extracted.get(name)} under ${natives}, so nothing is cached`
        );
      }
    }
    await rename(natives, cache);
    return cache;
  } finally {
    await rm(staging, { recursive: true, force: true });
  }
}

const DIGEST = /^[0-9a-f]{32}$/;

function builtCacheRoot(): string | undefined {
  const { LEGION_TEST_OMP_CACHE: built, TEST_SRCDIR: runfiles } = process.env;
  if (!built) return undefined;
  if (path.isAbsolute(built)) {
    throw new Error(
      `LEGION_TEST_OMP_CACHE is the absolute path ${JSON.stringify(built)}, not a runfiles path, which it is read as`
    );
  }
  if (!runfiles) {
    throw new Error(
      `LEGION_TEST_OMP_CACHE is the runfiles path ${JSON.stringify(built)}, and TEST_SRCDIR, which it is read under, is unset`
    );
  }
  return path.join(runfiles, built);
}

export function parseCachePath(cache: string): string {
  return `${cache}.parse-cache.db`;
}

export async function writeBuiltSize(cache: string, binary: string): Promise<void> {
  await writeFile(`${cache}.size`, await binarySize(binary));
}

async function binarySize(binary: string): Promise<string> {
  return String((await stat(await resolveBinary(binary))).size);
}

async function builtDigest(built: string, binary: string): Promise<string> {
  const digests = (await readdir(built)).filter((name) => DIGEST.test(name));
  const [digest] = digests;
  if (digest === undefined || digests.length > 1) {
    throw new Error(
      `LEGION_TEST_OMP_CACHE ${built} holds ${digests.length} natives caches, not one`
    );
  }
  const builtFrom = await readFile(path.join(built, `${digest}.size`), "utf8");
  const size = await binarySize(binary);
  if (builtFrom !== size) {
    throw new Error(
      `LEGION_TEST_OMP_CACHE ${built} was built from a binary of ${builtFrom} bytes, not ${binary} (${size} bytes)`
    );
  }
  return digest;
}

async function takeBuiltCache(built: string, root: string, binary: string): Promise<string> {
  const digest = await builtDigest(built, binary);
  const cache = path.join(root, digest);
  const release = await lockCache(root, digest);
  try {
    if (!(await exists(cache))) {
      const kept = parseCachePath(cache);
      await rm(cache, { force: true });
      await rm(kept, { force: true });
      await copyFile(parseCachePath(path.join(built, digest)), kept);
      await symlink(path.join(built, digest), cache);
    }
    return cache;
  } finally {
    await release();
  }
}

async function lockCache(root: string, digest: string): Promise<() => Promise<void>> {
  await mkdir(root, { recursive: true, mode: 0o700 });
  const lockFile = path.join(root, `${digest}.lock`);
  await writeFile(lockFile, "", { flag: "a", mode: 0o600 });
  return holdLock(lockFile);
}

const embeddedMarker = Buffer.from('filename: "pi_natives.');
const embeddedNative = /^filename: "(pi_natives\.[^"/]+)", size: ([0-9]+)/;

async function readBinary(
  binary: string
): Promise<{ digest: string; embedded: Map<string, number> }> {
  const file = await resolveBinary(binary);
  const named = file === binary ? binary : `${binary} (read at ${file})`;
  const buffer = Buffer.from(await Bun.file(file).arrayBuffer());
  const embedded = new Map<string, number>();
  for (
    let at = buffer.indexOf(embeddedMarker);
    at !== -1;
    at = buffer.indexOf(embeddedMarker, at + 1)
  ) {
    const match = embeddedNative.exec(
      buffer.toString("latin1", at, Math.min(buffer.length, at + 256))
    );
    if (match === null) continue;
    const [, name = "", listed = ""] = match;
    const size = Number(listed);
    const earlier = embedded.get(name);
    if (earlier !== undefined && earlier !== size) {
      throw new Error(`${named} lists ${name} at ${earlier} bytes and at ${size}`);
    }
    embedded.set(name, size);
  }
  if (embedded.size === 0) {
    throw new Error(
      `${named} lists no embedded natives (${embeddedNative.source}), so no file it extracted could be checked`
    );
  }
  const digest = new Bun.CryptoHasher("sha256").update(buffer).digest("hex").slice(0, 32);
  return { digest, embedded };
}

const wrapperMarker = Buffer.from("#!/bin/sh\n# agent-session omp wrapper:");

async function resolveBinary(binary: string): Promise<string> {
  const resolved = await realpath(binary);
  if (path.basename(resolved) !== "omp") return resolved;
  const wrapper = await stat(resolved);
  if (!wrapper.isFile()) throw new Error(`OMP entry ${resolved} is not a regular file`);
  const header = Buffer.from(await Bun.file(resolved).slice(0, wrapperMarker.length).arrayBuffer());
  if (!header.equals(wrapperMarker)) return resolved;
  const backing = `${resolved}.real`;
  const refusal = `installed OMP wrapper ${resolved} must name a regular executable of the same owner at ${backing}`;
  const real = await lstat(backing).catch((error: Error) => {
    throw new Error(`${refusal}: ${error.message}`, { cause: error });
  });
  if (
    wrapper.uid !== real.uid ||
    (wrapper.mode & 0o022) !== 0 ||
    (real.mode & 0o022) !== 0 ||
    !real.isFile() ||
    (real.mode & 0o111) === 0
  ) {
    throw new Error(`${refusal}; neither file may be group- or world-writable`);
  }
  return backing;
}

export async function holdLock(lockFile: string): Promise<() => Promise<void>> {
  const { source } = deadlineFor(performance.now(), "holdLock");
  const seconds = (timeLeft() / 1_000).toFixed(3);
  const holder = Bun.spawn(
    ["flock", "--exclusive", "--timeout", seconds, lockFile, "sh", "-c", "echo && read _"],
    { stdin: "pipe", stdout: "pipe", stderr: "inherit" }
  );
  const { done } = await holder.stdout.getReader().read();
  if (done)
    throw new Error(
      `flock --exclusive ${lockFile} exited ${await holder.exited} without the lock; its wait ends ${source}`
    );
  return async () => {
    holder.stdin.end();
    await holder.exited;
  };
}

async function exists(file: string): Promise<boolean> {
  try {
    await stat(file);
    return true;
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return false;
    throw error;
  }
}

export async function linkTree(
  source: string,
  destination: string,
  hardLink: (from: string, to: string) => Promise<void> = link
): Promise<void> {
  await mkdir(destination, { recursive: true, mode: 0o755 });
  for (const relative of await readdir(source, { recursive: true })) {
    const from = path.resolve(source, relative);
    const to = path.join(destination, relative);
    if ((await stat(from)).isDirectory()) {
      await mkdir(to, { recursive: true, mode: 0o755 });
      continue;
    }
    await mkdir(path.dirname(to), { recursive: true, mode: 0o755 });
    try {
      await hardLink(from, to);
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "EXDEV") throw error;
      await symlink(from, to);
    }
  }
}
