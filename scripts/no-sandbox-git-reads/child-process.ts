import { createRequire } from "node:module";
import { extname, isAbsolute } from "node:path";
import type * as TS from "typescript";

const compiler = process.argv[2];
if (!compiler || !isAbsolute(compiler)) throw new Error("Pass the absolute path to TypeScript.");
const ts: typeof TS = createRequire(import.meta.url)(compiler);

const methods = ["execFile", "execFileSync", "exec", "execSync", "spawn", "spawnSync"] as const;
type Method = (typeof methods)[number];
type Binding = Method | "child_process" | "util" | "promisify" | "bun" | "bunSpawn";
type Launch = [start: number, end: number, method: Method | "bunSpawn", args: string[]];

function nodeModule(specifier: TS.Expression | undefined): Binding | undefined {
  if (specifier === undefined || !ts.isStringLiteralLike(specifier)) return undefined;
  switch (specifier.text) {
    case "node:child_process":
    case "child_process":
      return "child_process";
    case "node:util":
    case "util":
      return "util";
    case "bun":
      return "bun";
  }
}

function members(namespaces: readonly Binding[], name: string | undefined): Binding[] {
  return namespaces.flatMap((namespace) => {
    if (namespace === "child_process") return possible(childProcessMethod(name));
    if (namespace === "util" && name === "promisify") return ["promisify"];
    if (namespace === "bun" && (name === "spawn" || name === "spawnSync")) return ["bunSpawn"];
    return [];
  });
}

function possible(binding: Binding | undefined): Binding[] {
  return binding === undefined ? [] : [binding];
}

function childProcessMethod(name: string | undefined): Method | undefined {
  return methods.find((method) => method === name);
}

function imported(clause: TS.ImportClause, name = "default"): Binding[] {
  if (clause.isTypeOnly || !ts.isImportDeclaration(clause.parent)) return [];
  const namespaces = possible(nodeModule(clause.parent.moduleSpecifier));
  return name === "default" ? namespaces : members(namespaces, name);
}

function unwrap(expression: TS.Expression): TS.Expression {
  while (
    ts.isParenthesizedExpression(expression) ||
    ts.isAsExpression(expression) ||
    ts.isTypeAssertionExpression(expression) ||
    ts.isNonNullExpression(expression) ||
    ts.isSatisfiesExpression(expression)
  ) {
    expression = expression.expression;
  }
  return expression;
}

function propertyName(name: TS.Node): string | undefined {
  if (ts.isIdentifier(name) || ts.isStringLiteralLike(name)) return name.text;
  if (ts.isComputedPropertyName(name) && ts.isStringLiteralLike(name.expression)) {
    return name.expression.text;
  }
}

function codePointOffsets(source: string): (offset: number) => number {
  if (!/[\u{10000}-\u{10ffff}]/u.test(source)) return (offset) => offset;
  const offsets = new Uint32Array(source.length + 1);
  let units = 0;
  let points = 0;
  for (const character of source) {
    units += character.length;
    offsets[units] = ++points;
  }
  return (offset) => {
    const points = offsets[offset];
    if (points === undefined)
      throw new RangeError(`TypeScript source offset out of bounds: ${offset}`);
    return points;
  };
}

