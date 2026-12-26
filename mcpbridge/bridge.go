// Package mcpbridge translates MCP tools into the existing authenticated
// Holodeck client contract. It holds no runtime authority or host filesystem API.
package mcpbridge

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	v1 "github.com/oorrwullie/holodeck/api/holodeck/v1"
	"github.com/oorrwullie/holodeck/checkpoint"
	"github.com/oorrwullie/holodeck/client"
	"github.com/oorrwullie/holodeck/transfer"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const MaxMessage = 1 << 20
const MaxInFlight = 8
const CallBudget = 45 * time.Second

type Authority interface {
	API() v1.HolodeckServiceClient
	Submit(context.Context, client.Request) (*v1.Sandbox, *v1.Operation, error)
	OpenWorkspace(context.Context, string, string) (*v1.Sandbox, error)
	RunWorkspace(context.Context, string, uint64, string, []string, []byte) (*v1.Operation, error)
	Upload(context.Context, client.Transfer, string, []byte, bool) (transfer.File, error)
	DownloadBounded(context.Context, client.Transfer, string, int) (transfer.File, []byte, error)
	List(context.Context, client.Transfer, string) ([]transfer.Entry, error)
}
type result map[string]any
type bridge struct {
	authority Authority
	gate      chan struct{}
}

var idPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

