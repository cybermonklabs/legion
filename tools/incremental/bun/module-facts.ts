// What the text of one module says by itself: its functions, its top statements, what each of them mentions, and what loading it does.
//
// A module is cut into definitions and statements that act. A definition has one of a few forms that do nothing when the module is loaded, so it
// counts only for who uses it: a function, a class that extends nothing, a constant made of literals, functions and empty collections. Every other
// top statement acts,
// and counts for each test file that loads the module. A module in which this file meets a form, a comment or a name that it does not know counts
// whole: as one statement that acts, with every byte of the text and all that the module mentions.
//
// The digest of a part is made from its syntax tree without places, comments, layout and types, so an edit of those changes no digest.
import { SourceTextModule } from "node:vm";
import { parseSync } from "oxc-parser";
import { COLLECTIONS, MARKS_GLOBAL, PLACES_GLOBAL } from "./told";

/** Raise the number with each change of what this file says of the same text. Bun says which modules an import loads, so its version counts. */
export const FACTS_VERSION = `17 ${Bun.version_with_sha}`;

/** A function's own body, without the bodies of the functions in it. */
export type FunctionFacts = { name: string; digest: string; mentions: string[] };
/** A top statement, or one variable of it, without the bodies of the functions in it. */
export type StatementFacts = {
  declares: string[];
  digest: string;
  mentions: string[];
  /** Loading the module can do something by it: call, throw, change another value. */
  acts: boolean;
  /** Names whose value it takes when the module is loaded. Only a `function` is there before any module runs: with any other name it acts too. */
  takes: string[];
};
export type Target = { from: string; name: string };
export type ModuleFacts = {
  functions: FunctionFacts[];
  statements: StatementFacts[];
  /** The names of its functions that are there before any module runs. */
  early: string[];
  imports: Record<string, Target>;
  exports: Record<string, { local: string } | Target>;
  /** `export * from` these. */
  stars: string[];
  /** Each module that loading this one loads, in this order: not an import whose names nothing uses, which Bun leaves out in TypeScript. */
  loads: string[];
  /** A digest of every byte. */
  text: string;
  /** Code in it reads a `stack`, which the marks tell of when it runs. */
  readsStack: boolean;
  /** Modules that it takes `with { type: … }`, as a text or a macro: Bun must read these itself. */
  asText: string[];
  /** Bun has to read the text itself, since it takes another one for it when a plug-in gives the text: it has no import and no export, so it can be
   *  CommonJS, or the settings above it say something that this plug-in does not know. */
  isForBun: boolean;
  /** Why it counts whole. */
  whole: string[];
  /** Where a mark goes into the text, in order of place: what Bun gets says which functions ran. */
  marks: [at: number, text: string][];
  /** The parser, Bun or its engine refuses the text. */
  broken?: string;
};

type Tree = { type: string; start: number; end: number; [part: string]: unknown };
type Draft = { text: string[]; mentions: Set<string> };

