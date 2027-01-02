import { mkdirSync, writeFileSync } from "node:fs";
import path from "node:path";

export const GO_MOD = ["module github.com/cybermonklabs/legion/packages/envoy", "", "go 1.27.3"];

export function plantedEnvoyModule(
  files: Readonly<Record<string, readonly string[]>>,
  module: string
): string {
  for (const [file, lines] of Object.entries({ "go.mod": GO_MOD, ...files })) {
    mkdirSync(path.dirname(path.join(module, file)), { recursive: true });
    writeFileSync(path.join(module, file), `${lines.join("\n")}\n`);
  }
  return module;
}
