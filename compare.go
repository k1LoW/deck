package deck

import (
	"bytes"
	"cmp"
	"encoding/json"
	"math"
	"slices"
	"strings"
)

func (s Slides) Equal(other Slides) bool { //nostyle:recvtype
	return slices.EqualFunc(s, other, func(a, b *Slide) bool {
		return a.Equal(b)
	})
}

func (s *Slide) Equal(other *Slide) bool {
	if s == nil || other == nil {
		return s == other
	}
	return s.Layout == other.Layout &&
		slices.Equal(s.Titles, other.Titles) &&
		slices.Equal(s.Subtitles, other.Subtitles) &&
		bodiesEqual(s.Bodies, other.Bodies) &&
		s.imagesEqual(other) &&
		blockQuotesEqual(s.BlockQuotes, other.BlockQuotes) &&
		tablesEqual(s.tablesForComparison(), other.tablesForComparison()) &&
		s.SpeakerNote == other.SpeakerNote
}

func (s *Slide) tablesForComparison() []*Table {
	if s.renderedTables != nil {
		return tableRenderContents(s.renderedTables)
	}
	return s.Tables
}

// tableTextStylesMatch is kept out of Equal because Equal drives slide pairing,
// and a template-only style change must restyle the table without moving which slides pair up.
func (s *Slide) tableTextStylesMatch(other *Slide) bool {
	current, rendered := s.slidesTables, other.renderedTables
	if current == nil || rendered == nil {
		current, rendered = other.slidesTables, s.renderedTables
	}
	if current == nil || rendered == nil {
		return true
	}
	// handleTableUpdates maps only deck-created tables to the Markdown tables, so updating a slide that
	// also holds a table deck did not create would recreate its tables instead of restyling them.
	if slices.Contains(current, nil) {
		return true
	}
	return tableTextStylesMatch(current, rendered)
}

func bodiesEqual(bodies1, bodies2 []*Body) bool {
	return slices.EqualFunc(bodies1, bodies2, func(a, b *Body) bool {
		return slices.EqualFunc(a.Paragraphs, b.Paragraphs, paragraphEqual)
	})
}

// imagesEqual compares the images in image placeholders in order, because apply fills the placeholders by position.
// Images outside the placeholders are compared regardless of order, because their order only stacks them on the slide
// and apply leaves them where they are rather than recreating them, which would drop a position or size set by hand.
// Which images sit in placeholders is known only from a slide read from Google Slides. Without one, all are compared in order.
//
// The slides are equal when pairing each placeholder image with the one at its position, and the rest among
// themselves, is as close as the closest pairing of the images overall. Two similar images, such as code blocks that
// differ by a line, are equivalent to each other, so a swap of them is told apart only by finding a closer pairing,
// and that pairing may cross the placeholder boundary.
func (s *Slide) imagesEqual(other *Slide) bool {
	if len(s.Images) != len(other.Images) {
		return false
	}
	if s.imagePlacementKnown && other.imagePlacementKnown && s.placedImages != other.placedImages {
		return false
	}
	placed, known := s.placedImages, s.imagePlacementKnown
	if !known {
		placed, known = other.placedImages, other.imagePlacementKnown
	}
	n := len(s.Images)
	if known {
		n = min(placed, n)
	}
	_, matched, constrainedCost := assignImages(s.Images, other.Images, func(i, j int) (bool, int) {
		return (i < n && j == i) || (i >= n && j >= n), 0
	})
	if matched != len(s.Images) {
		return false
	}
	_, _, freeCost := assignImages(s.Images, other.Images, func(int, int) (bool, int) { return true, 0 })
	return constrainedCost == freeCost
}

// assignImages pairs images1 with images2 one to one so that as many equivalent images as possible are paired and,
// among those pairings, the total distance is smallest. allowed says whether images1[i] may pair with images2[j],
// and gives a tie breaker that only decides between pairings of the same total distance.
// It returns, for each image of images1, the index of its pair in images2 or -1, how many are paired, and the
// total distance.
func assignImages(images1, images2 []*Image, allowed func(i, j int) (bool, int)) (pair []int, matched, total int) {
	size := max(len(images1), len(images2))
	pair = make([]int, len(images1))
	for i := range pair {
		pair[i] = -1
	}
	if size == 0 {
		return pair, 0, 0
	}
	// A distance is at most 5 and a tie breaker at most size, so weighting distances by size+1 keeps tie breakers
	// from outweighing any distance, and an unpaired image costs more than every distance of a full pairing.
	weight := size + 1
	unpaired := (5*weight+size)*size + 1
	cost := make([][]int, size)
	distances := make([][]int, size)
	for i := range size {
		cost[i] = make([]int, size)
		distances[i] = make([]int, size)
		for j := range size {
			cost[i][j] = unpaired
			if i >= len(images1) || j >= len(images2) {
				continue
			}
			ok, tieBreaker := allowed(i, j)
			if !ok {
				continue
			}
			d, ok := images1[i].distance(images2[j])
			if !ok {
				continue
			}
			cost[i][j] = d*weight + tieBreaker
			distances[i][j] = d
		}
	}
	for i, j := range minCostAssignment(cost) {
		if i >= len(images1) || cost[i][j] == unpaired {
			continue
		}
		pair[i] = j
		matched++
		total += distances[i][j]
	}
	return pair, matched, total
}

