// -*- mode: Bluespec; -*-
/// Scripted orders in the full form, each to a state where the short form has to keep something that few states need.
module suspended_marks_form_test {
  import suspended_marks.* from "./suspended_marks"
  import suspended_marks_acts.* from "./suspended_marks_acts"
  import suspended_marks_small as small from "./suspended_marks_small"
  import suspended_marks_small_form as form from "./suspended_marks_small"

  run readerStillBringsAnAnswerTest = from(form::answerIsLeft)
    .expect(w.ops.get("P").verdict == "rest" and w.mail.get("a").st != "missing")
    .then(small::becomes(expireEnd(w, "a"))).then(small::becomes(advance(w, "P")))
    .expect(isAtRest(w.records.get("a")) and w.marks.get("a").st == "missing" and w.mail.get("a").st == "none")
    .expect(form::endsAlike)
    .expect(form::lacksNoStep)
    .expect(form::addsNoStep)
  // The key is empty. If P marks the next suspend and the servers then lose that mark, the end before it shows again.
  run endThatIsOverIsOwedAgainTest = from(form::endIsOwedAgain)
    .expect(w.records.get("a").isOver and w.marks.get("a").st == "missing" and w.mail.get("a").st == "none")
    .expect(form::endsAlike)
    .expect(form::lacksNoStep)
    .expect(form::addsNoStep)
  run endWithoutANameIsNoMissingAnswerTest = from(form::endNamesNoMark).then(small::becomes(loseQuietly(w, "a")))
    .expect(w.marks.get("a").id < 0 and w.marks.get("a").word == w.records.get("a").word and w.mail.get("a").st == "none" and w.roles.get("a").st == "missing")
    .expect(form::endsAlike)
    .expect(form::lacksNoStep)
    .expect(form::addsNoStep)
}
