package dispatchcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/clikit"
)

const defaultDispatchURL = "http://localhost:8766"
const credentialLimit = 64 << 10

type dispatchSettingsFile struct {
	Enabled   *bool   `json:"enabled"`
	ServerURL string  `json:"serverUrl"`
	Token     *string `json:"token"`
	path      string
}

type dispatchSettings struct {
	baseURL          string
	chosen, checkout dispatchSettingsFile
}

func (f *runtimeFrame) dispatchConfig() (dispatchSettings, error) {
	f.configOnce.Do(func() { f.config, f.configErr = f.readDispatchConfig() })
	return f.config, f.configErr
}

func (f *runtimeFrame) readDispatchConfig() (dispatchSettings, error) {
	var config dispatchSettings
	path, err := f.dispatchConfigPath()
	if err != nil {
		return config, err
	}
	config.chosen, err = readDispatchSettingsFile(path)
	if err != nil {
		return config, err
	}
	address := f.setting("DISPATCH_URL")
	if address == "" || f.setting("DISPATCH_BROKER_TOKEN_FILE") != "" || f.setting("DISPATCH_BROKER_DPOP_KEY_FILE") != "" {
		cwd, err := os.Getwd()
		if err != nil {
			return config, credentialSetting("The current directory could not be read to find .envoy/envoy.json.")
		}
		checkoutPath := filepath.Join(cwd, ".envoy", "envoy.json")
		if checkoutPath != path {
			config.checkout, err = readDispatchSettingsFile(checkoutPath)
			if err != nil {
				return config, err
			}
		}
	}
	for i, file := range [...]dispatchSettingsFile{config.chosen, config.checkout} {
		if (i == 0 || address == "") && file.Enabled != nil && !*file.Enabled {
			return config, clikit.Failure(clikit.Problem{Code: "DISPATCH_OFF", Detail: file.path + " sets dispatch.enabled to false."})
		}
	}
	brokerOnly := f.brokerOnly()
	if address == "" && !brokerOnly {
		address = config.checkout.ServerURL
	}
	if address == "" {
		address = config.chosen.ServerURL
	}
	if address == "" && (config.chosen.Enabled != nil || config.checkout.Enabled != nil || brokerOnly && config.checkout.ServerURL != "") {
		address = defaultDispatchURL
	}
	if address == "" {
		return config, clikit.Failure(clikit.Problem{Code: "DISPATCH_OFF", Detail: "Set DISPATCH_URL or configure dispatch.serverUrl in envoy.json."})
	}
	config.baseURL, err = checkedAddress(address)
	if err == nil && f.setting("DISPATCH_PUBLIC_URL") != "" {
		if _, publicErr := checkedAddress(f.setting("DISPATCH_PUBLIC_URL")); publicErr != nil {
			return config, credentialSetting("DISPATCH_PUBLIC_URL must be an HTTP or HTTPS address without credentials, a query or a fragment.")
		}
	}
	return config, err
}

func (f *runtimeFrame) setting(name string) string { return strings.TrimSpace(f.Getenv(name)) }

func (f *runtimeFrame) dispatchConfigPath() (string, error) {
	type settingPath struct{ name, suffix string }
	var choices []settingPath
	handed := settingPath{"ENVOY_CONFIG_FILE", ""}
	host := terminalHost(f.Getenv, agentsession.ProcessAncestry)
	handedFirst := host == "" || f.setting("DISPATCH_HOST") != ""
	if handedFirst {
		choices = append(choices, handed)
	}
	if host == "" || host == "omp" {
		if profile := f.setting("OMP_PROFILE"); profile != "" && profile != "default" {
			choices = append(choices, settingPath{"PI_CODING_AGENT_DIR", "envoy.json"})
		}
	}
	if host == "claude" {
		choices = append(choices, settingPath{"CLAUDE_CONFIG_DIR", "envoy.json"})
	}
	if !handedFirst {
		choices = append(choices, handed)
	}
	choices = append(choices, settingPath{"XDG_CONFIG_HOME", "legion/envoy.json"}, settingPath{"HOME", ".config/legion/envoy.json"})
	for _, choice := range choices {
		if path := f.setting(choice.name); path != "" {
			if !filepath.IsAbs(path) {
				return "", credentialSetting(choice.name + " must name an absolute path.")
			}
			return filepath.Join(path, choice.suffix), nil
		}
	}
	return "", nil
}

