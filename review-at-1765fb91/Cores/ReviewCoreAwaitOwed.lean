import Cores.Workflow.C5Answers

namespace ReviewCoreAwaitOwed
open Workflow

-- Keep every emitted effect, task, and retained waiter, but silently discard all owed tasks.
def dropOwed (s : State) (e : Event) : State × List Effect :=
  let out := step s e
  if e.kind = EventAwaitAgent then ({ out.1 with owed := [] }, out.2) else out

theorem accepts : AwaitAgentHoldsStart dropOwed := by
  intro s e he hd t ht hid hat hrun hok hrole hphase hclaim hfree
  have h := await_agent_holds_start s e he hd t ht hid hat hrun hok hrole hphase hclaim hfree
  obtain ⟨hopens, hframe, htasks, _, hothers, hw⟩ := h
  simp only [dropOwed, he, ↓reduceIte]
  refine ⟨hopens, ?_, htasks, ?_, hothers, hw⟩
  · unfold AwaitFrame at hframe ⊢
    have h := congrArg (fun x : State => { x with owed := [] }) hframe
    simpa only using h
  · intro o ho
    exact False.elim (List.not_mem_nil ho)

def other : Owed := { effect := 9, claim := "i", task := "b", place := 2, role := Implementer, entry := 2 }

def s0 : State :=
  { C5Witness.at_ 2 with
    tasks := (C5Witness.at_ 2).tasks ++ [{ (C5Witness.at_ 2).tasks.headD default with id := "b" }],
    runs := (C5Witness.at_ 2).runs ++ [{ (default : Run) with task := "b", place := 2, role := Implementer, claim := "i", entry := 2, given := true }],
    owed := [other], lastEffect := 9 }

def e0 : Event := NewAwaitAgent 300 C5Witness.implStart

theorem control :
    C5Frames.DistinctTasks s0 ∧
    (step s0 e0).1.owed = [other] ∧
    (dropOwed s0 e0).1.owed = [] ∧
    (step s0 e0).2 = (dropOwed s0 e0).2 ∧
    (step s0 e0).2.all (fun f => f.kind != EffectClose && f.kind != EffectMoot) = true ∧
    (dropOwed s0 e0).1.agentWaiters = (step s0 e0).1.agentWaiters ∧
    (dropOwed s0 e0).1.agentWaiters.length = 1 := by
  unfold C5Frames.DistinctTasks
  decide +kernel

#print axioms accepts
#print axioms control
end ReviewCoreAwaitOwed

namespace ReviewCoreAwaitOwed
open Workflow

/-- The control reaches the positive rule's case, with room in the allocator. -/
theorem case_covered :
    let t := s0.tasks.headD default
    C5Frames.DistinctTasks s0 ∧ t ∈ s0.tasks ∧ t.id = e0.agentStart.task ∧
    t.«at» = e0.agentStart.place ∧ t.state = TaskRunning ∧
    (stepAt t t.«at»).2 = true ∧ (stepAt t t.«at»).1.role = e0.agentStart.role ∧
    (stepAt t t.«at»).1.phase = e0.agentStart.phase ∧ claimOf s0 t t.«at» = e0.agentStart.claim ∧
    s0.agentWaiters = [] ∧
    0 ≤ s0.lastEffect.toInt ∧
    s0.lastEffect.toInt + s0.owed.length + s0.agentWaiters.length < 2 ^ 63 - 1 := by
  unfold C5Frames.DistinctTasks
  decide +kernel

#print axioms case_covered
end ReviewCoreAwaitOwed
