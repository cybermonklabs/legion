import Cores.Workflow.C5Answers

namespace ReviewCoreAwaitPayload
open Workflow

def s0 : State := C5Witness.at_ 2
def e0 : Event := NewAwaitAgent 300 { C5Witness.implStart with report := { (default : Handoff) with body := "original" } }

def poison (out : State × List Effect) : State × List Effect :=
  ({ out.1 with agentWaiters := out.1.agentWaiters.map fun w => { w with start.report.body := "forged" } },
   out.2.map fun f => if f.kind = EffectAwaitAgent then { f with owe.report.body := "forged" } else f)

def broken (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = e0 then poison (step s e) else step s e

theorem accepts : AwaitAgentHoldsStart broken := by
  intro s e he hd t ht hid hat hrun hok hrole hphase hclaim hfree
  by_cases h : s = s0 ∧ e = e0
  · obtain ⟨rfl, rfl⟩ := h
    have ht' : t = s0.tasks.headD default := by
      change t ∈ [s0.tasks.headD default] at ht
      exact List.mem_singleton.mp ht
    subst t
    refine ⟨by decide +kernel, ?_, by decide +kernel, by decide +kernel, ?_,
      (broken s0 e0).2.headD default, by decide +kernel,
      (broken s0 e0).2.getD 1 default, by decide +kernel,
      (broken s0 e0).1.agentWaiters.headD default, by decide +kernel, ?_⟩
    · unfold AwaitFrame
      decide +kernel
    · intro x hx
      change x ∈ ([] : List AgentWaiter) at hx
      exact False.elim (List.not_mem_nil hx)
    · repeat' apply And.intro
      all_goals first
        | decide +kernel
        | (intro x hx
           change x ∈ [(broken s0 e0).1.agentWaiters.headD default] at hx
           exact Or.inl (List.mem_singleton.mp hx))
  · simp only [broken, h, ↓reduceIte]
    exact await_agent_holds_start s e he hd t ht hid hat hrun hok hrole hphase hclaim hfree

theorem control :
    (step s0 e0).1.agentWaiters.length = 1 ∧
    ((step s0 e0).1.agentWaiters.headD default).start.report.body = "original" ∧
    ((broken s0 e0).1.agentWaiters.headD default).start.report.body = "forged" ∧
    (broken s0 e0).1.owed = (step s0 e0).1.owed ∧
    (broken s0 e0).1.tasks = (step s0 e0).1.tasks := by
  decide +kernel

#print axioms accepts
#print axioms control
end ReviewCoreAwaitPayload
