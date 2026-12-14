import { existsSync, readFileSync, realpathSync } from "node:fs";
import { dirname, join } from "node:path";

export const packages = [
  {
    name: "micromark",
    sources: [
      { file: "lib/initialize/document.js", marker: "lazyScanFrom" },
      { file: "lib/initialize/document.js", marker: "elementCount" },
      { file: "lib/initialize/document.js", marker: "list.continuation.tokenize.call(self" },
      { file: "lib/initialize/text.js", marker: "elementCount" },
      { file: "lib/initialize/text.js", marker: "elementGuard" },
      { file: "lib/create-tokenizer.js", marker: "lastFinishedChunks" },
      { file: "lib/create-tokenizer.js", marker: "below: stack" },
    ],
  },
  {
    name: "micromark-util-subtokenize",
    sources: [
      { file: "index.js", marker: "events.left = eventsArray" },
      { file: "index.js", marker: "exits.concat(" },
    ],
  },
  {
    name: "micromark-core-commonmark",
    sources: [
      { file: "lib/label-end.js", marker: "_labelEndSeen" },
      { file: "lib/label-end.js", marker: "_resourceTitleFailed" },
      { file: "lib/attention.js", marker: "noOpenerBelow" },
      { file: "lib/list.js", marker: "markdownLineEnding" },
      { file: "lib/list.js", marker: "elementCount" },
      { file: "lib/hard-break-escape.js", marker: "elementCount" },
      { file: "lib/attention.js", marker: "inlineSourceFact" },
      { file: "lib/code-text.js", marker: "inlineSourceFact" },
      { file: "lib/label-end.js", marker: "inlineSourceFact" },
      { file: "lib/label-end.js", marker: "constructs.elementGuard" },
      { file: "lib/attention.js", marker: "elementGuardMatch" },
      { file: "lib/html-text.js", marker: "inlineSourceFact" },
      { file: "lib/html-text.js", marker: "unclosedFrom" },
      { file: "lib/autolink.js", marker: "inlineSourceFact" },
      { file: "lib/label-start-image.js", marker: "inlineSourceFact" },
      { file: "lib/thematic-break.js", marker: "stopsInChunk" },
      { file: "lib/attention.js", marker: "events !== input" },
    ],
  },
  {
    name: "micromark-extension-gfm-autolink-literal",
    sources: [
      { file: "lib/syntax.js", marker: "_gfmAutolinkTrailFailed" },
      { file: "lib/syntax.js", marker: "_gfmAutolinkDomainFailed" },
      { file: "lib/syntax.js", marker: "unbalancedWalks" },
      { file: "lib/syntax.js", marker: "previousEmailAhead" },
    ],
  },
  {
    name: "micromark-extension-gfm-table",
    sources: [
      { file: "lib/edit-map.js", marker: "this.changes" },
      { file: "lib/syntax.js", marker: "elementCount" },
      { file: "lib/syntax.js", marker: "count('tableHead', head.start.offset, size)" },
    ],
  },
  {
    name: "micromark-extension-gfm-footnote",
    sources: [
      { file: "lib/syntax.js", marker: "_gfmFootnoteCallStop" },
      { file: "lib/syntax.js", marker: "definedFootnotes" },
    ],
  },
  {
    name: "micromark-extension-gfm-strikethrough",
    sources: [
      { file: "lib/syntax.js", marker: "inlineSourceFact" },
      { file: "lib/syntax.js", marker: "noOpenerBelow" },
      { file: "lib/syntax.js", marker: "strikethroughResolvedSpan" },
      { file: "lib/syntax.js", marker: "events !== input" },
    ],
  },
  {
    name: "mdast-util-gfm-autolink-literal",
    sources: [
      { file: "lib/index.js", marker: "value.indexOf('@', this.lastIndex)" },
      { file: "lib/index.js", marker: "urlStart" },
    ],
  },
  {
    name: "mdast-util-from-markdown",
    sources: [
      { file: "lib/index.js", marker: "function prepareList(events, start, length, insertions)" },
      { file: "lib/index.js", marker: "inlineNestingCap" },
      { file: "lib/index.js", marker: "events = []" },
    ],
  },
  {
    name: "mdast-util-to-markdown",
    sources: [{ file: "lib/util/safe.js", marker: "position in infos" }],
  },
  {
    name: "mdast-util-find-and-replace",
    sources: [
      { file: "lib/index.js", marker: "function placeOf(siblings, node)" },
      { file: "lib/index.js", marker: "parent.children.push(nodes[i])" },
      { file: "lib/index.js", marker: "siblings.length === 1" },
    ],
  },
  {
    name: "unist-util-visit-parents",
    sources: [{ file: "lib/index.js", marker: "visitNode(tree, undefined, [])" }],
  },
  {
    name: "remark-inline-links",
    sources: [{ file: "lib/index.js", marker: "function inline(parent)" }],
  },
] as const;