const TYPES_ONLY = new Set([
  "TSTypeAnnotation",
  "TSTypeParameterDeclaration",
  "TSTypeParameterInstantiation",
  "TSInterfaceDeclaration",
  "TSTypeAliasDeclaration",
  "TSDeclareFunction",
  "TSClassImplements",
  "TSIndexSignature",
  "TSAbstractMethodDefinition",
  "TSAbstractPropertyDefinition",
  "TSAbstractAccessorProperty",
  "TSEmptyBodyFunctionExpression",
  "TSNamespaceExportDeclaration",
  "EmptyStatement",
]);
/** They give the value of the expression in them. */
const WRAPPERS = new Set([
  "ParenthesizedExpression",
  "TSAsExpression",
  "TSSatisfiesExpression",
  "TSNonNullExpression",
  "TSTypeAssertion",
  "TSInstantiationExpression",
]);
const FUNCTIONS = new Set(["FunctionDeclaration", "FunctionExpression", "ArrowFunctionExpression"]);
/** Who names this can take a place in the text of any module. */
export const PLACES = "places()";
/** Whoever names one of these can ask for any module, by a name that is made in the run. */
const ASKERS = new Set(["require", "createRequire", "eval", "Function", "resolveSync"]);
/** What `import.meta` says of the module itself. */
const OF_ITSELF = new Set(["dir", "dirname", "env", "file", "filename", "main", "path", "url"]);
/** Ways to show an error with its stack, or to read one, that no mark tells of. */
const SHOW_STACKS = new Set(["inspect", "formatWithOptions", "prepareStackTrace"]);
/** What a tree says of types or places only. `optional` and `definite` say something of types on a name or a member of a class. */
const LEFT_OUT = new Set([
  "type",
  "start",
  "end",
  "range",
  "typeAnnotation",
  "typeParameters",
  "typeArguments",
  "superTypeArguments",
  "returnType",
  "accessibility",
  "override",
  "readonly",
  "definite",
  "implements",
]);
/** Every form that this file knows, beside imports, exports and types. */
const FORMS = new Set(
  (
    "ArrayExpression ArrayPattern AssignmentExpression AssignmentPattern AwaitExpression BinaryExpression BlockStatement BreakStatement CallExpression CatchClause ChainExpression ClassBody " +
    "ClassDeclaration ClassExpression ConditionalExpression ContinueStatement DoWhileStatement ExportDefaultDeclaration ExpressionStatement ForInStatement ForOfStatement ForStatement " +
    "FunctionBody Identifier IfStatement ImportExpression JSXAttribute JSXClosingElement JSXClosingFragment JSXElement JSXEmptyExpression JSXExpressionContainer JSXFragment JSXIdentifier " +
    "JSXMemberExpression JSXOpeningElement JSXOpeningFragment JSXSpreadAttribute JSXText LabeledStatement Literal LogicalExpression MemberExpression MetaProperty MethodDefinition " +
    "NewExpression ObjectExpression ObjectPattern PrivateIdentifier Property PropertyDefinition RestElement ReturnStatement SequenceExpression SpreadElement Super SwitchCase " +
    "SwitchStatement TaggedTemplateExpression TemplateElement TemplateLiteral ThisExpression ThrowStatement TryStatement TSParameterProperty UnaryExpression UpdateExpression " +
    "VariableDeclaration VariableDeclarator WhileStatement YieldExpression"
  ).split(" ")
);
/** Words behind an at sign in a comment that say something to people and to the type checker alone. To Bun some others say how to read the text. */
const WORDS = new Set(
  "default deprecated example internal link param return returns see throws ts-expect-error ts-ignore ts-nocheck type vite-ignore".split(
    " "
  )
);
/** A name that has no meaning of its own, as `__proto__` has. */
const NAME = /^(?!__)[A-Za-z_$][\w$]*$/;

function isTree(value: unknown): value is Tree {
  return (
    typeof value === "object" && value !== null && "type" in value && typeof value.type === "string"
  );
}
function trees(value: unknown): Tree[] {
  return Array.isArray(value) ? value.filter(isTree) : [];
}
function unwrap(value: unknown): Tree | null {
  let tree = isTree(value) ? value : null;
  while (tree && WRAPPERS.has(tree.type)) tree = isTree(tree.expression) ? tree.expression : null;
  return tree;
}
/** A text that the source shows: a string, or a template with nothing to put in. */
function textOf(value: unknown): string | null {
  const tree = unwrap(value);
  if (tree?.type === "Literal") return typeof tree.value === "string" ? tree.value : null;
  if (tree?.type !== "TemplateLiteral" || trees(tree.expressions).length) return null;
  const only = trees(tree.quasis)[0]?.value;
  return typeof only === "object" &&
    only !== null &&
    "cooked" in only &&
    typeof only.cooked === "string"
    ? only.cooked
    : null;
}
function nameOf(value: unknown): string | null {
  if (!isTree(value)) return null;
  if (typeof value.name === "string")
    return value.type === "PrivateIdentifier" ? `#${value.name}` : value.name;
  return textOf(value);
}
/** The name of a module that the text shows. With a question mark in it, Bun loads the module once more, as another one: that is no such name. */
function writtenName(tree: unknown): string | null {
  const text = textOf(tree);
  return text?.includes("?") ? null : text;
}
function isImportMeta(tree: Tree | null): boolean {
  return tree?.type === "MetaProperty" && nameOf(tree.meta) === "import";
}
/** Made of literals, functions and empty collections, so nothing of it can throw or act, but by the names that are put into `takes`. */
function isPlain(value: unknown, takes: string[]): boolean {
  const tree = unwrap(value);
  switch (tree?.type) {
    case "Literal":
    case "ArrowFunctionExpression":
    case "FunctionExpression":
      return true;
    case "Identifier":
      takes.push(String(tree.name));
      return true;
    case "NewExpression":
      return (
        COLLECTIONS.some((name) => name === nameOf(unwrap(tree.callee))) &&
        trees(tree.arguments).length === 0
      );
    case "TemplateLiteral":
      return trees(tree.expressions).length === 0;
    case "UnaryExpression":
      return tree.operator === "-" && typeof unwrap(tree.argument)?.value === "number";
    case "ArrayExpression":
      return Array.isArray(tree.elements) && tree.elements.every((one) => isPlain(one, takes));
    case "ObjectExpression":
      return trees(tree.properties).every(
        (one) => one.type === "Property" && one.computed !== true && isPlain(one.value, takes)
      );
    default:
      return false;
  }
}
/** A class that extends nothing, and that runs nothing when it is made. */
function isPlainClass(tree: Tree, takes: string[]): boolean {
  return (
    !isTree(tree.superClass) &&
    trees(isTree(tree.body) ? tree.body.body : []).every(
      (one) =>
        TYPES_ONLY.has(one.type) ||
        one.declare === true ||
        (one.computed !== true &&
          (one.type === "MethodDefinition" ||
            (one.type === "PropertyDefinition" &&
              (one.static !== true || one.value === null || isPlain(one.value, takes)))))
    )
  );
}
function digest(text: string[]): string {
  return new Bun.CryptoHasher("sha256")
    .update(text.join("\u0001"))
    .digest("base64url")
    .slice(0, 22);
}

