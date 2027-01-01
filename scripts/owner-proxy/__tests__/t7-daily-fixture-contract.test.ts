import { expect, test } from "bun:test";
import { withDailyLearningFixture } from "./fixtures/t7-daily-learning-native.ts";

const spec = "891ed017-ac56-4ae6-9b40-65f4da98dd6b";
const root = `/api/v1/artifacts/${spec}`;

test("daily learning reads a truncated comment at the comment's own microsecond cut", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const commentAt = "2026-12-29T23:03:00.200001Z";
    const text = "Keep a verified fallback. Restore it before switching traffic.";
    const event = {
      id: 14,
      at: "2026-12-29T23:03:00.200002Z",
      commentAt,
      type: "comment.answered" as const,
      text,
      excerpt: "Keep a verified fallback.",
    };
    await fixture.update({ events: [event], modelFault: "empty" });
    const result = await fixture.run();
    expect(result.exitCode, result.stderr).toBe(0);
    expect((await fixture.read()).modelInputs).toEqual([[text]]);
    expect((await fixture.read()).requests).toContainEqual({
      argv: [
        "dispatch",
        "api",
        "--path",
        `/api/v1/comments/331ed017-ac56-4ae6-9b40-000000000014?as_of=${encodeURIComponent(commentAt)}`,
      ],
    });
  });
});

test("daily learning applies the selected edit when ask reference counts change", async () => {
  await withDailyLearningFixture(async (fixture) => {
    expect((await fixture.run()).exitCode).toBe(0);
    await fixture.answer(["Edit 1"], "Apply the first edit.");
    await fixture.update({ changeAskMetadataOnRead: true });
    const resumed = await fixture.run("2026-12-31", "approved-editor");
    expect(resumed.exitCode, resumed.stderr).toBe(0);
    const state = await fixture.read();
    expect(state.calls.filter((call) => /^POST .*\/edits$/.test(call))).toHaveLength(1);
    expect(state.paragraphs).toEqual([
      "Restore from backup before switching traffic.",
      "Keep the last healthy replica.",
    ]);
  });
});

test.each(["404", "503"] as const)(
  "daily learning classifies required comment reads answered with HTTP %s",
  async (status) => {
    await withDailyLearningFixture(async (fixture) => {
      const commentAt = "2026-12-30T23:03:00.200001Z";
      const id = "331ed017-ac56-4ae6-9b40-000000000014";
      const path = `/api/v1/comments/${id}?as_of=${encodeURIComponent(commentAt)}`;
      const event = {
        id: 14,
        at: "2026-12-30T23:03:00.200002Z",
        commentAt,
        type: "comment.answered" as const,
        text: "Keep a verified fallback. Restore it before switching traffic.",
        excerpt: "Keep a verified fallback.",
      };
      await fixture.update({
        events: [event],
        modelFault: "empty",
        commentReadStatus: status === "404" ? 404 : 503,
      });
      const firstAt = "2026-12-30T23:45:00.000Z";
      const first = await fixture.run("2026-12-30", "first-read", firstAt);
      expect(first.exitCode, first.stderr).toBe(0);
      const outcomes = async () =>
        (await fixture.rows()).filter(({ verdict }) => verdict === "cannot_judge");
      const expected = { required_read: path, item: `dispatch://CASE-24/comment/${id}` };
      if (status === "404") {
        expect(await outcomes()).toEqual([expect.objectContaining(expected)]);
        expect(await fixture.rows()).toContainEqual(
          expect.objectContaining({ type: "learning_day", day: "2026-12-30", source_cursor: 14 })
        );
        const later = {
          id: 15,
          at: "2026-12-31T22:00:00Z",
          text: "Keep a second verified backup in the same project.",
        };
        await fixture.update({ events: [event, later] });
        const next = await fixture.run("2026-12-31", "later-decision", "2026-12-31T23:45:00Z");
        expect(next.exitCode, next.stderr).toBe(0);
        expect(await fixture.rows()).toContainEqual(
          expect.objectContaining({ type: "learning_day", day: "2026-12-31", source_cursor: 15 })
        );
        expect(await outcomes()).toEqual([expect.objectContaining(expected)]);
      } else {
        expect(await outcomes()).toEqual([]);
        expect(await fixture.reports()).toEqual([]);
        expect(
          (await fixture.rows()).some(({ source_cursor }) => source_cursor !== undefined)
        ).toBe(false);
        const lastAt = "2026-12-31T00:15:00.000Z";
        const retry = await fixture.run("2026-12-31", "last-read", lastAt);
        expect(retry.exitCode, retry.stderr).toBe(0);
        expect(await outcomes()).toEqual([
          expect.objectContaining({
            ...expected,
            first_failure_at: firstAt,
            last_failure_at: lastAt,
          }),
        ]);
        expect(await fixture.rows()).toContainEqual(
          expect.objectContaining({ type: "learning_day", day: "2026-12-31", source_cursor: 14 })
        );
      }
      const state = await fixture.read();
      expect(state.requests?.filter(({ argv }) => argv.at(-1) === path)).toHaveLength(
        status === "404" ? 1 : 2
      );
      expect(state.modelInputs ?? []).toEqual(
        status === "404" ? [["Keep a second verified backup in the same project."]] : []
      );
      expect(state.edits).toEqual([]);
      const notices = (await fixture.rows()).filter(
        ({ type, failure_type }) => type === "report" && failure_type === "cannot_judge"
      );
      expect(notices).toHaveLength(1);
    });
  }
);

