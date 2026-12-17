export interface CommandResult {
  code: number | null;
  stdout: string;
  stderr: string;
  timedOut: boolean;
}

interface CaptureOptions {
  timeoutMs: number;
  cwd?: string;
  env?: Record<string, string | undefined>;
  stdin?: string;
}

/** The deadline also closes pipes held open by descendants after the command dies. */
export async function captureCommand(
  cmd: string[],
  options: CaptureOptions
): Promise<CommandResult> {
  const spawn = () =>
    Bun.spawn({
      cmd,
      cwd: options.cwd,
      env: options.env,
      stdin: options.stdin === undefined ? "ignore" : new Blob([options.stdin]),
      stdout: "pipe",
      stderr: "pipe",
    });
  let child: ReturnType<typeof spawn>;
  try {
    child = spawn();
  } catch (error) {
    // A command that is not installed is a read that failed, never a crash of the caller.
    const why = error instanceof Error ? error.message : String(error);
    return { code: 127, stdout: "", stderr: `${cmd[0]} could not start: ${why}`, timedOut: false };
  }
  const stdoutReader = child.stdout.getReader();
  const stderrReader = child.stderr.getReader();
  const stdout: Uint8Array[] = [];
  const stderr: Uint8Array[] = [];
  const drain = async (reader: ReadableStreamDefaultReader<Uint8Array>, chunks: Uint8Array[]) => {
    while (true) {
      const part = await reader.read();
      if (part.done) return;
      chunks.push(part.value);
    }
  };
  const finished = Promise.all([
    drain(stdoutReader, stdout),
    drain(stderrReader, stderr),
    child.exited,
  ]);
  const limit = Promise.withResolvers<null>();
  const timer = setTimeout(() => limit.resolve(null), options.timeoutMs);
  try {
    const done = await Promise.race([finished, limit.promise]);
    if (done === null) {
      child.kill("SIGKILL");
      await Promise.all([stdoutReader.cancel(), stderrReader.cancel(), child.exited]);
    }
    return {
      code: done === null ? null : done[2],
      stdout: Buffer.concat(stdout).toString("utf8"),
      stderr: Buffer.concat(stderr).toString("utf8"),
      timedOut: done === null,
    };
  } finally {
    clearTimeout(timer);
  }
}

/** A read command's output as a reader's text: its stdout when it exited 0, else its error. */
export async function captureText(
  cmd: string[],
  timeoutMs: number
): Promise<{ ok: boolean; text: string }> {
  const r = await captureCommand(cmd, { timeoutMs });
  if (r.timedOut)
    return { ok: false, text: `error: ${cmd.join(" ")} ran past ${timeoutMs / 1000} s` };
  return { ok: r.code === 0, text: r.code === 0 ? r.stdout : (r.stderr || r.stdout).trim() };
}

/**
 * One guarded insert into a document through `dispatch doc-edit` (`bin`, the dispatch command).
 * The insert goes on stdin, since an entry can be longer than one argument may be. A refused edit
 * answers stdout and stderr together: dispatch prints Dispatch's refusal on stdout, and a warning
 * on stderr must not hide it.
 */
export async function dispatchDocInsert(
  edit: { project: string; slug: string; after: string; markdown: string; token: string },
  timeoutMs: number,
  bin = "dispatch"
): Promise<{ ok: boolean; text: string }> {
  const r = await captureCommand(
    [
      bin,
      "doc-edit",
      "--project",
      edit.project,
      "--artifact",
      edit.slug,
      "--ops-json-file",
      "-",
      "--precondition-json",
      JSON.stringify({ document: edit.token }),
    ],
    {
      timeoutMs,
      stdin: JSON.stringify([{ op: "insert", after: edit.after, markdown: edit.markdown }]),
    }
  );
  if (r.timedOut) return { ok: false, text: `dispatch doc-edit ran past ${timeoutMs / 1000} s` };
  return { ok: r.code === 0, text: r.code === 0 ? r.stdout : `${r.stdout}\n${r.stderr}`.trim() };
}

/** How the readers of the runner turn a command's output into an HTTP-like answer. */
interface Answer {
  status: number;
  body: unknown;
}

const STATUS_OF_CODE: Record<string, number> = {
  UNAUTHORIZED: 401,
  FORBIDDEN: 403,
  NOT_FOUND: 404,
};

/** `gh api --include` prints the status line and headers, a blank line, then the body. */
export function ghAnswer(stdout: string, code: number | null): Answer {
  const lines = stdout.split(/\r?\n/);
  const start = lines.findIndex((line) => line.startsWith("HTTP/"));
  if (start === -1) return { status: 500, body: { error: stdout.slice(0, 500) } };
  const status = Number(lines[start]?.split(" ")[1]);
  if (
    code === null ||
    code >= 128 ||
    !Number.isInteger(status) ||
    status < 100 ||
    status > 599 ||
    (code !== 0 && status >= 200 && status < 300)
  ) {
    return { status: 500, body: { error: `gh api did not finish successfully (exit ${code})` } };
  }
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
export function dispatchApiAnswer(code: number | null, stdout: string, stderr: string): Answer {
  if (code === 0) {
    try {
      return { status: 200, body: JSON.parse(stdout) };
    } catch {
      return {
        status: 500,
        body: { error: `dispatch api printed no JSON: ${stdout.slice(0, 200)}` },
      };
    }
  }
  const text = (stderr || stdout).trim();
  return {
    status: STATUS_OF_CODE[/^([A-Z_]+):/.exec(text)?.[1] ?? ""] ?? 500,
    body: { error: text },
  };
}
