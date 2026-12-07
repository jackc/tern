package migrate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/Masterminds/sprig/v3"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/tern/v2/migrate/internal/sqlsplit"
)

var (
	migrationPattern = regexp.MustCompile(`\A(\d+)_.+\.sql\z`)
	disableTxPattern = regexp.MustCompile(`(?m)^---- tern: disable-tx ----$`)
)

const (
	up   = "up"
	down = "down"
)

var ErrNoFwMigration = errors.New("no sql in forward migration step")

type BadVersionError string

func (e BadVersionError) Error() string {
	return string(e)
}

type IrreversibleMigrationError struct {
	m *Migration
}

func (e IrreversibleMigrationError) Error() string {
	return fmt.Sprintf("Irreversible migration: %d - %s", e.m.Sequence, e.m.Name)
}

type NoMigrationsFoundError struct{}

func (e NoMigrationsFoundError) Error() string {
	return "migrations not found"
}

type MigrationPgError struct {
	MigrationName string
	Sql           string
	*pgconn.PgError
}

func (e MigrationPgError) Error() string {
	if e.MigrationName == "" {
		return e.PgError.Error()
	}
	return fmt.Sprintf("%s: %s", e.MigrationName, e.PgError.Error())
}

func (e MigrationPgError) Unwrap() error {
	return e.PgError
}

// MigrationFunc can be used to define a [Migration] using a Go function. The [Migrator] will open a
// new transaction for the passed [pgx.Conn] unless [Migration.DisableFuncTx] is true.
type MigrationFunc func(context.Context, *pgx.Conn) error

// A Migration is a database schema state transition. It performs the modifications needed to bring
// the database schema up from its prior state to the new state (and optionally back down again).
type Migration struct {
	// Sequence is a state identifier for the database schema after the up direction of the
	// [Migration] has been applied.
	Sequence int32
	// Name is a human-readable name or description of the [Migration].
	Name string

	// UpSQL declares SQL statements that brings the database up from its prior [Migration]
	// state. The [Migrator] will run the statements in a transaction unless the SQL contains
	// [disableTxPattern]. Cannot be used together with [UpFunc].
	UpSQL string
	// DownSQL declares SQL statements that brings the database back down to its prior
	// [Migration] state. The [Migrator] will run the statements in a transaction unless the SQL
	// contains [disableTxPattern]. Cannot be used together with [DownFunc].
	DownSQL string

	// DisableFuncTx, when true, tells the [Migrator] to not start a new transaction before
	// calling [UpFunc] (or [DownFunc]). Some SQL statements such as `create index concurrently`
	// cannot run within a transaction.
	DisableFuncTx bool
	// UpFunc is a Go function that brings the database up from its prior state [Migration]
	// state. Cannot be used together with [UpSQL].
	UpFunc MigrationFunc
	// DownFunc is a Go function that brings the database back down to its prior [Migration]
	// state. Cannot be used together with [DownSQL].
	DownFunc MigrationFunc
}

// isSQL returns true if the [Migration] is an SQL-based one in the given direction ([up] or
// [down]). That is, one defined in terms of [Migration.UpSQL] or [Migration.DownSQL].
func (m *Migration) isSQL(direction string) bool {
	if direction == up {
		return m.UpSQL != ""
	}
	return m.DownSQL != ""
}

// disableTx returns true if the [Migrator] should not start a new transaction before running the
// [Migration]. The direction can either be [up] or [down].
func (m *Migration) disableTx(direction string) bool {
	if m.isSQL(direction) {
		if direction == up {
			return disableTxPattern.MatchString(m.UpSQL)
		}
		return disableTxPattern.MatchString(m.DownSQL)
	}

	return m.DisableFuncTx
}

// irreversible returns true if the [Migration] cannot be undone.
func (m *Migration) irreversible() bool {
	return m.DownSQL == "" && m.DownFunc == nil
}

// Locker prevents concurrent migrations. The Migrator calls Lock before it creates or changes the version table and
// calls Unlock after, even if the operation failed. Unlock is not called if Lock returns an error. Unlock gets a context
// that is not canceled with the caller's context and has its own timeout. conn is the Migrator's connection; a Locker
// must not close it. After a failure or cancellation conn may already be closed when Unlock is called, so a lock that
// outlives the session must be released without conn. A Locker covers Migrator operations only; InstallCodePackage and
// LockExecTx keep using the advisory lock.
type Locker interface {
	Lock(ctx context.Context, conn *pgx.Conn) error
	Unlock(ctx context.Context, conn *pgx.Conn) error
}

