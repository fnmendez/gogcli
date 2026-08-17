package docsedit

import (
	"errors"
	"strings"
	"testing"

	"google.golang.org/api/docs/v1"
)

func TestResolveHeadingSectionIncludesNestedHeadingsAndStopsAtPeer(t *testing.T) {
	t.Parallel()

	review := headingScopeParagraph(1, "HEADING_2", "Review")
	first := headingScopeParagraph(review.EndIndex, "NORMAL_TEXT", "target one")
	nested := headingScopeParagraph(first.EndIndex, "HEADING_3", "Details")
	second := headingScopeParagraph(nested.EndIndex, "NORMAL_TEXT", "target two")
	next := headingScopeParagraph(second.EndIndex, "HEADING_2", "Next")
	outside := headingScopeParagraph(next.EndIndex, "NORMAL_TEXT", "target three")
	document := searchDocument(review, first, nested, second, next, outside)

	section, err := ResolveHeadingSection(document, "Review", "tab-1")
	if err != nil {
		t.Fatalf("ResolveHeadingSection: %v", err)
	}

	if section.Level != 2 || section.ContentRange.StartIndex != review.EndIndex || section.ContentRange.EndIndex != next.StartIndex {
		t.Fatalf("section = %#v", section)
	}

	if section.Boundary == nil || section.Boundary.Text != "Next" || section.Boundary.Level != 2 {
		t.Fatalf("boundary = %#v", section.Boundary)
	}

	matches := FindTextRanges(document, "target", SearchOptions{MatchCase: true, RequireTextSegment: true})

	filtered := FilterTextRanges(matches, section)
	if len(filtered) != 2 || filtered[0].StartIndex < review.EndIndex || filtered[1].EndIndex > next.StartIndex {
		t.Fatalf("filtered = %#v", filtered)
	}
}

func TestResolveHeadingSectionStopsAtHigherHeadingAndUsesBodyEnd(t *testing.T) {
	t.Parallel()

	intro := headingScopeParagraph(1, "HEADING_1", "Intro")
	review := headingScopeParagraph(intro.EndIndex, "HEADING_2", "Review")
	body := headingScopeParagraph(review.EndIndex, "NORMAL_TEXT", "body")
	next := headingScopeParagraph(body.EndIndex, "HEADING_1", "Next")
	document := searchDocument(intro, review, body, next)

	section, err := ResolveHeadingSection(document, "Review", "")
	if err != nil {
		t.Fatalf("ResolveHeadingSection: %v", err)
	}

	if section.ContentRange.EndIndex != next.StartIndex {
		t.Fatalf("end = %d, want %d", section.ContentRange.EndIndex, next.StartIndex)
	}

	last, err := ResolveHeadingSection(document, "Next", "")
	if err != nil {
		t.Fatalf("ResolveHeadingSection(last): %v", err)
	}

	if last.Boundary != nil || last.ContentRange.EndIndex != next.EndIndex {
		t.Fatalf("last section = %#v", last)
	}
}

func TestResolveHeadingSectionIgnoresHeadingStyledTextInTables(t *testing.T) {
	t.Parallel()

	cellHeading := headingScopeParagraph(3, "HEADING_1", "Review")
	table := &docs.StructuralElement{
		StartIndex: 1,
		EndIndex:   cellHeading.EndIndex + 1,
		Table: &docs.Table{TableRows: []*docs.TableRow{{TableCells: []*docs.TableCell{{
			Content: []*docs.StructuralElement{cellHeading},
		}}}}},
	}
	document := searchDocument(table)

	_, err := ResolveHeadingSection(document, "Review", "")
	if err == nil || !strings.Contains(err.Error(), "was not found") {
		t.Fatalf("expected not-found error, got %v", err)
	}
}

func TestResolveHeadingSectionAllowsTargetsInsideTables(t *testing.T) {
	t.Parallel()

	review := headingScopeParagraph(1, "HEADING_2", "Review")
	cell := headingScopeParagraph(review.EndIndex+2, "NORMAL_TEXT", "target")
	table := &docs.StructuralElement{
		StartIndex: review.EndIndex,
		EndIndex:   cell.EndIndex + 1,
		Table: &docs.Table{TableRows: []*docs.TableRow{{TableCells: []*docs.TableCell{{
			Content: []*docs.StructuralElement{cell},
		}}}}},
	}

	next := headingScopeParagraph(table.EndIndex, "HEADING_2", "Next")
	document := searchDocument(review, table, next)

	section, err := ResolveHeadingSection(document, "Review", "")
	if err != nil {
		t.Fatalf("ResolveHeadingSection: %v", err)
	}

	matches := FindTextRanges(document, "target", SearchOptions{MatchCase: true, RequireTextSegment: true})
	filtered := FilterTextRanges(matches, section)

	if len(filtered) != 1 || !filtered[0].InTable {
		t.Fatalf("filtered = %#v", filtered)
	}
}