/** Every name that a pattern binds, or gives another value. */
function bound(value: unknown): string[] {
  const pattern = unwrap(value);
  if (!pattern) return [];
  if (pattern.type === "Identifier") return [String(pattern.name)];
  if (pattern.type === "ObjectPattern")
    return trees(pattern.properties).flatMap((one) =>
      bound(one.type === "RestElement" ? one.argument : one.value)
    );
  if (pattern.type === "ArrayPattern") return trees(pattern.elements).flatMap(bound);
  if (pattern.type === "AssignmentPattern") return bound(pattern.left);
  return pattern.type === "RestElement" ? bound(pattern.argument) : [];
}

/** How many arguments, variables, functions, classes and types in this text have the name. */
function bindings(value: unknown, name: string): number {
  if (Array.isArray(value)) return value.reduce((sum, one) => sum + bindings(one, name), 0);
  if (!isTree(value)) return 0;
  const binds = [
    value.id,
    value.param,
    ...trees(value.params).map((one) => (one.type === "TSParameterProperty" ? one.parameter : one)),
  ];
  return (
    binds.filter((one) => bound(one).includes(name)).length + bindings(Object.values(value), name)
  );
}
/** The constants that a module declares outside all functions and blocks, each with its text where that can name a module. */
function writtenConstants(body: Tree[]): Map<string, string> {
  const constants = new Map<string, string>();
  for (const statement of body) {
    const tree =
      statement.type === "ExportNamedDeclaration" ? unwrap(statement.declaration) : statement;
    if (tree?.type !== "VariableDeclaration" || tree.kind !== "const" || tree.declare === true)
      continue;
    for (const { id, init } of trees(tree.declarations)) {
      const text = writtenName(init);
      if (isTree(id) && id.type === "Identifier" && text !== null)
        constants.set(String(id.name), text);
    }
  }
  return constants;
}

