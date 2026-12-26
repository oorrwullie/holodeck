package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/oorrwullie/holodeck/checkpoint"
	"github.com/oorrwullie/holodeck/transfer"
	"github.com/oorrwullie/holodeck/validation"
)

func result(v any) (*mcp.CallToolResult, error) {
	return &mcp.CallToolResult{StructuredContent: v}, nil
}

func binaryBlob(data []byte) blob {
	return blob{Encoding: "base64", Data: base64.StdEncoding.EncodeToString(data), Bytes: len(data)}
}

func TestPollRejectsUncorrelatedOrIncompleteResult(t *testing.T) {
	code := int32(0)
	ticket := operation{ID: strings.Repeat("a", 32), SandboxID: strings.Repeat("b", 32), Generation: 1}
	for _, tc := range []struct {
		name    string
		change  func(*operation)
		wantErr bool
	}{
		{"success", func(*operation) {}, false},
		{"wrong-sandbox", func(o *operation) { o.SandboxID = strings.Repeat("c", 32) }, true},
		{"truncated", func(o *operation) { o.Truncated = true }, true},
		{"nonterminal", func(o *operation) { o.Terminal = false }, true},
		{"uncertain", func(o *operation) { o.State = "OPERATION_STATE_UNCERTAIN" }, true},
		{"missing-exit", func(o *operation) { o.ExitCode = nil }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := 0
			a := acceptance{prefix: "test", out: io.Discard, interval: time.Microsecond, call: func(_ context.Context, p *mcp.CallToolParams) (*mcp.CallToolResult, error) {
				n++
				o := ticket
				if n == 1 {
					o.State = "OPERATION_STATE_RUNNING"
					return result(o)
				}
				o.State = "OPERATION_STATE_SUCCEEDED"
				o.Terminal = true
				o.ExitCode = &code
				tc.change(&o)
				return result(o)
			}}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_, e := a.poll(ctx, ticket)
			if (e != nil) != tc.wantErr || n != 2 {
				t.Fatalf("calls=%d error=%v", n, e)
			}
		})
	}
}

func TestAcceptanceWorkflowCorrelatesIndependentEvidence(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		t.Run(fmt.Sprint("corrupt=", corrupt), func(t *testing.T) {
			original := []byte("synthetic checkpoint")
			exp := checkpoint.Expectation{Commit: strings.Repeat("a", 40), Tree: strings.Repeat("b", 40),
				BundleSHA256: transfer.Digest(original), Toolchain: "go version go1.27.5 linux/arm64", DependencySHA256: strings.Repeat("c", 64)}
			w := workspace{ID: strings.Repeat("1", 32), Generation: 1, State: "SANDBOX_STATE_READY", Capability: "go-workspace", Workspace: true, Expiry: time.Now().Add(time.Hour).Unix()}
			v := workspace{ID: strings.Repeat("2", 32), Generation: 1, State: "SANDBOX_STATE_READY", Capability: "go-validation"}
			zero := int32(0)
			report := validation.Report{Version: validation.ReportVersion, Profile: validation.Profile, Commit: exp.Commit, Tree: exp.Tree, BundleSHA256: exp.BundleSHA256, Toolchain: exp.Toolchain, DependencySHA256: exp.DependencySHA256}
			for _, name := range []string{"format", "vet", "test", "build-arm64"} {
				n := 0
				report.Checks = append(report.Checks, validation.Check{Name: name, Status: "passed", ExitCode: &n, DiagnosticSHA256: transfer.Digest(nil)})
			}
			if corrupt {
				report.Tree = strings.Repeat("d", 40)
			}
			data, err := json.Marshal(report)
			if err != nil {
				t.Fatal(err)
			}
			data = append(data, '\n')
			files := map[string][]byte{}
			tickets := map[string]operation{}
			var calls []string
			next := func(s workspace, stdout []byte) operation {
				o := operation{ID: fmt.Sprintf("%032x", len(tickets)+3), SandboxID: s.ID, Generation: s.Generation,
					State: "OPERATION_STATE_SUCCEEDED", Terminal: true, ExitCode: &zero, Stdout: binaryBlob(stdout), Stderr: binaryBlob(nil)}
				tickets[o.ID] = o
				return o
			}
			a := acceptance{prefix: "test", out: io.Discard, interval: time.Microsecond, call: func(_ context.Context, p *mcp.CallToolParams) (*mcp.CallToolResult, error) {
				calls = append(calls, p.Name)
				in := p.Arguments.(args)
				switch p.Name {
				case "holodeck_capabilities":
					return result(args{"lifecycle_ready": true, "execution_ready": true, "workspace_ready": true, "capabilities": []args{{"name": w.Capability, "workspace": true}, {"name": v.Capability, "workspace": false}}})
				case "holodeck_open_workspace":
					return result(w)
				case "holodeck_write_file":
					data, e := base64.StdEncoding.DecodeString(in["data_base64"].(string))
					if e != nil {
						return nil, e
					}
					files[in["path"].(string)] = data
					return result(args{"file": transfer.File{Size: len(data), SHA256: transfer.Digest(data)}})
				case "holodeck_read_file":
					data := files[in["path"].(string)]
					return result(args{"file": transfer.File{Size: len(data), SHA256: transfer.Digest(data)}, "content": binaryBlob(data)})
				case "holodeck_run":
					return result(next(w, nil))
				case "holodeck_capture_checkpoint":
					if in["commit"] != exp.Commit || in["tree"] != exp.Tree || !bytes.Contains(files["project/main.go"], []byte("uncommitted fixture")) {
						t.Fatal("missing exact capture or dirty edit")
					}
					files["checkpoint.gz"] = original
					return result(next(w, nil))
				case "holodeck_poll":
					return result(tickets[in["operation_id"].(string)])
				case "holodeck_retire":
					retired := w
					retired.State = "SANDBOX_STATE_RETIRED"
					return result(retired)
				case "holodeck_validate_checkpoint":
					if in["bundle_base64"] != base64.StdEncoding.EncodeToString(original) || in["dependency_sha256"] != exp.DependencySHA256 {
						t.Fatal("validation identity")
					}
					return result(args{"sandbox": v, "operation": next(v, data), "expected": exp})
				case "holodeck_verify_checkpoint":
					return result(args{"passed": true})
				case "holodeck_inspect":
					retired := v
					retired.State = "SANDBOX_STATE_RETIRED"
					return result(retired)
				default:
					return nil, fmt.Errorf("unexpected tool %s", p.Name)
				}
			}}
			e := a.workflow(context.Background(), []byte("git bundle"), original, exp, w.Capability, v.Capability)
			if (e != nil) != corrupt {
				t.Fatalf("workflow error: %v", e)
			}
			last := calls[len(calls)-1]
			if corrupt && last != "holodeck_poll" || !corrupt && last != "holodeck_inspect" {
				t.Fatalf("unexpected terminal tool %s", last)
			}
		})
	}
}
