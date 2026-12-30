package store

import "strings"

func setsApplicationName(params map[string]string, name string) bool {
	for key, value := range params {
		if strings.EqualFold(key, "application_name") && value == name {
			return true
		}
	}
	for _, setting := range optionsSettings(params["options"]) {
		key, value, _ := strings.Cut(setting, "=")
		if strings.EqualFold(strings.ReplaceAll(key, "-", "_"), "application_name") && value == name {
			return true
		}
	}
	return false
}

const postgresSwitches = "B:bC:c:D:d:EeFf:h:ijk:lN:nOPp:r:S:sTt:v:W:-:"

func optionsSettings(options string) []string {
	args := splitOptions(options)
	var settings []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if len(arg) < 2 || arg[0] != '-' {
			continue
		}
		for j := 1; j < len(arg); j++ {
			flag := arg[j]
			at := strings.IndexByte(postgresSwitches, flag)
			switch {
			case flag == ':' || at < 0:
				return settings
			case !strings.HasPrefix(postgresSwitches[at+1:], ":"):
				continue
			}
			value := arg[j+1:]
			if value == "" {
				if i++; i == len(args) {
					return settings
				}
				value = args[i]
			}
			if flag == 'c' || flag == '-' {
				settings = append(settings, value)
			}
			break
		}
	}
	return settings
}

func splitOptions(options string) []string {
	var args []string
	var arg strings.Builder
	started, escaped := false, false
	for i := range len(options) {
		c := options[i]
		switch {
		case escaped:
			arg.WriteByte(c)
			escaped = false
		case strings.IndexByte(" \t\n\v\f\r", c) >= 0:
			if started {
				args = append(args, arg.String())
				arg.Reset()
				started = false
			}
		case c == '\\':
			escaped, started = true, true
		default:
			arg.WriteByte(c)
			started = true
		}
	}
	if started {
		args = append(args, arg.String())
	}
	return args
}