func validID(id string) bool { return idPattern.MatchString(id) }
func validJob(id string) bool {
	return len(id) > 0 && len(id) <= 512 && utf8.ValidString(id) && !strings.ContainsRune(id, 0)
}
func validResource(id string, generation uint64) bool { return validID(id) && generation == 1 }
func decodeInput(data string) ([]byte, error) {
	if len(data) > base64.StdEncoding.EncodedLen(client.MaxInputBytes) {
		return nil, client.ErrInvalid
	}
	decoded, e := base64.StdEncoding.Strict().DecodeString(data)
	if e != nil || len(decoded) > client.MaxInputBytes || base64.StdEncoding.EncodeToString(decoded) != data {
		return nil, client.ErrInvalid
	}
	return decoded, nil
}
func blob(data []byte) result {
	if utf8.Valid(data) && !bytes.ContainsRune(data, 0) {
		return result{"encoding": "utf8", "data": string(data), "bytes": len(data)}
	}
	return result{"encoding": "base64", "data": base64.StdEncoding.EncodeToString(data), "bytes": len(data)}
}
func sandbox(s *v1.Sandbox) (result, error) {
	if s == nil || !validResource(s.Id, s.Generation) || s.Capability == "" || s.ProfileId == "" || s.Workspace != (s.ExpiresUnix > 0) {
		return nil, client.ErrProtocol
	}
	switch s.State {
	case v1.SandboxState_SANDBOX_STATE_PROVISIONING, v1.SandboxState_SANDBOX_STATE_READY, v1.SandboxState_SANDBOX_STATE_RETIRING, v1.SandboxState_SANDBOX_STATE_RETIRED, v1.SandboxState_SANDBOX_STATE_QUARANTINED, v1.SandboxState_SANDBOX_STATE_EXECUTING:
	default:
		return nil, client.ErrProtocol
	}
	return result{"sandbox_id": s.Id, "generation": s.Generation, "capability": s.Capability, "profile_id": s.ProfileId, "state": s.State.String(), "workspace": s.Workspace, "expires_unix": s.ExpiresUnix}, nil
}
func operation(o *v1.Operation, includeOutput bool) (result, error) {
	if o == nil || !validID(o.Id) || !validResource(o.SandboxId, o.Generation) || len(o.Stdout)+len(o.Stderr) > transfer.ReadChunk {
		return nil, client.ErrProtocol
	}
	switch o.State {
	case v1.OperationState_OPERATION_STATE_ACCEPTED, v1.OperationState_OPERATION_STATE_RUNNING, v1.OperationState_OPERATION_STATE_SUCCEEDED, v1.OperationState_OPERATION_STATE_FAILED, v1.OperationState_OPERATION_STATE_CANCELLED, v1.OperationState_OPERATION_STATE_TIMED_OUT, v1.OperationState_OPERATION_STATE_UNCERTAIN:
	default:
		return nil, client.ErrProtocol
	}
	r := result{"operation_id": o.Id, "sandbox_id": o.SandboxId, "generation": o.Generation, "state": o.State.String(), "terminal": client.Terminal(o.State), "output_truncated": o.OutputTruncated}
	if o.ExitCode != nil {
		r["exit_code"] = *o.ExitCode
	}
	if includeOutput {
		r["stdout"] = blob(o.Stdout)
		r["stderr"] = blob(o.Stderr)
	}
	return r, nil
}
func safeError(err error) string {
	switch {
	case errors.Is(err, client.ErrInvalid), errors.Is(err, transfer.ErrInvalid):
		return "Invalid arguments or requested file exceeds the tool limit."
	case errors.Is(err, client.ErrProtocol):
		return "Invalid upstream response; preserve the original identity and reconcile."
	case errors.Is(err, client.ErrUnavailable):
		return "Capability unavailable or not granted."
	case errors.Is(err, transfer.ErrIntegrity), errors.Is(err, checkpoint.ErrIdentity):
		return "File or checkpoint integrity mismatch; do not use partial output."
	case errors.Is(err, checkpoint.ErrIncomplete):
		return "Checkpoint evidence incomplete or uncertain; poll the original ticket and verify again."
	case errors.Is(err, client.ErrTransferFailed):
		return "A transfer step failed or is uncertain; inspect the workspace and retry only the identical job when appropriate."
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "Request interrupted; accepted work may continue. Retry the identical request or poll the original operation."
	}
	switch status.Code(err) {
	case codes.PermissionDenied, codes.Unauthenticated:
		return "Access denied."
	case codes.AlreadyExists:
		return "Identity conflicts with a prior request; do not change the arguments of an existing job."
	case codes.InvalidArgument:
		return "Invalid arguments."
	case codes.FailedPrecondition:
		return "Sandbox unavailable for this operation."
	case codes.ResourceExhausted:
		return "Holodeck capacity exhausted."
	case codes.Unimplemented:
		return "Capability disabled."
	case codes.Unavailable, codes.DeadlineExceeded, codes.Canceled:
		return "Upstream outcome unavailable; retry the identical request, not a new identity."
	default:
		return "Holodeck request failed; preserve the original identity if an outcome is uncertain."
	}
}
func fail(r result, err error) (*mcp.CallToolResult, any, error) {
	if r == nil {
		r = result{}
	}
	r["error"] = safeError(err)
	raw, _ := json.Marshal(r)
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}, nil, nil
}
func strict[T any](arg json.RawMessage) (T, error) {
	var out T
	if len(arg) == 0 {
		arg = []byte("{}")
	}
	arg = bytes.TrimSpace(arg)
	if len(arg) == 0 || arg[0] != '{' || len(arg) > MaxMessage {
		return out, client.ErrInvalid
	}
	// Reject duplicate keys before decoding: the typed schema alone may normalize
	// JSON. The raw arguments remain the canonical input to this adapter.
	d := json.NewDecoder(bytes.NewReader(arg))
	if e := uniqueJSON(d, 0); e != nil {
		return out, client.ErrInvalid
	}
	if _, e := d.Token(); e != io.EOF {
		return out, client.ErrInvalid
	}
	d = json.NewDecoder(bytes.NewReader(arg))
	d.DisallowUnknownFields()
	if e := d.Decode(&out); e != nil {
		return out, client.ErrInvalid
	}
	if e := d.Decode(new(any)); e != io.EOF {
		return out, client.ErrInvalid
	}
	return out, nil
}
func uniqueJSON(d *json.Decoder, depth int) error {
	if depth > 16 {
		return client.ErrInvalid
	}
	token, e := d.Token()
	if e != nil {
		return e
	}
	switch token {
	case json.Delim('{'):
		seen := map[string]bool{}
		for d.More() {
			k, e := d.Token()
			if e != nil {
				return e
			}
			name, ok := k.(string)
			if !ok || seen[strings.ToLower(name)] {
				return client.ErrInvalid
			}
			seen[strings.ToLower(name)] = true
			if e = uniqueJSON(d, depth+1); e != nil {
				return e
			}
		}
		_, e = d.Token()
		return e
	case json.Delim('['):
		for d.More() {
			if e = uniqueJSON(d, depth+1); e != nil {
				return e
			}
		}
		_, e = d.Token()
		return e
	default:
		return nil
	}
}
func register[T any](s *mcp.Server, b *bridge, name, description string, readOnly bool, f func(context.Context, T) (result, error)) {
	closed := false
	destructive := !readOnly
	tool := &mcp.Tool{Name: name, Description: description, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: readOnly, DestructiveHint: &destructive, OpenWorldHint: &closed, IdempotentHint: true}}
	mcp.AddTool(s, tool, func(ctx context.Context, req *mcp.CallToolRequest, _ T) (*mcp.CallToolResult, any, error) {
		a, e := strict[T](req.Params.Arguments)
		if e != nil {
			return fail(nil, e)
		}
		select {
		case b.gate <- struct{}{}:
			defer func() { <-b.gate }()
		default:
			return fail(nil, status.Error(codes.ResourceExhausted, "busy"))
		}
		ctx, cancel := context.WithTimeout(ctx, CallBudget)
		defer cancel()
		r, e := f(ctx, a)
		if e != nil {
			return fail(r, e)
		}
		// Structured result and text fallback for clients without structured support.
		return nil, r, nil
	})
}
func (b *bridge) run(ctx context.Context, a Work, argv []string, data []byte) (result, error) {
	if !validResource(a.SandboxID, a.Generation) || !validJob(a.StepID) {
		return nil, client.ErrInvalid
	}
	o, e := b.authority.RunWorkspace(ctx, a.SandboxID, a.Generation, a.StepID, argv, data)
	if e != nil {
		return nil, e
	}
	if o == nil || o.SandboxId != a.SandboxID || o.Generation != a.Generation {
		return nil, client.ErrProtocol
	}
	return operation(o, false)
}
func transferRequest(id string, generation uint64, job string) (client.Transfer, error) {
	t := client.Transfer{SandboxID: id, Generation: generation, JobID: job}
	if !validResource(id, generation) || !validJob(job) {
		return t, client.ErrInvalid
	}
	return t, nil
}
func transferKey(kind, id, job string) string {
	return transfer.Digest([]byte(kind + "\x00" + id + "\x00" + job))
}
func invalid() (result, error) { return nil, client.ErrInvalid }
func (b *bridge) capture(ctx context.Context, a Capture) (result, error) {
	if !transfer.ValidPath(a.Repository) || !transfer.ValidPath(a.Destination) || !validGitID(a.Commit) || !validGitID(a.Tree) || len(a.Commit) != len(a.Tree) {
		return invalid()
	}
	token := transferKey("capture", a.SandboxID, a.StepID)
	return b.run(ctx, a.Work, []string{transfer.Command, "capture", token, a.Repository, a.Commit, a.Tree, a.Destination}, nil)
}
func validGitID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}
