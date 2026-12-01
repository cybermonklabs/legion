import { describe, expect, test } from "bun:test";
import type { CreateArtifactInput, EditArtifactInput } from "@legion/contracts";
import { DispatchServiceError } from "@legion/envoy-client/dispatch-http";
import { userTextMessage } from "@legion/pi-shared/context-request";
import { CONTROLLER_REQUEST_ENTRY, capturedRequest } from "@legion/pi-shared/controller-requests";
import {
  type ListSync,
  openItems,
  REQUEST_LIST_HEADER,
  REQUEST_LIST_NAME,
  REQUEST_LIST_SLUG,
  RESTORED_ENTRY,
  RESTORED_MARKER,
  type RequestListClient,
  type RestoreMemory,
  requestItem,
  restorationText,
  restoreRequestList,
  syncRequestList,
  WRITTEN_ENTRY,
} from "./controller-request-list";

const PROJECT = "ACME";
const ACTOR = { kind: "session", id: "ses_controller" } as const;

const raise = capturedRequest({
  key: "dispatch:message:m-1",
  link: "dispatch://ACME-7/message/m-1",
  origin: "dispatch",
  person: "user:alice",
  at: "2026-11-29T16:00:00.000Z",
  text: "Raise ACME-7 to P1.\n\nIt blocks the release.",
});
const pause = capturedRequest({
  key: "slack:T1/C1/1.2",
  link: "slack:T1/C1/1.2",
  origin: "slack",
  person: "slack:U1",
  at: "2026-11-29T16:05:00.000Z",
  text: "Pause BET until Monday. ```not a fence end```",
});

/** A Dispatch holding one project's request list in memory, recording each call. */
interface FakeDispatch {
  readonly client: RequestListClient;
  readonly calls: string[];
  readonly keys: string[];
  /** The list's text as Dispatch holds it, or undefined while it holds none. */
  markdown(): string | undefined;
  /** Another writer's edit of the list, the controller's own `dispatch doc-edit` among them. */
  replace(markdown: string): void;
  /** Every read of the list fails with `error` from now on; undefined ends that. */
  failReadsWith(error: Error | undefined): void;
}

function fakeDispatch(initial?: string): FakeDispatch {
  let held: { id: string; markdown: string } | undefined =
    initial === undefined ? undefined : { id: "doc-1", markdown: initial };
  const calls: string[] = [];
  const keys: string[] = [];
  let failReads: Error | undefined;
  const document = (id: string) => {
    if (held === undefined || held.id !== id) throw new Error("no such document");
    return held;
  };
  return {
    calls,
    keys,
    markdown: () => held?.markdown,
    replace: (markdown) => {
      if (held !== undefined) held.markdown = markdown;
    },
    failReadsWith: (error) => {
      failReads = error;
    },
    client: {
      async getProjectArtifact(project: string, slug: string) {
        calls.push(`get ${project}/${slug}`);
        if (failReads !== undefined) throw failReads;
        if (held === undefined || slug !== REQUEST_LIST_SLUG) {
          throw new DispatchServiceError("NOT_FOUND", 404, "no artifact");
        }
        return { id: held.id };
      },
      async projectArtifact(project: string, input: CreateArtifactInput, key: string) {
        calls.push(`create ${project}/${input.name}`);
        keys.push(key);
        held = { id: "doc-new", markdown: String(input.content) };
        return { artifact: { id: held.id } };
      },
      async docRead(id: string) {
        calls.push(`read ${id}`);
        return { markdown: document(id).markdown };
      },
      async docEdit(id: string, input: EditArtifactInput, key: string) {
        calls.push(`edit ${id}`);
        keys.push(key);
        const doc = document(id);
        if (input.ops == null) throw new Error("expected document edit operations");
        for (const op of input.ops) {
          if (op.op === "insert") doc.markdown = `${doc.markdown.trimEnd()}\n\n${op.markdown}\n`;
        }
        return {};
      },
    },
  };
}

function custom(customType: string, data: unknown) {
  return { type: "custom", customType, data, id: `e-${customType}`, parentId: null };
}

function messageEntry(message: { readonly role: string; readonly timestamp: number }) {
  return { type: "message", id: `m-${message.timestamp}`, parentId: null, message };
}

