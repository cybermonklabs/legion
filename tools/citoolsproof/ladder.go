package citoolsproof

import (
	"errors"
	"net/url"
	"strings"
	"time"
)

// LadderRecord contains only the request host, never a URL path, credentials or
// other curl arguments. The stand-in writes these five fields to its ladder log.
type LadderRecord struct {
	Seconds    int    `json:"seconds"`
	Decision   string `json:"decision"`
	Host       string `json:"host"`
	ExitStatus int    `json:"exit_status"`
	FullLadder string `json:"full_ladder"`
}

func obsLadderRecord(r LadderRecord) error {
	if r.Seconds < 0 || r.Seconds > 999999 || r.ExitStatus < 0 || r.ExitStatus > 255 || (r.Decision != "full" && r.Decision != "shortened") || !obsWord(r.Host) || strings.ContainsAny(r.Host, "/?#@") || !obsWord(r.FullLadder) {
		return errors.New("malformed ladder facts")
	}
	return nil
}

// NewLadderRecord makes the stand-in's decision from the request and proxy hosts. Unless name
// keeps the full ladder, a request for one of faultedHosts or a subdomain of one, for deadHost
// (the host:port nothing listens on), or through a proxy at deadHost is shortened.
// A caller that delegates curl appends --retry-max-time 1 only for shortened and
// preserves all other arguments and streams and the process's separate status.
func NewLadderRecord(requestURL, name string, proxies, faultedHosts []string, deadHost string, elapsed time.Duration, exitStatus int) (LadderRecord, error) {
	u, err := url.Parse(requestURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return LadderRecord{}, errors.New("request has no HTTP host")
	}
	host := strings.ToLower(u.Hostname())
	decision := "full"
	if name == "" {
		name = "none"
		for _, held := range faultedHosts {
			if host == held || strings.HasSuffix(host, "."+held) {
				decision = "shortened"
			}
		}
		if u.Host == deadHost {
			decision = "shortened"
		}
		for _, proxy := range proxies {
			p, err := url.Parse(proxy)
			if err == nil && p.Host == deadHost {
				decision = "shortened"
			}
		}
	}
	record := LadderRecord{int(elapsed / time.Second), decision, host, exitStatus, name}
	return record, obsLadderRecord(record)
}
