import Std.Tactic.BVDecide

/-! A proof by a program of the toolchain, which reads its task from a file that the compile makes. -/

namespace Garden

theorem and_comm_byte (x y : BitVec 8) : x &&& y = y &&& x := by bv_decide

end Garden
