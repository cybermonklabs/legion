import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { closeSync, constants, openSync } from "node:fs";
import {
  chmod,
  copyFile,
  lstat,
  mkdir,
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
import { tmpdir } from "node:os";
import * as path from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, timeLeft } from "@legion/test-fixtures/wait";
import * as ompNatives from "./omp-natives";
import { backingStages, reopenHeld, resolveBinary } from "./omp-natives";

const directory = temporaryDirectories("omp-natives-resolve");

const wrapperText = `#!/bin/sh
# agent-session omp wrapper: installed entry point
real="$(dirname -- "$(readlink -f -- "$0")")/omp.real"
exec "$real" "$@"
`;
const scriptText = '#!/bin/sh\nexec /opt/omp/bin/omp.real "$@"\n';
const unsafe = "must name a regular executable of the same owner";
const notCompiled = "which is not a compiled executable";

type File = { readonly kind: "script" | "binary"; readonly mode: number };
const script: File = { kind: "script", mode: 0o755 };
const binary: File = { kind: "binary", mode: 0o755 };

const rows: readonly {
  readonly name: string;
  readonly linked: boolean;
  readonly besideWrapper: File;
  readonly beside?: File;
  readonly takes?: "wrapper" | "entry";
  readonly refused?: string;
}[] = [
  {
    name: "a script beside the wrapper and the binary beside the entry",
    linked: true,
    besideWrapper: script,
    beside: binary,
    takes: "entry",
  },
  {
    name: "the binary beside the wrapper and beside the entry",
    linked: true,
    besideWrapper: binary,
    beside: binary,
    takes: "wrapper",
  },
  {
    name: "the binary beside an entry that is the wrapper",
    linked: false,
    besideWrapper: binary,
    takes: "wrapper",
  },
  {
    name: "a nonexecutable binary beside the wrapper and the binary beside the entry",
    linked: true,
    besideWrapper: { kind: "binary", mode: 0o644 },
    beside: binary,
    refused: unsafe,
  },
  {
    name: "a script beside the wrapper and nothing beside the entry",
    linked: true,
    besideWrapper: script,
    refused: notCompiled,
  },
  {
    name: "a script beside the wrapper and beside the entry",
    linked: true,
    besideWrapper: script,
    beside: script,
    refused: notCompiled,
  },
  {
    name: "a script beside the wrapper and a group-writable binary beside the entry",
    linked: true,
    besideWrapper: script,
    beside: { kind: "binary", mode: 0o775 },
    refused: unsafe,
  },
  {
    name: "a script beside an entry that is the wrapper",
    linked: false,
    besideWrapper: script,
    refused: notCompiled,
  },
];

async function place(file: File, at: string): Promise<void> {
  if (file.kind === "script") {
    await writeFile(at, scriptText);
  } else {
    const compiled = Bun.which("true");
    if (compiled === null)
      throw new Error("no true command on PATH to stand for Oh My Pi's binary");
    await copyFile(compiled, at);
  }
  await chmod(at, file.mode);
}

for (const row of rows) {
  test(`resolveBinary: ${row.name}`, async () => {
    const wrapperDir = directory("wrapper");
    const entryDir = directory("entry");
    const wrapper = path.join(wrapperDir, "omp");
    await writeFile(wrapper, wrapperText);
    await chmod(wrapper, 0o755);
    await place(row.besideWrapper, `${wrapper}.real`);
    let entry = wrapper;
    if (row.linked) {
      entry = path.join(entryDir, "omp");
      await symlink(wrapper, entry);
    }
    if (row.beside !== undefined) await place(row.beside, path.join(entryDir, "omp.real"));
    const resolving = resolveBinary(entry);
    if (row.refused !== undefined) {
      await expect(resolving).rejects.toThrow(row.refused);
      return;
    }
    const dir = await realpath(row.takes === "entry" ? entryDir : wrapperDir);
    expect(await resolving).toBe(path.join(dir, "omp.real"));
  });
}

