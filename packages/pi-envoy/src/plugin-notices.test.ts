import { expect, test } from "bun:test";
import { DECLARED_NOTICE_KINDS } from "@legion/envoy-client/notice-text";
import { noticeProblems, noticesDeclaredUnder } from "@legion/test-fixtures/notice-fields";
import {
  SESSION_ID_CHANGED_NOTICE,
  sessionIdChangedText,
  UNREAD_MESSAGES_NOTICE,
  unreadMessagesText,
} from "./envoy-notices";

// Each notice the Envoy extension builds for its own session, each variant of it rendered twice
// from different values in every field: a sentence the same in every notice of its kind is what
// two renderings would share. The kinds rendered are every kind a file of this package declares
// (`DECLARED_NOTICE_KINDS`), so a kind declared with no rendering here fails, named.
test("every plugin notice states its fields", async () => {
  const renderings = [
    {
      declared: SESSION_ID_CHANGED_NOTICE,
      variants: [
        [
          sessionIdChangedText("ses_ew_parent", "ses_ew_fork"),
          sessionIdChangedText("019a4c1e-7b2d", "019a4c2f-0e91"),
        ],
      ],
    },
    {
      declared: UNREAD_MESSAGES_NOTICE,
      variants: [[unreadMessagesText(1), unreadMessagesText(3)]],
    },
  ] as const;
  expect(
    (await noticesDeclaredUnder(DECLARED_NOTICE_KINDS, [new URL("../", import.meta.url)]))
      .map(({ kind }) => kind)
      .sort(),
    "the notice kinds this package declares"
  ).toEqual(renderings.map(({ declared }) => declared.kind).sort());
  for (const { declared, variants } of renderings) {
    expect(noticeProblems(declared, variants)).toEqual([]);
  }
});
