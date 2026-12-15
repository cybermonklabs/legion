import Cores.Workflow.SettlePasses

/-! Statement counterexample for the candidate e6eeae0941b6. The task meets the non-gate move-on
case, but the strengthened first-pass relation still admits leaving it stationary while emitting
only its correctly shaped end_step. -/
namespace ReviewStationaryMove
open Workflow Workflow.SettleAttest Workflow.SettlePasses

def before : Stepping := SettleFrame.soloCase

def endOnly : Effect :=
  { (default : Effect) with
    id := 1
    kind := EffectEndStep
    step := { (default : StepRecord) with
      task := (before.s.tasks.getD 0 default).id
      place := (before.s.tasks.getD 0 default).«at»
      role := (stepAt (before.s.tasks.getD 0 default) (before.s.tasks.getD 0 default).«at»).1.role
      claim := (stepRow before.s (before.s.tasks.getD 0 default)).claim
      record := (stepRow before.s (before.s.tasks.getD 0 default)).record
      result := ResultPassed } }

def stationary : Stepping :=
  { before with s.lastEffect := 1, effects := [endOnly] }

theorem normal_case : MovesOn before.s (before.s.tasks.getD 0 default) ∧
    ¬ GateRead (before.s.tasks.getD 0 default) := by
  decide +kernel

theorem rule_accepts_stationary :
    AttestRule before.s (before.s.tasks.getD 0 default) (before.s.tasks.getD 0 default) [endOnly] := by
  refine ⟨?_, ?_, ?_, ?_⟩
  · intro h _
    exact False.elim ((by decide : (before.s.tasks.getD 0 default).state ≠ TaskPassed) h)
  · intro h _
    rcases h with h | h <;>
      exact False.elim ((by decide : implements (before.s.tasks.getD 0 default) ≠ false) h.1)
  · intro _ _
    exact ⟨endOnly, List.mem_cons_self, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  · intro _ h
    exact False.elim (normal_case.2 h)

theorem first_pass_accepts_stationary : AttestationsSettled before stationary := by
  refine ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, ?_, rfl, rfl, rfl,
    [endOnly], rfl, ?_, ?_⟩
  · intro h
    rcases h with h | h
    · exact False.elim ((by decide : before.s.attests ≠ false) h)
    · exact False.elim ((by decide : before.s.lingers ≠ true) h)
  · intro j
    exact Or.inl rfl
  · intro _ _ j hj
    have hj0 : j = 0 := by change j < 1 at hj; omega
    subst j
    exact rule_accepts_stationary

theorem actual_move_changes_task_but_admitted_output_does_not :
    stationary.s.tasks = before.s.tasks ∧
    (settleAttestations before).s.tasks ≠ stationary.s.tasks := by
  decide +kernel

#print axioms rule_accepts_stationary
#print axioms first_pass_accepts_stationary
end ReviewStationaryMove
