package delivery

import (
	"container/list"
	"slices"
	"strings"
	"sync"
)

// headCommitMemoBytes bounds the commit messages headCommitMessages holds in all, each read counted
// at its messages' bytes and headCommitReadBytes beside them, so it holds at most 16,384 pull
// requests however short their messages. headCommitMemoReadBytes bounds one read: a pull request
// whose messages pass it is read from GitHub at each envelope, as before. A pull request's commit
// messages are a few kilobytes as a rule, and GitHub cuts one message at 65,536 characters.
const (
	headCommitMemoBytes     = 16 << 20
	headCommitMemoReadBytes = 1 << 20
	headCommitReadBytes     = 1 << 10
)

// headCommitMessages is the intake's memo of the commit messages its head writes read
// (recordPullRequestHead): for each pull request, what its newest read answered, with the head and
// the base it read them at. An `edited` envelope changes a pull request's title, body or base and
// never its commits, which are its head's, listed against its base, so an edited envelope at the
// head and base of the memo's read takes its messages in place of reading them from GitHub again,
// and its write is the one that read would make. It is the process's memory alone: a process that
// starts, or takes the intake's durable over, reads each pull request's commits once more. It drops
// the read longest ago first once it holds more than headCommitMemoBytes. The zero value is empty.
type headCommitMessages struct {
	mu    sync.Mutex
	reads map[pullRequestKey]*list.Element
	order list.List // of *headCommitRead, the read longest ago first
	size  int
}

// headCommitRead is the read the memo holds for one pull request.
type headCommitRead struct {
	key        pullRequestKey
	head, base string
	messages   []string
	size       int
}

func headCommitKey(repoFull string, number int) pullRequestKey {
	return pullRequestKey{repo: strings.ToLower(repoFull), number: number}
}

// at is the messages of repoFull's pull request number the memo holds read at head and base, and
// whether it holds them.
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

// keep records messages as the read of repoFull's pull request number at head and base, in place
// of the read the memo held for it. Messages past headCommitMemoReadBytes are not kept, and the
// read held before is dropped all the same, since it is no longer the pull request's newest.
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
	// Clipped, so a caller that appends to the messages it is handed copies them.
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

// commitReads is the memo attributeHead reads an envelope's commit messages through: for an
// `edited` envelope at the head and base of the read headCommitMessages holds, one that answers
// that read's messages; nil, which reads GitHub, for every other envelope.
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
	return &CommitMessageReads{reads: map[pullRequestKey]*commitMessageRead{
		headCommitKey(repoFull, number): {done: done, messages: messages},
	}}
}
