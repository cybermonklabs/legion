/**
 * Codex explicit-only skill transform.
 *
 * When a skill's SKILL.md front matter contains `disable-model-invocation: true`,
 * this transform:
 *   1. Strips the line from the front matter (not the body).
 *   2. Creates agents/openai.yaml with allow_implicit_invocation: false,
 *      using metadata from CODEX_EXPLICIT_SKILLS for known skills or from
 *      the front matter name/description for unknown skills.
 *
 * Usage as CLI:
 *   bun scripts/codex-skill-transform.ts <skill-dir> [<skill-dir> ...]
 *
 * Usage as module:
 *   import { applyCodexTransform } from "./codex-skill-transform";
 *   applyCodexTransform("/path/to/skill-dir");
 */

import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { basename, join } from "node:path";
import { isMap, isPair, isScalar, Pair, parseDocument, Scalar, YAMLMap } from "yaml";

// ---------------------------------------------------------------------------
// Known explicit-only skills: canonical display names and descriptions.
// When a skill is not in this table, the transform derives values from the
// front matter name and description fields.
// ---------------------------------------------------------------------------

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

// ---------------------------------------------------------------------------
// Front matter parsing
// ---------------------------------------------------------------------------

/** Locate the front matter block: the bytes between the opening `---\n` and
 *  the closing `\n---\n`. Returns [start, end] of the inner content, or null
 *  when the file has no valid front matter delimiters. */
function frontMatterBounds(text: string): [number, number] | null {
  if (!text.startsWith("---\n")) return null;
  const close = text.indexOf("\n---\n", 3);
  if (close < 0) return null;
  return [4, close]; // inner content between the two fences
}

const DISABLE_LINE = "disable-model-invocation: true";

/** Check whether the front matter (not the body) contains the
 *  disable-model-invocation line. */
export function hasDisableModelInvocation(text: string): boolean {
  const bounds = frontMatterBounds(text);
  if (!bounds) return false;
  const fm = text.slice(bounds[0], bounds[1]);
  return fm.split("\n").some((line) => line === DISABLE_LINE);
}

/** Strip the disable-model-invocation line from the front matter.
 *  Returns the text unchanged when the line is absent.
 *  Throws when `required` is true and the line is not found. */
export function stripDisableModelInvocation(
  file: string,
  text: string,
  required: boolean,
): string {
  const bounds = frontMatterBounds(text);
  if (!bounds) {
    if (required) {
      throw new Error(`${file}: no front matter found, cannot strip ${DISABLE_LINE}`);
    }
    return text;
  }
  const fm = text.slice(bounds[0], bounds[1]);
  const lines = fm.split("\n");
  const idx = lines.findIndex((line) => line === DISABLE_LINE);
  if (idx < 0) {
    if (required) {
      throw new Error(
        `${file}: front matter has no "${DISABLE_LINE}" line`,
      );
    }
    return text;
  }
  lines.splice(idx, 1);
  return text.slice(0, bounds[0]) + lines.join("\n") + text.slice(bounds[1]);
}

/** Read a simple front matter value: `key: value`.
 *  Handles unquoted, single-quoted, and double-quoted values.
 *  Returns null when the key is not found. */
function readFrontMatterValue(text: string, key: string): string | null {
  const bounds = frontMatterBounds(text);
  if (!bounds) return null;
  const fm = text.slice(bounds[0], bounds[1]);
  const prefix = `${key}: `;
  for (const line of fm.split("\n")) {
    if (!line.startsWith(prefix)) continue;
    let val = line.slice(prefix.length);
    // Strip surrounding quotes
    if (
      (val.startsWith('"') && val.endsWith('"')) ||
      (val.startsWith("'") && val.endsWith("'"))
    ) {
      val = val.slice(1, -1);
    }
    return val;
  }
  return null;
}

/** Title-case a kebab-case string: "thermonuclear-code-quality" -> "Thermonuclear Code Quality" */
function titleCase(kebab: string): string {
  return kebab
    .split("-")
    .map((w) => w.charAt(0).toUpperCase() + w.slice(1))
    .join(" ");
}

