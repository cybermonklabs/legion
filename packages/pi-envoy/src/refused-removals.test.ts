import { expect, test } from "bun:test";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  forgetRefusedRemovals,
  readRefusedRemovals,
  recordRefusedRemovals,
} from "./refused-removals";

const root = temporaryDirectory("refused-removals");

test("a removal refused while a resume settled the earlier ones outlives that settlement", () => {
  const env = { DISPATCH_STATE_DIR: root };
  recordRefusedRemovals(env, "ses_origin", {
    topics: ["notifications.team.first"],
    shortKeys: [],
  });
  const read = readRefusedRemovals(env, "ses_origin");
  recordRefusedRemovals(env, "ses_origin", {
    topics: ["notifications.team.second"],
    shortKeys: ["team.second"],
  });
  if (read === undefined) throw new Error("the first refusal was not recorded");
  forgetRefusedRemovals(env, "ses_origin", read);

  expect({
    settled: { topics: read.topics, shortKeys: read.shortKeys },
    left: readRefusedRemovals(env, "ses_origin"),
    other: readRefusedRemovals(env, "ses_other"),
  }).toEqual({
    settled: { topics: ["notifications.team.first"], shortKeys: [] },
    left: expect.objectContaining({
      topics: ["notifications.team.second"],
      shortKeys: ["team.second"],
    }),
    other: undefined,
  });
});

test("restored refusal records preserve saved ownership separately from refused-only topics", () => {
  const env = { DISPATCH_STATE_DIR: root };
  const session = "ses_restored";
  recordRefusedRemovals(env, session, {
    topics: ["notifications.team.away"],
    shortKeys: ["team.away"],
  });
  recordRefusedRemovals(env, session, {
    topics: ["notifications.team.owned", "notifications.team.opening"],
    shortKeys: ["team.owned"],
    restoredTopics: ["notifications.team.owned", "notifications.team.opening"],
    ownedTopics: ["notifications.team.owned"],
  });
  const read = readRefusedRemovals(env, session);
  if (read === undefined) throw new Error("the restored refusal was not recorded");
  expect({
    topics: [...read.topics].sort(),
    shortKeys: [...read.shortKeys].sort(),
    restoredTopics: read.restoredTopics,
    ownedTopics: read.ownedTopics,
  }).toEqual({
    topics: ["notifications.team.away", "notifications.team.opening", "notifications.team.owned"],
    shortKeys: ["team.away", "team.owned"],
    restoredTopics: ["notifications.team.owned", "notifications.team.opening"],
    ownedTopics: ["notifications.team.owned"],
  });
  recordRefusedRemovals(env, session, {
    topics: ["notifications.team.later"],
    shortKeys: [],
  });
  forgetRefusedRemovals(env, session, read);
  expect(readRefusedRemovals(env, session)).toEqual(
    expect.objectContaining({ topics: ["notifications.team.later"], shortKeys: [] })
  );
});
