package repository

import (
	"context"
	"errors"
	"strings"

	"git.sharegap.net/cascadia/drydock/internal/workspacesnapshot"
)

// ErrNoCommit reports that the exact checkout or requested commit is absent.
var ErrNoCommit = workspacesnapshot.ErrNoCommit

// SnapshotCommit copies regular committed files from ref (default HEAD) into
// private storage without writing refs or reading the live working files.
// It uses the opened repository's configured path, so callers requiring
// checkout-handle semantics must not use it with a swappable checkout path.
func (r *Root) SnapshotCommit(ctx context.Context, ref string) (*Snapshot, error) {
	if r == nil || r.snapshots == nil {
		return nil, ErrInvalidRoot
	}
	if strings.TrimSpace(ref) == "" {
		ref = r.ref
		if ref == "" {
			ref = "HEAD"
		}
	}
	snapshot, err := r.snapshots.CreateGitCopy(ctx, r.path, ref, workspacesnapshot.MutableCopyOptions{Allowlist: r.allowlist})
	if err != nil {
		if errors.Is(err, workspacesnapshot.ErrNoCommit) {
			return nil, ErrNoCommit
		}
		return nil, translateError(err)
	}
	return &Snapshot{rootID: r.id, inner: snapshot}, nil
}