const unsafeRows: readonly {
  readonly name: string;
  readonly wrapperMode: number;
  readonly backing?: { readonly at: "file" | "link" | "directory"; readonly mode: number };
}[] = [
  { name: "missing backing file", wrapperMode: 0o755 },
  { name: "symlink backing file", wrapperMode: 0o755, backing: { at: "link", mode: 0o755 } },
  { name: "directory backing file", wrapperMode: 0o755, backing: { at: "directory", mode: 0o755 } },
  { name: "group-writable backing file", wrapperMode: 0o755, backing: { at: "file", mode: 0o775 } },
  { name: "nonexecutable backing file", wrapperMode: 0o755, backing: { at: "file", mode: 0o644 } },
  { name: "world-writable wrapper", wrapperMode: 0o757, backing: { at: "file", mode: 0o755 } },
];

for (const row of unsafeRows) {
  test(`resolveBinary refuses an installation: ${row.name}`, async () => {
    const wrapperDir = directory("wrapper");
    const entryDir = directory("entry");
    const wrapper = path.join(wrapperDir, "omp");
    await writeFile(wrapper, wrapperText);
    await chmod(wrapper, row.wrapperMode);
    const backing = `${wrapper}.real`;
    if (row.backing?.at === "directory") {
      await mkdir(backing);
      await chmod(backing, row.backing.mode);
    } else if (row.backing !== undefined) {
      const file = row.backing.at === "link" ? `${backing}.target` : backing;
      await place({ kind: "binary", mode: row.backing.mode }, file);
      if (file !== backing) await symlink(file, backing);
    }
    const entry = path.join(entryDir, "omp");
    await symlink(wrapper, entry);
    await place(binary, path.join(entryDir, "omp.real"));
    const resolving = resolveBinary(entry);
    if (row.backing === undefined) {
      await expect(resolving).rejects.toMatchObject({ cause: { code: "ENOENT" } });
    } else {
      await expect(resolving).rejects.toThrow(unsafe);
    }
  });
}

for (const row of [
  {
    name: "a script beside the wrapper and a binary in the lexical parent",
    besideWrapper: script,
    takes: "entry",
  },
  {
    name: "the binary beside the wrapper and no lexical parent",
    besideWrapper: binary,
    takes: "wrapper",
  },
] as const) {
  test(`resolveBinary resolves a link in the entry path before the .. after it: ${row.name}`, async () => {
    const root = directory("dotdot");
    const wrapperDir = path.join(root, "wrapper");
    const entryDir = path.join(root, "physical", "bin");
    const lexical = path.join(root, "lexical");
    const nested = path.join(root, "physical", "nested");
    for (const dir of [wrapperDir, entryDir, nested, lexical])
      await mkdir(dir, { recursive: true });
    await symlink(nested, path.join(lexical, "link"));
    const wrapper = path.join(wrapperDir, "omp");
    await writeFile(wrapper, wrapperText);
    await chmod(wrapper, 0o755);
    await place(row.besideWrapper, `${wrapper}.real`);
    await symlink(wrapper, path.join(entryDir, "omp"));
    await place(binary, path.join(entryDir, "omp.real"));
    if (row.takes === "entry") {
      await mkdir(path.join(lexical, "bin"));
      await place(binary, path.join(lexical, "bin", "omp.real"));
    }
    const entry = `${path.join(lexical, "link")}/../bin/omp`;
    const dir = await realpath(row.takes === "entry" ? entryDir : wrapperDir);
    expect(await resolveBinary(entry)).toBe(path.join(dir, "omp.real"));
  });
}

async function linkedInstall(first: File = binary, second: File = binary) {
  const wrapper = path.join(await realpath(directory("repair-wrapper")), "omp");
  const entry = path.join(await realpath(directory("repair-entry")), "omp");
  await writeFile(wrapper, wrapperText, { mode: 0o755 });
  await symlink(wrapper, entry);
  await place(first, `${wrapper}.real`);
  await place(second, `${entry}.real`);
  return { entry, backing: `${wrapper}.real`, fallback: `${entry}.real` };
}

function errorCode(error: unknown): unknown {
  if (!(error instanceof Error)) return undefined;
  return (error as NodeJS.ErrnoException).code ?? errorCode(error.cause);
}

const normalStages = ["lstat", "held", "read", "final"];
const executeOnlyStages = ["lstat", "held", "final"];
const replaced = "changed while it was checked";
const permissionMode = { kind: "binary", mode: 0o111 } as const;

