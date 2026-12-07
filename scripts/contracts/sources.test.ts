import { describe, expect, test } from "bun:test";
import { carriedTypes } from "./sources";

// Which component schemas of an emitted document a Go file declares a type of: the source-path
// rule's match, by name and by shape. `bun run contracts:check` runs the rule itself in
// register-check.test.ts.

/** A component whose properties are `names`, as the emitter writes an object. */
const object = (...names: string[]) => ({
  type: "object",
  properties: Object.fromEntries(names.map((name) => [name, {}])),
});

const go = (...lines: string[]) => `${lines.join("\n")}\n`;

describe("carriedTypes", () => {
  // The document's Message is the one whose JSON members are its properties; a struct of the
  // same name and another shape, as another package may declare, is no source of it.
  test("matches a struct whose JSON members are the component's properties, and not a same-named struct of another shape", () => {
    const components = { Message: object("author", "body", "id") };
    const real = go(
      "package model",
      "",
      "type Message struct {",
      '\tAuthor  string `json:"author"`',
      '\tBody    string `json:"body,omitempty"`',
      '\tID      string `json:"id"`',
      "\tsecret  string",
      '\tSkipped string `json:"-"`',
      "}"
    );
    const other = go(
      "package going",
      "",
      "type Message struct {",
      "\tRole    string",
      "\tContent string",
      "}"
    );
    expect(carriedTypes(real, components)).toEqual(["Message"]);
    expect(carriedTypes(other, components)).toEqual([]);
  });

  test("names an untagged field by its Go name, and each of a list of names", () => {
    const text = go(
      "package wire",
      "",
      "type place struct {",
      "\tSocket, Layout string",
      '\tPaneID         string `json:"pane_id"` // the pane',
      "}"
    );
    expect(carriedTypes(text, { Place: object("Socket", "Layout", "pane_id") })).toEqual(["Place"]);
    expect(carriedTypes(text, { Place: object("Socket", "pane_id") })).toEqual([]);
  });

  test("reads a nested struct's tag from the line that closes it", () => {
    const text = go(
      "package api",
      "",
      "type Outer struct {",
      "\tInner struct {",
      '\t\tX int `json:"x"`',
      '\t} `json:"inner"`',
      '\tName string `json:"name"`',
      "}"
    );
    expect(carriedTypes(text, { Outer: object("inner", "name") })).toEqual(["Outer"]);
  });

  // An embedded struct the file declares adds its members; one it does not declare adds members
  // the file does not show, so the struct's own members need only be among the properties.
  test("adds the members of an embedded struct the file declares, and leaves the rest open for one it does not", () => {
    const text = go(
      "package api",
      "",
      "type base struct {",
      '\tID string `json:"id"`',
      "}",
      "",
      "type Record struct {",
      "\tbase",
      '\tName string `json:"name"`',
      "}",
      "",
      "type Wide struct {",
      "\t*other.Base",
      '\tName string `json:"name"`',
      "}",
      "",
      "type Narrow struct {",
      "\tother.Base",
      '\tName  string `json:"name"`',
      '\tExtra int    `json:"extra"`',
      "}"
    );
    const components = {
      Record: object("id", "name"),
      Wide: object("name", "created_at"),
      Narrow: object("name", "created_at"),
    };
    expect(carriedTypes(text, components)).toEqual(["Record", "Wide"]);
    expect(carriedTypes(text, { Record: object("id", "name", "extra") })).toEqual([]);
  });

  test("matches a named type other than a struct only to a component with no properties", () => {
    const text = go("package model", "", "type Kind string", "", "type Mode string");
    const components = {
      Kind: { type: "string", enum: ["a", "b"] },
      Mode: object("value"),
    };
    expect(carriedTypes(text, components)).toEqual(["Kind"]);
  });

  test("matches a struct written on one line", () => {
    const text = go("package model", "", "type Empty struct{}", "", "type Pair struct{ A, B int }");
    expect(carriedTypes(text, { Empty: { type: "object" }, Pair: object("A", "B") })).toEqual([
      "Empty",
      "Pair",
    ]);
  });

  test("reads each declaration of a type group", () => {
    const text = go(
      "package wire",
      "",
      "type (",
      "\tgrant struct {",
      '\t\tScope string `json:"scope"`',
      "\t}",
      "\tKind string",
      ")"
    );
    expect(carriedTypes(text, { Grant: object("scope"), Kind: { type: "string" } })).toEqual([
      "Grant",
      "Kind",
    ]);
  });

  // An alias declares no type of its own: reflection names the type it stands for.
  test("leaves out an alias, alone or in a group", () => {
    const text = go(
      "package session",
      "",
      "type TmuxPlace = listenerwire.TmuxPlace",
      "",
      "type List[T any] = []T",
      "",
      "type (",
      "\tPlace = listenerwire.TmuxPlace",
      "\tOwn struct{}",
      ")"
    );
    const components = {
      TmuxPlace: { type: "object" },
      List: { type: "array" },
      Place: { type: "object" },
      Own: { type: "object" },
    };
    expect(carriedTypes(text, components)).toEqual(["Own"]);
  });

  test("leaves out a type declared inside a function", () => {
    const text = go(
      "package lib",
      "",
      "func Sign() string {",
      "\ttype emitted struct{ Sign string }",
      "\treturn emitted{}.Sign",
      "}"
    );
    expect(carriedTypes(text, { Emitted: object("Sign") })).toEqual([]);
  });
});
