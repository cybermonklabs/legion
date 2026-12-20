package sleeps

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// naps holds a function that sleeps, as a field.
type naps struct {
	Sleep func(time.Duration)
}

// hold calls sleep for d.
func hold(sleep func(time.Duration), d time.Duration) {
	sleep(d) // allowed: a call through a function value is counted where the value was taken
}

func TestEachForm(t *testing.T) {
	d := time.Millisecond
	time.Sleep(d)                  // want `^testsleep: internal/dispatch/sleeps/forms_test\.go sleeps \(time\.Sleep\), and sleeps\.txt does not list the file: wait for the fact the test needs through package testwait \(Until, Receive, Eventually\), or hold an absence with testwait\.Span and its reason$`
	testwait.Pause(d)              // want `^testsleep: internal/dispatch/sleeps/forms_test\.go sleeps \(testwait\.Pause\), and sleeps\.txt does not list the file`
	<-time.After(d)                // want `^testsleep: internal/dispatch/sleeps/forms_test\.go sleeps \(<-time\.After\), and sleeps\.txt does not list the file`
	<-time.Tick(d)                 // want `^testsleep: internal/dispatch/sleeps/forms_test\.go sleeps \(<-time\.Tick\), and sleeps\.txt does not list the file`
	(<-time.After(d))              // want `sleeps \(<-time\.After\)`
	<-(time.After(d))              // want `sleeps \(<-time\.After\)`
	_ = <-time.After(d)            // want `sleeps \(<-time\.After\)`
	_, _ = <-time.Tick(d)          // want `sleeps \(<-time\.Tick\)`
	defer time.Sleep(d)            // want `sleeps \(time\.Sleep\)`
	go time.Sleep(d)               // want `sleeps \(time\.Sleep\)`
	(time.Sleep)(d)                // want `sleeps \(time\.Sleep\)`
	func() { testwait.Pause(d) }() // want `sleeps \(testwait\.Pause\)`
	pause := time.Sleep            // want `^testsleep: internal/dispatch/sleeps/forms_test\.go sleeps \(time\.Sleep taken as a value\), and sleeps\.txt does not list the file`
	pause(d)                       // allowed: a call through a function value is counted where the value was taken
	wait := testwait.Pause         // want `sleeps \(testwait\.Pause taken as a value\)`
	_ = wait
	_ = naps{Sleep: time.Sleep}     // want `sleeps \(time\.Sleep taken as a value\)`
	_ = naps{Sleep: testwait.Pause} // want `sleeps \(testwait\.Pause taken as a value\)`
	hold(time.Sleep, d)             // want `sleeps \(time\.Sleep taken as a value\)`
	hold((testwait.Pause), d)       // want `sleeps \(testwait\.Pause taken as a value\)`

	select {
	case <-time.After(d): // allowed: a select case on time.After waits for the first of its cases
	case _ = <-time.Tick(d): // allowed: a select case on time.Tick, its value dropped, is a case too
	}
	testwait.Span(t, d, "the proof of an absence") // allowed: testwait.Span is the named span, with its reason
	at := <-time.After(d)                          // allowed: a receive whose value is used
	t.Log(at, <-time.Tick(d))                      // allowed: a receive used as a value
	_, ok := <-time.After(d)                       // allowed: a receive whose second value is used
	_ = ok
	time.After(d)                  // allowed: a call of time.After that receives nothing
	Clock{}.Sleep(d)               // allowed: a method named Sleep is no time.Sleep
	hold(Clock{}.Sleep, d)         // allowed: a method value named Sleep is no time.Sleep either
	_ = naps{Sleep: Clock{}.Sleep} // allowed: nor is a field named Sleep
}
