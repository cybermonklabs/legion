import {
  chmod,
  copyFile,
  link,
  lstat,
  mkdir,
  mkdtemp,
  readdir,
  realpath,
  rename,
  rm,
  stat,
  symlink,
  writeFile,
} from "node:fs/promises";
import * as path from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";

const caches = new Map<string, Promise<string>>();

const OMP_RUN_DEADLINE_MS = 60_000;

/**
 * Runs the pinned Oh My Pi (argv) for a cache and returns its standard error. Kills it with
 * SIGKILL at its deadline, since a JS SIGTERM handler never runs in a stalled event loop, and
 * throws on any other ending than exit 0, naming the deadline only when the deadline killed it.
 */
export async function runOmp(
  what: string,
  argv: readonly string[],
  { cwd, env }: { readonly cwd: string; readonly env: Record<string, string> }
): Promise<string> {
  const run = Bun.spawn([...argv], { cwd, env, stdin: "ignore", stdout: "ignore", stderr: "pipe" });
  let expired = false;
  const deadline = setTimeout(() => {
    expired = true;
    run.kill("SIGKILL");
  }, OMP_RUN_DEADLINE_MS);
  try {
    const [stderr, code] = await Promise.all([new Response(run.stderr).text(), run.exited]);
    if (code === 0) return stderr;
    const ended = expired
      ? `was killed at its ${OMP_RUN_DEADLINE_MS} ms deadline`
      : run.signalCode === null
        ? `exited ${code}`
        : `ended on ${run.signalCode}`;
    throw new Error(`${what} ${ended}:\n${stderr}`);
  } finally {
    clearTimeout(deadline);
  }
}

export async function linkOmpNatives(binary: string, home: string): Promise<void> {
  await linkTree(await nativesCache(binary), path.join(home, ".omp", "natives"));
}

export function nativesCache(binary: string): Promise<string> {
  let cache = caches.get(binary);
  if (cache === undefined) {
    cache = fillNativesCache(nativesCacheRoot(), binary, { warm: warmCacheRoot() });
    caches.set(binary, cache);
  }
  return cache;
}

/** The parse database kept beside a natives directory of a cache root, for the same binary. */
export function parseCacheOf(natives: string): string {
  return `${natives}.parse-cache.db`;
}

function warmCacheRoot(): string | undefined {
  const { TEST_SRCDIR: runfiles, BUN_RUNNER_RUNFILE_ONLY_OMP_WARM_CACHE: warm } = process.env;
  return runfiles && warm ? path.join(runfiles, warm) : undefined;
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

/**
 * The natives directory of binary under root, filled once per binary: linked, with its parse
 * database, from warm's entries for the binary; or written from the binary's embedded addons, each
 * variant, when everyVariant; or else extracted by the binary, the one variant its CPU selects.
 */
export async function fillNativesCache(
  root: string,
  binary: string,
  { warm, everyVariant = false }: { readonly warm?: string; readonly everyVariant?: boolean } = {}
): Promise<string> {
  const read = await readBinary(binary);
  await mkdir(root, { recursive: true, mode: 0o700 });
  const cache = path.join(root, read.digest);
  const lockFile = `${cache}.lock`;
  await writeFile(lockFile, "", { flag: "a", mode: 0o600 });
  const release = await holdLock(lockFile);
  try {
    if (await exists(cache)) return cache;
    for (const name of await readdir(root)) {
      if (name.startsWith(`${read.digest}.fill-`)) {
        await rm(path.join(root, name), { recursive: true });
      }
    }
    const staging = await mkdtemp(path.join(root, `${read.digest}.fill-`));
    try {
      const natives =
        warm === undefined
          ? await extractNatives(binary, staging, read, everyVariant)
          : await linkWarmNatives(path.join(warm, read.digest), staging, cache);
      await rename(natives, cache);
      return cache;
    } finally {
      await rm(staging, { recursive: true, force: true });
    }
  } finally {
    await release();
  }
}

async function linkWarmNatives(warm: string, staging: string, cache: string): Promise<string> {
  const natives = path.join(staging, "natives");
  await linkTree(warm, natives, symlink);
  await copyFile(parseCacheOf(warm), parseCacheOf(cache));
  return natives;
}

async function extractNatives(
  binary: string,
  staging: string,
  { buffer, embedded }: BinaryRead,
  everyVariant: boolean
): Promise<string> {
  let natives: string;
  if (everyVariant) {
    natives = path.join(staging, "natives");
    await writeEmbeddedAddons(binary, buffer, natives);
  } else {
    const home = path.join(staging, "home");
    await runOmp(
      `${binary} config get under the fresh HOME ${home}`,
      [binary, "config", "get", "compaction.remoteEndpoint", "--json"],
      { cwd: staging, env: { ...bunCacheOff, HOME: home, PATH: "/usr/bin:/bin" } }
    );
    natives = path.join(home, ".omp", "natives");
  }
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
  const missing = everyVariant ? [...embedded.keys()].filter((name) => !extracted.has(name)) : [];
  if (missing.length > 0) {
    throw new Error(
      `${binary} embeds ${missing.join(", ")}, which it did not extract under ${natives}, so nothing is cached`
    );
  }
  return natives;
}

const embeddedAddonsPattern =
  /platformTag: "[^"]*",\s*version: "([^"]+)",\s*digest: "([0-9a-f]{64})",\s*files: \[([^\]]*)\]/;
const embeddedAddonPattern =
  /filename: "(pi_natives\.[^"/]+)", size: ([0-9]+), sha256: "([0-9a-f]{64})"/g;
