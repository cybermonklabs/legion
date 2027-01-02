// Chooses edits of a project's modules by a fixed seed: edits of every kind of definition, half of them in definitions that no test file
// names itself. It reads the modules with the TypeScript parser and not with the one of the plug-in, so a mistake there is not also one here.
//
//   bun plant.ts <root> <modules.json> <seed> <edits of each kind> <out.json>
//
// `modules.json` says of each module which test files load it, and which of its functions ran in any of them, by the place of their bodies:
// `{ "<module>": { "tests": ["<test file>"], "ran": [<begin of a body>] } }`.
import { readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import ts from "typescript";

export type Edit = {
  id: number;
  kind: string;
  through: "a test file" | "other code";
  path: string;
  begin: number;
  end: number;
  text: string;
  was: string;
  of: string;
};
type Site = Omit<Edit, "id" | "through" | "was" | "path">;
type Loaded = Record<string, { tests: string[]; ran: number[] }>;

const KINDS = [
  "function",
  "constant",
  "class",
  "member of a class",
  "value whose type is used",
  "enum",
  "re-export",
  "default export",
  "side effect at the top",
  "name that hides another",
  "computed member",
  "handed on through an object",
];

/** Numbers that follow from the seed alone (mulberry32). */
function numbersFrom(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let mixed = Math.imul(state ^ (state >>> 15), state | 1);
    mixed ^= mixed + Math.imul(mixed ^ (mixed >>> 7), mixed | 61);
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 4294967296;
  };
}

/** Another value for a literal; null where the node is none, or says something of a type or a module. */
function otherLiteral(node: ts.Node): string | null {
  const up = node.parent;
  if (
    ts.isImportDeclaration(up) ||
    ts.isExportDeclaration(up) ||
    ts.isLiteralTypeNode(up) ||
    ts.isPropertySignature(up)
  )
    return null;
  if (ts.isStringLiteral(node)) return JSON.stringify(`${node.text}-planted`);
  if (ts.isNumericLiteral(node)) return `(${node.text} + 1)`;
  if (node.kind === ts.SyntaxKind.TrueKeyword) return "false";
  return node.kind === ts.SyntaxKind.FalseKeyword ? "true" : null;
}

/** The literals below a node that run with it: not those in a function in it, nor in a type. */
function literalsIn(node: ts.Node, intoFunctions: boolean): ts.Node[] {
  const found: ts.Node[] = [];
  const walk = (one: ts.Node) => {
    if (ts.isTypeNode(one) && !ts.isExpressionWithTypeArguments(one)) return;
    if (one !== node && !intoFunctions && ts.isFunctionLike(one)) return;
    // The name of a property is no value.
    if (ts.isPropertyAssignment(one) && !ts.isComputedPropertyName(one.name))
      return walk(one.initializer);
    if (otherLiteral(one) !== null) found.push(one);
    ts.forEachChild(one, walk);
  };
  walk(node);
  return found;
}

const has = (node: ts.Node, kind: ts.SyntaxKind) =>
  ts.canHaveModifiers(node) && (ts.getModifiers(node)?.some((one) => one.kind === kind) ?? false);

