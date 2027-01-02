import { isDeepStrictEqual } from "node:util";
import * as after from "./dispatch-capture";
import * as before from "./dispatch-capture-old";

const { SERVER = "", TOKEN = "", AT = "", ROUTES = "", PRESENT = "", HOME = "" } = process.env;
const env = { SKILL_REBUILD_AS_OF: "query", DISPATCH_URL: SERVER, DISPATCH_TOKEN: TOKEN, HOME };
type Kept = Record<string, unknown>;
const parsed = (text: unknown) => {
  try {
    return JSON.parse(String(text));
  } catch {
    return text;
  }
};
const held = (read: object): Kept => ("body" in read ? { ...read, body: parsed(read.body) } : { ...read });
const said = (error: unknown): Kept => ({ refused: error instanceof Error ? error.message : String(error) });
async function kept(code: typeof after, route: string): Promise<Kept> {
  try {
    const { answers, uncaptured } = await code.captureDispatch(env, [route], AT);
    return held([...answers, ...uncaptured][0] ?? {});
  } catch (error) {
    return said(error);
  }
}
const present = (code: typeof after, route: string) => code.presentRead(env, route).then(held, said);
function differences(old: unknown, now: unknown, at = ""): string[] {
  if (isDeepStrictEqual(old, now)) return [];
  const both = [old, now];
  if (both.every((each) => typeof each === "object" && each !== null)) {
    const [a, b] = both as [Kept, Kept];
    return [...new Set([...Object.keys(a), ...Object.keys(b)])].flatMap((key) => differences(a[key], b[key], `${at}/${key}`));
  }
  return [`${at}: ${JSON.stringify(old)?.slice(0, 160)} -> ${JSON.stringify(now)?.slice(0, 160)}`];
}
for (const [what, routes, read] of [
  ["cut", ROUTES, kept],
  ["present", PRESENT, present],
] as const)
  for (const route of routes.split("\n").filter(Boolean)) {
    const old = await read(before as typeof after, route);
    const now = await read(after, route);
    const differ = differences(old, now);
    const status = now.status ?? now.code ?? now.refused;
    console.log(`${differ.length === 0 ? "SAME" : "DIFFERS"} ${what} ${route} ${String(status).slice(0, 200)}`);
    for (const line of differ.slice(0, 12)) console.log(`    ${line}`);
  }
