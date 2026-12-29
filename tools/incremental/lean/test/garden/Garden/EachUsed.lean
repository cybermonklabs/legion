import Garden.EachBefore

def Garden.harvest (beds : List Nat) : Nat := Garden.sumOf (fun n => 2 * n) beds
