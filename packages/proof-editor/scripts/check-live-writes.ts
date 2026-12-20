/**
 * The live-write rule: every Yjs write in a non-test file of `src/` is a site that
 * `src/live-writes.ts` registers, with its kind, so no write reaches a page's live document
 * without the hook that judges it, or a reason it needs none. It reads each file with the
 * TypeScript compiler and its type checker, and finds each write form by the declaration it
 * resolves to: `Y.applyUpdate` and `Y.applyUpdateV2`; `Y.transact` and `.transact` on a document,
 * whose callback's writes are the transaction's; each write method of a Yjs type or struct;
 * y-prosemirror's writers; each construction of `Y.UndoManager` or a class extending it; and
 * `super.undo()` and `super.redo()` on one. A write the checker cannot resolve to Yjs, such as one
 * through a variable that holds `Y.applyUpdate`, is not seen.
 *
 * A site's key is its file, the declaration it is in, its form, the target and the origin as the
 * source spells them (`LiveWrite`), and each entry records how many sites have its key, so a
 * second apply in one declaration is refused until its entry says so.
 *
 * `bun scripts/check-live-writes.ts [<directory> [<registry>]]`, from the package: reads
 * `<directory>` (`src` by default) with the registry `<registry>` (`<directory>/live-writes.ts`
 * by default), prints each site no entry names as `<file>:<line>:<col> live-writes: …`, each entry
 * whose count is not the number of sites found, each entry that names no site and each key two
 * entries share, and exits 1 on any, or when it read no file.
 */

import { join, relative, resolve, sep } from "node:path";
import * as ts from "typescript";
import { LIVE_WRITES, type LiveWrite } from "../src/live-writes";

const packageDir = join(import.meta.dir, "..");

/** The write methods of Yjs's types (`Y.Text`, `Y.Array`, `Y.Map`, the XML types) and of an item. */
const TYPE_WRITES: Record<string, true> = {
  applyDelta: true,
  clear: true,
  delete: true,
  format: true,
  insert: true,
  insertAfter: true,
  insertEmbed: true,
  push: true,
  removeAttribute: true,
  set: true,
  setAttribute: true,
  unshift: true,
};
const Y_PROSEMIRROR_WRITERS: Record<string, true> = {
  prosemirrorJSONToYDoc: true,
  prosemirrorJSONToYXmlFragment: true,
  prosemirrorToYDoc: true,
  prosemirrorToYXmlFragment: true,
  updateYFragment: true,
};
const YJS = `${sep}yjs${sep}dist${sep}src${sep}`;
const Y_PROSEMIRROR = `${sep}y-prosemirror${sep}dist${sep}src${sep}`;

type Key = Pick<LiveWrite, "file" | "declaration" | "form" | "target" | "origin">;

interface Found extends Key {
  /** Where the site is, as `<file>:<line>:<col>` from the working directory. */
  readonly at: string;
}

function keyText({ file, declaration, form, target, origin }: Key): string {
  return `${file}#${declaration} ${form} on ${target}${origin === "" ? "" : ` with origin ${origin}`}`;
}

/** The declaration `node` is in, as `Site.declaration` names it. */
function declarationOf(node: ts.Node): string {
  for (let at = node.parent; at !== undefined; at = at.parent) {
    if (ts.isFunctionDeclaration(at) && at.name !== undefined) return at.name.text;
    if (ts.isConstructorDeclaration(at)) return `${at.parent.name?.text ?? "class"}.constructor`;
    if (
      (ts.isMethodDeclaration(at) ||
        ts.isGetAccessorDeclaration(at) ||
        ts.isSetAccessorDeclaration(at) ||
        ts.isPropertyDeclaration(at)) &&
      ts.isClassLike(at.parent)
    ) {
      return `${at.parent.name?.text ?? "class"}.${at.name.getText()}`;
    }
    if (ts.isMethodDeclaration(at)) return at.name.getText();
    if (
      (ts.isArrowFunction(at) || ts.isFunctionExpression(at)) &&
      (ts.isVariableDeclaration(at.parent) || ts.isPropertyAssignment(at.parent))
    ) {
      return at.parent.name.getText();
    }
  }
  return "module";
}

