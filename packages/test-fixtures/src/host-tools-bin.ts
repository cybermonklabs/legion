import { beforeAll } from "bun:test";
import { symlinkSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "./temporary-directories";

export function hostToolsBin(
  prefix: string,
  tools: Readonly<Record<string, string | null>>
): string {
  const bin = temporaryDirectory(prefix);
  beforeAll(() => {
    for (const [name, tool] of Object.entries(tools))
      if (tool !== null) symlinkSync(tool, join(bin, name));
  });
  return bin;
}
