//go:build noasm

package bench

import (
	"fmt"
	"os"
	"testing"
)

// TestMain keeps a run of this build honest: part of the assembly is turned off
// by the environment, not by the tag.
func TestMain(m *testing.M) {
	if os.Getenv("SIMD_DISABLE") != "all" {
		fmt.Println("FAIL: built without assembly, run with SIMD_DISABLE=all")
		os.Exit(1)
	}
	os.Exit(m.Run())
}
