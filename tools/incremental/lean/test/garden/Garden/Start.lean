import Garden.Tools

namespace Garden

/-- Runs when a module that imports this one is compiled. -/
initialize gate : IO.Ref Nat ← IO.mkRef 7

end Garden
