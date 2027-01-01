// What the text of one module says by itself: its functions, its top statements, what each of them mentions, and what loading it does.
//
// The digest of a part is made from its syntax tree without places, comments, layout and types, so an edit of those changes no digest.
// Whatever this file does not know stays in the digest and counts as something that acts: then a test runs too often, never too rarely.
import { SourceTextModule } from "node:vm";
import { parseSync } from "oxc-parser";
import { ASKS_GLOBAL, MARKS_GLOBAL, PLACES_GLOBAL } from "./told";

/** Raise the number with each change of what this file says of the same text. Bun says which modules an import loads, so its version counts. */
export const FACTS_VERSION = `9 ${Bun.version_with_sha}`;

/** A function's own body, without the bodies of the functions in it. */
export type FunctionFacts = { name: string; digest: string; mentions: string[] };
/** A top statement, or one variable of it, without the bodies of the functions in it. */
export type StatementFacts = {
  declares: string[];
  digest: string;
  mentions: string[];
  /** Loading the module can do something by it: call, throw, change another value. */
  acts: boolean;
  /** Imported names whose value it takes when the module is loaded: it throws where an import circle has not set them yet. */
  takes: string[];
};
export type Target = { from: string; name: string };
export type ModuleFacts = {
  functions: FunctionFacts[];
  statements: StatementFacts[];
  imports: Record<string, Target>;
  exports: Record<string, { local: string } | Target>;
  /** `export * from` these. */
  stars: string[];
  /** Names that code gives another value after their declaration, in whatever scope: who takes the value of one rests on when. */
  changes: string[];
  /** Each module that loading this one loads, in this order: not an import whose names nothing uses, which Bun leaves out in TypeScript. */
  loads: string[];
  /** A digest of every byte. */
  text: string;
  /** Code in it reads a `stack`, which the marks tell of when it runs. */
  readsStack: boolean;
  /** Modules that it takes `with { type: … }`, as a text or a macro: Bun must read these itself. */
  asText: string[];
  /** It has no import and no export: Bun takes it for CommonJS where it uses `module` or `exports`, and not when a plug-in gives the text. */
  isCommon: boolean;
  /** Its comments with `@bun`: Bun then takes the text as it stands, or as CommonJS. */
  takenAs: string[];
  /** Where a mark goes into the text, in order of place: what Bun gets says which functions ran. */
  marks: [at: number, text: string][];
  /** The parser, Bun or its engine refuses the text. */
  broken?: string;
};

type Tree = { type: string; start: number; end: number; [part: string]: unknown };
type Draft = { text: string[]; mentions: Set<string> };

const TYPES_ONLY = new Set([
  "TSTypeAnnotation", "TSTypeParameterDeclaration", "TSTypeParameterInstantiation", "TSInterfaceDeclaration", "TSTypeAliasDeclaration",
  "TSDeclareFunction", "TSClassImplements", "TSIndexSignature", "TSAbstractMethodDefinition", "TSAbstractPropertyDefinition",
  "TSAbstractAccessorProperty", "TSEmptyBodyFunctionExpression", "TSNamespaceExportDeclaration", "EmptyStatement",
]);
/** They give the value of the expression in them. */
const WRAPPERS = new Set(["ParenthesizedExpression", "TSAsExpression", "TSSatisfiesExpression", "TSNonNullExpression", "TSTypeAssertion", "TSInstantiationExpression"]);
const FUNCTIONS = new Set(["FunctionDeclaration", "FunctionExpression", "ArrowFunctionExpression"]);
/** Who names this can take a place in the text of any module. */
export const PLACES = "places()";
/** Ways to another module that no import shows: whoever names one of these can take anything. */
const LOADERS = new Set(["createRequire", "require"]);
/** What `import.meta` tells of another module. */
const ASKERS = new Set(["resolve", "resolveSync"]);
/** Ways to show an error with its stack, or to read one, that no mark tells of. */
const SHOW_STACKS = new Set(["inspect", "formatWithOptions", "prepareStackTrace"]);
/** What a tree says of types or places only. `optional` and `definite` say something of types on a name or a member of a class. */
const LEFT_OUT = new Set(["type", "start", "end", "range", "typeAnnotation", "typeParameters", "typeArguments", "superTypeArguments", "returnType", "accessibility", "override", "readonly", "definite", "implements"]);
/** Global names that every process has: taking their value does nothing. */
const GLOBALS = new Set(["undefined", "NaN", "Infinity"]);
/** `new` of these with nothing, or with a list written out that fits, does nothing else. `isAsGiven` in `hear.ts` tells where code changed them. */
const COLLECTIONS = new Set(["Map", "Set", "WeakMap", "WeakSet"]);