func TestResolveHeadingSectionFailsClosedOnDuplicateOrPartialHeading(t *testing.T) {
	t.Parallel()

	first := headingScopeParagraph(1, "HEADING_2", "Review")
	second := headingScopeParagraph(first.EndIndex, "HEADING_2", "Review")

	_, err := ResolveHeadingSection(searchDocument(first, second), "Review", "")
	if err == nil || !strings.Contains(err.Error(), "matched 2") {
		t.Fatalf("expected duplicate error, got %v", err)
	}

	partial := headingScopeParagraph(1, "HEADING_2", "Review")
	partial.Paragraph.Elements = append(
		partial.Paragraph.Elements[:1],
		&docs.ParagraphElement{StartIndex: partial.EndIndex - 1, EndIndex: partial.EndIndex, InlineObjectElement: &docs.InlineObjectElement{}},
	)

	_, err = ResolveHeadingSection(searchDocument(partial), "Review", "")
	if err == nil || !strings.Contains(err.Error(), "unsupported non-text content") {
		t.Fatalf("expected unsupported-content error, got %v", err)
	}
}

func TestResolveHeadingSectionPreservesExactWhitespaceCaseAndUTF16(t *testing.T) {
	t.Parallel()

	heading := headingScopeParagraph(1, "HEADING_2", "😀 Review ")
	body := headingScopeParagraph(heading.EndIndex, "NORMAL_TEXT", "target")
	document := searchDocument(heading, body)

	section, err := ResolveHeadingSection(document, "😀 Review ", "")
	if err != nil {
		t.Fatalf("ResolveHeadingSection: %v", err)
	}

	if section.HeadingRange.EndIndex != heading.EndIndex {
		t.Fatalf("heading range = %#v", section.HeadingRange)
	}

	for _, query := range []string{"😀 Review", "😀 review "} {
		if _, queryErr := ResolveHeadingSection(document, query, ""); queryErr == nil {
			t.Fatalf("query %q unexpectedly matched", query)
		}
	}
}

func TestFilterTextRangesRequiresFullContainment(t *testing.T) {
	t.Parallel()

	section := HeadingSection{ContentRange: IndexRange{StartIndex: 10, EndIndex: 20}}
	matches := []TextRange{
		{StartIndex: 9, EndIndex: 11},
		{StartIndex: 10, EndIndex: 12},
		{StartIndex: 18, EndIndex: 20},
		{StartIndex: 19, EndIndex: 21},
	}

	filtered := FilterTextRanges(matches, section)

	if len(filtered) != 2 || filtered[0] != matches[1] || filtered[1] != matches[2] {
		t.Fatalf("filtered = %#v", filtered)
	}
}

func TestHeadingOutlineCapturesStyleAndIncompleteText(t *testing.T) {
	t.Parallel()

	heading := headingScopeParagraph(1, "HEADING_3", "Review")
	heading.Paragraph.Elements = append(heading.Paragraph.Elements, &docs.ParagraphElement{
		StartIndex:          heading.EndIndex,
		EndIndex:            heading.EndIndex + 1,
		InlineObjectElement: &docs.InlineObjectElement{},
	})

	outline := HeadingOutline(searchDocument(heading))

	if len(outline) != 1 || outline[0].Level != 3 || outline[0].Complete {
		t.Fatalf("outline = %#v", outline)
	}
}

func TestResolveHeadingSectionDistinguishesIncompleteHeadingCauses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		heading *docs.StructuralElement
		wantErr error
	}{
		{
			name: "non-text content",
			heading: func() *docs.StructuralElement {
				heading := headingScopeParagraph(1, "HEADING_2", "Review")
				heading.Paragraph.Elements = append(heading.Paragraph.Elements, &docs.ParagraphElement{
					InlineObjectElement: &docs.InlineObjectElement{},
				})

				return heading
			}(),
			wantErr: errHeadingContainsNonTextContent,
		},
		{
			name: "missing terminal newline",
			heading: func() *docs.StructuralElement {
				heading := headingScopeParagraph(1, "HEADING_2", "Review")
				heading.Paragraph.Elements[0].TextRun.Content = "Review"

				return heading
			}(),
			wantErr: errHeadingMissingTerminalNewline,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := ResolveHeadingSection(searchDocument(test.heading), "Review", "")
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("error = %v, want %v", err, test.wantErr)
			}
		})
	}
}

func TestHasSuggestedHeadingStyleChangeOnlyChecksTopLevelNamedStyle(t *testing.T) {
	t.Parallel()

	paragraph := headingScopeParagraph(1, "NORMAL_TEXT", "Body")

	paragraph.Paragraph.SuggestedParagraphStyleChanges = map[string]docs.SuggestedParagraphStyle{
		"suggest.style": {
			ParagraphStyleSuggestionState: &docs.ParagraphStyleSuggestionState{NamedStyleTypeSuggested: true},
		},
	}
	if !HasSuggestedHeadingStyleChange(searchDocument(paragraph)) {
		t.Fatal("expected named-style suggestion to be detected")
	}

	paragraph.Paragraph.SuggestedParagraphStyleChanges["suggest.style"] = docs.SuggestedParagraphStyle{
		ParagraphStyleSuggestionState: &docs.ParagraphStyleSuggestionState{AlignmentSuggested: true},
	}
	if HasSuggestedHeadingStyleChange(searchDocument(paragraph)) {
		t.Fatal("alignment-only suggestion unexpectedly changed heading structure")
	}
}

func headingScopeParagraph(start int64, style, text string) *docs.StructuralElement {
	element := searchParagraph(start, text+"\n")
	element.Paragraph.ParagraphStyle = &docs.ParagraphStyle{NamedStyleType: style}

	return element
}
