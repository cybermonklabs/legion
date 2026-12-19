import Cores.Workflow.ProgressPassedNoMerge
import Cores.Workflow.ProgressJoinedHead
import Cores.Workflow.ProgressSelfCoveredStep5
import Cores.Workflow.ProgressReportFrame
import Cores.Workflow.StaleEvidenceOnce
import Cores.Workflow.OwnHeadRead
import Cores.Workflow.OutOfWorkflowFrame

/-!
# The core keeps `JoinedHeadKept` (INFRA-6532)

The walk is `ProgressPassedNoMerge.lean`'s (itself `DoneOnlyWalk.lean`'s), for the joined head of a task the field reads
(`Progress.JoinedHead.Reads`: on a plan that attests, a task that implements nothing whose step places end at an
acceptance). `KeepsJH a b`: `b` keeps `a`'s task count, each task's shape (`DoneOnly.shape`), and each task as `TaskJH`
says: where the field reads it, its joined head is empty just where `a`'s is, and where `a`'s is empty it stands as
`Unjoined` says (waiting for its join, unstarted, or ended); and every run of `b` is `a`'s or of a task whose joined head
`a` holds (`HasHead`). A task moves out of `Unjoined`, or gains a run, only where its joined head is known (`HasHead`): the
report's own task (its run, `ReportFresh`, and `RunJ`), a task the settle moves (it waits for its attestation), a task
released from its agent's wait or its children's hold. The joined head a report writes is its commit, not empty
(`ReadsCommit`), and only of the report's own task.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly

namespace JHWalk

open Progress.JoinedHead

/-- The task at `j` of `a` has a joined head where the field reads it. -/
def HasHead (a : State) (j : Nat) : Prop :=
  Reads a.attests (a.tasks.getD j default) → (a.tasks.getD j default).joinedHead ≠ ""

/-- A task the field lets stand with no joined head: running and waiting for its join, or for its attestation at or past
its first attesting place, unstarted, or ended. -/
def Unjoined (T : Task) : Prop :=
  (T.wait = WaitJoin ∧ T.state = TaskRunning) ∨
    (T.wait = WaitAttestation ∧ T.state = TaskRunning ∧ firstAttesting T ≤ T.«at») ∨
    Progress.Unstarted T ∨ T.state = TaskDone ∨ T.state = TaskVerifying

/-- What `a`'s task at `i` gives the walk where the field reads it: with no joined head, no joined inputs (`InputsJ`) and
no passed head (`PassedJ`), and a need (the plan contract). -/
def RefJH (u : Task) : Prop := (u.joinedHead = "" → u.joinedInputs = [] ∧ u.passedHead = "") ∧ u.needs ≠ []

/-- `T`, written at index `i` of a stepping from `a`: `a`'s task there in shape; where the field reads it, out of
`Unjoined` only where `a`'s task had a joined head (`HasHead`), with no joined head exactly where `a`'s task had none,
then with its joined inputs and passed head, no run of `a` of its id at or before its place, and done only where `a`'s
task was (no function this walk covers writes the head of a task that implements nothing but over a head, the engine's
move on at an approval's head; the one that writes a head over none, `keepAttestations`, writes a report's commit, and
the report's walk anchors after it; a task with no joined head moves only back, to its first attesting place, or is
rerun from done there); and `a`'s task there as `RefJH` says. -/
def TaskJH (a : State) (i : Nat) (T : Task) : Prop :=
  shape T = shape (a.tasks.getD i default) ∧
    (Reads a.attests (a.tasks.getD i default) →
      (¬ Unjoined T → (a.tasks.getD i default).joinedHead ≠ "") ∧
        ((a.tasks.getD i default).joinedHead = "" ↔ T.joinedHead = "") ∧
        ((a.tasks.getD i default).joinedHead = "" → T.joinedInputs = (a.tasks.getD i default).joinedInputs ∧
          T.passedHead = (a.tasks.getD i default).passedHead ∧
          (∀ r ∈ a.runs, r.task = (a.tasks.getD i default).id → r.place ≤ T.«at» → False) ∧
          (isDone T = true → isDone (a.tasks.getD i default) = true)) ∧
          RefJH (a.tasks.getD i default))

theorem reads_shape {b : Bool} {u v : Task} (h : shape u = shape v) : Reads b u ↔ Reads b v := by
  have hi := implements_shape h
  have hl := (shape_eq h).2.2
  exact ⟨fun ⟨h1, h2, h3⟩ => ⟨h1, hi ▸ h2, lastAccept_line hl.symm h3⟩,
    fun ⟨h1, h2, h3⟩ => ⟨h1, hi.symm ▸ h2, lastAccept_line hl h3⟩⟩

/-- The head `a`'s task at `i` had, read off a written task out of `Unjoined`. -/
theorem TaskJH.hasHead {a : State} {i : Nat} {t : Task} (hT : TaskJH a i t) (hnu : ¬ Unjoined t) : HasHead a i :=
  fun hr => (hT.2 hr).1 hnu

/-- A write that keeps the joined head and inputs and the passed head, out of `Unjoined` only where `a`'s task had a
joined head, at a place no run of `a` of its id reaches where it has none, done only where `t` was. -/
theorem TaskJH.keepGen {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead)
    (hF : Reads a.attests (a.tasks.getD i default) → ¬ Unjoined T → (a.tasks.getD i default).joinedHead ≠ "")
    (hrun : Reads a.attests (a.tasks.getD i default) → (a.tasks.getD i default).joinedHead = "" →
      ∀ r ∈ a.runs, r.task = (a.tasks.getD i default).id → r.place ≤ T.«at» → False)
    (hdn : isDone T = true → isDone t = true) (hji : T.joinedInputs = t.joinedInputs := by rfl)
    (hph : T.passedHead = t.passedHead := by rfl) : TaskJH a i T :=
  ⟨hsh.trans hT.1, fun hr => ⟨hF hr, by rw [hjh]; exact (hT.2 hr).2.1,
    fun h => ⟨hji.trans ((hT.2 hr).2.2.1 h).1, hph.trans ((hT.2 hr).2.2.1 h).2.1, hrun hr h,
      fun hd => ((hT.2 hr).2.2.1 h).2.2.2 (hdn hd)⟩, (hT.2 hr).2.2.2⟩⟩

/-- `keepGen` at or before the written task's place. -/
theorem TaskJH.keepAt {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead)
    (hF : Reads a.attests (a.tasks.getD i default) → ¬ Unjoined T → (a.tasks.getD i default).joinedHead ≠ "")
    (hle : T.«at» ≤ t.«at») (hdn : isDone T = true → isDone t = true)
    (hji : T.joinedInputs = t.joinedInputs := by rfl) (hph : T.passedHead = t.passedHead := by rfl) : TaskJH a i T :=
  hT.keepGen hsh hjh hF (fun hr h r hr' he hp => ((hT.2 hr).2.2.1 h).2.2.1 r hr' he (Int64.le_trans hp hle)) hdn
    hji hph

/-- A write that keeps the joined head and inputs, the passed head and the place, out of `Unjoined` only where `a`'s
task had a joined head. -/
theorem TaskJH.keep {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead)
    (hF : Reads a.attests (a.tasks.getD i default) → ¬ Unjoined T → (a.tasks.getD i default).joinedHead ≠ "")
    (hdn : isDone T = true → isDone t = true) (hat : T.«at» = t.«at» := by rfl)
    (hji : T.joinedInputs = t.joinedInputs := by rfl) (hph : T.passedHead = t.passedHead := by rfl) : TaskJH a i T :=
  hT.keepAt hsh hjh hF (by rw [hat]; exact Int64.le_refl _) hdn hji hph

/-- A running task is not done. -/
theorem isDone_running {T : Task} (h : T.state = TaskRunning) : isDone T = false := by
  unfold isDone; rw [h]; decide

/-- A write of a non-empty joined head over a task whose index had a joined head in `a` (the engine's move on, at
an approval's head). -/
theorem TaskJH.newHeadH {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hH : HasHead a i) (hj : T.joinedHead ≠ "") : TaskJH a i T :=
  ⟨hsh.trans hT.1, fun hr => ⟨fun _ => hH hr, ⟨fun h => absurd h (hH hr), fun h => absurd h hj⟩,
    fun h => absurd h (hH hr), (hT.2 hr).2.2.2⟩⟩

theorem TaskJH.congr {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead) (hw : T.wait = t.wait) (hst : T.state = t.state) (hat : T.«at» = t.«at»)
    (hji : T.joinedInputs = t.joinedInputs := by rfl) (hph : T.passedHead = t.passedHead := by rfl) :
    TaskJH a i T :=
  hT.keep hsh hjh (fun hr hnu => (hT.2 hr).1 fun hU => hnu (by
    have hf : firstAttesting T = firstAttesting t :=
      MergedNeverBack.firstAttesting_of_line (shape_eq hsh).2.2
    unfold Unjoined Progress.Unstarted at hU ⊢
    rw [hw, hst, hat, hf]
    exact hU)) (fun hd => by unfold isDone at hd ⊢; rw [← hst]; exact hd) hat hji hph

/-- A write that keeps a done or verifying task ended. -/
theorem TaskJH.ended {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead) (hst : T.state = TaskDone ∨ T.state = TaskVerifying) (hd : isDone t = true)
    (hat : T.«at» = t.«at» := by rfl) (hji : T.joinedInputs = t.joinedInputs := by rfl)
    (hph : T.passedHead = t.passedHead := by rfl) : TaskJH a i T :=
  hT.keep hsh hjh (fun _ hnu => absurd (Or.inr (Or.inr (Or.inr hst))) hnu) (fun _ => hd) hat hji hph

theorem TaskJH.joinWait {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead) (hw : T.wait = WaitJoin) (hst : T.state = TaskRunning)
    (hat : T.«at» = t.«at» := by rfl) (hji : T.joinedInputs = t.joinedInputs := by rfl)
    (hph : T.passedHead = t.passedHead := by rfl) : TaskJH a i T :=
  hT.keep hsh hjh (fun _ hnu => absurd (Or.inl ⟨hw, hst⟩) hnu)
    (fun hd => absurd ((isDone_running hst).symm.trans hd) (by decide)) hat hji hph

/-- A write that makes a task wait for its attestation, at or past its first attesting place. -/
theorem TaskJH.attestWait {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead) (hw : T.wait = WaitAttestation) (hst : T.state = TaskRunning)
    (hf : firstAttesting T ≤ T.«at») (hat : T.«at» = t.«at» := by rfl)
    (hji : T.joinedInputs = t.joinedInputs := by rfl) (hph : T.passedHead = t.passedHead := by rfl) :
    TaskJH a i T :=
  hT.keep hsh hjh (fun _ hnu => absurd (Or.inr (Or.inl ⟨hw, hst, hf⟩)) hnu)
    (fun hd => absurd ((isDone_running hst).symm.trans hd) (by decide)) hat hji hph

/-- A rejoin to the first attesting place (`rejoinAttester`, `SettleAttest.Rejoined`) of a task that stood there or past
it where it has no joined head: it waits for its join, back or at its place. -/
theorem TaskJH.rejoinBack {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead) (hw : T.wait = WaitJoin) (hst : T.state = TaskRunning)
    (hle : Reads a.attests (a.tasks.getD i default) → (a.tasks.getD i default).joinedHead = "" → T.«at» ≤ t.«at»)
    (hji : T.joinedInputs = t.joinedInputs := by rfl) (hph : T.passedHead = t.passedHead := by rfl) :
    TaskJH a i T :=
  hT.keepGen hsh hjh (fun _ hnu => absurd (Or.inl ⟨hw, hst⟩) hnu)
    (fun hr h r hr' he hp => ((hT.2 hr).2.2.1 h).2.2.1 r hr' he (Int64.le_trans hp (hle hr h)))
    (fun hd => absurd ((isDone_running hst).symm.trans hd) (by decide)) hji hph

/-- A rejoin of a task waiting for its attestation, running: where it has no joined head, it stands at or past its first
attesting place (`Unjoined`), so the rejoin moves it back. -/
theorem TaskJH.rejoinWaiting {a : State} {i : Nat} {t : Task} (hT : TaskJH a i t) (hw : t.wait = WaitAttestation)
    (hst : t.state = TaskRunning) :
    Reads a.attests (a.tasks.getD i default) → (a.tasks.getD i default).joinedHead = "" → firstAttesting t ≤ t.«at» := by
  intro hr h
  by_cases hU : Unjoined t
  · rcases hU with ⟨hw', -⟩ | ⟨-, -, hf⟩ | ⟨-, hw', -⟩ | hd | hd
    · rw [hw] at hw'; exact absurd hw' (by decide)
    · exact hf
    · rw [hw] at hw'; exact absurd hw' (by decide)
    · rw [hst] at hd; exact absurd hd (by decide)
    · rw [hst] at hd; exact absurd hd (by decide)
  · exact absurd h ((hT.2 hr).1 hU)

/-- A write that keeps the joined head and inputs of a task whose index had a joined head in `a`. -/
theorem TaskJH.headed {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead) (hH : HasHead a i) : TaskJH a i T :=
  ⟨hsh.trans hT.1, fun hr => ⟨fun _ => hH hr, by rw [hjh]; exact (hT.2 hr).2.1, fun h => absurd h (hH hr),
    (hT.2 hr).2.2.2⟩⟩

/-- A write of a task that stood out of `Unjoined`, keeping its joined head. -/
theorem TaskJH.stood {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hjh : T.joinedHead = t.joinedHead) (hnu : ¬ Unjoined t) : TaskJH a i T :=
  hT.headed hsh hjh (hT.hasHead hnu)

/-- A write of a task the field does not read. -/
theorem TaskJH.unread {a : State} {i : Nat} {t T : Task} (hT : TaskJH a i t) (hsh : shape T = shape t)
    (hn : ¬ Reads a.attests (a.tasks.getD i default)) : TaskJH a i T :=
  ⟨hsh.trans hT.1, fun hr => absurd hr hn⟩

/-- `firstAttesting`'s loop from place `k + 1` stops at or before any step from `k` on that attests. -/
theorem firstAttesting_loop_le (t : Task) : ∀ (l : List LineStep) (k : Nat),
    (∀ i < l.length, l.getD i default = t.line.getD (k + i) default) → k + l.length ≤ t.line.length →
    ∀ j, k ≤ j → j < k + l.length → (t.line.getD j default).attests = true →
    ∃ m, m ≤ j ∧ (forIn (m := Id) l ((none : Option Int64), Int64.ofNat (k + 1)) Progress.Heads.firstStep).fst =
      some (Int64.ofNat (m + 1)) := by
  intro l
  induction l with
  | nil => intro k _ _ j hk hj _; simp at hj; omega
  | cons x xs ih =>
    intro k hl hk j hkj hj ha
    simp only [List.length_cons] at hk hj
    have hx0 : x = t.line.getD k default := by simpa using hl 0 (by simp)
    rw [List.forIn_cons]
    by_cases hx : x.attests = true
    · simp only [Progress.Heads.firstStep, hx, ↓reduceIte]
      exact ⟨k, hkj, rfl⟩
    · simp only [Progress.Heads.firstStep, hx, Bool.false_eq_true, ↓reduceIte]
      have e : Int64.ofNat (k + 1) + 1 = Int64.ofNat (k + 1 + 1) := by
        rw [Int64.ofNat_add (k + 1) 1]; rfl
      show ∃ m, m ≤ j ∧
        (forIn xs ((none : Option Int64), Int64.ofNat (k + 1) + 1) Progress.Heads.firstStep).fst = _
      rw [e]
      have hjk : k + 1 ≤ j := by
        rcases Nat.lt_or_ge k j with h | h
        · omega
        · have hjk' : j = k := by omega
          subst hjk'
          rw [← hx0] at ha
          exact absurd ha hx
      exact ih (k + 1) (fun i hi => by
        have := hl (i + 1) (by simp; omega)
        simp only [List.getD_cons_succ] at this
        rw [this]; congr 1; omega) (by omega) j hjk (by omega) ha

/-- The first attesting place is at or before the place of any step that attests. -/
theorem firstAttesting_le (t : Task) {j : Nat} (hj : j < t.line.length) (ha : (t.line.getD j default).attests = true)
    (hN : t.line.length < 2 ^ 62) : firstAttesting t ≤ Int64.ofNat (j + 1) := by
  unfold firstAttesting
  simp only [Id.run]
  have hb : (fun step (r : Option Int64 × Int64) =>
      if step.attests = true then (pure (ForInStep.done (some r.snd, r.snd)) : Id _)
      else pure (ForInStep.yield (none, r.snd + 1))) = Progress.Heads.firstStep := rfl
  rw [hb]
  obtain ⟨m, hm, he⟩ := firstAttesting_loop_le t t.line 0 (fun i _ => by simp) (by omega) j (by omega) (by omega) ha
  have e1 : Int64.ofNat (0 + 1) = 1 := rfl
  rw [e1] at he
  generalize forIn (m := Id) t.line ((none : Option Int64), (1 : Int64)) Progress.Heads.firstStep = st at he ⊢
  rcases st with ⟨o, p⟩
  simp only at he
  subst he
  show Int64.ofNat (m + 1) ≤ Int64.ofNat (j + 1)
  exact (Int64.ofNat_le_iff_le (by omega) (by omega)).2 (by omega)

/-- The first attesting place is at or before any place of the line whose step attests. -/
theorem firstAttesting_le_place {t : Task} {p : Int64} (hok : (stepAt t p).2 = true)
    (ha : (stepAt t p).1.attests = true) (hN : t.line.length < 2 ^ 62) : firstAttesting t ≤ p := by
  obtain ⟨h1, h2⟩ := SelfCovStep.stepAt_ok hok
  have hlo : 1 ≤ p.toInt := by
    have := mt (Int64.lt_iff_toInt_lt.2) h1
    have e : (1 : Int64).toInt = 1 := by decide
    omega
  have hhi : p.toInt ≤ (t.line.length : Int) := by
    have := mt (Int64.lt_iff_toInt_lt.2) h2
    rw [Int64.toInt_ofNat_of_lt (by omega)] at this
    omega
  obtain ⟨j, hj⟩ : ∃ j : Nat, p.toInt = (j : Int) + 1 := ⟨(p.toInt - 1).toNat, by omega⟩
  have hjl : j < t.line.length := by omega
  have hp : p = Int64.ofNat (j + 1) := by
    apply Int64.toInt_inj.1
    rw [Int64.toInt_ofNat_of_lt (by omega)]
    push_cast
    exact hj
  subst hp
  rw [Rows.stepAt_place t hjl hN] at ha
  exact firstAttesting_le t hjl ha hN

/-- An attesting step's place, where it attests an input, is at or past the task's first attesting place. -/
theorem firstAttesting_le_attested {s : State} {t : Task} {p : Int64} (h : attestedInputs s t p ≠ [])
    (hN : t.line.length < 2 ^ 62) : firstAttesting t ≤ p := by
  unfold attestedInputs at h
  split at h
  · exact absurd rfl h
  · dsimp only at h
    split at h
    · exact absurd rfl h
    · rename_i hc
      simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false] at hc
      exact firstAttesting_le_place hc.1 hc.2 hN

end JHWalk

open JHWalk
open Progress.JoinedHead (Reads)


/-- The runs `R` of a stepping from `a`: each is a run of `a` in its task and place, or of a task whose joined head `a`
holds (`HasHead`). -/
def RunsJH (a : Stepping) (R : List Run) : Prop :=
  ∀ r ∈ R, (∃ r0 ∈ a.s.runs, r0.task = r.task ∧ r0.place = r.place) ∨
    ∀ j < a.s.tasks.length, (a.s.tasks.getD j default).id = r.task → HasHead a.s j

/-- Runs written with their tasks and places kept. -/
theorem RunsJH.map {a : Stepping} {R : List Run} (h : RunsJH a R) {f : Run → Run}
    (hf : ∀ r, (f r).task = r.task) (hp : ∀ r, (f r).place = r.place) : RunsJH a (R.map f) := by
  intro r hr
  obtain ⟨r1, hr1, rfl⟩ := List.mem_map.1 hr
  rw [hf, hp]
  exact h r1 hr1

/-- The task at an id whose index held a joined head in `a`: every index of that id. -/
theorem hasHead_of_id {a : State} (hN : (a.tasks.map (·.id)).Nodup) {id : String}
    (hH : HasHead a (taskIndex a.tasks id).1) :
    ∀ j < a.tasks.length, (a.tasks.getD j default).id = id → HasHead a j := fun j hj hid => by
  rw [← hid, Rows.taskIndex_nodup hN hj] at hH
  exact hH

/-- `b` keeps `a`'s task count and shapes, holds each task as `TaskJH` says, and its runs as `RunsJH` says. -/
def KeepsJH (a b : Stepping) : Prop :=
  (a.s.tasks.map (·.id)).Nodup ∧ b.s.tasks.length = a.s.tasks.length ∧
    (∀ i, TaskJH a.s i (b.s.tasks.getD i default)) ∧ RunsJH a b.s.runs

/-- A task the stepping from `a` enters: `a`'s task of its id in shape, and as `TaskJH` says. -/
abbrev EnterJH (a : Stepping) (t : Task) : Prop := TaskJH a.s (taskIndex a.s.tasks t.id).1 t

/-- The task of `t`'s id has a joined head in `a` where the field reads it. -/
abbrev EnterHead (a : Stepping) (t : Task) : Prop := HasHead a.s (taskIndex a.s.tasks t.id).1

/-- Each task of `a` keeps the field (`JGt`), and where the field reads it, it is as `RefJH` says and, with no joined
head, no run of its id stands at or before its place (`RunJ`), so the walk starts at `a`. -/
def StartsJH (a : Stepping) : Prop :=
  ∀ i, Progress.JoinedHead.JGt a.s.attests (a.s.tasks.getD i default) ∧
    (Reads a.s.attests (a.s.tasks.getD i default) → RefJH (a.s.tasks.getD i default) ∧
      ((a.s.tasks.getD i default).joinedHead = "" → ∀ r ∈ a.s.runs, r.task = (a.s.tasks.getD i default).id →
        r.place ≤ (a.s.tasks.getD i default).«at» → False))

theorem TaskJH.refl {a : State} {i : Nat}
    (h : Progress.JoinedHead.JGt a.attests (a.tasks.getD i default))
    (hR : Reads a.attests (a.tasks.getD i default) → RefJH (a.tasks.getD i default) ∧
      ((a.tasks.getD i default).joinedHead = "" → ∀ r ∈ a.runs, r.task = (a.tasks.getD i default).id →
        r.place ≤ (a.tasks.getD i default).«at» → False)) :
    TaskJH a i (a.tasks.getD i default) := by
  refine ⟨rfl, fun hr => ⟨fun hnu => ?_, Iff.rfl, fun hj => ⟨rfl, rfl, (hR hr).2 hj, id⟩, (hR hr).1⟩⟩
  rcases h hr with h1 | h1 | h1 | h1 | h1 | h1
  · exact h1
  · exact absurd (Or.inl h1) hnu
  · exact absurd (Or.inr (Or.inl h1)) hnu
  · exact absurd (Or.inr (Or.inr (Or.inl h1))) hnu
  · exact absurd (Or.inr (Or.inr (Or.inr (Or.inl h1)))) hnu
  · exact absurd (Or.inr (Or.inr (Or.inr (Or.inr h1)))) hnu

theorem KeepsJH.refl (a : Stepping) (hN : (a.s.tasks.map (·.id)).Nodup) (hS : StartsJH a) : KeepsJH a a :=
  ⟨hN, rfl, fun i => TaskJH.refl (hS i).1 (hS i).2, fun r hr => Or.inl ⟨r, hr, rfl, rfl⟩⟩

theorem KeepsJH.task {a b : Stepping} (h : KeepsJH a b) (i : Nat) : TaskJH a.s i (b.s.tasks.getD i default) :=
  h.2.2.1 i

