import { delimiter, dirname } from "node:path";

export const bunCacheOff = { BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0" } as const;

export function runningBunFirst(path: string = process.env["PATH"] ?? ""): string {
  return `${dirname(process.execPath)}${delimiter}${path}`;
}
