package principal

import (
	"fmt"
	"strings"
	"unicode"
)

func CheckPersonLogin(login string) error {
	at := strings.IndexByte(login, '@')
	if at <= 0 || at == len(login)-1 || strings.ContainsAny(login, " \t\r\n,") || len(login) > 320 {
		return fmt.Errorf("%q is no email", strings.TrimSpace(login))
	}
	for _, r := range login {
		switch {
		case unicode.IsControl(r):
			return fmt.Errorf("%q holds a control character", login)
		case unicode.Is(unicode.Bidi_Control, r):
			return fmt.Errorf("%q holds a bidi control", login)
		}
	}
	if strings.TrimSpace(login) != login {
		return fmt.Errorf("%q has space around it", login)
	}
	if strings.ToLower(login) != login {
		return fmt.Errorf("%q is not lowercase, so it names nobody who could sign in", login)
	}
	return nil
}
