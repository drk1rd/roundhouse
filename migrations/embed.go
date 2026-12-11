// Package migrations embeds the SQL schema files, applied in name order.
package migrations

import "embed"

// FS holds every *.sql migration.
//
//go:embed *.sql
var FS embed.FS
