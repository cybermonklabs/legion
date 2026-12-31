import { chmod, copyFile, mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { parseArgs } from "node:util";

type ReleaseList = {
  binaries: Record<string, { plugins: string[]; floating?: boolean }>;
  targets: Record<string, string>;
};

type Manifest = {
  bin?: string | Record<string, string>;
  files?: string[];
  optionalDependencies?: Record<string, string>;
  publishConfig?: Record<string, unknown>;
};

type Asset = { url: string; sha256: string };
const stampFile = "bin/legion-cli.json";
const heldTag = "held";
const usage =
  "usage: bun packages/legion-cli/carry.ts <plugin> <package dir> [--version <V> [--sums <SHA256SUMS>]]";

async function carry(plugin: string, directory: string, version?: string, sums?: string) {
  const listFile = join(import.meta.dir, "../../.github/legion-cli.json");
  const list: ReleaseList = await Bun.file(listFile).json();
  const names = Object.keys(list.binaries).filter((name) =>
    list.binaries[name]?.plugins.includes(plugin)
  );
  if (names.length === 0) return;

  const manifestPath = join(directory, "package.json");
  const manifest: Manifest = await Bun.file(manifestPath).json();
  const bin = manifest.bin;
  const hasBin = bin !== null && typeof bin === "object" && !Array.isArray(bin);
  if (hasBin) {
    for (const name of names) bin[name] = `bin/${name}`;
  }
  const held = names.some((name) => list.binaries[name]?.floating !== true);
  if (held) manifest.publishConfig = { ...manifest.publishConfig, tag: heldTag };

  const assets: Record<string, Asset> = {};
  if (version !== undefined) {
    const checksums = new Map<string, string>();
    if (sums !== undefined) {
      for (const row of (await Bun.file(sums).text()).split(/\r?\n/)) {
        const match = /^([a-f0-9]{64}) [ *](.+)$/i.exec(row);
        if (match?.[1] && match[2]) checksums.set(match[2], match[1].toLowerCase());
      }
    }
    const repo = process.env.GITHUB_REPOSITORY || "cybermonklabs/legion";
    const download = `https://github.com/${repo}/releases/download/legion-cli-v${version}`;
    manifest.optionalDependencies ??= {};
    for (const target of Object.keys(list.targets)) {
      const [os, arch] = target.split("/");
      const platform = `${os}-${arch === "amd64" ? "x64" : arch}`;
      manifest.optionalDependencies[`@sjawhar/legion-cli-${platform}`] = version;
      if (sums === undefined) continue;
      const archive = `legion-cli-${os}-${arch}.tar.gz`;
      const sha256 = checksums.get(archive);
      if (sha256 === undefined) throw new Error(`${sums} has no SHA-256 checksum for ${archive}`);
      assets[platform] = { url: `${download}/${archive}`, sha256 };
    }
    if (
      manifest.files &&
      !manifest.files.some((entry) => {
        const pattern = entry.replace(/^\.\//, "").replace(/\/$/, "");
        const glob = new Bun.Glob(pattern);
        return glob.match(stampFile) || glob.match("bin");
      })
    ) {
      manifest.files.push(stampFile);
    }
  }

  await mkdir(join(directory, "bin"), { recursive: true });
  for (const name of names) {
    const path = join(directory, "bin", name);
    await copyFile(join(import.meta.dir, "launcher.js"), path);
    await chmod(path, 0o755);
  }
  if (version !== undefined) {
    await writeFile(join(directory, stampFile), `${JSON.stringify({ version, assets })}\n`);
  }
  if (version !== undefined || hasBin || held) {
    await writeFile(manifestPath, `${JSON.stringify(manifest, null, 2)}\n`);
  }
}

const { positionals, values } = parseArgs({
  args: process.argv.slice(2),
  allowPositionals: true,
  options: { version: { type: "string" }, sums: { type: "string" } },
});
const [plugin, directory] = positionals;
if (
  !plugin ||
  !directory ||
  positionals.length !== 2 ||
  (values.sums !== undefined && !values.version)
) {
  console.error(usage);
  process.exit(2);
}
try {
  await carry(plugin, directory, values.version, values.sums);
} catch (error) {
  console.error(`carry: ${error instanceof Error ? error.message : String(error)}`);
  process.exitCode = 1;
}
