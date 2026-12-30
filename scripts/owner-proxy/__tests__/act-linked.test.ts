import { expect, test } from "bun:test";
import {
  linkedReceiptMatches,
  linkedReviewQuestion,
} from "../../../skills/owner-proxy/scripts/lib/act-linked.ts";

const pull = "https://github.com/example/proxy/pull/25";

test("the linked question asks for the same review and no second decision", () => {
  expect(linkedReviewQuestion(`Could you review [this pull request](${pull})?`, pull)).toBe(true);
  expect(
    linkedReviewQuestion(`Could you review ${pull} and approve the new permissions?`, pull)
  ).toBe(false);
  expect(linkedReviewQuestion(`Could you review ${pull.replace("25", "26")}?`, pull)).toBe(false);
  expect(linkedReviewQuestion(`Should we review ${pull} this week or wait?`, pull)).toBe(false);
});

test("a linked answer waits unless the source still supports the review", () => {
  const receipt = {
    type: "confirmed",
    kind: "code_owner_reviews",
    item: pull,
    read_back: { review: { state: "APPROVED" } },
  };
  expect(linkedReceiptMatches(receipt, pull)).toBe(true);
  expect(
    linkedReceiptMatches({ ...receipt, read_back: { review: { state: "DISMISSED" } } }, pull)
  ).toBe(false);
  for (const ordering of ["after", "unknown"]) {
    const changed = { ...receipt.read_back, head_change: { ordering } };
    expect(linkedReceiptMatches({ ...receipt, read_back: changed }, pull)).toBe(false);
  }
});
