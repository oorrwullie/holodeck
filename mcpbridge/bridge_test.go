package mcpbridge

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	v1 "github.com/oorrwullie/holodeck/api/holodeck/v1"
	"github.com/oorrwullie/holodeck/client"
	"github.com/oorrwullie/holodeck/transfer"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const sid = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
const oid = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

type fakeRPC struct {
	v1.HolodeckServiceClient
	denied bool
}

func (f *fakeRPC) GetCapabilities(context.Context, *v1.GetCapabilitiesRequest, ...grpc.CallOption) (*v1.GetCapabilitiesResponse, error) {
	if f.denied {
		return nil, status.Error(codes.PermissionDenied, "private host information")
	}
	return &v1.GetCapabilitiesResponse{LifecycleReady: true, ExecutionReady: true, WorkspaceReady: true, Capabilities: []*v1.Capability{{Name: "go-workspace", ProfileId: "fixed", Workspace: true}}}, nil
}
func workspace() *v1.Sandbox {
	return &v1.Sandbox{Id: sid, Generation: 1, Capability: "go-workspace", ProfileId: "fixed", Workspace: true, ExpiresUnix: 123456, State: v1.SandboxState_SANDBOX_STATE_READY}
}
func ticket() *v1.Operation {
	return &v1.Operation{Id: oid, SandboxId: sid, Generation: 1, State: v1.OperationState_OPERATION_STATE_ACCEPTED}
}
func (f *fakeRPC) GetOperation(context.Context, *v1.GetOperationRequest, ...grpc.CallOption) (*v1.Operation, error) {
	o := ticket()
	o.State = v1.OperationState_OPERATION_STATE_SUCCEEDED
	code := int32(0)
	o.ExitCode = &code
	o.Stdout = []byte("ok")
	o.Stderr = []byte{0, 255}
	return o, nil
}

type fakeAuthority struct {
	rpc       fakeRPC
	argv      []string
	input     []byte
	steps     []string
	readLimit int
}

func (f *fakeAuthority) API() v1.HolodeckServiceClient { return &f.rpc }
func (f *fakeAuthority) OpenWorkspace(context.Context, string, string) (*v1.Sandbox, error) {
	return workspace(), nil
}
func (f *fakeAuthority) Submit(context.Context, client.Request) (*v1.Sandbox, *v1.Operation, error) {
	return workspace(), ticket(), nil
}
func (f *fakeAuthority) RunWorkspace(_ context.Context, _ string, _ uint64, step string, argv []string, input []byte) (*v1.Operation, error) {
	f.argv = argv
	f.input = input
	f.steps = append(f.steps, step)
	return ticket(), nil
}
func (f *fakeAuthority) Upload(_ context.Context, _ client.Transfer, path string, data []byte, executable bool) (transfer.File, error) {
	if !transfer.ValidPath(path) {
		return transfer.File{}, client.ErrInvalid
	}
	return transfer.File{Size: len(data), SHA256: transfer.Digest(data), Executable: executable}, nil
}
func (f *fakeAuthority) DownloadBounded(_ context.Context, _ client.Transfer, path string, limit int) (transfer.File, []byte, error) {
	f.readLimit = limit
	if !transfer.ValidPath(path) {
		return transfer.File{}, nil, client.ErrInvalid
	}
	data := []byte("test")
	return transfer.File{Size: len(data), SHA256: transfer.Digest(data)}, data, nil
}
func (f *fakeAuthority) List(context.Context, client.Transfer, string) ([]transfer.Entry, error) {
	return nil, nil
}

func TestMCPProtocol(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	f := new(fakeAuthority)
	s := NewServer(f)
	ct, st := mcp.NewInMemoryTransports()
	ss, e := s.Connect(ctx, st, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer ss.Close()
	cs, e := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer cs.Close()
	list, e := cs.ListTools(ctx, &mcp.ListToolsParams{})
	if e != nil {
		t.Fatal(e)
	}
	if len(list.Tools) != 19 {
		t.Fatalf("tools: %d", len(list.Tools))
	}
	call := func(name string, args map[string]any, wantError bool) string {
		t.Helper()
		res, e := cs.CallTool(ctx, &mcp.CallToolParams{Name: "holodeck_" + name, Arguments: args})
		if e != nil {
			if wantError {
				return e.Error()
			}
			t.Fatal(e)
		}
		raw, _ := json.Marshal(res)
		if res.IsError != wantError {
			t.Fatalf("%s error=%v: %s", name, res.IsError, raw)
		}
		return string(raw)
	}
	if got := call("capabilities", map[string]any{}, false); !strings.Contains(got, "go-workspace") {
		t.Fatal(got)
	}
	if got := call("open_workspace", map[string]any{"session_id": "project", "capability": "go-workspace"}, false); !strings.Contains(got, sid) {
		t.Fatal(got)
	}
	args := map[string]any{"sandbox_id": sid, "generation": 1, "step_id": "test", "argv": []string{"go", "test", "./..."}}
	if got := call("run", args, false); !strings.Contains(got, oid) || strings.Contains(got, "stdout") {
		t.Fatal(got)
	}
	args["runtime"] = "privileged"
	call("run", args, true)
	delete(args, "runtime")
	if len(f.steps) != 1 {
		t.Fatalf("malformed request dispatched: %v", f.steps)
	}
	if got := call("poll", map[string]any{"operation_id": oid, "include_output": true}, false); !strings.Contains(got, "AP8=") || !strings.Contains(got, "utf8") {
		t.Fatal(got)
	}
	file := map[string]any{"sandbox_id": sid, "generation": 1, "job_id": "read", "path": "src/main.go"}
	call("read_file", file, false)
	if f.readLimit != transfer.ReadChunk {
		t.Fatal(f.readLimit)
	}
	file["path"] = "../escape"
	call("read_file", file, true)
	upload := map[string]any{"sandbox_id": sid, "generation": 1, "upload_id": "u", "path": "src/main.go", "size": 3, "sha256": transfer.Digest([]byte("abc"))}
	call("begin_upload", upload, false)
	token := f.argv[2]
	step := f.steps[len(f.steps)-1]
	call("begin_upload", upload, false)
	if f.steps[len(f.steps)-1] != step {
		t.Fatal("unstable identity")
	}
	call("upload_chunk", map[string]any{"sandbox_id": sid, "generation": 1, "upload_id": "u", "index": 0, "data_base64": "YWJj"}, false)
	if f.argv[2] != token || string(f.input) != "abc" {
		t.Fatalf("upload %v %q", f.argv, f.input)
	}
	call("commit_upload", map[string]any{"sandbox_id": sid, "generation": 1, "upload_id": "u"}, false)
	if f.argv[2] != token {
		t.Fatal("upload token changed")
	}
	f.rpc.denied = true
	if got := call("capabilities", map[string]any{}, true); strings.Contains(got, "private host information") {
		t.Fatal(got)
	}
}

func TestStrictArguments(t *testing.T) {
	for _, s := range []string{`{"session_id":"a","session_id":"b","capability":"c"}`, `{"session_id":"a","capability":"c","host":"/"}`, `{"session_id":"a","SESSION_ID":"b","capability":"c"}`, `{}{}`, `null`} {
		if _, err := strict[Open]([]byte(s)); err == nil {
			t.Errorf("accepted %s", s)
		}
	}
}
