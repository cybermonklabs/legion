import { expect, test } from "bun:test";
import { importFaults } from "./lazy-schema-checks";

test("an import's faults are each unlisted definition that builds a schema, each lazy schema built and each listed definition that builds none", async () => {
  const file = "packages/pi-shared/test/import-faults-fixture.ts";
  const faults = await importFaults(
    Bun.resolveSync("./import-faults-fixture.ts", import.meta.dir),
    {
      [file]: ["ListedSchema", "GoneSchema"],
    }
  );

  expect(faults).toEqual([
    expect.stringContaining(`${file}: PlainSchema builds 2 zod schema(s)`),
    expect.stringContaining(`${file}: ForcingSchema builds 2 zod schema(s)`),
    expect.stringContaining("lazy schema ForcedLazySchema is built"),
    expect.stringContaining(`${file}: GoneSchema is on the list`),
  ]);
});
