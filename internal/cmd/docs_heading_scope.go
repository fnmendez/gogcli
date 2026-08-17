package cmd

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/api/docs/v1"

	"github.com/openclaw/gogcli/internal/docsedit"
)

var errEmptyAfterHeading = errors.New("empty --after heading")

func loadDocsComparisonViews(
	ctx context.Context,
	svc *docs.Service,
	documentID string,
	inline *docsLoadedTarget,
) (*docsLoadedTarget, *docsLoadedTarget, error) {
	rejected, err := loadDocsSuggestionView(ctx, svc, documentID, inline.tabID, docsSuggestionsRejected)
	if err != nil {
		return nil, nil, err
	}
	accepted, err := loadDocsSuggestionView(ctx, svc, documentID, inline.tabID, docsSuggestionsAccepted)
	if err != nil {
		return nil, nil, err
	}
	if rejected.full.RevisionId != inline.full.RevisionId || accepted.full.RevisionId != inline.full.RevisionId {
		return nil, nil, errors.New("document revision changed while resolving the target; rerun against the latest revision")
	}
	return rejected, accepted, nil
}

func resolveStableDocsHeadingSection(
	query string,
	inline *docsLoadedTarget,
	rejected *docsLoadedTarget,
	accepted *docsLoadedTarget,
) (*docsedit.HeadingSection, error) {
	if query == "" {
		return nil, errEmptyAfterHeading
	}
	if inline == nil || rejected == nil || accepted == nil {
		return nil, errors.New("all suggestion views are required to resolve --after safely")
	}
	if docsedit.HasSuggestedHeadingStyleChange(inline.target) ||
		docsedit.HasSuggestedHeadingStyleChange(rejected.target) ||
		docsedit.HasSuggestedHeadingStyleChange(accepted.target) {
		return nil, errors.New("a pending paragraph-style suggestion can change the document heading outline; resolve it before using --after")
	}
	inlineOutline := docsedit.HeadingOutline(inline.target)
	if !docsHeadingOutlinesEqual(inlineOutline, docsedit.HeadingOutline(rejected.target)) ||
		!docsHeadingOutlinesEqual(inlineOutline, docsedit.HeadingOutline(accepted.target)) {
		return nil, errors.New("pending suggestions change the document heading outline; resolve them before using --after")
	}

	section, err := docsedit.ResolveHeadingSection(inline.target, query, inline.tabID)
	if err != nil {
		return nil, err
	}
	return &section, nil
}

func docsHeadingOutlinesEqual(left, right []docsedit.HeadingOutlineItem) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func docsHeadingRange(section *docsedit.HeadingSection) docsedit.TextRange {
	if section == nil {
		return docsedit.TextRange{}
	}
	return docsedit.TextRange{
		StartIndex: section.HeadingRange.StartIndex,
		EndIndex:   section.HeadingRange.EndIndex,
		TabID:      section.TabID,
	}
}

func rejectSuggestedHeadingScope(items []docsSuggestionListItem, section *docsedit.HeadingSection) error {
	if section == nil {
		return nil
	}
	if intersecting := docsSuggestionsIntersectingRange(items, docsHeadingRange(section)); len(intersecting) > 0 {
		return fmt.Errorf(
			"heading %q intersects existing suggestion %s; resolve it before using --after",
			section.Heading,
			intersecting[0].SuggestionID,
		)
	}
	return nil
}
