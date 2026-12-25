package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	v1 "github.com/oorrwullie/holodeck/api/holodeck/v1"
	"github.com/oorrwullie/holodeck/snapshot"
	"github.com/oorrwullie/holodeck/transfer"
)

var ErrTransferFailed = errors.New("workspace transfer step did not complete successfully")

// Transfer binds a group of durable commands to one workspace and operation
// identity. Reuse JobID and exact parameters after ambiguous responses.
type Transfer struct {
	SandboxID  string
	Generation uint64
	JobID      string
}

func (t Transfer) valid() bool {
	return workspaceID.MatchString(t.SandboxID) && t.Generation != 0 && validJobID(t.JobID)
}
func (t Transfer) step(kind, phase string) string {
	// Kind and phase are internal constants or canonical chunk numbers.
	// JobID may contain arbitrary UTF-8, including delimiters.
	return "transfer-" + transfer.Digest([]byte(kind+"\x00"+phase+"\x00"+t.JobID))
}
func (t Transfer) token(kind string) string {
	return transfer.Digest([]byte(kind + "\x00" + t.SandboxID + "\x00" + t.JobID))
}

func (c *Client) transferStep(ctx context.Context, t Transfer, kind, phase string, argv []string, input []byte) ([]byte, error) {
	o, e := c.RunWorkspace(ctx, t.SandboxID, t.Generation, t.step(kind, phase), append([]string{transfer.Command}, argv...), input)
	if e != nil {
		return nil, e
	}
	done, e := c.Wait(ctx, o.Id)
	if e != nil {
		return nil, e
	}
	if done.SandboxId != t.SandboxID || done.Generation != t.Generation {
		return nil, ErrProtocol
	}
	if done.State != v1.OperationState_OPERATION_STATE_SUCCEEDED || done.ExitCode == nil || *done.ExitCode != 0 || done.OutputTruncated || len(done.Stderr) != 0 {
		return nil, fmt.Errorf("%w: ticket %s (%s)", ErrTransferFailed, done.Id, done.State)
	}
	if len(done.Stdout) > transfer.ReadChunk {
		return nil, ErrProtocol
	}
	return done.Stdout, nil
}
func fileReport(data []byte) (transfer.File, error) {
	var f transfer.File
	if len(data) > 1024 || json.Unmarshal(data, &f) != nil || !f.Valid() {
		return f, ErrProtocol
	}
	canonical, e := json.Marshal(f)
	if e != nil || !bytes.Equal(data, append(canonical, '\n')) {
		return f, ErrProtocol
	}
	return f, nil
}

// Upload commits a complete verified file with a single atomic rename inside
// the sandbox. Existing destination contents are intentionally replaced;
// no partial upload becomes the destination. An identical retry returns the
// historical completion, not a new overwrite of subsequent changes.
func (c *Client) Upload(ctx context.Context, t Transfer, destination string, data []byte, executable bool) (transfer.File, error) {
	if !t.valid() || !transfer.ValidPath(destination) || len(data) > transfer.MaxFile {
		return transfer.File{}, ErrInvalid
	}
	data = bytes.Clone(data)
	expected := transfer.File{Size: len(data), SHA256: transfer.Digest(data), Executable: executable}
	mode := "r"
	if executable {
		mode = "x"
	}
	token := t.token("upload")
	begin, e := c.transferStep(ctx, t, "upload", "begin", []string{"begin", token, destination, strconv.Itoa(expected.Size), expected.SHA256, mode}, nil)
	if e != nil {
		return transfer.File{}, e
	}
	if len(begin) != 0 {
		return transfer.File{}, ErrProtocol
	}
	for i := 0; i < expected.Chunks(); i++ {
		start := i * transfer.WriteChunk
		n := expected.ChunkSize(i)
		result, e := c.transferStep(ctx, t, "upload", "chunk-"+strconv.Itoa(i), []string{"chunk", token, strconv.Itoa(i)}, data[start:start+n])
		if e != nil {
			return transfer.File{}, e
		}
		if len(result) != 0 {
			return transfer.File{}, ErrProtocol
		}
	}
	result, e := c.transferStep(ctx, t, "upload", "commit", []string{"commit", token}, nil)
	if e != nil {
		return transfer.File{}, e
	}
	got, e := fileReport(result)
	if e != nil {
		return got, e
	}
	if got != expected {
		return got, transfer.ErrIntegrity
	}
	return got, nil
}