/** Every edit that this program knows for a module, and the name of the definition that it changes. */
export function sitesIn(path: string, source: string, ran: Set<number>): Site[] {
  const file = ts.createSourceFile(
    path,
    source,
    ts.ScriptTarget.Latest,
    true,
    path.endsWith("x") ? ts.ScriptKind.TSX : ts.ScriptKind.TS
  );
  const sites: Site[] = [];
  const put = (kind: string, of: string, begin: number, end: number, text: string) =>
    sites.push({ kind, of, begin, end, text });
  const putLiterals = (kind: string, of: string, node: ts.Node, intoFunctions = false) => {
    for (const one of literalsIn(node, intoFunctions))
      put(kind, of, one.getStart(file), one.getEnd(), otherLiteral(one)!);
  };
  /** Three ways to spoil a function, if it ran somewhere. One that never ran is spoiled too, more rarely: then every result has to stay. */
  const putBody = (kind: string, of: string, body: ts.ConciseBody | undefined) => {
    if (!body) return;
    if (!ran.has(body.getStart(file)) && of.length % 4 !== 0) return;
    if (ts.isBlock(body)) {
      put(
        kind,
        of,
        body.getStart(file) + 1,
        body.getStart(file) + 1,
        ` if (Math.PI > 3) throw new Error("planted"); `
      );
      put(
        kind,
        of,
        body.getStart(file) + 1,
        body.getStart(file) + 1,
        " if (Math.PI > 3) return undefined as never; "
      );
    } else
      put(
        kind,
        of,
        body.getStart(file),
        body.getEnd(),
        `((${body.getText(file)}), undefined as never)`
      );
    putLiterals(kind, of, body, true);
  };
  const typesUsed = new Set<string>();
  const top = new Set<string>();
  const objects = new Map<string, ts.ObjectLiteralExpression>();
  const scan = (node: ts.Node) => {
    if (ts.isTypeQueryNode(node) && ts.isIdentifier(node.exprName))
      typesUsed.add(node.exprName.text);
    if (
      ts.isBinaryExpression(node) &&
      node.operatorToken.kind === ts.SyntaxKind.InstanceOfKeyword &&
      ts.isIdentifier(node.right)
    )
      typesUsed.add(node.right.text);
    ts.forEachChild(node, scan);
  };
  scan(file);
  for (const statement of file.statements) {
    if (
      ts.isImportDeclaration(statement) &&
      statement.importClause &&
      !statement.importClause.isTypeOnly
    ) {
      const { name, namedBindings } = statement.importClause;
      if (name) top.add(name.text);
      if (namedBindings && ts.isNamedImports(namedBindings))
        for (const one of namedBindings.elements) if (!one.isTypeOnly) top.add(one.name.text);
    }
    if (ts.isVariableStatement(statement))
      for (const one of statement.declarationList.declarations)
        if (ts.isIdentifier(one.name)) top.add(one.name.text);
    if (ts.isFunctionDeclaration(statement) && statement.name) top.add(statement.name.text);
  }
  for (const statement of file.statements) {
    if (has(statement, ts.SyntaxKind.DeclareKeyword)) continue;
    const isDefault = has(statement, ts.SyntaxKind.DefaultKeyword);
    if (ts.isFunctionDeclaration(statement))
      putBody(
        isDefault ? "default export" : "function",
        statement.name?.text ?? "default",
        statement.body
      );
    else if (ts.isVariableStatement(statement)) {
      for (const { name, initializer } of statement.declarationList.declarations) {
        if (!initializer || !ts.isIdentifier(name)) continue;
        const of = name.text;
        let value: ts.Expression = initializer;
        while (
          ts.isAsExpression(value) ||
          ts.isSatisfiesExpression(value) ||
          ts.isParenthesizedExpression(value)
        )
          value = value.expression;
        if (ts.isArrowFunction(value) || ts.isFunctionExpression(value))
          putBody("function", of, value.body);
        else
          putLiterals(typesUsed.has(of) ? "value whose type is used" : "constant", of, initializer);
        if (!ts.isObjectLiteralExpression(value)) continue;
        objects.set(of, value);
        for (const property of value.properties) {
          // What an object hands on: a name of this module stands in it, and whoever has the object gets at the value.
          const given = ts.isShorthandPropertyAssignment(property)
            ? property.name
            : ts.isPropertyAssignment(property) && ts.isIdentifier(property.initializer)
              ? property.initializer
              : null;
          if (given && top.has(given.text) && property.name) {
            put(
              "handed on through an object",
              of,
              property.getStart(file),
              property.getEnd(),
              `${property.name.getText(file)}: (undefined as never)`
            );
          }
          if (ts.isMethodDeclaration(property))
            putBody("handed on through an object", of, property.body);
          if (
            ts.isPropertyAssignment(property) &&
            (ts.isArrowFunction(property.initializer) ||
              ts.isFunctionExpression(property.initializer))
          )
            putBody("handed on through an object", of, property.initializer.body);
          if (property.name && ts.isComputedPropertyName(property.name))
            putLiterals("computed member", of, property);
        }
      }
    } else if (ts.isClassDeclaration(statement)) {
      const of = statement.name?.text ?? "default";
      for (const member of statement.members) {
        if (ts.isPropertyDeclaration(member) && member.initializer) {
          putLiterals("member of a class", of, member.initializer, true);
          if (ts.isArrowFunction(member.initializer))
            putBody("member of a class", of, member.initializer.body);
        } else if (ts.isConstructorDeclaration(member))
          putLiterals("class", of, member.body ?? member, true);
        else if (ts.isMethodDeclaration(member) || ts.isGetAccessorDeclaration(member))
          putBody("member of a class", of, member.body);
      }
      const brace = statement.members.pos;
      put(
        "class",
        of,
        brace,
        brace,
        ` static { if (Math.PI > 3) Reflect.set(globalThis, "__planted", ${JSON.stringify(of)}); } `
      );
      if (!statement.heritageClauses)
        put("class", of, brace, brace, ' toString(): string { return "planted"; } ');
    } else if (ts.isEnumDeclaration(statement)) {
      for (const member of statement.members) {
        const begin = member.name.getEnd();
        const value =
          member.initializer && ts.isStringLiteral(member.initializer)
            ? JSON.stringify(`${member.initializer.text}-planted`)
            : "77";
        put("enum", statement.name.text, begin, member.getEnd(), ` = ${value}`);
      }
    } else if (
      ts.isExportDeclaration(statement) &&
      !statement.isTypeOnly &&
      statement.moduleSpecifier
    ) {
      if (!statement.exportClause)
        put("re-export", "*", statement.getStart(file), statement.getEnd(), "");
      else if (ts.isNamedExports(statement.exportClause)) {
        const values = statement.exportClause.elements.filter((one) => !one.isTypeOnly);
        values.forEach((one, i) => {
          const other = values[(i + 1) % values.length]!;
          const now = `${(other.propertyName ?? other.name).text} as ${one.name.text}`;
          if (other !== one) put("re-export", one.name.text, one.getStart(file), one.getEnd(), now);
        });
      }
    } else if (ts.isExportAssignment(statement)) {
      putLiterals("default export", "default", statement.expression);
      put(
        "default export",
        "default",
        statement.expression.getStart(file),
        statement.expression.getEnd(),
        "undefined as never"
      );
    } else if (
      ts.isExpressionStatement(statement) ||
      ts.isIfStatement(statement) ||
      ts.isForOfStatement(statement)
    ) {
      put(
        "side effect at the top",
        "a statement",
        statement.getStart(file),
        statement.getEnd(),
        ";"
      );
      putLiterals("side effect at the top", "a statement", statement);
    }
  }
  const after = file.statements.at(-1);
  if (after)
    put(
      "side effect at the top",
      "a statement",
      after.getEnd(),
      after.getEnd(),
      `\nif (Math.PI > 3) Reflect.set(Array.prototype, "planted", [].length);\n`
    );
  const walk = (node: ts.Node) => {
    // In a function, a name of the module gets another value: the inner one hides the outer one.
    if (ts.isFunctionDeclaration(node) && node.body && ran.has(node.body.getStart(file))) {
      const mentioned = new Set<string>();
      const look = (one: ts.Node) => {
        if (
          ts.isIdentifier(one) &&
          top.has(one.text) &&
          !(ts.isPropertyAccessExpression(one.parent) && one.parent.name === one)
        )
          mentioned.add(one.text);
        ts.forEachChild(one, look);
      };
      look(node.body);
      for (const name of mentioned)
        put(
          "name that hides another",
          node.name?.text ?? "default",
          node.body.getStart(file) + 1,
          node.body.getStart(file) + 1,
          ` const ${name} = undefined as never; `
        );
    }
    // `table[key]`: what the object holds is reached by a name that only the run knows.
    if (
      ts.isElementAccessExpression(node) &&
      ts.isIdentifier(node.expression) &&
      !ts.isLiteralExpression(node.argumentExpression)
    ) {
      const object = objects.get(node.expression.text);
      if (object) putLiterals("computed member", node.expression.text, object);
    }
    ts.forEachChild(node, walk);
  };
  walk(file);
  return sites;
}

