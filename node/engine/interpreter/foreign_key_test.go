//go:build pglive

package interpreter_test

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/trufnetwork/kwil-db/common"
	"github.com/trufnetwork/kwil-db/extensions/precompiles"
	"github.com/trufnetwork/kwil-db/node/engine"
)

// Precompiles are registered process-wide, so register it once
// (go test -count=N runs the test again in the same process).
var (
	fkExtOnce sync.Once
	fkExtErr  error
)

func registerForeignKeyExt() error {
	fkExtOnce.Do(func() {
		fkExtErr = precompiles.RegisterPrecompile("fk_test_ext", precompiles.Precompile{})
	})
	return fkExtErr
}

// A foreign key to another namespace reads the referenced keys (a row insert
// shows whether one exists) and constrains the referenced table (its rows can
// no longer be deleted), so it needs SELECT and ALTER on that namespace, not
// just CREATE or ALTER on the statement namespace (IDOS-41).
func Test_ForeignKeyReferencedNamespaceAuthz(t *testing.T) {
	require.NoError(t, registerForeignKeyExt())

	db := newTestDB(t, nil, nil)

	ctx := context.Background()
	tx, err := db.BeginTx(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) // always rollback

	interp := newTestInterp(t, tx, []string{
		`INSERT INTO users (id, name, age) VALUES (1, 'Alice', 30);`,
		`REVOKE SELECT ON main FROM default;`,
		`CREATE NAMESPACE dropbox;`,
		`REVOKE SELECT ON dropbox FROM default;`,
		`CREATE ROLE ddl;`,
		`GRANT CREATE, ALTER ON dropbox TO ddl;`,
		`GRANT ddl TO 'ddl';`,
		`USE fk_test_ext AS fk_ext;`,
	}, true)

	exec := func(caller, stmt string) error {
		return interp.Execute(newEngineCtx(caller), tx, stmt, nil, nil)
	}

	// References within the statement namespace need only CREATE or ALTER on it.
	for _, stmt := range []string{
		`{dropbox}CREATE TABLE target (id INT PRIMARY KEY);`,
		`{dropbox}CREATE TABLE child (id INT PRIMARY KEY REFERENCES target(id));`,
		`{dropbox}CREATE TABLE child2 (id INT PRIMARY KEY REFERENCES dropbox.target(id));`,
		`{dropbox}ALTER TABLE child ADD CONSTRAINT child_fk2 FOREIGN KEY (id) REFERENCES dropbox.target(id);`,
	} {
		require.NoError(t, exec("ddl", stmt), stmt)
	}

	// Every way to declare a foreign key to main, and the owner statement that
	// undoes it once it is allowed.
	refsToMain := []struct {
		name, stmt, undo string
	}{
		{"create inline", `{dropbox}CREATE TABLE probe (id INT PRIMARY KEY REFERENCES main.users(id));`, `{dropbox}DROP TABLE probe;`},
		{"create constraint", `{dropbox}CREATE TABLE probe (id INT PRIMARY KEY, FOREIGN KEY (id) REFERENCES main.users(id));`, `{dropbox}DROP TABLE probe;`},
		{"create named constraint", `{dropbox}CREATE TABLE probe (id INT PRIMARY KEY, CONSTRAINT probe_fk FOREIGN KEY (id) REFERENCES main.users(id));`, `{dropbox}DROP TABLE probe;`},
		{"create second column", `{dropbox}CREATE TABLE probe (id INT PRIMARY KEY REFERENCES target(id), user_id INT REFERENCES main.users(id));`, `{dropbox}DROP TABLE probe;`},
		{"alter add constraint", `{dropbox}ALTER TABLE target ADD CONSTRAINT target_fk FOREIGN KEY (id) REFERENCES main.users(id);`, `{dropbox}ALTER TABLE target DROP CONSTRAINT target_fk;`},
	}

	requireDenied := func(t *testing.T, priv string) {
		for _, ref := range refsToMain {
			err := exec("ddl", ref.stmt)
			require.ErrorIs(t, err, engine.ErrDoesNotHavePrivilege, ref.name)
			require.Contains(t, err.Error(), priv+` on namespace "main"`, ref.name)
		}

		// Nothing reached Postgres: dropbox has only its own foreign keys.
		var fks [][]any
		err := interp.Execute(newEngineCtx(defaultCaller), tx,
			`{info}SELECT table_name, name FROM foreign_keys WHERE namespace = 'dropbox' ORDER BY table_name, name;`,
			nil, func(row *common.Row) error {
				fks = append(fks, row.Values)
				return nil
			})
		require.NoError(t, err)
		require.Equal(t, [][]any{
			{"child", "child_fk2"},
			{"child", "child_id_fkey"},
			{"child2", "child2_id_fkey"},
		}, fks)
	}

	t.Run("no privileges on main", func(t *testing.T) {
		requireDenied(t, "SELECT")
	})

	// IF NOT EXISTS on an existing table creates nothing, so it stays a no-op.
	t.Run("if not exists on existing table", func(t *testing.T) {
		require.NoError(t, exec("ddl", `{dropbox}CREATE TABLE IF NOT EXISTS target (id INT PRIMARY KEY REFERENCES main.users(id));`))
		requireDenied(t, "SELECT")
	})

	require.NoError(t, exec(defaultCaller, `GRANT SELECT ON main TO ddl;`))
	t.Run("select only", func(t *testing.T) {
		requireDenied(t, "ALTER")
	})

	require.NoError(t, exec(defaultCaller, `REVOKE SELECT ON main FROM ddl;`))
	require.NoError(t, exec(defaultCaller, `GRANT ALTER ON main TO ddl;`))
	t.Run("alter only", func(t *testing.T) {
		requireDenied(t, "SELECT")
	})

	require.NoError(t, exec(defaultCaller, `GRANT SELECT ON main TO ddl;`))
	t.Run("select and alter", func(t *testing.T) {
		for _, ref := range refsToMain {
			require.NoError(t, exec("ddl", ref.stmt), ref.name)
			require.NoError(t, exec(defaultCaller, ref.undo), ref.name)
		}
	})

	// The referenced namespace must be one that can be altered, for the owner
	// too: not an extension, not info, not a Postgres schema of the node.
	extCtx := newEngineCtx(defaultCaller)
	extCtx.OverrideAuthz = true
	require.NoError(t, interp.Execute(extCtx, tx, `{fk_ext}CREATE TABLE ext_rows (id INT PRIMARY KEY);`, nil, nil))

	for name, tc := range map[string]struct {
		stmt string
		err  error
	}{
		"extension": {`{dropbox}CREATE TABLE probe (id INT PRIMARY KEY REFERENCES fk_ext.ext_rows(id));`, engine.ErrCannotMutateExtension},
		"info":      {`{dropbox}CREATE TABLE probe (name TEXT PRIMARY KEY REFERENCES info.namespaces(name));`, engine.ErrCannotMutateInfoNamespace},
		"internal":  {`{dropbox}CREATE TABLE probe (id INT PRIMARY KEY REFERENCES kwild_engine.namespaces(id));`, engine.ErrNamespaceNotFound},
	} {
		t.Run("owner to "+name, func(t *testing.T) {
			require.ErrorIs(t, exec(defaultCaller, tc.stmt), tc.err)
		})
	}

	// An extension may still reference itself while it sets up its tables.
	require.NoError(t, interp.Execute(extCtx, tx, `{fk_ext}CREATE TABLE ext_children (id INT PRIMARY KEY REFERENCES fk_ext.ext_rows(id));`, nil, nil))
}
