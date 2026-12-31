package docs

import "sync"

func (s *Service) raiseResidentRoomHead(room string, generation, head int64) {
	live := s.srv.GetDoc(room)
	if live == nil {
		return
	}
	if instance := s.instanceOf(live); instance != nil {
		instance.committed.raise(generation, head)
	}
}

type roomHeadWatermark struct {
	mu         sync.Mutex
	generation int64
	head       int64
}

func (w *roomHeadWatermark) raise(generation, head int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if generation > w.generation || (generation == w.generation && head > w.head) {
		w.generation, w.head = generation, head
	}
}

func (w *roomHeadWatermark) read() (generation, head int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.generation, w.head
}
