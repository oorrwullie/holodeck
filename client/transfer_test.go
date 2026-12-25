package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/oorrwullie/holodeck/api/holodeck/v1"
	"github.com/oorrwullie/holodeck/internal/workspacefile"
	"github.com/oorrwullie/holodeck/snapshot"
	"github.com/oorrwullie/holodeck/transfer"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type transferRPC struct {
	v1.HolodeckServiceClient
	root     string
	tickets  map[string]*v1.Operation
	requests map[string]*v1.ExecuteRequest
	lost     bool
	corrupt  bool
	truncate bool
}

func (f *transferRPC) Inspect(_ context.Context, r *v1.InspectRequest, _ ...grpc.CallOption) (*v1.Sandbox, error) {
	return &v1.Sandbox{Id: r.SandboxId, Generation: 1, Workspace: true, ExpiresUnix: 9999999999, State: v1.SandboxState_SANDBOX_STATE_READY}, nil
}
func (f *transferRPC) Execute(ctx context.Context, r *v1.ExecuteRequest, _ ...grpc.CallOption) (*v1.Operation, error) {
	if old := f.requests[r.IdempotencyKey]; old != nil {
		if !proto.Equal(old, r) {
			return nil, status.Error(codes.AlreadyExists, "conflict")
		}
		return f.tickets[r.IdempotencyKey], nil
	}
	if len(r.Argv) < 2 || r.Argv[0] != transfer.Command {
		return nil, status.Error(codes.InvalidArgument, "wrong command")
	}
	var out bytes.Buffer
	e := workspacefile.Run(ctx, f.root, r.Argv[1:], bytes.NewReader(r.Stdin), &out)
	code := int32(0)
	state := v1.OperationState_OPERATION_STATE_SUCCEEDED
	if e != nil {
		code = 1
		state = v1.OperationState_OPERATION_STATE_FAILED
	}
	data := out.Bytes()
	if f.corrupt && r.Argv[1] == "read" && len(data) > 0 {
		data[0] ^= 1
	}
	o := &v1.Operation{Id: fmt.Sprintf("%032x", len(f.tickets)+1), SandboxId: r.SandboxId, Generation: r.Generation, State: state, ExitCode: &code, Stdout: data, OutputTruncated: f.truncate && r.Argv[1] == "read"}
	f.requests[r.IdempotencyKey] = proto.Clone(r).(*v1.ExecuteRequest)
	f.tickets[r.IdempotencyKey] = o
	if f.lost {
		f.lost = false
		return nil, status.Error(codes.Unavailable, "lost response")
	}
	return o, nil
}
func (f *transferRPC) GetOperation(_ context.Context, r *v1.GetOperationRequest, _ ...grpc.CallOption) (*v1.Operation, error) {
	for _, o := range f.tickets {
		if o.Id == r.OperationId {
			return o, nil
		}
	}
	return nil, status.Error(codes.NotFound, "unknown operation")
}
func transferFixture(t *testing.T) (*Client, *transferRPC, Transfer) {
	t.Helper()
	f := &transferRPC{root: t.TempDir(), tickets: map[string]*v1.Operation{}, requests: map[string]*v1.ExecuteRequest{}}
	return &Client{rpc: f}, f, Transfer{SandboxID: strings.Repeat("a", 32), Generation: 1, JobID: "stable"}
}
func TestTransferRoundTripAndHistoricalRetry(t *testing.T) {
	c, f, tr := transferFixture(t)
	ctx := context.Background()
	data := bytes.Repeat([]byte{0, 255, 15, 62}, transfer.WriteChunk/4+99)
	f.lost = true
	if _, e := c.Upload(ctx, tr, "src/file", data, true); status.Code(e) != codes.Unavailable {
		t.Fatal(e)
	}
	expected, e := c.Upload(ctx, tr, "src/file", data, true)
	if e != nil {
		t.Fatal(e)
	}
	n := len(f.tickets)
	if again, e := c.Upload(ctx, tr, "src/file", data, true); e != nil || again != expected || len(f.tickets) != n {
		t.Fatal(again, e)
	}
	if _, e := c.Upload(ctx, tr, "src/changed", data, true); status.Code(e) != codes.AlreadyExists {
		t.Fatal(e)
	}
	meta, got, e := c.Download(ctx, tr, "src/file")
	if e != nil || meta != expected || !bytes.Equal(got, data) {
		t.Fatal(meta, e)
	}
	n = len(f.tickets)
	if e = os.WriteFile(filepath.Join(f.root, "src/file"), []byte("later edit"), 0600); e != nil {
		t.Fatal(e)
	}
	_, got, e = c.Download(ctx, tr, "src/file")
	if e != nil || !bytes.Equal(got, data) || len(f.tickets) != n {
		t.Fatal("historical read not recovered", e)
	}
	tr.JobID = "new-empty"
	if _, e = c.Upload(ctx, tr, "empty", nil, false); e != nil {
		t.Fatal(e)
	}
	if _, got, e = c.Download(ctx, tr, "empty"); e != nil || len(got) != 0 {
		t.Fatal(e)
	}
}
func TestDownloadRejectsIntegrityAndTruncation(t *testing.T) {
	for _, truncate := range []bool{false, true} {
		c, f, tr := transferFixture(t)
		if e := os.WriteFile(filepath.Join(f.root, "file"), []byte("test"), 0600); e != nil {
			t.Fatal(e)
		}
		f.truncate = truncate
		f.corrupt = !truncate
		_, data, e := c.Download(context.Background(), tr, "file")
		if data != nil || e == nil || truncate && !errors.Is(e, ErrTransferFailed) || !truncate && !errors.Is(e, transfer.ErrIntegrity) {
			t.Fatal(data, e)
		}
	}
}
func TestExportExactCheckpoint(t *testing.T) {
	if _, e := exec.LookPath("git"); e != nil {
		t.Skip("git required")
	}
	c, f, tr := transferFixture(t)
	repo := filepath.Join(f.root, "project")
	if e := os.Mkdir(repo, 0700); e != nil {
		t.Fatal(e)
	}
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		out, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("git %v: %s %v", args, out, e)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "--object-format=sha1")
	git("config", "user.name", "Fixture")
	git("config", "user.email", "fixture@example.invalid")
	if e := os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n"), 0600); e != nil {
		t.Fatal(e)
	}
	git("add", ".")
	git("commit", "-m", "checkpoint")
	commit, tree := git("rev-parse", "HEAD"), git("rev-parse", "HEAD^{tree}")
	if e := os.WriteFile(filepath.Join(repo, "main.go"), []byte("dirty"), 0600); e != nil {
		t.Fatal(e)
	}
	bundle, e := c.ExportCheckpoint(context.Background(), tr, "project", commit, tree, "checkpoint.gz")
	if e != nil {
		t.Fatal(e)
	}
	b, _, e := snapshot.Decode(bytes.NewReader(bundle))
	if e != nil || b.Commit != commit || b.Tree != tree || string(b.Files[0].Data) != "package main\n" {
		t.Fatal(b, e)
	}
	tr.JobID = "wrong-tree"
	if _, e := c.ExportCheckpoint(context.Background(), tr, "project", commit, strings.Repeat("f", 40), "bad.gz"); !errors.Is(e, ErrTransferFailed) {
		t.Fatal(e)
	}
}

