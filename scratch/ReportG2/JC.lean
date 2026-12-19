import Cores.Workflow.ProgressJoinedHead
open Workflow

def implS : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-9/impl", implements := true,
                              type := TypeImplementation }
def testS : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "LEG-9/tester", attests := true,
                              type := TypeTesting }
def acceptS : LineStep :=
  { (default : LineStep) with phase := Accepting, role := Architect, claim := "LEG-9/architect", type := "acceptance",
                              owner := true }

/-- `a`, carried unmerged from an ended change: passed, its work not merged. -/
def aC : Task :=
  { (default : Task) with id := "a", line := [implS], «at» := 1, state := TaskPassed, passedHead := "a1",
                          endedUnmerged := true }
/-- `x`, a tester of `a`: waiting for its attestation at its test step, with no joined head and no joined inputs. -/
def xW : Task :=
  { (default : Task) with id := "x", line := [testS, acceptS], «at» := 1, state := TaskRunning,
                          wait := WaitAttestation, needs := ["a"] }

/-- The join of `x`'s needs is ready with no input, so it is current on `x` with no joined head: `a` is carried
unmerged, and a join reads no such need (`joinIds`). -/
theorem vacuous_current :
    joinIds [aC, xW] xW = [] ∧ joinInputs [aC, xW] xW = ([], true) ∧ joinedCurrent [aC, xW] xW = true ∧
      xW.joinedHead = "" ∧ xW.joinedInputs = [] ∧ xW.needs ≠ [] := by
  decide +kernel

/-- `x` attests nothing at its place: `a` is carried unmerged, which no attesting step attests. -/
theorem attests_nothing :
    attestedInputs { (default : State) with attests := true, tasks := [aC, xW] } xW 1 = [] := by
  decide +kernel

#print axioms vacuous_current
#print axioms attests_nothing
