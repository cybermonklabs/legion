import { readdirSync, readFileSync, statSync } from "node:fs";
import * as path from "node:path";

const RELATIVE_IMPORT = /(?:from|import)\s*\(?\s*["'](\.\.?\/[^"']+)["']/g;

export function shippedSources(packageRoot: string): string[] {
  return ["extensions", "src"].flatMap((directory) => {
    const root = path.join(packageRoot, directory);
    return readdirSync(root, { recursive: true, encoding: "utf8" })
      .map((entry) => path.join(root, entry))
      .filter(
        (file) => file.endsWith(".ts") && !file.endsWith(".test.ts") && statSync(file).isFile()
      );
  });
}

export function crossImports(packageRoot: string, siblingRoot: string): string[] {
  const sibling = `${path.resolve(siblingRoot)}${path.sep}`;
  return shippedSources(packageRoot).flatMap((file) =>
    [...readFileSync(file, "utf8").matchAll(RELATIVE_IMPORT)].flatMap(([, specifier = ""]) => {
      const resolved = path.resolve(path.dirname(file), specifier.split("?")[0] ?? "");
      return resolved.startsWith(sibling)
        ? [`${path.relative(packageRoot, file)} imports ${specifier}, which is ${siblingRoot}'s`]
        : [];
    })
  );
}
