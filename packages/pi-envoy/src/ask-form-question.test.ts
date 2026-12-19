import { expect, test } from "bun:test";

import { askFormQuestions } from "./ask-form-question";

// Oh My Pi's own rule (`fieldQuestions` and the form builder in the host's `html-form/` at the
// pinned release): a text field is asked by its label, else by its name; a choice by the caption
// right before it, which a field between them takes away, else its fieldset's legend, else its
// name.
test("a text field with no label asks by its name, and a choice after another field takes no caption from before that field", () => {
  expect(
    askFormQuestions(
      "<form><p>Anything else?</p>" +
        '<textarea name="extra_notes"></textarea>' +
        '<input type="text" name="owner" aria-label="Owner">' +
        '<select name="region"><option>us</option><option>eu</option></select></form>'
    )
  ).toEqual([
    { choices: [], question: "extra notes" },
    { choices: [], question: "Owner" },
    { choices: ["us", "eu"], question: "region" },
  ]);
});

test("a form with no named field asks nothing", () => {
  expect(askFormQuestions('<form><p>Ready?</p><input type="submit" name="go"></form>')).toEqual([]);
  expect(askFormQuestions("<form><input></form>")).toEqual([]);
});
