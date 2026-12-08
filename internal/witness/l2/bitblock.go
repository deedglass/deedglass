package l2

import "math/bits"

// fourRussiansPopcount stores the popcount of every 8-bit chunk (0..255) for O(N/64) bitblock diffing.
var fourRussiansPopcount = func() [256]uint8 {
	var t [256]uint8
	for i := range 256 {
		t[i] = uint8(bits.OnesCount8(uint8(i)))
	}
	return t
}()

// BitBlockIndex packs boolean row expectations or observed WAL mutations into 64-bit words.
type BitBlockIndex struct {
	Words []uint64
	Size  int
}

// NewBitBlockIndex allocates a packed bitblock index for n rows.
func NewBitBlockIndex(n int) *BitBlockIndex {
	if n < 0 {
		n = 0
	}
	return &BitBlockIndex{
		Words: make([]uint64, (n+63)/64),
		Size:  n,
	}
}

// Set marks row index idx as present in the bitblock.
func (b *BitBlockIndex) Set(idx int) {
	if idx < 0 || idx >= b.Size {
		return
	}
	b.Words[idx/64] |= 1 << (uint(idx) % 64)
}

func popcountWordFourRussians(w uint64) int {
	return int(fourRussiansPopcount[byte(w)]) +
		int(fourRussiansPopcount[byte(w>>8)]) +
		int(fourRussiansPopcount[byte(w>>16)]) +
		int(fourRussiansPopcount[byte(w>>24)]) +
		int(fourRussiansPopcount[byte(w>>32)]) +
		int(fourRussiansPopcount[byte(w>>40)]) +
		int(fourRussiansPopcount[byte(w>>48)]) +
		int(fourRussiansPopcount[byte(w>>56)])
}

// DiffBitBlocks computes (unexpectedCount, missedCount, matchedCount) between expected and observed
// bitblocks in O(N/64) packed bitwise ops using the Four-Russians lookup table.
func DiffBitBlocks(expected, observed *BitBlockIndex) (unexpected, missed, matched int) {
	n := max(len(expected.Words), len(observed.Words))
	for i := range n {
		var ew, ow uint64
		if i < len(expected.Words) {
			ew = expected.Words[i]
		}
		if i < len(observed.Words) {
			ow = observed.Words[i]
		}
		unexpected += popcountWordFourRussians(ow &^ ew)
		missed += popcountWordFourRussians(ew &^ ow)
		matched += popcountWordFourRussians(ew & ow)
	}
	return unexpected, missed, matched
}