for (const row of [
  { name: "execute-only", stages: executeOnlyStages, permission: true },
  {
    name: "execute-only-swap-after-hold",
    stages: executeOnlyStages,
    permission: true,
    refuses: replaced,
  },
  { name: "readable", stages: normalStages },
  { name: "stable", stages: normalStages },
  { name: "replace-link", stages: ["lstat"], refuses: replaced },
  { name: "replace-file", stages: ["lstat"], refuses: replaced },
  { name: "execute-only-replaced", stages: ["lstat"], permission: true, refuses: replaced },
  { name: "replace-fifo", stages: ["lstat"], refuses: replaced },
  { name: "swap-after-hold", stages: normalStages, refuses: replaced },
  { name: "swap-back-after-hold", stages: normalStages },
  { name: "denied-readable", stages: ["lstat", "held"], permissionError: true },
  { name: "unreadable-second", permission: true, permissionError: true },
] as const) {
  test.skipIf("permission" in row && process.geteuid?.() === 0)(
    `resolver repair: ${row.name}`,
    async () => {
      const second = row.name === "unreadable-second";
      const firstFile = second ? script : "permission" in row ? permissionMode : binary;
      const { entry, backing, fallback } = await linkedInstall(
        firstFile,
        second ? permissionMode : binary
      );
      const original = `${backing}.original`;
      const stages: string[] = [];
      const fallbackStages: string[] = [];
      let dataError: unknown;
      const before = await lstat(backing, { bigint: true });
      if ("permission" in row) {
        const executable = second ? fallback : backing;
        expect(Bun.spawnSync([executable]).exitCode).toBe(0);
        expect(
          errorCode(
            await Promise.resolve()
              .then(() => closeSync(openSync(executable, "r")))
              .catch((error: unknown) => error)
          )
        ).toBe("EACCES");
      }
      if (row.name === "readable") {
        await chmod(backing, 0o111);
        await chmod(backing, 0o755);
      }
      backingStages.observe = async (stage, candidate) => {
        if (stage === "identity") return;
        if (candidate === fallback) {
          fallbackStages.push(stage);
          return;
        }
        expect(candidate).toBe(backing);
        stages.push(stage);
        if (stage === "lstat" && row.name === "replace-link") {
          await rename(backing, original);
          await symlink(original, backing);
          const followed = await stat(backing, { bigint: true });
          expect([followed.dev, followed.ino]).toEqual([before.dev, before.ino]);
          expect(
            errorCode(
              await Promise.resolve()
                .then(() => closeSync(openSync(backing, constants.O_RDONLY | constants.O_NOFOLLOW)))
                .catch((error: unknown) => error)
            )
          ).toBe("ELOOP");
        } else if (
          (stage === "lstat" &&
            (row.name === "replace-file" || row.name === "execute-only-replaced")) ||
          (stage === "held" && row.name === "execute-only-swap-after-hold")
        ) {
          await rename(backing, original);
          await place(firstFile, backing);
          expect((await lstat(backing, { bigint: true })).ino).not.toBe(before.ino);
        } else if (stage === "lstat" && row.name === "replace-fifo") {
          await rename(backing, original);
          expect(Bun.spawnSync(["mkfifo", backing]).exitCode).toBe(0);
        } else if (
          stage === "held" &&
          (row.name === "swap-after-hold" || row.name === "swap-back-after-hold")
        ) {
          await rename(backing, original);
          await place(script, backing);
        } else if (stage === "read" && row.name === "swap-back-after-hold") {
          await rename(backing, `${backing}.script`);
          await rename(original, backing);
        }
      };
      if (row.name === "denied-readable") {
        backingStages.openData = () =>
          Promise.reject(Object.assign(new Error("denied"), { code: "EACCES" }));
      } else if (row.name === "execute-only-swap-after-hold") {
        backingStages.openData = async (fd, candidate) => {
          try {
            return await reopenHeld(fd, candidate);
          } catch (error) {
            dataError = error;
            throw error;
          }
        };
      }
      try {
        let resolution = resolveBinary(entry);
        if (row.name === "replace-fifo") {
          let answered = false;
          const answer = resolution.finally(() => {
            answered = true;
          });
          resolution = settled(
            "the resolver's answer for a FIFO put in place of omp.real",
            answer
          ).catch((error: unknown) => {
            // The resolver has not answered: with Bun 1.4.4, main's resolver holds the FIFO open
            // for reading and waits for bytes that no writer sends. Opening the FIFO for writing
            // and closing it again ends that read with no bytes; ENXIO means no reader holds it.
            // The wait's own error stays the thrown one; a failed writer open is added to it.
            if (!answered) {
              try {
                closeSync(openSync(backing, constants.O_WRONLY | constants.O_NONBLOCK));
              } catch (opened) {
                if (errorCode(opened) !== "ENXIO") {
                  const gaveUp = error instanceof Error ? error.message : String(error);
                  throw new Error(
                    `${gaveUp}; the writer open that would release it failed: ${String(opened)}`,
                    {
                      cause: error,
                    }
                  );
                }
              }
            }
            throw error;
          });
        }
        if ("refuses" in row) {
          await expect(resolution).rejects.toThrow(row.refuses);
        } else if ("permissionError" in row) {
          const error = await resolution.catch((error: unknown) => error);
          expect(errorCode(error)).toBe("EACCES");
          if (second) {
            expect(String(error)).toContain(fallback);
            expect(String(error)).not.toContain("/proc/self/fd/");
          }
        } else {
          expect(await resolution).toBe(backing);
        }
        if (row.stages !== undefined) expect(stages).toEqual([...row.stages]);
        if (!second) expect(fallbackStages).toEqual([]);
        if (row.name === "execute-only-swap-after-hold") {
          expect(errorCode(dataError)).toBe("EACCES");
        }
      } finally {
        delete backingStages.observe;
        delete backingStages.openData;
      }
    }
  );
}

