/// Scripted coverage and a seeded sample for TestWindowCapTailAndNeverReadAgreeWithTheModel.
module capTailBuilt {
  import capTailActions(SCRIPT = [
    { kind: "approve", n: 1, failed: false, delivered: true, result: "" },
    { kind: "enter", n: 1, failed: false, delivered: true, result: "" },
    { kind: "enter", n: 2, failed: false, delivered: true, result: "" },
    { kind: "enter", n: 3, failed: false, delivered: true, result: "" },
    { kind: "build", n: 0, failed: false, delivered: true, result: "" },
    { kind: "groupResult", n: 0, failed: false, delivered: true, result: "passed" },
    { kind: "configureCap", n: 1, failed: false, delivered: true, result: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, result: "" },
    { kind: "removeTail", n: 0, failed: false, delivered: true, result: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, result: "" },
    { kind: "idle", n: 0, failed: false, delivered: true, result: "" },
    { kind: "checks", n: 4, failed: true, delivered: true, result: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, result: "" },
    { kind: "idle", n: 0, failed: false, delivered: true, result: "" }
  ]) as A from "./captail_actions"
  action init = A::init
  action step = A::scripted
}
module capTailReadGap {
  import capTailActions(SCRIPT = [
    { kind: "configureCap", n: 1, failed: false, delivered: true, result: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, result: "" },
    { kind: "readGap", n: 0, failed: false, delivered: true, result: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, result: "" },
    { kind: "readGap", n: 0, failed: false, delivered: true, result: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, result: "" },
    { kind: "reconcile", n: 0, failed: false, delivered: true, result: "" }
  ]) as A from "./captail_actions"
  action init = A::init
  action step = A::scripted
}
module capTailNeverRead {
  import capTailActions(SCRIPT = [
    { kind: "readGap", n: 0, failed: false, delivered: true, result: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, result: "" },
    { kind: "readGap", n: 0, failed: false, delivered: true, result: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, result: "" },
    { kind: "reconcile", n: 0, failed: false, delivered: true, result: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, result: "" }
  ]) as A from "./captail_actions"
  action init = A::initAt(A::neverRead)
  action step = A::scripted
}
module capTailSampled {
  import capTailActions(SCRIPT = [{ kind: "idle", n: 0, failed: false, delivered: true, result: "" }]) as A from "./captail_actions"
  action init = A::init
  action step = A::sampled
}

module capTailOptionalGate {
  import capTailActions(SCRIPT = [
    { kind: "enter", n: 1, failed: false, delivered: true, result: "" },
    { kind: "enter", n: 2, failed: false, delivered: true, result: "" },
    { kind: "configureCap", n: 1, failed: false, delivered: true, result: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, result: "" },
    { kind: "changeWindowRequired", n: 1, failed: false, delivered: true, result: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, result: "" },
    { kind: "removeTail", n: 0, failed: false, delivered: true, result: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, result: "" },
    { kind: "enter", n: 1, failed: false, delivered: true, result: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, result: "" },
    { kind: "readGap", n: 0, failed: false, delivered: true, result: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, result: "" },
    { kind: "readGap", n: 0, failed: false, delivered: true, result: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, result: "" },
    { kind: "reconcile", n: 0, failed: false, delivered: true, result: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, result: "" },
    { kind: "idle", n: 0, failed: false, delivered: true, result: "" },
    { kind: "changeWindowRequired", n: 0, failed: false, delivered: true, result: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, result: "" },
    { kind: "idle", n: 0, failed: false, delivered: true, result: "" }
  ]) as A from "./captail_actions"
  action init = A::initAt(A::optional)
  action step = A::scripted
}
