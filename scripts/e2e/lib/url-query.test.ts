import { describe, expect, test } from "bun:test";
import { sortQueryParameters } from "./url-query";

// Two texts normalize equal when they name the same URLs, each with the same query parameters in
// any order, and differ in anything else. The first group is the defect the rule exists for; the
// edge group is where a hand-split query string went wrong (a review of cybermonklabs/legion#10727):
// each case there failed on the sorter of 02a5355b.
const same = (a: string, b: string) => expect(sortQueryParameters(a)).toBe(sortQueryParameters(b));
const differ = (a: string, b: string) =>
  expect(sortQueryParameters(a)).not.toBe(sortQueryParameters(b));

const checkRuns = "GET https://api.github.test/repos/o/r/commits/c0ffee/check-runs";

describe("sortQueryParameters", () => {
  test("a GitHub URL's query in net/url's sorted order and in the hand-written order compare equal", () => {
    same(
      `${checkRuns}?filter=all&page=1&per_page=100: 500`,
      `${checkRuns}?filter=all&per_page=100&page=1: 500`
    );
  });

  test("a query whose value differs still differs", () => {
    differ(
      `${checkRuns}?filter=all&page=1&per_page=100: 500`,
      `${checkRuns}?filter=all&per_page=99&page=1: 500`
    );
  });

  test("a repeated parameter keeps its values' order, which can carry meaning", () => {
    differ("https://x.test/p?a=1&a=2", "https://x.test/p?a=2&a=1");
  });

  test("two spellings of one value compare equal: each value is decoded and encoded again", () => {
    same("https://x.test/p?t=10:30&q=a%20b", "https://x.test/p?q=a+b&t=10%3A30");
  });

  test("text with no URL, and a URL with no query, are left byte for byte", () => {
    const plain = "no url here ?b=2&a=1, and https://x.test/a/../b#frag stays.";
    expect(sortQueryParameters(plain)).toBe(plain);
  });

  test("everything outside the query is kept as it is: scheme, host, path and fragment", () => {
    differ("HTTPS://Example.test/A/../b?b=1&a=2#Frag", "https://example.test/b?b=1&a=2#Frag");
    expect(sortQueryParameters("see HTTPS://Example.test/A/../b?b=1&a=2#Frag now")).toContain(
      "HTTPS://Example.test/A/../b?"
    );
  });

  describe("edges a hand-split query got wrong", () => {
    test("a trailing ] or ! is the text's, not the last parameter's", () => {
      same("[https://x.test/p?b=2&a=1]", "[https://x.test/p?a=1&b=2]");
      same("see https://x.test/p?b=2&a=1!", "see https://x.test/p?a=1&b=2!");
    });

    test("a : inside a value is part of the value, and the parameters after it still sort", () => {
      same("https://x.test/p?t=10:30&a=1", "https://x.test/p?a=1&t=10:30");
    });

    test("a value that ends in . is not the same as a sentence's full stop after the URL", () => {
      differ("https://x.test/p?a=1&b=2. Then", "https://x.test/p?b=2.&a=1 Then");
    });
  });
});
