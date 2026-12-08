package workladder

import "testing"

func TestPropertyProgressNeedsServiceUpperSeeds(t *testing.T) {
	end := sequences()
	forEachSeedRange(t, end/2, end, runProgressSequence)
}

func TestLadderInvariantsUpperSeeds(t *testing.T) {
	end := sequences()
	forEachSeedRange(t, end/2, end, runSequence)
}
