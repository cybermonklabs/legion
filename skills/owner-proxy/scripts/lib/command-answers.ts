import { field } from "./json.ts";

interface Answer {
  status: number;
  body: unknown;
}

export type DispatchGet = (path: string) => Promise<Answer>;

export class Unreadable extends Error {}

export async function getOk(get: DispatchGet, path: string): Promise<unknown> {
  let r: { status: number; body: unknown };
  try {
    r = await get(path);
  } catch (error) {
    throw new Unreadable(
      `${path} failed: ${error instanceof Error ? error.message : String(error)}`
    );
  }
  if (r.status !== 200) throw new Unreadable(`${path} answered ${r.status}`);
  return r.body;
}

export async function listOk(get: DispatchGet, path: string, key: string): Promise<unknown[]> {
  const list = field(await getOk(get, path), key);
  if (!Array.isArray(list)) throw new Unreadable(`${path} answered no ${key} list`);
  return list;
}

const STATUS_OF_CODE: Record<string, number> = {
  ARTIFACT_DELETED: 410,
  ARTIFACT_NOT_FOUND: 404,
  HTTP_404: 404,
  HTTP_410: 410,
  UNAUTHORIZED: 401,
  FORBIDDEN: 403,
  NOT_FOUND: 404,
};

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
  if (code === 1) {
    const native = [...stderr.matchAll(/^dispatch: status: ([45]\d\d)\r?$/gm)].at(-1);
    if (native) return { status: Number(native[1]), body: { error: stdout.trim() || text } };
    for (const line of `${stdout}\n${stderr}`.split(/\r?\n/)) {
      const tag = /^([A-Z][A-Z_0-9]+):/.exec(line)?.[1];
      if (tag && Object.hasOwn(STATUS_OF_CODE, tag))
        return { status: STATUS_OF_CODE[tag], body: { error: line } };
    }
  }
  return { status: 500, body: { error: text } };
}