// NopLocker is a Locker that takes no lock. The caller is then responsible for preventing concurrent migrations.
type NopLocker struct{}

func (NopLocker) Lock(ctx context.Context, conn *pgx.Conn) error   { return nil }
func (NopLocker) Unlock(ctx context.Context, conn *pgx.Conn) error { return nil }

type MigratorOptions struct {
	// DisableTx causes the Migrator not to run migrations in a transaction.
	DisableTx bool

	// Locker prevents concurrent migrations. If nil, the Migrator uses a PostgreSQL session-level advisory lock.
	Locker Locker
}

type Migrator struct {
	conn         *pgx.Conn
	versionTable string
	options      *MigratorOptions
	Migrations   []*Migration
	OnStart      func(int32, string, string, string) // OnStart is called when a migration is run with the sequence, name, direction, and SQL
	Data         map[string]interface{}              // Data available to use in migrations
}

// NewMigrator initializes a new Migrator. It is highly recommended that versionTable be schema qualified.
func NewMigrator(ctx context.Context, conn *pgx.Conn, versionTable string) (m *Migrator, err error) {
	return NewMigratorEx(ctx, conn, versionTable, &MigratorOptions{})
}

// NewMigratorEx initializes a new Migrator. It is highly recommended that versionTable be schema qualified.
func NewMigratorEx(ctx context.Context, conn *pgx.Conn, versionTable string, opts *MigratorOptions) (m *Migrator, err error) {
	m = &Migrator{conn: conn, versionTable: versionTable, options: opts}

	// This is a bit of a kludge for the gengen command. A migrator without a conn is normally not allowed. However, the
	// gengen command doesn't call any of the methods that require a conn. Potentially, we could refactor Migrator to
	// split out the migration loading and parsing from the actual migration execution.
	if conn != nil {
		err = m.ensureSchemaVersionTableExists(ctx)
	}
	m.Migrations = make([]*Migration, 0)
	m.Data = make(map[string]interface{})
	return
}

// FindMigrations finds all migration files in fsys.
func FindMigrations(fsys fs.FS) ([]string, error) {
	fileInfos, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}

	paths := make([]string, 0, len(fileInfos))

	for _, fi := range fileInfos {
		if fi.IsDir() {
			continue
		}

		matches := migrationPattern.FindStringSubmatch(fi.Name())
		if len(matches) != 2 {
			continue
		}

		n, err := strconv.ParseInt(matches[1], 10, 32)
		if err != nil {
			// The regexp already validated that the prefix is all digits so this *should* never fail
			return nil, err
		}

		if n-1 < int64(len(paths)) && paths[n-1] != "" {
			return nil, fmt.Errorf("Duplicate migration %d", n)
		}

		// Set at specific index, so that paths are properly sorted
		paths = setAt(paths, fi.Name(), n-1)
	}

	for i, path := range paths {
		if path == "" {
			return nil, fmt.Errorf("Missing migration %d", i+1)
		}
	}

	return paths, nil
}

