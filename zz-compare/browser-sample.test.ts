import { expect, test } from "bun:test";
import { type Candidate, newSampler } from "./browser-sample.ts";

const row = (id: number, textId: string, changes: Partial<Candidate> = {}): Candidate => ({
  id,
  textId,
  text: "- Alpha\n- Bravo",
  key: "Tab",
  scope: "caret",
  place: "2:line-end",
  class: "same",
  classes: ["same"],
  strata: ["same"],
  seed: "- Alpha\n- Bravo",
  boxReadingSeed: false,
  selection: [12, 12],
  ...changes,
});

const sample = (rows: Candidate[]) => {
  const sampler = newSampler();
  for (const each of rows) sampler.add(each);
  return sampler.chosen().map((each) => each.id);
};

test("sampling covers every family and typed class, preferring unchanged seeds", () => {
  expect(sample([
    row(1, "bullet/a/x", { seed: "- Qqq" }),
    row(2, "bullet/a/x"),
    row(3, "task/b/x", { class: "box-only", classes: ["box-only"], strata: ["box-only"] }),
    row(4, "bullet/a/x", { classes: ["same", "typed-syntax"], strata: ["same", "typed-syntax"] }),
  ])).toEqual([2, 3, 4]);
});

test("sampling keeps three distinct texts per stratum and one per key mode", () => {
  expect(sample([
    row(1, "bullet/a/x"),
    row(2, "bullet/a/x"),
    row(3, "bullet/a/y"),
    row(4, "bullet/a/z"),
    row(5, "bullet/a/w"),
    row(6, "bullet/a/w", { scope: "selection" }),
    row(7, "bullet/a/w", { scope: "selection", key: "Shift-Tab" }),
  ])).toEqual([1, 3, 4, 6, 7]);
});

test("sampling keeps each read-back reason apart", () => {
  const held = (id: number, reason: string) => row(id, `bullet/a/${id}`, {
    class: "held-no-op",
    classes: ["held-no-op"],
    strata: [`held-no-op/read-back-refusal/${reason}`],
  });
  expect(sample([
    held(1, "outside-block-changed"),
    held(2, "outside-block-changed"),
    held(3, "outside-block-changed"),
    held(4, "outside-block-changed"),
    held(5, "moved-item-not-preserved"),
  ])).toEqual([1, 2, 3, 5]);
});

test("sampling skips each case whose seed the server refuses and names the buckets only they fill", () => {
  const definition = "outside Proof schema: unsupported markdown block LinkReferenceDefinition";
  const html = "outside Proof schema: block HTML is not accepted by Proof";
  const sampler = newSampler();
  sampler.add(row(1, "bullet/a/x"), definition);
  sampler.add(row(2, "bullet/a/x", { key: "Enter" }), definition);
  sampler.add(row(3, "bullet/a/y"));
  sampler.add(row(4, "task/b/x", { class: "box-only", classes: ["box-only"], strata: ["box-only"], seed: "- [ ] Qqq" }), html);
  expect(sampler.chosen().map((each) => each.id)).toEqual([3]);
  expect(sampler.skipped()).toEqual([
    { textId: "bullet/a/x", seed: "- Alpha\n- Bravo", refusal: definition, cases: 2 },
    { textId: "task/b/x", seed: "- [ ] Qqq", refusal: html, cases: 1 },
  ]);
  expect(sampler.uncovered()).toEqual(["class:box-only", "class:box-only:Tab/caret", "class:same:Enter/caret", "family:task/b"]);
});
