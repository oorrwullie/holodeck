package snapshot

import (
	"os"
	"path/filepath"
)

// Materialize creates a new private directory beneath a trusted workspace.
// It never overwrites existing files and only accepts verified regular blobs.
// The caller must isolate the workspace from concurrent untrusted processes.
func (b Bundle) Materialize(parent string) (string, error) {
	if err := b.Verify(); err != nil {
		return "", err
	}
	root, err := os.MkdirTemp(parent, "source-")
	if err != nil {
		return "", err
	}
	ok := false
	defer func() {
		if !ok {
			os.RemoveAll(root)
		}
	}()
	if err = b.materializeInto(root); err != nil {
		return "", err
	}
	ok = true
	return root, nil
}

func (b Bundle) materializeInto(root string) error {
	for _, f := range b.Files {
		dest := filepath.Join(root, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			return err
		}
		mode := os.FileMode(0600)
		if f.Mode == "100755" {
			mode = 0700
		}
		out, e := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if e != nil {
			return e
		}
		_, e = out.Write(f.Data)
		closeErr := out.Close()
		if e != nil {
			return e
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}
