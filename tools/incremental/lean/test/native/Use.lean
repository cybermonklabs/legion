import Fast.C

namespace Use

example : True := by sum_to 1000

def big : Nat := sum_lit% 100000

def name : String := Fast.fastName 3

def start : Nat := counter%

def nanSeen : Nat := nan_seen% 0

#eval Fast.fastName 4

end Use