for (const blocked of [true, false]) {
  test.skipIf(blocked && process.geteuid?.() === 0)(
    `resolver repair: ${blocked ? "blocked" : "searchable"}-dotdot`,
    async () => {
      const root = await realpath(directory("repair-dotdot"));
      const denied = path.join(root, "blocked");
      const entry = path.join(root, "omp");
      await mkdir(denied, { mode: blocked ? 0o600 : 0o700 });
      await writeFile(entry, wrapperText, { mode: 0o755 });
      await place(binary, `${entry}.real`);
      const raw = `${denied}/../omp`;
      try {
        expect((await stat(path.resolve(raw))).isFile()).toBe(true);
        if (blocked) {
          expect(errorCode(await stat(raw).catch((error: unknown) => error))).toBe("EACCES");
          expect(errorCode(await resolveBinary(raw).catch((error: unknown) => error))).toBe(
            "EACCES"
          );
        } else {
          expect((await stat(raw)).isFile()).toBe(true);
          expect(await resolveBinary(raw)).toBe(`${entry}.real`);
        }
      } finally {
        await chmod(denied, 0o700);
      }
    }
  );
}

test("resolver repair: plain-entry", async () => {
  const entry = path.join(await realpath(directory("repair-plain")), "omp");
  await place(binary, entry);
  expect(await resolveBinary(entry)).toBe(entry);
});

test("resolver repair: full-width identity", () => {
  const same = { dev: 1n, ino: 9007199254740992n };
  const diff = { dev: 1n, ino: 9007199254740993n };
  expect(Number(same.ino)).toBe(Number(diff.ino));
  expect(ompNatives.sameIdentity(same, diff)).toBe(false);
  expect(ompNatives.sameIdentity(same, { ...same })).toBe(true);
});

test("resolver repair: resolver compares bigint identities", async () => {
  const { entry, backing } = await linkedInstall();
  const types: string[] = [];
  backingStages.observe = (stage, candidate, detail) => {
    if (stage !== "identity") return;
    expect(candidate).toBe(backing);
    types.push(
      typeof detail?.snap.ino,
      typeof detail?.held.ino,
      typeof detail?.snap.dev,
      typeof detail?.held.dev
    );
  };
  try {
    expect(await resolveBinary(entry)).toBe(backing);
    expect(types).toEqual(["bigint", "bigint", "bigint", "bigint"]);
  } finally {
    delete backingStages.observe;
  }
});

// The installed-image rows. A build Job of an installed image names its Oh My Pi entry in
// LEGION_TEST_INSTALLED_ENTRY (scripts/e2e/omp-natives-installed.sh runs them there); elsewhere
// they skip. Each row runs its production writer in a new Bun process with a from-scratch
// environment and a cache of its own, so the memoized cache of one row cannot answer the next,
// and compares the result with what an independent run of the installed executable gives.

const installedEntry = process.env.LEGION_TEST_INSTALLED_ENTRY || undefined;

const ompNativesModule = path.join(import.meta.dir, "omp-natives.ts");

