import { expect, test } from "bun:test";
import { linkedReviewQuestion } from "../../../skills/owner-proxy/scripts/lib/act-linked.ts";

const pull = "https://github.com/example/proxy/pull/25";

test("the linked question asks for the same review and no second decision", () => {
  expect(linkedReviewQuestion(`Could you review [this pull request](${pull})?`, pull)).toBe(true);
  expect(
    linkedReviewQuestion(`Could you review ${pull} and approve the new permissions?`, pull)
  ).toBe(false);
  expect(linkedReviewQuestion(`Could you review ${pull.replace("25", "26")}?`, pull)).toBe(false);
  expect(linkedReviewQuestion(`Should we review ${pull} this week or wait?`, pull)).toBe(false);
});
