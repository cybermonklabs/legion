//go:build !testhooks

package cievents

import "time"

type repairHooks struct{}

func (*repairHooks) aroundNow(now time.Time) time.Time { return now }

func (*repairHooks) aroundStored(answers []storedAnswer) []storedAnswer { return answers }

func (*repairHooks) aroundPublish(publish publishAnswers) publishAnswers { return publish }

func (*repairHooks) runBeforeAnswer() {}

type turnHooks struct{}

func (*turnHooks) runAfterTurn() {}
