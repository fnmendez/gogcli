package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"google.golang.org/api/docs/v1"

	"github.com/openclaw/gogcli/internal/docsedit"
)

func TestDocsSuggestionsCreateAfterScopesOccurrence(t *testing.T) {
	t.Parallel()

	document, sectionMatches := docsHeadingScopeDocument("rev-1")
	svc := docsHeadingScopeService(t, map[string]*docs.Document{
		docsSuggestionsInline:   document,
		docsSuggestionsRejected: document,
		docsSuggestionsAccepted: document,
	})
	occurrence := 2
	command := &DocsSuggestionsCreateCmd{
		Find:       "target",
		Replace:    "replacement",
		After:      ptrString("Review"),
		Occurrence: &occurrence,
	}

	baseline, err := command.loadBaseline(context.Background(), svc, "doc1")
	if err != nil {
		t.Fatalf("loadBaseline: %v", err)
	}
	if baseline.section == nil || baseline.section.Heading != "Review" {
		t.Fatalf("section = %#v", baseline.section)
	}
	if baseline.match.StartIndex != sectionMatches[1].StartIndex || baseline.match.EndIndex != sectionMatches[1].EndIndex {
		t.Fatalf("match = %#v, want %#v", baseline.match, sectionMatches[1])
	}
}

func TestDocsSuggestionsCreateAfterRejectsAmbiguityInsideSection(t *testing.T) {
	t.Parallel()

	document, _ := docsHeadingScopeDocument("rev-1")
	svc := docsHeadingScopeService(t, map[string]*docs.Document{
		docsSuggestionsInline:   document,
		docsSuggestionsRejected: document,
		docsSuggestionsAccepted: document,
	})
	command := &DocsSuggestionsCreateCmd{Find: "target", Replace: "replacement", After: ptrString("Review")}

	_, err := command.loadBaseline(context.Background(), svc, "doc1")
	if err == nil || !strings.Contains(err.Error(), "matched 2 ranges") {
		t.Fatalf("expected scoped ambiguity, got %v", err)
	}
}

func TestDocsSuggestionsCreateAfterRejectsSuggestionDependentOutline(t *testing.T) {
	t.Parallel()

	inline, _ := docsHeadingScopeDocument("rev-1")
	rejected, _ := docsHeadingScopeDocument("rev-1")
	accepted, _ := docsHeadingScopeDocument("rev-1")
	accepted.Body.Content[1].Paragraph.ParagraphStyle.NamedStyleType = "NORMAL_TEXT"
	svc := docsHeadingScopeService(t, map[string]*docs.Document{
		docsSuggestionsInline:   inline,
		docsSuggestionsRejected: rejected,
		docsSuggestionsAccepted: accepted,
	})
	command := &DocsSuggestionsCreateCmd{Find: "target", Replace: "replacement", After: ptrString("Review")}

	_, err := command.loadBaseline(context.Background(), svc, "doc1")
	if err == nil || !strings.Contains(err.Error(), "pending suggestions change the document heading outline") {
		t.Fatalf("expected outline error, got %v", err)
	}
}

func TestDocsSuggestionsCreateAfterRejectsPendingNamedStyleSuggestion(t *testing.T) {
	t.Parallel()

	document, _ := docsHeadingScopeDocument("rev-1")
	document.Body.Content[0].Paragraph.SuggestedParagraphStyleChanges = map[string]docs.SuggestedParagraphStyle{
		"suggest.style": {
			ParagraphStyleSuggestionState: &docs.ParagraphStyleSuggestionState{NamedStyleTypeSuggested: true},
		},
	}
	svc := docsHeadingScopeService(t, map[string]*docs.Document{
		docsSuggestionsInline:   document,
		docsSuggestionsRejected: document,
		docsSuggestionsAccepted: document,
	})
	command := &DocsSuggestionsCreateCmd{Find: "target", Replace: "replacement", After: ptrString("Review")}

	_, err := command.loadBaseline(context.Background(), svc, "doc1")
	if err == nil || !strings.Contains(err.Error(), "pending paragraph-style suggestion") {
		t.Fatalf("expected named-style suggestion error, got %v", err)
	}
}

func TestDocsSuggestionsCreateAfterRejectsSuggestedHeadingText(t *testing.T) {
	t.Parallel()

	document, _ := docsHeadingScopeDocument("rev-1")
	document.Body.Content[1].Paragraph.Elements[0].TextRun.SuggestedInsertionIds = []string{"suggest.heading"}
	svc := docsHeadingScopeService(t, map[string]*docs.Document{
		docsSuggestionsInline:   document,
		docsSuggestionsRejected: document,
		docsSuggestionsAccepted: document,
	})
	command := &DocsSuggestionsCreateCmd{Find: "target", Replace: "replacement", After: ptrString("Review")}

	_, err := command.loadBaseline(context.Background(), svc, "doc1")
	if err == nil || !strings.Contains(err.Error(), "heading \"Review\" intersects existing suggestion") {
		t.Fatalf("expected heading-intersection error, got %v", err)
	}
}

