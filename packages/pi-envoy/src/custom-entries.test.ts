import { expect, test } from "bun:test";
import { customEntries, customEntryData } from "./custom-entries";

test("custom readers preserve data presence, values, order and inherited entry fields", () => {
  const inherited: unknown = Object.create({
    type: "custom",
    customType: "wanted",
    data: "inherited",
  });
  const entries: unknown[] = [
    null,
    { type: "custom", customType: "wanted" },
    { type: "custom", customType: "wanted", data: undefined },
    { type: "custom_message", customType: "wanted", data: "not a custom entry" },
    { type: "custom", customType: "other", data: "other type" },
    { type: "custom", customType: "wanted", data: null },
    { type: "custom", customType: "wanted", data: false },
    { type: "custom", customType: "wanted", data: 0 },
    inherited,
  ];
  expect(customEntries(entries, "wanted")).toEqual([undefined, null, false, 0, "inherited"]);
  const expected = [
    undefined,
    undefined,
    undefined,
    undefined,
    undefined,
    null,
    false,
    0,
    "inherited",
  ];
  for (const [index, entry] of entries.entries()) {
    expect(customEntryData(entry, "wanted")).toBe(expected[index]);
  }
});

test("unrelated entry data is not read", () => {
  const entry = {
    type: "custom",
    customType: "other",
    get data(): never {
      throw new Error("unrelated data");
    },
  };
  expect(customEntries([entry], "wanted")).toEqual([]);
  expect(customEntryData(entry, "wanted")).toBeUndefined();
});
