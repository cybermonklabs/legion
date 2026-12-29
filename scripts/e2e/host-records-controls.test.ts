import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

const root = join(import.meta.dir, "../..");
const controls = join(import.meta.dir, "controls/host-records");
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

/** The text after the change. Each hunk must stand in the file exactly once, as `git apply` wants it. */
function applied({ path, isNew, hunks }: Change, read: (path: string) => string): string {
  let text = isNew ? "" : read(path);
  for (const { before, after } of hunks) {
    const places = before === "" ? 1 : text.split(before).length - 1;
    if (places !== 1) throw new Error(`${path} has ${places} places for a change of the patch`);
    text = before === "" ? after : text.replace(before, () => after);
  }
  return text;
}

const fromTree = (path: string): string => readFileSync(join(root, path), "utf8");

test("the tree has a patch for each host whose steps a schedule holds", () => {
  expect(patches).toEqual(["pi.patch"]);
});

test.each(patches)("%s applies to the product, and the result parses", (name) => {
  const changes = changesOf(readFileSync(join(controls, name), "utf8"));
  const texts = changes.map((change) => applied(change, fromTree));
  for (const text of texts)
    expect(() => new Bun.Transpiler({ loader: "ts" }).transformSync(text)).not.toThrow();
  expect(texts.join("\n")).toContain("LEGION_HOST_RECORDS_PROOF_DIR");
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
