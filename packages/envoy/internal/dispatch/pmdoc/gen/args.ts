import { type ParseArgsConfig, parseArgs } from "node:util";

export function parseScriptArgs<
  const T extends Pick<ParseArgsConfig, "options" | "allowPositionals">,
>(usage: string, config: T) {
  try {
    return parseArgs({ ...config, args: process.argv.slice(2), strict: true as const });
  } catch (error) {
    const parseError = error as Error & { code?: string };
    let message = parseError.message;
    if (parseError.code === "ERR_PARSE_ARGS_UNKNOWN_OPTION") {
      // node:util's hint, to put the argument after `--`, fails for a script's first argument:
      // Bun takes a `--` that directly follows the script path.
      const hintStart = message.indexOf("'. To specify a positional argument");
      if (hintStart !== -1) message = message.slice(0, hintStart + 1);
      message +=
        "\nAn argument that starts with '-' is read as an option: write a path that starts with '-' as ./-name.";
    }
    console.error(`${message}\n${usage}`);
    process.exit(2);
  }
}
