package api // want `^senderlocks: no test file of package api declares mentionSenderLockSites, so nothing holds the claim model's names of the sender's lock sites to the source$`

import "sync"

type mentionSender struct{ mu sync.Locker }

func (m *mentionSender) next() { m.mu.Lock() }
