package api

import (
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type callerPart struct {
	test        func(*testing.T)
	server      callerServer
	reads       bool
	lane, lanes int
}

func callerParts() []callerPart {
	return []callerPart{
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads1, callerServer{}, true, 1, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads2, callerServer{}, true, 2, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads3, callerServer{}, true, 3, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads4, callerServer{}, true, 4, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads5, callerServer{}, true, 5, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads6, callerServer{}, true, 6, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads7, callerServer{}, true, 7, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads8, callerServer{}, true, 8, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads9, callerServer{}, true, 9, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads10, callerServer{}, true, 10, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads11, callerServer{}, true, 11, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads12, callerServer{}, true, 12, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads13, callerServer{}, true, 13, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads14, callerServer{}, true, 14, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads15, callerServer{}, true, 15, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads16, callerServer{}, true, 16, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads17, callerServer{}, true, 17, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads18, callerServer{}, true, 18, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads19, callerServer{}, true, 19, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads1, callerServer{public: true}, true, 1, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads2, callerServer{public: true}, true, 2, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads3, callerServer{public: true}, true, 3, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads4, callerServer{public: true}, true, 4, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads5, callerServer{public: true}, true, 5, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads6, callerServer{public: true}, true, 6, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads7, callerServer{public: true}, true, 7, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads8, callerServer{public: true}, true, 8, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads9, callerServer{public: true}, true, 9, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads10, callerServer{public: true}, true, 10, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads11, callerServer{public: true}, true, 11, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads12, callerServer{public: true}, true, 12, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads13, callerServer{public: true}, true, 13, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads14, callerServer{public: true}, true, 14, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads15, callerServer{public: true}, true, 15, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads16, callerServer{public: true}, true, 16, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads17, callerServer{public: true}, true, 17, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads18, callerServer{public: true}, true, 18, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads19, callerServer{public: true}, true, 19, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads20, callerServer{public: true}, true, 20, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads21, callerServer{public: true}, true, 21, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads22, callerServer{public: true}, true, 22, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads23, callerServer{public: true}, true, 23, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads24, callerServer{public: true}, true, 24, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads25, callerServer{public: true}, true, 25, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads26, callerServer{public: true}, true, 26, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads27, callerServer{public: true}, true, 27, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads28, callerServer{public: true}, true, 28, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads29, callerServer{public: true}, true, 29, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads30, callerServer{public: true}, true, 30, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads31, callerServer{public: true}, true, 31, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads32, callerServer{public: true}, true, 32, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads33, callerServer{public: true}, true, 33, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads34, callerServer{public: true}, true, 34, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites1, callerServer{}, false, 1, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites2, callerServer{}, false, 2, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites3, callerServer{}, false, 3, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites4, callerServer{}, false, 4, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites5, callerServer{}, false, 5, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites6, callerServer{}, false, 6, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites7, callerServer{}, false, 7, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites8, callerServer{}, false, 8, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites9, callerServer{}, false, 9, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites10, callerServer{}, false, 10, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites11, callerServer{}, false, 11, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites12, callerServer{}, false, 12, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites13, callerServer{}, false, 13, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites14, callerServer{}, false, 14, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites15, callerServer{}, false, 15, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites16, callerServer{}, false, 16, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites17, callerServer{}, false, 17, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites18, callerServer{}, false, 18, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites19, callerServer{}, false, 19, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites20, callerServer{}, false, 20, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites21, callerServer{}, false, 21, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites22, callerServer{}, false, 22, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites23, callerServer{}, false, 23, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites24, callerServer{}, false, 24, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites25, callerServer{}, false, 25, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites26, callerServer{}, false, 26, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites27, callerServer{}, false, 27, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites28, callerServer{}, false, 28, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites29, callerServer{}, false, 29, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites30, callerServer{}, false, 30, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites31, callerServer{}, false, 31, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites32, callerServer{}, false, 32, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites33, callerServer{}, false, 33, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites34, callerServer{}, false, 34, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites35, callerServer{}, false, 35, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites36, callerServer{}, false, 36, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites37, callerServer{}, false, 37, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites38, callerServer{}, false, 38, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites39, callerServer{}, false, 39, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites40, callerServer{}, false, 40, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites41, callerServer{}, false, 41, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites42, callerServer{}, false, 42, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites43, callerServer{}, false, 43, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites44, callerServer{}, false, 44, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites45, callerServer{}, false, 45, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites46, callerServer{}, false, 46, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites47, callerServer{}, false, 47, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites48, callerServer{}, false, 48, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites49, callerServer{}, false, 49, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites50, callerServer{}, false, 50, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites51, callerServer{}, false, 51, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites52, callerServer{}, false, 52, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites53, callerServer{}, false, 53, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites54, callerServer{}, false, 54, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites55, callerServer{}, false, 55, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites56, callerServer{}, false, 56, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites57, callerServer{}, false, 57, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites58, callerServer{}, false, 58, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites59, callerServer{}, false, 59, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites60, callerServer{}, false, 60, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites61, callerServer{}, false, 61, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites62, callerServer{}, false, 62, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites63, callerServer{}, false, 63, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites64, callerServer{}, false, 64, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites65, callerServer{}, false, 65, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites66, callerServer{}, false, 66, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites67, callerServer{}, false, 67, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites68, callerServer{}, false, 68, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites69, callerServer{}, false, 69, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites70, callerServer{}, false, 70, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites71, callerServer{}, false, 71, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites72, callerServer{}, false, 72, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites73, callerServer{}, false, 73, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites74, callerServer{}, false, 74, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites75, callerServer{}, false, 75, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites76, callerServer{}, false, 76, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites1, callerServer{public: true}, false, 1, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites2, callerServer{public: true}, false, 2, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites3, callerServer{public: true}, false, 3, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites4, callerServer{public: true}, false, 4, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites5, callerServer{public: true}, false, 5, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites6, callerServer{public: true}, false, 6, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites7, callerServer{public: true}, false, 7, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites8, callerServer{public: true}, false, 8, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites9, callerServer{public: true}, false, 9, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites10, callerServer{public: true}, false, 10, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites11, callerServer{public: true}, false, 11, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites12, callerServer{public: true}, false, 12, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites13, callerServer{public: true}, false, 13, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites14, callerServer{public: true}, false, 14, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites15, callerServer{public: true}, false, 15, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites16, callerServer{public: true}, false, 16, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites17, callerServer{public: true}, false, 17, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites18, callerServer{public: true}, false, 18, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites19, callerServer{public: true}, false, 19, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites20, callerServer{public: true}, false, 20, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites21, callerServer{public: true}, false, 21, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites22, callerServer{public: true}, false, 22, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites23, callerServer{public: true}, false, 23, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites24, callerServer{public: true}, false, 24, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites25, callerServer{public: true}, false, 25, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites26, callerServer{public: true}, false, 26, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites27, callerServer{public: true}, false, 27, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites28, callerServer{public: true}, false, 28, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites29, callerServer{public: true}, false, 29, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites30, callerServer{public: true}, false, 30, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites31, callerServer{public: true}, false, 31, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites32, callerServer{public: true}, false, 32, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites33, callerServer{public: true}, false, 33, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites34, callerServer{public: true}, false, 34, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites35, callerServer{public: true}, false, 35, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites36, callerServer{public: true}, false, 36, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites37, callerServer{public: true}, false, 37, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites38, callerServer{public: true}, false, 38, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites39, callerServer{public: true}, false, 39, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites40, callerServer{public: true}, false, 40, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites41, callerServer{public: true}, false, 41, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites42, callerServer{public: true}, false, 42, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites43, callerServer{public: true}, false, 43, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites44, callerServer{public: true}, false, 44, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites45, callerServer{public: true}, false, 45, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites46, callerServer{public: true}, false, 46, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites47, callerServer{public: true}, false, 47, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites48, callerServer{public: true}, false, 48, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites49, callerServer{public: true}, false, 49, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites50, callerServer{public: true}, false, 50, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites51, callerServer{public: true}, false, 51, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites52, callerServer{public: true}, false, 52, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites53, callerServer{public: true}, false, 53, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites54, callerServer{public: true}, false, 54, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites55, callerServer{public: true}, false, 55, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites56, callerServer{public: true}, false, 56, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites57, callerServer{public: true}, false, 57, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites58, callerServer{public: true}, false, 58, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites59, callerServer{public: true}, false, 59, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites60, callerServer{public: true}, false, 60, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites61, callerServer{public: true}, false, 61, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites62, callerServer{public: true}, false, 62, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites63, callerServer{public: true}, false, 63, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites64, callerServer{public: true}, false, 64, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites65, callerServer{public: true}, false, 65, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites66, callerServer{public: true}, false, 66, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites67, callerServer{public: true}, false, 67, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites68, callerServer{public: true}, false, 68, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites69, callerServer{public: true}, false, 69, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites70, callerServer{public: true}, false, 70, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites71, callerServer{public: true}, false, 71, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites72, callerServer{public: true}, false, 72, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites73, callerServer{public: true}, false, 73, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites74, callerServer{public: true}, false, 74, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites75, callerServer{public: true}, false, 75, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites76, callerServer{public: true}, false, 76, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites77, callerServer{public: true}, false, 77, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites78, callerServer{public: true}, false, 78, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites79, callerServer{public: true}, false, 79, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites80, callerServer{public: true}, false, 80, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites81, callerServer{public: true}, false, 81, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites82, callerServer{public: true}, false, 82, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites83, callerServer{public: true}, false, 83, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites84, callerServer{public: true}, false, 84, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites85, callerServer{public: true}, false, 85, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites86, callerServer{public: true}, false, 86, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites87, callerServer{public: true}, false, 87, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites88, callerServer{public: true}, false, 88, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites89, callerServer{public: true}, false, 89, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites90, callerServer{public: true}, false, 90, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites91, callerServer{public: true}, false, 91, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites92, callerServer{public: true}, false, 92, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites93, callerServer{public: true}, false, 93, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites94, callerServer{public: true}, false, 94, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites95, callerServer{public: true}, false, 95, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites96, callerServer{public: true}, false, 96, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites97, callerServer{public: true}, false, 97, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites98, callerServer{public: true}, false, 98, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites99, callerServer{public: true}, false, 99, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites100, callerServer{public: true}, false, 100, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites101, callerServer{public: true}, false, 101, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites102, callerServer{public: true}, false, 102, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites103, callerServer{public: true}, false, 103, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites104, callerServer{public: true}, false, 104, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites105, callerServer{public: true}, false, 105, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites106, callerServer{public: true}, false, 106, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites107, callerServer{public: true}, false, 107, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites108, callerServer{public: true}, false, 108, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites109, callerServer{public: true}, false, 109, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites110, callerServer{public: true}, false, 110, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites111, callerServer{public: true}, false, 111, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites112, callerServer{public: true}, false, 112, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites113, callerServer{public: true}, false, 113, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites114, callerServer{public: true}, false, 114, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites115, callerServer{public: true}, false, 115, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites116, callerServer{public: true}, false, 116, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites117, callerServer{public: true}, false, 117, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites118, callerServer{public: true}, false, 118, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites119, callerServer{public: true}, false, 119, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites120, callerServer{public: true}, false, 120, 120},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookReads, callerServer{hooks: true}, true, 1, 1},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites1, callerServer{hooks: true}, false, 1, 7},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites2, callerServer{hooks: true}, false, 2, 7},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites3, callerServer{hooks: true}, false, 3, 7},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites4, callerServer{hooks: true}, false, 4, 7},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites5, callerServer{hooks: true}, false, 5, 7},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites6, callerServer{hooks: true}, false, 6, 7},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites7, callerServer{hooks: true}, false, 7, 7},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnIssueCreateScopeWrites, callerServer{issueCreateScope: true}, false, 1, 1},
	}
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads1(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads2(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads3(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads4(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads5(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads6(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads7(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads8(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads9(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads10(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads11(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads12(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads13(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads14(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads15(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads16(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads17(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads18(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads19(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads1(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads2(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads3(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads4(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads5(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads6(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads7(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads8(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads9(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads10(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads11(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads12(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads13(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads14(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads15(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads16(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads17(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads18(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads19(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads20(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads21(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads22(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads23(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads24(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads25(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads26(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads27(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads28(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads29(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads30(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads31(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads32(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads33(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads34(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites1(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites2(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites3(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites4(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites5(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites6(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites7(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites8(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites9(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites10(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites11(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites12(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites13(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites14(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites15(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites16(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites17(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites18(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites19(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites20(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites21(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites22(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites23(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites24(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites25(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites26(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites27(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites28(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites29(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites30(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites31(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites32(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites33(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites34(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites35(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites36(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites37(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites38(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites39(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites40(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites41(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites42(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites43(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites44(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites45(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites46(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites47(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites48(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites49(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites50(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites51(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites52(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites53(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites54(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites55(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites56(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites57(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites58(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites59(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites60(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites61(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites62(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites63(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites64(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites65(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites66(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites67(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites68(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites69(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites70(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites71(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites72(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites73(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites74(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites75(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites76(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites1(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites2(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites3(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites4(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites5(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites6(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites7(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites8(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites9(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites10(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites11(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites12(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites13(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites14(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites15(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites16(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites17(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites18(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites19(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites20(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites21(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites22(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites23(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites24(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites25(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites26(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites27(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites28(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites29(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites30(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites31(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites32(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites33(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites34(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites35(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites36(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites37(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites38(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites39(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites40(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites41(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites42(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites43(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites44(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites45(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites46(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites47(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites48(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites49(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites50(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites51(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites52(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites53(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites54(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites55(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites56(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites57(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites58(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites59(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites60(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites61(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites62(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites63(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites64(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites65(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites66(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites67(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites68(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites69(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites70(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites71(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites72(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites73(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites74(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites75(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites76(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites77(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites78(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites79(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites80(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites81(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites82(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites83(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites84(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites85(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites86(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites87(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites88(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites89(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites90(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites91(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites92(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites93(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites94(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites95(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites96(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites97(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites98(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites99(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites100(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites101(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites102(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites103(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites104(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites105(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites106(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites107(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites108(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites109(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites110(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites111(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites112(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites113(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites114(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites115(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites116(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites117(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites118(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites119(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites120(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookReads(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites1(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites2(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites3(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites4(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites5(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites6(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites7(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnIssueCreateScopeWrites(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func (part callerPart) name() string {
	name := runtime.FuncForPC(reflect.ValueOf(part.test).Pointer()).Name()
	return name[strings.LastIndex(name, ".")+1:]
}

func (part callerPart) sends(mounts []callerMount) []callerMount {
	var world, sent []callerMount
	for _, mount := range mounts {
		if part.server.sends(mount) && (mount.method == http.MethodGet) == part.reads {
			world = append(world, mount)
		}
	}
	for at := part.lane - 1; at < len(world); at += part.lanes {
		sent = append(sent, world[at])
	}
	return sent
}

type callerMounted struct {
	server callerServer
	mount  string
}

func (at callerMounted) String() string { return at.mount + " on a server with " + at.server.String() }

func (answer callerAnswer) mounted() callerMounted {
	return callerMounted{
		server: callerServer{
			hooks:            answer.Hooks == callerSetting(true),
			issueCreateScope: answer.IssueCreateScope == callerServer{issueCreateScope: true}.issueCreateScopeSetting(),
			public:           answer.Projects == callerServer{public: true}.projectsSetting(),
		},
		mount: answer.Method + " " + answer.Pattern,
	}
}

type callerReach struct {
	entry string
	at    callerMounted
}

type callerWitness struct {
	callerReach
	lists string
}

func (run *callerRun) reach(entry string, w *callerWorld, mount callerMount) {
	run.mu.Lock()
	defer run.mu.Unlock()
	run.reached[callerReach{entry, callerMounted{w.server, mount.name()}}] = true
}

type callerDealt struct {
	part   callerPart
	mounts []callerMount
}

func dealtCallerParts(mounts []callerMount) []callerDealt {
	var dealt []callerDealt
	for _, part := range callerParts() {
		dealt = append(dealt, callerDealt{part, part.sends(mounts)})
	}
	return dealt
}

func holdCallerPartition(t *testing.T, mounts []callerMount) {
	t.Helper()
	began := time.Now()
	table := readCallerAnswers(t)
	if table.BaseCommit != callerAnswersBaseCommit || table.Command != callerAnswersCommand {
		t.Errorf("%s names base %s and the command %q, and the table is captured at %s with %q", callerAnswersPath,
			table.BaseCommit, table.Command, callerAnswersBaseCommit, callerAnswersCommand)
	}
	if !slices.Equal(table.Callers, callerEntries()) {
		t.Errorf("%s names the callers %v, and the test sends %v", callerAnswersPath, table.Callers, callerEntries())
	}
	want := table.byRow(t)
	var witnesses []callerWitness
	if callerRuleChecks != nil {
		witnesses = callerRuleChecks.witnesses()
	}
	dealt := dealtCallerParts(mounts)
	for _, problem := range callerPartitionProblems(t.Name(), dealt, mounts, want, witnesses) {
		t.Error(problem)
	}
	rows := slices.Collect(maps.Values(want))
	for _, problem := range callerUnadmittedProblems(rows, mounts) {
		t.Error(problem)
	}
	t.Logf("%d parts and %d witnesses; %s", len(dealt), len(witnesses), callerTally(rows, mounts, time.Since(began)))
}

func callerPartitionProblems(root string, dealt []callerDealt, mounts []callerMount, want map[callerRow]callerAnswer, witnesses []callerWitness) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	listed := map[string]bool{}
	senders := map[callerMounted][]string{}
	for _, held := range dealt {
		name := held.part.name()
		if suffix, ok := strings.CutPrefix(name, root); !ok || suffix == "" {
			add("callerParts lists %s, and a part is a test whose name goes on from %s, which the check of the router selects by", name, root)
		}
		if listed[name] {
			add("callerParts lists %s twice, and it runs the first alone", name)
		}
		listed[name] = true
		if server := held.part.server; !held.part.reads && !server.hooks && !server.issueCreateScope && held.part.lanes%callerWriteLanes != 0 {
			add("%s is one of %d lanes of writes, want a multiple of the capture's %d: two mounts would share a world that shared none when the table was captured",
				name, held.part.lanes, callerWriteLanes)
		}
		if len(held.mounts) == 0 {
			add("%s, lane %d of %d, sends no mount", name, held.part.lane, held.part.lanes)
		}
		for _, mount := range held.mounts {
			at := callerMounted{held.part.server, mount.name()}
			senders[at] = append(senders[at], name)
		}
	}
	owed := map[callerRow]bool{}
	served := map[callerMounted]bool{}
	for _, server := range callerServers {
		for _, mount := range mounts {
			if !server.sends(mount) {
				continue
			}
			at := callerMounted{server, mount.name()}
			served[at] = true
			switch parts := senders[at]; len(parts) {
			case 0:
				add("no part sends %s", at)
			case 1:
			default:
				add("%s is sent by %s, want one part", at, strings.Join(parts, " and "))
			}
			for _, kind := range capturedCallers {
				if kind.only != nil && !slices.Contains(kind.only, mount.name()) {
					continue
				}
				row := callerRow{mount.pattern, mount.method, callerSetting(server.hooks), server.issueCreateScopeSetting(), server.projectsSetting(), kind.id}
				owed[row] = true
				if _, ok := want[row]; !ok {
					add("%s holds no row for %s as %s: a mount or a caller the table was not captured with", callerAnswersPath, at, kind.id)
				}
			}
		}
	}
	for at, parts := range senders {
		if !served[at] {
			add("%s sends %s, which mounts none", strings.Join(parts, " and "), at)
		}
	}
	for row, answer := range want {
		if !owed[row] {
			add("%s holds a row that no part sends, %s", callerAnswersPath, answer.where())
		}
	}
	for _, witness := range witnesses {
		if !served[witness.at] {
			add("the witness of %s (%s) is %s, which no part sends", witness.entry, witness.lists, witness.at)
		}
	}
	slices.Sort(problems)
	return problems
}

func TestCallerPartitionNamesWhatItsPartsMissOrRepeat(t *testing.T) {
	t.Parallel()
	mounts := callerMounts(t)
	want := readCallerAnswers(t).byRow(t)
	dealt := dealtCallerParts(mounts)
	first, second := dealt[0], dealt[1]
	missed := "no part sends " + callerMounted{first.part.server, first.mounts[0].name()}.String()
	writes := slices.IndexFunc(dealt, func(held callerDealt) bool { return !held.part.reads })
	expect := func(t *testing.T, dealt []callerDealt, want map[callerRow]callerAnswer, witnesses []callerWitness, says ...string) {
		t.Helper()
		problems := callerPartitionProblems("TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit", dealt, mounts, want, witnesses)
		for _, opens := range says {
			if !slices.ContainsFunc(problems, func(problem string) bool { return strings.HasPrefix(problem, opens) }) {
				t.Errorf("the check of the partition says %q, want a problem that opens %q", problems, opens)
			}
		}
	}
	for _, row := range []struct {
		name  string
		spoil func(dealt []callerDealt)
		says  []string
	}{
		{"one mount left out of a part", func(dealt []callerDealt) { dealt[0].mounts = first.mounts[1:] }, []string{missed}},
		{"two parts of one lane", func(dealt []callerDealt) { dealt[1].part.lane, dealt[1].mounts = first.part.lane, first.mounts }, []string{
			fmt.Sprintf("%s is sent by %s and %s, want one part", callerMounted{first.part.server, first.mounts[0].name()}, first.part.name(), second.part.name()),
			"no part sends " + callerMounted{second.part.server, second.mounts[0].name()}.String(),
		}},
		{"one test listed for two lanes", func(dealt []callerDealt) { dealt[1].part.test = first.part.test },
			[]string{"callerParts lists " + first.part.name() + " twice"}},
		{"writes in lanes that are no multiple of the capture's", func(dealt []callerDealt) { dealt[writes].part.lanes = callerWriteLanes + 1 },
			[]string{fmt.Sprintf("%s is one of %d lanes of writes", dealt[writes].part.name(), callerWriteLanes+1)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			spoiled := slices.Clone(dealt)
			row.spoil(spoiled)
			expect(t, spoiled, want, nil, row.says...)
		})
	}
	stray := callerAnswer{Method: http.MethodGet, Pattern: "/api/v1/nowhere", Hooks: callerSetting(false), Caller: capturedCallers[0].id}
	t.Run("a table row no part sends", func(t *testing.T) {
		held := maps.Clone(want)
		held[stray.row()] = stray
		expect(t, dealt, held, nil, callerAnswersPath+" holds a row that no part sends, "+stray.mounted().mount)
	})
	t.Run("a witness no part sends", func(t *testing.T) {
		witness := callerWitness{callerReach: callerReach{"a listed check", stray.mounted()}}
		expect(t, dealt, want, []callerWitness{witness}, "the witness of "+witness.entry)
	})
}

// callerShared holds what every part reads and no part changes: the mounts, the builder of each
// mount's request, and the rows of testdata/caller_answers_base.json. The first part of a process
// to ask builds them once, and a part that asks while they are built waits for them.
// callerVary.fresh builds its requests with the same builders. Each part still builds its requests
// in, and sends its mounts to, a world of its own.
var callerShared struct {
	once     sync.Once
	builder  string
	mounts   []callerMount
	requests map[string]callerRequest
	want     map[callerRow]callerAnswer
}

func sharedCallerParts(t *testing.T) ([]callerMount, map[string]callerRequest, map[callerRow]callerAnswer) {
	t.Helper()
	callerShared.once.Do(func() {
		callerShared.builder = t.Name()
		mounts := callerMounts(t)
		requests := callerRequests(t, mounts)
		want := readCallerAnswers(t).byRow(t)
		if t.Failed() {
			return
		}
		callerShared.mounts, callerShared.requests, callerShared.want = mounts, requests, want
	})
	if callerShared.want == nil {
		t.Fatalf("the mounts, request builders and table rows the parts share were not built: %s built them first and failed, and its failure says why", callerShared.builder)
	}
	return callerShared.mounts, callerShared.requests, callerShared.want
}

func compareCallerPart(t *testing.T) {
	t.Helper()
	if *captureCallerAnswers {
		t.Skip("a capture is the walk of the test this one is a part of")
	}
	parts := callerParts()
	at := slices.IndexFunc(parts, func(part callerPart) bool { return part.name() == t.Name() })
	if at < 0 {
		t.Fatalf("callerParts does not list %s, so nothing says which mounts it sends", t.Name())
	}
	part := parts[at]
	began := time.Now()
	mounts, requests, want := sharedCallerParts(t)
	run := &callerRun{want: want, held: map[callerRow]bool{},
		failures: map[string][]string{}, counts: map[string]map[string]int{}, reached: map[callerReach]bool{}}
	open := newCallerWrites
	if part.reads {
		open = newCallerReads
	}
	world := open(t, part.server, newServiceTokenIssuer(t), newCallerIAP(t))
	sent := map[callerMounted]bool{}
	for _, mount := range part.sends(mounts) {
		sent[callerMounted{part.server, mount.name()}] = true
		t.Run(mount.name(), func(t *testing.T) {
			run.answers(t, world, mount, requests[mount.name()](t, world, mount))
		})
	}
	passes := []string{passBase}
	if callerRuleChecks != nil {
		passes = append(passes, callerRuleChecks.passes...)
	}
	if !t.Failed() {
		for row, answer := range run.want {
			if sent[answer.mounted()] && !run.held[row] {
				run.fail(passBase, "%s holds a row that no answer was held to, %s: no caller is of the kind", callerAnswersPath, answer.where())
			}
		}
		if callerRuleChecks != nil {
			for _, witness := range callerRuleChecks.witnesses() {
				if sent[witness.at] && !run.reached[witness.callerReach] {
					callerRuleChecks.unreached(run, witness)
				}
			}
		}
	}
	t.Logf("%d rows of %d mounts held in %s", len(run.held), len(sent), time.Since(began).Round(time.Millisecond))
	for _, pass := range passes {
		t.Run(pass, func(t *testing.T) {
			failures := slices.Sorted(slices.Values(run.failures[pass]))
			for _, failure := range failures {
				t.Error(failure)
			}
			counts := run.counts[pass]
			judged := 0
			var lines []string
			for _, label := range slices.Sorted(maps.Keys(counts)) {
				judged += counts[label]
				lines = append(lines, fmt.Sprintf("%s: %d", label, counts[label]))
			}
			t.Logf("%d sends judged, %d failures; by kind:\n\t%s", judged, len(failures), strings.Join(lines, "\n\t"))
			if judged == 0 {
				t.Error("the pass judged no send")
			}
		})
	}
}
