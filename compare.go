package deck

import (
	"bytes"
	"cmp"
	"encoding/json"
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
func (s *Slide) imagesEqual(other *Slide) bool {
	if len(s.Images) != len(other.Images) {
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
	for i := range n {
		if !imagesPair(s.Images[i], other.Images[i], s.Images, other.Images) {
			return false
		}
	}
	return !slices.Contains(matchImages(s.Images[n:], other.Images[n:], s.Images, other.Images), -1)
}

// imagesPair reports whether a from images1 and b from images2 are equivalent and neither has a strictly closer
// match anywhere in the other list. Two similar images, such as code blocks that differ by a line, are equivalent
// to each other, so without the closer match check a swap of them would compare as no change, and an image left
// in the wrong place would be taken for its similar neighbor. The whole lists are searched, not only the same side
// of the placeholder boundary, because a swap can move an image across it.
func imagesPair(a, b *Image, images1, images2 []*Image) bool {
	d, ok := a.distance(b)
	if !ok {
		return false
	}
	if d == 0 {
		return true
	}
	closer := func(x *Image, others []*Image) bool {
		return slices.ContainsFunc(others, func(o *Image) bool {
			do, ok := x.distance(o)
			return ok && do < d
		})
	}
	return !closer(a, images2) && !closer(b, images1)
}

// matchImages pairs each image of want with a distinct image of have that imagesPair accepts against wantAll and
// haveAll, closest pairs first, and returns for each image of want the index of its match in have, or -1.
// Ties go to the earlier images.
func matchImages(want, have, wantAll, haveAll []*Image) []int {
	type pair struct{ w, h, d int }
	var pairs []pair
	for w := range want {
		for h := range have {
			if !imagesPair(want[w], have[h], wantAll, haveAll) {
				continue
			}
			d, _ := want[w].distance(have[h])
			pairs = append(pairs, pair{w, h, d})
		}
	}
	slices.SortStableFunc(pairs, func(a, b pair) int { return cmp.Compare(a.d, b.d) })
	matched := make([]int, len(want))
	for i := range matched {
		matched[i] = -1
	}
	used := make([]bool, len(have))
	for _, p := range pairs {
		if matched[p.w] >= 0 || used[p.h] {
			continue
		}
		matched[p.w] = p.h
		used[p.h] = true
	}
	return matched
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
