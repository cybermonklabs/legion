/** The entry `lazy-schema-checks.test.ts` imports: one definition of each kind the check tells apart. */
import { lazySchema } from "@legion/contracts/lazy-schema";
import { z } from "zod";

const ListedSchema = z.string();

const PlainSchema = z.object({
  id: z.number(),
});

const UnusedLazySchema = /* @__PURE__ */ lazySchema("UnusedLazySchema", () => z.boolean());

const ForcedLazySchema = /* @__PURE__ */ lazySchema("ForcedLazySchema", () => z.boolean());

const ForcingSchema = ForcedLazySchema.optional();

export const schemas = { ListedSchema, PlainSchema, UnusedLazySchema, ForcingSchema };
