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

/**
 * path with bin as its first entry and no other entry whose real path is bin's; the other
 * entries keep their order.
 */
export function withBinFirst(path: string | undefined, bin: string): string {
  const target = realpathOrNull(bin) ?? resolve(bin);
  if (path === undefined || path === "") return bin;
  const others = path
    .split(delimiter)
    .filter((entry) => entry === "" || realpathOrNull(entry) !== target);
  return [bin, ...others].join(delimiter);
}

/**
 * The extension factory. It puts this plugin's `bin/` first on the session's `PATH` when the
 * host binds the plugin, not when it imports the module: the host imports every plugin's module
 * at once and binds them one at a time, so a write at import would race pi-envoy's.
 */
export default function piDispatchExtension(): void {
  process.env.PATH = withBinFirst(process.env.PATH, PLUGIN_BIN);
}
