//go:build pglive

package interpreter_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
	"github.com/trufnetwork/kwil-db/common"
	"github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/node/engine"
	"github.com/trufnetwork/kwil-db/node/engine/interpreter"
	"github.com/trufnetwork/kwil-db/node/pg"
	"github.com/trufnetwork/kwil-db/node/types/sql"
)

const (
	pgCheckViolation  = "23514"
	includeTestTables = false
	textArrayTable    = "CREATE TABLE t (id INT PRIMARY KEY, v TEXT[]);"
	oneDimensionRow   = "INSERT INTO t (id, v) VALUES (9, ARRAY['a','b']);"
)

type elementType struct {
	name string
	// expressions and texts hold the same two elements, as SQL and as they
	// appear in the string form of an array.
	expressions [2]string
	texts       [2]string
	withNull    any // what {first,NULL,second} reads back as
}

var elementTypes = []elementType{
	{
		name:        "text",
		expressions: [2]string{"'a'", "'b'"},
		texts:       [2]string{"a", "b"},
		withNull:    []*string{ptrTo("a"), nil, ptrTo("b")},
	},
	{
		name:        "int8",
		expressions: [2]string{"1", "2"},
		texts:       [2]string{"1", "2"},
		withNull:    []*int64{ptrTo[int64](1), nil, ptrTo[int64](2)},
	},
	{
		name:        "bool",
		expressions: [2]string{"true", "false"},
		texts:       [2]string{"true", "false"},
		withNull:    []*bool{ptrTo(true), nil, ptrTo(false)},
	},
	{
		name:        "uuid",
		expressions: [2]string{"'d3b3b3b3-3b3b-3b3b-3b3b-3b3b3b3b3b3b'::uuid", "'e3b3b3b3-3b3b-3b3b-3b3b-3b3b3b3b3b3b'::uuid"},
		texts:       [2]string{"d3b3b3b3-3b3b-3b3b-3b3b-3b3b3b3b3b3b", "e3b3b3b3-3b3b-3b3b-3b3b-3b3b3b3b3b3b"},
		withNull:    []*types.UUID{mustUUID("d3b3b3b3-3b3b-3b3b-3b3b-3b3b3b3b3b3b"), nil, mustUUID("e3b3b3b3-3b3b-3b3b-3b3b-3b3b3b3b3b3b")},
	},
	{
		name:        "bytea",
		expressions: [2]string{"0x61", "0x62"},
		texts:       [2]string{"a", "b"},
		withNull:    [][]byte{[]byte("a"), nil, []byte("b")},
	},
	{
		name:        "numeric(10,2)",
		expressions: [2]string{"1.50::numeric(10,2)", "2.25::numeric(10,2)"},
		texts:       [2]string{"1.50", "2.25"},
		withNull:    []*types.Decimal{mustExplicitDecimal("1.50", 10, 2), nil, mustExplicitDecimal("2.25", 10, 2)},
	},
}

func ptrTo[T any](value T) *T {
	return &value
}

func (e elementType) table() string {
	return fmt.Sprintf("CREATE TABLE t (id INT PRIMARY KEY, v %s[]);", e.name)
}

func (e elementType) insertNestedConstructor() string {
	return fmt.Sprintf("INSERT INTO t (id, v) VALUES (1, ARRAY[ARRAY[%s],ARRAY[%s]]);", e.expressions[0], e.expressions[1])
}

func (e elementType) insertCastVariable() string {
	return fmt.Sprintf("INSERT INTO t (id, v) VALUES (1, $x::%s[]);", e.name)
}

func (e elementType) twoDimensions() string {
	return fmt.Sprintf("{{%s},{%s}}", e.texts[0], e.texts[1])
}

func (e elementType) zeroLowerBound() string {
	return fmt.Sprintf("[0:1]={%s,%s}", e.texts[0], e.texts[1])
}

// arrayTest runs statements in one block transaction, each in a transaction
// of its own as block execution does.
type arrayTest struct {
	*testing.T
	tx     sql.PreparedTx
	interp *interpreter.ThreadSafeInterpreter
}

func newArrayTestDB(t *testing.T) *pg.DB {
	return newTestDB(t, nil, func(schema string) bool { return schema == "main" })
}

