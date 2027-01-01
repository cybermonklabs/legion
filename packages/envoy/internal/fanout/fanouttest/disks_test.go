package fanouttest

import (
	"math"
	"strings"
	"testing"
	"time"
)

const threeDisksMounts = `100 90 0:50 / / rw,relatime - overlay overlay rw
101 100 8:48 / /data/1 rw,relatime - ext4 /dev/sdd rw
102 100 8:16 / /data/2 rw,relatime - ext4 /dev/sdb rw
103 100 0:60 / /shared rw,relatime - tmpfs tmpfs rw
`

const diskTableText = `   8       0 sda 9 9 9 9 9 9 9 9 9 9 9 9 9 9 9 9 9
   8      16 sdb 11 12 13 14 15 16 17 18 19 20 21 22 23 24 25 26 27
   8      48 sdd 1 2 3 4 5 6 7 8 9 10 11
`

func TestAServersDiskIsThatOfItsMount(t *testing.T) {
	for _, c := range []struct{ dir, disk, device string }{
		{"/data/1/trial", "/data/1, ext4 on /dev/sdd", "sdd"},
		{"/data/2/trial", "/data/2, ext4 on /dev/sdb", "sdb"},
		{"/shared/trial", "/shared, tmpfs on tmpfs", ""},
		{"/data/10", "/, overlay on overlay", ""},
	} {
		got, err := diskOf(threeDisksMounts, diskTableText, c.dir)
		if err != nil || got.Disk != c.disk || got.Device != c.device {
			t.Errorf("the disk of %s: %q, device %q, %v; want %q, %q", c.dir, got.Disk, got.Device, err, c.disk, c.device)
		}
	}
	if got, err := diskOf("101 100 8:48 / /data/1 rw - ext4 /dev/sdd rw\n", diskTableText, "/other"); err == nil {
		t.Errorf("a directory on no mount: %+v, want an error", got)
	}
}

func TestDiskCountsAreReadFromTheColumnsOfTheKernelsTable(t *testing.T) {
	got, err := diskCounts(diskTableText, "sdb")
	if want := (DiskCounts{Reads: 11, ReadBytes: 13 * 512, Writes: 15, WrittenBytes: 17 * 512, WriteMillis: 18, Flushes: 26}); err != nil || got != want {
		t.Errorf("sdb: %+v, %v; want %+v", got, err, want)
	}
	if got, err := diskCounts(diskTableText, "sdd"); err == nil {
		t.Errorf("a table without the flushes: %+v, want an error", got)
	}
	if got, err := diskCounts(diskTableText, "sdz"); err == nil || !strings.Contains(err.Error(), "sdz") {
		t.Errorf("a disk that is gone: %+v, %v; want an error that names it", got, err)
	}
}

func TestADiskCountsOnlyInTheWindowAndWithTheOthersInTheSameSecond(t *testing.T) {
	start := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	second := func(n int, late time.Duration) time.Time { return start.Add(time.Duration(n)*time.Second + late) }
	one, two := DiskUse{Disk: "one", Device: "sdb"}, DiskUse{Disk: "two", Device: "sdb"}
	var b, c DiskCounts
	for n, writes := range [][2]int64{{0, 0}, {9000, 9000}, {100, 300}, {400, 100}, {100, 200}, {9000, 9000}} {
		b.Writes, b.WriteMillis, b.WrittenBytes, b.Flushes = b.Writes+writes[0], b.WriteMillis+2*writes[0], b.WrittenBytes+4096*writes[0], b.Flushes+writes[0]
		c.Writes, c.Reads = c.Writes+writes[1], c.Reads+writes[1]
		one.Marks = append(one.Marks, DiskMark{At: second(n, 0), DiskCounts: b})
		two.Marks = append(two.Marks, DiskMark{At: second(n, 3*time.Millisecond), DiskCounts: c})
		one.Syncs = append(one.Syncs, TimedSync{At: second(n, 0), Seconds: float64(n)})
	}
	near := func(got, want float64) bool { return math.Abs(got-want) < 1 }
	from, to := second(1, 0), second(4, 5*time.Millisecond)
	first, other := one.Over(from, to), two.Over(from, to)
	if !near(first.Writes.Mean, 200) || !near(first.Writes.Most, 400) || !near(first.Flushes.Most, 400) || !near(first.Written.Most, 400*4096) || math.Abs(first.WriteSeconds-0.002) > 1e-9 {
		t.Errorf("the first disk: %+v, want 200 writes a second, 400 in the busiest, each in 2 ms", first)
	}
	if !near(other.Writes.Most, 300) || !near(other.Reads.Mean, 200) {
		t.Errorf("the second disk: %+v, want 300 writes in its busiest second and 200 reads a second", other)
	}
	if s := first.Syncs; s.Syncs != 4 || s.Most != 4 || s.Median < 2 || s.Median > 3 {
		t.Errorf("the timed writes: %+v, want the 4 of the window", s)
	}
	if all := Together([]DiskUse{one, two}).Over(from, to); !near(all.Writes.Mean, 400) || !near(all.Writes.Most, 500) {
		t.Errorf("both together: %+v, want 400 writes a second and 500 in the busiest", all.Writes)
	}
	two.Marks = append(two.Marks[:2:2], two.Marks[3:]...)
	if all := Together([]DiskUse{one, two}); len(all.Marks) != 5 {
		t.Errorf("both together where one lacks a second: %d readings, want the 5 of both", len(all.Marks))
	}
	if none := Together([]DiskUse{one, {}}).Over(from, to); none.Writes != (Rate{}) {
		t.Errorf("with a disk that the kernel's table does not hold: %+v, want no rate", none)
	}
}