// LoadMigrations reads migration files from the root of fsys. If the files are
// embedded in a subdirectory, use [fs.Sub] to make that directory the root.
func (m *Migrator) LoadMigrations(fsys fs.FS) error {
	mainTmpl := template.New("main").Funcs(sprig.TxtFuncMap()).Funcs(
		template.FuncMap{
			"install_snapshot": func(name string) (string, error) {
				codePackageFSys, err := fs.Sub(fsys, "snapshots/"+name)
				if err != nil {
					return "", err
				}
				codePackage, err := LoadCodePackage(codePackageFSys)
				if err != nil {
					return "", err
				}

				return codePackage.Eval(m.Data)
			},
		},
	)

	var sharedPaths []string
	if err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if (!d.IsDir()) &&
			(filepath.Dir(path) != ".") &&
			(filepath.Ext(path) == ".sql") {
			sharedPaths = append(sharedPaths, path)
		}
		return nil
	}); err != nil {
		return err
	}

	for _, p := range sharedPaths {
		body, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}

		_, err = mainTmpl.New(p).Parse(string(body))
		if err != nil {
			return err
		}
	}

	paths, err := FindMigrations(fsys)
	if err != nil {
		return err
	}

	if len(paths) == 0 {
		return NoMigrationsFoundError{}
	}

	for _, p := range paths {
		body, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}

		pieces := strings.SplitN(string(body), "---- create above / drop below ----", 2)
		var upSQL, downSQL string
		upSQL = strings.TrimSpace(pieces[0])
		upSQL, err = m.evalMigration(mainTmpl.New(filepath.Base(p)+" up"), upSQL)
		if err != nil {
			return err
		}
		// Make sure there is SQL in the forward migration step.
		containsSQL := false
		for _, v := range strings.Split(upSQL, "\n") {
			// Only account for regular single line comment, empty line and space/comment combination
			cleanString := strings.TrimSpace(v)
			if len(cleanString) != 0 &&
				!strings.HasPrefix(cleanString, "--") {
				containsSQL = true
				break
			}
		}
		if !containsSQL {
			return ErrNoFwMigration
		}

		if len(pieces) == 2 {
			downSQL = strings.TrimSpace(pieces[1])
			downSQL, err = m.evalMigration(mainTmpl.New(filepath.Base(p)+" down"), downSQL)
			if err != nil {
				return err
			}
		}

		m.AppendMigration(filepath.Base(p), upSQL, downSQL)
	}

	return nil
}

func (m *Migrator) evalMigration(tmpl *template.Template, sql string) (string, error) {
	tmpl, err := tmpl.Parse(sql)
	if err != nil {
		return "", err
	}

	var buf bytes.Buffer
	err = tmpl.Execute(&buf, m.Data)
	if err != nil {
		return "", err
	}

	return buf.String(), nil
}

func (m *Migrator) AppendMigration(name, upSQL, downSQL string) {
	m.Migrations = append(
		m.Migrations,
		&Migration{
			Sequence: int32(len(m.Migrations)) + 1,
			Name:     name,
			UpSQL:    upSQL,
			DownSQL:  downSQL,
		})
	return
}

// Migrate runs pending migrations
// It calls m.OnStart when it begins a migration
func (m *Migrator) Migrate(ctx context.Context) error {
	if err := m.validate(); err != nil {
		return err
	}
	return m.MigrateTo(ctx, m.highestSequenceNum())
}

// validate returns an error if the [Migrator] is set up in an incoherent way.
func (m *Migrator) validate() error {
	for _, m := range m.Migrations {
		if m.UpSQL != "" && m.UpFunc != nil {
			return fmt.Errorf("cannot specify both UpSQL and UpFunc for a migration")
		}
		if m.UpSQL == "" && m.UpFunc == nil {
			return fmt.Errorf("must specify either UpSQL or UpFunc for a migration")
		}
		if m.DownSQL != "" && m.DownFunc != nil {
			return fmt.Errorf("cannot specify both DownSQL and DownFunc for a migration")
		}
	}
	return nil
}

// Lock to ensure multiple migrations cannot occur simultaneously
const lockNum = int64(9628173550095224) // arbitrary random number

func acquireAdvisoryLock(ctx context.Context, conn *pgx.Conn) error {
	_, err := conn.Exec(ctx, "select pg_advisory_lock($1)", lockNum)
	return err
}

func releaseAdvisoryLock(ctx context.Context, conn *pgx.Conn) error {
	_, err := conn.Exec(ctx, "select pg_advisory_unlock($1)", lockNum)
	return err
}

// advisoryLocker is the default Locker.
type advisoryLocker struct{}

func (advisoryLocker) Lock(ctx context.Context, conn *pgx.Conn) error {
	return acquireAdvisoryLock(ctx, conn)
}

func (advisoryLocker) Unlock(ctx context.Context, conn *pgx.Conn) error {
	return releaseAdvisoryLock(ctx, conn)
}

func (m *Migrator) locker() Locker {
	// options is nil when NewMigratorEx is called with nil opts.
	if m.options != nil && m.options.Locker != nil {
		return m.options.Locker
	}
	return advisoryLocker{}
}

