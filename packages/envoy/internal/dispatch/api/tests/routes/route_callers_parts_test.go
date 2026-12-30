//go:build testhooks

package routes_test

import (
	"fmt"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type callerPart struct {
	test        func(*testing.T)
	server      callerfixture.CallerServer
	reads       bool
	lane, lanes int
}

func callerParts() []callerPart {
	return []callerPart{
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads1, callerfixture.CallerServer{}, true, 1, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads2, callerfixture.CallerServer{}, true, 2, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads3, callerfixture.CallerServer{}, true, 3, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads4, callerfixture.CallerServer{}, true, 4, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads5, callerfixture.CallerServer{}, true, 5, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads6, callerfixture.CallerServer{}, true, 6, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads7, callerfixture.CallerServer{}, true, 7, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads8, callerfixture.CallerServer{}, true, 8, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads9, callerfixture.CallerServer{}, true, 9, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads10, callerfixture.CallerServer{}, true, 10, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads11, callerfixture.CallerServer{}, true, 11, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads12, callerfixture.CallerServer{}, true, 12, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads13, callerfixture.CallerServer{}, true, 13, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads14, callerfixture.CallerServer{}, true, 14, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads15, callerfixture.CallerServer{}, true, 15, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads16, callerfixture.CallerServer{}, true, 16, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads17, callerfixture.CallerServer{}, true, 17, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads18, callerfixture.CallerServer{}, true, 18, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads19, callerfixture.CallerServer{}, true, 19, 19},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads1, callerfixture.CallerServer{Public: true}, true, 1, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads2, callerfixture.CallerServer{Public: true}, true, 2, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads3, callerfixture.CallerServer{Public: true}, true, 3, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads4, callerfixture.CallerServer{Public: true}, true, 4, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads5, callerfixture.CallerServer{Public: true}, true, 5, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads6, callerfixture.CallerServer{Public: true}, true, 6, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads7, callerfixture.CallerServer{Public: true}, true, 7, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads8, callerfixture.CallerServer{Public: true}, true, 8, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads9, callerfixture.CallerServer{Public: true}, true, 9, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads10, callerfixture.CallerServer{Public: true}, true, 10, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads11, callerfixture.CallerServer{Public: true}, true, 11, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads12, callerfixture.CallerServer{Public: true}, true, 12, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads13, callerfixture.CallerServer{Public: true}, true, 13, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads14, callerfixture.CallerServer{Public: true}, true, 14, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads15, callerfixture.CallerServer{Public: true}, true, 15, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads16, callerfixture.CallerServer{Public: true}, true, 16, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads17, callerfixture.CallerServer{Public: true}, true, 17, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads18, callerfixture.CallerServer{Public: true}, true, 18, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads19, callerfixture.CallerServer{Public: true}, true, 19, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads20, callerfixture.CallerServer{Public: true}, true, 20, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads21, callerfixture.CallerServer{Public: true}, true, 21, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads22, callerfixture.CallerServer{Public: true}, true, 22, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads23, callerfixture.CallerServer{Public: true}, true, 23, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads24, callerfixture.CallerServer{Public: true}, true, 24, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads25, callerfixture.CallerServer{Public: true}, true, 25, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads26, callerfixture.CallerServer{Public: true}, true, 26, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads27, callerfixture.CallerServer{Public: true}, true, 27, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads28, callerfixture.CallerServer{Public: true}, true, 28, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads29, callerfixture.CallerServer{Public: true}, true, 29, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads30, callerfixture.CallerServer{Public: true}, true, 30, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads31, callerfixture.CallerServer{Public: true}, true, 31, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads32, callerfixture.CallerServer{Public: true}, true, 32, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads33, callerfixture.CallerServer{Public: true}, true, 33, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads34, callerfixture.CallerServer{Public: true}, true, 34, 34},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites1, callerfixture.CallerServer{}, false, 1, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites2, callerfixture.CallerServer{}, false, 2, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites3, callerfixture.CallerServer{}, false, 3, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites4, callerfixture.CallerServer{}, false, 4, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites5, callerfixture.CallerServer{}, false, 5, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites6, callerfixture.CallerServer{}, false, 6, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites7, callerfixture.CallerServer{}, false, 7, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites8, callerfixture.CallerServer{}, false, 8, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites9, callerfixture.CallerServer{}, false, 9, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites10, callerfixture.CallerServer{}, false, 10, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites11, callerfixture.CallerServer{}, false, 11, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites12, callerfixture.CallerServer{}, false, 12, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites13, callerfixture.CallerServer{}, false, 13, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites14, callerfixture.CallerServer{}, false, 14, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites15, callerfixture.CallerServer{}, false, 15, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites16, callerfixture.CallerServer{}, false, 16, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites17, callerfixture.CallerServer{}, false, 17, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites18, callerfixture.CallerServer{}, false, 18, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites19, callerfixture.CallerServer{}, false, 19, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites20, callerfixture.CallerServer{}, false, 20, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites21, callerfixture.CallerServer{}, false, 21, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites22, callerfixture.CallerServer{}, false, 22, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites23, callerfixture.CallerServer{}, false, 23, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites24, callerfixture.CallerServer{}, false, 24, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites25, callerfixture.CallerServer{}, false, 25, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites26, callerfixture.CallerServer{}, false, 26, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites27, callerfixture.CallerServer{}, false, 27, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites28, callerfixture.CallerServer{}, false, 28, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites29, callerfixture.CallerServer{}, false, 29, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites30, callerfixture.CallerServer{}, false, 30, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites31, callerfixture.CallerServer{}, false, 31, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites32, callerfixture.CallerServer{}, false, 32, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites33, callerfixture.CallerServer{}, false, 33, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites34, callerfixture.CallerServer{}, false, 34, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites35, callerfixture.CallerServer{}, false, 35, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites36, callerfixture.CallerServer{}, false, 36, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites37, callerfixture.CallerServer{}, false, 37, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites38, callerfixture.CallerServer{}, false, 38, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites39, callerfixture.CallerServer{}, false, 39, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites40, callerfixture.CallerServer{}, false, 40, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites41, callerfixture.CallerServer{}, false, 41, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites42, callerfixture.CallerServer{}, false, 42, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites43, callerfixture.CallerServer{}, false, 43, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites44, callerfixture.CallerServer{}, false, 44, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites45, callerfixture.CallerServer{}, false, 45, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites46, callerfixture.CallerServer{}, false, 46, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites47, callerfixture.CallerServer{}, false, 47, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites48, callerfixture.CallerServer{}, false, 48, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites49, callerfixture.CallerServer{}, false, 49, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites50, callerfixture.CallerServer{}, false, 50, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites51, callerfixture.CallerServer{}, false, 51, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites52, callerfixture.CallerServer{}, false, 52, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites53, callerfixture.CallerServer{}, false, 53, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites54, callerfixture.CallerServer{}, false, 54, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites55, callerfixture.CallerServer{}, false, 55, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites56, callerfixture.CallerServer{}, false, 56, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites57, callerfixture.CallerServer{}, false, 57, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites58, callerfixture.CallerServer{}, false, 58, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites59, callerfixture.CallerServer{}, false, 59, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites60, callerfixture.CallerServer{}, false, 60, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites61, callerfixture.CallerServer{}, false, 61, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites62, callerfixture.CallerServer{}, false, 62, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites63, callerfixture.CallerServer{}, false, 63, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites64, callerfixture.CallerServer{}, false, 64, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites65, callerfixture.CallerServer{}, false, 65, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites66, callerfixture.CallerServer{}, false, 66, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites67, callerfixture.CallerServer{}, false, 67, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites68, callerfixture.CallerServer{}, false, 68, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites69, callerfixture.CallerServer{}, false, 69, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites70, callerfixture.CallerServer{}, false, 70, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites71, callerfixture.CallerServer{}, false, 71, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites72, callerfixture.CallerServer{}, false, 72, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites73, callerfixture.CallerServer{}, false, 73, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites74, callerfixture.CallerServer{}, false, 74, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites75, callerfixture.CallerServer{}, false, 75, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites76, callerfixture.CallerServer{}, false, 76, 76},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites1, callerfixture.CallerServer{Public: true}, false, 1, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites2, callerfixture.CallerServer{Public: true}, false, 2, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites3, callerfixture.CallerServer{Public: true}, false, 3, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites4, callerfixture.CallerServer{Public: true}, false, 4, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites5, callerfixture.CallerServer{Public: true}, false, 5, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites6, callerfixture.CallerServer{Public: true}, false, 6, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites7, callerfixture.CallerServer{Public: true}, false, 7, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites8, callerfixture.CallerServer{Public: true}, false, 8, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites9, callerfixture.CallerServer{Public: true}, false, 9, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites10, callerfixture.CallerServer{Public: true}, false, 10, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites11, callerfixture.CallerServer{Public: true}, false, 11, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites12, callerfixture.CallerServer{Public: true}, false, 12, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites13, callerfixture.CallerServer{Public: true}, false, 13, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites14, callerfixture.CallerServer{Public: true}, false, 14, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites15, callerfixture.CallerServer{Public: true}, false, 15, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites16, callerfixture.CallerServer{Public: true}, false, 16, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites17, callerfixture.CallerServer{Public: true}, false, 17, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites18, callerfixture.CallerServer{Public: true}, false, 18, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites19, callerfixture.CallerServer{Public: true}, false, 19, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites20, callerfixture.CallerServer{Public: true}, false, 20, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites21, callerfixture.CallerServer{Public: true}, false, 21, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites22, callerfixture.CallerServer{Public: true}, false, 22, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites23, callerfixture.CallerServer{Public: true}, false, 23, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites24, callerfixture.CallerServer{Public: true}, false, 24, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites25, callerfixture.CallerServer{Public: true}, false, 25, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites26, callerfixture.CallerServer{Public: true}, false, 26, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites27, callerfixture.CallerServer{Public: true}, false, 27, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites28, callerfixture.CallerServer{Public: true}, false, 28, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites29, callerfixture.CallerServer{Public: true}, false, 29, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites30, callerfixture.CallerServer{Public: true}, false, 30, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites31, callerfixture.CallerServer{Public: true}, false, 31, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites32, callerfixture.CallerServer{Public: true}, false, 32, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites33, callerfixture.CallerServer{Public: true}, false, 33, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites34, callerfixture.CallerServer{Public: true}, false, 34, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites35, callerfixture.CallerServer{Public: true}, false, 35, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites36, callerfixture.CallerServer{Public: true}, false, 36, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites37, callerfixture.CallerServer{Public: true}, false, 37, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites38, callerfixture.CallerServer{Public: true}, false, 38, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites39, callerfixture.CallerServer{Public: true}, false, 39, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites40, callerfixture.CallerServer{Public: true}, false, 40, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites41, callerfixture.CallerServer{Public: true}, false, 41, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites42, callerfixture.CallerServer{Public: true}, false, 42, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites43, callerfixture.CallerServer{Public: true}, false, 43, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites44, callerfixture.CallerServer{Public: true}, false, 44, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites45, callerfixture.CallerServer{Public: true}, false, 45, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites46, callerfixture.CallerServer{Public: true}, false, 46, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites47, callerfixture.CallerServer{Public: true}, false, 47, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites48, callerfixture.CallerServer{Public: true}, false, 48, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites49, callerfixture.CallerServer{Public: true}, false, 49, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites50, callerfixture.CallerServer{Public: true}, false, 50, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites51, callerfixture.CallerServer{Public: true}, false, 51, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites52, callerfixture.CallerServer{Public: true}, false, 52, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites53, callerfixture.CallerServer{Public: true}, false, 53, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites54, callerfixture.CallerServer{Public: true}, false, 54, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites55, callerfixture.CallerServer{Public: true}, false, 55, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites56, callerfixture.CallerServer{Public: true}, false, 56, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites57, callerfixture.CallerServer{Public: true}, false, 57, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites58, callerfixture.CallerServer{Public: true}, false, 58, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites59, callerfixture.CallerServer{Public: true}, false, 59, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites60, callerfixture.CallerServer{Public: true}, false, 60, 60},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookReads, callerfixture.CallerServer{Hooks: true}, true, 1, 1},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites1, callerfixture.CallerServer{Hooks: true}, false, 1, 7},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites2, callerfixture.CallerServer{Hooks: true}, false, 2, 7},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites3, callerfixture.CallerServer{Hooks: true}, false, 3, 7},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites4, callerfixture.CallerServer{Hooks: true}, false, 4, 7},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites5, callerfixture.CallerServer{Hooks: true}, false, 5, 7},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites6, callerfixture.CallerServer{Hooks: true}, false, 6, 7},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnHookWrites7, callerfixture.CallerServer{Hooks: true}, false, 7, 7},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnIssueCreateScopeWrites, callerfixture.CallerServer{IssueCreateScope: true}, false, 1, 1},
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

