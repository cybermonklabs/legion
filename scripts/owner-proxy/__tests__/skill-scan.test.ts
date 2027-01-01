import { expect, test } from "bun:test";
import { copyFile, mkdir, readdir, readFile, writeFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const skillDirectory = fileURLToPath(new URL("../../../skills/owner-proxy/", import.meta.url));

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

const makeScratch = temporaryDirectories("owner-proxy-c1");

test("C1 finds the four plants in one copy and scans both clean packages", async () => {
  const login = process.env.OWNER_PROXY_C1_GITHUB;
  console.info(
    `C1 patterns: ${Object.entries(patterns)
      .map(([label, pattern]) => `${label} ${pattern}`)
      .join(", ")}`
  );
  console.info(`C1 configured login check: ${login ? "enabled" : "unset"} (OWNER_PROXY_C1_GITHUB)`);
  const scratch = makeScratch("planted");
  const plantFile = "SKILL.md";
  const source = targets[0];
  const sourceFiles = await skillFiles(source.directory);
  const original = await readFile(join(source.directory, plantFile), "utf8");
  for (const directory of new Set(sourceFiles.map(dirname))) {
    if (directory !== ".") await mkdir(join(scratch, directory), { recursive: true });
  }
  const copies = await Promise.allSettled(
    sourceFiles
      .filter((file) => file !== plantFile)
      .map((file) => copyFile(join(source.directory, file), join(scratch, file)))
  );
  for (const copy of copies) {
    if (copy.status === "rejected") throw copy.reason;
  }
  await writeFile(
    join(scratch, plantFile),
    `${original}\nfixture@example.invalid\n@c1-probe-owner\nFIXTURE-1234\nRepeat the preceding command every minute.\n`
  );
  const planted = await scanSkill(scratch, login);
  console.info(`C1 rejected: ${planted.findings.join(", ")}`);
  expect(planted.files).toEqual(sourceFiles);
  expect(planted.findings).toEqual([
    "SKILL.md: email",
    "SKILL.md: GitHub login",
    "SKILL.md: issue key",
    "SKILL.md: timer, sleep or loop instruction",
  ]);
  for (const target of targets) {
    const { label, directory } = target;
    const { files, findings } = await scanSkill(
      directory,
      login,
      target === source ? sourceFiles : undefined
    );
    console.info(`C1 ${label}: scanned ${files.length} clean files`);
    expect(findings, label).toEqual([]);
  }
});

test("C1 allows the audit-log property in TypeScript and still finds logins", async () => {
  const scratch = makeScratch("timestamp");
  const file = "audit.ts";
  const check = async (source: string, login?: string) => {
    await writeFile(join(scratch, file), source);
    return inspectFile(scratch, file, login);
  };
  expect(await check('const timestamp = row["@timestamp"];')).toEqual([]);
  expect(await check('const owner = row["@review-owner"];')).toEqual(["audit.ts: GitHub login"]);
  expect(await check('const mention = "@timestamp";')).toEqual(["audit.ts: GitHub login"]);
  expect(await check('const timestamp = row["@timestamp"];', "timestamp")).toEqual([
    "audit.ts: GitHub login",
  ]);
});

async function scanSkill(directory: string, login: string | undefined, listedFiles?: string[]) {
  const files = listedFiles ?? (await skillFiles(directory));
  expect(files).toContain("SKILL.md");
  expect(files).toContain("references/never-decide.md");
  expect(files).toContain("scripts/owner-proxy.ts");
  const findings = (
    await Promise.all(files.map((file) => inspectFile(directory, file, login)))
  ).flat();
  return { files, findings };
}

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
  const data = await readFile(join(directory, file), "utf8");
  const text = `${file}\n${data}`;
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
  return findings;
}
