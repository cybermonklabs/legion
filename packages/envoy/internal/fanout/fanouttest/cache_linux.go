package fanouttest

import (
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

func dropCached(file *os.File, bytes int64) error {
	if err := file.Sync(); err != nil {
		return err
	}
	if err := unix.Fadvise(int(file.Fd()), 0, bytes, unix.FADV_DONTNEED); err != nil {
		return fmt.Errorf("drop %s from the cache: %w", file.Name(), err)
	}
	return nil
}

func cachedBytes(file *os.File, size, old int64) (all, ofOld int64, err error) {
	if size == 0 {
		return 0, 0, nil
	}
	mapped, err := unix.Mmap(int(file.Fd()), 0, int(size), unix.PROT_READ, unix.MAP_SHARED)
	if err != nil {
		return 0, 0, fmt.Errorf("map %s: %w", file.Name(), err)
	}
	page := int64(os.Getpagesize())
	pages := make([]byte, (size+page-1)/page)
	_, _, failed := unix.Syscall(unix.SYS_MINCORE, uintptr(unsafe.Pointer(&mapped[0])), uintptr(size), uintptr(unsafe.Pointer(&pages[0])))
	if failed != 0 {
		err = fmt.Errorf("read which pages of %s are cached: %w", file.Name(), failed)
	}
	for i, state := range pages {
		if state&1 == 0 {
			continue
		}
		from := int64(i) * page
		all += min(page, size-from)
		ofOld += max(0, min(page, old-from))
	}
	return all, ofOld, errors.Join(err, unix.Munmap(mapped))
}