/** The custom entries of `branch` of `customType`. */
function entriesOf(branch: readonly unknown[], customType: string): unknown[] {
  return branch.filter(
    (entry) =>
      typeof entry === "object" &&
      entry !== null &&
      "customType" in entry &&
      entry.customType === customType
  );
}

describe("the request list's items", () => {
  test("an open item names the request, where its words are, who sent them, how and when, and holds the words", () => {
    expect(requestItem(raise)).toBe(
      [
        `- [ ] ${raise.id} · dispatch://ACME-7/message/m-1 · from user:alice via dispatch · 2026-11-29T16:00:00.000Z`,
        "  ```text",
        "  Raise ACME-7 to P1.",
        "",
        "  It blocks the release.",
        "  ```",
      ].join("\n")
    );
    // A person's backticks never end the fence their words are in.
    expect(requestItem(pause)).toContain("  ````text");
  });

  test("open items are read with their lines, and closed items and other text are not", () => {
    const list = [
      REQUEST_LIST_HEADER,
      requestItem(raise),
      "  next: asked the architect of ACME-7",
      "",
      "- [x] R-00000000 · link · from user:bob via dispatch · 2026-11-28T00:00:00.000Z",
      "  outcome: done, ACME-3 moved to todo",
      requestItem(pause),
      "",
    ].join("\n");
    expect(openItems(list)).toEqual([
      `${requestItem(raise)}\n  next: asked the architect of ACME-7`,
      requestItem(pause),
    ]);
    expect(openItems(REQUEST_LIST_HEADER)).toEqual([]);
  });
});

describe("a sync of the request list", () => {
  test("creates the project's list once, then appends each request it lacks under the request's own key", async () => {
    const dispatch = fakeDispatch();
    const sync = await syncRequestList(dispatch.client, PROJECT, ACTOR, [raise, pause]);
    expect(sync.kind).toBe("read");
    expect(sync.written).toEqual([raise.id, pause.id]);
    expect(dispatch.calls).toEqual([
      `get ACME/${REQUEST_LIST_SLUG}`,
      `create ACME/${REQUEST_LIST_NAME}`,
      "read doc-new",
      "edit doc-new",
      "edit doc-new",
    ]);
    expect(openItems(dispatch.markdown() ?? "")).toEqual([requestItem(raise), requestItem(pause)]);
    // The second sync of the same requests writes nothing: the list names both.
    const again = await syncRequestList(dispatch.client, PROJECT, ACTOR, [raise, pause]);
    expect(again.written).toEqual([raise.id, pause.id]);
    expect(dispatch.calls.filter((call) => call.startsWith("edit"))).toHaveLength(2);
    expect(new Set(dispatch.keys).size).toBe(3);
  });

  test("a read that fails is a failed sync with its reason, never an empty list", async () => {
    const dispatch = fakeDispatch(REQUEST_LIST_HEADER);
    dispatch.failReadsWith(new Error("connect ECONNREFUSED"));
    const sync = await syncRequestList(dispatch.client, PROJECT, ACTOR, [raise]);
    expect(sync).toEqual({
      kind: "failed",
      reason: "connect ECONNREFUSED",
      refused: false,
      written: [],
    });
    const text = restorationText(PROJECT, sync, [raise]);
    expect(text).toContain("could not be read: connect ECONNREFUSED");
    expect(text).toContain("A failed read is not an empty list");
    expect(text).toContain(requestItem(raise));
    expect(text).not.toContain("holds no open item");
  });
});

