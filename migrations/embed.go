// Package migrations встраивает SQL-миграции в бинарник cmd/migrate.
package migrations

import "embed"

// FS содержит все *.sql файлы каталога.
//
//go:embed *.sql
var FS embed.FS
