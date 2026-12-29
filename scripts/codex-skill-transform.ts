import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { basename, join } from "node:path";
import { isMap, isPair, isScalar, Pair, parseDocument, Scalar, YAMLMap } from "yaml";

export const CODEX_EXPLICIT_SKILLS: Readonly<
  Record<string, { readonly displayName: string; readonly shortDescription: string }>
> = {
  "thermonuclear-code-quality": {
    displayName: "Thermonuclear Code Quality",
    shortDescription: "Deep maintainability audit of a branch or PR diff",
  },
  "thermonuclear-deep-review": {
    displayName: "Thermonuclear Deep Review",
    shortDescription: "Deep correctness and security review of a diff",
  },
};

function frontMatterBounds(text: string): [number, number] | null {
  if (!text.startsWith("---\n")) return null;
  const close = text.indexOf("\n---\n", 3);
  if (close < 0) return null;
  return [4, close];
}

const DISABLE_LINE = "disable-model-invocation: true";

export function hasDisableModelInvocation(text: string): boolean {
  const bounds = frontMatterBounds(text);
  if (!bounds) return false;
  const fm = text.slice(bounds[0], bounds[1]);
  return fm.split("\n").some((line) => line === DISABLE_LINE);
}

export function stripDisableModelInvocation(file: string, text: string, required: boolean): string {
  const bounds = frontMatterBounds(text);
  if (!bounds) {
    if (required) {
      throw new Error(`${file}: no front matter found, cannot strip ${DISABLE_LINE}`);
    }
    return text;
  }
  const fm = text.slice(bounds[0], bounds[1]);
  const lines = fm.split("\n");
  const idx = lines.indexOf(DISABLE_LINE);
  if (idx < 0) {
    if (required) {
      throw new Error(`${file}: front matter has no "${DISABLE_LINE}" line`);
    }
    return text;
  }
  lines.splice(idx, 1);
  return text.slice(0, bounds[0]) + lines.join("\n") + text.slice(bounds[1]);
}

function readFrontMatterValue(text: string, key: string): string | null {
  const bounds = frontMatterBounds(text);
  if (!bounds) return null;
  const fm = text.slice(bounds[0], bounds[1]);
  const prefix = `${key}: `;
  for (const line of fm.split("\n")) {
    if (!line.startsWith(prefix)) continue;
    let val = line.slice(prefix.length);
    if ((val.startsWith('"') && val.endsWith('"')) || (val.startsWith("'") && val.endsWith("'"))) {
      val = val.slice(1, -1);
    }
    return val;
  }
  return null;
}

function titleCase(kebab: string): string {
  return kebab
    .split("-")
    .map((w) => w.charAt(0).toUpperCase() + w.slice(1))
    .join(" ");
}

export function parseEffectivePolicy(content: string): {
  readonly value: boolean | undefined;
  readonly valid: boolean;
} {
  const doc = parseDocument(content);
  if (doc.errors.length > 0) return { value: undefined, valid: false };

  const root = doc.contents;
  if (!isMap(root)) return { value: undefined, valid: true };

  let policyNode: unknown;
  for (const item of root.items) {
    if (isPair(item) && isScalar(item.key) && item.key.value === "policy") {
      policyNode = item.value;
    }
  }
  if (policyNode === undefined || policyNode === null) {
    return { value: undefined, valid: true };
  }
  if (!isMap(policyNode)) return { value: undefined, valid: true };

  let aiValue: unknown;
  let found = false;
  for (const child of policyNode.items) {
    if (isPair(child) && isScalar(child.key) && child.key.value === "allow_implicit_invocation") {
      aiValue = isScalar(child.value) ? child.value.value : undefined;
      found = true;
    }
  }
  if (!found) return { value: undefined, valid: true };

  if (aiValue === false || aiValue === "false") return { value: false, valid: true };
  return { value: true, valid: true };
}

export interface TransformResult {
  readonly applied: boolean;
  readonly preservedExisting: boolean;
  readonly enforced: boolean;
}