theorem KeepsJH.runs {a b : Stepping} (h : KeepsJH a b) : RunsJH a b.s.runs := h.2.2.2

theorem KeepsJH.shapes {a b : Stepping} (h : KeepsJH a b) : b.s.tasks.map shape = a.s.tasks.map shape := by
  refine List.ext_getElem (by simp [h.2.1]) fun i h1 h2 => ?_
  have := (h.task i).1
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1),
    List.getElem?_eq_getElem (by simpa using h2), Option.getD_some] at this
  simpa using this

theorem KeepsJH.ids {a b : Stepping} (h : KeepsJH a b) : b.s.tasks.map (·.id) = a.s.tasks.map (·.id) :=
  ids_of_shape h.shapes

theorem KeepsJH.index {a b : Stepping} (h : KeepsJH a b) (id : String) :
    taskIndex b.s.tasks id = taskIndex a.s.tasks id :=
  SettleAttest.taskIndex_ids h.ids id

theorem KeepsJH.nodup {a b : Stepping} (h : KeepsJH a b) : (b.s.tasks.map (·.id)).Nodup := by
  rw [h.ids]; exact h.1

/-- The head the reference held at the index a stepping the walk reaches finds for a task the reference entered. -/
theorem EnterHead.of_eq {a y : Stepping} {t : Task} {j : Nat} {b : Bool} (hy : KeepsJH a y) (hH : EnterHead a t)
    (he : taskIndex y.s.tasks t.id = (j, b)) : HasHead a.s j := by
  have e := congrArg Prod.fst he
  rw [hy.index] at e
  dsimp only at e
  show HasHead a.s j
  rw [← e]
  exact hH

/-- A record update that keeps the tasks and the runs. -/
theorem KeepsJH.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KeepsJH a x)
    (ht : S.tasks = x.s.tasks) (hr : S.runs = x.s.runs) : KeepsJH a { s := S, effects := E, «at» := t } :=
  ⟨h.1, by rw [ht]; exact h.2.1, fun i => by rw [ht]; exact h.task i, by rw [hr]; exact h.runs⟩

/-- A record update that writes one task `TaskJH` holds of, and keeps the runs. -/
theorem KeepsJH.put {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KeepsJH a x) (ht : S.tasks = putTask x.s.tasks i T) (hr : S.runs = x.s.runs) (hT : TaskJH a.s i T) :
    KeepsJH a { s := S, effects := E, «at» := t } := by
  refine ⟨h.1, by rw [ht, putTask, List.length_set]; exact h.2.1, fun j => ?_, by rw [hr]; exact h.runs⟩
  rw [ht, putTask]
  by_cases hij : i = j
  · subst hij
    by_cases hi : i < x.s.tasks.length
    · rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
      exact hT
    · rw [List.set_eq_of_length_le (by omega)]
      exact h.task i
  · rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hij, ← List.getD_eq_getElem?_getD]
    exact h.task j

/-- A record update that adds a run of a task whose joined head `a` holds, and keeps the tasks. -/
theorem KeepsJH.putRun {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {run : Run}
    (h : KeepsJH a x) (ht : S.tasks = x.s.tasks) (hr : S.runs = putRun x.s.runs run)
    (hH : ∀ j < a.s.tasks.length, (a.s.tasks.getD j default).id = run.task → HasHead a.s j) :
    KeepsJH a { s := S, effects := E, «at» := t } := by
  refine ⟨h.1, by rw [ht]; exact h.2.1, fun i => by rw [ht]; exact h.task i, fun r hr' => ?_⟩
  rw [hr] at hr'
  rcases Workflow.mem_put hr' with hm | he
  · exact h.runs r hm
  · subst he; exact Or.inr hH

/-- A task freshly read by its id from a stepping from `a` is entered as `EnterJH` reads it. -/
theorem KeepsJH.fresh_id {a x : Stepping} (h : KeepsJH a x) (id : String) :
    EnterJH a (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by
  have hi := Rows.taskIndex_getD_self x.s.tasks id
  show TaskJH a.s (taskIndex a.s.tasks (x.s.tasks.getD (taskIndex x.s.tasks id).1 default).id).1 _
  rw [← h.index, hi]
  exact h.task _

/-- The head the reference held at an id, read off a task freshly read by that id. -/
theorem EnterHead.fresh_id {a x : Stepping} (h : KeepsJH a x) {id : String}
    (hH : HasHead a.s (taskIndex a.s.tasks id).1) : EnterHead a (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by
  show HasHead a.s (taskIndex a.s.tasks (x.s.tasks.getD (taskIndex x.s.tasks id).1 default).id).1
  rw [← h.index, Rows.taskIndex_getD_self x.s.tasks id, h.index]
  exact hH

/-- The head the reference held at an index, read off a task freshly read at that index. -/
theorem EnterHead.fresh_at {a x : Stepping} (h : KeepsJH a x) {ti : Nat} (hti : ti < x.s.tasks.length)
    (hH : HasHead a.s ti) : EnterHead a (x.s.tasks.getD ti default) := by
  show HasHead a.s (taskIndex a.s.tasks (x.s.tasks.getD ti default).id).1
  rw [← h.index, Rows.taskIndex_nodup h.nodup hti]
  exact hH

/-- A task freshly read at an index of a stepping from `a` is entered as `EnterJH` reads it. -/
theorem KeepsJH.fresh_at {a x : Stepping} (h : KeepsJH a x) {ti : Nat} (hti : ti < x.s.tasks.length) :
    EnterJH a (x.s.tasks.getD ti default) := by
  show TaskJH a.s (taskIndex a.s.tasks (x.s.tasks.getD ti default).id).1 _
  rw [← h.index, Rows.taskIndex_nodup h.nodup hti]
  exact h.task ti

/-- An entered task written with its joined head kept, where the reference held a joined head at its id. -/
theorem EnterJH.headed {a : Stepping} {t t' : Task} (ht : EnterJH a t) (hsh : shape t' = shape t)
    (hjh : t'.joinedHead = t.joinedHead) (hH : EnterHead a t) : EnterJH a t' := by
  show TaskJH a.s (taskIndex a.s.tasks t'.id).1 t'
  rw [(shape_eq hsh).1]
  exact TaskJH.headed ht hsh hjh hH

theorem EnterJH.congr {a : Stepping} {t t' : Task} (ht : EnterJH a t) (hsh : shape t' = shape t)
    (hjh : t'.joinedHead = t.joinedHead) (hw : t'.wait = t.wait) (hst : t'.state = t.state) (hat : t'.«at» = t.«at»)
    (hji : t'.joinedInputs = t.joinedInputs := by rfl) (hph : t'.passedHead = t.passedHead := by rfl) :
    EnterJH a t' := by
  show TaskJH a.s (taskIndex a.s.tasks t'.id).1 t'
  rw [(shape_eq hsh).1]
  exact TaskJH.congr ht hsh hjh hw hst hat hji hph

/-- A task read from one stepping from `a` at the index another finds for an id is entered as `EnterJH` reads it. -/
theorem EnterJH.fresh {a y z : Stepping} (hy : KeepsJH a y) (hz : KeepsJH a z) (id : String) :
    EnterJH a (y.s.tasks.getD (taskIndex z.s.tasks id).1 default) := by
  rw [hz.index, ← hy.index]
  exact KeepsJH.fresh_id hy id

/-- A task read from the reference at the index of an id is entered as `EnterJH` reads it. -/
theorem EnterJH.fresh_ref {s : State} {E : List Effect} {t : Core.Time} (hN : (s.tasks.map (·.id)).Nodup)
    (hS : StartsJH { s, effects := E, «at» := t }) (id : String) :
    EnterJH { s, effects := E, «at» := t } (s.tasks.getD (taskIndex s.tasks id).1 default) :=
  KeepsJH.fresh_id (KeepsJH.refl { s, effects := E, «at» := t } hN hS) id

/-! ### The joined head the core writes -/

theorem isStepPlace_zero (t : Task) : isStepPlace t 0 = false := by
  rw [Progress.Heads.isStepPlace_eq]
  have : stepAt t 0 = (default, false) := by unfold stepAt; simp
  rw [this]; rfl

/-- The record of a pass keeps the joined head of a task that implements nothing whose step places end at an
acceptance: it records only at that acceptance, where the head is the joined head (`passHead`'s sign-off case). -/
theorem passRecorded_jh (st : Stepping) (ti : Nat) (hi : implements (st.s.tasks.getD ti default) = false)
    (hl : Progress.JoinedHead.LastAccept (st.s.tasks.getD ti default)) :
    (SettleFrame.passRecorded st ti).1.joinedHead = (st.s.tasks.getD ti default).joinedHead ∧
      (SettleFrame.passRecorded st ti).1.wait = (st.s.tasks.getD ti default).wait ∧
      (SettleFrame.passRecorded st ti).1.«at» = (st.s.tasks.getD ti default).«at» ∧
      (SettleFrame.passRecorded st ti).1.joinedInputs = (st.s.tasks.getD ti default).joinedInputs := by
  have h0 : lastImplementation (st.s.tasks.getD ti default) = 0 := lastImplementation_of_implements hi
  generalize hT : st.s.tasks.getD ti default = T at hi hl h0 ⊢
  unfold SettleFrame.passRecorded
  dsimp only
  simp only [← List.getD_eq_getElem?_getD, hT]
  split
  · rename_i hc
    simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq, bne_iff_ne, ne_eq] at hc
    obtain ⟨⟨⟨-, hs⟩, -⟩, hor⟩ := hc
    have hat0 : T.«at» ≠ 0 := fun h => by
      rw [h, isStepPlace_zero] at hs; exact absurd hs (by decide)
    have hlast : isStepPlace T (T.«at» + 1) = false := by
      rcases hor with h | h
      · exact absurd (h0 ▸ h) hat0
      · simpa using h.2
    have hph : (stepAt T T.«at»).1.phase = Accepting := hl.2 _ hs hlast
    have hhead : ∀ row, passHead T (stepAt T T.«at»).1 row = T.joinedHead := fun row => by
      unfold passHead; simp [hph, hi]
    split <;> simp [hhead]
  · exact ⟨rfl, rfl, rfl, rfl⟩

/-- `joinedOf` writes the report's commit as the joined head, and keeps the task's place, state and wait. -/
theorem joinedOf_fields (u : Task) (r : Report) :
    (joinedOf u r).joinedHead = r.commit ∧ (joinedOf u r).wait = u.wait ∧ (joinedOf u r).state = u.state ∧
      (joinedOf u r).«at» = u.«at» := by
  unfold joinedOf
  refine forIn_inv (fun t : Task => t.joinedHead = r.commit ∧ t.wait = u.wait ∧ t.state = u.state ∧ t.«at» = u.«at»)
    ⟨rfl, rfl, rfl, rfl⟩ ?_
  intro _ _ b hb
  dsimp only
  split
  · exact hb
  · exact hb

/-- A task that has a last implementing place implements. -/
theorem implements_of_lastImplementation {t : Task} (h : lastImplementation t ≠ 0) : implements t = true := by
  cases hi : implements t
  · exact absurd (lastImplementation_of_implements hi) h
  · rfl

/-- A task that implements is one the field does not read. -/
theorem not_reads_of_implements {b : Bool} {t : Task} (h : implements t = true) :
    ¬ Progress.JoinedHead.Reads b t := fun hr => by rw [hr.2.1] at h; exact absurd h (by decide)

/-! ### The functions that keep the tasks -/

theorem KeepsJH.emit {a x : Stepping} {f : Effect} (h : KeepsJH a x) : KeepsJH a (emit x f).2 := by
  rw [emit_eq]; exact KeepsJH.mk h rfl rfl

theorem KeepsJH.spend {a x : Stepping} {r : Report} (h : KeepsJH a x) : KeepsJH a (spend x r) :=
  KeepsJH.mk h rfl rfl

theorem KeepsJH.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KeepsJH a x) : KeepsJH a (owe x k o) := by
  rw [owe_eq]; exact KeepsJH.mk h rfl rfl

theorem KeepsJH.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KeepsJH a x) :
    KeepsJH a (mootOwed x m by_) := by
  rw [mootOwed_eq]; exact KeepsJH.mk h rfl rfl

theorem KeepsJH.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KeepsJH a x) :
    KeepsJH a (closeOwed x m outcome) := by
  rw [closeOwed_eq]; exact KeepsJH.mk h rfl rfl

theorem KeepsJH.tellEnded {a x : Stepping} {n : Notice} (h : KeepsJH a x) : KeepsJH a (tellEnded x n) := by
  unfold Workflow.tellEnded
  split
  · exact KeepsJH.emit h
  · exact h

theorem KeepsJH.forgetRunningAgent {a x : Stepping} {task : String} (h : KeepsJH a x) :
    KeepsJH a (forgetRunningAgent x task) := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq x task
  rw [hra]
  exact KeepsJH.mk h rfl rfl

theorem KeepsJH.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KeepsJH a x) : KeepsJH a (rememberRunningAgent x t step claim) := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq x t step claim
  rw [hra]
  exact KeepsJH.mk h rfl rfl

theorem KeepsJH.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KeepsJH a x) :
    KeepsJH a (rememberHeldRetroAgent x task) := by
  obtain ⟨ra, hra⟩ := rememberHeldRetroAgent_eq x task
  rw [hra]
  exact KeepsJH.mk h rfl rfl

theorem KeepsJH.removeAgentWait {a x : Stepping} {i : Nat} (h : KeepsJH a x) :
    KeepsJH a (removeAgentWait x i) :=
  KeepsJH.mk h rfl rfl

theorem KeepsJH.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KeepsJH a x) :
    KeepsJH a (mootAgentWait x i by_) := by
  unfold Workflow.mootAgentWait
  exact KeepsJH.removeAgentWait (KeepsJH.emit h)

theorem KeepsJH.setAgentWaitFailure {a x : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : KeepsJH a x) : KeepsJH a (setAgentWaitFailure x episode failed) := by
  rcases setAgentWaitFailure_spec x episode failed with he | ⟨j, w, -, -, he⟩
  · rw [he]; exact h
  · rw [he]; exact KeepsJH.mk h rfl rfl

theorem KeepsJH.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : KeepsJH a q) : KeepsJH a (markAgentWait q from_ id why) := by
  obtain ⟨ws, hws⟩ := markAgentWait_eq q from_ id why
  rw [hws]
  exact KeepsJH.mk h rfl rfl

theorem KeepsJH.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {why : FailedInput}
    (h : KeepsJH a x) : KeepsJH a { x with effects := oweFailedFrom x.effects «from» id why } :=
  KeepsJH.mk h rfl rfl

/-! ### Through the copy's `do` blocks -/

def KeepsJHP (a : Stepping) (p : Bool × Stepping) : Prop := KeepsJH a p.2

def KeepsJHStep (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => KeepsJH a y
  | .done y => KeepsJH a y

def KeepsJHStepM (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => KeepsJH a z.1
  | .done z => KeepsJH a z.1

def OptKeepsJH (a : Stepping) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → KeepsJHP a r

def OptKeepsJHStep (a : Stepping) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptKeepsJH a z.1
  | .done z => OptKeepsJH a z.1

theorem kj_ite {a x y : Stepping} {c : Prop} [Decidable c] (hx : KeepsJH a x) (hy : KeepsJH a y) :
    KeepsJH a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kj_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KeepsJH a m)
    (hk : ∀ y, KeepsJH a y → KeepsJH a (k y)) : KeepsJH a (m >>= k) := hk _ hm

theorem kjP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KeepsJH a m)
    (hk : ∀ y, KeepsJH a y → KeepsJHP a (k y)) : KeepsJHP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem kj_pure {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (Pure.pure x : Id Stepping) := h

theorem kj_run {a : Stepping} {x : Id Stepping} (h : KeepsJH a x) : KeepsJH a (Id.run x) := h

theorem kjP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KeepsJHP a x) : KeepsJHP a (Id.run x) := h

theorem kjP_pure {a x : Stepping} {b : Bool} (h : KeepsJH a x) :
    KeepsJHP a (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem kjP_mk {a x : Stepping} {b : Bool} (h : KeepsJH a x) : KeepsJHP a (b, x) := h

theorem kjP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeepsJHP a x)
    (hy : KeepsJHP a y) : KeepsJHP a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kj_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsJH a init) (hf : ∀ x ∈ l, ∀ y, KeepsJH a y → KeepsJHStep a (f x y)) :
    KeepsJH a (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kj_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsJH a init) (hf : ∀ x, ∀ y, KeepsJH a y → KeepsJHStep a (f x y)) :
    KeepsJH a (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact kj_forIn h0 fun x _ y hy => hf x y hy

theorem kj_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KeepsJH a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KeepsJH a y.1 → KeepsJHStepM a (f x y)) :
    KeepsJH a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kj_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KeepsJH a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsJH a y.1 → KeepsJH a (k y)) :
    KeepsJH a (m >>= k : Id Stepping) := hk _ hm

theorem kjStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KeepsJH a x) :
    KeepsJHStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem kjStepM_done {β : Type} {a x : Stepping} {b : β} (h : KeepsJH a x) :
    KeepsJHStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem kjStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsJH a y.1) :
    KeepsJHStepM a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem kjStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsJH a y.1) :
    KeepsJHStepM a (Pure.pure (ForInStep.done y) : Id _) := h

theorem kjStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KeepsJH a m) (hk : ∀ y, KeepsJH a y → KeepsJHStep a (k y)) :
    KeepsJHStep a (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem kjStep_yield {a y : Stepping} (h : KeepsJH a y) :
    KeepsJHStep a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem kjStep_done {a y : Stepping} (h : KeepsJH a y) : KeepsJHStep a (Pure.pure (ForInStep.done y) : Id _) := h

theorem kjStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : KeepsJHStep a x)
    (hy : KeepsJHStep a y) : KeepsJHStep a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optKj_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKeepsJH a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKeepsJH a y.1 → OptKeepsJHStep a (f x y)) :
    OptKeepsJH a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kjP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKeepsJH a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKeepsJH a y.1 → KeepsJHP a (k y)) :
    KeepsJHP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optKjStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KeepsJH a x) :
    OptKeepsJHStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optKjStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKeepsJHStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optKjStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKeepsJH a o) : OptKeepsJHStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem optKj_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKeepsJH a o)
    (hr : o = some r) : KeepsJHP a (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem optKj_none {a : Stepping} : OptKeepsJH a none := by
  intro r hr
  cases hr

/-! ### A list of tasks the walk reaches, where a write's stepping is not named -/

namespace JHWalk

/-- `L` keeps `a`'s task count, and each task of it is as `TaskJH` says. -/
def ListJH (a : Stepping) (L : List Task) : Prop :=
  L.length = a.s.tasks.length ∧ ∀ j, TaskJH a.s j (L.getD j default)

end JHWalk

theorem ListJH.task {a : Stepping} {L : List Task} (h : ListJH a L) (j : Nat) : TaskJH a.s j (L.getD j default) :=
  h.2 j

theorem listJH_of {a x : Stepping} (h : KeepsJH a x) : ListJH a x.s.tasks := ⟨h.2.1, h.2.2.1⟩

theorem listJH_put {a : Stepping} {L : List Task} {i : Nat} {T : Task} (h : ListJH a L) (hT : TaskJH a.s i T) :
    ListJH a (putTask L i T) := by
  refine ⟨by rw [putTask, List.length_set]; exact h.1, fun j => ?_⟩
  rw [putTask]
  by_cases hij : i = j
  · subst hij
    by_cases hi : i < L.length
    · rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
      exact hT
    · rw [List.set_eq_of_length_le (by omega)]
      exact h.2 i
  · rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hij, ← List.getD_eq_getElem?_getD]
    exact h.2 j

theorem KeepsJH.ref_nodup {a x : Stepping} (h : KeepsJH a x) : (a.s.tasks.map (·.id)).Nodup := h.1

theorem kj_of_list {a : Stepping} {S : State} {E : List Effect} {t : Core.Time} (hN : (a.s.tasks.map (·.id)).Nodup)
    (hL : ListJH a S.tasks) (hR : RunsJH a S.runs) : KeepsJH a { s := S, effects := E, «at» := t } :=
  ⟨hN, hL.1, hL.2, hR⟩

/-! ### An event's output, read against the walk's reference -/

/-- The state of an event's output keeps `a`'s task count, each task as `TaskJH` says, its runs as `RunsJH` says. -/
def KeepsJHR (a : Stepping) (p : State × List Effect) : Prop := ListJH a p.1.tasks ∧ RunsJH a p.1.runs

theorem kjR_ite {a : Stepping} {x y : Id (State × List Effect)} {c : Prop} [Decidable c] (hx : KeepsJHR a x)
    (hy : KeepsJHR a y) : KeepsJHR a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kjR_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (State × List Effect)} (hm : KeepsJH a m)
    (hk : ∀ y, KeepsJH a y → KeepsJHR a (k y)) : KeepsJHR a (m >>= k : Id (State × List Effect)) := hk _ hm

theorem kjR_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id (State × List Effect)}
    (hm : KeepsJH a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsJH a y.1 → KeepsJHR a (k y)) :
    KeepsJHR a (m >>= k : Id (State × List Effect)) := hk _ hm

theorem kjR_run {a : Stepping} {x : Id (State × List Effect)} (h : KeepsJHR a x) : KeepsJHR a (Id.run x) := h

theorem kjR_pure {a : Stepping} {p : State × List Effect} (h : KeepsJHR a p) :
    KeepsJHR a (Pure.pure p : Id (State × List Effect)) := h

theorem kjR_mk {a x : Stepping} {l : List Effect} (h : KeepsJH a x) : KeepsJHR a (x.s, l) := ⟨listJH_of h, h.runs⟩

theorem kjR_same {a : Stepping} {l : List Effect} (hS : StartsJH a) : KeepsJHR a (a.s, l) :=
  ⟨⟨rfl, fun i => TaskJH.refl (hS i).1 (hS i).2⟩, fun r hr => Or.inl ⟨r, hr, rfl, rfl⟩⟩

