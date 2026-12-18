import { describe, expect, test } from "bun:test";
import { SQL } from "bun";
import { captureEnvironment } from "./environment";
import { fixtureSecret } from "./fixture-secret";
import { available, closeForCopies, ownDatabase } from "./postgres";
import { refusingOrigin } from "./refused-port";

// ownDatabase's refusals, and its failure on a port that refuses connections, hold on any host.
// The database it makes needs a server, which LEGION_TEST_PG_DSN names in a pod and in every CI
// job that gives one; a host with none skips that block, saying so.

test("a prefix that is no lowercase name is refused before the server is asked", async () => {
  await expect(ownDatabase("Message-Wait")).rejects.toThrow(
    'ownDatabase\'s prefix "Message-Wait" is not a lowercase letter followed by at most 29 ' +
      "lowercase letters, digits and underscores"
  );
  await expect(ownDatabase("a".repeat(31))).rejects.toThrow("is not a lowercase letter");
});

test("a template that is no lowercase name is refused before the server is asked", async () => {
  await expect(
    ownDatabase("test_fixtures_postgres", "LEGION_TEST_PG_DSN", "template1; drop database x")
  ).rejects.toThrow(
    'ownDatabase\'s template "template1; drop database x" is not a lowercase letter followed by ' +
      "at most 62 lowercase letters, digits and underscores"
  );
  await expect(
    ownDatabase("test_fixtures_postgres", "LEGION_TEST_PG_DSN", "a".repeat(64))
  ).rejects.toThrow("is not a lowercase letter");
});

test("an unset server variable is refused by its name", async () => {
  const restore = captureEnvironment(["DISPATCH_TEST_DATABASE_URL"]);
  try {
    process.env["DISPATCH_TEST_DATABASE_URL"] = "";
    expect(available("DISPATCH_TEST_DATABASE_URL")).toBe(false);
    await expect(ownDatabase("refused", "DISPATCH_TEST_DATABASE_URL")).rejects.toThrow(
      "DISPATCH_TEST_DATABASE_URL must name the PostgreSQL server a test makes a database of its " +
        "own on, and it is not set"
    );
  } finally {
    restore();
  }
});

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

const withoutServer = !available();
if (withoutServer) {
  console.warn(
    `Skipped the database block of ${import.meta.path}: LEGION_TEST_PG_DSN names no server here.`
  );
}

describe.skipIf(withoutServer)("ownDatabase on the server LEGION_TEST_PG_DSN names", () => {
  test("makes a database of its own, which its URL opens and its drop removes", async () => {
    const database = await ownDatabase("test_fixtures_postgres");
    expect(database.name).toMatch(/^test_fixtures_postgres_[0-9a-f]{32}$/);
    const client = new SQL(database.url);
    try {
      const [row] = await client`select current_database() as name`;
      expect(row.name).toBe(database.name);
    } finally {
      await client.close();
    }
    const left = new SQL(database.url);
    await left`select 1`;
    await database.drop();
    await left.close();
    const after = new SQL(database.url);
    try {
      await expect(after`select 1`).rejects.toThrow(`database "${database.name}" does not exist`);
    } finally {
      await after.close();
    }
    await database.drop();
  });

  // Catches: a template named and ignored, so each copy starts from template1 and a caller that
  // migrated the template once migrates every copy again; a copy that shares another copy's files,
  // so one copy's writes reach the other; or a template still open to connections once
  // closeForCopies returns.
  test("a database made from a template holds the template's rows, and its own writes stay its own", async () => {
    const template = await ownDatabase("test_fixtures_template");
    try {
      const seed = new SQL(template.url);
      try {
        await seed`create table kept (word text not null)`;
        await seed`insert into kept values ('from the template')`;
      } finally {
        await seed.close();
      }
      await closeForCopies(template);
      const closed = new SQL(template.url);
      try {
        await expect(closed`select 1`).rejects.toThrow("is not currently accepting connections");
      } finally {
        await closed.close();
      }
      const first = await ownDatabase("test_fixtures_copy", "LEGION_TEST_PG_DSN", template.name);
      const second = await ownDatabase("test_fixtures_copy", "LEGION_TEST_PG_DSN", template.name);
      try {
        const one = new SQL(first.url);
        try {
          const kept: unknown = await one`select word from kept`;
          expect(kept).toEqual([{ word: "from the template" }]);
          await one`insert into kept values ('from the first copy')`;
        } finally {
          await one.close();
        }
        const other = new SQL(second.url);
        try {
          const kept: unknown = await other`select word from kept`;
          expect(kept).toEqual([{ word: "from the template" }]);
        } finally {
          await other.close();
        }
      } finally {
        await first.drop();
        await second.drop();
      }
    } finally {
      await template.drop();
    }
  });
});