// unlockTimeout bounds Unlock, which does not stop when the caller's context is canceled.
const unlockTimeout = 10 * time.Second

func (m *Migrator) unlock(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlockTimeout)
	defer cancel()
	return m.locker().Unlock(ctx, m.conn)
}

// MigrateTo migrates to targetVersion
func (m *Migrator) MigrateTo(ctx context.Context, targetVersion int32) (err error) {
	if err := m.validate(); err != nil {
		return err
	}

	// Fast path: if the database is already at targetVersion, return without
	// acquiring the advisory lock. This avoids contention for callers that
	// re-run Migrate after deploys with no schema change — a common case in
	// CI/CD pipelines where every deploy invokes the migrator regardless of
	// whether new migration files were added.
	//
	// Conservative by design: any error or out-of-range version falls through
	// to the locked path so error semantics remain identical to before.
	if atTarget, _ := m.atTargetVersion(ctx, targetVersion); atTarget {
		return nil
	}

	err = m.locker().Lock(ctx, m.conn)
	if err != nil {
		return err
	}
	defer func() {
		unlockErr := m.unlock(ctx)
		if err == nil && unlockErr != nil {
			err = unlockErr
		}
	}()

	currentVersion, err := m.GetCurrentVersion(ctx)
	if err != nil {
		return err
	}

	if targetVersion < 0 || int32(len(m.Migrations)) < targetVersion {
		errMsg := fmt.Sprintf("destination version %d is outside the valid versions of 0 to %d", targetVersion, len(m.Migrations))
		return BadVersionError(errMsg)
	}

	if currentVersion < 0 || int32(len(m.Migrations)) < currentVersion {
		errMsg := fmt.Sprintf("current version %d is outside the valid versions of 0 to %d", currentVersion, len(m.Migrations))
		return BadVersionError(errMsg)
	}

	var direction int32
	var directionName string
	if currentVersion < targetVersion {
		direction = 1
		directionName = up
	} else {
		direction = -1
		directionName = down
	}

	for currentVersion != targetVersion {
		var current *Migration
		var sql string
		var sequence int32
		var funcMigration MigrationFunc // Will be set for a Go function migration.
		if direction == 1 {
			current = m.Migrations[currentVersion]
			sequence = current.Sequence
			sql = current.UpSQL
			if !current.isSQL(directionName) {
				funcMigration = current.UpFunc
			}
		} else {
			current = m.Migrations[currentVersion-1]
			if current.irreversible() {
				return IrreversibleMigrationError{m: current}
			}
			sequence = current.Sequence - 1
			sql = current.DownSQL
			if !current.isSQL(directionName) {
				funcMigration = current.DownFunc
			}
		}
		useTx := !m.options.DisableTx && !current.disableTx(directionName)

		var tx pgx.Tx
		if useTx {
			tx, err = m.conn.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
		}

		// Fire on start callback
		if m.OnStart != nil {
			m.OnStart(current.Sequence, current.Name, directionName, sql)
		}

		// Execute the migration.
		var err error
		if current.isSQL(directionName) {
			err = m.doSQLMigration(ctx, current, directionName, useTx)
		} else {
			err = funcMigration(ctx, m.conn)
		}
		if err != nil {
			return err
		}

		// Reset all database connection settings. Important to do before updating version as search_path may have been changed.
		m.conn.Exec(ctx, "reset all")

		// Add one to the version
		_, err = m.conn.Exec(ctx, "update "+m.versionTable+" set version=$1", sequence)
		if err != nil {
			return err
		}

		if useTx {
			err = tx.Commit(ctx)
			if err != nil {
				return err
			}
		}

		currentVersion = currentVersion + direction
	}

	return nil
}

func (m *Migrator) GetCurrentVersion(ctx context.Context) (v int32, err error) {
	err = m.conn.QueryRow(ctx, "select version from "+m.versionTable).Scan(&v)
	return v, err
}

