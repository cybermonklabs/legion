import { expect, test } from "bun:test";
import { captureEnvironment } from "./environment";
import { fixtureSecret } from "./fixture-secret";
import { ownDatabase } from "./postgres";
import { refusingOrigin } from "./refused-port";

test("a server variable that holds no URL is refused without printing it", async () => {
  const restore = captureEnvironment(["DISPATCH_TEST_DATABASE_URL"]);
  try {
    process.env["DISPATCH_TEST_DATABASE_URL"] = "host=localhost password=hunter2";
    const refusal = ownDatabase("refused", "DISPATCH_TEST_DATABASE_URL");
    await expect(refusal).rejects.toThrow("DISPATCH_TEST_DATABASE_URL holds no URL");
    await expect(refusal).rejects.not.toThrow("hunter2");
  } finally {
    restore();
  }
});

test("a creation and a drop that both fail name the owned database where Bun prints the error, and no URL or password", async () => {
  const restore = captureEnvironment(["DISPATCH_TEST_DATABASE_URL"]);
  try {
    const user = fixtureSecret("pguser");
    const password = fixtureSecret("pgpass");
    const server = `postgres://${user}:${password}@${new URL(refusingOrigin()).host}/postgres`;
    process.env["DISPATCH_TEST_DATABASE_URL"] = server;
    const rejection = await ownDatabase("refused_drop", "DISPATCH_TEST_DATABASE_URL").catch(
      (error: unknown) => error
    );
    expect(rejection).toBeInstanceOf(AggregateError);
    const { errors, message, cause } = rejection as AggregateError;
    expect(errors).toHaveLength(2);
    const [acquisition, cleanup] = errors as [Error, Error];
    expect(cause).toBe(acquisition);
    expect(cleanup).toBeInstanceOf(Error);
    const rollback = cleanup.cause as Error;
    expect(rollback).not.toBe(acquisition);
    // Both the CREATE and the rollback's DROP failed to reach the server.
    for (const failure of [acquisition, rollback]) {
      expect(failure).toBeInstanceOf(Error);
      expect(failure).toMatchObject({ code: "ERR_POSTGRES_CONNECTION_REFUSED" });
    }
    const rendered = Bun.inspect(rejection);
    expect(rendered).toMatch(/Dropping owned database refused_drop_[0-9a-f]{32} failed/);
    expect(rendered).toContain(acquisition.message);
    expect(rendered).toContain(rollback.message);
    const messages = [message, acquisition.message, cleanup.message, rollback.message];
    for (const text of [rendered, ...messages]) {
      expect(text).not.toContain(password);
      expect(text).not.toContain(server);
    }
  } finally {
    restore();
  }
});