// ---------------------------------------------------------------------------
// YAML policy parsing and enforcement
//
// Uses the `yaml` package for genuine parsing and AST-based edits.
// Bundled into the Docker-image copy via `bun build --target=bun` so the
// standalone script at /opt/legion/bin/ does not need a node_modules tree.
// ---------------------------------------------------------------------------

/**
 * Parse the effective value of `policy.allow_implicit_invocation` from an
 * openai.yaml file using the `yaml` package.
 *
 * Returns `{ value, valid }` where:
 *  - `value` is `false`, `true`, or `undefined` (absent)
 *  - `valid` is `false` when the YAML has parse errors (malformed syntax,
 *    duplicate mapping keys, etc.)
 */
export function parseEffectivePolicy(
  content: string,
): { readonly value: boolean | undefined; readonly valid: boolean } {
  const doc = parseDocument(content);
  if (doc.errors.length > 0) return { value: undefined, valid: false };

  const root = doc.contents;
  if (!isMap(root)) return { value: undefined, valid: true };

  // Find the policy key.
  let policyNode: unknown = undefined;
  for (const item of root.items) {
    if (isPair(item) && isScalar(item.key) && item.key.value === "policy") {
      policyNode = item.value;
    }
  }
  if (policyNode === undefined || policyNode === null) {
    return { value: undefined, valid: true };
  }
  if (!isMap(policyNode)) return { value: undefined, valid: true };

  // Find allow_implicit_invocation as a direct child of policy.
  let aiValue: unknown = undefined;
  let found = false;
  for (const child of policyNode.items) {
    if (isPair(child) && isScalar(child.key) && child.key.value === "allow_implicit_invocation") {
      aiValue = isScalar(child.value) ? child.value.value : undefined;
      found = true;
    }
  }
  if (!found) return { value: undefined, valid: true };

  // Coerce to boolean: `false` only for the exact value false or the string
  // "false".  Everything else ("yes", "true", true, etc.) is treated as
  // "not false" so the caller enforces the policy.
  if (aiValue === false || aiValue === "false") return { value: false, valid: true };
  return { value: true, valid: true };
}

// ---------------------------------------------------------------------------
// Transform
// ---------------------------------------------------------------------------

export interface TransformResult {
  /** Whether the transform was applied (the skill had disable-model-invocation). */
  readonly applied: boolean;
  /** Whether an existing agents/openai.yaml was preserved (not overwritten). */
  readonly preservedExisting: boolean;
  /** Whether allow_implicit_invocation: false was enforced on an existing yaml. */
  readonly enforced: boolean;
}

/**
 * Enforce allow_implicit_invocation: false in an existing openai.yaml.
 *
 * Parses the document with the `yaml` package to locate the target value,
 * then splices the original text at the parsed byte ranges so comments,
 * flow-collection padding, indentation and every unrelated field stay
 * byte-identical.
 *
 * Returns the content unchanged when the YAML is malformed or the
 * policy is already false.
 */