const installedResultMark = "installed natives result: ";

type InstalledRow = "ordinary-fill" | "private-build-fill" | "built-size" | "ordinary-size";

const installedDriver = `import { mkdir } from "node:fs/promises";
import * as path from "node:path";
import * as natives from ${JSON.stringify(ompNativesModule)};

const [row, entry, scratch] = process.argv.slice(2);
let result;
if (row === "ordinary-fill") {
  result = await natives.nativesCache(entry);
} else if (row === "private-build-fill") {
  result = await natives.populatePrivateBuildNatives(path.join(scratch, "private-build"), entry);
} else if (row === "built-size" || row === "ordinary-size") {
  result = path.join(scratch, row, "cache");
  await mkdir(path.dirname(result), { recursive: true, mode: 0o700 });
  if (row === "built-size") await natives.writeBuiltSize(result, entry);
  else await natives.writeOrdinaryCacheSize(result, entry);
} else {
  throw new Error("no installed natives row " + row);
}
console.log(${JSON.stringify(installedResultMark)} + JSON.stringify(result));
`;

function requireBuildJob(): void {
  if (!process.env.KUBERNETES_SERVICE_HOST) {
    throw new Error(
      "KUBERNETES_SERVICE_HOST is unset, so this is no build Job's pod: an installed executable runs only there"
    );
  }
  if (process.env.OMP_SESSION_ID !== undefined) {
    throw new Error(
      "OMP_SESSION_ID is set, so this runs in an agent's session: an installed executable runs only in a build Job's pod"
    );
  }
}

/** A fresh directory with fresh HOME and TMPDIR directories in it. */
async function scratchHome(scratch: string, name: string) {
  const home = path.join(scratch, `${name}-home`);
  const tmp = path.join(scratch, `${name}-tmp`);
  const cwd = path.join(scratch, `${name}-cwd`);
  for (const dir of [home, tmp, cwd]) await mkdir(dir, { mode: 0o700 });
  return { home, tmp, cwd };
}

async function runBounded(
  what: string,
  argv: readonly string[],
  cwd: string,
  env: Record<string, string>
): Promise<string> {
  const left = timeLeft();
  if (left <= 1_000) throw new Error(`${what} has no time left in its row to run`);
  const run = Bun.spawn([...argv], {
    cwd,
    env,
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
    timeout: Math.floor(left - 1_000),
    killSignal: "SIGKILL",
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(run.stdout).text(),
    new Response(run.stderr).text(),
    run.exited,
  ]);
  if (code !== 0) {
    throw new Error(`${what} exited ${code} (signal ${run.signalCode}):\n${stdout}\n${stderr}`);
  }
  return stdout;
}

/** Runs one row's production writer in a new Bun process; returns the path the writer gives. */
async function runInstalledRow(
  row: InstalledRow,
  entry: string,
  scratch: string,
  extra: Record<string, string> = {}
): Promise<string> {
  const { home, tmp, cwd } = await scratchHome(scratch, "driver");
  const driver = path.join(scratch, "driver.ts");
  await writeFile(driver, installedDriver, { mode: 0o600 });
  const stdout = await runBounded(
    `the ${row} driver`,
    [process.execPath, driver, row, entry, scratch],
    cwd,
    {
      ...bunCacheOff,
      HOME: home,
      TMPDIR: tmp,
      PATH: "/usr/bin:/bin",
      LEGION_PROOF_DEADLINE_MS: String(Math.floor(Date.now() + timeLeft() - 2_000)),
      ...extra,
    }
  );
  const line = stdout.split("\n").findLast((text) => text.startsWith(installedResultMark));
  if (line === undefined) throw new Error(`the ${row} driver printed no result:\n${stdout}`);
  return JSON.parse(line.slice(installedResultMark.length)) as string;
}

async function isElf(file: string): Promise<boolean> {
  const handle = await open(file, constants.O_RDONLY | constants.O_NOFOLLOW);
  try {
    const header = Buffer.alloc(4);
    const { bytesRead } = await handle.read(header, 0, 4, 0);
    return bytesRead === 4 && header.equals(Buffer.from([0x7f, 0x45, 0x4c, 0x46]));
  } finally {
    await handle.close();
  }
}

/**
 * The compiled executable an installed entry runs, found without resolveBinary: the first ELF
 * file of the entry's own target, the `.real` beside that target, and the `omp.real` beside the
 * entry.
 */
