// Command holodeck-probe is an original, dependency-free host acceptance
// fixture. It does not execute arbitrary caller code or access external hosts.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const maxInput = 512 << 10

type evidence struct {
	UID, GID                                                                                           int
	NoNewPrivs, Seccomp, NoCapabilities, LoopbackOnly, RootReadOnly, WorkspaceWritable, NoDockerSocket bool
	WorkspaceExecutable, TmpNoExec bool
	CPU, Memory, Swap, PIDs                                                                            string
	InputSHA256                                                                                        string
	InputBytes                                                                                         int
}

func read(path string) string {
	b, e := os.ReadFile(path)
	if e != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
func check(input io.Reader) (evidence, error) {
	e := evidence{UID: os.Geteuid(), GID: os.Getegid()}
	data, err := io.ReadAll(io.LimitReader(input, maxInput+1))
	if err != nil || len(data) > maxInput {
		return e, errors.New("input exceeds probe limit")
	}
	sum := sha256.Sum256(data)
	e.InputSHA256 = hex.EncodeToString(sum[:])
	e.InputBytes = len(data)
	for _, line := range strings.Split(read("/proc/self/status"), "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch k {
		case "NoNewPrivs":
			e.NoNewPrivs = v == "1"
		case "Seccomp":
			e.Seccomp = v == "2"
		case "CapEff":
			e.NoCapabilities = v != "" && strings.Trim(v, "0") == ""
		}
	}
	interfaces, err := net.Interfaces()
	e.LoopbackOnly = err == nil
	for _, i := range interfaces {
		if i.Flags&net.FlagLoopback == 0 {
			e.LoopbackOnly = false
		}
	}
	for _, line := range strings.Split(read("/proc/self/mountinfo"), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 5 {
			options := "," + fields[5] + ","
			switch fields[4] {
			case "/workspace":
				e.WorkspaceExecutable = !strings.Contains(options, ",noexec,")
			case "/tmp":
				e.TmpNoExec = strings.Contains(options, ",noexec,")
			}
		}
		if len(fields) > 5 && fields[4] == "/" {
			for _, opt := range strings.Split(fields[5], ",") {
				if opt == "ro" {
					e.RootReadOnly = true
				}
			}
		}
	}
	f, err := os.CreateTemp("/workspace", "probe-")
	if err == nil {
		e.WorkspaceWritable = f.Close() == nil
		os.Remove(f.Name())
	}
	e.NoDockerSocket = true
	for _, p := range []string{"/var/run/docker.sock", "/run/docker.sock", "/run/user/1001/docker.sock"} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			e.NoDockerSocket = false
		}
	}
	e.CPU = read("/sys/fs/cgroup/cpu.max")
	e.Memory = read("/sys/fs/cgroup/memory.max")
	e.Swap = read("/sys/fs/cgroup/memory.swap.max")
	e.PIDs = read("/sys/fs/cgroup/pids.max")
	return e, nil
}
func run(args []string, in io.Reader, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("expected check, flood, fail or sleep")
	}
	switch args[0] {
	case "check":
		e, err := check(in)
		if err != nil {
			return err
		}
		if err = json.NewEncoder(out).Encode(e); err != nil {
			return err
		}
		if e.UID != 10001 || e.GID != 10001 || !e.NoNewPrivs || !e.Seccomp || !e.NoCapabilities || !e.LoopbackOnly || !e.RootReadOnly || !e.WorkspaceWritable || !e.WorkspaceExecutable || !e.TmpNoExec || !e.NoDockerSocket {
			return errors.New("isolation checks failed")
		}
		for _, value := range []string{e.CPU, e.Memory, e.PIDs} {
			if value == "" || strings.Contains(value, "max") {
				return errors.New("missing bounded cgroup controls")
			}
		}
		if e.Swap != "0" {
			return errors.New("swap not disabled")
		}
		return nil
	case "workspace-write":
		data, e := io.ReadAll(io.LimitReader(in, 4097))
		if e != nil || len(data) > 4096 {
			return errors.New("workspace probe input invalid")
		}
		f, e := os.OpenFile("/workspace/probe-data", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return e
		}
		if _, e = f.Write(data); e != nil {
			f.Close()
			return e
		}
		return f.Close()
	case "workspace-read":
		f, e := os.Open("/workspace/probe-data")
		if e != nil {
			return e
		}
		defer f.Close()
		data, e := io.ReadAll(io.LimitReader(f, 4097))
		if e != nil || len(data) > 4096 {
			return errors.New("workspace probe data invalid")
		}
		_, e = out.Write(data)
		return e
	case "flood":
		_, err := io.WriteString(out, strings.Repeat("x", 128<<10))
		return err
	case "fail":
		return errors.New("expected probe failure")
	case "sleep":
		for {
			time.Sleep(time.Hour)
		}
	default:
		return errors.New("invalid probe operation")
	}
}
func main() {
	// The scratch test image provides this same static binary as PID 1's
	// /bin/sleep. It has no shell, package manager, or other executable tools.
	if filepath.Base(os.Args[0]) == "sleep" && len(os.Args) == 2 {
		if os.Args[1] == "infinity" {
			for {
				time.Sleep(time.Hour)
			}
		}
		if seconds, e := strconv.Atoi(os.Args[1]); e == nil && seconds > 0 && seconds <= 86400 {
			time.Sleep(time.Duration(seconds) * time.Second)
			return
		}
		os.Exit(1)
	}
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
