package clipboard

import (
	"strings"

	"github.com/caelyreth/incipit/internal/app/html"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/syntax"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// The clipboard formats a paste reads besides Format, as the system names
// them.
const (
	FormatHTML     = "text/html"
	FormatMarkdown = "text/markdown"
	FormatText     = "text/plain"
)

// PasteFormats are the formats a paste reads, in the order it prefers them.
var PasteFormats = []string{Format, FormatHTML, FormatMarkdown, FormatText}

// Clip is what a paste reads from the clipboard: the paste, and the local
// pictures its Markdown names on lines of their own, which the host keeps
// before pasting (Kept).
type Clip struct {
	Paste    vocab.Paste
	Pictures []syntax.LocalPicture
	text     string
}

// Read reads a paste from what the clipboard holds, each representation
// parsed once: Incipit's slice, else rich HTML, else a table of tabs,
// else Markdown (the clipboard's own, else its text), else the text as
// it is. Local pictures are found only in Markdown text, where accept
// takes their files; nil finds none.
func Read(read func(format string) []byte, accept func(path string) bool) Clip {
	if raw := read(Format); len(raw) > 0 {
		if slice, err := Decode(raw); err == nil {
			return Clip{Paste: vocab.Paste{Slice: slice, Text: vocab.PlainText(profile.Profile, slice)}}
		}
	}
	rawText := read(FormatText)
	if raw := read(FormatHTML); len(raw) > 0 {
		if slice, rich := html.Parse(raw); rich && !slice.Empty() {
			text := string(rawText)
			if text == "" {
				text = vocab.PlainText(profile.Profile, slice)
			}
			return Clip{Paste: vocab.Paste{Slice: slice, Text: text}}
		}
	}
	text := string(rawText)
	if strings.IndexByte(text, '\t') >= 0 {
		if slice, ok := TableText(text); ok {
			return Clip{Paste: vocab.Paste{Slice: slice, Text: text}}
		}
	}
	rawSource := rawText
	var source string
	if rawMD := read(FormatMarkdown); len(rawMD) > 0 {
		rawSource = rawMD
		if accept != nil {
			source = string(rawMD)
		}
	} else {
		source = text
	}
	if accept != nil && len(rawSource) > 0 {
		if pics := syntax.LocalPictures(source, accept); len(pics) > 0 {
			return Clip{Paste: vocab.Paste{Text: text}, Pictures: pics, text: source}
		}
	}
	if slice, ok := syntax.ParseMarkdownSliceBytes(rawSource, syntax.MarkdownSliceOptions{}); ok && !slice.Empty() {
		return Clip{Paste: vocab.Paste{Slice: slice, Text: text}}
	}
	return Clip{Paste: vocab.Paste{Text: text}}
}

// Kept is the paste once the host kept the clip's pictures, kept[i] for
// Pictures[i] (no media where it could not): each kept picture a figure,
// one not kept left as its Markdown.
func (c Clip) Kept(kept []profile.Picture) vocab.Paste {
	used := make([]bool, len(c.Pictures))
	slice, ok := syntax.ParseMarkdownSlice(c.text, syntax.MarkdownSliceOptions{
		Picture: func(source string) (profile.Picture, bool) {
			for i, p := range c.Pictures {
				if !used[i] && p.Source == source && i < len(kept) && kept[i].Media != "" {
					used[i] = true
					return kept[i], true
				}
			}
			return profile.Picture{}, false
		},
	})
	if ok && !slice.Empty() {
		return vocab.Paste{Slice: slice, Text: c.Paste.Text}
	}
	return c.Paste
}