func beginArrayTest(t *testing.T, db *pg.DB, seeds ...string) *arrayTest {
	tx, err := db.BeginPreparedTx(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { tx.Rollback(context.Background()) })
	return &arrayTest{T: t, tx: tx, interp: newTestInterp(t, tx, seeds, includeTestTables)}
}

func (a *arrayTest) inNestedTx(run func(tx sql.DB) error) error {
	ctx := context.Background()
	nested, err := a.tx.BeginTx(ctx)
	require.NoError(a, err)
	if err := run(nested); err != nil {
		require.NoError(a, nested.Rollback(ctx))
		return err
	}
	return nested.Commit(ctx)
}

func (a *arrayTest) execute(stmt string, vars map[string]any) error {
	return a.inNestedTx(func(tx sql.DB) error {
		return a.interp.Execute(newEngineCtx(defaultCaller), tx, stmt, vars, nil)
	})
}

func (a *arrayTest) queryPastEngine(query string) any {
	result, err := a.tx.Execute(context.Background(), query)
	require.NoError(a, err)
	require.Len(a, result.Rows, 1)
	return result.Rows[0][0]
}

func (a *arrayTest) requireOnlySupportedArrays(table, column string) {
	unsupported := a.queryPastEngine(fmt.Sprintf(
		"SELECT count(*) FROM main.%[1]s WHERE array_ndims(%[2]s) > 1 OR array_lower(%[2]s, 1) <> 1", table, column))
	require.EqualValues(a, 0, unsupported)
}

func (a *arrayTest) requireRefusedByCheck(err error) {
	var pgErr *pgconn.PgError
	require.ErrorAs(a, err, &pgErr)
	require.Equal(a, pgCheckViolation, pgErr.Code)
}

func (a *arrayTest) readOnlyRow(query string) *common.Row {
	var rows []*common.Row
	err := a.interp.Execute(newEngineCtx(defaultCaller), a.tx, query, nil, func(row *common.Row) error {
		rows = append(rows, row)
		return nil
	})
	require.NoError(a, err)
	require.Len(a, rows, 1)
	return rows[0]
}

func Test_NestedArrayConstructorRefused(t *testing.T) {
	db := newArrayTestDB(t)
	for _, element := range elementTypes {
		t.Run(element.name, func(t *testing.T) {
			test := beginArrayTest(t, db, element.table())

			err := test.execute(element.insertNestedConstructor(), nil)
			require.ErrorIs(t, err, engine.ErrArrayDimensionality)
			test.requireOnlySupportedArrays("t", "v")
		})
	}
}

func Test_ArrayCastRefused(t *testing.T) {
	type testcase struct {
		name string
		stmt string
		vars map[string]any
	}

	db := newArrayTestDB(t)
	for _, element := range elementTypes {
		tests := []testcase{
			{
				name: "literal with two dimensions",
				stmt: fmt.Sprintf("INSERT INTO t (id, v) VALUES (1, '%s'::%s[]);", element.twoDimensions(), element.name),
			},
			{
				name: "variable with two dimensions",
				stmt: element.insertCastVariable(),
				vars: map[string]any{"x": element.twoDimensions()},
			},
			{
				name: "variable with lower bound 0",
				stmt: element.insertCastVariable(),
				vars: map[string]any{"x": element.zeroLowerBound()},
			},
		}
		if element.name == "text" {
			tests = append(tests,
				testcase{
					name: "literal with three dimensions",
					stmt: "INSERT INTO t (id, v) VALUES (1, '{{{a}}}'::text[]);",
				},
				testcase{
					name: "variable with lower bound 2",
					stmt: element.insertCastVariable(),
					vars: map[string]any{"x": "[2:3]={a,b}"},
				},
			)
		}

		for _, tt := range tests {
			t.Run(element.name+" "+tt.name, func(t *testing.T) {
				test := beginArrayTest(t, db, element.table())

				test.requireRefusedByCheck(test.execute(tt.stmt, tt.vars))
				test.requireOnlySupportedArrays("t", "v")
			})
		}
	}
}

