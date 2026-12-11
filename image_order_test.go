package deck

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"slices"
	"testing"

	"google.golang.org/api/slides/v1"
)

func newImageFromMarkdown(t *testing.T, pathOrURL string) *Image {
	t.Helper()
	img, err := NewImageFromMarkdown(pathOrURL)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func TestGenerateActionsUpdatesReorderedImages(t *testing.T) {
	png := newImage(t, "testdata/test.png")
	gif := newImage(t, "testdata/test.gif")
	before := Slides{{Layout: "images", Titles: []string{"A"}, Images: []*Image{png, gif}}}

	t.Run("reordered images update the slide in place", func(t *testing.T) {
		after := Slides{{Layout: "images", Titles: []string{"A"}, Images: []*Image{gif, png}}}
		actions, err := generateActions(before, after)
		if err != nil {
			t.Fatal(err)
		}
		if len(actions) != 1 || actions[0].actionType != actionTypeUpdate || actions[0].index != 0 {
			t.Fatalf("got %v, want one update of page 1", toActionLogs(actions))
		}
	})

	t.Run("images in the same order leave the slide unchanged", func(t *testing.T) {
		after := Slides{{Layout: "images", Titles: []string{"A"}, Images: []*Image{png, gif}}}
		actions, err := generateActions(before, after)
		if err != nil {
			t.Fatal(err)
		}
		if len(actions) != 0 {
			t.Fatalf("got %v, want no actions", toActionLogs(actions))
		}
	})
}

func TestConvertToSlideReadsImagesInPlacementOrder(t *testing.T) {
	imageElement := func(url string, placeholder bool, x, y float64) *slides.PageElement {
		e := &slides.PageElement{
			ObjectId:  url,
			Image:     &slides.Image{ContentUrl: url},
			Transform: &slides.AffineTransform{TranslateX: x, TranslateY: y},
		}
		if placeholder {
			e.Image.Placeholder = &slides.Placeholder{Type: "PICTURE"}
		}
		return e
	}
	// PageElements lists the image created outside the placeholders first and the placeholders bottom to top,
	// while apply fills the placeholders top to bottom, then left to right, before creating the rest.
	page := &slides.Page{PageElements: []*slides.PageElement{
		imageElement("testdata/test.png", false, 100, 100),
		imageElement("testdata/test.gif", true, 0, 200),
		imageElement("testdata/test.jpeg", true, 300, 0),
		imageElement("img/logo.png", true, 0, 0),
	}}

	got := convertToSlide(page, map[string]*slides.Page{}).Images

	want := []*Image{
		newImage(t, "img/logo.png"),
		newImage(t, "testdata/test.jpeg"),
		newImage(t, "testdata/test.gif"),
		newImage(t, "testdata/test.png"),
	}
	if !slices.EqualFunc(got, want, (*Image).Equivalent) {
		urls := func(images []*Image) []string {
			var s []string
			for _, i := range images {
				s = append(s, i.url)
			}
			return s
		}
		t.Errorf("got images %v, want %v", urls(got), urls(want))
	}
}

func TestPlanOutsideImages(t *testing.T) {
	a := newImageFromMarkdown(t, "testdata/test.png")
	b := newImageFromMarkdown(t, "testdata/test.gif")
	c := newImageFromMarkdown(t, "testdata/test.jpeg")
	d := newImageFromMarkdown(t, "img/logo.png")
	notFromMarkdown := newImage(t, "img/social.png")
	notFromMarkdownA := newImage(t, "testdata/test.png")
	similar1, similar2 := newSimilarImages(t)
	similar1Copy, err := NewImageFromCodeBlock(bytes.NewReader(similar1.Bytes()))
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name             string
		desired          []*Image
		placeholderCount int
		placed           []*Image
		current          []*Image
		wantKeep         []bool
		wantStale        []*Image
	}{
		{
			name:             "unchanged images beyond the placeholders are kept",
			desired:          []*Image{a, b, c},
			placeholderCount: 2,
			current:          []*Image{c},
			wantKeep:         []bool{false, false, true},
		},
		{
			name:             "an image moved into a placeholder is placed there and removed from outside",
			desired:          []*Image{c, b, a},
			placeholderCount: 2,
			current:          []*Image{c},
			wantKeep:         []bool{false, false, false},
			wantStale:        []*Image{c},
		},
		{
			name:             "swapped images outside the placeholders are left where they are",
			desired:          []*Image{a, b, c},
			placeholderCount: 1,
			current:          []*Image{c, b},
			wantKeep:         []bool{false, true, true},
		},
		{
			name:             "an image whose alt text was replaced in Google Slides is not added again",
			desired:          []*Image{a, b},
			placeholderCount: 0,
			current:          []*Image{notFromMarkdownA},
			wantKeep:         []bool{true, false},
		},
		{
			name:             "an image built with NewImage keeps the same image from Markdown",
			desired:          []*Image{notFromMarkdownA},
			placeholderCount: 0,
			current:          []*Image{a},
			wantKeep:         []bool{true},
		},
		{
			name:             "an image moved into the placeholder is not kept for its similar neighbor",
			desired:          []*Image{similar2, similar1},
			placeholderCount: 1,
			current:          []*Image{similar2},
			wantKeep:         []bool{false, false},
			wantStale:        []*Image{similar2},
		},
		{
			name:             "an image outside is not paired with the image a placeholder already holds",
			desired:          []*Image{similar1, similar2},
			placeholderCount: 1,
			placed:           []*Image{similar1},
			current:          []*Image{similar1Copy},
			wantKeep:         []bool{false, true},
		},
		{
			name:             "the same image twice is matched one to one",
			desired:          []*Image{a, a},
			placeholderCount: 0,
			current:          []*Image{a},
			wantKeep:         []bool{true, false},
		},
		{
			name:             "removing an image keeps the ones around it",
			desired:          []*Image{a, c},
			placeholderCount: 0,
			current:          []*Image{a, b, c},
			wantKeep:         []bool{true, true},
			wantStale:        []*Image{b},
		},
		{
			name:             "fewer images than placeholders keeps nothing",
			desired:          []*Image{a},
			placeholderCount: 2,
			current:          []*Image{d},
			wantKeep:         []bool{false},
			wantStale:        []*Image{d},
		},
		{
			name:             "an image not from Markdown already on the slide is not added again",
			desired:          []*Image{a, notFromMarkdown},
			placeholderCount: 0,
			current:          []*Image{notFromMarkdown, a},
			wantKeep:         []bool{true, true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			keep, stale := planOutsideImages(tt.desired, tt.placeholderCount, tt.placed, tt.current)
			if !slices.Equal(keep, tt.wantKeep) {
				t.Errorf("keep = %v, want %v", keep, tt.wantKeep)
			}
			if !slices.Equal(stale, tt.wantStale) {
				t.Errorf("stale = %v, want %v", stale, tt.wantStale)
			}
		})
	}
}

