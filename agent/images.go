package agent

import "fmt"

// limitImages returns a copy of msgs with its oldest images replaced by a note,
// half the limit at a time so the prompt cache matches between batches, and
// how many it replaced. Images the model has not answered yet are always sent.
//   - maxImages: how many images to send; <= 0 means all
func limitImages(msgs Messages, maxImages int) (Messages, int) {
	answered := len(msgs)
	for answered > 0 && msgs[answered-1].Role != RoleAssistant {
		answered--
	}
	omit := min(imagesToOmit(countImages(msgs), maxImages), countImages(msgs[:answered]))
	if omit == 0 {
		return msgs, 0
	}
	out := make(Messages, len(msgs))
	left := omit
	for i, msg := range msgs {
		out[i] = msg
		if left == 0 {
			continue
		}
		var content []Part
		for j, p := range msg.Content {
			if p.Type != PartImage || left == 0 {
				continue
			}
			if content == nil {
				content = append([]Part(nil), msg.Content...)
			}
			content[j] = omittedImage(p)
			left--
		}
		if content != nil {
			out[i].Content = content
		}
	}
	return out, omit
}

// imagesToOmit returns how many of n images to leave out under maxImages.
func imagesToOmit(n, maxImages int) int {
	if maxImages <= 0 || n <= maxImages {
		return 0
	}
	if maxImages == 1 {
		return n - 1
	}
	batch := maxImages / 2
	keep := maxImages - batch
	return (n - keep) / batch * batch
}

func omittedImage(p Part) Part {
	text := "[an earlier image was left out to save context]"
	if p.Path != "" {
		text = fmt.Sprintf("[an earlier image was left out to save context; read %s again to see it]", p.Path)
	}
	return Part{Type: PartText, Text: text}
}
