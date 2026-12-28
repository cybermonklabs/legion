import Lean
import Garden.Raw.Plot

/-! Plain code. Compiled, it calls copies of `toString` that the Lean library made for itself, where it reads all imports. -/

def Garden.Raw.strings (xs : List String) : String := toString xs

#guard Garden.Raw.strings ["a", "b"] == "[a, b]"