/**
 * The correctness fixes the workspace's patches hold beside their optimizations. The oracle holds
 * each one too, from the reference patch beside this script, so that the comparison holds the
 * optimizations alone: micromark's pull request 273, which lets a list open after indented code as
 * CommonMark reads it (docs/upstream.md, "Editor and parser patches").
 */
export const corrections = [
  {
    name: "micromark",
    patch: join(import.meta.dir, "parity-oracle", "micromark@4.0.2.patch"),
    sources: [
      { file: "lib/initialize/document.js", marker: "childFlow.currentConstruct !== codeIndented" },
      {
        file: "dev/lib/initialize/document.js",
        marker: "childFlow.currentConstruct !== codeIndented",
      },
    ],
  },
] as const;

export type Tree = Record<string, string>;

/**
 * Where each package the fuzz needs stands, resolved from `from` through the package that depends
 * on it, so the walk holds in this workspace's isolated layout and in the oracle's hoisted one.
 */
export function locate(from: string): Tree {
  const at: Tree = {};
  const resolve = (name: string, source: string): string => {
    at[name] = dirname(Bun.resolveSync(name, source));
    return at[name];
  };
  const remarkParse = resolve("remark-parse", from);
  const fromMarkdown = resolve("mdast-util-from-markdown", remarkParse);
  const micromark = resolve("micromark", fromMarkdown);
  resolve("micromark-util-subtokenize", micromark);
  resolve("micromark-core-commonmark", from);
  const remarkGfm = resolve("remark-gfm", from);
  const gfm = resolve("micromark-extension-gfm", remarkGfm);
  resolve("micromark-extension-gfm-autolink-literal", gfm);
  resolve("micromark-extension-gfm-table", gfm);
  resolve("micromark-extension-gfm-footnote", gfm);
  resolve("micromark-extension-gfm-strikethrough", gfm);
  const mdastGfm = resolve("mdast-util-gfm", remarkGfm);
  const autolinkLiteral = resolve("mdast-util-gfm-autolink-literal", mdastGfm);
  const findAndReplace = resolve("mdast-util-find-and-replace", autolinkLiteral);
  resolve("unist-util-visit-parents", findAndReplace);
  resolve("remark-inline-links", from);
  resolve("mdast-util-to-markdown", from);
  return at;
}

export function patchState(at: Tree, patched: boolean): void {
  for (const { name, sources } of packages) {
    for (const { file, marker } of sources) {
      const present = readFileSync(join(at[name], file), "utf8").includes(marker);
      if (present !== patched) {
        const where = patched ? "this workspace" : "the oracle";
        throw new Error(
          `${name}/${file} in ${where} ${present ? "carries" : "is missing"} optimization marker ${marker}`
        );
      }
    }
  }
}

/** Each source of `at` that lacks one of the correctness fixes, as `name/file`. */
export function missingCorrections(at: Tree): string[] {
  return corrections.flatMap(({ name, sources }) =>
    sources
      .filter(({ file, marker }) => !readFileSync(join(at[name], file), "utf8").includes(marker))
      .map(({ file }) => `${name}/${file}`)
  );
}

