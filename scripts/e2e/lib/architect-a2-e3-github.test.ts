import { expect, test } from "bun:test";
import { githubReadStandIn } from "./github-read-standin";

const repo = "scratch/widgets";
const app = "Bearer test.fixture.signature";

test("the GitHub stand-in mints a contents-read lease for only the selected repository", async () => {
  const repository = { id: 551, full_name: repo };
  const handle = githubReadStandIn(repo, async () => Response.json(repository));
  const discovered = await handle(
    new Request(`http://127.0.0.1/repos/${repo}/installation`, {
      headers: { Authorization: app },
    })
  );
  const { id } = await discovered.json();
  const mint = (body: object) =>
    handle(
      new Request(`http://127.0.0.1/app/installations/${id}/access_tokens`, {
        method: "POST",
        headers: { Authorization: app, "Content-Type": "application/json" },
        body: JSON.stringify(body),
      })
    );
  expect(
    (await mint({ repository_ids: [repository.id + 1], permissions: { contents: "read" } })).status
  ).toBe(422);
  expect(
    (
      await mint({
        repository_ids: [repository.id],
        permissions: { contents: "read", pull_requests: "write" },
      })
    ).status
  ).toBe(422);
  const issued = await mint({ repository_ids: [repository.id], permissions: { contents: "read" } });
  expect(issued.status).toBe(201);
  const { permissions, repositories, repository_selection, token } = await issued.json();
  expect(permissions).toEqual({ contents: "read", metadata: "read" });
  expect(repositories).toEqual([repository]);
  expect(repository_selection).toBe("selected");
  expect(
    (
      await handle(
        new Request(`http://127.0.0.1/repos/${repo}-other/branches/main`, {
          headers: { Authorization: `Bearer ${token}` },
        })
      )
    ).status
  ).toBe(404);
  expect(
    (
      await handle(
        new Request(`http://127.0.0.1/repos/${repo}/branches/main`, {
          headers: { Authorization: `Bearer ${token}` },
        })
      )
    ).status
  ).toBe(200);
});

test("Dispatch can read the installation grant and still get its ordinary read token", async () => {
  const handle = githubReadStandIn(repo, async () => Response.json({ id: 551, full_name: repo }));
  const request = (path: string, init: RequestInit = {}) =>
    handle(new Request(`http://127.0.0.1${path}`, { headers: { Authorization: app }, ...init }));
  const { id } = await (await request(`/repos/${repo}/installation`)).json();
  const installation = await request(`/app/installations/${id}`);
  expect(installation.status).toBe(200);
  const { permissions } = await installation.json();
  expect(permissions.contents).toBe("read");
  const issued = await request(`/app/installations/${id}/access_tokens`, {
    method: "POST",
    body: JSON.stringify({ permissions }),
  });
  expect(issued.status).toBe(201);
  const { token } = await issued.json();
  expect(typeof token).toBe("string");
});
