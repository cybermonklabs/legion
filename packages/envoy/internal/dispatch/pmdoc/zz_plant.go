package pmdoc

import "os"

func jobrowsPlant(name string) bool { return os.Getenv("JOBROWS_PLANT") == name }
