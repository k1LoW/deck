package deck

import (
	"slices"
	"testing"

	"google.golang.org/api/slides/v1"
)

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
