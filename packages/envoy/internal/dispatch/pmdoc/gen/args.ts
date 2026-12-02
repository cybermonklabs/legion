import { type ParseArgsConfig, parseArgs } from "node:util";

export function parseScriptArgs<
  const T extends Pick<ParseArgsConfig, "options" | "allowPositionals">,
>(usage: string, config: T) {
  try {
    return parseArgs({ ...config, args: process.argv.slice(2), strict: true as const });
  } catch (error) {
    console.error(`${(error as Error).message}\n${usage}`);
    process.exit(2);
  }
}
