import Garden.Basic

namespace Garden

def double (n : Nat) : Nat := n + n

def triple (n : Nat) : Nat := n + double n

theorem double_eq (n : Nat) : double n = 2 * n := by
  unfold double; omega

theorem triple_eq (n : Nat) : triple n = 3 * n := by
  unfold triple double; omega

end Garden
