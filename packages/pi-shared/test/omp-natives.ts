import { randomUUID } from "node:crypto";
import { type BigIntStats, closeSync, constants, fstatSync, openSync, readSync } from "node:fs";
import {
  chmod,
  copyFile,
  type FileHandle,
  link,
  lstat,
  mkdir,
  mkdtemp,
  open,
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
import { spawnWatched, type WatchedCommand } from "@legion/envoy-client/process-group";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { deadlineFor } from "@legion/test-fixtures/deadline";
import { settled, timeLeft, until } from "@legion/test-fixtures/wait";

const PRIVATE_BUILD_HANG_MS = 300_000;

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
  const failures: unknown[] = [];
  try {
    requireOmpCacheTime("native cache acquisition");
    if (!(await exists(cache))) {
      for (const name of await readdir(root)) {
        requireOmpCacheTime("abandoned native staging cleanup");
        if (name.startsWith(`${digest}.fill-`)) {
          await rm(path.join(root, name), { recursive: true });
        }
      }
      await stageNatives(cache, async (staging, home) => {
        await runOmpCacheCommand(
          `${binary} config get under the fresh HOME ${home}`,
          [binary, "config", "get", "compaction.remoteEndpoint", "--json"],
          {
            cwd: staging,
            env: { ...bunCacheOff, HOME: home, PATH: "/usr/bin:/bin" },
            stdout: "capture",
          }
        );
        requireOmpCacheTime("native validation");
        const natives = await validateNatives(home, binary, embedded);
        requireOmpCacheTime("native cache publication");
        await rename(natives, cache);
      });
    }
  } catch (error) {
    failures.push(error);
  }
  try {
    await release();
  } catch (error) {
    failures.push(error);
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) {
    throw new AggregateError(failures, "native cache acquisition failed", { cause: failures[0] });
  }
  requireOmpCacheTime("native cache acquisition completion");
  return cache;
}

export async function populatePrivateBuildNatives(root: string, binary: string): Promise<string> {
  const { digest, embedded } = await readBinary(binary);
  await mkdir(root, { recursive: true, mode: 0o700 });
  const cache = path.join(root, digest);
  if (await exists(cache)) return cache;
  return stageNatives(cache, async (staging, home) => {
    await runPrivateBuildOmp(
      "the unpacking of its natives",
      [binary, "config", "get", "compaction.remoteEndpoint", "--json"],
      { cwd: staging, env: { ...bunCacheOff, HOME: home, PATH: "/usr/bin:/bin" } }
    );
    await rename(await validateNatives(home, binary, embedded), cache);
  });
}

export async function runPrivateBuildOmp(
  step: string,
  command: string[],
  { cwd, env }: { readonly cwd: string; readonly env: Record<string, string> }
): Promise<string> {
  const stdout = Bun.file(path.join(cwd, "stdout"));
  const stderr = Bun.file(path.join(cwd, "stderr"));
  const started = performance.now();
  const run = Bun.spawn(command, {
    cwd,
    env,
    stdin: "ignore",
    stdout,
    stderr,
    timeout: PRIVATE_BUILD_HANG_MS,
    killSignal: "SIGKILL",
  });
  const code = await run.exited;
  const errors = await stderr.text();
  if (code !== 0) {
    const seconds = Math.round((performance.now() - started) / 1000);
    const end = run.signalCode === null ? `exited ${code}` : `was ended by ${run.signalCode}`;
    throw new Error(
      `Oh My Pi ${end} after ${seconds} s in ${step}, which the build ends at ` +
        `${PRIVATE_BUILD_HANG_MS / 1000} s: ${await stdout.text()}${errors}`
    );
  }
  return errors;
}

