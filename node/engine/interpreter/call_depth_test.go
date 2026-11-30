//go:build pglive

package interpreter_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/trufnetwork/kwil-db/node/engine"
)

// TestCallDepthLimit checks that nested action calls stop at the call depth
// limit with an error instead of overflowing the Go stack, which is a fatal
// error that kills the node.
func TestCallDepthLimit(t *testing.T) {
	seeds := []string{
		`CREATE ACTION boom() PUBLIC { boom(); };`,
		`CREATE ACTION nest($n int) PUBLIC {
			if $n > 0 {
				nest($n - 1);
			}
		};`,
		`CREATE ACTION ping($n int) PUBLIC { pong($n); };`,
		`CREATE ACTION pong($n int) PUBLIC { ping($n); };`,
	}

	db := newTestDB(t, nil, nil)

	tests := []struct {
		name   string
		action string
		args   []any
		err    error
	}{
		// boom() calls itself forever.
		{name: "self recursion", action: "boom", err: engine.ErrCallDepthExceeded},
		// ping() and pong() call each other forever.
		{name: "mutual recursion", action: "ping", args: []any{int64(1)}, err: engine.ErrCallDepthExceeded},
		// The top-level call is one level, so nest(n) is n+1 levels deep:
		// nest(63) is exactly at the limit of 64, nest(64) is past it.
		{name: "at the limit", action: "nest", args: []any{int64(63)}},
		{name: "past the limit", action: "nest", args: []any{int64(64)}, err: engine.ErrCallDepthExceeded},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			tx, err := db.BeginTx(ctx)
			require.NoError(t, err)
			defer tx.Rollback(ctx)

			interp := newTestInterp(t, tx, seeds, false)

			// Like other engine errors (type, arithmetic), the limit is a
			// top-level error, so the transaction fails with CodeUnknownError.
			res, err := interp.Call(newEngineCtx("owner"), tx, "", test.action, test.args, nil)
			if test.err != nil {
				require.ErrorIs(t, err, test.err)
				return
			}
			require.NoError(t, err)
			require.NoError(t, res.Error)
		})
	}
}
