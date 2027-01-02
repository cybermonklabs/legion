package listenerside

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/rolelease"
)

func (f *fixture) lists(answer func(ctx context.Context) ([]string, error)) (asked *int) {
	asked = new(int)
	f.side.private = func(ctx context.Context) ([]string, error) {
		*asked++
		return answer(ctx)
	}
	return asked
}

func (f *fixture) keepForProjects(count int) (small []string) {
	f.Helper()
	for i := range count {
		key := rolelease.Role{Project: fmt.Sprintf("P%d", i), Name: "reviewer"}.Key()
		item := envelope(fmt.Sprintf("publish.%d", i), fmt.Sprintf("event-%d", i))
		item.Topic = contracts.RoleTopicPrefix + key
		f.store(bus.KeptRoleSubject(key), bus.KeptMsgID(item.DedupeKey, key), nil, item)
		small = append(small, key)
	}
	return small
}

func (f *fixture) noticesUnderTheirProject(request rolemove.ReadRequest) (projects []string) {
	f.Helper()
	read := f.side.Read(f.Context(), request)
	if read.State != rolemove.ReadFound || len(read.Messages) != len(request.Small) {
		f.Fatalf("the reading is %d with %d messages, want %d: %s", read.State, len(read.Messages), len(request.Small), read.Cause)
	}
	for _, m := range read.Messages {
		switch m.Record.NoticeTo {
		case "notifications.envoy.notice." + m.Role.Project + ".ses_sender":
			projects = append(projects, m.Role.Project)
		case "notifications.envoy.notice." + contracts.NoProject + ".ses_sender":
		default:
			f.Errorf("the notice for %s goes to %s", m.Role.Key(), m.Record.NoticeTo)
		}
	}
	slices.Sort(projects)
	return projects
}

func TestASilentListOfPrivateProjectsHoldsAReadingOnce(t *testing.T) {
	f := start(t)
	small := f.keepForProjects(3)
	asked := f.lists(func(ctx context.Context) ([]string, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	began := time.Now()
	f.side.Read(ctx, rolemove.ReadRequest{Small: small})
	if took := time.Since(began); took > 1500*time.Millisecond || *asked != 1 {
		t.Errorf("the reading took %s and asked for the list %d times, want one second and one question", took, *asked)
	}
}

func TestAReadingLooksAtThePrivateProjectsOnceAndAStoppedGroupsNot(t *testing.T) {
	const projects = 50
	for name, row := range map[string]struct {
		answer      func(context.Context) ([]string, error)
		underTheirs int
	}{
		"a whole list":       {func(context.Context) ([]string, error) { return []string{"P7"}, nil }, 1},
		"a list that failed": {func(context.Context) ([]string, error) { return nil, errors.New("no answer") }, projects},
	} {
		t.Run(name, func(t *testing.T) {
			f := start(t)
			request := rolemove.ReadRequest{Small: f.keepForProjects(projects)}
			asked := f.lists(row.answer)
			before := f.noticesUnderTheirProject(request)
			if *asked != 1 || len(before) != row.underTheirs || !slices.Contains(before, "P7") {
				t.Errorf("a reading of %d projects asks %d times and puts the notices of %v under their project", projects, *asked, before)
			}
			later := f.lists(func(context.Context) ([]string, error) { return []string{"P8"}, nil })
			request.Stopped = true
			if inStop := f.noticesUnderTheirProject(request); *later != 0 || !slices.Equal(inStop, before) {
				t.Errorf("while the group stands still a reading asks %d times, and %v became %v", *later, before, inStop)
			}
			request.Stopped = false
			if after := f.noticesUnderTheirProject(request); *later != 1 || !slices.Equal(after, []string{"P8"}) {
				t.Errorf("once the group goes on a reading asks %d times and answers %v", *later, after)
			}
		})
	}
}

func TestAStopTakesNoListFromBeforeTheLastReading(t *testing.T) {
	f := start(t)
	request := rolemove.ReadRequest{Small: []string{reviewer.Key()}}
	f.lists(func(context.Context) ([]string, error) { return nil, nil })
	done := f.keep(envelope("publish.a", "event-a"))
	if before := f.noticesUnderTheirProject(request); len(before) != 0 {
		t.Fatalf("no project is private, and the notice goes under %v", before)
	}
	asked := f.lists(func(context.Context) ([]string, error) { return []string{reviewer.Project}, nil })
	f.mark(bus.KeptRoleCursor{Kept: done})
	for range 3 {
		f.owes(f.read())
	}
	f.keep(envelope("publish.b", "event-b"))
	request.Stopped = true
	for range 2 {
		if inStop := f.noticesUnderTheirProject(request); *asked != 1 || !slices.Equal(inStop, []string{reviewer.Project}) {
			t.Errorf("a stop behind readings without a message asks %d times and puts the notices of %v under their project, want one question and %s", *asked, inStop, reviewer.Project)
		}
	}
}

func TestThePrivateProjectsAreAskedForOnlyWhereAMessageNeedsThem(t *testing.T) {
	f := start(t)
	asked := f.lists(func(context.Context) ([]string, error) { return nil, nil })
	unnamed := envelope("publish.a", "event-a")
	unnamed.SourceSession = ""
	f.keep(unnamed)
	f.owes(f.read(), "publish.a")
	if *asked != 0 {
		t.Errorf("a message without a sender asks for the list %d times", *asked)
	}
	f.keep(envelope("publish.b", "event-b"))
	for range 2 {
		f.owes(f.side.Read(t.Context(), rolemove.ReadRequest{Small: []string{reviewer.Key()}, Stopped: true}), "publish.a", "publish.b")
	}
	if *asked != 1 {
		t.Errorf("two readings of a stopped group that never saw the list ask %d times, want once", *asked)
	}
}
