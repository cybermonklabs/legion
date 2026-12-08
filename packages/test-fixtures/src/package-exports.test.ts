import { expect, test } from "bun:test";
import { realpathSync } from "node:fs";
import { basename } from "node:path";

// What another package can import of this one, read through Bun's resolver as an import reads it.
// The `./*` export makes each module of `src/` the subpath of its own name, and the two `null`
// exports keep this package's tests and `remove-trees.ts`, the script `temporary-directories.ts`
// runs by path, out of reach. Each name below also resolves by relative path, so a refusal is the
// export map's, never a module that is missing.

/** The real path of the file `specifier` names, resolved from this directory; throws where the
 *  resolver refuses it. */
function resolved(specifier: string): string {
  return realpathSync(Bun.resolveSync(specifier, import.meta.dir));
}

/** The file `@legion/test-fixtures/<name>` loads, or "refused". */
function throughPackage(name: string): string {
  try {
    return resolved(`@legion/test-fixtures/${name}`);
  } catch {
    return "refused";
  }
}

test("a module of src/ is the export of its own name", () => {
  for (const name of ["deadline", "temporary-directories"]) {
    expect(throughPackage(name)).toBe(resolved(`./${name}`));
  }
});

// Catches: a dropped `"./*.test": null` or `"./remove-trees": null`, after which `./*` hands that
// module to any package that names it.
test("a test file and remove-trees.ts resolve by path and never through the package", () => {
  for (const name of [basename(import.meta.file, ".ts"), "remove-trees"]) {
    expect(basename(resolved(`./${name}`))).toBe(`${name}.ts`);
    expect(throughPackage(name)).toBe("refused");
  }
});
