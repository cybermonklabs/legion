import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

const packageDir = join(import.meta.dir, "..");

const tarballs = readdirSync(packageDir, { withFileTypes: true })
  .filter((entry) => entry.isFile() && /^proof-sdk-.*\.tgz$/.test(entry.name))
  .map((entry) => entry.name);

const manifest = JSON.parse(readFileSync(join(packageDir, "package.json"), "utf8")) as {
  dependencies: Record<string, string>;
};

test("packages/proof-editor holds exactly one packed upstream tarball", () => {
  expect(tarballs, `proof-sdk-*.tgz matched: ${tarballs.join(", ") || "nothing"}`).toHaveLength(1);
});

test("the manifest's proof-sdk-upstream dependency names that tarball", () => {
  const installs = tarballs.map((name) => `file:./${name}`);
  expect(installs).toContain(manifest.dependencies["proof-sdk-upstream"]);
});
