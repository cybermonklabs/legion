package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// biomeSpot is where Biome placed findings[Index], a finding of a function rule: its line, and the
// column Biome counts in characters from 1. biomeIdentities reads the function there.
type biomeSpot struct {
	Index  int
	Column int
}

// biomeIdentityScript reads functions with the TypeScript compiler API, run by bun as
//
//	bun <script> <typescript package directory> <tree root> <places JSON file>
//
// where the places file maps each file of the tree to the [line, column] places Biome named in it.
// It prints, for each file, an object from "<line>:<column>" to the innermost function there: its
// qualified identity ("" where no function is), its detail, whether its identity is shared, and
// its last line. It is written under env.Temp at run time, not kept as a .js file of the
// repository, which knip, dependency-cruiser and the Biome tree check would read.
//
// A function is a function declaration or expression, an arrow function, a method, a constructor
// or an accessor, with a body: an overload signature or an abstract method is none. Its identity
// is the names of its enclosing scopes and its own, joined with ".": a class (its name, the name it
// is bound to, else "(class)"), a namespace, an enclosing function, an object literal named by
// what it is bound to. Its own name is its name ("constructor", "get x" and "set x" for those),
// else the name of what it is bound to: a variable, a property, a class field, an assignment's
// target, a default export; else, as a call's argument, the name of what the call is bound to
// (const onSave = useCallback(...) is onSave), else the callee with the call's first argument where
// that is a string literal (register("/a")); else "(anonymous)". No ordinal numbers two functions
// of one identity, since an ordinal moves when a function of that identity is added before them.
// Such an identity is shared, and the comparison tells its functions apart by their detail and
// follows each through the change's diff (diag.CompareLines). A callback's detail is the text of
// the call's other arguments, a function among them read as "ƒ" and the callback itself as "…":
// two useEffect callbacks of one component with dependencies [first] and [second] have details
// "…, [first]" and "…, [second]".
const biomeIdentityScript = `"use strict";
const fs = require("fs");
const path = require("path");
const [typescript, root, placesFile] = process.argv.slice(2);
const ts = require(typescript);

// Expressions that wrap a function without binding it.
const wrappers = new Set([
  ts.SyntaxKind.ParenthesizedExpression,
  ts.SyntaxKind.AsExpression,
  ts.SyntaxKind.SatisfiesExpression,
  ts.SyntaxKind.TypeAssertionExpression,
  ts.SyntaxKind.NonNullExpression,
]);

function isFunction(node) {
  return (
    (ts.isFunctionDeclaration(node) ||
      ts.isFunctionExpression(node) ||
      ts.isArrowFunction(node) ||
      ts.isMethodDeclaration(node) ||
      ts.isConstructorDeclaration(node) ||
      ts.isGetAccessorDeclaration(node) ||
      ts.isSetAccessorDeclaration(node)) &&
    node.body !== undefined
  );
}

// flat is source text on one line: a line break and the indent around it go, so a chain split
// over lines reads as written on one.
function flat(text) {
  return text.replace(/\s*\n\s*/g, "").replace(/\s+/g, " ");
}

function propertyName(name) {
  if (ts.isComputedPropertyName(name)) return "[" + flat(name.expression.getText()) + "]";
  if (
    ts.isIdentifier(name) ||
    ts.isPrivateIdentifier(name) ||
    ts.isStringLiteral(name) ||
    ts.isNumericLiteral(name) ||
    ts.isNoSubstitutionTemplateLiteral(name)
  ) {
    return name.text;
  }
  return flat(name.getText());
}

// accessName is an expression that names a callee or a target; a call inside it reads as "()",
// so the arguments of an earlier call of a chain are no part of the name.
function accessName(expr) {
  if (ts.isIdentifier(expr) || ts.isPrivateIdentifier(expr)) return expr.text;
  if (expr.kind === ts.SyntaxKind.ThisKeyword) return "this";
  if (expr.kind === ts.SyntaxKind.SuperKeyword) return "super";
  if (ts.isPropertyAccessExpression(expr)) return accessName(expr.expression) + "." + expr.name.text;
  if (ts.isElementAccessExpression(expr)) {
    return accessName(expr.expression) + "[" + flat(expr.argumentExpression.getText()) + "]";
  }
  if (ts.isCallExpression(expr)) return accessName(expr.expression) + "()";
  if (wrappers.has(expr.kind)) return accessName(expr.expression);
  return flat(expr.getText());
}

// bound is the name of what the expression node is bound to, or "".
function bound(node) {
  let child = node;
  let parent = node.parent;
  while (parent && wrappers.has(parent.kind)) {
    child = parent;
    parent = parent.parent;
  }
  if (!parent) return "";
  if (ts.isVariableDeclaration(parent) && parent.initializer === child && ts.isIdentifier(parent.name)) {
    return parent.name.text;
  }
  if ((ts.isPropertyAssignment(parent) || ts.isPropertyDeclaration(parent)) && parent.initializer === child) {
    return propertyName(parent.name);
  }
  if (
    ts.isBinaryExpression(parent) &&
    parent.right === child &&
    parent.operatorToken.kind === ts.SyntaxKind.EqualsToken
  ) {
    return accessName(parent.left);
  }
  if (ts.isExportAssignment(parent)) return "default";
  if (ts.isJsxExpression(parent) && parent.parent && ts.isJsxAttribute(parent.parent)) {
    return parent.parent.name.getText();
  }
  if ((ts.isCallExpression(parent) || ts.isNewExpression(parent)) && parent.arguments && parent.arguments.includes(child)) {
    // A call that is itself bound names the function passed to it: const onSave =
    // useCallback(...) is onSave. Else the callee does, with a string first argument.
    const owner = bound(parent);
    if (owner) return owner;
    const callee = accessName(parent.expression);
    const first = parent.arguments[0];
    return first !== child && ts.isStringLiteralLike(first) ? callee + "(" + JSON.stringify(first.text) + ")" : callee;
  }
  return "";
}

// holdsFunction reports whether node is, or holds, a function, whose text a detail leaves out.
function holdsFunction(node) {
  return ts.isFunctionLike(node) || !!ts.forEachChild(node, holdsFunction);
}

// detail is the text of the other arguments of the call fn is passed to, fn read as "…" and any
// argument that is or holds a function as "ƒ", so a function's edits leave its siblings' details
// as they were; "" for a function no unbound call takes.
function detail(fn) {
  let child = fn;
  let parent = fn.parent;
  while (parent && wrappers.has(parent.kind)) {
    child = parent;
    parent = parent.parent;
  }
  if (!parent || !(ts.isCallExpression(parent) || ts.isNewExpression(parent)) || !parent.arguments) return "";
  if (!parent.arguments.includes(child) || bound(parent)) return "";
  return parent.arguments
    .map((arg) => (arg === child ? "…" : holdsFunction(arg) ? "ƒ" : flat(arg.getText())))
    .join(", ");
}

function isDefault(node) {
  return (ts.getCombinedModifierFlags(node) & ts.ModifierFlags.Default) !== 0;
}

function ownName(fn) {
  if (ts.isConstructorDeclaration(fn)) return "constructor";
  if (ts.isGetAccessorDeclaration(fn)) return "get " + propertyName(fn.name);
  if (ts.isSetAccessorDeclaration(fn)) return "set " + propertyName(fn.name);
  if (ts.isMethodDeclaration(fn)) return propertyName(fn.name);
  if (fn.name) return fn.name.text;
  if (ts.isFunctionDeclaration(fn)) return isDefault(fn) ? "default" : "(anonymous)";
  return bound(fn) || "(anonymous)";
}

function scopeName(node) {
  if (ts.isClassDeclaration(node) || ts.isClassExpression(node)) {
    if (node.name) return node.name.text;
    if (ts.isClassDeclaration(node) && isDefault(node)) return "default";
    return bound(node) || "(class)";
  }
  if (ts.isModuleDeclaration(node)) return node.name.text;
  if (isFunction(node)) return ownName(node);
  if (ts.isObjectLiteralExpression(node)) return bound(node);
  return "";
}

function identity(fn) {
  const names = [ownName(fn)];
  for (let node = fn.parent; node; node = node.parent) {
    const name = scopeName(node);
    if (name) names.push(name);
  }
  return names.reverse().join(".");
}

// offsetOf is the UTF-16 offset of a place as Biome counts it: lines split at a line feed, and
// columns counted in characters from 1. It is -1 for a place past its line or the text.
function offsetOf(text, line, column) {
  let at = 0;
  for (let l = 1; l < line; l++) {
    const next = text.indexOf("\n", at);
    if (next < 0) return -1;
    at = next + 1;
  }
  for (let c = 1; c < column; c++) {
    const point = text.codePointAt(at);
    if (point === undefined || point === 10) return -1;
    at += point > 0xffff ? 2 : 1;
  }
  return at;
}

const places = JSON.parse(fs.readFileSync(placesFile, "utf8"));
const answers = {};
for (const file of Object.keys(places)) {
  const text = fs.readFileSync(path.join(root, file), "utf8");
  const source = ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true);
  const functions = [];
  const visit = (node) => {
    if (isFunction(node)) functions.push(node);
    ts.forEachChild(node, visit);
  };
  visit(source);
  const names = functions.map(identity);
  const details = functions.map(detail);
  // The details of every function of a name, in file order: a finding of one of them names them
  // all, so the comparison can see that a detail at the head is another function's.
  const siblings = new Map();
  names.forEach((name, i) => siblings.set(name, (siblings.get(name) || []).concat([details[i]])));
  const answer = {};
  for (const [line, column] of places[file]) {
    const offset = offsetOf(text, line, column);
    let found = -1;
    if (offset >= 0) {
      // Functions are in file order, so the last that holds the offset is the innermost.
      functions.forEach((fn, i) => {
        if (fn.getStart(source) <= offset && offset < fn.end) found = i;
      });
    }
    answer[line + ":" + column] =
      found < 0
        ? { name: "" }
        : {
            name: names[found],
            detail: details[found],
            shared: siblings.get(names[found]).length > 1,
            siblings: siblings.get(names[found]),
            end: source.getLineAndCharacterOfPosition(functions[found].end).line + 1,
          };
  }
  answers[file] = answer;
}
process.stdout.write(JSON.stringify(answers));
`