// atTargetVersion reports whether the database is already at targetVersion,
// without acquiring the advisory lock. Used by MigrateTo as a fast path so
// schema-stable deploys do not contend on the lock.
//
// Returns false (not an error) when targetVersion is out of range or when
// the version stored in the schema_version table is out of range. The caller
// falls through to the locked path, which produces the existing
// BadVersionError, so user-visible error semantics do not change.
func (m *Migrator) atTargetVersion(ctx context.Context, targetVersion int32) (bool, error) {
	if targetVersion < 0 || int32(len(m.Migrations)) < targetVersion {
		return false, nil
	}
	currentVersion, err := m.GetCurrentVersion(ctx)
	if err != nil {
		return false, err
	}
	if currentVersion < 0 || int32(len(m.Migrations)) < currentVersion {
		return false, nil
	}
	return currentVersion == targetVersion, nil
}

// SetVersion sets the current migration version without running any migrations.
// This is useful for baselining an existing database when adopting tern.
func (m *Migrator) SetVersion(ctx context.Context, version int32) (err error) {
	err = m.locker().Lock(ctx, m.conn)
	if err != nil {
		return err
	}
	defer func() {
		unlockErr := m.unlock(ctx)
		if err == nil && unlockErr != nil {
			err = unlockErr
		}
	}()

	_, err = m.conn.Exec(ctx, "update "+m.versionTable+" set version=$1", version)
	return err
}

func (m *Migrator) ensureSchemaVersionTableExists(ctx context.Context) (err error) {
	err = m.locker().Lock(ctx, m.conn)
	if err != nil {
		return err
	}
	defer func() {
		unlockErr := m.unlock(ctx)
		if err == nil && unlockErr != nil {
			err = unlockErr
		}
	}()

	if ok, err := m.versionTableExists(ctx); err != nil {
		return err
	} else if ok {
		_, err = m.conn.Exec(ctx, fmt.Sprintf(`
      do $$
      begin
        if not exists (
          select 1 from pg_constraint
          where conrelid = '%[1]s'::regclass
          and contype = 'p'
        ) then
          alter table %[1]s add primary key (version);
        end if;
      end
      $$;
    `, m.versionTable))
		return err
	}

	_, err = m.conn.Exec(ctx, fmt.Sprintf(`
    create table if not exists %s(version int4 not null primary key);

    insert into %s(version)
    select 0
    where 0=(select count(*) from %s);
  `, m.versionTable, m.versionTable, m.versionTable))
	return err
}

func (m *Migrator) versionTableExists(ctx context.Context) (ok bool, err error) {
	var count int
	if i := strings.IndexByte(m.versionTable, '.'); i == -1 {
		err = m.conn.QueryRow(ctx, "select count(*) from pg_catalog.pg_class where relname=$1 and relkind='r' and pg_table_is_visible(oid)", m.versionTable).Scan(&count)
	} else {
		schema, table := m.versionTable[:i], m.versionTable[i+1:]
		err = m.conn.QueryRow(ctx, "select count(*) from pg_catalog.pg_tables where schemaname=$1 and tablename=$2", schema, table).Scan(&count)
	}
	return count > 0, err
}

// highestSequenceNum returns the highest sequence number of any [Migration] handled by the
// [Migrator].
func (m *Migrator) highestSequenceNum() int32 {
	return m.Migrations[len(m.Migrations)-1].Sequence
}

func setAt(strs []string, value string, pos int64) []string {
	// If pos > length - 1, append empty strings to make it the right size
	if pos > int64(len(strs))-1 {
		strs = append(strs, make([]string, 1+pos-int64(len(strs)))...)
	}
	strs[pos] = value
	return strs
}

// doSQLMigration performs the given SQL-based [Migration] in the given direction ([up] or [down]).
// useTx indicates if the [Migration] is run in the context of a transaction.
func (m *Migrator) doSQLMigration(ctx context.Context, migration *Migration, direction string, useTx bool) error {
	sql := migration.UpSQL
	if direction == down {
		sql = migration.DownSQL
	}

	sqlStatements := []string{sql}
	if !useTx {
		sqlStatements = sqlsplit.Split(sql)
	}
	// Execute the migration
	for _, statement := range sqlStatements {
		if _, err := m.conn.Exec(ctx, statement); err != nil {
			if err, ok := err.(*pgconn.PgError); ok {
				return MigrationPgError{MigrationName: migration.Name, Sql: statement, PgError: err}
			}
			return err
		}
	}
	return nil

}