func TestDocsCommentsExactRangeAfterUsesSameScopedSelector(t *testing.T) {
	t.Parallel()

	document, sectionMatches := docsHeadingScopeDocument("rev-1")
	svc := docsHeadingScopeService(t, map[string]*docs.Document{
		docsSuggestionsInline:   document,
		docsSuggestionsRejected: document,
		docsSuggestionsAccepted: document,
	})
	occurrence := 1
	loaded, match, section, err := loadDocsExactRange(
		context.Background(),
		svc,
		"doc1",
		"",
		"target",
		"Review",
		&occurrence,
	)
	if err != nil {
		t.Fatalf("loadDocsExactRange: %v", err)
	}
	if loaded.full.RevisionId != "rev-1" || section == nil || section.Heading != "Review" {
		t.Fatalf("loaded=%#v section=%#v", loaded, section)
	}
	if match.StartIndex != sectionMatches[0].StartIndex || match.EndIndex != sectionMatches[0].EndIndex {
		t.Fatalf("match = %#v, want %#v", match, sectionMatches[0])
	}
}

func TestDocsSuggestionsCreateAfterTargetsSelectedTab(t *testing.T) {
	t.Parallel()

	bodyDocument, sectionMatches := docsHeadingScopeDocument("rev-1")
	tabbed := &docs.Document{
		DocumentId: "doc1",
		RevisionId: "rev-1",
		Tabs: []*docs.Tab{{
			TabProperties: &docs.TabProperties{TabId: "tab.review", Title: "Review Tab"},
			DocumentTab:   &docs.DocumentTab{Body: bodyDocument.Body},
		}},
	}
	svc := docsHeadingScopeService(t, map[string]*docs.Document{
		docsSuggestionsInline:   tabbed,
		docsSuggestionsRejected: tabbed,
		docsSuggestionsAccepted: tabbed,
	})
	occurrence := 1
	command := &DocsSuggestionsCreateCmd{
		Find:       "target",
		Replace:    "replacement",
		After:      ptrString("Review"),
		Occurrence: &occurrence,
		Tab:        "Review Tab",
	}

	baseline, err := command.loadBaseline(context.Background(), svc, "doc1")
	if err != nil {
		t.Fatalf("loadBaseline: %v", err)
	}
	if baseline.inline.tabID != "tab.review" || baseline.section == nil || baseline.section.TabID != "tab.review" {
		t.Fatalf("inline=%#v section=%#v", baseline.inline, baseline.section)
	}
	if baseline.match.TabID != "tab.review" || baseline.match.StartIndex != sectionMatches[0].StartIndex {
		t.Fatalf("match=%#v", baseline.match)
	}
}

func TestDocsCommentsAfterRequiresFind(t *testing.T) {
	t.Parallel()

	command := &DocsCommentsAddCmd{DocID: "doc1", Content: "Comment", After: ptrString("Review")}
	err := command.Run(newDocsCmdContext(t), &RootFlags{Account: "a@b.com"})
	if err == nil || !strings.Contains(err.Error(), "--after, --occurrence, --tab, and --assignee require --find") {
		t.Fatalf("expected --find requirement, got %v", err)
	}
}

func TestDocsAfterRejectsExplicitEmptyHeading(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		command any
		args    []string
	}{
		{
			name:    "suggestion",
			command: &DocsSuggestionsCreateCmd{},
			args:    []string{"doc1", "--find", "target", "--replace", "replacement", "--after="},
		},
		{
			name:    "comment",
			command: &DocsCommentsAddCmd{},
			args:    []string{"doc1", "Comment", "--find", "target", "--after="},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var err error
			switch command := test.command.(type) {
			case *DocsSuggestionsCreateCmd:
				err = runKong(t, command, test.args, newDocsCmdContext(t), &RootFlags{Account: "a@b.com"})
			case *DocsCommentsAddCmd:
				err = runKong(t, command, test.args, newDocsCmdContext(t), &RootFlags{Account: "a@b.com"})
			}
			if err == nil || !strings.Contains(err.Error(), "empty --after") {
				t.Fatalf("expected empty --after error, got %v", err)
			}
		})
	}
}

