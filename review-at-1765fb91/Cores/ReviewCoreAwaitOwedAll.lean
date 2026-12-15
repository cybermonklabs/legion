import Cores.Acceptance.Workflow.Transport
import Cores.ReviewCoreAwaitOwed

/-! The positive AwaitAgent answer constrains effects but not its retained task/start state. -/
namespace ReviewCoreAwaitOwedAll
open Workflow

def s0 : State := ReviewCoreAwaitOwed.s0
def e0 : Event := NewAwaitAgent 300 C5Witness.implStart

def terminal : State :=
  { (step s0 e0).1 with owed := [] }

def broken (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = e0 then (terminal, (step s e).2) else step s e

theorem other {s : State} {e : Event} (h : ¬ (s = s0 ∧ e = e0)) : broken s e = step s e := by
  simp only [broken, h, ↓reduceIte]

theorem off_await (s : State) (e : Event) (h : e.kind ≠ EventAwaitAgent) : broken s e = step s e :=
  other fun x => h (by rw [x.2]; rfl)

theorem effects (s : State) (e : Event) : (broken s e).2 = (step s e).2 := by
  unfold broken
  split <;> rfl

theorem applied (s : State) (e : Event) : (broken s e).1.applied = (step s e).1.applied := by
  by_cases h : s = s0 ∧ e = e0
  · obtain ⟨rfl, rfl⟩ := h
    decide +kernel
  · rw [other h]

theorem terminal_unchanged : broken terminal e0 = (terminal, []) := by decide +kernel

theorem again : AwaitAgentAgainChangesNothing broken := by
  intro s e hk hid
  by_cases h : s = s0 ∧ e = e0
  · obtain ⟨rfl, rfl⟩ := h
    simpa only [broken, and_self, ↓reduceIte] using terminal_unchanged
  · rw [other h]
    have hr := await_agent_again_changes_nothing s e hk hid
    have hn : ¬ ((step s e).1 = s0 ∧ e = e0) := by
      rintro ⟨hs, rfl⟩
      rw [hs] at hr
      have he := congrArg (fun out => out.2.map (·.kind)) hr
      exact absurd he (by decide +kernel)
    rw [other hn]
    exact hr

theorem reports : ValidReportAdvances broken := by
  intro s t r
  have h := valid_report_advances s t r
  unfold ValidReportAdvancesAt at h ⊢
  rw [off_await s (NewReport t r) (by change EventReport ≠ EventAwaitAgent; decide)]
  exact h

theorem holds : AwaitAgentHoldsStart broken := by
  intro s e he hd t ht hid hat hrun hok hrole hphase hclaim hfree
  by_cases hs : s = s0 ∧ e = e0
  · have h := ReviewCoreAwaitOwed.accepts s e he hd t ht hid hat hrun hok hrole hphase hclaim hfree
    have heq : broken s e = ReviewCoreAwaitOwed.dropOwed s e := by
      obtain ⟨rfl, rfl⟩ := hs
      simp only [broken, and_self, ↓reduceIte, ReviewCoreAwaitOwed.dropOwed, terminal]
      rfl
    rw [heq]
    exact h
  · rw [other hs]
    exact await_agent_holds_start s e he hd t ht hid hat hrun hok hrole hphase hclaim hfree

theorem accounting : AccWf.Transport.AllC5 broken := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, again, ?_, ?_, ?_⟩
  · intro s e
    have h := open_once s e
    dsimp only at h ⊢
    rw [effects]
    refine ⟨h.1, h.2.1, h.2.2.1, fun hk ht => ?_⟩
    have := h.2.2.2 hk ht
    unfold AppliedSame at this ⊢
    rw [applied]
    exact this
  · intro s e
    simpa only [effects] using resend_opens_nothing s e
  · intro s e f hf hk
    rw [effects] at hf ⊢
    exact close_only_at_outcome s e f hf hk
  · intro s e f hf hk
    rw [effects] at hf ⊢
    exact moot_only_at_withdrawal s e f hf hk
  · intro s e hk
    rw [off_await s e (by rw [hk]; decide)]
    exact work_point_closes_nothing s e hk
  · intro s e hk
    rw [off_await s e (by rw [hk]; decide)]
    exact restart_changes_nothing s e hk
  · intro s e hk ha f hf
    have hn : e.kind ≠ EventAwaitAgent := by rw [hk]; decide
    rw [off_await s e hn] at ha hf
    rw [off_await _ e hn] at hf
    exact refused_again_opens_nothing s e hk ha f hf
  · intro s e hk
    rw [off_await s e (by rw [hk]; decide)]
    exact settle_start_only_ends s e hk
  · intro s e hk
    rw [off_await s e (by rw [hk]; decide)]
    exact settle_start_leaves_nothing_owed s e hk
  · intro s e hk
    simpa only [effects] using await_agent_opens_one_start s e hk
  · intro s e hk hw
    have hn : ¬ (s = s0 ∧ e = e0) := by
      rintro ⟨rfl, rfl⟩
      obtain ⟨w, hmem, -⟩ := hw
      change w ∈ ([] : List AgentWaiter) at hmem
      exact List.not_mem_nil hmem
    rw [other hn]
    exact await_agent_held_changes_nothing s e hk hw
  · intro s e hk
    rw [off_await s e (by rw [hk]; decide)]
    exact settle_run_end_owes s e hk
  · intro s e hk
    exact holds s e hk
  · intro s e hk
    rw [off_await s e (by rw [hk]; decide)]
    exact delivered_closes s e hk

theorem control :
    (step s0 e0).1.owed = [ReviewCoreAwaitOwed.other] ∧
    (broken s0 e0).1.owed = [] ∧
    (step s0 e0).2 = (broken s0 e0).2 ∧
    (step s0 e0).2.all (fun f => f.kind != EffectClose && f.kind != EffectMoot) = true ∧
    (broken s0 e0).1.agentWaiters = (step s0 e0).1.agentWaiters ∧
    (broken s0 e0).1.agentWaiters.length = 1 := by
  decide +kernel

#print axioms reports
#print axioms accounting
#print axioms control
end ReviewCoreAwaitOwedAll
