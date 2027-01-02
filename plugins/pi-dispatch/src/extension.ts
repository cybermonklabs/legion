import { readFileSync, realpathSync } from "node:fs";
import { createRequire } from "node:module";
import { delimiter, dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const PLUGIN_ROOT = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const ENVOY_PLUGIN = "@sjawhar/pi-envoy";

function realpathOrNull(path: string): string | null {
  try {
    return realpathSync(path);
  } catch {
    return null;
  }
}

function withoutBin(path: string, bin: string): string[] {
  const target = realpathOrNull(bin) ?? resolve(bin);
  return path
    .split(delimiter)
    .filter((entry) => entry === "" || (realpathOrNull(entry) ?? resolve(entry)) !== target);
}

export function withBinFirst(path: string | undefined, bin: string): string {
  if (path === undefined || path === "") return bin;
  return [bin, ...withoutBin(path, bin)].join(delimiter);
}

function packageName(manifest: string): string | null {
  try {
    const name: unknown = JSON.parse(readFileSync(manifest, "utf8")).name;
    return typeof name === "string" ? name : null;
  } catch {
    return null;
  }
}

function envoyInstalled(root: string): boolean {
  if (packageName(join(root, "..", "pi-envoy", "package.json")) === ENVOY_PLUGIN) return true;
  try {
    return (
      packageName(
        createRequire(join(root, "package.json")).resolve(`${ENVOY_PLUGIN}/package.json`)
      ) === ENVOY_PLUGIN
    );
  } catch {
    return false;
  }
}

export function loadPiDispatch(root: string): void {
  const bin = join(root, "bin");
  if (!envoyInstalled(root)) {
    process.env.PATH = withoutBin(process.env.PATH ?? "", bin).join(delimiter);
    throw new Error(
      `pi-dispatch: the Dispatch plugin requires the Envoy plugin (${ENVOY_PLUGIN}) installed beside it. Install ${ENVOY_PLUGIN}. Until you do, this session has no dispatch command from pi-dispatch.`
    );
  }
  process.env.PATH = withBinFirst(process.env.PATH, bin);
}

export default function piDispatchExtension(): void {
  loadPiDispatch(PLUGIN_ROOT);
}
