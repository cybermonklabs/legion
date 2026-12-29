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