test("daily fixture separates document metadata, numbered text and missing versions", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const version = {
      number: 2,
      markdown: "Read this text only through a text response.\n",
      created_at: "2026-12-29T23:00:00.000002Z",
    };
    await fixture.update({
      versions: [version],
      events: [
        { id: 12, at: "2026-12-29T23:00:00.000001Z", text: "Read the restore checks." },
        {
          id: 13,
          at: "2026-12-29T23:00:00.000003Z",
          text: "",
          type: "artifact.version",
          artifact: spec,
          version: 2,
        },
      ],
    });
    for (const [path, status, code] of [
      [`${root}/versions/0`, 400, "INVALID_VERSION"],
      [`${root}/versions/1e0`, 400, "INVALID_VERSION"],
      [`${root}/versions/3`, 404, "VERSION_NOT_FOUND"],
      ["/api/v1/search?q=restore", 404, "NOT_FOUND"],
      ["/api/v1/search/results?q=restore&project=A", 400, "INVALID_PROJECT"],
      ["/api/v1/search/results?q=restore&project=ABCDEFGHIJK", 400, "INVALID_PROJECT"],
      ["/api/v1/search/results?q=restore&number_project=A", 400, "INVALID_NUMBER_PROJECT"],
      ["/api/v1/issues/CASE-88/events?exclude_types=fixture.nonexistent", 400, "INVALID_QUERY"],
      ["/api/v1/issues/CASE-88/events?exclude_types=comment.created,", 400, "INVALID_QUERY"],
      ["/api/v2/events?offset=-1", 400, "INVALID_OFFSET"],
      ["/api/v2/events?limit=1001", 400, "INVALID_LIMIT"],
      ["/api/v2/events?extra=1", 400, "QUERY_KEY_UNKNOWN"],
    ] as const) {
      expect(await fixture.request(path)).toMatchObject({ status, body: { code } });
    }
    expect((await fixture.request("/api/v1/search/results?q=restore&project=CASE")).status).toBe(
      200
    );
    expect(
      (await fixture.request("/api/v1/issues/CASE-88/events?exclude_types=comment.created")).status
    ).toBe(200);
    const metadata = (await fixture.request(root)).body as { versions: unknown[] };
    expect(metadata.versions).toEqual([
      expect.objectContaining({ number: 1 }),
      expect.objectContaining({ number: 2, created_at: version.created_at, summary: null }),
    ]);
    for (const point of metadata.versions) {
      expect(point).not.toHaveProperty("markdown");
      expect(point).not.toHaveProperty("blocks");
    }
    const event = await fixture.request("/api/v2/events?sort=id&limit=1000&offset=1");
    expect(event).toMatchObject({
      status: 200,
      body: {
        total: null,
        limit: 1000,
        offset: 1,
        items: [{ id: 13, created_at: "2026-12-29T23:00:00.000003Z", notify: false }],
      },
    });
    const { items } = event.body as { items: { payload: { version: unknown } }[] };
    expect(items[0]?.payload.version).toEqual(metadata.versions[1]);
    const text = await fixture.request(`${root}/versions/2`);
    expect(text).toMatchObject({ status: 200, body: version });
    expect(text.body).not.toHaveProperty("blocks");
  });
});

test("daily fixture expires transport keys and retains the ask's logical marker", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const path = "/api/v1/issues/CASE-88/asks";
    const key = `owner-proxy:${"a".repeat(64)}`;
    const logical = `owner-proxy:${"b".repeat(64)}`;
    for (const [summary, code] of [
      [" ", "SUMMARY_INPUT"],
      ["🌕".repeat(501), "CAP_EXCEEDED"],
    ]) {
      const rejected = await fixture.request(`${root}/approval-requests`, {
        key,
        body: { summary },
      });
      expect(rejected).toMatchObject({
        status: 400,
        exitCode: 1,
        body: { status: "refused", code },
      });
    }
    const body = {
      asked_of: "owner@example.test",
      question: `Which wording do you approve?\n\nOwner proxy request key: ${logical}`,
      options: [{ label: "Edit 1", description: "Check the restore before switching traffic." }],
      multiple: true,
    };
    expect(await fixture.request(path, { key, body: { ...body, question: "" } })).toMatchObject({
      status: 400,
      exitCode: 1,
      body: { status: "refused", code: "INVALID_ASK" },
    });
    for (const invalid of [
      { ...body, question: "🌕".repeat(501) },
      { ...body, options: Array.from({ length: 9 }, (_, i) => ({ label: `Edit ${i + 1}` })) },
      { ...body, options: [{ label: "Edit 1", description: "🌕".repeat(16_000) }] },
    ]) {
      expect(await fixture.request(path, { key, body: invalid })).toMatchObject({
        status: 400,
        exitCode: 1,
        body: { status: "refused", code: "CAP_EXCEEDED" },
      });
    }
    expect(await fixture.request(path, { key, body })).toMatchObject({
      status: 201,
      exitCode: 0,
      body: { status: "created", receipt: { question: body.question } },
    });
    expect(await fixture.request(path, { key, body })).toMatchObject({
      status: 201,
      exitCode: 0,
      body: { status: "replayed" },
    });
    expect((await fixture.read()).asks).toHaveLength(1);
    await fixture.update({ keysExpired: true, faults: ["refused"] });
    expect(await fixture.request(path, { key, body })).toMatchObject({
      status: 409,
      exitCode: 1,
      body: { status: "refused", code: "ISSUE_CLOSED" },
    });
    expect(await fixture.request(path, { key, body })).toMatchObject({
      status: 201,
      exitCode: 0,
      body: { status: "created", receipt: { question: body.question } },
    });
    expect((await fixture.read()).asks).toHaveLength(2);
  });
});
