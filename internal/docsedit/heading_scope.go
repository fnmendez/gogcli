package docsedit

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"google.golang.org/api/docs/v1"
)

var (
	errEmptyHeading                  = errors.New("empty heading")
	errHeadingContainsNonTextContent = errors.New("heading contains unsupported non-text content")
	errHeadingMissingTerminalNewline = errors.New("heading lacks its terminal newline")
	errHeadingNotFound               = errors.New("exact heading was not found")
	errHeadingAmbiguous              = errors.New("exact heading is ambiguous")
	errInvalidHeadingIndexes         = errors.New("invalid heading section indexes")
)

// IndexRange is a half-open Google Docs UTF-16 range.
//
//nolint:tagliatelle // Existing Docs command JSON uses camelCase indexes.
type IndexRange struct {
	StartIndex int64 `json:"startIndex"`
	EndIndex   int64 `json:"endIndex"`
}

// HeadingBoundary describes the heading that ends a section.
type HeadingBoundary struct {
	Text  string `json:"text"`
	Level int    `json:"level"`
	Index int64  `json:"index"`
}

// HeadingSection is the top-level body section beneath one exact heading.
// Nested headings belong to the section; a heading of the same or a higher
// level ends it.
//
//nolint:tagliatelle // Existing Docs command JSON uses camelCase fields.
type HeadingSection struct {
	Heading      string           `json:"heading"`
	Level        int              `json:"level"`
	HeadingRange IndexRange       `json:"headingRange"`
	ContentRange IndexRange       `json:"contentRange"`
	Boundary     *HeadingBoundary `json:"boundary,omitempty"`
	TabID        string           `json:"tabId,omitempty"`
}

// HeadingOutlineItem is the semantic identity of one top-level heading.
// Indexes are deliberately excluded so suggestion views can be compared even
// when pending text changes shift later UTF-16 positions.
type HeadingOutlineItem struct {
	Text     string
	Level    int
	Complete bool
}

type headingParagraph struct {
	text            string
	level           int
	startIndex      int64
	endIndex        int64
	incompleteCause error
}

// HeadingOutline returns the semantic outline formed by top-level body
// headings. Headings in tables and tables of contents are not document-section
// boundaries.
func HeadingOutline(document *docs.Document) []HeadingOutlineItem {
	headings := topLevelHeadings(document)

	outline := make([]HeadingOutlineItem, 0, len(headings))
	for _, heading := range headings {
		outline = append(outline, HeadingOutlineItem{
			Text:     heading.text,
			Level:    heading.level,
			Complete: heading.incompleteCause == nil,
		})
	}

	return outline
}

// HasSuggestedHeadingStyleChange reports whether a top-level paragraph has a
// pending named-style suggestion. Such a change can create, remove, or change
// a heading boundary even when a suggestion view leaves ParagraphStyle
// unchanged.
func HasSuggestedHeadingStyleChange(document *docs.Document) bool {
	if document == nil || document.Body == nil {
		return false
	}

	for _, element := range document.Body.Content {
		if element == nil || element.Paragraph == nil {
			continue
		}

		for _, suggestion := range element.Paragraph.SuggestedParagraphStyleChanges {
			if suggestion.ParagraphStyleSuggestionState == nil ||
				suggestion.ParagraphStyleSuggestionState.NamedStyleTypeSuggested {
				return true
			}
		}
	}

	return false
}

