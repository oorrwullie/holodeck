package docker

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/oorrwullie/holodeck/internal/runtime"
)

// startExecInput opens a fresh connection to the same administrator-configured
// local socket. HTTP upgrade is needed for full-duplex stdin and an explicit
// write-half close (EOF) without closing the output stream. No remote dialer is
// exposed to callers. No stdin is persisted by this adapter.
func (b *Backend) startExecInput(ctx context.Context, id string, limit int, input []byte) (runtime.ExecutionResult, error) {
	if b.dial == nil || !backendPattern.MatchString(id) || len(input) > runtime.MaxInputBytes || len(input) == 0 {
		return runtime.ExecutionResult{}, runtime.ErrUnavailable
	}
	// Never allow an unbounded raw stream even if called outside the supervisor.
	deadline, ok := ctx.Deadline()
	if !ok {
		return runtime.ExecutionResult{}, runtime.ErrUnavailable
	}
	conn, err := b.dial(ctx)
	if err != nil {
		return runtime.ExecutionResult{}, runtime.ErrUnavailable
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if err = conn.SetDeadline(deadline); err != nil {
		return runtime.ExecutionResult{}, runtime.ErrUnavailable
	}
	half, ok := conn.(interface{ CloseWrite() error })
	if !ok {
		return runtime.ExecutionResult{}, runtime.ErrUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://docker"+api+"/exec/"+id+"/start", strings.NewReader(`{"Detach":false,"Tty":false}`))
	if err != nil {
		return runtime.ExecutionResult{}, runtime.ErrUnavailable
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "tcp")
	if err = req.Write(conn); err != nil {
		return runtime.ExecutionResult{}, runtime.ErrUnavailable
	}
	// Bound response headers independently of unbounded stream length.
	limited := &io.LimitedReader{R: conn, N: 64 << 10}
	reader := bufio.NewReader(limited)
	res, err := http.ReadResponse(reader, req)
	if err != nil || res.StatusCode != http.StatusSwitchingProtocols || !strings.EqualFold(res.Header.Get("Upgrade"), "tcp") {
		return runtime.ExecutionResult{}, runtime.ErrUnavailable
	}
	limited.N = 1 << 62
	// The writer and reader must progress independently: a program may emit
	// output before reading stdin. Half close gives it EOF without losing output.
	sent := make(chan error, 1)
	go func() {
		_, e := io.Copy(conn, bytes.NewReader(input))
		if e == nil {
			e = half.CloseWrite()
		}
		if e != nil {
			conn.Close()
		}
		sent <- e
	}()
	result, err := readFrames(reader, limit)
	if err != nil {
		conn.Close()
	}
	// A remote peer that closed its output but never consumed input must not
	// strand the goroutine. Its remaining time is bounded by the original deadline.
	if e := <-sent; e != nil || err != nil {
		return result, runtime.ErrUnavailable
	}
	return result, nil
}

// Keep the raw connection contract explicit. The real dialer returns *net.UnixConn.
var _ interface{ CloseWrite() error } = (*net.UnixConn)(nil)
