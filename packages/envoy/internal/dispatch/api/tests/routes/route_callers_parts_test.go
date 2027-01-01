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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// callerDeal is a kind of mounts that parts of their own send. The start of a world takes most of a
// part's time: reads that share one fill their parts, and a mount that is alone brings its own.
type callerDeal int

const (
	callerReadsTogether callerDeal = iota
	callerReadsAlone
	callerWritesAlone
)

func (mount callerMount) deal() callerDeal {
	switch {
	case !mount.alone():
		return callerReadsTogether
	case mount.method == http.MethodGet:
		return callerReadsAlone
	}
	return callerWritesAlone
}

type callerPart struct {
	test        func(*testing.T)
	server      callerServer
	deal        callerDeal
	lane, lanes int
}

func callerParts() []callerPart {
	return []callerPart{
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads1, callerServer{}, callerReadsTogether, 1, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads2, callerServer{}, callerReadsTogether, 2, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads3, callerServer{}, callerReadsTogether, 3, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads4, callerServer{}, callerReadsTogether, 4, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads5, callerServer{}, callerReadsTogether, 5, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads6, callerServer{}, callerReadsTogether, 6, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads7, callerServer{}, callerReadsTogether, 7, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads8, callerServer{}, callerReadsTogether, 8, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads9, callerServer{}, callerReadsTogether, 9, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads10, callerServer{}, callerReadsTogether, 10, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads11, callerServer{}, callerReadsTogether, 11, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads12, callerServer{}, callerReadsTogether, 12, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads13, callerServer{}, callerReadsTogether, 13, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads14, callerServer{}, callerReadsTogether, 14, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads15, callerServer{}, callerReadsTogether, 15, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads16, callerServer{}, callerReadsTogether, 16, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads17, callerServer{}, callerReadsTogether, 17, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads18, callerServer{}, callerReadsTogether, 18, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads19, callerServer{}, callerReadsTogether, 19, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnReads20, callerServer{}, callerReadsTogether, 20, 20},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnSessionReads1, callerServer{}, callerReadsAlone, 1, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnSessionReads2, callerServer{}, callerReadsAlone, 2, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnSessionReads3, callerServer{}, callerReadsAlone, 3, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnSessionReads4, callerServer{}, callerReadsAlone, 4, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnSessionReads5, callerServer{}, callerReadsAlone, 5, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnSessionReads6, callerServer{}, callerReadsAlone, 6, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads1, callerServer{public: true}, callerReadsTogether, 1, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads2, callerServer{public: true}, callerReadsTogether, 2, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads3, callerServer{public: true}, callerReadsTogether, 3, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads4, callerServer{public: true}, callerReadsTogether, 4, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads5, callerServer{public: true}, callerReadsTogether, 5, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads6, callerServer{public: true}, callerReadsTogether, 6, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads7, callerServer{public: true}, callerReadsTogether, 7, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicReads8, callerServer{public: true}, callerReadsTogether, 8, 8},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicSessionReads1, callerServer{public: true}, callerReadsAlone, 1, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicSessionReads2, callerServer{public: true}, callerReadsAlone, 2, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicSessionReads3, callerServer{public: true}, callerReadsAlone, 3, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicSessionReads4, callerServer{public: true}, callerReadsAlone, 4, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicSessionReads5, callerServer{public: true}, callerReadsAlone, 5, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicSessionReads6, callerServer{public: true}, callerReadsAlone, 6, 6},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites1, callerServer{}, callerWritesAlone, 1, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites2, callerServer{}, callerWritesAlone, 2, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites3, callerServer{}, callerWritesAlone, 3, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites4, callerServer{}, callerWritesAlone, 4, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites5, callerServer{}, callerWritesAlone, 5, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites6, callerServer{}, callerWritesAlone, 6, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites7, callerServer{}, callerWritesAlone, 7, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites8, callerServer{}, callerWritesAlone, 8, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites9, callerServer{}, callerWritesAlone, 9, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites10, callerServer{}, callerWritesAlone, 10, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites11, callerServer{}, callerWritesAlone, 11, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites12, callerServer{}, callerWritesAlone, 12, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites13, callerServer{}, callerWritesAlone, 13, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites14, callerServer{}, callerWritesAlone, 14, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites15, callerServer{}, callerWritesAlone, 15, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites16, callerServer{}, callerWritesAlone, 16, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites17, callerServer{}, callerWritesAlone, 17, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites18, callerServer{}, callerWritesAlone, 18, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites19, callerServer{}, callerWritesAlone, 19, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites20, callerServer{}, callerWritesAlone, 20, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites21, callerServer{}, callerWritesAlone, 21, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites22, callerServer{}, callerWritesAlone, 22, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites23, callerServer{}, callerWritesAlone, 23, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites24, callerServer{}, callerWritesAlone, 24, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites25, callerServer{}, callerWritesAlone, 25, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites26, callerServer{}, callerWritesAlone, 26, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites27, callerServer{}, callerWritesAlone, 27, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites28, callerServer{}, callerWritesAlone, 28, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites29, callerServer{}, callerWritesAlone, 29, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites30, callerServer{}, callerWritesAlone, 30, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites31, callerServer{}, callerWritesAlone, 31, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites32, callerServer{}, callerWritesAlone, 32, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites33, callerServer{}, callerWritesAlone, 33, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites34, callerServer{}, callerWritesAlone, 34, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites35, callerServer{}, callerWritesAlone, 35, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites36, callerServer{}, callerWritesAlone, 36, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites37, callerServer{}, callerWritesAlone, 37, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites38, callerServer{}, callerWritesAlone, 38, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites39, callerServer{}, callerWritesAlone, 39, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites40, callerServer{}, callerWritesAlone, 40, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites41, callerServer{}, callerWritesAlone, 41, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites42, callerServer{}, callerWritesAlone, 42, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites43, callerServer{}, callerWritesAlone, 43, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites44, callerServer{}, callerWritesAlone, 44, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites45, callerServer{}, callerWritesAlone, 45, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites46, callerServer{}, callerWritesAlone, 46, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites47, callerServer{}, callerWritesAlone, 47, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites48, callerServer{}, callerWritesAlone, 48, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites49, callerServer{}, callerWritesAlone, 49, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites50, callerServer{}, callerWritesAlone, 50, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites51, callerServer{}, callerWritesAlone, 51, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites52, callerServer{}, callerWritesAlone, 52, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites53, callerServer{}, callerWritesAlone, 53, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites54, callerServer{}, callerWritesAlone, 54, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites55, callerServer{}, callerWritesAlone, 55, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites56, callerServer{}, callerWritesAlone, 56, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites57, callerServer{}, callerWritesAlone, 57, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites58, callerServer{}, callerWritesAlone, 58, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites59, callerServer{}, callerWritesAlone, 59, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites60, callerServer{}, callerWritesAlone, 60, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites61, callerServer{}, callerWritesAlone, 61, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites62, callerServer{}, callerWritesAlone, 62, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites63, callerServer{}, callerWritesAlone, 63, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnWrites64, callerServer{}, callerWritesAlone, 64, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites1, callerServer{public: true}, callerWritesAlone, 1, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites2, callerServer{public: true}, callerWritesAlone, 2, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites3, callerServer{public: true}, callerWritesAlone, 3, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites4, callerServer{public: true}, callerWritesAlone, 4, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites5, callerServer{public: true}, callerWritesAlone, 5, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites6, callerServer{public: true}, callerWritesAlone, 6, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites7, callerServer{public: true}, callerWritesAlone, 7, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites8, callerServer{public: true}, callerWritesAlone, 8, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites9, callerServer{public: true}, callerWritesAlone, 9, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites10, callerServer{public: true}, callerWritesAlone, 10, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites11, callerServer{public: true}, callerWritesAlone, 11, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites12, callerServer{public: true}, callerWritesAlone, 12, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites13, callerServer{public: true}, callerWritesAlone, 13, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites14, callerServer{public: true}, callerWritesAlone, 14, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites15, callerServer{public: true}, callerWritesAlone, 15, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites16, callerServer{public: true}, callerWritesAlone, 16, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites17, callerServer{public: true}, callerWritesAlone, 17, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites18, callerServer{public: true}, callerWritesAlone, 18, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites19, callerServer{public: true}, callerWritesAlone, 19, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites20, callerServer{public: true}, callerWritesAlone, 20, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites21, callerServer{public: true}, callerWritesAlone, 21, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites22, callerServer{public: true}, callerWritesAlone, 22, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites23, callerServer{public: true}, callerWritesAlone, 23, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites24, callerServer{public: true}, callerWritesAlone, 24, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites25, callerServer{public: true}, callerWritesAlone, 25, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites26, callerServer{public: true}, callerWritesAlone, 26, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites27, callerServer{public: true}, callerWritesAlone, 27, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites28, callerServer{public: true}, callerWritesAlone, 28, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites29, callerServer{public: true}, callerWritesAlone, 29, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites30, callerServer{public: true}, callerWritesAlone, 30, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites31, callerServer{public: true}, callerWritesAlone, 31, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites32, callerServer{public: true}, callerWritesAlone, 32, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites33, callerServer{public: true}, callerWritesAlone, 33, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites34, callerServer{public: true}, callerWritesAlone, 34, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites35, callerServer{public: true}, callerWritesAlone, 35, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites36, callerServer{public: true}, callerWritesAlone, 36, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites37, callerServer{public: true}, callerWritesAlone, 37, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites38, callerServer{public: true}, callerWritesAlone, 38, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites39, callerServer{public: true}, callerWritesAlone, 39, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites40, callerServer{public: true}, callerWritesAlone, 40, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites41, callerServer{public: true}, callerWritesAlone, 41, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites42, callerServer{public: true}, callerWritesAlone, 42, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites43, callerServer{public: true}, callerWritesAlone, 43, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites44, callerServer{public: true}, callerWritesAlone, 44, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites45, callerServer{public: true}, callerWritesAlone, 45, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites46, callerServer{public: true}, callerWritesAlone, 46, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites47, callerServer{public: true}, callerWritesAlone, 47, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites48, callerServer{public: true}, callerWritesAlone, 48, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites49, callerServer{public: true}, callerWritesAlone, 49, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites50, callerServer{public: true}, callerWritesAlone, 50, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites51, callerServer{public: true}, callerWritesAlone, 51, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites52, callerServer{public: true}, callerWritesAlone, 52, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites53, callerServer{public: true}, callerWritesAlone, 53, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites54, callerServer{public: true}, callerWritesAlone, 54, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites55, callerServer{public: true}, callerWritesAlone, 55, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites56, callerServer{public: true}, callerWritesAlone, 56, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites57, callerServer{public: true}, callerWritesAlone, 57, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites58, callerServer{public: true}, callerWritesAlone, 58, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites59, callerServer{public: true}, callerWritesAlone, 59, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites60, callerServer{public: true}, callerWritesAlone, 60, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites61, callerServer{public: true}, callerWritesAlone, 61, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites62, callerServer{public: true}, callerWritesAlone, 62, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites63, callerServer{public: true}, callerWritesAlone, 63, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnPublicWrites64, callerServer{public: true}, callerWritesAlone, 64, 64},
		{TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmitOnIssueCreateScopeWrites, callerServer{issueCreateScope: true}, callerWritesAlone, 1, 1},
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

