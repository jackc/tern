package migrate_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/tern/v2/migrate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var versionTable string = "schema_version_non_default"

func connectConn(t testing.TB) *pgx.Conn {
	prepareDatabase(t)

	conn, err := pgx.Connect(context.Background(), os.Getenv("MIGRATE_TEST_CONN_STRING"))
	assert.NoError(t, err)

	var currentUser string
	err = conn.QueryRow(context.Background(), "select current_user").Scan(&currentUser)
	assert.NoError(t, err)
	_, err = conn.Exec(context.Background(), fmt.Sprintf("drop schema if exists %s cascade", currentUser))
	assert.NoError(t, err)

	return conn
}

func prepareDatabase(t testing.TB) {
	connString, _ := os.LookupEnv("MIGRATE_TEST_DATABASE")
	require.NotEqualf(t, "", connString, "MIGRATE_TEST_DATABASE must be set")

	cmd := exec.Command("dropdb", connString)
	output, err := cmd.CombinedOutput()
	require.NoErrorf(t, err, "dropdb failed with output: %s", string(output))

	cmd = exec.Command("createdb", connString)
	output, err = cmd.CombinedOutput()
	require.NoErrorf(t, err, "createdb failed with output: %s", string(output))
}

func currentVersion(t testing.TB, conn *pgx.Conn) int32 {
	var n int32
	err := conn.QueryRow(context.Background(), "select version from "+versionTable).Scan(&n)
	assert.NoError(t, err)
	return n
}

func mustExec(t testing.TB, conn *pgx.Conn, sql string, arguments ...interface{}) pgconn.CommandTag {
	commandTag, err := conn.Exec(context.Background(), sql, arguments...)
	assert.NoError(t, err)
	return commandTag
}

func tableExists(t testing.TB, conn *pgx.Conn, tableName string) bool {
	var exists bool
	err := conn.QueryRow(
		context.Background(),
		"select exists(select 1 from information_schema.tables where table_catalog=current_database() and table_name=$1)",
		tableName,
	).Scan(&exists)
	assert.NoError(t, err)
	return exists
}

func createEmptyMigrator(t testing.TB, conn *pgx.Conn) *migrate.Migrator {
	var err error
	m, err := migrate.NewMigrator(context.Background(), conn, versionTable)
	assert.NoError(t, err)
	return m
}

func createSampleMigrator(t testing.TB, conn *pgx.Conn) *migrate.Migrator {
	m := createEmptyMigrator(t, conn)
	m.AppendMigration("Create t1", "create table t1(id serial);", "drop table t1;")
	m.AppendMigration("Create t2", "create table t2(id serial);", "drop table t2;")
	m.AppendMigration("Create t3", "create table t3(id serial);", "drop table t3;")
	return m
}

func createGoFuncMigrator(t testing.TB, conn *pgx.Conn) *migrate.Migrator {
	m := createEmptyMigrator(t, conn)
	m.Migrations = []*migrate.Migration{
		{
			Sequence: 1,
			Name:     "Create t1",
			UpFunc: func(ctx context.Context, conn *pgx.Conn) error {
				_, err := conn.Exec(ctx, "create table t1(id serial);")
				return err
			},
			DownFunc: func(ctx context.Context, conn *pgx.Conn) error {
				_, err := conn.Exec(ctx, "drop table t1;")
				return err
			},
		},
		{
			Sequence: 2,
			Name:     "Create t2",
			UpFunc: func(ctx context.Context, conn *pgx.Conn) error {
				_, err := conn.Exec(ctx, "create table t2(id serial);")
				return err
			},
			DownFunc: func(ctx context.Context, conn *pgx.Conn) error {
				_, err := conn.Exec(ctx, "drop table t2;")
				return err
			},
		},
		{
			Sequence: 3,
			Name:     "Create t3",
			UpFunc: func(ctx context.Context, conn *pgx.Conn) error {
				_, err := conn.Exec(ctx, "create table t3(id serial);")
				return err
			},
			DownFunc: func(ctx context.Context, conn *pgx.Conn) error {
				_, err := conn.Exec(ctx, "drop table t3;")
				return err
			},
		},
	}
	return m
}

func createMixedSQLAndGoFuncMigrator(t testing.TB, conn *pgx.Conn) *migrate.Migrator {
	m := createEmptyMigrator(t, conn)
	m.Migrations = []*migrate.Migration{
		{
			Sequence: 1,
			Name:     "Create t1",
			UpFunc: func(ctx context.Context, conn *pgx.Conn) error {
				_, err := conn.Exec(ctx, "create table t1(id serial);")
				return err
			},
			DownSQL: "drop table t1;",
		},
		{
			Sequence: 2,
			Name:     "Create t2",
			UpSQL:    "create table t2(id serial);",
			DownFunc: func(ctx context.Context, conn *pgx.Conn) error {
				_, err := conn.Exec(ctx, "drop table t2;")
				return err
			},
		},
	}
	return m
}

