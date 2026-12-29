import { expect, test } from "bun:test";
import { mkdir, mkdtemp, readdir, readFile, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const skillDirectory = fileURLToPath(new URL("../../../skills/owner-proxy/", import.meta.url));
const limit = 8_000;
const fixtureLogin = "c1-probe-owner";

test("C1 detects each planted violation in a copy of every shipped file", async () => {
  const files = await skillFiles(skillDirectory);
  expect(files.length).toBeGreaterThan(0);
  const scratch = await mkdtemp(join(tmpdir(), "owner-proxy-c1-"));
  console.info(`C1 control copies: ${scratch}`);
  for (const file of files) {
    const original = await readFile(join(skillDirectory, file));
    const copy = join(scratch, file);
    await mkdir(dirname(copy), { recursive: true });
    for (const [label, input] of [
      ["email", "\nfixture@example.invalid\n"],
      ["GitHub login", `\n${fixtureLogin}\n`],
      ["issue key", "\nFIXTURE-1234\n"],
      ["timer, sleep or loop instruction", "\nRepeat the preceding command every minute.\n"],
      ["timer, sleep or loop instruction", "\nWait for the next wake.\n"],
      ["timer, sleep or loop instruction", "\nsleep 60\n"],
      ["timer, sleep or loop instruction", "\nSet a timer for five minutes.\n"],
      ["byte limit", " ".repeat(Math.max(0, limit - original.length))],
    ] as const) {
      await writeFile(copy, Buffer.concat([original, Buffer.from(input)]));
      const scan = await inspectFile(scratch, file, fixtureLogin);
      expect(scan.findings).toContain(`${file}: ${label}`);
    }
  }
  console.info(`C1 found all 8 separate plants in each of ${files.length} shipped files`);
}, 30_000);

test("C1 scans every shipped file for owner identifiers, timed instructions and size", async () => {
  const files = await skillFiles(skillDirectory);
  expect(files).toContain("SKILL.md");
  expect(files).toContain("references/never-decide.md");
  expect(files).toContain("scripts/owner-proxy.ts");
  const login = process.env.OWNER_PROXY_C1_GITHUB;
  console.info(
    `C1 patterns: ${Object.entries(patterns)
      .map(([label, pattern]) => `${label} ${pattern}`)
      .join(", ")}`
  );
  console.info(`C1 configured login check: ${login ? "enabled" : "unset"} (OWNER_PROXY_C1_GITHUB)`);
  const findings: string[] = [];
  for (const file of files) {
    const scan = await inspectFile(skillDirectory, file, login);
    console.info(`C1 ${file}: ${scan.bytes} bytes`);
    findings.push(...scan.findings);
  }
  console.info(`C1 scanned ${files.length} shipped files`);
  expect(findings).toEqual([]);
});

const patterns = {
  email: /[\w.+-]+@[a-z0-9.-]+\.[a-z]{2,}/i,
  "GitHub login":
    /(?:\bgithub\.com\/[a-z\d][a-z\d-]{0,38}|\bgithub:\s*["'][a-z\d][a-z\d-]{0,38}["']|(?<![\w@])@(?!v\b)[a-z\d][a-z\d-]{0,38})(?![\w-])/i,
  "issue key": /\b(?!SHA-256\b)[A-Z][A-Z0-9_]+-\d+\b/,
  "timer, sleep or loop instruction":
    /(?:^|[.!?]\s+)[ \t]*(?:(?:[-*]|\d+\.)[ \t]+)?[*`]*(?:sleep\b|wait\s+(?:for|until)\b|repeat\b|(?:set|start|schedule)\s+(?:a|the)\s+timer\b|(?:run|poll|check)\b[^\n.]*\bevery\s+\w+)|\b(?:setInterval|Bun\.sleep(?:Sync)?)\s*\(/im,
};

async function skillFiles(directory: string, prefix = ""): Promise<string[]> {
  const paths: string[] = [];
  for (const entry of await readdir(join(directory, prefix), { withFileTypes: true })) {
    const path = join(prefix, entry.name);
    if (entry.isDirectory()) paths.push(...(await skillFiles(directory, path)));
    else if (entry.isFile()) paths.push(path);
    else throw new Error(`C1 cannot inspect a non-regular shipped entry: ${path}`);
  }
  return paths.sort();
}

async function inspectFile(directory: string, file: string, login: string | undefined) {
  const data = await readFile(join(directory, file));
  const text = `${file}\n${data.toString("utf8")}`;
  const findings: string[] = [];
  for (const [label, pattern] of Object.entries(patterns)) {
    const subjects =
      file.endsWith(".ts") && label === "issue key"
        ? text.replace(/\[[A-Za-z0-9._-]*[a-zA-Z]-[a-zA-Z][A-Za-z0-9._-]*\]/g, "")
        : text;
    if (pattern.test(subjects)) findings.push(`${file}: ${label}`);
  }
  if (login) {
    const literal = login.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
    const configured = new RegExp(`(?<![\\w-])${literal}(?![\\w-])`, "i");
    const finding = `${file}: GitHub login`;
    if (configured.test(text) && !findings.includes(finding)) findings.push(finding);
  }
  if (data.length >= limit) findings.push(`${file}: byte limit`);
  return { bytes: data.length, findings };
}
