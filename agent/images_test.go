package agent

import (
	"strings"
	"testing"
)

func TestImagesToOmit(t *testing.T) {
	for _, tc := range []struct{ n, max, want int }{
		{n: 5, max: 0, want: 0},
		{n: 8, max: 8, want: 0},
		{n: 9, max: 8, want: 4},
		{n: 11, max: 8, want: 4},
		{n: 12, max: 8, want: 8},
		{n: 13, max: 8, want: 8},
		{n: 6, max: 5, want: 2},
		{n: 7, max: 5, want: 4},
		{n: 3, max: 2, want: 2},
		{n: 3, max: 1, want: 2},
	} {
		if got := imagesToOmit(tc.n, tc.max); got != tc.want {
			t.Errorf("imagesToOmit(%d, %d) = %d, want %d", tc.n, tc.max, got, tc.want)
		}
		if tc.max > 0 && tc.n > 0 {
			if kept := tc.n - imagesToOmit(tc.n, tc.max); kept < 1 || kept > tc.max {
				t.Errorf("imagesToOmit(%d, %d) keeps %d", tc.n, tc.max, kept)
			}
		}
	}
}

// the images omitted change only when a whole batch goes, so the history sent
// stays a prefix of the next one in between
func TestImagesToOmitInBatches(t *testing.T) {
	changes := 0
	prev := 0
	for n := 1; n <= 40; n++ {
		if o := imagesToOmit(n, 8); o != prev {
			changes++
			prev = o
		}
	}
	// at the 9th image, then every 4th: 12, 16, ..., 40
	if changes != 9 {
		t.Fatalf("omitted count changed %d times over 40 images, want 9", changes)
	}
}

func imageMsg(path string) Message {
	return Message{Role: RoleUser, Content: []Part{{Type: PartImage, URL: "data:image/png;base64,AAAA", Path: path}}}
}

func TestLimitImages(t *testing.T) {
	msgs := Messages{
		{Role: RoleUser, Content: []Part{{Type: PartText, Text: "look"}, {Type: PartImage, URL: "data:image/png;base64,AAAA", Path: "/a.png"}}},
		imageMsg(""),
		{Role: RoleAssistant, Content: []Part{{Type: PartText, Text: "seen"}}},
		imageMsg("/c.png"),
	}
	limited, omitted := limitImages(msgs, 2)
	if omitted != 2 {
		t.Fatalf("omitted = %d, want 2", omitted)
	}
	if got := limited[0].Content[1]; got.Type != PartText || !strings.Contains(got.Text, "/a.png") {
		t.Fatalf("first image: %+v", got)
	}
	if got := limited[1].Content[0]; got.Type != PartText || !strings.Contains(got.Text, "left out") {
		t.Fatalf("second image: %+v", got)
	}
	if got := limited[3].Content[0]; got.Type != PartImage {
		t.Fatalf("newest image should be kept: %+v", got)
	}
	if msgs[0].Content[1].Type != PartImage || msgs[1].Content[0].Type != PartImage {
		t.Fatal("limitImages changed its input")
	}

	if same, omitted := limitImages(msgs, 0); omitted != 0 || &same[0] != &msgs[0] {
		t.Fatal("no limit should return msgs as is")
	}
}

// images the model has not answered yet, such as several read in one step,
// are all sent even past the limit; only answered ones are left out
func TestLimitImagesKeepsUnanswered(t *testing.T) {
	msgs := Messages{
		imageMsg("/old.png"),
		{Role: RoleAssistant, Content: []Part{{Type: PartText, Text: "reading three"}}},
		imageMsg("/1.png"),
		imageMsg("/2.png"),
		imageMsg("/3.png"),
	}
	limited, omitted := limitImages(msgs, 2)
	if omitted != 1 || limited[0].Content[0].Type != PartText {
		t.Fatalf("omitted = %d, first = %+v; want only the answered image left out", omitted, limited[0].Content[0])
	}
	for i := 2; i < 5; i++ {
		if limited[i].Content[0].Type != PartImage {
			t.Fatalf("unanswered image %d was left out", i)
		}
	}

	// once answered, they are limited like any other
	msgs = append(msgs, Message{Role: RoleAssistant, Content: []Part{{Type: PartText, Text: "done"}}})
	if _, omitted := limitImages(msgs, 2); omitted != imagesToOmit(4, 2) {
		t.Fatalf("after the answer omitted = %d, want %d", omitted, imagesToOmit(4, 2))
	}
}
