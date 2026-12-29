import { realpathSync } from "node:fs";
import { delimiter, dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const PLUGIN_BIN = resolve(dirname(fileURLToPath(import.meta.url)), "..", "bin");

function realpathOrNull(path: string): string | null {
  try {
    return realpathSync(path);
  } catch {
    return null;
  }
}

export function withBinFirst(path: string | undefined, bin: string): string {
  const target = realpathOrNull(bin) ?? resolve(bin);
  if (path === undefined || path === "") return bin;
  const others = path
    .split(delimiter)
    .filter((entry) => entry === "" || realpathOrNull(entry) !== target);
  return [bin, ...others].join(delimiter);
}

export default function piDispatchExtension(): void {
  process.env.PATH = withBinFirst(process.env.PATH, PLUGIN_BIN);
}
