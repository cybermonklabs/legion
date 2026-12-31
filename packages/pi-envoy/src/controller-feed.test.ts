import { expect, test } from "bun:test";
import { CONTROLLER_FEED_WRITTEN_ENTRY, readWrittenControllerFeeds } from "./controller-feed";

const SESSION = "ses_controller";
const DIGEST = "a".repeat(64);
const OTHER_DIGEST = "b".repeat(64);

function written(data: unknown, extra: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    type: "custom",
    customType: CONTROLLER_FEED_WRITTEN_ENTRY,
    id: "entry-1",
    parentId: null,
    timestamp: "2026-12-31T00:00:00.000Z",
    data,
    ...extra,
  };
}

test("a written controller feed entry of the session is read, with fields outside its data ignored", () => {
  expect(
    readWrittenControllerFeeds(
      [
        written({ session_id: SESSION, digest: DIGEST }),
        written({ session_id: SESSION, digest: OTHER_DIGEST, note: "kept" }, { extra: true }),
      ],
      SESSION
    )
  ).toEqual(new Set([DIGEST, OTHER_DIGEST]));
});

test("a written controller feed entry of another session is skipped", () => {
  expect(
    readWrittenControllerFeeds([written({ session_id: "ses_other", digest: DIGEST })], SESSION)
  ).toEqual(new Set());
});

test("an entry that is not a custom entry is skipped, though it names the written feed type", () => {
  expect(
    readWrittenControllerFeeds(
      [
        written({ session_id: SESSION, digest: DIGEST }, { type: "message" }),
        written({ session_id: SESSION, digest: DIGEST }, { type: undefined }),
        {
          customType: CONTROLLER_FEED_WRITTEN_ENTRY,
          data: { session_id: SESSION, digest: DIGEST },
        },
        null,
        "envoy-controller-feed-written",
        [CONTROLLER_FEED_WRITTEN_ENTRY],
      ],
      SESSION
    )
  ).toEqual(new Set());
});

test("a custom entry of another type is skipped, though its data has a written feed's shape", () => {
  expect(
    readWrittenControllerFeeds(
      [
        written({ session_id: SESSION, digest: DIGEST }, { customType: "envoy-role-claim" }),
        written({ session_id: SESSION, digest: DIGEST }, { customType: undefined }),
      ],
      SESSION
    )
  ).toEqual(new Set());
});

test("a malformed written controller feed entry is skipped", () => {
  expect(
    readWrittenControllerFeeds(
      [
        written({ session_id: SESSION, digest: "A".repeat(64) }),
        written({ session_id: SESSION, digest: "a".repeat(63) }),
        written({ session_id: SESSION, digest: `${"a".repeat(64)}0` }),
        written({ session_id: SESSION }),
        written({ digest: DIGEST }),
        written({ session_id: 7, digest: DIGEST }),
        written(null),
        written(undefined),
        written([SESSION, DIGEST]),
        written(`${SESSION} ${DIGEST}`),
        { type: "custom", customType: CONTROLLER_FEED_WRITTEN_ENTRY },
      ],
      SESSION
    )
  ).toEqual(new Set());
});
