import { expect, test } from "bun:test";
import { randomBytes } from "node:crypto";
import { lstat, readdir, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { fillNativesCache } from "@legion/pi-shared/test/omp-natives";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";
const directory = temporaryDirectories("warm-cache-omp");

const ADDON = "pi_natives.linux-x64-modern.node";

async function files(root: string): Promise<string[]> {
  const found: string[] = [];
  for (const relative of await readdir(root, { recursive: true })) {
    if ((await lstat(path.join(root, relative))).isFile()) found.push(relative);
  }
  return found.sort();
}

async function bytes(file: string): Promise<Buffer> {
  return Buffer.from(await Bun.file(file).arrayBuffer());
}

/** A file that lists and holds one embedded addon as Oh My Pi's binary does. */
async function binaryHolding(content: Buffer, listedSha256: string): Promise<string> {
  const listing = [
    'platformTag: "linux-x64",',
    'version: "1.2.3",',
    `digest: "${"ab".repeat(32)}",`,
    "files: [",
    `{ variant: "modern", filename: "${ADDON}", size: ${content.length}, sha256: "${listedSha256}", zstdPath: G0 }`,
    "]",
  ].join("\n");
  const binary = path.join(directory(), "binary");
  await writeFile(
    binary,
    Buffer.concat([Buffer.from(`${listing}\n`), Bun.zstdCompressSync(content)])
  );
  return binary;
}

function sha256(content: Buffer): string {
  return new Bun.CryptoHasher("sha256").update(content).digest("hex");
}

test.skipIf(omp === undefined && !onActions)(
  "each addon the pinned Oh My Pi extracts for this CPU is in the warm cache's natives, byte-identical",
  async () => {
    if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    const warm = await fillNativesCache(directory(), omp, { everyVariant: true });
    const extracted = await fillNativesCache(directory(), omp);
    const own = await files(extracted);
    expect(own).not.toEqual([]);
    expect(await files(warm)).toEqual(expect.arrayContaining(own));
    for (const relative of own) {
      expect({
        relative,
        same: (await bytes(path.join(warm, relative))).equals(
          await bytes(path.join(extracted, relative))
        ),
      }).toEqual({ relative, same: true });
    }
  }
);

test("an addon a binary embeds is written byte-identical where Oh My Pi extracts it", async () => {
  const content = randomBytes(70_000);
  const natives = await fillNativesCache(
    directory(),
    await binaryHolding(content, sha256(content)),
    { everyVariant: true }
  );
  const relative = path.join("1.2.3-abababababab", ADDON);
  expect(await files(natives)).toEqual([relative]);
  expect((await bytes(path.join(natives, relative))).equals(content)).toBe(true);
});

test("a binary whose embedded addon does not hash to the sha256 its list gives fills no cache", async () => {
  const content = randomBytes(70_000);
  const other = Buffer.from(content);
  other[0] = (other[0] ?? 0) ^ 1;
  const root = directory();
  await expect(
    fillNativesCache(root, await binaryHolding(content, sha256(other)), { everyVariant: true })
  ).rejects.toThrow(`holds no zstd frame of ${ADDON}`);
  expect(await readdir(root)).toEqual([expect.stringMatching(/\.lock$/)]);
});