func Test_UnsupportedArrayRefusedFromAnyExpression(t *testing.T) {
	twoDimensions := map[string]any{"x": "{{a},{b}}"}
	tests := []struct {
		name string
		stmt string
		vars map[string]any
	}{
		{
			name: "update",
			stmt: "UPDATE t SET v = $x::text[] WHERE id = 9;",
			vars: twoDimensions,
		},
		{
			name: "upsert",
			stmt: "INSERT INTO t (id, v) VALUES (9, ARRAY['c']) ON CONFLICT (id) DO UPDATE SET v = $x::text[];",
			vars: twoDimensions,
		},
		{
			name: "array_cat",
			stmt: "INSERT INTO t (id, v) VALUES (1, array_cat(ARRAY['a'], '{{b}}'::text[]));",
		},
		{
			name: "text column",
			stmt: "INSERT INTO t (id, v) SELECT id, raw::text[] FROM raw_arrays;",
		},
		{
			name: "array variables behind NULL in coalesce",
			stmt: "INSERT INTO t (id, v) VALUES (1, ARRAY[coalesce(NULL, $x), coalesce(NULL, $x)]);",
			vars: map[string]any{"x": ptrArr("a", "b")},
		},
		{
			name: "string behind NULL in coalesce",
			stmt: "INSERT INTO t (id, v) VALUES (1, coalesce(NULL, '{{a},{b}}', ARRAY['q']));",
		},
		{
			name: "array behind NULL in CASE",
			stmt: "INSERT INTO t (id, v) VALUES (1, ARRAY[CASE WHEN false THEN NULL ELSE ARRAY['a'] END]);",
		},
		{
			name: "string behind NULL in CASE",
			stmt: "UPDATE t SET v = CASE WHEN false THEN NULL WHEN false THEN v ELSE '{{a},{b}}' END WHERE id = 9;",
		},
		{
			name: "array behind NULL in UNION",
			stmt: "INSERT INTO t (id, v) SELECT 1, ARRAY[(SELECT NULL UNION SELECT v FROM t LIMIT 1)];",
		},
	}

	seeds := []string{
		textArrayTable,
		oneDimensionRow,
		"CREATE TABLE raw_arrays (id INT PRIMARY KEY, raw TEXT);",
		"INSERT INTO raw_arrays (id, raw) VALUES (1, '{{a},{b}}');",
		"CREATE ACTION put($s text) public { INSERT INTO t (id, v) VALUES (1, $s::text[]); };",
	}
	requireUnchanged := func(test *arrayTest) {
		test.requireOnlySupportedArrays("t", "v")
		require.Equal(test, "{a,b}", test.queryPastEngine("SELECT v::text FROM main.t"))
	}

	db := newArrayTestDB(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			test := beginArrayTest(t, db, seeds...)

			test.requireRefusedByCheck(test.execute(tt.stmt, tt.vars))
			requireUnchanged(test)
		})
	}

	t.Run("action parameter", func(t *testing.T) {
		test := beginArrayTest(t, db, seeds...)

		err := test.inNestedTx(func(tx sql.DB) error {
			result, err := test.interp.Call(newEngineCtx(defaultCaller), tx, "", "put", []any{"{{a},{b}}"}, nil)
			require.NoError(test, err)
			return result.Error
		})
		test.requireRefusedByCheck(err)
		requireUnchanged(test)
	})
}

func Test_ArrayColumnDefaults(t *testing.T) {
	tests := []struct {
		name         string
		defaultValue string
		want         any // nil when the insert is refused
	}{
		{name: "cast with two dimensions", defaultValue: "'{{a},{b}}'::text[]"},
		{name: "nested constructor", defaultValue: "ARRAY[ARRAY['a'],ARRAY['b']]"},
		{name: "string with two dimensions", defaultValue: "'{{a},{b}}'"},
		{name: "cast with one dimension", defaultValue: "'{a,b}'::text[]", want: ptrArr("a", "b")},
		{name: "constructor", defaultValue: "ARRAY['a','b']", want: ptrArr("a", "b")},
		{name: "empty array", defaultValue: "ARRAY[]::text[]", want: []*string{}},
	}

	db := newArrayTestDB(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			test := beginArrayTest(t, db,
				fmt.Sprintf("CREATE TABLE d (id INT PRIMARY KEY, v TEXT[] DEFAULT %s);", tt.defaultValue))

			err := test.execute("INSERT INTO d (id) VALUES (1);", nil)
			test.requireOnlySupportedArrays("d", "v")
			if tt.want == nil {
				test.requireRefusedByCheck(err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, test.readOnlyRow("SELECT v FROM d;").Values[0])
		})
	}
}

