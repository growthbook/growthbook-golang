package growthbook

import (
	"math/rand"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

// teamDraftReference is a line-by-line port of the JS SDK's teamDraft, kept
// simple rather than fast, for teamDraft to be checked against.
func teamDraftReference(ids [2][]string, firstPicker func(round int) int, maxItems int) []draftPick {
	picks := []draftPick{}
	taken := map[string]bool{}
	cursors := [2]int{}
	next := func(ranker int) int {
		for cursors[ranker] < len(ids[ranker]) && taken[ids[ranker][cursors[ranker]]] {
			cursors[ranker]++
		}
		if cursors[ranker] < len(ids[ranker]) {
			return cursors[ranker]
		}
		return -1
	}
	place := func(ranker, index int, competitive bool) {
		taken[ids[ranker][index]] = true
		picks = append(picks, draftPick{ranker, index, competitive})
	}
	capped := func(n int) bool { return maxItems > 0 && len(picks)+n > maxItems }
	for round := 0; ; round++ {
		first := firstPicker(round)
		second := 1 - first
		firstItem, secondItem := next(first), next(second)
		if firstItem >= 0 && secondItem >= 0 {
			if ids[first][firstItem] == ids[second][secondItem] {
				if capped(1) {
					break
				}
				place(first, firstItem, false)
				continue
			}
			if capped(2) {
				if !capped(1) {
					place(first, firstItem, false)
				}
				break
			}
			place(first, firstItem, true)
			place(second, secondItem, true)
			continue
		}
		ranker, leftover := first, firstItem
		if firstItem < 0 {
			ranker, leftover = second, secondItem
		}
		if leftover < 0 || capped(1) {
			break
		}
		place(ranker, leftover, false)
	}
	return picks
}

// checkDraft checks what the analysis relies on, for any input.
func checkDraft(t *testing.T, ids [2][]string, picker func(int) int, maxItems int) {
	t.Helper()
	picks := teamDraft(allKnownIDs(ids), picker, maxItems)
	require.Equal(t, teamDraftReference(ids, picker, maxItems), append([]draftPick{}, picks...))

	// The same draft when only the ids a capped draft is expected to read
	// are in memory, as Interleave runs it
	var partial [2]draftIDs
	for ranker, list := range ids {
		list := list
		partial[ranker] = draftIDs{
			known: list[:draftReach(len(list), maxItems)],
			size:  len(list),
			rest:  func(i int) string { return list[i] },
		}
	}
	require.Equal(t, picks, teamDraft(partial, picker, maxItems))

	distinct := map[string]bool{}
	for _, list := range ids {
		for _, id := range list {
			distinct[id] = true
		}
	}
	want := len(distinct)
	if maxItems > 0 && maxItems < want {
		want = maxItems
	}
	require.Len(t, picks, want, "the list is as long as the cap and the items allow")

	seen := map[string]bool{}
	last := [2]int{-1, -1}
	var competitive [2]int
	for i, pick := range picks {
		id := ids[pick.ranker][pick.index]
		require.False(t, seen[id], "item %q placed twice", id)
		seen[id] = true
		require.Greater(t, pick.index, last[pick.ranker], "a ranker's items keep their order")
		last[pick.ranker] = pick.index
		if pick.competitive {
			competitive[pick.ranker]++
		}
		// Competitive items come in pairs, one from each ranker
		if pick.competitive && competitive[0] != competitive[1] {
			require.Less(t, i+1, len(picks))
			require.True(t, picks[i+1].competitive)
			require.NotEqual(t, pick.ranker, picks[i+1].ranker)
		}
	}
	require.Equal(t, competitive[0], competitive[1], "each ranker has as many competitive items")

	// A capped draft shows the same items as the start of the full one, so
	// pages of one ranking line up
	if maxItems > 0 {
		full := teamDraft(allKnownIDs(ids), picker, 0)
		for i, pick := range picks {
			require.Equal(t, ids[full[i].ranker][full[i].index], ids[pick.ranker][pick.index])
		}
	}
}

func draftInput(a, b []byte, alphabet int) [2][]string {
	var ids [2][]string
	for ranker, raw := range [2][]byte{a, b} {
		for _, x := range raw {
			ids[ranker] = append(ids[ranker], strconv.Itoa(int(x)%alphabet))
		}
	}
	return ids
}

func FuzzTeamDraft(f *testing.F) {
	f.Add([]byte{1, 2, 3}, []byte{3, 2, 1}, uint64(0b1010), uint8(0), uint8(8))
	f.Add([]byte{1, 1, 1}, []byte{1}, uint64(1), uint8(2), uint8(3))
	f.Add([]byte{}, []byte{5, 6}, uint64(0), uint8(1), uint8(200))
	f.Fuzz(func(t *testing.T, a, b []byte, order uint64, maxItems, alphabet uint8) {
		picker := func(round int) int { return int(order >> (round % 64) & 1) }
		checkDraft(t, draftInput(a, b, int(alphabet)+1), picker, int(maxItems))
	})
}

func TestTeamDraftRandomLists(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 20000; i++ {
		a, b := make([]byte, rng.Intn(40)), make([]byte, rng.Intn(40))
		rng.Read(a)
		rng.Read(b)
		order := rng.Uint64()
		picker := func(round int) int { return int(order >> (round % 64) & 1) }
		maxItems := 0
		if rng.Intn(2) == 0 {
			maxItems = 1 + rng.Intn(50)
		}
		// A small alphabet makes ties, shared items and repeats common
		checkDraft(t, draftInput(a, b, 1+rng.Intn(60)), picker, maxItems)
	}
}

// The coin computes its hash without building the hashed strings, so it has
// to agree with the hash function it stands in for.
func TestInterleaveCoinMatchesHash(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	parts := []string{"", "a", "search-seed", "ranking-", "é", "日本", "😀", ":", "0", "9", "\xe6", "\x97\xa5", "\xf0\x9f"}
	text := func() string {
		s := ""
		for n := rng.Intn(4); n > 0; n-- {
			s += parts[rng.Intn(len(parts))]
		}
		return s
	}
	for i := 0; i < 20000; i++ {
		seed, rankingID := text(), text()
		coin := newInterleaveCoin(seed, rankingID)
		for _, round := range []int{0, 1, 9, 10, rng.Intn(1000000), 1 << 40} {
			want := 1
			if *hash(seed, rankingID+":"+strconv.Itoa(round), 2) < 0.5 {
				want = 0
			}
			require.Equal(t, want, coin.firstPicker(round), "seed %q ranking %q round %d", seed, rankingID, round)
		}
	}
}

// The draft is only a fair comparison if each ranker picks first half the
// time, whatever the ranking ids look like, and one round's pick says nothing
// about the next's.
func TestInterleaveFirstPickIsBalanced(t *testing.T) {
	const n = 200000
	ids := map[string]func(i int) string{
		"sequential": func(i int) string { return strconv.Itoa(i) },
		"prefixed":   func(i int) string { return "search-request-" + strconv.Itoa(i) },
		"uuid": func(i int) string {
			id, _ := newUUID()
			return id
		},
	}
	for name, rankingID := range ids {
		for _, seed := range []string{"search-seed", "", "a"} {
			var first [4]int
			var both [4][2][2]int
			for i := 0; i < n; i++ {
				id := rankingID(i)
				prev := -1
				for round := 0; round < 4; round++ {
					pick := 1
					if *hash(seed, id+":"+strconv.Itoa(round), 2) < 0.5 {
						pick = 0
					}
					first[round] += pick
					if prev >= 0 {
						both[round][prev][pick]++
					}
					prev = pick
				}
			}
			for round := 0; round < 4; round++ {
				share := float64(first[round]) / n
				// 5 standard deviations of a fair coin over n flips is 0.0056
				require.InDelta(t, 0.5, share, 0.006, "%s ids, seed %q, round %d", name, seed, round)
				if round > 0 {
					after0 := float64(both[round][0][1]) / float64(both[round][0][0]+both[round][0][1])
					after1 := float64(both[round][1][1]) / float64(both[round][1][0]+both[round][1][1])
					require.InDelta(t, after0, after1, 0.012, "%s ids, seed %q, round %d follows round %d", name, seed, round, round-1)
				}
			}
		}
	}
}
