import { expect, test } from "bun:test";
import { mkdir, mkdtemp, readdir, readFile, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const skillDirectory = fileURLToPath(new URL("../../../skills/owner-proxy/", import.meta.url));
const limit = 8_000;
const fixtureLogin = "c1-probe-owner";

const piSkillDirectory = process.env.OWNER_PROXY_C1_PI_SKILL;
const claudeSkillDirectory = process.env.OWNER_PROXY_C1_CLAUDE_SKILL;
if (Boolean(piSkillDirectory) !== Boolean(claudeSkillDirectory))
  throw new Error("C1 requires the skill directory from both plugin archives");
const targets =
  piSkillDirectory && claudeSkillDirectory
    ? [
        { label: "Pi Envoy", directory: piSkillDirectory },
        { label: "Claude Envoy", directory: claudeSkillDirectory },
      ]
    : [{ label: "source", directory: skillDirectory }];

test.each(targets)(
  "$label C1 detects each planted violation in each file",
  async ({ label, directory }) => {
    const files = await skillFiles(directory);
    expect(files.length).toBeGreaterThan(0);
    const scratch = await mkdtemp(join(tmpdir(), "owner-proxy-c1-"));
    console.info(`C1 control copies: ${scratch}`);
    for (const file of files) {
      const original = await readFile(join(directory, file));
      const copy = join(scratch, file);
      await mkdir(dirname(copy), { recursive: true });
      const plants = [
        ["email", "\nfixture@example.invalid\n"],
        ["GitHub login", `\n${fixtureLogin}\n`],
        ["GitHub login", "\n@c1-fixture-mention\n"],
        ["issue key", "\nFIXTURE-1234\n"],
        ["timer, sleep or loop instruction", "\nRepeat the preceding command every minute.\n"],
        ["timer, sleep or loop instruction", "\nWait for the next wake.\n"],
        ["timer, sleep or loop instruction", "\nsleep 60\n"],
        ["timer, sleep or loop instruction", "\nSet a timer for five minutes.\n"],
        ["byte limit", " ".repeat(Math.max(0, limit - original.length))],
      ] as const;
      const found: string[] = [];
      for (const [pattern, input] of plants) {
        await writeFile(copy, Buffer.concat([original, Buffer.from(input)]));
        const scan = await inspectFile(scratch, file, fixtureLogin);
        const expected = `${file}: ${pattern}`;
        const plant = pattern === "byte limit" ? pattern : input.trim();
        if (!scan.findings.includes(expected))
          throw new Error(
            `${label} ${file}: did not detect ${JSON.stringify(plant)} with the ${pattern} scan`
          );
        found.push(plant);
      }
      console.info(`C1 ${label} ${file}: rejected ${JSON.stringify(found)}`);
    }
    console.info(`C1 ${label}: rejected nine separate plants in each of ${files.length} files`);
  },
  60_000
);

test("C1 allows the audit-log property in TypeScript and still finds logins", async () => {
  const scratch = await mkdtemp(join(tmpdir(), "owner-proxy-c1-timestamp-"));
  const file = "audit.ts";
  const check = async (source: string, login?: string) => {
    await writeFile(join(scratch, file), source);
    return (await inspectFile(scratch, file, login)).findings;
  };
  expect(await check('const timestamp = row["@timestamp"];')).toEqual([]);
  expect(await check('const owner = row["@review-owner"];')).toEqual(["audit.ts: GitHub login"]);
  expect(await check('const mention = "@timestamp";')).toEqual(["audit.ts: GitHub login"]);
  expect(await check('const timestamp = row["@timestamp"];', "timestamp")).toEqual([
    "audit.ts: GitHub login",
  ]);
});

test.each(targets)(
  "$label C1 scans every clean file for owner identifiers, timed instructions and size",
  async ({ label, directory }) => {
    const files = await skillFiles(directory);
    expect(files).toContain("SKILL.md");
    expect(files).toContain("references/never-decide.md");
    expect(files).toContain("scripts/owner-proxy.ts");
    const login = process.env.OWNER_PROXY_C1_GITHUB;
    console.info(
      `C1 patterns: ${Object.entries(patterns)
        .map(([label, pattern]) => `${label} ${pattern}`)
        .join(", ")}`
    );
    console.info(
      `C1 configured login check: ${login ? "enabled" : "unset"} (OWNER_PROXY_C1_GITHUB)`
    );
    const findings: string[] = [];
    for (const file of files) {
      const scan = await inspectFile(directory, file, login);
      console.info(`C1 ${label} ${file}: ${scan.bytes} bytes`);
      findings.push(...scan.findings);
    }
    console.info(`C1 ${label}: scanned ${files.length} clean files`);
    expect(findings).toEqual([]);
  }
);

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
    let subjects = text;
    if (file.endsWith(".ts")) {
      if (label === "issue key")
        subjects = text.replace(/\[[A-Za-z0-9._-]*[a-zA-Z]-[a-zA-Z][A-Za-z0-9._-]*\]/g, "");
      if (label === "GitHub login") subjects = text.replace(/(?<![\w$.])row\["@timestamp"\]/g, "");
    }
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