func TestNewMigrator(t *testing.T) {
	conn := connectConn(t)
	defer conn.Close(context.Background())

	// Initial run
	m, err := migrate.NewMigrator(context.Background(), conn, versionTable)
	assert.NoError(t, err)

	// Creates version table
	schemaVersionExists := tableExists(t, conn, versionTable)
	require.True(t, schemaVersionExists)

	// Succeeds when version table is already created
	m, err = migrate.NewMigrator(context.Background(), conn, versionTable)
	assert.NoError(t, err)

	initialVersion, err := m.GetCurrentVersion(context.Background())
	assert.NoError(t, err)
	require.EqualValues(t, 0, initialVersion)
}

func TestMigrationValidation(t *testing.T) {
	conn := connectConn(t)
	defer conn.Close(context.Background())

	t.Run("must not specify both UpSQL and UpFunc", func(t *testing.T) {
		m := createEmptyMigrator(t, conn)
		m.Migrations = []*migrate.Migration{
			{
				Sequence: 1, Name: "M1",
				UpSQL: "create table t1(id serial);",
				UpFunc: func(ctx context.Context, conn *pgx.Conn) error {
					_, err := conn.Exec(ctx, "create table t1(id serial);")
					return err
				},
			},
		}
		err := m.Migrate(context.Background())
		assert.Error(t, err)
		assert.EqualError(t, err, "cannot specify both UpSQL and UpFunc for a migration")
	})

	t.Run("must specify either UpSQL or UpFunc", func(t *testing.T) {
		m := createEmptyMigrator(t, conn)
		m.Migrations = []*migrate.Migration{
			{
				Sequence: 1, Name: "M1",
			},
		}
		err := m.Migrate(context.Background())
		assert.Error(t, err)
		assert.EqualError(t, err, "must specify either UpSQL or UpFunc for a migration")
	})

	t.Run("must not specify both DownSQL and DownFunc", func(t *testing.T) {
		m := createEmptyMigrator(t, conn)
		m.Migrations = []*migrate.Migration{
			{
				Sequence: 1, Name: "M1",
				UpSQL:   "create table t1(id serial);",
				DownSQL: "drop table t1;",
				DownFunc: func(ctx context.Context, conn *pgx.Conn) error {
					_, err := conn.Exec(ctx, "drop table t1;")
					return err
				},
			},
		}
		err := m.Migrate(context.Background())
		assert.Error(t, err)
		assert.EqualError(t, err, "cannot specify both DownSQL and DownFunc for a migration")
	})
}

func TestAppendMigration(t *testing.T) {
	conn := connectConn(t)
	defer conn.Close(context.Background())
	m := createEmptyMigrator(t, conn)

	name := "Create t"
	upSQL := "create t..."
	downSQL := "drop t..."
	m.AppendMigration(name, upSQL, downSQL)

	assert.Len(t, m.Migrations, 1)
	assert.Equal(t, m.Migrations[0].Name, name)
	assert.Equal(t, m.Migrations[0].UpSQL, upSQL)
	assert.Equal(t, m.Migrations[0].DownSQL, downSQL)
}

func TestLoadMigrationsMissingDirectory(t *testing.T) {
	conn := connectConn(t)
	defer conn.Close(context.Background())
	m := createEmptyMigrator(t, conn)

	err := m.LoadMigrations(os.DirFS("testdata/invalid"))
	require.EqualError(t, err, "stat .: no such file or directory")
}

func TestLoadMigrationsEmptyDirectory(t *testing.T) {
	conn := connectConn(t)
	defer conn.Close(context.Background())
	m := createEmptyMigrator(t, conn)

	err := m.LoadMigrations(os.DirFS("testdata/empty"))
	require.EqualError(t, err, "migrations not found")
}

func TestFindMigrationsWithGaps(t *testing.T) {
	_, err := migrate.FindMigrations(os.DirFS("testdata/gap"))
	require.EqualError(t, err, "Missing migration 2")
}

func TestFindMigrationsUnsorted(t *testing.T) {
	migrations, err := migrate.FindMigrations(os.DirFS("testdata/unsorted"))

	require.NoError(t, err)

	require.Len(t, migrations, 10)

	assert.Equal(t, "1_empty.sql", migrations[0])
	assert.Equal(t, "2_empty.sql", migrations[1])
	assert.Equal(t, "3_empty.sql", migrations[2])
	assert.Equal(t, "4_empty.sql", migrations[3])
	assert.Equal(t, "5_empty.sql", migrations[4])
	assert.Equal(t, "6_empty.sql", migrations[5])
	assert.Equal(t, "7_empty.sql", migrations[6])
	assert.Equal(t, "8_empty.sql", migrations[7])
	assert.Equal(t, "9_empty.sql", migrations[8])
	assert.Equal(t, "10_empty.sql", migrations[9])
}

