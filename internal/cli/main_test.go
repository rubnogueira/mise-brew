package cli

import (
	"os"
	"testing"
)

// Tap fixtures in these tests aren't about trust (trust_test.go is): they
// load as with HOMEBREW_NO_REQUIRE_TAP_TRUST.
func TestMain(m *testing.M) {
	os.Setenv("HOMEBREW_NO_REQUIRE_TAP_TRUST", "1")
	os.Exit(m.Run())
}