export function enforcePolicyYaml(content: string): string {
  const parsed = parseEffectivePolicy(content);
  if (!parsed.valid) return content;
  if (parsed.value === false) return content;

  const doc = parseDocument(content);
  // parseEffectivePolicy already validated, but guard anyway.
  if (doc.errors.length > 0) return content;

  const root = doc.contents;
  if (!isMap(root)) {
    return content + (content.endsWith("\n") ? "" : "\n") +
      "policy:\n  allow_implicit_invocation: false\n";
  }

  // Find the policy pair.
  let policyPairNode: { value: unknown; key: unknown } | undefined;
  for (const item of root.items) {
    if (isPair(item) && isScalar(item.key) && item.key.value === "policy") {
      policyPairNode = item;
    }
  }

  if (!policyPairNode || !isMap(policyPairNode.value)) {
    // No policy mapping.  Fall back to AST insertion (toString).
    if (!policyPairNode) {
      const policyMap = new YAMLMap();
      policyMap.add(new Pair(new Scalar("allow_implicit_invocation"), new Scalar(false)));
      root.add(new Pair(new Scalar("policy"), policyMap));
    } else {
      const policyMap = new YAMLMap();
      policyMap.add(new Pair(new Scalar("allow_implicit_invocation"), new Scalar(false)));
      policyPairNode.value = policyMap;
    }
    return doc.toString({ flowCollectionPadding: false });
  }

  // Find allow_implicit_invocation as a direct child.
  const policyMap = policyPairNode.value;
  let aiValueNode: { range?: [number, number, number]; value: unknown } | undefined;
  for (const child of policyMap.items) {
    if (isPair(child) && isScalar(child.key) && child.key.value === "allow_implicit_invocation") {
      if (isScalar(child.value)) aiValueNode = child.value;
    }
  }

  if (aiValueNode?.range) {
    // Splice the original text: replace the value span with "false".
    const [start, valueEnd] = aiValueNode.range;
    return content.slice(0, start) + "false" + content.slice(valueEnd);
  }

  // Policy mapping exists but has no allow_implicit_invocation.
  // Insert via AST so the library picks the right position and indent.
  policyMap.add(new Pair(new Scalar("allow_implicit_invocation"), new Scalar(false)));
  return doc.toString({ flowCollectionPadding: false });
}

/**
 * Apply the Codex explicit-only transform to a skill directory.
 *
 * When the skill's SKILL.md front matter contains `disable-model-invocation: true`:
 *   1. Validates the existing openai.yaml (if any) BEFORE mutating anything.
 *   2. Strips the disable-model-invocation line from the front matter.
 *   3. Creates agents/openai.yaml with allow_implicit_invocation: false,
 *      or enforces allow_implicit_invocation: false in an existing one.
 *
 * Returns whether the transform was applied, whether an existing yaml was kept
 * unchanged, and whether the policy was enforced on an existing yaml.
 */
export function applyCodexTransform(skillDir: string): TransformResult {
  const skillFile = join(skillDir, "SKILL.md");
  if (!existsSync(skillFile)) {
    throw new Error(`${skillFile}: SKILL.md not found`);
  }

  let text = readFileSync(skillFile, "utf8");
  if (!hasDisableModelInvocation(text)) {
    return { applied: false, preservedExisting: false, enforced: false };
  }

  // Validate existing yaml BEFORE mutating SKILL.md
  const yamlPath = join(skillDir, "agents", "openai.yaml");
  let yamlAction: "create" | "preserve" | "enforce" = "create";

  if (existsSync(yamlPath)) {
    const existing = readFileSync(yamlPath, "utf8");
    const parsed = parseEffectivePolicy(existing);
    if (!parsed.valid) {
      throw new Error(
        `${yamlPath}: cannot parse policy from existing openai.yaml; leaving both files unchanged`,
      );
    }
    yamlAction = parsed.value === false ? "preserve" : "enforce";
  }

  // Now safe to mutate: strip the line from front matter
  text = stripDisableModelInvocation(skillFile, text, true);
  writeFileSync(skillFile, text);

  // Apply the yaml action
  if (yamlAction === "preserve") {
    return { applied: true, preservedExisting: true, enforced: false };
  }
  if (yamlAction === "enforce") {
    const existing = readFileSync(yamlPath, "utf8");
    writeFileSync(yamlPath, enforcePolicyYaml(existing));
    return { applied: true, preservedExisting: false, enforced: true };
  }
  // Create new openai.yaml
  const name = basename(skillDir);
  const known = CODEX_EXPLICIT_SKILLS[name];
  const displayName = known?.displayName ?? titleCase(readFrontMatterValue(text, "name") ?? name);
  const shortDescription =
    known?.shortDescription ?? (readFrontMatterValue(text, "description") ?? "");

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
    ].join("\n"),
  );

  return { applied: true, preservedExisting: false, enforced: false };
}

// ---------------------------------------------------------------------------
// CLI entry point
// ---------------------------------------------------------------------------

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
