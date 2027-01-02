package listenerside

import (
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/rolelease"
)

type twin struct {
	role         rolelease.Role
	sender, word string
}

func (m *mail) twins() []twin {
	twins := []twin{{m.role, m.sender, "id " + m.id}}
	if m.event != "" {
		twins = append(twins, twin{m.role, m.sender, "event " + m.event})
	}
	return twins
}

func (m *mail) names() []string {
	if m.move == 0 || m.mark == "" {
		return []string{m.name}
	}
	return []string{m.name, m.msgID}
}

type sentAs struct {
	rolemove.Sent
	mail *mail
}

func ended(sent []rolemove.Sent, waiting []*mail, open map[*mail]bool) (ended []string) {
	if len(sent) == 0 {
		return nil
	}
	done := make(map[rolemove.Sent]bool, len(sent))
	for _, s := range sent {
		done[s] = false
	}
	known := map[twin][]sentAs{}
	for _, m := range waiting {
		for _, id := range m.names() {
			name := rolemove.Sent{Role: m.role, ID: id}
			if _, asked := done[name]; !asked || id == "" {
				continue
			}
			done[name] = true
			for _, t := range m.twins() {
				known[t] = append(known[t], sentAs{name, m})
			}
		}
	}
	for m := range open {
		for _, t := range m.twins() {
			for _, name := range known[t] {
				if m.sharesName(name.mail) {
					done[name.Sent] = false
				}
			}
		}
	}
	for _, s := range sent {
		if done[s] {
			ended, done[s] = append(ended, s.ID), false
		}
	}
	return ended
}