func Test_AddedArrayColumn(t *testing.T) {
	test := beginArrayTest(t, newArrayTestDB(t), textArrayTable, "ALTER TABLE t ADD COLUMN w INT8[];")

	test.requireRefusedByCheck(test.execute("INSERT INTO t (id, w) VALUES (1, '{{1},{2}}'::int8[]);", nil))
	test.requireOnlySupportedArrays("t", "w")

	require.NoError(t, test.execute("INSERT INTO t (id, w) VALUES (1, ARRAY[1,2]);", nil))
	require.Equal(t, ptrArr[int64](1, 2), test.readOnlyRow("SELECT w FROM t;").Values[0])
}

func Test_OneDimensionalArraysStored(t *testing.T) {
	db := newArrayTestDB(t)
	for _, element := range elementTypes {
		t.Run(element.name+" variable", func(t *testing.T) {
			test := beginArrayTest(t, db, element.table())

			withNull := fmt.Sprintf("{%s,NULL,%s}", element.texts[0], element.texts[1])
			require.NoError(t, test.execute(element.insertCastVariable(), map[string]any{"x": withNull}))

			row := test.readOnlyRow("SELECT v FROM t;")
			require.Equal(t, element.withNull, row.Values[0])
			require.Equal(t, element.name+"[]", row.ColumnTypes[0].String())
		})
	}

	tests := []struct {
		name  string
		value string
		want  any
	}{
		{name: "empty string array", value: "'{}'::text[]", want: []*string{}},
		{name: "explicit bounds from 1", value: "'[1:2]={a,b}'::text[]", want: ptrArr("a", "b")},
		{name: "NULL", value: "NULL", want: nil},
		{name: "array to array cast", value: "ARRAY[1,2]::text[]", want: ptrArr("1", "2")},
		{name: "array_prepend", value: "array_prepend('a', ARRAY['b'])", want: ptrArr("a", "b")},
		{name: "array_append", value: "array_append(ARRAY['a'], 'b')", want: ptrArr("a", "b")},
		{name: "array_cat", value: "array_cat(ARRAY['a'], ARRAY['b'])", want: ptrArr("a", "b")},
		{name: "slice", value: "(ARRAY['a','b','c'])[2:3]", want: ptrArr("b", "c")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			test := beginArrayTest(t, db, textArrayTable)

			require.NoError(t, test.execute(fmt.Sprintf("INSERT INTO t (id, v) VALUES (1, %s);", tt.value), nil))
			require.Equal(t, tt.want, test.readOnlyRow("SELECT v FROM t;").Values[0])
		})
	}

	for _, constraints := range []string{"NOT NULL UNIQUE", "CHECK (array_length(v) > 1)"} {
		t.Run("column with "+constraints, func(t *testing.T) {
			test := beginArrayTest(t, db, fmt.Sprintf("CREATE TABLE t (id INT PRIMARY KEY, v TEXT[] %s);", constraints))

			require.NoError(t, test.execute(oneDimensionRow, nil))
			require.Equal(t, ptrArr("a", "b"), test.readOnlyRow("SELECT v FROM t;").Values[0])
		})
	}
}

func Test_BlockCommitsAfterRefusedArray(t *testing.T) {
	db := newArrayTestDB(t)
	for _, element := range elementTypes {
		t.Run(element.name, func(t *testing.T) {
			test := beginArrayTest(t, db, element.table())

			require.ErrorIs(t, test.execute(element.insertNestedConstructor(), nil), engine.ErrArrayDimensionality)
			for _, unsupported := range []string{element.twoDimensions(), element.zeroLowerBound()} {
				test.requireRefusedByCheck(test.execute(element.insertCastVariable(), map[string]any{"x": unsupported}))
			}

			oneDimension := fmt.Sprintf("{%s,NULL,%s}", element.texts[0], element.texts[1])
			require.NoError(t, test.execute(element.insertCastVariable(), map[string]any{"x": oneDimension}))
			require.Equal(t, element.withNull, test.readOnlyRow("SELECT v FROM t;").Values[0])

			changes := make(chan any, 1)
			go func() {
				for range changes {
				}
			}()
			_, err := test.tx.Precommit(context.Background(), changes)
			require.NoError(t, err)
		})
	}
}
