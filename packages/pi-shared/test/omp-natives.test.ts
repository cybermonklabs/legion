import { expect, test } from "bun:test";
import { chmod, copyFile, realpath, symlink, writeFile } from "node:fs/promises";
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