async function independentlyResolved(entry: string): Promise<string> {
  const target = await realpath(entry);
  const candidates = [
    target,
    `${target}.real`,
    path.join(await realpath(path.dirname(entry)), "omp.real"),
  ];
  for (const candidate of candidates) {
    const info = await lstat(candidate).catch(() => undefined);
    if (info?.isFile() && (await isElf(candidate))) return candidate;
  }
  throw new Error(
    `${entry} leads to no compiled executable: none of ${candidates.join(", ")} is one`
  );
}

/** Runs the compiled executable as the natives fill does, in a fresh HOME; returns its natives. */
async function independentExtraction(resolved: string, scratch: string): Promise<string> {
  const { home, tmp, cwd } = await scratchHome(scratch, "independent");
  await runBounded(
    `${resolved} config get under the fresh HOME ${home}`,
    [resolved, "config", "get", "compaction.remoteEndpoint", "--json"],
    cwd,
    { ...bunCacheOff, HOME: home, TMPDIR: tmp, PATH: "/usr/bin:/bin" }
  );
  return path.join(home, ".omp", "natives");
}

type NativeFile = { readonly size: number; readonly sha256: string };

async function nativeTree(dir: string): Promise<Map<string, NativeFile>> {
  const files = new Map<string, NativeFile>();
  const walk = async (at: string): Promise<void> => {
    for (const entry of await readdir(at, { withFileTypes: true })) {
      const file = path.join(at, entry.name);
      if (entry.isDirectory()) {
        await walk(file);
        continue;
      }
      if (!entry.isFile()) throw new Error(`${file} is not a regular file`);
      const bytes = await readFile(file);
      files.set(path.relative(dir, file), {
        size: bytes.length,
        sha256: createHash("sha256").update(bytes).digest("hex"),
      });
    }
  };
  await walk(dir);
  return files;
}

/** The ways the fill at `fill` differs from the independent extraction at `independent`. */
async function compareNativeTrees(independent: string, fill: string): Promise<string[]> {
  const want = await nativeTree(independent).catch((error: NodeJS.ErrnoException) => {
    if (error.code === "ENOENT") return new Map<string, NativeFile>();
    throw error;
  });
  if (want.size === 0) return [`independent extraction is empty: ${independent} holds no file`];
  const got = await nativeTree(fill);
  const faults: string[] = [];
  for (const [name, extracted] of [...want].sort(([a], [b]) => a.localeCompare(b))) {
    const filled = got.get(name);
    if (filled === undefined) faults.push(`${name} is missing from the fill ${fill}`);
    else if (filled.size !== extracted.size) {
      faults.push(
        `${name} has size ${filled.size} in the fill and ${extracted.size} in the independent extraction`
      );
    } else if (filled.sha256 !== extracted.sha256) {
      faults.push(
        `${name} has sha256 ${filled.sha256} in the fill and ${extracted.sha256} in the independent extraction`
      );
    }
  }
  for (const name of [...got.keys()].sort()) {
    if (!want.has(name)) faults.push(`${name} is extra in the fill ${fill}`);
  }
  return faults;
}

/** The ways a size sidecar differs from fs.stat of the file it describes. */
async function compareSizeSidecar(sidecar: string, resolved: string): Promise<string[]> {
  const held = await readFile(sidecar, "utf8");
  const size = String((await stat(resolved)).size);
  return held === size
    ? []
    : [`${sidecar} holds ${JSON.stringify(held)}, but ${resolved} is ${size} bytes`];
}

/** Keeps a row's comparison for the Job's archive, under this process's TMPDIR. */
async function keepEvidence(row: InstalledRow, evidence: Record<string, unknown>): Promise<void> {
  const dir = path.join(tmpdir(), "installed-natives-evidence");
  await mkdir(dir, { recursive: true, mode: 0o700 });
  await writeFile(path.join(dir, `${row}.json`), `${JSON.stringify(evidence, null, 2)}\n`);
}

const installedFills: readonly {
  readonly name: string;
  readonly row: InstalledRow;
  readonly extra: (scratch: string) => Record<string, string>;
}[] = [
  {
    name: "installed natives: ordinary fill",
    row: "ordinary-fill",
    extra: (scratch) => ({ XDG_CACHE_HOME: path.join(scratch, "xdg-cache") }),
  },
  { name: "installed natives: private-build fill", row: "private-build-fill", extra: () => ({}) },
];

