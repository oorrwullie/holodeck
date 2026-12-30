package artifact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"
)

func identity(data string) Identity {
	sum := sha256.Sum256([]byte(data))
	return Identity{SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}
}

func TestCopyVerified(t *testing.T) {
	for _, tc := range []struct {
		name     string
		input    string
		expected Identity
		limit    int64
		ok       bool
	}{
		{"valid", "abc", identity("abc"), 3, true},
		{"empty", "", identity(""), 1, true},
		{"truncated", "ab", identity("abc"), 3, false},
		{"excess", "abcd", identity("abc"), 3, false},
		{"corrupt", "abd", identity("abc"), 3, false},
		{"quota", "abc", identity("abc"), 2, false},
		{"invalid digest", "abc", Identity{SHA256: "bad", Size: 3}, 3, false},
		{"negative size", "", Identity{SHA256: identity("").SHA256, Size: -1}, 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dst bytes.Buffer
			err := CopyVerified(context.Background(), &dst, strings.NewReader(tc.input), tc.expected, tc.limit)
			if tc.ok {
				if err != nil || dst.String() != tc.input {
					t.Fatalf("copy failed: %v", err)
				}
			} else if !errors.Is(err, ErrIntegrity) {
				t.Fatalf("expected integrity error, got %v", err)
			}
			if int64(dst.Len()) > tc.limit {
				t.Fatal("wrote beyond limit")
			}
		})
	}
}

func TestCancelledCopy(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := CopyVerified(ctx, io.Discard, strings.NewReader("abc"), identity("abc"), 3); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestLargeStream(t *testing.T) {
	const size = 32 << 20
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(zeros{}, size)); err != nil {
		t.Fatal(err)
	}
	expected := Identity{SHA256: hex.EncodeToString(h.Sum(nil)), Size: size}
	if err := CopyVerified(context.Background(), io.Discard, io.LimitReader(zeros{}, size), expected, size); err != nil {
		t.Fatal(err)
	}
}
