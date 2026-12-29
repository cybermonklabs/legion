import assert from "node:assert/strict";
import { cpSync, existsSync, mkdirSync, readFileSync, realpathSync, symlinkSync, writeFileSync } from "node:fs";
import { isAbsolute, join } from "node:path";

export interface CodexLayout {
  readonly root: string;
  readonly home: string;
  readonly codexHome: string;
  readonly cwd: string;
  readonly tmp: string;
  readonly proofDir: string;
  readonly restore: boolean;
}

export function codexLayout(): CodexLayout | undefined {
  const file = process.env.HOST_RECORDS_CODEX_LAYOUT_FILE;
  if (file === undefined) return undefined;
  const layout = JSON.parse(readFileSync(file, "utf8")) as CodexLayout;
  for (const key of ["root", "home", "codexHome", "cwd", "tmp", "proofDir"] as const) {
    assert(typeof layout[key] === "string" && isAbsolute(layout[key]), `The container layout has no absolute ${key}`);
    assert(!layout[key].split("/").includes(".."), `The container layout escapes ${key}`);
  }
  assert(layout.root.startsWith("/run/legion/"), "The fixture's process state must not be inherited with the issue volume");
  assert.equal(layout.home, "/home/legion", "The role HOME must use its fresh tmpfs");
  assert(/^\/legion\/scratch\/state\/[^/]+\/codex\/[^/]+\/\d+$/.test(layout.codexHome), "CODEX_HOME does not use the daemon's issue-volume binding");
  for (const key of ["cwd", "tmp", "proofDir"] as const)
    assert(layout[key].startsWith("/legion/"), `The issue volume does not hold ${key}`);
  assert.equal(typeof layout.restore, "boolean", "The container layout does not say whether it restores a home");
  return layout;
}

export function prepareCodexLayout(layout: CodexLayout, modelUrl: string, packWork: string): void {
  for (const directory of [layout.root, layout.home, layout.codexHome, layout.cwd, layout.tmp, layout.proofDir])
    mkdirSync(directory, { recursive: true, mode: 0o700 });
  for (const [name, target] of [["c", layout.codexHome], ["h", layout.home], ["t", layout.tmp]] as const) {
    const link = join(layout.root, name);
    if (existsSync(link)) assert.equal(realpathSync(link), realpathSync(target), `The fixture's ${name} link points outside its layout`);
    else symlinkSync(target, link);
  }
  if (layout.restore && existsSync(join(layout.codexHome, "config.toml"))) {
    cpSync(join(packWork, "codex-market"), join(layout.root, "codex-market"), { recursive: true });
    const file = join(layout.codexHome, "config.toml");
    const source = readFileSync(file, "utf8");
    const matches = [...source.matchAll(/^base_url = .*$/gm)];
    assert.equal(matches.length, 1, "The retained Codex configuration has no unique model endpoint");
    writeFileSync(file, source.replace(/^base_url = .*$/m, `base_url = ${JSON.stringify(modelUrl)}`), { mode: 0o600 });
  }
}
