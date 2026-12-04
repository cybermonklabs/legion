//go:build !testhooks

package events

// recordMadeHorizon records nothing: the production build has no test reset hook to read a
// record of the horizons NewHorizon made (MadeHorizons is the testhooks build's alone).
func recordMadeHorizon(*Horizon) {}
