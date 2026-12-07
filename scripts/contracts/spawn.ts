// How the command starts a program: a step's `run` or `list` text split into words, with its
// placeholders filled, and a child run to its end with its output kept.

export function words(text: string): string[] {
  return text.trim().split(/\s+/).filter(Boolean);
}

/** A step's command text as the words it runs, with `{out}` the output root and `{overlay}` the
 * Go overlay flag, which is dropped where it is empty. */
export function command(text: string, out: string, overlay = ""): string[] {
  return words(text)
    .map((word) => word.replaceAll("{out}", out).replaceAll("{overlay}", overlay))
    .filter(Boolean);
}

/** Runs `cmd` in `cwd` to its end, with `env` over this process's environment and `input`, where
 * given, as its standard input. */
export function spawn(
  cmd: string[],
  cwd: string,
  env: Record<string, string> = {},
  input?: string
) {
  const done = Bun.spawnSync({
    cmd,
    cwd,
    env: { ...process.env, ...env },
    ...(input === undefined ? {} : { stdin: Buffer.from(input) }),
    stdout: "pipe",
    stderr: "pipe",
  });
  return {
    exitCode: done.exitCode,
    stdout: done.stdout.toString(),
    stderr: done.stderr.toString(),
  };
}