/** The declaration `symbol` resolves to, through any import or re-export. */
function declarationOfSymbol(
  checker: ts.TypeChecker,
  symbol: ts.Symbol | undefined
): ts.Declaration | undefined {
  const resolved =
    symbol !== undefined && symbol.flags & ts.SymbolFlags.Alias
      ? checker.getAliasedSymbol(symbol)
      : symbol;
  return resolved?.declarations?.[0];
}

function isIn(declaration: ts.Declaration | undefined, library: string): boolean {
  return declaration?.getSourceFile().fileName.includes(library) ?? false;
}

/** Whether `type` is Yjs's `UndoManager` or extends it. */
function isUndoManager(type: ts.Type): boolean {
  const symbol = type.getSymbol();
  if (
    symbol?.name === "UndoManager" &&
    isIn(symbol.declarations?.[0], `${YJS}utils${sep}UndoManager.d.ts`)
  ) {
    return true;
  }
  return (type.isClassOrInterface() ? (type.getBaseTypes() ?? []) : []).some(isUndoManager);
}

interface Write {
  readonly form: string;
  readonly target: ts.Node | undefined;
  readonly origin: ts.Node | undefined;
  /** A transaction, whose callback's writes are its own. */
  readonly transaction: boolean;
}

/** The write `node` makes, where it is one of the forms the rule reads. */
function writeOf(checker: ts.TypeChecker, node: ts.Node): Write | undefined {
  if (ts.isNewExpression(node)) {
    const type = checker.getTypeAtLocation(node);
    if (!isUndoManager(type)) return undefined;
    return {
      form: `new ${type.getSymbol()?.name}`,
      target: node.arguments?.[0],
      origin: undefined,
      transaction: false,
    };
  }
  if (!ts.isCallExpression(node)) return undefined;
  const callee = node.expression;
  const name = ts.isPropertyAccessExpression(callee)
    ? callee.name
    : ts.isIdentifier(callee)
      ? callee
      : undefined;
  if (name === undefined) return undefined;
  const declaration = declarationOfSymbol(checker, checker.getSymbolAtLocation(name));
  const [first, second, third] = node.arguments;
  if (
    ts.isPropertyAccessExpression(callee) &&
    callee.expression.kind === ts.SyntaxKind.SuperKeyword
  ) {
    if (
      (name.text === "undo" || name.text === "redo") &&
      isIn(declaration, `${YJS}utils${sep}UndoManager.d.ts`)
    ) {
      return {
        form: `super.${name.text}`,
        target: callee.expression,
        origin: undefined,
        transaction: false,
      };
    }
    return undefined;
  }
  if (declaration === undefined) return undefined;
  if (isIn(declaration, Y_PROSEMIRROR)) {
    return Y_PROSEMIRROR_WRITERS[name.text] === true
      ? { form: name.text, target: first, origin: undefined, transaction: false }
      : undefined;
  }
  if (!isIn(declaration, YJS)) return undefined;
  if (ts.isFunctionDeclaration(declaration)) {
    if (name.text === "applyUpdate" || name.text === "applyUpdateV2") {
      return { form: `Y.${name.text}`, target: first, origin: third, transaction: false };
    }
    if (name.text === "transact") {
      return { form: "Y.transact", target: first, origin: third, transaction: true };
    }
    return undefined;
  }
  if (!ts.isPropertyAccessExpression(callee)) return undefined;
  const file = declaration.getSourceFile().fileName;
  if (name.text === "transact" && file.includes(`${YJS}utils${sep}Doc.d.ts`)) {
    return { form: ".transact", target: callee.expression, origin: second, transaction: true };
  }
  if (
    TYPE_WRITES[name.text] === true &&
    (file.includes(`${YJS}types${sep}`) || file.includes(`${YJS}structs${sep}`))
  ) {
    return {
      form: `.${name.text}`,
      target: callee.expression,
      origin: undefined,
      transaction: false,
    };
  }
  return undefined;
}

/** Each non-test TypeScript or JavaScript file under `directory`, by its absolute path. */
function sourcesOf(directory: string): string[] {
  return [...new Bun.Glob("**/*.{ts,tsx,mts,cts,js,mjs,cjs}").scanSync({ cwd: directory })]
    .filter(
      (path) =>
        !path.endsWith(".d.ts") &&
        !/\.test\.[cm]?[jt]sx?$/.test(path) &&
        !path.split("/").includes("tests")
    )
    .sort()
    .map((path) => join(directory, path));
}