// newSimilarImages returns two images whose data differ in one pixel, so that they are equivalent to each other
// the way two code blocks differing by one line are.
func newSimilarImages(t *testing.T) (*Image, *Image) {
	t.Helper()
	f, err := os.Open("testdata/test.png")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	src, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	encode := func(dot bool) *Image {
		img := image.NewRGBA(src.Bounds())
		draw.Draw(img, img.Bounds(), src, src.Bounds().Min, draw.Src)
		if dot {
			img.Set(img.Bounds().Min.X, img.Bounds().Min.Y, color.RGBA{R: 255, A: 255})
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		i, err := NewImageFromCodeBlock(&buf)
		if err != nil {
			t.Fatal(err)
		}
		return i
	}
	a, b := encode(false), encode(true)
	if a.Checksum() == b.Checksum() || !a.Equivalent(b) {
		t.Fatal("want two different images that are equivalent to each other")
	}
	return a, b
}

func TestGenerateActionsUpdatesSwappedSimilarImages(t *testing.T) {
	a, b := newSimilarImages(t)
	before := Slides{{Layout: "images", Titles: []string{"A"}, Images: []*Image{a, b}}}
	after := Slides{{Layout: "images", Titles: []string{"A"}, Images: []*Image{b, a}}}
	actions, err := generateActions(before, after)
	if err != nil {
		t.Fatal(err)
	}
	if len(actions) != 1 || actions[0].actionType != actionTypeUpdate || actions[0].index != 0 {
		t.Fatalf("got %v, want one update of page 1", toActionLogs(actions))
	}
}

func TestSlideEqualImagesReadFromGoogleSlides(t *testing.T) {
	png := newImageFromMarkdown(t, "testdata/test.png")
	gif := newImageFromMarkdown(t, "testdata/test.gif")
	jpeg := newImageFromMarkdown(t, "testdata/test.jpeg")
	similar1, similar2 := newSimilarImages(t)
	readBack := func(placed int, images ...*Image) *Slide {
		return &Slide{Layout: "images", Images: images, placedImages: placed, imagePlacementKnown: true}
	}
	desired := func(images ...*Image) *Slide {
		return &Slide{Layout: "images", Images: images}
	}

	tests := []struct {
		name    string
		current *Slide
		desired *Slide
		want    bool
	}{
		{
			name:    "images outside the placeholders in another order",
			current: readBack(1, png, jpeg, gif),
			desired: desired(png, gif, jpeg),
			want:    true,
		},
		{
			name:    "images in the placeholders in another order",
			current: readBack(2, gif, png, jpeg),
			desired: desired(png, gif, jpeg),
			want:    false,
		},
		{
			name:    "an image moved across the placeholder boundary",
			current: readBack(1, png, gif, jpeg),
			desired: desired(gif, png, jpeg),
			want:    false,
		},
		{
			name:    "similar images swapped in the placeholders",
			current: readBack(2, similar1, similar2),
			desired: desired(similar2, similar1),
			want:    false,
		},
		{
			name:    "similar images swapped across the placeholder boundary",
			current: readBack(1, similar1, similar2),
			desired: desired(similar2, similar1),
			want:    false,
		},
		{
			name:    "similar images swapped outside the placeholders",
			current: readBack(0, similar1, similar2),
			desired: desired(similar2, similar1),
			want:    true,
		},
		{
			name:    "two slides read from Google Slides with different images in placeholders",
			current: readBack(0, png, gif),
			desired: readBack(2, gif, png),
			want:    false,
		},
		{
			name:    "the same image twice outside against two different images",
			current: readBack(0, png, png),
			desired: desired(png, gif),
			want:    false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.current.Equal(tt.desired); got != tt.want {
				t.Errorf("current.Equal(desired) = %v, want %v", got, tt.want)
			}
			if got := tt.desired.Equal(tt.current); got != tt.want {
				t.Errorf("desired.Equal(current) = %v, want %v", got, tt.want)
			}
		})
	}
}

