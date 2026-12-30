namespace Garden

/-- The compiler makes a copy of this for each function that is passed to it. -/
@[specialize] def sumOf (f : Nat → Nat) : List Nat → Nat
  | [] => 0
  | x :: xs => f x + sumOf f xs

end Garden
