//go:build !testhooks

package rolemove

import "time"

func waitOf(whole time.Duration) time.Duration { return whole }
