import { expect, test } from "bun:test";
import { chmod, copyFile, mkdir, realpath, symlink, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { resolveBinary } from "./omp-natives";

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
