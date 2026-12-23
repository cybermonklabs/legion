import { existsSync, realpathSync } from "node:fs";
import { readdir, readFile, realpath, stat, writeFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { dirname, isAbsolute, join, resolve, sep } from "node:path";
import parseSpdxExpression from "spdx-expression-parse";
import spdxLicenses from "spdx-license-list/full";
import { z } from "zod";

const LICENSE_FILE = /^(licen[cs]e|copying)([.-].*)?$/i;
const NOTICE_FILE = /^notice([.-].*)?$/i;
const NODE_MODULES = `${sep}node_modules${sep}`;

interface BundledPackage {
  name: string;
  version: string;
  license: string | null;
  source: string | null;
  files: { name: string; text: string }[];
  standardTexts: { id: string; text: string }[];
}

function installedRootOf(modulePath: string): string | null {
  const at = modulePath.lastIndexOf(NODE_MODULES);
  if (at < 0) return null;
  const rest = modulePath.slice(at + NODE_MODULES.length).split(sep);
  const depth = rest[0]?.startsWith("@") ? 2 : 1;
  return modulePath.slice(0, at + NODE_MODULES.length) + rest.slice(0, depth).join(sep);
}

async function readManifest(directory: string): Promise<Record<string, unknown> | null> {
  try {
    return JSON.parse(await readFile(join(directory, "package.json"), "utf8"));
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return null;
    throw error;
  }
}

async function licensedWorkspaceRootOf(modulePath: string): Promise<string | null> {
  let directory = dirname(modulePath);
  while (directory !== dirname(directory)) {
    const manifest = await readManifest(directory);
    if (manifest !== null) {
      if ("workspaces" in manifest) return null;
      const names = await readdir(directory);
      return names.some((name) => LICENSE_FILE.test(name)) ? directory : null;
    }
    directory = dirname(directory);
  }
  return null;
}

const PackageIdentity = z.object({ name: z.string().min(1), version: z.string().min(1) });
const LicenseObject = z.object({ type: z.string() });
const PackageLicense = z.object({
  license: z.union([z.string(), LicenseObject]).nullable().optional(),
  licenses: z.array(LicenseObject).min(1).optional(),
  repository: z
    .union([z.string(), z.object({ url: z.string() })])
    .optional()
    .catch(undefined),
  homepage: z.string().optional().catch(undefined),
});

function licenseLeaves(expression: parseSpdxExpression.Info): parseSpdxExpression.LicenseInfo[] {
  if ("license" in expression) return [expression];
  return [...licenseLeaves(expression.left), ...licenseLeaves(expression.right)];
}

function standardTextsFor(
  expression: parseSpdxExpression.Info,
  license: string,
  label: string
): { id: string; text: string }[] {
  return licenseLeaves(expression).map((leaf) => {
    const text = spdxLicenses[leaf.license]?.licenseText;
    if ("exception" in leaf || text === undefined) {
      throw new Error(
        `${label} declares ${license}, whose terms are not on the SPDX License List, and ` +
          "ships no license file; find its terms before bundling it"
      );
    }
    return { id: leaf.license, text: text.trim() };
  });
}

async function readPackage(root: string): Promise<BundledPackage> {
  const manifest: unknown = JSON.parse(await readFile(join(root, "package.json"), "utf8"));
  const identity = PackageIdentity.safeParse(manifest);
  if (!identity.success) {
    throw new Error(`${root}/package.json names no package name and version`);
  }
  const { name, version } = identity.data;
  const label = `${name}@${version}`;
  const fields = PackageLicense.safeParse(manifest);
  if (!fields.success) {
    throw new Error(
      `${label} declares its license in a shape npm does not define ` +
        `(${fields.error.issues.map((issue) => issue.path.join(".")).join(", ")}); ` +
        "find its terms before bundling it"
    );
  }
  const { license: declared, licenses, repository, homepage } = fields.data;
  const license =
    typeof declared === "string"
      ? declared
      : (declared?.type ?? licenses?.map((entry) => entry.type).join(" OR ") ?? null);
  const entries = (await readdir(root, { withFileTypes: true }))
    .filter((entry) => entry.isFile())
    .map((entry) => entry.name)
    .sort();
  const licenseNames = entries.filter((entry) => LICENSE_FILE.test(entry));
  const names = entries.filter((entry) => LICENSE_FILE.test(entry) || NOTICE_FILE.test(entry));
  const files = await Promise.all(
    names.map(async (file) => ({
      name: file,
      text: (await readFile(join(root, file), "utf8")).trim(),
    }))
  );
  const standardTexts: { id: string; text: string }[] = [];
  if (license === null) {
    if (licenseNames.length === 0) {
      throw new Error(
        `${label} declares no license and ships no license file; find its terms before bundling it`
      );
    }
  } else {
    let expression: parseSpdxExpression.Info;
    try {
      expression = parseSpdxExpression(license);
    } catch {
      throw new Error(
        `${label} declares an unrecognized license ${license}; find its terms before bundling it`
      );
    }
    if (licenseNames.length === 0) {
      standardTexts.push(...standardTextsFor(expression, license, label));
    }
  }
  const source =
    (typeof repository === "string" ? repository : repository?.url) ?? homepage ?? null;
  return { name, version, license, source, files, standardTexts };
}

export async function thirdPartyNotices(inputs: Iterable<string>, base: string): Promise<string> {
  const roots = new Set<string>();
  for (const input of inputs) {
    const modulePath = await realpath(resolve(base, input));
    const root = installedRootOf(modulePath) ?? (await licensedWorkspaceRootOf(modulePath));
    if (root !== null) roots.add(root);
  }
  const packages = new Map<string, BundledPackage>();
  for (const root of roots) {
    const bundled = await readPackage(root);
    packages.set(`${bundled.name}@${bundled.version}`, bundled);
  }
  const sorted = [...packages].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
  const sections = sorted.map(([key, bundled]) => {
    const lines = [key, `License: ${bundled.license ?? "(not declared in package.json)"}`];
    if (bundled.source !== null) lines.push(`Source: ${bundled.source}`);
    for (const standard of bundled.standardTexts) {
      lines.push(
        "",
        `--- ${standard.id}: the SPDX License List's standard text (the package ships no license file) ---`,
        "",
        standard.text
      );
    }
    for (const file of bundled.files) {
      lines.push("", `--- ${file.name} ---`, "", file.text);
    }
    return lines.join("\n");
  });
  const rule = `\n\n${"=".repeat(80)}\n\n`;
  return (
    "Third-party software inlined into the bundles in this directory, with each package's license.\n" +
    rule.trimStart() +
    sections.join(rule) +
    "\n"
  );
}

export function packageRoot(name: string, from: string): string {
  for (let directory = resolve(from); ; directory = dirname(directory)) {
    const candidate = join(directory, "node_modules", name);
    if (existsSync(join(candidate, "package.json"))) return realpathSync(candidate);
    if (directory === dirname(directory)) {
      throw new Error(`no package ${name} is installed above ${from}`);
    }
  }
}

export interface GeneratedCode {
  id: RegExp;
  packages: string[];
}

export function viteRuntimeGeneratedCode(viteRoot: string): GeneratedCode {
  return { id: /^\0vite\//, packages: [viteRoot] };
}

interface ViteBuild {
  getModuleIds(): Iterable<string>;
  getWatchFiles?(): string[];
}
type ViteOutput =
  | { type: "chunk"; modules: Record<string, unknown> }
  | { type: "asset"; fileName: string; originalFileNames: readonly string[] };

const TAILWIND_JS_DIRECTIVE = /@(?:plugin|config)\s+["']([^"']+)["']/g;

export async function viteBundleInputs(
  build: ViteBuild,
  bundle: Record<string, ViteOutput>,
  root: string,
  generated: GeneratedCode[]
): Promise<Set<string>> {
  const file = (id: string) => resolve(root, id.replace(/\?.*$/, ""));
  const inputs = new Set<string>();
  const unaccounted = new Set<string>();
  const generatedBy = (id: string) => {
    const rule = generated.find((candidate) => candidate.id.test(id));
    if (rule === undefined) unaccounted.add(id);
    else for (const directory of rule.packages) inputs.add(join(directory, "package.json"));
  };
  for (const output of Object.values(bundle)) {
    if (output.type === "chunk") {
      for (const id of Object.keys(output.modules)) {
        if (isAbsolute(id)) inputs.add(file(id));
        else generatedBy(id);
      }
    } else if (output.originalFileNames.length === 0) {
      generatedBy(output.fileName);
    } else {
      for (const id of output.originalFileNames) inputs.add(file(id));
    }
  }
  if (unaccounted.size > 0) {
    throw new Error(
      `the build emits ${JSON.stringify([...unaccounted])}, which no source file or known ` +
        "generator accounts for; name the package that generates each"
    );
  }
  const modules = new Set([...build.getModuleIds()].filter((id) => isAbsolute(id)).map(file));
  for (const id of build.getWatchFiles?.() ?? []) {
    const path = file(id);
    if (!modules.has(path) && (await stat(path).catch(() => null))?.isFile()) inputs.add(path);
  }
  for (const input of [...inputs].filter((path) => path.endsWith(".css"))) {
    const resolveFrom = createRequire(input).resolve;
    for (const [, specifier] of (await readFile(input, "utf8")).matchAll(TAILWIND_JS_DIRECTIVE)) {
      inputs.add(resolveFrom(specifier as string));
    }
  }
  return inputs;
}

if (import.meta.main) {
  const usage =
    "usage: bun scripts/third-party-notices.ts [--input <file>]... <metafile>... <out>\n";
  const args = process.argv.slice(2);
  const inputs: string[] = [];
  while (args[0] === "--input") {
    const file = args[1];
    if (file === undefined) {
      process.stderr.write(usage);
      process.exit(2);
    }
    inputs.push(file);
    args.splice(0, 2);
  }
  const out = args.pop();
  if (out === undefined || args.length === 0) {
    process.stderr.write(usage);
    process.exit(2);
  }
  for (const metafile of args) {
    const parsed = JSON.parse(await readFile(metafile, "utf8")) as {
      inputs: Record<string, unknown>;
    };
    inputs.push(...Object.keys(parsed.inputs));
  }
  await writeFile(out, await thirdPartyNotices(inputs, process.cwd()));
}
