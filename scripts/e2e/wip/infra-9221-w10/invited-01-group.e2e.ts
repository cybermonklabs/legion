/** @stack real A preloaded virtual passkey signs in through a listed group on a disposable database. */
import { randomUUID } from "node:crypto";
import { type BrowserContext, expect, type Page, test } from "@playwright/test";

import { createProject } from "./api";
import { harnessListeners } from "./harness-listeners";
import { harnessPorts, stacksVariable, stackValue } from "./harness-ports";
import { startHarness } from "./harness-start";
import { withDatabase } from "./pg-url";
import { dropDatabase, sqlAt } from "./psql";
import { asUser } from "./users";
import { addVirtualPasskey } from "./virtual-passkey";

const admin = "passkey-admin@example.test";
const outsider = "outsider@other.example";
const invitedProject = { key: "PRIV", name: "Invited work" };
const otherProject = { key: "OTHER", name: "Other work" };
const loginFinish = "/auth/passkey/login/finish";

function postAnswer(page: Page, path: string) {
  return page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      decodeURIComponent(new URL(response.url()).pathname) === path
  );
}

async function expectProjects(page: Page, keys: string[]): Promise<void> {
  const answer = await page.request.get("/api/v1/projects", { maxRedirects: 0 });
  expect(answer.status(), `GET /api/v1/projects returns [${keys.join(", ")}]`).toBe(200);
  const projects = (await answer.json()) as { key: string }[];
  expect(
    projects.map(({ key }) => key),
    "all project keys in the real API answer"
  ).toEqual(keys);
}

function passkeySignIn(page: Page) {
  return page.getByRole("button", { name: "Sign in with a passkey", exact: true });
}

const proof = process.env.DISPATCH_E2E_OUTSIDE_PASSKEY;

