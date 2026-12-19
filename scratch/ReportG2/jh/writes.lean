import Cores.Workflow.ProgressJoinedHeadWalk
import Cores.Workflow.ProgressSelfCoveredStep11
import Cores.Workflow.ProgressWrites
import Cores.Workflow.MergedNeverBackStep

/-! # Every engine write keeps `JoinedHeadKept` (INFRA-6532)

Each write of `EngineWrite` (`Fact.lean`) from a state that keeps `JoinedHeadKept` reaches one that keeps it, under the
write's own premises (its Go guards and contracts, `Fact.lean`). A write that keeps the tasks, the plan's attests and the
runs keeps it as it is (`kept_congr`); a write of one task keeps it where that task stays as `TaskOut` reads it
(`kept_withTask`); the writes of every task, a version, a new generation and the plan's turning attesting each by their
own premises. -/

namespace Workflow
namespace JHWalk

open Progress Progress.JoinedHead

/-- `JoinedHeadKept` reads the tasks, the plan's attests and the runs alone. -/
theorem kept_congr {s s' : State} (h : JoinedHeadKept s) (ht : s'.tasks = s.tasks) (ha : s'.attests = s.attests)
    (hr : s'.runs = s.runs) : JoinedHeadKept s' := by
  unfold JoinedHeadKept RunJ InputsJ at *
  rw [ht, ha, hr]
  exact h

/-- Each task of a state that keeps `JoinedHeadKept` is as `TaskOut` reads it. -/
theorem taskOut_same {s : State} (hK : JoinedHeadKept s) (i : Nat) : TaskOut s i (s.tasks.getD i default) :=
  (anchor_refl (startsJH_of_kept hK [] 0)).2.2.2 i

/-- A state whose tasks `TaskOut` reads from `s`'s, on `s`'s plan, whose runs are of `s`'s runs' tasks or of tasks with a
joined head, keeps `JoinedHeadKept` (`JHOut.kept`). -/
theorem kept_of_out {s s' : State} (hK : JoinedHeadKept s) (ha : s'.attests = s.attests)
    (hlen : s'.tasks.length = s.tasks.length) (hT : ∀ i, TaskOut s i (s'.tasks.getD i default))
    (hR : ∀ r ∈ s'.runs, (∃ r0 ∈ s.runs, r0.task = r.task) ∨
      ∀ u ∈ s'.tasks, u.id = r.task → Reads s.attests u → u.joinedHead ≠ "") :
    JoinedHeadKept s' :=
  JHOut.kept (out := (s', [])) ⟨hlen, hT, hR⟩ ha hK

/-- A write of the task at `i` that `TaskOut` reads, the other tasks, the plan and the runs kept. -/
theorem kept_withTask {s : State} {i : Nat} {T : Task} (hK : JoinedHeadKept s)
    (hT : TaskOut s i T) : JoinedHeadKept (withTask s i T) := by
  refine kept_of_out hK rfl (by simp [withTask]) (fun j => ?_) (fun r hr => Or.inl ⟨r, hr, rfl⟩)
  show TaskOut s j ((s.tasks.set i T).getD j default)
  by_cases hij : i = j
  · subst hij
    by_cases hi : i < s.tasks.length
    · rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
      exact hT
    · rw [List.set_eq_of_length_le (by omega)]
      exact taskOut_same hK i
  · rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hij, ← List.getD_eq_getElem?_getD]
    exact taskOut_same hK j

/-- A task written with its shape, joined head and inputs kept, out of `Unjoined` only where it was or with a head. -/
theorem taskOut_keep {s : State} {i : Nat} {T : Task} (hK : JoinedHeadKept s)
    (hsh : shape T = shape (s.tasks.getD i default)) (hjh : T.joinedHead = (s.tasks.getD i default).joinedHead)
    (hji : T.joinedInputs = (s.tasks.getD i default).joinedInputs)
    (hF : Reads s.attests (s.tasks.getD i default) → ¬ Unjoined T → T.joinedHead ≠ "") : TaskOut s i T :=
  ⟨hsh, fun hr => ⟨hF hr, fun hj => ⟨hjh ▸ hj, hji⟩⟩⟩

/-- A task written with a joined head, its shape kept. -/
theorem taskOut_head {s : State} {i : Nat} {T : Task} (hsh : shape T = shape (s.tasks.getD i default))
    (hj : T.joinedHead ≠ "") : TaskOut s i T :=
  ⟨hsh, fun _ => ⟨fun _ => hj, fun h => absurd h hj⟩⟩

/-- A task written with its shape and joined head kept, where the field reads it with a joined head. -/
theorem taskOut_headed {s : State} {i : Nat} {T : Task} (hsh : shape T = shape (s.tasks.getD i default))
    (hjh : T.joinedHead = (s.tasks.getD i default).joinedHead)
    (hH : Reads s.attests (s.tasks.getD i default) → (s.tasks.getD i default).joinedHead ≠ "") : TaskOut s i T :=
  ⟨hsh, fun hr => ⟨fun _ => by rw [hjh]; exact hH hr, fun hj => absurd (hjh.symm.trans hj) (hH hr)⟩⟩

/-- A task the field reads that stands out of `Unjoined` has a joined head (`JGt`). -/
theorem head_of_stood {s : State} {u : Task} (hK : JoinedHeadKept s) (hu : u ∈ s.tasks)
    (hr : Reads s.attests u) (hnu : ¬ Unjoined u) : u.joinedHead ≠ "" :=
  (hK.2.2.1 u hu hr).resolve_right hnu

/-- `Unjoined` reads the wait, the state and the place alone. -/
theorem unjoined_congr {T t : Task} (hw : T.wait = t.wait) (hst : T.state = t.state) (hat : T.«at» = t.«at») :
    Unjoined T ↔ Unjoined t := by
  unfold Unjoined Unstarted
  rw [hw, hst, hat]

/-- A task written with its shape, joined head and inputs, wait, state and place kept. -/
theorem taskOut_congr {s : State} {i : Nat} {T : Task} (hK : JoinedHeadKept s) (hi : i < s.tasks.length)
    (hsh : shape T = shape (s.tasks.getD i default)) (hjh : T.joinedHead = (s.tasks.getD i default).joinedHead)
    (hji : T.joinedInputs = (s.tasks.getD i default).joinedInputs) (hw : T.wait = (s.tasks.getD i default).wait)
    (hst : T.state = (s.tasks.getD i default).state) (hat : T.«at» = (s.tasks.getD i default).«at») :
    TaskOut s i T :=
  taskOut_keep hK hsh hjh hji fun hr hnu => by
    rw [hjh]
    exact head_of_stood hK (Rows.getD_mem hi) hr fun hU => hnu ((unjoined_congr hw hst hat).2 hU)

/-- A task written in `Unjoined` with its shape, joined head and inputs kept. -/
theorem taskOut_unjoined {s : State} {i : Nat} {T : Task} (hK : JoinedHeadKept s)
    (hsh : shape T = shape (s.tasks.getD i default)) (hjh : T.joinedHead = (s.tasks.getD i default).joinedHead)
    (hji : T.joinedInputs = (s.tasks.getD i default).joinedInputs) (hU : Unjoined T) : TaskOut s i T :=
  taskOut_keep hK hsh hjh hji fun _ hnu => absurd hU hnu

/-- The tasks of the same ids of a list with distinct ids are one. -/
theorem eq_of_ids {L : List Task} (hN : (L.map (·.id)).Nodup) {u t : Task} (hu : u ∈ L) (ht : t ∈ L)
    (h : u.id = t.id) : u = t :=
  List.inj_on_of_nodup_map hN hu ht h

/-- A state whose task at `i` is written pointwise as `TaskOut` reads it, its other tasks kept. -/
theorem kept_set {s s' : State} {i : Nat} {T : Task} (hK : JoinedHeadKept s) (ht : s'.tasks = s.tasks.set i T)
    (ha : s'.attests = s.attests) (hr : s'.runs = s.runs) (hT : TaskOut s i T) : JoinedHeadKept s' :=
  kept_congr (kept_withTask hK hT) ht ha hr

/-! ## The writes -/

theorem clearHandoff_runs (s : State) (i : Nat) : (clearHandoff s i).runs = s.runs := by
  unfold clearHandoff
  repeat' split
  all_goals rfl

theorem moveWrite_runs (s : State) (i : Nat) (t : Task) (merger : Bool) : (moveWrite s i t merger).runs = s.runs := by
  unfold moveWrite
  dsimp only
  split
  · rw [clearHandoff_runs]; split <;> rfl
  · split <;> rfl

/-- W1: the read's answer is of a task with a run, which has a joined head where the field reads it (`RunJ`). -/
theorem kept_readAnswer {s : State} {i : Nat} {inputs : List Input} (hK : JoinedHeadKept s) (hi : i < s.tasks.length)
    (hl : (latestRunAt s.runs (taskAt s i).id (taskAt s i).«at»).2 = true) :
    JoinedHeadKept (withTask s i { taskAt s i with joinedInputs := PullHeadRules.answered (taskAt s i) inputs,
      readCompared := (readInputs s (taskAt s i)).1, readComparedKnown := true }) := by
  rw [EntryZeroRuns.latestRunAt_ran, List.any_eq_true] at hl
  obtain ⟨r, hr, hm⟩ := hl
  have hid : r.task = (taskAt s i).id := by
    unfold atPlace at hm
    simp only [Bool.and_eq_true, beq_iff_eq] at hm
    exact hm.1
  exact kept_withTask hK (taskOut_headed rfl rfl fun hrd => hK.2.1 r hr _ (Rows.getD_mem hi) hid.symm hrd)

/-- W2: the join's answer names a head where the plan attests. -/
theorem kept_joinAnswer {s : State} {i : Nat} {head : String} {inputs : List Input} {blocked : Bool}
    (hK : JoinedHeadKept s) (hh : s.attests = true → head ≠ "") :
    JoinedHeadKept (withTask s i { taskAt s i with wait := "", joinedHead := head, joinedInputs := inputs,
      joinBlocked := blocked }) :=
  kept_withTask hK ⟨rfl, fun hr => ⟨fun _ => hh hr.1, fun hj => absurd hj (hh hr.1)⟩⟩

/-- G6: the wait for an attestation, of a running task. -/
theorem kept_waitAttest {s : State} {i : Nat} (hK : JoinedHeadKept s) (hrun : (taskAt s i).state = TaskRunning) :
    JoinedHeadKept (withTask s i { taskAt s i with wait := WaitAttestation }) :=
  kept_withTask hK (taskOut_unjoined hK rfl rfl rfl (Or.inr (Or.inl ⟨rfl, hrun⟩)))

/-- G7: the head a pass records, never empty for a task that implements nothing. -/
theorem kept_passHead {s : State} {i : Nat} {head : String} {passed : Bool} (hK : JoinedHeadKept s)
    (hne : passed = true → head ≠ "") (hp : implements (taskAt s i) = false → passed = true) :
    JoinedHeadKept (withTask s i { taskAt s i with
      joinedHead := head, passedHead := if passed then head else (taskAt s i).passedHead }) :=
  kept_withTask hK ⟨rfl, fun hr => ⟨fun _ => hne (hp hr.2.1), fun hj => absurd hj (hne (hp hr.2.1))⟩⟩

/-- G8, G30: a join asked again, a join's row finished: nothing `TaskOut` reads changes. -/
theorem kept_joinAgain {s : State} {i : Nat} (hK : JoinedHeadKept s) (hi : i < s.tasks.length) :
    JoinedHeadKept (withTask s i { taskAt s i with
      joinAttempt := (taskAt s i).joinAttempt + 1, joinUnqueued := false }) :=
  kept_withTask hK (taskOut_congr hK hi rfl rfl rfl rfl rfl rfl)

theorem kept_joinUnqueue {s : State} {i : Nat} (hK : JoinedHeadKept s) (hi : i < s.tasks.length) :
    JoinedHeadKept (withTask s i { taskAt s i with joinUnqueued := true }) :=
  kept_withTask hK (taskOut_congr hK hi rfl rfl rfl rfl rfl rfl)

/-- G9: the start of a ready task that waits for its join: running at place 1, waiting for its join. -/
theorem kept_readyJoin {s : State} {i : Nat} (hK : JoinedHeadKept s) (hR : ReadyAt s i) :
    JoinedHeadKept (joinStart s i) := by
  have hrun : (taskAt s i).state = TaskRunning := hR.2.1.1
  unfold joinStart
  refine kept_congr (kept_withTask hK ?_) (Heads.clearHandoff_core _ i).1 (Heads.clearHandoff_core _ i).2.2
    (clearHandoff_runs _ i)
  exact taskOut_unjoined hK rfl rfl rfl (Or.inl ⟨rfl, hrun⟩)

/-- W3: the engine's move of a task. A task the field reads that the move leaves out of `Unjoined` (running at a step
waiting for nothing, or passed) keeps a joined head: it was started (an unstarted task it starts has no needs, and one
the field reads has one), not passed nor ended, and waited neither for its join (the guard) nor, with no joined head,
for its attestation (the engine-path contract), so it had one (`JGt`); or the move writes one. -/
theorem kept_engineMove {s : State} {i : Nat} {t : Task} {merger : Bool} {ra : List AgentOccupant}
    (hK : JoinedHeadKept s) (hi : i < s.tasks.length)
    (ht : t = { taskAt s i with «at» := t.«at», state := t.state, wait := t.wait, pass := t.pass,
                                passedHead := t.passedHead, joinedHead := t.joinedHead, joinUnqueued := false })
    (hU : Unstarted (taskAt s i) → ¬ Unstarted t → (taskAt s i).needs = [])
    (hnd : ¬ ((taskAt s i).state = TaskPassed ∨ isDone (taskAt s i) = true))
    (hjh : implements (taskAt s i) = false → t.joinedHead = (taskAt s i).joinedHead ∨ t.joinedHead ≠ "")
    (hwj : (taskAt s i).wait ≠ WaitJoin)
    (hwa : (taskAt s i).wait = WaitAttestation → implements (taskAt s i) = false → (taskAt s i).joinedHead ≠ "") :
    JoinedHeadKept { moveWrite s i t merger with runningAgents := ra } := by
  have hsh : shape t = shape (taskAt s i) := by rw [ht]; rfl
  have hji : t.joinedInputs = (taskAt s i).joinedInputs := by rw [ht]
  refine kept_set hK (Heads.moveWrite_core s i t merger).1 (Heads.moveWrite_core s i t merger).2.2
    (moveWrite_runs s i t merger)
    ⟨hsh, fun hr => ?_⟩
  have himp : implements (taskAt s i) = false := hr.2.1
  rcases hjh himp with hj | hj
  · refine ⟨fun hnu => ?_, fun h => ⟨hj.symm.trans h, hji⟩⟩
    rw [hj]
    intro h0
    rcases hK.2.2.1 _ (Rows.getD_mem hi) hr with h1 | ⟨hw, -⟩ | ⟨hw, -⟩ | hu | hd | hv
    · exact h1 h0
    · exact hwj hw
    · exact hwa hw himp h0
    · exact (hK.1 _ (Rows.getD_mem hi) himp) (hU hu fun hUt => hnu (Or.inr (Or.inr (Or.inl hUt))))
    · exact hnd (Or.inr (by unfold isDone; rw [hd]; rfl))
    · exact hnd (Or.inr (by unfold isDone; rw [hv]; rfl))
  · exact ⟨fun _ => hj, fun h => absurd h hj⟩

/-- The end of every task: each written done or verifying with its joined head and inputs, so in `Unjoined`. -/
theorem kept_endTasks {s : State} {ts : List Task} {leave : Bool} (hK : JoinedHeadKept s)
    (hl : ts.length = s.tasks.length)
    (hk : ∀ k < s.tasks.length, ts.getD k default =
      { taskAt s k with state := (if leave = false ∧ merges (taskAt s k) = true then TaskVerifying else TaskDone),
                        wait := "" }) :
    JoinedHeadKept { s with tasks := ts, outOfWorkflow := leave || s.outOfWorkflow } := by
  refine kept_of_out hK rfl hl (fun k => ?_) (fun r hr => Or.inl ⟨r, hr, rfl⟩)
  by_cases hkl : k < s.tasks.length
  · show TaskOut s k (ts.getD k default)
    rw [hk k hkl]
    refine taskOut_unjoined hK rfl rfl rfl ?_
    show Unjoined { taskAt s k with state := (if leave = false ∧ merges (taskAt s k) = true then TaskVerifying
      else TaskDone), wait := "" }
    split
    · exact Or.inr (Or.inr (Or.inr (Or.inr rfl)))
    · exact Or.inr (Or.inr (Or.inr (Or.inl rfl)))
  · show TaskOut s k (ts.getD k default)
    rw [getD_default_of_le (show ts.length ≤ k by omega)]
    have := taskOut_same hK k
    rwa [getD_default_of_le (show s.tasks.length ≤ k by omega)] at this

/-- A write that keeps each task in all `TaskOut` reads, the plan and the runs' tasks. -/
theorem kept_pointwise {s s' : State} (hK : JoinedHeadKept s) (ha : s'.attests = s.attests)
    (hl : s'.tasks.length = s.tasks.length)
    (hk : ∀ k < s.tasks.length, shape (taskAt s' k) = shape (taskAt s k) ∧
      (taskAt s' k).joinedHead = (taskAt s k).joinedHead ∧ (taskAt s' k).joinedInputs = (taskAt s k).joinedInputs ∧
      (Unjoined (taskAt s k) → Unjoined (taskAt s' k)))
    (hr : ∀ r ∈ s'.runs, ∃ r0 ∈ s.runs, r0.task = r.task) : JoinedHeadKept s' := by
  refine kept_of_out hK ha hl (fun k => ?_) (fun r h => Or.inl (hr r h))
  by_cases hkl : k < s.tasks.length
  · obtain ⟨hsh, hjh, hji, hU⟩ := hk k hkl
    exact taskOut_keep hK hsh hjh hji fun hrd hnu => by
      rw [hjh]
      exact head_of_stood hK (Rows.getD_mem hkl) hrd fun h => hnu (hU h)
  · have e1 : s'.tasks.getD k default = default := getD_default_of_le (by omega)
    rw [e1]
    have := taskOut_same hK k
    rwa [getD_default_of_le (by omega)] at this

/-- A write of the issue's pull requests and rows (`GitHubWrite`): each task keeps all but its own pull request. -/
theorem kept_gitHub {s s' : State} (hK : JoinedHeadKept s) (hG : GitHubWrite s s') : JoinedHeadKept s' := by
  obtain ⟨-, -, htl, htk, hs'⟩ := hG
  have ha : s'.attests = s.attests := by rw [hs']
  have hr : s'.runs = s.runs := by rw [hs']
  refine kept_pointwise hK ha htl (fun k hk => ?_) (fun r h => ⟨r, hr ▸ h, rfl⟩)
  have e := (htk k hk).1
  refine ⟨by rw [e]; rfl, by rw [e], by rw [e], (unjoined_congr (by rw [e]) (by rw [e]) (by rw [e])).2⟩

/-- The engine's ancestry read: each task keeps all but `passedHeadOnMain`. -/
theorem kept_ancestry {s : State} {tasks : List Task} (hK : JoinedHeadKept s) (hA : AncestryWrite s tasks) :
    JoinedHeadKept { s with tasks } := by
  obtain ⟨htl, htk⟩ := hA
  refine kept_pointwise hK rfl htl (fun k hk => ?_) (fun r h => ⟨r, h, rfl⟩)
  have e := (htk k (by omega)).1
  show shape (tasks.getD k default) = _ ∧ _
  refine ⟨by rw [e]; rfl, by rw [e]; rfl, by rw [e]; rfl, (unjoined_congr (by rw [e]; rfl) (by rw [e]; rfl)
    (by rw [e]; rfl)).2⟩

/-- G16: the run's start, of a task that stands at its place running at a step waiting for nothing, which has a joined
head where the field reads it. -/
theorem kept_startRun {s : State} {r : OpenRun} {run : Run} {rows : List Row} (hK : JoinedHeadKept s)
    (hN : (s.tasks.map (·.id)).Nodup)
    (h2 : ∀ t ∈ s.tasks, t.id = r.task → t.«at» = r.place → (stepAt t t.«at»).2 = true)
    (hrt : run.task = r.task)
    (hex : ∃ t ∈ s.tasks, t.id = r.task ∧ t.«at» = r.place ∧ t.state = TaskRunning ∧ t.wait = "") :
    JoinedHeadKept (startWrite s r run rows) := by
  obtain ⟨t, ht, hid, hat, hst, hw⟩ := hex
  have hok := h2 t ht hid hat
  have hH : Reads s.attests t → t.joinedHead ≠ "" := fun hrd => head_of_stood hK ht hrd (by
    rintro (⟨hw', -⟩ | ⟨hw', -⟩ | hu | hd | hv)
    · rw [hw] at hw'; exact absurd hw' (by decide)
    · rw [hw] at hw'; exact absurd hw' (by decide)
    · exact Heads.ne_zero_of_stepOk hok hu.2.2
    · rw [hst] at hd; exact absurd hd (by decide)
    · rw [hst] at hv; exact absurd hv (by decide))
  refine kept_of_out hK rfl rfl (fun i => taskOut_same hK i) (fun r' hr' => ?_)
  have hr2 : r' ∈ (if r.entry = 0 ∧ ¬ (∃ t ∈ s.tasks, t.id = r.task ∧ t.«at» = r.place) then s.runs
      else putEntryRun s.runs run) := hr'
  split at hr2
  · exact Or.inl ⟨r', hr2, rfl⟩
  · unfold putEntryRun at hr2
    rcases Workflow.mem_put hr2 with hm | he
    · exact Or.inl ⟨r', (List.mem_filter.mp hm).1, rfl⟩
    · refine Or.inr fun u hu huid hrd => ?_
      have hut : u = t := eq_of_ids hN hu ht (by rw [huid, he, hrt, hid])
      subst hut
      exact hH hrd

/-- G24: an orphan's re-admission carries each task, its wait for an agent ended, and no run. -/
theorem kept_readmitCarried {s s' : State} (hK : JoinedHeadKept s) (htl : s'.tasks.length = s.tasks.length)
    (htk : ∀ k < s.tasks.length, taskAt s' k = { taskAt s k with
      wait := (if (taskAt s k).wait = WaitAgent then "" else (taskAt s k).wait),
      retroHeldTold := (taskAt s' k).retroHeldTold, joinUnqueued := (taskAt s' k).joinUnqueued,
      agentHeldByChildren := false, pullHead := (taskAt s' k).pullHead,
      pullMergeForward := (taskAt s' k).pullMergeForward })
    (ha : s'.attests = s.attests) (hr : s'.runs = []) : JoinedHeadKept s' := by
  refine kept_pointwise hK ha htl (fun k hk => ?_) (fun r h => by rw [hr] at h; exact absurd h List.not_mem_nil)
  have e := htk k hk
  refine ⟨by rw [e]; rfl, by rw [e], by rw [e], fun hU => ?_⟩
  rw [e]
  by_cases hw : (taskAt s k).wait = WaitAgent
  · rcases hU with ⟨hw', -⟩ | ⟨hw', -⟩ | hu | hd | hv
    · rw [hw] at hw'; exact absurd hw' (by decide)
    · rw [hw] at hw'; exact absurd hw' (by decide)
    · rw [hw] at hu; exact absurd hu.2.1 (by decide)
    · exact Or.inr (Or.inr (Or.inr (Or.inl hd)))
    · exact Or.inr (Or.inr (Or.inr (Or.inr hv)))
  · rw [if_neg hw]
    exact (unjoined_congr rfl rfl rfl).2 hU

/-- G25: a member's clear keeps each task but its own pull request, and each run but its given mark. -/
theorem kept_treeClear {s s' : State} (hK : JoinedHeadKept s) (hrl : s'.runs.length = s.runs.length)
    (hrk : ∀ k, k < s.runs.length → s'.runs.getD k default = { s.runs.getD k default with given := false })
    (htl : s'.tasks.length = s.tasks.length) (htk : ∀ k, k < s.tasks.length → TaskPullCleared (taskAt s k) (taskAt s' k))
    (ha : s'.attests = s.attests) : JoinedHeadKept s' := by
  refine kept_pointwise hK ha htl (fun k hk => ?_) (fun r h => ?_)
  · rcases htk k hk with e | ⟨-, e⟩ <;>
      exact ⟨by rw [e]; rfl, by rw [e], by rw [e], (unjoined_congr (by rw [e]) (by rw [e]) (by rw [e])).2⟩
  · obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem h
    have hk' : k < s.runs.length := by omega
    have e := hrk k hk'
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some] at e
    refine ⟨s.runs.getD k default, ?_, by rw [e]⟩
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk', Option.getD_some]
    exact List.getElem_mem hk'

/-- G23: a new generation with no plan rows: its one task implements, on a plan that attests nothing, with no run. -/
theorem kept_newRun {s' : State} {st : TaskState} {at_ : Int64} {line : List LineStep}
    (ht : s'.tasks = [noPlanTask st at_ line]) (ha : s'.attests = false) (hr : s'.runs = [])
    (himp : implements (noPlanTask st at_ line) = true) (hI : ImplementingImplements (noPlanTask st at_ line))
    (hIA : ∀ u ∈ s'.tasks, Rows.ImplementsAtSteps u) :
    JoinedHeadKept s' := by
  refine ⟨fun u hu hi => ?_, fun r h => by rw [hr] at h; exact absurd h List.not_mem_nil,
    fun u _ hrd => absurd hrd.1 (by rw [ha]; decide), fun u _ hrd => absurd hrd.1 (by rw [ha]; decide),
    fun u hu => ?_, hIA⟩
  · rw [ht, List.mem_singleton] at hu
    subst hu
    rw [himp] at hi
    exact absurd hi (by decide)
  · rw [ht, List.mem_singleton] at hu
    subst hu
    exact hI

/-- G29: a closed issue with no plan rows takes the default plan: its one task implements, not started. -/
theorem kept_defaultPlan {s : State} {line : List LineStep} (hK : JoinedHeadKept s)
    (himp : line.any (·.implements) = true) (hI : ∀ step ∈ line, step.phase = Implementing → step.implements = true)
    (hIA : ∀ step ∈ line, step.implements = true → step.phase ≠ Accepting ∧ step.phase ≠ Retro ∧ step.phase ≠ Merging) :
    JoinedHeadKept { s with tasks := [{ (default : Task) with id := "default", line, state := TaskRunning, «at» := 0 }] } := by
  have hi : implements { (default : Task) with id := "default", line, state := TaskRunning, «at» := 0 } = true := himp
  refine ⟨fun u hu hu' => ?_, fun r _ u hu _ hrd => ?_, fun u hu hrd => ?_, fun u hu hrd => ?_, fun u hu => ?_,
    fun u hu => ?_⟩
  all_goals
    have hu2 := List.mem_singleton.mp hu
    subst hu2
  · rw [hi] at hu'; exact absurd hu' (by decide)
  · rw [hi] at hrd; exact absurd hrd.2.1 (by decide)
  · rw [hi] at hrd; exact absurd hrd.2.1 (by decide)
  · rw [hi] at hrd; exact absurd hrd.2.1 (by decide)
  · exact hI
  · exact hIA


/-! ## A line the version extends by its retro and merge, a line the run's start walks beside its merge -/

/-- Index `k` below a prefix's length reads the prefix's step. -/
theorem getD_prefix {l m : List LineStep} (h : l <+: m) {k : Nat} (hk : k < l.length) :
    m.getD k default = l.getD k default := by
  obtain ⟨r, rfl⟩ := h
  rw [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD, List.getElem?_append_left hk]

/-- An index at or past a prefix's length reads a step of what follows it. -/
theorem getD_mem_drop {l m : List LineStep} (h : l <+: m) {k : Nat} (hk1 : l.length ≤ k) (hk2 : k < m.length) :
    m.getD k default ∈ m.drop l.length := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk2, Option.getD_some]
  have e : m[k] = (m.drop l.length)[k - l.length]'(by rw [List.length_drop]; omega) := by
    rw [List.getElem_drop]; congr 1; omega
  rw [e]
  exact List.getElem_mem _

/-- The step places of a line extended by steps at no step place are the line's, each at its step. -/
theorem stepPlace_prefix {t u : Task} (h : t.line <+: u.line) (hu : u.line.length < 2 ^ 62)
    (hx : ∀ st ∈ u.line.drop t.line.length, Heads.stepPlaced st = false) (p : Int64) :
    (isStepPlace u p = true ↔ isStepPlace t p = true) ∧ (isStepPlace t p = true → stepAt u p = stepAt t p) := by
  have hlen : t.line.length ≤ u.line.length := h.length_le
  have ht : t.line.length < 2 ^ 62 := by omega
  have fwd : isStepPlace t p = true → stepAt u p = stepAt t p ∧ isStepPlace u p = true := fun hp => by
    rw [Heads.isStepPlace_eq] at hp
    have h2 : (stepAt t p).2 = true := by
      cases h' : (stepAt t p).2
      · rw [h'] at hp; simp at hp
      · rfl
    obtain ⟨k, hk, rfl⟩ := Heads.stepAt_inv ht h2
    have e1 := Rows.stepAt_place t hk ht
    have e2 := Rows.stepAt_place u (by omega : k < u.line.length) hu
    rw [getD_prefix h hk] at e2
    refine ⟨e2.trans e1.symm, ?_⟩
    rw [Heads.isStepPlace_eq, e2]
    rw [e1] at hp
    exact hp
  refine ⟨⟨fun hp => ?_, fun hp => (fwd hp).2⟩, fun hp => (fwd hp).1⟩
  rw [Heads.isStepPlace_eq] at hp
  have h2 : (stepAt u p).2 = true := by
    cases h' : (stepAt u p).2
    · rw [h'] at hp; simp at hp
    · rfl
  obtain ⟨k, hk, rfl⟩ := Heads.stepAt_inv hu h2
  have e2 := Rows.stepAt_place u hk hu
  rw [e2] at hp
  have hs : Heads.stepPlaced (u.line.getD k default) = true := by simpa using hp
  by_cases hkt : k < t.line.length
  · rw [Heads.isStepPlace_eq, Rows.stepAt_place t hkt ht]
    rw [getD_prefix h hkt] at hs
    simpa using hs
  · rw [hx _ (getD_mem_drop h (by omega) hk)] at hs
    exact absurd hs (by decide)

/-- `LastAccept` of a line extended by steps at no step place is the line's. -/
theorem lastAccept_prefix {t u : Task} (h : t.line <+: u.line) (hu : u.line.length < 2 ^ 62)
    (hx : ∀ st ∈ u.line.drop t.line.length, Heads.stepPlaced st = false) (hL : LastAccept u) : LastAccept t := by
  have hP := stepPlace_prefix h hu hx
  refine ⟨?_, fun p hp hq => ?_⟩
  · obtain ⟨p, hp⟩ := hL.1
    exact ⟨p, (hP p).1.1 hp⟩
  · rw [← (hP p).2 hp]
    refine hL.2 p ((hP p).1.2 hp) ?_
    cases h' : isStepPlace u (p + 1)
    · rfl
    · rw [(hP (p + 1)).1.1 h'] at hq; exact absurd hq (by decide)

/-- A task the field reads whose line extends another's by steps at no step place reads as that other does. -/
theorem reads_prefix {a : Bool} {t u : Task} (h : t.line <+: u.line) (hu : u.line.length < 2 ^ 62)
    (hx : ∀ st ∈ u.line.drop t.line.length, Heads.stepPlaced st = false) (hr : Reads a u) : Reads a t := by
  refine ⟨hr.1, ?_, lastAccept_prefix h hu hx hr.2.2⟩
  have hi := hr.2.1
  unfold implements at hi ⊢
  cases h' : t.line.any (·.implements)
  · rfl
  · obtain ⟨st, hst, hsi⟩ := List.any_eq_true.mp h'
    have : u.line.any (·.implements) = true := List.any_eq_true.mpr ⟨st, h.subset hst, hsi⟩
    rw [this] at hi; exact absurd hi (by decide)

/-- A line walked beside its merge drops only retros. -/
theorem mem_besideMerge {l : List LineStep} {st : LineStep} (h : st ∈ besideMerge l) : st ∈ l := by
  unfold besideMerge at h
  split at h
  · exact (List.mem_filter.mp h).1
  · exact h

/-- A line walked beside its merge implements where the line does: no retro implements (`Rows.ImplementsAtSteps`). -/
theorem implements_besideMerge {t : Task} (hI : Rows.ImplementsAtSteps t) :
    implements { t with line := besideMerge t.line } = implements t := by
  unfold implements
  dsimp only
  cases h' : t.line.any (·.implements)
  · cases h'' : (besideMerge t.line).any (·.implements)
    · rfl
    · obtain ⟨st, hst, hsi⟩ := List.any_eq_true.mp h''
      rw [List.any_eq_true.mpr ⟨st, mem_besideMerge hst, hsi⟩] at h'
      exact absurd h' (by decide)
  · obtain ⟨st, hst, hsi⟩ := List.any_eq_true.mp h'
    refine List.any_eq_true.mpr ⟨st, ?_, hsi⟩
    unfold besideMerge
    split
    · refine List.mem_filter.mpr ⟨hst, ?_⟩
      have := (hI st hst hsi).2.1
      simpa using this
    · exact hst

/-- G10: the run's start turns the plan attesting. Each task is unstarted, or at its first step running and waiting for
its join (one with no needs implements, by the plan contract, and its line walked beside its merge implements too: no
retro implements); a run's task is neither; no task holds joined inputs where it holds no joined head. -/
theorem kept_runStarted {s : State} {tasks : List Task} (hK : JoinedHeadKept s)
    (htl : tasks.length = s.tasks.length)
    (htk : ∀ k, k < s.tasks.length → tasks.getD k default = { taskAt s k with line := (tasks.getD k default).line } ∧
      ((tasks.getD k default).line = (taskAt s k).line ∨ (tasks.getD k default).line = besideMerge (taskAt s k).line))
    (hat : ∀ t ∈ s.tasks, Unstarted t ∨
      (t.«at» = 1 ∧ t.state = TaskRunning ∧ t.wait ≠ WaitAttestation ∧ phaseAt t ≠ Retro ∧ phaseAt t ≠ Merging))
    (hwn : ∀ t ∈ s.tasks, ¬ Unstarted t → t.wait = WaitJoin ∨ t.needs = [])
    (hrun : ∀ r ∈ s.runs, ∀ t ∈ s.tasks, t.id = r.task → ¬ Unstarted t ∧ t.wait ≠ WaitJoin)
    (hin : ∀ t ∈ s.tasks, t.joinedHead = "" → t.joinedInputs = []) :
    JoinedHeadKept { s with attests := true, tasks } := by
  have hof : ∀ u ∈ tasks, ∃ k < s.tasks.length, u = { taskAt s k with line := u.line } ∧
      implements u = implements (taskAt s k) ∧ ∀ st ∈ u.line, st ∈ (taskAt s k).line := fun u hu => by
    obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem hu
    have hk2 : k < s.tasks.length := by omega
    have hg : tasks[k] = tasks.getD k default := by simp [List.getD_eq_getElem?_getD, hk]
    obtain ⟨e, hl⟩ := htk k hk2
    rw [hg]
    refine ⟨k, hk2, e, ?_, ?_⟩
    · rcases hl with hl | hl
      · rw [e]; unfold implements; dsimp only; rw [hl]
      · rw [e]; dsimp only; rw [hl]
        exact implements_besideMerge (hK.2.2.2.2.2 _ (Rows.getD_mem hk2))
    · rcases hl with hl | hl <;> rw [hl] <;> intro st hst
      · exact hst
      · exact mem_besideMerge hst
  have himp : ∀ t ∈ s.tasks, ¬ Unstarted t → t.wait ≠ WaitJoin → implements t = true := fun t ht hU hw => by
    cases h' : implements t
    · rcases hwn t ht hU with h | h
      · exact absurd h hw
      · exact absurd h (hK.1 t ht h')
    · rfl
  refine ⟨fun u hu hi => ?_, fun r hr u hu hid hrd => ?_, fun u hu hrd => ?_, fun u hu hrd hj => ?_, fun u hu => ?_,
    fun u hu => ?_⟩
  · obtain ⟨k, hk, e, hie, -⟩ := hof u hu
    rw [e]
    exact hK.1 _ (Rows.getD_mem hk) (hie ▸ hi)
  · obtain ⟨k, hk, e, hie, -⟩ := hof u hu
    have hid' : (taskAt s k).id = r.task := by rw [← hid, e]
    obtain ⟨hU, hw⟩ := hrun r hr _ (Rows.getD_mem hk) hid'
    have := himp _ (Rows.getD_mem hk) hU hw
    rw [hie, this] at hrd
    exact absurd hrd.2.1 (by decide)
  · obtain ⟨k, hk, e, hie, -⟩ := hof u hu
    have hmem := Rows.getD_mem hk
    rw [e]
    by_cases hU : Unstarted (taskAt s k)
    · exact Or.inr (Or.inr (Or.inr (Or.inl hU)))
    · rcases hat _ hmem with h | ⟨-, hst, -⟩
      · exact absurd h hU
      · by_cases hw : (taskAt s k).wait = WaitJoin
        · exact Or.inr (Or.inl ⟨hw, hst⟩)
        · have := himp _ hmem hU hw
          rw [hie, this] at hrd
          exact absurd hrd.2.1 (by decide)
  · obtain ⟨k, hk, e, -, -⟩ := hof u hu
    rw [e] at hj ⊢
    exact hin _ (Rows.getD_mem hk) hj
  · obtain ⟨k, hk, -, -, hsub⟩ := hof u hu
    exact fun st hst => hK.2.2.2.2.1 _ (Rows.getD_mem hk) st (hsub st hst)
  · obtain ⟨k, hk, -, -, hsub⟩ := hof u hu
    exact fun st hst => hK.2.2.2.2.2 _ (Rows.getD_mem hk) st (hsub st hst)

/-- G22: a version of the plan. A task of an id where a started task stood is that task, its line extended by its retro
and merge (so read as it, `reads_prefix`); any other task is unstarted, has no run and holds no joined inputs; the version
meets the plan contract. -/
theorem kept_replan {s : State} {tasks : List Task} {rows : List Row} {planRoles : List String}
    (hK : JoinedHeadKept s) (hB : ∀ u ∈ tasks, u.line.length < 2 ^ 62) (hIA : ∀ u ∈ tasks, Rows.ImplementsAtSteps u)
    (hkeep : ∀ t ∈ s.tasks, ¬ Unstarted t → ∃ t' ∈ tasks, t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
      (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
      (t'.line ≠ t.line → t.state ≠ TaskPassed))
    (hnew : ∀ t' ∈ tasks, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → Unstarted t')
    (hnd : (tasks.map (·.id)).Nodup) (hP : ∀ t' ∈ tasks, implements t' = false → t'.needs ≠ [])
    (hI : ∀ t' ∈ tasks, ImplementingImplements t')
    (hR : ∀ t' ∈ tasks, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → ∀ r ∈ s.runs, r.task ≠ t'.id)
    (hJI : ∀ t' ∈ tasks, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → t'.joinedHead = "" → t'.joinedInputs = []) :
    JoinedHeadKept { s with tasks, rows, planRoles } := by
  have hold : ∀ u ∈ tasks, ¬ (∀ t ∈ s.tasks, t.id = u.id → Unstarted t) →
      ∃ t ∈ s.tasks, u = { t with line := u.line } ∧ (Reads s.attests u → Reads s.attests t) := fun u hu hn => by
    have : ∃ t ∈ s.tasks, t.id = u.id ∧ ¬ Unstarted t := by
      by_contra hc
      exact hn fun t ht hid => by
        by_contra hU
        exact hc ⟨t, ht, hid, hU⟩
    obtain ⟨t, ht, hid, hU⟩ := this
    obtain ⟨t', ht', e, hpre, hx, -⟩ := hkeep t ht hU
    have hut : u = t' := eq_of_ids hnd hu ht' (by rw [e]; exact hid.symm)
    subst hut
    refine ⟨t, ht, e, fun hr => reads_prefix hpre (hB _ hu) (fun st hst => ?_) hr⟩
    unfold Heads.stepPlaced
    rcases hx st hst with h | h <;> rw [h] <;> rfl
  refine ⟨hP, fun r hr u hu hid hrd => ?_, fun u hu hrd => ?_, fun u hu hrd hj => ?_, hI, hIA⟩
  · by_cases hall : ∀ t ∈ s.tasks, t.id = u.id → Unstarted t
    · exact absurd hid.symm (hR u hu hall r hr)
    · obtain ⟨t, ht, e, hrt⟩ := hold u hu hall
      rw [e]
      exact hK.2.1 r hr t ht (by rw [← hid, e]) (hrt hrd)
  · by_cases hall : ∀ t ∈ s.tasks, t.id = u.id → Unstarted t
    · exact Or.inr (Or.inr (Or.inr (Or.inl (hnew u hu hall))))
    · obtain ⟨t, ht, e, hrt⟩ := hold u hu hall
      rw [e]
      exact hK.2.2.1 t ht (hrt hrd)
  · by_cases hall : ∀ t ∈ s.tasks, t.id = u.id → Unstarted t
    · exact hJI u hu hall hj
    · obtain ⟨t, ht, e, hrt⟩ := hold u hu hall
      rw [e] at hj ⊢
      exact hK.2.2.2.1 t ht (hrt hrd) hj

/-! ## The version writes of a running change (`VersionRules`, LEGION 2026-12-19 05:54:34Z and 09:17:15Z) -/

/-- A task the version writes is of a task of the version: a task of the plan in force kept as it stands, or one of
the version's text (an unstarted task of the plan in force given the version's line and needs, or a task new to the
plan), not started, where every task of the plan in force of its id waits at no act. -/
theorem mem_written {s : State} {v : VersionRules.Version} (hN : (s.tasks.map (·.id)).Nodup) {u' : Task}
    (h : u' ∈ VersionRules.written s v) :
    ∃ t ∈ v.tasks, u'.id = t.id ∧ (u' ∈ s.tasks ∨
      ((∀ u ∈ s.tasks, u.id = t.id → Unstarted u) ∧ u'.line = t.line ∧ u'.needs = t.needs ∧ Unstarted u')) := by
  unfold VersionRules.written at h
  obtain ⟨t, ht, rfl⟩ := List.mem_map.mp h
  refine ⟨t, ht, ?_⟩
  generalize hf : s.tasks.find? (·.id == t.id) = o
  cases o with
  | none =>
    refine ⟨rfl, Or.inr ⟨fun u hu hid => ?_, rfl, rfl, rfl, rfl, rfl⟩⟩
    have := List.find?_eq_none.mp hf u hu
    simp [hid] at this
  | some u =>
    have hu := List.mem_of_find?_eq_some hf
    have hid : u.id = t.id := by simpa using List.find?_some hf
    dsimp only
    split
    · rename_i hun
      have hU : Unstarted u := by
        unfold VersionRules.unstarted at hun
        simp only [Bool.and_eq_true, beq_iff_eq] at hun
        exact ⟨hun.1.1, hun.1.2, hun.2⟩
      refine ⟨hid, Or.inr ⟨fun u0 hu0 hid0 => ?_, rfl, rfl, hU⟩⟩
      rw [eq_of_ids hN hu0 hu (hid0.trans hid.symm)]
      exact hU
    · exact ⟨hid, Or.inl hu⟩

/-- The tasks a version writes keep `JoinedHeadKept`'s readings of the tasks: under the version's plan contracts (a
need, `ImplementingImplements`), and its write of no join on a task that waits at no act. -/
theorem kept_written_tasks {s : State} {v : VersionRules.Version} (hK : JoinedHeadKept s)
    (hN : (s.tasks.map (·.id)).Nodup) (hP : ∀ t' ∈ v.tasks, implements t' = false → t'.needs ≠ [])
    (hI : ∀ t' ∈ v.tasks, ImplementingImplements t')
    (hJI : ∀ t' ∈ VersionRules.written s v, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → t'.joinedHead = "" →
      t'.joinedInputs = []) :
    (∀ u ∈ VersionRules.written s v, implements u = false → u.needs ≠ []) ∧
      (∀ u ∈ VersionRules.written s v, JGt s.attests u) ∧
      (∀ u ∈ VersionRules.written s v, Reads s.attests u → u.joinedHead = "" → u.joinedInputs = []) ∧
      (∀ u ∈ VersionRules.written s v, ImplementingImplements u) := by
  have himp : ∀ {u t : Task}, u.line = t.line → implements u = implements t := fun hl => by
    unfold implements; rw [hl]
  refine ⟨fun u hu hi => ?_, fun u hu hr => ?_, fun u hu hr hj => ?_, fun u hu => ?_⟩
  all_goals obtain ⟨t, ht, hid, hk | ⟨hall, hl, hn, hU⟩⟩ := mem_written hN hu
  · exact hK.1 u hk hi
  · rw [hn]; exact hP t ht (by rw [← himp hl]; exact hi)
  · exact hK.2.2.1 u hk hr
  · exact Or.inr (Or.inr (Or.inr (Or.inl hU)))
  · exact hK.2.2.2.1 u hk hr hj
  · exact hJI u hu (fun t0 ht0 hid0 => hall t0 ht0 (hid0.trans hid)) hj
  · exact hK.2.2.2.2.1 u hk
  · unfold ImplementingImplements; rw [hl]; exact hI t ht

/-- G (versionKept): a version whose request is the judge's to place is written and starts nothing; no task it adds or
keeps waiting at no act has a run. -/
theorem kept_versionKept {s : State} {v : VersionRules.Version} (hK : JoinedHeadKept s)
    (hN : (s.tasks.map (·.id)).Nodup) (hP : ∀ t' ∈ v.tasks, implements t' = false → t'.needs ≠ [])
    (hI : ∀ t' ∈ v.tasks, ImplementingImplements t')
    (hR : ∀ t' ∈ v.tasks, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → ∀ r ∈ s.runs, r.task ≠ t'.id)
    (hJI : ∀ t' ∈ VersionRules.written s v, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → t'.joinedHead = "" →
      t'.joinedInputs = [])
    (hIA : ∀ u ∈ VersionRules.written s v, Rows.ImplementsAtSteps u) :
    JoinedHeadKept { s with tasks := VersionRules.written s v } := by
  obtain ⟨h1, h3, h4, h5⟩ := kept_written_tasks hK hN hP hI hJI
  refine ⟨h1, fun r hr u hu hid hrd => ?_, h3, h4, h5, hIA⟩
  obtain ⟨t, ht, hid', hk | ⟨hall, -, -, -⟩⟩ := mem_written hN hu
  · exact hK.2.1 r hr u hk hid hrd
  · exact absurd (hid.trans hid') (fun h => hR t ht hall r hr h.symm)

/-- The change a version or the judge opens (`VersionRules.openChange`): the runs cleared, each task kept but for its
mark of ended work and the verifying merge made done. -/
theorem kept_openChange {s : State} {w : List Task} (hP : ∀ u ∈ w, implements u = false → u.needs ≠ [])
    (hG : ∀ u ∈ w, JGt s.attests u) (hJ : ∀ u ∈ w, Reads s.attests u → u.joinedHead = "" → u.joinedInputs = [])
    (hI : ∀ u ∈ w, ImplementingImplements u)
    (hIA : ∀ u ∈ (VersionRules.openChange s w).tasks, Rows.ImplementsAtSteps u) :
    JoinedHeadKept (VersionRules.openChange s w) := by
  have hmem : ∀ u ∈ (VersionRules.openChange s w).tasks, ∃ t ∈ w,
      u = { t with endedUnmerged := stepsPassed t && (t.passedHead == "" || !onMain t),
                   state := if t.state == TaskVerifying then TaskDone else t.state } := fun u hu => by
    obtain ⟨t, ht, rfl⟩ := List.mem_map.mp hu
    exact ⟨t, ht, rfl⟩
  have himp : ∀ {u t : Task}, u.line = t.line → implements u = implements t := fun hl => by
    unfold implements; rw [hl]
  refine ⟨fun u hu hi => ?_, fun r hr => absurd hr List.not_mem_nil, fun u hu hr => ?_, fun u hu hr hj => ?_,
    fun u hu => ?_, hIA⟩
  all_goals obtain ⟨t, ht, rfl⟩ := hmem u hu
  · exact hP t ht hi
  · have hr' : Reads s.attests t := hr
    rcases hG t ht hr' with h | h | h | h | h | h
    · exact Or.inl h
    · exact Or.inr (Or.inl ⟨h.1, by dsimp only; rw [h.2]; rfl⟩)
    · exact Or.inr (Or.inr (Or.inl ⟨h.1, by dsimp only; rw [h.2]; rfl⟩))
    · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨by dsimp only; rw [h.1]; rfl, h.2.1, h.2.2⟩)))
    · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl (by dsimp only; rw [h]; rfl)))))
    · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl (by dsimp only; rw [h]; rfl)))))
  · exact hJ t ht hr hj
  · exact hI t ht

/-! ## The review handler's writes -/

/-- The engine's review handler, its task loaded and attesting an input where the field could read it. -/
theorem kept_reviewHandler {s : State} {at_ : Core.Time} {v : ReviewFact} (hK : JoinedHeadKept s)
    (hC : Rows.Contract s) (hl : LoadedState (s.tasks.getD (taskIndex s.tasks v.task).1 default))
    (hA : AttestsAnInput s v.task) : JoinedHeadKept (Workflow.reviewHandler s at_ v).1 :=
  JHOut.kept (jhOut_reviewHandler s at_ v hC.1 hK hA)
    (Writes.moves_reviewHandler hC.2.2 hl).frame.2.2.1 hK

/-- The engine's settle of a task's review round, its task loaded and attesting an input where the field reads it. -/
theorem kept_roundSettle {s : State} {at_ : Core.Time} {task : String} {before : Round} {said : String}
    {answered : Bool} (hK : JoinedHeadKept s) (hC : Rows.Contract s)
    (hl : LoadedState (s.tasks.getD (taskIndex s.tasks task).1 default)) (hA : AttestsAnInput s task) :
    JoinedHeadKept (Progress.roundSettle s at_ task before said answered).1 :=
  JHOut.kept (jhOut_roundSettle s at_ task before said answered hC.1 hK hA)
    (Writes.moves_roundSettle hC.2.2 hl).frame.2.2.1 hK

/-! ## Every write -/

/-- **Every engine write keeps `JoinedHeadKept`**, from a state that meets the rows' contract, to one that meets it (the
contract on acts, `ActsOK`, gives the latter): each write by its premises (`Fact.lean`). -/
theorem write_joinedHeadKept {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (hK : JoinedHeadKept s) (hC : Rows.Contract s) (hC' : Rows.Contract s') : JoinedHeadKept s' := by
  cases hw with
  | readAnswer i inputs hi _ _ hl _ => exact kept_readAnswer hK hi hl
  | joinAnswer i head inputs blocked _ _ hh => exact kept_joinAnswer hK hh
  | startRun r run rows _ h2 hrt _ _ _ _ _ _ hex =>
    exact kept_startRun hK hC.1 (fun t ht hid hat => (h2 t ht hid hat).2.2.1) hrt hex
  | runEnd => exact kept_congr hK rfl rfl rfl
  | gitHub s' _ hG => exact kept_gitHub hK hG
  | snapshot => exact kept_congr hK rfl rfl rfl
  | ancestry tasks hA => exact kept_ancestry hK hA
  | engineMove i t merger ra hi ht _ _ _ _ _ _ hU hnd _ _ _ hjh hwj hwa =>
    exact kept_engineMove hK hi ht hU hnd hjh hwj hwa
  | wanted => exact kept_congr hK rfl rfl rfl
  | endTasks ts leave hl hk _ => exact kept_endTasks hK hl hk
  | reviewHandler at_ v hl _ hA => exact kept_reviewHandler hK hC hl hA
  | roundSettle at_ task before said answered hl _ hA => exact kept_roundSettle hK hC hl hA
  | moved => exact kept_congr hK rfl rfl rfl
  | closeHeldWrite => exact kept_congr hK rfl rfl rfl
  | tell => exact kept_congr hK rfl rfl rfl
  | waitAttest i ra hi _ hrun _ _ _ _ _ _ _ => exact kept_congr (kept_waitAttest hK hrun) rfl rfl rfl
  | passHead i head passed hi _ _ _ _ hne _ _ hp => exact kept_passHead hK hne hp
  | joinAgain i hi _ _ _ _ => exact kept_joinAgain hK hi
  | readyJoin i hR => exact kept_readyJoin hK hR
  | runStarted tasks _ htl htk hat hwn hrun hin => exact kept_runStarted hK htl htk hat hwn hrun hin
  | signedOff => exact kept_congr hK rfl rfl rfl
  | signOffTaken => exact kept_congr hK rfl rfl rfl
  | retroOpens => exact kept_congr hK rfl rfl rfl
  | rowWrite => exact kept_congr hK rfl rfl rfl
  | replan tasks rows planRoles _ _ hkeep hnew hnd _ hP hI hR hJI =>
    exact kept_replan hK hC'.2.2 hC'.2.1 hkeep hnew hnd hP hI hR hJI
  | newRun s' st at_ line rs _ htasks _ _ _ _ _ himp hII heq =>
    exact kept_newRun htasks (by rw [heq]) (by rw [heq]) himp hII hC'.2.1
  | readmitCarried s' rs _ _ htl htk _ _ _ hs' _ =>
    exact kept_readmitCarried hK htl htk (by rw [hs']) (by rw [hs'])
  | treeClear s' _ _ _ hrl hrk htl htk hs' => exact kept_treeClear hK hrl hrk htl htk (by rw [hs'])
  | owner => exact kept_congr hK rfl rfl rfl
  | tree => exact kept_congr hK rfl rfl rfl
  | treeWaits => exact kept_congr hK rfl rfl rfl
  | childrenWaitEnd => exact kept_congr hK rfl rfl rfl
  | defaultPlanAtClose st at_ old line _ _ _ himp hI =>
    exact kept_defaultPlan hK himp hI (fun st hst => hC'.2.1 _ (List.mem_singleton_self _) st hst)
  | joinUnqueue i hi _ _ => exact kept_joinUnqueue hK hi

/-! ## Acts, closes, facts and runs -/

/-- **Every act list the contract on acts admits keeps `JoinedHeadKept`** and the rows' contract, each report's read
naming its commit, and ends where `final` holds: each event by the walk (`step_joinedHeadKept`), each write by
`write_joinedHeadKept`. -/
theorem acts_joinedHeadKept {guard : State → Act → Prop} {final : State → Prop} :
    ∀ (acts : List Act) (s : State) (P : List (String × Int64)), JoinedHeadKept s → Rows.Contract s →
      ActsOKN step guard final s P acts → ReadsCommit acts →
      JoinedHeadKept (runActs step s acts) ∧ Rows.Contract (runActs step s acts) ∧ final (runActs step s acts)
  | [], _, _, hK, hC, hA, _ => ⟨hK, hC, hA.2⟩
  | .event e :: acts, s, P, hK, hC, hA, hRC => by
    obtain ⟨-, hE, hR, -, hA⟩ := hA
    obtain ⟨hc, hRC⟩ := hRC
    exact acts_joinedHeadKept acts (step s e).1 _ (step_joinedHeadKept s e hC.1 hK hE.1 hR hc).1
      (MergedNeverBack.step_keeps_contract hC).2 hA hRC
  | .write s' :: acts, s, P, hK, hC, hA, hRC => by
    obtain ⟨-, Q, R, hw, hCs, -, -, -, hA⟩ := hA
    exact acts_joinedHeadKept acts s' _ (write_joinedHeadKept hw hK hC hCs.1) hCs.1 hA hRC

/-- An event of a kind that is neither a report nor a hand-off keeps `JoinedHeadKept` and the rows' contract. -/
theorem quiet_joinedHeadKept {s : State} {e : Event} (hK : JoinedHeadKept s) (hC : Rows.Contract s)
    (h1 : e.kind ≠ EventReport) (h2 : e.kind ≠ EventAwaitAgent) :
    JoinedHeadKept (step s e).1 ∧ Rows.Contract (step s e).1 :=
  ⟨(step_joinedHeadKept s e hC.1 hK (fun h => absurd h h2) (fun h => absurd h h1) (fun h => absurd h h1)).1,
    (MergedNeverBack.step_keeps_contract hC).2⟩

/-- **The close of a fact keeps `JoinedHeadKept`** and the rows' contract: its `Settle`, the engine's acts inside it, its
`AgentAvailable`. -/
theorem close_joinedHeadKept (s : State) (at_ : Core.Time) (mid : List Act) (hK : JoinedHeadKept s)
    (hC : Rows.Contract s) (hCl : CloseOKN step at_ mid s) (hRC : ReadsCommit mid) :
    JoinedHeadKept (closeFact step s at_ mid) ∧ Rows.Contract (closeFact step s at_ mid) := by
  obtain ⟨hK1, hC1⟩ := quiet_joinedHeadKept (e := NewSettle at_) hK hC (by decide) (by decide)
  obtain ⟨hK2, hC2, -⟩ := acts_joinedHeadKept mid _ [] hK1 hC1 hCl.2 hRC
  exact quiet_joinedHeadKept hK2 hC2 (by decide) (by decide)

/-- **Every fact keeps `JoinedHeadKept`** and the rows' contract, its acts and its close's acts as `FactActsN` admits
them, each report's read naming its commit. -/
theorem factOf_joinedHeadKept {s : State} {acts : List Act} {at_ : Core.Time} {mid : List Act}
    (hK : JoinedHeadKept s) (hC : Rows.Contract s) (hF : FactActsN step at_ mid s [] acts)
    (hRC : ReadsCommit acts ∧ ReadsCommit mid) :
    JoinedHeadKept (factOf step s acts at_ mid) ∧ Rows.Contract (factOf step s acts at_ mid) := by
  obtain ⟨hK1, hC1, hCl⟩ := acts_joinedHeadKept acts s [] hK hC hF hRC.1
  exact close_joinedHeadKept _ at_ mid hK1 hC1 hCl hRC.2

end JHWalk
end Workflow
