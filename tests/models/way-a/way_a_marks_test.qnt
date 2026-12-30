// -*- mode: Bluespec; -*-
// Scripted runs of module wayAMarks.
module way_a_marks_test {
  import wayAMarks.* from "./way_a_marks"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { menv' = menv, mlg' = mlg, mcopies' = mcopies, mplace' = mplace, mark' = mark, mb' = mb,
    mail' = mail, mreps' = mreps, owed' = owed }

  val mAllHold: bool = MarkedNotFrozenWithMail and MarkedWokenForMail and NothingMeansHandled
  // u2 is published and copied, m handles it, and the owner suspends m; r1 sees the mark.
  action handledThenMark =
    minit("answer").then(mpublish).then(mlive("r1")).then(mhandle).then(msuspend).then(mseeMark("r1"))

  // A stored "nothing waits": r1 has passed the log's last message, and m has handled its copy.
  run answerNothingCaseTest =
    handledThenMark.then(manswer("r1")).then(mwrite("r1")).then(mbatch("r1")).expect(nothingSeen and mAllHold)

  // K1: u2 is published, the owner suspends m, and r1 answers at once, before it has passed u2: "nothing waits" while
  // u2 has no copy yet.
  run answerBeforePassingTest =
    minit("answer").then(mpublish).then(msuspend).then(mseeMark("r1"))
      .then(if (FAULT == "answer-before-passing") manswer("r1").then(mwrite("r1")) else noStep)
      .expect(NothingMeansHandled)

  // K2: r1 answers "nothing waits up to 1" and pauses before it writes. r2 takes over, copies u3, writes "waits" and
  // its place past u3; r1 then writes its old answer over the new one.
  run answerWithoutConditionTest =
    handledThenMark.then(manswer("r1")).then(mpause("r1")).then(mpublish).then(mtakeover("r2")).then(mlive("r2"))
      .then(mlive("r2")).then(mwrite("r2")).then(mbatch("r2")).then(mresume("r1")).then(mwrite("r1"))
      .expect(MarkedNotFrozenWithMail)

  // K3: r1 has stored "nothing waits up to 1" and its place; it copies u3, and crashes before its answer and its batch.
  // r2 starts without the comparison, passes u3 again without a rise (the copy is there), and writes its place past it.
  run startWithoutCompareTest =
    handledThenMark.then(manswer("r1")).then(mwrite("r1")).then(mbatch("r1")).then(mpublish).then(mlive("r1"))
      .then(mcrash("r1")).then(mtakeover("r2")).then(mlive("r2"))
      .then(if (FAULT == "start-without-compare") mbatch("r2") else noStep)
      .expect(MarkedNotFrozenWithMail)
}
