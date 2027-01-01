import { expect, test } from "bun:test";
import { issueSpecReview } from "../../../skills/owner-proxy/scripts/lib/judge-issue-spec-links.ts";

const artifact = "33333333-3333-4333-8333-333333333333";
const issueSpec = "dispatch://BUILD-4/artifact/build-change-md@v3";
const ref = "dispatch://SHARED/artifact/spec-queue-md";
const exact = `${ref}@v2#b-drill`;
const canonical = `dispatch://SHARED/artifact/${artifact}@v2#b-drill`;
const other = `${ref}@v1#b-drill`;
const wording = "Run the café restore drill before switching queues.";

test("an exact approved block link applies to its own issue-Spec statement", () => {
  const linked = `We will switch only after a [successful drill](${exact}).`;
  const stale = `The [old drill provision](${other}) covers the rollback.`;
  const unlinked = "Switching is permitted after a successful drill.";
  const result = issueSpecReview({ link: issueSpec, text: `${linked} ${stale}\n\n${unlinked}` }, [
    {
      ref,
      artifact,
      version: 2,
      markdown: `${wording}\n`,
      blocks: [{ id: "drill", type: "paragraph", from: 0, to: Buffer.byteLength(wording) }],
    },
  ]);
  expect(result).toEqual({
    issue_spec: issueSpec,
    approved_provisions: [{ link: canonical, quote: wording }],
    statements: [
      { quote: linked, approved_links: [canonical] },
      { quote: stale, approved_links: [] },
      { quote: unlinked, approved_links: [] },
    ],
  });
});

test("an unversioned primary Spec block links to its approved version", () => {
  const primarySpec = "dispatch://SHARED-7/spec";
  const linked = `See the [approved drill](${primarySpec}#b-drill).`;
  const unrelated = "See the [other issue's drill](dispatch://SHARED-8/spec#b-drill).";
  const otherAnchor = `See the [other block](${primarySpec}#b-drill.other).`;
  const stale = `See the [old provision](${primarySpec}@v1#b-drill).`;
  const target = `dispatch://SHARED-7/artifact/${artifact}@v2#b-drill`;
  const result = issueSpecReview(
    { link: issueSpec, text: [linked, unrelated, otherAnchor, stale].join("\n\n") },
    [
      {
        ref: primarySpec,
        artifact,
        version: 2,
        markdown: wording,
        blocks: [{ id: "b-drill", type: "paragraph", from: 0, to: Buffer.byteLength(wording) }],
      },
    ]
  );
  expect(result.statements).toEqual([
    { quote: linked, approved_links: [target] },
    { quote: unrelated, approved_links: [] },
    { quote: otherAnchor, approved_links: [] },
    { quote: stale, approved_links: [] },
  ]);
});