// ResolveHeadingSection finds one exact, case-sensitive top-level heading and
// returns the section beneath it. The heading must be unique.
func ResolveHeadingSection(document *docs.Document, query, tabID string) (HeadingSection, error) {
	if query == "" {
		return HeadingSection{}, errEmptyHeading
	}

	headings := topLevelHeadings(document)
	matches := make([]int, 0, 1)

	for index, heading := range headings {
		if heading.text != query {
			continue
		}

		if heading.incompleteCause != nil {
			return HeadingSection{}, fmt.Errorf("%w: %q", heading.incompleteCause, query)
		}

		matches = append(matches, index)
	}

	if len(matches) == 0 {
		return HeadingSection{}, fmt.Errorf("%w: %q", errHeadingNotFound, query)
	}

	if len(matches) > 1 {
		return HeadingSection{}, fmt.Errorf(
			"%w: %q matched %d top-level headings; make the heading unique",
			errHeadingAmbiguous,
			query,
			len(matches),
		)
	}

	headingIndex := matches[0]
	heading := headings[headingIndex]
	sectionEnd := documentBodyEndIndex(document)

	var boundary *HeadingBoundary

	for _, candidate := range headings[headingIndex+1:] {
		if candidate.level > heading.level {
			continue
		}

		sectionEnd = candidate.startIndex
		boundary = &HeadingBoundary{
			Text:  candidate.text,
			Level: candidate.level,
			Index: candidate.startIndex,
		}

		break
	}

	if sectionEnd < heading.endIndex {
		return HeadingSection{}, fmt.Errorf(
			"%w: content starts at %d after its end at %d",
			errInvalidHeadingIndexes,
			heading.endIndex,
			sectionEnd,
		)
	}

	return HeadingSection{
		Heading: query,
		Level:   heading.level,
		HeadingRange: IndexRange{
			StartIndex: heading.startIndex,
			EndIndex:   heading.endIndex,
		},
		ContentRange: IndexRange{
			StartIndex: heading.endIndex,
			EndIndex:   sectionEnd,
		},
		Boundary: boundary,
		TabID:    tabID,
	}, nil
}

// FilterTextRanges keeps matches fully contained within a heading section.
func FilterTextRanges(matches []TextRange, section HeadingSection) []TextRange {
	filtered := make([]TextRange, 0, len(matches))
	for _, match := range matches {
		if match.StartIndex < section.ContentRange.StartIndex || match.EndIndex > section.ContentRange.EndIndex {
			continue
		}

		filtered = append(filtered, match)
	}

	return filtered
}

func topLevelHeadings(document *docs.Document) []headingParagraph {
	if document == nil || document.Body == nil {
		return nil
	}

	headings := make([]headingParagraph, 0)

	for _, element := range document.Body.Content {
		if element == nil || element.Paragraph == nil || element.Paragraph.ParagraphStyle == nil {
			continue
		}

		level, ok := docsHeadingLevel(element.Paragraph.ParagraphStyle.NamedStyleType)
		if !ok {
			continue
		}

		text, incompleteCause := exactHeadingText(element.Paragraph)
		headings = append(headings, headingParagraph{
			text:            text,
			level:           level,
			startIndex:      element.StartIndex,
			endIndex:        element.EndIndex,
			incompleteCause: incompleteCause,
		})
	}

	return headings
}

func docsHeadingLevel(style string) (int, bool) {
	const prefix = "HEADING_"
	if !strings.HasPrefix(style, prefix) {
		return 0, false
	}

	level, err := strconv.Atoi(strings.TrimPrefix(style, prefix))
	if err != nil || level < 1 || level > 6 {
		return 0, false
	}

	return level, true
}

func exactHeadingText(paragraph *docs.Paragraph) (string, error) {
	if paragraph == nil || len(paragraph.Elements) == 0 {
		return "", errHeadingMissingTerminalNewline
	}

	var (
		builder            strings.Builder
		containsNonTextRun bool
	)

	for _, element := range paragraph.Elements {
		if element == nil || element.TextRun == nil {
			containsNonTextRun = true
			continue
		}

		builder.WriteString(element.TextRun.Content)
	}

	text := builder.String()
	if containsNonTextRun {
		return strings.TrimSuffix(text, "\n"), errHeadingContainsNonTextContent
	}

	if !strings.HasSuffix(text, "\n") {
		return text, errHeadingMissingTerminalNewline
	}

	return strings.TrimSuffix(text, "\n"), nil
}

func documentBodyEndIndex(document *docs.Document) int64 {
	if document == nil || document.Body == nil {
		return 0
	}

	var endIndex int64
	for _, element := range document.Body.Content {
		if element != nil && element.EndIndex > endIndex {
			endIndex = element.EndIndex
		}
	}

	return endIndex
}