func TestDocsSuggestionIntersectionIsBodyScopedAndHalfOpen(t *testing.T) {
	t.Parallel()

	items := []docsSuggestionListItem{
		{SuggestionID: "header", Segment: "header:h1", StartIndex: 11, EndIndex: 12},
		{SuggestionID: "at-end", Segment: "body", StartIndex: 20, EndIndex: 20},
		{SuggestionID: "at-start", Segment: "body", StartIndex: 10, EndIndex: 10},
		{SuggestionID: "overlap", Segment: "body", StartIndex: 12, EndIndex: 14},
	}
	intersections := docsSuggestionsIntersectingRange(items, docsedit.TextRange{StartIndex: 10, EndIndex: 20})
	if len(intersections) != 2 || intersections[0].SuggestionID != "at-start" || intersections[1].SuggestionID != "overlap" {
		t.Fatalf("intersections = %#v", intersections)
	}
}

func TestDocsHeadingScopeHumanOutputEscapesTSV(t *testing.T) {
	t.Parallel()

	section := &docsedit.HeadingSection{
		Heading:      "Heading\twith\nline",
		ContentRange: docsedit.IndexRange{StartIndex: 10, EndIndex: 20},
	}
	tests := []struct {
		name string
		run  func(context.Context) error
	}{
		{
			name: "suggestion",
			run: func(ctx context.Context) error {
				return writeDocsSuggestionCreateResult(ctx, docsSuggestionCreateResult{
					DocumentID:    "doc1",
					SuggestionIDs: []string{"suggest.1"},
					Match:         docsedit.TextRange{StartIndex: 12, EndIndex: 13},
					SectionScope:  section,
					Verified:      true,
				})
			},
		},
		{
			name: "comment",
			run: func(ctx context.Context) error {
				return writeDocsExactRangeCommentResult(ctx, docsExactRangeCommentResult{
					DocumentID:         "doc1",
					CommentID:          "comment.1",
					Match:              docsedit.TextRange{StartIndex: 12, EndIndex: 13},
					SectionScope:       section,
					CommentUpdateState: docsCommentsAllSaved,
				})
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var stdout bytes.Buffer
			if err := test.run(newCmdRuntimeOutputContext(t, &stdout, io.Discard)); err != nil {
				t.Fatalf("write result: %v", err)
			}
			if !strings.Contains(stdout.String(), "after\tHeading\\twith\\nline\n") {
				t.Fatalf("unescaped output: %q", stdout.String())
			}
		})
	}
}

func TestDocsSuggestionsCreateAfterDryRunReportsScope(t *testing.T) {
	document := docsHeadingScopeSingleTargetDocument("rev-1")
	svc := docsHeadingScopeService(t, map[string]*docs.Document{
		docsSuggestionsInline:   document,
		docsSuggestionsRejected: document,
		docsSuggestionsAccepted: document,
	})
	var stdout bytes.Buffer
	ctx := docsHeadingScopePreviewContext(t, svc, &stdout)

	err := runKong(
		t,
		&DocsSuggestionsCreateCmd{},
		[]string{"doc1", "--find", "target", "--replace", "replacement", "--after", "Review"},
		ctx,
		&RootFlags{Account: "a@b.com", DryRun: true},
	)
	var exit *ExitError
	if !errors.As(err, &exit) || exit.Code != 0 {
		t.Fatalf("expected successful dry-run exit, got %T %v", err, err)
	}
	var result struct {
		DryRun  bool `json:"dry_run"`
		Request struct {
			After        string         `json:"after"`
			SectionScope map[string]any `json:"section_scope"`
		} `json:"request"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("decode output: %v\n%s", err, stdout.String())
	}
	if !result.DryRun || result.Request.After != "Review" || result.Request.SectionScope["heading"] != "Review" {
		t.Fatalf("result = %#v", result)
	}
}

func TestDocsCommentsAfterDryRunReportsScope(t *testing.T) {
	document := docsHeadingScopeSingleTargetDocument("rev-1")
	svc := docsHeadingScopeService(t, map[string]*docs.Document{
		docsSuggestionsInline:   document,
		docsSuggestionsRejected: document,
		docsSuggestionsAccepted: document,
	})
	var stdout bytes.Buffer
	ctx := docsHeadingScopePreviewContext(t, svc, &stdout)

	err := runKong(
		t,
		&DocsCommentsAddCmd{},
		[]string{"doc1", "Comment", "--find", "target", "--after", "Review"},
		ctx,
		&RootFlags{Account: "a@b.com", DryRun: true},
	)
	var exit *ExitError
	if !errors.As(err, &exit) || exit.Code != 0 {
		t.Fatalf("expected successful dry-run exit, got %T %v", err, err)
	}
	var result struct {
		DryRun  bool `json:"dry_run"`
		Request struct {
			After        string         `json:"after"`
			SectionScope map[string]any `json:"section_scope"`
		} `json:"request"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("decode output: %v\n%s", err, stdout.String())
	}
	if !result.DryRun || result.Request.After != "Review" || result.Request.SectionScope["heading"] != "Review" {
		t.Fatalf("result = %#v", result)
	}
}

