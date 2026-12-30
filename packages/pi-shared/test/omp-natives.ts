import { writeSync } from "node:fs";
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

export function nativePhase(phase: string, fields: Record<string, unknown> = {}): void {
  writeSync(2, `OMP_PHASE ${JSON.stringify({
    utc: new Date().toISOString(),
    clock: "process_hrtime",
    monotonic_ns: process.hrtime.bigint().toString(),
    pid: process.pid,
    phase,
    ...fields,
  })}\n`);
}

const STARTUP_PHASES: Record<string, true> = {
  "native:loadNative:start": true, "native:loadNative:done": true, "native:extractEmbeddedAddon:start": true,
  "native:tokioRuntime:installed": true, "initTheme:initial": true, "applyStartupCwd": true, "injectPluginDirRoots": true,
  "preloadPluginRoots": true, "settings:init": true, "discoverAuthStorage": true, "resolveSessionStorage": true,
  "modelRegistry:init": true, "hydrateCredentialScopedModelCaches": true, "initializeWithSettings": true,
  "initTheme:final": true, "resolveModelScope": true, "createSessionManager": true, "registerDaemonProjectPresence": true,
  "buildSessionOptions": true, "initTelemetryExport": true, "createAgentSession": true, "settings": true, "discoverModels": true,
  "buildWorkspaceTree": true, "discoverContextFiles": true, "resolveActiveRepoContext": true, "discoverWatchdogFiles": true,
  "discoverAdvisorConfigs": true, "discoverPromptTemplates": true, "discoverSlashCommands": true, "discoverCustomCommands": true,
  "discoverSkills": true, "sessionManager": true, "bindPreparedExtensions": true, "loadExtensions": true,
  "discoverSessionExtensionPaths": true, "discoverCustomToolPaths": true, "loadSessionContext": true,
  "resolveAllowedModels": true, "resolveDefaultModelRole": true, "restoreSessionModel": true, "resolveSettingsDefaultModel": true,
  "resolveThinkingLevelForModel": true, "discoverTtsrRules": true, "createAllTools": true, "discoverAndLoadMCPTools": true,
  "loadCustomTools": true, "refreshInitialModelMetadata": true, "buildSystemPrompt": true, "startMemoryStartupTask": true,
  "loadDeferredExtensions": true,
};

export async function startupStderr(
  stream: ReadableStream<Uint8Array>,
  fields: Record<string, unknown>
): Promise<string> {
  const decoder = new TextDecoder();
  let pending = "";
  let dropping = false;
  let bytes = 0;
  let chunks = 0;
  let lines = 0;
  let redacted = 0;
  let markers = 0;
  const retained: string[] = [];
  const observe = (line: string): void => {
    lines += 1;
    const text = line.startsWith("[startup] ") ? line.slice(10) : "";
    const operation = text.replace(/:(start|done|fail)$/, "");
    const marker = Object.hasOwn(STARTUP_PHASES, text) || Object.hasOwn(STARTUP_PHASES, operation)
      ? text
      : /^native:require:pi_natives\.[a-zA-Z0-9_.-]+$/.test(text)
        ? "native:require:[addon]"
        : text.startsWith("native:tokioRuntime:failed:") ? "native:tokioRuntime:failed:[redacted]" : undefined;
    if (marker === undefined) {
      redacted += 1;
      return;
    }
    markers += 1;
    if (markers <= 128) {
      retained.push(`[startup] ${marker}`);
      nativePhase("stderr:startup", { ...fields, marker, sequence: markers });
    }
  };
  nativePhase("stderr:begin", fields);
  for await (const chunk of stream) {
    bytes += chunk.byteLength;
    chunks += 1;
    if (chunks <= 16) nativePhase("stderr:chunk", { ...fields, bytes, chunk: chunks });
    for (const part of decoder.decode(chunk, { stream: true }).split(/(?<=\n)/)) {
      if (part.endsWith("\n")) {
        if (!dropping) observe(pending + part.slice(0, -1).replace(/\r$/, ""));
        else redacted += 1;
        pending = "";
        dropping = false;
      } else if (!dropping && pending.length + part.length <= 4096) {
        pending += part;
      } else {
        pending = "";
        dropping = true;
      }
    }
  }
  const final = decoder.decode();
  if (!dropping && pending.length + final.length <= 4096 && pending + final !== "") observe(pending + final);
  else if (dropping || final !== "") redacted += 1;
  nativePhase("stderr:end", { ...fields, bytes, chunks, lines, markers, redacted, omitted_markers: Math.max(0, markers - 128) });
  return `${retained.join("\n")}\n[stderr: ${bytes} bytes; ${redacted} lines redacted; ${Math.max(0, markers - 128)} markers omitted]`;
}

