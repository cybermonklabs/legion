package main

import (
	"fmt"

	model "thirdcomparison/compare/model"
)

// beside says what the others make of the one answer about the holder that the sequences do not have: another process of
// this session has handed its lease back. The list does not say who holds the role then, so nothing is counted.
func beside() string {
	sys := newSystem()
	sys.take(model.Event{Kind: model.CallOut, ID: 1, Op: model.Read, Time: 6000})
	key := answerKey{op: model.Read}
	raws[key] = []byte(`{"result":"lease","holder_epoch":1,"holder":{"session":"self","client_instance_id":"old-process","handed_back":true}}`)
	sys.answered(model.Event{Kind: model.Answer, ID: 1, Op: model.Read, Time: 12000}, model.Read, &sys.libraryCalls[1], &sys.leavingCalls[1], &sys.testerCalls[1])
	delete(raws, key)
	return fmt.Sprintf("read #1: lease 1, another process of the session, handed back\n    library's judge: %v\n    tester's judge:  %v\n    lease part:      %v\n",
		sys.ofLibrary(&sys.library), sys.ofTester(), sys.ofPart())
}