// Download verifies an entire file before returning any bytes. An incomplete
// read or concurrently changed file is an error, not a partial successful file.
func (c *Client) Download(ctx context.Context, t Transfer, source string) (transfer.File, []byte, error) {
	return c.download(ctx, t, "download", source, nil, transfer.MaxFile)
}

// DownloadBounded rejects a larger file before requesting any data chunks.
// Use a stable job identity even when choosing a smaller local read limit.
func (c *Client) DownloadBounded(ctx context.Context, t Transfer, source string, limit int) (transfer.File, []byte, error) {
	if limit < 0 || limit > transfer.MaxFile {
		return transfer.File{}, nil, ErrInvalid
	}
	return c.download(ctx, t, "download", source, nil, limit)
}
func (c *Client) download(ctx context.Context, t Transfer, kind, source string, expected *transfer.File, limit int) (transfer.File, []byte, error) {
	if !t.valid() || !transfer.ValidPath(source) {
		return transfer.File{}, nil, ErrInvalid
	}
	raw, e := c.transferStep(ctx, t, kind, "stat", []string{"stat", source}, nil)
	if e != nil {
		return transfer.File{}, nil, e
	}
	f, e := fileReport(raw)
	if e != nil {
		return f, nil, e
	}
	if f.Size > limit {
		return f, nil, ErrInvalid
	}
	if expected != nil && f != *expected {
		return f, nil, transfer.ErrIntegrity
	}
	data := make([]byte, 0, f.Size)
	for offset := 0; offset < f.Size; offset += transfer.ReadChunk {
		n := min(transfer.ReadChunk, f.Size-offset)
		raw, e = c.transferStep(ctx, t, kind, "read-"+strconv.Itoa(offset), []string{"read", source, strconv.Itoa(offset), strconv.Itoa(n)}, nil)
		if e != nil {
			return f, nil, e
		}
		if len(raw) != n {
			return f, nil, transfer.ErrIntegrity
		}
		data = append(data, raw...)
	}
	if transfer.Digest(data) != f.SHA256 {
		return f, nil, transfer.ErrIntegrity
	}
	return f, data, nil
}

func validGitID(s string) bool {
	if len(s) == 64 {
		return transfer.ValidDigest(s)
	}
	if len(s) != 40 || s != strings.ToLower(s) {
		return false
	}
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}

// ExportCheckpoint captures exact committed objects in the workspace, then
// downloads and independently decodes the bundle. The commit and tree must be
// chosen by the consumer; this is not a signed attestation of workspace code.
func (c *Client) ExportCheckpoint(ctx context.Context, t Transfer, repository, commit, tree, remoteDestination string) ([]byte, error) {
	if !t.valid() || !transfer.ValidPath(repository) || !transfer.ValidPath(remoteDestination) || !validGitID(commit) || !validGitID(tree) || len(commit) != len(tree) {
		return nil, ErrInvalid
	}
	result, e := c.transferStep(ctx, t, "export-capture", "capture", []string{"capture", t.token("export"), repository, commit, tree, remoteDestination}, nil)
	if e != nil {
		return nil, e
	}
	f, e := fileReport(result)
	if e != nil {
		return nil, e
	}
	if f.Size > snapshot.MaxEncoded || f.Executable {
		return nil, ErrProtocol
	}
	_, data, e := c.download(ctx, t, "export-download", remoteDestination, &f, snapshot.MaxEncoded)
	if e != nil {
		return nil, e
	}
	b, digest, e := snapshot.Decode(bytes.NewReader(data))
	if e != nil || b.Commit != commit || b.Tree != tree || digest != f.SHA256 {
		return nil, transfer.ErrIntegrity
	}
	return data, nil
}

// List returns one bounded, sorted directory listing. Use a different step
// identity for a fresh observation; retries recover the historical listing.
func (c *Client) List(ctx context.Context, t Transfer, directory string) ([]transfer.Entry, error) {
	if !t.valid() || (directory != "." && !transfer.ValidPath(directory)) {
		return nil, ErrInvalid
	}
	raw, e := c.transferStep(ctx, t, "list", "list", []string{"list", directory}, nil)
	if e != nil {
		return nil, e
	}
	var entries []transfer.Entry
	if json.Unmarshal(raw, &entries) != nil || entries == nil || len(entries) > transfer.MaxEntries {
		return nil, ErrProtocol
	}
	for i, item := range entries {
		if !item.Valid() || i > 0 && entries[i-1].Name >= item.Name {
			return nil, ErrProtocol
		}
	}
	canonical, e := json.Marshal(entries)
	if e != nil || !bytes.Equal(raw, append(canonical, '\n')) {
		return nil, ErrProtocol
	}
	return entries, nil
}
