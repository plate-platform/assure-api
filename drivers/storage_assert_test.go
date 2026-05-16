package drivers_test

// Compile-time check: the existing Supabase client should already satisfy the
// new Storage interface introduced in Plan 03 Phase 2a. If this stops
// compiling, the interface and the client have drifted — fix the signature
// mismatch before merging.

import (
	"testing"

	"github.com/plate-platform/assure-api/internal/database"
	"github.com/plate-platform/assure-api/drivers"
)

var _ drivers.Storage = (*database.SupabaseClient)(nil)

func TestStorageInterfaceSatisfied(t *testing.T) {
	// The compile-time assertion above does the real work; this test exists
	// so `go test ./internal/drivers/...` surfaces the failure cleanly.
}