function isTree(value: unknown): value is Tree {
  return typeof value === "object" && value !== null && "type" in value && typeof value.type === "string";
}
function trees(value: unknown): Tree[] {
  return Array.isArray(value) ? value.filter(isTree) : [];
}
function unwrap(value: unknown): Tree | null {
  let tree = isTree(value) ? value : null;
  while (tree && WRAPPERS.has(tree.type)) tree = isTree(tree.expression) ? tree.expression : null;
  return tree;
}
function nameOf(value: unknown): string | null {
  if (!isTree(value)) return null;
  if (typeof value.name === "string") return value.type === "PrivateIdentifier" ? `#${value.name}` : value.name;
  return value.type === "Literal" && typeof value.value === "string" ? value.value : null;
}
/** `a.b` and `a["b"]` give `b`. */
function memberOf(value: unknown): string | null {
  const tree = unwrap(value);
  return tree?.type === "MemberExpression" ? nameOf(tree.property) : null;
}
function isImportMeta(tree: Tree | null): boolean {
  return tree?.type === "MetaProperty" && nameOf(tree.meta) === "import";
}
/** Whether this does nothing and cannot throw: `+1n` does. */
function isInertOperator(operator: string, of: Tree | null): boolean {
  if (of?.type !== "Literal") return false;
  return operator === "-" || operator === "+" ? ["number", "string", "boolean"].includes(typeof of.value) : ["!", "void", "typeof"].includes(operator);
}
/** Whether a collection takes this list and does not throw: a `Map` wants pairs, and the weak ones want objects, so they get none here. */
function fits(collection: string, list: Tree | null): boolean {
  if (list?.type !== "ArrayExpression" || !Array.isArray(list.elements)) return false;
  return collection === "Set" || (collection === "Map" ? list.elements.every((one) => unwrap(one)?.type === "ArrayExpression") : list.elements.length === 0);
}
function digest(text: string[]): string {
  return new Bun.CryptoHasher("sha256").update(text.join("\u0001")).digest("base64url").slice(0, 22);
}

/** Every name that a pattern binds, or gives another value. */
function bound(value: unknown): string[] {
  const pattern = unwrap(value);
  if (!pattern) return [];
  if (pattern.type === "Identifier") return [String(pattern.name)];
  if (pattern.type === "ObjectPattern") return trees(pattern.properties).flatMap((one) => bound(one.type === "RestElement" ? one.argument : one.value));
  if (pattern.type === "ArrayPattern") return trees(pattern.elements).flatMap(bound);
  if (pattern.type === "AssignmentPattern") return bound(pattern.left);
  return pattern.type === "RestElement" ? bound(pattern.argument) : [];
}

