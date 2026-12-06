package boxsize

import (
	"os"
	"regexp"
	"strconv"
	"testing"
)

func TestToleranceMatchesTheWeb(t *testing.T) {
	src, err := os.ReadFile("../../../web/src/lib/sizes.ts")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^export const SIZE_TOLERANCE = ([0-9.]+)$`).FindSubmatch(src)
	if m == nil {
		t.Fatal("no SIZE_TOLERANCE in sizes.ts")
	}
	if v, err := strconv.ParseFloat(string(m[1]), 64); err != nil || v != Tolerance {
		t.Errorf("sizes.ts has SIZE_TOLERANCE %s, want %v", m[1], Tolerance)
	}
}
