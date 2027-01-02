import { afterEach, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, realpathSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { delimiter, join } from "node:path";
import { loadPiDispatch, withBinFirst } from "./extension";

const scratch: string[] = [];
const sessionPath = process.env.PATH;

afterEach(() => {
  process.env.PATH = sessionPath;
  for (const directory of scratch.splice(0)) rmSync(directory, { recursive: true, force: true });
});

function directories(...names: string[]): string[] {
  const root = realpathSync(mkdtempSync(join(tmpdir(), "pi-dispatch-path-")));
  scratch.push(root);
  return names.map((name) => {
    mkdirSync(join(root, name));
    return join(root, name);
  });
}

const path = (...entries: string[]) => entries.join(delimiter);

test("prepends bin when no entry of PATH is it", () => {
  const [bin, a, b] = directories("bin", "a", "b") as [string, string, string];
  expect(withBinFirst(path(a, b), bin)).toBe(path(bin, a, b));
});

test("moves a later entry that resolves to bin's directory to the front", () => {
  const [bin, a, b] = directories("bin", "a", "b") as [string, string, string];
  const link = join(a, "..", "link-to-bin");
  symlinkSync(bin, link);
  expect(withBinFirst(path(a, link, b, `${bin}/`), bin)).toBe(path(bin, a, b));
});

test("leaves one entry for bin when it runs twice", () => {
  const [bin, a] = directories("bin", "a") as [string, string];
  const once = withBinFirst(path(a), bin);
  expect(withBinFirst(once, bin)).toBe(path(bin, a));
});

test("keeps the other entries as they are, an empty one among them", () => {
  const [bin, a] = directories("bin", "a") as [string, string];
  const missing = join(a, "missing");
  expect(withBinFirst(path(a, "", missing), bin)).toBe(path(bin, a, "", missing));
});

test("an empty or unset PATH becomes bin alone", () => {
  const [bin] = directories("bin") as [string];
  expect(withBinFirst("", bin)).toBe(bin);
  expect(withBinFirst(undefined, bin)).toBe(bin);
});

function installed(withEnvoy: boolean): { root: string; bin: string } {
  const [plugins] = directories("plugins") as [string];
  const root = join(plugins, "node_modules", "@sjawhar", "pi-dispatch");
  mkdirSync(join(root, "bin"), { recursive: true });
  if (withEnvoy) {
    const envoy = join(plugins, "node_modules", "@sjawhar", "pi-envoy");
    mkdirSync(envoy, { recursive: true });
    writeFileSync(join(envoy, "package.json"), '{"name":"@sjawhar/pi-envoy"}');
  }
  return { root, bin: join(root, "bin") };
}

test("with pi-envoy installed beside it, the factory puts the plugin's own bin first on the process's PATH, once", () => {
  const [a] = directories("a") as [string];
  const { root, bin } = installed(true);
  process.env.PATH = path(a, bin);
  loadPiDispatch(root);
  loadPiDispatch(root);
  expect(process.env.PATH).toBe(path(bin, a));
});

test("with pi-envoy in the directory beside it, as the worker image carries both, the factory puts the plugin's own bin first", () => {
  const [parent, a] = directories("legion", "a") as [string, string];
  const root = join(parent, "pi-dispatch");
  mkdirSync(join(root, "bin"), { recursive: true });
  mkdirSync(join(parent, "pi-envoy"));
  writeFileSync(join(parent, "pi-envoy", "package.json"), '{"name":"@sjawhar/pi-envoy"}');
  process.env.PATH = path(a);
  loadPiDispatch(root);
  expect(process.env.PATH).toBe(path(join(root, "bin"), a));
});

test("without pi-envoy installed beside it, the factory refuses to load, names @sjawhar/pi-envoy, and leaves no dispatch of its own on PATH", () => {
  const [a] = directories("a") as [string];
  const { root, bin } = installed(false);
  process.env.PATH = path(bin, a, `${bin}/`);
  expect(() => loadPiDispatch(root)).toThrow("@sjawhar/pi-envoy");
  expect(process.env.PATH).toBe(path(a));
});
