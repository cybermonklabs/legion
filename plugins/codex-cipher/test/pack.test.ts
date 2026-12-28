import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import {
  existsSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
} from "node:fs";
import { tmpdir } from "node:os";
import * as path from "node:path";

const PACKAGE_ROOT = path.resolve(import.meta.dir, "..");
const REPO_ROOT = path.resolve(PACKAGE_ROOT, "../..");
const SKILLS = path.join(REPO_ROOT, "skills");

describe("the packed @sjawhar/codex-cipher", () => {
  const scratch = mkdtempSync(path.join(tmpdir(), "codex-cipher-pack-"));
  let tarball = "";
  let listing: string[] = [];
  let unpacked = "";

  afterAll(() => {
    rmSync(scratch, { recursive: true, force: true });
  });

  beforeAll(() => {
    const dest = path.join(scratch, "out");
    Bun.spawnSync(["mkdir", "-p", dest]);
    const pack = Bun.spawnSync(
      ["bun", "pm", "pack", "--destination", dest],
      { cwd: PACKAGE_ROOT, stderr: "pipe" }
    );
    if (pack.exitCode !== 0) {
      console.error("pack stderr:", pack.stderr.toString());
    }
    expect(pack.exitCode).toBe(0);
    tarball = readdirSync(dest)
      .filter((f) => f.endsWith(".tgz"))
      .map((f) => path.join(dest, f))[0]!;
    expect(tarball).toBeTruthy();

    listing = Bun.spawnSync(["tar", "tvzf", tarball])
      .stdout.toString()
      .split("\n")
      .filter(Boolean);

    unpacked = path.join(scratch, "plugin");
    Bun.spawnSync(["mkdir", "-p", unpacked]);
    expect(
      Bun.spawnSync([
        "tar", "xzf", tarball, "-C", unpacked, "--strip-components=1",
      ]).exitCode
    ).toBe(0);
  }, 60_000);

  test("the tarball contains skills/agent-secrets with SKILL.md and references", () => {
    const skillDir = path.join(unpacked, "skills", "agent-secrets");
    expect(existsSync(skillDir)).toBe(true);
    expect(existsSync(path.join(skillDir, "SKILL.md"))).toBe(true);
    expect(existsSync(path.join(skillDir, "references"))).toBe(true);
  });

  test("skills/agent-secrets matches the canonical source", () => {
    const packed = readFileSync(
      path.join(unpacked, "skills", "agent-secrets", "SKILL.md"),
      "utf8"
    );
    const canonical = readFileSync(
      path.join(SKILLS, "agent-secrets", "SKILL.md"),
      "utf8"
    );
    expect(packed).toEqual(canonical);
  });

  test(".codex-plugin/plugin.json has name 'codex-cipher' and skills path", () => {
    const pluginJson = JSON.parse(
      readFileSync(
        path.join(unpacked, ".codex-plugin", "plugin.json"),
        "utf8"
      )
    );
    expect(pluginJson.name).toBe("codex-cipher");
    expect(pluginJson.skills).toBe("./skills/");
  });

  test("no packed member is writable by group or others", () => {
    const writable = listing.filter((line) => {
      const mode = line.slice(0, 10);
      return mode[5] === "w" || mode[8] === "w";
    });
    expect(writable).toEqual([]);
  });

  test("the postpack removes skills/agent-secrets", () => {
    expect(existsSync(path.join(PACKAGE_ROOT, "skills", "agent-secrets"))).toBe(false);
  });
});