func TestBoundedWorkspaceList(t *testing.T) {
	c, f, tr := transferFixture(t)
	if e := os.Mkdir(filepath.Join(f.root, "project"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Mkdir(filepath.Join(f.root, transfer.Stage), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(f.root, "file"), []byte("here"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink("file", filepath.Join(f.root, "link")); e != nil {
		t.Fatal(e)
	}
	entries, e := c.List(context.Background(), tr, ".")
	if e != nil || len(entries) != 3 || entries[0].Name != "file" || !entries[0].Executable || entries[1].Kind != "symlink" || entries[2].Kind != "directory" {
		t.Fatal(entries, e)
	}
	for i := 0; i < transfer.MaxEntries; i++ {
		if e := os.WriteFile(filepath.Join(f.root, "project", fmt.Sprint(i)), nil, 0600); e != nil {
			t.Fatal(e)
		}
	}
	tr.JobID = "full-list"
	if entries, e = c.List(context.Background(), tr, "project"); e != nil || len(entries) != transfer.MaxEntries {
		t.Fatal(len(entries), e)
	}
	if e = os.WriteFile(filepath.Join(f.root, "project", "extra"), nil, 0600); e != nil {
		t.Fatal(e)
	}
	tr.JobID = "overflow"
	if entries, e = c.List(context.Background(), tr, "project"); !errors.Is(e, ErrTransferFailed) || entries != nil {
		t.Fatal(entries, e)
	}
}

func TestDownloadBoundedRejectsBeforeReading(t *testing.T) {
	c, f, tr := transferFixture(t)
	data := bytes.Repeat([]byte("a"), transfer.ReadChunk+1)
	if e := os.WriteFile(filepath.Join(f.root, "file"), data, 0600); e != nil {
		t.Fatal(e)
	}
	meta, got, e := c.DownloadBounded(context.Background(), tr, "file", transfer.ReadChunk)
	if !errors.Is(e, ErrInvalid) || got != nil || meta.Size != len(data) || len(f.requests) != 1 {
		t.Fatalf("unexpected bounded read: %v %d %v %d", meta, len(got), e, len(f.requests))
	}
	for _, r := range f.requests {
		if r.Argv[1] != "stat" {
			t.Fatal("large download requested data")
		}
	}
	_, got, e = c.DownloadBounded(context.Background(), tr, "file", len(data))
	if e != nil || !bytes.Equal(got, data) {
		t.Fatal("bounded read failed", e)
	}
}
