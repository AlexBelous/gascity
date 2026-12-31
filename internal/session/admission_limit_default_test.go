//go:build !linux || !gc_contabo_421_k6

package session

import "testing"

func TestNativeBuildCapacityBoundary(t *testing.T) {
	checkNativeCapacityBoundary(t, 3)
	checkNativeConfigOverCeiling(t, 4)
}