export function readModule(path: string, source: string): ModuleFacts {
  // With no names of their own, so that a module can give one that is called `__proto__`.
  const facts: ModuleFacts = {
    functions: [],
    statements: [],
    early: [],
    imports: Object.create(null),
    exports: Object.create(null),
    stars: [],
    loads: [],
    text: digest([source]),
    readsStack: false,
    asText: [],
    isForBun: false,
    whole: [],
    marks: [],
  };
  const parsed = parseSync(path, source, {
    astType: "ts",
    lang: path.endsWith("x") ? "tsx" : path.endsWith("js") || path.endsWith("mjs") ? "jsx" : "ts",
  });
  const loads = loadsOf(path, source);
  if (parsed.errors.length || loads === null) return { ...facts, broken: facts.text };
  facts.loads = loads;
  if (loads.some((name) => name.includes("?")))
    facts.statements.push({
      declares: [],
      digest: "",
      mentions: ["import()"],
      acts: true,
      takes: [],
    });
  facts.isForBun = !parsed.module.hasModuleSyntax;
  const whole = (why: string) => void (facts.whole.includes(why) || facts.whole.push(why));
  if (facts.isForBun) whole("no import and no export");
  for (const { value } of parsed.comments) {
    for (const [, word = ""] of value.matchAll(/(?<![\w`'"/.-])@([\w-]+)/g))
      if (!WORDS.has(word)) whole(`a comment with @${word}`);
    if (/[#@]__/.test(value)) whole("a comment with two underscores");
  }
  const body = trees(parsed.program.body);
  const namespaces = new Set<string>();
  const functions = facts.functions;
  const twice = new Map<string, number>();
  /** `inspect` in `inspect.custom`: the name of a method, and it shows nothing. */
  const symbols = new Set<Tree>();
  /** Names of variables, also from within a block. */
  const own = new Set<string>();
  /** Names that code gives another value. */
  const changed = new Set<string>();
  /** One of `ASKERS` where the text shows for which module it asks, or that it asks for none. */
  const required = new Set<Tree>();
  /** Whether this name is always the `expect` of `bun:test`: an argument or a variable can hide the import. */
  const isExpect = (name: string): boolean => {
    const given = Object.hasOwn(facts.imports, name) ? facts.imports[name]! : null;
    return given?.from === "bun:test" && given.name === "expect" && bindings(body, name) === 0;
  };

  const constants = writtenConstants(body);
  /** The name of a module that a call asks for: written in the call, or a constant of this module that nothing in the module can hide. */
  const askedName = (value: unknown): string | null => {
    const tree = unwrap(value);
    if (tree?.type !== "Identifier") return writtenName(tree);
    const name = String(tree.name);
    const text = constants.get(name) ?? null;
    return text !== null && bindings(body, name) === 1 ? text : null;
  };

  const visitFunction = (tree: Tree, into: Draft, named: string, parent: string) => {
    const base = `${parent}/${nameOf(tree.id) ?? named}`;
    const nth = twice.get(base) ?? 0;
    twice.set(base, nth + 1);
    const name = `${base}~${nth}`;
    const id = functions.push({ name, digest: "", mentions: [] }) - 1;
    for (const [part, value] of Object.entries(tree))
      if (part !== "body" && !LEFT_OUT.has(part)) visitPart(part, value, into, parent);
    into.text.push("{…}");
    const body = tree.body;
    if (!isTree(body)) return;
    const mark = `${MARKS_GLOBAL}[#][${id}]=1`;
    // An arrow function with an expression as its body: `(mark, expression)`.
    if (body.type === "BlockStatement" || body.type === "FunctionBody")
      facts.marks.push([body.start + 1, `${mark};`]);
    else facts.marks.push([body.start, `(${mark},`]);
    const inside: Draft = { text: [], mentions: new Set() };
    visit(body, inside, "", name);
    if (body.type !== "BlockStatement" && body.type !== "FunctionBody")
      facts.marks.push([body.end, ")"]);
    functions[id] = {
      name,
      digest: digest([name, ...inside.text]),
      mentions: [...inside.mentions],
    };
  };
  const visitPart = (part: string, value: unknown, into: Draft, parent: string, named = "") => {
    if (
      value === null ||
      value === undefined ||
      value === false ||
      (Array.isArray(value) && value.length === 0)
    )
      return;
    into.text.push(part);
    visit(value, into, named, parent);
  };
  const visit = (value: unknown, into: Draft, named: string, parent: string): void => {
    if (Array.isArray(value)) {
      into.text.push("[");
      for (const one of value) visit(one, into, named, parent);
      return void into.text.push("]");
    }
    if (!isTree(value))
      return void into.text.push(
        typeof value === "bigint" ? `${value}n` : (JSON.stringify(value) ?? "undefined")
      );
    const tree = value;
    if (TYPES_ONLY.has(tree.type) || tree.declare === true) return;
    if (WRAPPERS.has(tree.type)) return void visit(tree.expression, into, named, parent);
    if (FUNCTIONS.has(tree.type)) {
      into.text.push(tree.type);
      return void visitFunction(tree, into, named, parent);
    }
    into.text.push(tree.type);
    // With it as a text, code can take the stack of any error, and no mark tells of that.
    if (textOf(tree) === "stack") into.mentions.add(PLACES);
    if (!FORMS.has(tree.type)) whole(`the form ${tree.type}`);
    if (trees(tree.decorators).length) whole("a decorator");
    if (
      tree.type === "ObjectPattern" &&
      trees(tree.properties).some((one) => one.type === "Property" && nameOf(one.key) === "stack")
    )
      into.mentions.add(PLACES);
    switch (tree.type) {
      case "Identifier":
      case "JSXIdentifier":
        into.mentions.add(String(tree.name));
        if (ASKERS.has(String(tree.name)) && !required.has(tree)) into.mentions.add("import()");
        if (
          (SHOW_STACKS.has(String(tree.name)) && !symbols.has(tree)) ||
          showsText(String(tree.name), "")
        )
          into.mentions.add(PLACES);
        return void into.text.push(String(tree.name));
      case "Literal": {
        // `raw` tells 1 from 1n and keeps a regular expression; a string counts by its value, whatever its quotes.
        const { value: literal, raw } = tree;
        return void into.text.push(
          typeof literal === "string" ? JSON.stringify(literal) : String(raw)
        );
      }
      case "MetaProperty":
        // `new.target`, or `import.meta` as a whole, by which code can ask for any module unheard.
        if (nameOf(tree.meta) === "import") into.mentions.add("import()");
        break;
      case "MemberExpression":
      case "JSXMemberExpression": {
        const of = unwrap(tree.object);
        const member = tree.computed === true ? textOf(tree.property) : nameOf(tree.property);
        if (member && isImportMeta(of)) {
          if (!OF_ITSELF.has(member) && !required.has(tree)) into.mentions.add("import()");
          return void into.text.push("import.meta", member);
        }
        if (member === "custom" && of) symbols.add(of);
        if (
          member &&
          ((SHOW_STACKS.has(member) && !symbols.has(tree)) || showsText(String(of?.name), member))
        )
          into.mentions.add(PLACES);
        if (
          member &&
          of &&
          (of.type === "Identifier" || of.type === "JSXIdentifier") &&
          namespaces.has(String(of.name))
        ) {
          into.mentions.add(`${String(of.name)}.${member}`);
          return void into.text.push(String(of.name), member, String(tree.optional === true));
        }
        if (
          member === "stack" &&
          tree.type === "MemberExpression" &&
          isTree(tree.object) &&
          of?.type !== "Super"
        ) {
          // What the text of a stack says depends on where each line is, so the run says whether code took one.
          facts.readsStack = true;
          facts.marks.push([tree.object.start, `${PLACES_GLOBAL}(`]);
          visit(tree.object, into, "", parent);
          facts.marks.push([tree.object.end, ")"]);
        } else visit(tree.object, into, "", parent);
        into.text.push(String(tree.optional === true));
        if (
          member &&
          !required.has(tree) &&
          (ASKERS.has(member) || (member === "resolve" && of?.name === "Bun"))
        )
          into.mentions.add("import()");
        if (member) return void into.text.push(".", member);
        return void visit(tree.property, into, "", parent);
      }
      case "Property":
      case "MethodDefinition":
      case "PropertyDefinition":
      case "AccessorProperty": {
        for (const [part, one] of Object.entries(tree)) {
          if (LEFT_OUT.has(part) || part === "optional" || part === "key" || part === "value")
            continue;
          visitPart(part, one, into, parent);
        }
        const key = tree.computed === true ? null : nameOf(tree.key);
        if (key === null) visit(tree.key, into, "", parent);
        else into.text.push(JSON.stringify(key));
        return void visitPart("value", tree.value, into, parent, key ?? "");
      }
      case "VariableDeclarator":
        for (const name of bound(tree.id)) own.add(name);
        visit(tree.id, into, "", parent);
        return void visitPart("init", tree.init, into, parent, nameOf(tree.id) ?? "");
      case "JSXElement":
      case "JSXFragment":
        // Bun makes elements with one of these two, and no text shows that.
        for (const name of ["react/jsx-dev-runtime", "react/jsx-runtime"])
          into.mentions.add(`import(${name})`);
        break;
      case "JSXAttribute":
        into.text.push(
          JSON.stringify(
            isTree(tree.name) && tree.name.type === "JSXIdentifier"
              ? tree.name.name
              : source.slice(...placeOf(tree.name))
          )
        );
        return void visitPart("value", tree.value, into, parent, nameOf(tree.name) ?? "");
      case "JSXText":
        return void into.text.push(JSON.stringify(tree.value));
      case "ImportExpression": {
        into.mentions.add(`import(${askedName(tree.source) ?? ""})`);
        if (isTree(tree.options)) whole("an import() with options");
        break;
      }
      case "CallExpression": {
        const callee = unwrap(tree.callee);
        const given = trees(tree.arguments);
        const of = unwrap(callee?.object);
        const member = callee?.computed === true ? null : nameOf(callee?.property);
        // `expect.any(Function)` asks whether something is a function, and makes none.
        if (
          member === "any" &&
          given.length === 1 &&
          given[0]!.type === "Identifier" &&
          given[0]!.name === "Function" &&
          of?.type === "Identifier" &&
          isExpect(String(of.name))
        )
          required.add(given[0]!);
        const place = unwrap(given[1]);
        // A second argument is the place from which the name leads.
        const isAsker =
          callee?.name === "require" ||
          (isImportMeta(of) && nameOf(callee?.property) === "resolve" && given.length === 1) ||
          (of?.name === "Bun" &&
            member === "resolveSync" &&
            given.length === 2 &&
            isImportMeta(unwrap(place?.object)) &&
            place?.computed !== true &&
            nameOf(place?.property) === "dir");
        const asked = isAsker ? askedName(given[0]) : null;
        if (!callee || asked === null) break;
        required.add(callee);
        into.mentions.add(`import(${asked})`);
        break;
      }
      case "AssignmentExpression":
      case "ForInStatement":
      case "ForOfStatement":
        for (const name of bound(tree.left)) changed.add(name);
        break;
      case "UpdateExpression":
        for (const name of bound(tree.argument)) changed.add(name);
        break;
    }
    for (const [part, one] of Object.entries(tree)) {
      if (LEFT_OUT.has(part) || (part === "optional" && !tree.type.endsWith("Expression")))
        continue;
      visitPart(part, one, into, parent);
    }
  };
  /** `format` of `node:util`, as a name or as a member of a name. */
  const showsText = (name: string, member: string) => {
    const given = Object.hasOwn(facts.imports, name) ? facts.imports[name]! : null;
    return (
      given !== null &&
      /^(?:node:)?util$/.test(given.from) &&
      (member === "format" || (member === "" && given.name === "format"))
    );
  };
  const placeOf = (value: unknown): [number, number] =>
    isTree(value) ? [value.start, value.end] : [0, 0];

  const put = (
    tree: Tree,
    declares: string[],
    isStill: (takes: string[]) => boolean,
    kind = ""
  ) => {
    const takes: string[] = [];
    const acts = !isStill(takes);
    const draft: Draft = { text: [kind], mentions: new Set() };
    visit(tree, draft, declares.length === 1 ? declares[0]! : "", "");
    facts.statements.push({
      declares,
      digest: digest([declares.join(), ...draft.text]),
      mentions: [...draft.mentions],
      acts,
      takes,
    });
  };
  /** One statement that declares something, and the names that it declares. */
  const declare = (tree: Tree): string[] => {
    if (tree.declare === true || TYPES_ONLY.has(tree.type)) return [];
    if (tree.type === "VariableDeclaration") {
      return trees(tree.declarations).flatMap((one) => {
        const names = bound(one.id);
        put(
          one,
          names,
          (takes) =>
            tree.kind === "const" &&
            isTree(one.id) &&
            one.id.type === "Identifier" &&
            isPlain(one.init, takes),
          String(tree.kind)
        );
        return names;
      });
    }
    const name = nameOf(tree.id) ?? "default";
    put(
      tree,
      [name],
      (takes) =>
        tree.type === "FunctionDeclaration" ||
        (tree.type === "ClassDeclaration" && isPlainClass(tree, takes))
    );
    if (tree.type === "FunctionDeclaration") facts.early.push(name);
    return [name];
  };

  for (const tree of body) {
    // `with { type: "text" }` and `import defer` say how Bun reads the file, and when.
    if (
      trees(tree.attributes).length ||
      (tree.type === "ImportDeclaration" && typeof tree.phase === "string")
    )
      whole("an import with more than names");
    if (tree.type !== "ImportDeclaration" || tree.importKind === "type") continue;
    const from = nameOf(tree.source) ?? "";
    const specifiers = trees(tree.specifiers);
    const values = specifiers.filter((one) => one.importKind !== "type");
    for (const one of values) {
      const local = nameOf(one.local) ?? "";
      const name =
        one.type === "ImportNamespaceSpecifier"
          ? "*"
          : one.type === "ImportDefaultSpecifier"
            ? "default"
            : (nameOf(one.imported) ?? "");
      facts.imports[local] = { from, name };
      if (name === "*") namespaces.add(local);
    }
  }
  for (const tree of body) {
    if (TYPES_ONLY.has(tree.type) || tree.declare === true) continue;
    const from = nameOf(tree.source);
    switch (tree.type) {
      case "ImportDeclaration": {
        if (trees(tree.attributes).length && from !== null) facts.asText.push(from);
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
          facts.exports[nameOf(one.exported) ?? ""] =
            from === null ? { local } : { from, name: local };
        }
        break;
      }
      case "ExportDefaultDeclaration": {
        const inner = isTree(tree.declaration) ? tree.declaration : null;
        if (inner && (inner.type === "FunctionDeclaration" || inner.type === "ClassDeclaration")) {
          for (const name of declare(inner)) facts.exports.default = { local: name };
          break;
        }
        put(tree, ["default"], (takes) => isPlain(tree.declaration, takes));
        facts.exports.default = { local: "default" };
        break;
      }
      case "VariableDeclaration":
      case "FunctionDeclaration":
      case "ClassDeclaration":
        declare(tree);
        break;
      default: {
        const name = nameOf(tree.id);
        put(tree, name === null ? [] : [name], () => false);
      }
    }
  }
  // Bun takes a name that is declared twice, or declared and imported, and makes its own choice of what it is.
  const declared = facts.statements.flatMap(({ declares }) => declares);
  if (
    new Set(declared).size < declared.length ||
    declared.some((name) => Object.hasOwn(facts.imports, name))
  )
    whole("a name that is declared twice");
  if (facts.early.some((name) => changed.has(name)))
    whole("a function whose name gets another value");
  if (
    [...declared, ...own, ...Object.keys(facts.imports)].some((name) =>
      COLLECTIONS.some((one) => one === name)
    )
  )
    whole("a collection of its own");
  const names = [
    ...declared,
    ...Object.keys(facts.exports),
    ...Object.keys(facts.imports),
    ...[...Object.values(facts.imports), ...Object.values(facts.exports)].flatMap((of) =>
      "name" in of && of.name !== "*" ? [of.name] : []
    ),
  ];
  if (!names.every((name) => NAME.test(name))) whole("a name with a meaning of its own");
  facts.marks.sort((a, b) => a[0] - b[0]);
  if (facts.whole.length) {
    const mentions = new Set([
      ...Object.keys(facts.imports),
      ...[...facts.statements, ...functions].flatMap((part) => part.mentions),
    ]);
    facts.statements.push({
      declares: [],
      digest: facts.text,
      mentions: [...mentions],
      acts: true,
      takes: [],
    });
  }
  return facts;
}

const LOADED_AS = ["ts", "tsx", "js", "jsx"] as const;
/** Bun refuses a key after a spread with the usual way to read JSX, and a load then takes the older way for the whole file. */
const WAYS = [{}, { tsconfig: { compilerOptions: { jsx: "react" } } }] as const;
const TRANSPILERS = new Map(
  LOADED_AS.map((loader) => [
    loader as string,
    WAYS.map(
      (way) =>
        new Bun.Transpiler({
          loader,
          target: "bun",
          trimUnusedImports: loader.startsWith("ts"),
          ...way,
        })
    ),
  ])
);

/** What Bun itself and its engine say that this text loads, in this order; null where one of them refuses it. */
function loadsOf(path: string, source: string): string[] | null {
  for (const transpiler of TRANSPILERS.get(
    path.slice(path.lastIndexOf(".") + 1).replace(/^[cm]/, "")
  ) ?? []) {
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
