/-- `NUMBER` is what the C compiler is told. -/
@[extern c inline "lean_box(NUMBER)"] opaque D.width : Unit → Nat

def D.give (_ : Unit) : Nat := D.width ()
