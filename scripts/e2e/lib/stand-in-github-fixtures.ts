import { afterAll, expect } from "bun:test";
import { createVerify, generateKeyPairSync } from "node:crypto";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

interface StandInApp {
  id: number;
  slug: string;
  answers?: number;
  login?: string;
  permissions: Record<string, string>;
}
const implementPermissions = { contents: "write", checks: "read", pull_requests: "write" };
const reviewPermissions = { contents: "write", checks: "write", pull_requests: "write" };
const tokens: Record<string, StandInApp> = {
  ghs_implement_101_secret: {
    id: 101,
    slug: "example-implement",
    permissions: implementPermissions,
  },
  ghs_review_202_secret: { id: 202, slug: "example-review", permissions: reviewPermissions },
  ghs_insufficient_505_secret: {
    id: 505,
    slug: "example-insufficient",
    permissions: { contents: "write", checks: "read", pull_requests: "read" },
  },
  ghs_other_404_secret: {
    id: 404,
    slug: "example-other",
    answers: 405,
    permissions: reviewPermissions,
  },
  ghs_person_303_secret: {
    id: 303,
    slug: "example-person",
    login: "a-person",
    permissions: reviewPermissions,
  },
};
const allTokens = Object.keys(tokens);

export const tokenOf = (id: number) => allTokens.find((token) => tokens[token].id === id) ?? "";

const appOf = (id: number | string) =>
  Object.values(tokens).find((app) => String(app.id) === String(id));

const keypairs = new Map<number, { publicKey: string; privateKey: string }>();
const keypairOf = (id: number) => {
  const held = keypairs.get(id);
  if (held !== undefined) return held;
  const made = generateKeyPairSync("rsa", {
    modulusLength: 2048,
    publicKeyEncoding: { type: "spki", format: "pem" },
    privateKeyEncoding: { type: "pkcs8", format: "pem" },
  });
  keypairs.set(id, made);
  return made;
};

export function appPrivateKey(id: number): string {
  if (appOf(id) === undefined) throw new Error(`no stand-in App has app id ${id}`);
  return keypairOf(id).privateKey;
}

const installationOf = (id: number) => 10 * id;

const accountLogin = "sjawhar";

const expiry = "2099-01-01T00:00:00Z";

function partOf(part: string): Record<string, unknown> | undefined {
  try {
    const held: unknown = JSON.parse(Buffer.from(part, "base64url").toString("utf8"));
    return typeof held === "object" && held !== null
      ? (held as Record<string, unknown>)
      : undefined;
  } catch {
    return undefined;
  }
}

export interface VerifiedAppJwt {
  app: StandInApp;
  claims: Record<string, unknown>;
}

function signerOf(authorization: string): VerifiedAppJwt | string {
  const jwt = /^Bearer (\S+)$/.exec(authorization)?.[1];
  if (jwt === undefined) return "no App JWT: Authorization must be `Bearer <JWT>`";
  const parts = jwt.split(".");
  if (parts.length !== 3) return "the App JWT is not three dot-separated base64url parts";
  const [header, payload, signature] = parts;
  const heading = partOf(header);
  if (heading === undefined) return "the App JWT's header is no base64url JSON";
  if (heading.alg !== "RS256") {
    return `the App JWT's alg is ${JSON.stringify(heading.alg ?? null)}, want RS256`;
  }
  const claims = partOf(payload);
  if (claims === undefined) return "the App JWT's payload is no base64url JSON";
  const iss = claims.iss;
  if (typeof iss !== "string" && typeof iss !== "number") {
    return "the App JWT has no iss: an App JWT names its App by its app id there";
  }
  const app = appOf(iss);
  if (app === undefined) return `the App JWT's iss ${iss} is no App on this GitHub`;
  let signed = false;
  try {
    signed = createVerify("RSA-SHA256")
      .update(`${header}.${payload}`)
      .verify(keypairOf(app.id).publicKey, Buffer.from(signature, "base64url"));
  } catch {
    signed = false;
  }
  if (!signed) return `the App JWT is not signed with app id ${app.id}'s own key`;
  return { app, claims };
}