/** Where something begins that has a comment before it by which Bun leaves out a call, with nothing but other comments and brackets between. */
function pureIn(source: string, comments: { start: number; end: number; value: string }[]): Set<number> {
  const found = new Set<number>();
  const ends = new Map(comments.map(({ start, end }) => [start, end]));
  for (const { end, value } of comments) {
    if (!value.includes("__PURE__")) continue;
    let at = end;
    while (at < source.length) {
      const after = ends.get(at);
      if (after !== undefined) at = after;
      else if (/[\s(]/.test(source[at]!)) at++;
      else break;
    }
    found.add(at);
  }
  return found;
}

export function readModule(path: string, source: string): ModuleFacts {
  // With no names of their own, so that a module can give one that is called `__proto__`.
  const facts: ModuleFacts = { functions: [], statements: [], imports: Object.create(null), exports: Object.create(null), stars: [], changes: [], loads: [], text: digest([source]), readsStack: false, asText: [], isCommon: false, takenAs: [], marks: [] };
  const parsed = parseSync(path, source, { astType: "ts", lang: path.endsWith("x") ? "tsx" : path.endsWith("js") || path.endsWith("mjs") ? "jsx" : "ts" });
  const loads = loadsOf(path, source);
  if (parsed.errors.length || loads === null) return { ...facts, broken: facts.text };
  facts.loads = loads;
  facts.isCommon = !parsed.module.hasModuleSyntax;
  facts.takenAs = parsed.comments.map(({ value }) => value).filter((value) => value.includes("@bun"));
  const namespaces = new Set<string>();
  const ready = new Set<string>();
  const functions = facts.functions;
  const twice = new Map<string, number>();
  const changes = new Set<string>();
  const hoisted = new Set<string>();
  const heard = new Set<Tree>();
  const pure = pureIn(source, parsed.comments);
  /** `inspect` in `inspect.custom`: the name of a method, and it shows nothing. */
  const symbols = new Set<Tree>();

  const visitFunction = (tree: Tree, into: Draft, named: string, parent: string) => {
    const base = `${parent}/${nameOf(tree.id) ?? named}`;
    const nth = twice.get(base) ?? 0;
    twice.set(base, nth + 1);
    const name = `${base}~${nth}`;
    const id = functions.push({ name, digest: "", mentions: [] }) - 1;
    for (const [part, value] of Object.entries(tree)) if (part !== "body" && !LEFT_OUT.has(part)) visitPart(part, value, into, parent);
    into.text.push("{…}");
    const body = tree.body;
    if (!isTree(body)) return;
    const mark = `${MARKS_GLOBAL}[#][${id}]=1`;
    // An arrow function with an expression as its body: `(mark, expression)`.
    if (body.type === "BlockStatement" || body.type === "FunctionBody") facts.marks.push([body.start + 1, `${mark};`]);
    else facts.marks.push([body.start, `(${mark},`]);
    const own: Draft = { text: [], mentions: new Set() };
    visit(body, own, "", name);
    if (body.type !== "BlockStatement" && body.type !== "FunctionBody") facts.marks.push([body.end, ")"]);
    functions[id] = { name, digest: digest([name, ...own.text]), mentions: [...own.mentions] };
  };
  /** Lets the run tell this name, by which a module asks for another one. */
  const tellName = (name: Tree, visitIt: () => void) => {
    facts.marks.push([name.start, `${ASKS_GLOBAL}([#],`]);
    visitIt();
    facts.marks.push([name.end, ")"]);
  };
  const visitPart = (part: string, value: unknown, into: Draft, parent: string, named = "") => {
    if (value === null || value === undefined || value === false || (Array.isArray(value) && value.length === 0)) return;
    into.text.push(part);
    visit(value, into, named, parent);
  };
  const visit = (value: unknown, into: Draft, named: string, parent: string): void => {
    if (Array.isArray(value)) {
      into.text.push("[");
      for (const one of value) visit(one, into, named, parent);
      return void into.text.push("]");
    }
    if (!isTree(value)) return void into.text.push(typeof value === "bigint" ? `${value}n` : (JSON.stringify(value) ?? "undefined"));
    const tree = value;
    if (TYPES_ONLY.has(tree.type) || tree.declare === true) return;
    if (WRAPPERS.has(tree.type)) return visit(tree.expression, into, named, parent);
    if (FUNCTIONS.has(tree.type)) {
      into.text.push(tree.type);
      return visitFunction(tree, into, named, parent);
    }
    into.text.push(tree.type);
    // Bun leaves out a call with this comment where nobody uses what it gives.
    if (pure.has(tree.start)) into.text.push("pure");
    if (tree.type === "ObjectPattern" && trees(tree.properties).some((one) => one.type === "Property" && nameOf(one.key) === "stack")) into.mentions.add(PLACES);
    switch (tree.type) {
      case "Identifier":
      case "JSXIdentifier":
        into.mentions.add(String(tree.name));
        if (tree.name === "createRequire") into.mentions.add("import()");
        if (tree.type === "Identifier") visitPart("decorators", tree.decorators, into, parent);
        if ((SHOW_STACKS.has(String(tree.name)) && !symbols.has(tree)) || showsText(String(tree.name), "")) into.mentions.add(PLACES);
        return void into.text.push(String(tree.name));
      case "Literal": {
        // `raw` tells 1 from 1n and keeps a regular expression; a string counts by its value, whatever its quotes.
        const { value: literal, raw } = tree;
        return void into.text.push(typeof literal === "string" ? JSON.stringify(literal) : String(raw));
      }
      case "MetaProperty":
        // `new.target`, or `import.meta` as a whole, by which code can ask for any module unheard.
        if (nameOf(tree.meta) === "import") into.mentions.add("import()");
        break;
      case "MemberExpression":
      case "JSXMemberExpression": {
        const of = unwrap(tree.object);
        const member = nameOf(tree.computed === true && unwrap(tree.property)?.type !== "Literal" ? null : tree.property);
        if (member && isImportMeta(of)) {
          if (ASKERS.has(member) && !heard.has(tree)) into.mentions.add("import()");
          if (LOADERS.has(member)) into.mentions.add("import()");
          return void into.text.push("import.meta", member);
        }
        if (member === "custom" && of) symbols.add(of);
        if (member && ((SHOW_STACKS.has(member) && !symbols.has(tree)) || showsText(String(of?.name), member))) into.mentions.add(PLACES);
        if (member && of && (of.type === "Identifier" || of.type === "JSXIdentifier") && namespaces.has(String(of.name))) {
          into.mentions.add(`${String(of.name)}.${member}`);
          return void into.text.push(String(of.name), member, String(tree.optional === true));
        }
        if (member === "stack" && tree.type === "MemberExpression" && isTree(tree.object) && of?.type !== "Super") {
          // What the text of a stack says depends on where each line is, so the run says whether code took one.
          facts.readsStack = true;
          facts.marks.push([tree.object.start, `${PLACES_GLOBAL}(`]);
          visit(tree.object, into, "", parent);
          facts.marks.push([tree.object.end, ")"]);
        } else visit(tree.object, into, "", parent);
        into.text.push(String(tree.optional === true));
        if (member && LOADERS.has(member)) into.mentions.add("import()");
        if (member) return void into.text.push(".", member);
        return visit(tree.property, into, "", parent);
      }
      case "Property":
      case "MethodDefinition":
      case "PropertyDefinition":
      case "AccessorProperty": {
        for (const [part, one] of Object.entries(tree)) {
          if (LEFT_OUT.has(part) || part === "optional" || part === "key" || part === "value") continue;
          visitPart(part, one, into, parent);
        }
        const key = tree.computed === true ? null : nameOf(tree.key);
        if (key === null) visit(tree.key, into, "", parent);
        else into.text.push(JSON.stringify(key));
        return visitPart("value", tree.value, into, parent, key ?? "");
      }
      case "VariableDeclarator":
        visit(tree.id, into, "", parent);
        return visitPart("init", tree.init, into, parent, nameOf(tree.id) ?? "");
      case "JSXAttribute":
        into.text.push(JSON.stringify(isTree(tree.name) && tree.name.type === "JSXIdentifier" ? tree.name.name : source.slice(...placeOf(tree.name))));
        return visitPart("value", tree.value, into, parent, nameOf(tree.name) ?? "");
      case "JSXText":
        return void into.text.push(JSON.stringify(tree.value));
      case "ImportExpression": {
        const from = unwrap(tree.source);
        const specifier = from?.type === "Literal" && typeof from.value === "string" ? from.value : null;
        into.mentions.add(specifier === null ? "import()" : `import(${specifier})`);
        if (specifier !== null || !isTree(tree.source)) break;
        tellName(tree.source, () => {
          for (const [part, one] of Object.entries(tree)) if (!LEFT_OUT.has(part)) visitPart(part, one, into, parent);
        });
        return;
      }
      case "CallExpression": {
        const callee = unwrap(tree.callee);
        const callsBy = callee?.type === "Identifier" ? callee.name : null;
        const [asked, ...others] = Array.isArray(tree.arguments) ? tree.arguments : [];
        if (isTree(asked) && asked.type !== "SpreadElement" && !others.length && callee?.type === "MemberExpression" && isImportMeta(unwrap(callee.object)) && ASKERS.has(memberOf(callee) ?? "")) {
          heard.add(callee);
          visit(tree.callee, into, "", parent);
          return tellName(asked, () => visitPart("arguments", tree.arguments, into, parent));
        }
        if (callsBy === "eval" || callsBy === "Function") into.mentions.add("import()");
        if (callsBy === "require") {
          const [from] = trees(tree.arguments);
          into.mentions.add(from?.type === "Literal" && typeof from.value === "string" ? `import(${from.value})` : "import()");
        }
        break;
      }
      case "NewExpression":
        if (unwrap(tree.callee)?.name === "Function") into.mentions.add("import()");
        break;
      case "VariableDeclaration":
        // Also from within a block: it is a name of the whole module.
        if (tree.kind === "var") for (const one of trees(tree.declarations)) for (const name of bound(one.id)) hoisted.add(name);
        break;
      case "AssignmentExpression":
        // Another collection for everybody, if only for a while.
        if (COLLECTIONS.has(memberOf(tree.left) ?? "")) into.mentions.add(PLACES);
        for (const name of bound(tree.left)) changes.add(name);
        break;
      case "ForInStatement":
      case "ForOfStatement":
        for (const name of bound(tree.left)) changes.add(name);
        break;
      case "UpdateExpression":
        for (const name of bound(tree.argument)) changes.add(name);
        break;
    }
    for (const [part, one] of Object.entries(tree)) {
      if (LEFT_OUT.has(part) || (part === "optional" && !tree.type.endsWith("Expression"))) continue;
      visitPart(part, one, into, parent);
    }
  };
  /** `format` of `node:util`, as a name or as a member of a name. */
  const showsText = (name: string, member: string) => {
    const given = Object.hasOwn(facts.imports, name) ? facts.imports[name]! : null;
    return given !== null && /^(?:node:)?util$/.test(given.from) && (member === "format" || (member === "" && given.name === "format"));
  };
  const placeOf = (value: unknown): [number, number] => (isTree(value) ? [value.start, value.end] : [0, 0]);

  /** Taking the value of this does nothing and cannot throw. Imported names are put into `takes`. */
  const isInert = (value: unknown, takes: Set<string>): boolean => {
    if (value === null || value === undefined) return true;
    const tree = unwrap(value);
    if (!tree) return false;
    switch (tree.type) {
      case "Literal":
      case "ArrowFunctionExpression":
      case "FunctionExpression":
        return true;
      case "Identifier": {
        const name = String(tree.name);
        if (Object.hasOwn(facts.imports, name)) {
          takes.add(name);
          return true;
        }
        return ready.has(name) || GLOBALS.has(name);
      }
      case "TemplateLiteral":
        return trees(tree.expressions).length === 0;
      case "UnaryExpression":
        return isInertOperator(String(tree.operator), unwrap(tree.argument));
      case "ConditionalExpression":
        return isInert(tree.test, takes) && isInert(tree.consequent, takes) && isInert(tree.alternate, takes);
      case "LogicalExpression":
        return isInert(tree.left, takes) && isInert(tree.right, takes);
      case "ArrayExpression":
        return Array.isArray(tree.elements) && tree.elements.every((one) => !isTree(one) || (one.type !== "SpreadElement" && isInert(one, takes)));
      case "ObjectExpression":
        return trees(tree.properties).every((one) => one.type === "Property" && (one.computed !== true || unwrap(one.key)?.type === "Literal") && isInert(one.value, takes));
      case "NewExpression": {
        const list: unknown[] = Array.isArray(tree.arguments) ? tree.arguments : [];
        const name = String(unwrap(tree.callee)?.name);
        return COLLECTIONS.has(name) && (list.length === 0 || (list.length === 1 && fits(name, unwrap(list[0])) && isInert(list[0], takes)));
      }
      case "ClassExpression":
      case "ClassDeclaration":
        return (
          trees(tree.decorators).length === 0 &&
          // `extends` throws where the value is no class.
          (tree.superClass === null || tree.superClass === undefined) &&
          trees(isTree(tree.body) ? tree.body.body : []).every(
            (one) =>
              TYPES_ONLY.has(one.type) ||
              one.declare === true ||
              ((one.type === "MethodDefinition" || one.type === "PropertyDefinition") &&
                trees(one.decorators).length === 0 &&
                // Those of a parameter run when the class is made.
                trees(isTree(one.value) ? one.value.params : []).every((of) => trees(of.decorators).length === 0) &&
                one.computed !== true &&
                (one.type === "MethodDefinition" || one.static !== true || isInert(one.value, takes)))
          )
        );
      default:
        return false;
    }
  };
  const put = (tree: Tree, declares: string[], isStill: (takes: Set<string>) => boolean, kind = "") => {
    const draft: Draft = { text: [kind], mentions: new Set() };
    visit(tree, draft, declares.length === 1 ? declares[0]! : "", "");
    const takes = new Set<string>();
    const acts = !isStill(takes);
    facts.statements.push({ declares, digest: digest([declares.join(), ...draft.text]), mentions: [...draft.mentions], acts, takes: [...takes] });
  };
  /** One statement that declares something, and the names that it declares. */
  const declare = (tree: Tree): string[] => {
    if (tree.declare === true || TYPES_ONLY.has(tree.type)) return [];
    if (tree.type === "VariableDeclaration") {
      return trees(tree.declarations).flatMap((one) => {
        const names = bound(one.id);
        put(one, names, (takes) => !String(tree.kind).includes("using") && isTree(one.id) && one.id.type === "Identifier" && isInert(one.init, takes), String(tree.kind));
        for (const name of names) ready.add(name);
        return names;
      });
    }
    const name = nameOf(tree.id) ?? "default";
    put(tree, [name], (takes) => tree.type === "FunctionDeclaration" || (tree.type === "ClassDeclaration" && isInert(tree, takes)));
    ready.add(name);
    return [name];
  };

  const body = trees(parsed.program.body);
  // An import and a function are there before the first statement runs.
  for (const tree of body) {
    const inner = tree.type.startsWith("Export") && isTree(tree.declaration) ? tree.declaration : tree;
    if (inner.type === "FunctionDeclaration") ready.add(nameOf(inner.id) ?? "default");
    if (tree.type !== "ImportDeclaration" || tree.importKind === "type") continue;
    const from = nameOf(tree.source) ?? "";
    const specifiers = trees(tree.specifiers);
    const values = specifiers.filter((one) => one.importKind !== "type");
    for (const one of values) {
      const local = nameOf(one.local) ?? "";
      const name = one.type === "ImportNamespaceSpecifier" ? "*" : one.type === "ImportDefaultSpecifier" ? "default" : (nameOf(one.imported) ?? "");
      facts.imports[local] = { from, name };
      if (name === "*") namespaces.add(local);
    }
  }
  for (const tree of body) {
    if (TYPES_ONLY.has(tree.type) || tree.declare === true) continue;
    const from = nameOf(tree.source);
    switch (tree.type) {
      case "ImportDeclaration": {
        // `with { type: "text" }` says how Bun reads the file.
        if (trees(tree.attributes).length) {
          put(tree, [], () => false);
          if (from !== null) facts.asText.push(from);
        }
        break;
      }
      case "ExportAllDeclaration": {
        if (tree.exportKind === "type" || from === null) break;
        const name = nameOf(tree.exported);
        if (name === null) facts.stars.push(from);
        else facts.exports[name] = { from, name: "*" };
        break;
      }
      case "ExportNamedDeclaration": {
        if (tree.exportKind === "type") break;
        if (isTree(tree.declaration)) {
          for (const name of declare(tree.declaration)) facts.exports[name] = { local: name };
          break;
        }
        for (const one of trees(tree.specifiers)) {
          if (one.exportKind === "type") continue;
          const local = nameOf(one.local) ?? "";
          facts.exports[nameOf(one.exported) ?? ""] = from === null ? { local } : { from, name: local };
        }
        break;
      }
      case "ExportDefaultDeclaration": {
        const inner = isTree(tree.declaration) ? tree.declaration : null;
        if (inner && (inner.type === "FunctionDeclaration" || inner.type === "ClassDeclaration")) {
          for (const name of declare(inner)) facts.exports.default = { local: name };
          break;
        }
        put(tree, ["default"], (takes) => isInert(tree.declaration, takes));
        facts.exports.default = { local: "default" };
        break;
      }
      case "VariableDeclaration":
      case "FunctionDeclaration":
      case "ClassDeclaration":
      case "TSEnumDeclaration":
        declare(tree);
        break;
      default: {
        const name = nameOf(tree.id);
        put(tree, name === null ? [] : [name], () => false);
      }
    }
  }
  // A comment can tell Bun how to read JSX.
  const pragmas = parsed.comments.map(({ value }) => value).filter((value) => /@jsx/.test(value));
  if (pragmas.length) {
    const named = [...pragmas.join("\n").matchAll(/@jsx(Frag|ImportSource)?\s+([^\s*]+)/g)];
    const mentions = named.flatMap(([, what, name = ""]) => (what === "ImportSource" ? [`import(${name}/jsx-dev-runtime)`, `import(${name}/jsx-runtime)`] : [name.split(".")[0]!, name]));
    facts.statements.push({ declares: [], digest: digest(pragmas), mentions, acts: true, takes: [] });
  }
  // Bun takes a name that is declared twice, or declared and imported, and makes its own choice of what it is.
  const declared = facts.statements.flatMap(({ declares }) => declares);
  if (new Set(declared).size < declared.length || declared.some((name) => Object.hasOwn(facts.imports, name))) facts.broken = facts.text;
  // What is said here of a global name does not hold for a name of the module. Bun takes the one for the other too.
  if ([...declared, ...hoisted, ...Object.keys(facts.imports)].some((name) => COLLECTIONS.has(name) || GLOBALS.has(name))) facts.broken = facts.text;
  facts.marks.sort((a, b) => a[0] - b[0]);
  facts.changes = [...changes];
  return facts;
}

const LOADED_AS = ["ts", "tsx", "js", "jsx"] as const;
/** Bun refuses a key after a spread with the usual way to read JSX, and a load then takes the older way for the whole file. */
const WAYS = [{}, { tsconfig: { compilerOptions: { jsx: "react" } } }] as const;
const TRANSPILERS = new Map(LOADED_AS.map((loader) => [loader as string, WAYS.map((way) => new Bun.Transpiler({ loader, target: "bun", trimUnusedImports: loader.startsWith("ts"), ...way }))]));

/** What Bun itself and its engine say that this text loads, in this order; null where one of them refuses it. */
function loadsOf(path: string, source: string): string[] | null {
  for (const transpiler of TRANSPILERS.get(path.slice(path.lastIndexOf(".") + 1).replace(/^[cm]/, "")) ?? []) {
    try {
      return [...new SourceTextModule(transpiler.transformSync(source)).dependencySpecifiers];
    } catch {
      // The next way; after the last one the text is refused.
    }
  }
  return null;
}

/** The text of the module with its marks, each line where it was. `module` is the number under which the marks of this module are kept. */
export function withMarks(source: string, facts: ModuleFacts, module: number): string {
  let text = "";
  let last = 0;
  for (const [at, mark] of facts.marks) {
    text += source.slice(last, at) + mark.replace("[#]", `[${module}]`);
    last = at;
  }
  return text + source.slice(last);
}
