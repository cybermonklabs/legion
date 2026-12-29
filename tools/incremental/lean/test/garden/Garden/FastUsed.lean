import Garden.Fast

/-- Compiled code calls what a rule in `Garden.Fast` says, if there is one. -/
def Garden.fence (n : Nat) : Nat := Garden.double n + 1
