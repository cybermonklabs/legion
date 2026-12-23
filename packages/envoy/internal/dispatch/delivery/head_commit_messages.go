package delivery

import (
	"container/list"
	"slices"
	"strings"
	"sync"
)

const (
	headCommitMemoBytes     = 16 << 20
	headCommitMemoReadBytes = 1 << 20
	headCommitReadBytes     = 1 << 10
)

type headCommitMessages struct {
	mu    sync.Mutex
	reads map[pullRequestKey]*list.Element
	order list.List
	size  int
}

type headCommitRead struct {
	key        pullRequestKey
	head, base string
	messages   []string
	size       int
}

func headCommitKey(repoFull string, number int) pullRequestKey {
	return pullRequestKey{repo: strings.ToLower(repoFull), number: number}
}

func (m *headCommitMessages) at(repoFull string, number int, head, base string) ([]string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	element, ok := m.reads[headCommitKey(repoFull, number)]
	if !ok {
		return nil, false
	}
	read := element.Value.(*headCommitRead)
	if read.head != head || read.base != base {
		return nil, false
	}
	return read.messages, true
}

func (m *headCommitMessages) keep(repoFull string, number int, head, base string, messages []string) {
	size := headCommitReadBytes
	for _, message := range messages {
		size += len(message)
	}
	key := headCommitKey(repoFull, number)
	m.mu.Lock()
	defer m.mu.Unlock()
	if element, ok := m.reads[key]; ok {
		m.size -= element.Value.(*headCommitRead).size
		m.order.Remove(element)
		delete(m.reads, key)
	}
	if size-headCommitReadBytes > headCommitMemoReadBytes {
		return
	}
	if m.reads == nil {
		m.reads = map[pullRequestKey]*list.Element{}
	}
	m.reads[key] = m.order.PushBack(&headCommitRead{key: key, head: head, base: base, messages: slices.Clip(messages), size: size})
	m.size += size
	for m.size > headCommitMemoBytes {
		oldest := m.order.Front()
		read := oldest.Value.(*headCommitRead)
		m.order.Remove(oldest)
		delete(m.reads, read.key)
		m.size -= read.size
	}
}

func (m *headCommitMessages) commitReads(repoFull string, number int, payload map[string]string) *CommitMessageReads {
	head, base := payload["head_sha"], payload["base_ref"]
	if payload["action"] != "edited" || head == "" {
		return nil
	}
	messages, ok := m.at(repoFull, number, head, base)
	if !ok {
		return nil
	}
	done := make(chan struct{})
	close(done)
	return &CommitMessageReads{reads: map[historyKey]*commitMessageRead{
		{repo: strings.ToLower(repoFull), number: number, head: head}: {done: done, messages: messages},
	}}
}
