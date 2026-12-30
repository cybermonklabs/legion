package part

// These three are for the changed copies that mutate writes. Here there is no change.
var Mutants [][3]string

func SetMutant(int) {}

func Matters() map[int]bool { return nil }
