"""make_project.py DIR [N]: writes a TypeScript project of N test files for `bun test`.

Deterministic: the same DIR content for the same N. Every test asserts a value that the generator
knows, so an edit to what the test reads makes a run from nothing fail.
Ways a test reaches something outside itself: an import, a second import through a symbolic link,
a dynamic import, a JSON data file, a text data file, a listing of a directory, a path that is not
there, an environment variable, a started program, and a file that the test writes itself.
"""

import os
import pathlib
import sys

SPIN = 30000  # a deterministic loop, so that a test takes a few milliseconds


def lib(i: int) -> str:
    k = 1000 + i * 7
    return f"""export const K{i:02d} = {k};

export function f{i:02d}(n: number): number {{
  let s = 0;
  for (let j = 0; j < {SPIN}; j++) s = (s * 31 + j) % 1000003;
  if (s === -1) return -1;
  return n * n + K{i:02d};
}}
"""


def main() -> None:
    root = pathlib.Path(sys.argv[1])
    count = int(sys.argv[2]) if len(sys.argv) > 2 else 100
    libs = 20
    (root / "src").mkdir(parents=True, exist_ok=True)
    (root / "data").mkdir(exist_ok=True)
    (root / "bin").mkdir(exist_ok=True)
    (root / "tests").mkdir(exist_ok=True)
    (root / "out").mkdir(exist_ok=True)
    (root / "package.json").write_text('{\n  "name": "fourth-demo",\n  "private": true\n}\n')
    for i in range(libs):
        (root / "src" / f"lib{i:02d}.ts").write_text(lib(i))
    # one module that many tests reach through a symbolic link
    (root / "src" / "shared.ts").write_text('export const TAG = "shared-1";\nexport function tag(): string {\n  return TAG;\n}\n')
    link = root / "src" / "linked.ts"
    if link.is_symlink() or link.exists():
        link.unlink()
    os.symlink("shared.ts", link)
    # modules that only a dynamic import reaches
    for i in range(4):
        (root / "src" / f"dyn{i}.ts").write_text(f'export const NAME = "dyn{i}-a";\n')
    for i in range(count):
        (root / "data" / f"d{i:03d}.json").write_text(f'{{"value": {i * 3 + 11}}}\n')
    (root / "data" / "words.txt").write_text("alpha\nbeta\ngamma\n")
    (root / "bin" / "emit.sh").write_text('#!/bin/sh\necho "emit-7"\n')
    os.chmod(root / "bin" / "emit.sh", 0o755)
    (root / "bin" / "count.js").write_text('const n = process.argv[2] | 0;\nconsole.log(n * 2);\n')
    (root / ".gitignore").write_text("out/\nstore/\n")
    for i in range(count):
        (root / "tests" / f"t{i:03d}.test.ts").write_text(test(i, libs, count))
    print(f"{count} test files, {libs} modules, in {root}")


def test(i: int, libs: int, count: int) -> str:
    a, b = i % libs, (i * 7 + 3) % libs
    out = [f'import {{ test, expect }} from "bun:test";',
           f'import {{ f{a:02d} }} from "../src/lib{a:02d}";']
    if b != a:
        out.append(f'import {{ f{b:02d} }} from "../src/lib{b:02d}";')
    kind = i % 10
    if kind in (1, 6):
        out.append('import { readFileSync } from "node:fs";')
    if kind == 2:
        out.append('import { readdirSync, existsSync } from "node:fs";')
    if kind == 3:
        out.append('import { tag } from "../src/linked";')
    if kind == 7:
        out.append('import { writeFileSync } from "node:fs";')
    out.append("")
    out.append(f'test("lib{a:02d} of t{i:03d}", () => {{')
    out.append(f"  expect(f{a:02d}({i})).toBe({i * i + 1000 + a * 7});")
    if b != a:
        out.append(f"  expect(f{b:02d}({i})).toBe({i * i + 1000 + b * 7});")
    out.append("});")
    out.append("")
    if kind == 1:
        out.append(f'test("data of t{i:03d}", () => {{')
        out.append(f'  const d = JSON.parse(readFileSync("data/d{i:03d}.json", "utf8"));')
        out.append(f"  expect(d.value).toBe({i * 3 + 11});")
        out.append("});")
    elif kind == 2:
        out.append(f'test("the directory of t{i:03d}", () => {{')
        out.append('  const names = readdirSync("data").filter((n) => n.endsWith(".json"));')
        out.append(f"  expect(names.length).toBe({count});")
        out.append('  expect(existsSync("data/absent.txt")).toBe(false);')
        out.append("});")
    elif kind == 3:
        out.append(f'test("through the link of t{i:03d}", () => {{')
        out.append('  expect(tag()).toBe("shared-1");')
        out.append("});")
    elif kind == 4:
        out.append(f'test("the environment of t{i:03d}", () => {{')
        out.append('  expect(process.env.FOURTH_MODE ?? "plain").toBe("plain");')
        out.append("});")
    elif kind == 5:
        out.append(f'test("a program of t{i:03d}", () => {{')
        out.append('  const got = Bun.spawnSync(["./bin/emit.sh"]);')
        out.append('  expect(new TextDecoder().decode(got.stdout).trim()).toBe("emit-7");')
        out.append("});")
    elif kind == 6:
        out.append(f'test("the words of t{i:03d}", () => {{')
        out.append('  const lines = readFileSync("data/words.txt", "utf8").trim().split("\\n");')
        out.append("  expect(lines.length).toBe(3);")
        out.append('  expect(lines[0]).toBe("alpha");')
        out.append("});")
    elif kind == 7:
        out.append(f'test("what t{i:03d} writes", () => {{')
        out.append(f'  writeFileSync("out/t{i:03d}.txt", "value " + f{a:02d}(2) + "\\n");')
        out.append(f"  expect(f{a:02d}(2)).toBe({4 + 1000 + a * 7});")
        out.append("});")
    elif kind == 8:
        out.append(f'test("what t{i:03d} loads later", async () => {{')
        out.append(f'  const m = await import("../src/dyn{i % 4}.ts");')
        out.append(f'  expect(m.NAME).toBe("dyn{i % 4}-a");')
        out.append("});")
    elif kind == 9:
        out.append(f'test("a started program of t{i:03d}", () => {{')
        out.append('  const got = Bun.spawnSync(["node", "bin/count.js", "21"]);')
        out.append('  expect(new TextDecoder().decode(got.stdout).trim()).toBe("42");')
        out.append("});")
    return "\n".join(out) + "\n"


if __name__ == "__main__":
    main()
