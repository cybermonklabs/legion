/** How the readers of the runner turn a command's output into an HTTP-like answer. */
export interface Answer {
  status: number;
  body: unknown;
}

const STATUS_OF_CODE: Record<string, number> = {
  UNAUTHORIZED: 401,
  FORBIDDEN: 403,
  NOT_FOUND: 404,
};

/** `gh api --include` prints the status line and headers, a blank line, then the body. */
export function ghAnswer(stdout: string): Answer {
  const lines = stdout.split(/\r?\n/);
  const start = lines.findIndex((line) => line.startsWith("HTTP/"));
  if (start === -1) return { status: 500, body: { error: stdout.slice(0, 500) } };
  const status = Number(lines[start]?.split(" ")[1]);
  const blank = lines.indexOf("", start);
  const text = blank === -1 ? "" : lines.slice(blank + 1).join("\n");
  try {
    return { status, body: JSON.parse(text) };
  } catch {
    return { status, body: text };
  }
}

/**
 * `dispatch api` prints the body of a 2xx and exits 0; any other answer exits non-zero with
 * Dispatch's code first (`NOT_FOUND: not found`), which names its status.
 */
export function dispatchApiAnswer(code: number, stdout: string, stderr: string): Answer {
  if (code === 0) return { status: 200, body: JSON.parse(stdout) };
  const text = (stderr || stdout).trim();
  return {
    status: STATUS_OF_CODE[/^([A-Z_]+):/.exec(text)?.[1] ?? ""] ?? 500,
    body: { error: text },
  };
}