export const holdsNoToken = (text: string) => {
  for (const token of allTokens) expect(text).not.toContain(token);
};

const jwtHeader = Buffer.from('{"alg":"RS256","typ":"JWT"}', "utf8").toString("base64url");

export const holdsNoKey = (text: string, ids: readonly number[]) => {
  expect(text).not.toContain("BEGIN PRIVATE KEY");
  expect(text).not.toContain(jwtHeader);
  for (const id of ids) {
    for (const pem of appPrivateKey(id).split("\n")) {
      if (pem.length >= 40 && pem[0] !== "-") expect(text).not.toContain(pem);
    }
  }
};

export function release(installations: Record<string, string>, expires = expiry) {
  return JSON.stringify({
    installations: Object.fromEntries(
      Object.entries(installations).map(([owner, token], index) => [
        owner,
        { installation_id: 1000 + index, token, expires_at: expires },
      ])
    ),
  });
}

export interface StandInGitHub {
  url: string;
  seen: string[];
  mintBodies: unknown[];
  verified: Record<string, unknown>[];
  dir: string;
}

export function standInGitHub(prefix: string): StandInGitHub {
  const dir = temporaryDirectory(prefix);
  const seen: string[] = [];
  const verified: Record<string, unknown>[] = [];
  const mintBodies: unknown[] = [];
  const github = Bun.serve({
    port: 0,
    async fetch(request) {
      const path = new URL(request.url).pathname;
      seen.push(`${request.method} ${path}`);
      const authorization = request.headers.get("authorization") ?? "";
      if (request.method === "GET" && path === "/app/installations") {
        const signer = signerOf(authorization);
        if (typeof signer === "string") return Response.json({ message: signer }, { status: 401 });
        verified.push(signer.claims);
        return Response.json([
          { id: installationOf(signer.app.id), account: { login: accountLogin } },
        ]);
      }
      const minting = /^\/app\/installations\/(\d+)\/access_tokens$/.exec(path);
      if (request.method === "POST" && minting !== null) {
        const signer = signerOf(authorization);
        if (typeof signer === "string") return Response.json({ message: signer }, { status: 401 });
        verified.push(signer.claims);
        if (Number(minting[1]) !== installationOf(signer.app.id)) {
          return Response.json({ message: "Not Found" }, { status: 404 });
        }
        const text = await request.text();
        try {
          mintBodies.push(JSON.parse(text));
        } catch {
          mintBodies.push(null);
        }
        return Response.json(
          { token: tokenOf(signer.app.id), expires_at: expiry },
          { status: 201 }
        );
      }
      const token = authorization.replace(/^token /, "");
      const app = tokens[token];
      if (app === undefined || path === "/app" || path.startsWith("/app/")) {
        return Response.json({ message: `Bad credentials for ${token}` }, { status: 401 });
      }
      if (request.method === "POST" && path === "/graphql") {
        const query = (await request.json()) as { query?: string };
        if (query.query !== "{viewer{login}}") return Response.json({}, { status: 400 });
        return Response.json({ data: { viewer: { login: app.login ?? `${app.slug}[bot]` } } });
      }
      const slug = /^\/apps\/([^/]+)$/.exec(path)?.[1];
      const named = Object.values(tokens).find((candidate) => candidate.slug === slug);
      if (request.method === "GET" && named !== undefined) {
        return Response.json({
          id: named.answers ?? named.id,
          slug: named.slug,
          permissions: named.permissions,
        });
      }
      return Response.json({ message: "Not Found" }, { status: 404 });
    },
  });
  afterAll(() => {
    github.stop(true);
  });
  return { url: `http://127.0.0.1:${github.port}/`, seen, verified, mintBodies, dir };
}