func TestFindMigrationsWithDuplicate(t *testing.T) {
	_, err := migrate.FindMigrations(os.DirFS("testdata/duplicate"))
	require.EqualError(t, err, "Duplicate migration 2")
}

func TestLoadMigrations(t *testing.T) {
	conn := connectConn(t)
	defer conn.Close(context.Background())
	m := createEmptyMigrator(t, conn)

	m.Data = map[string]interface{}{"prefix": "foo"}
	err := m.LoadMigrations(os.DirFS("testdata/sample"))
	require.NoError(t, err)
	require.Len(t, m.Migrations, 6)

	assert.Equal(t, "001_create_t1.sql", m.Migrations[0].Name)
	assert.Equal(t, `create table t1(
  id serial primary key
);`, m.Migrations[0].UpSQL)
	assert.Equal(t, "drop table t1;", m.Migrations[0].DownSQL)

	assert.Equal(t, "002_create_t2.sql", m.Migrations[1].Name)
	assert.Equal(t, `create table t2(
  id serial primary key
);`, m.Migrations[1].UpSQL)
	assert.Equal(t, "drop table t2;", m.Migrations[1].DownSQL)

	assert.Equal(t, "003_irreversible.sql", m.Migrations[2].Name)
	assert.Equal(t, "drop table t2;", m.Migrations[2].UpSQL)
	assert.Equal(t, "", m.Migrations[2].DownSQL)

	assert.Equal(t, "004_data_interpolation.sql", m.Migrations[3].Name)
	assert.Equal(t, "create table foo_bar(id serial primary key);", m.Migrations[3].UpSQL)
	assert.Equal(t, "drop table foo_bar;", m.Migrations[3].DownSQL)

	assert.Equal(t, "006_sprig.sql", m.Migrations[5].Name)
	assert.Equal(t, "create table baz_42(id serial primary key);", m.Migrations[5].UpSQL)
	assert.Equal(t, "drop table baz_42;", m.Migrations[5].DownSQL)
}

func TestLoadMigrationsNoForward(t *testing.T) {
	conn := connectConn(t)
	defer conn.Close(context.Background())

	m, err := migrate.NewMigrator(context.Background(), conn, versionTable)
	assert.NoError(t, err)

	m.Data = map[string]interface{}{"prefix": "foo"}
	err = m.LoadMigrations(os.DirFS("testdata/noforward"))
	require.Equal(t, migrate.ErrNoFwMigration, err)
}

func TestMigrate(t *testing.T) {
	conn := connectConn(t)
	defer conn.Close(context.Background())
	m := createSampleMigrator(t, conn)

	err := m.Migrate(context.Background())
	assert.NoError(t, err)
	currentVersion := currentVersion(t, conn)
	assert.EqualValues(t, 3, currentVersion)
}

// TestMigrateToSkipsAdvisoryLockWhenAtTarget proves that calling MigrateTo
// against a database already at the target version does not contend on the
// migrations advisory lock. The mechanism: hold the advisory lock from a
// separate connection and call MigrateTo with a bounded context — without
// the fast path it would block on pg_advisory_lock until the deadline; with
// it the call returns immediately.
func TestMigrateToSkipsAdvisoryLockWhenAtTarget(t *testing.T) {
	conn := connectConn(t)
	defer conn.Close(context.Background())
	m := createSampleMigrator(t, conn)

	// Bring the schema to the highest available version through the regular path.
	require.NoError(t, m.Migrate(context.Background()))

	// Hold tern's advisory lock from a second session. The lock id is
	// the same private constant tern uses internally; if MigrateTo took
	// the lock again, it would block on this until the test times out.
	connStr, ok := os.LookupEnv("MIGRATE_TEST_CONN_STRING")
	require.True(t, ok, "MIGRATE_TEST_CONN_STRING must be set")
	lockConn, err := pgx.Connect(context.Background(), connStr)
	require.NoError(t, err)
	defer lockConn.Close(context.Background())
	const ternLockNum = int64(9628173550095224)
	_, err = lockConn.Exec(context.Background(), "select pg_advisory_lock($1)", ternLockNum)
	require.NoError(t, err)
	defer func() {
		_, _ = lockConn.Exec(context.Background(), "select pg_advisory_unlock($1)", ternLockNum)
	}()

	// Bound the call so a regression manifests as a clear failure rather than a hang.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	err = m.MigrateTo(ctx, 3)
	require.NoError(t, err)
	require.Less(t, time.Since(start), 2*time.Second,
		"MigrateTo at target should not contend on the advisory lock")

	// Migrate should behave identically (it delegates to MigrateTo).
	start = time.Now()
	require.NoError(t, m.Migrate(ctx))
	require.Less(t, time.Since(start), 2*time.Second,
		"Migrate at target should not contend on the advisory lock")
}

