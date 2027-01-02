package session

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"
)

func TestZZSilentAfterAnExpiredUnnoted(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	age := 72 * time.Hour
	permits := func(ExpiryAccessFacts) bool { return true }
	mail := func(seq uint64, noted bool) ExpiryCandidate {
		return ExpiryCandidate{StreamID: "s", Sequence: seq, StoredAt: now.Add(-age).UnixMilli(), Noted: noted}
	}
	read := func(first uint64, unanswered ...ExpiryCandidate) ExpiryRead {
		r := ExpiryRead{StreamID: "s", First: first, FirstAt: now.Add(-age).UnixMilli(), MaxAge: age, Now: now, NotedFrom: 1, Unanswered: unanswered}
		if f := reflect.ValueOf(&r).Elem().FieldByName("NotedThrough"); f.IsValid() {
			f.SetUint(5)
		}
		return r
	}
	front := func(seq uint64) ExpiryKey { return ExpiryKey{StreamID: FrontKeyStream("s"), Sequence: seq} }
	for _, third := range []string{"expires", "answered"} {
		for _, told := range []string{"by report", "by front", "by both"} {
			for _, held := range []bool{false, true} {
				name := fmt.Sprintf("3 %s, told %s, relay still names 5: %t", third, told, held)
				e := &KnownExpiry{StreamID: "s"}
				number := uint64(8)
				var toldLosses [][]ExpiryKey
				tell := func(at uint64) {
					if told != "by report" {
						e.ReportFront(permits, front(at), false, time.Time{})
						for _, r := range e.Reports {
							toldLosses = append(toldLosses, r.Losses)
						}
						e.Confirm(front(at))
						e.Answer(ExpiryKey{})
					}
					if told != "by front" {
						later := read(at + 1)
						later.Now = now.Add(ExpiryLossPatience)
						e.Reconcile(later)
						if r, _ := e.Report(permits, ExpiryReportKey(number), time.Time{}); r != nil {
							toldLosses = append(toldLosses, r.Losses)
							e.Confirm(r.Key)
							e.Answer(ExpiryKey{})
						}
						number++
					}
				}
				show := func(step string) {
					b, _ := json.Marshal(struct{ Owed, Open, Lost any }{e.Owed, e.Open, e.Lost})
					fmt.Printf("PLAY   %-22s %s\n", step, b)
				}
				var still []ExpiryCandidate
				if held {
					still = append(still, mail(5, false))
				}
				fmt.Printf("PLAY == %s\n", name)
				e.Pass(mail(4, true))
				e.Pass(mail(5, true))
				shown := mail(4, false)
				shown.Shown = &ExpiryDelivery{Created: now, Number: 4}
				e.Show(shown)
				e.Pass(mail(3, false))
				show("before 3 goes")
				if third == "expires" {
					e.Reconcile(read(4, still...))
					tell(3)
				} else {
					e.Answer(mail(3, false).Key())
				}
				show("3 is gone")
				e.Reconcile(read(5, still...))
				tell(4)
				show("4 is gone and told")
				before := len(toldLosses)
				e.Reconcile(read(6))
				show("5 is gone")
				lost := len(e.Lost)
				fmt.Printf("PLAY RESULT %s: named after 5 left: losses=%d owed=%d open=%d; told so far %v\n", name, lost, len(e.Owed), len(e.Open), toldLosses[:before])
			}
		}
	}
}
