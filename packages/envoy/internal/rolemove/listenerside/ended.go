package listenerside

import (
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/listenerwire/native"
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

func (s *Side) ended(sent []rolemove.Sent, waiting []*mail, open map[*mail]bool) (ended []string) {
	if len(sent) == 0 {
		return nil
	}
	done := make(map[rolemove.Sent]bool, len(sent))
	for _, name := range sent {
		done[name] = false
	}
	reads := map[twin][]*mail{}
	for _, m := range waiting {
		if !m.read {
			continue
		}
		for _, t := range m.twins() {
			reads[t] = append(reads[t], m)
		}
	}
	known := map[twin][]sentAs{}
	for _, m := range waiting {
		for _, id := range m.names() {
			name := rolemove.Sent{Role: m.role, ID: id}
			if _, asked := done[name]; !asked || id == "" {
				continue
			}
			done[name] = done[name] || m.wasRead(reads) || s.wasTold(m)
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
	for _, name := range sent {
		if done[name] {
			ended, done[name] = append(ended, name.ID), false
		}
	}
	return ended
}

func (m *mail) wasRead(reads map[twin][]*mail) bool {
	return slices.ContainsFunc(m.twins(), func(t twin) bool { return slices.ContainsFunc(reads[t], m.same) })
}

func (s *Side) wasTold(m *mail) bool {
	role, _, lane := bus.ParseKeptRoleSubject(m.subject)
	if !lane {
		return false
	}
	ids := append(slices.Clone(s.log.begun[m.seq]), s.bus.KeptExpiryStorageID(role, m.seq), s.bus.EnvelopeStorageID(rolenotice.ListenerKey(role, m.seq)))
	return slices.ContainsFunc(ids, func(id string) bool { return s.log.notices[id] > 0 })
}

func (l *logRead) takeNotice(f found) {
	id := f.header.Get(nats.MsgIdHdr)
	form, _, _ := native.ParseLaneMessageID(id)
	if form == native.LaneMessageIDNoticeKept || id != "" && (strings.HasPrefix(f.subject, bus.KeptExpiredSubjectPrefix) || bus.IsLegionReportSubject(f.subject)) {
		l.notices[id] = max(l.notices[id], f.seq)
	}
}

func (l *logRead) beginsEnd(seq uint64, notice bus.NoticeIdentity) {
	if id, err := native.NoticeKeptMessageID(notice.Nonce); err == nil && !slices.Contains(l.begun[seq], id) {
		l.begun[seq] = append(l.begun[seq], id)
	}
}