interface PackageManifest {
  name: string;
  version: string;
  dependencies?: Record<string, string>;
  optionalDependencies?: Record<string, string>;
  peerDependencies?: Record<string, string>;
  peerDependenciesMeta?: Record<string, { optional?: boolean }>;
}

export interface Dependency {
  name: string;
  version: string;
  directory: string;
  dependencies: Record<string, Dependency>;
}

function packageAt(name: string, from: string): string | undefined {
  // Manifests need not be exported, and type-only dependencies have no runtime entry to resolve.
  for (let directory = from; ; directory = dirname(directory)) {
    const candidate = join(directory, "node_modules", name);
    if (existsSync(join(candidate, "package.json"))) return realpathSync(candidate);
    if (dirname(directory) === directory) return undefined;
  }
}

export function dependencyTree(at: Tree): Record<string, Dependency> {
  const seen = new Map<string, Dependency>();
  const visit = (name: string, directory: string): Dependency => {
    const existing = seen.get(directory);
    if (existing) return existing;
    const manifest = JSON.parse(
      readFileSync(join(directory, "package.json"), "utf8")
    ) as PackageManifest;
    const node: Dependency = {
      name,
      version: manifest.version,
      directory,
      dependencies: {},
    };
    seen.set(directory, node);
    const names = new Set([
      ...Object.keys(manifest.dependencies ?? {}),
      ...Object.keys(manifest.optionalDependencies ?? {}),
      ...Object.keys(manifest.peerDependencies ?? {}),
    ]);
    for (const child of [...names].sort()) {
      const childDirectory = packageAt(child, directory);
      if (childDirectory) {
        node.dependencies[child] = visit(child, childDirectory);
      } else if (
        !(child in (manifest.optionalDependencies ?? {})) &&
        !manifest.peerDependenciesMeta?.[child]?.optional
      ) {
        throw new Error(`${name} cannot resolve dependency ${child}`);
      }
    }
    return node;
  };
  const roots: Record<string, Dependency> = {};
  for (const [name, directory] of Object.entries(at)) {
    roots[name] = visit(name, realpathSync(directory));
  }
  return roots;
}

export function oracleManifest(
  roots: Record<string, Dependency>,
  patchedDependencies: Record<string, string>
): string {
  const dependencies: Record<string, string> = {};
  const overrides: Record<string, string> = {};
  const seen = new Set<Dependency>();
  const visit = (node: Dependency): void => {
    if (seen.has(node)) return;
    seen.add(node);
    for (const child of Object.values(node.dependencies)) {
      const key = `${node.name}@${node.version}>${child.name}`;
      const prior = overrides[key];
      if (prior && prior !== child.version) {
        throw new Error(`${key} resolves both ${prior} and ${child.version} in this workspace`);
      }
      overrides[key] = child.version;
      visit(child);
    }
  };
  for (const [name, node] of Object.entries(roots)) {
    dependencies[name] = node.version;
    overrides[name] = node.version;
    visit(node);
  }
  return `${JSON.stringify(
    { name: "proof-editor-parity-oracle", private: true, dependencies, overrides, patchedDependencies },
    null,
    2
  )}\n`;
}

export function checkVersions(roots: Record<string, Dependency>, from: string): void {
  const seen = new Map<Dependency, Set<string>>();
  const visit = (node: Dependency, directory: string | undefined): void => {
    if (!directory) {
      throw new Error(`${node.name}: workspace ${node.version}, oracle missing`);
    }
    const actual = JSON.parse(
      readFileSync(join(directory, "package.json"), "utf8")
    ) as PackageManifest;
    if (actual.version !== node.version || actual.name !== node.name) {
      throw new Error(`${node.name}: workspace ${node.version}, oracle ${actual.version}`);
    }
    const checked = seen.get(node) ?? new Set<string>();
    if (checked.has(directory)) return;
    checked.add(directory);
    seen.set(node, checked);
    for (const [name, child] of Object.entries(node.dependencies)) {
      visit(child, packageAt(name, directory));
    }
  };
  for (const [name, node] of Object.entries(roots)) visit(node, packageAt(name, from));
}