// biomeIdentities sets the anchor of each finding of a function rule, findings[spot.Index], to the
// qualified identity of the function Biome placed it in (biomeIdentityScript), read with the
// TypeScript package at typescript over root, the isolated tree, once for the side, and its Shared,
// Detail and End for diag.CompareLines. A function's first line changes with its signature, and
// its name alone is shared by two classes' methods, so neither anchors it. Nothing runs where no
// finding is a function rule's. A place where no function is, or a script that fails, is
// *run.Unreadable naming the findings' paths and lines.
func biomeIdentities(ctx context.Context, env run.Env, side, root, typescript string, findings []diag.Finding, spots []biomeSpot) error {
	if len(spots) == 0 {
		return nil
	}
	places := map[string][][2]int{}
	for _, s := range spots {
		f := findings[s.Index]
		places[f.Path] = append(places[f.Path], [2]int{f.Line, s.Column})
	}
	request, err := json.Marshal(places)
	if err != nil {
		return err
	}
	temp, err := filepath.Abs(env.Temp)
	if err != nil {
		return err
	}
	if typescript, err = filepath.Abs(typescript); err != nil {
		return err
	}
	script := filepath.Join(temp, "biome-identity-"+side+".cjs")
	placesFile := filepath.Join(temp, "biome-identity-"+side+".json")
	if err := os.WriteFile(script, []byte(biomeIdentityScript), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(placesFile, request, 0o644); err != nil {
		return err
	}
	out, err := command(ctx, root, nil, "bun", script, typescript, ".", placesFile)
	if err != nil {
		return err
	}
	if out.Exit != 0 {
		return &run.Unreadable{Reason: fmt.Sprintf("the functions of the biome findings at %s: bun %s exited %d: %s", biomeWhere(findings, spots), filepath.Base(script), out.Exit, lastLines(out.Stderr, 20))}
	}
	var answers map[string]map[string]struct {
		Name, Detail string
		Shared       bool
		Siblings     []string
		End          int
	}
	if err := json.Unmarshal(out.Stdout, &answers); err != nil {
		return &run.Unreadable{Reason: fmt.Sprintf("the functions of the biome findings at %s: %v", biomeWhere(findings, spots), err)}
	}
	for _, s := range spots {
		f := &findings[s.Index]
		p := answers[f.Path][fmt.Sprintf("%d:%d", f.Line, s.Column)]
		if p.Name == "" {
			return &run.Unreadable{Reason: fmt.Sprintf("biome: no function at %s:%d, column %d, where it placed a %s finding", f.Path, f.Line, s.Column, f.Rule)}
		}
		f.Anchor, f.Detail, f.Shared, f.End = p.Name, p.Detail, p.Shared, p.End
		if p.Shared {
			f.Siblings = p.Siblings
		}
	}
	return nil
}

// biomeWhere is the path:line of the findings of spots, for a reason, the first five of them.
func biomeWhere(findings []diag.Finding, spots []biomeSpot) string {
	var places []string
	for _, s := range spots {
		if len(places) == 5 {
			places = append(places, fmt.Sprintf("and %d more", len(spots)-5))
			break
		}
		places = append(places, fmt.Sprintf("%s:%d", findings[s.Index].Path, findings[s.Index].Line))
	}
	return strings.Join(places, ", ")
}
