import { randomInt } from "node:crypto";
import { readdirSync, readFileSync, statSync } from "node:fs";
import path from "node:path";

const LETTERS = "ABCDEFGHIJKLMNOPQRSTUVWXYZ";
const RANDOM_LENGTH = 24;

export function fixtureSecret(prefix: string): string {
  if (!/^[a-z0-9]{1,8}$/.test(prefix)) {
    throw new Error(
      `fixtureSecret's prefix is 1 to 8 lower-case letters or digits, not ${JSON.stringify(prefix)}`
    );
  }
  let random = "";
  for (let made = 0; made < RANDOM_LENGTH; made += 1) random += LETTERS[randomInt(LETTERS.length)];
  return `${prefix}-${random}`;
}

const SHORTEST_HELD = 10;

const EXEMPT = /\/\/ fixture-secret: \S/;
const EXEMPT_NEXT = /^\s*\/\/ fixture-secret-next-line: \S/;

const NO_CREDENTIAL = /(?:^|_)claim_?token$|^(?:page|next|continuation)_?token$/i;
const SECRET_KEY = /^[A-Z][A-Z0-9_]*(?:TOKEN|SECRET|PASSWORD|CAPABILITY|API_KEY)$/;
const SECRET_NAME =
  /^(?:(?:token|secret|password|capability|apiKey)$|.*(?:Token|Secret|Password|Capability|ApiKey)$)/;
const SECRET_FIELD = /(?:secret|token|password|capability|api_?key)$/i;

const LITERAL = String.raw`("(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'|\`(?:[^\`\\]|\\.)*\`)`;

const FIRST_ARGUMENT = String.raw`((?:[^,()]|\([^()]*\))*)`;

const SINKS: readonly (readonly [RegExp, RegExp | undefined])[] = [
  [
    new RegExp(String.raw`writeFile(?:Sync)?\(.*?,\s*${LITERAL}\s*,\s*\{[^}]*mode:\s*0o600`, "g"),
    undefined,
  ],
  [
    new RegExp(String.raw`(?:writeFile(?:Sync)?|Bun\.write)\(${FIRST_ARGUMENT},\s*${LITERAL}`, "g"),
    /[Tt]oken|[Ss]ecret|[Cc]apability|[Pp]assword|TOKEN|SECRET|CAPABILITY|PASSWORD/,
  ],
  [new RegExp(String.raw`\b([A-Z][A-Z0-9_]*)["']?\]?\s*[:=]\s*${LITERAL}`, "g"), SECRET_KEY],
  [
    new RegExp(
      String.raw`\b(?:const|let)\s+([a-z][A-Za-z0-9]*)\s*(?::\s*[A-Za-z]+\s*)?=\s*${LITERAL}`,
      "g"
    ),
    SECRET_NAME,
  ],
  [new RegExp(String.raw`bearerCredential\(\s*${LITERAL}`, "g"), undefined],
  [
    new RegExp(String.raw`(?:^|[{,])\s*["']?([A-Za-z_][A-Za-z0-9_]*)["']?\s*:\s*${LITERAL}`, "g"),
    SECRET_FIELD,
  ],
];

const RANDOM_CALL =
  /^(?:crypto\.)?(?:randomUUID\(\)|randomBytes\([^)]*\)\.toString\([^)]*\)|fixtureSecret\([^)]*\))$/;

const IDENTIFIER = /^[A-Za-z_][A-Za-z0-9_.]*$/;
const PROSE_WINDOW = /[a-z0-9 _-]{10}/;

function commandOutput(command: string): string[] {
  const echoed = [...command.matchAll(/\becho\s+([^\s;#&|`'"]+)/g)].map((match) => match[1] ?? "");
  const printed = [...command.matchAll(/\bprintf\s+'([^']*)'/g)].map((match) =>
    (match[1] ?? "").replace(/\\\\n|\\n|\s/g, "")
  );
  return [...echoed, ...printed];
}

function mayBeHeld(literal: string): boolean {
  const body = literal.slice(1, -1);
  if (body.startsWith("sha256:")) return false;
  if (body.startsWith("!") || body.startsWith("#!")) {
    return commandOutput(body).some(
      (output) => !output.startsWith("${") && output.length >= SHORTEST_HELD
    );
  }
  if (!literal.startsWith("`") || !body.includes("${")) {
    return body.replace(/\\n$/, "").length >= SHORTEST_HELD;
  }
  const values = [...body.matchAll(/\$\{([^}]*)\}/g)].map((match) => (match[1] ?? "").trim());
  const text = body.split(/\$\{[^}]*\}/);
  if (values.every((value) => RANDOM_CALL.test(value))) {
    return text.some((part) => PROSE_WINDOW.test(part));
  }
  const onlyWhitespace = text.every((part) => part.replace(/\\n|\s/g, "") === "");
  return !(
    onlyWhitespace && values.every((value) => IDENTIFIER.test(value) || RANDOM_CALL.test(value))
  );
}

const SOURCE = /\.[cm]?[jt]sx?$/;
const TEST_FILE = /\.test\.[cm]?[jt]sx?$/;
const RIG_DIRECTORY = /^(?:tests?|__tests__|scripts|e2e)$/;

function testSources(root: string, dir: string = root): string[] {
  const out: string[] = [];
  for (const entry of readdirSync(dir)) {
    if (entry === "node_modules" || entry === "dist" || entry.startsWith(".")) continue;
    const at = path.join(dir, entry);
    if (statSync(at).isDirectory()) {
      out.push(...testSources(root, at));
      continue;
    }
    if (!SOURCE.test(entry)) continue;
    const under = path.relative(root, path.dirname(at)).split(path.sep);
    if (TEST_FILE.test(entry) || under.some((part) => RIG_DIRECTORY.test(part))) out.push(at);
  }
  return out;
}

export function wordBuiltFixtureSecrets(root: string): string[] {
  const files = testSources(root);
  if (files.length === 0) throw new Error(`no test source under ${root}: the check read nothing`);
  const found = new Set<string>();
  for (const file of files) {
    const lines = readFileSync(file, "utf8").split("\n");
    lines.forEach((line, at) => {
      if (EXEMPT.test(line) || /^\s*(?:\/\/|\/\*|\*)/.test(line)) return;
      if (EXEMPT_NEXT.test(lines[at - 1] ?? "")) return;
      for (const [sink, names] of SINKS) {
        for (const match of line.matchAll(sink)) {
          const literal = match[match.length - 1] ?? "";
          const name = match[1] ?? "";
          if (names !== undefined && (!names.test(name) || NO_CREDENTIAL.test(name))) continue;
          if (mayBeHeld(literal)) found.add(`${path.relative(root, file)}:${at + 1}: ${literal}`);
        }
      }
    });
  }
  return [...found];
}
