import { withLedgerLocationLock } from "./lifecycle-location.ts";

export type CommandHandler = (args: string[], configPath?: string) => unknown | Promise<unknown>;

const commands = new Map<string, CommandHandler>();

export function registerCommand(name: string, handler: CommandHandler): void {
  if (commands.has(name)) throw new Error(`Command ${name} is already registered`);
  commands.set(name, handler);
}

export async function runCommand(argv: string[]): Promise<void> {
  try {
    const args = [...argv];
    const configIndex = args.indexOf("--config");
    let configPath: string | undefined;
    if (configIndex !== -1) {
      configPath = args[configIndex + 1];
      if (
        !configPath ||
        configPath.startsWith("--") ||
        args.lastIndexOf("--config") !== configIndex
      ) {
        throw new Error("Specify --config once with a file path");
      }
      args.splice(configIndex, 2);
    }

    const [name, ...commandArgs] = args;
    if (!name) throw new Error(`Specify a command: ${[...commands.keys()].join(", ")}`);
    const command = commands.get(name);
    if (!command) throw new Error(`Unknown owner-proxy command: ${name}`);
    const execute = () => command(commandArgs, configPath);
    const result =
      name === "wake" || name === "start"
        ? await execute()
        : await withLedgerLocationLock(configPath, name === "switch-ledger", execute);
    if (result === null || typeof result !== "object" || Array.isArray(result)) {
      throw new Error(`Command ${name} did not return an object`);
    }
    console.log(JSON.stringify(result));
  } catch (error) {
    process.exitCode = 1;
    console.log(JSON.stringify({ error: error instanceof Error ? error.message : String(error) }));
  }
}
