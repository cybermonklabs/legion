// Package pullrequestissue is the one public door onto Dispatch's marker of an issue it opened for a pull request.
package pullrequestissue

import (
	"regexp"
	"strconv"
	"strings"
)

const (
	ActorKind = "system"
	ActorID   = "pull-request-issues"

	host = "https://github.com/"
	path = "/issues/"
)

var repository = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,38}/[A-Za-z0-9._-]{1,100}$`)

func ImportURL(repo string, number int64) string {
	return host + strings.ToLower(repo) + path + strconv.FormatInt(number, 10)
}

func ParseImportURL(url string) (repo string, number int64, ok bool) {
	if len(url) < len(host) || !strings.EqualFold(url[:len(host)], host) {
		return "", 0, false
	}
	last := strings.LastIndexByte(url, '/') + 1
	start := last - len(path)
	if start <= len(host) || !strings.EqualFold(url[start:last], path) {
		return "", 0, false
	}
	digits := url[last:]
	if len(digits) == 0 || len(digits) > 9 || digits[0] == '0' {
		return "", 0, false
	}
	for i := range len(digits) {
		digit := digits[i]
		if digit < '0' || digit > '9' {
			return "", 0, false
		}
		number = 10*number + int64(digit-'0')
	}
	repo = url[len(host):start]
	if !repository.MatchString(repo) {
		return "", 0, false
	}
	repo = strings.ToLower(repo)
	_, name, _ := strings.Cut(repo, "/")
	if name == "." || name == ".." || strings.HasSuffix(name, ".git") {
		return "", 0, false
	}
	return repo, number, true
}