const platformTagMarker = Buffer.from('platformTag: "');
const zstdMagic = Buffer.from([0x28, 0xb5, 0x2f, 0xfd]);

/**
 * Writes binary's embedded addons into the directory it extracts them to itself
 * (`<version>-<first 12 of the addon digest>` under natives), each from the zstd frame whose
 * content matches the size and sha256 that its addon list gives, without running it.
 */
async function writeEmbeddedAddons(binary: string, buffer: Buffer, natives: string): Promise<void> {
  let listed: RegExpExecArray | null = null;
  for (
    let at = buffer.indexOf(platformTagMarker);
    at !== -1 && listed === null;
    at = buffer.indexOf(platformTagMarker, at + 1)
  ) {
    listed = embeddedAddonsPattern.exec(
      buffer.toString("latin1", at, Math.min(buffer.length, at + 4096))
    );
  }
  const [, version = "", addonDigest = "", files = ""] = listed ?? [];
  const addons = [...files.matchAll(embeddedAddonPattern)].map(
    ([, filename = "", size, sha256]) => ({
      filename,
      size: Number(size),
      sha256,
    })
  );
  if (addons.length === 0) {
    throw new Error(
      `${binary} lists no embedded addon (${embeddedAddonsPattern.source}), so nothing is cached`
    );
  }
  const directory = path.join(natives, `${version}-${addonDigest.slice(0, 12)}`);
  await mkdir(directory, { recursive: true });
  for (const addon of addons) {
    let content: Uint8Array | undefined;
    for (
      let at = buffer.indexOf(zstdMagic);
      at !== -1 && content === undefined;
      at = buffer.indexOf(zstdMagic, at + 1)
    ) {
      const end = zstdFrameEnd(buffer, at, addon.size);
      if (end === undefined) continue;
      const candidate = Bun.zstdDecompressSync(buffer.subarray(at, end));
      const digest = new Bun.CryptoHasher("sha256").update(candidate).digest("hex");
      if (candidate.length === addon.size && digest === addon.sha256) content = candidate;
    }
    if (content === undefined) {
      throw new Error(
        `${binary} holds no zstd frame of ${addon.filename} (${addon.size} bytes, sha256 ${addon.sha256}), so nothing is cached`
      );
    }
    await writeFile(path.join(directory, addon.filename), content);
  }
}

/** The end of the zstd frame at `at` (RFC 8878, 3.1.1) whose header declares `size` bytes, if any. */
function zstdFrameEnd(buffer: Buffer, at: number, size: number): number | undefined {
  let offset = at + zstdMagic.length;
  const descriptor = buffer[offset++];
  if (descriptor === undefined || (descriptor & 0b1000) !== 0) return undefined;
  const singleSegment = (descriptor >> 5) & 1;
  const sizeFlag = descriptor >> 6;
  const dictionaryFlag = descriptor & 0b11;
  offset += (singleSegment === 1 ? 0 : 1) + (dictionaryFlag === 3 ? 4 : dictionaryFlag);
  const sizeBytes = sizeFlag === 0 ? singleSegment : 1 << sizeFlag;
  if (sizeBytes === 0 || offset + sizeBytes > buffer.length) return undefined;
  const declared =
    sizeBytes === 1
      ? buffer[offset]
      : sizeBytes === 2
        ? buffer.readUInt16LE(offset) + 256
        : sizeBytes === 4
          ? buffer.readUInt32LE(offset)
          : Number(buffer.readBigUInt64LE(offset));
  if (declared !== size) return undefined;
  offset += sizeBytes;
  for (let last = false; !last; ) {
    if (offset + 3 > buffer.length) return undefined;
    const header = buffer.readUIntLE(offset, 3);
    const type = (header >> 1) & 0b11;
    if (type === 3) return undefined;
    last = (header & 1) === 1;
    offset += 3 + (type === 1 ? 1 : header >> 3);
  }
  offset += ((descriptor >> 2) & 1) * 4;
  return offset <= buffer.length ? offset : undefined;
}

interface BinaryRead {
  readonly digest: string;
  readonly embedded: ReadonlyMap<string, number>;
  readonly buffer: Buffer;
}

const embeddedMarker = Buffer.from('filename: "pi_natives.');
const embeddedNative = /^filename: "(pi_natives\.[^"/]+)", size: ([0-9]+)/;

async function readBinary(binary: string): Promise<BinaryRead> {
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
  return { digest, embedded, buffer };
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
  const holder = Bun.spawn(["flock", "--exclusive", lockFile, "sh", "-c", "echo && read _"], {
    stdin: "pipe",
    stdout: "pipe",
    stderr: "inherit",
  });
  const { done } = await holder.stdout.getReader().read();
  if (done)
    throw new Error(`flock --exclusive ${lockFile} exited ${await holder.exited} without the lock`);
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
