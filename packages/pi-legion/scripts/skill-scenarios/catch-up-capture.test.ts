import { expect, test } from "bun:test";
import {
  DISPATCH_DOCUMENT_RETIRED_HEADER,
  DISPATCH_DOCUMENT_RETIRED_VALUE,
} from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { caseMoment, type PresentRead, PresentReadFailure } from "./catch-up-capture";
import { presentRead } from "./dispatch-capture";

const issue = "DEMO-21";
const owner = "/api/v1/issues/DEMO-21";
const issueMetadata = `${owner}?referenced_by_count=none&versions=latest`;
const requested = "requested-slug";
const namesake = "namesake";
const artifactId = "8da35b1d-077e-44c2-ba56-181940fdce65";
const versionPath = "/api/v1/artifacts/8da35b1d-077e-44c2-ba56-181940fdce65/versions/2";
const writtenAt = "2026-01-01T00:00:00.000010Z";
const row = {
  id: artifactId,
  issue_key: issue,
  project: "DEMO",
  name: requested,
  slug: namesake,
  kind: "doc",
  versions: [{ number: 2, created_at: writtenAt }],
};

const home = temporaryDirectory("catch-up-capture");

const storedVersion = () =>
  Response.json({ number: 2, created_at: writtenAt, markdown: "# The namesake" });

async function withDispatch(
  check: (present: PresentRead, seen: string[]) => Promise<void>,
  {
    state = "live",
    version = storedVersion,
  }: {
    state?: "live" | "retired" | "deleted" | "file" | "unavailable";
    version?: () => Response;
  } = {}
) {
  const token = fixtureSecret("catchup");
  const seen: string[] = [];
  const artifact = {
    ...row,
    ...(state === "file" ? { kind: "file", name: "file.bin" } : {}),
    ...(state === "deleted" ? { deleted_at: "2026-02-01T00:00:00Z" } : {}),
  };
  const deleted = () =>
    Response.json({ code: "ARTIFACT_DELETED", error: "artifact is deleted" }, { status: 410 });
  const server = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      const route = `${url.pathname}${url.search}`;
      seen.push(`${request.method} ${route}`);
      if (request.headers.get("Authorization") !== `Bearer ${token}`) {
        return Response.json({ code: "UNAUTHORIZED", error: "wrong credential" }, { status: 401 });
      }
      if (route === issueMetadata) {
        if (state === "unavailable") return new Response(null, { status: 503 });
        const artifacts = state === "retired" || state === "deleted" ? [] : [artifact];
        return Response.json({ key: issue, artifacts });
      }
      if (
        route === `${owner}/artifacts/${requested}` ||
        route === `${owner}/artifacts/${namesake}`
      ) {
        if (state === "deleted") return deleted();
        return Response.json(artifact, {
          headers:
            state === "retired"
              ? { [DISPATCH_DOCUMENT_RETIRED_HEADER]: DISPATCH_DOCUMENT_RETIRED_VALUE }
              : undefined,
        });
      }
      if (route === `${owner}/artifacts?include_deleted=true`) return Response.json([artifact]);
      if (route === `/api/v1/artifacts/${artifactId}` && state === "deleted") return deleted();
      if (
        route === versionPath ||
        route === `${owner}/artifacts/${requested}/versions/2` ||
        route === `${owner}/artifacts/${namesake}/versions/2`
      ) {
        return state === "deleted" ? deleted() : version();
      }
      return Response.json({ code: "ARTIFACT_NOT_FOUND", error: "not found" }, { status: 404 });
    },
  });
  try {
    const env = {
      HOME: home,
      DISPATCH_URL: server.url.origin,
      DISPATCH_TOKEN: token,
      SKILL_REBUILD_AS_OF: "query",
    };
    await check((route) => presentRead(env, route), seen);
  } finally {
    server.stop(true);
  }
}

