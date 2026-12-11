package md

import (
	"testing"

	"github.com/k1LoW/deck"
)

func testContentImages(t *testing.T, paths ...string) []*deck.Image {
	t.Helper()
	images := make([]*deck.Image, 0, len(paths))
	for _, p := range paths {
		img, err := deck.NewImage(p)
		if err != nil {
			t.Fatalf("NewImage(%s) = %v", p, err)
		}
		images = append(images, img)
	}
	return images
}

func TestContentEqualIsSensitiveToImageOrder(t *testing.T) {
	same := &Content{Layout: "content", Images: testContentImages(t, "../testdata/test.png", "../testdata/test.gif")}
	sameAgain := &Content{Layout: "content", Images: testContentImages(t, "../testdata/test.png", "../testdata/test.gif")}
	swapped := &Content{Layout: "content", Images: testContentImages(t, "../testdata/test.gif", "../testdata/test.png")}
	other := &Content{Layout: "content", Images: testContentImages(t, "../testdata/test.png", "../testdata/test.jpeg")}

	if !contentEqual(same, sameAgain) {
		t.Error("contentEqual() = false for two pages with the same images in the same order")
	}
	if contentEqual(same, swapped) {
		t.Error("contentEqual() = true for a page that only reorders its images, so `deck apply --watch` cannot see the change")
	}
	if contentEqual(same, other) {
		t.Error("contentEqual() = true for pages with a different image")
	}
}
