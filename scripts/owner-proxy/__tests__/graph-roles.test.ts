import { expect, test } from "bun:test";
import {
  namesPerson,
  rolesOf,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/roles.ts";

const ADA = "Ada Lovelace";

test.each([
  ["the whole name", "Ada Lovelace"],
  ["the whole name in another case", "ada LOVELACE"],
  ["a link to the name", "[[Ada Lovelace]]"],
  ["a link to the name in another case", "[[ada lovelace]]"],
  ["a link to a path ending in the name", "[[people/Ada Lovelace]]"],
  ["a link to a path ending in the slug", "[[people/ada-lovelace]]"],
  ["a link with an alias", "[[people/ada-lovelace|Ada]]"],
  ["a link with a heading", "[[Ada Lovelace#Contact]]"],
  ["a link to the slug's file", "[[people/ada-lovelace.md]]"],
])("%s names the person", (_name, value) => {
  expect(namesPerson(value, ADA)).toBe(true);
});

test.each([
  ["a first name alone", "Ada"],
  ["a longer name", "Ada Lovelace's team"],
  ["a link to someone else", "[[people/grace-hopper]]"],
  ["a link whose path holds the name but ends elsewhere", "[[ada-lovelace/notes]]"],
  ["the empty text", ""],
])("%s does not name the person", (_name, value) => {
  expect(namesPerson(value, ADA)).toBe(false);
});

test("rolesOf reads the owner and each waiting_on entry in those forms", () => {
  expect(rolesOf({ owner: "[[Ada Lovelace]]", waiting_on: ["Grace Hopper"] }, ADA)).toEqual([
    "owner",
  ]);
  expect(
    rolesOf({ owner: "unassigned", waiting_on: ["grace hopper", "[[people/ada-lovelace]]"] }, ADA)
  ).toEqual(["waiting_on"]);
  expect(rolesOf({ owner: "unassigned", waiting_on: [] }, ADA)).toEqual([]);
});