test("an absent act slug is refused without reading the namesake's version", async () => {
  await withDispatch(async (present, seen) => {
    const result: unknown = await caseMoment(
      [{ issue, document: requested, version: 2 }],
      present
    ).catch((error: unknown) => error);
    expect(result).toBeInstanceOf(PresentReadFailure);
    expect({ result, seen }).toEqual({
      result: expect.objectContaining({
        route: `${owner}/artifacts?include_deleted=true`,
        reason: expect.stringContaining('document "requested-slug" not found by slug'),
      }),
      seen: [
        `GET ${issueMetadata}`,
        `GET ${owner}/artifacts/requested-slug`,
        `GET ${owner}/artifacts?include_deleted=true`,
      ],
    });
  });
});

test("an exact act slug reads version 2 by ID and keeps the same moment", async () => {
  await withDispatch(async (present, seen) => {
    const act = { issue, document: namesake, version: 2 };
    expect({ result: await caseMoment([act], present), seen }).toEqual({
      result: { act: { ...act, writtenAt }, moment: "2026-01-01T00:00:00.000009Z" },
      seen: [`GET ${issueMetadata}`, `GET ${versionPath}`],
    });
  });
});

test("an exact retired slug still supplies a moment from its retained version", async () => {
  await withDispatch(
    async (present, seen) => {
      const act = { issue, document: namesake, version: 2 };
      expect({ result: await caseMoment([act], present), seen }).toEqual({
        result: { act: { ...act, writtenAt }, moment: "2026-01-01T00:00:00.000009Z" },
        seen: [`GET ${issueMetadata}`, `GET ${owner}/artifacts/${namesake}`, `GET ${versionPath}`],
      });
    },
    { state: "retired" }
  );
});

test("an exact marked slug is refused without reading any version", async () => {
  await withDispatch(
    async (present, seen) => {
      const error: unknown = await caseMoment(
        [{ issue, document: namesake, version: 2 }],
        present
      ).catch((error: unknown) => error);
      expect(error).toBeInstanceOf(PresentReadFailure);
      expect(error).toMatchObject({
        route: `/api/v1/artifacts/${artifactId}`,
        reason: expect.stringContaining("artifact is deleted"),
      });
      expect(seen).toEqual([
        `GET ${issueMetadata}`,
        `GET ${owner}/artifacts/${namesake}`,
        `GET ${owner}/artifacts?include_deleted=true`,
        `GET /api/v1/artifacts/${artifactId}`,
      ]);
    },
    { state: "deleted" }
  );
});

test("a metadata outage names the present request that failed", async () => {
  await withDispatch(
    async (present, seen) => {
      const error: unknown = await caseMoment(
        [{ issue, document: namesake, version: 2 }],
        present
      ).catch((failure: unknown) => failure);
      expect(error).toBeInstanceOf(PresentReadFailure);
      expect(error).toMatchObject({
        route: issueMetadata,
        reason: expect.stringContaining("answered 503"),
      });
      expect(seen).toEqual([`GET ${issueMetadata}`]);
    },
    { state: "unavailable" }
  );
});

test.each([
  {
    shape: "a malformed timestamp",
    version: () => Response.json({ number: 2, created_at: "not a date", markdown: "# Plan" }),
    state: "live" as const,
    reason: "answered no created_at that is an RFC 3339 time",
  },
  {
    shape: "file bytes without a timestamp",
    version: () =>
      new Response(new Uint8Array([0xff, 0x00, 0x42]), {
        headers: {
          "Content-Type": "application/octet-stream",
          "Content-Disposition": 'attachment; filename="file.bin"',
        },
      }),
    state: "file" as const,
    reason: "answered no created_at that is an RFC 3339 time",
  },
  {
    shape: "a non-200 answer with a timestamp",
    version: () => Response.json({ created_at: writtenAt }, { status: 201 }),
    state: "live" as const,
    reason: "answered 201",
  },
  {
    shape: "a missing version",
    version: () =>
      Response.json({ code: "VERSION_NOT_FOUND", error: "version not found" }, { status: 404 }),
    state: "live" as const,
    reason: "answered 404",
  },
])("an exact version with $shape supplies no moment", async ({ version, state, reason }) => {
  await withDispatch(
    async (present, seen) => {
      await expect(
        caseMoment([{ issue, document: namesake, version: 2 }], present)
      ).rejects.toThrow(`Dispatch GET ${versionPath} ${reason}`);
      expect(seen).toEqual([`GET ${issueMetadata}`, `GET ${versionPath}`]);
    },
    { version, state }
  );
});
