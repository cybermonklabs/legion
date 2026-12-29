package store

import "os"

var faultNamed = os.Getenv("PART7_FAULT")

func Fault(name string) bool { return faultNamed == name }

func FaultNever(done <-chan struct{}, name string) <-chan struct{} {
	if Fault(name) {
		return nil
	}
	return done
}
