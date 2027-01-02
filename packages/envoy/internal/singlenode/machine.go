package singlenode

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

type users map[string]int

func (u users) add(value string) error {
	service, number, _ := strings.Cut(value, ":")
	id, err := strconv.ParseUint(number, 10, 31)
	if service == "" || err != nil {
		return fmt.Errorf("%q is not <service>:<number>", value)
	}
	if id == 0 {
		return fmt.Errorf("%s has the number of root", service)
	}
	if _, twice := u[service]; twice {
		return fmt.Errorf("%s has two numbers", service)
	}
	for other, taken := range u {
		if taken == int(id) {
			return fmt.Errorf("%s and %s have one number, %d", other, service, id)
		}
	}
	u[service] = int(id)
	return nil
}

func (u users) free(passwd string) error {
	content, err := os.ReadFile(passwd)
	if err != nil {
		return err
	}
	for line := range strings.Lines(string(content)) {
		fields := strings.Split(line, ":")
		if len(fields) < 3 {
			continue
		}
		for service, id := range u {
			if fields[2] == strconv.Itoa(id) {
				return fmt.Errorf("the user %s of this machine has the number %d, which the service %s of this setup runs under, so that user could read what belongs to the service: give the user another number (usermod --uid)", fields[0], id, service)
			}
		}
	}
	return nil
}

func fixedRelease(tag string) error {
	if tag != "latest" {
		return nil
	}
	return errors.New("ENVOY_IMAGE_TAG=latest names another release after each new one, and then the listener no longer fits the rest of this setup: in .env, write the release that you checked out, such as ENVOY_IMAGE_TAG=105.0.0 for the tag legion-envoy-v105.0.0")
}
