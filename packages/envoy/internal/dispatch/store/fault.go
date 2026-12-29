package store

import "os"

var faultNamed = os.Getenv("PART7_FAULT")

func Fault(name string) bool { return faultNamed == name }