async function stageNatives(
  cache: string,
  populate: (staging: string, home: string) => Promise<void>
): Promise<string> {
  const staging = await mkdtemp(`${cache}.fill-`);
  const failures: unknown[] = [];
  try {
    await populate(staging, path.join(staging, "home"));
  } catch (error) {
    failures.push(error);
  }
  try {
    await rm(staging, { recursive: true, force: true });
  } catch (error) {
    failures.push(error);
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) {
    throw new AggregateError(failures, "native cache staging failed", { cause: failures[0] });
  }
  return cache;
}

async function validateNatives(
  home: string,
  binary: string,
  embedded: ReadonlyMap<string, number>
): Promise<string> {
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
  return natives;
}

export function requireOmpCacheTime(stage: string): void {
  if (timeLeft() > 0) return;
  const { source } = deadlineFor(performance.now(), stage);
  throw new Error(`${stage} did not finish ${source}`);
}

export async function runOmpCacheCommand(
  stage: string,
  argv: readonly string[],
  options: {
    readonly cwd: string;
    readonly env: Record<string, string>;
    readonly stdout: "capture" | "ignore";
  }
): Promise<void> {
  requireOmpCacheTime(`${stage} capture setup`);
  const scratch = await mkdtemp(path.join(options.cwd, "omp-command-"));
  const files: { readonly name: string; readonly fd: number }[] = [];
  const failures: unknown[] = [];
  const output: string[] = [];
  let watched: WatchedCommand<number | "ignore", number> | undefined;
  let endInvoked = false;
  try {
    requireOmpCacheTime(`${stage} capture setup`);
    let stdout: number | "ignore" = "ignore";
    if (options.stdout === "capture") {
      stdout = openSync(path.join(scratch, "stdout"), "a+", 0o600);
      files.push({ name: "stdout", fd: stdout });
    }
    const stderr = openSync(path.join(scratch, "stderr"), "a+", 0o600);
    files.push({ name: "stderr", fd: stderr });
    requireOmpCacheTime(`${stage} launch`);
    watched = spawnWatched(argv, { cwd: options.cwd, env: options.env, stdout, stderr });
    const { child, endGroup } = watched;
    const completed = child.exited.then(
      (code) => {
        if (code !== 0) {
          failures.push(new Error(`${stage} exited with ${child.signalCode ?? `status ${code}`}`));
        }
      },
      (error: unknown) => {
        failures.push(error);
      }
    );
    try {
      await settled(`${stage} direct child to exit`, completed);
    } catch (error) {
      failures.push(error);
    }
    endInvoked = true;
    try {
      endGroup();
    } catch (error) {
      failures.push(error);
    }
    if (timeLeft() > 0) {
      try {
        await until(`${stage} process group to disappear`, () => {
          try {
            process.kill(-child.pid, 0);
            return false;
          } catch (error) {
            if ((error as NodeJS.ErrnoException).code === "ESRCH") return true;
            throw new Error(`${stage} could not observe process group ${child.pid}`, {
              cause: error,
            });
          }
        });
      } catch (error) {
        failures.push(error);
      }
    }
    if (failures.length === 0) requireOmpCacheTime(`${stage} process group completion`);
  } catch (error) {
    failures.push(error);
  }
  if (watched !== undefined && !endInvoked) {
    endInvoked = true;
    try {
      watched.endGroup();
    } catch (error) {
      failures.push(error);
    }
  }
  for (const { name, fd } of files) {
    if (failures.length > 0) {
      try {
        const bytes = Buffer.alloc(fstatSync(fd).size);
        let received = 0;
        while (received < bytes.length) {
          const read = readSync(fd, bytes, received, bytes.length - received, received);
          if (read === 0) break;
          received += read;
        }
        if (received > 0) {
          output.push(`${name}:\n${bytes.toString("utf8", 0, received)}`);
        }
      } catch (error) {
        failures.push(error);
      }
    }
    try {
      closeSync(fd);
    } catch (error) {
      failures.push(error);
    }
  }
  try {
    await rm(scratch, { recursive: true, force: true });
  } catch (error) {
    failures.push(error);
  }
  if (output.length > 0) {
    failures.push(new Error(`${stage} output:\n${output.join("\n")}`));
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) {
    const message = `${stage} failed:\n${failures.map(String).join("\n")}`;
    throw new AggregateError(failures, message, { cause: failures[0] });
  }
  requireOmpCacheTime(`${stage} completion`);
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

export async function writeOrdinaryCacheSize(cache: string, binary: string): Promise<void> {
  requireOmpCacheTime("native size metadata setup");
  const release = await lockCache(path.dirname(cache), path.basename(cache));
  const staging = `${cache}.size.${process.pid}.${randomUUID()}.tmp`;
  const failures: unknown[] = [];
  try {
    requireOmpCacheTime("native size metadata staging");
    const size = await binarySize(binary);
    requireOmpCacheTime("native size metadata write");
    await writeFile(staging, size, { flag: "wx", mode: 0o600 });
    requireOmpCacheTime("native size metadata publication");
    await rename(staging, `${cache}.size`);
  } catch (error) {
    failures.push(error);
  }
  try {
    await rm(staging, { force: true });
  } catch (error) {
    failures.push(error);
  }
  try {
    await release();
  } catch (error) {
    failures.push(error);
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) {
    throw new AggregateError(failures, "native size metadata publication failed", {
      cause: failures[0],
    });
  }
  requireOmpCacheTime("native size metadata completion");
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
const compiledHeads = ["7f454c46", "feedface", "feedfacf", "cefaedfe", "cffaedfe", "cafebabe"];
const noFollowRead = constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK;
const O_PATH = 0o10000000;

type BackingStage = "lstat" | "identity" | "held" | "read" | "final";

export const backingStages: {
  observe?: (
    stage: BackingStage,
    backing: string,
    detail?: { snap: BigIntStats; held: BigIntStats }
  ) => void | Promise<void>;
  openData?: (fd: number, backing: string) => Promise<FileHandle>;
} = {};

// A failed reopen names the file the descriptor holds, not the /proc path it opens.
export function reopenHeld(fd: number, backing: string): Promise<FileHandle> {
  return open(`/proc/self/fd/${fd}`, constants.O_RDONLY | constants.O_NONBLOCK).catch(
    (error: NodeJS.ErrnoException) => {
      const failure = new Error(`cannot open ${backing} to read it: ${error.code}`, {
        cause: error,
      });
      throw Object.assign(failure, { code: error.code, path: backing });
    }
  );
}

export function sameIdentity(
  left: { dev: bigint; ino: bigint },
  right: { dev: bigint; ino: bigint }
): boolean {
  return left.dev === right.dev && left.ino === right.ino;
}

export async function resolveBinary(binary: string): Promise<string> {
  const resolved = await realpath(binary);
  if (path.basename(resolved) !== "omp") return resolved;
  const entry = await open(resolved, noFollowRead);
  let wrapper: BigIntStats;
  try {
    wrapper = await entry.stat({ bigint: true });
    if (!wrapper.isFile()) throw new Error(`OMP entry ${resolved} is not a regular file`);
    const header = Buffer.alloc(wrapperMarker.length);
    const { bytesRead } = await entry.read(header, 0, header.length, 0);
    if (bytesRead !== wrapperMarker.length || !header.equals(wrapperMarker)) return resolved;
  } finally {
    await entry.close();
  }
  const runs = `${resolved}.real`;
  if (await inspectBacking(resolved, wrapper, runs, true)) return runs;
  const beside = path.join(await realpath(path.dirname(binary)), "omp.real");
  if (beside !== runs && (await inspectBacking(resolved, wrapper, beside, false))) return beside;
  throw new Error(
    `installed OMP wrapper ${resolved} runs ${runs}, which is not a compiled executable, and the entry ${binary} has no compiled omp.real beside it`
  );
}

async function inspectBacking(
  resolved: string,
  wrapper: BigIntStats,
  backing: string,
  legacy: boolean
): Promise<boolean> {
  const refusal = `installed OMP wrapper ${resolved} must name a regular executable of the same owner at ${backing}`;
  const snap = await lstat(backing, { bigint: true }).catch((error: NodeJS.ErrnoException) => {
    if (!legacy && error.code === "ENOENT") return undefined;
    throw new Error(`${refusal}: ${error.message}`, { cause: error });
  });
  if (snap === undefined) return false;
  await backingStages.observe?.("lstat", backing);
  checkBackingOwner(wrapper, snap, refusal);
  const linux = process.platform === "linux";
  const descriptor = await open(
    backing,
    linux ? O_PATH | constants.O_NOFOLLOW : noFollowRead
  ).catch(async (error: NodeJS.ErrnoException) => {
    if (error.code !== "ELOOP") throw error;
    throw replacedBacking(resolved, backing, snap, await currentBacking(backing));
  });
  try {
    const held = await descriptor.stat({ bigint: true });
    await backingStages.observe?.("identity", backing, { snap, held });
    if (!held.isFile() || !sameIdentity(snap, held)) {
      throw replacedBacking(resolved, backing, snap, held);
    }
    checkBackingOwner(wrapper, held, refusal);
    await backingStages.observe?.("held", backing);
    let data: FileHandle | undefined;
    let selected = false;
    try {
      const dataOpen =
        backingStages.openData ?? (linux ? reopenHeld : () => Promise.resolve(descriptor));
      data = await dataOpen(descriptor.fd, backing);
    } catch (error) {
      const { code } = error as NodeJS.ErrnoException;
      if (!legacy || (code !== "EACCES" && code !== "EPERM") || !executeOnly(held)) throw error;
      selected = true;
    }
    if (data !== undefined) {
      try {
        await backingStages.observe?.("read", backing);
        const head = Buffer.alloc(4);
        const { bytesRead } = await data.read(head, 0, head.length, 0);
        selected = bytesRead === head.length && compiledHeads.includes(head.toString("hex"));
      } finally {
        if (data !== descriptor) await data.close();
      }
    }
    await backingStages.observe?.("final", backing);
    const current = await currentBacking(backing);
    if (current === undefined || !sameIdentity(snap, current)) {
      throw replacedBacking(resolved, backing, snap, current);
    }
    return selected;
  } finally {
    await descriptor.close();
  }
}

function checkBackingOwner(wrapper: BigIntStats, backing: BigIntStats, refusal: string): void {
  if (
    wrapper.uid !== backing.uid ||
    (wrapper.mode & 0o022n) !== 0n ||
    (backing.mode & 0o022n) !== 0n ||
    !backing.isFile() ||
    (backing.mode & 0o111n) === 0n
  ) {
    throw new Error(`${refusal}; neither file may be group- or world-writable`);
  }
}

async function currentBacking(path: string): Promise<BigIntStats | undefined> {
  return lstat(path, { bigint: true }).catch(() => undefined);
}

function replacedBacking(
  resolved: string,
  backing: string,
  original: BigIntStats,
  current: BigIntStats | undefined
): Error {
  const before = `device ${original.dev} inode ${original.ino}`;
  const prefix = `installed OMP wrapper ${resolved} names ${backing}, which changed while it was checked: it was ${before}`;
  if (current === undefined) return new Error(`${prefix} and could not be read again`);
  const type = current.isFile() ? "file" : `mode ${(current.mode & 0o170000n).toString(8)}`;
  return new Error(`${prefix} and is now ${type} device ${current.dev} inode ${current.ino}`);
}

function executeOnly(file: BigIntStats): boolean {
  const uid = process.geteuid?.();
  const gid = process.getegid?.();
  if (uid === undefined || gid === undefined || uid === 0) return false;
  const belongs = Number(file.gid);
  const shift =
    BigInt(uid) === file.uid
      ? 6n
      : gid === belongs || process.getgroups?.().includes(belongs)
        ? 3n
        : 0n;
  return ((file.mode >> shift) & 0o5n) === 0o1n;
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