function findLaunches(path: string, source: string): Launch[] {
  const extension = extname(path);
  const fileName = `/input${/^\.(?:[cm]?[jt]s|[jt]sx)$/.test(extension) ? extension : ".ts"}`;
  const options = { allowJs: true, noLib: true, noResolve: true, types: [] };
  const file = ts.createSourceFile(fileName, source, ts.ScriptTarget.Latest, true);
  const host: TS.CompilerHost = {
    getSourceFile: (name) => (name === fileName ? file : undefined),
    getDefaultLibFileName: () => "",
    writeFile: () => {},
    getCurrentDirectory: () => "/",
    getCanonicalFileName: (name) => name,
    useCaseSensitiveFileNames: () => true,
    getNewLine: () => "\n",
    fileExists: (name) => name === fileName,
    readFile: (name) => (name === fileName ? source : undefined),
  };
  const checker = ts.createProgram([fileName], options, host).getTypeChecker();
  const splitDeclarations = new Map<TS.Symbol, TS.Declaration[]>();

  function indexSplitDeclarations(node: TS.Node): void {
    if (
      (ts.isVariableDeclaration(node) || ts.isBindingElement(node)) &&
      ts.isIdentifier(node.name)
    ) {
      const symbol = checker.resolveName(node.name.text, node.name, ts.SymbolFlags.Value, false);
      if (symbol && !symbol.declarations?.includes(node)) {
        const additional = splitDeclarations.get(symbol);
        if (additional) additional.push(node);
        else splitDeclarations.set(symbol, [node]);
      }
    }
    ts.forEachChild(node, indexSplitDeclarations);
  }
  if (/^\.[cm]?js$/.test(extension)) indexSplitDeclarations(file);

  function declarationBindings(
    declaration: TS.Declaration,
    trail: ReadonlySet<TS.Symbol>
  ): Binding[] {
    if (ts.isImportClause(declaration)) return imported(declaration);
    if (ts.isNamespaceImport(declaration)) return imported(declaration.parent);
    if (ts.isImportSpecifier(declaration) && !declaration.isTypeOnly) {
      return imported(
        declaration.parent.parent,
        (declaration.propertyName ?? declaration.name).text
      );
    }
    if (ts.isVariableDeclaration(declaration)) return resolve(declaration.initializer, trail);
    if (
      ts.isBindingElement(declaration) &&
      !declaration.dotDotDotToken &&
      ts.isObjectBindingPattern(declaration.parent) &&
      ts.isVariableDeclaration(declaration.parent.parent)
    ) {
      return members(
        resolve(declaration.parent.parent.initializer, trail),
        propertyName(declaration.propertyName ?? declaration.name)
      );
    }
    return [];
  }

  function resolve(
    expression: TS.Expression | undefined,
    trail: ReadonlySet<TS.Symbol> = new Set()
  ): Binding[] {
    if (expression === undefined) return [];
    const node = unwrap(expression);
    if (ts.isIdentifier(node)) {
      const symbol = checker.getSymbolAtLocation(node);
      const declarations = symbol
        ? [...(symbol.declarations ?? []), ...(splitDeclarations.get(symbol) ?? [])]
        : [];
      if (!declarations.length) {
        if (node.text === "Bun") return ["bun"];
        if (node.text === "spawn" || node.text === "spawnSync") return ["bunSpawn"];
      }
      if (symbol === undefined || trail.has(symbol)) return [];
      const nextTrail = new Set(trail).add(symbol);
      return declarations.flatMap((declaration) => declarationBindings(declaration, nextTrail));
    }
    if (ts.isPropertyAccessExpression(node)) {
      return members(resolve(node.expression, trail), node.name.text);
    }
    if (ts.isElementAccessExpression(node) && ts.isStringLiteralLike(node.argumentExpression)) {
      return members(resolve(node.expression, trail), node.argumentExpression.text);
    }
    if (ts.isAwaitExpression(node)) {
      const awaited = unwrap(node.expression);
      if (ts.isCallExpression(awaited) && awaited.expression.kind === ts.SyntaxKind.ImportKeyword) {
        return possible(nodeModule(awaited.arguments[0]));
      }
    }
    if (ts.isCallExpression(node)) {
      const callee = unwrap(node.expression);
      if (
        ts.isIdentifier(callee) &&
        callee.text === "require" &&
        !checker.getSymbolAtLocation(callee)?.declarations?.length
      ) {
        return possible(nodeModule(node.arguments[0]));
      }
      if (resolve(callee, trail).includes("promisify")) {
        return resolve(node.arguments[0], trail).filter((binding) => childProcessMethod(binding));
      }
    }
    return [];
  }

  const launches: Launch[] = [];
  const codePointOffset = codePointOffsets(source);
  function visit(node: TS.Node): void {
    if (ts.isCallExpression(node)) {
      for (const binding of new Set(resolve(node.expression))) {
        const method = binding === "bunSpawn" ? binding : childProcessMethod(binding);
        if (method === undefined) continue;
        launches.push([
          codePointOffset(node.getStart(file)),
          codePointOffset(node.getEnd()),
          method,
          node.arguments.map((argument) => argument.getText(file)),
        ]);
      }
    }
    if (
      (ts.isTemplateLiteral(node) || ts.isStringLiteral(node)) &&
      ts.isArrayLiteralExpression(node.parent)
    ) {
      const previous = node.parent.elements[node.parent.elements.indexOf(node) - 1];
      if (
        previous &&
        ts.isStringLiteralLike(previous) &&
        (previous.text === "-e" || previous.text === "--eval")
      ) {
        const scriptStart = node.getStart(file) + 1;
        const script = source.slice(scriptStart, node.getEnd() - 1);
        if (/\bspawn(?:Sync)?\b/.test(script)) {
          const offset = codePointOffset(scriptStart);
          const substitutions = ts.isTemplateExpression(node)
            ? node.templateSpans.map(
                ({ expression }) =>
                  [
                    codePointOffset(expression.getFullStart()),
                    codePointOffset(expression.getEnd()),
                  ] as const
              )
            : [];
          for (const [start, end, method, args] of findLaunches("inline.js", script)) {
            if (substitutions.some(([from, to]) => from <= offset + start && offset + start < to)) {
              continue;
            }
            launches.push([offset + start, offset + end, method, args]);
          }
        }
      }
    }
    ts.forEachChild(node, visit);
  }
  visit(file);
  return launches;
}

const sources: [path: string, source: string][] = await Bun.stdin.json();
console.log(
  JSON.stringify(
    Object.fromEntries(sources.map(([path, source]) => [path, findLaunches(path, source)]))
  )
);