func (part callerPart) sends(mounts []callerMount) []callerMount {
	var world, sent []callerMount
	for _, mount := range mounts {
		if part.server.sends(mount) && mount.deal() == part.deal {
			world = append(world, mount)
		}
	}
	// A mount that every caller is sent takes longest: each lane gets its share.
	slices.SortStableFunc(world, func(one, other callerMount) int {
		switch {
		case one.whole == other.whole:
			return 0
		case one.whole:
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
		mount: callerMountName(answer.Method, answer.Pattern, answer.Case),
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
	run.reached[callerReach{entry, callerMounted{w.server, mount.Name()}}] = true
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
	for _, name := range callerWholeMounts {
		if !slices.ContainsFunc(mounts, func(mount callerMount) bool { return mount.Name() == name }) {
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
	for _, problem := range slices.Concat(recording.misplacedCases(mounts), changedCaseAnswers(want, mounts, callerCodeChanges)) {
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
			if !server.sends(mount) {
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
			for _, kind := range capturedCallers() {
				if !kind.sentTo(server, mount) {
					continue
				}
				row := mount.answer(server, kind.id).row()
				owed[row] = true
				if _, ok := want[row]; !ok {
					add("%s holds no row for %s as %s: a mount or a caller the table was not captured with", callerAnswersPath, at, kind.id)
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
	mounts := deployedCallerMounts(callerMounts(t))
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
		row := callerRow{pattern: "/api/v2/projects/{key}/outside-task-grants", method: http.MethodGet, hooks: callerSetting(false), caller: "daemon"}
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
		unsent := callerAnswer{Method: first.mounts[0].method, Pattern: first.mounts[0].pattern, Hooks: callerSetting(false), Caller: "nobody"}
		held := maps.Clone(want)
		held[unsent.row()] = unsent
		expect(t, dealt, held, nil, callerAnswersPath+" holds a row that no part sends, "+unsent.mounted().mount)
	})
	stray := callerAnswer{Method: http.MethodGet, Pattern: "/api/v1/nowhere", Hooks: callerSetting(false), Caller: capturedCallers()[0].id}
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
	mount := func(name string, kind core.CallerKindForTest) callerMount {
		method, pattern, _ := strings.Cut(name, " ")
		made := callerMount{method: method, pattern: pattern}
		made.route.Caller = core.CallerRuleForTest{Kind: kind}
		return made
	}
	const (
		older, old, later, stays = "GET /api/v1/things", "GET /api/v2/things", "GET /api/v2/yaks", "GET /api/v2/zebras"
		person, browser          = core.CallerPersonForTest, core.CallerBrowserForTest
	)
	kind := mount(old, person).kind()
	other := mount("GET /api/v2/me", browser)
	rows := func(name string) string { return callerRowsCommand([]string{name}) }
	gone := "callerKindMounts names " + old + " for the kind " + kind + ", and no deployed route has that name and that kind: name "
	held := mount(later, person)
	held.whole = true
	for _, row := range []struct {
		name   string
		mounts []callerMount
		chosen string
		want   string
	}{
		{"every route stands", []callerMount{mount(older, person), mount(old, person), other}, old, ""},
		{"another route of the kind goes", []callerMount{mount(old, person), other}, old, ""},
		{"a route of the kind comes that stays", []callerMount{mount(older, person), mount(old, person), mount(stays, person), other}, old, ""},
		{"the chosen route goes", []callerMount{mount(older, person), mount(later, person), other}, old, gone + later + " in its place" + rows(later)},
		{"the chosen route goes, and another stays", []callerMount{mount(later, person), mount(stays, person), other}, old, gone + stays + " in its place" + rows(stays)},
		{"the chosen route goes, and another has every row", []callerMount{mount(older, person), held, other}, old, gone + later + " in its place"},
		{"the chosen route gets another kind", []callerMount{mount(older, person), mount(old, browser), other}, old, gone + older + " in its place" + rows(older)},
		{"a kind has its first route", []callerMount{mount(old, person), other}, "", "callerKindMounts names no mount for the kind " + kind + ": name " + old + rows(old)},
		{"a kind has its last route gone", []callerMount{other}, old, "callerKindMounts names " + old + " for the kind " + kind + ", which no deployed route has: take its line out"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			chosen := map[string]string{other.kind(): other.Name()}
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
	service, iap := apitest.NewServiceTokenIssuer(t), newCallerIAP(t)
	var reads *callerWorld
	if part.deal == callerReadsTogether {
		reads = newCallerReads(t, part.server, service, iap, callerQuiet)
	}
	sent := map[callerMounted]bool{}
	whole, chosen := false, false
	for _, mount := range part.sends(mounts) {
		whole, chosen = whole || mount.whole, chosen || !mount.whole
		sent[callerMounted{part.server, mount.Name()}] = true
		t.Run(mount.Name(), func(t *testing.T) {
			world := reads
			if mount.alone() {
				world = newCallerWorld(t, part.server, mount, service, iap)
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
	if chosen && part.server == (callerServer{}) {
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
