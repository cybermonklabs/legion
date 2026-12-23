import { expect, test } from "bun:test";
import { githubReadStandIn } from "./github-read-standin";

const repo = "scratch/widgets";
const appJWT = `Bearer ${["eyJhbGciOiJSUzI1NiJ9", "e30", "c2ln"].join(".")}`;

test("the installation lease reads only the configured repository and cannot write", async () => {
  const reads: string[] = [];
  const handle = githubReadStandIn(repo, async (path) => {
    reads.push(path);
    return Response.json({ state: "closed", merged: true });
  });
  const request = (path: string, auth: string, method = "GET") =>
    handle(new Request(`http://127.0.0.1${path}`, { method, headers: { Authorization: auth } }));
  const installation = await request(`/repos/${repo}/installation`, appJWT);
  expect(installation.status).toBe(200);
  const { id } = await installation.json();
  const issued = await request(`/app/installations/${id}/access_tokens`, appJWT, "POST");
  expect(issued.status).toBe(201);
  const { token } = await issued.json();
  const credential = `Bearer ${token}`;
  const pull = `/repos/${repo}/pulls/73`;
  expect((await request(pull, "Bearer wrong-token")).status).toBe(403);
  expect((await request(pull, credential, "PATCH")).status).toBe(405);
  expect((await request(`/repos/${repo}-other/pulls/73`, credential)).status).toBe(404);
  expect(reads).toEqual([]);
  expect(await (await request(pull, credential)).json()).toEqual({ state: "closed", merged: true });
  expect(reads).toEqual([pull]);
});
