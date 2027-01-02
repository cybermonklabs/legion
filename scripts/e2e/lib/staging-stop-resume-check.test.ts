import { describe, expect, test } from "bun:test";
import {
  type DispatchEvent,
  type DispatchEventPage,
  verifyStagingMoves,
} from "./staging-stop-resume-check";

const subject = {
  store: "staging-store",
  project: "TOUR",
  issue: "TOUR-8",
  user: "enrolled-person@example.org",
  baselineSequence: 4,
  startedAt: "2026-01-01T00:00:00Z",
  endedAt: "2026-01-01T00:30:00Z",
};

function page(after: number, body: DispatchEvent[]): DispatchEventPage {
  return {
    store: subject.store,
    request: {
      method: "GET",
      path: `/api/v2/issues/${subject.issue}/events`,
      query: { after, limit: 2 },
    },
    response: { status: 200, body: { items: body, total: body.length } },
  };
}

function captures(): DispatchEventPage[] {
  const actor = { kind: "user", id: subject.user, proven: true };
  const events = ["backlog", "todo"].map((status, offset) => ({
    id: 321 + offset * 74,
    issue_key: subject.issue,
    project: subject.project,
    seq: 5 + offset * 2,
    type: "issue.updated",
    actor: { ...actor },
    created_at: `2026-01-01T00:${10 + offset * 10}:00Z`,
    payload: { changed: ["status"], status },
  }));
  return [
    page(4, [
      events[0],
      {
        id: 350,
        issue_key: subject.issue,
        project: subject.project,
        seq: 6,
        type: "comment.created",
        actor,
        created_at: "2026-01-01T00:15:00Z",
        payload: {},
      },
    ]),
    page(6, [events[1]]),
  ];
}

describe("staging move event captures", () => {
  test("identifies both original committed events across intervening activity", () => {
    expect(verifyStagingMoves(subject, captures())).toEqual({ backlog: 5, todo: 7 });
  });

  const faults: Record<string, (event: DispatchEvent) => DispatchEvent> = {
    "another project": (event) => ({ ...event, project: "DEMO" }),
    "another issue": (event) => ({ ...event, issue_key: "TOUR-9" }),
    "an event before this run": (event) => ({ ...event, created_at: "2025-12-31T23:59:59Z" }),
    "a prior event sequence": (event) => ({ ...event, seq: 4 }),
    "a proved session owned by the enrolled person": (event) => ({
      ...event,
      actor: { ...event.actor, kind: "session" },
    }),
    "a user with an acting session": (event) => ({
      ...event,
      actor: { ...event.actor, act: { session: "session-on-behalf" } },
    }),
    "a test-supplied user": (event) => ({
      ...event,
      actor: { ...event.actor, id: "fixture@example.org" },
    }),
    "an unproved user": (event) => ({ ...event, actor: { ...event.actor, proven: false } }),
    "an unchanged status": (event) => ({
      ...event,
      payload: { ...event.payload, changed: ["title"] },
    }),
    "a different transition": (event) => ({
      ...event,
      payload: { ...event.payload, status: "icebox" },
    }),
  };
  for (const [name, change] of Object.entries(faults)) {
    test(`refuses ${name} in either move`, () => {
      for (const [page, row] of [
        [0, 0],
        [1, 0],
      ]) {
        const pages = captures();
        pages[page].response.body.items[row] = change(pages[page].response.body.items[row]);
        expect(() => verifyStagingMoves(subject, pages)).toThrow();
      }
    });
  }

  test("refuses missing, stale and repeated pages and records", () => {
    const [backlog, todo] = captures();
    for (const pages of [[], [backlog], [todo], [backlog, backlog, todo]]) {
      expect(() => verifyStagingMoves(subject, pages)).toThrow();
    }
    expect(() =>
      verifyStagingMoves(subject, [backlog, { ...todo, store: "another-store" }])
    ).toThrow("store");
    const skipped = page(5, todo.response.body.items);
    expect(() =>
      verifyStagingMoves(subject, [page(4, backlog.response.body.items.slice(0, 1)), skipped])
    ).toThrow("Event pages");
    expect(() =>
      verifyStagingMoves(subject, [
        page(4, [backlog.response.body.items[0], { ...todo.response.body.items[0] }]),
        page(7, []),
      ])
    ).toThrow("contiguous");
    todo.response.body.items[0].id = backlog.response.body.items[0].id;
    expect(() => verifyStagingMoves(subject, [backlog, todo])).toThrow("ID");
  });

  test("refuses a bare list and another route even with both status events", () => {
    const pages = captures();
    pages[0].request.path = `/api/v2/artifacts/${subject.issue}/events`;
    expect(() => verifyStagingMoves(subject, pages)).toThrow("event route");
    Reflect.set(pages[0].response, "body", pages[0].response.body.items);
    pages[0].request.path = `/api/v2/issues/${subject.issue}/events`;
    expect(() => verifyStagingMoves(subject, pages)).toThrow("event response");
  });

  test("refuses a page that holds fewer events than its total, and takes one that grew after the count", () => {
    const pages = captures();
    pages[1].response.body.total = 2;
    expect(() => verifyStagingMoves(subject, pages)).toThrow("event response");
    Reflect.deleteProperty(pages[1].response.body, "total");
    expect(() => verifyStagingMoves(subject, pages)).toThrow("event response");
    pages[1].response.body.total = 0;
    expect(verifyStagingMoves(subject, pages)).toEqual({ backlog: 5, todo: 7 });
  });

  test("refuses a filtered request and an HTTP failure carrying event-shaped data", () => {
    const pages = captures();
    Reflect.set(pages[0].request.query, "exclude_types", "issue.updated");
    expect(() => verifyStagingMoves(subject, pages)).toThrow("event route");
    Reflect.deleteProperty(pages[0].request.query, "exclude_types");
    pages[0].response.status = 403;
    expect(() => verifyStagingMoves(subject, pages)).toThrow("event response");
  });

  test("requires the terminal empty response when the final page filled the limit", () => {
    const pages = captures();
    pages[1].response.body.items.push({
      ...pages[1].response.body.items[0],
      id: 400,
      seq: 8,
      type: "comment.created",
      payload: {},
    });
    pages[1].response.body.total = 2;
    expect(() => verifyStagingMoves(subject, pages)).toThrow("Event pages");
    expect(verifyStagingMoves(subject, [...pages, page(8, [])])).toEqual({ backlog: 5, todo: 7 });
  });

  test("rejects event times reversed within the same millisecond", () => {
    const pages = captures();
    pages[0].response.body.items[0].created_at = "2026-01-01T00:10:00.000200Z";
    pages[0].response.body.items[1].created_at = "2026-01-01T01:10:00.000300+01:00";
    expect(verifyStagingMoves(subject, pages)).toEqual({ backlog: 5, todo: 7 });
    pages[0].response.body.items[1].created_at = "2026-01-01T01:10:00.000100+01:00";
    expect(() => verifyStagingMoves(subject, pages)).toThrow("observation window");
  });
});