function compilerOptions(): ts.CompilerOptions {
  const read = ts.readConfigFile(join(packageDir, "tsconfig.json"), ts.sys.readFile);
  if (read.error !== undefined) {
    throw new Error(ts.flattenDiagnosticMessageText(read.error.messageText, "\n"));
  }
  const { options } = ts.parseJsonConfigFileContent(read.config, ts.sys, packageDir);
  return { ...options, allowJs: true, noEmit: true };
}

async function main(args: readonly string[]): Promise<number> {
  const directory = resolve(packageDir, args[0] ?? "src");
  const registryPath = resolve(packageDir, args[1] ?? join(directory, "live-writes.ts"));
  // A registry other than `src/`'s is named on the command line, so only its path is known here.
  const entries: readonly LiveWrite[] =
    registryPath === join(packageDir, "src", "live-writes.ts")
      ? LIVE_WRITES
      : (await import(registryPath)).LIVE_WRITES;
  const shownRegistry = relative(process.cwd(), registryPath);
  const files = sourcesOf(directory);
  if (files.length === 0) {
    console.log(
      `live-writes: read no file under ${relative(process.cwd(), directory)}, so it calls nothing registered`
    );
    return 1;
  }
  const program = ts.createProgram(files, compilerOptions());
  const checker = program.getTypeChecker();
  const found = new Map<string, Found[]>();
  for (const file of files) {
    const source = program.getSourceFile(file);
    if (source === undefined) throw new Error(`the compiler read no ${file}`);
    const visit = (node: ts.Node): void => {
      const write = writeOf(checker, node);
      if (write !== undefined) {
        const { line, character } = source.getLineAndCharacterOfPosition(node.getStart(source));
        const [target = "", origin = ""] = [write.target, write.origin].map((spelt) =>
          spelt === undefined ? "" : spelt.getText(source).replace(/\s+/g, " ")
        );
        const site: Found = {
          file: relative(directory, file).split(sep).join("/"),
          declaration: declarationOf(node),
          form: write.form,
          target,
          origin,
          at: `${relative(process.cwd(), file)}:${line + 1}:${character + 1}`,
        };
        const key = keyText(site);
        found.set(key, [...(found.get(key) ?? []), site]);
        if (write.transaction) return;
      }
      ts.forEachChild(node, visit);
    };
    visit(source);
  }

  let refused = 0;
  const registered = new Map<string, LiveWrite>();
  for (const entry of entries) {
    const key = keyText(entry);
    if (registered.has(key)) {
      console.log(`live-writes: ${shownRegistry}: two entries register ${key}`);
      refused += 1;
      continue;
    }
    registered.set(key, entry);
    const sites = found.get(key) ?? [];
    if (sites.length === 0) {
      console.log(
        `live-writes: ${shownRegistry}: the entry for ${key} names no site: drop it, or name the declaration that writes now`
      );
      refused += 1;
    } else if (sites.length !== entry.sites) {
      console.log(
        `live-writes: ${shownRegistry}: the entry for ${key} registers ${entry.sites} sites, and ${sites.length} ${sites.length === 1 ? "was" : "were"} found: ${sites.map((site) => site.at).join(", ")}`
      );
      refused += 1;
    }
  }
  let count = 0;
  for (const [key, sites] of found) {
    count += sites.length;
    if (registered.has(key)) continue;
    for (const site of sites) {
      console.log(
        `${site.at} live-writes: ${site.declaration} writes ${site.form} on ${site.target}${site.origin === "" ? "" : ` with origin ${site.origin}`}, and no entry of ${shownRegistry} registers it: register it with the hook that judges it, the reason no hook needs to and the row that holds it, the copy it writes, or why the manager writes nothing`
      );
      refused += 1;
    }
  }
  console.log(
    `live-writes: read ${files.length} files under ${relative(process.cwd(), directory) || "."}, ${count} write sites, ${refused} refused`
  );
  return refused === 0 ? 0 : 1;
}

if (import.meta.main) process.exit(await main(process.argv.slice(2)));
