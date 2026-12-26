package docker

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/oorrwullie/holodeck/internal/runtime"
)

type execConfig struct {
	Cmd                                                      []string
	User, WorkingDir                                         string
	AttachStdout, AttachStderr, AttachStdin, Tty, Privileged bool
}
type execInfo struct {
	ID          string `json:"ID"`
	ContainerID string
	Running     bool
	ExitCode    *int32
}

func (b *Backend) execInspect(ctx context.Context, id, container string) (execInfo, error) {
	var info execInfo
	if !backendPattern.MatchString(id) {
		return info, runtime.ErrOwnershipMismatch
	}
	if err := b.call(ctx, http.MethodGet, "/exec/"+id+"/json", nil, &info); err != nil {
		return info, err
	}
	if info.ID != id || info.ContainerID != container {
		return info, runtime.ErrOwnershipMismatch
	}
	return info, nil
}
func (b *Backend) Execute(ctx context.Context, i runtime.Intent, obs runtime.Observation, argv []string, stdin []byte) (runtime.ExecutionResult, error) {
	if len(stdin) > runtime.MaxInputBytes {
		return runtime.ExecutionResult{}, runtime.ErrProfileMismatch
	}
	if err := runtime.Verify(i, obs); err != nil {
		return runtime.ExecutionResult{}, err
	}
	if !backendPattern.MatchString(obs.BackendID) {
		return runtime.ExecutionResult{}, runtime.ErrOwnershipMismatch
	}
	current, err := b.Inspect(ctx, i, obs.BackendID)
	if err != nil {
		return runtime.ExecutionResult{}, err
	}
	if !current.Ready || current.BackendID != obs.BackendID || (i.Profile.WorkspaceTTLSeconds != 0 && (obs.RunEpoch == "" || current.RunEpoch != obs.RunEpoch)) {
		return runtime.ExecutionResult{}, runtime.ErrIsolationUnverified
	}
	var created struct {
		ID string `json:"Id"`
	}
	config := execConfig{Cmd: argv, User: "10001:10001", WorkingDir: "/workspace", AttachStdout: true, AttachStderr: true, AttachStdin: len(stdin) > 0}
	if err = b.call(ctx, http.MethodPost, "/containers/"+obs.BackendID+"/exec", config, &created); err != nil {
		return runtime.ExecutionResult{}, err
	}
	info, err := b.execInspect(ctx, created.ID, obs.BackendID)
	if err != nil {
		return runtime.ExecutionResult{}, err
	}
	if info.Running || info.ExitCode != nil {
		return runtime.ExecutionResult{}, runtime.ErrIsolationUnverified
	}
	// Verify the actual container again before starting the exec. The exec ID
	// is allocated by Docker, validated and bound to that immutable container ID.
	current, err = b.Inspect(ctx, i, obs.BackendID)
	if err != nil {
		return runtime.ExecutionResult{}, err
	}
	if !current.Ready || current.BackendID != obs.BackendID || (i.Profile.WorkspaceTTLSeconds != 0 && (obs.RunEpoch == "" || current.RunEpoch != obs.RunEpoch)) {
		return runtime.ExecutionResult{}, runtime.ErrIsolationUnverified
	}
	var result runtime.ExecutionResult
	if len(stdin) > 0 {
		result, err = b.startExecInput(ctx, created.ID, int(i.Profile.MaxOutputBytes), stdin)
	} else {
		result, err = b.startExec(ctx, created.ID, int(i.Profile.MaxOutputBytes))
	}
	if err != nil {
		return result, err
	}
	info, err = b.execInspect(ctx, created.ID, obs.BackendID)
	if err != nil {
		return result, err
	}
	if info.Running || info.ExitCode == nil {
		return result, runtime.ErrUnavailable
	}
	result.ExitCode = *info.ExitCode
	return result, nil
}
func (b *Backend) startExec(ctx context.Context, id string, limit int) (runtime.ExecutionResult, error) {
	data, _ := json.Marshal(struct{ Detach, Tty bool }{})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://docker"+api+"/exec/"+id+"/start", bytes.NewReader(data))
	if err != nil {
		return runtime.ExecutionResult{}, runtime.ErrUnavailable
	}
	req.Header.Set("Content-Type", "application/json")
	// A command can take longer than the short control-plane HTTP timeout.
	// The supervisor supplies the fixed profile deadline; no caller timeout input.
	client := *b.client
	client.Timeout = 0
	res, err := client.Do(req)
	if err != nil {
		return runtime.ExecutionResult{}, runtime.ErrUnavailable
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return runtime.ExecutionResult{}, runtime.ErrUnavailable
	}
	return readFrames(res.Body, limit)
}

// Docker non-TTY attach uses an eight-byte header followed by a frame body.
// Consume the full stream without trusting frame lengths for allocation.
func readFrames(in io.Reader, limit int) (runtime.ExecutionResult, error) {
	var result runtime.ExecutionResult
	if limit <= 0 || limit > 65536 {
		return result, runtime.ErrProfileMismatch
	}
	var header [8]byte
	var buf [4096]byte
	for {
		_, err := io.ReadFull(in, header[:])
		if errors.Is(err, io.EOF) {
			return result, nil
		}
		if err != nil {
			return result, runtime.ErrUnavailable
		}
		if (header[0] != 1 && header[0] != 2) || header[1] != 0 || header[2] != 0 || header[3] != 0 {
			return result, runtime.ErrUnavailable
		}
		remaining := int64(binary.BigEndian.Uint32(header[4:]))
		for remaining > 0 {
			n := int(min(remaining, int64(len(buf))))
			if _, err = io.ReadFull(in, buf[:n]); err != nil {
				return result, runtime.ErrUnavailable
			}
			keep := min(n, limit-len(result.Stdout)-len(result.Stderr))
			if keep < n {
				result.Truncated = true
			}
			if header[0] == 1 {
				result.Stdout = append(result.Stdout, buf[:keep]...)
			} else {
				result.Stderr = append(result.Stderr, buf[:keep]...)
			}
			remaining -= int64(n)
		}
	}
}

var _ runtime.Executor = (*Backend)(nil)