export function enforcePolicyYaml(content: string): string {
  const parsed = parseEffectivePolicy(content);
  if (!parsed.valid) return content;
  if (parsed.value === false) return content;

  const doc = parseDocument(content);
  if (doc.errors.length > 0) return content;

  const root = doc.contents;
  if (!isMap(root)) {
    return (
      content +
      (content.endsWith("\n") ? "" : "\n") +
      "policy:\n  allow_implicit_invocation: false\n"
    );
  }

  let policyPairNode: { value: unknown; key: unknown } | undefined;
  for (const item of root.items) {
    if (isPair(item) && isScalar(item.key) && item.key.value === "policy") {
      policyPairNode = item;
    }
  }

  if (!policyPairNode || !isMap(policyPairNode.value)) {
    if (!policyPairNode) {
      const policyMap = new YAMLMap();
      policyMap.add(new Pair(new Scalar("allow_implicit_invocation"), new Scalar(false)) as never);
      root.add(new Pair(new Scalar("policy"), policyMap) as never);
    } else {
      const policyMap = new YAMLMap();
      policyMap.add(new Pair(new Scalar("allow_implicit_invocation"), new Scalar(false)) as never);
      policyPairNode.value = policyMap;
    }
    return doc.toString({ flowCollectionPadding: false });
  }

  const policyMap = policyPairNode.value;
  let aiValueNode: Scalar | undefined;
  for (const child of policyMap.items) {
    if (isPair(child) && isScalar(child.key) && child.key.value === "allow_implicit_invocation") {
      if (isScalar(child.value)) aiValueNode = child.value as Scalar;
    }
  }

  if (aiValueNode?.range) {
    const [start, valueEnd] = aiValueNode.range;
    return `${content.slice(0, start)}false${content.slice(valueEnd)}`;
  }

  policyMap.add(new Pair(new Scalar("allow_implicit_invocation"), new Scalar(false)) as never);
  return doc.toString({ flowCollectionPadding: false });
}

export function applyCodexTransform(skillDir: string): TransformResult {
  const skillFile = join(skillDir, "SKILL.md");
  if (!existsSync(skillFile)) {
    throw new Error(`${skillFile}: SKILL.md not found`);
  }

  let text = readFileSync(skillFile, "utf8");
  if (!hasDisableModelInvocation(text)) {
    return { applied: false, preservedExisting: false, enforced: false };
  }

  const yamlPath = join(skillDir, "agents", "openai.yaml");
  let yamlAction: "create" | "preserve" | "enforce" = "create";

  if (existsSync(yamlPath)) {
    const existing = readFileSync(yamlPath, "utf8");
    const parsed = parseEffectivePolicy(existing);
    if (!parsed.valid) {
      throw new Error(
        `${yamlPath}: cannot parse policy from existing openai.yaml; leaving both files unchanged`
      );
    }
    yamlAction = parsed.value === false ? "preserve" : "enforce";
  }

  text = stripDisableModelInvocation(skillFile, text, true);
  writeFileSync(skillFile, text);

  if (yamlAction === "preserve") {
    return { applied: true, preservedExisting: true, enforced: false };
  }
  if (yamlAction === "enforce") {
    const existing = readFileSync(yamlPath, "utf8");
    writeFileSync(yamlPath, enforcePolicyYaml(existing));
    return { applied: true, preservedExisting: false, enforced: true };
  }
  const name = basename(skillDir);
  const known = CODEX_EXPLICIT_SKILLS[name];
  const displayName = known?.displayName ?? titleCase(readFrontMatterValue(text, "name") ?? name);
  const shortDescription =
    known?.shortDescription ?? readFrontMatterValue(text, "description") ?? "";

  mkdirSync(join(skillDir, "agents"), { recursive: true });
  writeFileSync(
    yamlPath,
    [
      "interface:",
      `  display_name: ${JSON.stringify(displayName)}`,
      `  short_description: ${JSON.stringify(shortDescription)}`,
      "policy:",
      "  allow_implicit_invocation: false",
      "",
    ].join("\n")
  );

  return { applied: true, preservedExisting: false, enforced: false };
}

if (import.meta.main) {
  const dirs = process.argv.slice(2);
  if (dirs.length === 0) {
    console.error("usage: codex-skill-transform.ts <skill-dir> [<skill-dir> ...]");
    process.exit(1);
  }

  let errors = 0;
  for (const dir of dirs) {
    try {
      const result = applyCodexTransform(dir);
      if (result.applied) {
        const note = result.preservedExisting
          ? " (preserved existing openai.yaml)"
          : result.enforced
            ? " (enforced policy in existing openai.yaml)"
            : "";
        console.log(`codex-skill-transform: transformed ${dir}${note}`);
      }
    } catch (err) {
      console.error(`codex-skill-transform: ${dir}: ${err instanceof Error ? err.message : err}`);
      errors++;
    }
  }
  if (errors > 0) process.exit(1);
}
