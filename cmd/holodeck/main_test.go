package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestSaveVerifiedAtomicLocalOutput(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "result")
	if e := os.WriteFile(dest, []byte("old"), 0600); e != nil {
		t.Fatal(e)
	}
	data := []byte{0, 255, 42}
	if e := saveVerified(dest, data, true); e != nil {
		t.Fatal(e)
	}
	got, e := os.ReadFile(dest)
	if e != nil || !bytes.Equal(got, data) {
		t.Fatal(got, e)
	}
	st, e := os.Stat(dest)
	if e != nil || st.Mode().Perm() != 0700 {
		t.Fatal(st, e)
	}
	entries, e := os.ReadDir(dir)
	if e != nil || len(entries) != 1 {
		t.Fatal(entries, e)
	}
	if e := saveVerified(dir, data, false); e == nil {
		t.Fatal("replaced directory")
	}
	if got, e := os.ReadFile(dest); e != nil || !bytes.Equal(got, data) {
		t.Fatal(got, e)
	}
}
