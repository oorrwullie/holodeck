// Package artifact contains trusted bulk artifact storage primitives.
package artifact

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

var ErrIntegrity = errors.New("artifact integrity mismatch")

// Identity describes exact immutable bytes, not an authorization credential.
type Identity struct {
	SHA256 string
	Size   int64
}

// CopyVerified streams exact bytes to private staging storage. The caller
// must discard staging on any error and must not publish before success.
// The reader must support cancellation at the transport layer.
func CopyVerified(ctx context.Context, dst io.Writer, src io.Reader, expected Identity, limit int64) error {
	digest, err := hex.DecodeString(expected.SHA256)
	if err != nil || len(digest) != sha256.Size || hex.EncodeToString(digest) != expected.SHA256 {
		return fmt.Errorf("%w: invalid digest", ErrIntegrity)
	}
	if limit <= 0 || expected.Size < 0 || expected.Size > limit {
		return fmt.Errorf("%w: invalid size", ErrIntegrity)
	}
	h := sha256.New()
	n, err := io.CopyBuffer(io.MultiWriter(dst, h), io.LimitReader(contextReader{ctx, src}, expected.Size), make([]byte, 64*1024))
	if err != nil {
		return err
	}
	if n != expected.Size {
		return fmt.Errorf("%w: truncated", ErrIntegrity)
	}
	var extra [1]byte
	nExtra, err := io.ReadFull(contextReader{ctx, src}, extra[:])
	if nExtra != 0 || err != io.EOF {
		if err != nil && err != io.EOF {
			return err
		}
		return fmt.Errorf("%w: excess bytes", ErrIntegrity)
	}
	if hex.EncodeToString(h.Sum(nil)) != expected.SHA256 {
		return fmt.Errorf("%w: digest", ErrIntegrity)
	}
	return ctx.Err()
}

type contextReader struct {
	ctx context.Context
	src io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(p)
}
