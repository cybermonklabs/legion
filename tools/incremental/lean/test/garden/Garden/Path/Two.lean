import Garden.Path.One

namespace Garden

theorem two (n : Nat) : triple n = double n + n := (one n).symm

end Garden
