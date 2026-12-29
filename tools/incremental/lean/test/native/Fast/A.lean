namespace Fast

/-- A sum that takes long in the interpreter. The code of an importer calls it and does not hold a copy, so a change of it
reaches a compile that runs that code only through the native library. -/
@[noinline] def sumTo (n : Nat) : Nat := Id.run do
  let mut s := 0
  for i in [0:n] do
    s := s + i % 7
  return s

def slowName (n : Nat) : String := s!"n{n}"

/-- Code that the compile of an importer runs in place of the definition. -/
@[implemented_by slowName] opaque fastName (n : Nat) : String

end Fast
