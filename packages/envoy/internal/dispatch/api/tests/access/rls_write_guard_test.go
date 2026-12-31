//go:build testhooks

package access_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const writeGuardParts = 8

func TestEachWriteRouteTakesItsDriveOnTheRequestPoolPart1(t *testing.T) { requireDrivenWrites(t, 0) }

func TestEachWriteRouteTakesItsDriveOnTheRequestPoolPart2(t *testing.T) { requireDrivenWrites(t, 1) }

func TestEachWriteRouteTakesItsDriveOnTheRequestPoolPart3(t *testing.T) { requireDrivenWrites(t, 2) }

func TestEachWriteRouteTakesItsDriveOnTheRequestPoolPart4(t *testing.T) { requireDrivenWrites(t, 3) }

func TestEachWriteRouteTakesItsDriveOnTheRequestPoolPart5(t *testing.T) { requireDrivenWrites(t, 4) }

func TestEachWriteRouteTakesItsDriveOnTheRequestPoolPart6(t *testing.T) { requireDrivenWrites(t, 5) }

func TestEachWriteRouteTakesItsDriveOnTheRequestPoolPart7(t *testing.T) { requireDrivenWrites(t, 6) }

func TestEachWriteRouteTakesItsDriveOnTheRequestPoolPart8(t *testing.T) { requireDrivenWrites(t, 7) }

func requireDrivenWrites(t *testing.T, part int) {
	t.Helper()
	if want := fmt.Sprintf("TestEachWriteRouteTakesItsDriveOnTheRequestPoolPart%d", part+1); t.Name() != want {
		t.Fatalf("%s runs the drives of %s", t.Name(), want)
	}
	t.Parallel()
	world := newCompatibilityWorld(t, true)
	world.makeUnrelatedPrivate(t)
	families := compatibilityDrives(t)
	at := 0
	for _, family := range slices.Sorted(maps.Keys(families)) {
		for _, drive := range families[family] {
			at++
			if at%writeGuardParts != part {
				continue
			}
			t.Run(drive.name, func(t *testing.T) {
				sent := world.setUp(t, drive, true)
				world.server.AwaitWork(t)
				compatibilityRequirePremortemInputs(t, world.tour, drive.route)
				answer := world.Serve(t, drive.route, namingAHiddenIssue(sent))
				world.server.AwaitWork(t)
				if answer.Code != drive.status {
					t.Fatalf("%s by the caller of its drive answers %d %s, want %d", drive.name, answer.Code, answer.Body, drive.status)
				}
			})
		}
	}
}

func namingAHiddenIssue(sent testserver.TourRequest) testserver.TourRequest {
	body, ok := sent.Body.(map[string]any)
	if !ok {
		return sent
	}
	body = maps.Clone(body)
	for _, field := range []string{"body", "question", "text"} {
		if text, ok := body[field].(string); ok && text != "" && !json.Valid([]byte(text)) {
			body[field] = "This follows " + compatibilityUnrelated + "-1.\n\n" + text
		}
	}
	sent.Body = body
	return sent
}

func TestEachWriteAListedCredentialTakesIsTakenOnTheRequestPool(t *testing.T) {
	t.Parallel()
	world := newCompatibilityWorld(t, true)
	for _, drive := range listedDrives(t, world.tour) {
		for _, caller := range slices.Sorted(maps.Keys(listedWritesTaken)) {
			if !slices.Contains(listedWritesTaken[caller], drive.name) {
				continue
			}
			kind := caller
			if caller == listedByOwnCaller {
				kind = listedBySession
			}
			t.Run(drive.name+" by "+caller, func(t *testing.T) {
				answers, _ := sendListedWrite(t, []*compatibilityWorld{world}, drive, kind)
				if answer := answers[0][0]; answer.Code >= http.StatusBadRequest {
					t.Fatalf("%s by %s is refused: %d %s", drive.name, caller, answer.Code, answer.Body)
				}
			})
		}
	}
}