theorem kjR_state {a : Stepping} {e : State} {l : List Effect} (h : KeepsJH a ⟨e, [], 0⟩) : KeepsJHR a (e, l) :=
  ⟨listJH_of h, h.runs⟩

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `KeepsJH`, `KeepsJHP`, `KeepsJHStep`, `KeepsJHStepM`, `OptKeepsJH` or `OptKeepsJHStep` by the head of
the term the goal names: `DoneOnlyWalk.kd_step`'s dispatch, with the lemma `KeepsJH.f` for each function `f` of the
copy, a record update by `KeepsJH.mk` or, where it writes a task, `KeepsJH.put`, and a task `TaskJH` reads where it is
read fresh from a stepping of the walk. -/
elab "kj_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "kj_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  if pred == some ``Workflow.JHWalk.ListJH then
    let L := tgt.appArg!.consumeMData
    if L.isAppOf ``Workflow.putTask then
      evalTactic (← `(tactic| refine listJH_put ?_ ?_))
    else
      evalTactic (← `(tactic| first | (refine listJH_of ?_; assumption) | dsimp only | refine listJH_of ?_))
    return
  if pred == some ``Workflow.JHWalk.TaskJH then
    let T := tgt.appArg!.consumeMData
    let env ← getEnv
    let hd := T.getAppFn.constName?
    if T.isLet then
      evalTactic (← `(tactic| dsimp only))
      return
    if hd == some ``ite || hd == some ``dite || (hd.map (isMatcherCore env)).getD false then
      evalTactic (← `(tactic| split))
      return
    if hd == some ``List.getD then
      evalTactic (← `(tactic| first | refine KeepsJH.task ?_ _ | refine ListJH.task ?_ _))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| first
        | (refine TaskJH.congr (KeepsJH.task ?_ _) rfl rfl rfl rfl rfl)
        | (refine TaskJH.headed (KeepsJH.task ?_ _) rfl rfl ?hh; case hh => assumption)
        | (refine TaskJH.joinWait (KeepsJH.task ?_ _) rfl rfl rfl rfl)
        | (refine TaskJH.attestWait (KeepsJH.task ?_ _) rfl rfl rfl rfl ?hf; case hf => assumption)
        | (refine TaskJH.congr (ListJH.task ?_ _) rfl rfl rfl rfl rfl)
        | (refine TaskJH.headed (ListJH.task ?_ _) rfl rfl ?hh; case hh => assumption)
        | (refine TaskJH.joinWait (ListJH.task ?_ _) rfl rfl rfl rfl)
        | (refine TaskJH.attestWait (ListJH.task ?_ _) rfl rfl rfl rfl ?hf; case hf => assumption)
        | (refine TaskJH.ended (KeepsJH.task ?_ _) rfl rfl ?hs ?hd
           case hs => (dsimp only; first | exact Or.inl rfl | exact Or.inr rfl)
           case hd => assumption)
        | (refine TaskJH.ended (ListJH.task ?_ _) rfl rfl ?hs ?hd
           case hs => (dsimp only; first | exact Or.inl rfl | exact Or.inr rfl)
           case hd => assumption)
        | fail "kj_step: no task closer"))
      return
    if hd == some ``Workflow.SettleAttest.Rejoined then
      evalTactic (← `(tactic| first
        | (refine TaskJH.headed (KeepsJH.task ?_ _) rfl rfl ?hh; case hh => assumption)
        | (refine TaskJH.rejoinBack (KeepsJH.task ?_ _) rfl rfl rfl rfl ?hle; case hle => assumption)
        | (refine TaskJH.headed (ListJH.task ?_ _) rfl rfl ?hh; case hh => assumption)
        | (refine TaskJH.rejoinBack (ListJH.task ?_ _) rfl rfl rfl rfl ?hle; case hle => assumption)
        | fail "kj_step: no rejoin closer"))
      return
    throwError "kj_step: no closer for {T}"
  if pred == some ``Workflow.EnterJH then
    let T := tgt.appArg!.consumeMData
    let hd := T.getAppFn.constName?
    if hd == some ``List.getD then
      evalTactic (← `(tactic| first
        | refine EnterJH.fresh ?_ ?_ _
        | (refine EnterJH.fresh_ref ?_ ?_ _ <;> assumption)))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| first
        | (refine EnterJH.congr (EnterJH.fresh ?_ ?_ _) rfl rfl rfl rfl rfl)
        | (refine EnterJH.congr (EnterJH.fresh_ref ?_ ?_ _) rfl rfl rfl rfl rfl <;> assumption)))
      return
    throwError "kj_step: no closer for {T}"
  unless pred == some ``Workflow.KeepsJH || pred == some ``Workflow.KeepsJHP ||
      pred == some ``Workflow.KeepsJHStep || pred == some ``Workflow.KeepsJHStepM ||
      pred == some ``Workflow.OptKeepsJH || pred == some ``Workflow.OptKeepsJHStep ||
      pred == some ``Workflow.KeepsJHR do
    throwError "kj_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar && pred != some ``Workflow.KeepsJHR then
    evalTactic (← `(tactic| assumption))
    return
  if pred == some ``Workflow.KeepsJH && tgt.appFn!.appArg!.consumeMData == x then
    evalTactic (← `(tactic| (refine KeepsJH.refl _ ?_ ?_ <;> assumption)))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.KeepsJHR then
    let env ← getEnv
    let hd := x.getAppFn.constName?
    if hd == some ``ite then
      evalTactic (← `(tactic| first | apply kjR_ite | split))
    else if hd == some ``dite || (hd.map (isMatcherCore env)).getD false then
      evalTactic (← `(tactic| split))
    else if hd == some ``Bind.bind then
      evalTactic (← `(tactic| first | apply kjR_bind | apply kjR_bind_fst))
    else if hd == some ``Id.run then
      evalTactic (← `(tactic| apply kjR_run))
    else if hd == some ``Pure.pure then
      evalTactic (← `(tactic| apply kjR_pure))
    else if hd == some ``Prod.mk then
      let fst := (x.getArg! 2).consumeMData
      let isStepState := match fst with
        | .proj ``Workflow.Stepping 0 _ => true
        | _ => fst.isAppOfArity ``Workflow.Stepping.s 1
      if isStepState then evalTactic (← `(tactic| apply kjR_mk))
      else evalTactic (← `(tactic| first | (refine kjR_same ?_; assumption) | apply kjR_state))
    else
      evalTactic (← `(tactic| first | (refine kjR_same ?_; assumption) | dsimp only))
    return
  if pred == some ``Workflow.OptKeepsJH then
    evalTactic (← `(tactic| first | exact optKj_none | apply optKj_forIn))
    return
  if pred == some ``Workflow.KeepsJHStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply kjStepM_done_var; assumption) | apply kjStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply kjStepM_yield_var; assumption) | apply kjStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.OptKeepsJHStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optKjStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optKjStep_yield_none | apply optKjStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Workflow.KeepsJH then `(tactic| first | split | apply kj_ite)
      else if pred == some ``Workflow.KeepsJHP then `(tactic| first | split | apply kjP_ite)
      else if pred == some ``Workflow.KeepsJHStep then `(tactic| first | split | apply kjStep_ite)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.KeepsJHP then `(tactic| first | apply kjP_bind | apply kjP_bind_early)
        else if pred == some ``Workflow.KeepsJHStep then `(tactic| apply kjStep_bind)
        else `(tactic| first | apply kj_bind | apply kj_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply kj_forIn | apply kj_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply kj_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.KeepsJHP then `(tactic| apply kjP_run) else `(tactic| apply kj_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.KeepsJHStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply kjStep_yield)
          | _ => `(tactic| apply kjStep_done)
        else if pred == some ``Workflow.KeepsJHP then
          if x.appArg!.isFVar then `(tactic| (apply optKj_some <;> assumption)) else `(tactic| apply kjP_pure)
        else `(tactic| apply kj_pure)
      else if c == ``Prod.mk then `(tactic| apply kjP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine KeepsJH.emit ?_)
        | some c' =>
          let nm := Name.str `Workflow.KeepsJH c'.componentsRev.head!.toString
          unless env.contains nm do throwError "kj_step: no lemma {nm}"
          let lemma := mkIdent nm
          `(tactic| (show KeepsJHP _ _; apply $lemma))
        | none => throwError "kj_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        `(tactic| first
          | refine KeepsJH.mk ?_ rfl rfl
          | refine KeepsJH.put ?_ rfl rfl ?_
          | refine KeepsJH.putRun ?_ rfl rfl ?_
          | exact KeepsJH.mk (KeepsJH.refl _ (by assumption) (by assumption)) rfl rfl
          | refine KeepsJH.put (KeepsJH.refl _ (by assumption) (by assumption)) rfl rfl ?_
          | refine kj_of_list (KeepsJH.ref_nodup (by assumption)) ?_ ?_)
      else do
        let nm := Name.str `Workflow.KeepsJH c.componentsRev.head!.toString
        unless env.contains nm do throwError "kj_step: no lemma {nm}"
        let lemma := mkIdent nm
        `(tactic| apply $lemma)
    | none => throwError "kj_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions of the copy, through their bodies -/

theorem KeepsJH.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : KeepsJH a x) :
    KeepsJH a (mootAgentTask x task by_) := by
  ok_unfold [Workflow.mootAgentTask]
  repeat' kj_step

