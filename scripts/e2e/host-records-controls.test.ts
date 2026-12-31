import { afterEach, beforeEach, expect, test } from "bun:test";
import { mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { setImmediate as nextTurn } from "node:timers/promises";

const root = join(import.meta.dir, "../..");
const controls = join(
  import.meta.dir,
  process.env["LEGION_CONTROL"] === "old-patch" ? "controls/host-records-old" : "controls/host-records"
);
const patches = readdirSync(controls).filter((name) => name.endsWith(".patch"));

interface Change {
  readonly path: string;
  readonly isNew: boolean;
  readonly hunks: readonly { readonly before: string; readonly after: string }[];
}

function changesOf(patch: string): Change[] {
  return patch
    .split(/^diff --git .*\n/m)
    .slice(1)
    .map((part) => {
      const path = /^\+\+\+ b\/(.+)$/m.exec(part)?.[1];
      if (path === undefined) throw new Error("A file of the patch has no name");
      const hunks = part
        .split(/^@@ .*\n/m)
        .slice(1)
        .map((hunk) => {
          const lines = hunk.split("\n").slice(0, -1);
          const kept = (sign: string): string =>
            lines
              .filter((line) => line.startsWith(" ") || line.startsWith(sign))
              .map((line) => `${line.slice(1)}\n`)
              .join("");
          return { before: kept("-"), after: kept("+") };
        });
      return { path, isNew: /^--- \/dev\/null$/m.test(part), hunks };
    });
}

function placesOf(lines: string, text: string): number[] {
  const places: number[] = [];
  for (let at = text.indexOf(lines); at !== -1; at = text.indexOf(lines, at + 1)) {
    if (process.env["LEGION_CONTROL"] === "mid-line" || at === 0 || text[at - 1] === "\n") places.push(at);
  }
  return places;
}

function applied({ path, isNew, hunks }: Change, read: (path: string) => string): string {
  let text = isNew ? "" : read(path);
  for (const { before, after } of hunks) {
    const places = before === "" ? [0] : placesOf(before, text);
    const [at] = places;
    if (at === undefined || places.length > 1) {
      throw new Error(`${path} has ${places.length} places for a change of the patch`);
    }
    text = text.slice(0, at) + after + text.slice(at + before.length);
  }
  return text;
}

const fromTree = (path: string): string => readFileSync(join(root, path), "utf8");

test.each(patches)("%s applies to the product, and the result parses", (name) => {
  const changes = changesOf(readFileSync(join(controls, name), "utf8"));
  for (const change of changes) {
    const text = applied(change, fromTree);
    expect(() => new Bun.Transpiler({ loader: "ts" }).transformSync(text)).not.toThrow();
  }
});

test.each(patches)("%s no longer applies once the product changes at one of its places", (name) => {
  const [change] = changesOf(readFileSync(join(controls, name), "utf8")).filter(
    ({ isNew }) => !isNew
  );
  if (change === undefined) throw new Error(`${name} changes no file of the product`);
  const [first = ""] = change.hunks[0]?.before.split("\n") ?? [];
  expect(() =>
    applied(change, (path) => fromTree(path).replaceAll(`${first}\n`, `${first} \n`))
  ).toThrow("has 0 places");
});

test("a change of a patch whose first line is only the end of a line of the product does not apply", () => {
  const change: Change = {
    path: "product.ts",
    isNew: false,
    hunks: [{ before: '} from "./b";\nlet c;\n', after: '} from "./b";\nlet d;\nlet c;\n' }],
  };
  expect(applied(change, () => 'import {\n  a,\n} from "./b";\nlet c;\n')).toBe(
    'import {\n  a,\n} from "./b";\nlet d;\nlet c;\n'
  );
  expect(() => applied(change, () => 'import { a } from "./b";\nlet c;\n')).toThrow("has 0 places");
});

interface Saved {
  readonly id: string;
  readonly payload: { readonly identity: { readonly eventId: string } };
}
type Append = (
  binding: object,
  records: readonly Saved[],
  may?: () => undefined
) => Promise<{ readonly kind: string }>;
const DOORS = ["append", "appendIf"] as const;
type Door = (typeof DOORS)[number];
interface Records {
  readonly binding: object;
  readonly store: { readonly capability: "confirmed" } & Readonly<Record<Door, Append>>;
}

const PROOF_DIR = "LEGION_HOST_RECORDS_PROOF_DIR";
const binding = { sessionId: "session", journalId: "session" };
const inherited = process.env[PROOF_DIR];
let dir: string;

beforeEach(() => {
  delete process.env[PROOF_DIR];
  dir = mkdtempSync(join(tmpdir(), "host-records-controls-"));
});
afterEach(() => {
  rmSync(dir, { recursive: true, force: true });
  if (inherited === undefined) delete process.env[PROOF_DIR];
  else process.env[PROOF_DIR] = inherited;
});

async function throughTheHook(
  append: Append,
  door: Door = "append"
): Promise<(id: string) => ReturnType<Append>> {
  const change = changesOf(readFileSync(join(controls, "pi.patch"), "utf8")).find(
    ({ isNew }) => isNew
  );
  if (change === undefined) throw new Error("pi.patch adds no file");
  const path = join(dir, "host-records-proof.ts");
  writeFileSync(path, applied(change, fromTree));
  const { provenRecords }: { provenRecords(records: Records): Records } = await import(path);
  const { store } = provenRecords({
    binding,
    store: { capability: "confirmed", append, appendIf: append },
  });
  return (id) =>
    store[door](binding, [{ id, payload: { identity: { eventId: id } } }], () => undefined);
}

function controlled(control: object): string {
  const path = join(dir, "control.json");
  writeFileSync(path, JSON.stringify(control));
  process.env[PROOF_DIR] = dir;
  return path;
}

test("a save that waits for its confirmation keeps no later save from the store", async () => {
  const begun: string[] = [];
  const confirmation = Promise.withResolvers<void>();
  const save = await throughTheHook(async (_binding, [saved]) => {
    begun.push(saved?.id ?? "");
    await confirmation.promise;
    return { kind: "committed" };
  });
  const saves = [save("first"), save("second")];
  await nextTurn();
  const beforeTheConfirmation = [...begun];
  confirmation.resolve();
  expect(await Promise.all(saves)).toEqual([{ kind: "committed" }, { kind: "committed" }]);
  expect(beforeTheConfirmation).toEqual(["first", "second"]);
});

test.each(DOORS)("a refused save does not reach the store (%s)", async (door) => {
  const begun: string[] = [];
  const save = await throughTheHook(async (_binding, [saved]) => {
    begun.push(saved?.id ?? "");
    return { kind: "committed" };
  }, door);
  controlled({ operation: "append", action: "unavailable", eventId: "refused" });
  expect(await save("refused")).toMatchObject({ kind: "unavailable" });
  expect(await save("other")).toEqual({ kind: "committed" });
  expect(begun).toEqual(["other"]);
});

test("a hold after one save keeps back that save's answer alone", async () => {
  const save = await throughTheHook(async () => ({ kind: "committed" }));
  const control = controlled({ operation: "after-append", action: "hold", eventId: "held" });
  let isAnswered = false;
  const held = save("held").finally(() => {
    isAnswered = true;
  });
  expect(await save("other")).toEqual({ kind: "committed" });
  expect(isAnswered).toBe(false);
  rmSync(control);
  expect(await held).toEqual({ kind: "committed" });
});
