package api // want `^senderlocks: package api declares no mentionSender with a mu field, so mentionSenderLockSites names the lock sites of no lock$`

import "sync"

type mentionSender struct{ lock sync.Locker }

func (m *mentionSender) next() { m.lock.Lock() }