func docsHeadingScopePreviewContext(t *testing.T, svc *docs.Service, stdout io.Writer) context.Context {
	t.Helper()

	ctx := newCmdRuntimeJSONOutputContext(t, stdout, io.Discard)
	return withDocsTestHTTPClientFactory(ctx, func(context.Context, string) (*http.Client, error) {
		target, err := url.Parse(svc.BasePath)
		if err != nil {
			return nil, err
		}

		return &http.Client{Transport: docsPreviewRoundTripper(func(request *http.Request) (*http.Response, error) {
			cloned := request.Clone(request.Context())
			clonedURL := *request.URL
			clonedURL.Scheme = target.Scheme
			clonedURL.Host = target.Host
			cloned.URL = &clonedURL

			return http.DefaultTransport.RoundTrip(cloned)
		})}, nil
	})
}

func docsHeadingScopeService(t *testing.T, documents map[string]*docs.Document) *docs.Service {
	t.Helper()
	svc, _ := newDocsServiceForTest(t, http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.URL.Path != "/v1/documents/doc1" {
			http.NotFound(w, request)
			return
		}
		document := documents[request.URL.Query().Get("suggestionsViewMode")]
		if document == nil {
			http.Error(w, "unexpected suggestionsViewMode", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(document)
	}))
	return svc
}

func docsHeadingScopeDocument(revision string) (*docs.Document, []docsedit.TextRange) {
	index := int64(1)
	prefix := docsHeadingScopeParagraph(index, "NORMAL_TEXT", "target outside")
	index = prefix.EndIndex
	review := docsHeadingScopeParagraph(index, "HEADING_2", "Review")
	index = review.EndIndex
	first := docsHeadingScopeParagraph(index, "NORMAL_TEXT", "first target")
	index = first.EndIndex
	nested := docsHeadingScopeParagraph(index, "HEADING_3", "Details")
	index = nested.EndIndex
	second := docsHeadingScopeParagraph(index, "NORMAL_TEXT", "second 😀 target")
	index = second.EndIndex
	next := docsHeadingScopeParagraph(index, "HEADING_2", "Next")
	index = next.EndIndex
	suffix := docsHeadingScopeParagraph(index, "NORMAL_TEXT", "target outside")
	document := &docs.Document{
		DocumentId: "doc1",
		RevisionId: revision,
		Body: &docs.Body{Content: []*docs.StructuralElement{
			prefix, review, first, nested, second, next, suffix,
		}},
	}
	matches := docsTextRangesForTest(document, "target")
	return document, matches[1:3]
}

func docsHeadingScopeSingleTargetDocument(revision string) *docs.Document {
	document, _ := docsHeadingScopeDocument(revision)
	document.Body.Content[4] = docsHeadingScopeParagraph(
		document.Body.Content[4].StartIndex,
		"NORMAL_TEXT",
		"second 😀 absent",
	)
	return document
}

func docsHeadingScopeParagraph(start int64, style, text string) *docs.StructuralElement {
	content := text + "\n"
	end := start + utf16Len(content)
	return &docs.StructuralElement{
		StartIndex: start,
		EndIndex:   end,
		Paragraph: &docs.Paragraph{
			ParagraphStyle: &docs.ParagraphStyle{NamedStyleType: style},
			Elements: []*docs.ParagraphElement{{
				StartIndex: start,
				EndIndex:   end,
				TextRun:    &docs.TextRun{Content: content},
			}},
		},
	}
}

func docsTextRangesForTest(document *docs.Document, text string) []docsedit.TextRange {
	var ranges []docsedit.TextRange
	for _, element := range document.Body.Content {
		if element == nil || element.Paragraph == nil {
			continue
		}
		for _, paragraphElement := range element.Paragraph.Elements {
			if paragraphElement == nil || paragraphElement.TextRun == nil {
				continue
			}
			byteIndex := strings.Index(paragraphElement.TextRun.Content, text)
			if byteIndex < 0 {
				continue
			}
			start := paragraphElement.StartIndex + utf16Len(paragraphElement.TextRun.Content[:byteIndex])
			ranges = append(ranges, docsedit.TextRange{StartIndex: start, EndIndex: start + utf16Len(text)})
		}
	}
	return ranges
}
