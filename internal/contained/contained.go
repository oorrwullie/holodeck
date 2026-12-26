// Package contained checks for obvious accidental host invocations.
package contained

import (
	"net"
	"os"
	"strings"
)

// Refuse obvious accidental host invocations. These checks are not a substitute
// for the supervisor's independent runtime/container acceptance.
func Check() bool {
	if os.Geteuid() != 10001 || os.Getegid() != 10001 {
		return false
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return false
	}
	nn, sec, caps := false, false, false
	for _, line := range strings.Split(string(status), "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch k {
		case "NoNewPrivs":
			nn = v == "1"
		case "Seccomp":
			sec = v == "2"
		case "CapEff":
			caps = v != "" && strings.Trim(v, "0") == ""
		}
	}
	if !nn || !sec || !caps {
		return false
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return false
	}
	for _, i := range ifaces {
		if i.Flags&net.FlagLoopback == 0 {
			return false
		}
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(mounts), "\n") {
		f := strings.Fields(line)
		if len(f) > 5 && f[4] == "/" {
			for _, p := range strings.Split(f[5], ",") {
				if p == "ro" {
					return true
				}
			}
		}
	}
	return false
}