theorem KeepsJH.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KeepsJH a x) :
    KeepsJH a (tellInputHead x input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' kj_step

theorem KeepsJH.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KeepsJH a x) :
    KeepsJH a (queueAttestationRead x s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' kj_step

/-- The wait for an attestation, of a task whose joined head the reference held (`HasHead`). -/
theorem KeepsJH.waitAttestation {a x : Stepping} {ti : Nat} (h : KeepsJH a x) (hH : HasHead a.s ti) :
    KeepsJH a (waitAttestation x ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' kj_step

/-- A task whose state is neither running nor ended stands out of `Unjoined`. -/
theorem not_unjoined_of_state {T : Task} (h1 : T.state ≠ TaskRunning) (h2 : T.state ≠ TaskDone)
    (h3 : T.state ≠ TaskVerifying) : ¬ Unjoined T := by
  rintro (⟨-, h⟩ | ⟨-, h, -⟩ | ⟨h, -, -⟩ | h | h)
  · exact h1 h
  · exact h1 h
  · exact h1 h
  · exact h2 h
  · exact h3 h

/-- A running task that waits for nothing, past place 0, stands out of `Unjoined`. -/
theorem not_unjoined_of_idle {T : Task} (hst : T.state = TaskRunning) (hw : T.wait = "") (h0 : T.«at» ≠ 0) :
    ¬ Unjoined T := by
  rintro (⟨h, -⟩ | ⟨h, -, -⟩ | ⟨-, -, h⟩ | h | h)
  · rw [hw] at h; exact absurd h (by decide)
  · rw [hw] at h; exact absurd h (by decide)
  · exact h0 h
  · rw [hst] at h; exact absurd h (by decide)
  · rw [hst] at h; exact absurd h (by decide)

/-- What a rejoin of the task at `ti` of `y` reads of the reference `a`: where the field reads `a`'s task there and it
has no joined head, no run of `a` of its id stands at or before the first attesting place the rejoin moves it to. -/
def RejoinOK (a y : Stepping) (ti : Nat) : Prop :=
  Reads a.s.attests (a.s.tasks.getD ti default) → (a.s.tasks.getD ti default).joinedHead = "" →
    ∀ r ∈ a.s.runs, r.task = (a.s.tasks.getD ti default).id → r.place ≤ firstAttesting (y.s.tasks.getD ti default) →
      False

theorem rejoinOK_of_hasHead {a y : Stepping} {ti : Nat} (hH : HasHead a.s ti) : RejoinOK a y ti :=
  fun hr hj => absurd hj (hH hr)

/-- The rejoin of a task (`rejoinAttester`): back at its first attesting place, running, waiting for its join; its runs
as `RejoinOK` reads them. -/
theorem KeepsJH.rejoinAttester {a x : Stepping} {ti : Nat} (h : KeepsJH a x) (hG : RejoinOK a x ti) :
    KeepsJH a (rejoinAttester x ti) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' kj_step
  all_goals exact TaskJH.keepGen (KeepsJH.task h ti) rfl rfl (fun _ hnu => absurd (Or.inl ⟨rfl, rfl⟩) hnu) hG
    (fun hd => absurd ((isDone_running rfl).symm.trans hd) (by decide))

/-- The head the reference held at the index a stepping finds for a task of another, where that task stood out of
`Unjoined`. -/
theorem hasHead_of_settled {a y z : Stepping} (hz : KeepsJH a z) (hy : KeepsJH a y) {t : Task} (ht : t ∈ z.s.tasks)
    (hnu : ¬ Unjoined t) : HasHead a.s (taskIndex y.s.tasks t.id).1 := by
  obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem ht
  have hk' : z.s.tasks.getD k default = z.s.tasks[k] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]
  rw [hy.index, ← hz.index, ← hk', Rows.taskIndex_nodup hz.nodup hk]
  exact (hz.task k).hasHead (by rw [hk']; exact hnu)

/-- A rejoin, at the index a stepping finds, of a task of another that was passed, or running and waiting for its
attestation: one stood out of `Unjoined`, the other at or past its first attesting place where it has no joined head. -/
theorem rejoinOK_of_mem {a y z : Stepping} (hz : KeepsJH a z) (hy : KeepsJH a y) {t : Task} (ht : t ∈ z.s.tasks)
    (hg : t.state = TaskPassed ∨ (t.state = TaskRunning ∧ t.wait = WaitAttestation)) :
    RejoinOK a y (taskIndex y.s.tasks t.id).1 := by
  rcases hg with hp | ⟨hst, hw⟩
  · exact rejoinOK_of_hasHead (hasHead_of_settled hz hy ht
      (not_unjoined_of_state (by rw [hp]; decide) (by rw [hp]; decide) (by rw [hp]; decide)))
  obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem ht
  have hk' : z.s.tasks.getD k default = z.s.tasks[k] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]
  have hidx : (taskIndex y.s.tasks z.s.tasks[k].id).1 = k := by
    rw [hy.index, ← hz.index, ← hk', Rows.taskIndex_nodup hz.nodup hk]
  rw [hidx]
  intro hr hj r hr' he hp
  have hT := hz.task k
  rw [hk'] at hT
  have hf : firstAttesting (y.s.tasks.getD k default) = firstAttesting z.s.tasks[k] :=
    MergedNeverBack.firstAttesting_of_line ((shape_eq ((hy.task k).1.trans hT.1.symm)).2.2)
  rw [hf] at hp
  exact ((hT.2 hr).2.2.1 hj).2.2.1 r hr' he (Int64.le_trans hp (hT.rejoinWaiting hw hst hr hj))

/-- A done task of the reference that the field reads with no joined head has no run (`Progress.JoinedHead.DoneNoRun`),
read at an index. -/
def DoneNoRunI (a : State) : Prop :=
  ∀ i, Reads a.attests (a.tasks.getD i default) → (a.tasks.getD i default).joinedHead = "" →
    isDone (a.tasks.getD i default) = true → ∀ r ∈ a.runs, r.task ≠ (a.tasks.getD i default).id

/-- The rerun of a done task (`rerunStep`), at the index a stepping finds for a done task of another: where the field
reads it with no joined head, the reference's task was done there too (`TaskJH`), so it has no run (`DoneNoRunI`). -/
theorem rejoinOK_of_done {a y z : Stepping} (hz : KeepsJH a z) (hy : KeepsJH a y) (hD : DoneNoRunI a.s) {t : Task}
    (ht : t ∈ z.s.tasks) (hd : isDone t = true) : RejoinOK a y (taskIndex y.s.tasks t.id).1 := by
  obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem ht
  have hk' : z.s.tasks.getD k default = z.s.tasks[k] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]
  have hidx : (taskIndex y.s.tasks z.s.tasks[k].id).1 = k := by
    rw [hy.index, ← hz.index, ← hk', Rows.taskIndex_nodup hz.nodup hk]
  rw [hidx]
  intro hr hj r hr' he _
  have hT := hz.task k
  rw [hk'] at hT
  exact hD k hr hj (((hT.2 hr).2.2.1 hj).2.2.2 hd) r hr' he

theorem KeepsJH.joinCarried {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (joinCarried x) := by
  ok_unfold [Workflow.joinCarried]
  repeat' kj_step

theorem KeepsJH.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KeepsJH a x) :
    KeepsJH a (endOverRuns x starting) := by
  ok_unfold [Workflow.endOverRuns]
  repeat' kj_step

theorem KeepsJH.tellPullRequestAtAnotherHead {a x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : KeepsJH a x) : KeepsJH a (tellPullRequestAtAnotherHead x t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' kj_step

theorem KeepsJH.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} (h : KeepsJH a x) :
    KeepsJH a (tellStuckMergeState x t row r) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' kj_step

theorem KeepsJH.openRound {a x : Stepping} {ti : Nat} {w : StepRecord} (h : KeepsJH a x) :
    KeepsJH a (openRound x ti w) := by
  ok_unfold [Workflow.openRound]
  repeat' kj_step

theorem KeepsJH.stuckRound {a x : Stepping} {t : Task} {row : Row} {before r : Round} (h : KeepsJH a x) :
    KeepsJH a (stuckRound x t row before r) := by
  ok_unfold [Workflow.stuckRound]
  repeat' kj_step

theorem KeepsJH.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KeepsJH a x) (ht : TaskJH a.s ti t) (hH : HasHead a.s ti) : KeepsJH a (holdRetro x ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' kj_step
  all_goals first
    | exact TaskJH.headed ht rfl rfl hH
    | (split <;> exact TaskJH.headed ht rfl rfl hH)

theorem KeepsJH.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsJH a x) (ht : TaskJH a.s ti t) (hH : HasHead a.s ti) : KeepsJH a (awaitChildren x ti t mb c n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' kj_step
  all_goals first
    | exact TaskJH.headed ht rfl rfl hH
    | exact RunsJH.map h.runs (fun _ => rfl) (fun _ => rfl)

theorem KeepsJH.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsJH a x) (ht : EnterJH a t) (hH : EnterHead a t) : KeepsJHP a (holdsStart x t mb c n) := by
  have hti : TaskJH a.s (taskIndex x.s.tasks t.id).1 t := by rw [h.index]; exact ht
  have hHi : HasHead a.s (taskIndex x.s.tasks t.id).1 := by rw [h.index]; exact hH
  show KeepsJHP a _
  ok_unfold [Workflow.holdsStart]
  repeat' kj_step
  all_goals first
    | exact hti
    | exact hHi
    | exact TaskJH.headed hti rfl rfl hHi

theorem KeepsJH.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KeepsJH a x) (ht : EnterJH a t) (hH : EnterHead a t) : KeepsJH a (takeMerge x t step claim n) := by
  have hti : TaskJH a.s (taskIndex x.s.tasks t.id).1 t := by rw [h.index]; exact ht
  have hHi : HasHead a.s (taskIndex x.s.tasks t.id).1 := by rw [h.index]; exact hH
  ok_unfold [Workflow.takeMerge]
  repeat' kj_step
  all_goals exact TaskJH.headed hti rfl rfl hHi

theorem KeepsJH.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KeepsJH a x) (ht : EnterJH a t) (hH : EnterHead a t) : KeepsJH a (waitAgent x t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' kj_step
  all_goals (rw [(KeepsJH.emit (KeepsJH.mootAgentTask h)).index]; exact TaskJH.headed ht rfl rfl hH)

set_option maxHeartbeats 1000000 in
theorem KeepsJH.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KeepsJH a x)
    (ht : EnterJH a t) (hH : EnterHead a t) :
    KeepsJH a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  ok_unfold [Workflow.enterReady]
  dsimp only
  repeat' kj_step
  all_goals first
    | (guard_target =ₛ EnterJH a t; exact ht)
    | (guard_target =ₛ EnterHead a t; exact hH)
    | (refine hasHead_of_id h.1 hH _ ?_ ?_ <;> assumption)
    | (refine EnterHead.of_eq ?_ hH ?_ <;>
        (first | assumption | exact h | exact KeepsJH.forgetRunningAgent h))

set_option maxHeartbeats 1000000 in
theorem KeepsJH.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KeepsJH a x) (ht : EnterJH a t) (hH : EnterHead a t) :
    KeepsJH a (enter x t movedBack carried reason ended) := by
  ok_unfold [Workflow.enter]
  repeat' kj_step
  all_goals first
    | (guard_target =ₛ EnterJH a t; exact ht)
    | (guard_target =ₛ EnterHead a t; exact hH)
    | (refine hasHead_of_id h.1 hH _ ?_ ?_ <;> assumption)
    | exact KeepsJH.fresh_id (KeepsJH.holdsStart (KeepsJH.forgetRunningAgent h) ht hH) t.id
    | exact EnterHead.fresh_id (KeepsJH.holdsStart (KeepsJH.forgetRunningAgent h) ht hH) hH
    | (refine EnterHead.of_eq ?_ hH ?_ <;>
        (first | assumption | exact KeepsJH.holdsStart (KeepsJH.forgetRunningAgent h) ht hH | exact h))

theorem kj_foldl {α : Type} {a init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KeepsJH a init) (hf : ∀ y t, KeepsJH a y → KeepsJH a (f y t)) : KeepsJH a (l.foldl f init) := by
  induction l generalizing init with
  | nil => exact h0
  | cons t l ih => exact ih (hf _ _ h0)

/-- One pass of the settle's finish makes only a passed task done (`SettleAttest.finishPass_eq`, `finished`): it makes
no task passed. -/
theorem KeepsJH.finishPass {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (finishPass x) := by
  have hT : KeepsJH a (SettleAttest.roundTells x) := by
    unfold SettleAttest.roundTells
    refine kj_foldl h fun y t hy => ?_
    split
    · exact hy
    · exact kj_foldl hy fun z e hz => by
        split
        · exact KeepsJH.tellInputHead hz
        · exact hz
  have hR : KeepsJH a (SettleAttest.roundReads x.s (SettleAttest.roundTells x)) := by
    unfold SettleAttest.roundReads
    refine kj_foldl hT fun y t hy => ?_
    split
    · exact hy
    · exact KeepsJH.queueAttestationRead hy
  rw [SettleAttest.finishPass_eq]
  unfold SettleAttest.roundWritten SettleAttest.roundOf
  refine ⟨h.1, by simp [h.2.1], fun i => ?_, ?_⟩
  · dsimp only
    have hx := h.task i
    by_cases hi : i < x.s.tasks.length
    · rw [SettleAttest.getD_map_task _ _ hi]
      unfold SettleAttest.finished
      split
      · exact TaskJH.ended hx rfl rfl (by dsimp only; decide)
      · exact hx
    · have e1 : (x.s.tasks.map (SettleAttest.finished { x.s with tasks := x.s.tasks })).getD i default =
          x.s.tasks.getD i default := by
        simp only [List.getD_eq_getElem?_getD, List.getElem?_map]
        rw [List.getElem?_eq_none (by omega)]
        rfl
      rw [e1]
      exact hx
  · first | exact hR.runs | exact h.runs

theorem KeepsJH.finishRounds {a : Stepping} :
    ∀ {n : Nat} {x : Stepping}, KeepsJH a x → KeepsJH a (finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    have h1 := KeepsJH.finishPass h
    dsimp only
    split
    · exact h1
    · exact KeepsJH.finishRounds h1

theorem KeepsJH.finishAttested {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (finishAttested x) :=
  KeepsJH.finishRounds h

theorem KeepsJH.mergeAttested {a x : Stepping} {ti : Nat} (h : KeepsJH a x) :
    KeepsJHP a (mergeAttested x ti) := by
  show KeepsJHP a _
  ok_unfold [Workflow.mergeAttested]
  repeat' kj_step

/-- `passAttested`'s second part, through its closed form (`SettleFrame.passGate_eq`): of a task whose joined head the
reference held, as it moves the task out of its wait. -/
theorem KeepsJH.passGate {a x : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (h : KeepsJH a x)
    (ht : TaskJH a.s j t) (hH : HasHead a.s j) : KeepsJH a (SettleFrame.passGate x j ls t ch).2 := by
  have hP : KeepsJH a { x with s.tasks := putTask x.s.tasks j t } := KeepsJH.put h rfl rfl ht
  have hM : KeepsJH a (Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j).2 :=
    KeepsJH.mergeAttested hP
  rw [SettleFrame.passGate_eq]
  generalize Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j = R at hM ⊢
  split
  · split
    · exact KeepsJH.waitAttestation hM hH
    · split
      · exact KeepsJH.put hM rfl rfl (TaskJH.headed (hM.task j) rfl rfl hH)
      · exact hM
  · split
    · exact KeepsJH.put h rfl rfl (TaskJH.headed ht rfl rfl hH)
    · exact h

/-- The record of a pass keeps the walk at the task: where the field reads the task, it keeps its joined head, wait,
state and place (`passRecorded_jh`). -/
theorem passRecorded_taskJH {a x : Stepping} (h : KeepsJH a x) (ti : Nat) :
    TaskJH a.s ti (SettleFrame.passRecorded x ti).1 := by
  have hx := h.task ti
  by_cases hr : Progress.JoinedHead.Reads a.s.attests (a.s.tasks.getD ti default)
  · have hR' := (reads_shape hx.1).2 hr
    obtain ⟨hj, hw, hat, hji⟩ := passRecorded_jh x ti hR'.2.1 hR'.2.2
    exact TaskJH.congr hx (passRecorded_shape x ti) hj hw (SettleFrame.passRecorded_state x ti) hat hji
  · exact TaskJH.unread hx (passRecorded_shape x ti) hr

theorem KeepsJH.passAttested {a x : Stepping} {ti : Nat} (h : KeepsJH a x) (hH : HasHead a.s ti) :
    KeepsJHP a (passAttested x ti) := by
  show KeepsJH a (Workflow.passAttested x ti).2
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  exact KeepsJH.passGate h (passRecorded_taskJH h ti) hH

theorem KeepsJH.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KeepsJH a x) (hH : HasHead a.s ti) : KeepsJH a (moveOn x ti c n w) := by
  have hp : KeepsJH a (Workflow.passAttested x ti).2 := KeepsJH.passAttested h hH
  ok_unfold [Workflow.moveOn]
  repeat' kj_step
  all_goals first
    | exact hH
    | (rename_i hc
       by_cases hti : ti < (Workflow.passAttested x ti).2.s.tasks.length
       · first
           | exact EnterJH.headed (KeepsJH.fresh_at hp hti) rfl rfl (EnterHead.fresh_at hp hti hH)
           | exact EnterHead.fresh_at hp hti hH
       · exfalso
         rw [getD_default_of_le (by omega)] at hc
         exact hc (by decide))

/-- A review entered again: its task written with its wait ended, then entered. -/
theorem KeepsJH.reenterReview {a x : Stepping} {ti : Nat} (h : KeepsJH a x) (hH : HasHead a.s ti) :
    KeepsJH a (reenterReview x ti) := by
  by_cases hc : taskIndex x.s.tasks (x.s.tasks.getD ti default).id = (ti, true) ∧
      (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase = Reviewing
  · rw [SettleFrame.reenterReview_of_index x ti hc.1 hc.2]
    have hti : ti < x.s.tasks.length := by
      have := SettleFrame.taskIndex_bound (l := x.s.tasks) (id := (x.s.tasks.getD ti default).id) (by rw [hc.1])
      rwa [hc.1] at this
    have hput : KeepsJH a
        { x with s.tasks := putTask x.s.tasks ti { x.s.tasks.getD ti default with wait := "" } } :=
      KeepsJH.put h rfl rfl (TaskJH.headed (h.task ti) rfl rfl hH)
    exact KeepsJH.enter hput (EnterJH.headed (KeepsJH.fresh_at h hti) rfl rfl (EnterHead.fresh_at h hti hH))
      (EnterHead.fresh_at h hti hH)
  · rw [SettleFrame.reenterReview_of_not x ti hc]
    exact h

/-- No head is asked of a task that implements: the field does not read it. -/
theorem hasHead_of_implements {a x : Stepping} (h : KeepsJH a x) {i : Nat}
    (himp : implements (x.s.tasks.getD i default) = true) : HasHead a.s i :=
  fun hr => absurd ((reads_shape (h.task i).1).2 hr) (not_reads_of_implements himp)

/-- The input `id` returned (`returnedInput`) where it has a last implementing place: a task that implements, which the
field does not read. -/
theorem returned_taskJH {a p : Stepping} (h : KeepsJH a p) {id : String}
    (h0 : lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ≠ 0) :
    TaskJH a.s (taskIndex p.s.tasks id).1 (returnedInput p.s id) ∧
      HasHead a.s (taskIndex p.s.tasks id).1 := by
  have hH := hasHead_of_implements h (implements_of_lastImplementation h0)
  exact ⟨TaskJH.headed (h.task _) rfl rfl hH, hH⟩

/-- One failed input's return: its task written running at its last implementation step, then entered. -/
theorem KeepsJH.returnInputStep {a p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : KeepsJH a p) : KeepsJH a (returnInputStep p t row carried id) := by
  unfold Workflow.returnInputStep
  dsimp only
  split
  · exact h
  · rename_i hc
    have h0 : lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ≠ 0 := by
      simp only [Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq, not_or] at hc
      exact hc.2
    obtain ⟨hT, hH⟩ := returned_taskJH h h0
    have hput : KeepsJH a
        { p with s.tasks := putTask p.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) } :=
      KeepsJH.put h rfl rfl hT
    have hE : EnterJH a (returnedInput p.s id) := by
      show TaskJH a.s (taskIndex a.s.tasks (p.s.tasks.getD (taskIndex p.s.tasks id).1 default).id).1 _
      rw [← h.index, Rows.taskIndex_getD_self p.s.tasks id]; exact hT
    have hEH : EnterHead a (returnedInput p.s id) := by
      show HasHead a.s (taskIndex a.s.tasks (p.s.tasks.getD (taskIndex p.s.tasks id).1 default).id).1
      rw [← h.index, Rows.taskIndex_getD_self p.s.tasks id]; exact hH
    exact KeepsJH.markAgentWait (KeepsJH.oweFailedFrom (KeepsJH.enter hput hE hEH))

/-- The settle's return of a task that has a last implementing place: written running there, then entered. -/
theorem KeepsJH.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : KeepsJH a p)
    (h0 : lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ≠ 0) :
    KeepsJH a (returnMoved p id why) := by
  unfold Workflow.returnMoved
  dsimp only
  obtain ⟨hT, hH⟩ := returned_taskJH h h0
  have hput : KeepsJH a
      { p with s.tasks := putTask p.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) } :=
    KeepsJH.put h rfl rfl hT
  have hE : EnterJH a (returnedInput p.s id) := by
    show TaskJH a.s (taskIndex a.s.tasks (p.s.tasks.getD (taskIndex p.s.tasks id).1 default).id).1 _
    rw [← h.index, Rows.taskIndex_getD_self p.s.tasks id]; exact hT
  have hEH : EnterHead a (returnedInput p.s id) := by
    show HasHead a.s (taskIndex a.s.tasks (p.s.tasks.getD (taskIndex p.s.tasks id).1 default).id).1
    rw [← h.index, Rows.taskIndex_getD_self p.s.tasks id]; exact hH
  exact KeepsJH.markAgentWait (KeepsJH.oweFailedFrom (KeepsJH.enter hput hE hEH))

/-- The settle's last pass returns or rejoins tasks. -/
theorem KeepsJH.returnLacking {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (returnLacking x) := by
  rw [returnLacking_eq]
  split
  · exact h
  · exact kj_forIn h fun t ht p hp => by
      show KeepsJH a (lackingStep x.s t p)
      unfold lackingStep
      split
      · rename_i hcond
        have h0 : lastImplementation (lackingTask p t) ≠ 0 := by
          simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hcond
          exact hcond.2
        exact KeepsJH.returnMoved hp h0
      · split
        · rename_i hru
          have hg : t.state = TaskPassed ∨ (t.state = TaskRunning ∧ t.wait = WaitAttestation) := by
            unfold rejoinsUnread at hru
            simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq] at hru
            rcases hru.1.1.2 with hp' | ⟨⟨hr', hw'⟩, -⟩
            · exact Or.inl hp'
            · exact Or.inr ⟨hr', hw'⟩
          exact KeepsJH.rejoinAttester hp (rejoinOK_of_mem h hp ht hg)
        · exact hp

/-- The return of attested work, through its trace (`returnAttested_input_trace`, `ProofsReturn.lean`), of a reviewer's
task whose joined head the reference held. -/
theorem KeepsJH.returnAttested {a x : Stepping} {ti : Nat} {c : Handoff} (h : KeepsJH a x) (hH : HasHead a.s ti) :
    KeepsJHP a (returnAttested x ti c) := by
  show KeepsJH a (Workflow.returnAttested x ti c).2
  by_cases hg : (!x.s.attests || implements (x.s.tasks.getD ti default) ||
      (attestedInputs x.s (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_pure, hg, ↓reduceIte]
    exact h
  by_cases hf : (failedFor x ti).length == 0
  · unfold Workflow.returnAttested
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact h
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor x ti ≠ [] := by
    intro hn
    rw [hn] at hf
    exact hf rfl
  rw [returnAttested_input_trace x ti c ha himp hins hf', returnInputTrace_loop]
  refine forIn_inv (KeepsJH a) ?_ fun _ _ p hp => KeepsJH.returnInputStep hp
  unfold failedTells
  exact forIn_inv (KeepsJH a) (KeepsJH.waitAttestation h hH) fun _ _ p hp => KeepsJH.tellInputHead hp

theorem KeepsJH.returnWork {a x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : KeepsJH a x) (hti : ti < x.s.tasks.length) (hH : HasHead a.s ti) :
    KeepsJH a (returnWork x ti rt c reason n w) := by
  have hr : KeepsJH a (Workflow.returnAttested x ti c).2 := KeepsJH.returnAttested h hH
  have hti' : ti < (Workflow.returnAttested x ti c).2.s.tasks.length := by rw [hr.2.1, ← h.2.1]; exact hti
  ok_unfold [Workflow.returnWork]
  repeat' kj_step
  all_goals first
    | exact hH
    | exact EnterJH.headed (KeepsJH.fresh_at hr hti') rfl rfl (EnterHead.fresh_at hr hti' hH)
    | exact EnterHead.fresh_at hr hti' hH

/-- A ready join of a task with a need holds an input, and each input it holds names a head. -/
theorem joinInputs_heads (tasks : List Task) (t : Task) (h : (joinInputs tasks t).2 = true) (hn : t.needs ≠ []) :
    (joinInputs tasks t).1 ≠ [] ∧ ∀ x ∈ (joinInputs tasks t).1, x.head ≠ "" := by
  have hl : 0 < (t.needs ++ implementationInputs tasks t).length := by
    obtain ⟨x, hx⟩ := List.exists_mem_of_ne_nil _ hn
    exact List.length_pos_of_mem (List.mem_append_left _ hx)
  unfold joinInputs at h ⊢
  dsimp only at h ⊢
  generalize hr : forIn (m := Id) (t.needs ++ implementationInputs tasks t)
    ((none : Option (List Input × Bool)), ([] : List Input)) _ = r at h ⊢
  have hput : ∀ (l : List Input) (v : Input), (∀ x ∈ l, x.head ≠ "") → v.head ≠ "" →
      putInput l v ≠ [] ∧ ∀ x ∈ putInput l v, x.head ≠ "" := fun l v hl' hv =>
    ⟨List.ne_nil_of_mem (mem_put_self l v _), fun x hx => by
      rcases Workflow.mem_put hx with hx | rfl
      · exact hl' x hx
      · exact hv⟩
  have key := StaleEvidenceOnce.forIn_eq_early hr
    (fun n b => b.1 = none ∧ (∀ x ∈ b.2, x.head ≠ "") ∧ (0 < n → b.2 ≠ []))
    (fun b => b.1 = some ([], false)) ⟨rfl, fun x hx => absurd hx (List.not_mem_nil), fun h0 => absurd h0 (by omega)⟩
    (by
      intro n _ b hb
      obtain ⟨-, hb2, -⟩ := hb
      split
      · exact Or.inr ⟨_, rfl, rfl⟩
      · rename_i hc
        have hp : (taskOf tasks ((t.needs ++ implementationInputs tasks t).getD n default)).1.passedHead ≠ "" := by
          simp only [Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq, not_or] at hc
          exact hc.2
        obtain ⟨p1, p2⟩ := hput b.2 ⟨(t.needs ++ implementationInputs tasks t).getD n default, _⟩ hb2 hp
        split
        · rename_i hw
          have hj : (taskOf tasks ((t.needs ++ implementationInputs tasks t).getD n default)).1.joinedHead ≠ "" := by
            simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hw
            exact hw.1.2
          obtain ⟨q1, q2⟩ := hput _ ⟨"work:" ++ (t.needs ++ implementationInputs tasks t).getD n default, _⟩ p2 hj
          exact Or.inl ⟨_, rfl, rfl, q2, fun _ => q1⟩
        · exact Or.inl ⟨_, rfl, rfl, p2, fun _ => p1⟩)
  obtain ⟨o, acc⟩ := r
  rcases key with hq | ⟨hp1, hp2, hp3⟩
  · dsimp only at hq
    subst hq
    exact absurd h (by simp [Id.run])
  · dsimp only at hp1 hp2 hp3
    subst hp1
    exact ⟨hp3 hl, hp2⟩

/-- No input sits at any key of an empty list of inputs. -/
theorem headOf_nil (k : String) : headOf [] k = "" := by
  unfold headOf
  rfl

/-- A join current on a task with a need names a head the task holds: it has a joined head, or joined inputs. -/
theorem joinedCurrent_head {tasks : List Task} {t : Task} (h : joinedCurrent tasks t = true) (hn : t.needs ≠ [])
    (hj : t.joinedHead = "") (hi : t.joinedInputs = []) : False := by
  obtain ⟨hr, hall⟩ := OwnHeadRead.joinedCurrent_spec h
  obtain ⟨hne, hh⟩ := joinInputs_heads tasks t hr hn
  obtain ⟨x, hx⟩ := List.exists_mem_of_ne_nil _ hne
  rcases hall x hx with he | he
  · exact hh x hx (by rw [← he, hj])
  · rw [hi, headOf_nil] at he
    exact hh x hx he.symm

/-- The guard of `settlePass` that lets a task through to its move: it implements, or its join is current. -/
theorem guard_current {t : Task} {L : List Task} {u r o : Bool}
    (h : ¬(!implements t && (u || r || !joinedCurrent L t || o)) = true) :
    implements t = true ∨ joinedCurrent L t = true := by
  cases hi : implements t
  · cases hc : joinedCurrent L t
    · simp [hi, hc] at h
    · exact Or.inr rfl
  · exact Or.inl rfl

/-- The head the reference held at the index of a task of a stepping the walk reaches, where the task implements or
its join is current: a task the field reads implements nothing, and with no joined head it has no joined inputs
(`RefJH`), so no join of its needs is current on it (`joinedCurrent_head`). -/
theorem hasHead_of_current {a y z : Stepping} (hz : KeepsJH a z) (hy : KeepsJH a y) {t : Task} (ht : t ∈ z.s.tasks)
    {L : List Task} (hc : implements t = true ∨ joinedCurrent L t = true) :
    HasHead a.s (taskIndex y.s.tasks t.id).1 := by
  obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem ht
  have hk' : z.s.tasks.getD k default = z.s.tasks[k] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]
  rw [hy.index, ← hz.index, ← hk', Rows.taskIndex_nodup hz.nodup hk]
  intro hr hj
  have hT := hz.task k
  obtain ⟨-, h2, h3, h4, h5⟩ := hT.2 hr
  rcases hc with hi | hc
  · have := hr.2.1
    rw [← implements_shape hT.1, hk', hi] at this
    exact absurd this (by decide)
  · refine joinedCurrent_head (tasks := L) (t := z.s.tasks.getD k default) (by rw [hk']; exact hc) ?_ ?_ ?_
    · rw [(shape_eq hT.1).2.1]; exact h5
    · exact h2.1 hj
    · rw [h3 hj, h4 hj]

theorem KeepsJH.releaseHeldRetro {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (releaseHeldRetro x) := by
  ok_unfold [Workflow.releaseHeldRetro]
  repeat' kj_step
  all_goals
    rename_i ti y hy hc _ _
    have hs : (y.s.tasks.getD ti default).state = TaskHeldForChildren := by
      simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Classical.not_not] at hc
      exact hc.2
    have hHT : HasHead a.s ti := (hy.task ti).hasHead
      (not_unjoined_of_state (by rw [hs]; decide) (by rw [hs]; decide) (by rw [hs]; decide))
    by_cases hti : ti < y.s.tasks.length
    · first
        | exact hHT
        | exact EnterJH.headed (KeepsJH.fresh_at hy hti) rfl rfl (EnterHead.fresh_at hy hti hHT)
        | exact EnterHead.fresh_at hy hti hHT
    · exfalso
      rw [getD_default_of_le (by omega)] at hs
      exact absurd hs (by decide)

/-- The guard of the pass's first rejoin (a stale join, `settlePass`): the task is passed, or runs at a step past place 0
waiting for nothing. -/
theorem rejoinGuard1 {t : Task} {r o : Bool}
    (h : (!implements t && r && (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
      o && t.«at» != 0) = true) : ¬ Unjoined t := by
  simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq, bne_iff_ne, ne_eq] at h
  rcases h.1.1.2 with hp | ⟨⟨hr, hw⟩, -⟩
  · exact not_unjoined_of_state (by rw [hp]; decide) (by rw [hp]; decide) (by rw [hp]; decide)
  · exact not_unjoined_of_idle hr hw h.2

/-- The guard the pass reads before its second rejoin (`settlePass`): the task runs and waits for its attestation. -/
theorem rejoinGuard2 {t : Task} {r k : Bool}
    (h : ¬(t.state != TaskRunning || t.wait != WaitAttestation || !r || !k) = true) :
    t.state = TaskRunning ∧ t.wait = WaitAttestation := by
  simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true', not_or, Classical.not_not] at h
  exact ⟨h.1.1.1, h.1.1.2⟩

theorem KeepsJH.settlePass {a x : Stepping} (h : KeepsJH a x) : KeepsJH a (settlePass x) := by
  have hF : KeepsJH a (Workflow.finishAttested x) := KeepsJH.finishAttested h
  ok_unfold [Workflow.settlePass]
  repeat' kj_step
  all_goals first
    | exact hasHead_of_current hF ‹_› ‹_› (guard_current (by assumption))
    | exact rejoinOK_of_hasHead (hasHead_of_settled hF ‹_› ‹_› (rejoinGuard1 (by assumption)))
    | exact rejoinOK_of_mem hF ‹_› ‹_› (Or.inr (rejoinGuard2 (by assumption)))

theorem kj_foldl_mem {α : Type} {a init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KeepsJH a init) (hf : ∀ y t, t ∈ l → KeepsJH a y → KeepsJH a (f y t)) : KeepsJH a (l.foldl f init) := by
  induction l generalizing init with
  | nil => exact h0
  | cons t l ih => exact ih (hf _ _ (by simp) h0) fun y u hu hy => hf y u (by simp [hu]) hy

/-- A rerun that takes no task leaves the stepping. -/
theorem rerunDone_same {s0 : State} (l : List Task) (h : ∀ t ∈ l, rerunsDone s0 t = false) (y : Stepping) :
    l.foldl (rerunStep s0) y = y := by
  induction l generalizing y with
  | nil => rfl
  | cons t l ih =>
    rw [List.foldl_cons]
    have e : rerunStep s0 y t = y := by unfold rerunStep; simp [h t (by simp)]
    rw [e]
    exact ih (fun u hu => h u (by simp [hu])) y

theorem rerunDone_id {y : Stepping} (h : ∀ t ∈ y.s.tasks, rerunsDone y.s t = false) : rerunDone y = y := by
  unfold Workflow.rerunDone
  split
  · rfl
  · exact rerunDone_same _ h y

/-- The rerun of the done attesters: out of the workflow or in an ended state it takes none; else each done task it
rejoins that the field reads with no joined head has no run (`DoneNoRun`). -/
theorem KeepsJH.rerunDone {a x : Stepping} (h : KeepsJH a x)
    (hB : x.s.outOfWorkflow = true ∨ Progress.Heads.EndedState x.s ∨ DoneNoRunI a.s) : KeepsJH a (rerunDone x) := by
  rcases hB with ho | hE | hD
  · rw [rerunDone_id fun t _ => by simp [rerunsDone, ho]]; exact h
  · rw [rerunDone_id fun t _ => Progress.Heads.rerunsDone_ended hE t]; exact h
  · unfold Workflow.rerunDone
    split
    · exact h
    · refine kj_foldl_mem h fun y t ht hy => ?_
      unfold rerunStep
      split
      · rename_i hc
        have hd : isDone t = true := by
          simp only [rerunsDone, Bool.and_eq_true, beq_iff_eq] at hc
          unfold isDone
          rw [hc.1.1.1.1.1.1]
          decide
        exact KeepsJH.rejoinAttester hy (rejoinOK_of_done h hy hD ht hd)
      · exact hy

/-- The settle of the attestations, its pass (the rerun of the done attesters, then `settlePass`) repeated until a pass
changes nothing, as each pass: out of the workflow or in an ended state the rerun takes no task, and a pass keeps
either; else the reference's done tasks with no joined head have no run (`DoneNoRun`). -/
theorem KeepsJH.settleAttestations {a x : Stepping} (h : KeepsJH a x)
    (hB : x.s.outOfWorkflow = true ∨ Progress.Heads.EndedState x.s ∨ DoneNoRunI a.s) :
    KeepsJH a (settleAttestations x) := by
  refine (SettleRepeat.settle_inv
    (fun y => KeepsJH a y ∧ (y.s.outOfWorkflow = true ∨ Progress.Heads.EndedState y.s ∨ DoneNoRunI a.s))
    (fun y hy => ?_) x ⟨h, hB⟩).1
  obtain ⟨hk, hb⟩ := hy
  unfold settlePassDone
  rcases hb with ho | hE | hD
  · rw [rerunDone_id fun t _ => by simp [rerunsDone, ho]]
    exact ⟨KeepsJH.settlePass hk, Or.inl (Ow.settlePass (O := true) ho)⟩
  · rw [rerunDone_id fun t _ => Progress.Heads.rerunsDone_ended hE t]
    obtain ⟨h1, h2⟩ := Progress.Heads.settlePass_ended hE
    exact ⟨KeepsJH.settlePass hk, Or.inr (Or.inl (Progress.Heads.ended_of_eq hE h1 h2))⟩
  · exact ⟨KeepsJH.settlePass (KeepsJH.rerunDone hk (Or.inr (Or.inr hD))), Or.inr (Or.inr hD)⟩

theorem KeepsJH.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KeepsJH a x) : KeepsJH a (tellLateReview x ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' kj_step

theorem KeepsJH.mergerCompleted {a x : Stepping} {r : Report} {entry : Run} (h : KeepsJH a x) :
    KeepsJH a (mergerCompleted x r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' kj_step

/-- The end of a merge run whose task's own pull request merged into another issue's branch writes no task. -/
theorem KeepsJH.endMergeRun {a x : Stepping} {r : OpenRun} (h : KeepsJH a x) : KeepsJH a (endMergeRun x r) := by
  ok_unfold [Workflow.endMergeRun]
  repeat' kj_step

/-- A task's own pull request at its merge ends the merge run, tells the merger, or enters the task (`enter`), of a
task whose joined head the reference held at its id. -/
theorem KeepsJH.atMergePull {a x : Stepping} {t : Task} {pr : PullRequest} (h : KeepsJH a x) (ht : EnterJH a t)
    (hH : EnterHead a t) : KeepsJH a (atMergePull x t pr) := by
  ok_unfold [Workflow.atMergePull]
  repeat' kj_step
  all_goals first | exact ht | exact hH

/-! ### The writers of evidence and the review round -/

/-- A stepping that keeps the tasks and the runs of one the walk reaches. -/
theorem KeepsJH.of_tasks {a x y : Stepping} (h : KeepsJH a x) (ht : y.s.tasks = x.s.tasks)
    (hr : y.s.runs = x.s.runs) : KeepsJH a y :=
  ⟨h.1, by rw [ht]; exact h.2.1, fun i => by rw [ht]; exact h.task i, by rw [hr]; exact h.runs⟩

theorem KeepsJH.rejectedAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsJH a x) :
    KeepsJHP a (Workflow.rejectedAttestation x t row) := by
  obtain ⟨⟨-, he⟩, -⟩ := rejectedAttestation_shape x t row
  show KeepsJH a (Workflow.rejectedAttestation x t row).2
  exact KeepsJH.of_tasks h (by rw [he]) (by rw [he])

theorem KeepsJH.approveAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsJH a x) :
    KeepsJHP a (Workflow.approveAttestation x t row) := by
  obtain ⟨⟨-, he⟩, -⟩ := approveAttestation_shape x t row
  show KeepsJH a (Workflow.approveAttestation x t row).2
  exact KeepsJH.of_tasks h (by rw [he]) (by rw [he])

theorem KeepsJH.tellRejection {a x : Stepping} {t : Task} {row : Row} {other : Nat} (h : KeepsJH a x) :
    KeepsJH a (Workflow.tellRejection x t row other) := by
  obtain ⟨⟨told, last, hs⟩, -, -⟩ := tellRejection_shape x t row other
  exact KeepsJH.of_tasks h (by rw [hs]) (by rw [hs])

/-- A reviewer's round: its approval or rejection writes evidence alone, then the move or the return keeps the walk; a
stuck round writes no task. Of a reviewer's task whose joined head the reference held. -/
theorem KeepsJH.settleRound {a x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : KeepsJH a x) (hti : ti < x.s.tasks.length)
    (hH : HasHead a.s ti) : KeepsJH a (settleRound x ti row before at' c n w) := by
  unfold Workflow.settleRound
  dsimp only
  generalize hrr : reviewRound x.s (x.s.tasks.getD ti default) row at' = rr
  have hR : KeepsJH a (Workflow.rejectedAttestation x (x.s.tasks.getD ti default) row).2 :=
    KeepsJH.rejectedAttestation h
  have hA : KeepsJH a (Workflow.approveAttestation x (x.s.tasks.getD ti default) row).2 :=
    KeepsJH.approveAttestation h
  have hti' : ti < (Workflow.rejectedAttestation x (x.s.tasks.getD ti default) row).2.s.tasks.length := by
    rw [hR.2.1, ← h.2.1]; exact hti
  generalize Workflow.rejectedAttestation x (x.s.tasks.getD ti default) row = R at hR hti' ⊢
  generalize Workflow.approveAttestation x (x.s.tasks.getD ti default) row = P at hA ⊢
  by_cases c1 : (rr.outcome == RoundOutcome.roundRejected) = true
  · rw [ite_eq_left c1]
    by_cases c2 : (!R.1) = true
    · rw [ite_eq_left c2]
      refine KeepsJH.openRound ?_
      obtain ⟨⟨told, last, hs⟩, -, -⟩ := tellRejection_shape R.2 (x.s.tasks.getD ti default) row rr.other
      exact KeepsJH.of_tasks hR (by simp only [Id.run_pure, hs]) (by simp only [Id.run_pure, hs])
    · rw [ite_eq_right c2]; exact KeepsJH.returnWork hR hti' hH
  · rw [ite_eq_right c1]
    by_cases c3 : (rr.outcome == RoundOutcome.roundApproved) = true
    · rw [ite_eq_left c3]
      by_cases c4 : (!P.1) = true
      · rw [ite_eq_left c4]; exact KeepsJH.openRound hA
      · rw [ite_eq_right c4]; exact KeepsJH.moveOn hA hH
    · rw [ite_eq_right c3]
      repeat' first
        | exact KeepsJH.openRound (KeepsJH.tellStuckMergeState h)
        | exact KeepsJH.openRound (KeepsJH.stuckRound h)
        | exact KeepsJH.openRound h
        | kj_step

/-! ### A taken report, before the settle (`afterTaken`, `Proofs.lean`) -/

/-- No step place stands in the default task's line, which is empty. -/
theorem isStepPlace_default (p : Int64) : isStepPlace (default : Task) p = false := by
  have h := stepAt_nil (t := (default : Task)) (p := p) rfl
  unfold isStepPlace
  generalize stepAt (default : Task) p = q at h ⊢
  rcases q with ⟨st, ok⟩
  dsimp only at h ⊢
  rw [h]
  rfl

/-- Each task of a state that keeps `JoinedHeadKept` keeps the field, and one it reads with no joined head has no
joined inputs, so the walk starts there; past the tasks the default task stands, which the field does not read. -/
theorem startsJH_of_kept {s : State} (hK : Progress.JoinedHead.JoinedHeadKept s) (E : List Effect) (t : Core.Time) :
    StartsJH { s, effects := E, «at» := t } := by
  intro i
  by_cases hi : i < s.tasks.length
  · have hm : s.tasks.getD i default ∈ s.tasks := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
      exact List.getElem_mem hi
    refine ⟨hK.2.2.1 _ hm, fun hr => ⟨⟨fun hj => ⟨hK.2.2.2.1 _ hm hr hj, ?_⟩, hK.1 _ hm hr.2.1⟩,
      fun hj r hr' he hp => hK.2.1 r hr' _ hm he.symm hp hr hj⟩⟩
    by_contra hph
    exact hK.2.2.2.2.2.2.1 _ hm hr hph hj
  · have hnr : ¬ Reads s.attests (s.tasks.getD i default) := by
      rw [getD_default_of_le (by omega)]
      rintro ⟨-, -, ⟨p, hp⟩, -⟩
      rw [isStepPlace_default] at hp
      exact absurd hp (by decide)
    exact ⟨fun hr => absurd hr hnr, fun hr => absurd hr hnr⟩

/-- The report's task, running at a step whose phase the report is current at, has a joined head where the field reads
it: the report is of that step's role (`ReportOfStep`) and of a run (`ReportServing`: a report serving no run names a
task the state holds, which `Serves` refuses), so it names that step's run (`ReportFresh`), and a task with a run has a
joined head (`RunJ`). -/
theorem hasHead_report {s : State} {r : Report} (hK : Progress.JoinedHead.JoinedHeadKept s) (hT : Taken s r)
    (hR : SelfCovStep.ReportOK s r) (hc : Case.current s r = true) (hst : (Case.task s r).state = TaskRunning)
    (hok : (stepAt (Case.task s r) (Case.task s r).«at»).2 = true) : HasHead s (Case.index s r) := by
  have hrp : reportedPhase s r (standing (Case.task s r)) = standing (Case.task s r) := by
    have h := hc
    simp only [Case.current, Bool.and_eq_true, beq_iff_eq] at h
    exact h.1
  have hrole : (stepAt (Case.task s r) (Case.task s r).«at»).1.role = r.role := hR.ofStep hst hok hrp
  have hserv : r.serving ≠ 0 := by
    intro h0
    rcases hT.1.1.1.1.2 with ⟨-, hnf⟩ | ⟨hne, -⟩
    · rw [hR.serving h0] at hnf
      exact absurd hnf (by decide)
    · exact hne h0
  obtain ⟨hlt, hid⟩ := taskIndex_found_proof hT.1.1.1.2.2.1
  have hmem : Case.task s r ∈ s.tasks := by
    show s.tasks.getD (taskIndex s.tasks (scopeTask s r)).1 default ∈ s.tasks
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlt, Option.getD_some]
    exact List.getElem_mem hlt
  have hrun := (hR.fresh hserv _ hmem hid hst hrole).1
  obtain ⟨hin, htask, -⟩ := (ProgressReport.entryRun_spec s.runs _ _ _).2 hrun
  exact fun hr => hK.2.1 _ hin _ hmem htask.symm hr

theorem KeepsJH.readStep {a x : Stepping} {s : State} {t : Core.Time} {r : Report} (h : KeepsJH a x) :
    KeepsJH a (Workflow.readStep s t r x) := by
  unfold Workflow.readStep
  split
  · exact KeepsJH.emit h
  · exact h

theorem KeepsJH.rateStep {a x : Stepping} {s : State} {t : Core.Time} {r : Report} (h : KeepsJH a x) :
    KeepsJH a (Workflow.rateStep s t r x) := by
  unfold Workflow.rateStep
  split
  · exact KeepsJH.emit h
  · exact h

theorem KeepsJH.stepTaken {a : Stepping} {s : State} {t : Core.Time} {r : Report}
    (h : KeepsJH a (Workflow.takenSt s t r)) : KeepsJH a (Workflow.stepTaken s t r) := by
  unfold Workflow.stepTaken
  dsimp only
  split
  · exact KeepsJH.mk h rfl rfl
  · exact h

/-- **A taken report's stepping before the settle keeps the walk from rule 17's taking** (`afterTaken`, anchored at
`takenSt`, which writes the report's commit as a joined head): it moves only its own task, and only where that task
runs at a step the report is current at (`standing_run`), where the task has a joined head (`hasHead_report`), which
the taking keeps (`hHb`). -/
theorem keepsJH_afterTaken {s : State} {t : Core.Time} {r : Report} (hK : Progress.JoinedHead.JoinedHeadKept s)
    (hT : Taken s r) (hR : SelfCovStep.ReportOK s r) (hNb : ((Workflow.takenSt s t r).s.tasks.map (·.id)).Nodup)
    (hSb : StartsJH (Workflow.takenSt s t r)) (hlen : (Workflow.takenSt s t r).s.tasks.length = s.tasks.length)
    (hHb : HasHead s (Case.index s r) → HasHead (Workflow.takenSt s t r).s (Case.index s r)) :
    KeepsJH (Workflow.takenSt s t r) (Workflow.afterTaken s t r) := by
  have hx := KeepsJH.refl (Workflow.takenSt s t r) hNb hSb
  have hti := Progress.Heads.taken_index hT
  have hpass : (Case.task s r).state ≠ TaskPassed := hT.1.1.1.2.2.2
  have hti' : Case.index s r < (Workflow.takenSt s t r).s.tasks.length := by rw [hlen]; exact hti
  have hH : ∀ P : Phase, Case.stands s r = P → P ≠ Admitted → P ≠ Held → P ≠ AwaitingChildren → P ≠ Verifying →
      P ≠ Done → Case.current s r = true → HasHead (Workflow.takenSt s t r).s (Case.index s r) :=
    fun P hP h1 h2 h3 h4 h5 hc =>
    have hs := Progress.Heads.standing_run hP hpass h1 h2 h3 h4 h5
    hHb (hasHead_report hK hT hR hc hs.1 hs.2.1)
  cases hc : Case.current s r with
  | false =>
    rw [afterTaken_left hc]
    dsimp only
    have hm : KeepsJH (Workflow.takenSt s t r)
        (if (r.role == Merger && Case.stands s r == Verifying && s.mergerOwed) = true then
          mergerCompleted { Workflow.takenSt s t r with s.mergerOwed := false } r (Case.entry s r)
        else Workflow.takenSt s t r) :=
      kj_ite (KeepsJH.mergerCompleted (KeepsJH.mk hx rfl rfl)) hx
    exact kj_ite (KeepsJH.emit hm) hm
  | true =>
  cases hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r with
  | true =>
    rw [afterTaken_late hc hl]
    dsimp only
    have hm := KeepsJH.tellLateReview (ti := Case.index s r) (entry := (reportedRun s r).1.entry)
      (c := carried s t r) (row := completedRow s t r) hx
    exact kj_ite (KeepsJH.emit hm) hm
  | false =>
  by_cases hp : (Case.stands s r == Planning || Case.stands s r == Retro) = true
  · rw [afterTaken_planning hc hl hp]
    have hP : Case.stands s r = Planning ∨ Case.stands s r = Retro := by
      simpa only [Bool.or_eq_true, beq_iff_eq] using hp
    have hHT : HasHead (Workflow.takenSt s t r).s (Case.index s r) := by
      rcases hP with h | h
      · exact hH _ h (by decide) (by decide) (by decide) (by decide) (by decide) hc
      · exact hH _ h (by decide) (by decide) (by decide) (by decide) (by decide) hc
    exact KeepsJH.readStep (KeepsJH.rateStep (KeepsJH.moveOn hx hHT))
  have hp' := Bool.eq_false_iff.mpr hp
  by_cases hi : (Case.stands s r == Implementing) = true
  · rw [afterTaken_implementing hc hl hp' hi]
    have hHT : HasHead (Workflow.takenSt s t r).s (Case.index s r) :=
      hH _ (by simpa only [beq_iff_eq] using hi) (by decide) (by decide) (by decide) (by decide) (by decide) hc
    exact KeepsJH.readStep (KeepsJH.rateStep (kj_ite (KeepsJH.tellPullRequestAtAnotherHead hx)
      (kj_ite (KeepsJH.moveOn hx hHT) hx)))
  have hi' := Bool.eq_false_iff.mpr hi
  by_cases ht : (Case.stands s r == Testing || Case.stands s r == StepPhase) = true
  · rw [afterTaken_testing hc hl hp' hi' ht]
    have hHT : HasHead (Workflow.takenSt s t r).s (Case.index s r) := by
      have hP : Case.stands s r = Testing ∨ Case.stands s r = StepPhase := by
        simpa only [Bool.or_eq_true, beq_iff_eq] using ht
      rcases hP with h | h
      · exact hH _ h (by decide) (by decide) (by decide) (by decide) (by decide) hc
      · exact hH _ h (by decide) (by decide) (by decide) (by decide) (by decide) hc
    have hxs : KeepsJH (Workflow.takenSt s t r) (Workflow.stepTaken s t r) := KeepsJH.stepTaken hx
    have hti'' : Case.index s r < (Workflow.stepTaken s t r).s.tasks.length := by rw [hxs.2.1]; exact hti'
    exact KeepsJH.readStep (KeepsJH.rateStep
      (kj_ite (KeepsJH.moveOn hxs hHT) (kj_ite (KeepsJH.returnWork hxs hti'' hHT) hxs)))
  have ht' := Bool.eq_false_iff.mpr ht
  by_cases hv : (Case.stands s r == Reviewing) = true
  · rw [afterTaken_reviewing hc hl hp' hi' ht' hv]
    have hHT : HasHead (Workflow.takenSt s t r).s (Case.index s r) :=
      hH _ (by simpa only [beq_iff_eq] using hv) (by decide) (by decide) (by decide) (by decide) (by decide) hc
    exact KeepsJH.readStep (KeepsJH.rateStep (KeepsJH.settleRound hx hti' hHT))
  · rw [afterTaken_other hc hl hp' hi' ht' (Bool.eq_false_iff.mpr hv)]
    exact KeepsJH.readStep (KeepsJH.rateStep hx)

/-! ### The engine's review functions (`ReviewHandler.lean`) -/

theorem KeepsJH.engineTell {a st : Stepping} {e : Effect} (h : KeepsJH a st) : KeepsJH a (Workflow.engineTell st e) :=
  KeepsJH.of_tasks h rfl rfl

/-- The core's records the engine puts back as they were before (`keepCore`): the runs are `b`'s. -/
theorem KeepsJH.keepCore {a b x : Stepping} (hb : KeepsJH a b) (h : KeepsJH a x) :
    KeepsJH a (Workflow.keepCore b x) :=
  ⟨h.1, h.2.1, h.2.2.1, hb.2.2.2⟩

theorem KeepsJH.arrived {a st : Stepping} (h : KeepsJH a st) : KeepsJH a (Workflow.arrived st) :=
  KeepsJH.of_tasks h rfl rfl

theorem KeepsJH.seeReview {a st : Stepping} {v : ReviewFact} (h : KeepsJH a st) :
    KeepsJH a (Workflow.seeReview st v) := by
  unfold Workflow.seeReview
  split
  · exact KeepsJH.of_tasks h rfl rfl
  · exact h

/-- The engine's wait for an attestation keeps the task's state: a task out of `Unjoined` stays out of it with its
joined head, and one in it (running, or ended) stays in it, at or past its first attesting place where it runs. -/
theorem KeepsJH.engineWait {a st : Stepping} {ti : Nat} (h : KeepsJH a st)
    (hf : HasHead a.s ti ∨ firstAttesting (st.s.tasks.getD ti default) ≤ (st.s.tasks.getD ti default).«at») :
    KeepsJH a (Workflow.engineWait st ti) := by
  unfold Workflow.engineWait
  dsimp only
  split
  · exact h
  · refine KeepsJH.put h rfl rfl ?_
    have hT := h.task ti
    rcases hf with hH | hf
    · exact hT.headed rfl rfl hH
    · refine hT.keep rfl rfl (fun hr hnu => (hT.2 hr).1 fun hU => hnu ?_) (fun hd => hd)
      rcases hU with ⟨-, hs⟩ | ⟨-, hs, -⟩ | ⟨hs, -, -⟩ | hs | hs
      · exact Or.inr (Or.inl ⟨rfl, hs, hf⟩)
      · exact Or.inr (Or.inl ⟨rfl, hs, hf⟩)
      · exact Or.inr (Or.inl ⟨rfl, hs, hf⟩)
      · exact Or.inr (Or.inr (Or.inr (Or.inl hs)))
      · exact Or.inr (Or.inr (Or.inr (Or.inr hs)))

theorem KeepsJH.engineEnter {a st : Stepping} {ti : Nat} (h : KeepsJH a st) :
    KeepsJH a (Workflow.engineEnter st ti) := by
  ok_unfold [Workflow.engineEnter]
  repeat' kj_step

theorem KeepsJH.engineTellStuckMergeState {a st : Stepping} {t : Task} {row : Row} {r : Round} {said : String}
    (h : KeepsJH a st) : KeepsJH a (Workflow.engineTellStuckMergeState st t row r said) := by
  ok_unfold [Workflow.engineTellStuckMergeState]
  repeat' kj_step

theorem KeepsJH.engineStuckRound {a st : Stepping} {t : Task} {row : Row} {before r : Round} {answered : Bool}
    {said : String} (h : KeepsJH a st) : KeepsJH a (Workflow.engineStuckRound st t row before r answered said) := by
  ok_unfold [Workflow.engineStuckRound]
  repeat' kj_step

theorem KeepsJH.engineRejectionReturnsWork {a st : Stepping} {t : Task} {row : Row} {failed : List String}
    {other : Nat} (h : KeepsJH a st) : KeepsJHP a (Workflow.engineRejectionReturnsWork st t row failed other) := by
  show KeepsJHP a _
  ok_unfold [Workflow.engineRejectionReturnsWork]
  repeat' kj_step

theorem KeepsJH.engineRejectedAttestation {a st : Stepping} {t : Task} {row : Row} {other : Nat}
    (h : KeepsJH a st) : KeepsJHP a (Workflow.engineRejectedAttestation st t row other) := by
  show KeepsJHP a _
  ok_unfold [Workflow.engineRejectedAttestation]
  repeat' kj_step
  all_goals first
    | exact KeepsJH.engineRejectionReturnsWork ‹_›
    | skip

/-- One round of the engine's finish makes only a passed task done; it makes no task passed. -/
theorem KeepsJH.engineFinishPass {a st : Stepping} (h : KeepsJH a st) : KeepsJH a (Workflow.engineFinishPass st) := by
  ok_unfold [Workflow.engineFinishPass]
  repeat' kj_step

theorem KeepsJH.engineFinishRounds {a : Stepping} :
    ∀ (n : Nat) {st : Stepping}, KeepsJH a st → KeepsJH a (Workflow.engineFinishRounds n st)
  | 0, _, h => h
  | n + 1, st, h => by
    unfold Workflow.engineFinishRounds
    dsimp only
    split
    · exact KeepsJH.engineFinishPass h
    · exact KeepsJH.engineFinishRounds n (KeepsJH.engineFinishPass h)

theorem KeepsJH.engineFinishAttested {a st : Stepping} (h : KeepsJH a st) :
    KeepsJH a (Workflow.engineFinishAttested st) :=
  KeepsJH.engineFinishRounds _ h

theorem KeepsJH.engineMergeAttested {a st : Stepping} {ti : Nat} (h : KeepsJH a st) :
    KeepsJHP a (Workflow.engineMergeAttested st ti) := by
  show KeepsJHP a _
  ok_unfold [Workflow.engineMergeAttested]
  repeat' kj_step
  all_goals first | exact KeepsJH.engineFinishAttested ‹_› | skip

/-- The rejoin of an attester whose own work is on main writes its task running (`SettleAttest.Rejoined`) and a
join (`engineRejoinAttester`), or, where it implements or its first attesting place is off its line, the wait for its
attestation: its runs as `RejoinOK` reads them, its first attesting place on its line where it implements nothing. -/
theorem KeepsJH.engineRejoinAttester {a st : Stepping} {ti : Nat} (h : KeepsJH a st) (hR : RejoinOK a st ti)
    (hok : implements (st.s.tasks.getD ti default) = true ∨
      (stepAt (st.s.tasks.getD ti default) (firstAttesting (st.s.tasks.getD ti default))).2 = true) :
    KeepsJH a (Workflow.engineRejoinAttester st ti) := by
  unfold Workflow.engineRejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · rename_i hc
    refine KeepsJH.engineWait h (Or.inl ?_)
    rcases hok with hi | hk
    · exact hasHead_of_implements h hi
    · simp only [Bool.or_eq_true, Bool.not_eq_true'] at hc
      rcases hc with hi | hk'
      · exact hasHead_of_implements h hi
      · rw [hk] at hk'; exact absurd hk' (by decide)
  · refine KeepsJH.arrived (KeepsJH.engineTell (KeepsJH.put h rfl rfl ?_))
    exact TaskJH.keepGen (KeepsJH.task h ti) rfl rfl (fun _ hnu => absurd (Or.inl ⟨rfl, rfl⟩) hnu) hR
      (fun hd => absurd ((isDone_running rfl).symm.trans hd) (by decide))

/-! ### The engine's moves, which may err (`Option`) -/

namespace JHWalk

/-- Every result of an `Option` computation meets `I`. -/
def Opt {α : Type} (I : α → Prop) (o : Option α) : Prop := ∀ x, o = some x → I x

theorem opt_pure {α : Type} {I : α → Prop} {a : α} (h : I a) : Opt I (pure a) := by
  intro x hx
  cases hx
  exact h

theorem opt_some {α : Type} {I : α → Prop} {a : α} (h : I a) : Opt I (some a) := by
  intro x hx
  cases hx
  exact h

theorem opt_failure {α : Type} {I : α → Prop} : Opt I (failure : Option α) := by
  intro x hx
  cases hx

theorem opt_bind {α β : Type} {I : β → Prop} {J : α → Prop} {m : Option α} {k : α → Option β}
    (hm : Opt J m) (hk : ∀ a, J a → Opt I (k a)) : Opt I (m >>= k) := by
  intro x hx
  cases hm' : m with
  | none => rw [hm'] at hx; cases hx
  | some a => rw [hm'] at hx; exact hk a (hm a hm') x hx

theorem opt_ite {α : Type} {I : α → Prop} {c : Prop} [Decidable c] {a b : Option α} (ha : Opt I a)
    (hb : Opt I b) : Opt I (if c then a else b) := by
  split
  · exact ha
  · exact hb

/-- A loop in `Option` keeps an invariant each pass keeps, whether the pass goes on or stops. -/
theorem opt_forIn {α β : Type} (l : List α) (init : β) (f : α → β → Option (ForInStep β)) (I : β → Prop)
    (h0 : I init) (hf : ∀ a ∈ l, ∀ b, I b → Opt (fun r => I r.value) (f a b)) : Opt I (forIn l init f) := by
  induction l generalizing init with
  | nil => exact opt_pure h0
  | cons a l ih =>
    rw [List.forIn_cons]
    refine opt_bind (hf a List.mem_cons_self init h0) fun r hr => ?_
    cases r with
    | done b => exact opt_pure hr
    | yield b => exact ih b hr fun a' ha' => hf a' (List.mem_cons_of_mem _ ha')

/-- A pass that errs (`failure`) has no result. -/
theorem opt_failure_bind {α β : Type} {I : β → Prop} {k : α → Option β} : Opt I ((failure : Option α) >>= k) :=
  opt_bind (J := fun _ => False) opt_failure fun _ hf => hf.elim

/-- A bind whose first part meets the invariant of the whole, as each engine move does. -/
theorem opt_bind_same {α : Type} {I : α → Prop} {m : Option α} {k : α → Option α} (hm : Opt I m)
    (hk : ∀ a, I a → Opt I (k a)) : Opt I (m >>= k) :=
  opt_bind hm hk

end JHWalk

/-- The walk of an engine move that may err, for `KeepsJH`: its branches, its errors, its binds of the engine's moves
(each named lemma gives the invariant of the move's result), and the steppings it returns. -/
syntax "opt_kj" ("[" term,* "]")? : tactic

macro_rules
  | `(tactic| opt_kj) => `(tactic| opt_kj [])
  | `(tactic| opt_kj [$ls,*]) => do
    let binds ← ls.getElems.mapM fun l => `(tacticSeq| refine JHWalk.opt_bind_same ($l ?_) fun _ _ => ?_)
    let directs ← ls.getElems.mapM fun l => `(tacticSeq| refine $l ?_)
    `(tactic| (
      repeat' (first
        | exact JHWalk.opt_failure
        | exact JHWalk.opt_failure_bind
        | with_reducible apply JHWalk.opt_ite
        | with_reducible apply JHWalk.opt_pure
        | first | fail "no bind" $[| $binds]*
        | first | fail "no move" $[| $directs]*
        | split)
      all_goals (try dsimp only [ForInStep.value])
      all_goals (repeat' (first | assumption | kj_step))))

/-- The engine's gate in an `Option` walk, where `engineMoveOn` reads its pure result (`some`). -/
theorem optKj_gate_bind {a st : Stepping} {ti : Nat} {k : Bool × Stepping → Option Stepping} (h : KeepsJH a st)
    (hk : ∀ p : Bool × Stepping, KeepsJH a p.2 → JHWalk.Opt (KeepsJH a) (k p)) :
    JHWalk.Opt (KeepsJH a) (some (Workflow.engineMergeAttested st ti) >>= k) :=
  JHWalk.opt_bind (JHWalk.opt_some (KeepsJH.engineMergeAttested (ti := ti) h)) hk

set_option maxHeartbeats 1000000 in
/-- The engine's move on, at an approval's head (`hrow`, `Heads.engineReviewRound_approved`): its head recorded, not
empty, its gate, and the move past its line (`doneState`) or to its next place. -/
theorem KeepsJH.engineMoveOn {a st : Stepping} {ti : Nat} {row : Row} (h : KeepsJH a st) (hH : HasHead a.s ti)
    (hrow : row.decision.head ≠ "") : JHWalk.Opt (KeepsJH a) (Workflow.engineMoveOn st ti row) := by
  have hd : decisionHeld row.decision = true := by unfold decisionHeld; simp [hrow]
  have hhe : (row.decision.head == "") = false := by simpa using hrow
  unfold Workflow.engineMoveOn
  dsimp only
  simp only [hd, ↓reduceIte, hhe, Bool.false_and, Bool.false_eq_true]
  repeat' (first
    | exact JHWalk.opt_failure
    | exact JHWalk.opt_failure_bind
    | with_reducible apply JHWalk.opt_ite
    | with_reducible apply JHWalk.opt_pure
    | refine optKj_gate_bind ?_ fun _ _ => ?_
    | split)
  all_goals (try dsimp only [ForInStep.value])
  all_goals (repeat' (first
    | assumption
    | exact TaskJH.newHeadH (KeepsJH.task h ti) rfl hH hrow
    | exact h.runs
    | kj_step))

/-- An attested input of a task of `s` implements: an implementation input of a task that implements nothing does
(`mem_implementationInputs_implements`), and a task that implements attests itself alone. -/
theorem implements_of_attested {s : State} {t : Task} {p : Int64} {id : String} (hN : (s.tasks.map (·.id)).Nodup)
    (ht : implements t = true → ∃ ti < s.tasks.length, s.tasks.getD ti default = t) (h : id ∈ attestedInputs s t p) :
    implements (taskOf s.tasks id).1 = true := by
  unfold attestedInputs at h
  split at h
  · exact absurd h List.not_mem_nil
  · dsimp only at h
    split at h
    · exact absurd h List.not_mem_nil
    · split at h
      · rename_i himp
        split at h
        · exact absurd h List.not_mem_nil
        · rw [List.mem_singleton] at h
          subst h
          obtain ⟨ti, hti, rfl⟩ := ht himp
          rw [Progress.Heads.taskOf_of_mem hN (Rows.getD_mem hti)]
          exact himp
      · exact RejoinMono.mem_implementationInputs_implements h

/-- The head the reference held at an index the walk finds for an id whose task implements: the field reads no task
that implements. -/
theorem hasHead_of_implementsAt {a x b : Stepping} (hx : KeepsJH a x) (hb : KeepsJH a b) {id : String}
    (himp : implements (taskOf x.s.tasks id).1 = true) : HasHead a.s (taskIndex b.s.tasks id).1 := by
  intro hr _
  rw [hb.index] at hr
  have hR := hr.2.1
  have e : taskOf x.s.tasks id = if (taskIndex x.s.tasks id).2 then
      (x.s.tasks.getD (taskIndex x.s.tasks id).1 default, true) else (default, false) := rfl
  rw [e, hx.index] at himp
  split at himp
  · have hsh := (hx.task (taskIndex a.s.tasks id).1).1
    rw [implements_shape hsh, hR] at himp
    exact absurd himp (by decide)
  · exact absurd himp (by decide)

/-- `stepAt` reads the line alone. -/
theorem stepAt_line {u v : Task} (h : u.line = v.line) (p : Int64) : stepAt u p = stepAt v p := by
  unfold stepAt; rw [h]

/-- A place at which a step stands has a line of at least one step. -/
theorem line_pos_of_ok {t : Task} {p : Int64} (hok : (stepAt t p).2 = true) : 0 < t.line.length := by
  obtain ⟨h1, h2⟩ := SelfCovStep.stepAt_ok hok
  by_contra hl
  have h0 : t.line.length = 0 := by omega
  rw [h0] at h2
  apply h2
  have := mt (Int64.lt_iff_toInt_lt.2) h1
  have e1 : (1 : Int64).toInt = 1 := by decide
  have e0 : (Int64.ofNat 0).toInt = 0 := by decide
  show Int64.ofNat 0 < p
  rw [Int64.lt_iff_toInt_lt, e0]
  omega

/-- The first attesting place of a line of at least one and fewer than `2 ^ 62` steps stands on the line. -/
theorem firstAttesting_on {t : Task} (hpos : 0 < t.line.length) (hN : t.line.length < 2 ^ 62) :
    (stepAt t (firstAttesting t)).2 = true := by
  rcases Progress.Heads.firstAttesting_spec t with h | ⟨j, hj, -, h⟩
  · rw [h, (by decide : (1 : Int64) = Int64.ofNat (0 + 1)), Rows.stepAt_place t hpos hN]
  · rw [h, Rows.stepAt_place t hj hN]

/-- The engine's return of an attester's failed inputs: each returned input implements, so the field reads none of
them; the attester, which attests a failed input at its place, so stands at or past its first attesting place, waits
for its attestation (`engineWait`) or is rejoined (`engineRejoinAttester`) there. -/
theorem KeepsJH.engineReturnAttested {a st : Stepping} {ti : Nat} {row : Row} (h : KeepsJH a st)
    (hLn : (st.s.tasks.getD ti default).line.length < 2 ^ 62) :
    JHWalk.Opt (KeepsJH a) (Workflow.engineReturnAttested st ti row) := by
  unfold Workflow.engineReturnAttested
  dsimp only
  split
  · exact JHWalk.opt_failure_bind
  rename_i hne
  have hne' : failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
      (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at» row.role).1.entry ≠ [] :=
    fun h0 => hne (by rw [h0]; rfl)
  obtain ⟨id0, hid0⟩ := List.exists_mem_of_ne_nil _ hne'
  have hAtt := List.ne_nil_of_mem (failedInputs_mem _ _ _ _ id0 hid0)
  have hfa := firstAttesting_le_attested hAtt hLn
  have hpos := line_pos_of_ok (attested_ok hAtt).1
  refine JHWalk.opt_bind (J := KeepsJH a) (JHWalk.opt_forIn _ _ _ (KeepsJH a) ?_ fun id _ b hb =>
    JHWalk.opt_pure (KeepsJH.keepCore hb (KeepsJH.tellInputHead hb))) fun y hy => ?_
  · split
    · exact h
    · exact KeepsJH.engineWait h (Or.inr hfa)
  refine JHWalk.opt_bind (J := KeepsJH a)
    (JHWalk.opt_forIn _ _ _ (KeepsJH a) hy fun id hid b hb => ?_) fun z hz => ?_
  · have hH : HasHead a.s (taskIndex b.s.tasks id).1 := by
      refine hasHead_of_implementsAt h hb (implements_of_attested h.nodup (fun himp => ?_)
        (failedInputs_mem _ _ _ _ id hid))
      by_cases hti : ti < st.s.tasks.length
      · exact ⟨ti, hti, rfl⟩
      · rw [getD_default_of_le (by omega)] at himp
        exact absurd himp (by decide)
    opt_kj
  · have hl : (z.s.tasks.getD ti default).line = (st.s.tasks.getD ti default).line :=
      (shape_eq ((hz.task ti).1.trans (h.task ti).1.symm)).2.2
    split
    · refine JHWalk.opt_pure (KeepsJH.engineRejoinAttester hz (fun hr hj r hr' he hp => ?_) (Or.inr ?_))
      · rw [MergedNeverBack.firstAttesting_of_line hl] at hp
        exact (((h.task ti).2 hr).2.2.1 hj).2.2.1 r hr' he (Int64.le_trans hp hfa)
      · rw [stepAt_line hl, MergedNeverBack.firstAttesting_of_line hl]
        exact firstAttesting_on hpos hLn
    · exact JHWalk.opt_pure hz

/-- The review handler's gate on the task at `ti` (its contract `AttestsAnInput`): on a plan that attests, it implements
nothing and attests an input at its place. -/
def RevAttests (st : Stepping) (ti : Nat) : Prop :=
  st.s.attests = true ∧ implements (st.s.tasks.getD ti default) = false ∧
    attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ []

/-- The return of the work: an attester that attests an input returns through the attestation wait
(`engineReturnAttested`); any other task goes back to a step, which needs its joined head. -/
theorem KeepsJH.engineReturnWork {a st : Stepping} {ti : Nat} {row : Row} (h : KeepsJH a st)
    (hLn : (st.s.tasks.getD ti default).line.length < 2 ^ 62)
    (hG : HasHead a.s ti ∨ RevAttests st ti) : JHWalk.Opt (KeepsJH a) (Workflow.engineReturnWork st ti row) := by
  unfold Workflow.engineReturnWork
  dsimp only
  split
  · exact KeepsJH.engineReturnAttested h hLn
  · rename_i hc
    have hH : HasHead a.s ti := hG.resolve_right fun ⟨h1, h2, h3⟩ => hc (by
      simp only [h1, h2, Bool.not_false, Bool.true_and, decide_eq_true_eq]
      exact List.length_pos_iff.mpr h3)
    opt_kj

/-- The rejection writes no task and keeps the plan (`Heads.rj_frame`), so the gate holds after it. -/
theorem revAttests_rej {st : Stepping} {ti : Nat} {t : Task} {row : Row} {o : Nat} (h : RevAttests st ti) :
    RevAttests (engineRejectedAttestation st t row o).2 ti := by
  obtain ⟨ht, ha⟩ := Progress.Heads.rj_frame st t row o
  unfold RevAttests attestedInputs at h ⊢
  rw [ht, ha]
  exact h

/-- The rejection keeps the tasks (`Heads.rj_frame`), so each line's length. -/
theorem lineB_rej {st : Stepping} {ti : Nat} {t : Task} {row : Row} {o : Nat}
    (h : (st.s.tasks.getD ti default).line.length < 2 ^ 62) :
    ((engineRejectedAttestation st t row o).2.s.tasks.getD ti default).line.length < 2 ^ 62 := by
  rw [(Progress.Heads.rj_frame st t row o).1]; exact h

/-- Where the task waits and attests an input, the approval answers not ready (`approveAttestation`'s wait refusal). -/
theorem approve_waits {st : Stepping} {t : Task} {row : Row} (hw : t.wait ≠ "")
    (hin : attestedInputs st.s t t.«at» ≠ []) : (approveAttestation st t row).1 = false := by
  unfold approveAttestation
  simp only [Id.run_pure, Id.run_bind]
  split
  · rename_i h0
    exact absurd (List.eq_nil_of_length_eq_zero (by simpa using h0)) hin
  · split
    · rfl
    · rename_i hc
      simp only [Bool.or_eq_true, beq_iff_eq, bne_iff_ne, ne_eq, not_or, Classical.not_not] at hc
      exact absurd hc.2 hw

/-- A task done or verifying stands at no open review round (`reviewRoundOpen`): it stands done or verifying, and runs
no step. -/
theorem roundOpen_ended {t : Task} (h : t.state = TaskDone ∨ t.state = TaskVerifying) : reviewRoundOpen t = false := by
  unfold reviewRoundOpen engineReviewerRunsAt engineStanding enginePhaseAt
  generalize stepAt t t.«at» = q
  rcases q with ⟨st, ok⟩
  rcases h with h | h <;> rw [h] <;> simp (config := { decide := true })

/-- The engine's settle of a review round: its rejection and approval write evidence alone, then the return or the
move keeps the walk, of a task whose joined head the reference held, or one the gate holds of (`RevAttests`) that
waits (no approval moves it, and its rejection returns through its attestation wait), or one that ended (no round). -/
theorem KeepsJH.engineSettleReview {a st : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} (h : KeepsJH a st) (hLn : (st.s.tasks.getD ti default).line.length < 2 ^ 62)
    (hG : HasHead a.s ti ∨ (RevAttests st ti ∧ (st.s.tasks.getD ti default).wait ≠ "") ∨
      (st.s.tasks.getD ti default).state = TaskDone ∨ (st.s.tasks.getD ti default).state = TaskVerifying) :
    JHWalk.Opt (KeepsJH a) (Workflow.engineSettleReview st ti row before said answered) := by
  rcases hG with hH | ⟨hR, hw⟩ | hend
  · unfold Workflow.engineSettleReview
    dsimp only
    split
    · opt_kj [(KeepsJH.engineReturnWork · hLn (Or.inl hH)), (KeepsJH.engineReturnWork · (lineB_rej hLn) (Or.inl hH))]
    · split
      · rename_i _ hap
        have hrow := (Progress.Heads.engineReviewRound_approved (by simpa using hap)).2
        opt_kj [(KeepsJH.engineMoveOn · hH hrow)]
      · opt_kj
  · have hrf := approve_waits (row := row) hw hR.2.2
    unfold Workflow.engineSettleReview
    dsimp only
    simp only [hrf, Bool.not_false, ↓reduceIte]
    opt_kj [(KeepsJH.engineReturnWork · (lineB_rej hLn) (Or.inr (revAttests_rej hR))),
      (KeepsJH.engineReturnWork · hLn (Or.inr hR))]
  · rw [Progress.Heads.engineSettleReview_closed (roundOpen_ended hend)]
    intro y hy
    cases hy
    exact h

/-! ### The events -/

namespace JHWalk

/-- `T`, at index `i` of a state an event reaches from `s`: `s`'s task there in shape; where the field reads it, out
of `Unjoined` only with a joined head, and with no joined head only where `s`'s task had none, with `s`'s task's joined
inputs and passed head, no run of `s` of its id at or before its place, and done only where `s`'s task was. -/
def TaskOut (s : State) (i : Nat) (T : Task) : Prop :=
  shape T = shape (s.tasks.getD i default) ∧
    (Reads s.attests (s.tasks.getD i default) →
      (¬ Unjoined T → T.joinedHead ≠ "") ∧
        (T.joinedHead = "" → (s.tasks.getD i default).joinedHead = "" ∧
          T.joinedInputs = (s.tasks.getD i default).joinedInputs ∧
          T.passedHead = (s.tasks.getD i default).passedHead ∧
          (∀ r ∈ s.runs, r.task = (s.tasks.getD i default).id → r.place ≤ T.«at» → False) ∧
          (isDone T = true → isDone (s.tasks.getD i default) = true)))

/-- What the statement reads of a step's output from its input `s`: the task count, each task as `TaskOut` says, and
each run a run of `s` in its task and place, or of a task with a joined head where the field reads it. -/
def JHOut (s : State) (out : State × List Effect) : Prop :=
  out.1.tasks.length = s.tasks.length ∧ (∀ i, TaskOut s i (out.1.tasks.getD i default)) ∧
    ∀ r ∈ out.1.runs, (∃ r0 ∈ s.runs, r0.task = r.task ∧ r0.place = r.place) ∨
      ∀ u ∈ out.1.tasks, u.id = r.task → Reads s.attests u → u.joinedHead ≠ ""

/-- A stepping the walk anchors at, reached from `s`: `s`'s plan, runs and task count, each task as `TaskOut` says. -/
def AnchorOut (s : State) (b : Stepping) : Prop :=
  b.s.attests = s.attests ∧ b.s.runs = s.runs ∧ b.s.tasks.length = s.tasks.length ∧
    ∀ i, TaskOut s i (b.s.tasks.getD i default)

/-- A task out of `Unjoined` has a joined head where the field reads it, in a reference that keeps the field. -/
theorem hasHead_of_starts {a : Stepping} (hS : StartsJH a) {i : Nat} (h : ¬ Unjoined (a.s.tasks.getD i default)) :
    HasHead a.s i :=
  fun hr => ((hS i).1 hr).resolve_right h

/-- The input anchors its own walk. -/
theorem anchor_refl {s : State} {E : List Effect} {t : Core.Time} (hS : StartsJH { s, effects := E, «at» := t }) :
    AnchorOut s { s, effects := E, «at» := t } :=
  ⟨rfl, rfl, rfl, fun i => ⟨rfl, fun hr => ⟨fun hnu => ((hS i).1 hr).resolve_right hnu,
    fun hj => ⟨hj, rfl, rfl, ((hS i).2 hr).2 hj, id⟩⟩⟩⟩

/-- An anchor keeps the field, so the walk starts there: its tasks keep `JGt` (`TaskOut`); one the field reads with no
joined head has `s`'s joined inputs and passed head, none where `s` keeps the field, and no run at or before its place;
and its needs are `s`'s (its shape). -/
theorem AnchorOut.starts {s : State} {b : Stepping} (hb : AnchorOut s b) (hS : StartsJH { s, effects := [], «at» := 0 }) :
    StartsJH b := by
  intro i
  have hT := hb.2.2.2 i
  have hR : Reads b.s.attests (b.s.tasks.getD i default) → Reads s.attests (s.tasks.getD i default) := fun hr => by
    rw [hb.1] at hr
    exact (reads_shape hT.1).1 hr
  refine ⟨fun hr => ?_, fun hr => ⟨⟨fun hj => ?_, ?_⟩, fun hj r hr' he hp => ?_⟩⟩
  · by_cases hU : Unjoined (b.s.tasks.getD i default)
    · exact Or.inr hU
    · exact Or.inl ((hT.2 (hR hr)).1 hU)
  · obtain ⟨hs, hji, hph, -, -⟩ := (hT.2 (hR hr)).2 hj
    rw [hji, hph]
    exact ((hS i).2 (hR hr)).1.1 hs
  · rw [(shape_eq hT.1).2.1]
    exact ((hS i).2 (hR hr)).1.2
  · rw [hb.2.1] at hr'
    exact ((hT.2 (hR hr)).2 hj).2.2.2.1 r hr' (he.trans (shape_eq hT.1).1) hp

/-- An anchor's task ids are `s`'s. -/
theorem AnchorOut.nodup {s : State} {b : Stepping} (hb : AnchorOut s b) (hN : (s.tasks.map (·.id)).Nodup) :
    (b.s.tasks.map (·.id)).Nodup := by
  have hsh : b.s.tasks.map shape = s.tasks.map shape := by
    refine List.ext_getElem (by simp [hb.2.2.1]) fun i h1 h2 => ?_
    have := (hb.2.2.2 i).1
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1),
      List.getElem?_eq_getElem (by simpa using h2), Option.getD_some] at this
    simpa using this
  rw [ids_of_shape hsh]
  exact hN

/-- **The walk from an anchor gives `JHOut`**: each task the walk writes keeps the anchor's joined head and inputs
where the field reads it (`TaskJH`), so it keeps what the anchor's task kept of `s`'s (`TaskOut`); a run the walk adds
is of a task whose head the anchor holds. -/
theorem jhOut_ofR {s : State} {b : Stepping} {out : State × List Effect} (hL : ListJH b out.1.tasks)
    (hRn : RunsJH b out.1.runs) (hb : AnchorOut s b) : JHOut s out := by
  have hTX : ∀ i, TaskOut s i (out.1.tasks.getD i default) := fun i => by
    have hT := hL.2 i
    have hO := hb.2.2.2 i
    refine ⟨hT.1.trans hO.1, fun hr => ?_⟩
    have hrb : Reads b.s.attests (b.s.tasks.getD i default) := by
      rw [hb.1]; exact (reads_shape hO.1).2 hr
    obtain ⟨h1, h2, h3, -⟩ := hT.2 hrb
    refine ⟨fun hnu hj => h1 hnu (h2.2 hj), fun hj => ?_⟩
    obtain ⟨hs, hji, hph, hrn, hdn⟩ := (hO.2 hr).2 (h2.2 hj)
    obtain ⟨k1, k2, k3, k4⟩ := h3 (h2.2 hj)
    refine ⟨hs, k1.trans hji, k2.trans hph, fun r hr' he hp => ?_, fun hd => hdn (k4 hd)⟩
    rw [← hb.2.1] at hr'
    exact k3 r hr' (he.trans (shape_eq hO.1).1.symm) hp
  refine ⟨hL.1.trans hb.2.2.1, hTX, fun r hr => ?_⟩
  rcases hRn r hr with ⟨r0, hr0, he⟩ | hH
  · exact Or.inl ⟨r0, hb.2.1 ▸ hr0, he⟩
  · refine Or.inr fun u hu hid hRu => ?_
    obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hu
    have hjl : j < b.s.tasks.length := by rw [← hL.1]; exact hj
    have hg : out.1.tasks.getD j default = out.1.tasks[j] := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some]
    have hT := hL.2 j
    rw [hg] at hT
    have hrb : Reads b.s.attests (b.s.tasks.getD j default) := by
      rw [hb.1]; exact (reads_shape hT.1).1 hRu
    intro h0
    exact hH j hjl (by rw [← (shape_eq hT.1).1]; exact hid) hrb ((hT.2 hrb).2.1.2 h0)

theorem jhOut_of {s : State} {b X : Stepping} (h : KeepsJH b X) (hb : AnchorOut s b) (E : List Effect) :
    JHOut s (X.s, E) :=
  jhOut_ofR (out := (X.s, E)) (listJH_of h) h.runs hb

theorem jhOut_refuse {s : State} {b X : Stepping} {status : Int64} {code w : String} (h : KeepsJH b X)
    (hb : AnchorOut s b) : JHOut s (refuse X status code w) :=
  jhOut_of (KeepsJH.emit (f := { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words := w } })
    h) hb _

theorem jhOut_refuseSpent {s : State} {b X : Stepping} {r : Report} {code w : String} (h : KeepsJH b X)
    (hb : AnchorOut s b) : JHOut s (refuseSpent X r code w) :=
  jhOut_refuse (KeepsJH.spend h) hb

/-- An output that keeps the state's tasks and runs. -/
theorem jhOut_same {s : State} {out : State × List Effect} (hS : StartsJH { s, effects := [], «at» := 0 })
    (h : out.1 = s) : JHOut s out := by
  obtain ⟨S, E⟩ := out
  dsimp only at h
  subst h
  exact ⟨rfl, fun i => (anchor_refl hS).2.2.2 i, fun r hr => Or.inl ⟨r, hr, rfl, rfl⟩⟩

/-- An anchor that keeps the tasks, the plan and the runs. -/
theorem anchor_same {s : State} {b : Stepping} (hS : StartsJH { s, effects := [], «at» := 0 })
    (ha : b.s.attests = s.attests) (hr : b.s.runs = s.runs) (ht : b.s.tasks = s.tasks) : AnchorOut s b :=
  ⟨ha, hr, by rw [ht], fun i => by rw [ht]; exact (anchor_refl hS).2.2.2 i⟩

/-- One task written with a joined head and its shape kept, the others, the plan and the runs kept: an anchor. -/
theorem anchor_put {s : State} {b : Stepping} (hS : StartsJH { s, effects := [], «at» := 0 })
    (ha : b.s.attests = s.attests) (hr : b.s.runs = s.runs) {L : List Task} {i : Nat} {T : Task}
    (ht : b.s.tasks = putTask L i T) (hL : L = s.tasks) (hsh : shape T = shape (s.tasks.getD i default))
    (hj : T.joinedHead ≠ "") : AnchorOut s b := by
  subst hL
  refine ⟨ha, hr, by rw [ht, putTask, List.length_set], fun j => ?_⟩
  rw [ht, putTask]
  by_cases hij : i = j
  · subst hij
    by_cases hi : i < s.tasks.length
    · rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
      exact ⟨hsh, fun _ => ⟨fun _ => hj, fun h => absurd h hj⟩⟩
    · rw [List.set_eq_of_length_le (by omega)]
      exact (anchor_refl hS).2.2.2 i
  · rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hij, ← List.getD_eq_getElem?_getD]
    exact (anchor_refl hS).2.2.2 j

/-- A report's evidence kept, and its task's joins read where the report read a head (`joinedOf`), the head the
report's commit (`hrc`: the read names the commit, `ReadsCommit`), so not empty: an anchor. -/
theorem anchor_keepAttestations {s : State} {x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (hS : StartsJH { s, effects := [], «at» := 0 }) (ha : x.s.attests = s.attests) (hr : x.s.runs = s.runs)
    (ht : x.s.tasks = s.tasks) (hrc : r.read.head = "" ∨ r.read.head = r.commit) :
    AnchorOut s (keepAttestations x ti r kept) := by
  obtain ⟨k1, k2, -⟩ := keepEvidence_only x kept
  obtain ⟨-, -, k3⟩ := Progress.Heads.keepEvidence_facts x kept
  rw [keepAttestations_eq]
  split
  · exact anchor_same hS (k3.trans ha) (k2.trans hr) (k1.trans ht)
  · rename_i hne
    have hc : r.commit ≠ "" := by
      rcases hrc with h0 | h0
      · exact absurd (by rw [h0]; rfl) hne
      · rw [← h0]; intro h1; exact hne (by rw [h1]; rfl)
    obtain ⟨hsh, -⟩ := joinedOf_ok ((keepEvidence x kept).s.tasks.getD ti default) r
    obtain ⟨hj, -⟩ := joinedOf_fields ((keepEvidence x kept).s.tasks.getD ti default) r
    have hsh' : shape (joinedOf ((keepEvidence x kept).s.tasks.getD ti default) r) = shape (s.tasks.getD ti default) := by
      rw [hsh, k1, ht]
    exact anchor_put hS (k3.trans ha) (k2.trans hr) rfl (k1.trans ht) hsh' (hj ▸ hc)

/-- **Rule 17's taking anchors the report's walk** (`takenSt`): the key spent, the row written, the owed task closed,
and where the report is current on a plan that attests, its evidence kept and its commit written as its task's
joined head. -/
theorem anchor_takenSt {s : State} {t : Core.Time} {r : Report} (hS : StartsJH { s, effects := [], «at» := 0 })
    (hrc : r.read.head = "" ∨ r.read.head = r.commit) : AnchorOut s (Workflow.takenSt s t r) := by
  unfold Workflow.takenSt
  simp only [Id.run_pure, Id.run_bind]
  split
  · exact anchor_keepAttestations hS (by rw [closeOwed_eq]; rfl) (by rw [closeOwed_eq]; rfl)
      (by rw [closeOwed_eq]; rfl) hrc
  · exact anchor_same hS (by rw [closeOwed_eq]; rfl) (by rw [closeOwed_eq]; rfl) (by rw [closeOwed_eq]; rfl)

/-- An anchor keeps the joined head of a task whose head `s` holds where the field reads it. -/
theorem AnchorOut.hasHead {s : State} {b : Stepping} (hb : AnchorOut s b) {i : Nat} (hH : HasHead s i) :
    HasHead b.s i := fun hr hj => by
  have hO := hb.2.2.2 i
  have hrs : Reads s.attests (s.tasks.getD i default) := by
    rw [hb.1] at hr; exact (reads_shape hO.1).1 hr
  exact hH hrs ((hO.2 hrs).2 hj).1

/-- The invariant's `DoneNoRun` at each index: past the tasks the default task stands, which the field does not read. -/
theorem doneNoRunI_of {a : State} (hD : Progress.JoinedHead.DoneNoRun a) : DoneNoRunI a := by
  intro i hr hj hd
  by_cases hi : i < a.tasks.length
  · have hm : a.tasks.getD i default ∈ a.tasks := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
      exact List.getElem_mem hi
    exact hD _ hm hr hj hd
  · rw [getD_default_of_le (by omega)] at hr
    obtain ⟨-, -, ⟨p, hp⟩, -⟩ := hr
    rw [isStepPlace_default] at hp
    exact absurd hp (by decide)

/-- An anchor keeps `DoneNoRunI`: a task it reads with no joined head had none in `s`, done there where it is done, and
the anchor's runs are `s`'s. -/
theorem doneNoRun_anchor {s : State} {b : Stepping} (hb : AnchorOut s b) (hD : DoneNoRunI s) : DoneNoRunI b.s := by
  intro i hr hj hd r hr' he
  have hT := hb.2.2.2 i
  have hrs : Reads s.attests (s.tasks.getD i default) := by rw [hb.1] at hr; exact (reads_shape hT.1).1 hr
  obtain ⟨hs, -, -, -, hdn⟩ := (hT.2 hrs).2 hj
  rw [hb.2.1] at hr'
  exact hD i hrs hs (hdn hd) r hr' (he.trans (shape_eq hT.1).1)

/-- Rule 17's taking keeps the issue's place in or out of the workflow. -/
theorem afterTaken_ow (s : State) (t : Core.Time) (r : Report) :
    (Workflow.afterTaken s t r).s.outOfWorkflow = s.outOfWorkflow := by
  show Ow s.outOfWorkflow (Workflow.afterTaken s t r)
  have h0 : Ow s.outOfWorkflow (Workflow.takenSt s t r) := (Progress.Heads.takenSt_view s t r).2
  unfold Workflow.afterTaken
  generalize Workflow.takenSt s t r = X at h0 ⊢
  dsimp only [Id.run, pure, bind]
  repeat' first
    | exact h0
    | split
    | exact ow_emit h0
    | exact Ow.moveOn h0
    | exact Ow.tellPullRequestAtAnotherHead h0
    | exact Ow.returnWork h0
    | exact Ow.settleRound h0
    | exact Ow.tellLateReview h0
    | exact ow_emit (Ow.tellLateReview h0)
    | exact Ow.mergerCompleted h0
    | exact ow_emit (Ow.mergerCompleted h0)
    | exact Ow.moveOn (O := s.outOfWorkflow) h0
    | rfl

/-- A report, from a state that keeps `JoinedHeadKept`, under the report's contracts (`ReportOK`) and its read naming
its commit (`ReadsCommit`): a refusal writes no task, and a taken report's stepping keeps the walk
(`keepsJH_afterTaken`) that the settle of the attestations keeps. -/
theorem jhOut_report (s : State) (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup)
    (hK : Progress.JoinedHead.JoinedHeadKept s) (hR : SelfCovStep.ReportOK s r)
    (hrc : r.read.head = "" ∨ r.read.head = r.commit) : JHOut s (report s t r) := by
  have hRS : Progress.JoinedHead.RerunSafe s := hK.2.2.2.2.2.2.2
  have hS : ∀ t, StartsJH { s, effects := [], «at» := t } := fun t => startsJH_of_kept hK [] t
  have hk : KeepsJH { s, effects := [], «at» := t } { s, effects := [], «at» := t } := KeepsJH.refl _ hN (hS t)
  have hA : AnchorOut s { s, effects := [], «at» := t } := anchor_refl (hS t)
  have hS0 := hS 0
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]
    exact jhOut_refuse hk hA
  · rw [report_appliedSame h]
    exact jhOut_same hS0 rfl
  · rw [report_changedRetry h]
    exact jhOut_refuse hk hA
  · rw [report_writeFailed h]
    exact jhOut_refuse hk hA
  · rw [report_noRun h]
    rcases servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
      with h1 | ⟨code, w, h1⟩
    · rw [h1]
      exact jhOut_same hS0 rfl
    · rw [h1]
      exact jhOut_refuse hk hA
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]
    exact jhOut_refuseSpent hk hA
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]
    exact jhOut_refuseSpent hk hA
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]
    exact jhOut_refuse hk hA
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]
    exact jhOut_refuse hk hA
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    exact jhOut_refuse (kj_ite (kj_ite (KeepsJH.emit hk) (KeepsJH.owe hk)) hk) hA
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]
      exact jhOut_refuseSpent hk hA
    · rw [hw]
      exact jhOut_refuse hk hA
  · have hb := anchor_takenSt (t := t) (r := r) hS0 hrc
    rw [report_afterTaken h]
    have hB : (Workflow.afterTaken s t r).s.outOfWorkflow = true ∨
        Progress.Heads.EndedState (Workflow.afterTaken s t r).s ∨ DoneNoRun (Workflow.takenSt s t r).s := by
      rcases hRS with ho | hE | hD
      · exact Or.inl ((afterTaken_ow s t r).trans ho)
      · obtain ⟨hv, ho⟩ := Progress.Heads.afterTaken_ended hE t r
        exact Or.inr (Or.inl (Progress.Heads.ended_of_view hE hv ho))
      · exact Or.inr (Or.inr (doneNoRun_anchor hb hD))
    exact jhOut_of (KeepsJH.settleAttestations (keepsJH_afterTaken hK h hR (hb.nodup hN) (hb.starts hS0) hb.2.2.1
      hb.hasHead) hB) hb _

/-- A step at an implementing phase that `stepAt` answers is a step of the line: a place past the line answers the
default step, whose phase is none. -/
theorem implementing_mem {t : Task} {p : Int64} (h : (stepAt t p).1.phase = Implementing) : (stepAt t p).1 ∈ t.line := by
  unfold stepAt at h ⊢
  split at h
  · exact absurd h (by decide)
  · rename_i hc
    rw [if_neg hc]
    dsimp only at h ⊢
    generalize (p - 1).toNatClampNeg = k at h ⊢
    by_cases hk : k < t.line.length
    · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]
      exact List.getElem_mem hk
    · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none] at h
      exact absurd h (by decide)

/-- A task standing at an implementing step implements, under the plan contract (`ImplementingImplements`), so the
field reads it not: its joined head is held vacuously. -/
theorem hasHead_of_implementing {s : State} {ti : Nat} (hI : ∀ u ∈ s.tasks, Progress.ImplementingImplements u)
    (h : standing (s.tasks.getD ti default) = Implementing) : HasHead s ti := by
  intro hr _
  have hst : (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.phase = Implementing := by
    unfold standing at h
    split at h
    · dsimp only at h
      split at h
      · exact h
      · exact absurd h (by decide)
    · split at h
      · exact absurd h (by decide)
      · split at h
        · exact absurd h (by decide)
        · split at h
          · exact absurd h (by decide)
          · exact absurd h (by decide)
  by_cases hti : ti < s.tasks.length
  · have hm : s.tasks.getD ti default ∈ s.tasks := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hti, Option.getD_some]
      exact List.getElem_mem hti
    have himp : implements (s.tasks.getD ti default) = true :=
      List.any_eq_true.mpr ⟨_, implementing_mem hst, hI _ hm _ (implementing_mem hst) hst⟩
    rw [hr.2.1] at himp
    exact absurd himp (by decide)
  · rw [getD_default_of_le (by omega)] at hst
    exact absurd hst (by decide)

/-- The core's pull-request event moves the implementation of a task that stands at an implementing step. -/
theorem hasHead_of_cond {s : State} {ti : Nat} {found : Bool} (hI : ∀ u ∈ s.tasks, Progress.ImplementingImplements u)
    (hc : ¬(!found || standing (s.tasks.getD ti default) != Implementing) = true) : HasHead s ti :=
  hasHead_of_implementing hI (by
    simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Classical.not_not] at hc
    exact hc.2)

/-- A task found where a guard refuses its absence stands at an index of the list. -/
theorem lt_of_found_cond {l : List Task} {id : String} {X : Bool} (hc : ¬(!(taskIndex l id).2 || X) = true) :
    (taskIndex l id).1 < l.length := by
  have h : (taskIndex l id).2 = true := by
    cases h' : (taskIndex l id).2
    · rw [h'] at hc; exact absurd (by simp) hc
    · rfl
  exact (taskIndex_found_proof h).1

set_option maxHeartbeats 4000000 in
theorem jhOut_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent)
    (hN : (s.tasks.map (·.id)).Nodup) (hS : StartsJH { s, effects := [], «at» := t })
    (hI : ∀ u ∈ s.tasks, Progress.ImplementingImplements u) :
    JHOut s (pullRequestEvent s t p) := by
  have hR : KeepsJHR { s, effects := [], «at» := t } (pullRequestEvent s t p) := by
    ok_unfold [Workflow.pullRequestEvent]
    repeat' kj_step
    all_goals first
      | exact hasHead_of_cond hI (by assumption)
      | exact EnterHead.fresh_at (KeepsJH.refl _ hN hS) (lt_of_found_cond (by assumption))
          (hasHead_of_cond hI (by assumption))
  exact jhOut_ofR hR.1 hR.2 (anchor_refl hS)

/-- A valid agent wait's task waits for its agent and has not ended (`invalidAgentWait`). -/
theorem invalidAgentWait_facts {s : State} {w : AgentWaiter} (hv : invalidAgentWait s w = "") :
    (s.tasks.getD (taskIndex s.tasks w.task).1 default).wait = WaitAgent ∧
      (s.tasks.getD (taskIndex s.tasks w.task).1 default).state ≠ TaskDone ∧
      (s.tasks.getD (taskIndex s.tasks w.task).1 default).state ≠ TaskVerifying := by
  unfold invalidAgentWait at hv
  generalize taskIndex s.tasks w.task = p at hv ⊢
  obtain ⟨ti, ok⟩ := p
  dsimp only [Id.run] at hv ⊢
  split at hv
  · exact absurd hv (by decide)
  split at hv
  · exact absurd hv (by decide)
  split at hv
  · exact absurd hv (by decide)
  rename_i hw
  split at hv
  · exact absurd hv (by decide)
  rename_i hst
  simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Classical.not_not] at hw
  refine ⟨hw.1, fun hd => hst ?_, fun hd => hst ?_⟩
  · rw [hd]; decide
  · rw [hd]; decide

/-- The task of a valid agent wait stands out of `Unjoined`, so its index held a joined head in the reference. -/
theorem hasHead_of_avail {a y : Stepping} (hy : KeepsJH a y) {w : AgentWaiter} {A B C D : Bool}
    (hc : ¬(A || B || (invalidAgentWait y.s w != "") || C || D) = true) :
    HasHead a.s (taskIndex y.s.tasks w.task).1 := by
  have hv : invalidAgentWait y.s w = "" := by
    simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Classical.not_not] at hc
    exact hc.1.1.2
  obtain ⟨hw, hd, hv'⟩ := invalidAgentWait_facts hv
  refine (hy.task _).hasHead ?_
  rintro (⟨h, -⟩ | ⟨h, -⟩ | ⟨-, h, -⟩ | h | h)
  · rw [hw] at h; exact absurd h (by decide)
  · rw [hw] at h; exact absurd h (by decide)
  · rw [hw] at h; exact absurd h (by decide)
  · exact hd h
  · exact hv' h

/-- The task the reference entered at a valid agent wait's index. -/
theorem enterHead_of_avail {a y : Stepping} (hy : KeepsJH a y) {w : AgentWaiter} {A B C D : Bool}
    (hc : ¬(A || B || (invalidAgentWait y.s w != "") || C || D) = true) :
    EnterHead a (y.s.tasks.getD (taskIndex y.s.tasks w.task).1 default) :=
  EnterHead.fresh_id hy (by rw [← hy.index]; exact hasHead_of_avail hy hc)

set_option maxHeartbeats 4000000 in
theorem jhOut_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hN : (s.tasks.map (·.id)).Nodup) (hS : StartsJH { s, effects := [], «at» := at_ })
    (hS0 : StartsJH { s, effects := [], «at» := 0 }) : JHOut s (agentAvailable s at_ g point) := by
  unfold agentAvailable
  split
  · exact jhOut_same hS0 rfl
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    repeat' split
    all_goals first
      | exact jhOut_same hS0 rfl
      | (refine jhOut_of (b := { s, effects := [], «at» := at_ }) ?_ (anchor_refl hS) _
         repeat' kj_step
         all_goals first
           | exact hasHead_of_avail (by assumption) (by assumption)
           | exact enterHead_of_avail (by assumption) (by assumption)
           | exact EnterJH.headed (EnterJH.fresh (by assumption) (by assumption) _) rfl rfl
               (enterHead_of_avail (by assumption) (by assumption)))

/-- The task an `AwaitAgent` takes, which waits for nothing or for its agent at a step of its line, keeps the walk with
its wait ended, and has a joined head where the field reads it (it is out of `Unjoined`). -/
theorem awaitTaken {s : State} {E : List Effect} {t : Core.Time} {start : Owe} {ti : Nat} {step : LineStep}
    (hN : (s.tasks.map (·.id)).Nodup) (hS : StartsJH { s, effects := E, «at» := t })
    (hM : Progress.StartMatches s start) (hT : AwaitAgentRepeat.Takes s start ti step) :
    TaskJH s ti { s.tasks.getD ti default with wait := "" } ∧ HasHead s ti := by
  obtain ⟨hti, hst, hat, hrun, -, -, -⟩ := hT
  have hfound := taskIndex_found_proof (show (taskIndex s.tasks start.task).2 = true by rw [hti])
  rw [hti] at hfound
  obtain ⟨hlt, hid⟩ := hfound
  have hmem : s.tasks.getD ti default ∈ s.tasks := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlt, Option.getD_some]
    exact List.getElem_mem hlt
  obtain ⟨-, hw, hok, -⟩ := hM.2 _ hmem hid hat
  have h0 : (s.tasks.getD ti default).«at» ≠ 0 := by
    intro h0
    rw [hat] at h0
    rw [h0] at hst
    have h1 := congrArg Prod.snd hst
    have hz : (stepAt (s.tasks.getD ti default) 0).2 = false := by simp [stepAt]
    rw [hz] at h1
    simp at h1
  have hnu : ¬ Unjoined (s.tasks.getD ti default) := by
    rintro (⟨hj, -⟩ | ⟨hj, -⟩ | ⟨-, -, h0'⟩ | hd | hd)
    · rcases hw with hw | hw <;> rw [hw] at hj <;> exact absurd hj (by decide)
    · rcases hw with hw | hw <;> rw [hw] at hj <;> exact absurd hj (by decide)
    · exact h0 h0'
    · rw [hrun] at hd; exact absurd hd (by decide)
    · rw [hrun] at hd; exact absurd hd (by decide)
  have hH : HasHead s ti := hasHead_of_starts (a := { s, effects := E, «at» := t }) hS hnu
  exact ⟨TaskJH.headed ((KeepsJH.refl { s, effects := E, «at» := t } hN hS).task ti) rfl rfl hH, hH⟩

/-- An `AwaitAgent` changes nothing, ends the task's wait (and owes its start at once, `enterReady`), or holds it in
a wait (`waitAgent`): S2's answers (`AwaitAgentRepeat.awaitAgent_cases`), each of a task out of `Unjoined`. -/
theorem jhOut_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hN : (s.tasks.map (·.id)).Nodup)
    (hS : StartsJH { s, effects := [], «at» := t }) (hS0 : StartsJH { s, effects := [], «at» := 0 })
    (hM : Progress.StartMatches s start) : JHOut s (awaitAgent s t start) := by
  have hE : ∀ ti, taskIndex s.tasks start.task = (ti, true) →
      EnterJH { s, effects := [], «at» := t } (s.tasks.getD ti default) := fun ti hti => by
    have h := EnterJH.fresh_ref (E := []) (t := t) hN hS start.task
    rwa [hti] at h
  have hEH : ∀ ti, (s.tasks.map (·.id)).Nodup → ti < s.tasks.length →
      HasHead s ti → EnterHead { s, effects := [], «at» := t } (s.tasks.getD ti default) := fun ti hN' hlt hH => by
    show HasHead s (taskIndex s.tasks (s.tasks.getD ti default).id).1
    rw [Rows.taskIndex_nodup hN' hlt]
    exact hH
  have hlt : ∀ {ti : Nat} {step : LineStep}, AwaitAgentRepeat.Takes s start ti step → ti < s.tasks.length :=
    fun hT => by
      have h := taskIndex_found_proof (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
      rw [hT.1] at h
      exact h.1
  have hKE : ∀ {ti : Nat} {step : LineStep}, AwaitAgentRepeat.Takes s start ti step → KeepsJH { s, effects := [], «at» := t }
      { s := AwaitAgentRepeat.endWait s ti, effects := [], «at» := t } := fun hT =>
    KeepsJH.put (KeepsJH.refl _ hN hS) rfl rfl (awaitTaken hN hS hM hT).1
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, stp, hT, -, -, h⟩ | ⟨ti, stp, hT, -, -, h⟩ |
      ⟨ti, stp, since, hT, -, h⟩ <;> rw [h]
  · exact jhOut_same hS0 rfl
  · exact jhOut_of (X := { s := AwaitAgentRepeat.endWait s ti, effects := [], «at» := t }) (hKE hT) (anchor_refl hS) []
  · refine jhOut_of (b := { s, effects := [], «at» := t }) ?_ (anchor_refl hS) _
    exact KeepsJH.enterReady (hKE hT)
      (EnterJH.headed (hE ti hT.1) rfl rfl (hEH ti hN (hlt hT) (awaitTaken hN hS hM hT).2))
      (hEH ti hN (hlt hT) (awaitTaken hN hS hM hT).2)
  · refine jhOut_of (b := { s, effects := [], «at» := t }) ?_ (anchor_refl hS) _
    exact KeepsJH.waitAgent (KeepsJH.forgetRunningAgent (KeepsJH.mootOwed (KeepsJH.refl _ hN hS))) (hE ti hT.1)
      (hEH ti hN (hlt hT) (awaitTaken hN hS hM hT).2)

/-- Every step of the copy, from a state with distinct task ids that keeps `JoinedHeadKept` and `RerunSafe`, under the
event's contract (`EventOK`: the start an `AwaitAgent` hands is of a task waiting for nothing or for its agent), a
report's (`ReportOK`) and its read naming its commit (`ReadsCommit`), writes what `JHOut` reads. -/
theorem step_jhOut (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup)
    (hK : Progress.JoinedHead.JoinedHeadKept s) (hRS : RerunSafe s)
    (hM : e.kind = EventAwaitAgent → Progress.StartMatches s e.agentStart)
    (hR : e.kind = EventReport → SelfCovStep.ReportOK s e.report)
    (hC : e.kind = EventReport → e.report.read.head = "" ∨ e.report.read.head = e.report.commit) :
    JHOut s (step s e) := by
  have hS : ∀ t, StartsJH { s, effects := [], «at» := t } := fun t => startsJH_of_kept hK [] t
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte]
    have hk : e.kind = EventReport := by simpa using h1
    exact jhOut_report _ _ _ hN hK hRS (hR hk) (hC hk)
  by_cases h2 : (e.kind == EventDelivered) = true
  · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
    exact jhOut_of (KeepsJH.closeOwed (KeepsJH.refl { s, effects := [], «at» := 0 } hN (hS 0))) (anchor_refl (hS 0)) _
  by_cases h3 : (e.kind == EventPullRequest) = true
  · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
    exact jhOut_pullRequestEvent _ _ _ hN (hS _) hK.2.2.2.2.1
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
    exact jhOut_agentAvailable _ _ _ _ hN (hS _) (hS 0)
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
    exact jhOut_awaitAgent _ _ _ hN (hS _) (hS 0) (hM (by simpa using h7))
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
    unfold settle
    exact jhOut_of (KeepsJH.returnLacking (KeepsJH.joinCarried (KeepsJH.releaseHeldRetro (KeepsJH.endOverRuns
      (KeepsJH.settleAttestations (KeepsJH.refl { s, effects := [], «at» := e.«at» } hN (hS _)) hRS))))) (anchor_refl (hS _)) _
  by_cases h9 : (e.kind == EventSettleStart) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
    unfold settleStart
    exact jhOut_of (KeepsJH.endOverRuns (KeepsJH.refl { s, effects := [], «at» := e.«at» } hN (hS _))) (anchor_refl (hS _)) _
  by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact jhOut_agentAvailable _ _ _ _ hN (hS _) (hS 0)
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact jhOut_same (hS 0) rfl

/-- An output `JHOut` reads keeps the input's shapes. -/
theorem JHOut.shapes {s : State} {out : State × List Effect} (h : JHOut s out) :
    out.1.tasks.map shape = s.tasks.map shape := by
  obtain ⟨hlen, hT, -⟩ := h
  refine List.ext_getElem (by simpa using hlen) fun i h1 h2 => ?_
  have := (hT i).1
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1),
    List.getElem?_eq_getElem (by simpa using h2), Option.getD_some] at this
  simpa using this

/-- A task's shape names whether it was carried unmerged. -/
theorem endedUnmerged_shape {u v : Task} (h : shape u = shape v) : u.endedUnmerged = v.endedUnmerged := by
  have h4 : u.id = v.id ∧ u.needs = v.needs ∧ u.line = v.line ∧ u.endedUnmerged = v.endedUnmerged := by
    simpa [shape] using h
  exact h4.2.2.2

/-- `TaskOut` without its reading of done: what `JoinedHeadKept` reads of a task written at index `i` from `s` (the end
of every task, `EngineWrite.endTasks`, ends a task done that `s` had not, and leaves an ended state). -/
def TaskOutW (s : State) (i : Nat) (T : Task) : Prop :=
  shape T = shape (s.tasks.getD i default) ∧
    (Reads s.attests (s.tasks.getD i default) →
      (¬ Unjoined T → T.joinedHead ≠ "") ∧
        (T.joinedHead = "" → (s.tasks.getD i default).joinedHead = "" ∧
          T.joinedInputs = (s.tasks.getD i default).joinedInputs ∧
          T.passedHead = (s.tasks.getD i default).passedHead ∧
          (∀ r ∈ s.runs, r.task = (s.tasks.getD i default).id → r.place ≤ T.«at» → False)))

theorem TaskOut.w {s : State} {i : Nat} {T : Task} (h : TaskOut s i T) : TaskOutW s i T :=
  ⟨h.1, fun hr => ⟨(h.2 hr).1, fun hj => ⟨((h.2 hr).2 hj).1, ((h.2 hr).2 hj).2.1, ((h.2 hr).2 hj).2.2.1,
    ((h.2 hr).2 hj).2.2.2.1⟩⟩⟩

/-- **A state whose tasks `TaskOutW` reads from `s`'s, on `s`'s plan, keeps `JoinedHeadKept`** where the settle's rerun
stays safe (`RerunSafe`, the event's or write's own): each task keeps its shape, so the plan contract and what the field
reads; a task out of `Unjoined` where the field reads it has a joined head; a run at or before a task's place is a run
of `s` there, which the task with no joined head never had at or before its place, or of a task with a head; and a task
with no joined head has the input's joined inputs and passed head, none (the input's `InputsJ` and `PassedJ`). -/
theorem kept_of_parts {s s' : State} (hK : Progress.JoinedHead.JoinedHeadKept s) (ha : s'.attests = s.attests)
    (hlen : s'.tasks.length = s.tasks.length) (hT : ∀ i, TaskOutW s i (s'.tasks.getD i default))
    (hRn : ∀ r ∈ s'.runs, (∃ r0 ∈ s.runs, r0.task = r.task ∧ r0.place = r.place) ∨
      ∀ u ∈ s'.tasks, u.id = r.task → Reads s.attests u → u.joinedHead ≠ "")
    (hRS : Progress.JoinedHead.RerunSafe s') : Progress.JoinedHead.JoinedHeadKept s' := by
  have hat : ∀ u ∈ s'.tasks, ∃ i, i < s.tasks.length ∧ s'.tasks.getD i default = u := fun u hu => by
    obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hu
    exact ⟨i, lt_of_lt_of_eq hi hlen, by rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi,
      Option.getD_some]⟩
  have hmem : ∀ i, i < s.tasks.length → s.tasks.getD i default ∈ s.tasks := fun i hi => by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
    exact List.getElem_mem hi
  refine ⟨fun u hu hi => ?_, fun r hr u hu hid hp hRd => ?_, fun u hu hRd => ?_, fun u hu hRd hj => ?_, fun u hu => ?_,
    fun u hu => ?_, fun u hu hRd hph hj => ?_, hRS⟩
  · obtain ⟨i, hi', rfl⟩ := hat u hu
    have hsh := (hT i).1
    rw [implements_shape hsh] at hi
    rw [(shape_eq hsh).2.1]
    exact hK.1 _ (hmem i hi') hi
  · rw [ha] at hRd
    rcases hRn r hr with ⟨r0, hr0, he, hpl⟩ | hH
    · obtain ⟨i, hi', rfl⟩ := hat u hu
      have hRs := (reads_shape (hT i).1).1 hRd
      intro hj
      refine (((hT i).2 hRs).2 hj).2.2.2 r0 hr0 ?_ (by rw [hpl]; exact hp)
      rw [he, ← hid, (shape_eq (hT i).1).1]
    · exact hH u hu hid hRd
  · obtain ⟨i, hi', rfl⟩ := hat u hu
    rw [ha] at hRd
    have hRs := (reads_shape (hT i).1).1 hRd
    by_cases hU : Unjoined (s'.tasks.getD i default)
    · exact Or.inr hU
    · exact Or.inl (((hT i).2 hRs).1 hU)
  · obtain ⟨i, hi', rfl⟩ := hat u hu
    rw [ha] at hRd
    have hRs := (reads_shape (hT i).1).1 hRd
    obtain ⟨hs, hji, -⟩ := ((hT i).2 hRs).2 hj
    rw [hji]
    exact hK.2.2.2.1 _ (hmem i hi') hRs hs
  · obtain ⟨i, hi', rfl⟩ := hat u hu
    unfold Progress.ImplementingImplements
    rw [(shape_eq (hT i).1).2.2]
    exact hK.2.2.2.2.1 _ (hmem i hi')
  · obtain ⟨i, hi', rfl⟩ := hat u hu
    unfold Rows.ImplementsAtSteps
    rw [(shape_eq (hT i).1).2.2]
    exact hK.2.2.2.2.2.1 _ (hmem i hi')
  · obtain ⟨i, hi', rfl⟩ := hat u hu
    rw [ha] at hRd
    have hRs := (reads_shape (hT i).1).1 hRd
    obtain ⟨hs, -, hpe, -⟩ := ((hT i).2 hRs).2 hj
    exact hK.2.2.2.2.2.2.1 _ (hmem i hi') hRs (by rw [← hpe]; exact hph) hs

/-- **An output `JHOut` reads, on the input's plan, keeps `JoinedHeadKept`** where the settle's rerun stays safe. -/
theorem JHOut.kept {s : State} {out : State × List Effect} (hO : JHOut s out) (ha : out.1.attests = s.attests)
    (hK : Progress.JoinedHead.JoinedHeadKept s) (hRS : Progress.JoinedHead.RerunSafe out.1) :
    Progress.JoinedHead.JoinedHeadKept out.1 :=
  kept_of_parts hK ha hO.1 (fun i => (hO.2.1 i).w) hO.2.2 hRS

/-- An output `JHOut` reads, on the input's plan, keeps `DoneNoRun`: a done task the field reads with no joined head
had none in the input and was done there, so it had no run there, and the output's runs are the input's in task and
place or of tasks with a joined head. -/
theorem JHOut.doneNoRun {s : State} {out : State × List Effect} (hO : JHOut s out) (ha : out.1.attests = s.attests)
    (hD : Progress.JoinedHead.DoneNoRun s) : Progress.JoinedHead.DoneNoRun out.1 := by
  obtain ⟨hlen, hT, hRn⟩ := hO
  intro u hu hRd hj hd r hr hid
  obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hu
  have hg : out.1.tasks.getD i default = out.1.tasks[i] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
  have hTi := hT i
  rw [hg] at hTi
  rw [ha] at hRd
  have hRs := (reads_shape hTi.1).1 hRd
  obtain ⟨hs, -, -, -, hdn⟩ := (hTi.2 hRs).2 hj
  have hil : i < s.tasks.length := by rw [← hlen]; exact hi
  have hm : s.tasks.getD i default ∈ s.tasks := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hil, Option.getD_some]
    exact List.getElem_mem hil
  rcases hRn r hr with ⟨r0, hr0, he, -⟩ | hH
  · exact hD _ hm hRs hs (hdn hd) r0 hr0 (by rw [he, hid, (shape_eq hTi.1).1])
  · exact hH _ hu hid.symm (by rw [ha]; exact hRd) hj

/-- **Every core event keeps `JoinedHeadKept`** and distinct task ids, under the event's contracts: the step's output
is what `JHOut` reads, no event changes the plan (`DoneOnly.step_doneOut`), and the settle's rerun stays safe (out of
the workflow it stays out, `step_outOfWorkflow`; an ended state stays ended, `Heads.step_ended`; else `DoneNoRun`). -/
theorem step_joinedHeadKept (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup)
    (hK : Progress.JoinedHead.JoinedHeadKept s)
    (hM : e.kind = EventAwaitAgent → Progress.StartMatches s e.agentStart)
    (hR : e.kind = EventReport → SelfCovStep.ReportOK s e.report)
    (hC : e.kind = EventReport → e.report.read.head = "" ∨ e.report.read.head = e.report.commit) :
    Progress.JoinedHead.JoinedHeadKept (step s e).1 ∧ ((step s e).1.tasks.map (·.id)).Nodup := by
  have hO := step_jhOut s e hN hK hM hR hC
  have ha : (step s e).1.attests = s.attests := by
    obtain ⟨x, hx, hD⟩ := step_doneOut s e hN
    rw [hx]
    exact hD.1
  have hRS : Progress.JoinedHead.RerunSafe (step s e).1 := by
    rcases hK.2.2.2.2.2.2.2 with ho | hE | hD
    · exact Or.inl ((step_outOfWorkflow s e).trans ho)
    · obtain ⟨hv, ho⟩ := Progress.Heads.step_ended s e hE hN
      exact Or.inr (Or.inl (Progress.Heads.ended_of_view hE hv ho))
    · exact Or.inr (Or.inr (hO.doneNoRun ha hD))
  exact ⟨hO.kept ha hK hRS, by rw [ids_of_shape hO.shapes]; exact hN⟩

/-- The review handler's gate on the reviewed task of `s`: its joined head held where the field reads it, or it
attests an input and waits (no approval moves it), or it ended (no round). -/
def RevGate (s : State) (task : String) : Prop :=
  HasHead s (taskIndex s.tasks task).1 ∨
    ((s.attests = true ∧ implements (s.tasks.getD (taskIndex s.tasks task).1 default) = false ∧
        attestedInputs s (s.tasks.getD (taskIndex s.tasks task).1 default)
          (s.tasks.getD (taskIndex s.tasks task).1 default).«at» ≠ []) ∧
      (s.tasks.getD (taskIndex s.tasks task).1 default).wait ≠ "") ∨
    (s.tasks.getD (taskIndex s.tasks task).1 default).state = TaskDone ∨
    (s.tasks.getD (taskIndex s.tasks task).1 default).state = TaskVerifying

/-- The gate of a write of the review handler, from a state that keeps `JoinedHeadKept` and the write's contract
`AttestsAnInput`: a task with no joined head that the field reads stands in `Unjoined`; a wait of its, for its join or
its attestation, leaves the gate's second case (it attests an input, by the contract); place 0 attests none; an ended
task is the third. -/
theorem revGate_of_kept {s : State} {task : String} (hK : Progress.JoinedHead.JoinedHeadKept s)
    (hA : Progress.AttestsAnInput s task) : RevGate s task := by
  by_cases hH : HasHead s (taskIndex s.tasks task).1
  · exact Or.inl hH
  · unfold HasHead at hH
    have hr : Reads s.attests (s.tasks.getD (taskIndex s.tasks task).1 default) := Classical.byContradiction fun h =>
      hH fun h' => absurd h' h
    have hj : (s.tasks.getD (taskIndex s.tasks task).1 default).joinedHead = "" :=
      Classical.byContradiction fun h => hH fun _ => h
    have hS := startsJH_of_kept hK [] 0 (taskIndex s.tasks task).1
    have hin : attestedInputs s (s.tasks.getD (taskIndex s.tasks task).1 default)
        (s.tasks.getD (taskIndex s.tasks task).1 default).«at» ≠ [] := hA hr.1 hr.2.1
    rcases hS.1 hr with h | ⟨hw, -⟩ | ⟨hw, -⟩ | hU | hd | hv
    · exact absurd hj h
    · exact Or.inr (Or.inl ⟨⟨hr.1, hr.2.1, hin⟩, by rw [hw]; decide⟩)
    · exact Or.inr (Or.inl ⟨⟨hr.1, hr.2.1, hin⟩, by rw [hw]; decide⟩)
    · exfalso
      apply hin
      have h0 : stepAt (s.tasks.getD (taskIndex s.tasks task).1 default) 0 = (default, false) := by
        unfold stepAt; simp
      unfold attestedInputs
      rw [hU.2.2, h0]
      simp
    · exact Or.inr (Or.inr (Or.inl hd))
    · exact Or.inr (Or.inr (Or.inr hv))

/-- The attested inputs read the plan's attests and the tasks alone. -/
theorem attestedInputs_congr {x s : State} (ht : x.tasks = s.tasks) (ha : x.attests = s.attests) (t : Task)
    (p : Int64) : attestedInputs x t p = attestedInputs s t p := by
  unfold attestedInputs
  rw [ht, ha]

/-- A stepping of `s`'s core: its tasks, plan and runs, and the issue's place in or out of the workflow. -/
def HCoreJ (x : Stepping) (s : State) : Prop :=
  x.s.tasks = s.tasks ∧ x.s.attests = s.attests ∧ x.s.runs = s.runs ∧ x.s.outOfWorkflow = s.outOfWorkflow

theorem HCoreJ.of {x y : Stepping} {s : State} (h : HCoreJ x s) (ht : y.s.tasks = x.s.tasks)
    (ha : y.s.attests = x.s.attests) (hr : y.s.runs = x.s.runs)
    (ho : y.s.outOfWorkflow = x.s.outOfWorkflow := by rfl) : HCoreJ y s :=
  ⟨ht.trans h.1, ha.trans h.2.1, hr.trans h.2.2.1, ho.trans h.2.2.2⟩

/-- A stepping of `s`'s core writes what `JHOut` reads. -/
theorem HCoreJ.out {x : Stepping} {s : State} (hK : Progress.JoinedHead.JoinedHeadKept s) (h : HCoreJ x s) :
    JHOut s (x.s, []) :=
  ⟨by show x.s.tasks.length = _; rw [h.1],
    fun i => by show TaskOut s i (x.s.tasks.getD i default); rw [h.1]; exact (anchor_refl (startsJH_of_kept hK [] 0)).2.2.2 i,
    fun r hr => Or.inl ⟨r, by rw [← h.2.2.1]; exact hr, rfl, rfl⟩⟩

/-- `JoinedHeadKept` on a stepping of `s`'s core. -/
theorem HCoreJ.kept {x : Stepping} {s : State} (hK : Progress.JoinedHead.JoinedHeadKept s) (h : HCoreJ x s) :
    Progress.JoinedHead.JoinedHeadKept x.s := by
  unfold Progress.JoinedHead.JoinedHeadKept Progress.JoinedHead.RunJ Progress.JoinedHead.InputsJ
    Progress.JoinedHead.PassedJ Progress.JoinedHead.RerunSafe Progress.JoinedHead.DoneNoRun Progress.Heads.EndedState
    at hK ⊢
  rw [h.1, h.2.1, h.2.2.1, h.2.2.2]
  exact hK

/-- `JHOut` from a stepping of `s`'s core is `JHOut` from `s`. -/
theorem HCoreJ.out_of {x : Stepping} {s : State} (h : HCoreJ x s) {out : State × List Effect} (hO : JHOut x.s out) :
    JHOut s out := by
  unfold JHOut TaskOut at hO ⊢
  rw [← h.1, ← h.2.1, ← h.2.2.1]
  exact hO

/-- Each index of a list of lines shorter than `2 ^ 62` reads such a line (past the list, the default task's empty one). -/
theorem lineB_getD {l : List Task} (hLn : ∀ u ∈ l, u.line.length < 2 ^ 62) (i : Nat) :
    (l.getD i default).line.length < 2 ^ 62 := by
  by_cases hi : i < l.length
  · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
    exact hLn _ (List.getElem_mem hi)
  · rw [getD_default_of_le (by omega)]
    show ([] : List LineStep).length < 2 ^ 62
    decide

/-- The settle of a round from a stepping of `s`'s core, at the index of a task the write's contract `AttestsAnInput`
reads, writes what `JHOut` reads (`KeepsJH.engineSettleReview`, the gate by `revGate_of_kept`). -/
theorem settleOut {x st : Stepping} {s : State} {task : String} {ti : Nat} {row : Row} {before : Round}
    {said : String} {answered : Bool} (hK : Progress.JoinedHead.JoinedHeadKept s) (hN : (s.tasks.map (·.id)).Nodup)
    (hLn : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (hA : Progress.AttestsAnInput s task) (h : HCoreJ x s) (hti : (taskIndex s.tasks task).1 = ti)
    (hst : engineSettleReview x ti row before said answered = some st) : JHOut s (st.s, []) := by
  have hKx := h.kept hK
  have hAx : Progress.AttestsAnInput x.s task := by
    show x.s.attests = true → implements (x.s.tasks.getD (taskIndex x.s.tasks task).1 default) = false →
      attestedInputs x.s (x.s.tasks.getD (taskIndex x.s.tasks task).1 default)
        (x.s.tasks.getD (taskIndex x.s.tasks task).1 default).«at» ≠ []
    rw [attestedInputs_congr h.1 h.2.1, h.1, h.2.1]
    exact hA
  have hG := revGate_of_kept hKx hAx
  have hti' : (taskIndex x.s.tasks task).1 = ti := by rw [h.1]; exact hti
  unfold RevGate at hG
  rw [hti'] at hG
  have hNx : (x.s.tasks.map (·.id)).Nodup := by rw [h.1]; exact hN
  have hSx : StartsJH x := startsJH_of_kept hKx x.effects x.«at»
  have hk := KeepsJH.engineSettleReview (row := row) (before := before) (said := said) (answered := answered)
    (KeepsJH.refl x hNx hSx) (by rw [h.1]; exact lineB_getD hLn ti) hG st hst
  exact h.out_of (jhOut_of hk (anchor_refl hSx) [])

set_option maxHeartbeats 1000000 in
/-- The engine's review handler, from a state that keeps `JoinedHeadKept`, its write's contract `AttestsAnInput`:
each exit is the state it read, a stepping of its core (its writes of rows, linked pull requests and tells), or the
settle of the round from one (the proof follows `Heads.write_reviewHandler`). -/
theorem jhOut_reviewHandler (s : State) (at_ : Core.Time) (v : ReviewFact) (hN : (s.tasks.map (·.id)).Nodup)
    (hLn : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (hK : Progress.JoinedHead.JoinedHeadKept s) (hA : Progress.AttestsAnInput s v.task) :
    JHOut s (Workflow.reviewHandler s at_ v) := by
  change (fun s' => JHOut s (s', [])) (Workflow.reviewHandler s at_ v).1
  unfold Workflow.reviewHandler
  generalize hx : taskIndex s.tasks v.task = x
  obtain ⟨ti, found⟩ := x
  have hti : (taskIndex s.tasks v.task).1 = ti := by rw [hx]
  generalize hb : ({ s := s, effects := [], «at» := at_ } : Stepping) = b
  have hC : HCoreJ b s := by rw [← hb]; exact ⟨rfl, rfl, rfl, rfl⟩
  dsimp only [Id.run, pure, bind]
  have hC2 : HCoreJ (seeReview b v) s := by
    unfold Workflow.seeReview
    split
    · exact hC.of rfl rfl rfl
    · exact hC
  generalize seeReview b v = b2 at hC2
  generalize s.tasks.getD ti default = t
  generalize rowAt s.rows t.id (rolePlace t Reviewer) Reviewer = row0
  generalize (entryRun s.runs t.id (rolePlace t Reviewer) Reviewer).1 = en
  have hs : (fun s' => JHOut s (s', [])) s := jhOut_same (startsJH_of_kept hK [] 0) rfl
  cases found
  · simp only [Bool.not_false, Bool.true_or, ↓reduceIte]
    exact hs
  · repeat' (first
      | with_reducible refine Progress.Heads.hk_fst_ite (P := fun s' => JHOut s (s', [])) ?_ ?_
      | refine Progress.Heads.hk_settleMatch (P := fun s' => JHOut s (s', [])) hs
          fun st hst => settleOut hK hN hLn hA ?_ hti hst)
    all_goals first
      | with_reducible exact hs
      | with_reducible exact hC.out hK
      | with_reducible exact hC2.out hK
      | with_reducible exact hC
      | with_reducible exact hC2
      | with_reducible exact hC.of rfl rfl rfl
      | with_reducible exact hC2.of rfl rfl rfl
      | with_reducible exact (hC.of rfl rfl rfl).out hK
      | with_reducible exact (hC2.of rfl rfl rfl).out hK

/-- The engine's settle of a task's review round, from a state that keeps `JoinedHeadKept`, its write's contract
`AttestsAnInput`. -/
theorem jhOut_roundSettle (s : State) (at_ : Core.Time) (task : String) (before : Round) (said : String)
    (answered : Bool) (hN : (s.tasks.map (·.id)).Nodup) (hLn : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (hK : Progress.JoinedHead.JoinedHeadKept s) (hA : Progress.AttestsAnInput s task) :
    JHOut s (Progress.roundSettle s at_ task before said answered) := by
  have hs : JHOut s (s, []) := jhOut_same (startsJH_of_kept hK [] 0) rfl
  unfold Progress.roundSettle
  generalize hx : taskIndex s.tasks task = x
  obtain ⟨ti, found⟩ := x
  have hti : (taskIndex s.tasks task).1 = ti := by rw [hx]
  dsimp only
  split
  · exact hs
  · split
    · rename_i st hst
      exact settleOut hK hN hLn hA ⟨rfl, rfl, rfl, rfl⟩ hti hst
    · exact hs

/-- The handoff cleared at a move keeps the tasks (`clearHandoff`). -/
theorem clearHandoff_tasks (s : State) (i : Nat) : (Progress.clearHandoff s i).tasks = s.tasks := by
  unfold Progress.clearHandoff
  dsimp only
  split
  · rfl
  · split <;> rfl

/-- The engine's move writes the task alone (`moveWrite`). -/
theorem moveWrite_tasks (s : State) (i : Nat) (t : Task) (merger : Bool) :
    (Progress.moveWrite s i t merger).tasks = s.tasks.set i t := by
  unfold Progress.moveWrite
  dsimp only
  split
  · rw [clearHandoff_tasks]
    split <;> rfl
  · split <;> rfl

end JHWalk
end Workflow
