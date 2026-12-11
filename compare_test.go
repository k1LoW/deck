package deck

import "testing"

func imageOrderSlide(t *testing.T, paths ...string) *Slide {
	t.Helper()
	images := make([]*Image, 0, len(paths))
	for _, p := range paths {
		images = append(images, newImage(t, p))
	}
	return &Slide{Layout: "content", Images: images}
}

func TestSlideEqualIsSensitiveToImageOrder(t *testing.T) {
	same := imageOrderSlide(t, "testdata/test.png", "testdata/test.gif")
	sameAgain := imageOrderSlide(t, "testdata/test.png", "testdata/test.gif")
	swapped := imageOrderSlide(t, "testdata/test.gif", "testdata/test.png")

	if !same.Equal(sameAgain) {
		t.Error("Equal() = false for two slides with the same images in the same order")
	}
	if same.Equal(swapped) {
		t.Error("Equal() = true for the same images in a different order, but images are placed into the placeholders in order")
	}
	if !imagesEquivalent(same.Images, swapped.Images) {
		t.Error("imagesEquivalent() = false for the same images in a different order, but pairing must not depend on the order")
	}
}

func TestGenerateUpdateActionsReflectsImageReorder(t *testing.T) {
	before := Slides{imageOrderSlide(t, "testdata/test.png", "testdata/test.gif")}
	after := Slides{imageOrderSlide(t, "testdata/test.gif", "testdata/test.png")}

	if score := getSimilarity(before[0], after[0]); score >= 500 {
		t.Fatalf("getSimilarity() = %d, want less than 500 so the reordered slide is seen as changed", score)
	}

	actions := generateUpdateActions(before, after, map[int]int{0: 0})
	if len(actions) != 1 {
		t.Fatalf("generateUpdateActions() returned %d actions, want 1 update action", len(actions))
	}
	if actions[0].actionType != actionTypeUpdate {
		t.Errorf("action type = %v, want update", actions[0].actionType)
	}
	if got, want := actions[0].slide.Images[0].Checksum(), after[0].Images[0].Checksum(); got != want {
		t.Errorf("first image of the updated slide = %d, want %d", got, want)
	}
}