func readDispatchSettingsFile(path string) (dispatchSettingsFile, error) {
	var file struct {
		Dispatch dispatchSettingsFile `json:"dispatch"`
	}
	if path == "" {
		return file.Dispatch, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return file.Dispatch, nil
	}
	if err != nil {
		return file.Dispatch, credentialSetting(path + " could not be read.")
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return dispatchSettingsFile{}, credentialSetting(path + " must contain JSON with a valid dispatch section.")
	}
	file.Dispatch.path = path
	file.Dispatch.ServerURL = strings.TrimSpace(file.Dispatch.ServerURL)
	if file.Dispatch.ServerURL != "" {
		if _, err := checkedAddress(file.Dispatch.ServerURL); err != nil {
			return dispatchSettingsFile{}, credentialSetting(path + " sets dispatch.serverUrl to an invalid HTTP or HTTPS address.")
		}
	}
	return file.Dispatch, nil
}

func (f *runtimeFrame) bearer(ctx context.Context, config dispatchSettings) (string, error) {
	file := config.chosen
	if config.checkout.ServerURL != "" {
		file = config.checkout
		if file.Token == nil {
			return "", credentialSetting(file.path + " sets dispatch.serverUrl and must also set dispatch.token.")
		}
	} else {
		if path := f.setting("DISPATCH_TOKEN_FILE"); path != "" {
			return readBearerFile(path)
		}
		if token := f.setting("DISPATCH_TOKEN"); token != "" {
			return validatedToken("DISPATCH_TOKEN", token)
		}
		if config.checkout.Token != nil {
			return "", credentialSetting(config.checkout.path + " sets dispatch.token and must also set dispatch.serverUrl.")
		}
	}
	if file.Token == nil {
		return "", nil
	}
	paired := file.ServerURL
	if paired == "" {
		paired = defaultDispatchURL
	}
	if named, forOrigin := dispatchOrigin(config.baseURL), dispatchOrigin(paired); named != forOrigin {
		return "", credentialSetting(fmt.Sprintf("%s names Dispatch at %s, and its token is for %s. Set DISPATCH_TOKEN or DISPATCH_TOKEN_FILE for %s.", file.path, named, forOrigin, named))
	}
	token, command := strings.CutPrefix(*file.Token, "!")
	if command {
		if file.path == config.checkout.path {
			return "", credentialSetting(file.path + " cannot run a command for dispatch.token.")
		}
		return f.bearerCommand(ctx, token, file.path)
	}
	return validatedToken("dispatch.token in "+file.path, strings.TrimSpace(token))
}

func readBearerFile(path string) (string, error) {
	const setting = "DISPATCH_TOKEN_FILE"
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", credentialSetting(setting + " names a file that could not be read.")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", credentialSetting(setting + " must name a regular file.")
	}
	data, err := io.ReadAll(io.LimitReader(file, credentialLimit+1))
	if err != nil || len(data) > credentialLimit {
		return "", credentialSetting(setting + " must name a readable file of at most 65536 bytes.")
	}
	return validatedToken(setting, strings.TrimSpace(string(data)))
}

type credentialOutput struct{ text strings.Builder }

func (out *credentialOutput) Write(p []byte) (int, error) {
	if len(p) > credentialLimit-out.text.Len() {
		return 0, errors.New("credential command exceeded its output limit")
	}
	return out.text.Write(p)
}

func (f *runtimeFrame) bearerCommand(ctx context.Context, script, path string) (string, error) {
	ctx, cancel := withClockTimeout(ctx, f.clock, 10*time.Second)
	defer cancel()
	var out credentialOutput
	command := exec.CommandContext(ctx, "/bin/sh", "-c", script)
	command.Dir = filepath.Dir(path)
	command.Stdout = &out
	command.WaitDelay = time.Second
	if err := command.Run(); err != nil {
		return "", credentialSetting("The dispatch.token command in " + path + " did not return a token.")
	}
	return validatedToken("dispatch.token in "+path, strings.TrimSpace(out.text.String()))
}

func validatedToken(setting, value string) (string, error) {
	if value == "" || strings.ContainsFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return "", credentialSetting(setting + " must hold a nonempty token without whitespace or control characters.")
	}
	return value, nil
}

func dispatchOrigin(address string) string {
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return ""
	}
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if port == "80" && u.Scheme == "http" || port == "443" && u.Scheme == "https" {
		port = ""
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return u.Scheme + "://" + host
}

func credentialSetting(detail string) error {
	return clikit.Failure(clikit.Problem{Code: "INVALID_DISPATCH_CREDENTIAL", Detail: detail})
}