function isParsed(path: string, source: string): boolean {
  const out = ts.transpileModule(source, {
    fileName: path,
    reportDiagnostics: true,
    compilerOptions: { jsx: ts.JsxEmit.Preserve, target: ts.ScriptTarget.ESNext },
  });
  return (out.diagnostics ?? []).length === 0;
}

function main(root: string, listFile: string, seed: number, each: number, out: string) {
  const loaded: Loaded = JSON.parse(readFileSync(listFile, "utf8"));
  const paths = Object.keys(loaded).sort();
  const tests = new Set(Object.values(loaded).flatMap((one) => one.tests));
  // What a test file names itself: a module and a name of it. A module taken whole gives `*`.
  const named = new Set<string>();
  for (const test of tests) {
    const text = readFileSync(join(root, test), "utf8");
    const file = ts.createSourceFile(
      test,
      text,
      ts.ScriptTarget.Latest,
      true,
      test.endsWith("x") ? ts.ScriptKind.TSX : ts.ScriptKind.TS
    );
    for (const statement of file.statements) {
      if (!ts.isImportDeclaration(statement) || !ts.isStringLiteral(statement.moduleSpecifier))
        continue;
      let to = "";
      try {
        to = Bun.resolveSync(statement.moduleSpecifier.text, join(root, dirname(test))).slice(
          root.length + 1
        );
      } catch {
        continue;
      }
      const clause = statement.importClause;
      if (clause?.name) named.add(`${to}\0default`);
      const bindings = clause?.namedBindings;
      if (bindings && ts.isNamedImports(bindings))
        for (const one of bindings.elements)
          named.add(`${to}\0${(one.propertyName ?? one.name).text}`);
      else if (bindings) named.add(`${to}\0*`);
    }
  }
  const next = numbersFrom(seed);
  const pools = new Map<string, Edit[]>();
  for (const path of paths) {
    if (tests.has(path)) continue;
    const source = readFileSync(join(root, path), "utf8");
    for (const site of sitesIn(path, source, new Set(loaded[path]!.ran))) {
      const through =
        named.has(`${path}\0${site.of}`) || named.has(`${path}\0*`) ? "a test file" : "other code";
      const key = `${site.kind}\0${through}`;
      const pool = pools.get(key) ?? [];
      pools.set(key, pool);
      pool.push({ id: 0, path, through, was: source.slice(site.begin, site.end), ...site });
    }
  }
  const edits: Edit[] = [];
  const took = (pool: Edit[], most: number) => {
    let n = 0;
    while (n < most && pool.length) {
      const [one] = pool.splice(Math.floor(next() * pool.length), 1);
      const source = readFileSync(join(root, one!.path), "utf8");
      if (!isParsed(one!.path, source.slice(0, one!.begin) + one!.text + source.slice(one!.end)))
        continue;
      edits.push({ ...one!, id: edits.length });
      n++;
    }
    return n;
  };
  const table: string[] = [];
  for (const kind of KINDS) {
    const direct = pools.get(`${kind}\0a test file`) ?? [];
    const indirect = pools.get(`${kind}\0other code`) ?? [];
    const sizes = `${direct.length} and ${indirect.length} places`;
    const half = Math.ceil(each / 2);
    const byOthers = took(indirect, half);
    const byTests = took(direct, each - byOthers);
    const more = took(indirect, each - byOthers - byTests);
    table.push(
      `${kind}: ${byTests} that a test file names, ${byOthers + more} that only other code names (${sizes})`
    );
  }
  writeFileSync(out, `${JSON.stringify(edits, null, 1)}\n`);
  console.log(`${edits.length} edits, seed ${seed}\n${table.join("\n")}`);
}

if (import.meta.main) {
  const [root, list, seed, each, out] = process.argv.slice(2);
  if (!root || !list || !out)
    throw new Error(
      "usage: bun plant.ts <root> <modules.json> <seed> <edits of each kind> <out.json>"
    );
  main(root, list, Number(seed), Number(each), out);
}
