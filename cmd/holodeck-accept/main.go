// holodeck-accept is an explicit test-host consumer. It uses the real MCP
// stdio transport and upstream mTLS bridge; it never configures or deploys
// a runtime. Only reviewed synthetic fixtures should be used.
package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	v1 "github.com/oorrwullie/holodeck/api/holodeck/v1"
	"github.com/oorrwullie/holodeck/checkpoint"
	"github.com/oorrwullie/holodeck/snapshot"
	"github.com/oorrwullie/holodeck/transfer"
)

var stableID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
var resourceID = regexp.MustCompile(`^[a-f0-9]{32}$`)

type args map[string]any
type callFunc func(context.Context, *mcp.CallToolParams) (*mcp.CallToolResult, error)
type acceptance struct {
	call     callFunc
	prefix   string
	out      io.Writer
	interval time.Duration
}
type workspace struct {
	ID         string `json:"sandbox_id"`
	Generation uint64 `json:"generation"`
	State      string `json:"state"`
	Capability string `json:"capability"`
	Workspace  bool   `json:"workspace"`
	Expiry     int64  `json:"expires_unix"`
}
type blob struct {
	Encoding string `json:"encoding"`
	Data     string `json:"data"`
	Bytes    int    `json:"bytes"`
}

func (b blob) decode() ([]byte, error) {
	var data []byte
	switch b.Encoding {
	case "utf8":
		data = []byte(b.Data)
	case "base64":
		var e error
		data, e = base64.StdEncoding.Strict().DecodeString(b.Data)
		if e != nil || base64.StdEncoding.EncodeToString(data) != b.Data {
			return nil, errors.New("invalid binary result")
		}
	default:
		return nil, errors.New("unknown output encoding")
	}
	if len(data) != b.Bytes || len(data) > transfer.ReadChunk {
		return nil, errors.New("invalid output length")
	}
	return data, nil
}

type operation struct {
	ID         string `json:"operation_id"`
	SandboxID  string `json:"sandbox_id"`
	Generation uint64 `json:"generation"`
	State      string `json:"state"`
	Terminal   bool   `json:"terminal"`
	Truncated  bool   `json:"output_truncated"`
	ExitCode   *int32 `json:"exit_code"`
	Stdout     blob   `json:"stdout"`
	Stderr     blob   `json:"stderr"`
}

