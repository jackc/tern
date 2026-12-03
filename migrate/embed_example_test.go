package migrate_test

import (
	"context"
	"embed"
	"fmt"
	"io/fs"

	"github.com/jackc/tern/v2/migrate"
)

//go:embed testdata/sample/001_create_t1.sql
var embeddedMigrations embed.FS

func ExampleMigrator_LoadMigrations() {
	migrations, err := fs.Sub(embeddedMigrations, "testdata/sample")
	if err != nil {
		panic(err)
	}

	// A connection is not needed to load migrations without applying them.
	migrator, err := migrate.NewMigrator(context.Background(), nil, "schema_version")
	if err != nil {
		panic(err)
	}
	if err := migrator.LoadMigrations(migrations); err != nil {
		panic(err)
	}
	fmt.Println(len(migrator.Migrations))
	// Output: 1
}
