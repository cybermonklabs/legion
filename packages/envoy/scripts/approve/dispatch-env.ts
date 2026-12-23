import { basename } from "node:path";

export const env = process.env as Record<string, string | undefined>;

const program = `approve-${basename(process.argv[1] ?? "approve", ".ts")}`;

export function fail(message: string): never {
  process.stderr.write(`${program}: ${message}\n`);
  process.exit(2);
}

export function setting(name: string): string {
  const value = (env[name] ?? "").trim();
  if (value === "") fail(`${name} is unset`);
  return value;
}

export const PUBLIC = setting("DISPATCH_URL").replace(/\/+$/, "");
export const LOCAL = (env["APPROVE_CHECK_DISPATCH_LOCAL"] ?? "").trim().replace(/\/+$/, "");

export function directURL(url: string): string {
  return LOCAL === "" || !url.startsWith(PUBLIC) ? url : LOCAL + url.slice(PUBLIC.length);
}

export async function answerBody(
  answer: Response
): Promise<{ text: string; record: Record<string, unknown> }> {
  const text = await answer.text();
  let body: unknown;
  try {
    body = JSON.parse(text);
  } catch {
    body = undefined;
  }
  return {
    text,
    record: (typeof body === "object" && body !== null ? body : {}) as Record<string, unknown>,
  };
}
