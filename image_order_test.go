package deck

import (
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

	tests := []struct {
		name             string
		desired          []*Image
		placeholderCount int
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
			name:             "swapped images outside the placeholders are recreated in the new order",
			desired:          []*Image{a, b, c},
			placeholderCount: 1,
			current:          []*Image{c, b},
			wantKeep:         []bool{false, true, false},
			wantStale:        []*Image{c},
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
			keep, stale := planOutsideImages(tt.desired, tt.placeholderCount, tt.current)
			if !slices.Equal(keep, tt.wantKeep) {
				t.Errorf("keep = %v, want %v", keep, tt.wantKeep)
			}
			if !slices.Equal(stale, tt.wantStale) {
				t.Errorf("stale = %v, want %v", stale, tt.wantStale)
			}
		})
	}
}
