export function flag(argv: string[], name: string): string | undefined {
  const i = argv.indexOf(name);
  return i === -1 ? undefined : argv[i + 1];
}

export function flags(argv: string[], name: string): string[] {
  const values: string[] = [];
  for (const [i, arg] of argv.entries()) {
    const value = argv[i + 1];
    if (arg === name && value !== undefined) values.push(value);
  }
  return values;
}

export class ArgsError extends Error {}

export interface Flags {
  one: (name: string) => string | undefined;
  all: (name: string) => string[];
}

export function parseFlags(argv: readonly string[], valued: readonly string[]): Flags {
  const given = new Map<string, string[]>();
  for (let i = 0; i < argv.length; i += 2) {
    const name = argv[i] as string;
    if (!valued.includes(name)) {
      throw new ArgsError(`${JSON.stringify(name)} is no flag of this subcommand`);
    }
    const value = argv[i + 1];
    if (value === undefined) throw new ArgsError(`${name} needs a value`);
    given.set(name, [...(given.get(name) ?? []), value]);
  }
  return {
    one: (name) => given.get(name)?.[0],
    all: (name) => given.get(name) ?? [],
  };
}

const SHELL_SAFE = /^[A-Za-z0-9_@%+=:,./-]+$/;

export function shellArg(value: string): string {
  return SHELL_SAFE.test(value) ? value : `'${value.replaceAll("'", "'\\''")}'`;
}
