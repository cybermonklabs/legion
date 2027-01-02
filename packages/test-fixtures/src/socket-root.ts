import { tmpdir } from "node:os";
import { isAbsolute, resolve } from "node:path";

const FALLBACK_ROOT = "/tmp";

const noted = new Set<string>();

export function socketRoot(what: string, refusal: (root: string) => string | undefined): string {
  const refusals: string[] = [];
  const given = tmpdir();
  for (const root of new Set([isAbsolute(given) ? given : resolve(given), FALLBACK_ROOT])) {
    const refused = refusal(root);
    if (refused !== undefined) {
      refusals.push(refused);
      continue;
    }
    const note = `${what}: ${refusals.join("; ")}; falling back to ${root}`;
    if (refusals.length > 0 && !noted.has(note)) {
      noted.add(note);
      console.error(note);
    }
    return root;
  }
  throw new Error(`${what}: no temporary root leaves room for its socket: ${refusals.join("; ")}`);
}

export function socketPathRefusal(path: string): string | undefined {
  const limit = process.platform === "linux" ? 107 : 103;
  const bytes = Buffer.byteLength(path);
  return bytes > limit
    ? `${path} is ${bytes} bytes, past the ${limit} a unix socket path holds on ${process.platform}`
    : undefined;
}