func (part callerPart) Name() string { return apitest.TestName(part.test) }

func (part callerPart) sends(mounts []callerfixture.CallerMount) []callerfixture.CallerMount {
	var world, sent []callerfixture.CallerMount
	for _, mount := range mounts {
		if callerServerSends(part.server, mount) && (mount.Method == http.MethodGet) == part.reads {
			world = append(world, mount)
		}
	}
	for at := part.lane - 1; at < len(world); at += part.lanes {
		sent = append(sent, world[at])
	}
	return sent
}

type callerMounted struct {
	server callerfixture.CallerServer
	mount  string
}

func (at callerMounted) String() string { return at.mount + " on a server with " + at.server.String() }

func (answer callerAnswer) mounted() callerMounted {
	return callerMounted{
		server: callerfixture.CallerServer{
			Hooks:            answer.Hooks == callerfixture.CallerSetting(true),
			IssueCreateScope: answer.IssueCreateScope == callerServerIssueCreateScopeSetting(callerfixture.CallerServer{IssueCreateScope: true}),
			Public:           answer.Projects == callerServerProjectsSetting(callerfixture.CallerServer{Public: true}),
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

func (run *callerRun) reach(entry string, w *callerfixture.CallerWorld, mount callerfixture.CallerMount) {
	run.mu.Lock()
	defer run.mu.Unlock()
	run.reached[callerReach{entry, callerMounted{w.Server, mount.Name()}}] = true
}

type callerDealt struct {
	part   callerPart
	mounts []callerfixture.CallerMount
}

func dealtCallerParts(mounts []callerfixture.CallerMount) []callerDealt {
	var dealt []callerDealt
	for _, part := range callerParts() {
		dealt = append(dealt, callerDealt{part, part.sends(mounts)})
	}
	return dealt
}

func holdCallerPartition(t *testing.T, mounts []callerfixture.CallerMount) {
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

func callerPartitionProblems(root string, dealt []callerDealt, mounts []callerfixture.CallerMount, want map[callerRow]callerAnswer, witnesses []callerWitness) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	listed := map[string]bool{}
	senders := map[callerMounted][]string{}
	for _, held := range dealt {
		name := held.part.Name()
		if suffix, ok := strings.CutPrefix(name, root); !ok || suffix == "" {
			add("callerParts lists %s, and a part is a test whose name goes on from %s, which the check of the router selects by", name, root)
		}
		if listed[name] {
			add("callerParts lists %s twice, and it runs the first alone", name)
		}
		listed[name] = true
		if server := held.part.server; !held.part.reads && !server.Hooks && !server.IssueCreateScope && held.part.lanes%callerWriteLanes != 0 {
			add("%s is one of %d lanes of writes, want a multiple of the capture's %d: two mounts would share a world that shared none when the table was captured",
				name, held.part.lanes, callerWriteLanes)
		}
		if len(held.mounts) == 0 {
			add("%s, lane %d of %d, sends no mount", name, held.part.lane, held.part.lanes)
		}
		for _, mount := range held.mounts {
			at := callerMounted{held.part.server, mount.Name()}
			senders[at] = append(senders[at], name)
		}
	}
	owed := map[callerRow]bool{}
	served := map[callerMounted]bool{}
	for _, server := range callerServers {
		for _, mount := range mounts {
			if !callerServerSends(server, mount) {
				continue
			}
			at := callerMounted{server, mount.Name()}
			served[at] = true
			switch parts := senders[at]; len(parts) {
			case 0:
				add("no part sends %s", at)
			case 1:
			default:
				add("%s is sent by %s, want one part", at, strings.Join(parts, " and "))
			}
			for _, kind := range callerfixture.CapturedCallers {
				if kind.Only != nil && !slices.Contains(kind.Only, mount.Name()) {
					continue
				}
				row := callerRow{mount.Pattern, mount.Method, callerfixture.CallerSetting(server.Hooks), callerServerIssueCreateScopeSetting(server), callerServerProjectsSetting(server), kind.Id}
				owed[row] = true
				if _, ok := want[row]; !ok {
					add("%s holds no row for %s as %s: a mount or a caller the table was not captured with", callerAnswersPath, at, kind.Id)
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
	mounts := callerfixture.CallerMounts(t)
	want := readCallerAnswers(t).byRow(t)
	dealt := dealtCallerParts(mounts)
	first, second := dealt[0], dealt[1]
	missed := "no part sends " + callerMounted{first.part.server, first.mounts[0].Name()}.String()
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
			fmt.Sprintf("%s is sent by %s and %s, want one part", callerMounted{first.part.server, first.mounts[0].Name()}, first.part.Name(), second.part.Name()),
			"no part sends " + callerMounted{second.part.server, second.mounts[0].Name()}.String(),
		}},
		{"one test listed for two lanes", func(dealt []callerDealt) { dealt[1].part.test = first.part.test },
			[]string{"callerParts lists " + first.part.Name() + " twice"}},
		{"writes in lanes that are no multiple of the capture's", func(dealt []callerDealt) { dealt[writes].part.lanes = callerWriteLanes + 1 },
			[]string{fmt.Sprintf("%s is one of %d lanes of writes", dealt[writes].part.Name(), callerWriteLanes+1)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			spoiled := slices.Clone(dealt)
			row.spoil(spoiled)
			expect(t, spoiled, want, nil, row.says...)
		})
	}
	t.Run("a new mount's daemon answer is missing", func(t *testing.T) {
		row := callerRow{pattern: "/api/v2/projects/{key}/outside-task-grants", method: http.MethodGet, hooks: callerfixture.CallerSetting(false), caller: "daemon"}
		answer, ok := want[row]
		if !ok {
			t.Fatal("the private outside-task grant read has no daemon answer to remove")
		}
		held := maps.Clone(want)
		delete(held, row)
		expect(t, dealt, held, nil, callerAnswersPath+" holds no row for "+answer.mounted().String()+" as daemon")
	})
	stray := callerAnswer{Method: http.MethodGet, Pattern: "/api/v1/nowhere", Hooks: callerfixture.CallerSetting(false), Caller: callerfixture.CapturedCallers[0].Id}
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

var callerShared struct {
	once     sync.Once
	builder  string
	mounts   []callerfixture.CallerMount
	requests map[string]callerfixture.CallerRequest
	want     map[callerRow]callerAnswer
}

func sharedCallerParts(t *testing.T) ([]callerfixture.CallerMount, map[string]callerfixture.CallerRequest, map[callerRow]callerAnswer) {
	t.Helper()
	callerShared.once.Do(func() {
		callerShared.builder = t.Name()
		mounts := callerfixture.CallerMounts(t)
		requests := callerfixture.CallerRequests(t, mounts)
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
	at := slices.IndexFunc(parts, func(part callerPart) bool { return part.Name() == t.Name() })
	if at < 0 {
		t.Fatalf("callerParts does not list %s, so nothing says which mounts it sends", t.Name())
	}
	part := parts[at]
	began := time.Now()
	mounts, requests, want := sharedCallerParts(t)
	run := &callerRun{want: want, held: map[callerRow]bool{},
		failures: map[string][]string{}, counts: map[string]map[string]int{}, reached: map[callerReach]bool{}}
	open := callerfixture.NewCallerWrites
	if part.reads {
		open = callerfixture.NewCallerReads
	}
	world := open(t, part.server, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	sent := map[callerMounted]bool{}
	for _, mount := range part.sends(mounts) {
		sent[callerMounted{part.server, mount.Name()}] = true
		t.Run(mount.Name(), func(t *testing.T) {
			run.Answers(t, world, mount, requests[mount.Name()](t, world, mount))
		})
	}
	passes := []string{passBase}
	if callerRuleChecks != nil {
		passes = append(passes, callerRuleChecks.passes...)
	}
	if !t.Failed() {
		for row, answer := range run.want {
			if sent[answer.mounted()] && !run.held[row] {
				run.Fail(passBase, "%s holds a row that no answer was held to, %s: no caller is of the kind", callerAnswersPath, answer.where())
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
