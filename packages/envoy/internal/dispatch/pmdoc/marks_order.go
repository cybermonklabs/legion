package pmdoc

const exchangeOrderedMarks = 16

func orderByRank(marks []Mark) {
	if len(marks) > exchangeOrderedMarks {
		rankExchanges(marks)
		return
	}
	for i := range marks {
		for j := i + 1; j < len(marks); j++ {
			if renderMarkRank(marks[j].Type) < renderMarkRank(marks[i].Type) {
				marks[i], marks[j] = marks[j], marks[i]
			}
		}
	}
}

func rankExchanges(marks []Mark) {
	var positions [markRanks]positionHeap
	for position, mark := range marks {
		rank := renderMarkRank(mark.Type)
		positions[rank] = append(positions[rank], position)
	}
	for i := range marks {
		standing := renderMarkRank(marks[i].Type)
		for {
			next, nextRank := len(marks), -1
			for rank := range standing {
				heap := &positions[rank]
				for len(*heap) > 0 && (*heap)[0] <= i {
					heap.pop()
				}
				if len(*heap) > 0 && (*heap)[0] < next {
					next, nextRank = (*heap)[0], rank
				}
			}
			if nextRank < 0 {
				break
			}
			positions[nextRank].pop()
			positions[standing].push(next)
			marks[i], marks[next] = marks[next], marks[i]
			standing = nextRank
		}
	}
}

type positionHeap []int

func (h *positionHeap) push(position int) {
	*h = append(*h, position)
	heap := *h
	for child := len(heap) - 1; child > 0; {
		parent := (child - 1) / 2
		if heap[parent] <= heap[child] {
			return
		}
		heap[parent], heap[child] = heap[child], heap[parent]
		child = parent
	}
}

func (h *positionHeap) pop() {
	heap := *h
	last := len(heap) - 1
	heap[0] = heap[last]
	heap = heap[:last]
	for parent := 0; ; {
		child := 2*parent + 1
		if child >= len(heap) {
			break
		}
		if child+1 < len(heap) && heap[child+1] < heap[child] {
			child++
		}
		if heap[parent] <= heap[child] {
			break
		}
		heap[parent], heap[child] = heap[child], heap[parent]
		parent = child
	}
	*h = heap
}