// newReencodedImage returns testdata/test.png encoded again, so that it has the same pixels in different bytes,
// as an image read back from Google Slides often does.
func newReencodedImage(t *testing.T) *Image {
	t.Helper()
	f, err := os.Open("testdata/test.png")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	src, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, src); err != nil {
		t.Fatal(err)
	}
	i, err := NewImageFromCodeBlock(&buf)
	if err != nil {
		t.Fatal(err)
	}
	return i
}

func TestImagesWithSamePixelsInDifferentBytes(t *testing.T) {
	a := newImageFromMarkdown(t, "testdata/test.png")
	a.fromMarkdown = true
	reencoded := newReencodedImage(t)
	// NewImageFromCodeBlock and NewImageFromMarkdown differ only in url, which Equivalent ignores.
	if a.Checksum() == reencoded.Checksum() || !a.Equivalent(reencoded) {
		t.Fatal("want the same pixels in different bytes")
	}

	current := &Slide{Layout: "images", Images: []*Image{a, reencoded}, imagePlacementKnown: true}
	desired := &Slide{Layout: "images", Images: []*Image{a, a}}
	if !current.Equal(desired) {
		t.Error("a slide holding the same image twice, once encoded again, should equal the desired slide")
	}

	keep, stale := planOutsideImages([]*Image{a, a}, 0, nil, []*Image{a, reencoded})
	if !slices.Equal(keep, []bool{true, true}) || len(stale) != 0 {
		t.Errorf("keep = %v, stale = %d, want both kept and nothing stale", keep, len(stale))
	}
}

func TestMinCostAssignment(t *testing.T) {
	const x = 1000
	tests := []struct {
		name string
		cost [][]int
		want []int
	}{
		{
			// Taking the cheapest pair first, row 0 to column 0, would leave row 1 with only the forbidden column.
			name: "the cheapest pair is not part of the complete pairing",
			cost: [][]int{{1, 2}, {2, x}},
			want: []int{1, 0},
		},
		{
			name: "the same costs listed in the other order",
			cost: [][]int{{2, 1}, {x, 2}},
			want: []int{0, 1},
		},
		{
			name: "three rows",
			cost: [][]int{{4, 1, 3}, {2, 0, 5}, {3, 2, 2}},
			want: []int{1, 0, 2},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := minCostAssignment(tt.cost); !slices.Equal(got, tt.want) {
				t.Errorf("minCostAssignment() = %v, want %v", got, tt.want)
			}
		})
	}
}