for (const { name, row, extra } of installedFills) {
  test.skipIf(installedEntry === undefined)(name, async () => {
    requireBuildJob();
    const entry = installedEntry as string;
    const scratch = await realpath(directory(row));
    const fill = await runInstalledRow(row, entry, scratch, extra(scratch));
    const resolved = await independentlyResolved(entry);
    const independent = await independentExtraction(resolved, scratch);
    const faults = await compareNativeTrees(independent, fill);
    await keepEvidence(row, {
      entry,
      resolved,
      fill,
      independent,
      files: Object.fromEntries(await nativeTree(independent).catch(() => new Map())),
      faults,
    });
    expect(faults).toEqual([]);
  });
}

const installedSizes: readonly { readonly name: string; readonly row: InstalledRow }[] = [
  { name: "installed natives: writeBuiltSize", row: "built-size" },
  { name: "installed natives: writeOrdinaryCacheSize", row: "ordinary-size" },
];

for (const { name, row } of installedSizes) {
  test.skipIf(installedEntry === undefined)(name, async () => {
    requireBuildJob();
    const entry = installedEntry as string;
    const scratch = await realpath(directory(row));
    const cache = await runInstalledRow(row, entry, scratch);
    const resolved = await independentlyResolved(entry);
    const sidecar = `${cache}.size`;
    const faults = await compareSizeSidecar(sidecar, resolved);
    await keepEvidence(row, {
      entry,
      resolved,
      sidecar,
      held: await readFile(sidecar, "utf8"),
      size: (await stat(resolved)).size,
      faults,
    });
    expect(faults).toEqual([]);
  });
}

async function plantNatives(dir: string, files: Record<string, string>): Promise<void> {
  await mkdir(dir, { recursive: true });
  for (const [name, text] of Object.entries(files)) await writeFile(path.join(dir, name), text);
}

test("installed natives control: changed native file", async () => {
  const natives = {
    "pi_natives.linux-x64-modern.node": "a native module of this platform",
    "pi_natives.linux-x64-baseline.node": "another native module of this platform",
  };
  const changed = "pi_natives.linux-x64-modern.node";
  const planted = async (plant: (independent: string, fill: string) => Promise<void>) => {
    const scratch = directory("control-natives");
    const independent = path.join(scratch, "independent");
    const fill = path.join(scratch, "fill");
    await plantNatives(independent, natives);
    await plantNatives(fill, natives);
    await plant(independent, fill);
    return compareNativeTrees(independent, fill);
  };
  expect(await planted(async () => {})).toEqual([]);
  const flipped = await planted(async (_, fill) => {
    const bytes = Buffer.from(natives[changed]);
    bytes[bytes.length >> 1] = (bytes[bytes.length >> 1] ?? 0) ^ 1;
    await writeFile(path.join(fill, changed), bytes);
  });
  expect(flipped).toHaveLength(1);
  expect(flipped[0]).toStartWith(`${changed} has sha256 `);
  expect(await planted((_, fill) => writeFile(path.join(fill, changed), "short"))).toEqual([
    `${changed} has size 5 in the fill and ${natives[changed].length} in the independent extraction`,
  ]);
  const deleted = await planted((_, fill) => rm(path.join(fill, changed)));
  expect(deleted).toHaveLength(1);
  expect(deleted[0]).toStartWith(`${changed} is missing from the fill `);
  const empty = await planted(async (independent) => {
    for (const name of Object.keys(natives)) await rm(path.join(independent, name));
  });
  expect(empty).toHaveLength(1);
  expect(empty[0]).toStartWith("independent extraction is empty: ");
});

test("installed natives control: wrong size", async () => {
  const scratch = directory("control-size");
  const resolved = path.join(scratch, "omp.real");
  await writeFile(resolved, "0123456789");
  const sidecar = path.join(scratch, "cache.size");
  await writeFile(sidecar, "10");
  expect(await compareSizeSidecar(sidecar, resolved)).toEqual([]);
  for (const held of ["11", "9", "10\n", ""]) {
    await writeFile(sidecar, held);
    expect(await compareSizeSidecar(sidecar, resolved)).toEqual([
      `${sidecar} holds ${JSON.stringify(held)}, but ${resolved} is 10 bytes`,
    ]);
  }
});