const caches = new Map<string, Promise<string>>();

export async function linkOmpNatives(binary: string, home: string): Promise<void> {
  nativePhase("native-cache-begin", { home });
  const cache = await nativesCache(binary);
  nativePhase("native-cache-ready", { home, cache });
  nativePhase("native-link-begin", { home, cache });
  await linkTree(cache, path.join(home, ".omp", "natives"));
  nativePhase("native-link-ready", { home, cache });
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

export async function fillNativesCache(root: string, binary: string): Promise<string> {
  nativePhase("fill:binary:begin", { root });
  const { digest, embedded } = await readBinary(binary);
  nativePhase("fill:binary:end", { root, digest });
  const cache = path.join(root, digest);
  nativePhase("fill:lock:begin", { root, digest });
  const release = await lockCache(root, digest);
  nativePhase("fill:lock:end", { root, digest });
  try {
    if (await exists(cache)) {
      nativePhase("fill:cache-hit", { root, digest });
      return cache;
    }
    nativePhase("fill:staging:begin", { root, digest });
    for (const name of await readdir(root)) {
      if (name.startsWith(`${digest}.fill-`)) await rm(path.join(root, name), { recursive: true });
    }
    const staging = await mkdtemp(path.join(root, `${digest}.fill-`));
    try {
      const home = path.join(staging, "home");
      nativePhase("fill:spawn:begin", { root, digest });
      const extract = Bun.spawn([binary, "config", "get", "compaction.remoteEndpoint", "--json"], {
        cwd: staging,
        env: { ...bunCacheOff, HOME: home, PATH: "/usr/bin:/bin", PI_DEBUG_STARTUP: "1" },
        stdout: "pipe",
        stderr: "pipe",
      });
      nativePhase("fill:spawn:end", { root, digest, child_pid: extract.pid });
      nativePhase("fill:join:begin", { root, digest, child_pid: extract.pid });
      const [out, err, code] = await Promise.all([
        new Response(extract.stdout).text(),
        startupStderr(extract.stderr, { root, digest, child_pid: extract.pid, child: "native-fill" }),
        extract.exited.then((code) => {
          nativePhase("fill:child:exit", { root, digest, child_pid: extract.pid, code });
          return code;
        }),
      ]);
      nativePhase("fill:join:end", { root, digest, child_pid: extract.pid, code });
      if (code !== 0) {
        throw new Error(
          `${binary} config get under the fresh HOME ${home} exited ${code}\n[stdout: ${out.length} characters redacted]\n${err}`
        );
      }
      nativePhase("fill:validate:begin", { root, digest });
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
      nativePhase("fill:validate:end", { root, digest });
      nativePhase("fill:publish:begin", { root, digest });
      await rename(natives, cache);
      nativePhase("fill:publish:end", { root, digest });
      return cache;
    } finally {
      nativePhase("fill:cleanup:begin", { root, digest });
      await rm(staging, { recursive: true, force: true });
      nativePhase("fill:cleanup:end", { root, digest });
    }
  } finally {
    nativePhase("fill:unlock:begin", { root, digest });
    await release();
    nativePhase("fill:unlock:end", { root, digest });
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
  const sha256 = new Bun.CryptoHasher("sha256").update(buffer).digest("hex");
  nativePhase("binary-identity", { binary: file, sha256, bytes: buffer.byteLength });
  const digest = sha256.slice(0, 32);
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