// minCostAssignment solves the assignment problem for a square cost matrix with the Hungarian algorithm and returns,
// for each row, its column. solveAssignment is not reused because it falls back to a greedy assignment, and a greedy
// assignment can leave an image unpaired even though a complete pairing exists.
func minCostAssignment(cost [][]int) []int {
	n := len(cost)
	const inf = math.MaxInt / 2
	// Rows and columns are 1-based here, and column 0 holds the row being added.
	u := make([]int, n+1)
	v := make([]int, n+1)
	rowOf := make([]int, n+1)
	way := make([]int, n+1)
	for i := 1; i <= n; i++ {
		rowOf[0] = i
		j0 := 0
		minv := make([]int, n+1)
		used := make([]bool, n+1)
		for j := range minv {
			minv[j] = inf
		}
		for {
			used[j0] = true
			i0, delta, j1 := rowOf[j0], inf, 0
			for j := 1; j <= n; j++ {
				if used[j] {
					continue
				}
				if c := cost[i0-1][j-1] - u[i0] - v[j]; c < minv[j] {
					minv[j], way[j] = c, j0
				}
				if minv[j] < delta {
					delta, j1 = minv[j], j
				}
			}
			for j := 0; j <= n; j++ {
				if used[j] {
					u[rowOf[j]] += delta
					v[j] -= delta
				} else {
					minv[j] -= delta
				}
			}
			j0 = j1
			if rowOf[j0] == 0 {
				break
			}
		}
		for j0 != 0 {
			j1 := way[j0]
			rowOf[j0] = rowOf[j1]
			j0 = j1
		}
	}
	assignment := make([]int, n)
	for j := 1; j <= n; j++ {
		assignment[rowOf[j]-1] = j - 1
	}
	return assignment
}

// imagesEquivalent ignores order so that a slide whose images were only reordered still scores as similar when pairing slides.
func imagesEquivalent(images1, images2 []*Image) bool {
	sorted1 := make([]*Image, len(images1))
	copy(sorted1, images1)
	sorted2 := make([]*Image, len(images2))
	copy(sorted2, images2)

	f := func(a *Image, b *Image) int {
		c := cmp.Compare(a.link, b.link)
		if c != 0 {
			return c
		}
		return int(a.Checksum()) - int(b.Checksum())
	}
	slices.SortFunc(sorted1, f)
	slices.SortFunc(sorted2, f)

	return slices.EqualFunc(sorted1, sorted2, func(a, b *Image) bool {
		return a.Equivalent(b)
	})
}

func blockQuotesEqual(bq1, bq2 []*BlockQuote) bool {
	f := func(a *BlockQuote, b *BlockQuote) int {
		if a.Nesting != b.Nesting {
			return a.Nesting - b.Nesting
		}
		jsonA, _ := json.Marshal(a.Paragraphs)
		jsonB, _ := json.Marshal(b.Paragraphs)
		return bytes.Compare(jsonA, jsonB)
	}
	slices.SortFunc(bq1, f)
	slices.SortFunc(bq2, f)

	return slices.EqualFunc(bq1, bq2, func(a, b *BlockQuote) bool {
		if a == nil || b == nil {
			return a == b
		}
		return a.Nesting == b.Nesting &&
			slices.EqualFunc(a.Paragraphs, b.Paragraphs, paragraphEqual)
	})
}

func paragraphEqual(paragraph1, paragraph2 *Paragraph) bool {
	if paragraph1 == nil || paragraph2 == nil {
		return paragraph1 == paragraph2
	}
	if paragraph1.Bullet != paragraph2.Bullet || paragraph1.Nesting != paragraph2.Nesting {
		return false
	}
	merged1 := mergeFragments(paragraph1.Fragments)
	merged2 := mergeFragments(paragraph2.Fragments)

	return slices.EqualFunc(merged1, merged2, func(a, b *Fragment) bool {
		return strings.TrimRight(a.Value, "\n") == strings.TrimRight(b.Value, "\n") &&
			a.StylesEqual(b)
	})
}

func mergeFragments(in []*Fragment) []*Fragment {
	var merged []*Fragment
	if len(in) == 0 {
		return merged
	}
	for i := range len(in) {
		value := in[i].Value
		if i > 0 {
			// Merge with previous fragment if possible
			if in[i-1].StylesEqual(in[i]) {
				merged[len(merged)-1].Value += value
				continue
			}
		}
		merged = append(merged, &Fragment{
			Value:     in[i].Value,
			Bold:      in[i].Bold,
			Italic:    in[i].Italic,
			Link:      in[i].Link,
			Code:      in[i].Code,
			StyleName: in[i].StyleName,
		})
	}
	return merged
}

func tablesEqual(tables1, tables2 []*Table) bool {
	return slices.EqualFunc(tables1, tables2, func(a, b *Table) bool {
		if a == nil || b == nil {
			return a == b
		}
		return slices.EqualFunc(a.Rows, b.Rows, tableRowEqual)
	})
}

func tableRowEqual(row1, row2 *TableRow) bool {
	if row1 == nil || row2 == nil {
		return row1 == row2
	}
	return slices.EqualFunc(row1.Cells, row2.Cells, tableCellEqual)
}

func tableCellEqual(cell1, cell2 *TableCell) bool {
	if cell1 == nil || cell2 == nil {
		return cell1 == cell2
	}
	if cell1.Alignment != cell2.Alignment || cell1.IsHeader != cell2.IsHeader {
		return false
	}
	return slices.EqualFunc(mergeFragments(cell1.Fragments), mergeFragments(cell2.Fragments), func(a, b *Fragment) bool {
		return a.Value == b.Value && a.StylesEqual(b)
	})
}
