import { field } from "./json.ts";

interface Answer {
  status: number;
  body: unknown;
}

export interface DispatchAnswer extends Answer {
  absent?: readonly string[];
}

export type DispatchGet = (path: string) => Promise<DispatchAnswer>;

export class Unreadable extends Error {}

const ASK_FIELD_WORDS: Readonly<Record<string, string>> = {
  "the person an ask waits on by its project's default": "waiting_on_person",
  "the question of each ask whose wording a restore changed": "question",
};

export function asOfNotice(text: string): { at: string; absent: string[] } | null {
  const match =
    /^Left out at (\d{4}-\d{2}-\d{2}T[\d:.]+(?:Z|[+-]\d{2}:\d{2})): ([^\r\n]+)\r?$/m.exec(text);
  if (match === null) return null;
  const [, at, parts] = match;
  return { at, absent: parts === "nothing" ? [] : parts.split(",").map((part) => part.trim()) };
}

export function omittedMember(
  absent: readonly string[],
  required: readonly string[]
): string | undefined {
  for (const member of absent) {
    const word = Object.hasOwn(ASK_FIELD_WORDS, member) ? ASK_FIELD_WORDS[member] : undefined;
    const pointer = member.startsWith("/") ? member.replace(/\/\d+(?=\/|$)/g, "/*") : null;
    for (const field of required) {
      if (word !== undefined && field.endsWith(`/${word}`)) return field;
      if (pointer !== null && (field === pointer || field.startsWith(`${pointer}/`))) return field;
    }
  }
}

export function requireHistoricalMembers(
  r: DispatchAnswer,
  path: string,
  required: readonly string[]
): void {
  const omitted = omittedMember(r.absent ?? [], required);
  if (omitted !== undefined) throw new Unreadable(`${path} left out ${omitted} at the cut`);
}

export async function getOk(
  get: DispatchGet,
  path: string,
  requiredAtCut: readonly string[] = []
): Promise<unknown> {
  let r: DispatchAnswer;
  try {
    r = await get(path);
  } catch (error) {
    throw new Unreadable(
      `${path} failed: ${error instanceof Error ? error.message : String(error)}`
    );
  }
  if (r.status !== 200) throw new Unreadable(`${path} answered ${r.status}`);
  requireHistoricalMembers(r, path, requiredAtCut);
  return r.body;
}

export async function listOk(get: DispatchGet, path: string, key: string): Promise<unknown[]> {
  const list = field(await getOk(get, path), key);
  if (!Array.isArray(list)) throw new Unreadable(`${path} answered no ${key} list`);
  return list;
}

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

export function dispatchApiHttpFailure(
  code: number | null,
  stdout: string,
  stderr: string
): Answer | undefined {
  if (code !== 1) return undefined;
  const lastLine = stderr
    .replace(/\r?\n$/, "")
    .split(/\r?\n/)
    .at(-1);
  const native = /^dispatch: status: ([45]\d\d)$/.exec(lastLine ?? "");
  if (!native) return undefined;
  return { status: Number(native[1]), body: { error: stdout.trim() || stderr.trim() } };
}

export function dispatchApiAnswer(
  code: number | null,
  stdout: string,
  stderr: string
): DispatchAnswer {
  if (code === 0) {
    try {
      const body: unknown = JSON.parse(stdout);
      const notice = asOfNotice(stderr);
      return notice === null ? { status: 200, body } : { status: 200, body, absent: notice.absent };
    } catch {
      return {
        status: 500,
        body: { error: `dispatch api printed no JSON: ${stdout.slice(0, 200)}` },
      };
    }
  }
  return (
    dispatchApiHttpFailure(code, stdout, stderr) ?? {
      status: 500,
      body: { error: (stderr || stdout).trim() },
    }
  );
}
