import { normalizeSubscriptionTopic, topicForms } from "@legion/contracts";
import { lazySchema } from "@legion/contracts/lazy-schema";
import type { RecordView } from "@legion/envoy-client/host/records";
import { type SavedFollows, savedFollows } from "@legion/envoy-client/host/saved-follows";
import { unlistedWishes } from "@legion/envoy-client/host/session-mail-news";
import { lastCustomEntry } from "@legion/pi-shared/custom-entry";
import { z } from "zod";

export const BORROWED_FOLLOWS_ENTRY = "envoy-borrowed-follows";

const BorrowedFollowsSchema = /* @__PURE__ */ lazySchema("BorrowedFollowsSchema", () =>
  z.object({
    sessionID: z.string(),
    bySubagents: z.array(z.string()),
    byRole: z.array(z.string()),
  })
);

export type BorrowedFollows = Omit<z.infer<typeof BorrowedFollowsSchema>, "sessionID">;

export const NOTHING_BORROWED: BorrowedFollows = { bySubagents: [], byRole: [] };

export function borrowedFollows(entries: readonly unknown[], sessionID: string): BorrowedFollows {
  const newest = lastCustomEntry(entries, BORROWED_FOLLOWS_ENTRY, (data) => {
    const read = BorrowedFollowsSchema.safeParse(data);
    if (!read.success || read.data.sessionID !== sessionID) return undefined;
    const { bySubagents, byRole } = read.data;
    return { bySubagents, byRole };
  });
  return newest ?? NOTHING_BORROWED;
}

export function withoutFollowed(
  { bySubagents, byRole }: BorrowedFollows,
  followed: readonly string[]
): BorrowedFollows {
  const own = new Set(followed.flatMap(formsOf));
  const isBorrowed = (topic: string): boolean => !formsOf(topic).some((form) => own.has(form));
  return { bySubagents: bySubagents.filter(isBorrowed), byRole: byRole.filter(isBorrowed) };
}

const formsOf = (topic: string): readonly string[] => topicForms(normalizeSubscriptionTopic(topic));

export function ownFollows(
  saved: SavedFollows,
  { bySubagents, byRole }: BorrowedFollows
): SavedFollows {
  const { state } = saved;
  if (state === undefined) return saved;
  const borrowed = new Set([...bySubagents, ...byRole]);
  if (!state.topics.some((topic) => borrowed.has(topic))) return saved;
  const ended = bySubagents.filter((topic) => state.topics.includes(topic));
  return {
    ...saved,
    state: {
      ...state,
      topics: state.topics.filter((topic) => !borrowed.has(topic)),
      ...(ended.length === 0 ? {} : { unfollowed: [...(state.unfollowed ?? []), ...ended] }),
    },
  };
}

export function unlistedFollows(
  view: RecordView,
  borrowed: BorrowedFollows
): SavedFollows["state"] {
  const { follow, unfollow } = unlistedWishes(view);
  if (follow.length + unfollow.length === 0) return undefined;
  const saved = savedFollows(view);
  const state = { topics: [...follow], asked: [...saved.asked], unfollowed: [...unfollow] };
  return ownFollows({ ...saved, state }, borrowed).state;
}
