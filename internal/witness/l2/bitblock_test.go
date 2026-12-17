package l2

import "testing"

func TestDiffBitBlocks100kRows(t *testing.T) {
	const n = 100_000
	exp := NewBitBlockIndex(n)
	obs := NewBitBlockIndex(n)

	exp.Set(0)
	obs.Set(0)
	exp.Set(42)   // missed
	obs.Set(301)  // unexpected
	obs.Set(9999) // unexpected
	exp.Set(n - 1)
	obs.Set(n - 1)

	unexp, missed, matched := DiffBitBlocks(exp, obs)
	if unexp != 2 || missed != 1 || matched != 2 {
		t.Fatalf("unexpected diff counts: got unexp=%d missed=%d matched=%d, want 2/1/2", unexp, missed, matched)
	}
}

func BenchmarkFourRussiansDiff100k(b *testing.B) {
	const n = 100_000
	exp := NewBitBlockIndex(n)
	obs := NewBitBlockIndex(n)
	for i := 0; i < n; i += 3 {
		exp.Set(i)
		obs.Set(i)
	}
	obs.Set(301)

	b.ResetTimer()
	for b.Loop() {
		unexp, _, _ := DiffBitBlocks(exp, obs)
		if unexp == 0 {
			b.Fatal("expected unexpected bit")
		}
	}
}