// SLOW(>=2s): a dedicated real Dispatch server migrates an empty database for the Chromium row.
test("the listed group admits a returning passkey user until the project removes it", async ({
  browser,
  browserName,
}, testInfo) => {
  test.skip(browserName !== "chromium", "the virtual authenticator requires Chromium");
  test.setTimeout(240_000);
  if (proof !== undefined || process.env.DISPATCH_E2E_PASSKEY_LINKS_AVAILABLE || process.env.PLAYWRIGHT_BASE_URL)
    throw new Error("group sign-in requires a local stack with enrollment disabled");
  const stackDatabase = stackValue(process.env, "DATABASE_URL");
  if (!stackDatabase) throw new Error("the Playwright stack needs its own PostgreSQL URL");
  if (!["localhost", "127.0.0.1", "[::1]"].includes(new URL(stackDatabase).hostname)) throw new Error("local PostgreSQL required");
  const server = withDatabase(stackDatabase, "postgres");
  const name = `outside_passkey_${randomUUID().replaceAll("-", "")}`;
  const database = withDatabase(server, name);
  const ports = harnessPorts();
  await sqlAt(server, [`create database ${name}`]);
  try {
    const harness = await startHarness({
      env: {
        [stacksVariable]: "",
        DATABASE_URL: database,
        DISPATCH_E2E_ADMINS: admin,
        DISPATCH_E2E_AGENT_SECRETS_URL: "",
        DISPATCH_E2E_FILE_STORE_ENDPOINT: "",
        DISPATCH_E2E_NATS_URLS: "",
        DISPATCH_E2E_PG_RELAY_PORT: "",
        DISPATCH_E2E_PASSKEY_LINKS_AVAILABLE:
          process.env.DISPATCH_E2E_PASSKEY_LINKS_AVAILABLE ?? "",
        DISPATCH_E2E_PORT: "",
        DISPATCH_E2E_SERVER_URL: "http://localhost:{port}",
        FAKE_ENVOY_PORT: String(ports.fakeEnvoy.port),
        FAKE_GITHUB_PORT: String(ports.fakeGithub.port),
        FAKE_MODEL_PORT: String(ports.fakeModel.port),
      },
      listeners: harnessListeners.filter(({ key }) => key === "dispatch"),
      logDir: testInfo.outputPath("admin-stack"),
    });
    const contexts: BrowserContext[] = [];
    try {
      const baseURL = `http://localhost:${harness.env.DISPATCH_E2E_PORT}`;
      const adminContext = await asUser(browser, admin, {baseURL});
      contexts.push(adminContext);
      const adminPage = await adminContext.newPage();
      const inviteeRows = `select count(*) from people where email = '${outsider}'`;

      await test.step("the only listing for the existing synthetic email is through crew on PRIV", async () => {
        for (const project of [invitedProject, otherProject]) {
          expect(
            await createProject(
              { ...project, default_assignee: admin },
              { as: "agent", baseUrl: baseURL }
            ),
            `seed the ${project.key} project`
          ).toMatchObject({ ...project, default_assignee: admin });
        }
        await expectProjects(adminPage, [otherProject.key, invitedProject.key]);
        await sqlAt(database, ["begin",
          `insert into access_groups (name, owner) values ('crew','${admin}')`,
          `insert into access_group_members (group_name, person) values ('crew','${outsider}')`,
          `insert into project_access (project_key, principal_kind, principal, added_by) values ('PRIV','group','crew','{"kind":"user","id":"${admin}"}')`,
          "commit"]);
        expect(await sqlAt(database, [inviteeRows])).toBe("0");
        expect(await sqlAt(database, [`select count(*) from projects where owner='${outsider}'`])).toBe("0");
        expect(await sqlAt(database, [`select count(*) from project_access where principal_kind='person' and principal='${outsider}'`])).toBe("0");
        expect(await sqlAt(database, [`select project_key from project_access a join access_group_members m on m.group_name=a.principal where a.principal_kind='group' and m.person='${outsider}'`])).toBe("PRIV");
      });

      if (new URL(baseURL).hostname !== "localhost" || !["localhost", "127.0.0.1", "[::1]"].includes(new URL(database).hostname)) throw new Error("disposable localhost stack required");
      let rejectedAdmin = false;
      try { await expectProjects(adminPage, [invitedProject.key]); } catch { rejectedAdmin = true; }
      expect(rejectedAdmin).toBe(true);
      await expectProjects(adminPage, [otherProject.key, invitedProject.key]);
      console.log("ADMIN_CONTROL two projects OTHER PRIV, one-project check rejected");
      const outsiderContext = await browser.newContext({ baseURL });
      contexts.push(outsiderContext);
      const outsiderPage = await outsiderContext.newPage();
      const { cdp, authenticatorId } = await addVirtualPasskey(outsiderPage);
      let registrations = 0;
      let linkRequests = 0;
      for (const context of [adminContext, outsiderContext]) {
        context.on("request", (request) => {
          const path = new URL(request.url()).pathname;
          if (path.startsWith("/auth/passkey/register")) registrations++;
          if (path.endsWith("/passkey-links")) linkRequests++;
        });
      }
      const { generateKeyPairSync, randomBytes } = await import("node:crypto");
      const pair = generateKeyPairSync("ec", { namedCurve: "prime256v1" });
      const pub = pair.publicKey.export({format: "jwk"});
      const cose = Buffer.concat([Buffer.from("a5010203262001215820", "hex"), Buffer.from(pub.x!, "base64url"), Buffer.from("225820", "hex"), Buffer.from(pub.y!, "base64url")]);
      const handle = randomBytes(16);
      const cid = randomBytes(32);
      await cdp.send("WebAuthn.addCredential", { authenticatorId, credential: {
        credentialId: cid.toString("base64"), isResidentCredential: true, rpId: "localhost",
        privateKey: pair.privateKey.export({format: "der", type:"pkcs8"}).toString("base64"),
        userHandle: handle.toString("base64"), signCount: 0, userName: outsider, userDisplayName: outsider,
      } });
      const bytes = (b: Buffer) => `decode('${b.toString("hex")}','hex')`;
      await sqlAt(database, ["begin", `insert into people (email, member_kind) values ('${outsider}','restricted')`,
        `insert into passkey_accounts(email, user_handle, confirmed_at) values ('${outsider}',${bytes(handle)},now())`,
        `insert into passkeys(credential_id,email,user_handle,public_key,aaguid,transports,flags) values (${bytes(cid)},'${outsider}',${bytes(handle)},${bytes(cose)},decode('','hex'),array['internal'],5)`, "commit"]);
      const linkCount = "select count(*) from passkey_links";
      expect(await sqlAt(database,[linkCount])).toBe("0");
      expect(await sqlAt(database,[inviteeRows])).toBe("1");
      expect((await outsiderPage.request.get("/auth/whoami")).status()).toBe(401);
      await outsiderPage.goto("/");
      for (const round of [1,2]) {
        await expect(passkeySignIn(outsiderPage)).toBeVisible();
        const [signIn] = await Promise.all([postAnswer(outsiderPage, loginFinish), passkeySignIn(outsiderPage).click()]);
        if (signIn.status() !== 200) console.log("LOGIN_REFUSAL", signIn.status(), (await signIn.json()).code);
        expect(signIn.status()).toBe(200);
        await expect(outsiderPage.getByRole("link", {name: outsider, exact:true})).toBeVisible();
        const identity = await outsiderPage.request.get("/api/v1/whoami", {maxRedirects:0});
        expect(identity.status()).toBe(200);
        expect(await identity.json()).toMatchObject({kind:"user",login:outsider,member_kind:"restricted"});
        console.log(`SESSION ${round} login 200 whoami 200 restricted`);
        for (const api of ["/api/v1/projects", "/api/v2/projects"]) {
          const held = await outsiderPage.request.get(api, {maxRedirects:0});
          console.log("HELD_PROJECTS",round,api,held.status());
          expect(held.status()).toBe(403);
        }
        const links = outsiderPage.getByRole("navigation",{name:"Navigation",exact:true}).locator('a[href^="/projects/"]');
        await expect(links).toHaveCount(0);
        if (round===1) {
          outsiderPage.once("dialog", dialog => void dialog.accept());
          await outsiderPage.getByRole("button", {name:"Sign out", exact:true}).click();
          await expect(passkeySignIn(outsiderPage)).toBeVisible();
          expect((await outsiderPage.request.get("/auth/whoami")).status()).toBe(401);
          console.log("SIGNED_OUT 401");
        }
      }
      const prior = await browser.newContext({baseURL,storageState:await outsiderContext.storageState()});
      contexts.push(prior);
      expect((await prior.request.get("/api/v1/whoami",{maxRedirects:0})).status()).toBe(200);
      await sqlAt(database,["delete from project_access where project_key='PRIV' and principal_kind='group' and principal='crew'"]);
      expect(await sqlAt(database,["select count(*) from project_access where principal_kind='group' and principal='crew'"])).toBe("0");
      await outsiderContext.clearCookies();
      await outsiderPage.goto("/");
      await expect(passkeySignIn(outsiderPage)).toBeVisible();
      const [refused] = await Promise.all([postAnswer(outsiderPage,loginFinish),passkeySignIn(outsiderPage).click()]);
      expect(refused.status()).toBe(403);
      expect(await refused.json()).toMatchObject({code:"NOT_LISTED"});
      expect((await prior.request.get("/api/v1/whoami",{maxRedirects:0})).status()).toBe(401);
      expect((await outsiderPage.request.get("/auth/whoami",{maxRedirects:0})).status()).toBe(401);
      expect(await sqlAt(database,[`select count(*) from passkeys where email='${outsider}'`])).toBe("0");
      console.log("GROUP_REMOVED 403 NOT_LISTED OLD_SESSION 401 NEW_SESSION 401 PASSKEYS 0");
      expect(registrations).toBe(0);
      expect(await sqlAt(database,[linkCount])).toBe("0");
      expect(linkRequests).toBe(0);
      console.log("REGISTER_REQUESTS 0 LINK_REQUESTS 0 LINKS 0");
    } finally {
      try {
        await Promise.all(contexts.map((context) => context.close()));
      } finally {
        await harness.stop();
      }
    }
  } finally {
    await dropDatabase(server, name);
  }
});
