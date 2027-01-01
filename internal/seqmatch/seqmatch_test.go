package seqmatch

import (
	"math/rand/v2"
	"testing"
)

func TestIdenticalSequences(t *testing.T) {
	a := []string{"hello", "world", "foo"}
	m := NewMatcher(a, a)
	blocks := m.GetMatchingBlocks()

	if len(blocks) != 2 { // one real block + sentinel
		t.Fatalf("expected 2 blocks, got %d: %v", len(blocks), blocks)
	}
	if blocks[0].A != 0 || blocks[0].B != 0 || blocks[0].Size != 3 {
		t.Errorf("block[0] = %v, want {0,0,3}", blocks[0])
	}
	if blocks[1].A != 3 || blocks[1].B != 3 || blocks[1].Size != 0 {
		t.Errorf("sentinel = %v, want {3,3,0}", blocks[1])
	}
}

func TestNoMatch(t *testing.T) {
	a := []string{"aaa", "bbb"}
	b := []string{"ccc", "ddd"}
	m := NewMatcher(a, b)
	blocks := m.GetMatchingBlocks()

	if len(blocks) != 1 {
		t.Fatalf("expected 1 block (sentinel), got %d", len(blocks))
	}
	if blocks[0].Size != 0 {
		t.Errorf("sentinel size = %d", blocks[0].Size)
	}
}

func TestPartialOverlap(t *testing.T) {
	a := []string{"a", "b", "c", "d", "e"}
	b := []string{"c", "d", "e", "f", "g"}
	m := NewMatcher(a, b)
	blocks := m.GetMatchingBlocks()

	// Should find c,d,e as a matching block
	found := false
	for _, bl := range blocks {
		if bl.Size >= 3 && a[bl.A] == "c" && b[bl.B] == "c" {
			found = true
			if bl.Size != 3 {
				t.Errorf("match size = %d, want 3", bl.Size)
			}
		}
	}
	if !found {
		t.Error("did not find expected c,d,e match")
	}
}

func TestRepetitiveContent(t *testing.T) {
	// Adversarial: same line repeated many times
	a := make([]string, 20)
	b := make([]string, 20)
	for i := range a {
		a[i] = "repeated line"
		b[i] = "repeated line"
	}
	// Offset b by 5
	b = append(b[5:], "new1", "new2", "new3", "new4", "new5")

	m := NewMatcher(a, b)
	blocks := m.GetMatchingBlocks()

	// Should find a large matching block
	var largest Match
	for _, bl := range blocks {
		if bl.Size > largest.Size {
			largest = bl
		}
	}
	if largest.Size < 10 {
		t.Errorf("largest match = %d, expected >= 10 for repetitive content", largest.Size)
	}
}

func TestRepetitiveWithUniqueAnchor(t *testing.T) {
	// History has repeated content, then a unique line, then more repeated
	a := []string{"x", "x", "x", "UNIQUE", "x", "x", "x", "y", "z"}
	b := []string{"x", "x", "UNIQUE", "x", "x", "x", "y", "z", "new"}

	m := NewMatcher(a, b)
	blocks := m.GetMatchingBlocks()

	// The matcher should anchor on the UNIQUE line and the y,z tail
	var totalMatched int
	for _, bl := range blocks {
		totalMatched += bl.Size
	}
	if totalMatched < 6 {
		t.Errorf("total matched = %d, expected >= 6", totalMatched)
	}
}

func TestEmptySequences(t *testing.T) {
	m := NewMatcher(nil, nil)
	blocks := m.GetMatchingBlocks()
	if len(blocks) != 1 || blocks[0].Size != 0 {
		t.Errorf("empty sequences: got %v", blocks)
	}

	m2 := NewMatcher([]string{"a"}, nil)
	blocks2 := m2.GetMatchingBlocks()
	if len(blocks2) != 1 || blocks2[0].Size != 0 {
		t.Errorf("one empty: got %v", blocks2)
	}
}

func TestFindLongestMatch(t *testing.T) {
	a := []string{"a", "b", "c", "d"}
	b := []string{"x", "b", "c", "y"}
	m := NewMatcher(a, b)

	match := m.FindLongestMatch(0, len(a), 0, len(b))
	if match.A != 1 || match.B != 1 || match.Size != 2 {
		t.Errorf("FindLongestMatch = %v, want {1,1,2}", match)
	}
}

func TestMergedAdjacentBlocks(t *testing.T) {
	// Two adjacent matches should be merged into one
	a := []string{"a", "b", "c"}
	b := []string{"a", "b", "c"}
	m := NewMatcher(a, b)
	blocks := m.GetMatchingBlocks()

	// Should be merged into a single block of size 3
	if len(blocks) != 2 {
		t.Fatalf("expected 2 blocks (merged + sentinel), got %d", len(blocks))
	}
	if blocks[0].Size != 3 {
		t.Errorf("merged size = %d, want 3", blocks[0].Size)
	}
}

func TestFindLongestMatchReusesItsScratch(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	rows := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = string(rune('a' + rng.IntN(3)))
		}
		return out
	}
	// The longest block, then the earliest in a, then the earliest in b.
	slowest := func(a, b []string, alo, ahi, blo, bhi int) Match {
		best := Match{A: alo, B: blo}
		for i := alo; i < ahi; i++ {
			for j := blo; j < bhi; j++ {
				k := 0
				for i+k < ahi && j+k < bhi && a[i+k] == b[j+k] {
					k++
				}
				if k > best.Size {
					best = Match{A: i, B: j, Size: k}
				}
			}
		}
		return best
	}
	for range 300 {
		a, b := rows(1+rng.IntN(20)), rows(1+rng.IntN(20))
		m := NewMatcher(a, b)
		for range 10 {
			alo, blo := rng.IntN(len(a)), rng.IntN(len(b))
			ahi, bhi := alo+rng.IntN(len(a)-alo+1), blo+rng.IntN(len(b)-blo+1)
			if got, want := m.FindLongestMatch(alo, ahi, blo, bhi), slowest(a, b, alo, ahi, blo, bhi); got != want {
				t.Fatalf("FindLongestMatch(%d, %d, %d, %d) of %v and %v = %v, want %v", alo, ahi, blo, bhi, a, b, got, want)
			}
		}
	}
}

func TestFindLongestMatchDoesNotAllocate(t *testing.T) {
	// A terminal history has thousands of blank rows, and each one matches every blank row of a capture.
	a, b := make([]string, 2000), make([]string, 300)
	m := NewMatcher(a, b)
	if allocs := testing.AllocsPerRun(1, func() { m.FindLongestMatch(0, len(a), 0, len(b)) }); allocs != 0 {
		t.Errorf("FindLongestMatch made %v allocations, want none", allocs)
	}
}
