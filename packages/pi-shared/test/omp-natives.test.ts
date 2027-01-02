import { expect, test } from "bun:test";
import { closeSync, constants, openSync } from "node:fs";
import {
  chmod,
  copyFile,
  lstat,
  mkdir,
  realpath,
  rename,
  stat,
  symlink,
  writeFile,
} from "node:fs/promises";
import * as path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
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
