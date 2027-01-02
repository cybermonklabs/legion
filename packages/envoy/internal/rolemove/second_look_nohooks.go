//go:build !testhooks

package rolemove

import "time"

func waitForSecondLook() time.Duration { return lookAgain }