// holdTernAdvisoryLock takes tern's advisory lock from a separate session until the test ends.
func holdTernAdvisoryLock(t *testing.T) {
	connStr, ok := os.LookupEnv("MIGRATE_TEST_CONN_STRING")
	require.True(t, ok, "MIGRATE_TEST_CONN_STRING must be set")
	lockConn, err := pgx.Connect(context.Background(), connStr)
	require.NoError(t, err)
	// Closing the session releases the lock.
	t.Cleanup(func() { lockConn.Close(context.Background()) })

	const ternLockNum = int64(9628173550095224)
	_, err = lockConn.Exec(context.Background(), "select pg_advisory_lock($1)", ternLockNum)
	require.NoError(t, err)
}

func TestMigratorDefaultLockerWaitsForAdvisoryLock(t *testing.T) {
	// Setup
	conn := connectConn(t)
	defer conn.Close(context.Background())
	holdTernAdvisoryLock(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	// Act
	_, err := migrate.NewMigratorEx(ctx, conn, versionTable, &migrate.MigratorOptions{})

	// Check
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestMigratorNopLockerIgnoresAdvisoryLock(t *testing.T) {
	// Setup
	conn := connectConn(t)
	defer conn.Close(context.Background())
	holdTernAdvisoryLock(t)
	// Bound the calls so a regression fails clearly instead of hanging.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Act
	m, newErr := migrate.NewMigratorEx(ctx, conn, versionTable, &migrate.MigratorOptions{Locker: migrate.NopLocker{}})
	require.NoError(t, newErr)
	m.AppendMigration("Create t1", "create table t1(id serial);", "drop table t1;")
	migrateErr := m.MigrateTo(ctx, 1)
	versionAfterMigrate := currentVersion(t, conn)
	setVersionErr := m.SetVersion(ctx, 0)

	// Check
	require.NoError(t, migrateErr)
	require.EqualValues(t, 1, versionAfterMigrate)
	require.NoError(t, setVersionErr)
	require.EqualValues(t, 0, currentVersion(t, conn))
}

type recordingLocker struct {
	calls     []string
	conns     []*pgx.Conn
	lockErr   error
	unlockErr error
	onLock    func() // called after Lock is recorded, if set

	// State of the context passed to the last Unlock, taken at the time of the call.
	unlockCtxErr      error
	unlockHasDeadline bool
}

func (l *recordingLocker) Lock(ctx context.Context, conn *pgx.Conn) error {
	l.calls = append(l.calls, "lock")
	l.conns = append(l.conns, conn)
	if l.onLock != nil {
		l.onLock()
	}
	return l.lockErr
}

func (l *recordingLocker) Unlock(ctx context.Context, conn *pgx.Conn) error {
	l.calls = append(l.calls, "unlock")
	l.conns = append(l.conns, conn)
	l.unlockCtxErr = ctx.Err()
	_, l.unlockHasDeadline = ctx.Deadline()
	return l.unlockErr
}

func TestMigratorCustomLockerWrapsEachOperation(t *testing.T) {
	// Setup
	conn := connectConn(t)
	defer conn.Close(context.Background())
	ctx := context.Background()
	locker := &recordingLocker{}

	// Act
	m, err := migrate.NewMigratorEx(ctx, conn, versionTable, &migrate.MigratorOptions{Locker: locker})
	require.NoError(t, err)
	m.AppendMigration("Create t1", "create table t1(id serial);", "drop table t1;")
	require.NoError(t, m.MigrateTo(ctx, 1))
	require.NoError(t, m.SetVersion(ctx, 0))

	// Check: NewMigratorEx, MigrateTo and SetVersion each lock and unlock once on the Migrator's connection.
	assert.Equal(t, []string{"lock", "unlock", "lock", "unlock", "lock", "unlock"}, locker.calls)
	for _, c := range locker.conns {
		assert.Same(t, conn, c)
	}
}

func TestMigratorCustomLockerLockError(t *testing.T) {
	// Setup
	conn := connectConn(t)
	defer conn.Close(context.Background())
	ctx := context.Background()
	locker := &recordingLocker{}
	m, err := migrate.NewMigratorEx(ctx, conn, versionTable, &migrate.MigratorOptions{Locker: locker})
	require.NoError(t, err)
	m.AppendMigration("Create t1", "create table t1(id serial);", "drop table t1;")
	locker.calls = nil
	locker.lockErr = errors.New("lock failed")

	// Act
	err = m.MigrateTo(ctx, 1)

	// Check
	require.ErrorIs(t, err, locker.lockErr)
	assert.Equal(t, []string{"lock"}, locker.calls, "Unlock must not be called when Lock fails")
	require.EqualValues(t, 0, currentVersion(t, conn))
}

func TestMigratorCustomLockerUnlockError(t *testing.T) {
	ctx := context.Background()
	conn := connectConn(t)
	defer conn.Close(ctx)
	locker := &recordingLocker{}
	m, err := migrate.NewMigratorEx(ctx, conn, versionTable, &migrate.MigratorOptions{Locker: locker})
	require.NoError(t, err)

	locker.unlockErr = errors.New("unlock failed")
	require.Same(t, locker.unlockErr, m.SetVersion(ctx, 1))
	require.EqualValues(t, 1, currentVersion(t, conn))
}

func TestMigratorCustomLockerUnlocksAfterCancel(t *testing.T) {
	// The caller's context is canceled while the lock is held. Each operation must still call Unlock, with a context
	// that is not canceled and has a deadline.
	tests := []struct {
		name string
		act  func(ctx context.Context, conn *pgx.Conn, opts *migrate.MigratorOptions, m *migrate.Migrator) error
	}{
		{
			name: "NewMigratorEx",
			act: func(ctx context.Context, conn *pgx.Conn, opts *migrate.MigratorOptions, m *migrate.Migrator) error {
				_, err := migrate.NewMigratorEx(ctx, conn, versionTable, opts)
				return err
			},
		},
		{
			name: "MigrateTo",
			act: func(ctx context.Context, conn *pgx.Conn, opts *migrate.MigratorOptions, m *migrate.Migrator) error {
				m.AppendMigration("Create t1", "create table t1(id serial);", "drop table t1;")
				return m.MigrateTo(ctx, 1)
			},
		},
		{
			name: "SetVersion",
			act: func(ctx context.Context, conn *pgx.Conn, opts *migrate.MigratorOptions, m *migrate.Migrator) error {
				return m.SetVersion(ctx, 1)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Setup
			conn := connectConn(t)
			defer conn.Close(context.Background())
			locker := &recordingLocker{}
			opts := &migrate.MigratorOptions{Locker: locker}
			m, err := migrate.NewMigratorEx(context.Background(), conn, versionTable, opts)
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			locker.calls = nil
			locker.onLock = cancel
			locker.unlockErr = errors.New("unlock failed")

			// Act
			err = tt.act(ctx, conn, opts, m)

			// Check
			require.ErrorIs(t, err, context.Canceled)
			require.ErrorIs(t, err, locker.unlockErr)
			assert.Equal(t, []string{"lock", "unlock"}, locker.calls)
			assert.NoError(t, locker.unlockCtxErr, "Unlock must get a context that is not canceled with the caller's")
			assert.True(t, locker.unlockHasDeadline, "Unlock must get a bounded context")
		})
	}
}

func TestMigrateUsingGoFunctions(t *testing.T) {
	conn := connectConn(t)
	defer conn.Close(context.Background())
	m := createGoFuncMigrator(t, conn)

	// Migrate up
	assert.NoError(t, m.Migrate(context.Background()))
	assert.EqualValues(t, 3, currentVersion(t, conn))
	assert.True(t, tableExists(t, conn, "t1"))
	assert.True(t, tableExists(t, conn, "t2"))
	assert.True(t, tableExists(t, conn, "t3"))

	// Migrate down
	assert.NoError(t, m.MigrateTo(context.Background(), 0))
	assert.EqualValues(t, 0, currentVersion(t, conn))
	assert.False(t, tableExists(t, conn, "t1"))
	assert.False(t, tableExists(t, conn, "t2"))
	assert.False(t, tableExists(t, conn, "t3"))
}

func TestMigrateUsingMixedSQLAndGoFunctions(t *testing.T) {
	conn := connectConn(t)
	defer conn.Close(context.Background())
	m := createMixedSQLAndGoFuncMigrator(t, conn)

	// Migrate up
	assert.NoError(t, m.Migrate(context.Background()))
	assert.EqualValues(t, 2, currentVersion(t, conn))
	assert.True(t, tableExists(t, conn, "t1"))
	assert.True(t, tableExists(t, conn, "t2"))

	// Migrate down
	assert.NoError(t, m.MigrateTo(context.Background(), 0))
	assert.EqualValues(t, 0, currentVersion(t, conn))
	assert.False(t, tableExists(t, conn, "t1"))
	assert.False(t, tableExists(t, conn, "t2"))
}

func TestMigrateToLifeCycle(t *testing.T) {
	conn := connectConn(t)
	defer conn.Close(context.Background())
	m := createSampleMigrator(t, conn)

	var onStartCallUpCount int
	var onStartCallDownCount int
	m.OnStart = func(_ int32, _, direction, _ string) {
		switch direction {
		case "up":
			onStartCallUpCount++
		case "down":
			onStartCallDownCount++
		default:
			t.Fatalf("Unexpected direction: %s", direction)
		}
	}

	// Migrate from 0 up to 1
	err := m.MigrateTo(context.Background(), 1)
	require.NoError(t, err)
	assert.EqualValues(t, 1, currentVersion(t, conn))
	assert.True(t, tableExists(t, conn, "t1"))
	assert.False(t, tableExists(t, conn, "t2"))
	assert.False(t, tableExists(t, conn, "t3"))
	assert.EqualValues(t, 1, onStartCallUpCount)
	assert.EqualValues(t, 0, onStartCallDownCount)

	// Migrate from 1 up to 3
	err = m.MigrateTo(context.Background(), 3)
	require.NoError(t, err)
	assert.EqualValues(t, 3, currentVersion(t, conn))
	assert.True(t, tableExists(t, conn, "t1"))
	assert.True(t, tableExists(t, conn, "t2"))
	assert.True(t, tableExists(t, conn, "t3"))
	assert.EqualValues(t, 3, onStartCallUpCount)
	assert.EqualValues(t, 0, onStartCallDownCount)

	// Migrate from 3 to 3 is no-op
	err = m.MigrateTo(context.Background(), 3)
	require.NoError(t, err)
	assert.EqualValues(t, 3, currentVersion(t, conn))
	assert.True(t, tableExists(t, conn, "t1"))
	assert.True(t, tableExists(t, conn, "t2"))
	assert.True(t, tableExists(t, conn, "t3"))
	assert.EqualValues(t, 3, onStartCallUpCount)
	assert.EqualValues(t, 0, onStartCallDownCount)

	// Migrate from 3 down to 1
	err = m.MigrateTo(context.Background(), 1)
	require.NoError(t, err)
	assert.EqualValues(t, 1, currentVersion(t, conn))
	assert.True(t, tableExists(t, conn, "t1"))
	assert.False(t, tableExists(t, conn, "t2"))
	assert.False(t, tableExists(t, conn, "t3"))
	assert.EqualValues(t, 3, onStartCallUpCount)
	assert.EqualValues(t, 2, onStartCallDownCount)

	// Migrate from 1 down to 0
	err = m.MigrateTo(context.Background(), 0)
	require.NoError(t, err)
	assert.EqualValues(t, 0, currentVersion(t, conn))
	assert.False(t, tableExists(t, conn, "t1"))
	assert.False(t, tableExists(t, conn, "t2"))
	assert.False(t, tableExists(t, conn, "t3"))
	assert.EqualValues(t, 3, onStartCallUpCount)
	assert.EqualValues(t, 3, onStartCallDownCount)

	// Migrate back up to 3
	err = m.MigrateTo(context.Background(), 3)
	require.NoError(t, err)
	assert.EqualValues(t, 3, currentVersion(t, conn))
	assert.True(t, tableExists(t, conn, "t1"))
	assert.True(t, tableExists(t, conn, "t2"))
	assert.True(t, tableExists(t, conn, "t3"))
	assert.EqualValues(t, 6, onStartCallUpCount)
	assert.EqualValues(t, 3, onStartCallDownCount)
}

func TestMigrateToBoundaries(t *testing.T) {
	conn := connectConn(t)
	defer conn.Close(context.Background())
	m := createSampleMigrator(t, conn)

	// Migrate to -1 is error
	err := m.MigrateTo(context.Background(), -1)
	require.EqualError(t, err, "destination version -1 is outside the valid versions of 0 to 3")

	// Migrate past end is error
	err = m.MigrateTo(context.Background(), int32(len(m.Migrations))+1)
	require.EqualError(t, err, "destination version 4 is outside the valid versions of 0 to 3")

	// When schema version says it is negative
	mustExec(t, conn, "update "+versionTable+" set version=-1")
	err = m.MigrateTo(context.Background(), int32(1))
	require.EqualError(t, err, "current version -1 is outside the valid versions of 0 to 3")

	// When schema version says it is negative
	mustExec(t, conn, "update "+versionTable+" set version=4")
	err = m.MigrateTo(context.Background(), int32(1))
	require.EqualError(t, err, "current version 4 is outside the valid versions of 0 to 3")
}

func TestMigrateToIrreversible(t *testing.T) {
	conn := connectConn(t)
	defer conn.Close(context.Background())
	m := createEmptyMigrator(t, conn)
	m.AppendMigration("Foo", "drop table if exists t3", "")

	err := m.MigrateTo(context.Background(), 1)
	assert.NoError(t, err)

	err = m.MigrateTo(context.Background(), 0)
	require.EqualError(t, err, "Irreversible migration: 1 - Foo")
}

func TestMigrateToDisableTxInTx(t *testing.T) {
	conn := connectConn(t)
	ctx := context.Background()
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	assert.NoError(t, err)

	m, err := migrate.NewMigratorEx(ctx, conn, versionTable, &migrate.MigratorOptions{DisableTx: true})
	assert.NoError(t, err)
	m.AppendMigration("Create t1", "create table t1(id serial);", "drop table t1;")
	m.AppendMigration("Create t2", "create table t2(id serial);", "drop table t2;")
	m.AppendMigration("Create t3", "create table t3(id serial);", "drop table t3;")

	err = m.MigrateTo(ctx, 3)
	assert.NoError(t, err)
	require.EqualValues(t, 3, currentVersion(t, conn))
	require.True(t, tableExists(t, conn, "t1"))
	require.True(t, tableExists(t, conn, "t2"))
	require.True(t, tableExists(t, conn, "t3"))

	err = tx.Rollback(ctx)
	assert.NoError(t, err)
	require.False(t, tableExists(t, conn, versionTable))
	require.False(t, tableExists(t, conn, "t1"))
	require.False(t, tableExists(t, conn, "t2"))
	require.False(t, tableExists(t, conn, "t3"))
}

func TestMigrateToDisableTx(t *testing.T) {
	conn := connectConn(t)
	defer conn.Close(context.Background())

	m, err := migrate.NewMigratorEx(context.Background(), conn, versionTable, &migrate.MigratorOptions{DisableTx: true})
	assert.NoError(t, err)
	m.AppendMigration("Create t1", "create table t1(id serial);", "drop table t1;")
	m.AppendMigration("Create t2", "create table t2(id serial);", "drop table t2;")
	m.AppendMigration("Create t3", "create table t3(id serial);", "drop table t3;")

	tx, err := conn.Begin(context.Background())
	assert.NoError(t, err)

	err = m.MigrateTo(context.Background(), 3)
	assert.NoError(t, err)
	require.EqualValues(t, 3, currentVersion(t, conn))
	require.True(t, tableExists(t, conn, "t1"))
	require.True(t, tableExists(t, conn, "t2"))
	require.True(t, tableExists(t, conn, "t3"))

	err = tx.Rollback(context.Background())
	assert.NoError(t, err)
	require.EqualValues(t, 0, currentVersion(t, conn))
	require.False(t, tableExists(t, conn, "t1"))
	require.False(t, tableExists(t, conn, "t2"))
	require.False(t, tableExists(t, conn, "t3"))
}

func TestMigrateToDisableTxInMigration(t *testing.T) {
	conn := connectConn(t)
	defer conn.Close(context.Background())

	m, err := migrate.NewMigratorEx(context.Background(), conn, versionTable, &migrate.MigratorOptions{})
	assert.NoError(t, err)
	m.AppendMigration(
		"Create t1",
		`---- tern: disable-tx ----
create table t1(id serial);
syntax error;`,
		``)

	err = m.MigrateTo(context.Background(), 1)
	assert.Error(t, err)
	require.EqualValues(t, 0, currentVersion(t, conn))
	require.True(t, tableExists(t, conn, "t1"))
}

func TestMigrationDisableFuncTx(t *testing.T) {
	conn := connectConn(t)
	defer conn.Close(context.Background())

	t.Run("with DisableFuncTx false Migrator runs function in a transaction ", func(t *testing.T) {
		var inTxn bool
		m, err := migrate.NewMigrator(context.Background(), conn, versionTable)
		assert.NoError(t, err)
		m.Migrations = []*migrate.Migration{
			{
				Sequence: 1, Name: "Create t1",
				DisableFuncTx: false,
				UpFunc: func(ctx context.Context, conn *pgx.Conn) error {
					inTxn = conn.PgConn().TxStatus() == 'T'
					return nil
				},
				DownFunc: func(ctx context.Context, conn *pgx.Conn) error {
					inTxn = conn.PgConn().TxStatus() == 'T'
					return nil
				},
			},
		}
		// UpFunc.
		inTxn = false
		assert.False(t, inTxn)
		assert.NoError(t, m.Migrate(context.Background()))
		assert.True(t, inTxn)
		// DownFunc.
		inTxn = false
		assert.False(t, inTxn)
		assert.NoError(t, m.MigrateTo(context.Background(), 0))
		assert.True(t, inTxn)
	})

	t.Run("with DisableFuncTx true Migrator runs function outside transaction ", func(t *testing.T) {
		var inTxn bool
		m, err := migrate.NewMigrator(context.Background(), conn, versionTable)
		assert.NoError(t, err)
		m.Migrations = []*migrate.Migration{
			{
				Sequence: 1, Name: "Create t1",
				DisableFuncTx: true,
				UpFunc: func(ctx context.Context, conn *pgx.Conn) error {
					inTxn = conn.PgConn().TxStatus() == 'T'
					return nil
				},
				DownFunc: func(ctx context.Context, conn *pgx.Conn) error {
					inTxn = conn.PgConn().TxStatus() == 'T'
					return nil
				},
			},
		}
		// UpFunc.
		inTxn = true
		assert.True(t, inTxn)
		assert.NoError(t, m.Migrate(context.Background()))
		assert.False(t, inTxn)
		// DownFunc.
		inTxn = true
		assert.True(t, inTxn)
		assert.NoError(t, m.MigrateTo(context.Background(), 0))
		assert.False(t, inTxn)
	})
}

// https://github.com/jackc/tern/issues/130
func TestAddPrimaryKeyToExistingVersionTable(t *testing.T) {
	conn := connectConn(t)
	defer conn.Close(context.Background())

	// Create version table without primary key (simulating pre-fix installation)
	_, err := conn.Exec(context.Background(), fmt.Sprintf("create table %s(version int4 not null)", versionTable))
	require.NoError(t, err)
	_, err = conn.Exec(context.Background(), fmt.Sprintf("insert into %s(version) values(0)", versionTable))
	require.NoError(t, err)

	// Verify no primary key exists
	var hasPK bool
	err = conn.QueryRow(context.Background(),
		"select exists(select 1 from pg_constraint where conrelid=$1::regclass and contype='p')",
		versionTable,
	).Scan(&hasPK)
	require.NoError(t, err)
	require.False(t, hasPK, "expected version table to not have a primary key yet")

	// NewMigrator should add the primary key
	_, err = migrate.NewMigrator(context.Background(), conn, versionTable)
	require.NoError(t, err)

	// Verify primary key was added
	err = conn.QueryRow(context.Background(),
		"select exists(select 1 from pg_constraint where conrelid=$1::regclass and contype='p')",
		versionTable,
	).Scan(&hasPK)
	require.NoError(t, err)
	require.True(t, hasPK, "expected version table to have a primary key after NewMigrator")
}

func TestSetVersion(t *testing.T) {
	conn := connectConn(t)
	defer conn.Close(context.Background())

	m := createEmptyMigrator(t, conn)
	require.EqualValues(t, 0, currentVersion(t, conn))

	// Set version forward
	err := m.SetVersion(context.Background(), 5)
	require.NoError(t, err)
	require.EqualValues(t, 5, currentVersion(t, conn))

	// Set version backward
	err = m.SetVersion(context.Background(), 2)
	require.NoError(t, err)
	require.EqualValues(t, 2, currentVersion(t, conn))

	// Set version to same value
	err = m.SetVersion(context.Background(), 2)
	require.NoError(t, err)
	require.EqualValues(t, 2, currentVersion(t, conn))

	// Set version back to zero
	err = m.SetVersion(context.Background(), 0)
	require.NoError(t, err)
	require.EqualValues(t, 0, currentVersion(t, conn))
}

// // https://github.com/jackc/tern/issues/18
func TestNotCreatingVersionTableIfAlreadyVisibleInSearchPath(t *testing.T) {
	conn := connectConn(t)
	defer conn.Close(context.Background())
	m := createSampleMigrator(t, conn)

	err := m.Migrate(context.Background())
	assert.NoError(t, err)
	currentVersion := currentVersion(t, conn)
	require.EqualValues(t, 3, currentVersion)

	var currentUser string
	err = conn.QueryRow(context.Background(), "select current_user").Scan(&currentUser)
	assert.NoError(t, err)
	_, err = conn.Exec(context.Background(), fmt.Sprintf("create schema %s", currentUser))
	assert.NoError(t, err)

	m = createSampleMigrator(t, conn)
	mCurrentVersion, err := m.GetCurrentVersion(context.Background())
	assert.NoError(t, err)
	require.EqualValues(t, 3, mCurrentVersion)
}

func Example_onStartMigrationProgressLogging() {
	conn, err := pgx.Connect(context.Background(), os.Getenv("MIGRATE_TEST_CONN_STRING"))
	if err != nil {
		fmt.Printf("Unable to establish connection: %v", err)
		return
	}

	// Clear any previous runs
	if _, err = conn.Exec(context.Background(), "drop table if exists schema_version"); err != nil {
		fmt.Printf("Unable to drop schema_version table: %v", err)
		return
	}

	var m *migrate.Migrator
	m, err = migrate.NewMigrator(context.Background(), conn, "schema_version")
	if err != nil {
		fmt.Printf("Unable to create migrator: %v", err)
		return
	}

	m.OnStart = func(_ int32, name, direction, _ string) {
		fmt.Printf("Migrating %s: %s", direction, name)
	}

	m.AppendMigration("create a table", "create temporary table foo(id serial primary key)", "")

	if err = m.Migrate(context.Background()); err != nil {
		fmt.Printf("Unexpected failure migrating: %v", err)
		return
	}
	// Output:
	// Migrating up: create a table
}