describe("the restoration of the request list in a model request", () => {
  const user = (timestamp: number) => ({
    role: "user",
    timestamp,
    content: [{ type: "text", text: `turn ${timestamp}` }],
  });
  const assistant = (timestamp: number) => ({
    role: "assistant",
    timestamp,
    content: [{ type: "text", text: "ok" }],
  });

  /** The restoration message of `dispatch`'s list as it holds it now. */
  const restorationOf = (dispatch: FakeDispatch) =>
    userTextMessage(
      restorationText(
        PROJECT,
        { kind: "read", markdown: dispatch.markdown() ?? "", written: [] },
        []
      )
    );

  /** A session whose branch holds `messages` and the custom entries its requests record, with
   *  nothing in memory, as a process holds it at its start; `branch` is the transcript a resumed
   *  process reads back. */
  function session(
    dispatch: FakeDispatch,
    messages: readonly { role: string; timestamp: number }[],
    branch: unknown[] = messages.map(messageEntry)
  ) {
    const memory: RestoreMemory = { text: undefined, due: true };
    const restore = (
      sent: readonly unknown[],
      options: { readonly readAgain?: boolean; readonly compacting?: boolean } = {}
    ) => {
      // The host marks the list due at each process start, session change and run start.
      if (options.readAgain === true) memory.due = true;
      return restoreRequestList(
        {
          messages: sent,
          branch,
          compacting: options.compacting ?? false,
          sync: (pending) => syncRequestList(dispatch.client, PROJECT, ACTOR, pending),
          record: (customType, data) => branch.push(custom(customType, data)),
          project: PROJECT,
        },
        memory
      );
    };
    return { branch, restore };
  }

  test("the first request carries the open items after its last message, and the request after it rebuilds them in place", async () => {
    const dispatch = fakeDispatch([REQUEST_LIST_HEADER, requestItem(raise)].join("\n"));
    const s = session(dispatch, [user(1)]);
    const sent = await s.restore([user(1)], { readAgain: true });
    expect(sent).toEqual([user(1), restorationOf(dispatch)]);
    expect(JSON.stringify(sent)).toContain(raise.id);

    s.branch.push(messageEntry(assistant(2)), messageEntry(user(3)));
    const calls = dispatch.calls.length;
    expect(await s.restore([user(1), assistant(2), user(3)])).toEqual([
      user(1),
      restorationOf(dispatch),
      assistant(2),
      user(3),
    ]);
    // Nothing changed and nothing was due, so the list was not read again.
    expect(dispatch.calls).toHaveLength(calls);
    expect(entriesOf(s.branch, RESTORED_ENTRY)).toHaveLength(1);
  });

  // A request a person sent just before the process ended is in the transcript and in no list. The
  // process that resumes the session, with nothing in memory, writes it to the list and shows it at
  // its first request. The control is the list before that request, which does not name it.
  test("a resumed process writes the request its predecessor recorded and shows it at its first request", async () => {
    const dispatch = fakeDispatch([REQUEST_LIST_HEADER, requestItem(pause)].join("\n"));
    const ended = session(dispatch, [user(1)]);
    await ended.restore([user(1)], { readAgain: true });
    ended.branch.push(custom(CONTROLLER_REQUEST_ENTRY, raise), messageEntry(user(2)));
    expect(dispatch.markdown()).not.toContain(raise.id);

    const resumed = session(dispatch, [], ended.branch);
    const sent = await resumed.restore([user(1), user(2)]);
    expect(openItems(dispatch.markdown() ?? "")).toEqual([requestItem(pause), requestItem(raise)]);
    expect(sent?.at(-1)).toEqual(restorationOf(dispatch));
    expect(JSON.stringify(sent?.at(-1))).toContain(raise.id);
    expect(entriesOf(resumed.branch, WRITTEN_ENTRY)).toEqual([
      custom(WRITTEN_ENTRY, { id: raise.id }),
    ]);
  });

  test("after a compaction summarized the message its record names, the next request carries the open items again", async () => {
    const dispatch = fakeDispatch([REQUEST_LIST_HEADER, requestItem(raise)].join("\n"));
    const s = session(dispatch, [user(1)]);
    await s.restore([user(1)], { readAgain: true });
    // The compaction kept a summary and a later message; the message the restoration followed is
    // gone from the request.
    const summary = { role: "compactionSummary", timestamp: 5, summary: "earlier work" };
    s.branch.push(messageEntry(assistant(6)));
    const compacted = [summary, assistant(6)];
    // Negative control: the compacted request alone holds no open item.
    expect(JSON.stringify(compacted)).not.toContain(raise.id);
    const sent = await s.restore(compacted);
    expect(sent).toEqual([...compacted, restorationOf(dispatch)]);
  });

  test("a person's request the session recorded is written to the list before the request, and shown", async () => {
    const dispatch = fakeDispatch(REQUEST_LIST_HEADER);
    const s = session(dispatch, [user(1)]);
    s.branch.push(custom(CONTROLLER_REQUEST_ENTRY, raise));
    const sent = await s.restore([user(1)]);
    expect(openItems(dispatch.markdown() ?? "")).toEqual([requestItem(raise)]);
    expect(JSON.stringify(sent?.at(-1))).toContain(raise.id);
    expect(entriesOf(s.branch, WRITTEN_ENTRY)).toEqual([custom(WRITTEN_ENTRY, { id: raise.id })]);
    // The request is written once: the next request finds it recorded and appends nothing.
    await s.restore([user(1)], { readAgain: true });
    expect(dispatch.calls.filter((call) => call.startsWith("edit"))).toHaveLength(1);
  });

  test("a list that changed adds a new message after the last one; an item closed with its outcome leaves it", async () => {
    const dispatch = fakeDispatch(
      [REQUEST_LIST_HEADER, requestItem(raise), requestItem(pause)].join("\n")
    );
    const s = session(dispatch, [user(1)]);
    await s.restore([user(1)], { readAgain: true });
    // The controller closes the first item with its outcome (its own `dispatch doc-edit`).
    dispatch.replace(
      `${(dispatch.markdown() ?? "").replace(`- [ ] ${raise.id}`, `- [x] ${raise.id}`)}\n  outcome: done`
    );
    s.branch.push(messageEntry(assistant(2)));
    const later = await s.restore([user(1), assistant(2)], { readAgain: true });
    expect(later).toHaveLength(4);
    const newest = JSON.stringify(later?.at(-1));
    expect(newest).not.toContain(raise.id);
    expect(newest).toContain(pause.id);
    expect(entriesOf(s.branch, RESTORED_ENTRY)).toHaveLength(2);
  });

  test("a side turn, a cut conversion and a request while compacting carry nothing and read nothing", async () => {
    const dispatch = fakeDispatch(REQUEST_LIST_HEADER);
    const s = session(dispatch, [user(1), assistant(2)]);
    expect(await s.restore([user(1)])).toBeUndefined();
    expect(await s.restore([user(1), assistant(2)], { compacting: true })).toBeUndefined();
    const side = [
      user(1),
      {
        role: "developer",
        attribution: "agent",
        content: [
          {
            type: "text",
            text: "Ephemeral side-channel turn; reuses current conversation context.",
          },
        ],
      },
      { role: "user", attribution: "agent", content: [{ type: "text", text: "a question" }] },
    ];
    expect(await s.restore(side)).toBeUndefined();
    expect(dispatch.calls).toEqual([]);
  });

  test("a read that failed is shown as failed, and the next request reads the list again", async () => {
    const dispatch = fakeDispatch([REQUEST_LIST_HEADER, requestItem(raise)].join("\n"));
    dispatch.failReadsWith(new Error("Dispatch did not answer"));
    const s = session(dispatch, [user(1)]);
    const failed = await s.restore([user(1)]);
    expect(JSON.stringify(failed?.at(-1))).toContain("could not be read: Dispatch did not answer");
    expect(JSON.stringify(failed?.at(-1))).not.toContain(raise.id);
    dispatch.failReadsWith(undefined);
    s.branch.push(messageEntry(assistant(2)));
    const read = await s.restore([user(1), assistant(2)]);
    expect(JSON.stringify(read?.at(-1))).toContain(raise.id);
  });

  test("a message another handler added for the request alone anchors nothing, and the restoration is rebuilt after it", async () => {
    const dispatch = fakeDispatch([REQUEST_LIST_HEADER, requestItem(raise)].join("\n"));
    const s = session(dispatch, [user(1)]);
    const answers = userTextMessage("[Dispatch: what people wrote to this session]");
    const first = await s.restore([user(1), answers]);
    expect(first).toEqual([user(1), answers, restorationOf(dispatch)]);
    s.branch.push(messageEntry(assistant(2)));
    expect(await s.restore([user(1), answers, assistant(2)])).toEqual([
      user(1),
      answers,
      restorationOf(dispatch),
      assistant(2),
    ]);
  });

  test("its text names no time, so two reads of one list are one message", () => {
    const sync: ListSync = { kind: "read", markdown: REQUEST_LIST_HEADER, written: [] };
    expect(restorationText(PROJECT, sync, [])).toStartWith(RESTORED_MARKER);
    expect(restorationText(PROJECT, sync, [])).toContain("It holds no open item.");
    expect(restorationText(PROJECT, sync, [])).toBe(restorationText(PROJECT, sync, []));
  });
});
