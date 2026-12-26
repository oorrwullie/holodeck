package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExamplePolicyAndStrictParsing(t *testing.T) {
	data, err := os.ReadFile("../../docs/policy.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parsePolicy(data); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{string(data) + " {}", strings.Replace(string(data), `"pids": 256`, `"pids": 256, "PIDS": 512`, 1), strings.Replace(string(data), `"pids": 256`, `"pids": 256, "privileged": true`, 1), `{}`, `null`} {
		if _, err := parsePolicy([]byte(raw)); err == nil {
			t.Fatal("invalid policy accepted")
		}
	}
	path := filepath.Join(t.TempDir(), "oversize.json")
	if err := os.WriteFile(path, make([]byte, maxConfigBytes+1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPolicy(path); err == nil {
		t.Fatal("oversized policy accepted")
	}
}

func TestMaintenanceRequiresExistingLedger(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent.db")
	if e := maintenance("status", "", "policy.json", "/does/not/exist", path); e == nil {
		t.Fatal("maintenance created ledger")
	}
	if _, e := os.Stat(path); !os.IsNotExist(e) {
		t.Fatal(e)
	}
	if e := maintenance("delete", "sandbox", "policy.json", "/does/not/exist", path); e == nil {
		t.Fatal("unexpected maintenance action")
	}
}
