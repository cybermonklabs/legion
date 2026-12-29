/-! Lean takes two axioms of one name together only if it sees at a glance that they state a proposition.
Behind `Garden.Rule` it does not. -/

def Garden.Rule : Type := Nat → Prop

def Garden.fair : Garden.Rule := fun n => n = n
