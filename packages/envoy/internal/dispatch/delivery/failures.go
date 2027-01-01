package delivery

import (
	"cmp"
	"time"
)

func compareRunJobs(a, b DeliveryRunJob) int {
	return compareOptionalTime(a.StartedAt, b.StartedAt, a.Name, b.Name)
}

func compareOptionalTime(aTime, bTime *time.Time, aName, bName string) int {
	switch {
	case aTime == nil && bTime != nil:
		return 1
	case aTime != nil && bTime == nil:
		return -1
	case aTime != nil && !aTime.Equal(*bTime):
		return aTime.Compare(*bTime)
	}
	return cmp.Compare(aName, bName)
}

func finishesBefore(a, b DeliveryRunJob) bool {
	return compareOptionalTime(a.CompletedAt, b.CompletedAt, a.Name, b.Name) < 0
}