func (o operation) valid() bool {
	return resourceID.MatchString(o.ID) && resourceID.MatchString(o.SandboxID) && o.Generation == 1
}
func (o operation) same(p operation) bool {
	return o.ID == p.ID && o.SandboxID == p.SandboxID && o.Generation == p.Generation
}
func (a acceptance) tool(ctx context.Context, name string, in args, out any) error {
	if in == nil {
		in = args{}
	}
	callCtx, cancel := context.WithTimeout(ctx, 50*time.Second)
	defer cancel()
	res, e := a.call(callCtx, &mcp.CallToolParams{Name: "holodeck_" + name, Arguments: in})
	if e != nil || res == nil || res.IsError || res.StructuredContent == nil {
		return fmt.Errorf("MCP %s outcome unavailable; preserve session %s", name, a.prefix)
	}
	raw, e := json.Marshal(res.StructuredContent)
	if e != nil || len(raw) > 1<<20 {
		return errors.New("invalid MCP structured output")
	}
	if e = json.Unmarshal(raw, out); e != nil {
		return fmt.Errorf("invalid MCP %s response", name)
	}
	return nil
}
func (a acceptance) poll(ctx context.Context, ticket operation) (operation, error) {
	if !ticket.valid() {
		return operation{}, errors.New("invalid accepted ticket")
	}
	for {
		var result operation
		if e := a.tool(ctx, "poll", args{"operation_id": ticket.ID, "include_output": true}, &result); e != nil {
			return result, e
		}
		if !result.same(ticket) {
			return result, errors.New("ticket correlation failed")
		}
		switch result.State {
		case "OPERATION_STATE_ACCEPTED", "OPERATION_STATE_RUNNING":
			if result.Terminal {
				return result, errors.New("invalid nonterminal state")
			}
		case "OPERATION_STATE_SUCCEEDED":
			if !result.Terminal || result.Truncated || result.ExitCode == nil || *result.ExitCode != 0 {
				return result, errors.New("invalid successful ticket")
			}
			return result, nil
		default:
			return result, fmt.Errorf("ticket %s did not succeed: %s", ticket.ID, result.State)
		}
		timer := time.NewTimer(a.interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return result, ctx.Err()
		case <-timer.C:
		}
	}
}
func (a acceptance) run(ctx context.Context, w workspace, key string, argv ...string) (operation, error) {
	var o operation
	if e := a.tool(ctx, "run", args{"sandbox_id": w.ID, "generation": w.Generation, "step_id": a.prefix + "-" + key, "argv": argv}, &o); e != nil {
		return o, e
	}
	if o.SandboxID != w.ID || o.Generation != w.Generation {
		return o, errors.New("workspace operation identity mismatch")
	}
	fmt.Fprintf(a.out, "Ticket %s %s\n", key, o.ID)
	return a.poll(ctx, o)
}
func (a acceptance) write(ctx context.Context, w workspace, key, path string, data []byte) error {
	var r struct {
		File transfer.File `json:"file"`
	}
	if e := a.tool(ctx, "write_file", args{"sandbox_id": w.ID, "generation": w.Generation, "job_id": a.prefix + "-" + key, "path": path, "data_base64": base64.StdEncoding.EncodeToString(data)}, &r); e != nil {
		return e
	}
	if r.File.Size != len(data) || r.File.SHA256 != transfer.Digest(data) || r.File.Executable {
		return errors.New("file write identity mismatch")
	}
	return nil
}
func (a acceptance) read(ctx context.Context, w workspace, key, path string) ([]byte, error) {
	var r struct {
		File    transfer.File `json:"file"`
		Content blob          `json:"content"`
	}
	if e := a.tool(ctx, "read_file", args{"sandbox_id": w.ID, "generation": w.Generation, "job_id": a.prefix + "-" + key, "path": path}, &r); e != nil {
		return nil, e
	}
	data, e := r.Content.decode()
	if e != nil || r.File.Size != len(data) || r.File.SHA256 != transfer.Digest(data) {
		return nil, errors.New("file read integrity mismatch")
	}
	return data, nil
}
func (a acceptance) workflow(ctx context.Context, sourceGit, sourceCheckpoint []byte, expected checkpoint.Expectation, workspaceCap, validationCap string) error {
	var caps struct {
		Lifecycle    bool `json:"lifecycle_ready"`
		Execution    bool `json:"execution_ready"`
		Workspace    bool `json:"workspace_ready"`
		Capabilities []struct {
			Name      string `json:"name"`
			Workspace bool   `json:"workspace"`
		} `json:"capabilities"`
	}
	if e := a.tool(ctx, "capabilities", nil, &caps); e != nil {
		return e
	}
	if !caps.Lifecycle || !caps.Execution || !caps.Workspace {
		return errors.New("required capabilities not enabled")
	}
	foundWorkspace, foundValidation := false, false
	for _, c := range caps.Capabilities {
		foundWorkspace = foundWorkspace || (c.Name == workspaceCap && c.Workspace)
		foundValidation = foundValidation || (c.Name == validationCap && !c.Workspace)
	}
	if !foundWorkspace || !foundValidation {
		return errors.New("required capabilities not granted")
	}
	var w, again workspace
	openArgs := args{"session_id": a.prefix, "capability": workspaceCap}
	if e := a.tool(ctx, "open_workspace", openArgs, &w); e != nil {
		return e
	}
	fmt.Fprintf(a.out, "Workspace %s\n", w.ID)
	if !resourceID.MatchString(w.ID) || w.Generation != 1 || !w.Workspace || w.Expiry <= time.Now().Unix() || w.State != "SANDBOX_STATE_READY" || w.Capability != workspaceCap {
		return errors.New("invalid workspace response")
	}
	if e := a.tool(ctx, "open_workspace", openArgs, &again); e != nil {
		return e
	}
	if again != w {
		return errors.New("workspace retry changed identity")
	}
	if e := a.write(ctx, w, "git-bundle", "source.bundle", sourceGit); e != nil {
		return e
	}
	if _, e := a.run(ctx, w, "clone", "git", "clone", "-b", "main", "/workspace/source.bundle", "/workspace/project"); e != nil {
		return e
	}
	// A real binary edit/read and repeated Go checkpoint test in one session.
	note := []byte("Holodeck acceptance\x00\xff\n")
	if e := a.write(ctx, w, "note", "agent-note.bin", note); e != nil {
		return e
	}
	if got, e := a.read(ctx, w, "note-read", "agent-note.bin"); e != nil || !bytes.Equal(got, note) {
		return errors.New("workspace binary round trip failed")
	}
	if _, e := a.run(ctx, w, "go-test", "/bin/sh", "-c", "cd /workspace/project && go test -count=1 ./..."); e != nil {
		return e
	}
	// Dirty the committed repository after its successful test. Exact capture
	// must still return the original trusted committed bytes, not the edit.
	if e := a.write(ctx, w, "dirty", "project/main.go", []byte("package main\nfunc main(){ panic(\"uncommitted fixture\") }\n")); e != nil {
		return e
	}
	var capture operation
	if e := a.tool(ctx, "capture_checkpoint", args{"sandbox_id": w.ID, "generation": w.Generation, "step_id": a.prefix + "-capture", "repository": "project", "commit": expected.Commit, "tree": expected.Tree, "destination": "checkpoint.gz"}, &capture); e != nil {
		return e
	}
	if capture.SandboxID != w.ID || capture.Generation != w.Generation {
		return errors.New("capture identity mismatch")
	}
	fmt.Fprintf(a.out, "Ticket capture %s\n", capture.ID)
	if _, e := a.poll(ctx, capture); e != nil {
		return e
	}
	actual, e := a.read(ctx, w, "checkpoint-read", "checkpoint.gz")
	if e != nil || !bytes.Equal(actual, sourceCheckpoint) {
		return errors.New("exported checkpoint differs from independently prepared source")
	}
	var retired workspace
	if e = a.tool(ctx, "retire", args{"sandbox_id": w.ID, "generation": w.Generation, "job_id": a.prefix + "-retire"}, &retired); e != nil {
		return e
	}
	if retired.ID != w.ID || retired.Generation != w.Generation || retired.State != "SANDBOX_STATE_RETIRED" {
		return errors.New("workspace retirement unconfirmed")
	}
	var submitted struct {
		Sandbox   workspace              `json:"sandbox"`
		Operation operation              `json:"operation"`
		Expected  checkpoint.Expectation `json:"expected"`
	}
	validateArgs := args{"job_id": a.prefix + "-validate", "capability": validationCap, "bundle_base64": base64.StdEncoding.EncodeToString(actual), "commit": expected.Commit, "tree": expected.Tree, "toolchain": expected.Toolchain, "dependency_sha256": expected.DependencySHA256}
	if e = a.tool(ctx, "validate_checkpoint", validateArgs, &submitted); e != nil {
		return e
	}
	o := submitted.Operation
	fmt.Fprintf(a.out, "Validation ticket %s sandbox %s\n", o.ID, o.SandboxID)
	if !o.valid() || submitted.Sandbox.ID != o.SandboxID || submitted.Sandbox.Generation != o.Generation || submitted.Sandbox.Workspace || submitted.Sandbox.Capability != validationCap || submitted.Expected != expected {
		return errors.New("checkpoint submission identity mismatch")
	}
	done, e := a.poll(ctx, o)
	if e != nil {
		return e
	}
	// Independently verify the authenticated terminal data, not just the MCP
	// server's pass assertion. Then exercise the bridge verifier too.
	stdout, e := done.Stdout.decode()
	if e != nil {
		return e
	}
	stderr, e := done.Stderr.decode()
	if e != nil {
		return e
	}
	evidence, e := checkpoint.Verify(expected, checkpoint.Ticket{ID: o.ID, SandboxID: o.SandboxID, Generation: o.Generation}, &v1.Operation{Id: done.ID, SandboxId: done.SandboxID, Generation: done.Generation, State: v1.OperationState_OPERATION_STATE_SUCCEEDED, ExitCode: done.ExitCode, Stdout: stdout, Stderr: stderr, OutputTruncated: done.Truncated})
	if e != nil || !evidence.Passed {
		return errors.New("independent checkpoint verification failed")
	}
	var verified struct {
		Passed bool `json:"passed"`
	}
	if e = a.tool(ctx, "verify_checkpoint", args{"sandbox_id": o.SandboxID, "generation": o.Generation, "operation_id": o.ID, "commit": expected.Commit, "tree": expected.Tree, "bundle_sha256": expected.BundleSHA256, "toolchain": expected.Toolchain, "dependency_sha256": expected.DependencySHA256}, &verified); e != nil || !verified.Passed {
		return errors.New("MCP checkpoint verification failed")
	}
	if e = a.tool(ctx, "inspect", args{"sandbox_id": o.SandboxID}, &retired); e != nil {
		return e
	}
	if retired.ID != o.SandboxID || retired.Generation != o.Generation || retired.State != "SANDBOX_STATE_RETIRED" {
		return errors.New("validation cleanup not confirmed")
	}
	fmt.Fprintf(a.out, "MCP checkpoint workflow passed: %s %s\n", expected.Commit, expected.BundleSHA256)
	return nil
}
func bounded(path string, limit int) ([]byte, error) {
	st, e := os.Lstat(path)
	if e != nil || !st.Mode().IsRegular() || st.Size() > int64(limit) {
		return nil, errors.New("invalid fixture file")
	}
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	data, e := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if e != nil || len(data) > limit || len(data) == 0 {
		return nil, errors.New("invalid fixture bytes")
	}
	return data, nil
}
func validDigest(s string) bool {
	b, e := hex.DecodeString(s)
	return e == nil && len(b) == 32 && hex.EncodeToString(b) == s
}
func run(ctx context.Context, argv []string, out io.Writer) error {
	f := flag.NewFlagSet("holodeck-accept", flag.ContinueOnError)
	bridge := f.String("bridge", "", "absolute trusted holodeck-mcp executable")
	address := f.String("address", "127.0.0.1:9443", "dedicated acceptance endpoint")
	name := f.String("server-name", "", "TLS server name")
	cert := f.String("cert", "", "acceptance client certificate")
	key := f.String("key", "", "acceptance client key")
	ca := f.String("ca", "", "trusted server CA")
	prefix := f.String("session", "", "unique stable acceptance identity")
	gitPath := f.String("git-bundle", "", "trusted synthetic fixture Git bundle")
	checkpointPath := f.String("checkpoint", "", "trusted synthetic checkpoint gzip")
	toolchain := f.String("toolchain", "", "independently expected full Go version")
	deps := f.String("dependency-sha256", "", "independently reviewed sealed dependency digest")
	wcap := f.String("workspace-capability", "go-workspace", "reviewed workspace capability")
	vcap := f.String("validation-capability", "go-validation", "reviewed validation capability")
	if e := f.Parse(argv); e != nil {
		return e
	}
	if f.NArg() != 0 || !filepath.IsAbs(*bridge) || *address == "" || *cert == "" || *key == "" || *ca == "" || !stableID.MatchString(*prefix) || !validDigest(*deps) || *toolchain == "" || *wcap == "" || *vcap == "" {
		return errors.New("bridge, TLS identity, stable session and independently prepared fixture expectations required")
	}
	source, e := bounded(*gitPath, 512<<10)
	if e != nil {
		return e
	}
	cp, e := bounded(*checkpointPath, transfer.ReadChunk)
	if e != nil {
		return e
	}
	b, _, e := snapshot.Decode(bytes.NewReader(cp))
	if e != nil {
		return e
	}
	expected, e := checkpoint.InspectBundle(cp, b.Commit, b.Tree, *toolchain, *deps)
	if e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	// Do not inherit stdin, stdout, or stderr; MCP transport owns the first
	// two and secrets or arbitrary bridge stderr must not enter the report.
	cmd := exec.CommandContext(ctx, *bridge, "-address", *address, "-server-name", *name, "-cert", *cert, "-key", *key, "-ca", *ca)
	cs, e := mcp.NewClient(&mcp.Implementation{Name: "holodeck-acceptance", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd, MaxLineLength: 1 << 20}, nil)
	if e != nil {
		return errors.New("MCP bridge connection failed")
	}
	defer cs.Close()
	fmt.Fprintf(out, "Acceptance session %s\n", *prefix)
	list, e := cs.ListTools(ctx, &mcp.ListToolsParams{})
	if e != nil || list == nil || len(list.Tools) != 19 {
		return errors.New("unexpected MCP tool surface")
	}
	return (acceptance{call: cs.CallTool, prefix: *prefix, out: out, interval: time.Second}).workflow(ctx, source, cp, expected, *wcap, *vcap)
}
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if e := run(ctx, os.Args[1:], os.Stdout); e != nil && !errors.Is(e, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
