//go:build testhooks

package routes_test

import (
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// callerDeal is a kind of mounts that parts of their own send. The start of a world takes most of a
// part's time: reads that share one fill their parts, and a mount that is alone brings its own.
type callerDeal int

const (
	callerReadsTogether callerDeal = iota
	callerReadsAlone
	callerWritesAlone
)

func callerDealOf(mount callerfixture.CallerMount) callerDeal {
	switch {
	case !mount.Alone():
		return callerReadsTogether
	case mount.Method == http.MethodGet:
		return callerReadsAlone
	}
	return callerWritesAlone
}

type callerPart struct {
	test        func(*testing.T)
	server      callerfixture.CallerServer
	deal        callerDeal
	lane, lanes int
}

func callerParts() []callerPart {
	return []callerPart{
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads1, callerfixture.CallerServer{}, callerReadsTogether, 1, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads2, callerfixture.CallerServer{}, callerReadsTogether, 2, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads3, callerfixture.CallerServer{}, callerReadsTogether, 3, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads4, callerfixture.CallerServer{}, callerReadsTogether, 4, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads5, callerfixture.CallerServer{}, callerReadsTogether, 5, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads6, callerfixture.CallerServer{}, callerReadsTogether, 6, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads7, callerfixture.CallerServer{}, callerReadsTogether, 7, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads8, callerfixture.CallerServer{}, callerReadsTogether, 8, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads9, callerfixture.CallerServer{}, callerReadsTogether, 9, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads10, callerfixture.CallerServer{}, callerReadsTogether, 10, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads11, callerfixture.CallerServer{}, callerReadsTogether, 11, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads12, callerfixture.CallerServer{}, callerReadsTogether, 12, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads13, callerfixture.CallerServer{}, callerReadsTogether, 13, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads14, callerfixture.CallerServer{}, callerReadsTogether, 14, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads15, callerfixture.CallerServer{}, callerReadsTogether, 15, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads16, callerfixture.CallerServer{}, callerReadsTogether, 16, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads17, callerfixture.CallerServer{}, callerReadsTogether, 17, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads18, callerfixture.CallerServer{}, callerReadsTogether, 18, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads19, callerfixture.CallerServer{}, callerReadsTogether, 19, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads20, callerfixture.CallerServer{}, callerReadsTogether, 20, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnSessionReads1, callerfixture.CallerServer{}, callerReadsAlone, 1, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnSessionReads2, callerfixture.CallerServer{}, callerReadsAlone, 2, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnSessionReads3, callerfixture.CallerServer{}, callerReadsAlone, 3, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnSessionReads4, callerfixture.CallerServer{}, callerReadsAlone, 4, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnSessionReads5, callerfixture.CallerServer{}, callerReadsAlone, 5, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnSessionReads6, callerfixture.CallerServer{}, callerReadsAlone, 6, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads1, callerfixture.CallerServer{Public: true}, callerReadsTogether, 1, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads2, callerfixture.CallerServer{Public: true}, callerReadsTogether, 2, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads3, callerfixture.CallerServer{Public: true}, callerReadsTogether, 3, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads4, callerfixture.CallerServer{Public: true}, callerReadsTogether, 4, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads5, callerfixture.CallerServer{Public: true}, callerReadsTogether, 5, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads6, callerfixture.CallerServer{Public: true}, callerReadsTogether, 6, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads7, callerfixture.CallerServer{Public: true}, callerReadsTogether, 7, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads8, callerfixture.CallerServer{Public: true}, callerReadsTogether, 8, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicSessionReads1, callerfixture.CallerServer{Public: true}, callerReadsAlone, 1, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicSessionReads2, callerfixture.CallerServer{Public: true}, callerReadsAlone, 2, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicSessionReads3, callerfixture.CallerServer{Public: true}, callerReadsAlone, 3, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicSessionReads4, callerfixture.CallerServer{Public: true}, callerReadsAlone, 4, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicSessionReads5, callerfixture.CallerServer{Public: true}, callerReadsAlone, 5, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicSessionReads6, callerfixture.CallerServer{Public: true}, callerReadsAlone, 6, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites1, callerfixture.CallerServer{}, callerWritesAlone, 1, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites2, callerfixture.CallerServer{}, callerWritesAlone, 2, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites3, callerfixture.CallerServer{}, callerWritesAlone, 3, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites4, callerfixture.CallerServer{}, callerWritesAlone, 4, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites5, callerfixture.CallerServer{}, callerWritesAlone, 5, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites6, callerfixture.CallerServer{}, callerWritesAlone, 6, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites7, callerfixture.CallerServer{}, callerWritesAlone, 7, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites8, callerfixture.CallerServer{}, callerWritesAlone, 8, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites9, callerfixture.CallerServer{}, callerWritesAlone, 9, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites10, callerfixture.CallerServer{}, callerWritesAlone, 10, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites11, callerfixture.CallerServer{}, callerWritesAlone, 11, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites12, callerfixture.CallerServer{}, callerWritesAlone, 12, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites13, callerfixture.CallerServer{}, callerWritesAlone, 13, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites14, callerfixture.CallerServer{}, callerWritesAlone, 14, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites15, callerfixture.CallerServer{}, callerWritesAlone, 15, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites16, callerfixture.CallerServer{}, callerWritesAlone, 16, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites17, callerfixture.CallerServer{}, callerWritesAlone, 17, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites18, callerfixture.CallerServer{}, callerWritesAlone, 18, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites19, callerfixture.CallerServer{}, callerWritesAlone, 19, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites20, callerfixture.CallerServer{}, callerWritesAlone, 20, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites21, callerfixture.CallerServer{}, callerWritesAlone, 21, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites22, callerfixture.CallerServer{}, callerWritesAlone, 22, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites23, callerfixture.CallerServer{}, callerWritesAlone, 23, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites24, callerfixture.CallerServer{}, callerWritesAlone, 24, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites25, callerfixture.CallerServer{}, callerWritesAlone, 25, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites26, callerfixture.CallerServer{}, callerWritesAlone, 26, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites27, callerfixture.CallerServer{}, callerWritesAlone, 27, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites28, callerfixture.CallerServer{}, callerWritesAlone, 28, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites29, callerfixture.CallerServer{}, callerWritesAlone, 29, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites30, callerfixture.CallerServer{}, callerWritesAlone, 30, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites31, callerfixture.CallerServer{}, callerWritesAlone, 31, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites32, callerfixture.CallerServer{}, callerWritesAlone, 32, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites33, callerfixture.CallerServer{}, callerWritesAlone, 33, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites34, callerfixture.CallerServer{}, callerWritesAlone, 34, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites35, callerfixture.CallerServer{}, callerWritesAlone, 35, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites36, callerfixture.CallerServer{}, callerWritesAlone, 36, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites37, callerfixture.CallerServer{}, callerWritesAlone, 37, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites38, callerfixture.CallerServer{}, callerWritesAlone, 38, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites39, callerfixture.CallerServer{}, callerWritesAlone, 39, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites40, callerfixture.CallerServer{}, callerWritesAlone, 40, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites41, callerfixture.CallerServer{}, callerWritesAlone, 41, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites42, callerfixture.CallerServer{}, callerWritesAlone, 42, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites43, callerfixture.CallerServer{}, callerWritesAlone, 43, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites44, callerfixture.CallerServer{}, callerWritesAlone, 44, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites45, callerfixture.CallerServer{}, callerWritesAlone, 45, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites46, callerfixture.CallerServer{}, callerWritesAlone, 46, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites47, callerfixture.CallerServer{}, callerWritesAlone, 47, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites48, callerfixture.CallerServer{}, callerWritesAlone, 48, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites49, callerfixture.CallerServer{}, callerWritesAlone, 49, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites50, callerfixture.CallerServer{}, callerWritesAlone, 50, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites51, callerfixture.CallerServer{}, callerWritesAlone, 51, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites52, callerfixture.CallerServer{}, callerWritesAlone, 52, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites53, callerfixture.CallerServer{}, callerWritesAlone, 53, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites54, callerfixture.CallerServer{}, callerWritesAlone, 54, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites55, callerfixture.CallerServer{}, callerWritesAlone, 55, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites56, callerfixture.CallerServer{}, callerWritesAlone, 56, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites57, callerfixture.CallerServer{}, callerWritesAlone, 57, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites58, callerfixture.CallerServer{}, callerWritesAlone, 58, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites59, callerfixture.CallerServer{}, callerWritesAlone, 59, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites60, callerfixture.CallerServer{}, callerWritesAlone, 60, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites61, callerfixture.CallerServer{}, callerWritesAlone, 61, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites62, callerfixture.CallerServer{}, callerWritesAlone, 62, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites63, callerfixture.CallerServer{}, callerWritesAlone, 63, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites64, callerfixture.CallerServer{}, callerWritesAlone, 64, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites1, callerfixture.CallerServer{Public: true}, callerWritesAlone, 1, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites2, callerfixture.CallerServer{Public: true}, callerWritesAlone, 2, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites3, callerfixture.CallerServer{Public: true}, callerWritesAlone, 3, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites4, callerfixture.CallerServer{Public: true}, callerWritesAlone, 4, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites5, callerfixture.CallerServer{Public: true}, callerWritesAlone, 5, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites6, callerfixture.CallerServer{Public: true}, callerWritesAlone, 6, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites7, callerfixture.CallerServer{Public: true}, callerWritesAlone, 7, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites8, callerfixture.CallerServer{Public: true}, callerWritesAlone, 8, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites9, callerfixture.CallerServer{Public: true}, callerWritesAlone, 9, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites10, callerfixture.CallerServer{Public: true}, callerWritesAlone, 10, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites11, callerfixture.CallerServer{Public: true}, callerWritesAlone, 11, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites12, callerfixture.CallerServer{Public: true}, callerWritesAlone, 12, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites13, callerfixture.CallerServer{Public: true}, callerWritesAlone, 13, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites14, callerfixture.CallerServer{Public: true}, callerWritesAlone, 14, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites15, callerfixture.CallerServer{Public: true}, callerWritesAlone, 15, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites16, callerfixture.CallerServer{Public: true}, callerWritesAlone, 16, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites17, callerfixture.CallerServer{Public: true}, callerWritesAlone, 17, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites18, callerfixture.CallerServer{Public: true}, callerWritesAlone, 18, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites19, callerfixture.CallerServer{Public: true}, callerWritesAlone, 19, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites20, callerfixture.CallerServer{Public: true}, callerWritesAlone, 20, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites21, callerfixture.CallerServer{Public: true}, callerWritesAlone, 21, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites22, callerfixture.CallerServer{Public: true}, callerWritesAlone, 22, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites23, callerfixture.CallerServer{Public: true}, callerWritesAlone, 23, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites24, callerfixture.CallerServer{Public: true}, callerWritesAlone, 24, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites25, callerfixture.CallerServer{Public: true}, callerWritesAlone, 25, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites26, callerfixture.CallerServer{Public: true}, callerWritesAlone, 26, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites27, callerfixture.CallerServer{Public: true}, callerWritesAlone, 27, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites28, callerfixture.CallerServer{Public: true}, callerWritesAlone, 28, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites29, callerfixture.CallerServer{Public: true}, callerWritesAlone, 29, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites30, callerfixture.CallerServer{Public: true}, callerWritesAlone, 30, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites31, callerfixture.CallerServer{Public: true}, callerWritesAlone, 31, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites32, callerfixture.CallerServer{Public: true}, callerWritesAlone, 32, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites33, callerfixture.CallerServer{Public: true}, callerWritesAlone, 33, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites34, callerfixture.CallerServer{Public: true}, callerWritesAlone, 34, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites35, callerfixture.CallerServer{Public: true}, callerWritesAlone, 35, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites36, callerfixture.CallerServer{Public: true}, callerWritesAlone, 36, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites37, callerfixture.CallerServer{Public: true}, callerWritesAlone, 37, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites38, callerfixture.CallerServer{Public: true}, callerWritesAlone, 38, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites39, callerfixture.CallerServer{Public: true}, callerWritesAlone, 39, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites40, callerfixture.CallerServer{Public: true}, callerWritesAlone, 40, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites41, callerfixture.CallerServer{Public: true}, callerWritesAlone, 41, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites42, callerfixture.CallerServer{Public: true}, callerWritesAlone, 42, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites43, callerfixture.CallerServer{Public: true}, callerWritesAlone, 43, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites44, callerfixture.CallerServer{Public: true}, callerWritesAlone, 44, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites45, callerfixture.CallerServer{Public: true}, callerWritesAlone, 45, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites46, callerfixture.CallerServer{Public: true}, callerWritesAlone, 46, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites47, callerfixture.CallerServer{Public: true}, callerWritesAlone, 47, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites48, callerfixture.CallerServer{Public: true}, callerWritesAlone, 48, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites49, callerfixture.CallerServer{Public: true}, callerWritesAlone, 49, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites50, callerfixture.CallerServer{Public: true}, callerWritesAlone, 50, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites51, callerfixture.CallerServer{Public: true}, callerWritesAlone, 51, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites52, callerfixture.CallerServer{Public: true}, callerWritesAlone, 52, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites53, callerfixture.CallerServer{Public: true}, callerWritesAlone, 53, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites54, callerfixture.CallerServer{Public: true}, callerWritesAlone, 54, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites55, callerfixture.CallerServer{Public: true}, callerWritesAlone, 55, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites56, callerfixture.CallerServer{Public: true}, callerWritesAlone, 56, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites57, callerfixture.CallerServer{Public: true}, callerWritesAlone, 57, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites58, callerfixture.CallerServer{Public: true}, callerWritesAlone, 58, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites59, callerfixture.CallerServer{Public: true}, callerWritesAlone, 59, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites60, callerfixture.CallerServer{Public: true}, callerWritesAlone, 60, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites61, callerfixture.CallerServer{Public: true}, callerWritesAlone, 61, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites62, callerfixture.CallerServer{Public: true}, callerWritesAlone, 62, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites63, callerfixture.CallerServer{Public: true}, callerWritesAlone, 63, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites64, callerfixture.CallerServer{Public: true}, callerWritesAlone, 64, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnIssueCreateScopeWrites, callerfixture.CallerServer{IssueCreateScope: true}, callerWritesAlone, 1, 1},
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

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads20(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnSessionReads1(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnSessionReads2(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnSessionReads3(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnSessionReads4(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnSessionReads5(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnSessionReads6(t *testing.T) {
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

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicSessionReads1(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicSessionReads2(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicSessionReads3(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicSessionReads4(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicSessionReads5(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicSessionReads6(t *testing.T) {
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

func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnIssueCreateScopeWrites(t *testing.T) {
	t.Parallel()
	compareCallerPart(t)
}

func (part callerPart) Name() string { return apitest.TestName(part.test) }

func (part callerPart) sends(mounts []callerfixture.CallerMount) []callerfixture.CallerMount {
	var world, sent []callerfixture.CallerMount
	for _, mount := range mounts {
		if callerServerSends(part.server, mount) && callerDealOf(mount) == part.deal {
			world = append(world, mount)
		}
	}
	// A mount that every caller is sent takes longest: each lane gets its share.
	slices.SortStableFunc(world, func(one, other callerfixture.CallerMount) int {
		switch {
		case one.Whole == other.Whole:
			return 0
		case one.Whole:
			return -1
		default:
			return 1
		}
	})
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
	for _, name := range callerWholeMounts {
		if !slices.ContainsFunc(mounts, func(mount callerfixture.CallerMount) bool { return mount.Name() == name }) {
			t.Errorf("callerWholeMounts names %s, which no route mounts", name)
		}
	}
	for _, problem := range callerKindProblems(callerKindMounts, mounts, listedRoutes(t, v2Going)) {
		t.Error(problem)
	}
	recording := readCallerAnswers(t)
	want := recording.byRow(t)
	var witnesses []callerWitness
	if callerRuleChecks != nil {
		witnesses = callerRuleChecks.witnesses()
	}
	dealt := dealtCallerParts(mounts)
	for _, problem := range callerPartitionProblems(t.Name(), dealt, mounts, want, witnesses) {
		t.Error(problem)
	}
	for _, problem := range recording.misplaced(mounts) {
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
	mounted := map[string]bool{}
	var lacking []string
	for _, server := range callerServers {
		for _, mount := range mounts {
			if !callerServerSends(server, mount) {
				continue
			}
			at := callerMounted{server, mount.Name()}
			served[at] = true
			mounted[mount.Name()] = true
			switch parts := senders[at]; len(parts) {
			case 0:
				add("no part sends %s", at)
			case 1:
			default:
				add("%s is sent by %s, want one part", at, strings.Join(parts, " and "))
			}
			for _, kind := range callerfixture.CapturedCallers() {
				if !callerSentTo(kind, server, mount) {
					continue
				}
				row := callerRow{mount.Pattern, mount.Method, callerfixture.CallerSetting(server.Hooks), callerServerIssueCreateScopeSetting(server), callerServerProjectsSetting(server), kind.Id}
				owed[row] = true
				if _, ok := want[row]; !ok {
					add("%s holds no row for %s as %s: a mount or a caller the table was not captured with", callerAnswersPath, at, kind.Id)
					if !slices.Contains(lacking, mount.Name()) {
						lacking = append(lacking, mount.Name())
					}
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
		if !owed[row] && mounted[answer.mounted().mount] {
			add("%s holds a row that no part sends, %s", callerAnswersPath, answer.where())
		}
	}
	for _, witness := range witnesses {
		if !served[witness.at] {
			add("the witness of %s (%s) is %s, which no part sends", witness.entry, witness.lists, witness.at)
		}
	}
	slices.Sort(problems)
	if len(lacking) > 0 {
		add("%d mounts lack rows%s", len(lacking), callerRowsCommand(lacking))
	}
	return problems
}

// TestEveryPartOfTheWriteWalkIsInAGroup holds the tests that walk the writes of callerParts to the
// groups caller_writes_1, caller_writes_2 and so on, each test in one of them. A part whose test no
// group holds would run in the package's own shards, among its other tests and under the race detector.
func TestEveryPartOfTheWriteWalkIsInAGroup(t *testing.T) {
	t.Parallel()
	var want, held []string
	for _, part := range callerParts() {
		if part.deal == callerWritesAlone {
			want = append(want, part.Name())
		}
	}
	markers, err := filepath.Glob("test_membership/caller_writes_*/*")
	if err != nil {
		t.Fatalf("list the walk's groups: %v", err)
	}
	for _, marker := range markers {
		held = append(held, filepath.Base(marker))
	}
	slices.Sort(want)
	slices.Sort(held)
	if !slices.Equal(held, want) {
		t.Errorf("the groups caller_writes_* hold the tests\n%s\nwant each test that walks writes, once:\n%s", strings.Join(held, "\n"), strings.Join(want, "\n"))
	}
}

func TestCallerPartitionNamesWhatItsPartsMissOrRepeat(t *testing.T) {
	t.Parallel()
	mounts := deployedCallerMounts(callerfixture.CallerMounts(t))
	want := readCallerAnswers(t).byRow(t)
	dealt := dealtCallerParts(mounts)
	first, second := dealt[0], dealt[1]
	missed := "no part sends " + callerMounted{first.part.server, first.mounts[0].Name()}.String()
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
		expect(t, dealt, held, nil, callerAnswersPath+" holds no row for "+answer.mounted().String()+" as daemon",
			"1 mounts lack rows"+callerRowsCommand([]string{answer.mounted().mount}))
	})
	t.Run("a table row no part sends", func(t *testing.T) {
		unsent := callerAnswer{Method: first.mounts[0].Method, Pattern: first.mounts[0].Pattern, Hooks: callerfixture.CallerSetting(false), Caller: "nobody"}
		held := maps.Clone(want)
		held[unsent.row()] = unsent
		expect(t, dealt, held, nil, callerAnswersPath+" holds a row that no part sends, "+unsent.mounted().mount)
	})
	stray := callerAnswer{Method: http.MethodGet, Pattern: "/api/v1/nowhere", Hooks: callerfixture.CallerSetting(false), Caller: callerfixture.CapturedCallers()[0].Id}
	t.Run("a table row of a route that is gone", func(t *testing.T) {
		held := maps.Clone(want)
		held[stray.row()] = stray
		if problems := callerPartitionProblems("TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit", dealt, mounts, held, nil); len(problems) > 0 {
			t.Errorf("the check of the partition says %q of it, want nothing", problems)
		}
	})
	t.Run("a witness no part sends", func(t *testing.T) {
		witness := callerWitness{callerReach: callerReach{"a listed check", stray.mounted()}}
		expect(t, dealt, want, []callerWitness{witness}, "the witness of "+witness.entry)
	})
}

func TestAKindOfRuleKeepsItsChosenMount(t *testing.T) {
	t.Parallel()
	mount := func(name string, kind routing.CallerKind) callerfixture.CallerMount {
		method, pattern, _ := strings.Cut(name, " ")
		made := callerfixture.CallerMount{Method: method, Pattern: pattern}
		made.Route.Caller = routing.Caller{Kind: kind}
		return made
	}
	const (
		older, old, later, stays = "GET /api/v1/things", "GET /api/v2/things", "GET /api/v2/zebras", "GET /api/v2/yaks"
		person, browser          = routing.CallerPerson, routing.CallerBrowser
	)
	kind := callerMountKind(mount(old, person))
	other := mount("GET /api/v2/me", browser)
	rows := func(name string) string { return callerRowsCommand([]string{name}) }
	gone := "callerKindMounts names " + old + " for the kind " + kind + ", and no deployed route has that name and that kind: name "
	held := mount(later, person)
	held.Whole = true
	for _, row := range []struct {
		name   string
		mounts []callerfixture.CallerMount
		chosen string
		want   string
	}{
		{"every route stands", []callerfixture.CallerMount{mount(older, person), mount(old, person), other}, old, ""},
		{"another route of the kind goes", []callerfixture.CallerMount{mount(old, person), other}, old, ""},
		{"a route of the kind comes that stays", []callerfixture.CallerMount{mount(older, person), mount(old, person), mount(stays, person), other}, old, ""},
		{"the chosen route goes", []callerfixture.CallerMount{mount(older, person), mount(later, person), other}, old, gone + later + " in its place" + rows(later)},
		{"the chosen route goes, and another stays", []callerfixture.CallerMount{mount(later, person), mount(stays, person), other}, old, gone + stays + " in its place" + rows(stays)},
		{"the chosen route goes, and another has every row", []callerfixture.CallerMount{mount(older, person), held, other}, old, gone + later + " in its place"},
		{"the chosen route gets another kind", []callerfixture.CallerMount{mount(older, person), mount(old, browser), other}, old, gone + older + " in its place" + rows(older)},
		{"a kind has its first route", []callerfixture.CallerMount{mount(old, person), other}, "", "callerKindMounts names no mount for the kind " + kind + ": name " + old + rows(old)},
		{"a kind has its last route gone", []callerfixture.CallerMount{other}, old, "callerKindMounts names " + old + " for the kind " + kind + ", which no deployed route has: take its line out"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			chosen := map[string]string{callerMountKind(other): other.Name()}
			if row.chosen != "" {
				chosen[kind] = row.chosen
			}
			var want []string
			if row.want != "" {
				want = []string{row.want}
			}
			if problems := callerKindProblems(chosen, row.mounts, []string{old, later}); !slices.Equal(problems, want) {
				t.Errorf("the choice's problems are %q, want %q", problems, want)
			}
		})
	}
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
		callerShared.mounts, callerShared.requests, callerShared.want = deployedCallerMounts(mounts), requests, want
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
	run := &callerRun{rules: callerRulesOf(mounts), want: want, held: map[callerRow]bool{},
		failures: map[string][]string{}, counts: map[string]map[string]int{}, reached: map[callerReach]bool{}, told: map[callerKinds]string{}}
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	var reads *callerfixture.CallerWorld
	if part.deal == callerReadsTogether {
		reads = callerfixture.NewCallerReads(t, part.server, service, iap, callerfixture.CallerQuiet)
	}
	sent := map[callerMounted]bool{}
	whole, chosen := false, false
	for _, mount := range part.sends(mounts) {
		whole, chosen = whole || mount.Whole, chosen || !mount.Whole
		sent[callerMounted{part.server, mount.Name()}] = true
		t.Run(mount.Name(), func(t *testing.T) {
			world := reads
			if mount.Alone() {
				world = callerfixture.NewCallerWorld(t, part.server, mount, service, iap)
			}
			run.Answers(t, world, mount, requests[mount.Name()](t, world, mount))
		})
	}
	passes := []string{passBase}
	if callerRuleChecks != nil {
		passes = append(passes, callerRuleChecks.passes...)
	}
	// A mount that every caller is sent is sent malformed requests too, and any other is asked whether its
	// callers tell its rule.
	if !whole {
		passes = slices.DeleteFunc(passes, func(pass string) bool { return pass == passMalformed })
	}
	if chosen && part.server == (callerfixture.CallerServer{}) {
		passes = append(passes, passTold)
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
